#!/usr/bin/env bash
# Tests for `mirror-ci-tools.sh`, run against a real ORAS 1.4.0: a row the package holds is held
# and nothing is pushed or prepared, and every read of it carries the anonymous pull token alone;
# a row it holds under no tag is read back from the package by its digest, with the release host
# down, and ORAS pushes those bytes at its tag; a row it lacks is filled by ORAS with the asset's
# exact bytes, or the member's, under the layer title and media type the row gives, with the
# Docker login of the run's DOCKER_CONFIG and no other credential, and the blob is read back
# anonymously; a fill the package did not keep, an ORAS push the registry refuses, an upload
# location ORAS cannot use and a manifest the registry will not take each fail naming the row, and
# the next run repairs the blob that last one left under no tag; a push with no Docker login, or
# with a login for another registry alone, fails naming the row after the held and cold rows
# before it are reported; an asset, a member or a held blob whose bytes are not the row's fails
# naming both digests and pushes nothing; a blob the package held and no longer holds fails naming
# the row; an asset that does not answer leaves the row cold and the run green; a run whose rows
# are all held or cold prepares no ORAS even with ORAS's own primary and copy both down, a run
# that needs a push and finds no ORAS anywhere refuses that row after the rows before it, and
# ORAS's own copy is filled with the ORAS its primary serves; a HEAD the package redirects to a
# store reaches it with no token, and one it redirects to file:// is refused; a state read that
# carried the Docker login is caught by the canary scan and by the origin's record; a registry
# base behind a path, a manifest with no row or no registry, and a row whose second source this
# repository reads from no service, each stop the run.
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
# dummy values that no byte of a case holds but where each belongs. The push credential is the
# one login of the Docker config each fixture makes for its origin's host, in a DOCKER_CONFIG
# directory of its own, as docker/login-action in ci.yaml's changes job writes the runner's login
# for ghcr.io; that directory is the one place a case does not scan. A run is handed no
# GITHUB_TOKEN and no GITHUB_ACTOR, and its HOME holds no login. Every curl the run starts and
# every ORAS call it makes records its arguments, and each case that runs the copier reads the
# raw bytes of those arguments, of the run's whole output, of the origin's state — its log, every
# blob and manifest it stored — and of the run's HOME and RUNNER_TEMP, for each of the three
# values and for the two other spellings of the push credential a request or a file would carry:
# the base64 of its Basic form and the base64 of the password alone. Any of them fails the case.
#
# THE ORAS THESE CASES RUN is a real ORAS 1.4.0 the harness takes from PATH (`command -v oras`),
# and the harness fails, rather than skipping, where there is none. The harness packs a two-line
# wrapper of it into the tarball the ORAS row of its fixture manifest names — the wrapper records
# its arguments and runs that ORAS — and the origin serves that tarball as ORAS's release asset,
# so the copier's own preparation runs: it fetches the row, holds it to the digest the harness
# wrote into the row, takes the `oras` executable out of it and runs it. The run's PATH then
# starts with an `oras` that fails and records that it ran, so a copier that reached for an ORAS
# on PATH fails here.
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
# Requires Bash, GNU coreutils and find, tar, curl, jq and ORAS 1.4.0 on PATH. Set
# CI_TOOLS_MIRROR_ORIGIN to the absolute path of a built mirrororigin binary, as the native test
# target does; without it, the harness also needs Go (tools/go.mod) to build that binary.
set -euo pipefail
# Every fixture and every digest below is read inside a command substitution, and bash does not
# carry errexit into one on its own: without this, a tree that failed to build is used anyway and
# the case reports on whatever is there.
shopt -s inherit_errexit

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
mirror_script="$script_dir/mirror-ci-tools.sh"
helper_script="$script_dir/ci-tools.sh"
root=$(cd "$script_dir/../.." && pwd)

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

# The origin: the registry API and its token service at the root and the release host under
# /github, with every request appended to requests.log. Its whole state is the directory it is
# given, so a case says what the package holds by writing a file, and reads what the run did by
# reading that log. The three credentials reach it in its environment, not its arguments.
mirror_origin=${CI_TOOLS_MIRROR_ORIGIN:-"$work/mirror-origin"}
if [ -z "${CI_TOOLS_MIRROR_ORIGIN:-}" ]; then
  go -C "$root/tools" build -o "$mirror_origin" ./citoolsproof/cmd/mirrororigin
