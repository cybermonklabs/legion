#!/usr/bin/env bash
# Fills the copy of every `second_source: ghcr-mirror` row of .github/ci-tools.yaml in the
# package that file's `registry:` names.
# A release-asset outage can hold every merge when tool installs have no alternate source.
# The copy in the package is the second source those installs read, and this script is what puts
# the bytes in it.
#
# THE BLOB'S ADDRESS IS THE PINNED DIGEST, SO THE BYTES ARE PUSHED AS THEY ARE, WITH `oras push`.
# That digest is the whole point: the blob's address in the package is the one literal both paths
# check.
# .github/scripts/ci-tools.sh reads the copy at /v2/<path>/blobs/sha256:<the row's digest> and
# holds whatever it gets to that same string, so a blob stored under any other digest is a blob
# no install can find and no install would accept.
# `oras push` stores the file it is given as one layer, under the digest of its own bytes, and
# writes the config and the manifest around it itself. ORAS 1.4.0 writes an OCI image manifest
# with the artifact type application/vnd.unknown.artifact.v1 and the empty config; those bytes
# and the manifest's digest are no contract of any reader of the copy. `crane append` would not
# do: it re-compresses the layer it writes, and the blob's digest would then stop being the
# asset's digest.
#
# THIS SCRIPT IS THE ONLY JUDGE OF THAT COPY'S STATE.
# It reads the package, it decides what each row needs, and it says what it did.
# No second step of the same job can refuse a row this one allowed.
# .github/scripts/check-ci-tools.sh, the gate beside it, reads the tree alone and has no mode
# that reads the package, for that reason: a cold row is green here, and a second reader with a
# rule of its own would redden the run during the outage the copy exists to survive.
#
# WHAT EACH REQUEST CARRIES.
# This script takes no GITHUB_TOKEN or GITHUB_ACTOR and reads no login file. It passes no upload
# credential through the environment, command line or standard input of a process it starts.
# The package is public to read, so every read this run makes of it carries the anonymous `pull`
# token an install carries, from the helper's one token request (`ci_tools_ghcr_token`): the
# HEADs of each row's blob and tag, the read-back after a fill, and the read of a blob whose tag
# it repairs. The fetch of ORAS itself, from its release asset or from its copy, is the anonymous
# fetch every install makes, held to the same digest.
# The one write is `oras push`, and it is the one process of this run that authenticates. It is
# given no user name, no password, no standard input and no `--registry-config`, so ORAS reads
# the Docker login it documents for a registry: $DOCKER_CONFIG/config.json, or
# ~/.docker/config.json where DOCKER_CONFIG is unset. In CI that is the login ci.yaml's changes
# job writes with docker/login-action before its image copy, under the job's `packages: write`,
# and the tool-copy step itself holds no token. ORAS asks the registry's own token service for
# its push token with that login. A runner with no login for the registry's host still reads
# every row: held and cold rows are reported as they are, and the first row that needs a push is
# refused with the push's exit.
#
# ORAS IS PREPARED AT THE FIRST ROW THAT NEEDS A PUSH, AND NEVER BEFORE.
# A run whose rows are all held or cold pushes nothing and fetches no ORAS, so an outage that
# holds ORAS's own release asset too cannot turn such a run red. At the first fill or tag repair
# this run reads ORAS's row of the manifest for this machine (`ci_tools_oras_row`), `oras` on
# x86_64 and `oras-aarch64` on aarch64, with `ci_tools_fetch`, the primary and then the copy
# under the helper's one rule, takes the `oras` executable alone out of that verified archive
# with `ci_tools_extract` into this run's work directory, and runs it from there. No ORAS on PATH is
# read. ORAS's own copy is filled the way every other row's is, from its primary with the ORAS
# that primary serves, so nothing here waits on itself. A preparation that fails refuses the row
# that needed the push, after every row before it has been reported.
#
# WHAT THIS SCRIPT DECIDES, AND WHAT IT READS FROM THE HELPER BESIDE IT.
# The copy is written here and read by every install through .github/scripts/ci-tools.sh, so the
# two must agree on the row, the digest and the address, and this script holds no second copy of
# any of that: it reads the rows with `ci_tools_rows`, each row's second source with
# `ci_tools_source_name` and their fields with `ci_tools_field`, fetches the asset with
# `ci_tools_curl`, takes a member out of it with `ci_tools_extract`, holds the bytes to the row
# with `ci_tools_verify`, names the package with `ci_tools_registry`, addresses that package with
# `ci_tools_registry_url` and the row's blob in it with `ci_tools_blob_url`, reads it with
# `ci_tools_registry_head` under the token of `ci_tools_ghcr_token`, reads a blob it holds with
# `ci_tools_fetch_fallback`, and fetches ORAS with `ci_tools_fetch` from the row
# `ci_tools_oras_row` names.
# What is this script's own is what no install does: the state of the copy — `held`, `filled` or
# `cold` — the push, the read-back, and the refusal of a blob the package held and no longer
# holds.
#
# WHAT IT DOES WITH EACH ghcr-mirror ROW, IN ORDER.
#
#   1. It asks the package for the row's blob, and for the tag that names it.
#      A blob the package holds under a tag that resolves is `held`, and nothing is pushed.
#      A blob it holds under a tag that does not resolve gets its tag again, because an untagged
#      blob is a package version nothing names and a retention policy may take it. The bytes are
#      the package's own: this run reads that blob by its digest with `ci_tools_fetch_fallback`,
#      which holds it to the row's digest and reads no upstream, and pushes it at the row's tag.
#      The row is `held`.
#      A blob the package lacks under a tag that resolves is refused, naming the row: the package
#      held this blob and no longer holds it, which is the garbage collection that tag exists to
#      stop, and a run that quietly filled it again would hide that.
#      A blob it lacks under a tag that does not resolve is filled.
#      Any other status from either read is refused, naming the row, the URL and the status.
#   2. It fetches the row's `mirror_from` with the row's own `max_time`.
#      An asset that does not answer leaves the row `cold`: this run prints one warning beside it,
#      and exits 0 for that row.
#      That is the one case that stays green, because the asset is down, the blob is absent, and
#      nothing can be done.
#      Each install keeps the single source it has today until a later run fills the copy.
#      Where curl cannot write the asset (exit 23), the run refuses and pushes nothing: that is a
#      local write failure, not an unavailable source.
#      Where the row names a `mirror_member`, that member is taken out of the archive, and those
#      are the bytes.
#   3. It holds those bytes to the row's `digest` with `ci_tools_verify`, the check every
#      install of the copy runs on what it fetched.
#      A mismatch is refused there, naming the row and both digests, and here, naming the URL
#      that served the bytes, and nothing is pushed.
#   4. It pushes those bytes at the row's tag with `oras push` (THE PUSH below).
#      An exit other than 0 is refused, naming the row and the reference. A push that stopped
#      part way can leave the blob in the package under no tag, which the next run's first step
#      reads as a blob whose tag is missing and repairs.
#   5. It reads the blob back.
#      Anything but 200 is refused, naming the row: an asset that answered and a fill that then
#      did not land is a defect, not an outage.
#
# A row whose second source is not `ghcr-mirror` needs no copy of ours, since that source serves
# the bytes itself: this run reads that word of the row, prints one `none` line for the row, and
# reads nothing else for it.
#
# It prints exactly one of `held`, `filled` or `cold` per ghcr-mirror row, one `none` line per
# row whose second source is not `ghcr-mirror`, and one summary line at the end that counts each.
#
# THE PUSH, from a directory of this run that holds the verified bytes under the layer's title:
#
#   oras push --force --no-tty [--plain-http] <reference> <title>:<media type>
#
# The reference is <the host of the registry base>/<the package's path>:<the row's tag>. ORAS
# names a registry by its host and reads the registry API at the root of that host, so a
# CI_TOOLS_GHCR_BASE that carries a path is refused before anything is read, and `--plain-http`
# is given where that base is an http:// address, as the test's loopback registry is.
# The layer's media type is application/vnd.oci.image.layer.v1.tar+gzip, and its title the file
# name of `mirror_from`, for a row the copy holds whole, and application/octet-stream and the file
# name of `mirror_member` for a member; an install fetches the blob by its digest, so the label
# decides nothing there.
# `--force` because ORAS asks for the manifest by its digest first and, where the registry holds
# it, uploads no blob and only tags it: after a blob behind that manifest was deleted, a second
# push of the identical manifest uploaded nothing and the registry refused the tag with
# `manifest blob unknown` (ORAS 1.4.0 against the CNCF distribution registry v3.0.0, measured
# 2026-12-07). `--force` is ORAS's documented walk of the destination's graph before it tags the
# root, which uploads what is missing.
#
# THE THREE SEAMS, each read with a default. They are .github/scripts/ci-tools.sh's own names, so
# one reader learns one set. ci.yaml's changes job sets CI_TOOLS_MANIFEST alone: to the registry
# probe's manifest on a run dispatched with `registry-probe`, and empty, which reads the default,
# on every other run.
#
#   CI_TOOLS_MANIFEST     the manifest. Default .github/ci-tools.yaml, relative to the repository
#                         root this script cd's to.
#   CI_TOOLS_GHCR_BASE    default https://ghcr.io, applied by that helper's own
#                         ci_tools_registry_url, which every URL this run reads and the
#                         reference it pushes to are built from.
#   CI_TOOLS_GITHUB_BASE  default https://github.com, applied to a row's `mirror_from` by that
#                         helper's own ci_tools_github_url, which is what applies it to a row's
#                         `primary`.
#
# THE TEST-ONLY SWITCH, beside those seams and not one of them: CI_TOOLS_REDIRECT_HTTP, read by
# that helper alone. Set to 1, it lets the helper's request after a registry's redirect read a
# store at an http address as well as an https one; unset or set to anything else, that request
# reads an https store alone. No workflow and no action sets it.
#
# .github/scripts/mirror-ci-tools.test.sh serves the package from a real Distribution registry and
# the release host from a local HTTP front, through those seams and that switch, with a real ORAS,
# and gives each run a Docker login of its own through DOCKER_CONFIG, so no case of it reaches the
# network or reads a runner's login.
#
# Run from anywhere: .github/scripts/mirror-ci-tools.sh
# CI runs it in ci.yaml's changes job, after that job's image copy, under the login that job
# already holds for the package.
set -euo pipefail

