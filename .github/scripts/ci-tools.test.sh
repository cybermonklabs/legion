#!/usr/bin/env bash
set -euo pipefail
shopt -s inherit_errexit

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
repository=$(cd "$script_dir/../.." && pwd)
helper="$script_dir/ci-tools.sh"
work=$(mktemp -d)
servers=()
trap 'for server in ${servers[@]+"${servers[@]}"}; do kill "$server" 2>/dev/null || true; done; rm -rf "$work"' EXIT

# shellcheck source=.github/scripts/test-lib.sh
source "$script_dir/test-lib.sh"

REGISTRY=ghcr.io/example/fixture/ci
REGISTRY_PATH=example/fixture/ci

manifest="$work/ci-tools.yaml"
runner_temp="$work/runner-temp"
mkdir -p "$runner_temp" "$work/payloads" "$work/dest" "$work/bin"

curl_arguments="$work/curl-arguments"

forwarding_curl="$work/forwarding-curl"
real_curl=$(command -v curl)
cat > "$work/bin/curl" <<SH
#!/usr/bin/env bash
printf '%s\n' "\$@" > "$curl_arguments"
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

mktemp_control="$work/mktemp-control"
mktemp_answer="$runner_temp/mktemp-answer"
real_mktemp=$(command -v mktemp)
cat > "$work/bin/mktemp" <<SH
#!/usr/bin/env bash
if [ -s "$mktemp_control" ]; then
  read -r row target < "$mktemp_control"
  for argument in "\$@"; do
    case "\$argument" in
      */ci-tools-\$row.XXXXXX)
        ln -sfn "\$target" "$mktemp_answer"
        printf '%s\n' "$mktemp_answer"
        exit 0
        ;;
    esac
  done
fi
exec "$real_mktemp" "\$@"
SH
chmod 0755 "$work/bin/mktemp"

printf 'the bytes a release asset would hold\n' > "$work/payloads/tarred"
printf 'jj, the binary inside a release tarball\n' > "$work/payloads/jjlike"
printf 'the bun binary an install puts on PATH\n' > "$work/payloads/packaged"

corrupt() {
  local from=$1 to=$2
  cp -- "$from" "$to"
  printf 'X' | dd of="$to" bs=1 seek=0 conv=notrunc status=none
}
corrupt "$work/payloads/tarred" "$work/payloads/tarred.changed"
corrupt "$work/payloads/jjlike" "$work/payloads/jjlike.changed"
corrupt "$work/payloads/packaged" "$work/payloads/packaged.changed"

digest_of() { sha256sum -- "$1" | awk '{ print $1 }'; }

TARRED=$(digest_of "$work/payloads/tarred")
JJLIKE=$(digest_of "$work/payloads/jjlike")
PACKAGED=$(digest_of "$work/payloads/packaged")
TARRED_CHANGED=$(digest_of "$work/payloads/tarred.changed")
JJLIKE_CHANGED=$(digest_of "$work/payloads/jjlike.changed")
PACKAGED_CHANGED=$(digest_of "$work/payloads/packaged.changed")

mkdir -p "$work/npm-build/package/bin" "$work/npm-build/package/doc"
cp "$work/payloads/packaged" "$work/npm-build/package/bin/packaged"
tar -czf "$work/payloads/packaged.tgz" -C "$work/npm-build" package/bin/packaged
cp "$work/payloads/packaged.changed" "$work/npm-build/package/bin/packaged"
tar -czf "$work/payloads/packaged.changed.tgz" -C "$work/npm-build" package/bin/packaged
printf 'the package readme, which is no binary\n' > "$work/npm-build/package/doc/README"
tar -czf "$work/payloads/packaged.no-member.tgz" -C "$work/npm-build" package/doc/README

printf 'the uv-like binary a tarball and a wheel both hold\n' > "$work/payloads/wheeled"
WHEELED=$(digest_of "$work/payloads/wheeled")
mkdir -p "$work/wheel-build/wheeled-7.0.0" "$work/wheel-build/wheeled-7.0.0.data/scripts" \
  "$work/wheel-build/wheeled-7.0.0.dist-info"
cp "$work/payloads/wheeled" "$work/wheel-build/wheeled-7.0.0/wheeled"
cp "$work/payloads/wheeled" "$work/wheel-build/wheeled-7.0.0.data/scripts/wheeled"
printf 'Name: wheeled\n' > "$work/wheel-build/wheeled-7.0.0.dist-info/METADATA"
tar -czf "$work/payloads/wheeled.tar.gz" -C "$work/wheel-build" wheeled-7.0.0/wheeled
printf 'a release note the pinned tarball does not hold\n' > "$work/wheel-build/wheeled-7.0.0/NOTES"
tar -czf "$work/payloads/wheeled.other.tar.gz" -C "$work/wheel-build" \
  wheeled-7.0.0/wheeled wheeled-7.0.0/NOTES
WHEELED_TARBALL=$(digest_of "$work/payloads/wheeled.tar.gz")
WHEELED_OTHER=$(digest_of "$work/payloads/wheeled.other.tar.gz")

zip_of() {
  local archive=$1
  shift
  PYTHONDONTWRITEBYTECODE=1 python3 - "$archive" "$work/wheel-build" "$@" <<'PY'
import sys
import zipfile

archive, root = sys.argv[1:3]
with zipfile.ZipFile(archive, "w") as held:
    for member in sys.argv[3:]:
        held.write(f"{root}/{member}", member)
PY
}
zip_of "$work/payloads/wheeled.whl" \
  wheeled-7.0.0.data/scripts/wheeled wheeled-7.0.0.dist-info/METADATA
zip_of "$work/payloads/wheeled.no-member.whl" wheeled-7.0.0.dist-info/METADATA

cp "$work/payloads/wheeled.whl" "$work/payloads/wheeled.damaged.whl"
PYTHONDONTWRITEBYTECODE=1 python3 - "$work/payloads/wheeled.damaged.whl" \
  wheeled-7.0.0.data/scripts/wheeled <<'PY'
import sys
import zipfile
from pathlib import Path

archive, member = sys.argv[1:3]
with zipfile.ZipFile(archive) as held, held.open(member) as source:
    payload = source.read()
bytes_of = Path(archive).read_bytes()
last = bytes_of.rindex(payload) + len(payload) - 1
Path(archive).write_bytes(bytes_of[:last] + bytes([bytes_of[last] ^ 0x01]) + bytes_of[last + 1:])
PY

cp "$work/payloads/wheeled.whl" "$work/payloads/wheeled.flagged.whl"
cp "$work/payloads/wheeled.whl" "$work/payloads/wheeled.method.whl"
PYTHONDONTWRITEBYTECODE=1 python3 - wheeled-7.0.0.data/scripts/wheeled \
  "$work/payloads/wheeled.flagged.whl" "$work/payloads/wheeled.method.whl" <<'PY'
import struct
import sys
from pathlib import Path

member = sys.argv[1].encode()
flagged, methoded = (Path(name) for name in sys.argv[2:4])


def header_of(body: bytearray) -> int:
    """Where that member's own central-directory header begins, headers being walked in
    order: the last one in the file belongs to whichever member was written last."""
    at = body.find(b"PK\x01\x02")
    while at != -1:
        length, extra, comment = struct.unpack_from("<HHH", body, at + 28)
        if bytes(body[at + 46:at + 46 + length]) == member:
            return at
        at = body.find(b"PK\x01\x02", at + 46 + length + extra + comment)
    raise SystemExit(f"no central-directory header for {member!r}")


def patch(archive: Path, offset: int, value: int) -> None:
    body = bytearray(archive.read_bytes())
    struct.pack_into("<H", body, header_of(body) + offset, value)
    archive.write_bytes(bytes(body))


# +8 is the general purpose bit flag, whose bit 0 is the encrypted flag; +10 is the
# compression method, and 99 is no method python3 has.
body = bytearray(flagged.read_bytes())
patch(flagged, 8, struct.unpack_from("<H", body, header_of(body) + 8)[0] | 0x0001)
patch(methoded, 10, 99)
PY

mkdir -p "$work/plugin-build" "$work/tarmember-build"
printf 'the provider plugin binary, archive and all\n' > "$work/plugin-build/pulumi-resource-plugin"
tar -czf "$work/payloads/plugin.tar.gz" -C "$work/plugin-build" pulumi-resource-plugin
PLUGIN=$(digest_of "$work/payloads/plugin.tar.gz")
cp "$work/payloads/jjlike" "$work/tarmember-build/jjlike"
tar -czf "$work/payloads/tarmembered.tar.gz" -C "$work/tarmember-build" ./jjlike
cp "$work/payloads/tarmembered.tar.gz" "$work/payloads/tarmembered.damaged.tar.gz"
PYTHONDONTWRITEBYTECODE=1 python3 - "$work/payloads/tarmembered.damaged.tar.gz" <<'PY'
import sys
from pathlib import Path

archive = Path(sys.argv[1])
body = archive.read_bytes()
archive.write_bytes(body[:-1] + bytes([body[-1] ^ 0x01]))
PY

TAR_WHY='(tar exit 2); what tar printed on stderr above says why'

WRITE_WHY="this run could not write $mktemp_answer (curl exit 23), which says nothing about any source or the bytes it serves — refusing"

mkdir -p "$work/cli-build"
printf 'the CLI two services serve the same bytes of\n' > "$work/cli-build/clitool"
tar -czf "$work/payloads/clitool.tar.gz" -C "$work/cli-build" clitool
CLITOOL=$(digest_of "$work/payloads/clitool.tar.gz")

ASSET_PATH=github/example/tarred/releases/download/v1.0.0/tarred.tar.gz
WHEELED_ASSET_PATH=github/example/wheeled/releases/download/v7.0.0/wheeled.tar.gz
PLUGIN_ASSET_PATH=github/example/plugin/releases/download/v8.0.0/plugin-v8.0.0-linux-amd64.tar.gz
WHEEL_PATH=url/packages/py3/w/wheeled/wheeled-7.0.0-py3-none-any.whl
PLUGIN_URL_PATH=url/plugins/plugin-v8.0.0-linux-amd64.tar.gz
TARMEMBER_URL_PATH=url/plugins/tarmembered-v9.0.0-linux-amd64.tar.gz
CLITOOL_URL_PATH=url/releases/sdk/clitool-v10.0.0-linux-x64.tar.gz
CLITOOL_ASSET_PATH=github/example/clitool/releases/download/v10.0.0/clitool-v10.0.0-linux-x64.tar.gz
cat > "$manifest" <<YAML
registry: $REGISTRY

