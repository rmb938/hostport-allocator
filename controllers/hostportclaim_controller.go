/*


Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package controllers

import (
	"context"
	"fmt"
	"strconv"
	"strings"

	"github.com/go-logr/logr"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	hostportv1alpha1 "github.com/rmb938/hostport-allocator/api/v1alpha1"
)

// HostPortClaimReconciler reconciles a HostPortClaim object
type HostPortClaimReconciler struct {
	client.Client
	// APIReader reads uncached, used for Secrets that are missing from the label filtered cache
	APIReader client.Reader
	Log       logr.Logger
	Scheme    *runtime.Scheme
}

// +kubebuilder:rbac:groups=hostport.rmb938.com,resources=hostportclaims,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=hostport.rmb938.com,resources=hostportclaims/status,verbs=get;update;patch
// +kubebuilder:rbac:groups=hostport.rmb938.com,resources=hostportclaims/finalizers,verbs=update
// +kubebuilder:rbac:groups="",resources=pods,verbs=get;list;watch
// +kubebuilder:rbac:groups="",resources=secrets,verbs=get;list;watch;create;update;patch;delete

func (r *HostPortClaimReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	_ = r.Log.WithValues("hostportclaim", req.NamespacedName)

	hpc := &hostportv1alpha1.HostPortClaim{}
	err := r.Get(ctx, req.NamespacedName, hpc)
	if err != nil {
		err = client.IgnoreNotFound(err)
		return ctrl.Result{}, err
	}

	if hpc.DeletionTimestamp.IsZero() == false {
		// is deleting but the phase isn't deleting so set it
		if hpc.Status.Phase != hostportv1alpha1.HostPortClaimPhaseDeleting {
			hpc.Status.Phase = hostportv1alpha1.HostPortClaimPhaseDeleting
			err = r.Status().Update(ctx, hpc)
			if err != nil {
				return ctrl.Result{}, err
			}
			return ctrl.Result{}, nil
		}

		if controllerutil.ContainsFinalizer(hpc, hostportv1alpha1.HostPortFinalizer) == false {
			return ctrl.Result{}, nil
		}

		// don't allow deletion when in use
		podList := &corev1.PodList{}
		err := r.List(ctx, podList, client.InNamespace(hpc.Namespace))
		if err != nil {
			return ctrl.Result{}, err
		}

		if len(podList.Items) > 0 {
			for _, pod := range podList.Items {
				if pod.Annotations == nil {
					continue
				}

				for annotation, value := range pod.Annotations {
					if strings.HasPrefix(annotation, hostportv1alpha1.HostPortPodAnnotationClaimPrefix+"/") {
						if value == hpc.Name {
							return ctrl.Result{}, nil
						}
					}
				}
			}
		}

		// remove the finalizer
		controllerutil.RemoveFinalizer(hpc, hostportv1alpha1.HostPortFinalizer)

		// send update to remove finalizer
		err = r.Update(ctx, hpc)
		if err != nil {
			return ctrl.Result{}, err
		}
		return ctrl.Result{}, nil
	}

	if len(hpc.Status.Phase) == 0 {
		hpc.Status.Phase = hostportv1alpha1.HostPortClaimPhasePending
		err = r.Status().Update(ctx, hpc)
		if err != nil {
			return ctrl.Result{}, err
		}
		return ctrl.Result{}, nil
	}

	if hpc.Status.Phase == hostportv1alpha1.HostPortClaimPhasePending {

		if len(hpc.Spec.HostPortName) == 0 {
			hp := &hostportv1alpha1.HostPort{
				ObjectMeta: metav1.ObjectMeta{
					Name: fmt.Sprintf("hpc-%s", hpc.UID),
				},
				Spec: hostportv1alpha1.HostPortSpec{
					ClaimRef: &corev1.ObjectReference{
						Namespace: hpc.Namespace,
						Name:      hpc.Name,
						UID:       hpc.UID,
					},
					HostPortClassName: hpc.Spec.HostPortClassName,
				},
			}

			err := r.Create(ctx, hp)
			if err != nil {
				if apierrors.IsAlreadyExists(err) == false {
					return ctrl.Result{}, err
				}
			}

			hpc.Spec.HostPortName = fmt.Sprintf("hpc-%s", hpc.UID)
			err = r.Update(ctx, hpc)
			if err != nil {
				return ctrl.Result{}, err
			}
			return ctrl.Result{}, nil
		}

		hp := &hostportv1alpha1.HostPort{}
		err := r.Get(ctx, types.NamespacedName{Name: hpc.Spec.HostPortName}, hp)
		if err != nil {
			if apierrors.IsNotFound(err) {
				// TODO: event saying can't find hostport
			}
			return ctrl.Result{}, err
		}

		// hp.Spec.ClaimRef is immutable post-creation (see hostport_webhook.go),
		// so this can only be true if it was set at HostPort creation time -
		// either by this reconciler's own create path above, or by an admin
		// pre-provisioning the HostPort for this specific claim.
		owned := hp.Spec.ClaimRef != nil &&
			hp.Spec.ClaimRef.Namespace == hpc.Namespace &&
			hp.Spec.ClaimRef.Name == hpc.Name &&
			hp.Spec.ClaimRef.UID == hpc.UID

		if !owned {
			// TODO: event saying hostPortName does not belong to this claim
			return ctrl.Result{}, nil
		}

		hpc.Status.Phase = hostportv1alpha1.HostPortClaimPhaseBound
		err = r.Status().Update(ctx, hpc)
		if err != nil {
			return ctrl.Result{}, err
		}
		return ctrl.Result{}, nil
	}

	if hpc.Status.Phase == hostportv1alpha1.HostPortClaimPhaseBound && hpc.Spec.SecretRef != nil {
		return ctrl.Result{}, r.reconcileSecret(ctx, hpc)
	}

	return ctrl.Result{}, nil
}

// reconcileSecret writes the allocated port into the Secret referenced by spec.secretRef
func (r *HostPortClaimReconciler) reconcileSecret(ctx context.Context, hpc *hostportv1alpha1.HostPortClaim) error {
	hp := &hostportv1alpha1.HostPort{}
	err := r.Get(ctx, types.NamespacedName{Name: hpc.Spec.HostPortName}, hp)
	if err != nil {
		return err
	}

	// the HostPort watch requeues the claim once the port is allocated
	if hp.Status.Phase != hostportv1alpha1.HostPortPhaseAllocated || hp.Status.Port == 0 {
		return nil
	}

	secret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Namespace: hpc.Namespace,
			Name:      hpc.Spec.SecretRef.Name,
		},
	}

	_, err = controllerutil.CreateOrUpdate(ctx, r.Client, secret, func() error {
		// never take over an existing Secret that is not owned by this claim
		if len(secret.ResourceVersion) > 0 && metav1.IsControlledBy(secret, hpc) == false {
			return fmt.Errorf("secret %s/%s already exists and is not owned by HostPortClaim %s", secret.Namespace, secret.Name, hpc.Name)
		}

		if secret.Labels == nil {
			secret.Labels = map[string]string{}
		}
		secret.Labels[hostportv1alpha1.HostPortClaimSecretLabel] = string(hpc.UID)
		secret.Type = corev1.SecretTypeOpaque
		secret.Data = map[string][]byte{
			hpc.Spec.SecretRef.Key: []byte(strconv.Itoa(hp.Status.Port)),
		}

		return controllerutil.SetControllerReference(hpc, secret, r.Scheme)
	})
	if apierrors.IsAlreadyExists(err) == false {
		return err
	}

	// the Secret exists but is not in the cache because the claim label is missing
	existing := &corev1.Secret{}
	err = r.APIReader.Get(ctx, client.ObjectKeyFromObject(secret), existing)
	if err != nil {
		return err
	}

	if metav1.IsControlledBy(existing, hpc) == false {
		return fmt.Errorf("secret %s/%s already exists and is not owned by HostPortClaim %s", existing.Namespace, existing.Name, hpc.Name)
	}

	// restore the label, the Secret then shows up in the cache and is reconciled again
	if existing.Labels == nil {
		existing.Labels = map[string]string{}
	}
	existing.Labels[hostportv1alpha1.HostPortClaimSecretLabel] = string(hpc.UID)

	return r.Update(ctx, existing)
}

func (r *HostPortClaimReconciler) SetupWithManager(mgr ctrl.Manager) error {
	return ctrl.NewControllerManagedBy(mgr).
		For(&hostportv1alpha1.HostPortClaim{}).
		Owns(&corev1.Secret{}).
		Watches(&corev1.Pod{}, handler.EnqueueRequestsFromMapFunc(func(ctx context.Context, object client.Object) []reconcile.Request {
			pod := object.(*corev1.Pod)
			var req []reconcile.Request

			for annotation, value := range pod.Annotations {
				if strings.HasPrefix(annotation, hostportv1alpha1.HostPortPodAnnotationClaimPrefix+"/") {
					req = append(req, reconcile.Request{
						NamespacedName: types.NamespacedName{
							Namespace: pod.Namespace,
							Name:      value,
						},
					})
				}
			}

			return req
		})).
		Watches(&hostportv1alpha1.HostPort{}, handler.EnqueueRequestsFromMapFunc(func(ctx context.Context, object client.Object) []reconcile.Request {
			hp := object.(*hostportv1alpha1.HostPort)
			var req []reconcile.Request

			if hp.Spec.ClaimRef != nil {
				req = append(req, reconcile.Request{
					NamespacedName: types.NamespacedName{
						Namespace: hp.Spec.ClaimRef.Namespace,
						Name:      hp.Spec.ClaimRef.Name,
					},
				})
			}

			return req
		})).
		Complete(r)
}
