#!/usr/bin/env bash
# Tests that check-ci-images.sh holds a job's services: and container: images to the spelling the
# GitHub-hosted runner pulls with no login, and keeps its bearer token inside a TLS tunnel on every
# retry. The proxy serves ghcr.io locally and forwards nothing.
# CI runs it as the Bazel test //.github/scripts:check_ci_images_test.
set -euo pipefail
# Every fixture is built inside `root=$(fixture …)`, and bash does not carry errexit into a
# command substitution on its own: without this, a tree that failed to build is used anyway and
# the case reports on whatever is there.
shopt -s inherit_errexit
# Every git variable the environment sets goes before any git runs, and every git runs with no
# configuration file of the machine or of the user: GIT_DIR would point the sweep at another
# repository, and a Legion pod sets configuration through GIT_CONFIG_COUNT.
while read -r name; do
  unset "$name"
done < <(compgen -e GIT_)
export GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_NOSYSTEM=1

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
check_script="$script_dir/check-ci-images.sh"
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

# shellcheck source=.github/scripts/test-lib.sh
source "$script_dir/test-lib.sh"

# The digests the fixtures use. Made up: nothing pulls them, and what each case reads is the row
# they match.
NATS=sha256:0a1b2c3d4e5f60710a1b2c3d4e5f60710a1b2c3d4e5f60710a1b2c3d4e5f6071
BUN=sha256:1b2c3d4e5f6071821b2c3d4e5f6071821b2c3d4e5f6071821b2c3d4e5f607182
BUN_SLIM=sha256:2c3d4e5f607182932c3d4e5f607182932c3d4e5f607182932c3d4e5f60718293
GOLANG=sha256:3d4e5f60718293a43d4e5f60718293a43d4e5f60718293a43d4e5f60718293a4
BROWSER=sha256:60718293a4b5c6d760718293a4b5c6d760718293a4b5c6d760718293a4b5c6d7
PGVECTOR_DOCKERFILE=.github/pgvector-textsearch/pgvector-textsearch.Dockerfile
BUILT_WORKFLOW=.github/workflows/ci-image-build.yaml
TAR_BUILD=sha256:8293a4b5c6d7e8f98293a4b5c6d7e8f98293a4b5c6d7e8f98293a4b5c6d7e8f9
TAR_BUILD_NEXT=sha256:93a4b5c6d7e8f90a93a4b5c6d7e8f90a93a4b5c6d7e8f90a93a4b5c6d7e8f90a
TAR_DOCKERFILE=.github/tar-build/tar-build.Dockerfile
REGISTRY=ghcr.io/cybermonklabs/legion/ci
# The same package as a job's services: and container: images name it (check-ci-images.sh's
# RUNNER_REGISTRY): the runner logs in before it pulls from a registry host of exactly ghcr.io.
RUNNER_REGISTRY=ghcr.io:443/cybermonklabs/legion/ci