tools:
  - name: tarred
    version: 1.0.0
    digest: $TARRED
    digest_of: the fixture's release tarball, whole
    primary_source: github-release
    primary: https://github.com/example/tarred/releases/download/v1.0.0/tarred.tar.gz
    primary_digest: ""
    primary_digest_of: ""
    primary_member: ""
    second_source: ghcr-mirror
    max_time: 7
    mirror_from: https://github.com/example/tarred/releases/download/v1.0.0/tarred.tar.gz
    mirror_member: ""
  - name: jjlike
    version: 2.0.0
    digest: $JJLIKE
    digest_of: the binary inside the fixture's release tarball
    primary_source: github-release
    primary: ""
    primary_digest: ""
    primary_digest_of: ""
    primary_member: ""
    second_source: ghcr-mirror
    max_time: 7
    mirror_from: https://github.com/example/jjlike/releases/download/v2.0.0/jjlike.tar.gz
    mirror_member: ./jjlike
  - name: packaged
    version: 3.0.0
    digest: $PACKAGED
    digest_of: the binary the package holds
    primary_source: github-release
    primary: ""
    primary_digest: ""
    primary_digest_of: ""
    primary_member: ""
    second_source: npm
    max_time: 7
    npm_package: "@fixture/packaged"
    npm_member: package/bin/packaged
  # A row whose primary: the manifest leaves null, which is how a reader finds Python's own
  # None where an empty string belongs. Its bytes are the tarred row's, so the copy the origin
  # already holds serves it.
  - name: nullprimary
    version: 4.0.0
    digest: $TARRED
    digest_of: the fixture's release tarball, whole
    primary_source: github-release
    primary:
    primary_digest: ""
    primary_digest_of: ""
    primary_member: ""
    second_source: ghcr-mirror
    max_time: 7
    mirror_from: https://github.com/example/nullprimary/releases/download/v4.0.0/nullprimary.tar.gz
    mirror_member: ""
  # A row whose second source is a word this repository does not write, which no reader of a
  # source word may print.
  - name: oddsource
    version: 5.0.0
    digest: $TARRED
    digest_of: the fixture's release tarball, whole
    primary_source: github-release
    primary: ""
    primary_digest: ""
    primary_digest_of: ""
    primary_member: ""
    second_source: s3
    max_time: 7
  # The pulumi CLI's shape: the primary is a service of its own and the second source is the
  # release asset of the same tarball, so each side is a word and a URL of its own.
  - name: clitool
    version: 10.0.0
    digest: $CLITOOL
    digest_of: the CLI tarball, whole
    primary_source: pulumi-releases
    primary: https://get.example.com/releases/sdk/clitool-v10.0.0-linux-x64.tar.gz
    primary_digest: ""
    primary_digest_of: ""
    primary_member: ""
    second_source: github-release
    second_url: https://github.com/example/clitool/releases/download/v10.0.0/clitool-v10.0.0-linux-x64.tar.gz
    second_member: ""
    max_time: 7
  # A row whose primary_source is a word this file reads as a second source and as no row's
  # primary, which is refused by the side it is written on.
  - name: oddprimary
    version: 11.0.0
    digest: $TARRED
    digest_of: the fixture's release tarball, whole
    primary_source: ghcr-mirror
    primary: https://github.com/example/oddprimary/releases/download/v11.0.0/oddprimary.tar.gz
    primary_digest: ""
    primary_digest_of: ""
    primary_member: ""
    second_source: ghcr-mirror
    max_time: 7
  # uv's shape: the row's digest is of the binary, the primary serves a tarball holding it
  # under one member, and PyPI serves a wheel holding it under another.
  - name: wheeled
    version: 7.0.0
    digest: $WHEELED
    digest_of: the binary the fixture's release tarball and its wheel both hold
    primary_source: github-release
    primary: https://github.com/example/wheeled/releases/download/v7.0.0/wheeled.tar.gz
    primary_digest: $WHEELED_TARBALL
    primary_digest_of: the release tarball wheeled-7.0.0.tar.gz, whole
    primary_member: wheeled-7.0.0/wheeled
    second_source: pypi
    second_url: https://files.example.org/packages/py3/w/wheeled/wheeled-7.0.0-py3-none-any.whl
    second_member: wheeled-7.0.0.data/scripts/wheeled
    max_time: 7
  # The provider plugin's shape: one service serves the whole archive the row pins, at an
  # address of its own.
  - name: plugin
    version: 8.0.0
    digest: $PLUGIN
    digest_of: the plugin tarball, whole
    primary_source: github-release
    primary: https://github.com/example/plugin/releases/download/v8.0.0/plugin-v8.0.0-linux-amd64.tar.gz
    primary_digest: ""
    primary_digest_of: ""
    primary_member: ""
    second_source: pulumi-releases
    second_url: https://releases.example.com/plugins/plugin-v8.0.0-linux-amd64.tar.gz
    second_member: ""
    # The one row whose bound is not the 7 every other row carries. The ladder case fetches
    # this row after a row of 7 and holds the `--max-time` each call was handed to that row's
    # own value, which is what shows the bound follows the row and is no constant.
    max_time: 11
  # A row whose second source serves a .tar.gz it names a member of, which is the member rule on
  # an archive that is no wheel. A third party fetches its primary bytes, as Bun's does.
  - name: tarmembered
    version: 9.0.0
    digest: $JJLIKE
    digest_of: the binary inside the tarball the second source serves
    primary_source: github-release
    primary: ""
    primary_digest: ""
    primary_digest_of: ""
    primary_member: ""
    second_source: pulumi-releases
    second_url: https://releases.example.com/plugins/tarmembered-v9.0.0-linux-amd64.tar.gz
    second_member: ./jjlike
    max_time: 7
YAML

cat > "$work/origin.py" <<'PY'
import http.server
import json
import os
import socketserver
import sys

root, portfile, logfile = sys.argv[1:4]


class Handler(http.server.SimpleHTTPRequestHandler):
    def __init__(self, *args, **kwargs):
        super().__init__(*args, directory=root, **kwargs)

    def record(self):
        with open(logfile, "a") as log:
            log.write(self.path + "\n")
        with open(logfile + ".auth", "a") as log:
            log.write(self.path + " " + (self.headers.get("Authorization") or "none") + "\n")
        headers = [
            (name, "127.0.0.1:<port>" if name.lower() == "host"
             and value == f"127.0.0.1:{self.server.server_address[1]}" else value)
            for name, value in self.headers.raw_items()
        ]
        with open(logfile + ".wire", "a") as log:
            log.write(json.dumps([self.command, self.path, self.request_version, headers]) + "\n")

    def redirected(self):
        """Answers the redirect `<file>.redirect` writes, where there is one, and says whether it did."""
        redirect = self.translate_path(self.path) + ".redirect"
        if not os.path.isfile(redirect):
            return False
        with open(redirect) as handle:
            status, *location = handle.read().split()
        self.send_response(int(status))
        if location:
            self.send_header("Location", location[0])
        self.send_header("Content-Length", "0")
        self.end_headers()
        return True

    def do_GET(self):
        self.record()
        if not self.redirected():
            super().do_GET()

    def do_HEAD(self):
        self.record()
        if not self.redirected():
            super().do_HEAD()

    def log_message(self, *args):
        pass


socketserver.TCPServer.allow_reuse_address = True
with socketserver.TCPServer(("127.0.0.1", 0), Handler) as server:
    with open(portfile, "w") as handle:
        handle.write(str(server.server_address[1]))
    server.serve_forever()
PY

origin() {
  local name=$1 waited=0
  root="$work/origins/$name/root"
  log="$work/origins/$name/requests.log"
  if [ -e "$work/origins/$name" ]; then
    echo "  FAIL: the origin name '$name' is already taken by an earlier case" >&2
    return 1
  fi
  mkdir -p "$root/$(dirname "$ASSET_PATH")" "$root/$(dirname "$WHEELED_ASSET_PATH")" \
    "$root/$(dirname "$PLUGIN_ASSET_PATH")" "$root/$(dirname "$CLITOOL_ASSET_PATH")" \
    "$root/$(dirname "$WHEEL_PATH")" "$root/$(dirname "$PLUGIN_URL_PATH")" \
    "$root/$(dirname "$CLITOOL_URL_PATH")" "$root/ghcr/v2/$REGISTRY_PATH/blobs" \
    "$root/npm/@fixture/packaged/-"
  : > "$log"
  cp "$work/payloads/tarred" "$root/$ASSET_PATH"
  printf '{"token":"fixture-token"}\n' > "$root/ghcr/token"
  cp "$work/payloads/tarred" "$root/ghcr/v2/$REGISTRY_PATH/blobs/sha256:$TARRED"
  cp "$work/payloads/jjlike" "$root/ghcr/v2/$REGISTRY_PATH/blobs/sha256:$JJLIKE"
  cp "$work/payloads/wheeled.tar.gz" "$root/$WHEELED_ASSET_PATH"
  cp "$work/payloads/plugin.tar.gz" "$root/$PLUGIN_ASSET_PATH"
  cp "$work/payloads/clitool.tar.gz" "$root/$CLITOOL_ASSET_PATH"
  cp "$work/payloads/wheeled.whl" "$root/$WHEEL_PATH"
  cp "$work/payloads/plugin.tar.gz" "$root/$PLUGIN_URL_PATH"
  cp "$work/payloads/tarmembered.tar.gz" "$root/$TARMEMBER_URL_PATH"
  cp "$work/payloads/clitool.tar.gz" "$root/$CLITOOL_URL_PATH"
  cp "$work/payloads/packaged.tgz" "$root/npm/@fixture/packaged/-/packaged-3.0.0.tgz"
  python3 "$work/origin.py" "$root" "$work/origins/$name/port" "$log" &
  servers+=("$!")
  while [ ! -s "$work/origins/$name/port" ]; do
    if [ "$waited" -gt 100 ]; then
      echo "  FAIL: the origin '$name' did not write its port" >&2
      return 1
    fi
    sleep 0.1
    waited=$((waited + 1))
  done
  base="http://127.0.0.1:$(cat "$work/origins/$name/port")"
}

