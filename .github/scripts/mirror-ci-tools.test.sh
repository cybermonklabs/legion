#!/usr/bin/env bash
# Tests for `mirror-ci-tools.sh`, run against a real ORAS 1.4.0: a row the package holds is held
# and nothing is pushed or prepared; a row it holds under no tag is read back from the package by
# its digest, with the release host down, and ORAS pushes those bytes at its tag; a row it lacks
# is filled by ORAS with the asset's exact bytes, or the member's, under the layer title and media
# type the row gives, and the blob is read back; a fill the package did not keep, an ORAS push the
# registry refuses, an upload location ORAS cannot use and a manifest the registry will not take
# each fail naming the row, and the next run repairs the blob that last one left under no tag; an
# asset, a member or a held blob whose bytes are not the row's fails naming both digests and
# pushes nothing; a blob the package held and no longer holds fails naming the row; an asset
# that does not answer leaves the row cold and the run green; a run whose rows are all held or
# cold prepares no ORAS even with ORAS's own primary and copy both down, a run that needs a push
# and finds no ORAS anywhere refuses that row after the rows before it, and ORAS's own copy is
# filled with the ORAS its primary serves; a HEAD the package redirects to a store reaches it with
# no token, and one it redirects to file:// is refused; a registry base behind a path, a run with
# no push credential, no row or no registry, and a row whose second source this repository reads
# from no service, each stop the run.
#
# NO CASE REACHES THE NETWORK. Each case starts an HTTP origin of its own on 127.0.0.1, at a port
# the kernel picks. It answers the registry API at its root, as ghcr.io does, the registry's token
# service at /token on that same host and port, and the release host under /github, so
# CI_TOOLS_GHCR_BASE is that origin and CI_TOOLS_GITHUB_BASE is that one path of it. The token
# service and the registry share a host and a port because ORAS 1.4.0 refused a token realm at
# another loopback host.
# It speaks as much of the registry API as ORAS 1.4.0 uses for a push: a request that carries no
# usable token is answered 401 with a `WWW-Authenticate: Bearer realm=…,service="ghcr.io",scope=…`
# challenge; the token service answers an anonymous request with the pull token and one with the
# push credential as HTTP Basic with the push token; and it answers a HEAD and a GET of a manifest
# by digest and by tag and of a blob, a POST of an upload with a 202 and its Location, the PUT of
# that upload with `digest=`, which it holds to the bytes, and the PUT of a manifest, which it
# keeps under its tag and its digest.
# The origin's whole state is one directory: `blobs/sha256:<digest>` is what the package holds,
# `manifests/<tag or digest>` is what a reference resolves to, `assets/<path>` is what the release
# host serves, and `flags/<name>` are the answers a case asks the origin for — `blob-head-404` for
# a package whose HEAD of a blob always answers 404, `blob-head-redirect` for one that answers it
# with a 302 to the address the flag's file holds, `store` for an origin that is the store such a
# redirect points at, `absolute-location` for an upload location written as a whole URL and
# `no-query-location` for one written with no query (a path with a query is the default),
# `location-unusable` for one ORAS cannot parse, `upload-500` for a registry that refuses every
# upload and `manifest-put-500` for one that refuses every manifest.
# It appends one line per request to `requests.log`, which is what a case reads to say what the
# run read and wrote. A line records which credential the request carried — `none`,
# `pull-token`, `push-token`, `push-credential` (the Basic credential the token service takes)
# or `other` — and never a credential's value; a request the registry refused for its credential
# ends with `refused`.
#
# THE CREDENTIALS ARE CANARIES. The push credential, the pull token and the push token are
# dummy values no other byte of a case holds. Every curl the run starts and every ORAS call it
# makes records its arguments, and each case that runs the copier reads those arguments, the
# run's whole output, the origin's state — its log, every blob and manifest it stored — and the
# HOME the run had for each of the three values and for the push credential's base64 Basic form,
# and fails on any.
#
# THE ORAS THESE CASES RUN is a real ORAS 1.4.0 the harness takes from PATH (`command -v oras`),
# and the harness fails, rather than skipping, where there is none: CI prepares it before this
# harness through .github/actions/install-mise. The harness packs a two-line wrapper of it into
# the tarball the ORAS row of its fixture manifest names — the wrapper records its arguments and
# runs that ORAS — and the origin serves that tarball as ORAS's release asset, so the copier's own
# preparation runs: it fetches the row, holds it to the digest the harness wrote into the row,
# takes the `oras` executable out of it and runs it. The run's PATH then starts with an `oras` that
# fails and records that it ran, so a copier that reached for an ORAS on PATH fails here.
#
# Each case builds a miniature repository under $work/<case>/repo and symlinks the real script,
# and the fetch helper it sources, into its .github/scripts/, so the script under test is the
# file CI runs: it resolves its root from its own path (`cd "$(dirname "$0")/../.."`), which the
# symlink puts at the fixture root, and it reads the manifest at the default path under that
# root.
#
# THE CURL ON THESE CASES' PATH: the script fetches through .github/scripts/ci-tools.sh, which
# pins `--retry 7 --retry-all-errors` with `--retry-max-time 60`, so the case whose asset does
# not answer would sleep up to a minute. The cases put a curl of their own first on PATH, a
# script that records its arguments and runs the real curl with `--retry-max-time 1` appended
# after the arguments the helper wrote, which curl reads as the last word on that option. It
# bounds the sleep and changes nothing else. A .curlrc cannot do it, because curl reads its
# configuration file before the command line and the helper's own bound would win. A CI runner
# sees neither, so the pinned ladder is what runs there.
#
# Run from anywhere: .github/scripts/mirror-ci-tools.test.sh
# CI runs it in ci.yaml's test job, after .github/actions/install-mise has put ORAS on PATH.
set -euo pipefail
# Every fixture and every digest below is read inside a command substitution, and bash does not
# carry errexit into one on its own: without this, a tree that failed to build is used anyway and
# the case reports on whatever is there.
shopt -s inherit_errexit

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
mirror_script="$script_dir/mirror-ci-tools.sh"
helper_script="$script_dir/ci-tools.sh"

# The real ORAS, which every push of these cases runs. A harness that cannot run one has not
# tested the copier, so it fails here and does not skip.
if ! real_oras=$(command -v oras); then
  echo "FAIL: no oras on PATH; this harness pushes with a real ORAS 1.4.0, which CI prepares through .github/actions/install-mise" >&2
  exit 1
fi
if ! grep -q '^Version: *1\.4\.0$' <<<"$("$real_oras" version 2>&1)"; then
  echo "FAIL: $real_oras is not ORAS 1.4.0, the release this harness's stand-in registry speaks for" >&2
  exit 1
fi

work=$(mktemp -d)
servers=()
trap 'for server in ${servers[@]+"${servers[@]}"}; do kill "$server" 2>/dev/null || true; done; rm -rf "$work"' EXIT

# shellcheck source=.github/scripts/test-lib.sh
source "$script_dir/test-lib.sh"

REGISTRY=ghcr.io/example/fixture/ci
REGISTRY_PATH=example/fixture/ci
ACTOR=fixture-actor
# The canaries, each a fictional value of this harness alone. No other byte of this harness, its
# fixtures or its stand-ins holds any of them.
CANARY_SECRET=canary-push-secret-5fa3c2e1
CANARY_PULL=canary-pull-bearer-7c41e9d0
CANARY_PUSH=canary-push-bearer-2b8d06aa
BASIC=$(printf '%s' "$ACTOR:$CANARY_SECRET" | base64)

