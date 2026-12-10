#!/usr/bin/env bash
# Tests for `mirror-ci-tools.sh`, run against a real ORAS 1.4.0 and a real CNCF Distribution
# v3.0.0 registry: a row the package holds is held and nothing is pushed or prepared, and every
# read of it carries the anonymous pull token alone; a row it holds under no tag is read back from
# the package by its digest, with the release host down, and ORAS pushes those bytes at its tag; a
# row it lacks is filled by ORAS with the asset's exact bytes, or the member's, under the layer
# title and media type the row gives, with the Docker login of the run's DOCKER_CONFIG and no
# other credential, and the blob is read back anonymously; a fill the package did not keep, an
# ORAS push the registry refuses, an upload location ORAS cannot use and a manifest the registry
# will not take each fail naming the row, and the next run repairs the blob that last one left
# under no tag; a push with no Docker login, or with a login for another registry alone, fails
# naming the row after the held and cold rows before it are reported; an asset, a member or a held
# blob whose bytes are not the row's fails naming both digests and pushes nothing; a blob the
# package held and no longer holds fails naming the row; an asset that does not answer leaves the
# row cold and the run green; a run whose rows are all held or cold prepares no ORAS even with
# ORAS's own primary and copy both down, a run that needs a push and finds no ORAS anywhere
# refuses that row after the rows before it, and ORAS's own copy is filled with the ORAS its
# primary serves; a HEAD the package redirects to a store reaches it with no token, and one it
# redirects to file:// is refused; a state read that carried the Docker login is caught by the
# canary scan and by the origin's record; a registry base behind a path, a manifest with no row or
# no registry, and a row whose second source this repository reads from no service, each stop the
# run. And the copier's lazy bootstrap of the canonical ORAS release archive of this machine's
# row, at a push the run needs: from its release asset, from its copy with that asset down, and
# from its copy with no OCI client on PATH at all, each push made by the ORAS it extracted; and
# refused before any upload where the release asset serves corrupted bytes (and no copy is read
# after that refusal), where the asset is down and the copy's bytes are corrupted, and where
# neither source answers and no OCI client is on PATH.
#
# NO CASE REACHES THE NETWORK. Each case starts an origin of its own on 127.0.0.1
# (tools/citoolsproof/cmd/mirrororigin), at ports the kernel picks, and stops the origin of the
# case before it, so one origin runs at a time (two in the store case). An origin is two
# processes: a real Distribution v3.0.0, the executable CI_TOOLS_PROOF_REGISTRY_BINARY names and
# the origin holds to its pinned digest before it runs it, serving a filesystem store of the
# case's own under $state/registry; and in front of it the loopback front TestRegistryMatrix
# uses (tools/citoolsproof/registry_front.go), which relays every blob, upload and manifest
# request to Distribution. Distribution owns the registry's protocol and storage: what a blob or
# a tag answers, an upload's state and its digest check, and what a manifest may name. The front
# answers the registry API at its root, as ghcr.io does, the registry's token service at /token
# on that same host and port, and the release host under /github, so CI_TOOLS_GHCR_BASE is that
# origin and CI_TOOLS_GITHUB_BASE is that one path of it. The token service and the registry
# share a host and a port because ORAS 1.4.0 refused a token realm at another loopback host.
#
# WHAT THE FRONT ADDS, each a thing Distribution cannot be:
#   - the registry's authentication, as ghcr.io's: a request that carries no usable token is
#     answered 401 with a `WWW-Authenticate: Bearer realm=…,service="ghcr.io",scope=…`
#     challenge, a write takes the push token and a read the pull or the push token, and the
#     token service answers an anonymous request with the pull token and one with the push
#     credential as HTTP Basic with the push token. Distribution's own token authentication needs
#     an issuer and a signing certificate beside it, and these cases need to know which of the
#     three credentials each request carried;
#   - the release host, `assets/<path>` of the case's state, which is no registry's;
#   - a store a HEAD of a blob redirects to, which Distribution's filesystem store never does;
#   - the faults and Location forms `flags/<name>` asks for, read at each request:
#     `blob-head-404` for a package whose HEAD of a blob always answers 404, `blob-head-redirect`
#     for one that answers it with a 302 to the address the flag's file holds, `store` for an
#     origin that is the store such a redirect points at, `upload-500` for a registry that refuses
#     every upload, `manifest-put-500` for one that refuses every manifest, `location-unusable`
#     for an upload location ORAS cannot parse, and `absolute-location` and `no-query-location`
#     for one written as a whole URL and with no query. Distribution writes a path with its own
#     `_state` query, which is the default; where the front takes that query off, it puts the
#     same `_state` back on the upload's PUT, so Distribution still holds the upload;
#   - `requests.log`, one line per request, which is what a case reads to say what the run read
#     and wrote. A line records which credential the request carried — `none`, `pull-token`,
#     `push-token`, `push-credential` (the Basic credential the token service takes) or `other`
#     — and never a credential's value; a request refused for its credential ends with
#     `refused`. A GET of a blob or of an asset ends with its status and, for a 200, the sha256
#     of the bytes served: the receipt of the body the run received. The PUT of an upload records
#     the sha256 of the bytes it carried and `state=issued` where it carried the `_state`
#     Distribution wrote into that upload's location, `state=none` where it carried none. A
#     request Distribution did not answer ends with `relay-failed`, and every run checks for one.
# What the package holds before a run is written through Distribution's own API, at its own
# address past the front, so that setup traffic is in no case's log: `hold` uploads a row's blob
# and the OCI manifest ORAS 1.4.0 would write for it at the row's tag (built with jq), `put_blob`
# uploads a blob alone, `forget_blob` deletes one, and `corrupt` rewrites the bytes Distribution's
# store holds for a digest, which a registry then serves under that digest. `stored` and
# `layer_of` read the package back the same way.
#
# THE CREDENTIALS ARE CANARIES. The push credential, the pull token and the push token are
# dummy values that no byte of a case holds but where each belongs. The push credential is the
# one login of the Docker config each fixture makes for its origin's host, in a DOCKER_CONFIG
# directory of its own, as docker/login-action in ci.yaml's changes job writes the runner's login
# for ghcr.io; that directory is the one place a case does not scan. A run is handed no
# GITHUB_TOKEN and no GITHUB_ACTOR, and its HOME holds no login. Every curl the run starts and
# every audited ORAS call it makes records its arguments, and each case that runs the copier reads
# the raw bytes of those arguments, of the run's whole output, of the origin's state — its log,
# Distribution's whole store and log — and of the run's HOME and RUNNER_TEMP, for each of the three
# values and for the two other spellings of the push credential a request or a file would carry:
# the base64 of its Basic form and the base64 of the password alone. Any of them fails the case.
#
# THE ORAS THESE CASES RUN, in two classes of evidence.
# The audited wrapper, which every case but the canonical bootstrap ones runs: a real ORAS 1.4.0
# the harness takes from PATH (`command -v oras`), and the harness fails, rather than skipping,
# where there is none. The harness packs a two-line wrapper of it into the tarball the fixture's
# `oras` row names — the wrapper records its arguments and runs that ORAS — and the origin serves
# that tarball as ORAS's release asset, so the copier's own preparation runs: it fetches the row,
# holds it to the digest the harness wrote into the row, takes the `oras` executable out of it and
# runs it. The run's PATH then starts with an `oras` that fails and records that it ran, so a
# copier that reached for an ORAS on PATH fails here. These cases are the evidence of ORAS's
# arguments, credentials and call count; their tarball is no release's, so they are no evidence
# of the canonical installation.
# The canonical bootstrap: the `canonical` row is this machine's ORAS row of the repository's own
# manifest, `.github/ci-tools.yaml#oras` on x86_64 and `.github/ci-tools.yaml#oras-aarch64` on
# aarch64, read with `conftest parse`, and the origin serves that row's own release archive,
# CI_TOOLS_ORAS_ARCHIVE (the `MODULE.bazel#oras_archive` ci_tool, which Bazel holds to that same
# row), at the row's own release URL and as its copy in the package. Before any case the harness
# holds those bytes to the row's digest and runs the `oras` they hold. Each such case leaves a
# row the package lacks, so the run needs a push and the copier's lazy preparation is what
# fetches, verifies and extracts the archive; the push is the extracted executable's, since no
# audited wrapper is in that archive and the run's PATH holds no ORAS it could run. A case's
# evidence is the source receipt in its request log, the registry's writes and read-back, the
# run's exit, output and temporary files, and its seconds within the refusal limit; under Bazel
# its request log and output are also kept in the test's undeclared outputs, under
# mirror-ci-tools/<case>.
# The cases with no OCI client run the copier on a private PATH of owned symlinks to the ordinary
# commands it and its helper run and to this harness's curl, with no ORAS, Docker or other OCI
# client among them. The PATH such a run inherits starts with recording canaries named oras,
# crane, regctl and skopeo, which a lookup there finds and one on the private PATH does not, and
# each case requires that no canary recorded a call and that every entry of that inherited PATH
# is where it was, with the same bytes for every OCI client on it: nothing is moved or hidden.
# All of it is the same on x86_64 and aarch64.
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
# THE REFUSAL LIMIT: each run records the seconds it took, and the canonical bootstrap cases hold
# those seconds below the 600-second refusal limit of tools/citoolsproof (RefusalLimit), which
# refuses a run that reaches it. The test target's own Bazel timeout is what ends a run that never
# returns.
#
# Run from anywhere: .github/scripts/mirror-ci-tools.test.sh
# Requires Bash, GNU coreutils and find, tar, curl, jq, Python 3 with PyYAML, which the helper
# .github/scripts/ci-tools.sh reads the manifest's rows with, Conftest and ORAS 1.4.0 on PATH, the
# Distribution v3.0.0 executable at CI_TOOLS_PROOF_REGISTRY_BINARY and this machine's canonical
# ORAS release archive at CI_TOOLS_ORAS_ARCHIVE, as the native test target sets them (the
# `bazel/tools/defs.bzl#distribution` and `bazel/tools/defs.bzl#oras_archive` tools); a missing
# one fails the harness rather than skipping it. Set CI_TOOLS_MIRROR_ORIGIN to the path of a
# built mirrororigin binary, as the native test target does; without it, the harness also needs
# Go (tools/go.mod) to build that binary.
set -euo pipefail
# Every fixture and every digest below is read inside a command substitution, and bash does not
# carry errexit into one on its own: without this, a tree that failed to build is used anyway and
# the case reports on whatever is there.
shopt -s inherit_errexit

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
mirror_script="$script_dir/mirror-ci-tools.sh"
helper_script="$script_dir/ci-tools.sh"
repo_root=$(cd "$script_dir/../.." && pwd)