redirect_http=1
curl_home=""
ar_ghcr=''
ar_npm=''
ar_token_url=''
run() {
  local -a home=()
  [ -z "$curl_home" ] || home=(HOME="$curl_home" CURL_HOME="$curl_home" XDG_CONFIG_HOME="$curl_home")
  set +e
  out=$(env CI_TOOLS_MANIFEST="$manifest" \
    CI_TOOLS_GITHUB_BASE="$base/github" \
    CI_TOOLS_GHCR_BASE="$base/ghcr" \
    CI_TOOLS_NPM_BASE="$base/npm" \
    CI_TOOLS_URL_BASE="$base/url" \
    CI_TOOLS_AR_GHCR="$ar_ghcr" \
    CI_TOOLS_AR_NPM="$ar_npm" \
    CI_TOOLS_AR_TOKEN_URL="$ar_token_url" \
    CI_TOOLS_REDIRECT_HTTP="$redirect_http" \
    ${home[@]+"${home[@]}"} \
    PATH="$work/bin:$PATH" \
    RUNNER_TEMP="$runner_temp" \
    bash -euo pipefail -c 'source "$1"; "$2" "${@:3}"' bash "$helper" "$@" 2>&1)
  status=$?
  set -e
}

run_with_mktemp() {
  printf '%s %s\n' "$1" "$2" > "$mktemp_control"
  run "${@:3}"
  rm -f -- "$mktemp_control"
}

run_real() {
  set +e
  out=$(env -u CI_TOOLS_MANIFEST RUNNER_TEMP="$runner_temp" \
    bash -euo pipefail -c 'source "$1"; "$2" "${@:3}"' bash "$helper" "$@" 2>&1)
  status=$?
  set -e
}

asked_for() { grep -q "^$2" "$1" && echo true || echo false; }

nothing_at() { [ -e "$1" ] && echo false || echo true; }

temporary_files() { find "$runner_temp" -mindepth 1 | sort; }

RECORDED_TEMPORARY_FILE='<the temporary file this run named>'

recorded_ladder() {
  local argument number=0
  while IFS= read -r argument; do
    number=$((number + 1))
    [ "$number" -ne 10 ] || argument=$RECORDED_TEMPORARY_FILE
    printf '%s\n' "$argument"
  done < "$curl_arguments"
}

pinned_ladder() {
  printf -- '%s\n' -fsSL --retry 7 --retry-all-errors --retry-max-time 60 --max-time "$1" -o
}

whole_record() {
  pinned_ladder "$1"
  printf '%s\n' "$RECORDED_TEMPORARY_FILE" "$2"
}

echo "case: github-release — the primary serves the bytes"
origin primary-serves
dest="$work/dest/primary-serves"
run ci_tools_fetch tarred "$dest"
check "exits 0" "$(is "$status" 0)"
check "the destination holds the bytes" "$(is "$(digest_of "$dest")" "$TARRED")"
check "names the source that served them" \
  "$(contains "$out" "^ci-tools: tarred: github-release served the bytes, sha256 $TARRED$")"
check "read the release asset" "$(is "$(asked_for "$log" "/github/")" true)"
check "and read no second source" "$(is "$(asked_for "$log" "/ghcr/")" false)"
check "and left no temporary file" "$(is "$(temporary_files)" "")"

echo "case: the retry ladder every fetch is made under"
origin curl-ladder
dest="$work/dest/curl-ladder"
run ci_tools_fetch tarred "$dest"
ladder=$(recorded_ladder)
check "the fetch exits 0, so the record is that primary's own call" "$(is "$status" 0)"
run ci_tools_field tarred max_time
bound=$out
check "the whole record is the pinned ladder with the row's own bound, this run's temporary file and the URL the seam built" \
  "$(is "$ladder" "$(whole_record "$bound" "$base/$ASSET_PATH")")"
dest="$work/dest/curl-ladder-other-bound"
run ci_tools_fetch plugin "$dest"
other_ladder=$(recorded_ladder)
check "a second row, whose bound the manifest writes another value of, exits 0 too" \
  "$(is "$status" 0)"
run ci_tools_field plugin max_time
other_bound=$out
check "that row's bound is another than the first row's" \
  "$(is "$(is "$other_bound" "$bound")" false)"
check "and its record carries that bound and that row's own URL, so --max-time follows the row" \
  "$(is "$other_ladder" "$(whole_record "$other_bound" "$base/$PLUGIN_ASSET_PATH")")"
check "and neither fetch left a temporary file" "$(is "$(temporary_files)" "")"

echo "case: ghcr-mirror — the primary refuses and the copy serves the bytes"
origin primary-refuses
rm -- "$root/$ASSET_PATH"
dest="$work/dest/primary-refuses"
run ci_tools_fetch tarred "$dest"
check "exits 0" "$(is "$status" 0)"
check "the destination holds the bytes" "$(is "$(digest_of "$dest")" "$TARRED")"
check "says the primary did not serve them" \
  "$(contains "$out" '^ci-tools: tarred: github-release did not serve the bytes (curl exit 22); trying the second source$')"
check "names the source that did" \
  "$(contains "$out" "^ci-tools: tarred: ghcr-mirror served the bytes, sha256 $TARRED$")"
check "asked the package for an anonymous pull token" \
  "$(is "$(asked_for "$log" "/ghcr/token?service=ghcr.io&scope=repository:$REGISTRY_PATH:pull")" true)"
check "and for the blob the digest names" \
  "$(is "$(asked_for "$log" "/ghcr/v2/$REGISTRY_PATH/blobs/sha256:$TARRED")" true)"
check "the blob request carried the pull token as its bearer" \
  "$(is "$(grep -F "/ghcr/v2/$REGISTRY_PATH/blobs/sha256:$TARRED " "$log.auth")" \
    "/ghcr/v2/$REGISTRY_PATH/blobs/sha256:$TARRED Bearer fixture-token")"
check "the last call curl was handed is the blob request" \
  "$(is "$(grep -cxF "$base/ghcr/v2/$REGISTRY_PATH/blobs/sha256:$TARRED" "$curl_arguments" || true)" 1)"
check "and none of its arguments holds the token, which it read on standard input" \
  "$(is "$(grep -c fixture-token "$curl_arguments" || true)" 0)"
check "and left no temporary file" "$(is "$(temporary_files)" "")"

echo "case: ghcr-mirror — the package answers the blob with a redirect to another origin"
origin blob-store
store_base=$base
store_log=$log
origin blob-redirect
rm -- "$root/$ASSET_PATH"
blob_path="/ghcr/v2/$REGISTRY_PATH/blobs/sha256:$TARRED"
printf '307 %s\n' "$store_base$blob_path" > "$root$blob_path.redirect"
run ci_tools_field tarred max_time
bound=$out
dest="$work/dest/blob-redirect"
: > "$forwarding_curl"
run ci_tools_fetch tarred "$dest"
rm -f -- "$forwarding_curl"
check "exits 0" "$(is "$status" 0)"
check "the destination holds the bytes" "$(is "$(digest_of "$dest")" "$TARRED")"
check "names the copy as the source that served them" \
  "$(contains "$out" "^ci-tools: tarred: ghcr-mirror served the bytes, sha256 $TARRED$")"
check "the blob request carried the pull token to the package" \
  "$(is "$(grep -F "$blob_path " "$log.auth")" "$blob_path Bearer fixture-token")"
check "the store was asked for the blob once, with no Authorization header" \
  "$(is "$(cat "$store_log.auth")" "$blob_path none")"
check "by a call handed the pinned ladder, the protocols it may use and the store's address alone" \
  "$(is "$(recorded_ladder)" "$({ pinned_ladder "$bound"; printf '%s\n' "$RECORDED_TEMPORARY_FILE" --proto =http,https "$store_base$blob_path"; })")"
check "and left no temporary file" "$(is "$(temporary_files)" "")"