# fixture <name>: a tree that passes — the rows, the pins, and every file of CI's reach, each
# naming a digest the rows hold. Echoes the fixture root. Each case names its own tree: two
# cases sharing a name would share a tree, so a repeated name is refused here rather than
# surfacing as the `ln -s` below failing.
fixture() {
  local root="$work/$1"
  if [ -e "$root" ]; then
    echo "  FAIL: the fixture name '$1' is already taken by an earlier case" >&2
    return 1
  fi
  mkdir -p "$root/.github/scripts" "$root/.github/workflows" "$root/.github/docker" \
    "$root/.github/actions/pull-test-images" \
    "$root/.github/pgvector-textsearch" "$root/.github/tar-build" "$root/.github/ci-tools" \
    "$root/packages/envoy/docker" "$root/packages/envoy/infra/host/heldportwrapper" \
    "$root/packages/envoy/infra/frontdoor-tailscale" \
    "$root/packages/daemon/docker" \
    "$root/packages/envoy/internal/testnats" "$root/packages/envoy/internal/testpg" \
    "$root/packages/envoy/internal/tests3" "$root/packages/envoy-client/test" \
    "$root/packages/envoy/internal/eventstoreimage" \
    "$root/scripts/e2e/lib" "$root/packages/dispatch/e2e" \
    "$root/packages/pi-legion/scripts/skill-scenarios" "$root/packages/envoy/deploy/scripts" \
    "$root/tools/quality/internal/tools" "$root/bazel/images"
  git init -q -b main "$root"
  ln -s "$check_script" "$root/.github/scripts/check-ci-images.sh"
  ln -s "$script_dir/ci_images.py" "$root/.github/scripts/ci_images.py"
  echo "1.3.14" > "$root/.bun-version"
  cat > "$root/.github/ci-images.yaml" <<YAML
registry: $REGISTRY

images:
  - upstream: docker.io/library/nats:2.10
    tag: nats-2.10-0a1b2c3d
    digest: $NATS
  - upstream: docker.io/oven/bun:1.3.14
    tag: bun-1.3.14-1b2c3d4e
    digest: $BUN
  - upstream: docker.io/oven/bun:1.3.14-slim
    tag: bun-1.3.14-slim-2c3d4e5f
    digest: $BUN_SLIM
  - upstream: docker.io/library/golang:1.25.0-alpine
    tag: golang-1.25.0-alpine-3d4e5f60
    digest: $GOLANG
YAML
  cat > "$root/.github/workflows/ci.yaml" <<YAML
name: CI
on: [push]
jobs:
  test:
    runs-on: ubuntu-24.04
    services:
      nats:
        image: $RUNNER_REGISTRY@$NATS
    steps:
      - uses: ./.github/actions/pull-test-images
      - run: docker pull $REGISTRY@$NATS
YAML
  cat > "$root/.github/actions/pull-test-images/action.yml" <<'YAML'
name: Pull the images tests start
description: Pull the images the tests start.
runs:
  using: composite
  steps:
    - shell: bash
      run: |
        image=$(sed -n "s/^const Image = \"\(.*\)\"$/\1/p" "$file")
        docker pull "$image"
YAML
  # A Dockerfile a `built:` row names. Every fixture holds it, because CI's reach names it
  # and the check fails on a reach file that is gone.
  cat > "$root/.github/docker/browser.Dockerfile" <<YAML
FROM $REGISTRY@$NATS
RUN echo the browser host image
YAML
  # The workflow that builds that Dockerfile. Every fixture holds it too: its own text is half
  # of the build recipe rule 10 holds a `built:` row's published image to, so a tree without it
  # is a tree that rule cannot hash a row against.
  cat > "$root/$BUILT_WORKFLOW" <<'YAML'
name: Build CI Image
on: [workflow_dispatch]
jobs:
  build:
    runs-on: ubuntu-24.04
    steps:
      - run: echo the build no fixture runs
YAML
  cat > "$root/$PGVECTOR_DOCKERFILE" <<YAML
FROM $REGISTRY@$NATS
RUN echo the pgvector textsearch image
YAML
  cat > "$root/.github/tar-build/tar-build.Dockerfile" <<YAML
FROM $REGISTRY@$NATS
RUN echo the tar builder packages
YAML
  cat > "$root/.github/ci-tools/ci-tools.Dockerfile" <<YAML
FROM $REGISTRY@$NATS
RUN echo the CI tools
YAML
  cat > "$root/packages/envoy/infra/frontdoor-tailscale/frontdoor-tailscale.Dockerfile" <<YAML
FROM $REGISTRY@$NATS
RUN echo the front-door tailscaled
YAML
  cat > "$root/packages/envoy/docker/Dockerfile" <<YAML
FROM $REGISTRY@$GOLANG AS build
RUN go build ./...
FROM build
YAML
  # The merge window worker's image: a Go build stage on the golang row and a runtime stage.
  cat > "$root/packages/envoy/docker/merge-window.Dockerfile" <<YAML
FROM $REGISTRY@$GOLANG AS build
RUN go build ./...
FROM $REGISTRY@$NATS
YAML
  cat > "$root/packages/envoy/infra/host/heldportwrapper/Dockerfile" <<'YAML'
ARG BASE
FROM ${BASE} AS base
YAML
  cat > "$root/packages/daemon/docker/worker.Dockerfile" <<YAML
ARG GO_VERSION=1.25.0
FROM $REGISTRY@$BUN_SLIM AS plugin
RUN bun install
YAML
  local go_file
  for go_file in packages/envoy/internal/testnats/nats.go packages/envoy/internal/testpg/testpg.go \
    packages/envoy/internal/tests3/seaweedfs.go \
    packages/envoy/internal/eventstoreimage/main.go \
    tools/quality/internal/tools/shellcheck.go tools/quality/internal/tools/sqruff.go; do
    cat > "$root/$go_file" <<YAML
package testimage

const Image = "$REGISTRY@$NATS"
YAML
  done
  cat > "$root/packages/envoy-client/test/nats-server.ts" <<YAML
const NATS_IMAGE = "$REGISTRY@$NATS";
export { NATS_IMAGE };
// The scanner also reads an image literal passed directly to a call.
docker("run", "--rm", "$REGISTRY@$NATS", "-js");
YAML
  cat > "$root/packages/dispatch/e2e/visual-run.sh" <<YAML
#!/bin/sh
docker run --rm --network host --cpus 2 --memory 4g $REGISTRY@$NATS \\
  node node_modules/@playwright/test/cli.js test --project=visual
YAML
  cat > "$root/.github/scripts/dispatch-browser-visual-suite.sh" <<YAML
#!/usr/bin/env bash
export DISPATCH_E2E_PG_IMAGE=$REGISTRY@$NATS
YAML
  # The shape of the real dispatch-e2e-prepare.sh, which CI's reach names: the host legs'
  # Postgres image, pulled by its literal reference.
  cat > "$root/.github/scripts/dispatch-e2e-prepare.sh" <<YAML
#!/usr/bin/env bash
docker pull $REGISTRY@$NATS
YAML
  cat > "$root/packages/pi-legion/scripts/skill-scenarios/rig.sh" <<YAML
#!/usr/bin/env bash
judge_image=$REGISTRY@$NATS
docker run --rm --init "\$judge_image" bash -c 'echo judged'
# The shape IMAGE_FROM covers in the real rig.sh: its NATS server's image, which
# scripts/e2e/lib/nats-image.sh sets.
docker run -d --name rig-nats "\$nats_image" -js >/dev/null
YAML
  cat > "$root/scripts/e2e/stage1-skeleton.sh" <<YAML
#!/usr/bin/env bash
docker run -d --name pg --cpus 2 --memory 2g \\
  -e POSTGRES_DB=legion $REGISTRY@$NATS >/dev/null
YAML
  cat > "$root/packages/envoy/deploy/scripts/compose-2.12.2_test.sh" <<YAML
# shellcheck shell=bash
compose_2_12_image=$REGISTRY@$NATS
container=\$(docker create "\$compose_2_12_image")
YAML
  # The real lib's kind_sandbox_on_kind runs the kind proofs' driver containers on kind_busybox,
  # which the same file assigns.
  cat > "$root/scripts/e2e/lib/kind-sandbox.sh" <<YAML
# shellcheck shell=bash
kind_busybox=$REGISTRY@$NATS
docker run --rm --network kind "\$kind_busybox" true
YAML
  # The shape IMAGE_FROM covers in the real issue-pod-start-kind.sh: its volume removal's image,
  # which scripts/e2e/lib/kind-sandbox.sh sets.
  cat > "$root/scripts/e2e/issue-pod-start-kind.sh" <<YAML
#!/usr/bin/env bash
docker run --rm --cpus 1 --memory 256m "\$kind_busybox" true
YAML
  # The role proof starts its own Postgres and runs its driver on the lib's busybox image.
  cat > "$root/scripts/e2e/role-profile-kind.sh" <<YAML
#!/usr/bin/env bash
pg_image=$REGISTRY@$NATS
docker run -d "\$pg_image" postgres
docker run --rm "\$kind_busybox" true
YAML
  # The upgrade proof starts its own Postgres, and pulls and runs the worker image of the commit
  # under test, which IMAGE_FROM covers.
  cat > "$root/scripts/e2e/automatic-upgrade-kind.sh" <<YAML
#!/usr/bin/env bash
pg_image=$REGISTRY@$NATS
docker run -d "\$pg_image" postgres
docker pull --quiet "\$image"
docker run -d --entrypoint sleep "\$image" infinity
YAML
  # The shape of the real tar-pin.sh: each container's image is a variable the same file assigns
  # a literal reference to.
  cat > "$root/scripts/e2e/tar-pin.sh" <<YAML
#!/usr/bin/env bash
alpine_image=$REGISTRY@$NATS
docker run --rm --cpus 1 --memory 1g "\$alpine_image" true
YAML
  # The boot-recovery script pulls nginx_image from its literal default_image source.
  # Like the other reached scripts, it uses a digest this fixture already holds.
  cat > "$root/scripts/e2e/broker-boot-recovery.sh" <<YAML
#!/usr/bin/env bash
default_image=$REGISTRY@$NATS
nginx_image=\$default_image
docker pull -q "\$nginx_image" >/dev/null
YAML
  # MODULE.bazel, which CI's reach names: one oci.pull, at a digest the rows hold, which the
  # loader below loads.
  cat > "$root/MODULE.bazel" <<YAML
module(name = "fixture")

bazel_dep(name = "rules_oci", version = "2.3.5")

oci = use_extension("@rules_oci//oci:extensions.bzl", "oci")

oci.pull(
    name = "ci_nats",
    digest = "$NATS",
    image = "$REGISTRY",
    platforms = ["linux/amd64"],
)
use_repo(oci, "ci_nats_linux_amd64")
YAML
  # The tag that loader loads its image under: the tag of the row the oci.pull's digest names.
  cat > "$root/bazel/images/tags.bzl" <<YAML
IMAGE_TAGS = {
    "//bazel/images:ci_nats": "$REGISTRY:nats-2.10-0a1b2c3d",
}
YAML
  echo "$root"
}

