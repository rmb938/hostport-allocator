FROM cgr.dev/chainguard/static:latest

ARG ARCH="amd64"
ARG OS="linux"
COPY bin/hostport-allocator-manager-${OS}-${ARCH} /bin/hostport-allocator-manager
USER 65532:65532

ENTRYPOINT [ "/bin/hostport-allocator-manager" ]
