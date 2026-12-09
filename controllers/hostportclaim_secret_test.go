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
	"testing"

	"github.com/go-logr/logr"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	hostportv1alpha1 "github.com/rmb938/hostport-allocator/api/v1alpha1"
)

var testClaimKey = types.NamespacedName{Namespace: "default", Name: "database"}

func newSecretTestReconciler(t *testing.T, secretRef *hostportv1alpha1.HostPortClaimSecretRef, hpPhase hostportv1alpha1.HostPortPhase, port int, objs ...client.Object) (*HostPortClaimReconciler, client.Client) {
	t.Helper()

	s := runtime.NewScheme()
	if err := clientgoscheme.AddToScheme(s); err != nil {
		t.Fatal(err)
	}
	if err := hostportv1alpha1.AddToScheme(s); err != nil {
		t.Fatal(err)
	}

	hpc := &hostportv1alpha1.HostPortClaim{
		ObjectMeta: metav1.ObjectMeta{Namespace: testClaimKey.Namespace, Name: testClaimKey.Name, UID: "claim-uid"},
		Spec: hostportv1alpha1.HostPortClaimSpec{
			HostPortClassName: "databases",
			HostPortName:      "hpc-claim-uid",
			SecretRef:         secretRef,
		},
		Status: hostportv1alpha1.HostPortClaimStatus{Phase: hostportv1alpha1.HostPortClaimPhaseBound},
	}

	hp := &hostportv1alpha1.HostPort{
		ObjectMeta: metav1.ObjectMeta{Name: "hpc-claim-uid"},
		Spec: hostportv1alpha1.HostPortSpec{
			ClaimRef:          &corev1.ObjectReference{Namespace: hpc.Namespace, Name: hpc.Name, UID: hpc.UID},
			HostPortClassName: "databases",
		},
		Status: hostportv1alpha1.HostPortStatus{Phase: hpPhase, Port: port},
	}

	c := fake.NewClientBuilder().
		WithScheme(s).
		WithObjects(append(objs, hpc, hp)...).
		WithStatusSubresource(&hostportv1alpha1.HostPortClaim{}, &hostportv1alpha1.HostPort{}).
		Build()

	// behave like the manager cache, which only contains Secrets with the claim label
	cached := interceptor.NewClient(c, interceptor.Funcs{
		Get: func(ctx context.Context, c client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
			secret, ok := obj.(*corev1.Secret)
			if !ok {
				return c.Get(ctx, key, obj, opts...)
			}

			found := &corev1.Secret{}
			if err := c.Get(ctx, key, found, opts...); err != nil {
				return err
			}
			if _, ok := found.Labels[hostportv1alpha1.HostPortClaimSecretLabel]; !ok {
				return apierrors.NewNotFound(corev1.Resource("secrets"), key.Name)
			}

			*secret = *found
			return nil
		},
	})

	return &HostPortClaimReconciler{Client: cached, APIReader: c, Log: logr.Discard(), Scheme: s}, c
}

func getTestSecret(t *testing.T, c client.Client) *corev1.Secret {
	t.Helper()

	secret := &corev1.Secret{}
	err := c.Get(context.Background(), types.NamespacedName{Namespace: testClaimKey.Namespace, Name: "database-hostport"}, secret)
	if apierrors.IsNotFound(err) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}

	return secret
}

func TestReconcileSecret(t *testing.T) {
	secretRef := &hostportv1alpha1.HostPortClaimSecretRef{Name: "database-hostport", Key: "port"}
	r, c := newSecretTestReconciler(t, secretRef, hostportv1alpha1.HostPortPhaseAllocated, 40042)

	if _, err := r.Reconcile(context.Background(), ctrl.Request{NamespacedName: testClaimKey}); err != nil {
		t.Fatal(err)
	}

	secret := getTestSecret(t, c)
	if secret == nil {
		t.Fatal("expected secret to be created")
	}
	if len(secret.Data) != 1 || string(secret.Data["port"]) != "40042" {
		t.Fatalf("expected port=40042, got %v", secret.Data)
	}
	if secret.Type != corev1.SecretTypeOpaque {
		t.Fatalf("expected secret type Opaque, got %s", secret.Type)
	}
	if secret.Labels[hostportv1alpha1.HostPortClaimSecretLabel] != "claim-uid" {
		t.Fatalf("expected claim label, got %v", secret.Labels)
	}
	if selector, err := labels.Parse(hostportv1alpha1.HostPortClaimSecretLabel); err != nil || !selector.Matches(labels.Set(secret.Labels)) {
		t.Fatalf("expected the cache selector to match the secret (err: %v)", err)
	}

	hpc := &hostportv1alpha1.HostPortClaim{}
	if err := c.Get(context.Background(), testClaimKey, hpc); err != nil {
		t.Fatal(err)
	}
	if !metav1.IsControlledBy(secret, hpc) {
		t.Fatalf("expected secret to be owned by the claim, got %v", secret.OwnerReferences)
	}

	// changes to the secret are reverted
	secret.Data = map[string][]byte{"port": []byte("1"), "other": []byte("x")}
	if err := c.Update(context.Background(), secret); err != nil {
		t.Fatal(err)
	}

	if _, err := r.Reconcile(context.Background(), ctrl.Request{NamespacedName: testClaimKey}); err != nil {
		t.Fatal(err)
	}

	secret = getTestSecret(t, c)
	if len(secret.Data) != 1 || string(secret.Data["port"]) != "40042" {
		t.Fatalf("expected secret data to be restored, got %v", secret.Data)
	}
}