# The real ORAS, which every push of these cases runs. A harness that cannot run one has not
# tested the copier, so it fails here and does not skip.
if ! real_oras=$(command -v oras); then
  echo "FAIL: no oras on PATH; this harness pushes with a real ORAS 1.4.0" >&2
  exit 1
fi
if ! grep -q '^Version: *1\.4\.0$' <<<"$("$real_oras" version 2>&1)"; then
  echo "FAIL: $real_oras is not ORAS 1.4.0, the release this harness's stand-in registry speaks for" >&2
  exit 1
fi

# The registry every case serves its package from, and the canonical ORAS release archive of this
# machine, each a native input of the test target. The origin holds the first to its pinned digest
# and the harness holds the second to its row below; either missing fails here.
registry_binary=${CI_TOOLS_PROOF_REGISTRY_BINARY:-}
oras_archive=${CI_TOOLS_ORAS_ARCHIVE:-}
if [ -z "$registry_binary" ] || [ ! -f "$registry_binary" ]; then
  echo "FAIL: CI_TOOLS_PROOF_REGISTRY_BINARY names no Distribution v3.0.0 executable; every case serves its package from one" >&2
  exit 1
fi
if [ -z "$oras_archive" ] || [ ! -f "$oras_archive" ]; then
  echo "FAIL: CI_TOOLS_ORAS_ARCHIVE names no ORAS release archive; the canonical bootstrap cases serve this machine's" >&2
  exit 1
fi
if ! command -v conftest > /dev/null; then
  echo "FAIL: no conftest on PATH; this harness reads the canonical ORAS row with its YAML parser" >&2
  exit 1
fi

work=$(mktemp -d)
servers=()
cleanup() {
  local server
  for server in ${servers[@]+"${servers[@]}"}; do
    kill "$server" 2>/dev/null || true
  done
  for server in ${servers[@]+"${servers[@]}"}; do
    wait "$server" 2>/dev/null || true
  done
  rm -rf "$work"
}
trap cleanup EXIT

# shellcheck source=.github/scripts/test-lib.sh
source "$script_dir/test-lib.sh"

REGISTRY=ghcr.io/example/fixture/ci
REGISTRY_PATH=example/fixture/ci
ACTOR=fixture-actor
# The canaries, each a fictional value of this harness alone. No other byte of this harness, its
# fixtures or its stand-ins holds any of them, but the login of each fixture's Docker config.
CANARY_SECRET=canary-push-secret-5fa3c2e1
CANARY_PULL=canary-pull-bearer-7c41e9d0
CANARY_PUSH=canary-push-bearer-2b8d06aa
# The push credential as a Docker config's `auth` and a Basic header carry it, and the password
# alone in base64. The scan reads each with its `=` padding off, so a copy written with or
# without that padding matches.
BASIC=$(printf '%s' "$ACTOR:$CANARY_SECRET" | base64 -w0)
SECRET_BASE64=$(printf '%s' "$CANARY_SECRET" | base64 -w0)

runner_temp="$work/runner-temp"
mkdir -p "$runner_temp" "$work/payloads" "$work/bin" "$work/oras-build"

real_curl=$(command -v curl)
curl_arguments="$work/curl-arguments"
oras_arguments="$work/oras-arguments"
path_oras_ran="$work/path-oras-ran"
forwarding_curl="$work/forwarding-curl"
credential_reads="$work/credential-reads"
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
# A reader that reused the run's Docker login: under the credential-reads fault, a request of the
# registry API or of its token service also carries the login of the run's DOCKER_CONFIG as
# curl's own --user, and the arguments this curl records carry it too, as a copier that read the
# login file itself and handed it to curl would.
login=()
if [ -e "$credential_reads" ]; then
  for argument in "\$@"; do
    case \$argument in
      */v2/* | */token\?*)
        login=(--user "\$(jq -r '.auths[].auth' "\$DOCKER_CONFIG/config.json" | base64 -d)")
        printf '%s\n' "\${login[@]}" >> "$curl_arguments"
        break
        ;;
    esac
  done
fi
if [ "\$fail_write" = true ]; then
  status=0
  "$real_curl" "\$@" --retry-max-time 1 \${forward[@]+"\${forward[@]}"} \${login[@]+"\${login[@]}"} || status=\$?
  printf '%s\n' "\$status" > "$write_fault"
  exit "\$status"
fi
exec "$real_curl" "\$@" --retry-max-time 1 \${forward[@]+"\${forward[@]}"} \${login[@]+"\${login[@]}"}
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
# The empty config ORAS 1.4.0 writes into every manifest it pushes, which `hold` writes too.
printf '{}' > "$work/payloads/empty-config"
EMPTY_CONFIG=$(digest_of "$work/payloads/empty-config")

# The canonical bootstrap's row: this machine's ORAS row of the repository's own manifest, read
# with Conftest's YAML parser and copied into those cases' fixture manifests as it stands.
if ! canonical_row=$(conftest parse --parser yaml "$repo_root/.github/ci-tools.yaml" |
  jq -ce --arg name "$ORAS_ROW" '(if type == "array" then .[0] else . end).tools[] | select(.name == $name)'); then
  echo "FAIL: $repo_root/.github/ci-tools.yaml has no $ORAS_ROW row this harness can read" >&2
  exit 1
