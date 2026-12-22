#!/usr/bin/env bash
# Tests for `mirror-ci-tools.sh`: a row the package holds is held and nothing is pushed, a row it
# holds under no tag gets its manifest pushed, a row it lacks is filled with the layer, the config
# and the manifest in that order and the blob is read back, again after a wait while the package
# does not show it yet, a fill the package did not keep fails
# naming the row, an asset that serves other bytes than the row pins fails naming both digests and
# pushes nothing, a blob the package held and no longer holds fails naming the row, an asset that
# does not answer leaves the row cold and the run green, a row with a mirror_member pushes and
# checks the member's own digest, from a tarball and from a zip alike, a zip that holds no such
# member fails naming it and pushes nothing, an upload location written as a path resolves
# against the host the push went to and not against the path the registry base carries, a row
# whose second source this repository reads from no service stops the run where that read
# failed, and a run with no push credential refuses before it reads anything.
#
# NO CASE REACHES THE NETWORK. Each case starts an HTTP origin of its own on 127.0.0.1, at a port
# the kernel picks. It answers the registry API at its root, as ghcr.io does, and under /ghcr as
# well, and it serves the release host under /github, so CI_TOOLS_GHCR_BASE is that origin and
# CI_TOOLS_GITHUB_BASE is that one path of it.
# One case points the registry base at that /ghcr path instead.
# An upload location the registry writes as a path is absolute from the root of the host, so
# what the run puts in front of it is the scheme and host of the address it pushed to and never
# the path the seam carries, and the two readings differ nowhere else.
# The origin's whole state is one directory: `blobs/sha256:<digest>` is what the package holds,
# `manifests/<tag>` is what a tag resolves to, `assets/<path>` is what the release host serves,
# and `flags/<name>` are the six answers a case asks the origin for — `blob-head-404` for a
# package that keeps no blob, `blob-lag` for one whose first HEADs of a blob it has just taken
# answer 404, as many as the flag's file says, as a registry answers for a moment after a write,
# `blob-head-redirect` for one that answers a HEAD of a blob with a 302
# to the address the flag's file holds, `store` for an origin that is the store such a redirect
# points at, which answers a HEAD of a blob it holds with no bearer asked for, as a signed address
# asks for none, `absolute-location` for an upload location written as a whole URL, and
# `no-query-location` for one written with no query. It appends one line per request to
# `requests.log`, which is what a case reads to say what the run read and wrote; the store's line
# names the Authorization header the request carried, or `none`.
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
# two-line script that runs the real curl with `--retry-max-time 1` appended after the arguments
# the helper wrote, which curl reads as the last word on that option. It bounds the sleep and
# changes nothing else. A .curlrc cannot do it, because curl reads its configuration file before
# the command line and the helper's own bound would win. A CI runner sees neither, so the pinned
# ladder is what runs there.
#
# Run from anywhere: .github/scripts/mirror-ci-tools.test.sh
# CI runs it as the Bazel test //.github/scripts:mirror_ci_tools_test.
set -euo pipefail
# Every fixture and every digest below is read inside a command substitution, and bash does not
# carry errexit into one on its own: without this, a tree that failed to build is used anyway and
# the case reports on whatever is there.
shopt -s inherit_errexit

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
mirror_script="$script_dir/mirror-ci-tools.sh"
helper_script="$script_dir/ci-tools.sh"
work=$(mktemp -d)
servers=()
trap 'for server in ${servers[@]+"${servers[@]}"}; do kill "$server" 2>/dev/null || true; done; rm -rf "$work"' EXIT

# shellcheck source=.github/scripts/test-lib.sh
source "$script_dir/test-lib.sh"

REGISTRY=ghcr.io/example/fixture/ci
REGISTRY_PATH=example/fixture/ci
ACTOR=fixture-actor

runner_temp="$work/runner-temp"
mkdir -p "$runner_temp" "$work/payloads" "$work/bin"

real_curl=$(command -v curl)
curl_arguments="$work/curl-arguments"
forwarding_curl="$work/forwarding-curl"
cat > "$work/bin/curl" <<SH
#!/usr/bin/env bash
printf '%s\n' "\$@" >> "$curl_arguments"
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
exec "$real_curl" "\$@" --retry-max-time 1 \${forward[@]+"\${forward[@]}"}
SH
chmod 0755 "$work/bin/curl"