echo "case: ghcr-mirror — a blob redirect to an address that is not https is refused"
origin blob-scheme-store
store_base=$base
store_log=$log
origin blob-scheme
rm -- "$root/$ASSET_PATH"
for target in "file:///etc/hostname" "gopher://127.0.0.1:1/1x"; do
  printf '307 %s\n' "$target" > "$root$blob_path.redirect"
  dest="$work/dest/blob-scheme-${target%%:*}"
  authority=${target#*://}
  run ci_tools_fetch tarred "$dest"
  check "a 307 to $target fails" "$(is "$status" 1)"
  check "and names the redirect it refused, by its scheme and host alone" \
    "$(contains "$out" "the blob request answered 307, a redirect to ${target%%://*}://${authority%%/*}, which")"
  check "and the scheme it reads a store at" "$(contains "$out" "which this run does not follow: it reads a store at an https address alone")"
  check "and nothing is at the destination" "$(nothing_at "$dest")"
  check "and no temporary file is left" "$(is "$(temporary_files)" "")"
done
printf '307 %s\n' "$store_base$blob_path" > "$root$blob_path.redirect"
redirect_http=""
run ci_tools_fetch tarred "$work/dest/blob-scheme-http"
redirect_http=1
check "a 307 to an http store, without CI_TOOLS_REDIRECT_HTTP, fails" "$(is "$status" 1)"
check "and names that redirect" \
  "$(contains "$out" "the blob request answered 307, a redirect to $store_base, which this run does not follow: it reads a store at an https address alone")"
check "and the store was asked nothing" "$(is "$(cat "$store_log")" "")"
check "and nothing is at the destination" "$(nothing_at "$work/dest/blob-scheme-http")"

echo "case: a token request the package answers with a redirect to another origin"
origin token-elsewhere
elsewhere_base=$base
elsewhere_log=$log
printf '{"token":"elsewhere-token"}\n' > "$root/ghcr/token"
origin token-redirect
printf '302 %s\n' "$elsewhere_base/ghcr/token" > "$root/ghcr/token.redirect"
: > "$forwarding_curl"
run ci_tools_ghcr_token "" pull,push "fixture-actor:fixture-password"
rm -f -- "$forwarding_curl"
check "fails" "$(is "$status" 1)"
check "names the status and the origin it pointed at" \
  "$(is "$out" "the pull,push token request answered 302, a redirect to $elsewhere_base, which this run does not follow")"
check "the package was asked, with the credential" \
  "$(is "$(cat "$log.auth")" "/ghcr/token?service=ghcr.io&scope=repository:$REGISTRY_PATH:pull,push Basic $(printf 'fixture-actor:fixture-password' | base64)")"
check "the other origin was asked nothing" "$(is "$(cat "$elsewhere_log")" "")"
check "and left no temporary file" "$(is "$(temporary_files)" "")"

echo "case: a token request redirected elsewhere, under a .curlrc that names location-trusted"
curl_home="$work/curlrc-home"
mkdir -p "$curl_home"
printf 'location-trusted\n' > "$curl_home/.curlrc"
origin token-curlrc-elsewhere
elsewhere_base=$base
elsewhere_log=$log
printf '{"token":"elsewhere-token"}\n' > "$root/ghcr/token"
origin token-curlrc
printf '302 %s\n' "$elsewhere_base/ghcr/token" > "$root/ghcr/token.redirect"
run ci_tools_ghcr_token "" pull,push "fixture-actor:fixture-password"
curl_home=""
check "fails" "$(is "$status" 1)"
check "names the status and the origin it pointed at" \
  "$(is "$out" "the pull,push token request answered 302, a redirect to $elsewhere_base, which this run does not follow")"
check "the other origin was asked nothing" "$(is "$(cat "$elsewhere_log")" "")"

echo "case: ci_tools_registry_head — a HEAD the package answers, and one it redirects to the store"
origin head-store
store_base=$base
store_log=$log
origin head-redirect
head_url="$base$blob_path"
run ci_tools_registry_head fixture-token "$work/head-headers" "$head_url"
check "a blob the package holds answers 200" "$(is "$out" 200)"
check "to a HEAD that carried the token as its bearer" \
  "$(is "$(cat "$log.auth")" "$blob_path Bearer fixture-token")"
check "and the answer's headers are in the file it was given" \
  "$(is "$(grep -ci '^content-length:' "$work/head-headers" || true)" 1)"
printf '302 %s\n' "$store_base$blob_path" > "$root$blob_path.redirect"
: > "$forwarding_curl"
run ci_tools_registry_head fixture-token "$work/head-headers" "$head_url"
rm -f -- "$forwarding_curl"
check "a redirect to the store that holds the blob reads the store's 200" "$(is "$out" 200)"
check "the package was asked again with the token" \
  "$(is "$(tail -n 1 "$log.auth")" "$blob_path Bearer fixture-token")"
check "the store was asked once, with no Authorization header" \
  "$(is "$(cat "$store_log.auth")" "$blob_path none")"
check "by a call handed the protocols it may use and the store's address, and no header" \
  "$(is "$(cat "$curl_arguments")" "$(printf '%s\n' -sS --proto =http,https -o /dev/null -D "$work/head-headers" -w '%{http_code}' -I -L "$store_base$blob_path")")"
check "and the headers file holds the store's answer, the blob's own length" \
  "$(is "$(awk 'tolower($1) == "content-length:" { value = $2 } END { gsub(/\r/, "", value); print value }' "$work/head-headers")" "$(wc -c < "$work/payloads/tarred")")"
printf '302\n' > "$root$blob_path.redirect"
run ci_tools_registry_head fixture-token "$work/head-headers" "$head_url"
check "a redirect that names no address exits 0, so the caller reads its status" "$(is "$status" 0)"
check "and prints that status beside a refusal that names it" \
  "$(is "$out" "::error::ci-tools: a HEAD of $head_url answered 302, a redirect that names no address"$'\n'"302")"
check "and the store was asked nothing more" "$(is "$(cat "$store_log.auth")" "$blob_path none")"
check "and nothing is left under the runner's temporary directory" "$(is "$(temporary_files)" "")"
printf '302 %s\n' "file:///etc/hostname" > "$root$blob_path.redirect"
run ci_tools_registry_head fixture-token "$work/head-headers" "$head_url"
check "a redirect to a file:// address prints its status beside a refusal that names it" \
  "$(is "$out" "::error::ci-tools: a HEAD of $head_url answered 302, a redirect to file://, which this run does not follow: it reads a store at an https address alone"$'\n'"302")"
check "and the store was asked nothing more" "$(is "$(cat "$store_log.auth")" "$blob_path none")"
printf '302 %s\n' "$store_base$blob_path" > "$root$blob_path.redirect"
curl_home="$work/curlrc-home"
run ci_tools_registry_head fixture-token "$work/head-headers" "$head_url"
curl_home=""
check "under a .curlrc that names location-trusted, the redirect to the store reads its 200" "$(is "$out" 200)"
check "and the store was asked once more, again with no Authorization header" \
  "$(is "$(cat "$store_log.auth")" "$blob_path none"$'\n'"$blob_path none")"

echo "case: github-release — a release asset that redirects to another origin"
origin asset-store
asset_store_log=$log
asset_store_base=$base
origin asset-redirect
printf '302 %s\n' "$asset_store_base/$ASSET_PATH" > "$root/$ASSET_PATH.redirect"
dest="$work/dest/asset-redirect"
run ci_tools_fetch tarred "$dest"
check "exits 0" "$(is "$status" 0)"
check "the destination holds the bytes" "$(is "$(digest_of "$dest")" "$TARRED")"
check "names the primary as the source that served them" \
  "$(contains "$out" "^ci-tools: tarred: github-release served the bytes, sha256 $TARRED$")"
check "the release host was asked for the asset" "$(is "$(asked_for "$log" "/$ASSET_PATH")" true)"
check "and the origin it redirected to served it" "$(is "$(asked_for "$asset_store_log" "/$ASSET_PATH")" true)"
check "and no second source was read" "$(is "$(asked_for "$log" "/ghcr/")" false)"
check "and left no temporary file" "$(is "$(temporary_files)" "")"

echo "case: github-release — the primary serves one byte changed"
origin primary-changed
cp "$work/payloads/tarred.changed" "$root/$ASSET_PATH"
dest="$work/dest/primary-changed"
run ci_tools_fetch tarred "$dest"
check "fails" "$(is "$status" 1)"
check "names the source and both digests" \
  "$(contains "$out" "^::error::ci-tools: tarred: the bytes from github-release are not the pinned ones (pinned sha256 $TARRED, read sha256 $TARRED_CHANGED) — refusing$")"
check "the second source was not read" "$(is "$(asked_for "$log" "/ghcr/")" false)"
check "nothing is at the destination" "$(nothing_at "$dest")"
check "and no temporary file is left" "$(is "$(temporary_files)" "")"

echo "case: ghcr-mirror — the copy serves one byte changed"
origin mirror-changed
rm -- "$root/$ASSET_PATH"
cp "$work/payloads/tarred.changed" "$root/ghcr/v2/$REGISTRY_PATH/blobs/sha256:$TARRED"
dest="$work/dest/mirror-changed"
run ci_tools_fetch tarred "$dest"
check "fails" "$(is "$status" 1)"
check "names the source and both digests" \
  "$(contains "$out" "^::error::ci-tools: tarred: the bytes from ghcr-mirror are not the pinned ones (pinned sha256 $TARRED, read sha256 $TARRED_CHANGED) — refusing$")"
check "nothing is at the destination" "$(nothing_at "$dest")"
check "and no temporary file is left" "$(is "$(temporary_files)" "")"

echo "case: both sources refuse"
origin both-refuse
rm -- "$root/$ASSET_PATH" "$root/ghcr/v2/$REGISTRY_PATH/blobs/sha256:$TARRED"
dest="$work/dest/both-refuse"
run ci_tools_fetch tarred "$dest"
check "fails" "$(is "$status" 1)"
check "names both sources and what each did" \
  "$(contains "$out" '^::error::ci-tools: tarred: no source served the bytes; github-release: curl exit 22; ghcr-mirror: the blob request failed (curl exit 22)$')"
check "nothing is at the destination" "$(nothing_at "$dest")"
check "and no temporary file is left" "$(is "$(temporary_files)" "")"

echo "case: github-release — the primary's fetch cannot write the file this run gave it"
origin primary-write-error
dest="$work/dest/primary-write-error"
run_with_mktemp tarred "$work/dest" ci_tools_fetch tarred "$dest"
check "fails" "$(is "$status" 1)"
check "names this run and the file, and claims nothing of any source" \
  "$(contains "$out" "^::error::ci-tools: tarred: $WRITE_WHY$")"
check "and says of no source that it did not serve the bytes" \
  "$(is "$(contains "$out" 'did not serve the bytes')" false)"
check "curl asked the origin for the release asset" "$(is "$(asked_for "$log" "/github/")" true)"
check "and the second source was never read" "$(is "$(asked_for "$log" "/ghcr/")" false)"
check "nothing is at the destination" "$(nothing_at "$dest")"
check "and no temporary file is left" "$(is "$(temporary_files)" "")"

echo "case: github-release — ci_tools_fetch_primary cannot write the file this run gave it"
origin primary-only-write-error
dest="$work/dest/primary-only-write-error"
run_with_mktemp tarred "$work/dest" ci_tools_fetch_primary tarred "$dest"
check "fails" "$(is "$status" 1)"
check "is refused in the words the primary's write error is refused in" \
  "$(contains "$out" "^::error::ci-tools: tarred: $WRITE_WHY$")"
check "and says of no source that it did not serve the bytes" \
  "$(is "$(contains "$out" 'did not serve the bytes')" false)"
check "nothing is at the destination" "$(nothing_at "$dest")"
check "and no temporary file is left" "$(is "$(temporary_files)" "")"

echo "case: github-release — the second source's own fetch cannot write it either"
origin second-write-error
dest="$work/dest/second-write-error"
run_with_mktemp clitool "$work/dest" ci_tools_fetch_fallback clitool "$dest"
check "fails" "$(is "$status" 1)"
check "is refused in the words the primary's write error is refused in" \
  "$(contains "$out" "^::error::ci-tools: clitool: $WRITE_WHY$")"
check "and says of no source that it served nothing" \
  "$(is "$(contains "$out" 'no source served the bytes')" false)"
check "nothing is at the destination" "$(nothing_at "$dest")"
check "and no temporary file is left" "$(is "$(temporary_files)" "")"

echo "case: github-release — a destination that fills part way through the write"
origin enospc-mid-write
dest="$work/dest/enospc-mid-write"
run_with_mktemp tarred /dev/full ci_tools_fetch tarred "$dest"
check "fails" "$(is "$status" 1)"
check "is refused in the words every write error of this run is refused in" \
  "$(contains "$out" "^::error::ci-tools: tarred: $WRITE_WHY$")"
check "the release asset was asked for" \
  "$(is "$(asked_for "$log" "/github/")" true)"
check "and the second source was never read" "$(is "$(asked_for "$log" "/ghcr/")" false)"
check "nothing is at the destination" "$(nothing_at "$dest")"
check "and no temporary file is left" "$(is "$(temporary_files)" "")"

echo "case: github-release — a primary that does not serve the bytes still reads the second source"
origin primary-404-falls-through
rm -- "$root/$ASSET_PATH"
dest="$work/dest/primary-404-falls-through"
run ci_tools_fetch tarred "$dest"
check "exits 0" "$(is "$status" 0)"
check "the destination holds the bytes" "$(is "$(digest_of "$dest")" "$TARRED")"
check "says the primary did not serve them, and goes on" \
  "$(contains "$out" '^ci-tools: tarred: github-release did not serve the bytes (curl exit 22); trying the second source$')"
check "the second source served them" \
  "$(contains "$out" "^ci-tools: tarred: ghcr-mirror served the bytes, sha256 $TARRED$")"
check "the blob the digest names was read" \
  "$(is "$(asked_for "$log" "/ghcr/v2/$REGISTRY_PATH/blobs/sha256:$TARRED")" true)"
check "and no write error of this run was claimed" \
  "$(is "$(contains "$out" 'this run could not write')" false)"
check "and no temporary file is left" "$(is "$(temporary_files)" "")"

echo "case: ghcr-mirror — a row whose primary bytes a third party fetches"
origin third-party-primary
dest="$work/dest/third-party-primary"
run ci_tools_fetch_fallback jjlike "$dest"
check "the fallback exits 0" "$(is "$status" 0)"
check "the destination holds the bytes" "$(is "$(digest_of "$dest")" "$JJLIKE")"
check "names the source that served them" \
  "$(contains "$out" "^ci-tools: jjlike: ghcr-mirror served the bytes, sha256 $JJLIKE$")"
dest="$work/dest/third-party-primary-fetch"
run ci_tools_fetch jjlike "$dest"
check "ci_tools_fetch of the same row exits 0" "$(is "$status" 0)"
check "naming the same source" \
  "$(contains "$out" "^ci-tools: jjlike: ghcr-mirror served the bytes, sha256 $JJLIKE$")"
check "and neither read a release asset" "$(is "$(asked_for "$log" "/github/")" false)"
check "and left no temporary file" "$(is "$(temporary_files)" "")"

echo "case: ghcr-mirror — that row's copy serves one byte changed"
origin third-party-changed
cp "$work/payloads/jjlike.changed" "$root/ghcr/v2/$REGISTRY_PATH/blobs/sha256:$JJLIKE"
dest="$work/dest/third-party-changed"
run ci_tools_fetch_fallback jjlike "$dest"
check "fails" "$(is "$status" 1)"
check "names the source and both digests" \
  "$(contains "$out" "^::error::ci-tools: jjlike: the bytes from ghcr-mirror are not the pinned ones (pinned sha256 $JJLIKE, read sha256 $JJLIKE_CHANGED) — refusing$")"
check "nothing is at the destination" "$(nothing_at "$dest")"
check "and no temporary file is left" "$(is "$(temporary_files)" "")"

echo "case: npm — the package serves the bytes"
origin npm-serves
dest="$work/dest/npm-serves"
run ci_tools_fetch packaged "$dest"
check "exits 0" "$(is "$status" 0)"
check "the destination holds the member's bytes" "$(is "$(digest_of "$dest")" "$PACKAGED")"
check "names the source that served them" \
  "$(contains "$out" "^ci-tools: packaged: npm served the bytes, sha256 $PACKAGED$")"
check "read the package tarball" \
  "$(is "$(asked_for "$log" "/npm/@fixture/packaged/-/packaged-3.0.0.tgz")" true)"
check "and left no temporary file" "$(is "$(temporary_files)" "")"

echo "case: npm — the package serves one byte changed"
origin npm-changed
cp "$work/payloads/packaged.changed.tgz" "$root/npm/@fixture/packaged/-/packaged-3.0.0.tgz"
dest="$work/dest/npm-changed"
run ci_tools_fetch_fallback packaged "$dest"
check "fails" "$(is "$status" 1)"
check "names the source and both digests" \
  "$(contains "$out" "^::error::ci-tools: packaged: the bytes from npm are not the pinned ones (pinned sha256 $PACKAGED, read sha256 $PACKAGED_CHANGED) — refusing$")"
check "nothing is at the destination" "$(nothing_at "$dest")"
check "and no temporary file is left" "$(is "$(temporary_files)" "")"

echo "case: npm — the registry refuses"
origin npm-refuses
rm -- "$root/npm/@fixture/packaged/-/packaged-3.0.0.tgz"
dest="$work/dest/npm-refuses"
run ci_tools_fetch packaged "$dest"
check "fails" "$(is "$status" 1)"
check "names the source and what it did" \
  "$(contains "$out" '^::error::ci-tools: packaged: no source served the bytes; npm: the package tarball request failed (curl exit 22)$')"
check "and names no release asset it never had" "$(is "$(contains "$out" 'github-release')" false)"
check "nothing is at the destination" "$(nothing_at "$dest")"
check "and no temporary file is left" "$(is "$(temporary_files)" "")"

echo "case: ci_tools_digest and ci_tools_field"
base="http://127.0.0.1:1"
run ci_tools_digest tarred
check "ci_tools_digest prints the row's digest" "$(is "$out" "$TARRED")"
check "and exits 0" "$(is "$status" 0)"
run ci_tools_field packaged npm_package
check "ci_tools_field prints the field asked for" "$(is "$out" "@fixture/packaged")"
run ci_tools_field jjlike primary
check "an empty field is an empty line, not a failure" "$(is "$status" 0)"
check "and prints nothing" "$(is "$out" "")"
run ci_tools_digest crane
check "an unknown row fails" "$(is "$status" 1)"
check "naming the row and what the manifest holds" \
  "$(contains "$out" "^::error::ci-tools: crane: $manifest holds no row of that name (it holds: clitool, jjlike, nullprimary, oddprimary, oddsource, packaged, plugin, tarmembered, tarred, wheeled)$")"
run ci_tools_field tarred npm_package
check "a field this row does not carry fails" "$(is "$status" 1)"
check "naming the row and the field" \
  "$(contains "$out" "^::error::ci-tools: tarred: this row of the manifest carries no field 'npm_package'")"

echo "case: a field the manifest leaves null"
origin null-primary
dest="$work/dest/null-primary"
run ci_tools_field nullprimary primary
check "the field is empty" "$(is "$out" "")"
check "and reading it exits 0" "$(is "$status" 0)"
run ci_tools_fetch nullprimary "$dest"
check "the fetch exits 0" "$(is "$status" 0)"
check "the destination holds the bytes" "$(is "$(digest_of "$dest")" "$TARRED")"
check "and the line names the second source" \
  "$(contains "$out" "^ci-tools: nullprimary: ghcr-mirror served the bytes, sha256 $TARRED$")"
check "nothing is said of a primary this row has not" \
  "$(is "$(contains "$out" 'github-release')" false)"
check "no release asset was asked for" "$(is "$(asked_for "$log" "/github/")" false)"
check "and the blob the digest names was" \
  "$(is "$(asked_for "$log" "/ghcr/v2/$REGISTRY_PATH/blobs/sha256:$TARRED")" true)"
check "and no temporary file is left" "$(is "$(temporary_files)" "")"

echo "case: ci_tools_source_name"
base="http://127.0.0.1:1"
run ci_tools_source_name tarred primary
check "the primary of a row that holds one is github-release" "$(is "$out" "github-release")"
run ci_tools_source_name packaged primary
check "and so is the primary of a row a third party fetches" "$(is "$out" "github-release")"
run ci_tools_source_name tarred second
check "the second source is the row's own word" "$(is "$out" "ghcr-mirror")"
run ci_tools_source_name packaged second
check "for an npm row too" "$(is "$out" "npm")"
run ci_tools_source_name oddsource second
check "a word no second source is read from fails" "$(is "$status" 1)"
check "naming the row, the word and the six" \
  "$(contains "$out" "^::error::ci-tools: oddsource: the manifest's second_source is 's3', and this file reads github-release, ghcr-mirror, npm, pypi, pulumi-releases and helm-releases$")"
run ci_tools_source_name clitool primary
check "a primary that is no release asset is the row's own word" "$(is "$out" "pulumi-releases")"
run ci_tools_source_name clitool second
check "and a second source that is one says so" "$(is "$out" "github-release")"
run ci_tools_source_name wheeled second
check "a pypi row's second source is its own word" "$(is "$out" "pypi")"
run ci_tools_source_name plugin second
check "and a pulumi-releases row's is its own" "$(is "$out" "pulumi-releases")"
run ci_tools_source_name oddprimary primary
check "a word no primary is read with fails" "$(is "$status" 1)"
check "naming the row, the field and the words a primary is written in" \
  "$(contains "$out" "^::error::ci-tools: oddprimary: the manifest's primary_source is 'ghcr-mirror', and this file reads github-release, pypi, pulumi-releases and helm-releases as a primary$")"
run ci_tools_fetch oddprimary "$work/dest/oddprimary"
check "and the fetch of that row fails" "$(is "$status" 1)"
check "with the same sentence" \
  "$(contains "$out" "^::error::ci-tools: oddprimary: the manifest's primary_source is 'ghcr-mirror', and this file reads github-release, pypi, pulumi-releases and helm-releases as a primary$")"
check "and nothing is at the destination" "$(nothing_at "$work/dest/oddprimary")"
run ci_tools_source_name tarred both
check "a mode that is neither primary nor second fails" "$(is "$status" 1)"
check "naming what the call asked for" \
  "$(contains "$out" "^::error::ci-tools: ci_tools_source_name reads the primary or the second source of a row, and this call asked for 'both'$")"
run ci_tools_source_name tarred
check "one argument fails" "$(is "$status" 1)"
check "saying what it takes" \
  "$(contains "$out" "^::error::ci-tools: ci_tools_source_name takes a row and primary or second, and this call gave 1$")"
run ci_tools_source_name crane primary
check "a row the manifest does not hold fails" "$(is "$status" 1)"
check "naming that row" \
  "$(contains "$out" "^::error::ci-tools: crane: $manifest holds no row of that name")"

echo "case: the address of the package"
base="http://127.0.0.1:1"
run ci_tools_registry
check "the package is the manifest's own registry:" "$(is "$out" "$REGISTRY")"
run ci_tools_registry_url
check "its address is the seam and that package's path" \
  "$(is "$out" "$base/ghcr/v2/$REGISTRY_PATH")"
run ci_tools_blob_url tarred
check "a row's blob is that address and the row's digest" \
  "$(is "$out" "$base/ghcr/v2/$REGISTRY_PATH/blobs/sha256:$TARRED")"
run ci_tools_blob_url crane
check "the blob of a row the manifest does not hold fails" "$(is "$status" 1)"
check "naming that row" \
  "$(contains "$out" "^::error::ci-tools: crane: $manifest holds no row of that name")"
run ci_tools_registry_url tarred
check "an argument to the address fails" "$(is "$status" 1)"
check "saying it takes none" \
  "$(contains "$out" "^::error::ci-tools: ci_tools_registry_url takes no argument, and this call gave 1$")"

echo "case: ci_tools_verify holds a file this run did not fetch to its row"
run ci_tools_verify tarred "$work/payloads/tarred" ghcr-mirror
check "a file whose digest matches passes" "$(is "$status" 0)"
check "and the line names the source" \
  "$(contains "$out" "^ci-tools: tarred: ghcr-mirror served the bytes, sha256 $TARRED$")"
check "and the file is left where it is" \
  "$(is "$(digest_of "$work/payloads/tarred")" "$TARRED")"
run ci_tools_verify tarred "$work/payloads/tarred.changed" github-release
check "a file whose digest does not match fails" "$(is "$status" 1)"
check "naming the source and both digests" \
  "$(contains "$out" "^::error::ci-tools: tarred: the bytes from github-release are not the pinned ones (pinned sha256 $TARRED, read sha256 $TARRED_CHANGED) — refusing$")"

echo "case: pulumi-releases — the second source serves the archive whole"
origin url-whole
rm -- "$root/$PLUGIN_ASSET_PATH"
dest="$work/dest/url-whole"
run ci_tools_fetch plugin "$dest"
check "exits 0" "$(is "$status" 0)"
check "the destination holds the bytes" "$(is "$(digest_of "$dest")" "$PLUGIN")"
check "says the primary did not serve them" \
  "$(contains "$out" '^ci-tools: plugin: github-release did not serve the bytes (curl exit 22); trying the second source$')"
check "names the source that did" \
  "$(contains "$out" "^ci-tools: plugin: pulumi-releases served the bytes, sha256 $PLUGIN$")"
check "read the address the row writes, under the seam" \
  "$(is "$(asked_for "$log" "/$PLUGIN_URL_PATH")" true)"
check "and left no temporary file" "$(is "$(temporary_files)" "")"

echo "case: pypi — the member of a .whl is the row's bytes"
origin url-wheel
rm -- "$root/$WHEELED_ASSET_PATH"
dest="$work/dest/url-wheel"
run ci_tools_fetch wheeled "$dest"
check "exits 0" "$(is "$status" 0)"
check "the destination holds the member's bytes" "$(is "$(digest_of "$dest")" "$WHEELED")"
check "names the source that served them" \
  "$(contains "$out" "^ci-tools: wheeled: pypi served the bytes, sha256 $WHEELED$")"
check "read the wheel" "$(is "$(asked_for "$log" "/$WHEEL_PATH")" true)"
check "and left no temporary file" "$(is "$(temporary_files)" "")"

echo "case: pulumi-releases — the member of a .tar.gz is the row's bytes"
origin url-tar-member
dest="$work/dest/url-tar-member"
run ci_tools_fetch tarmembered "$dest"
check "exits 0" "$(is "$status" 0)"
check "the destination holds the member's bytes" "$(is "$(digest_of "$dest")" "$JJLIKE")"
check "names the source that served them" \
  "$(contains "$out" "^ci-tools: tarmembered: pulumi-releases served the bytes, sha256 $JJLIKE$")"
check "read the address the row writes" "$(is "$(asked_for "$log" "/$TARMEMBER_URL_PATH")" true)"
check "and read no release asset, this row having no primary" \
  "$(is "$(asked_for "$log" "/github/")" false)"
check "and left no temporary file" "$(is "$(temporary_files)" "")"

echo "case: github-release — the primary carries a digest of its own and a member"
origin primary-member
dest="$work/dest/primary-member"
run ci_tools_fetch wheeled "$dest"
check "exits 0" "$(is "$status" 0)"
check "the destination holds the member, not the archive" \
  "$(is "$(digest_of "$dest")" "$WHEELED")"
check "the line names the row's own digest" \
  "$(contains "$out" "^ci-tools: wheeled: github-release served the bytes, sha256 $WHEELED$")"
check "the release asset was read" "$(is "$(asked_for "$log" "/$WHEELED_ASSET_PATH")" true)"
check "and no second source was" "$(is "$(asked_for "$log" "/url/")" false)"
check "and no temporary file is left" "$(is "$(temporary_files)" "")"

echo "case: github-release — the primary serves another archive than its primary_digest pins"
origin primary-digest-changed
cp "$work/payloads/wheeled.other.tar.gz" "$root/$WHEELED_ASSET_PATH"
dest="$work/dest/primary-digest-changed"
run ci_tools_fetch wheeled "$dest"
check "fails" "$(is "$status" 1)"
check "names the source, what that digest is of and both digests" \
  "$(contains "$out" "^::error::ci-tools: wheeled: the bytes from github-release are not the pinned ones for the release tarball wheeled-7.0.0.tar.gz, whole (pinned sha256 $WHEELED_TARBALL, read sha256 $WHEELED_OTHER) — refusing$")"
check "the second source was not read" "$(is "$(asked_for "$log" "/url/")" false)"
check "nothing is at the destination" "$(nothing_at "$dest")"
check "and no temporary file is left" "$(is "$(temporary_files)" "")"

echo "case: pypi — the archive holds no such member"
origin url-member-missing
rm -- "$root/$WHEELED_ASSET_PATH"
cp "$work/payloads/wheeled.no-member.whl" "$root/$WHEEL_PATH"
dest="$work/dest/url-member-missing"
run ci_tools_fetch wheeled "$dest"
check "fails" "$(is "$status" 1)"
check "names both sources, the member and the archive" \
  "$(contains "$out" '^::error::ci-tools: wheeled: no source served the bytes; github-release: curl exit 22; pypi: the archive at https://files.example.org/packages/py3/w/wheeled/wheeled-7.0.0-py3-none-any.whl holds no wheeled-7.0.0.data/scripts/wheeled (python3 exit 3)$')"
check "nothing is at the destination" "$(nothing_at "$dest")"
check "and no temporary file is left" "$(is "$(temporary_files)" "")"

echo "case: pypi — the archive holds the member and its bytes are damaged"
origin url-member-damaged
rm -- "$root/$WHEELED_ASSET_PATH"
cp "$work/payloads/wheeled.damaged.whl" "$root/$WHEEL_PATH"
dest="$work/dest/url-member-damaged"
run ci_tools_fetch wheeled "$dest"
check "fails" "$(is "$status" 1)"
check "refuses it as an integrity failure, quoting what python3 said" \
  "$(contains "$out" "^::error::ci-tools: wheeled: no source served the bytes; github-release: curl exit 22; pypi: the archive at https://files.example.org/packages/py3/w/wheeled/wheeled-7.0.0-py3-none-any.whl did not give up wheeled-7.0.0.data/scripts/wheeled, and not because it holds no such member: zipfile.BadZipFile: .* What that address served is no readable archive of the bytes this row pins, which is a signal about those bytes (python3 exit 4)$")"
check "and does not call the member absent" \
  "$(is "$(contains "$out" "holds no wheeled-7.0.0.data/scripts/wheeled")" false)"
check "nothing is at the destination" "$(nothing_at "$dest")"
check "and no temporary file is left" "$(is "$(temporary_files)" "")"
base="http://127.0.0.1:1"
dest="$work/dest/extract-damaged"
run ci_tools_extract "$work/payloads/wheeled.damaged.whl" wheeled-7.0.0.data/scripts/wheeled \
  "$dest" https://files.example.org/packages/py3/w/wheeled/wheeled-7.0.0-py3-none-any.whl
check "ci_tools_extract called directly fails too" "$(is "$status" 1)"
check "and leaves nothing at the destination it was given" "$(nothing_at "$dest")"

echo "case: npm — the package tarball holds no such member"
origin npm-member-missing
cp "$work/payloads/packaged.no-member.tgz" "$root/npm/@fixture/packaged/-/packaged-3.0.0.tgz"
dest="$work/dest/npm-member-missing"
run ci_tools_fetch_fallback packaged "$dest"
check "fails" "$(is "$status" 1)"
check "names the source, the member and the archive, and names no cause" \
  "$(contains "$out" "^::error::ci-tools: packaged: no source served the bytes; npm: the archive at $base/npm/@fixture/packaged/-/packaged-3.0.0.tgz did not give up package/bin/packaged $TAR_WHY\$")"
check "and tar's own words are in the log" "$(contains "$out" '^tar: ')"
check "nothing is at the destination" "$(nothing_at "$dest")"
check "and no temporary file is left" "$(is "$(temporary_files)" "")"

echo "case: pulumi-releases — the .tar.gz holds the member and its bytes are damaged"
origin url-tar-damaged
cp "$work/payloads/tarmembered.damaged.tar.gz" "$root/$TARMEMBER_URL_PATH"
dest="$work/dest/url-tar-damaged"
run ci_tools_fetch tarmembered "$dest"
check "fails" "$(is "$status" 1)"
check "is refused in the sentence the absent member above is refused in" \
  "$(contains "$out" "^::error::ci-tools: tarmembered: no source served the bytes; pulumi-releases: the archive at https://releases.example.com/plugins/tarmembered-v9.0.0-linux-amd64.tar.gz did not give up ./jjlike $TAR_WHY\$")"
check "and tar's own words are in the log" "$(contains "$out" '^tar: ')"
check "nothing is at the destination" "$(nothing_at "$dest")"
check "and no temporary file is left" "$(is "$(temporary_files)" "")"
base="http://127.0.0.1:1"
dest="$work/dest/extract-tar-damaged"
run ci_tools_extract "$work/payloads/tarmembered.damaged.tar.gz" ./jjlike \
  "$dest" https://releases.example.com/plugins/tarmembered-v9.0.0-linux-amd64.tar.gz
check "ci_tools_extract called directly fails too" "$(is "$status" 1)"
check "and leaves nothing at the destination it was given" "$(nothing_at "$dest")"

echo "case: ci_tools_extract — a destination this run cannot write, by either arm"
base="http://127.0.0.1:1"
dest="$work/dest/no-such-directory/extract-oserror"
run ci_tools_extract "$work/payloads/wheeled.whl" wheeled-7.0.0.data/scripts/wheeled \
  "$dest" https://files.example.org/packages/py3/w/wheeled/wheeled-7.0.0-py3-none-any.whl
check "the zip arm fails" "$(is "$status" 1)"
check "saying this run cannot write the destination, and claiming nothing of the archive" \
  "$(contains "$out" "^this run cannot write $dest, so https://files.example.org/packages/py3/w/wheeled/wheeled-7.0.0-py3-none-any.whl was never read for wheeled-7.0.0.data/scripts/wheeled, and nothing here is a statement about the bytes that address served$")"
check "and gives no exit of a python3 it never ran" \
  "$(is "$(contains "$out" "python3 exit")" false)"
check "and does not call the member absent" \
  "$(is "$(contains "$out" "holds no wheeled-7.0.0.data/scripts/wheeled")" false)"
check "and nothing is at the destination" "$(nothing_at "$dest")"
dest="$work/dest/no-such-directory/extract-oserror-tar"
run ci_tools_extract "$work/payloads/tarmembered.tar.gz" ./jjlike \
  "$dest" https://releases.example.com/plugins/tarmembered-v9.0.0-linux-amd64.tar.gz
check "the tar arm fails" "$(is "$status" 1)"
check "in the same sentence, which is the one pre-check both arms share" \
  "$(contains "$out" "^this run cannot write $dest, so https://releases.example.com/plugins/tarmembered-v9.0.0-linux-amd64.tar.gz was never read for ./jjlike, and nothing here is a statement about the bytes that address served$")"
check "and gives no exit of a tar it never ran" "$(is "$(contains "$out" "tar exit")" false)"
check "and nothing is at the destination" "$(nothing_at "$dest")"

echo "case: ci_tools_extract — a tampered zip python3 raises no BadZipFile for"
for damage in flagged:RuntimeError method:NotImplementedError; do
  dest="$work/dest/extract-${damage%%:*}"
  run ci_tools_extract "$work/payloads/wheeled.${damage%%:*}.whl" \
    wheeled-7.0.0.data/scripts/wheeled "$dest" \
    https://files.example.org/packages/py3/w/wheeled/wheeled-7.0.0-py3-none-any.whl
  check "the ${damage%%:*} wheel fails" "$(is "$status" 1)"
  check "quoting the ${damage#*:} python3 raised and clearing nothing" \
    "$(contains "$out" "^the archive at https://files.example.org/packages/py3/w/wheeled/wheeled-7.0.0-py3-none-any.whl did not give up wheeled-7.0.0.data/scripts/wheeled: ${damage#*:}: .* python3 raised that, and this helper cannot tell from it whether the archive or this run is what failed — damage reaches python3 as an OSError, a RuntimeError, a NotImplementedError or a UnicodeDecodeError, and so does a destination that filled up part way through the write — so these bytes are not cleared (python3 exit 1)$")"
  check "and never says the archive is not what failed" \
    "$(is "$(contains "$out" "the archive is not what failed")" false)"
  check "and never calls itself no signal about those bytes" \
    "$(is "$(contains "$out" "no signal about the bytes")" false)"
  check "and does not call the member absent" \
    "$(is "$(contains "$out" "holds no wheeled-7.0.0.data/scripts/wheeled")" false)"
  check "and nothing is at the destination" "$(nothing_at "$dest")"
done

echo "case: ci_tools_fetch_primary places the archive the primary served"
origin fetch-primary
dest="$work/dest/fetch-primary"
run ci_tools_fetch_primary wheeled "$dest"
check "exits 0" "$(is "$status" 0)"
check "the destination holds the archive" "$(is "$(digest_of "$dest")" "$WHEELED_TARBALL")"
check "with the member still inside it" \
  "$(is "$(tar -xzOf "$dest" wheeled-7.0.0/wheeled | sha256sum | awk '{ print $1 }')" "$WHEELED")"
check "and the line names the primary's own digest" \
  "$(contains "$out" "^ci-tools: wheeled: github-release served the bytes, sha256 $WHEELED_TARBALL$")"
check "and no second source was read" "$(is "$(asked_for "$log" "/url/")" false)"
dest="$work/dest/fetch-primary-plain"
run ci_tools_fetch_primary tarred "$dest"
check "a row that names no primary_digest is held to its own" "$(is "$status" 0)"
check "and the destination holds those bytes" "$(is "$(digest_of "$dest")" "$TARRED")"
run ci_tools_fetch_primary jjlike "$work/dest/fetch-primary-third-party"
check "a row whose primary bytes a third party fetches fails" "$(is "$status" 1)"
check "saying this file has no primary URL for it" \
  "$(contains "$out" "^::error::ci-tools: jjlike: a third party fetches this row's primary bytes, so this file has no primary URL to read them from — refusing$")"
check "and nothing is at that destination" \
  "$(nothing_at "$work/dest/fetch-primary-third-party")"
check "and no temporary file is left" "$(is "$(temporary_files)" "")"

echo "case: a pulumi-releases primary and a github-release second source"
origin two-sided
dest="$work/dest/two-sided"
run ci_tools_fetch clitool "$dest"
check "exits 0" "$(is "$status" 0)"
check "the destination holds the bytes" "$(is "$(digest_of "$dest")" "$CLITOOL")"
check "the line names the primary's own word" \
  "$(contains "$out" "^ci-tools: clitool: pulumi-releases served the bytes, sha256 $CLITOOL$")"
check "the primary's address was read" "$(is "$(asked_for "$log" "/$CLITOOL_URL_PATH")" true)"
check "and the release asset was not" "$(is "$(asked_for "$log" "/$CLITOOL_ASSET_PATH")" false)"
origin two-sided-primary-refuses
rm -- "$root/$CLITOOL_URL_PATH"
dest="$work/dest/two-sided-second"
run ci_tools_fetch clitool "$dest"
check "the fetch exits 0 where the primary did not serve" "$(is "$status" 0)"
check "the destination holds the bytes" "$(is "$(digest_of "$dest")" "$CLITOOL")"
check "the line names the primary that did not serve them" \
  "$(contains "$out" '^ci-tools: clitool: pulumi-releases did not serve the bytes (curl exit 22); trying the second source$')"
check "and the release asset that did" \
  "$(contains "$out" "^ci-tools: clitool: github-release served the bytes, sha256 $CLITOOL$")"
check "which was read through the github seam" \
  "$(is "$(asked_for "$log" "/$CLITOOL_ASSET_PATH")" true)"
check "and no temporary file is left" "$(is "$(temporary_files)" "")"

echo "case: artifact registry serves pinned ghcr and npm rows first"
origin ar-first
mkdir -p "$root/ar-ghcr/$REGISTRY_PATH/blobs" "$root/ar-npm/@fixture/packaged/-"
cp "$work/payloads/tarred" "$root/ar-ghcr/$REGISTRY_PATH/blobs/sha256:$TARRED"
cp "$work/payloads/packaged.tgz" "$root/ar-npm/@fixture/packaged/-/packaged-3.0.0.tgz"
printf '{"access_token":"ar-fixture-secret","expires_in":3600,"token_type":"Bearer"}\n' > "$root/ar-token"
ar_ghcr="$base/ar-ghcr"
ar_npm="$base/ar-npm"
ar_token_url="$base/ar-token"
run ci_tools_fetch tarred "$work/dest/ar-ghcr"
check "ghcr remote serves the pinned bytes" "$(is "$status" 0)"
check "the destination holds the pinned blob" "$(is "$(digest_of "$work/dest/ar-ghcr")" "$TARRED")"
check "the remote line counts the transferred blob" \
  "$(contains "$out" "^ci-tools: tarred: ar-remote served $(wc -c < "$work/payloads/tarred" | tr -d ' ') bytes$")"
check "the release origin was not read" "$(is "$(asked_for "$log" "/$ASSET_PATH")" false)"
check "the remote received the bearer" \
  "$(contains "$(cat "$log.auth")" "^/ar-ghcr/$REGISTRY_PATH/blobs/sha256:$TARRED Bearer ar-fixture-secret$")"
check "the bearer is not in the curl arguments" "$(is "$(grep -Fq 'ar-fixture-secret' "$curl_arguments" && echo true || echo false)" false)"
check "the bearer is not in the output" "$(is "$(contains "$out" 'ar-fixture-secret')" false)"
run ci_tools_fetch packaged "$work/dest/ar-npm"
check "npm remote serves the pinned member" "$(is "$status" 0)"
check "the destination holds the member" "$(is "$(digest_of "$work/dest/ar-npm")" "$PACKAGED")"
check "the remote line counts the transferred tarball" \
  "$(contains "$out" "^ci-tools: packaged: ar-remote served $(wc -c < "$work/payloads/packaged.tgz" | tr -d ' ') bytes$")"
check "the upstream npm origin was not read" "$(is "$(asked_for "$log" '/npm/')" false)"
check "npm remote received the bearer" \
  "$(contains "$(cat "$log.auth")" '^/ar-npm/@fixture/packaged/-/packaged-3.0.0.tgz Bearer ar-fixture-secret$')"

echo "case: artifact registry failures fall back to the row's normal source"
for failure in missing unauthorized wrong-digest no-token; do
  origin "ar-$failure"
  mkdir -p "$root/ar-ghcr/$REGISTRY_PATH/blobs"
  cp "$work/payloads/tarred" "$root/ar-ghcr/$REGISTRY_PATH/blobs/sha256:$TARRED"
  printf '{"access_token":"ar-fixture-secret","expires_in":3600,"token_type":"Bearer"}\n' > "$root/ar-token"
  case "$failure" in
    missing) rm "$root/ar-ghcr/$REGISTRY_PATH/blobs/sha256:$TARRED" ;;
    unauthorized) printf '401\n' > "$root/ar-ghcr/$REGISTRY_PATH/blobs/sha256:$TARRED.redirect" ;;
    wrong-digest) cp "$work/payloads/tarred.changed" "$root/ar-ghcr/$REGISTRY_PATH/blobs/sha256:$TARRED" ;;
    no-token) printf '{}\n' > "$root/ar-token" ;;
  esac
  ar_ghcr="$base/ar-ghcr"
  ar_npm=''
  ar_token_url="$base/ar-token"
  run ci_tools_fetch tarred "$work/dest/ar-$failure"
  check "$failure falls back successfully" "$(is "$status" 0)"
  check "$failure returns the pinned bytes" "$(is "$(digest_of "$work/dest/ar-$failure")" "$TARRED")"
  check "$failure reports fallback" "$(contains "$out" '^ci-tools: tarred: ar-remote .*fell back')"
  check "$failure reads the release" "$(is "$(asked_for "$log" "/$ASSET_PATH")" true)"
  case "$failure" in
    missing) check "fallback identifies 404" "$(contains "$out" 'HTTP 404')" ;;
    unauthorized)
      check "fallback identifies 401" "$(contains "$out" 'HTTP 401')"
      check "401 is not retried" \
        "$(is "$(grep -Fxc "/ar-ghcr/$REGISTRY_PATH/blobs/sha256:$TARRED" "$log" || true)" 1)"
      ;;
    wrong-digest) check "fallback identifies digest failure" "$(contains "$out" 'digest verification')" ;;
    no-token)
      check "fallback identifies missing token" "$(contains "$out" 'no usable token')"
      check "no token sends no remote request" "$(is "$(asked_for "$log" '/ar-ghcr/')" false)"
      ;;
  esac
