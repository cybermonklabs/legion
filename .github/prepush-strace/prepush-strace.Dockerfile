# The leak guard's prepush strace recorder: strace 6.8 with upstream's next_event correction,
# built by install.sh beside this file (.github/ci-images.yaml's prepush-strace row). The
# prepush-strace-image job of .github/workflows/image-publish.yaml calls ci-image-build.yaml to
# publish it for linux/amd64, the class of ci.yaml's test-x86_64 legs, and
# .github/actions/install-strace copies the recorder out of it on each of those legs, so no leg
# builds strace or reads Launchpad.
#
# The build stage is Ubuntu 24.04, the system of CI's ubuntu-24.04 runners: the recorder links
# against their glibc, and the 6.8 source does not build on a newer toolchain
# (docs/testing/prepush-strace-recorder.md). install.sh reads source.json's archive from
# Launchpad and holds it to that file's size and SHA-256 before it extracts a byte.
#
# The final image holds the installation alone, bin/strace and its install-identity.json, under
# /prepush-strace: nothing runs in it, and a leg copies those two files out.

FROM ghcr.io/cybermonklabs/legion/ci@sha256:534baea6a22c03a63003dbc8dbe78fe34bc0d7e595d9a9dc9834884ff530eb55 AS build

# The toolchain comes from Ubuntu's archive as it stood at one instant (snapshot.ubuntu.com), so a
# rebuild of this recipe compiles with the same gcc, glibc and kernel headers and makes the same
# recorder bytes: those bytes are in LEGION_RUNNER_TOOLS, the key of every test-x86_64 test. Moving
# the instant is a recipe change like any other. ca-certificates comes first, from the archive
# itself, because the snapshot is served over https; apt holds every index it reads, from either,
# to Ubuntu's archive key.
ARG UBUNTU_SNAPSHOT=20261215T000000Z
RUN apt-get update \
    && apt-get install -y --no-install-recommends ca-certificates \
    && apt-get update --snapshot "$UBUNTU_SNAPSHOT" \
    && apt-get install -y --no-install-recommends --snapshot "$UBUNTU_SNAPSHOT" curl gcc libc6-dev make patch python3 xz-utils \
    && rm -rf /var/lib/apt/lists/*

COPY install.sh source.json next-event.patch /recipe/
RUN bash /recipe/install.sh /prepush-strace

FROM scratch

COPY --from=build /prepush-strace /prepush-strace