# The cases' sleep, first on PATH beside that curl: the script waits between its reads of a blob
# it has just pushed, and this sleep waits for nothing and appends each wait it was asked for to
# a file a case reads, so a case reads the waits without taking them.
sleeps="$work/sleeps"
cat > "$work/bin/sleep" <<SH
#!/usr/bin/env bash
printf '%s\n' "\$1" >> "$sleeps"
SH
chmod 0755 "$work/bin/sleep"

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
# The `zipped` row's archive is a zip, as watchman's release is, so its member comes out by
# python3's zipfile and never by tar, which reads no zip; `nomember.zip` is a zip of the same
# shape whose one file has another name.
mkdir -p "$work/zipped-build"
printf 'the binary inside a release zip\n' > "$work/zipped-build/zipped"
PYTHONDONTWRITEBYTECODE=1 python3 - "$work/zipped-build/zipped" "$work/payloads/zipped.zip" "$work/payloads/nomember.zip" <<'PY'
import sys
import zipfile

binary, zipped, nomember = sys.argv[1:4]
with zipfile.ZipFile(zipped, "w", zipfile.ZIP_DEFLATED) as archive:
    archive.write(binary, "zipped-v5.0.0-linux/bin/zipped")
with zipfile.ZipFile(nomember, "w", zipfile.ZIP_DEFLATED) as archive:
    archive.write(binary, "zipped-v5.0.0-linux/bin/other")
PY