done

echo "case: npm remote rejects a wrong member and an expired token"
for failure in wrong-digest unauthorized; do
  origin "ar-npm-$failure"
  mkdir -p "$root/ar-npm/@fixture/packaged/-"
  cp "$work/payloads/packaged.changed.tgz" "$root/ar-npm/@fixture/packaged/-/packaged-3.0.0.tgz"
  if [ "$failure" = unauthorized ]; then
    printf '401\n' > "$root/ar-npm/@fixture/packaged/-/packaged-3.0.0.tgz.redirect"
  fi
  printf '{"access_token":"ar-fixture-secret","expires_in":3600,"token_type":"Bearer"}\n' > "$root/ar-token"
  ar_ghcr=''
  ar_npm="$base/ar-npm"
  ar_token_url="$base/ar-token"
  run ci_tools_fetch packaged "$work/dest/ar-npm-$failure"
  check "npm $failure falls back" "$(is "$status" 0)"
  check "npm $failure returns the pinned member" "$(is "$(digest_of "$work/dest/ar-npm-$failure")" "$PACKAGED")"
  check "npm $failure reads upstream" "$(is "$(asked_for "$log" '/npm/@fixture/packaged/-/packaged-3.0.0.tgz')" true)"
  check "npm $failure reports fallback" "$(contains "$out" '^ci-tools: packaged: ar-remote .*fell back')"
  if [ "$failure" = unauthorized ]; then
    check "npm 401 is not retried" \
      "$(is "$(grep -Fxc '/ar-npm/@fixture/packaged/-/packaged-3.0.0.tgz' "$log" || true)" 1)"
  fi
