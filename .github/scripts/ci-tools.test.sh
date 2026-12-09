#!/usr/bin/env bash
# Tests for `ci-tools.sh`: the primary serves the bytes and the line names it, a primary that does
# not serve sends the fetch to the second source, a primary that serves other bytes than the row
# pins stops the fetch there and the second source is never read, a second source that serves
# other bytes is refused the same way, a refusal of both names both sources, and no refusal of any
# kind leaves a file at the destination. A fetch that could not write the file this run gave it
# — curl's exit 23, which is what a runner with no room left answers with — is refused for that
# on either side, in a sentence that names this run and no service, and no second source is read
# after one, while a primary that merely does not answer falls through to the second source as
# it always has. A file curl cannot open at all and one it opens and cannot fill are that same
# exit of curl's and that same refusal, and ci_tools_fetch_primary answers for it as well. A
# temporary file this run cannot make is refused the same way, on whichever side it is made.
# A row whose second source writes an address of its own is served whole or by the member it
# names, gzip and xz alike; a zip that holds no such member is refused by unzip's own exit for
# that, and one damaged in any other way, a tarball that does not give the member up and one whose
# stream is damaged are each refused in the reader's own words with no cause; a second source
# that served the bytes and whose member did not come out is refused as having served them; a
# destination this run cannot write is refused by the one pre-check both arms share before either
# reads the archive, and no failure of either leaves anything at the destination it was given; a
# row whose primary carries a `primary_digest` is held to it before its `primary_member` is taken
# out, and ci_tools_fetch_primary leaves the archive the primary served rather than that member.
# Verified bytes reach the destination by a rename beside it: a destination that was there is
# replaced, or left as it was where the fetch refuses; a directory this run cannot write into,
# a staging copy it cannot write or that is not the bytes, and a final move it cannot make are
# each refused and read no other source; and a fetch whose RUNNER_TEMP is on another filesystem
# than its destination still writes that destination by a rename on its own filesystem, as one
# whose RUNNER_TEMP and destination names hold a backslash and a line break still publishes the
# pinned bytes. A token answer with no token reads no blob. It also runs the repository's own
# .github/ci-tools.yaml through the helper, so a row this file cannot parse fails here rather than
# in a job.
# Separate TLS token, registry and store origins exercise real user curl configuration. An
# unisolated request proves that the configuration changes headers and follows redirects;
# token and registry requests remain isolated, and store GET/HEAD requests carry no bearer.
# Store reads refuse untrusted certificates and redirects outside their allowed protocols.
# These TLS fixtures require Go to build their standard-library server and jq to read receipts.
#
# NO CASE REACHES THE NETWORK. Each case starts an HTTP origin of its own on 127.0.0.1, at a port
# the kernel picks, serving a directory this file builds: `github/…` for the release asset,
# `ghcr/token` and `ghcr/v2/…/blobs/sha256:…` for the package copy, `npm/@scope/…tgz` for the npm
# package, and `url/…` for a second source the row writes a whole address for. The case points
# the helper's five base seams (CI_TOOLS_MANIFEST, CI_TOOLS_GITHUB_BASE, CI_TOOLS_GHCR_BASE,
# CI_TOOLS_NPM_BASE, CI_TOOLS_URL_BASE) at that origin and at a fixture manifest of eleven rows:
# a ghcr-mirror row with a primary, a ghcr-mirror row without one (jj's shape, where mise fetches
# the primary bytes), an npm row (Bun's shape), a row whose `primary:` the manifest leaves null,
# a row whose `second_source` is a word this repository does not write, a row whose
# `primary_source` is a word no primary is read with, a pypi row whose primary serves an archive
# with a digest of its own (uv's shape), a pulumi-releases row its second source serves whole
# (the docker provider plugin's shape), a pulumi-releases row whose second source serves a
# .tar.gz the row names a member of, the same row's shape with a .tar.xz, and a row whose
# primary is a pulumi-releases address and whose second source is that same tarball's release
# asset (the pulumi CLI's shape).
# The origin writes every path it is asked for to a log, which is how a case says where a run
# went and, for the mismatch case, where it did not go.
#
# Every run of the helper is `bash -euo pipefail -c 'source …'`, the shell a GitHub `run:` step
# has, because the file under test is sourced into such a shell and carries no `set` of its own.
#
# THE CURL ON THESE CASES' PATH: the helper pins `--retry 7 --retry-all-errors` with
# `--retry-max-time 60`, so each case where a source refuses would sleep up to a minute before
# curl gave up. The cases put a curl of their own first on PATH, a two-line script that runs the
# real curl with `--retry-max-time 1` appended after the helper's own arguments, which curl reads
# as the last word on that option. It bounds the sleep and changes nothing else. A .curlrc cannot
# do it, because curl reads its configuration file before the command line and the helper's own
# bound would win. A CI runner sees neither, so the pinned ladder is what runs there.
# That curl has a second job: before it appends the bound, it writes down the arguments it was
# handed, one per line, and the ladder case below reads the pinned flags off that record. Those
# flags are the ladder ci_tools_curl holds every fetch to, and before that case no assertion
# here or anywhere else held them to a shape, so an edit of one of them reached a runner unseen.
# The case prints no recorded argument, whether it passes or fails, though none should hold a
# credential: this helper hands curl a blob's `Authorization: Bearer …` on standard input
# (`-H @-`), and the ghcr-mirror case below holds it to that.
#
# THE MKTEMP ON THESE CASES' PATH: the cases of a file this run cannot make or write must name
# that file, and it is a mktemp the helper makes, under RUNNER_TEMP for a fetch and beside the
# destination for the staging file of its publication. Those cases put an mktemp of their own
# beside that curl, inert until a case writes the control file it reads. The control file names
# one template, the one ci_tools__tempfile or the publication writes for a row, and a target, and
# the stand-in answers that template with a symlink to that target — to a directory, which curl
# cannot open, or to /dev/full, which curl and cp open and cannot fill — or, for the target
# `fail`, refuses as mktemp refuses a directory it cannot write. Every other call it is handed, in
# that case and in every other, is the real mktemp.
#
# THE cp AND mv ON THESE CASES' PATH are inert the same way: while its control file exists, the
# cp changes the first byte of the copy it made, which is a staging copy that is not the bytes it
# was made from, and the mv writes down, for each move, the filesystem of the file it moves, the
# filesystem of the directory it moves it into, and the name it moves it to.
#
# Set CI_TOOLS_TEST_EVIDENCE_DIR to retain fixture fetch calls' sanitized route logs and
# destination state before a later case changes them. The real-manifest read-only helper calls
# retain no evidence. Each numbered fixture directory holds the
# function name, exit status, paths without queries/fragments, authorization classifications
# and the destination's type, size and SHA-256 where it is a regular file.
# No response bodies, credential values, HOME contents or TLS keys are retained.
# With the variable unset, the harness retains nothing and removes its fixtures as usual.
#
# Run from anywhere: .github/scripts/ci-tools.test.sh
set -euo pipefail
# Each digest and each payload below is read inside a command substitution, and bash does not
# carry errexit into one on its own: without this, a value that failed to build would be written
# into the fixture manifest anyway and every case would report on whatever is there.
shopt -s inherit_errexit

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
repository=$(cd "$script_dir/../.." && pwd)
helper="$script_dir/ci-tools.sh"
work=$(mktemp -d)
servers=()
# The RUNNER_TEMP the cross-filesystem case makes outside $work, where it can make one.
other_temp=''
cleanup() {
  local server
  for server in ${servers[@]+"${servers[@]}"}; do kill "$server" 2>/dev/null || true; done
  rm -rf "$work" ${other_temp:+"$other_temp"}
}
trap cleanup EXIT

# shellcheck source=.github/scripts/test-lib.sh
source "$script_dir/test-lib.sh"

REGISTRY=ghcr.io/example/fixture/ci
REGISTRY_PATH=example/fixture/ci

manifest="$work/ci-tools.yaml"
runner_temp="$work/runner-temp"
mkdir -p "$runner_temp" "$work/payloads" "$work/dest" "$work/bin"

# What the stand-in curl below writes the arguments of a call down in, one per line, so that an
# argument holding a space stays one record. Each call overwrites it, so it holds the arguments
# of the call that ran last.
curl_arguments="$work/curl-arguments"

# The curl the cases run, first on their PATH: the record of what it was handed, then the real
# one with `--retry-max-time 1` after the arguments the helper wrote, which is the bound the
# header above explains.
# While the file $forwarding_curl exists, the stand-in is a curl whose redirects keep every
# header: a call that follows redirects (`-L`, alone or in a cluster such as `-fsSL`) gets
# `--location-trusted` too, which makes curl 8.5.0 send an `Authorization` header and a `-u`
# password to every origin it is sent on to (measured 2026-11-17). That is a curl older than
# 7.58.0, or a `.curlrc` that names the option, and it is the curl a credentialed call must be
# safe under: the cases that read a redirect to another origin run under it, so they read that
# the credential reaches no other origin through this helper, whatever curl's own rule is. A call
# with no `-L` is handed nothing more, since `--location-trusted` would make it follow.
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

# The mktemp those cases run, beside that curl. The control file holds `<template> <target>`,
# the template being the name before `.XXXXXX`, and the answer is one symlink at a fixed path
# under the runner's temporary directory, where the real mktemp's answer would be, so the case
# knows the name the refusal will carry and `temporary_files` reads it: the helper's own `rm -f`
# takes the symlink away as it would the temporary file.
mktemp_control="$work/mktemp-control"
mktemp_answer="$runner_temp/mktemp-answer"
real_mktemp=$(command -v mktemp)
cat > "$work/bin/mktemp" <<SH
#!/usr/bin/env bash
if [ -s "$mktemp_control" ]; then
  read -r template target < "$mktemp_control"
  for argument in "\$@"; do
    case "\$argument" in
      */"\$template".XXXXXX)
        if [ "\$target" = fail ]; then
          echo "mktemp: failed to create file via template '\$argument': Permission denied" >&2
          exit 1
        fi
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