# stage <root>: adds every file of that tree to its index, which is what the tree mode's sweep
# lists. --force, so that no ignore file of the machine can leave a fixture's file out.
stage() { git -C "$1" add --all --force; }

# run_check <mode> <root>: runs the check in that mode against that tree, staged first, so every
# run reads the tree a checkout holds. Sets `out` and `status`.
run_check() {
  local mode=$1 root=$2
  stage "$root"
  set +e
  out=$("$root/.github/scripts/check-ci-images.sh" "$mode" 2>&1)
  status=$?
  set -e
}

# browser_row <root>: appends the row for the image this repository builds rather than copies,
# the browser image .github/workflows/ci-image-build.yaml pushes. Its tag is the rule a built
# row's tag follows: the Dockerfile's name without the .Dockerfile suffix, then the first eight
# hex characters of the digest.
browser_row() {
  cat >> "$1/.github/ci-images.yaml" <<YAML
  - built: .github/docker/browser.Dockerfile
    tag: browser-60718293
    digest: $BROWSER
YAML
}

# browser_job <root> <digest>: appends a job that runs in a container at that digest, the shape
# every job that can launch WebKit or Firefox takes.
browser_job() {
  cat >> "$1/.github/workflows/ci.yaml" <<YAML
  browser:
    runs-on: ubuntu-24.04
    container:
      image: $RUNNER_REGISTRY@$2
    steps:
      - run: bun test
YAML
}