done

echo "case: artifact registry redirect sends no bearer to another origin"
origin ar-redirect-store
store_root=$root
store_log=$log
: > "$store_log.auth"
store_base=$base
origin ar-redirect
mkdir -p "$root/ar-ghcr/$REGISTRY_PATH/blobs"
cp "$work/payloads/tarred" "$store_root/redirected-blob"
printf '{"access_token":"ar-fixture-secret","expires_in":3600,"token_type":"Bearer"}\n' > "$root/ar-token"
printf '302 %s/redirected-blob\n' "$store_base" > "$root/ar-ghcr/$REGISTRY_PATH/blobs/sha256:$TARRED.redirect"
ar_ghcr="$base/ar-ghcr"
ar_token_url="$base/ar-token"
: > "$forwarding_curl"
run ci_tools_fetch tarred "$work/dest/ar-redirect"
rm -f "$forwarding_curl"
check "redirected blob is accepted" "$(is "$status" 0)"
check "the store received no bearer" "$(contains "$(cat "$store_log.auth")" '^/redirected-blob none$')"
check "the redirected bytes match" "$(is "$(digest_of "$work/dest/ar-redirect")" "$TARRED")"
check "the bearer is absent from output" "$(is "$(contains "$out" 'ar-fixture-secret')" false)"
: > "$store_log"
printf '302 %s/redirected-blob?token=ar-fixture-secret\n' "$store_base" > "$root/ar-ghcr/$REGISTRY_PATH/blobs/sha256:$TARRED.redirect"
run ci_tools_fetch tarred "$work/dest/ar-redirect-leak"
check "a redirect containing the bearer falls back" "$(contains "$out" 'fell back')"
check "a redirect containing the bearer never reaches the store" "$(is "$(cat "$store_log")" '')"
check "the bearer is absent from fallback output" "$(is "$(contains "$out" 'ar-fixture-secret')" false)"

