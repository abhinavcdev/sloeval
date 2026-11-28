# Release image, built by GoReleaser (dockers_v2) from the prebuilt binary.
# distroless/static: no shell or package manager; runs as nonroot.
FROM gcr.io/distroless/static-debian12:nonroot@sha256:afa5c872c891853ca7fcf1f12c3edb23f7eeef36189728842dd51042ff57f7ab
ARG TARGETPLATFORM
COPY ${TARGETPLATFORM}/sloe /usr/bin/sloe
USER nonroot:nonroot
WORKDIR /work
ENTRYPOINT ["/usr/bin/sloe"]