WHOLE=$(digest_of "$work/payloads/whole.tar.gz")
INNER=$(digest_of "$work/inner-build/inner")
OTHER=$(digest_of "$work/payloads/other.tar.gz")
ZIPPED=$(digest_of "$work/zipped-build/zipped")
WHOLE_TAG="tool-whole-1.0.0-${WHOLE:0:8}"
INNER_TAG="tool-inner-2.0.0-${INNER:0:8}"
ZIPPED_TAG="tool-zipped-5.0.0-${ZIPPED:0:8}"
# The three URLs the fixture rows name, written once, and the path the origin serves each asset
# at: the URL with the host the CI_TOOLS_GITHUB_BASE seam stands in for taken off its front.
WHOLE_URL=https://github.com/example/whole/releases/download/v1.0.0/whole.tar.gz
INNER_URL=https://github.com/example/inner/releases/download/v2.0.0/inner.tar.gz
ZIPPED_URL=https://github.com/example/zipped/releases/download/v5.0.0/zipped-v5.0.0-linux.zip
ZIPPED_MEMBER=zipped-v5.0.0-linux/bin/zipped
WHOLE_ASSET=${WHOLE_URL#https://github.com/}
INNER_ASSET=${INNER_URL#https://github.com/}
ZIPPED_ASSET=${ZIPPED_URL#https://github.com/}
WHOLE_SIZE=$(wc -c < "$work/payloads/whole.tar.gz")
INNER_SIZE=$(wc -c < "$work/inner-build/inner")
ZIPPED_SIZE=$(wc -c < "$work/zipped-build/zipped")

# config_digest <layer digest>: the sha256 of the config blob the script builds for that layer.
# Written out here, byte for byte, so a case reads the digest of the document the script must
# push and not the digest of whatever it pushed.
config_digest() {
  printf '{"architecture":"amd64","os":"linux","rootfs":{"type":"layers","diff_ids":["sha256:%s"]}}' \
    "$1" | sha256sum | awk '{ print $1 }'
}
WHOLE_CONFIG=$(config_digest "$WHOLE")
INNER_CONFIG=$(config_digest "$INNER")
ZIPPED_CONFIG=$(config_digest "$ZIPPED")

# The origin: the registry API at its root and the release host under /github, with every
# request appended to requests.log. Its whole state is the directory it is given, so a case says
# what the package holds by writing a file, and reads what the run did by reading that log.
cat > "$work/origin.py" <<'PY'
import base64
import hashlib
import http.server
import os
import re
import socketserver
import sys
import urllib.parse

state, portfile = sys.argv[1], sys.argv[2]
log = os.path.join(state, "requests.log")

UPLOADS = re.compile(r"^/v2/(?P<repository>.+)/blobs/uploads/$")
UPLOAD = re.compile(r"^/v2/(?P<repository>.+)/blobs/uploads/(?P<handle>[^/]+)$")
BLOB = re.compile(r"^/v2/(?P<repository>.+)/blobs/(?P<digest>sha256:[0-9a-f]{64})$")
MANIFEST = re.compile(r"^/v2/(?P<repository>.+)/manifests/(?P<tag>[^/]+)$")
ASSET = re.compile(r"^/github/(?P<rest>.+)$")

# The one path a case may put the registry API behind, reached through the CI_TOOLS_GHCR_BASE
# seam. ghcr.io answers at the root of its host, and a registry behind a path writes an upload
# location that is absolute from that root, the prefix included, which is what do_POST does.
PREFIX = "/ghcr"


def registry_path(path):
    """The path the registry API reads, and the prefix this origin was asked under."""
    if path == PREFIX or path.startswith(PREFIX + "/"):
        return PREFIX, path[len(PREFIX):]
    return "", path


def flag(name):
    return os.path.exists(os.path.join(state, "flags", name))


class Handler(http.server.BaseHTTPRequestHandler):
    def record(self, line):
        with open(log, "a") as handle:
            handle.write(line + "\n")

    def answer(self, status, body=b"", headers=()):
        self.send_response(status)
        for name, value in headers:
            self.send_header(name, value)
        self.send_header("Content-Length", str(len(body)))
        self.end_headers()
        if body:
            self.wfile.write(body)

    def answer_head(self, status, length):
        self.send_response(status)
        self.send_header("Content-Length", str(length))
        self.end_headers()

    def read_body(self):
        length = int(self.headers.get("Content-Length") or 0)
        return self.rfile.read(length) if length else b""

    def unseen(self, digest):
        """Whether this HEAD of a blob the origin has just taken is one of the first the
        `blob-lag` flag says answer 404, counting it."""
        file = os.path.join(state, f"unseen-{digest}")
        if not os.path.isfile(file):
            return False
        with open(file) as handle:
            left = int(handle.read().strip() or 0)
        if left <= 0:
            return False
        with open(file, "w") as handle:
            handle.write(str(left - 1))
        return True

    def bearer(self, method, path):
        """Whether the request carries the push token, which the script sends on curl's standard
        input. One that does not is recorded and refused 401, as the registry refuses it, so every
        case that reads a request below reads that the bearer reached the registry."""
        if self.headers.get("Authorization") == "Bearer fixture-token":
            return True
        self.record(f"{method} {path} without the bearer")
        return False

    def do_GET(self):
        path, _, query = self.path.partition("?")
        _, path = registry_path(path)
        if path == "/token":
            # The push credential the run is given (GITHUB_ACTOR:GITHUB_TOKEN), which curl reads in
            # a config on standard input. A request without it is recorded and refused 401.
            if self.headers.get("Authorization") != "Basic " + base64.b64encode(b"fixture-actor:fixture-password").decode():
                self.record(f"GET token {query} without the credential")
                self.answer(401, b"no credential\n")
                return
            self.record(f"GET token {query}")
            self.answer(200, b'{"token":"fixture-token"}')
            return
        asset = ASSET.match(path)
        if asset:
            self.record(f"GET asset /{asset.group('rest')}")
            file = os.path.join(state, "assets", asset.group("rest"))
            if not os.path.isfile(file):
                self.answer(404, b"no such asset\n")
                return
            with open(file, "rb") as handle:
                self.answer(200, handle.read())
            return
        self.record(f"GET {path}")
        self.answer(404, b"no such path\n")

    def do_HEAD(self):
        path, _, _ = self.path.partition("?")
        _, path = registry_path(path)
        if flag("store"):
            self.record(f"HEAD store {path} {self.headers.get('Authorization') or 'none'}")
            blob = BLOB.match(path)
            file = os.path.join(state, "blobs", blob.group("digest")) if blob else ""
            if not file or not os.path.isfile(file):
                self.answer_head(404, 0)
                return
            self.answer_head(200, os.path.getsize(file))
            return
        if not self.bearer("HEAD", path):
            self.answer_head(401, 0)
            return
        blob = BLOB.match(path)
        if blob:
            digest = blob.group("digest")
            self.record(f"HEAD blob {digest}")
            redirect = os.path.join(state, "flags", "blob-head-redirect")
            if os.path.isfile(redirect):
                with open(redirect) as handle:
                    location = handle.read().strip()
                self.send_response(302)
                self.send_header("Location", location)
                self.send_header("Content-Length", "0")
                self.end_headers()
                return
            file = os.path.join(state, "blobs", digest)
            if flag("blob-head-404") or not os.path.isfile(file) or self.unseen(digest):
                self.answer_head(404, 0)
                return
            self.answer_head(200, os.path.getsize(file))
            return
        manifest = MANIFEST.match(path)
        if manifest:
            tag = manifest.group("tag")
            self.record(f"HEAD manifest {tag}")
            file = os.path.join(state, "manifests", tag)
            if not os.path.isfile(file):
                self.answer_head(404, 0)
                return
            self.answer_head(200, os.path.getsize(file))
            return
        self.record(f"HEAD {path}")
        self.answer_head(404, 0)

    def do_POST(self):
        path, _, _ = self.path.partition("?")
        prefix, path = registry_path(path)
        self.read_body()
        if not self.bearer("POST", path):
            self.answer(401, b"no bearer\n")
            return
        uploads = UPLOADS.match(path)
        if uploads:
            self.record("POST upload")
            location = f"{prefix}/v2/{uploads.group('repository')}/blobs/uploads/fixture-upload"
            if not flag("no-query-location"):
                location += "?_state=fixture-state"
            if flag("absolute-location"):
                location = f"http://{self.headers.get('Host')}{location}"
            self.answer(202, b"", (("Location", location),))
            return
        self.record(f"POST {path}")
        self.answer(404, b"no such path\n")

    def do_PUT(self):
        path, _, query = self.path.partition("?")
        _, path = registry_path(path)
        body = self.read_body()
        if not self.bearer("PUT", path):
            self.answer(401, b"no bearer\n")
            return
        upload = UPLOAD.match(path)
        if upload:
            claimed = urllib.parse.parse_qs(query).get("digest", [""])[0]
            read = "sha256:" + hashlib.sha256(body).hexdigest()
            if claimed != read:
                self.record(f"PUT blob {read} claimed {claimed}")
                self.answer(400, b"the digest and the bytes disagree\n")
                return
            with open(os.path.join(state, "blobs", read), "wb") as handle:
                handle.write(body)
            if flag("blob-lag"):
                with open(os.path.join(state, "flags", "blob-lag")) as source:
                    lag = source.read().strip()
                with open(os.path.join(state, f"unseen-{read}"), "w") as handle:
                    handle.write(lag)
            self.record(f"PUT blob {read}")
            self.answer(201, b"", (("Docker-Content-Digest", read),))
            return
        manifest = MANIFEST.match(path)
        if manifest:
            tag = manifest.group("tag")
            with open(os.path.join(state, "manifests", tag), "wb") as handle:
                handle.write(body)
            self.record(f"PUT manifest {tag}")
            self.answer(201, b"")
            return
        self.record(f"PUT {path}")
        self.answer(404, b"no such path\n")

    def log_message(self, *args):
        pass


socketserver.TCPServer.allow_reuse_address = True
with socketserver.TCPServer(("127.0.0.1", 0), Handler) as server:
    with open(portfile, "w") as handle:
        handle.write(str(server.server_address[1]))
    server.serve_forever()
PY

# row <name>: that row of the fixture manifest. The `whole` row pushes its archive as it stands,
# the `inner` row pushes the member of its archive, the `zipped` row pushes the member of its zip,
# the `packaged` row is an npm row, which needs no copy at all, and the `odd` row names a second
# source this repository reads from no service.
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
    zipped)
      cat <<YAML
  - name: zipped
    version: 5.0.0
    digest: $ZIPPED
    digest_of: the binary inside the fixture's release zip
    primary_source: github-release
    primary: ""
    second_source: ghcr-mirror
    max_time: 7
    mirror_from: $ZIPPED_URL
    mirror_member: $ZIPPED_MEMBER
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
# serving every named row's asset and the package holding nothing. Sets `root`, `state`, `log`
# and `base`. Each case names its own fixture: two cases sharing a name would share a tree and an
# origin, so a repeated name is refused here rather than surfacing as the `ln -s` below failing.
fixture() {
  local name=$1 waited=0 which
  shift
  root="$work/$name/repo"
  state="$work/$name/state"
  log="$state/requests.log"
  if [ -e "$work/$name" ]; then
    echo "  FAIL: the fixture name '$name' is already taken by an earlier case" >&2
    return 1
  fi
  mkdir -p "$root/.github/scripts" "$state/blobs" "$state/manifests" "$state/flags" \
    "$state/assets/$(dirname "$WHOLE_ASSET")" "$state/assets/$(dirname "$INNER_ASSET")" \
    "$state/assets/$(dirname "$ZIPPED_ASSET")"
  ln -s "$mirror_script" "$root/.github/scripts/mirror-ci-tools.sh"
  ln -s "$helper_script" "$root/.github/scripts/ci-tools.sh"
  : > "$log"
  printf 'registry: %s\n\ntools:\n' "$REGISTRY" > "$root/.github/ci-tools.yaml"
  for which in "$@"; do
    row "$which" >> "$root/.github/ci-tools.yaml"
    case "$which" in
      whole)
        cp "$work/payloads/whole.tar.gz" "$state/assets/$WHOLE_ASSET"
        ;;
      inner)
        cp "$work/payloads/inner.tar.gz" "$state/assets/$INNER_ASSET"
        ;;
      zipped)
        cp "$work/payloads/zipped.zip" "$state/assets/$ZIPPED_ASSET"
        ;;
    esac
  done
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