fi
CANONICAL_DIGEST=$(jq -er '.digest' <<<"$canonical_row")
CANONICAL_VERSION=$(jq -er '.version' <<<"$canonical_row")
CANONICAL_URL=$(jq -er '.primary' <<<"$canonical_row")
CANONICAL_ASSET=${CANONICAL_URL#https://github.com/}
CANONICAL_TAG="tool-$ORAS_ROW-$CANONICAL_VERSION-${CANONICAL_DIGEST:0:8}"
if [ "$CANONICAL_ASSET" = "$CANONICAL_URL" ]; then
  echo "FAIL: the $ORAS_ROW row's primary, $CANONICAL_URL, is no GitHub release asset" >&2
  exit 1
fi
# The archive the test target declares for that row is the row's own bytes, and the `oras` it
# holds is ORAS of the row's version: the bytes, the member and the client the canonical cases
# expect the copier to fetch, take out and push with.
if [ "$(digest_of "$oras_archive")" != "$CANONICAL_DIGEST" ]; then
  echo "FAIL: $oras_archive is not the bytes the $ORAS_ROW row pins (sha256 $CANONICAL_DIGEST)" >&2
  exit 1
fi
mkdir -p "$work/canonical-oras"
tar -xzf "$oras_archive" -C "$work/canonical-oras" oras
if [ "$("$work/canonical-oras/oras" version 2>&1 | awk '$1 == "Version:" { print $2 }')" != "$CANONICAL_VERSION" ]; then
  echo "FAIL: the oras in $oras_archive is not ORAS $CANONICAL_VERSION" >&2
  exit 1
fi
rm -rf -- "$work/canonical-oras"
# The same archive with one byte changed: the body a corrupted source serves for that row.
cat -- "$oras_archive" > "$work/payloads/canonical.corrupt.tar.gz"
printf 'X' | dd of="$work/payloads/canonical.corrupt.tar.gz" bs=1 seek=4096 conv=notrunc status=none
CANONICAL_CORRUPT=$(digest_of "$work/payloads/canonical.corrupt.tar.gz")
if [ "$CANONICAL_CORRUPT" = "$CANONICAL_DIGEST" ]; then
  printf 'Y' | dd of="$work/payloads/canonical.corrupt.tar.gz" bs=1 seek=4096 conv=notrunc status=none
  CANONICAL_CORRUPT=$(digest_of "$work/payloads/canonical.corrupt.tar.gz")
fi

# The private PATH of the cases with no OCI client: owned symlinks to the ordinary commands the
# copier, its helper and this harness's curl run, python3 among them, which is the helper's reader
# of the manifest's rows, and to that curl, and no OCI client at all.
no_client_bin="$work/no-client-bin"
mkdir -p "$no_client_bin"
for command in awk base64 basename bash cat chmod cp cut date dirname env find grep gzip head jq \
  ln mkdir mktemp mv python3 readlink rm sed sha256sum sleep sort stat tail tar touch tr uname wc; do
  if ! target=$(command -v "$command"); then
    echo "FAIL: no $command on PATH, which the copier's private PATH links to" >&2
    exit 1
  fi
  ln -s -- "$target" "$no_client_bin/$command"
done
ln -s -- "$work/bin/curl" "$no_client_bin/curl"

# The OCI clients a cold runner has none of, and a recording canary for each of the four the
# copier could reach for, in a directory of their own. The cases with no OCI client put that
# directory first on the PATH the run inherits, where a lookup finds the canaries, and run the
# copier on the private PATH above, where none is found. A canary that runs records its name and
# arguments in canary_calls and fails.
oci_clients=(oras crane regctl skopeo docker podman nerdctl buildah)
canary_bin="$work/canary-bin"
canary_calls="$work/canary-calls"
mkdir -p "$canary_bin"
for client in oras crane regctl skopeo; do
  cat > "$canary_bin/$client" <<SH
#!/usr/bin/env bash
printf '%s %s\n' "$client" "\$*" >> "$canary_calls"
exit 1
SH
  chmod 0755 "$canary_bin/$client"
done

# The 600-second refusal limit the canonical bootstrap cases hold each run's seconds below.
refusal_limit=600

# The origin of each case: Distribution v3.0.0 behind the loopback front, which answers the
# registry API and its token service at the root and the release host under /github, with every
# request appended to requests.log. A case says what the release host serves and which faults the
# front plants by writing files under its state directory, and reads what the run did by reading
# that log. The three credentials reach it in its environment, not its arguments.
mirror_origin=${CI_TOOLS_MIRROR_ORIGIN:-"$work/mirror-origin"}
if [ -z "${CI_TOOLS_MIRROR_ORIGIN:-}" ]; then
  go -C "$repo_root/tools" build -o "$mirror_origin" ./citoolsproof/cmd/mirrororigin
fi

# row <name>: that row of the fixture manifest. The `whole` row pushes its archive as it stands,
# the `inner` row pushes the member of its archive, `oras` is this machine's ORAS row, whose
# tarball is the wrapper above, `canonical` is that same row as the repository's manifest writes
# it, the `packaged` row is an npm row, which needs no copy at all, and the `odd` row names a
# second source this repository reads from no service.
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
    canonical)
      # A JSON mapping is a YAML flow mapping, so the row goes in as Conftest read it.
      printf '  - %s\n' "$canonical_row"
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

# retire_origins: stops every origin a case before this one started, but the one keep_origin
# names, and waits for each, so one case's origin and its registry run at a time.
retire_origins() {
  local server kept=()
  for server in ${servers[@]+"${servers[@]}"}; do
    if [ "$server" = "${keep_origin:-}" ]; then
      kept+=("$server")
      continue
    fi
    kill "$server" 2>/dev/null || true
    wait "$server" 2>/dev/null || true
  done
  servers=(${kept[@]+"${kept[@]}"})
}

# fixture <case> <row…>: this case's miniature repository and its origin, with the release host
# serving every named row's asset and the package holding nothing, and the Docker config the run
# reads its one login from. Sets `root`, `state`, `log`, `home`, `docker_config`, `base`,
# `backend` (Distribution's own address, for setup traffic alone) and `origin` (the origin's
# process). Each case names its own fixture: two cases sharing a name would share a tree and an
# origin, so a repeated name is refused here rather than surfacing as the `ln -s` below failing.
fixture() {
  local name=$1 waited=0 which port
  shift
  root="$work/$name/repo"
  state="$work/$name/state"
  home="$work/$name/home"
  docker_config="$work/$name/docker-config"
  log="$state/requests.log"
  if [ -e "$work/$name" ]; then
    echo "  FAIL: the fixture name '$name' is already taken by an earlier case" >&2
    return 1
  fi
  retire_origins
  mkdir -p "$root/.github/scripts" "$state/flags" "$home" "$docker_config" \
    "$state/assets/$(dirname "$WHOLE_ASSET")" "$state/assets/$(dirname "$INNER_ASSET")" \
    "$state/assets/$(dirname "$ORAS_ASSET")" "$state/assets/$(dirname "$CANONICAL_ASSET")"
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
      canonical) cat -- "$oras_archive" > "$state/assets/$CANONICAL_ASSET" ;;
    esac
  done
  CI_TOOLS_PROOF_REGISTRY_BINARY=$registry_binary \
    ORIGIN_PULL_TOKEN=$CANARY_PULL ORIGIN_PUSH_TOKEN=$CANARY_PUSH ORIGIN_BASIC=$BASIC \
    "$mirror_origin" "$state" "$work/$name/origin" 2> "$state/origin.log" &
  origin=$!
  servers+=("$origin")
  # Bounded: Distribution announces its listener within the origin's own 10 seconds or the
  # origin exits, which this loop sees at once.
  while [ ! -s "$work/$name/origin" ]; do
    if [ "$waited" -gt 150 ] || ! kill -0 "$origin" 2>/dev/null; then
      echo "  FAIL: the origin of '$name' did not start: $(cat "$state/origin.log")" >&2
      return 1
    fi
    sleep 0.1
    waited=$((waited + 1))
  done
  read -r port backend < "$work/$name/origin"
  base="http://127.0.0.1:$port"
  # The login docker/login-action would write for this registry: the push credential, as the
  # `auth` of the origin's host and port, which is the name ORAS looks a registry's login up by.
  printf '{"auths":{"%s":{"auth":"%s"}}}\n' "${base#http://}" "$BASIC" > "$docker_config/config.json"
}

# setup <curl argument…>: one request of setup traffic, straight to this case's Distribution and
# past the front, so no case's request log holds it. It fails the harness where Distribution
# refuses it.
setup() { "$real_curl" -sSf --noproxy '*' "$@"; }