# The directory of this script, resolved before the cd below, so the helper beside it is found
# however this script was named on the command line.
script_dir=$(cd "$(dirname "$0")" && pwd)
cd "$script_dir/../.."

# The fetch helper every install goes through, which is where this script reads the manifest,
# the digest check, the token, the fetches and the blob's address from, so the filler and the
# reader of a copy cannot disagree about any of them. It defines only ci_tools_* names and runs
# nothing at load.
# shellcheck source=.github/scripts/ci-tools.sh
. "$script_dir/ci-tools.sh"

manifest=${CI_TOOLS_MANIFEST:-.github/ci-tools.yaml}
CI_TOOLS_MANIFEST=$manifest

ARCHIVE_LAYER=application/vnd.oci.image.layer.v1.tar+gzip
MEMBER_LAYER=application/octet-stream
MANIFEST_TYPE=application/vnd.oci.image.manifest.v1+json

error() { printf '::error file=%s::%s\n' "$manifest" "$*" >&2; }

work=$(mktemp -d "${RUNNER_TEMP:-${TMPDIR:-/tmp}}/mirror-ci-tools.XXXXXX")
trap 'rm -rf "$work"' EXIT

# Every row of the manifest, in its own order. There is one list: each row's second source is
# read in the loop below, so a read of it that fails stops this run where it failed, rather
# than leaving every row to be reported as one that needs no copy.
rows=$(ci_tools_rows)
if [ -z "$rows" ]; then
  error "this file holds no row, so there is nothing to fill."
  exit 1