fi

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
# serving every named row's asset and the package holding nothing, and the Docker config the run
# reads its one login from. Sets `root`, `state`, `log`, `home`, `docker_config` and `base`. Each
# case names its own fixture: two cases sharing a name would share a tree and an origin, so a
# repeated name is refused here rather than surfacing as the `ln -s` below failing.
fixture() {
  local name=$1 waited=0 which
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
  mkdir -p "$root/.github/scripts" "$state/blobs" "$state/manifests" "$state/flags" "$home" "$docker_config" \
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
    "$mirror_origin" "$state" "$work/$name/port" &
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
  # The login docker/login-action would write for this registry: the push credential, as the
  # `auth` of the origin's host and port, which is the name ORAS looks a registry's login up by.
  printf '{"auths":{"%s":{"auth":"%s"}}}\n' "${base#http://}" "$BASIC" > "$docker_config/config.json"
}

# hold <row>: the package holds that row's blob under its tag, as a run before this one left it.
hold() {
  case "$1" in
    whole) cp "$work/payloads/whole.tar.gz" "$state/blobs/sha256:$WHOLE" && printf 'a manifest\n' > "$state/manifests/$WHOLE_TAG" ;;
    inner) cp "$work/inner-build/inner" "$state/blobs/sha256:$INNER" && printf 'a manifest\n' > "$state/manifests/$INNER_TAG" ;;
    oras) cp "$work/payloads/oras.tar.gz" "$state/blobs/sha256:$ORAS" && printf 'a manifest\n' > "$state/manifests/$ORAS_TAG" ;;
  esac
}

# run_copier [env argument…]: the script under test against this case's tree and origin. Sets
# `out` to the combined output and `status` to the exit code. Not a subshell, so both survive the
# call. The run reads its login from this case's DOCKER_CONFIG, as ORAS does on a runner, and is
# handed no GITHUB_TOKEN and no GITHUB_ACTOR. It sets CI_TOOLS_REDIRECT_HTTP=1, which lets the
# helper follow a redirect to this file's http store and which no workflow sets, as
# .github/scripts/ci-tools.test.sh explains. Its arguments go to `env`, so `-u DOCKER_CONFIG`
# runs it with no DOCKER_CONFIG at all.
run_copier() {
  set +e
  : > "$curl_arguments"
  : > "$oras_arguments"
  : > "$path_oras_ran"
  out=$(
    unset GITHUB_TOKEN GITHUB_ACTOR
    export CI_TOOLS_GHCR_BASE="$base" CI_TOOLS_GITHUB_BASE="$base/github" CI_TOOLS_REDIRECT_HTTP=1 \
      DOCKER_CONFIG="$docker_config" HOME="$home" PATH="$work/bin:$PATH" RUNNER_TEMP="$runner_temp"
    exec env "$@" "$root/.github/scripts/mirror-ci-tools.sh" 2>&1
  )
  status=$?
  set -e
}

# run_mirror [env argument…]: run_copier, and the canary scan of everything that run left.
run_mirror() {
  run_copier "$@"
  check "no credential is in any argument, output, stored byte, HOME or RUNNER_TEMP" "$(no_canary)"
}

# requests <kind>: the lines of this case's log that start with that word, joined by spaces, so a
# case states the order of what the run read and wrote as one string.
requests() { grep "^$1" "$log" | tr '\n' ' ' || true; }

# tokens_beyond_anonymous: token requests other than the anonymous pull every state read uses.
tokens_beyond_anonymous() {
  grep '^GET token ' "$log" | grep -v "^GET token repository:$REGISTRY_PATH:pull none$" | tr '\n' ' ' || true
}

# reads_with <credential>: the reads of the package that carried that credential, in order.
reads_with() { grep -E "^(HEAD|GET) (blob|manifest) [^ ]+ $1$" "$log" | tr '\n' ' ' || true; }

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
  jq -r '.layers[] | [.digest, (.size | tostring), .mediaType,
    (.annotations["org.opencontainers.image.title"] // "")] | join(" ")' \
    "$state/manifests/$1"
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
# This case no longer uses the preceding run's request log.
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
check "no ORAS was prepared for this held row" "$(is "$(oras_calls)" 0)"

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