# put_blob <file>: the package stores <file> under its digest, as an upload a run before this one
# finished.
put_blob() {
  local location
  location=$(setup -o /dev/null -D - -X POST "$backend/v2/$REGISTRY_PATH/blobs/uploads/" |
    tr -d '\r' | sed -n 's/^[Ll]ocation: //p')
  setup -o /dev/null -X PUT -H 'Content-Type: application/octet-stream' --data-binary "@$1" \
    "$backend$location&digest=sha256:$(digest_of "$1")"
}

# put_tag <tag> <file> <media type> <title>: the package holds <file> and the empty config, and
# at <tag> the OCI manifest ORAS 1.4.0 writes for one layer of <file>.
put_tag() {
  put_blob "$2"
  put_blob "$work/payloads/empty-config"
  jq -nc --arg config "sha256:$EMPTY_CONFIG" --arg digest "sha256:$(digest_of "$2")" \
    --argjson size "$(wc -c < "$2")" --arg media "$3" --arg title "$4" '{
      schemaVersion: 2, mediaType: "application/vnd.oci.image.manifest.v1+json",
      artifactType: "application/vnd.unknown.artifact.v1",
      config: {mediaType: "application/vnd.oci.empty.v1+json", digest: $config, size: 2, data: "e30="},
      layers: [{mediaType: $media, digest: $digest, size: $size,
        annotations: {"org.opencontainers.image.title": $title}}]}' |
    setup -o /dev/null -X PUT -H 'Content-Type: application/vnd.oci.image.manifest.v1+json' \
      --data-binary @- "$backend/v2/$REGISTRY_PATH/manifests/$1"
}

# hold <row>: the package holds that row's blob under its tag, as a run before this one left it.
hold() {
  case "$1" in
    whole) put_tag "$WHOLE_TAG" "$work/payloads/whole.tar.gz" "$ARCHIVE_LAYER" whole.tar.gz ;;
    inner) put_tag "$INNER_TAG" "$work/inner-build/inner" "$MEMBER_LAYER" inner ;;
    oras) put_tag "$ORAS_TAG" "$work/payloads/oras.tar.gz" "$ARCHIVE_LAYER" "${ORAS_URL##*/}" ;;
    canonical) put_tag "$CANONICAL_TAG" "$oras_archive" "$ARCHIVE_LAYER" "${CANONICAL_URL##*/}" ;;
    *)
      echo "  FAIL: this test holds no row named '$1'" >&2
      return 1
      ;;
  esac
}

# forget_blob <digest>: the package no longer holds that blob, whatever names it.
forget_blob() { setup -o /dev/null -X DELETE "$backend/v2/$REGISTRY_PATH/blobs/sha256:$1"; }

# corrupt <digest> <file>: the bytes Distribution's store holds for that blob become <file>'s, so
# the registry serves them under that digest.
corrupt() {
  local data="$state/registry/store/docker/registry/v2/blobs/sha256/${1:0:2}/$1/data"
  if [ ! -f "$data" ]; then
    echo "  FAIL: Distribution's store holds no blob sha256:$1 to corrupt" >&2
    return 1
  fi
  cp -- "$2" "$data"
}

# run_copier [env argument…]: the script under test against this case's tree and origin. Sets
# `out` to the combined output and `status` to the exit code. Not a subshell, so both survive the
# call. The run reads its login from this case's DOCKER_CONFIG, as ORAS does on a runner, and is
# handed no GITHUB_TOKEN and no GITHUB_ACTOR. It sets CI_TOOLS_REDIRECT_HTTP=1, which lets the
# helper follow a redirect to this file's http store and which no workflow sets, as
# .github/scripts/ci-tools.test.sh explains. Its arguments go to `env`, so `-u DOCKER_CONFIG`
# runs it with no DOCKER_CONFIG at all.
# The run's PATH is copier_path where a case sets it, which the cases with no OCI client do, and
# `elapsed` is the seconds the run took.
run_copier() {
  local started=$SECONDS
  set +e
  : > "$curl_arguments"
  : > "$oras_arguments"
  : > "$path_oras_ran"
  out=$(
    unset GITHUB_TOKEN GITHUB_ACTOR
    export CI_TOOLS_GHCR_BASE="$base" CI_TOOLS_GITHUB_BASE="$base/github" CI_TOOLS_REDIRECT_HTTP=1 \
      DOCKER_CONFIG="$docker_config" HOME="$home" PATH="${copier_path:-$work/bin:$PATH}" \
      RUNNER_TEMP="$runner_temp"
    exec env "$@" "$root/.github/scripts/mirror-ci-tools.sh" 2>&1
  )
  status=$?
  elapsed=$((SECONDS - started))
  set -e
}

# run_mirror [env argument…]: run_copier, the canary scan of everything that run left, and the
# check that Distribution answered every request the front relayed to it.
run_mirror() {
  run_copier "$@"
  check "no credential is in any argument, output, stored byte, HOME or RUNNER_TEMP" "$(no_canary)"
  check "Distribution answered every request the front relayed" "$(relayed)"
}

# relayed: whether no line of this case's log says a relay to Distribution failed. A log it cannot
# read answers false.
relayed() {
  local scan_status=0
  grep -q ' relay-failed$' "$log" || scan_status=$?
  [ "$scan_status" -eq 1 ] && echo true || echo false
}

# within_limit: whether the last run ended before the refusal limit, since RefusalLimit refuses a
# run that reaches it.
within_limit() { [ "$elapsed" -lt "$refusal_limit" ] && echo true || echo false; }

# no_client_on <PATH>: whether a lookup on that PATH finds no OCI client.
no_client_on() {
  (
    PATH=$1
    hash -r
    for client in "${oci_clients[@]}"; do
      ! command -v "$client" > /dev/null || exit 1
    done
  ) && echo true || echo false
}

# canaries_on <PATH>: whether a lookup on that PATH finds each OCI-client canary first.
canaries_on() {
  (
    PATH=$1
    hash -r
    for client in oras crane regctl skopeo; do
      [ "$(command -v "$client")" = "$canary_bin/$client" ] || exit 1
    done
  ) && echo true || echo false
}

# path_state <PATH>: what each directory of that PATH holds — every entry's name, type, inode,
# size, modification time, mode and link target — and the sha256 of every file there named as an
# OCI client. Moving, renaming, replacing or rewriting an entry changes it. The bytes it reads
# are those executables' alone: a CI runner's inherited PATH holds gigabytes no case touches.
path_state() {
  local directory client listing
  local -a directories
  IFS=: read -ra directories <<<"$1"
  for directory in "${directories[@]}"; do
    [ -d "$directory" ] || continue
    printf 'directory %s\n' "$directory"
    if ! listing=$(find "$directory" -mindepth 1 -maxdepth 1 -printf '%f %y %i %s %T@ %m %l\n' | LC_ALL=C sort); then
      printf 'unreadable %s\n' "$directory"
      continue
    fi
    printf '%s\n' "$listing"
    for client in "${oci_clients[@]}"; do
      if [ -f "$directory/$client" ]; then
        printf '%s %s\n' "$(digest_of "$directory/$client")" "$directory/$client"
      fi
    done
  done
}

# canaries_silent: whether no OCI-client canary recorded a call. A record it cannot read answers
# false.
canaries_silent() { [ -f "$canary_calls" ] && [ ! -s "$canary_calls" ] && echo true || echo false; }

# keep_evidence <case>: under Bazel, this case's raw receipts — the origin's request log, and the
# run's whole output, exit and seconds — in the test's undeclared outputs.
keep_evidence() {
  [ -n "${TEST_UNDECLARED_OUTPUTS_DIR:-}" ] || return 0
  local evidence="$TEST_UNDECLARED_OUTPUTS_DIR/mirror-ci-tools/$1"
  mkdir -p "$evidence"
  cp -- "$log" "$evidence/requests.log"
  printf '%s\n' "$out" > "$evidence/output.log"
  printf 'exit %s\nseconds %s\n' "$status" "$elapsed" > "$evidence/run"
}