fi

# The package every copy lives in, which the manifest names once for the whole file, and the
# registry API address of it. Both come from the helper, so the address this run reads and the
# reference it pushes to are the address every install reads the copy at.
registry=$(ci_tools_registry)
if [ -z "$registry" ]; then
  error "this file names no registry:, and every copy this run fills lives in that package."
  exit 1
fi
registry_url=$(ci_tools_registry_url)
# The base that address is built on, which is the helper's ${CI_TOOLS_GHCR_BASE} with the
# package's /v2/<path> taken off, and its scheme and host. ORAS addresses a registry by its host
# alone, so a base with a path after its host is refused here, before any read: a push would
# name another address than every read of this run.
package_path=${registry#*/}
base=${registry_url%"/v2/$package_path"}
base_scheme=${base%%://*}
base_host=${base#*://}
plain_http=()
case "$base_scheme" in
  https) ;;
  http) plain_http=(--plain-http) ;;
  *) base_host='' ;;
esac
if [ -z "$base_host" ] || [ "$base_host" != "${base_host%%/*}" ]; then
  error "the registry base is $base, and this run pushes with ORAS, which names a registry by its host and reads the registry API at the root of that host, so it takes an https:// or http:// base with no path after the host. It reads nothing and fills nothing."
  exit 1