# The cp and the mv those cases run. Each reads its last two arguments as the file and where it
# goes, which is how the helper calls both.
cp_control="$work/cp-control"
mv_record="$work/mv-record"
real_cp=$(command -v cp)
real_mv=$(command -v mv)
cat > "$work/bin/cp" <<SH
#!/usr/bin/env bash
"$real_cp" "\$@" || exit
if [ -e "$cp_control" ]; then
  printf 'X' | dd of="\${@: -1}" bs=1 seek=0 conv=notrunc status=none
fi
SH
cat > "$work/bin/mv" <<SH
#!/usr/bin/env bash
if [ -e "$mv_record" ]; then
  printf '%s %s %s\n' "\$(stat -c %d -- "\${@: -2:1}")" "\$(stat -c %d -- "\$(dirname -- "\${@: -1}")")" "\${@: -1}" >> "$mv_record"
fi
exec "$real_mv" "\$@"
SH
chmod 0755 "$work/bin/cp" "$work/bin/mv"

printf 'the bytes a release asset would hold\n' > "$work/payloads/tarred"
printf 'jj, the binary inside a release tarball\n' > "$work/payloads/jjlike"
printf 'the bun binary an install puts on PATH\n' > "$work/payloads/packaged"

# corrupt <file> <destination>: those bytes with the first one changed, which is the smallest
# difference a digest must catch.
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

# The uv-shaped payload: one binary, in a release tarball under one member and in a wheel under
# another. The row's own `digest` is of that binary, so the archive the primary serves has a
# digest of its own, which is what a row's `primary_digest` holds.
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

# zip_of <zip> <member…>: those members of $work/wheel-build in a zip, which is the archive a
# wheel is. python3 writes it, so the case needs no zip command; the helper reads it with unzip.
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

# The same wheel with the last byte of its member's own data changed. zip_of stores its members
# rather than deflating them, so that byte is the member's and nothing else, and unzip refuses it
# by the CRC-32 the archive's own header holds, after it wrote the member's bytes: an archive
# that holds the member and cannot give it back, which the case below holds apart from an archive
# that holds no such member at all.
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

# Two more copies of that wheel, each with one field of the member's central-directory header
# changed, which is what a tampered archive looks like: bit 0 of the general purpose bit flag
# says the member is encrypted, and the other names a compression method nobody implements.
# unzip refuses each with an exit of its own, neither of which names a cause, and the cases
# below read that each is refused in unzip's words and cleared of nothing.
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
# That same tarball with its last byte changed, which is one byte of the gzip framing `tar -xO`
# reads: a damaged stream, the tar arm's other way of not giving a member back. The origin of
# tools/citoolsproof changes the same byte of a tarball for the same reason.
cp "$work/payloads/tarmembered.tar.gz" "$work/payloads/tarmembered.damaged.tar.gz"
PYTHONDONTWRITEBYTECODE=1 python3 - "$work/payloads/tarmembered.damaged.tar.gz" <<'PY'
import sys
from pathlib import Path

archive = Path(sys.argv[1])
body = archive.read_bytes()
archive.write_bytes(body[:-1] + bytes([body[-1] ^ 0x01]))
PY

# The same member in an xz tarball, which `tar -xO` reads with no word of the helper's about its
# compression.
tar -cJf "$work/payloads/xzmembered.tar.xz" -C "$work/tarmember-build" ./jjlike

WRITE_WHY="this run could not write $mktemp_answer (curl exit 23), which says nothing about any source or the bytes it serves — refusing"

mkdir -p "$work/cli-build"
printf 'the CLI two services serve the same bytes of\n' > "$work/cli-build/clitool"
tar -czf "$work/payloads/clitool.tar.gz" -C "$work/cli-build" clitool
CLITOOL=$(digest_of "$work/payloads/clitool.tar.gz")

ASSET_PATH=github/example/tarred/releases/download/v1.0.0/tarred.tar.gz
WHEELED_ASSET_PATH=github/example/wheeled/releases/download/v7.0.0/wheeled.tar.gz
PLUGIN_ASSET_PATH=github/example/plugin/releases/download/v8.0.0/plugin-v8.0.0-linux-amd64.tar.gz
# The paths the `url/…` subtree serves, which are the paths of the addresses the rows below
# write: the CI_TOOLS_URL_BASE seam keeps a second_url's path and replaces its scheme and host.
WHEEL_PATH=url/packages/py3/w/wheeled/wheeled-7.0.0-py3-none-any.whl
PLUGIN_URL_PATH=url/plugins/plugin-v8.0.0-linux-amd64.tar.gz
TARMEMBER_URL_PATH=url/plugins/tarmembered-v9.0.0-linux-amd64.tar.gz
XZMEMBER_URL_PATH=url/plugins/xzmembered-v12.0.0-linux-amd64.tar.xz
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
    # this row after a row of 7 and holds the --max-time each call was handed to that row's
    # own value, which is what shows the bound follows the row and is no constant.
    max_time: 11
  # A row whose second source serves a .tar.gz it names a member of, which is the member rule on
  # an archive that is no wheel. A third party fetches its primary bytes, as jj's does.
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
  # The same shape with an xz tarball, whose compression the row and the helper never name.
  - name: xzmembered
    version: 12.0.0
    digest: $JJLIKE
    digest_of: the binary inside the xz tarball the second source serves
    primary_source: github-release
    primary: ""
    primary_digest: ""
    primary_digest_of: ""
    primary_member: ""
    second_source: pulumi-releases
    second_url: https://releases.example.com/plugins/xzmembered-v12.0.0-linux-amd64.tar.xz
    second_member: ./jjlike
    max_time: 7
YAML

# The origin: a directory server that writes every path it is asked for, served or not, to a log.
# A case reads that log to say which sources a run went to. Beside it, in <log>.auth, each path
# with the Authorization header the request carried, or `none`: the bearer a blob request sends
# reaches curl on standard input, and this is where a case reads that it reached the origin.
# A file with `<file>.redirect` beside it is answered with the redirect that file writes,
# `<status> <location>`, as ghcr.io answers a blob's GET with a 307 to the store that holds it and
# github.com a release asset with a 302; a file that writes the status alone is answered with no
# Location. A HEAD is logged and answered the same way as a GET.
cat > "$work/origin.py" <<'PY'
import http.server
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

# origin <name>: this case's origin, holding the bytes every row pins, with its server running and
# its port read. Sets `root`, `log` and `base`, which the four base seams are built from. Each
# case names its own origin: two cases sharing a name would share a directory, so a repeated name
# is refused here rather than surfacing as one case seeing another's edits.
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
  cp "$work/payloads/xzmembered.tar.xz" "$root/$XZMEMBER_URL_PATH"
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