# path_evidence <case>: the receipts of a case with no OCI client, printed: every OCI client the
# inherited PATH holds, by sha256 and path, after the run, and the calls the canaries recorded.
# Under Bazel they are kept beside keep_evidence's, with that PATH's whole state before and after.
path_evidence() {
  { grep -E '^[0-9a-f]{64} ' <<<"$inherited_after" || true; } | sed 's/^/  evidence: inherited OCI client sha256 /'
  printf '  evidence: canary calls recorded: %s\n' "$(wc -l < "$canary_calls")"
  [ -n "${TEST_UNDECLARED_OUTPUTS_DIR:-}" ] || return 0
  local evidence="$TEST_UNDECLARED_OUTPUTS_DIR/mirror-ci-tools/$1"
  mkdir -p "$evidence"
  cp -- "$canary_calls" "$evidence/canary-calls"
  printf '%s\n' "$inherited_state" > "$evidence/inherited-path.before"
  printf '%s\n' "$inherited_after" > "$evidence/inherited-path.after"
}

# requests <kind>: the lines of this case's log that start with that word, joined by spaces, so a
# case states the order of what the run read and wrote as one string.
requests() { grep "^$1" "$log" | tr '\n' ' ' || true; }

# tokens_beyond_anonymous: token requests other than the anonymous pull every state read uses.
tokens_beyond_anonymous() {
  grep '^GET token ' "$log" | grep -v "^GET token repository:$REGISTRY_PATH:pull none$" | tr '\n' ' ' || true
}

# reads_with <credential>: the reads of the package that carried that credential, in order.
reads_with() { grep -E "^(HEAD|GET) (blob|manifest) [^ ]+ $1( |$)" "$log" | tr '\n' ' ' || true; }

# anonymous_only: whether no request of this case's log carried a credential other than the
# anonymous pull token, which is what every request of a run that pushes nothing carries. A log
# it cannot read answers false.
anonymous_only() {
  local scan_status=0
  grep -qE ' (push-token|push-credential|other)( |$)' "$log" || scan_status=$?
  [ "$scan_status" -eq 1 ] && echo true || echo false
}

# writes_by_push_token: whether every write the registry took carried the push token, and at
# least one did.
writes_by_push_token() {
  local taken
  taken=$(grep -E '^(POST|PUT) ' "$log" | grep -v ' refused$' || true)
  [ -n "$taken" ] && ! grep -qv ' push-token\( \|$\)' <<<"$taken" && echo true || echo false
}

# oras_calls: how many times the ORAS the copier prepared ran.
oras_calls() { grep -c -- '^--- the end of an oras call$' "$oras_arguments" || true; }

# oras_unreached: whether the run's output names neither this machine's ORAS row, as the helper
# names each row it reads, nor the copier's preparation of ORAS or its push. A copier that reached
# for ORAS prints one of them whether or not the manifest holds that row, since the helper refuses
# a row the manifest does not hold by that row's name. A case reads it where its manifest holds
# no ORAS row, or one the run leaves held or cold, of which the helper prints nothing; a fill of
# that row verifies its bytes, which prints the row's name.
oras_unreached() {
  is "$(contains "$out" "ci-tools: $ORAS_ROW: \|row's ORAS\|prepares ORAS for\|oras push of")" false
}

# stored <digest>: the sha256 of the blob the package serves at that digest, or `nothing`, read
# from Distribution as setup traffic.
stored() {
  local code
  code=$("$real_curl" -sS --noproxy '*' -o "$work/readback" -w '%{http_code}' \
    "$backend/v2/$REGISTRY_PATH/blobs/sha256:$1")
  if [ "$code" = 200 ]; then digest_of "$work/readback"; else echo nothing; fi
  rm -f -- "$work/readback"
}