echo "case: an insecure remote is refused before asking for a token"
redirect_http=''
run ci_tools_fetch tarred "$work/dest/ar-insecure"
check "insecure remote falls back" "$(contains "$out" 'remote address is not HTTPS.*fell back')"
redirect_http=1

echo "case: unset artifact registry seams preserve the original requests"
origin ar-unset
ar_ghcr=''
ar_npm=''
ar_token_url=''
curl_home="$work/ar-unset-curl-home"
mkdir -p "$curl_home"
env HOME="$curl_home" CURL_HOME="$curl_home" XDG_CONFIG_HOME="$curl_home" \
  "$work/bin/curl" -fsSL --retry 7 --retry-all-errors --retry-max-time 60 --max-time 7 \
  -o /dev/null "$base/$ASSET_PATH"
env HOME="$curl_home" CURL_HOME="$curl_home" XDG_CONFIG_HOME="$curl_home" \
  "$work/bin/curl" -fsSL --retry 7 --retry-all-errors --retry-max-time 60 --max-time 7 \
  -o /dev/null "$base/npm/@fixture/packaged/-/packaged-3.0.0.tgz"
env HOME="$curl_home" CURL_HOME="$curl_home" XDG_CONFIG_HOME="$curl_home" \
  "$work/bin/curl" -q -fsS --retry 7 --retry-all-errors --retry-max-time 60 --max-time 7 \
  -o /dev/null -w '%{http_code} %{redirect_url}' \
  "$base/ghcr/token?service=ghcr.io&scope=repository:$REGISTRY_PATH:pull" >/dev/null