# run <function> <argument…>: the helper, sourced into a shell with errexit, nounset and pipefail
# on, as a GitHub `run:` step has. Sets `out` to the combined output and `status` to the exit
# code. Not a subshell, so both survive the call.
# Every origin here is http, so the run sets CI_TOOLS_REDIRECT_HTTP=1, the helper's one way to
# follow a redirect to an http store; no workflow and no action sets it, so production follows
# https alone. A case that sets `redirect_http=` runs without it. A case that sets `curl_home` to a
# directory runs with that directory as HOME, CURL_HOME and XDG_CONFIG_HOME, which is where curl
# looks for a .curlrc. A case that sets `run_temp` runs with that directory as RUNNER_TEMP.
evidence_run=0
# retain_evidence <function> <argument…>: observations only, never a second verdict.
retain_evidence() {
  [ -n "${CI_TOOLS_TEST_EVIDENCE_DIR:-}" ] || return 0
  evidence_run=$((evidence_run + 1))
  local destination="" saved route_log routes state checksum
  case $1 in
    ci_tools_fetch | ci_tools_fetch_primary | ci_tools_fetch_fallback) destination=$3 ;;
    ci_tools_extract) destination=$4 ;;
  esac
  printf -v saved '%s/%04d' "$CI_TOOLS_TEST_EVIDENCE_DIR" "$evidence_run"
  mkdir -p -- "$CI_TOOLS_TEST_EVIDENCE_DIR"
  mkdir -- "$saved"
  printf '%s\n' "$1" > "$saved/function"
  printf '%s\n' "$status" > "$saved/exit"
  for route_log in "$work"/origins/*/requests.log; do
    [[ -f $route_log ]] || continue
    routes="$saved/$(basename -- "${route_log%/*}")"
    mkdir -- "$routes"
    jq -Rr 'sub("^[A-Za-z][A-Za-z0-9+.-]*://[^/]*"; "") | sub("[?#].*$"; "")' \
      "$route_log" > "$routes/requests.log"
    if [[ -f $route_log.auth ]]; then
      jq -Rr '
        capture("^(?<target>[^ ]*) (?<credential>.*)$")
        | (.target | sub("^[A-Za-z][A-Za-z0-9+.-]*://[^/]*"; "") | sub("[?#].*$"; ""))
          + " " + (if .credential == "none" then "none"
                   elif .credential == "Bearer fixture-token" then "expected-bearer"
                   else "other" end)
      ' "$route_log.auth" > "$routes/requests.auth"
    fi
  done
  if [[ -n $destination ]]; then
    printf '%s\n' "${destination//"$work"/<work>}" > "$saved/destination"
    state=missing
    if [[ -f $destination ]]; then
      state='file'
      checksum=$(sha256sum < "$destination")
      printf '%s  destination\n' "${checksum%% *}" > "$saved/destination.sha256"
      stat -Lc '%s' -- "$destination" > "$saved/destination.size"
    elif [[ -e $destination ]]; then
      if [[ -d $destination ]]; then state=directory; else state=other; fi
    fi
    printf '%s\n' "$state" > "$saved/destination.state"
  fi
}

redirect_http=1
curl_home=""
run_temp=""
run() {
  local -a home=()
  [ -z "$curl_home" ] || home=(HOME="$curl_home" CURL_HOME="$curl_home" XDG_CONFIG_HOME="$curl_home")
  set +e
  out=$(env CI_TOOLS_MANIFEST="$manifest" \
    CI_TOOLS_GITHUB_BASE="$base/github" \
    CI_TOOLS_GHCR_BASE="$base/ghcr" \
    CI_TOOLS_NPM_BASE="$base/npm" \
    CI_TOOLS_URL_BASE="$base/url" \
    CI_TOOLS_REDIRECT_HTTP="$redirect_http" \
    ${home[@]+"${home[@]}"} \
    PATH="$work/bin:$PATH" \
    RUNNER_TEMP="${run_temp:-$runner_temp}" \
    bash -euo pipefail -c 'source "$1"; "$2" "${@:3}"' bash "$helper" "$@" 2>&1)
  status=$?
  set -e
  retain_evidence "$@"
}

# run_with_mktemp <template> <target> <function> <argument…>: that run, with the stand-in mktemp
# answering that one template with that target. run_with_temp <row> is the template of a
# temporary file the fetch of that row makes under RUNNER_TEMP, and run_with_stage <row> is the
# template of the staging file its publication makes beside the destination.
run_with_mktemp() {
  printf '%s %s\n' "$1" "$2" > "$mktemp_control"
  run "${@:3}"
  rm -f -- "$mktemp_control"
}
run_with_temp() { run_with_mktemp "ci-tools-$1" "${@:2}"; }
run_with_stage() { run_with_mktemp ".ci-tools-$1" "${@:2}"; }

# staging_files <directory>: the staging files the publication left in that directory.
staging_files() { find "$1" -maxdepth 1 -name '.ci-tools-*' | sort; }

# run_real <function> <argument…>: the same, against the repository's own manifest with
# CI_TOOLS_MANIFEST unset, so the default resolved from ${BASH_SOURCE[0]} is what answers.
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

# What `recorded_ladder` writes in place of the tenth argument, which is the file this run's own
# mktemp named. That one word is the only word of the record this file cannot write down, since
# it is another on every run; every other word is pinned by the helper, the manifest or the seam.
RECORDED_TEMPORARY_FILE='<the temporary file this run named>'

# recorded_ladder: every argument the stand-in curl was handed by the call that ran last, one per
# line, with the tenth replaced by that placeholder. The whole record is held, and so is its
# length, which is what catches a word appended anywhere, after the URL included: curl reads the
# last word on --retry-max-time, so one appended word there takes the bound off every fetch this
# repository makes. It is read inside `is` and never printed, so a credential that ever reached
# an argument would still reach no log line through this test.
recorded_ladder() {
  local argument number=0
  while IFS= read -r argument; do
    number=$((number + 1))
    [ "$number" -ne 10 ] || argument=$RECORDED_TEMPORARY_FILE
    printf '%s\n' "$argument"
  done < "$curl_arguments"
}

# pinned_ladder <max_time>: the nine words ci_tools_curl pins before the file it writes, with
# that row's own bound in place.
pinned_ladder() {
  printf -- '%s\n' -fsSL --retry 7 --retry-all-errors --retry-max-time 60 --max-time "$1" -o
}

# whole_record <max_time> <url>: the eleven words ci_tools_curl hands curl for a row whose fetch
# carries no argument of its own — those nine, then the temporary file the placeholder above
# stands in for, then the URL the seam built.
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
# The flags of that one fetch are what ci_tools_curl pins, and .github/scripts/mirror-ci-tools.sh
# fetches through the same function, so this holds the ladder both callers read bytes under. The
# fetch below serves the row from its release asset, so it makes one call and the record is the
# primary's own. The bound is read off the row rather than written here, so the assertion follows
# the manifest.
origin curl-ladder
dest="$work/dest/curl-ladder"
run ci_tools_fetch tarred "$dest"
ladder=$(recorded_ladder)
check "the fetch exits 0, so the record is that primary's own call" "$(is "$status" 0)"
run ci_tools_field tarred max_time
bound=$out
# Eleven words, because the tenth is the temporary file a mktemp of this run named and the
# eleventh is the URL the seam built from the row's own `primary`. The record is held whole, with
# that one unpredictable word standing in for itself, so that a changed flag, a changed bound, a
# changed URL and a word appended anywhere — after the URL as well — each fail here.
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
# The record is of the call that ran last, so it is the blob request's own only while it holds
# that request's URL: read that first, or the check below could pass on another call's record.
check "the last call curl was handed is the blob request" \
  "$(is "$(grep -cxF "$base/ghcr/v2/$REGISTRY_PATH/blobs/sha256:$TARRED" "$curl_arguments" || true)" 1)"
check "and none of its arguments holds the token, which it read on standard input" \
  "$(is "$(grep -c fixture-token "$curl_arguments" || true)" 0)"
check "and left no temporary file" "$(is "$(temporary_files)" "")"

echo "case: ghcr-mirror — the package answers the blob with a redirect to another origin"
# ghcr.io answers a blob's GET with a 307 to pkg-containers.githubusercontent.com, the store that
# holds it, whose address carries a grant of its own. The fetch follows it in a call of its own,
# handed no header, so the pull token reaches the package and no other origin. The fetch runs
# under the forwarding curl, so a fetch that left the follow to curl's `-L` hands the store the
# token here.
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
check "and the store process arguments contain no bearer" \
  "$(is "$(grep -c fixture-token "$curl_arguments" || true)" 0)"
check "and left no temporary file" "$(is "$(temporary_files)" "")"

echo "case: ghcr-mirror — a blob redirect to an address that is not https is refused"
# The store's address reaches curl as a command-line URL, where curl's redirect protocol filter
# does not apply, so the fetch reads it only when its scheme is https, or http under
# CI_TOOLS_REDIRECT_HTTP=1, which this file sets for its http stand-ins and production never does.
# A file:// or gopher:// address, and an http one without that variable, is refused before any
# call, and nothing of what it names is written.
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
  check "and no store curl was invoked" \
    "$(is "$(grep -cxF "$base$blob_path" "$curl_arguments" || true)" 1)"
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
# The token it answers is the bearer of every later request, so it may not come from another
# origin: the request follows no redirect, and the answer is refused for its status. It runs
# under the forwarding curl, so a request that followed would read the other origin's token.
origin token-elsewhere
elsewhere_base=$base
elsewhere_log=$log
printf '{"token":"elsewhere-token"}\n' > "$root/ghcr/token"
origin token-redirect
printf '302 %s\n' "$elsewhere_base/ghcr/token" > "$root/ghcr/token.redirect"
: > "$forwarding_curl"
run ci_tools_ghcr_token
rm -f -- "$forwarding_curl"
check "fails" "$(is "$status" 1)"
check "names the status and the origin it pointed at" \
  "$(is "$out" "the pull token request answered 302, a redirect to $elsewhere_base, which this run does not follow")"
check "the package was asked once, for an anonymous pull, with no credential" \
  "$(is "$(cat "$log.auth")" "/ghcr/token?service=ghcr.io&scope=repository:$REGISTRY_PATH:pull none")"
check "the other origin was asked nothing" "$(is "$(cat "$elsewhere_log")" "")"
check "and left no temporary file" "$(is "$(temporary_files)" "")"

echo "case: a token request redirected elsewhere, under a .curlrc that names location-trusted"
# curl reads ~/.curlrc before its command line, and location-trusted there follows a redirect.
# The token request puts -q first, which reads no .curlrc, so this run is the run above.
curl_home="$work/curlrc-home"
mkdir -p "$curl_home"
printf 'location-trusted\n' > "$curl_home/.curlrc"
origin token-curlrc-elsewhere
elsewhere_base=$base
elsewhere_log=$log
printf '{"token":"elsewhere-token"}\n' > "$root/ghcr/token"
origin token-curlrc
printf '302 %s\n' "$elsewhere_base/ghcr/token" > "$root/ghcr/token.redirect"
run ci_tools_ghcr_token
curl_home=""
check "fails" "$(is "$status" 1)"
check "names the status and the origin it pointed at" \
  "$(is "$out" "the pull token request answered 302, a redirect to $elsewhere_base, which this run does not follow")"
check "the other origin was asked nothing" "$(is "$(cat "$elsewhere_log")" "")"

echo "case: real .curlrc isolation across TLS token, registry and store origins"
mkdir -p "$work/tls" "$work/tls-bin"
cat > "$work/tls/origins.go" <<'GO'
package main

import (
	"encoding/json"
	"encoding/pem"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
)

func main() {
	root := os.Args[1]
	body, err := os.ReadFile(os.Args[2])
	if err != nil { panic(err) }
	var mu sync.Mutex
	record := func(origin string, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		log, err := os.OpenFile(filepath.Join(root, origin+".jsonl"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600)
		if err != nil { panic(err) }
		defer log.Close()
		auth := "other"
		switch r.Header.Get("Authorization") {
		case "": auth = "none"
		case "Bearer fixture-token": auth = "expected-bearer"
		}
		if err := json.NewEncoder(log).Encode(map[string]string{
			"method": r.Method, "path": r.URL.Path, "authorization": auth,
			"curlrc_header": r.Header.Get("X-Curlrc-Control"),
		}); err != nil { panic(err) }
	}
	downgrade := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		record("downgrade", r)
		w.Header().Set("Content-Length", fmt.Sprint(len(body)))
		if r.Method != http.MethodHead { _, _ = w.Write(body) }
	}))
	defer downgrade.Close()
	store := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		record("store", r)
		if r.URL.Path == "/downgrade" {
			http.Redirect(w, r, downgrade.URL+"/blob", http.StatusTemporaryRedirect)
			return
		}
		if r.Header.Get("X-Curlrc-Control") != "" {
			w.WriteHeader(http.StatusTeapot)
			return
		}
		w.Header().Set("Content-Length", fmt.Sprint(len(body)))
		if r.Method != http.MethodHead { _, _ = w.Write(body) }
	}))
	defer store.Close()
	registry := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		record("registry", r)
		target := store.URL+"/blob"
		if override, err := os.ReadFile(filepath.Join(root, "redirect-target")); err == nil { target = string(override) }
		http.Redirect(w, r, target, http.StatusTemporaryRedirect)
	}))
	defer registry.Close()
	token := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		record("token", r)
		if r.URL.Path == "/redirect" {
			http.Redirect(w, r, store.URL+"/token", http.StatusFound)
			return
		}
		_, _ = fmt.Fprintln(w, `{"token":"fixture-token"}`)
	}))
	defer token.Close()
	if err := os.WriteFile(filepath.Join(root, "ca.pem"),
		pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: store.Certificate().Raw}), 0600); err != nil { panic(err) }
	endpoints, err := json.Marshal(map[string]string{"token": token.URL, "registry": registry.URL, "store": store.URL})
	if err != nil { panic(err) }
	if err := os.WriteFile(filepath.Join(root, "endpoints.json"), endpoints, 0600); err != nil { panic(err) }
	select {}
}
GO
GOCACHE="${TEST_TMPDIR:-$work}/gocache" go build -o "$work/tls/origins" "$work/tls/origins.go"
"$work/tls/origins" "$work/tls" "$work/payloads/tarred" > "$work/tls/stdout" 2> "$work/tls/stderr" &
servers+=("$!")
for ((attempt = 0; attempt < 100; attempt++)); do
  [[ ! -s "$work/tls/endpoints.json" ]] || break
  sleep 0.1
done
[[ -s "$work/tls/endpoints.json" ]] || { cat "$work/tls/stderr" >&2; exit 1; }
tls_token=$(jq -r .token "$work/tls/endpoints.json")
tls_registry=$(jq -r .registry "$work/tls/endpoints.json")
tls_store=$(jq -r .store "$work/tls/endpoints.json")
# Only the token endpoint is routed to a distinct origin; every curl option is unchanged.
# This lets the production fetch run its token, registry and store calls against three origins.
cat > "$work/tls-bin/curl" <<SH
#!/usr/bin/env bash
printf '%s\n' "\$@" > "$work/tls/curl-arguments"
args=()
for argument in "\$@"; do
  case \$argument in
    "$tls_registry/token?"*) argument="$tls_token/token?\${argument#*\\?}" ;;
  esac
  args+=("\$argument")
done
exec "$real_curl" "\${args[@]}" --retry-max-time 1
SH
chmod 0755 "$work/tls-bin/curl"
curl_home="$work/tls/home"
mkdir -p "$curl_home"
printf 'location\nlocation-trusted\nheader = "X-Curlrc-Control: configured"\n' > "$curl_home/.curlrc"
tls_env=(HOME="$curl_home" CURL_HOME="$curl_home" XDG_CONFIG_HOME="$curl_home"
  CURL_CA_BUNDLE="$work/tls/ca.pem" NO_PROXY='*' no_proxy='*'
  CI_TOOLS_MANIFEST="$manifest" CI_TOOLS_GHCR_BASE="$tls_registry" CI_TOOLS_REDIRECT_HTTP=
  RUNNER_TEMP="$runner_temp" PATH="$work/tls-bin:$PATH")
control_status=$(env "${tls_env[@]}" "$real_curl" -sS -o /dev/null -w '%{http_code}' "$tls_token/redirect")
check "without isolation the real .curlrc follows the redirect and the store refuses its header" "$(is "$control_status" 418)"
check "the unisolated request actually sent the configured header to both origins" \
  "$(jq -se 'length == 2 and all(.[]; .method == "GET" and .curlrc_header == "configured")' "$work/tls/token.jsonl" "$work/tls/store.jsonl")"
: > "$work/tls/token.jsonl"
: > "$work/tls/store.jsonl"
set +e
token_answer=$(env "${tls_env[@]}" bash -euo pipefail -c \
  'source "$1"; ci_tools__curl_held "$2" 2 "$3"' bash "$helper" "$work/tls/token-body" "$tls_token/redirect")
token_status=$?
set -e
check "the isolated token request returns its original redirect, not the store answer" \
  "$(is "$token_status ${token_answer%% *}" '0 302')"
check "and never asks the store for the redirected token" "$(is "$(cat "$work/tls/store.jsonl")" "")"
check "the token request is GET with no configured header or authorization" \
  "$(jq -se 'length == 1 and all(.[]; .method == "GET" and .curlrc_header == "" and .authorization == "none")' "$work/tls/token.jsonl")"
: > "$work/tls/token.jsonl"
set +e
env "${tls_env[@]}" bash -euo pipefail -c \
  'source "$1"; ci_tools_fetch_fallback tarred "$2"' bash "$helper" "$work/tls/download"
tls_get_status=$?
set -e
check "the real isolated token/registry/store GET succeeds with verified bytes" \
  "$(is "$tls_get_status $(digest_of "$work/tls/download")" "0 $TARRED")"
tls_head=$(env "${tls_env[@]}" bash -euo pipefail -c \
  'source "$1"; ci_tools_registry_head fixture-token "$2" "$3"' bash "$helper" "$work/tls/headers" "$tls_registry/blob")
check "the isolated redirected HEAD returns the store final status" "$(is "$tls_head" 200)"
check "the token origin sees only an anonymous unconfigured GET" \
  "$(jq -se 'length == 1 and all(.[]; .method == "GET" and .curlrc_header == "" and .authorization == "none")' "$work/tls/token.jsonl")"
check "the registry sees GET then HEAD, both bearing the expected token and no curlrc header" \
  "$(jq -se 'map(.method) == ["GET", "HEAD"] and all(.[]; .authorization == "expected-bearer" and .curlrc_header == "")' "$work/tls/registry.jsonl")"
check "the store sees GET then HEAD with neither a bearer nor a curlrc header" \
  "$(jq -se 'map(.method) == ["GET", "HEAD"] and all(.[]; .authorization == "none" and .curlrc_header == "")' "$work/tls/store.jsonl")"
set +e
env "${tls_env[@]}" CURL_CA_BUNDLE= bash -euo pipefail -c \
  'source "$1"; ci_tools__curl_store "$2" 2 "$3"' bash "$helper" "$work/tls/untrusted.out" "$tls_store/blob" \
  > "$work/tls/untrusted.stdout" 2> "$work/tls/untrusted.err"
untrusted_status=$?
set -e
check "the production store curl refuses an untrusted TLS certificate" "$(is "$untrusted_status" 60)"
check "the untrusted request delivered no body" "$(is "$([[ -s $work/tls/untrusted.out ]] && echo body || echo empty)" empty)"
check "the untrusted request reached no store handler" "$(is "$(jq -s length "$work/tls/store.jsonl")" 2)"

# The registry's Location is allowed, but its store redirects onward from HTTPS to HTTP.
# Both calls must enforce the production protocol restriction, not curl's default schemes.
printf '%s' "$tls_store/downgrade" > "$work/tls/redirect-target"
for method in GET HEAD; do
  : > "$work/tls/store.jsonl"
  : > "$work/tls/downgrade.jsonl"
  set +e
  if [[ $method == GET ]]; then
    protocol_out=$(env "${tls_env[@]}" bash -euo pipefail -c \
      'source "$1"; ci_tools_fetch_fallback tarred "$2"' bash "$helper" "$work/tls/protocol-download" 2>&1)
  else
    protocol_out=$(env "${tls_env[@]}" bash -euo pipefail -c \
      'source "$1"; ci_tools_registry_head fixture-token "$2" "$3"' bash "$helper" "$work/tls/protocol-headers" "$tls_registry/blob" 2>&1)
  fi
  protocol_status=$?
  set -e
  if [[ $method == GET ]]; then
    check "store GET refuses the protocol downgrade" "$(is "$protocol_status" 1)"
    check "store GET attributes the refusal to the store curl" "$(contains "$protocol_out" 'that store did not serve the blob (curl exit 1)')"
    check "store GET publishes no downgraded bytes" "$(nothing_at "$work/tls/protocol-download")"
  else
    check "store HEAD reports no accepted final status" "$(contains "$protocol_out" '^000$')"
  fi
  check "$method invoked the real store curl" \
    "$(is "$(grep -cxF "$tls_store/downgrade" "$work/tls/curl-arguments" || true)" 1)"
  check "$method reached the allowed HTTPS store without a bearer" \
    "$(jq -se --arg method "$method" 'length > 0 and all(.[]; .method == $method and .path == "/downgrade" and .authorization == "none")' "$work/tls/store.jsonl")"
  check "$method never reached the disallowed HTTP origin" "$(is "$(cat "$work/tls/downgrade.jsonl")" "")"
done
rm -- "$work/tls/redirect-target"
if [[ -n ${CI_TOOLS_TEST_EVIDENCE_DIR:-} ]]; then
  mkdir -- "$CI_TOOLS_TEST_EVIDENCE_DIR/curlrc-tls"
  cp -- "$work/tls/"*.jsonl "$CI_TOOLS_TEST_EVIDENCE_DIR/curlrc-tls/"
fi
curl_home=""

echo "case: ghcr-mirror — a token answer that holds no token"
# The answer is read through the one token reader, and an answer it finds no `.token` in is a
# token request that failed: no blob is asked for with a bearer that is no token.
origin token-missing
rm -- "$root/$ASSET_PATH"
printf '{"not_a_token":"x"}\n' > "$root/ghcr/token"
dest="$work/dest/token-missing"
run ci_tools_fetch tarred "$dest"
check "fails" "$(is "$status" 1)"
check "names both sources, and that the token answer held no token" \
  "$(contains "$out" '^::error::ci-tools: tarred: no source served the bytes; github-release: curl exit 22; ghcr-mirror: the pull token request answered no .token this run could read$')"
check "and no blob was asked for" "$(is "$(asked_for "$log" "/ghcr/v2/")" false)"
check "nothing is at the destination" "$(nothing_at "$dest")"
check "and no temporary file is left" "$(is "$(temporary_files)" "")"
run ci_tools_ghcr_token 60 pull,push
check "a token request handed a scope fails, since every token of this file is the anonymous pull" \
  "$(is "$status" 1)"
check "saying what it takes" \
  "$(contains "$out" "^::error::ci-tools: ci_tools_ghcr_token takes an optional per-attempt bound, and this call gave 2$")"

for token_case in null number object documents; do
  echo "case: ghcr-mirror — a token answer holding $token_case"
  origin "token-$token_case"
  rm -- "$root/$ASSET_PATH"
  case $token_case in
    null) token_answer='{"token":null}' ;;
    number) token_answer='{"token":5}' ;;
    object) token_answer='{"token":{"value":"x"}}' ;;
    documents) token_answer='{"token":"first"} {"token":"second"}' ;;
  esac
  printf '%s\n' "$token_answer" > "$root/ghcr/token"
  run ci_tools_ghcr_token
  check "the token request fails" "$(is "$status" 1)"
  check "and reports no readable token" \
    "$(is "$out" "the pull token request answered no .token this run could read")"
  dest="$work/dest/token-$token_case"
  run ci_tools_fetch tarred "$dest"
  check "the fetch fails" "$(is "$status" 1)"
  check "and names both sources and the unreadable token answer" \
    "$(contains "$out" '^::error::ci-tools: tarred: no source served the bytes; github-release: curl exit 22; ghcr-mirror: the pull token request answered no .token this run could read$')"
  check "and no blob was asked for" "$(is "$(asked_for "$log" "/ghcr/v2/")" false)"
  check "and no request carried a bearer" \
    "$(is "$(contains "$(cat "$log.auth")" ' Bearer ')" false)"
  check "nothing is at the destination" "$(nothing_at "$dest")"
  check "and no temporary file is left" "$(is "$(temporary_files)" "")"
done

echo "case: ci_tools_registry_head — a HEAD the package answers, and one it redirects to the store"
# The HEAD .github/scripts/mirror-ci-tools.sh and the tool-fallback job read the package with. A
# registry may answer a HEAD of a blob with a redirect to the store that holds it, so the HEAD
# follows it, and the bearer goes with the first request alone: the store is read in a call of its
# own, handed no header, which the forwarding curl the redirect runs under would otherwise pass
# on. A redirect that names no address is refused, naming its status.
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
check "and the store HEAD process arguments contain no bearer" \
  "$(is "$(grep -c fixture-token "$curl_arguments" || true)" 0)"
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
for target in "gopher://127.0.0.1:1/1x" "$store_base$blob_path"; do
  printf '302 %s\n' "$target" > "$root$blob_path.redirect"
  redirect_http=""
  run ci_tools_registry_head fixture-token "$work/head-headers" "$head_url"
  redirect_http=1
  authority=${target#*://}
  check "HEAD refuses a ${target%%:*} registry redirect" \
    "$(contains "$out" "a redirect to ${target%%://*}://${authority%%/*}, which this run does not follow: it reads a store at an https address alone")"
  check "HEAD preserves the refused registry status" "$(contains "$out" '^302$')"
  check "HEAD invokes no store curl for the refused scheme" \
    "$(is "$(grep -cxF "$head_url" "$curl_arguments" || true)" 1)"
  check "the refused HEAD reaches no store" "$(is "$(cat "$store_log.auth")" "$blob_path none")"
done
printf '302 %s\n' "$store_base$blob_path" > "$root$blob_path.redirect"
curl_home="$work/curlrc-home"
run ci_tools_registry_head fixture-token "$work/head-headers" "$head_url"
curl_home=""
check "under a .curlrc that names location-trusted, the redirect to the store reads its 200" "$(is "$out" 200)"
check "and the store was asked once more, again with no Authorization header" \
  "$(is "$(cat "$store_log.auth")" "$blob_path none"$'\n'"$blob_path none")"

echo "case: github-release — a release asset that redirects to another origin"
# A request that carries no credential follows a redirect, as a release download must: github.com
# answers an asset with a 302 to release-assets.githubusercontent.com, and npm, PyPI and
# get.pulumi.com redirect too. The request that carries a credential is the one that follows none.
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
# A digest mismatch is a supply-chain signal, not an outage: the second source is never read
# after one, because the question it would answer is already answered.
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
# curl exits 23 where it could not write the file it was handed, which is a failure of this run
# and of nothing else: a runner with no room left is the live shape of it. So the refusal names
# this run and that file, says nothing of any source or the bytes it serves, and the fetch stops
# there — the second source cannot serve a file this runner will not let a fetch write, and
# reading it would cost a second full retry ladder for that answer.
# The stand-in mktemp is what lets a case name that file: it hands this row's fetch a symlink to
# a directory, which curl cannot open at any attempt of its ladder.
origin primary-write-error
dest="$work/dest/primary-write-error"
run_with_temp tarred "$work/dest" ci_tools_fetch tarred "$dest"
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
run_with_temp tarred "$work/dest" ci_tools_fetch_primary tarred "$dest"
check "fails" "$(is "$status" 1)"
check "is refused in the words the primary's write error is refused in" \
  "$(contains "$out" "^::error::ci-tools: tarred: $WRITE_WHY$")"
check "and says of no source that it did not serve the bytes" \
  "$(is "$(contains "$out" 'did not serve the bytes')" false)"
check "nothing is at the destination" "$(nothing_at "$dest")"
check "and no temporary file is left" "$(is "$(temporary_files)" "")"

echo "case: github-release — the second source's own fetch cannot write it either"
# The same exit on the other side, refused in the same words: ci_tools_fetch_fallback reads the
# second source alone, so this is that source's own fetch failing to write, and what is known is
# again this run and not the service whose bytes were never written down.
origin second-write-error
dest="$work/dest/second-write-error"
run_with_temp clitool "$work/dest" ci_tools_fetch_fallback clitool "$dest"
check "fails" "$(is "$status" 1)"
check "is refused in the words the primary's write error is refused in" \
  "$(contains "$out" "^::error::ci-tools: clitool: $WRITE_WHY$")"
check "and says of no source that it served nothing" \
  "$(is "$(contains "$out" 'no source served the bytes')" false)"
check "nothing is at the destination" "$(nothing_at "$dest")"
check "and no temporary file is left" "$(is "$(temporary_files)" "")"

echo "case: github-release — a destination that fills part way through the write"
# The shape a runner actually meets: a destination this run can open and cannot fill. /dev/full
# is that exactly — every write to it is ENOSPC, which is what a runner with no room left gives
# a fetch part way through the write — so curl opens it, writes into it, and answers with the
# same exit 23 it answers a file it could never open with. It is refused as this run's fault in
# the one sentence, and the second source is still not read.
origin enospc-mid-write
dest="$work/dest/enospc-mid-write"
run_with_temp tarred /dev/full ci_tools_fetch tarred "$dest"
check "fails" "$(is "$status" 1)"
check "is refused in the words every write error of this run is refused in" \
  "$(contains "$out" "^::error::ci-tools: tarred: $WRITE_WHY$")"
check "the release asset was asked for" \
  "$(is "$(asked_for "$log" "/github/")" true)"
check "and the second source was never read" "$(is "$(asked_for "$log" "/ghcr/")" false)"
check "nothing is at the destination" "$(nothing_at "$dest")"
check "and no temporary file is left" "$(is "$(temporary_files)" "")"

echo "case: github-release — a primary that does not serve the bytes still reads the second source"
# The control for the four cases above: the fall-through is narrowed to curl's write error and
# not removed. This primary answers 404 — curl exit 22, which says something about that address
# and nothing about this run — so the copy is read and serves the row, exactly as before that
# one exit was told apart.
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
# jj's shape: mise fetches the primary bytes, so there is no primary here to try. Either entry
# goes straight to the copy, and neither reads a release asset.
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
# These cases read the manifest and no source. The base they are run with points at a port
# nothing listens on, which is the statement that no source is read here.
base="http://127.0.0.1:1"
run ci_tools_digest tarred
check "ci_tools_digest prints the row's digest" "$(is "$out" "$TARRED")"
check "and exits 0" "$(is "$status" 0)"
run ci_tools_field packaged npm_package
check "ci_tools_field prints the field asked for" "$(is "$out" "@fixture/packaged")"
# jjlike's primary is empty: a third party fetches that row's primary bytes.
run ci_tools_field jjlike primary
check "an empty field is an empty line, not a failure" "$(is "$status" 0)"
check "and prints nothing" "$(is "$out" "")"
run ci_tools_digest crane
check "an unknown row fails" "$(is "$status" 1)"
check "naming the row and what the manifest holds" \
  "$(contains "$out" "^::error::ci-tools: crane: $manifest holds no row of that name (it holds: clitool, jjlike, nullprimary, oddprimary, oddsource, packaged, plugin, tarmembered, tarred, wheeled, xzmembered)$")"
run ci_tools_field tarred npm_package
check "a field this row does not carry fails" "$(is "$status" 1)"
check "naming the row and the field" \
  "$(contains "$out" "^::error::ci-tools: tarred: this row of the manifest carries no field 'npm_package'")"

echo "case: a field the manifest leaves null"
# `primary:` with no value is a row whose primary bytes a third party fetches, and it reads as
# an empty string. Python's own `None` would reach the caller as the word None: the fetch would
# take that word for a URL and spend the whole retry ladder on it before it read the second
# source, and the filler would ask tar for a member of that name.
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
# The one reader of a source word: .github/actions/install-jj and .github/actions/setup-bun take
# both of theirs from here, so a row that moved to another second source cannot leave an action
# naming a service that served no byte of what it installed.
# These cases read the manifest and no source, so the base is a port nothing listens on.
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
# One list decides the words of both sides, so a word this file reads as a second source and as
# no row's primary is refused by the side it was written on, here and where the bytes are read.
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
# One owner of that address: ci_tools_registry_url builds it from the CI_TOOLS_GHCR_BASE seam
# and the manifest's own `registry:`, ci_tools_blob_url is that address and the row's digest,
# and .github/scripts/mirror-ci-tools.sh reads it and builds its push's reference from it, so the
# filler of a copy and every reader of one address one package. These cases read the manifest
# and no source, so the base is a port nothing listens on.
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

echo "case: pulumi-releases — the member of a .tar.xz is the row's bytes"
# The same row's shape with an xz tarball: `tar -xO` reads its compression off the file, and
# neither the row nor the helper names it.
origin url-xz-member
dest="$work/dest/url-xz-member"
run ci_tools_fetch xzmembered "$dest"
check "exits 0" "$(is "$status" 0)"
check "the destination holds the member's bytes" "$(is "$(digest_of "$dest")" "$JJLIKE")"
check "names the source that served them" \
  "$(contains "$out" "^ci-tools: xzmembered: pulumi-releases served the bytes, sha256 $JJLIKE$")"
check "read the address the row writes" "$(is "$(asked_for "$log" "/$XZMEMBER_URL_PATH")" true)"
check "and left no temporary file" "$(is "$(temporary_files)" "")"

echo "case: github-release — the primary carries a digest of its own and a member"
# uv's shape: the archive is held to `primary_digest`, the row's own `digest` is of the member
# inside it, and the member is what reaches the destination.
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
# That archive holds the member the row pins and is not the archive the row pins, which is what
# says the archive's own digest is checked and not the member's alone. A mismatch is a
# supply-chain signal, so the second source is not read after one.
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
# An archive without the member is a refusal naming the member and the archive, and not an empty
# file the digest check would refuse for the wrong reason. unzip's exit 11 is the one exit its
# manual gives for no matching file, and the refusal says so; and since pypi served the wheel,
# the refusal says it served the bytes and never that no source did.
origin url-member-missing
rm -- "$root/$WHEELED_ASSET_PATH"
cp "$work/payloads/wheeled.no-member.whl" "$root/$WHEEL_PATH"
dest="$work/dest/url-member-missing"
run ci_tools_fetch wheeled "$dest"
check "fails" "$(is "$status" 1)"
check "says what the primary did, that pypi served the bytes, and which member that archive does not hold, in unzip's words" \
  "$(contains "$out" '^::error::ci-tools: wheeled: github-release did not serve the bytes (curl exit 22); pypi served the bytes, and the archive at https://files.example.org/packages/py3/w/wheeled/wheeled-7.0.0-py3-none-any.whl holds no wheeled-7.0.0.data/scripts/wheeled (unzip exit 11: .*wheeled-7.0.0.data/scripts/wheeled) — refusing$')"
check "and never says that no source served the bytes" \
  "$(is "$(contains "$out" 'no source served the bytes')" false)"
check "nothing is at the destination" "$(nothing_at "$dest")"
check "and no temporary file is left" "$(is "$(temporary_files)" "")"

echo "case: pypi — the archive holds the member and its bytes are damaged"
# One byte of the member's own data changed, which unzip meets as a CRC-32 the archive's own
# header no longer matches, after it wrote that member's bytes. Nothing unverified is installed,
# and the refusal names unzip's exit and quotes what unzip said rather than calling the member
# absent, as the case above is, or naming a cause unzip's exit does not.
origin url-member-damaged
rm -- "$root/$WHEELED_ASSET_PATH"
cp "$work/payloads/wheeled.damaged.whl" "$root/$WHEEL_PATH"
dest="$work/dest/url-member-damaged"
run ci_tools_fetch wheeled "$dest"
check "fails" "$(is "$status" 1)"
check "says pypi served the bytes and the member did not come out, in unzip's exit and words" \
  "$(contains "$out" '^::error::ci-tools: wheeled: github-release did not serve the bytes (curl exit 22); pypi served the bytes, and the archive at https://files.example.org/packages/py3/w/wheeled/wheeled-7.0.0-py3-none-any.whl did not give up wheeled-7.0.0.data/scripts/wheeled (unzip exit 2: .*bad CRC.*) — refusing$')"
check "and does not call the member absent" \
  "$(is "$(contains "$out" "holds no wheeled-7.0.0.data/scripts/wheeled")" false)"
check "and never says that no source served the bytes" \
  "$(is "$(contains "$out" 'no source served the bytes')" false)"
check "nothing is at the destination" "$(nothing_at "$dest")"
check "and no temporary file is left" "$(is "$(temporary_files)" "")"
# That same archive through ci_tools_extract itself, which is where the destination is written.
# unzip wrote the member's bytes before it refused them, so what a caller that names its own
# destination is left with is read here, on the function this file's header calls public.
base="http://127.0.0.1:1"
dest="$work/dest/extract-damaged"
run ci_tools_extract "$work/payloads/wheeled.damaged.whl" wheeled-7.0.0.data/scripts/wheeled \
  "$dest" https://files.example.org/packages/py3/w/wheeled/wheeled-7.0.0-py3-none-any.whl
check "ci_tools_extract called directly fails too" "$(is "$status" 1)"
check "and leaves nothing at the destination it was given, the bytes unzip wrote included" \
  "$(nothing_at "$dest")"

echo "case: npm — the package tarball holds no such member"
# The first of the tar arm's two outcomes: a healthy tarball the member is not in. The arm
# cannot tell it from the case after it, so the sentence names the member, the archive and tar's
# exit, quotes tar, and names no cause at all; npm served the tarball, and the sentence says so.
origin npm-member-missing
cp "$work/payloads/packaged.no-member.tgz" "$root/npm/@fixture/packaged/-/packaged-3.0.0.tgz"
dest="$work/dest/npm-member-missing"
run ci_tools_fetch_fallback packaged "$dest"
check "fails" "$(is "$status" 1)"
check "says npm served the bytes and names the member, the archive and tar's exit and words" \
  "$(contains "$out" "^::error::ci-tools: packaged: npm served the bytes, and the archive at $base/npm/@fixture/packaged/-/packaged-3.0.0.tgz did not give up package/bin/packaged (tar exit 2: tar: .*) — refusing\$")"
check "and never says that no source served the bytes" \
  "$(is "$(contains "$out" 'no source served the bytes')" false)"
check "nothing is at the destination" "$(nothing_at "$dest")"
check "and no temporary file is left" "$(is "$(temporary_files)" "")"

echo "case: pulumi-releases — the .tar.gz holds the member and its bytes are damaged"
# The other tar outcome: the tarball does hold the member and one changed byte of its gzip
# framing means no reader reaches it. The refusal is the sentence of the case above, which is
# this arm's statement that it names no cause it cannot prove.
origin url-tar-damaged
cp "$work/payloads/tarmembered.damaged.tar.gz" "$root/$TARMEMBER_URL_PATH"
dest="$work/dest/url-tar-damaged"
run ci_tools_fetch tarmembered "$dest"
check "fails" "$(is "$status" 1)"
check "is refused in the sentence the absent member above is refused in, with what gzip and tar said" \
  "$(contains "$out" "^::error::ci-tools: tarmembered: pulumi-releases served the bytes, and the archive at https://releases.example.com/plugins/tarmembered-v9.0.0-linux-amd64.tar.gz did not give up ./jjlike (tar exit 2: .*gzip.*) — refusing\$")"
check "nothing is at the destination" "$(nothing_at "$dest")"
check "and no temporary file is left" "$(is "$(temporary_files)" "")"
# That same tarball through ci_tools_extract itself, as the damaged wheel above is read: the
# fetches hand this function a temporary file of their own and remove it themselves, so what
# a caller that names its own destination is left with when tar fails is pinned here and
# nowhere else.
base="http://127.0.0.1:1"
dest="$work/dest/extract-tar-damaged"
run ci_tools_extract "$work/payloads/tarmembered.damaged.tar.gz" ./jjlike \
  "$dest" https://releases.example.com/plugins/tarmembered-v9.0.0-linux-amd64.tar.gz
check "ci_tools_extract called directly fails too" "$(is "$status" 1)"
check "and leaves nothing at the destination it was given" "$(nothing_at "$dest")"

echo "case: ci_tools_extract — a destination this run cannot write, by either arm"
# The one failure of this run either arm can prove before a byte of an archive is read: the
# pre-check opens the destination, so both arms refuse it in the one sentence, before the wheel
# below reaches unzip and before the tarball below reaches tar, and with the write error's own
# status, which no caller reads as anything a source did. The destination here is under a
# directory this file never makes.
# ci_tools_extract takes no row, so neither call reads the manifest, and neither reads a
# source: the base is a port nothing listens on.
base="http://127.0.0.1:1"
dest="$work/dest/no-such-directory/extract-oserror"
run ci_tools_extract "$work/payloads/wheeled.whl" wheeled-7.0.0.data/scripts/wheeled \
  "$dest" https://files.example.org/packages/py3/w/wheeled/wheeled-7.0.0-py3-none-any.whl
check "the zip arm fails with the write error's status" "$(is "$status" 23)"
check "saying this run cannot write the destination, and claiming nothing of the archive" \
  "$(contains "$out" "^this run cannot write $dest, so https://files.example.org/packages/py3/w/wheeled/wheeled-7.0.0-py3-none-any.whl was never read for wheeled-7.0.0.data/scripts/wheeled, and nothing here is a statement about the bytes that address served$")"
check "and gives no exit of an unzip it never ran" \
  "$(is "$(contains "$out" "unzip exit")" false)"
check "and does not call the member absent" \
  "$(is "$(contains "$out" "holds no wheeled-7.0.0.data/scripts/wheeled")" false)"
check "and nothing is at the destination" "$(nothing_at "$dest")"
dest="$work/dest/no-such-directory/extract-oserror-tar"
run ci_tools_extract "$work/payloads/tarmembered.tar.gz" ./jjlike \
  "$dest" https://releases.example.com/plugins/tarmembered-v9.0.0-linux-amd64.tar.gz
check "the tar arm fails with the same status" "$(is "$status" 23)"
check "in the same sentence, which is the one pre-check both arms share" \
  "$(contains "$out" "^this run cannot write $dest, so https://releases.example.com/plugins/tarmembered-v9.0.0-linux-amd64.tar.gz was never read for ./jjlike, and nothing here is a statement about the bytes that address served$")"
check "and gives no exit of a tar it never ran" "$(is "$(contains "$out" "tar exit")" false)"
check "and nothing is at the destination" "$(nothing_at "$dest")"

echo "case: ci_tools_extract — a destination that opens and fills part way through the write"
# A destination that opens and cannot be filled, which is what a full disk is, here a link to
# /dev/full. unzip's `-p` reports no failed write of what it took out (unzip 6.00 exits 0), so the
# helper writes the member through `cat`, whose own exit says this run could not write it; tar
# reports its own failed write. The zip arm answers with the write error and names no source;
# tar's exit 2 is the one it gives every failure, so the tar arm quotes tar and claims no cause.
# Each takes away the link it was given.
ln -sfn /dev/full "$work/dest/full-zip"
run ci_tools_extract "$work/payloads/wheeled.whl" wheeled-7.0.0.data/scripts/wheeled \
  "$work/dest/full-zip" https://files.example.org/packages/py3/w/wheeled/wheeled-7.0.0-py3-none-any.whl
check "the zip arm fails with the write error's status" "$(is "$status" 23)"
check "saying this run could not write what unzip took out, in the write's own words" \
  "$(contains "$out" "^this run could not write $work/dest/full-zip with what unzip took out of the archive at https://files.example.org/packages/py3/w/wheeled/wheeled-7.0.0-py3-none-any.whl for wheeled-7.0.0.data/scripts/wheeled (cat exit 1: .*No space left on device), which says nothing about the bytes that address served$")"
check "and nothing is at the destination" "$(nothing_at "$work/dest/full-zip")"
ln -sfn /dev/full "$work/dest/full-tar"
run ci_tools_extract "$work/payloads/tarmembered.tar.gz" ./jjlike \
  "$work/dest/full-tar" https://releases.example.com/plugins/tarmembered-v9.0.0-linux-amd64.tar.gz
check "the tar arm fails" "$(is "$status" 1)"
check "quoting tar's own words and naming no cause" \
  "$(contains "$out" "^the archive at https://releases.example.com/plugins/tarmembered-v9.0.0-linux-amd64.tar.gz did not give up ./jjlike (tar exit 2: .*No space left on device.*)$")"
check "and nothing is at the destination" "$(nothing_at "$work/dest/full-tar")"

echo "case: pypi — a member this run cannot write, after pypi served the wheel"
# The same fault inside a fetch: the member's destination, a temporary file of this run, is the
# link to /dev/full. The bytes arrived, so no other source is read, and the refusal names this
# run, says nothing against pypi, and does not say no source served the bytes.
origin url-member-unwritable
rm -- "$root/$WHEELED_ASSET_PATH"
dest="$work/dest/url-member-unwritable"
run_with_temp wheeled /dev/full ci_tools_fetch wheeled "$dest"
check "fails" "$(is "$status" 1)"
check "names this run's write and claims nothing of the bytes" \
  "$(contains "$out" "^::error::ci-tools: wheeled: this run could not write $mktemp_answer with what unzip took out of the archive at https://files.example.org/packages/py3/w/wheeled/wheeled-7.0.0-py3-none-any.whl for wheeled-7.0.0.data/scripts/wheeled (cat exit 1: .*), which says nothing about the bytes that address served — refusing$")"
check "and never says that no source served the bytes" \
  "$(is "$(contains "$out" 'no source served the bytes')" false)"
check "nothing is at the destination" "$(nothing_at "$dest")"
check "and no temporary file is left" "$(is "$(temporary_files)" "")"

echo "case: ci_tools_extract — a tampered zip"
# Archive damage unzip has an exit of its own for: one flipped bit of the member's
# central-directory flag word says the member is encrypted, and a compression method nobody
# implements is another. Neither exit names a cause in unzip's manual, so each is refused in
# unzip's exit and words, never as an absent member, and nothing reaches the destination.
for damage in flagged method; do
  dest="$work/dest/extract-$damage"
  run ci_tools_extract "$work/payloads/wheeled.$damage.whl" \
    wheeled-7.0.0.data/scripts/wheeled "$dest" \
    https://files.example.org/packages/py3/w/wheeled/wheeled-7.0.0-py3-none-any.whl
  check "the $damage wheel fails" "$(is "$status" 1)"
  check "naming the member, the archive and unzip's exit, with no cause" \
    "$(contains "$out" "^the archive at https://files.example.org/packages/py3/w/wheeled/wheeled-7.0.0-py3-none-any.whl did not give up wheeled-7.0.0.data/scripts/wheeled (unzip exit [1-9][0-9]*: .*)$")"
  check "and does not call the member absent" \
    "$(is "$(contains "$out" "holds no wheeled-7.0.0.data/scripts/wheeled")" false)"
  check "and nothing is at the destination" "$(nothing_at "$dest")"
done

echo "case: a temporary file this run cannot make"
# mktemp refuses, on either side of a fetch: a fault of this run, which no other source mends.
# The fetch's own file refuses before any byte is asked for; the file a primary's member is
# taken out into refuses after the primary served, and reads no second source; and the archive
# a second source's member comes out of, the npm tarball and the pull token's answer each refuse
# in the words of a local write fault, never as a source that did not serve.
origin temp-refused
dest="$work/dest/temp-refused"
run_with_temp tarred fail ci_tools_fetch tarred "$dest"
check "the fetch's own file: it fails" "$(is "$status" 1)"
check "naming this run and no source" \
  "$(contains "$out" "^::error::ci-tools: tarred: this run could not make a temporary file to fetch into, which says nothing about any source — refusing$")"
check "and asks no source for anything" "$(is "$(cat "$log")" "")"
check "and nothing is at the destination" "$(nothing_at "$dest")"
run_with_temp wheeled-member fail ci_tools_fetch wheeled "$dest"
check "the primary's member: it fails" "$(is "$status" 1)"
check "saying the primary served the bytes" \
  "$(contains "$out" "^::error::ci-tools: wheeled: github-release served the bytes, and this run could not make a temporary file for the wheeled-7.0.0/wheeled it must take out of them, which says nothing about github-release — refusing$")"
check "and reads no second source" "$(is "$(asked_for "$log" "/url/")" false)"
check "and nothing is at the destination" "$(nothing_at "$dest")"
for refused in "tarmembered|tarmembered-archive|the archive at https://releases.example.com/plugins/tarmembered-v9.0.0-linux-amd64.tar.gz" \
  "packaged|packaged-npm|the package tarball" "tarred|ghcr-token|the pull token"; do
  IFS='|' read -r row template what <<<"$refused"
  rm -f -- "$root/$ASSET_PATH"
  run_with_temp "$template" fail ci_tools_fetch "$row" "$dest"
  check "$row, $template: it fails" "$(is "$status" 1)"
  check "$row, $template: naming this run and the file it could not make" \
    "$(contains "$out" "^::error::ci-tools: $row: this run could not make a temporary file for $what, which says nothing about any source — refusing$")"
  check "$row, $template: and never says that no source served the bytes" \
    "$(is "$(contains "$out" 'no source served the bytes')" false)"
  check "$row, $template: and nothing is at the destination" "$(nothing_at "$dest")"
done
check "and no temporary file is left" "$(is "$(temporary_files)" "")"

echo "case: the publication beside the destination"
# Verified bytes reach the destination by a rename beside it and by nothing else. A destination
# that was there is replaced by the verified bytes and nothing is left beside it; one that was
# there is left as it was where the fetch refuses, since removing it is the caller's; and a
# directory this run cannot make a file in, a staging copy it cannot write, a staging copy that
# is not the bytes and a move onto a destination that cannot take a file each refuse as this
# run's fault, read no second source and leave nothing new at the destination or beside it.
origin publication
mkdir -p "$work/dest/publication"
dest="$work/dest/publication/tarred"
printf 'what an earlier install left here\n' > "$dest"
run ci_tools_fetch tarred "$dest"
check "a destination that was there: the fetch exits 0" "$(is "$status" 0)"
check "and the destination holds the verified bytes" "$(is "$(digest_of "$dest")" "$TARRED")"
check "and nothing is left beside it" "$(is "$(staging_files "$work/dest/publication")" "")"
printf 'what an earlier install left here\n' > "$dest"
cp "$work/payloads/tarred.changed" "$root/$ASSET_PATH"
run ci_tools_fetch tarred "$dest"
check "a destination that was there, and a primary that serves other bytes: the fetch fails" "$(is "$status" 1)"
check "and the destination is as the caller left it" \
  "$(is "$(cat "$dest")" 'what an earlier install left here')"
check "and nothing is left beside it" "$(is "$(staging_files "$work/dest/publication")" "")"
cp "$work/payloads/tarred" "$root/$ASSET_PATH"
rm -f -- "$dest"
run_with_stage tarred /dev/full ci_tools_fetch tarred "$dest"
check "a staging copy this run cannot write: the fetch fails" "$(is "$status" 1)"
check "naming the source that served and this run's copy" \
  "$(contains "$out" "^::error::ci-tools: tarred: github-release served the pinned bytes, and this run could not copy them to its staging file $mktemp_answer beside $dest, which says nothing about github-release — refusing$")"
check "and reads no second source" "$(is "$(asked_for "$log" "/ghcr/")" false)"
check "and nothing is at the destination" "$(nothing_at "$dest")"
check "and no temporary file is left" "$(is "$(temporary_files)" "")"
: > "$cp_control"
run ci_tools_fetch tarred "$dest"
rm -f -- "$cp_control"
check "a staging copy that is not the bytes: the fetch fails" "$(is "$status" 1)"
check "naming this run's copy as what is not the bytes, and nothing against the source" \
  "$(contains "$out" "^::error::ci-tools: tarred: github-release served the pinned bytes, and the copy this run made of them at $work/dest/publication/.ci-tools-tarred.[A-Za-z0-9]* beside $dest is not those bytes (read sha256 [0-9a-f]*), which is a fault of this run and says nothing about github-release — refusing$")"
check "and reads no second source" "$(is "$(asked_for "$log" "/ghcr/")" false)"
check "and nothing is at the destination, nor beside it" \
  "$(is "$(nothing_at "$dest") $(staging_files "$work/dest/publication")" "true ")"
mkdir -p "$dest"
run ci_tools_fetch tarred "$dest"
check "a destination that is a directory: the fetch fails, and puts no file inside it" \
  "$(is "$status $(find "$dest" -mindepth 1 | wc -l)" "1 0")"
check "naming the move this run could not make" \
  "$(contains "$out" "^::error::ci-tools: tarred: github-release served the pinned bytes, and this run could not move them from its staging file onto $dest, which says nothing about github-release — refusing$")"
check "and reads no second source" "$(is "$(asked_for "$log" "/ghcr/")" false)"
check "and nothing is left beside it" "$(is "$(staging_files "$work/dest/publication")" "")"
rmdir -- "$dest"
readonly_dir="$work/dest/publication-readonly"
mkdir -p "$readonly_dir"
chmod 0555 "$readonly_dir"
if touch "$readonly_dir/probe" 2>/dev/null; then
  rm -f -- "$readonly_dir/probe"
  echo "  SKIP: this harness runs as a user a 0555 directory does not stop, so it cannot make a directory this run cannot write"
else
  run ci_tools_fetch tarred "$readonly_dir/tarred"
  check "a directory this run cannot write: the fetch fails" "$(is "$status" 1)"
  check "naming the staging file it could not make beside the destination" \
    "$(contains "$out" "^::error::ci-tools: tarred: github-release served the pinned bytes, and this run could not make a staging file beside $readonly_dir/tarred to publish them through, which says nothing about github-release — refusing$")"
  check "and reads no second source" "$(is "$(asked_for "$log" "/ghcr/")" false)"
  check "and nothing is in that directory" "$(is "$(find "$readonly_dir" -mindepth 1)" "")"
fi
chmod 0755 "$readonly_dir"
check "and no temporary file is left" "$(is "$(temporary_files)" "")"

echo "case: a RUNNER_TEMP on another filesystem than the destination"
# RUNNER_TEMP need not share the destination's filesystem, and a move between two filesystems is a
# copy a reader can find half done, so the destination must be written by a rename on its own.
# /dev/shm is a tmpfs wherever this harness has met it, which is another filesystem than this
# harness's own directory.
other_temp=''
if [ -d /dev/shm ] && [ -w /dev/shm ]; then
  other_temp=$(mktemp -d /dev/shm/ci-tools-test.XXXXXX)
fi
if [ -z "$other_temp" ] || [ "$(stat -c %d -- "$other_temp")" = "$(stat -c %d -- "$work/dest")" ]; then
  [ -z "$other_temp" ] || rmdir -- "$other_temp"
  echo "  SKIP: this harness found no RUNNER_TEMP it can make on another filesystem than its destination"
else
  origin cross-filesystem
  dest="$work/dest/cross-filesystem"
  run_temp=$other_temp
  : > "$mv_record"
  run ci_tools_fetch tarred "$dest"
  moves=$(cat "$mv_record")
  rm -f -- "$mv_record"
  run_temp=""
  check "the fetch exits 0" "$(is "$status" 0)"
  check "the destination holds the verified bytes" "$(is "$(digest_of "$dest")" "$TARRED")"
  check "and it was written by one move, of a file on its own filesystem into its own directory" \
    "$(is "$(grep -F " $dest" <<<"$moves" | awk '{ print ($1 == $2) }' | tr '\n' ' ')" "1 ")"
  check "and nothing is left beside it, nor in that RUNNER_TEMP" \
    "$(is "$(staging_files "$work/dest")$(find "$other_temp" -mindepth 1)" "")"
  rm -rf -- "$other_temp"
fi

echo "case: a RUNNER_TEMP and a destination whose names hold a backslash and a line break"
# GNU sha256sum starts its line with `\` where a file name it is handed holds either, so a digest
# read off that line is no digest of the bytes. The check of the fetched file under RUNNER_TEMP
# and the check of the staging copy beside the destination each meet such a name here, and the
# pinned bytes must pass both. cmp, which compares the bytes and reads no name, says what the
# destination holds.
origin escaped-names
escaped="$work/dest/back\\slash"$'\n'"line"
run_temp="$work/runner-temp-back\\slash"$'\n'"line"
mkdir -p "$escaped" "$run_temp"
dest="$escaped/tarred\\"$'\n'"tool"
run ci_tools_fetch tarred "$dest"
check "the fetch exits 0" "$(is "$status" 0)"
check "the destination holds exactly the bytes the origin served" \
  "$(cmp -s -- "$work/payloads/tarred" "$dest" && echo true || echo false)"
check "and nothing is left beside it, nor in that RUNNER_TEMP" \
  "$(is "$(staging_files "$escaped")$(find "$run_temp" -mindepth 1)" "")"
run_temp=""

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
# The pulumi CLI's shape: each side is a word and a URL of its own, read through its own seam.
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

echo "case: ci_tools_github_pin"
# A row's github:<owner>/<repo>@<version> is read from the first GitHub release-asset address
# among its primary, mirror_from and url, in that order whatever the row's own order, and that
# address's tag must be `v` and the row's version: the rule tools/bazelci/pins reads the worker
# image's JJ_TOOL, GH_STACK_TOOL and OMP_TOOL by, so each reader of a row names one build. These
# cases read a manifest of their own and no source.
base="http://127.0.0.1:1"
manifest_of_fetches=$manifest
manifest="$work/github-pin.yaml"
cat > "$manifest" <<'YAML'
tools:
  - name: mirrored
    version: 1.0.0
    primary: ""
    mirror_from: https://github.com/example/mirrored/releases/download/v1.0.0/mirrored.tar.gz
  - name: forked
    version: 1.0.0
    mirror_from: https://github.com/example/forked/releases/download/v1.0.0/forked.tar.gz
    primary: https://github.com/fork/forked/releases/download/v1.0.0/forked.tar.gz
  - name: offsite
    version: 2.0.0
    primary: https://example.com/offsite.tar.gz
    mirror_from: https://github.com/example/offsite/releases/download/v2.0.0/offsite.tar.gz
  - name: retagged
    version: 2.0.0
    primary: https://github.com/example/retagged/releases/download/v1.9.0/retagged.tar.gz
    mirror_from: https://github.com/example/retagged/releases/download/v2.0.0/retagged.tar.gz
  - name: unreleased
    version: 1.0.0
    primary: https://example.com/unreleased.tar.gz
pins:
  - name: urled
    version: 0.3.0
    url: https://github.com/github/urled/releases/download/v0.3.0/linux-amd64
YAML
run ci_tools_github_pin mirrored
check "an empty primary leaves the mirror_from's repository" \
  "$(is "$status $out" "0 github:example/mirrored@1.0.0")"
run ci_tools_github_pin forked
check "a primary that is a release asset is read before the mirror_from written above it" \
  "$(is "$status $out" "0 github:fork/forked@1.0.0")"
run ci_tools_github_pin offsite
check "a primary that is no release asset is passed over for the mirror_from" \
  "$(is "$status $out" "0 github:example/offsite@2.0.0")"
run ci_tools_github_pin urled
check "a pins row's url is read too" "$(is "$status $out" "0 github:github/urled@0.3.0")"
run ci_tools_github_pin retagged
check "a first release asset of another tag fails" "$(is "$status" 1)"
check "naming the field, its tag and the row's version" \
  "$(contains "$out" "^::error::ci-tools: retagged: this row's primary names the tag v1.9.0, and the row's version is 2.0.0, whose tag is v2.0.0$")"
run ci_tools_github_pin unreleased
check "a row with no release asset fails" "$(is "$status" 1)"
check "naming the three fields it read" \
  "$(contains "$out" "^::error::ci-tools: unreleased: this row names no GitHub release asset in its primary, mirror_from or url")"
manifest=$manifest_of_fetches

echo "case: the repository's own .github/ci-tools.yaml"
# The default manifest seam, and every row of the real file, read off that file rather than
# listed here, so a row added to the manifest is exercised: a row this helper cannot read fails
# here rather than in the job that installs the tool.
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