# run_mirror [environment assignment…]: the script under test against this case's tree and
# origin. Sets `out` to the combined output and `status` to the exit code. Not a subshell, so
# both survive the call. It sets CI_TOOLS_REDIRECT_HTTP=1, which lets the helper follow a
# redirect to this file's http store and which no workflow sets, as .github/scripts/ci-tools.test.sh
# explains.
run_mirror() {
  set +e
  : > "$curl_arguments"
  : > "$sleeps"
  out=$(env \
    CI_TOOLS_GHCR_BASE="$base" \
    CI_TOOLS_GITHUB_BASE="$base/github" \
    CI_TOOLS_REDIRECT_HTTP=1 \
    GITHUB_ACTOR="$ACTOR" \
    GITHUB_TOKEN=fixture-password \
    PATH="$work/bin:$PATH" \
    RUNNER_TEMP="$runner_temp" \
    "$@" "$root/.github/scripts/mirror-ci-tools.sh" 2>&1)
  status=$?
  set -e
}

# requests <kind>: the lines of this case's log that start with that word, joined by spaces, so a
# case states the order of what the run wrote as one string.
requests() { grep "^$1" "$log" | tr '\n' ' ' || true; }

temporary_files() { find "$runner_temp" -mindepth 1 | sort; }

echo "case: a row the package holds"
fixture holds-the-row whole
cp "$work/payloads/whole.tar.gz" "$state/blobs/sha256:$WHOLE"
printf 'a manifest\n' > "$state/manifests/$WHOLE_TAG"
run_mirror
check "exits 0" "$(is "$status" 0)"
check "holds the row" "$(contains "$out" "^held whole sha256:$WHOLE ($WHOLE_TAG)$")"
check "counts it" "$(contains "$out" '^1 ghcr-mirror row(s) held, 0 filled, 0 cold, and 0 row(s) that need no copy$')"
check "asked for a pull,push token" \
  "$(contains "$(cat "$log")" "^GET token service=ghcr.io&scope=repository:$REGISTRY_PATH:pull,push$")"
