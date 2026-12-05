# Distroless as minimal base image to package the capi2argo-cluster-operator binary.
#
# The binary is built outside of this image. GoReleaser places it under
# $TARGETPLATFORM/ in the build context (e.g. linux/amd64/); `make
# docker-build-dev` builds it in the repository root and sets BIN_DIR=. instead.
FROM gcr.io/distroless/static:nonroot
ARG TARGETPLATFORM
ARG BIN_DIR=${TARGETPLATFORM}
WORKDIR /
COPY ${BIN_DIR}/capi2argo-cluster-operator .
USER 65532:65532
ENTRYPOINT ["/capi2argo-cluster-operator"]
