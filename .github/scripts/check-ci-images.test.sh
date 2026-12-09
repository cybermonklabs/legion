#!/usr/bin/env bash
# Tests that check-ci-images.sh keeps its bearer token inside a TLS tunnel on every retry.
# The proxy serves ghcr.io locally and forwards nothing.
set -euo pipefail
# Every fixture is built inside `root=$(fixture …)`, and bash does not carry errexit into a
# command substitution on its own: without this, a tree that failed to build is used anyway and
# the case reports on whatever is there.
shopt -s inherit_errexit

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
PGVECTOR_DOCKERFILE=.github/pgvector-textsearch/pgvector-textsearch.Dockerfile
BUILT_WORKFLOW=.github/workflows/ci-image-build.yaml
REGISTRY=ghcr.io/cybermonklabs/legion/ci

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
    "$root/.github/pgvector-textsearch" \
    "$root/packages/envoy/docker" "$root/packages/envoy/infra/host/heldportwrapper" \
    "$root/packages/daemon/docker" "$root/packages/daemon/internal/testnats" \
    "$root/packages/daemon/internal/ompsessions" \
    "$root/packages/envoy/internal/testnats" "$root/packages/envoy/internal/testpg" \
    "$root/packages/envoy/internal/tests3" "$root/packages/envoy-client/test" \
    "$root/scripts/e2e/lib" "$root/packages/dispatch/e2e" \
    "$root/packages/pi-legion/scripts/skill-scenarios" "$root/packages/envoy/deploy/scripts" \
    "$root/tools/quality/internal/tools"
  ln -s "$check_script" "$root/.github/scripts/check-ci-images.sh"
  ln -s "$script_dir/workflow_paths.py" "$root/.github/scripts/workflow_paths.py"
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
        image: $REGISTRY@$NATS
    steps:
      - uses: ./.github/actions/pull-test-images
      - run: docker pull $REGISTRY@$NATS
YAML
  # The stale-entry check rejects a fixture that leaves either smoke-job entry unused.
  cat > "$root/.github/workflows/ci-job-envoy-smoke.yaml" <<'YAML'
name: CI job envoy-smoke
on: [workflow_call]
jobs:
  envoy-smoke:
    runs-on: ubuntu-24.04
    steps:
      - run: docker run --rm "$ENVOY_SMOKE_IMAGE" ls
      - uses: ./.github/actions/pull-test-images
        with:
          images: |
            ${{ steps.base-images.outputs.images }}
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
  # CI's reach names this Dockerfile, so the fixture keeps it even without a built image row.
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
  cat > "$root/packages/envoy/docker/Dockerfile" <<YAML
FROM $REGISTRY@$GOLANG AS build
RUN go build ./...
FROM build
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
  for go_file in packages/daemon/internal/testnats/nats.go \
    packages/daemon/internal/ompsessions/searchpath_test.go \
    packages/envoy/internal/testnats/nats.go packages/envoy/internal/testpg/testpg.go \
    packages/envoy/internal/tests3/seaweedfs.go \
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
  # The shape of the real tar-pin.sh: each container's image is a variable the same file assigns
  # a literal reference to.
  cat > "$root/scripts/e2e/tar-pin.sh" <<YAML
#!/usr/bin/env bash
alpine_image=$REGISTRY@$NATS
docker run --rm --cpus 1 --memory 1g "\$alpine_image" true
YAML
  echo "$root"
}

echo "case: rule 9 — every try of a read behind an HTTPS proxy goes through a TLS tunnel"
# urllib's proxy handler rewrites the request object it is handed, so a try that reused the
# object of an earlier try would reach the proxy as a plain request, its bearer token in
# cleartext, and anyone on that path could answer 200 for the package. This case leaves
# CI_IMAGES_MANIFEST_HEAD unset and sets https_proxy to proxy.py, which answers a CONNECT to
# ghcr.io:443 with TLS under a certificate this case's own CA signs, the one CA SSL_CERT_FILE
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
    and name not in ("CI_IMAGES_MANIFEST_HEAD", "SSL_CERT_DIR")
}
env.update(https_proxy=proxy, HTTPS_PROXY=proxy, SSL_CERT_FILE=ca)
done = subprocess.run([check, "package"], env=env, capture_output=True, text=True, check=False)
sys.stdout.write(done.stdout + done.stderr)
sys.exit(done.returncode)
PY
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

summary "check-ci-images.sh"