# The registry answers the token request only for the credential (Basic, $ACTOR:fixture-password),
# so the line above proves it arrived; these prove it, and the token, arrived in no argument.
check "and curl was handed the token request's URL" \
  "$(is "$(grep -c "^$base/token?service=ghcr.io&scope=repository:$REGISTRY_PATH:pull,push$" "$curl_arguments" || true)" 1)"
check "and no argument of any call held the push credential" \
  "$(is "$(grep -c fixture-password "$curl_arguments" || true)" 0)"
check "nor the push token" "$(is "$(grep -c fixture-token "$curl_arguments" || true)" 0)"
check "read the blob and the tag" \
  "$(is "$(requests HEAD)" "HEAD blob sha256:$WHOLE HEAD manifest $WHOLE_TAG ")"
check "pushed nothing" "$(is "$(requests PUT)$(requests POST)" "")"
check "read no release asset" "$(is "$(requests 'GET asset')" "")"
check "and left no temporary file" "$(is "$(temporary_files)" "")"

echo "case: a row the package holds whose tag is missing"
# An untagged blob is a package version nothing names, and a retention policy may take it, so the
# tag is pushed over the blob that is already there.
fixture holds-the-row-untagged whole
cp "$work/payloads/whole.tar.gz" "$state/blobs/sha256:$WHOLE"
run_mirror
check "exits 0" "$(is "$status" 0)"
check "holds the row" "$(contains "$out" "^held whole sha256:$WHOLE ($WHOLE_TAG)$")"
check "pushed the config and the manifest, and no layer" \
  "$(is "$(requests PUT)" "PUT blob sha256:$WHOLE_CONFIG PUT manifest $WHOLE_TAG ")"