# layer_of <tag>: the digest, size, media type and title of each layer the manifest at that tag
# names, or `nothing` where the tag resolves to nothing, read from Distribution as setup traffic.
layer_of() {
  local code
  code=$("$real_curl" -sS --noproxy '*' -o "$work/readback" -w '%{http_code}' \
    -H 'Accept: application/vnd.oci.image.manifest.v1+json' "$backend/v2/$REGISTRY_PATH/manifests/$1")
  if [ "$code" = 200 ]; then
    jq -r '.layers[] | [.digest, (.size | tostring), .mediaType,
      (.annotations["org.opencontainers.image.title"] // "")] | join(" ")' "$work/readback"
  else
    echo nothing
  fi
  rm -f -- "$work/readback"
}

# no_canary: whether no canary, nor either base64 spelling of the push credential, is in the raw
# bytes of any argument a curl or an ORAS of the run was handed, of the run's output, of anything
# the origin stored or logged, or of the run's HOME and RUNNER_TEMP. A scan input it cannot read
# answers false.
no_canary() {
  local scan_status=0
  local patterns=(-e "$CANARY_SECRET" -e "$CANARY_PULL" -e "$CANARY_PUSH" -e "${BASIC%%=*}" -e "${SECRET_BASE64%%=*}")
  grep -rF "${patterns[@]}" -- "$curl_arguments" "$oras_arguments" "$state" "$home" "$runner_temp" > /dev/null ||
    scan_status=$?
  if [ "$scan_status" -ne 1 ]; then
    echo false
    return 0
  fi
  scan_status=0
  grep -F "${patterns[@]}" <<<"$out" > /dev/null || scan_status=$?
  [ "$scan_status" -eq 1 ] && echo true || echo false
}

no_oras_from_path() { [ -s "$path_oras_ran" ] && echo false || echo true; }

temporary_files() { find "$runner_temp" -mindepth 1 | sort; }

echo "case: a row the package holds, read with the anonymous pull token alone"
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
check "and no request carried a credential but the anonymous pull token" "$(anonymous_only)"
check "and prepared no ORAS" "$(oras_unreached)"
check "and ran none from PATH" "$(no_oras_from_path)"
check "and left no temporary file" "$(is "$(temporary_files)" "")"

echo "case: a row the package holds under no tag, with the release host down"
# An untagged blob is a package version nothing names, and a retention policy may take it, so
# the tag is pushed again. The bytes are the package's own, read back by their digest and held
# to the row, so the release host, which holds nothing here, is never asked for this row, and
# ORAS itself comes from its copy, since its primary is on that host too.
fixture tag-repair whole oras
hold oras
put_blob "$work/payloads/whole.tar.gz"
rm -- "$state/assets/$WHOLE_ASSET" "$state/assets/$ORAS_ASSET"
run_mirror
check "exits 0" "$(is "$status" 0)"
check "holds the row" "$(contains "$out" "^held whole sha256:$WHOLE ($WHOLE_TAG)$")"
check "counts it, and the ORAS row it holds too" \
  "$(contains "$out" '^2 ghcr-mirror row(s) held, 0 filled, 0 cold, and 0 row(s) that need no copy$')"
check "read the blob back from the package by its digest, with the pull token, and was served its bytes" \
  "$(is "$(grep -c "^GET blob sha256:$WHOLE pull-token 200 sha256:$WHOLE$" "$log" || true)" 1)"
check "and held it to the row" \
  "$(contains "$out" "^ci-tools: whole: ghcr-mirror served the bytes, sha256 $WHOLE$")"
check "and asked the release host nothing for the row" "$(is "$(requests "GET asset /$WHOLE_ASSET")" "")"
check "ORAS came from its copy" \
  "$(contains "$out" "^ci-tools: $ORAS_ROW: ghcr-mirror served the bytes, sha256 $ORAS$")"
check "and ran once, from no PATH" "$(is "$(oras_calls) $(no_oras_from_path)" "1 true")"
check "the tag now names the blob the package held, under its title and media type" \
  "$(is "$(layer_of "$WHOLE_TAG")" "sha256:$WHOLE $WHOLE_SIZE $ARCHIVE_LAYER whole.tar.gz")"
check "and that blob is still the row's bytes" "$(is "$(stored "$WHOLE")" "$WHOLE")"
check "ORAS minted its push token with the Docker login of the run's DOCKER_CONFIG" \
  "$(is "$(tokens_beyond_anonymous)" "GET token repository:$REGISTRY_PATH:pull,push push-credential ")"
check "and every write the registry took carried that token" "$(writes_by_push_token)"
check "and left no temporary file" "$(is "$(temporary_files)" "")"

echo "case: a row the package lacks"
# The run has no GITHUB_TOKEN and no GITHUB_ACTOR: the push authenticates with the Docker login
# ORAS reads from the run's DOCKER_CONFIG, and every read of the package around it is anonymous.
fixture fills-the-row whole oras
hold oras
run_mirror
check "exits 0" "$(is "$status" 0)"
check "fills the row" "$(contains "$out" "^filled whole sha256:$WHOLE ($WHOLE_TAG)$")"
check "counts it" "$(contains "$out" '^1 ghcr-mirror row(s) held, 1 filled, 0 cold, and 0 row(s) that need no copy$')"
check "read the release asset" "$(is "$(requests "GET asset /$WHOLE_ASSET")" "GET asset /$WHOLE_ASSET none 200 sha256:$WHOLE ")"
check "ORAS came from its primary" \
  "$(contains "$out" "^ci-tools: $ORAS_ROW: github-release served the bytes, sha256 $ORAS$")"
check "and ran once, from no PATH" "$(is "$(oras_calls) $(no_oras_from_path)" "1 true")"
check "the package now holds the archive's exact bytes under the row's digest" \
  "$(is "$(stored "$WHOLE")" "$WHOLE")"
check "and the tag names them as the one layer, with the archive media type and the asset's name" \
  "$(is "$(layer_of "$WHOLE_TAG")" "sha256:$WHOLE $WHOLE_SIZE $ARCHIVE_LAYER whole.tar.gz")"
check "the layer went to the upload location the registry wrote as a path with a query, carrying that query" \
  "$(is "$(requests "PUT blob sha256:$WHOLE")" "PUT blob sha256:$WHOLE push-token state=issued ")"
check "the run read the blob and the tag, then the blob back after the push, then the ORAS row, all with the pull token" \
  "$(is "$(reads_with pull-token)" "HEAD blob sha256:$WHOLE pull-token HEAD manifest $WHOLE_TAG pull-token HEAD blob sha256:$WHOLE pull-token HEAD blob sha256:$ORAS pull-token HEAD manifest $ORAS_TAG pull-token ")"
check "the run's own token request was the anonymous pull, and ORAS's alone carried the Docker login" \
  "$(is "$(requests 'GET token')" "GET token repository:$REGISTRY_PATH:pull none GET token repository:$REGISTRY_PATH:pull,push push-credential ")"
check "and no request carried a credential the origin does not know" "$(is "$(grep -c ' other\( refused\)\?$' "$log" || true)" 0)"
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
check "and prepared no ORAS" "$(oras_unreached)"

echo "case: a member whose bytes are not the ones the row pins"
fixture member-changed inner
cp "$work/payloads/inner.changed.tar.gz" "$state/assets/$INNER_ASSET"
run_mirror
check "fails" "$(is "$status" 1)"
check "the helper names the row and both digests" \
  "$(contains "$out" "::error::ci-tools: inner: the bytes from github-release are not the pinned ones (pinned sha256 $INNER, read sha256 $INNER_CHANGED) — refusing")"
check "and pushes nothing" "$(is "$(requests PUT)$(requests POST)" "")"
check "and prepared no ORAS" "$(oras_unreached)"

echo "case: a blob the package holds under no tag whose bytes are not the row's"
# The blob a tag repair would push is read back and held to the row first, so bytes the package
# holds under the row's digest and that are not the row's are refused before any push. The
# package's store holds those bytes under the row's digest, which Distribution serves as they are.
fixture tag-repair-bad-bytes whole oras
hold oras
put_blob "$work/payloads/whole.tar.gz"
corrupt "$WHOLE" "$work/payloads/other.tar.gz"
run_mirror
check "fails" "$(is "$status" 1)"
check "the helper names the copy and both digests" \
  "$(contains "$out" "::error::ci-tools: whole: the bytes from ghcr-mirror are not the pinned ones (pinned sha256 $WHOLE, read sha256 $OTHER) — refusing")"
check "and this script repairs no tag" \
  "$(contains "$out" "::error file=.github/ci-tools.yaml::whole: the package answered 200 for the blob sha256:$WHOLE under no tag, and this run could not read that blob back as the bytes this row pins")"
check "and pushes nothing" "$(is "$(requests PUT)$(requests POST)" "")"
check "the package served the changed bytes under the row's digest" \
  "$(is "$(requests "GET blob sha256:$WHOLE")" "GET blob sha256:$WHOLE pull-token 200 sha256:$OTHER ")"
check "and prepared no ORAS" "$(is "$(oras_calls) $(oras_unreached)" "0 true")"
check "and asked the release host nothing for the row" "$(is "$(requests "GET asset /$WHOLE_ASSET")" "")"

echo "case: a blob the package held and no longer holds"
# The tag resolves and the blob is gone, which is the garbage collection that tag exists to stop.
# A run that filled it again would hide it.
fixture blob-collected whole
hold whole
forget_blob "$WHOLE"
run_mirror
check "fails" "$(is "$status" 1)"
check "names the row and both reads" \
  "$(contains "$out" "::error file=.github/ci-tools.yaml::whole: the package resolves $WHOLE_TAG and holds no blob sha256:$WHOLE")"
check "says what that is" "$(contains "$out" 'That is the garbage collection the tag exists to stop')"
check "read no release asset" "$(is "$(requests 'GET asset')" "")"
check "and pushes nothing" "$(is "$(requests PUT)$(requests POST)" "")"
check "and prepared no ORAS" "$(oras_unreached)"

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
check "and prepared no ORAS" "$(oras_unreached)"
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
check "local write failure prepares no ORAS" "$(oras_unreached)"
check "local write failure leaves no temporary file" "$(is "$(temporary_files)" "")"

echo "case: canary scans require readable evidence and still detect actual canaries"
check "clean captured evidence passes the canary scan" "$(no_canary)"
mv -- "$curl_arguments" "$curl_arguments.saved"
check "an actual missing scan input refuses" "$(is "$(no_canary 2> "$work/scan-error")" false)"
check "a scan read error was observed" "$(is "$([ -s "$work/scan-error" ] && echo yes || echo no)" yes)"
mv -- "$curl_arguments.saved" "$curl_arguments"
for spelling in "$CANARY_SECRET" "$BASIC" "${BASIC%%=*}" "$SECRET_BASE64" "${SECRET_BASE64%%=*}"; do
  printf '\0%s\n' "$spelling" > "$home/leaked"
  check "raw stored bytes containing a credential spelling refuse" "$(is "$(no_canary)" false)"
  rm -- "$home/leaked"
done
saved_out=$out
out="$out"$'\n'"$CANARY_SECRET"
check "an actual output canary refuses before redaction" "$(is "$(no_canary)" false)"
out=$saved_out
printf '%s\n' "$BASIC" > "$oras_arguments"
check "an actual base64 credential in ORAS argv refuses" "$(is "$(no_canary)" false)"
: > "$oras_arguments"
printf '%s\n' "$SECRET_BASE64" >> "$log"
check "an actual encoded password in the request log refuses" "$(is "$(no_canary)" false)"
# Empty the request log, which holds the encoded password planted above, so the clean control scans no canary.
: > "$log"
check "clean evidence passes after removing the canaries" "$(no_canary)"

echo "case: a state reader that carries the Docker login"
fixture credential-bearing-read whole
hold whole
: > "$credential_reads"
run_copier
rm -- "$credential_reads"
check "the authenticated state read reached the fixture" "$(is "$status" 0)"
check "the token service saw the Docker login on the state reader's pull request" \
  "$(is "$(requests 'GET token')" "GET token repository:$REGISTRY_PATH:pull push-credential ")"
check "the state reader used that credential's bearer for the blob and the tag" \
  "$(is "$(requests HEAD)" "HEAD blob sha256:$WHOLE push-token HEAD manifest $WHOLE_TAG push-token ")"
check "the raw argv canary scan rejects that credential-bearing read" "$(is "$(no_canary)" false)"
check "the independent origin record rejects it as an anonymous read" "$(is "$(anonymous_only)" false)"
check "no ORAS was prepared for this held row" "$(oras_unreached)"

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
check "and never prepared ORAS, nor ran one from PATH" \
  "$(is "$(oras_calls) $(oras_unreached) $(no_oras_from_path)" "0 true true")"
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

# The canonical bootstrap cases (THE ORAS THESE CASES RUN above): each manifest holds `whole`,
# a row the package lacks, so the run needs a push, and the canonical row after it, which the
# copier prepares ORAS from at that push. Each run's PATH holds no ORAS the copier could run.

echo "case: canonical bootstrap: ORAS from its release asset, for a row the package lacks"
# The package holds ORAS's copy too, so a read of it here is one the run did not need.
fixture canonical-primary whole canonical
hold canonical
run_mirror
check "exits 0" "$(is "$status" 0)"
check "fills the row" "$(contains "$out" "^filled whole sha256:$WHOLE ($WHOLE_TAG)$")"
check "counts it, and the ORAS row the package holds" \
  "$(contains "$out" '^1 ghcr-mirror row(s) held, 1 filled, 0 cold, and 0 row(s) that need no copy$')"
check "the helper held the release archive to the canonical row" \
  "$(contains "$out" "^ci-tools: $ORAS_ROW: github-release served the bytes, sha256 $CANONICAL_DIGEST$")"
check "the release host served that archive's bytes once" \
  "$(is "$(requests "GET asset /$CANONICAL_ASSET")" "GET asset /$CANONICAL_ASSET none 200 sha256:$CANONICAL_DIGEST ")"
check "and the run read no copy of it" "$(is "$(requests "GET blob sha256:$CANONICAL_DIGEST")" "")"
check "the extracted ORAS minted its push token with the Docker login of the run's DOCKER_CONFIG" \
  "$(is "$(tokens_beyond_anonymous)" "GET token repository:$REGISTRY_PATH:pull,push push-credential ")"
check "and every write the registry took carried that token" "$(writes_by_push_token)"
check "the package holds the row's bytes, and the tag names them" \
  "$(is "$(stored "$WHOLE") $(layer_of "$WHOLE_TAG")" "$WHOLE sha256:$WHOLE $WHOLE_SIZE $ARCHIVE_LAYER whole.tar.gz")"
check "and no ORAS from PATH ran" "$(no_oras_from_path)"
check "and left no temporary file" "$(is "$(temporary_files)" "")"
check "inside the refusal limit" "$(within_limit)"
keep_evidence canonical-primary

echo "case: canonical bootstrap: ORAS from its copy, with its release asset down"
fixture canonical-alternate whole canonical
hold canonical
rm -- "$state/assets/$CANONICAL_ASSET"
run_mirror
check "exits 0" "$(is "$status" 0)"
check "fills the row" "$(contains "$out" "^filled whole sha256:$WHOLE ($WHOLE_TAG)$")"
check "the release host was asked first, and answered 404" \
  "$(contains "$(requests "GET asset /$CANONICAL_ASSET")" "^GET asset /$CANONICAL_ASSET none 404 ")"
check "the helper said so and read the copy" \
  "$(contains "$out" "^ci-tools: $ORAS_ROW: github-release did not serve the bytes (.*); trying the second source$")"
check "the package served the canonical archive's bytes once" \
  "$(is "$(requests "GET blob sha256:$CANONICAL_DIGEST")" "GET blob sha256:$CANONICAL_DIGEST pull-token 200 sha256:$CANONICAL_DIGEST ")"
check "the helper held the copy to the canonical row" \
  "$(contains "$out" "^ci-tools: $ORAS_ROW: ghcr-mirror served the bytes, sha256 $CANONICAL_DIGEST$")"
check "the extracted ORAS pushed with the Docker login's push token" \
  "$(is "$(tokens_beyond_anonymous) $(writes_by_push_token)" "GET token repository:$REGISTRY_PATH:pull,push push-credential  true")"
check "the package holds the row's bytes, and the tag names them" \
  "$(is "$(stored "$WHOLE") $(layer_of "$WHOLE_TAG")" "$WHOLE sha256:$WHOLE $WHOLE_SIZE $ARCHIVE_LAYER whole.tar.gz")"
check "and no ORAS from PATH ran" "$(no_oras_from_path)"
check "and left no temporary file" "$(is "$(temporary_files)" "")"
check "inside the refusal limit" "$(within_limit)"
keep_evidence canonical-alternate

echo "case: canonical bootstrap: a cold runner with no OCI client on PATH and ORAS's release asset down"
# The bootstrap the copy exists for: nothing on the run's PATH is an OCI client, and the copier
# still prepares the canonical ORAS from its copy and pushes with it. The PATH the run inherits
# starts with the OCI-client canaries, which no call reaches, and keeps every entry it had.
fixture canonical-cold whole canonical
hold canonical
rm -- "$state/assets/$CANONICAL_ASSET"
"$canary_bin/crane" control > /dev/null 2>&1 || true
check "a canary that runs records its call" "$(is "$(cat "$canary_calls")" "crane control")"
inherited_path="$canary_bin:$PATH"
check "the PATH the run inherits finds each OCI-client canary" "$(canaries_on "$inherited_path")"
check "the run's private PATH finds no OCI client" "$(no_client_on "$no_client_bin")"
inherited_state=$(path_state "$inherited_path")
: > "$canary_calls"
PATH=$inherited_path copier_path=$no_client_bin run_mirror
check "exits 0" "$(is "$status" 0)"
check "fills the row" "$(contains "$out" "^filled whole sha256:$WHOLE ($WHOLE_TAG)$")"
check "the release host was asked first, and answered 404" \
  "$(contains "$(requests "GET asset /$CANONICAL_ASSET")" "^GET asset /$CANONICAL_ASSET none 404 ")"
check "the package served the canonical archive's bytes once" \
  "$(is "$(requests "GET blob sha256:$CANONICAL_DIGEST")" "GET blob sha256:$CANONICAL_DIGEST pull-token 200 sha256:$CANONICAL_DIGEST ")"
check "the helper held the copy to the canonical row" \
  "$(contains "$out" "^ci-tools: $ORAS_ROW: ghcr-mirror served the bytes, sha256 $CANONICAL_DIGEST$")"
check "the extracted ORAS pushed with the Docker login's push token" \
  "$(is "$(tokens_beyond_anonymous) $(writes_by_push_token)" "GET token repository:$REGISTRY_PATH:pull,push push-credential  true")"
check "the package holds the row's bytes, and the tag names them" \
  "$(is "$(stored "$WHOLE") $(layer_of "$WHOLE_TAG")" "$WHOLE sha256:$WHOLE $WHOLE_SIZE $ARCHIVE_LAYER whole.tar.gz")"
check "and left no temporary file" "$(is "$(temporary_files)" "")"
check "inside the refusal limit" "$(within_limit)"
check "no OCI-client canary ran" "$(canaries_silent)"
inherited_after=$(path_state "$inherited_path")
check "every entry of the inherited PATH is where it was, with the same bytes" \
  "$(is "$inherited_after" "$inherited_state")"
keep_evidence canonical-cold
path_evidence canonical-cold

echo "case: canonical bootstrap: ORAS's release asset serves corrupted bytes"
# The package holds the good copy, so a helper that read a second source after an integrity
# refusal would find bytes to accept here.
fixture canonical-corrupt-primary whole canonical
hold canonical
cp -- "$work/payloads/canonical.corrupt.tar.gz" "$state/assets/$CANONICAL_ASSET"
run_mirror
check "fails" "$(is "$status" 1)"
check "the release host served the corrupted body once" \
  "$(is "$(requests "GET asset /$CANONICAL_ASSET")" "GET asset /$CANONICAL_ASSET none 200 sha256:$CANONICAL_CORRUPT ")"
check "the helper refuses those bytes, naming the row and both digests" \
  "$(contains "$out" "^::error::ci-tools: $ORAS_ROW: the bytes from github-release are not the pinned ones (pinned sha256 $CANONICAL_DIGEST, read sha256 $CANONICAL_CORRUPT) — refusing$")"
check "the copier refuses the row that needed the push" \
  "$(contains "$out" "::error file=.github/ci-tools.yaml::whole: this row needs a push, and preparation of the $ORAS_ROW row's ORAS failed")"
check "no request named ORAS's copy" "$(is "$(grep -c "sha256:$CANONICAL_DIGEST" "$log" || true)" 0)"
check "no source's bytes were accepted for ORAS" "$(is "$(contains "$out" "^ci-tools: $ORAS_ROW: .* served the bytes")" false)"
check "no upload reached the registry, and no push token was minted" \
  "$(is "$(requests PUT)$(requests POST)$(tokens_beyond_anonymous)" "")"
check "the package holds no copy of the row" "$(is "$(stored "$WHOLE") $(layer_of "$WHOLE_TAG")" "nothing nothing")"
check "and no ORAS from PATH ran" "$(no_oras_from_path)"
check "prints no filled row or summary" "$(is "$(contains "$out" '^filled \|row(s) held')" false)"
check "and left no temporary file" "$(is "$(temporary_files)" "")"
check "inside the refusal limit" "$(within_limit)"
keep_evidence canonical-corrupt-primary

echo "case: canonical bootstrap: ORAS's release asset down and its copy's bytes corrupted"
# The bad bytes are ORAS's own copy, the bootstrap client's: the store holds them under the
# canonical digest, which Distribution serves as they are.
fixture canonical-corrupt-copy whole canonical
hold canonical
rm -- "$state/assets/$CANONICAL_ASSET"
corrupt "$CANONICAL_DIGEST" "$work/payloads/canonical.corrupt.tar.gz"
run_mirror
check "fails" "$(is "$status" 1)"
check "the release host was asked first, and answered 404" \
  "$(contains "$(requests "GET asset /$CANONICAL_ASSET")" "^GET asset /$CANONICAL_ASSET none 404 ")"
check "the package served the corrupted body once" \
  "$(is "$(requests "GET blob sha256:$CANONICAL_DIGEST")" "GET blob sha256:$CANONICAL_DIGEST pull-token 200 sha256:$CANONICAL_CORRUPT ")"
check "the helper refuses those bytes, naming the row and both digests" \
  "$(contains "$out" "^::error::ci-tools: $ORAS_ROW: the bytes from ghcr-mirror are not the pinned ones (pinned sha256 $CANONICAL_DIGEST, read sha256 $CANONICAL_CORRUPT) — refusing$")"
check "the copier refuses the row that needed the push" \
  "$(contains "$out" "::error file=.github/ci-tools.yaml::whole: this row needs a push, and preparation of the $ORAS_ROW row's ORAS failed")"
check "no upload reached the registry, and no push token was minted" \
  "$(is "$(requests PUT)$(requests POST)$(tokens_beyond_anonymous)" "")"
check "the package holds no copy of the row" "$(is "$(stored "$WHOLE") $(layer_of "$WHOLE_TAG")" "nothing nothing")"
check "and no ORAS from PATH ran" "$(no_oras_from_path)"
check "prints no filled row or summary" "$(is "$(contains "$out" '^filled \|row(s) held')" false)"
check "and left no temporary file" "$(is "$(temporary_files)" "")"
check "inside the refusal limit" "$(within_limit)"
keep_evidence canonical-corrupt-copy

echo "case: canonical bootstrap: neither ORAS source answers and no OCI client is on PATH"
fixture canonical-nowhere whole canonical
rm -- "$state/assets/$CANONICAL_ASSET"
inherited_path="$canary_bin:$PATH"
check "the PATH the run inherits finds each OCI-client canary" "$(canaries_on "$inherited_path")"
check "the run's private PATH finds no OCI client" "$(no_client_on "$no_client_bin")"
inherited_state=$(path_state "$inherited_path")
: > "$canary_calls"
PATH=$inherited_path copier_path=$no_client_bin run_mirror
check "fails" "$(is "$status" 1)"
check "the release host answered 404" \
  "$(contains "$(requests "GET asset /$CANONICAL_ASSET")" "^GET asset /$CANONICAL_ASSET none 404 ")"
check "the package answered 404 for ORAS's copy" \
  "$(contains "$(requests "GET blob sha256:$CANONICAL_DIGEST")" "^GET blob sha256:$CANONICAL_DIGEST pull-token 404 ")"
check "the helper names both sources of the ORAS row" \
  "$(contains "$out" "^::error::ci-tools: $ORAS_ROW: no source served the bytes; github-release: curl exit 22; ghcr-mirror: the blob request failed (curl exit 22)$")"
check "the copier refuses the row that needed the push" \
  "$(contains "$out" "::error file=.github/ci-tools.yaml::whole: this row needs a push, and preparation of the $ORAS_ROW row's ORAS failed")"
check "no upload reached the registry, and no push token was minted" \
  "$(is "$(requests PUT)$(requests POST)$(tokens_beyond_anonymous)" "")"
check "the package holds no copy of the row" "$(is "$(stored "$WHOLE") $(layer_of "$WHOLE_TAG")" "nothing nothing")"
check "prints no filled row or summary" "$(is "$(contains "$out" '^filled \|row(s) held')" false)"
check "and left no temporary file" "$(is "$(temporary_files)" "")"
check "inside the refusal limit" "$(within_limit)"
check "no OCI-client canary ran" "$(canaries_silent)"
inherited_after=$(path_state "$inherited_path")
check "every entry of the inherited PATH is where it was, with the same bytes" \
  "$(is "$inherited_after" "$inherited_state")"
keep_evidence canonical-nowhere
path_evidence canonical-nowhere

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
# read it would follow with the token too. The store is an origin of its own, whose Distribution
# holds the blob, and it outlives the next fixture for this one case.
fixture head-store whole
put_blob "$work/payloads/whole.tar.gz"
: > "$state/flags/store"
store_base=$base
store_log=$log
keep_origin=$origin
fixture head-redirect whole
hold whole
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
keep_origin=''

echo "case: a HEAD the package answers with a redirect to a file:// address"
# A store is read at an https address, or an http one under CI_TOOLS_REDIRECT_HTTP=1, and at no
# other scheme: the 302 is the status this run reads, which it admits nowhere.
fixture head-file whole
hold whole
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

echo "case: held and cold rows precede a push with no Docker login for this registry"
for missing in unset missing-file other-registry; do
  fixture "no-login-$missing" whole inner oras
  hold whole
  rm -- "$state/assets/$INNER_ASSET"
  case "$missing" in
    unset) run_mirror -u DOCKER_CONFIG ;;
    missing-file)
      rm -- "$docker_config/config.json"
      run_mirror
      ;;
    other-registry)
      printf '{"auths":{"ghcr.io":{"auth":"%s"}}}\n' "$BASIC" > "$docker_config/config.json"
      run_mirror
      ;;
  esac
  check "$missing: the upload fails" "$(is "$status" 1)"
  check "$missing: the held row is unaffected" "$(contains "$out" "^held whole sha256:$WHOLE ($WHOLE_TAG)$")"
  check "$missing: the cold row is unaffected" "$(contains "$out" "^cold inner sha256:$INNER")"
  check "$missing: the refusal names the upload row and reference" \
    "$(contains "$out" "::error file=.github/ci-tools.yaml::$ORAS_ROW: oras push of ${base#http://}/$REGISTRY_PATH:$ORAS_TAG exited [1-9]")"
  check "$missing: ORAS prepared and attempted the push" "$(is "$(oras_calls)" 1)"
  check "$missing: the registry refused an upload without a push token" \
    "$(contains "$(requests POST)" 'POST upload - pull-token refused')"
  check "$missing: no request carried any write credential" "$(anonymous_only)"
  check "$missing: no row claims a fill or prints a summary" "$(is "$(contains "$out" '^filled \|row(s) held')" false)"
  check "$missing: the package holds no ORAS blob" "$(is "$(stored "$ORAS")" nothing)"
  check "$missing: no temporary file remains" "$(is "$(temporary_files)" "")"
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
{
  printf 'registry: %s\n\ntools:\n' "$REGISTRY"
  row whole | sed 's/primary_source: github-release/primary_source: s3/'
  row oras
} > "$root/.github/ci-tools.yaml"
run_mirror
check "an unsupported primary refuses" "$(is "$status" 1)"
check "the primary source refusal names its side and word" "$(contains "$out" "whole: the manifest's primary_source is 's3'")"
check "the unsupported primary pushes nothing" "$(is "$(requests PUT)$(requests POST)" "")"
check "the unsupported primary prepares no ORAS" "$(is "$(oras_calls)" 0)"
check "the unsupported primary prints no filled row or summary" "$(is "$(contains "$out" 'filled whole\|row(s) held')" false)"

summary "mirror-ci-tools.sh"