fi
reference="$base_host/$package_path"

# The read token: the helper's one token request, the anonymous `pull` an install makes, since
# the package is public to read. Every HEAD below carries it, on curl's standard input from
# printf, a shell builtin, so it is in no process's command line, and with the first request of
# each HEAD alone. The helper's fetches of a blob, the one whose tag this run repairs and ORAS's
# copy, each ask for an anonymous pull token of their own, as an install's fetch does.
if ! token=$(ci_tools_ghcr_token); then
  error "the registry would not answer a pull token request for $registry ($token), so this run reads nothing and fills nothing."
  exit 1
fi

# registry_head <url> [curl argument…]: the HTTP status of one HEAD of the package with the read
# token: the helper's ci_tools_registry_head. A registry may answer a read of a blob with a
# redirect to the store that holds it, and the helper follows it in a request handed no token,
# so this reads the status of the last hop and the token reaches the package alone. A request the
# service did not answer at all reads 000, which is no status this script admits, so it is
# refused like any other.
registry_head() {
  local url=$1
  shift
  ci_tools_registry_head "$token" /dev/null "$url" "$@"
}

# The ORAS this run pushes with, empty until the first row that needs a push prepares it.
oras=''

# prepare_oras <row>: the ORAS of this machine's row, fetched with the helper's one rule, taken
# out of its verified archive and made runnable in this run's work directory, once per run. It is
# called for <row>, the first row that needs a push, and a preparation that fails refuses that row
# and ends the run, after every row before it has been reported.
prepare_oras() {
  local name=$1 oras_row archive="$work/oras-archive" report
  [ -z "$oras" ] || return 0
  if ! oras_row=$(ci_tools_oras_row); then
    error "$name: this row needs a push, and this run prepares ORAS for an x86_64 or an aarch64 runner alone, which this $(uname -m) runner is not. Nothing is pushed."
    exit 1
  fi
  if ! ci_tools_fetch "$oras_row" "$archive"; then
    error "$name: this row needs a push, and preparation of the $oras_row row's ORAS failed, as the refusal above says. Every row before this one is reported above; nothing is pushed for this one."
    exit 1
  fi
  if ! report=$(ci_tools_extract "$archive" oras "$work/oras" "$(ci_tools_field "$oras_row" primary)"); then
    error "$name: this row needs a push, and the verified $oras_row archive did not give up the oras executable: $report. Nothing is pushed for this one."
    exit 1
  fi
  rm -f -- "$archive"
  chmod 0755 "$work/oras"
  oras="$work/oras"
}