check "the manifest names the layer the package already held" \
  "$(contains "$(cat "$state/manifests/$WHOLE_TAG")" "\"digest\":\"sha256:$WHOLE\",\"size\":$WHOLE_SIZE")"
check "read no release asset" "$(is "$(requests 'GET asset')" "")"
check "and left no temporary file" "$(is "$(temporary_files)" "")"

echo "case: a row the package lacks"
fixture fills-the-row whole
run_mirror
check "exits 0" "$(is "$status" 0)"
check "fills the row" "$(contains "$out" "^filled whole sha256:$WHOLE ($WHOLE_TAG)$")"
check "counts it" "$(contains "$out" '^0 ghcr-mirror row(s) held, 1 filled, 0 cold, and 0 row(s) that need no copy$')"
check "read the release asset" \
  "$(is "$(requests 'GET asset')" "GET asset /$WHOLE_ASSET ")"
check "pushed the layer, then the config, then the manifest" \
  "$(is "$(requests PUT)" "PUT blob sha256:$WHOLE PUT blob sha256:$WHOLE_CONFIG PUT manifest $WHOLE_TAG ")"
check "started one upload per blob" "$(is "$(requests POST)" "POST upload POST upload ")"
check "the package now holds the whole archive, which is what this row pushes" \
  "$(is "$(wc -c < "$state/blobs/sha256:$WHOLE")" "$WHOLE_SIZE")"
check "the manifest names the archive layer media type" \
  "$(contains "$(cat "$state/manifests/$WHOLE_TAG")" '"mediaType":"application/vnd.oci.image.layer.v1.tar+gzip"')"
check "and the asset's own file name" \
  "$(contains "$(cat "$state/manifests/$WHOLE_TAG")" '"org.opencontainers.image.title":"whole.tar.gz"')"
check "and the config blob it pushed" \
  "$(contains "$(cat "$state/manifests/$WHOLE_TAG")" "\"digest\":\"sha256:$WHOLE_CONFIG\"")"
check "read the blob back after the push" \
  "$(is "$(requests HEAD)" "HEAD blob sha256:$WHOLE HEAD manifest $WHOLE_TAG HEAD blob sha256:$WHOLE ")"
check "and left no temporary file" "$(is "$(temporary_files)" "")"
check "and waited for nothing" "$(is "$(tr '\n' ' ' < "$sleeps")" "")"

echo "case: a fill the package shows only after a moment"
# A registry can answer 404 for a blob it has just taken. The read-back runs again after a wait,
# and nothing is pushed again.
fixture fill-shows-late whole
echo 1 > "$state/flags/blob-lag"
run_mirror
check "exits 0" "$(is "$status" 0)"
check "says it reads the blob again" \
  "$(contains "$out" "^wait whole: a HEAD of $base/v2/$REGISTRY_PATH/blobs/sha256:$WHOLE answered 404; reading it again in 1s$")"
check "after a wait of one second" "$(is "$(tr '\n' ' ' < "$sleeps")" "1 ")"
check "and fills the row" "$(contains "$out" "^filled whole sha256:$WHOLE ($WHOLE_TAG)$")"
check "read the blob back twice after the push" \
  "$(is "$(requests HEAD)" "HEAD blob sha256:$WHOLE HEAD manifest $WHOLE_TAG HEAD blob sha256:$WHOLE HEAD blob sha256:$WHOLE ")"
check "pushing the layer, the config and the manifest once" \
  "$(is "$(requests PUT)" "PUT blob sha256:$WHOLE PUT blob sha256:$WHOLE_CONFIG PUT manifest $WHOLE_TAG ")"

echo "case: a fill the package shows only at the last read"
fixture fill-shows-at-the-last-read whole
echo 5 > "$state/flags/blob-lag"
run_mirror
check "exits 0" "$(is "$status" 0)"
check "after waits of 1, 2, 4, 8 and 16 seconds" "$(is "$(tr '\n' ' ' < "$sleeps")" "1 2 4 8 16 ")"
check "and fills the row" "$(contains "$out" "^filled whole sha256:$WHOLE ($WHOLE_TAG)$")"

echo "case: a fill the package did not keep"
fixture fill-does-not-land whole
: > "$state/flags/blob-head-404"
run_mirror
check "fails" "$(is "$status" 1)"
check "names the row and the read that answered" \
  "$(contains "$out" "::error file=.github/ci-tools.yaml::whole: this run pushed the blob, the config and the manifest, and a HEAD of $base/v2/$REGISTRY_PATH/blobs/sha256:$WHOLE then answered 404")"