func TestReconcileSecretWaitsForAllocation(t *testing.T) {
	secretRef := &hostportv1alpha1.HostPortClaimSecretRef{Name: "database-hostport", Key: "port"}
	r, c := newSecretTestReconciler(t, secretRef, hostportv1alpha1.HostPortPhasePending, 0)

	if _, err := r.Reconcile(context.Background(), ctrl.Request{NamespacedName: testClaimKey}); err != nil {
		t.Fatal(err)
	}

	if getTestSecret(t, c) != nil {
		t.Fatal("expected no secret before the port is allocated")
	}
}

func TestReconcileSecretDoesNotTakeOverForeignSecret(t *testing.T) {
	foreign := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Namespace: testClaimKey.Namespace, Name: "database-hostport"},
		Data:       map[string][]byte{"password": []byte("hunter2")},
	}

	secretRef := &hostportv1alpha1.HostPortClaimSecretRef{Name: "database-hostport", Key: "port"}
	r, c := newSecretTestReconciler(t, secretRef, hostportv1alpha1.HostPortPhaseAllocated, 40042, foreign)

	if _, err := r.Reconcile(context.Background(), ctrl.Request{NamespacedName: testClaimKey}); err == nil {
		t.Fatal("expected an error for a secret not owned by the claim")
	}

	secret := getTestSecret(t, c)
	if len(secret.Data) != 1 || string(secret.Data["password"]) != "hunter2" || len(secret.OwnerReferences) != 0 {
		t.Fatalf("expected foreign secret to be untouched, got %v / %v", secret.Data, secret.OwnerReferences)
	}
}

func TestReconcileWithoutSecretRef(t *testing.T) {
	r, c := newSecretTestReconciler(t, nil, hostportv1alpha1.HostPortPhaseAllocated, 40042)

	if _, err := r.Reconcile(context.Background(), ctrl.Request{NamespacedName: testClaimKey}); err != nil {
		t.Fatal(err)
	}

	secrets := &corev1.SecretList{}
	if err := c.List(context.Background(), secrets); err != nil {
		t.Fatal(err)
	}
	if len(secrets.Items) != 0 {
		t.Fatalf("expected no secrets, got %d", len(secrets.Items))
	}
}

func TestReconcileSecretRestoresMissingLabel(t *testing.T) {
	isController := true

	// owned by the claim, but the label was removed, so the Secret is not in the cache
	owned := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Namespace: testClaimKey.Namespace,
			Name:      "database-hostport",
			OwnerReferences: []metav1.OwnerReference{{
				APIVersion: hostportv1alpha1.GroupVersion.String(),
				Kind:       "HostPortClaim",
				Name:       testClaimKey.Name,
				UID:        "claim-uid",
				Controller: &isController,
			}},
		},
		Data: map[string][]byte{"port": []byte("1")},
	}

	secretRef := &hostportv1alpha1.HostPortClaimSecretRef{Name: "database-hostport", Key: "port"}
	r, c := newSecretTestReconciler(t, secretRef, hostportv1alpha1.HostPortPhaseAllocated, 40042, owned)

	// first reconcile restores the label, second one the data
	for range 2 {
		if _, err := r.Reconcile(context.Background(), ctrl.Request{NamespacedName: testClaimKey}); err != nil {
			t.Fatal(err)
		}
	}

	secret := getTestSecret(t, c)
	if secret.Labels[hostportv1alpha1.HostPortClaimSecretLabel] != "claim-uid" {
		t.Fatalf("expected claim label to be restored, got %v", secret.Labels)
	}
	if len(secret.Data) != 1 || string(secret.Data["port"]) != "40042" {
		t.Fatalf("expected port=40042, got %v", secret.Data)
	}
}