printf 'Authorization: Bearer fixture-token' |
  env HOME="$curl_home" CURL_HOME="$curl_home" XDG_CONFIG_HOME="$curl_home" \
  "$work/bin/curl" -q -fsS --retry 7 --retry-all-errors --retry-max-time 60 --max-time 7 \
  -o /dev/null -w '%{http_code} %{redirect_url}' -H @- \
  "$base/ghcr/v2/$REGISTRY_PATH/blobs/sha256:$JJLIKE" >/dev/null
cp "$log.wire" "$work/ar-unset-base.wire"
: > "$log"
: > "$log.wire"
: > "$log.auth"
run ci_tools_fetch tarred "$work/dest/ar-unset-ghcr"
check "release fetch succeeds" "$(is "$status" 0)"
check "release requests are unchanged" "$(is "$(cat "$log")" "/$ASSET_PATH")"
: > "$log"
run ci_tools_fetch packaged "$work/dest/ar-unset-npm"
check "npm fetch succeeds" "$(is "$status" 0)"
check "npm requests are unchanged" "$(is "$(cat "$log")" '/npm/@fixture/packaged/-/packaged-3.0.0.tgz')"
: > "$log"
run ci_tools_fetch jjlike "$work/dest/ar-unset-blob"
check "ghcr fetch succeeds" "$(is "$status" 0)"
check "ghcr requests are unchanged" \
  "$(is "$(cat "$log")" "$(printf '/ghcr/token?service=ghcr.io&scope=repository:%s:pull\n/ghcr/v2/%s/blobs/sha256:%s' "$REGISTRY_PATH" "$REGISTRY_PATH" "$JJLIKE")")"
check "methods and complete headers match the base requests" \
  "$(is "$(cmp -s "$work/ar-unset-base.wire" "$log.wire" && echo true || echo false)" true)"
check "only the ghcr blob request carries a bearer" \
  "$(is "$(cat "$log.auth")" "$(printf '/%s none\n/npm/@fixture/packaged/-/packaged-3.0.0.tgz none\n/ghcr/token?service=ghcr.io&scope=repository:%s:pull none\n/ghcr/v2/%s/blobs/sha256:%s Bearer fixture-token' "$ASSET_PATH" "$REGISTRY_PATH" "$REGISTRY_PATH" "$JJLIKE")")"
curl_home=''

echo "case: the repository's own .github/ci-tools.yaml"
real_rows=$(CI_TOOLS_FILE="$repository/.github/ci-tools.yaml" PYTHONDONTWRITEBYTECODE=1 python3 - <<'PY'
import os

import yaml

with open(os.environ["CI_TOOLS_FILE"]) as handle:
    document = yaml.safe_load(handle)
print("\n".join(row["name"] for row in document["tools"]))
PY
)
for row in $real_rows; do
  run_real ci_tools_digest "$row"
  check "$row prints a 64-character lower-case hex digest" \
    "$(contains "$out" '^[0-9a-f]\{64\}$')"
done

summary "ci-tools.sh"