check "says it is a defect of the fill" \
  "$(contains "$out" 'this is a defect of the fill and not an outage')"
check "says nothing was filled" \
  "$(is "$(contains "$out" '^filled ')" false)"
check "after six reads of the blob after the push" \
  "$(is "$(requests HEAD)" "HEAD blob sha256:$WHOLE HEAD manifest $WHOLE_TAG $(printf 'HEAD blob sha256:%s ' "$WHOLE" "$WHOLE" "$WHOLE" "$WHOLE" "$WHOLE" "$WHOLE")")"
check "with waits of 1, 2, 4, 8 and 16 seconds between them" \
  "$(is "$(tr '\n' ' ' < "$sleeps")" "1 2 4 8 16 ")"

echo "case: an asset that serves bytes of another digest"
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

echo "case: an asset that does not answer and a blob that is absent"
# The one case that stays green: the asset is down, the blob is absent, and nothing can be done.
# A cold copy must not redden ci-ok during the outage the copy exists to survive.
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
check "and left no temporary file" "$(is "$(temporary_files)" "")"

echo "case: a row with a mirror_member"
# The member is what every install is checked against, so the member is what the copy holds: the
# archive's own digest is a digest no row names. This case also hands the run an upload location
# written as a whole URL and with no query, which is the other half of what the registry API
# allows there.
fixture member-of-the-archive inner
: > "$state/flags/absolute-location"
: > "$state/flags/no-query-location"
run_mirror
check "exits 0" "$(is "$status" 0)"
check "fills the row" "$(contains "$out" "^filled inner sha256:$INNER ($INNER_TAG)$")"
check "pushed the member and not the archive" \
  "$(is "$(requests PUT)" "PUT blob sha256:$INNER PUT blob sha256:$INNER_CONFIG PUT manifest $INNER_TAG ")"
check "the package holds the member's own bytes and not the archive's" \
  "$(is "$(wc -c < "$state/blobs/sha256:$INNER")" "$INNER_SIZE")"
check "the manifest names the member's size" \
  "$(contains "$(cat "$state/manifests/$INNER_TAG")" "\"digest\":\"sha256:$INNER\",\"size\":$INNER_SIZE")"
check "and its media type, which is no archive" \
  "$(contains "$(cat "$state/manifests/$INNER_TAG")" '"mediaType":"application/octet-stream"')"
check "and the member's own name" \
  "$(contains "$(cat "$state/manifests/$INNER_TAG")" '"org.opencontainers.image.title":"inner"')"
check "and left no temporary file" "$(is "$(temporary_files)" "")"

echo "case: a row with a mirror_member inside a zip"
# A release that ships a zip names its member by one of the zip's paths, and the member comes
# out as every install takes it out, by python3's zipfile: tar reads no zip, so a fill that read
# the zip with tar would push nothing for such a row.
fixture member-of-a-zip zipped
run_mirror
check "exits 0" "$(is "$status" 0)"
check "fills the row" "$(contains "$out" "^filled zipped sha256:$ZIPPED ($ZIPPED_TAG)$")"
check "pushed the member and not the zip" \
  "$(is "$(requests PUT)" "PUT blob sha256:$ZIPPED PUT blob sha256:$ZIPPED_CONFIG PUT manifest $ZIPPED_TAG ")"
check "the package holds the member's own bytes and not the zip's" \
  "$(is "$(wc -c < "$state/blobs/sha256:$ZIPPED")" "$ZIPPED_SIZE")"
check "and the member's own name" \
  "$(contains "$(cat "$state/manifests/$ZIPPED_TAG")" '"org.opencontainers.image.title":"zipped"')"
check "and left no temporary file" "$(is "$(temporary_files)" "")"

echo "case: a zip that holds no member of the row's name"
fixture zip-without-the-member zipped
cp "$work/payloads/nomember.zip" "$state/assets/$ZIPPED_ASSET"
run_mirror
check "fails" "$(is "$status" 1)"
check "names the row, the address and the member it lacks" \
  "$(contains "$out" "::error file=.github/ci-tools.yaml::zipped: $ZIPPED_URL answered, and the archive at $ZIPPED_URL holds no $ZIPPED_MEMBER")"
check "says nothing is pushed" "$(contains "$out" 'so nothing is pushed')"
check "and pushes nothing" "$(is "$(requests PUT)$(requests POST)" "")"