# push <row> <directory> <title> <media type> <tag>: `oras push` of the verified bytes the
# directory holds under <title>, as the one layer of the copy at <tag>, from that directory, so
# the layer's title is that name. ORAS authenticates with the Docker login it reads itself (WHAT
# EACH REQUEST CARRIES above), and is handed no credential and no standard input.
push() {
  local name=$1 directory=$2 title=$3 media=$4 tag=$5 status=0
  prepare_oras "$name"
  (cd "$directory" && "$oras" push --force --no-tty ${plain_http[@]+"${plain_http[@]}"} \
    "$reference:$tag" "$title:$media" < /dev/null) || status=$?
  rm -rf -- "$directory"
  if [ "$status" -ne 0 ]; then
    error "$name: oras push of $reference:$tag exited $status, so this row's copy is not filled, and ORAS's own message above says why. The push authenticates with the Docker login ORAS reads for $base_host (\$DOCKER_CONFIG/config.json, else ~/.docker/config.json), which ci.yaml's changes job writes before this step. A push that stopped part way can leave the blob in the package under no tag, which the next run reads as a blob whose tag is missing and repairs."
    exit 1
  fi
}

held=0
filled=0
cold=0
uncopied=0
for name in $rows; do
  # The row's own second source word, read with the one reader of it. A read that fails stops
  # this run: a row whose word that reader refuses is a row nothing here can call copied,
  # filled or in need of no copy.
  # Read in this shell first, so the command substitutions below inherit the row cache.
  ci_tools_source_name "$name" second > /dev/null
  second=$(ci_tools_source_name "$name" second)
  if [ "$second" != ghcr-mirror ]; then
    echo "none $name needs no copy: its second source is $second, which serves the bytes itself"
    uncopied=$((uncopied + 1))
    continue
  fi
  # The fields of a ghcr-mirror row this run fills, each read through the helper, so this
  # script learns the manifest's shape from the one reader of it.
  digest=$(ci_tools_digest "$name")
  version=$(ci_tools_field "$name" version)
  from=$(ci_tools_field "$name" mirror_from)
  member=$(ci_tools_field "$name" mirror_member)
  max_time=$(ci_tools_field "$name" max_time)
  # The copy's tag in the package, `tool-<name>-<version>-<the first eight hex characters of the
  # digest>`, so one tag names one digest and a row that moves to a new digest takes a new tag
  # with it. The tag also keeps the blob from being a package version nothing names, which a
  # retention policy may remove.
  # It is derived here and written in no row: a field that can hold one string is a field a gate
  # has to police, and the rule it would be policed against is this line.
  tag="tool-$name-$version-${digest:0:8}"
  # The address every install reads this copy at, which is the one this run reads back: the
  # helper builds it, so neither side can address a blob the other does not.
  blob_url=$(ci_tools_blob_url "$name")
  tag_url="$registry_url/manifests/$tag"
  blob_status=$(registry_head "$blob_url")
  tag_status=$(registry_head "$tag_url" -H "Accept: $MANIFEST_TYPE")
  case "$blob_status" in
    200 | 404) ;;
    *)
      error "$name: a HEAD of $blob_url answered $blob_status, and this run reads 200 for a blob the package holds and 404 for one it does not. It cannot tell what this row's copy is, so it fills nothing."
      exit 1
      ;;
  esac
  case "$tag_status" in
    200 | 404) ;;
    *)
      error "$name: a HEAD of $tag_url answered $tag_status, and this run reads 200 for a tag the package resolves and 404 for one it does not. It cannot tell what this row's copy is, so it fills nothing."
      exit 1
      ;;
  esac

  if [ "$blob_status" = 200 ] && [ "$tag_status" = 200 ]; then
    echo "held $name sha256:$digest ($tag)"
    held=$((held + 1))
    continue
  fi

  if [ -n "$member" ]; then
    media=$MEMBER_LAYER
    title=$(basename -- "$member")
  else
    media=$ARCHIVE_LAYER
    title=$(basename -- "$from")
  fi
  # The directory the push runs from, which holds the bytes under the layer's title.
  directory="$work/push-$name"
  mkdir -p -- "$directory"

  if [ "$blob_status" = 200 ]; then
    # The blob is there and nothing names it. A package version nothing names is one a
    # retention policy may take, and the tag is what keeps this blob. The bytes pushed are the
    # package's own, read by their digest and held to the row's, so no upstream is read.
    if ! ci_tools_fetch_fallback "$name" "$directory/$title"; then
      error "$name: the package answered 200 for the blob sha256:$digest under no tag, and this run could not read that blob back as the bytes this row pins, as the refusal above says, so it repairs no tag and pushes nothing."
      exit 1
    fi
    push "$name" "$directory" "$title" "$media" "$tag"
    echo "held $name sha256:$digest ($tag)"
    held=$((held + 1))
    continue
  fi

  if [ "$tag_status" = 200 ]; then
    error "$name: the package resolves $tag and holds no blob sha256:$digest, so it held this blob and does not hold it now. That is the garbage collection the tag exists to stop, and a run that filled it again would hide it. Read the package's versions for this tag, then re-run ci.yaml's changes job."
    exit 1
  fi

  asset="$work/$name.asset"
  status=0
  ci_tools_curl "$asset" "$max_time" "$(ci_tools_github_url "$from")" || status=$?
  if [ "$status" -ne 0 ]; then
    # shellcheck disable=SC2154 # ci-tools.sh defines ci_tools_write_error, curl's write-error status.
    if [ "$status" -eq "$ci_tools_write_error" ]; then
      error "$name: this run could not write $asset (curl exit $status), so nothing is pushed. This is a local write failure, not an unavailable source."
      exit 1
    fi
    printf 'cold %s sha256:%s — %s did not answer (curl exit %s)\n' "$name" "$digest" "$from" "$status"
    printf '::warning::%s\n' \
      "mirror-ci-tools: $name has no second source yet, because $from did not answer this run and the package holds no blob sha256:$digest. Each install of this tool keeps the single source it has today until a later run of ci.yaml's changes job fills the copy." >&2
    rm -rf -- "$asset" "$directory"
    cold=$((cold + 1))
    continue
  fi

  bytes="$asset"
  if [ -n "$member" ]; then
    # The helper's one extractor, which reads the archive by the suffix of the address it came
    # from, so this member comes out of it as an install's would.
    bytes="$work/$name.member"
    if ! report=$(ci_tools_extract "$asset" "$member" "$bytes" "$from"); then
      error "$name: $from answered, and $report. That member is the part of it this row pins, so nothing is pushed."
      exit 1
    fi
    rm -f -- "$asset"
  fi
  # ci_tools_verify, the row-digest check every install of a fetched source makes. It names the
  # row and both digests; the URL that served the bytes is this script's to add, and so is what
  # a mismatch means here: nothing is pushed.
  primary=$(ci_tools_source_name "$name" primary)
  if ! ci_tools_verify "$name" "$bytes" "$primary"; then
    error "$name: $from served those bytes, and they are not the ones this row pins, so nothing is pushed."
    exit 1
  fi
  mv -f -- "$bytes" "$directory/$title"

  push "$name" "$directory" "$title" "$media" "$tag"

  # The one read that says the fill landed. The asset answered, so an absent blob here is a
  # defect of this run and never an outage.
  blob_status=$(registry_head "$blob_url")
  if [ "$blob_status" != 200 ]; then
    error "$name: this run pushed the copy at $reference:$tag, and a HEAD of $blob_url then answered $blob_status. The asset served the pinned bytes, so this is a defect of the fill and not an outage. Read the package for this tag, then re-run ci.yaml's changes job."
    exit 1
  fi
  echo "filled $name sha256:$digest ($tag)"
  filled=$((filled + 1))
done
echo "$held ghcr-mirror row(s) held, $filled filled, $cold cold, and $uncopied row(s) that need no copy"