# tar_row <root> <digest>: appends the tar-build row at that digest, the one row only main builds.
tar_row() {
  cat >> "$1/.github/ci-images.yaml" <<YAML
  - built: $TAR_DOCKERFILE
    tag: tar-build-${2:7:8}
    digest: $2
YAML
}

# recipe <root> [dockerfile]: the sha256 of that tree's build recipe — the
# Dockerfile's own path, every file of the directory it sits in and the build workflow — which is
# what the build stamps into the image it pushes and what rule 10 holds that label to. The rule
# is .github/scripts/ci_images.py's recipe_sha256, the one the check under test reads it with,
# because a second copy of the rule here would be a hash this test demands and no build ever
# writes. The second argument is the row's Dockerfile, .github/docker/browser.Dockerfile where a
# case gives none.
recipe() {
  (cd "$1" && PYTHONDONTWRITEBYTECODE=1 PYTHONPATH=".github/scripts${PYTHONPATH:+:$PYTHONPATH}" \
    DOCKERFILE="${2:-.github/docker/browser.Dockerfile}" \
    WORKFLOW="$BUILT_WORKFLOW" python3 -c '
import os

from ci_images import recipe_sha256

print(recipe_sha256(os.environ["DOCKERFILE"], os.environ["WORKFLOW"]))
')
}

echo "case: the build's prepare step builds the tar-build image on main alone"
# ci_images.py's build_outputs, which .github/workflows/ci-image-build.yaml's prepare job runs,
# refuses the tar-build image on any other ref before the build, so neither a dispatch of
# image-publish.yaml nor one of ci-image-build.yaml pushes or attests it there. A push to main
# reuses the image main built of this recipe, which recipe_tag names, and else the row's image,
# which the build compares with the recipe; a dispatch of main publishes whatever the label says.
root=$(fixture tar-build-outputs)
tar_row "$root" "$TAR_BUILD"
browser_row "$root"
recipe_tag="tar-build-recipe-$(recipe "$root" "$TAR_DOCKERFILE" | cut -c1-12)"
# The stand-in crane answers `crane digest <registry>:<tag>` from TAGS, `<tag>=<digest>` pairs,
# and fails as crane does for a tag the package does not hold; it reaches no network.
mkdir -p "$work/outputs-bin"
cat > "$work/outputs-bin/crane" <<'SH'
#!/usr/bin/env bash
[ "$1" = digest ] || { echo "this test's crane answers digest alone" >&2; exit 2; }
for pair in ${TAGS:-}; do
  if [ "${2##*:}" = "${pair%%=*}" ]; then echo "${pair#*=}"; exit 0; fi
done
echo "Error: fetching manifest $2: MANIFEST_UNKNOWN" >&2
exit 1
SH
chmod +x "$work/outputs-bin/crane"
# build_out <ref> <event> <args>...: runs ci_images.py in this case's tree, as the build's jobs
# do, on that ref and event, setting `out` to what it printed, `err` to its errors and `status`.
build_out() {
  local ref=$1 event=$2
  shift 2
  set +e
  out=$(cd "$root" && PATH="$work/outputs-bin:$PATH" GITHUB_REF=$ref GITHUB_EVENT_NAME=$event \
    python3 .github/scripts/ci_images.py "$@" 2> "$work/build-err")
  status=$?
  set -e
  err=$(< "$work/build-err")
}
build_out refs/heads/feature workflow_dispatch "$TAR_DOCKERFILE" .github/tar-build
check "refuses a branch dispatch" "$(is "$status" 1)"
check "printing no output the build could run on" "$(is "$out" "")"
check "naming main and the run's ref" \
  "$(contains "$err" "is built and attested on refs/heads/main alone, and this run is on refs/heads/feature, so it builds, pushes and attests nothing")"
build_out refs/pull/7/merge pull_request "$TAR_DOCKERFILE" .github/tar-build
check "refuses a pull request's merge ref" "$(is "$status" 1)"
build_out refs/tags/v1 workflow_dispatch "$TAR_DOCKERFILE" .github/tar-build
check "refuses a tag" "$(is "$status" 1)"
build_out refs/heads/main push "$TAR_DOCKERFILE" .github/tar-build
check "a push to main with no image of this recipe reads the row" "$(contains "$out" "^digest=$TAR_BUILD$")"
TAGS="$recipe_tag=$TAR_BUILD_NEXT" build_out refs/heads/main push "$TAR_DOCKERFILE" .github/tar-build
check "and reuses the image main built of this recipe where the package holds one" \
  "$(contains "$out" "^digest=$TAR_BUILD_NEXT$")"
TAGS="$recipe_tag=$TAR_BUILD_NEXT" build_out refs/heads/main workflow_dispatch "$TAR_DOCKERFILE" .github/tar-build
check "a dispatch of main publishes" "$(contains "$out" '^digest=$')"
check "and says so" "$(contains "$err" "a dispatch on refs/heads/main publishes $TAR_DOCKERFILE's image whatever label")"
build_out refs/heads/feature workflow_dispatch .github/docker/browser.Dockerfile .github/docker
check "a branch dispatch still builds the browser image" "$(is "$status" 0)"
check "and reads its row's digest" "$(contains "$out" "^digest=$BROWSER$")"
build_out refs/heads/main push recipe-tag "$TAR_DOCKERFILE" "$TAR_BUILD_NEXT"
check "the image a run on main built takes the recipe tag" "$(is "$out" "$recipe_tag")"
build_out refs/heads/main push recipe-tag "$TAR_DOCKERFILE" "$TAR_BUILD"
check "and the row's own image, which the run reused, takes none" "$(is "$out" "")"

echo "case: rule 4 — a service or container image on the registry host ghcr.io"
# Before it pulls an image whose registry host is exactly ghcr.io, a GitHub-hosted runner logs in
# there with the job's token, a login the public package does not need. A job's services: and
# container: images name the package as ghcr.io:443, which the runner pulls with no login.
root=$(fixture runner-login-service)
sed -i "s|image: $RUNNER_REGISTRY@$NATS|image: $REGISTRY@$NATS|" "$root/.github/workflows/ci.yaml"
run_check tree "$root"
check "a service image on ghcr.io fails" "$(is "$status" 1)"
check "names the service, its line and the login" \
  "$(contains "$out" "ci.yaml:8: the nats service's image names $REGISTRY, and before the runner pulls .* logs in")"
check "and what to write" "$(contains "$out" "Write $RUNNER_REGISTRY@<digest>")"

root=$(fixture runner-login-container)
browser_job "$root" "$BUN"
sed -i "s|image: $RUNNER_REGISTRY@$BUN|image: $REGISTRY@$BUN|" "$root/.github/workflows/ci.yaml"
run_check tree "$root"
check "a container image on ghcr.io fails" "$(is "$status" 1)"
check "names the container" "$(contains "$out" "this job's container image names $REGISTRY, and before the runner pulls")"
check "and nothing of the service, which names ghcr.io:443" "$(is "$(contains "$out" "the nats service's image")" false)"

# A step's own docker pull logs in nowhere, so the package may be named either way there.
root=$(fixture runner-spelling-in-a-step)
sed -i "s|run: docker pull $REGISTRY@$NATS|run: docker pull $RUNNER_REGISTRY@$NATS|" "$root/.github/workflows/ci.yaml"
run_check tree "$root"
check "a step's docker pull naming ghcr.io:443 passes: the runner logs in for no step" "$(is "$status" 0)"

echo "case: rule 9 — every try of a read behind an HTTPS proxy goes through a TLS tunnel"
# urllib's proxy handler rewrites the request object it is handed, so a try that reused the
# object of an earlier try would reach the proxy as a plain request, its bearer token in
# cleartext, and anyone on that path could answer 200 for the package. This case sets
# https_proxy to proxy.py, which answers a CONNECT to ghcr.io:443 with TLS under a certificate
# this case's own CA signs, the one CA SSL_CERT_FILE
# lets the check trust. Inside the tunnel it gives out a token, answers 200 for every manifest
# but the golang row's, and closes that one unanswered, so that HEAD is tried three times.
root=$(fixture proxy)
tls="$work/tls"
mkdir "$tls"
cat > "$tls/openssl.cnf" <<'CNF'
[req]
distinguished_name = name
prompt = no
[name]
CN = check-ci-images.test.sh
[ca]
basicConstraints = critical, CA:TRUE
keyUsage = critical, keyCertSign
subjectKeyIdentifier = hash
[ghcr]
basicConstraints = critical, CA:FALSE
keyUsage = critical, digitalSignature
extendedKeyUsage = serverAuth
subjectAltName = DNS:ghcr.io
subjectKeyIdentifier = hash
authorityKeyIdentifier = keyid
CNF
# openssl writes a line of dashes to stderr on success, so its stderr reaches the log only when
# it fails.
openssl req -x509 -config "$tls/openssl.cnf" -extensions ca -newkey ec \
  -pkeyopt ec_paramgen_curve:prime256v1 -noenc -days 1 -subj '/CN=check-ci-images.test.sh CA' \
  -keyout "$tls/ca.key" -out "$tls/ca.pem" 2> "$tls/openssl.err" \
  || { cat "$tls/openssl.err" >&2; exit 1; }
openssl req -x509 -config "$tls/openssl.cnf" -extensions ghcr -newkey ec \
  -pkeyopt ec_paramgen_curve:prime256v1 -noenc -days 1 -subj /CN=ghcr.io \
  -CA "$tls/ca.pem" -CAkey "$tls/ca.key" -keyout "$tls/ghcr.key" -out "$tls/ghcr.pem" \
  2> "$tls/openssl.err" || { cat "$tls/openssl.err" >&2; exit 1; }
# proxy.py <check> <ca> <cert> <key> <log> <dropped digest>: runs the check's package mode
# with that proxy on an ephemeral port of 127.0.0.1, prints what the check printed and exits
# with its status. The proxy lives in this process, so it ends with the run. It appends to the
# log each line it reads in the clear, and each request line it reads inside a TLS tunnel after
# `tls `.
cat > "$work/proxy.py" <<'PY'
import os
import socket
import ssl
import subprocess
import sys
import threading

check, ca, cert, key, log_path, dropped = sys.argv[1:]
context = ssl.SSLContext(ssl.PROTOCOL_TLS_SERVER)
context.load_cert_chain(cert, key)
server = socket.create_server(("127.0.0.1", 0))
written = threading.Lock()


def log(line):
    with written, open(log_path, "a") as out:
        out.write(line + "\n")


def request_line(stream):
    line = stream.readline().decode("latin-1").rstrip("\r\n")
    while stream.readline() not in (b"\r\n", b"\n", b""):
        pass
    return line


def serve(conn):
    conn.settimeout(10)
    with conn:
        first = request_line(conn.makefile("rb"))
        log(first)
        if not first.startswith("CONNECT "):
            return
        conn.sendall(b"HTTP/1.1 200 Connection established\r\n\r\n")
        if first.split()[1] != "ghcr.io:443":
            # A tunnel to anything but ghcr.io's TLS port carries its request in the clear.
            log(request_line(conn.makefile("rb")))
            return
        with context.wrap_socket(conn, server_side=True) as tls:
            inner = request_line(tls.makefile("rb"))
            log(f"tls {inner}")
            if inner.startswith("GET /token"):
                body = b'{"token":"fixture-token"}'
                head = f"HTTP/1.1 200 OK\r\nContent-Length: {len(body)}\r\nConnection: close\r\n\r\n"
                tls.sendall(head.encode() + body)
            elif dropped not in inner:
                tls.sendall(b"HTTP/1.1 200 OK\r\nContent-Length: 0\r\nConnection: close\r\n\r\n")
            # A close_notify, so the check reads the end of the answer rather than a cut TLS stream.
            try:
                tls.unwrap()
            except OSError:
                pass


def accept():
    while True:
        conn, _ = server.accept()
        threading.Thread(target=serve, args=(conn,), daemon=True).start()


threading.Thread(target=accept, daemon=True).start()
proxy = f"http://127.0.0.1:{server.getsockname()[1]}"
env = {
    name: value
    for name, value in os.environ.items()
    if not name.lower().endswith("_proxy")
    and name != "SSL_CERT_DIR"
}
env.update(https_proxy=proxy, HTTPS_PROXY=proxy, SSL_CERT_FILE=ca)
done = subprocess.run([check, "package"], env=env, capture_output=True, text=True, check=False)
sys.stdout.write(done.stdout + done.stderr)
sys.exit(done.returncode)
PY
stage "$root"
proxy_log="$work/proxy.log"
set +e
out=$(python3 "$work/proxy.py" "$root/.github/scripts/check-ci-images.sh" "$tls/ca.pem" \
  "$tls/ghcr.pem" "$tls/ghcr.key" "$proxy_log" "$GOLANG" 2>&1)
status=$?
set -e
proxied=$(cat "$proxy_log")
check "a HEAD whose every try ghcr.io leaves unanswered is refused" "$(is "$status" 1)"
check "naming the transport error and the tries" \
  "$(contains "$out" "(golang-1.25.0-alpine-3d4e5f60) could not be read: a manifest HEAD ended in a transport error at each of its 3 tries (RemoteDisconnected: Remote end closed connection without response)")"
check "the token was read inside a TLS tunnel" "$(contains "$proxied" '^tls GET /token?')"
check "each of the three tries of that HEAD was read inside a TLS tunnel" \
  "$(is "$(grep -c "^tls HEAD .*$GOLANG" "$proxy_log" || true)" 3)"
# The property and not the whole line: the HTTP version a CONNECT names is the client's own.
check "every line the proxy read in the clear is a CONNECT to ghcr.io:443" \
  "$(is "$(grep -vc -e '^tls ' -e '^CONNECT ghcr\.io:443 ' "$proxy_log" || true)" 0)"
check "no plain HEAD or GET reached the proxy" \
  "$(is "$(contains "$proxied" '^\(HEAD\|GET\) ')" false)"
check "and no line names port 80" "$(is "$(contains "$proxied" ':80\([ /]\|$\)')" false)"

echo "case: FROM scratch, the empty base, which pulls nothing"
# Docker reserves the name scratch for an empty base: a stage FROM it fetches no image, so it is no
# reference. merge-window.Dockerfile starts such a stage, which a build replaces with a named
# context of the stage's name.
root=$(fixture from-scratch)
cat > "$root/packages/envoy/docker/Dockerfile" <<YAML
FROM scratch AS empty
FROM $REGISTRY@$GOLANG AS build
RUN go build ./...
FROM build
YAML
run_check tree "$root"
check "passes" "$(is "$status" 0)"

summary "check-ci-images.sh"