runner_temp="$work/runner-temp"
mkdir -p "$runner_temp" "$work/payloads" "$work/bin" "$work/oras-build"

real_curl=$(command -v curl)
curl_arguments="$work/curl-arguments"
oras_arguments="$work/oras-arguments"
path_oras_ran="$work/path-oras-ran"
forwarding_curl="$work/forwarding-curl"
write_fault="$work/write-fault"
cat > "$work/bin/curl" <<SH
#!/usr/bin/env bash
printf '%s\n' "\$@" >> "$curl_arguments"
fail_write=false
if [ -e "$write_fault" ]; then
  for argument in "\$@"; do
    case \$argument in
      */github/example/whole/releases/download/*) fail_write=true ;;
    esac
  done
fi
if [ "\$fail_write" = true ]; then
  output_next=false
  for argument in "\$@"; do
    if [ "\$output_next" = true ]; then ln -s /dev/full "\$argument"; break; fi
    [ "\$argument" != -o ] || output_next=true
  done
fi
forward=()
if [ -e "$forwarding_curl" ]; then
  for argument in "\$@"; do
    case \$argument in
      --location | -[!-]*L*)
        forward=(--location-trusted)
        break
        ;;
    esac
  done
fi
if [ "\$fail_write" = true ]; then
  status=0
  "$real_curl" "\$@" --retry-max-time 1 \${forward[@]+"\${forward[@]}"} || status=\$?
  printf '%s\n' "\$status" > "$write_fault"
  exit "\$status"
fi
exec "$real_curl" "\$@" --retry-max-time 1 \${forward[@]+"\${forward[@]}"}
SH
chmod 0755 "$work/bin/curl"
# The ORAS a copier that read PATH would find: it records that it ran and fails.
cat > "$work/bin/oras" <<SH
#!/usr/bin/env bash
printf 'an oras on PATH ran\n' >> "$path_oras_ran"
exit 1
SH
chmod 0755 "$work/bin/oras"
# The ORAS the fixture's ORAS row serves: a wrapper that records its arguments and runs the real
# one, packed at the tarball's root, where ORAS's release tarball holds its executable.
cat > "$work/oras-build/oras" <<SH
#!/usr/bin/env bash
{ printf '%s\n' "\$@"; printf '%s\n' '--- the end of an oras call'; } >> "$oras_arguments"
exec "$real_oras" "\$@"
SH
chmod 0755 "$work/oras-build/oras"
tar -czf "$work/payloads/oras.tar.gz" -C "$work/oras-build" oras

# digest_of <file>: the sha256 the manifest writes bare.
digest_of() { sha256sum -- "$1" | awk '{ print $1 }'; }

# The payloads. The `whole` row pushes its asset as it stands, and the `inner` row pushes the
# member its archive holds, so the archive's own digest is one no row names.
printf 'the bytes a release asset would hold\n' > "$work/payloads/whole.tar.gz"
mkdir -p "$work/inner-build"
printf 'the binary inside a release tarball\n' > "$work/inner-build/inner"
tar -czf "$work/payloads/inner.tar.gz" -C "$work/inner-build" ./inner
cp "$work/payloads/whole.tar.gz" "$work/payloads/other.tar.gz"
printf 'X' | dd of="$work/payloads/other.tar.gz" bs=1 seek=0 conv=notrunc status=none
printf 'X' | dd of="$work/inner-build/inner" bs=1 seek=0 conv=notrunc status=none
tar -czf "$work/payloads/inner.changed.tar.gz" -C "$work/inner-build" ./inner
printf 'the binary inside a release tarball\n' > "$work/inner-build/inner"

WHOLE=$(digest_of "$work/payloads/whole.tar.gz")
INNER=$(digest_of "$work/inner-build/inner")
OTHER=$(digest_of "$work/payloads/other.tar.gz")
ORAS=$(digest_of "$work/payloads/oras.tar.gz")
INNER_CHANGED=$(tar -xzOf "$work/payloads/inner.changed.tar.gz" ./inner | sha256sum | awk '{ print $1 }')
# The ORAS row this machine's copier prepares, as the copier chooses it.
case "$(uname -m)" in
  x86_64) ORAS_ROW=oras ORAS_BUILD=linux_amd64 ;;
  aarch64 | arm64) ORAS_ROW=oras-aarch64 ORAS_BUILD=linux_arm64 ;;
  *)
    echo "FAIL: the copier prepares ORAS on x86_64 and aarch64 alone, and this is $(uname -m)" >&2
    exit 1
    ;;
esac
WHOLE_TAG="tool-whole-1.0.0-${WHOLE:0:8}"
INNER_TAG="tool-inner-2.0.0-${INNER:0:8}"
ORAS_TAG="tool-$ORAS_ROW-1.4.0-${ORAS:0:8}"
# The URLs the fixture rows name, written once, and the path the origin serves each asset at: the
# URL with the host the CI_TOOLS_GITHUB_BASE seam stands in for taken off its front.
WHOLE_URL=https://github.com/example/whole/releases/download/v1.0.0/whole.tar.gz
INNER_URL=https://github.com/example/inner/releases/download/v2.0.0/inner.tar.gz
ORAS_URL=https://github.com/example/oras/releases/download/v1.4.0/oras_1.4.0_$ORAS_BUILD.tar.gz
WHOLE_ASSET=${WHOLE_URL#https://github.com/}
INNER_ASSET=${INNER_URL#https://github.com/}
ORAS_ASSET=${ORAS_URL#https://github.com/}
WHOLE_SIZE=$(wc -c < "$work/payloads/whole.tar.gz")
INNER_SIZE=$(wc -c < "$work/inner-build/inner")
ARCHIVE_LAYER=application/vnd.oci.image.layer.v1.tar+gzip
MEMBER_LAYER=application/octet-stream

# The origin: the registry API and its token service at the root and the release host under
# /github, with every request appended to requests.log. Its whole state is the directory it is
# given, so a case says what the package holds by writing a file, and reads what the run did by
# reading that log. The three credentials reach it in its environment, not its arguments.
cat > "$work/origin.py" <<'PY'
import hashlib
import http.server
import json
import os
import re
import sys
import threading
import urllib.parse

state, portfile = sys.argv[1], sys.argv[2]
log = os.path.join(state, "requests.log")
lock = threading.Lock()
PULL = os.environ["ORIGIN_PULL_TOKEN"]
PUSH = os.environ["ORIGIN_PUSH_TOKEN"]
BASIC = os.environ["ORIGIN_BASIC"]

UPLOADS = re.compile(r"^/v2/(?P<repository>.+)/blobs/uploads/$")
UPLOAD = re.compile(r"^/v2/(?P<repository>.+)/blobs/uploads/(?P<handle>[^/]+)$")
BLOB = re.compile(r"^/v2/(?P<repository>.+)/blobs/(?P<digest>sha256:[0-9a-f]{64})$")
MANIFEST = re.compile(r"^/v2/(?P<repository>.+)/manifests/(?P<ref>[^/]+)$")
ASSET = re.compile(r"^/github/(?P<rest>.+)$")
MANIFEST_TYPE = "application/vnd.oci.image.manifest.v1+json"


def flag(name):
    return os.path.exists(os.path.join(state, "flags", name))


class Handler(http.server.BaseHTTPRequestHandler):
    def record(self, line):
        with lock, open(log, "a") as handle:
            handle.write(line + "\n")

    def carried(self):
        """Which credential the request carried, by name: a line records this and never a value."""
        auth = self.headers.get("Authorization")
        if auth is None:
            return "none"
        return {
            "Bearer " + PULL: "pull-token",
            "Bearer " + PUSH: "push-token",
            "Basic " + BASIC: "push-credential",
        }.get(auth, "other")

    def answer(self, status, body=b"", headers=(), head=False):
        self.send_response(status)
        for name, value in headers:
            self.send_header(name, value)
        self.send_header("Content-Length", str(len(body)))
        self.end_headers()
        if body and not head:
            self.wfile.write(body)

    def admitted(self, method, kind, what, repository, write, head=False):
        """Whether the request carries a token that may do this, as the registry judges it: a read
        takes either token and a write the push token alone. One that does not is recorded and
        answered 401 with the challenge ORAS reads its token service from."""
        carried = self.carried()
        if carried == "push-token" or (not write and carried == "pull-token"):
            return True
        self.record(f"{method} {kind} {what} {carried} refused")
        actions = "pull,push" if write else "pull"
        challenge = (f'Bearer realm="http://{self.headers.get("Host")}/token",service="ghcr.io",'
                     f'scope="repository:{repository}:{actions}"')
        self.answer(401, b'{"errors":[{"code":"UNAUTHORIZED"}]}',
                    (("WWW-Authenticate", challenge), ("Content-Type", "application/json")), head)
        return False

    def read_body(self):
        length = int(self.headers.get("Content-Length") or 0)
        return self.rfile.read(length) if length else b""

    def do_GET(self):
        self.read(head=False)

    def do_HEAD(self):
        self.read(head=True)

    def read(self, head):
        method = "HEAD" if head else "GET"
        path, _, query = self.path.partition("?")
        if head and flag("store"):
            self.record(f"HEAD store {path} {self.carried()}")
            blob = BLOB.match(path)
            file = os.path.join(state, "blobs", blob.group("digest")) if blob else ""
            if not file or not os.path.isfile(file):
                self.answer(404, head=True)
                return
            self.answer(200, b"x" * os.path.getsize(file), head=True)
            return
        if path == "/token":
            scope = urllib.parse.parse_qs(query).get("scope", [""])[0]
            carried = self.carried()
            self.record(f"{method} token {scope} {carried}")
            token = {"none": PULL, "push-credential": PUSH}.get(carried)
            if token is None:
                self.answer(401, b"no such credential\n")
                return
            self.answer(200, json.dumps({"token": token, "access_token": token}).encode(),
                        (("Content-Type", "application/json"),))
            return
        asset = ASSET.match(path)
        if asset:
            self.record(f"{method} asset /{asset.group('rest')} {self.carried()}")
            file = os.path.join(state, "assets", asset.group("rest"))
            if not os.path.isfile(file):
                self.answer(404, b"no such asset\n", (), head)
                return
            with open(file, "rb") as handle:
                self.answer(200, handle.read(), (), head)
            return
        for pattern, kind in ((BLOB, "blob"), (MANIFEST, "manifest")):
            match = pattern.match(path)
            if not match:
                continue
            what = match.group("digest") if kind == "blob" else match.group("ref")
            if not self.admitted(method, kind, what, match.group("repository"), False, head):
                return
            self.record(f"{method} {kind} {what} {self.carried()}")
            redirect = os.path.join(state, "flags", "blob-head-redirect")
            if kind == "blob" and head and os.path.isfile(redirect):
                with open(redirect) as handle:
                    self.answer(302, b"", (("Location", handle.read().strip()),), head)
                return
            file = os.path.join(state, "blobs" if kind == "blob" else "manifests", what)
            if (kind == "blob" and head and flag("blob-head-404")) or not os.path.isfile(file):
                self.answer(404, b'{"errors":[{"code":"NOT_FOUND"}]}', (), head)
                return
            with open(file, "rb") as handle:
                body = handle.read()
            headers = [("Docker-Content-Digest", "sha256:" + hashlib.sha256(body).hexdigest()),
                       ("Content-Type", MANIFEST_TYPE if kind == "manifest" else "application/octet-stream")]
            self.answer(200, body, headers, head)
            return
        self.record(f"{method} {path} {self.carried()}")
        self.answer(404, b"no such path\n", (), head)

    def do_POST(self):
        path, _, _ = self.path.partition("?")
        self.read_body()
        uploads = UPLOADS.match(path)
        if not uploads:
            self.record(f"POST {path} {self.carried()}")
            self.answer(404, b"no such path\n")
            return
        if not self.admitted("POST", "upload", "-", uploads.group("repository"), True):
            return
        self.record(f"POST upload {self.carried()}")
        if flag("upload-500"):
            self.answer(500, b"this registry takes no upload\n")
            return
        location = f"/v2/{uploads.group('repository')}/blobs/uploads/fixture-upload"
        if not flag("no-query-location"):
            location += "?_state=fixture-state"
        if flag("absolute-location"):
            location = f"http://{self.headers.get('Host')}{location}"
        if flag("location-unusable"):
            location = "http://[::1:not-a-host/v2/"
        self.answer(202, b"", (("Location", location), ("Range", "0-0")))

    def do_PUT(self):
        path, _, query = self.path.partition("?")
        body = self.read_body()
        upload = UPLOAD.match(path)
        if upload:
            if not self.admitted("PUT", "blob", "-", upload.group("repository"), True):
                return
            fields = urllib.parse.parse_qs(query)
            claimed = fields.get("digest", [""])[0]
            read = "sha256:" + hashlib.sha256(body).hexdigest()
            upload_state = fields.get("_state", ["none"])[0]
            if claimed != read:
                self.record(f"PUT blob {read} {self.carried()} state={upload_state} claimed {claimed}")
                self.answer(400, b"the digest and the bytes disagree\n")
                return
            with lock, open(os.path.join(state, "blobs", read), "wb") as handle:
                handle.write(body)
            self.record(f"PUT blob {read} {self.carried()} state={upload_state}")
            self.answer(201, b"", (("Docker-Content-Digest", read),))
            return
        manifest = MANIFEST.match(path)
        if manifest:
            ref = manifest.group("ref")
            if not self.admitted("PUT", "manifest", ref, manifest.group("repository"), True):
                return
            self.record(f"PUT manifest {ref} {self.carried()}")
            if flag("manifest-put-500"):
                self.answer(500, b"this registry takes no manifest\n")
                return
            digest = "sha256:" + hashlib.sha256(body).hexdigest()
            with lock:
                for name in {ref, digest}:
                    with open(os.path.join(state, "manifests", name), "wb") as handle:
                        handle.write(body)
            self.answer(201, b"", (("Docker-Content-Digest", digest),))
            return
        self.record(f"PUT {path} {self.carried()}")
        self.answer(404, b"no such path\n")

    def log_message(self, *args):
        pass


http.server.ThreadingHTTPServer.allow_reuse_address = True
with http.server.ThreadingHTTPServer(("127.0.0.1", 0), Handler) as server:
    with open(portfile, "w") as handle:
        handle.write(str(server.server_address[1]))
    server.serve_forever()
PY

# row <name>: that row of the fixture manifest. The `whole` row pushes its archive as it stands,
# the `inner` row pushes the member of its archive, `oras` is this machine's ORAS row, whose
# tarball is the wrapper above, the `packaged` row is an npm row, which needs no copy at all, and
# the `odd` row names a second source this repository reads from no service.
row() {
  case "$1" in
    whole)
      cat <<YAML
  - name: whole
    version: 1.0.0
    digest: $WHOLE
    digest_of: the fixture's release tarball, whole
    primary_source: github-release
    primary: $WHOLE_URL
    second_source: ghcr-mirror
    max_time: 7
    mirror_from: $WHOLE_URL
    mirror_member: ""
YAML
      ;;
    inner)
      cat <<YAML
  - name: inner
    version: 2.0.0
    digest: $INNER
    digest_of: the binary inside the fixture's release tarball
    primary_source: github-release
    primary: ""
    second_source: ghcr-mirror
    max_time: 7
    mirror_from: $INNER_URL
    mirror_member: ./inner
YAML
      ;;
    oras)
      cat <<YAML
  - name: $ORAS_ROW
    version: 1.4.0
    digest: $ORAS
    digest_of: the fixture's ORAS tarball, whole
    primary_source: github-release
    primary: $ORAS_URL
    primary_digest: ""
    primary_digest_of: ""
    primary_member: ""
    second_source: ghcr-mirror
    max_time: 7
    mirror_from: $ORAS_URL
    mirror_member: ""
YAML
      ;;
    packaged)
      cat <<YAML
  - name: packaged
    version: 3.0.0
    digest: $WHOLE
    digest_of: the binary the npm package holds
    primary: ""
    second_source: npm
    max_time: 7
    npm_package: "@fixture/packaged"
    npm_member: package/bin/packaged
YAML
      ;;
    odd)
      cat <<YAML
  - name: odd
    version: 4.0.0
    digest: $WHOLE
    digest_of: the fixture's release tarball, whole
    primary: ""
    second_source: s3
    max_time: 7
YAML
      ;;
    *)
      echo "  FAIL: this test has no row named '$1'" >&2
      return 1
      ;;
  esac
}

# fixture <case> <row…>: this case's miniature repository and its origin, with the release host
# serving every named row's asset and the package holding nothing. Sets `root`, `state`, `log`,
# `home` and `base`. Each case names its own fixture: two cases sharing a name would share a tree
# and an origin, so a repeated name is refused here rather than surfacing as the `ln -s` below
# failing.
fixture() {
  local name=$1 waited=0 which
  shift
  root="$work/$name/repo"
  state="$work/$name/state"
  home="$work/$name/home"
  log="$state/requests.log"
  if [ -e "$work/$name" ]; then
    echo "  FAIL: the fixture name '$name' is already taken by an earlier case" >&2
    return 1
  fi
  mkdir -p "$root/.github/scripts" "$state/blobs" "$state/manifests" "$state/flags" "$home" \
    "$state/assets/$(dirname "$WHOLE_ASSET")" "$state/assets/$(dirname "$INNER_ASSET")" \
    "$state/assets/$(dirname "$ORAS_ASSET")"
  ln -s "$mirror_script" "$root/.github/scripts/mirror-ci-tools.sh"
  ln -s "$helper_script" "$root/.github/scripts/ci-tools.sh"
  : > "$log"
  printf 'registry: %s\n\ntools:\n' "$REGISTRY" > "$root/.github/ci-tools.yaml"
  for which in "$@"; do
    row "$which" >> "$root/.github/ci-tools.yaml"
    case "$which" in
      whole) cp "$work/payloads/whole.tar.gz" "$state/assets/$WHOLE_ASSET" ;;
      inner) cp "$work/payloads/inner.tar.gz" "$state/assets/$INNER_ASSET" ;;
      oras) cp "$work/payloads/oras.tar.gz" "$state/assets/$ORAS_ASSET" ;;
    esac
  done
  ORIGIN_PULL_TOKEN=$CANARY_PULL ORIGIN_PUSH_TOKEN=$CANARY_PUSH ORIGIN_BASIC=$BASIC \
    python3 "$work/origin.py" "$state" "$work/$name/port" &
  servers+=("$!")
  while [ ! -s "$work/$name/port" ]; do
    if [ "$waited" -gt 100 ]; then
      echo "  FAIL: the origin of '$name' did not write its port" >&2
      return 1
    fi
    sleep 0.1
    waited=$((waited + 1))
  done
  base="http://127.0.0.1:$(cat "$work/$name/port")"
}

# hold <row>: the package holds that row's blob under its tag, as a run before this one left it.
hold() {
  case "$1" in
    whole) cp "$work/payloads/whole.tar.gz" "$state/blobs/sha256:$WHOLE" && printf 'a manifest\n' > "$state/manifests/$WHOLE_TAG" ;;
    inner) cp "$work/inner-build/inner" "$state/blobs/sha256:$INNER" && printf 'a manifest\n' > "$state/manifests/$INNER_TAG" ;;
    oras) cp "$work/payloads/oras.tar.gz" "$state/blobs/sha256:$ORAS" && printf 'a manifest\n' > "$state/manifests/$ORAS_TAG" ;;
  esac
}

# run_mirror [environment assignment…]: the script under test against this case's tree and
# origin. Sets `out` to the combined output and `status` to the exit code. Not a subshell, so
# both survive the call. The push credential reaches the run through `export`, a builtin, so no
# process of this harness holds it in its arguments either. It sets CI_TOOLS_REDIRECT_HTTP=1,
# which lets the helper follow a redirect to this file's http store and which no workflow sets,
# as .github/scripts/ci-tools.test.sh explains.
run_mirror() {
  set +e
  : > "$curl_arguments"
  : > "$oras_arguments"
  : > "$path_oras_ran"
  out=$(
    unset DOCKER_CONFIG
    export CI_TOOLS_GHCR_BASE="$base" CI_TOOLS_GITHUB_BASE="$base/github" CI_TOOLS_REDIRECT_HTTP=1 \
      GITHUB_ACTOR="$ACTOR" GITHUB_TOKEN="$CANARY_SECRET" HOME="$home" PATH="$work/bin:$PATH" \
      RUNNER_TEMP="$runner_temp"
    exec env "$@" "$root/.github/scripts/mirror-ci-tools.sh" 2>&1
  )
  status=$?
  set -e
  check "no credential is in any argument, output, stored byte or HOME" "$(no_canary)"
}

# requests <kind>: the lines of this case's log that start with that word, joined by spaces, so a
# case states the order of what the run read and wrote as one string.
requests() { grep "^$1" "$log" | tr '\n' ' ' || true; }

# reads_with <credential>: the reads of the package that carried that credential, in order.
reads_with() { grep -E "^(HEAD|GET) (blob|manifest) [^ ]+ $1$" "$log" | tr '\n' ' ' || true; }

# writes_by_push_token: whether every write the registry took carried the push token, and at
# least one did.
writes_by_push_token() {
  local taken
  taken=$(grep -E '^(POST|PUT) ' "$log" | grep -v ' refused$' || true)
  [ -n "$taken" ] && ! grep -qv ' push-token\( \|$\)' <<<"$taken" && echo true || echo false
}

# oras_calls: how many times the ORAS the copier prepared ran.
oras_calls() { grep -c -- '^--- the end of an oras call$' "$oras_arguments" || true; }

# stored <digest>: the sha256 of the blob the package stores at that digest, or `nothing`.
stored() {
  [ -f "$state/blobs/sha256:$1" ] && digest_of "$state/blobs/sha256:$1" || echo nothing
}

# layer_of <tag>: the digest, size, media type and title of each layer the manifest at that tag
# names, or `nothing` where the tag resolves to nothing.
layer_of() {
  [ -f "$state/manifests/$1" ] || {
    echo nothing
    return 0
  }
  python3 - "$state/manifests/$1" <<'PY'
import json
import sys

with open(sys.argv[1]) as handle:
    layers = json.load(handle)["layers"]
for layer in layers:
    title = layer.get("annotations", {}).get("org.opencontainers.image.title", "")
    print(layer["digest"], layer["size"], layer["mediaType"], title)
PY
}

# no_canary: whether no canary, nor the push credential's Basic form, is in any argument a curl
# or an ORAS of the run was handed, in the run's output, in anything the origin stored or logged,
# or in the run's HOME.
no_canary() {
  local scan_status=0
  grep -rF -e "$CANARY_SECRET" -e "$CANARY_PULL" -e "$CANARY_PUSH" -e "$BASIC" \
    -- "$curl_arguments" "$oras_arguments" "$state" "$home" > /dev/null || scan_status=$?
  if [ "$scan_status" -ne 1 ]; then
    echo false
    return 0
  fi
  scan_status=0
  grep -F -e "$CANARY_SECRET" -e "$CANARY_PULL" -e "$CANARY_PUSH" -e "$BASIC" \
    <<<"$out" > /dev/null || scan_status=$?
  [ "$scan_status" -eq 1 ] && echo true || echo false
}

no_oras_from_path() { [ -s "$path_oras_ran" ] && echo false || echo true; }

temporary_files() { find "$runner_temp" -mindepth 1 | sort; }

echo "case: a row the package holds"
fixture holds-the-row whole
hold whole
run_mirror
check "exits 0" "$(is "$status" 0)"
check "holds the row" "$(contains "$out" "^held whole sha256:$WHOLE ($WHOLE_TAG)$")"
check "counts it" "$(contains "$out" '^1 ghcr-mirror row(s) held, 0 filled, 0 cold, and 0 row(s) that need no copy$')"
check "asked for the anonymous pull token an install asks for" \
  "$(is "$(requests 'GET token')" "GET token repository:$REGISTRY_PATH:pull none ")"
check "read the blob and the tag with it" \
  "$(is "$(requests HEAD)" "HEAD blob sha256:$WHOLE pull-token HEAD manifest $WHOLE_TAG pull-token ")"
check "pushed nothing" "$(is "$(requests PUT)$(requests POST)" "")"
check "read no release asset" "$(is "$(requests 'GET asset')" "")"
check "and prepared no ORAS" "$(is "$(oras_calls)" 0)"
check "and ran none from PATH" "$(no_oras_from_path)"
check "and left no temporary file" "$(is "$(temporary_files)" "")"

echo "case: a row the package holds under no tag, with the release host down"
# An untagged blob is a package version nothing names, and a retention policy may take it, so
# the tag is pushed again. The bytes are the package's own, read back by their digest and held
# to the row, so the release host, which holds nothing here, is never asked for this row, and
# ORAS itself comes from its copy, since its primary is on that host too.
fixture tag-repair whole oras
hold oras
cp "$work/payloads/whole.tar.gz" "$state/blobs/sha256:$WHOLE"
rm -- "$state/assets/$WHOLE_ASSET" "$state/assets/$ORAS_ASSET"
run_mirror
check "exits 0" "$(is "$status" 0)"
check "holds the row" "$(contains "$out" "^held whole sha256:$WHOLE ($WHOLE_TAG)$")"
check "counts it, and the ORAS row it holds too" \
  "$(contains "$out" '^2 ghcr-mirror row(s) held, 0 filled, 0 cold, and 0 row(s) that need no copy$')"
check "read the blob back from the package by its digest, with the pull token" \
  "$(is "$(grep -c "^GET blob sha256:$WHOLE pull-token$" "$log" || true)" 1)"
check "and held it to the row" \
  "$(contains "$out" "^ci-tools: whole: ghcr-mirror served the bytes, sha256 $WHOLE$")"
check "and asked the release host nothing for the row" "$(is "$(requests "GET asset /$WHOLE_ASSET")" "")"
check "ORAS came from its copy" \
  "$(contains "$out" "^ci-tools: $ORAS_ROW: ghcr-mirror served the bytes, sha256 $ORAS$")"
check "and ran once, from no PATH" "$(is "$(oras_calls) $(no_oras_from_path)" "1 true")"
check "the tag now names the blob the package held, under its title and media type" \
  "$(is "$(layer_of "$WHOLE_TAG")" "sha256:$WHOLE $WHOLE_SIZE $ARCHIVE_LAYER whole.tar.gz")"
check "and that blob is still the row's bytes" "$(is "$(stored "$WHOLE")" "$WHOLE")"
check "ORAS minted its push token with the push credential" \
  "$(is "$(grep -c "^GET token repository:$REGISTRY_PATH:pull,push push-credential$" "$log" || true)" 1)"
check "and every write the registry took carried that token" "$(writes_by_push_token)"
check "and left no temporary file" "$(is "$(temporary_files)" "")"

echo "case: a row the package lacks"
# A Docker login in the run's HOME, for this very registry and with another credential, which
# the push must not inherit: the token service answers it as `other`.
fixture fills-the-row whole oras
hold oras
mkdir -p "$home/.docker"
printf '{"auths":{"%s":{"auth":"%s"}}}\n' "${base#http://}" "$(printf 'docker-login:another-secret' | base64)" \
  > "$home/.docker/config.json"
run_mirror
check "exits 0" "$(is "$status" 0)"
check "fills the row" "$(contains "$out" "^filled whole sha256:$WHOLE ($WHOLE_TAG)$")"
check "counts it" "$(contains "$out" '^1 ghcr-mirror row(s) held, 1 filled, 0 cold, and 0 row(s) that need no copy$')"
check "read the release asset" "$(is "$(requests "GET asset /$WHOLE_ASSET")" "GET asset /$WHOLE_ASSET none ")"
check "ORAS came from its primary" \
  "$(contains "$out" "^ci-tools: $ORAS_ROW: github-release served the bytes, sha256 $ORAS$")"
check "and ran once, from no PATH" "$(is "$(oras_calls) $(no_oras_from_path)" "1 true")"
check "the package now holds the archive's exact bytes under the row's digest" \
  "$(is "$(stored "$WHOLE")" "$WHOLE")"
check "and the tag names them as the one layer, with the archive media type and the asset's name" \
  "$(is "$(layer_of "$WHOLE_TAG")" "sha256:$WHOLE $WHOLE_SIZE $ARCHIVE_LAYER whole.tar.gz")"
check "the layer went to the upload location the registry wrote as a path with a query" \
  "$(is "$(requests "PUT blob sha256:$WHOLE")" "PUT blob sha256:$WHOLE push-token state=fixture-state ")"
check "the run read the blob and the tag, then the blob back after the push, then the ORAS row, all with the pull token" \
  "$(is "$(reads_with pull-token)" "HEAD blob sha256:$WHOLE pull-token HEAD manifest $WHOLE_TAG pull-token HEAD blob sha256:$WHOLE pull-token HEAD blob sha256:$ORAS pull-token HEAD manifest $ORAS_TAG pull-token ")"
check "ORAS minted its push token with the push credential" \
  "$(is "$(grep -c "^GET token repository:$REGISTRY_PATH:pull,push push-credential$" "$log" || true)" 1)"
check "and no request carried the Docker login" "$(is "$(grep -c ' other\( refused\)\?$' "$log" || true)" 0)"
check "every write the registry took carried the push token" "$(writes_by_push_token)"
check "and left no temporary file" "$(is "$(temporary_files)" "")"

echo "case: a fill the package did not keep"
fixture fill-does-not-land whole oras
hold oras
: > "$state/flags/blob-head-404"
run_mirror
check "fails" "$(is "$status" 1)"
check "names the row, the push and the read that answered" \
  "$(contains "$out" "::error file=.github/ci-tools.yaml::whole: this run pushed the copy at ${base#http://}/$REGISTRY_PATH:$WHOLE_TAG, and a HEAD of $base/v2/$REGISTRY_PATH/blobs/sha256:$WHOLE then answered 404")"
check "says it is a defect of the fill" "$(contains "$out" 'this is a defect of the fill and not an outage')"
check "says nothing was filled" "$(is "$(contains "$out" '^filled ')" false)"

echo "case: an asset that serves bytes of another digest"
# No ORAS row is in this manifest, so a run that prepared one would fail for that instead.
fixture asset-changed whole
cp "$work/payloads/other.tar.gz" "$state/assets/$WHOLE_ASSET"
run_mirror
check "fails" "$(is "$status" 1)"
# The digest check is .github/scripts/ci-tools.sh's, the one every install of this copy runs,
# so the refusal naming both digests is that file's and the URL that served the bytes is this
# script's.
check "the helper names the row and both digests" \
  "$(contains "$out" "::error::ci-tools: whole: the bytes from github-release are not the pinned ones (pinned sha256 $WHOLE, read sha256 $OTHER) — refusing")"
check "and this script names the URL that served them" \
  "$(contains "$out" "::error file=.github/ci-tools.yaml::whole: $WHOLE_URL served those bytes")"
check "says nothing is pushed" "$(contains "$out" 'so nothing is pushed')"
check "and pushes nothing" "$(is "$(requests PUT)$(requests POST)" "")"
check "and prepared no ORAS" "$(is "$(oras_calls)" 0)"

echo "case: a member whose bytes are not the ones the row pins"
fixture member-changed inner
cp "$work/payloads/inner.changed.tar.gz" "$state/assets/$INNER_ASSET"
run_mirror
check "fails" "$(is "$status" 1)"
check "the helper names the row and both digests" \
  "$(contains "$out" "::error::ci-tools: inner: the bytes from github-release are not the pinned ones (pinned sha256 $INNER, read sha256 $INNER_CHANGED) — refusing")"
check "and pushes nothing" "$(is "$(requests PUT)$(requests POST)" "")"
check "and prepared no ORAS" "$(is "$(oras_calls)" 0)"

echo "case: a blob the package holds under no tag whose bytes are not the row's"
# The blob a tag repair would push is read back and held to the row first, so bytes the package
# holds under the row's digest and that are not the row's are refused before any push.
fixture tag-repair-bad-bytes whole oras
hold oras
cp "$work/payloads/other.tar.gz" "$state/blobs/sha256:$WHOLE"
run_mirror
check "fails" "$(is "$status" 1)"
check "the helper names the copy and both digests" \
  "$(contains "$out" "::error::ci-tools: whole: the bytes from ghcr-mirror are not the pinned ones (pinned sha256 $WHOLE, read sha256 $OTHER) — refusing")"
check "and this script repairs no tag" \
  "$(contains "$out" "::error file=.github/ci-tools.yaml::whole: the package answered 200 for the blob sha256:$WHOLE under no tag, and this run could not read that blob back as the bytes this row pins")"
check "and pushes nothing" "$(is "$(requests PUT)$(requests POST)" "")"
check "and prepared no ORAS" "$(is "$(oras_calls)" 0)"
check "and asked the release host nothing for the row" "$(is "$(requests "GET asset /$WHOLE_ASSET")" "")"

echo "case: a blob the package held and no longer holds"
# The tag resolves and the blob is gone, which is the garbage collection that tag exists to stop.
# A run that filled it again would hide it.
fixture blob-collected whole
printf 'a manifest\n' > "$state/manifests/$WHOLE_TAG"
run_mirror
check "fails" "$(is "$status" 1)"
check "names the row and both reads" \
  "$(contains "$out" "::error file=.github/ci-tools.yaml::whole: the package resolves $WHOLE_TAG and holds no blob sha256:$WHOLE")"
check "says what that is" "$(contains "$out" 'That is the garbage collection the tag exists to stop')"
check "read no release asset" "$(is "$(requests 'GET asset')" "")"
check "and pushes nothing" "$(is "$(requests PUT)$(requests POST)" "")"
check "and prepared no ORAS" "$(is "$(oras_calls)" 0)"

echo "case: an asset that does not answer and a blob that is absent"
# The one case that stays green: the asset is down, the blob is absent, and nothing can be done.
# A cold copy must not redden ci-ok during the outage the copy exists to survive. The manifest
# holds no ORAS row, so a run that needed one here would fail.
fixture asset-is-down whole
rm -- "$state/assets/$WHOLE_ASSET"
run_mirror
check "exits 0" "$(is "$status" 0)"
check "leaves the row cold" \
  "$(contains "$out" "^cold whole sha256:$WHOLE — $WHOLE_URL did not answer (curl exit 22)$")"
check "warns beside it" \
  "$(contains "$out" "^::warning::mirror-ci-tools: whole has no second source yet, because $WHOLE_URL did not answer this run")"
check "says each install keeps the source it has" \
  "$(contains "$out" 'Each install of this tool keeps the single source it has today')"
check "counts it" "$(contains "$out" '^0 ghcr-mirror row(s) held, 0 filled, 1 cold, and 0 row(s) that need no copy$')"
check "pushes nothing" "$(is "$(requests PUT)$(requests POST)" "")"
check "and prepared no ORAS" "$(is "$(oras_calls)" 0)"
check "and left no temporary file" "$(is "$(temporary_files)" "")"

echo "case: a real curl cannot write the asset on this runner"
fixture asset-write-failure whole
: > "$write_fault"
run_mirror
real_write_status=$(< "$write_fault")
printf 'real asset curl exit=%s\n' "$real_write_status"
rm -- "$write_fault"
check "local write failure refuses" "$(is "$status" 1)"
check "the real curl reports its write failure" "$(is "$real_write_status" 23)"
check "the source really answered" "$(contains "$(requests 'GET asset')" "GET asset /$WHOLE_ASSET none")"
check "the refusal identifies this run's file" "$(contains "$out" 'this run could not write .*whole.asset (curl exit 23)')"
check "local write failure is not called cold or unanswered" "$(is "$(contains "$out" 'cold whole\|did not answer')" false)"
check "local write failure pushes nothing" "$(is "$(requests PUT)$(requests POST)" "")"
check "local write failure prepares no ORAS" "$(is "$(oras_calls)" 0)"
check "local write failure leaves no temporary file" "$(is "$(temporary_files)" "")"

echo "case: canary scans require readable evidence and still detect actual canaries"
check "clean captured evidence passes the canary scan" "$(no_canary)"
mv -- "$curl_arguments" "$curl_arguments.saved"
check "an actual missing scan input refuses" "$(is "$(no_canary 2> "$work/scan-error")" false)"
check "a scan read error was observed" "$(is "$([ -s "$work/scan-error" ] && echo yes || echo no)" yes)"
mv -- "$curl_arguments.saved" "$curl_arguments"
printf '%s\n' "$CANARY_SECRET" > "$home/leaked"
check "an actual stored canary refuses" "$(is "$(no_canary)" false)"
rm -- "$home/leaked"
check "clean evidence passes after removing the canary" "$(no_canary)"

echo "case: a run whose rows are all held or cold, with ORAS's primary and copy both down"
# The cold bootstrap: the release host serves nothing, ORAS's own copy is not in the package yet,
# and no ORAS is installed. Every row is decided without one: the held row is held, the rest are
# cold, and the run is green.
fixture bootstrap-cold whole inner oras
hold whole
rm -- "$state/assets/$INNER_ASSET" "$state/assets/$ORAS_ASSET"
run_mirror
check "exits 0" "$(is "$status" 0)"
check "holds the row the package holds" "$(contains "$out" "^held whole sha256:$WHOLE ($WHOLE_TAG)$")"
check "leaves the row whose asset does not answer cold" "$(contains "$out" "^cold inner sha256:$INNER")"
check "and ORAS's own row cold" "$(contains "$out" "^cold $ORAS_ROW sha256:$ORAS")"
check "counts them" "$(contains "$out" '^1 ghcr-mirror row(s) held, 0 filled, 2 cold, and 0 row(s) that need no copy$')"
check "pushes nothing" "$(is "$(requests PUT)$(requests POST)" "")"
check "and never prepared ORAS, nor ran one from PATH" "$(is "$(oras_calls) $(no_oras_from_path)" "0 true")"
check "and left no temporary file" "$(is "$(temporary_files)" "")"

echo "case: a fill that needs ORAS when no source serves it"
# The row before it is reported first, and the refusal names the row that needed the push.
fixture no-oras-anywhere packaged whole oras
rm -- "$state/assets/$ORAS_ASSET"
run_mirror
check "fails" "$(is "$status" 1)"
check "reports the row before it" "$(contains "$out" '^none packaged needs no copy')"
check "the helper names both sources of the ORAS row" \
  "$(contains "$out" "^::error::ci-tools: $ORAS_ROW: no source served the bytes; github-release: curl exit 22; ghcr-mirror: the blob request failed (curl exit 22)$")"
check "and this script identifies the manifest and both the push and ORAS rows" \
  "$(contains "$out" "::error file=.github/ci-tools.yaml::whole:.*$ORAS_ROW")"
check "pushes nothing" "$(is "$(requests PUT)$(requests POST)" "")"
check "and prints no summary line" "$(is "$(contains "$out" 'row(s) held')" false)"
check "and ran no ORAS from PATH" "$(no_oras_from_path)"

echo "case: ORAS preparation receives bytes that do not match its row"
fixture oras-prepare-integrity packaged whole oras
cp "$work/payloads/other.tar.gz" "$state/assets/$ORAS_ASSET"
run_mirror
check "fails" "$(is "$status" 1)"
check "reports the preceding row first" "$(contains "$out" '^none packaged needs no copy')"
check "the helper identifies the ORAS row, source and both digests" \
  "$(contains "$out" "::error::ci-tools: $ORAS_ROW:.*github-release.*$ORAS.*$OTHER")"
check "the copier identifies the manifest and row needing the push" \
  "$(contains "$out" "::error file=.github/ci-tools.yaml::whole:.*$ORAS_ROW")"
check "no push runs after the preparation refusal" "$(is "$(oras_calls)" 0)"
check "no upload reaches the registry" "$(is "$(requests PUT)$(requests POST)" "")"

echo "case: ORAS's own copy"
# It is filled the way every row is, with the ORAS its primary serves, so nothing waits on itself.
fixture fills-oras oras
run_mirror
check "exits 0" "$(is "$status" 0)"
check "fills the row" "$(contains "$out" "^filled $ORAS_ROW sha256:$ORAS ($ORAS_TAG)$")"
check "counts it" "$(contains "$out" '^0 ghcr-mirror row(s) held, 1 filled, 0 cold, and 0 row(s) that need no copy$')"
check "ORAS came from its primary and ran once" \
  "$(is "$(contains "$out" "^ci-tools: $ORAS_ROW: github-release served the bytes, sha256 $ORAS$") $(oras_calls)" "true 1")"
check "the package holds the tarball's exact bytes" "$(is "$(stored "$ORAS")" "$ORAS")"

echo "case: a row with a mirror_member"
# The member is what every install is checked against, so the member is what the copy holds: the
# archive's own digest is a digest no row names. This case also hands ORAS an upload location
# written as a whole URL and with no query.
fixture member-of-the-archive inner oras
hold oras
: > "$state/flags/absolute-location"
: > "$state/flags/no-query-location"
run_mirror
check "exits 0" "$(is "$status" 0)"
check "fills the row" "$(contains "$out" "^filled inner sha256:$INNER ($INNER_TAG)$")"
check "the package holds the member's own bytes and not the archive's" "$(is "$(stored "$INNER")" "$INNER")"
check "and the tag names them with a media type that is no archive's, under the member's name" \
  "$(is "$(layer_of "$INNER_TAG")" "sha256:$INNER $INNER_SIZE $MEMBER_LAYER inner")"
check "the layer went to the whole URL the registry wrote, with no query" \
  "$(is "$(requests "PUT blob sha256:$INNER")" "PUT blob sha256:$INNER push-token state=none ")"
check "and left no temporary file" "$(is "$(temporary_files)" "")"

echo "case: an ORAS push the registry refuses"
fixture upload-refused whole oras
hold oras
: > "$state/flags/upload-500"
run_mirror
check "fails" "$(is "$status" 1)"
check "names the row and the reference" \
  "$(contains "$out" "::error file=.github/ci-tools.yaml::whole: oras push of ${base#http://}/$REGISTRY_PATH:$WHOLE_TAG exited [1-9]")"
check "says nothing was filled" "$(is "$(contains "$out" '^filled ')" false)"
check "and the package holds no such blob" "$(is "$(stored "$WHOLE")" nothing)"
check "and reads no blob back" "$(is "$(grep -c "^HEAD blob sha256:$WHOLE pull-token$" "$log" || true)" 1)"

echo "case: an upload location ORAS cannot use"
fixture location-unusable whole oras
hold oras
: > "$state/flags/location-unusable"
run_mirror
check "fails" "$(is "$status" 1)"
check "names the row and the reference" \
  "$(contains "$out" "::error file=.github/ci-tools.yaml::whole: oras push of ${base#http://}/$REGISTRY_PATH:$WHOLE_TAG exited [1-9]")"
check "says nothing was filled" "$(is "$(contains "$out" '^filled ')" false)"
check "and the package holds no such blob" "$(is "$(stored "$WHOLE")" nothing)"

echo "case: a manifest the registry will not take, and the run after it"
# The layer lands and the tag does not, which is the blob under no tag an upload that stopped
# part way leaves. The next run reads that state and repairs it from the package's own bytes.
fixture manifest-refused whole oras
hold oras
: > "$state/flags/manifest-put-500"
run_mirror
check "fails" "$(is "$status" 1)"
check "names the row and the reference" \
  "$(contains "$out" "::error file=.github/ci-tools.yaml::whole: oras push of ${base#http://}/$REGISTRY_PATH:$WHOLE_TAG exited [1-9]")"
check "says the next run repairs a blob left under no tag" "$(contains "$out" 'which the next run reads as a blob whose tag is missing and repairs')"
check "the layer is in the package" "$(is "$(stored "$WHOLE")" "$WHOLE")"
check "and the tag names nothing" "$(is "$(layer_of "$WHOLE_TAG")" nothing)"
rm -- "$state/flags/manifest-put-500"
: > "$log"
run_mirror
check "the next run exits 0" "$(is "$status" 0)"
check "and holds the row" "$(contains "$out" "^held whole sha256:$WHOLE ($WHOLE_TAG)$")"
check "with the tag repaired" "$(is "$(layer_of "$WHOLE_TAG")" "sha256:$WHOLE $WHOLE_SIZE $ARCHIVE_LAYER whole.tar.gz")"
check "and asked the release host nothing for the row" "$(is "$(requests "GET asset /$WHOLE_ASSET")" "")"

echo "case: a registry base behind a path"
# ORAS names a registry by its host, so a push could not reach the address every read uses.
fixture base-behind-a-path whole
run_mirror CI_TOOLS_GHCR_BASE="$base/ghcr"
check "fails" "$(is "$status" 1)"
check "refuses the base" \
  "$(contains "$out" "::error file=.github/ci-tools.yaml::the registry base is $base/ghcr, and this run pushes with ORAS, which names a registry by its host")"
check "and reads nothing at all" "$(is "$(cat "$log")" "")"

echo "case: a HEAD the package answers with a redirect to the store that holds the blob"
# A registry may answer a HEAD of a blob with a redirect to the store that holds it. The run
# follows it, and the pull token goes with the first request alone: the store is read in a
# request of its own, with no Authorization header, and its answer is the one the row is read by.
# The run is under the forwarding curl, so a HEAD that left the follow to curl's `-L` hands the
# store the token here, and under a .curlrc that names location-trusted, which a HEAD that
# read it would follow with the token too.
fixture head-store whole
cp "$work/payloads/whole.tar.gz" "$state/blobs/sha256:$WHOLE"
: > "$state/flags/store"
store_base=$base
store_log=$log
fixture head-redirect whole
printf 'a manifest\n' > "$state/manifests/$WHOLE_TAG"
printf '%s\n' "$store_base/v2/$REGISTRY_PATH/blobs/sha256:$WHOLE" > "$state/flags/blob-head-redirect"
printf 'location-trusted\n' > "$home/.curlrc"
: > "$forwarding_curl"
run_mirror CURL_HOME="$home" XDG_CONFIG_HOME="$home"
rm -f -- "$forwarding_curl"
check "exits 0" "$(is "$status" 0)"
check "holds the row, by the store's answer" "$(contains "$out" "^held whole sha256:$WHOLE ($WHOLE_TAG)$")"
check "the package was asked for the blob and the tag, each with the pull token" \
  "$(is "$(requests HEAD)" "HEAD blob sha256:$WHOLE pull-token HEAD manifest $WHOLE_TAG pull-token ")"
check "the store was asked once, with no Authorization header" \
  "$(is "$(cat "$store_log")" "HEAD store /v2/$REGISTRY_PATH/blobs/sha256:$WHOLE none")"
check "and nothing is pushed" "$(is "$(requests PUT)$(requests POST)" "")"

echo "case: a HEAD the package answers with a redirect to a file:// address"
# A store is read at an https address, or an http one under CI_TOOLS_REDIRECT_HTTP=1, and at no
# other scheme: the 302 is the status this run reads, which it admits nowhere.
fixture head-file whole
printf 'a manifest\n' > "$state/manifests/$WHOLE_TAG"
printf '%s\n' "file:///etc/hostname" > "$state/flags/blob-head-redirect"
run_mirror
check "fails" "$(is "$status" 1)"
check "the helper names the redirect and the scheme it reads a store at" \
  "$(contains "$out" "^::error::ci-tools: a HEAD of $base/v2/$REGISTRY_PATH/blobs/sha256:$WHOLE answered 302, a redirect to file://, which this run does not follow: it reads a store at an https address alone$")"
check "and this script refuses the row for that status" \
  "$(contains "$out" "^::error file=.github/ci-tools.yaml::whole: a HEAD of $base/v2/$REGISTRY_PATH/blobs/sha256:$WHOLE answered 302,")"
check "and nothing is pushed" "$(is "$(requests PUT)$(requests POST)" "")"

echo "case: an npm row"
fixture npm-row packaged
run_mirror
check "exits 0" "$(is "$status" 0)"
check "says the row needs no copy" \
  "$(contains "$out" '^none packaged needs no copy: its second source is npm, which serves the bytes itself$')"
check "counts it" "$(contains "$out" '^0 ghcr-mirror row(s) held, 0 filled, 0 cold, and 1 row(s) that need no copy$')"
check "and reads nothing for it" "$(is "$(requests HEAD)$(requests 'GET asset')" "")"

echo "case: a run with no GITHUB_TOKEN, and one with no GITHUB_ACTOR"
fixture no-push-credential whole
for missing in GITHUB_TOKEN GITHUB_ACTOR; do
  run_mirror "$missing="
  check "without $missing it fails" "$(is "$status" 1)"
  check "and refuses in one sentence, naming what is missing" \
    "$(is "$out" '::error file=.github/ci-tools.yaml::this run has no GITHUB_ACTOR and GITHUB_TOKEN to push with, and it writes to the package ci.yaml'"'"'s ci-images job logs in to, so it reads nothing and fills nothing.')"
  check "and reads nothing at all" "$(is "$(cat "$log")" "")"
done

echo "case: a manifest with no row, and one with no registry"
fixture no-rows whole
printf 'registry: %s\n\ntools: []\n' "$REGISTRY" > "$root/.github/ci-tools.yaml"
run_mirror
check "with no row it fails" "$(is "$status" 1)"
check "saying there is nothing to fill" "$(contains "$out" 'this file holds no row, so there is nothing to fill')"
check "and reads nothing at all" "$(is "$(cat "$log")" "")"
fixture no-registry whole
printf 'tools:\n%s\n' "$(row whole)" > "$root/.github/ci-tools.yaml"
run_mirror
check "with no registry it fails" "$(is "$status" 1)"
check "saying every copy lives in that package" "$(contains "$out" 'this file names no registry:, and every copy this run fills lives in that package')"
check "and reads nothing at all" "$(is "$(cat "$log")" "")"

echo "case: a row whose second source this repository reads from no service"
# Each row's word is read inside the loop, where a read that fails stops the run. Read outside
# it, in the list of a `for`, that failure would be no failure at all under errexit, and every
# row of the manifest would be reported as one that needs no copy.
fixture second-source-unknown whole odd
hold whole
run_mirror
check "fails" "$(is "$status" 1)"
check "naming the row and the word" \
  "$(contains "$out" "^::error::ci-tools: odd: the manifest's second_source is 's3', and this file reads github-release, ghcr-mirror, npm, pypi, pulumi-releases and helm-releases\$")"
check "stops at that row, after the row before it was read" \
  "$(contains "$out" "^held whole sha256:$WHOLE ($WHOLE_TAG)\$")"
check "says of no row that it needs no copy" "$(is "$(contains "$out" 'needs no copy')" false)"
check "and prints no summary line" "$(is "$(contains "$out" 'row(s) held')" false)"

echo "case: an unsupported primary cannot become a pushed row"
fixture primary-source-unknown whole oras
python3 - "$root/.github/ci-tools.yaml" <<'PY'
import sys, yaml
path = sys.argv[1]
doc = yaml.safe_load(open(path))
doc["tools"][0]["primary_source"] = "s3"
with open(path, "w") as handle:
    yaml.safe_dump(doc, handle)
PY
run_mirror
check "an unsupported primary refuses" "$(is "$status" 1)"
check "the primary source refusal names its side and word" "$(contains "$out" "whole: the manifest's primary_source is 's3'")"
check "the unsupported primary pushes nothing" "$(is "$(requests PUT)$(requests POST)" "")"
check "the unsupported primary prepares no ORAS" "$(is "$(oras_calls)" 0)"
check "the unsupported primary prints no filled row or summary" "$(is "$(contains "$out" 'filled whole\|row(s) held')" false)"

summary "mirror-ci-tools.sh"