echo "case: an upload location written as a path, with the package behind a path of its own"
# What the run puts in front of such a location is the scheme and host of the address it pushed
# to, which is what a path location is absolute from.
# Read off the CI_TOOLS_GHCR_BASE seam instead, it would ask this origin for
# /ghcr/ghcr/v2/..., which it serves nothing at, and the row would not be filled.
fixture location-behind-a-path whole
run_mirror CI_TOOLS_GHCR_BASE="$base/ghcr"
check "exits 0" "$(is "$status" 0)"
check "fills the row" "$(contains "$out" "^filled whole sha256:$WHOLE ($WHOLE_TAG)$")"
check "started one upload per blob" "$(is "$(requests POST)" "POST upload POST upload ")"
check "and both PUTs reached the package" \
  "$(is "$(requests PUT)" "PUT blob sha256:$WHOLE PUT blob sha256:$WHOLE_CONFIG PUT manifest $WHOLE_TAG ")"
check "the package holds the blob the run pushed" \
  "$(is "$(wc -c < "$state/blobs/sha256:$WHOLE")" "$WHOLE_SIZE")"
check "and left no temporary file" "$(is "$(temporary_files)" "")"

echo "case: a HEAD the package answers with a redirect to the store that holds the blob"
# A registry may answer a HEAD of a blob with a redirect to the store that holds it. The run
# follows it, and the push token goes with the first request alone: the store is read in a
# request of its own, with no Authorization header, and its answer is the one the row is read by.
# The run is under the forwarding curl, so a HEAD that left the follow to curl's `-L` hands the
# store the push token here, and under a .curlrc that names location-trusted, which a HEAD that
# read it would follow with the push token too.
fixture head-store whole
cp "$work/payloads/whole.tar.gz" "$state/blobs/sha256:$WHOLE"
: > "$state/flags/store"
store_base=$base
store_log=$log
fixture head-redirect whole
printf 'a manifest\n' > "$state/manifests/$WHOLE_TAG"
printf '%s\n' "$store_base/v2/$REGISTRY_PATH/blobs/sha256:$WHOLE" > "$state/flags/blob-head-redirect"
curlrc_home="$work/curlrc-home"
mkdir -p "$curlrc_home"
printf 'location-trusted\n' > "$curlrc_home/.curlrc"
: > "$forwarding_curl"
run_mirror HOME="$curlrc_home" CURL_HOME="$curlrc_home" XDG_CONFIG_HOME="$curlrc_home"
rm -f -- "$forwarding_curl"
check "exits 0" "$(is "$status" 0)"
check "holds the row, by the store's answer" "$(contains "$out" "^held whole sha256:$WHOLE ($WHOLE_TAG)$")"
check "the package was asked for the blob and the tag, each with the push token" \
  "$(is "$(requests HEAD)" "HEAD blob sha256:$WHOLE HEAD manifest $WHOLE_TAG ")"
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

echo "case: a run with no GITHUB_TOKEN"
fixture no-push-credential whole
run_mirror GITHUB_TOKEN=
check "fails" "$(is "$status" 1)"
check "refuses in one sentence" \
  "$(is "$out" '::error file=.github/ci-tools.yaml::this run has no GITHUB_ACTOR and GITHUB_TOKEN to mint a push token from, and it writes to the package image-publish.yaml'"'"'s ci-images job logs in to, so it reads nothing and fills nothing.')"
check "and reads nothing at all" "$(is "$(cat "$log")" "")"

echo "case: a row whose second source this repository reads from no service"
# Each row's word is read inside the loop, where a read that fails stops the run. Read outside
# it, in the list of a `for`, that failure would be no failure at all under errexit, and every
# row of the manifest would be reported as one that needs no copy.
fixture second-source-unknown whole odd
cp "$work/payloads/whole.tar.gz" "$state/blobs/sha256:$WHOLE"
printf 'a manifest\n' > "$state/manifests/$WHOLE_TAG"
run_mirror
check "fails" "$(is "$status" 1)"
check "naming the row and the word" \
  "$(contains "$out" "^::error::ci-tools: odd: the manifest's second_source is 's3', and this file reads github-release, ghcr-mirror, npm, pypi, pulumi-releases and helm-releases\$")"
check "stops at that row, after the row before it was read" \
  "$(contains "$out" "^held whole sha256:$WHOLE ($WHOLE_TAG)\$")"
check "says of no row that it needs no copy" "$(is "$(contains "$out" 'needs no copy')" false)"
check "and prints no summary line" "$(is "$(contains "$out" 'row(s) held')" false)"

summary "mirror-ci-tools.sh"
