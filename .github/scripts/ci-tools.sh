#!/usr/bin/env bash

ci_tools__error() {
  printf '::error::ci-tools: %s\n' "$*" >&2
}

ci_tools__no_such_member=3
ci_tools__damaged_archive=4

ci_tools__write_error=23

ci_tools__manifest() {
  if [ -n "${CI_TOOLS_MANIFEST:-}" ]; then
    printf '%s\n' "$CI_TOOLS_MANIFEST"
    return 0
  fi
  local here
  here=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd) || return 1
  printf '%s\n' "$here/../ci-tools.yaml"
}

declare -gA ci_tools__row_cache=()
ci_tools__row_fields=''

ci_tools__row() {
  local row=$1 manifest key
  manifest=$(ci_tools__manifest) || return 1
  key="$manifest"$'\t'"$row"
  if [ -n "${ci_tools__row_cache[$key]+held}" ]; then
    ci_tools__row_fields=${ci_tools__row_cache[$key]}
    return 0
  fi
  ci_tools__row_fields=$(CI_TOOLS_ROW="$row" CI_TOOLS_FILE="$manifest" PYTHONDONTWRITEBYTECODE=1 python3 - <<'PY'
import os
import sys

import yaml

path = os.environ["CI_TOOLS_FILE"]
want = os.environ["CI_TOOLS_ROW"]
try:
    with open(path) as handle:
        document = yaml.safe_load(handle) or {}
except OSError as error:
    sys.stderr.write(f"::error::ci-tools: {want}: this run cannot read {path} ({error})\n")
    raise SystemExit(1)
rows = {row.get("name"): row for row in document.get("tools") or []}
row = rows.get(want)
if row is None:
    held = ", ".join(sorted(name for name in rows if name)) or "no row at all"
    sys.stderr.write(
        f"::error::ci-tools: {want}: {path} holds no row of that name (it holds: {held})\n"
    )
    raise SystemExit(1)
registry = document.get("registry") or ""
print(f"registry\t{registry}")
# A field the manifest leaves null reads as an empty string, which is the reading
# .github/scripts/check-ci-tools.sh already has of `primary:` with no value and the reading
# every caller here is written for. Python's own `None` would reach a caller as the word None:
# an install would fetch the URL `None` through the whole retry ladder before it read the
# second source, and the filler would ask tar for the member `None`.
for field, value in row.items():
    print(f"{field}\t{'' if value is None else value}")
PY
  ) || return 1
  ci_tools__row_cache[$key]=$ci_tools__row_fields
  return 0
}

ci_tools__read() {
  local __variable=$1 __row=$2 __field=$3 __key __value __held=''
  ci_tools__row "$__row" || return 1
  while IFS=$'\t' read -r __key __value; do
    if [ "$__key" = "$__field" ]; then
      printf -v "$__variable" '%s' "$__value"
      return 0
    fi
    __held="$__held${__held:+, }$__key"
  done <<<"$ci_tools__row_fields"
  ci_tools__error "$__row: this row of the manifest carries no field '$__field' (it carries: $__held)"
  return 1
}

ci_tools_field() {
  if [ "$#" -ne 2 ]; then
    ci_tools__error "ci_tools_field takes a row and a field, and this call gave $#"
    return 1
  fi
  local value
  ci_tools__read value "$1" "$2" || return 1
  printf '%s\n' "$value"
}

ci_tools_check_quint_pairing() {
  python3 -B - "$1" <<'PY'
import re
import sys
from pathlib import Path

import yaml

manifest = Path(sys.argv[1])
try:
    rows = {row["name"]: row for row in yaml.safe_load(manifest.read_text(encoding="utf-8"))["tools"]}
except (OSError, ValueError, yaml.YAMLError, KeyError, TypeError) as error:
    print(error, file=sys.stderr)
    sys.exit(1)


def problem(row, field, message):
    print(row, field, message, sep="\t")


def check(name, version, pin):
    if name not in rows:
        problem(name, "version", f"the {name} row is missing, but {pin} requires version {version}")
    elif rows[name].get("version") != version:
        actual = rows[name].get("version")
        problem(name, "version", f"the {name} row's version is {actual!r}, but {pin} pins {version}")

release = re.compile(r"[0-9]+\.[0-9]+\.[0-9]+")


def is_release(version):
    return isinstance(version, str) and release.fullmatch(version) is not None


def compare_arm64(name, base):
    version = rows.get(base, {}).get("version")
    if is_release(version):
        check(name, version, f"the {base} row")


for quint, evaluator in (("quint", "quint-evaluator"), ("quint-aarch64", "quint-evaluator-aarch64")):
    if quint not in rows:
        problem(quint, "version", f"the {quint} row is missing from the Quint release pairing")
        continue
    version = rows[quint].get("version")
    source = rows[quint].get("pairing_read_from")
    if not is_release(version):
        problem(quint, "version", f"the {quint} row's version must be a release version, got {version!r}")
    if not is_release(source):
        problem(quint, "pairing_read_from", f"the {quint} row's pairing_read_from must be a release version, got {source!r}")
    elif is_release(version) and source != version:
        problem(quint, "version", f"the {quint} row's version is {version!r}, but its pairing_read_from pins {source}; "
                "read the evaluator and Apalache versions from the new Quint release")
    if quint != "quint":
        compare_arm64(quint, "quint")
    for field, name in (("evaluator_version", evaluator), ("apalache_version", "apalache")):
        expected = rows[quint].get(field)
        pin = f"the {quint} row's {field}"
        if not is_release(expected):
            problem(quint, field, f"{pin} must be a release version, got {expected!r}")
        else:
            check(name, expected, pin)
    if evaluator != "quint-evaluator":
        compare_arm64(evaluator, "quint-evaluator")
PY
}

ci_tools_source_name() {
  if [ "$#" -ne 2 ]; then
    ci_tools__error "ci_tools_source_name takes a row and primary or second, and this call gave $#"
    return 1
  fi
  local row=$1 which=$2 word fetch
  case "$which" in
    primary) ci_tools__read word "$row" primary_source || return 1 ;;
    second) ci_tools__read word "$row" second_source || return 1 ;;
    *)
      ci_tools__row "$row" || return 1
      ci_tools__error "ci_tools_source_name reads the primary or the second source of a row, and this call asked for '$which'"
      return 1
      ;;
  esac
  ci_tools__source_fetch "$row" "$which" "$word" fetch || return 1
  printf '%s\n' "$word"
}

ci_tools_digest() {
  if [ "$#" -ne 1 ]; then
    ci_tools__error "ci_tools_digest takes a row, and this call gave $#"
    return 1
  fi
  ci_tools_field "$1" digest
}

ci_tools_rows() {
  if [ "$#" -gt 1 ]; then
    ci_tools__error "ci_tools_rows takes an optional second source, and this call gave $#"
    return 1
  fi
  local manifest names
  manifest=$(ci_tools__manifest) || return 1
  names=$(CI_TOOLS_SECOND="${1:-}" CI_TOOLS_FILE="$manifest" PYTHONDONTWRITEBYTECODE=1 python3 - <<'PY'
import os
import sys

import yaml

path = os.environ["CI_TOOLS_FILE"]
want = os.environ["CI_TOOLS_SECOND"]
try:
    with open(path) as handle:
        document = yaml.safe_load(handle) or {}
except OSError as error:
    sys.stderr.write(f"::error::ci-tools: this run cannot read {path} ({error})\n")
    raise SystemExit(1)
for row in document.get("tools") or []:
    name = row.get("name")
    if not name:
        continue
    if want and row.get("second_source") != want:
        continue
    print(name)
PY
  ) || return 1
  [ -z "$names" ] || printf '%s\n' "$names"
}

ci_tools__hold() {
  local row=$1 file=$2 source=$3 want=$4 of=$5 read_back
  read_back=$(sha256sum -- "$file") || {
    ci_tools__error "$row: $source left no file this run can read at $file — refusing"
    return 1
  }
  read_back=${read_back%% *}
  if [ "$read_back" != "$want" ]; then
    ci_tools__error "$row: the bytes from $source are not the pinned ones${of:+ for $of} (pinned sha256 $want, read sha256 $read_back) — refusing"
    return 1
  fi
  return 0
}

ci_tools__verify_as() {
  local row=$1 file=$2 source=$3 want=$4 of=$5
  ci_tools__hold "$row" "$file" "$source" "$want" "$of" || return 1
  printf 'ci-tools: %s: %s served the bytes, sha256 %s\n' "$row" "$source" "$want"
}

ci_tools_verify() {
  if [ "$#" -ne 3 ]; then
    ci_tools__error "ci_tools_verify takes a row, a file and a source, and this call gave $#"
    return 1
  fi
  local row=$1 file=$2 source=$3 want
  ci_tools__read want "$row" digest || return 1
  ci_tools__verify_as "$row" "$file" "$source" "$want" ''
}

ci_tools__tempfile() {
  local row=$1 directory
  directory=${RUNNER_TEMP:-${TMPDIR:-/tmp}}
  mktemp "$directory/ci-tools-${row//[^A-Za-z0-9._-]/-}.XXXXXX"
}

ci_tools_curl() {
  local file=$1 max_time=$2 url=$3
  shift 3
  curl -fsSL --retry 7 --retry-all-errors --retry-max-time 60 --max-time "$max_time" -o "$file" "$@" "$url"
}

ci_tools__curl_held() {
  local file=$1 max_time=$2 url=$3
  shift 3
  curl -q -fsS --retry 7 --retry-all-errors --retry-max-time 60 --max-time "$max_time" -o "$file" \
    -w '%{http_code} %{redirect_url}' "$@" "$url"
}

ci_tools__redirect_target() {
  local url=$1 authority
  if [ -z "$url" ]; then
    printf 'no address\n'
    return 0
  fi
  authority=${url#*://}
  authority=${authority%%[/?#]*}
  printf '%s://%s\n' "${url%%://*}" "${authority##*@}"
}

ci_tools__store_proto() {
  if [ "${CI_TOOLS_REDIRECT_HTTP:-}" = 1 ]; then
    printf '=http,https\n'
  else
    printf '=https\n'
  fi
}

ci_tools__store_address() {
  case $1 in
    https://*) return 0 ;;
    http://*) [ "${CI_TOOLS_REDIRECT_HTTP:-}" = 1 ] ;;
    *) return 1 ;;
  esac
}

ci_tools__curl_report() {
  local status=$1 file=$2 otherwise=$3
  if [ "$status" -eq "$ci_tools__write_error" ]; then
    printf 'this run could not write %s (curl exit %s), which says nothing about any source or the bytes it serves\n' \
      "$file" "$status"
    return "$ci_tools__write_error"
  fi
  printf '%s\n' "$otherwise"
  return 1
}

ci_tools_github_url() {
  local url=$1
  case "$url" in
    https://github.com/*) printf '%s\n' "${CI_TOOLS_GITHUB_BASE:-https://github.com}${url#https://github.com}" ;;
    *) printf '%s\n' "$url" ;;
  esac
}

ci_tools__seamed_url() {
  local url=$1 base=${CI_TOOLS_URL_BASE:-} path
  if [ -z "$base" ]; then
    printf '%s\n' "$url"
    return 0
  fi
  path=${url#*://}
  case "$path" in
    */*) path=/${path#*/} ;;
    *) path='' ;;
  esac
  printf '%s%s\n' "${base%/}" "$path"
}

ci_tools__place() {
  local row=$1 file=$2 dest=$3 source=$4 digest=${5:-} of=${6:-}
  if [ -z "$digest" ] && ! ci_tools__read digest "$row" digest; then
    rm -f -- "$file"
    return 1
  fi
  if ! ci_tools__verify_as "$row" "$file" "$source" "$digest" "$of"; then
    rm -f -- "$file"
    return 1
  fi
  if ! mv -f -- "$file" "$dest"; then
    rm -f -- "$file"
    ci_tools__error "$row: $source served the pinned bytes, and this run could not put them at $dest — refusing"
    return 1
  fi
  return 0
}

ci_tools_token_of() {
  PYTHONDONTWRITEBYTECODE=1 python3 -c '
import json
import sys

with open(sys.argv[1]) as handle:
    print(json.load(handle)["token"])
' "$1" 2>/dev/null
}

ci_tools_ghcr_token() {
  if [ "$#" -gt 3 ]; then
    ci_tools__error "ci_tools_ghcr_token takes an optional per-attempt bound, scope and credential, and this call gave $#"
    return 1
  fi
  local max_time=${1:-60} scope=${2:-pull} credential=${3:-}
  local base path url token_file token answer status=0 config=''
  local -a authentication=()
  if [ -n "$credential" ]; then
    authentication=(-K -)
    credential=${credential//\\/\\\\}
    config="user = \"${credential//\"/\\\"}\""
  fi
  ci_tools__ghcr base path || return 1
  token_file=$(ci_tools__tempfile ghcr-token) || {
    printf 'this run could not make a temporary file for the %s token\n' "$scope"
    return 1
  }
  url="$base/token?service=ghcr.io&scope=repository:$path:$scope"
  answer=$(ci_tools__curl_held "$token_file" "$max_time" "$url" \
    ${authentication[@]+"${authentication[@]}"} <<<"$config") || status=$?
  if [ "$status" -ne 0 ]; then
    rm -f -- "$token_file"
    ci_tools__curl_report "$status" "$token_file" \
      "the $scope token request failed (curl exit $status)"
    return
  fi
  case $answer in
    3*)
      rm -f -- "$token_file"
      printf 'the %s token request answered %s, a redirect to %s, which this run does not follow\n' \
        "$scope" "${answer%% *}" "$(ci_tools__redirect_target "${answer#* }")"
      return 1
      ;;
  esac
  token=$(ci_tools_token_of "$token_file") || token=''
  rm -f -- "$token_file"
  if [ -z "$token" ]; then
    printf 'the %s token request answered no .token this run could read\n' "$scope"
    return 1
  fi
  printf '%s\n' "$token"
}

ci_tools__registry() {
  local __variable=$1 first
  first=$(ci_tools_rows) || return 1
  first=${first%%$'\n'*}
  if [ -z "$first" ]; then
    ci_tools__error "the manifest holds no row, so this run cannot read the package the copies live in"
    return 1
  fi
  ci_tools__read "$__variable" "$first" registry
}

ci_tools_registry() {
  if [ "$#" -ne 0 ]; then
    ci_tools__error "ci_tools_registry takes no argument, and this call gave $#"
    return 1
  fi
  local registry
  ci_tools__registry registry || return 1
  printf '%s\n' "$registry"
}

ci_tools__ghcr() {
  local __base=$1 __path=$2 registry
  ci_tools__registry registry || return 1
  printf -v "$__base" '%s' "${CI_TOOLS_GHCR_BASE:-https://ghcr.io}"
  printf -v "$__path" '%s' "${registry#*/}"
}

ci_tools_registry_url() {
  if [ "$#" -ne 0 ]; then
    ci_tools__error "ci_tools_registry_url takes no argument, and this call gave $#"
    return 1
  fi
  local base path
  ci_tools__ghcr base path || return 1
  printf '%s/v2/%s\n' "$base" "$path"
}

ci_tools_blob_url() {
  if [ "$#" -ne 1 ]; then
    ci_tools__error "ci_tools_blob_url takes a row, and this call gave $#"
    return 1
  fi
  local row=$1 digest registry_url
  ci_tools__read digest "$row" digest || return 1
  registry_url=$(ci_tools_registry_url) || return 1
  printf '%s/blobs/sha256:%s\n' "$registry_url" "$digest"
}

ci_tools_registry_head() {
  if [ "$#" -lt 3 ]; then
    ci_tools__error "ci_tools_registry_head takes a token, a headers file and a URL, and this call gave $#"
    return 1
  fi
  local token=$1 headers=$2 url=$3 answer status location
  shift 3
  answer=$(printf 'Authorization: Bearer %s' "$token" |
    curl -q -sS -o /dev/null -D "$headers" -w '%{http_code} %{redirect_url}' -I -H @- "$@" "$url") ||
    answer=000
  status=${answer%% *}
  case $status in
    3*)
      location=${answer#* }
      if [ -z "$location" ]; then
        ci_tools__error "a HEAD of $url answered $status, a redirect that names no address"
      elif ! ci_tools__store_address "$location"; then
        ci_tools__error "a HEAD of $url answered $status, a redirect to $(ci_tools__redirect_target "$location"), which this run does not follow: it reads a store at an https address alone"
      else
        status=$(curl -sS --proto "$(ci_tools__store_proto)" -o /dev/null -D "$headers" -w '%{http_code}' \
          -I -L "$@" "$location") || status=000
      fi
      ;;
  esac
  printf '%s\n' "$status"
}

ci_tools__fetch_ghcr() {
  local row=$1 max_time=$3 file=$4
  local url token answer location status=0
  url=$(ci_tools_blob_url "$row") || return 1
  token=$(ci_tools_ghcr_token "$max_time") || status=$?
  if [ "$status" -ne 0 ]; then
    printf '%s\n' "$token"
    return "$status"
  fi
  answer=$(printf 'Authorization: Bearer %s' "$token" |
    ci_tools__curl_held "$file" "$max_time" "$url" -H @-) || status=$?
  if [ "$status" -ne 0 ]; then
    ci_tools__curl_report "$status" "$file" "the blob request failed (curl exit $status)"
    return
  fi
  case $answer in
    3*)
      location=${answer#* }
      if [ -z "$location" ]; then
        printf 'the blob request answered %s, a redirect that names no address\n' "${answer%% *}"
        return 1
      fi
      if ! ci_tools__store_address "$location"; then
        printf 'the blob request answered %s, a redirect to %s, which this run does not follow: it reads a store at an https address alone\n' \
          "${answer%% *}" "$(ci_tools__redirect_target "$location")"
        return 1
      fi
      ci_tools_curl "$file" "$max_time" "$location" --proto "$(ci_tools__store_proto)" || status=$?
      if [ "$status" -ne 0 ]; then
        ci_tools__curl_report "$status" "$file" \
          "the blob request answered ${answer%% *}, a redirect to $(ci_tools__redirect_target "$location"), and that store did not serve the blob (curl exit $status)"
        return
      fi
      ;;
  esac
  return 0
}

ci_tools__fetch_npm() {
  local row=$1 max_time=$3 file=$4
  local base=${CI_TOOLS_NPM_BASE:-https://registry.npmjs.org}
  local package version member tarball url report status=0
  ci_tools__read package "$row" npm_package || return 1
  ci_tools__read version "$row" version || return 1
  ci_tools__read member "$row" npm_member || return 1
  tarball=$(ci_tools__tempfile "$row-npm") || {
    printf 'this run could not make a temporary file for the package tarball\n'
    return 1
  }
  url="$base/$package/-/${package##*/}-$version.tgz"
  ci_tools_curl "$tarball" "$max_time" "$url" || status=$?
  if [ "$status" -ne 0 ]; then
    rm -f -- "$tarball"
    ci_tools__curl_report "$status" "$tarball" \
      "the package tarball request failed (curl exit $status)"
    return
  fi
  report=$(ci_tools_extract "$tarball" "$member" "$file" "$url") || status=$?
  rm -f -- "$tarball"
  if [ "$status" -ne 0 ]; then
    printf '%s\n' "$report"
    return 1
  fi
  return 0
}

ci_tools_extract() {
  local archive=$1 member=$2 destination=$3 url=$4 name reported='' status=0
  if ! : > "$destination"; then
    printf 'this run cannot write %s, so %s was never read for %s, and nothing here is a statement about the bytes that address served\n' \
      "$destination" "$url" "$member"
    return 1
  fi
  name=${url%%\?*}
  name=${name%%#*}
  case "$name" in
    *.whl | *.zip)
      reported=$(
        PYTHONDONTWRITEBYTECODE=1 python3 -c '
import shutil
import sys
import traceback
import zipfile
import zlib

archive, member, destination, absent, damaged = sys.argv[1:6]
try:
    with zipfile.ZipFile(archive) as held, held.open(member) as source, open(destination, "wb") as sink:
        shutil.copyfileobj(source, sink)
except KeyError:
    # The archive read, and it holds no member of that name.
    sys.exit(int(absent))
except (zipfile.BadZipFile, zlib.error, EOFError):
    # What the archive itself raises, which is the one group of failures that is a signal
    # about these bytes. The traceback is printed here rather than left to python3, because
    # this exit is a code the shell above chose and not one of python3 itself, and that shell
    # quotes the last line of this report all the same.
    traceback.print_exc()
    sys.exit(int(damaged))
# Every other exception is left to python3 itself, so its traceback reaches stderr and its own
# exit 1 reaches the caller: it may be the archive and it may be this run — an OSError is
# raised by the stream of a damaged member and by the destination alike — so the sentence it
# gets clears neither. This program is a single-quoted argument, so no line of it may carry an
# apostrophe.
' "$archive" "$member" "$destination" "$ci_tools__no_such_member" "$ci_tools__damaged_archive" 2>&1
      ) || status=$?
      [ "$status" -eq 0 ] || rm -f -- "$destination"
      if [ "$status" -eq "$ci_tools__no_such_member" ]; then
        printf 'the archive at %s holds no %s (python3 exit %s)\n' "$url" "$member" "$status"
        return 1
      fi
      if [ "$status" -eq "$ci_tools__damaged_archive" ]; then
        [ -z "$reported" ] || printf '%s\n' "$reported" >&2
        printf 'the archive at %s did not give up %s, and not because it holds no such member: %s. What that address served is no readable archive of the bytes this row pins, which is a signal about those bytes (python3 exit %s)\n' \
          "$url" "$member" "${reported##*$'\n'}" "$status"
        return 1
      fi
      if [ "$status" -ne 0 ]; then
        [ -z "$reported" ] || printf '%s\n' "$reported" >&2
        printf 'the archive at %s did not give up %s: %s. python3 raised that, and this helper cannot tell from it whether the archive or this run is what failed — damage reaches python3 as an OSError, a RuntimeError, a NotImplementedError or a UnicodeDecodeError, and so does a destination that filled up part way through the write — so these bytes are not cleared (python3 exit %s)\n' \
          "$url" "$member" "${reported##*$'\n'}" "$status"
        return 1
      fi
      ;;
    *)
      tar -xzOf "$archive" "$member" > "$destination" || status=$?
      if [ "$status" -ne 0 ]; then
        rm -f -- "$destination"
        printf 'the archive at %s did not give up %s (tar exit %s); what tar printed on stderr above says why\n' \
          "$url" "$member" "$status"
        return 1
      fi
      ;;
  esac
  return 0
}

ci_tools__fetch_address() {
  local row=$1 side=$2 max_time=$3 file=$4 seam=$5
  local url address member='' archive='' target=$file report status=0
  if [ "$side" = primary ]; then
    ci_tools__read url "$row" primary || return 1
  else
    ci_tools__read url "$row" second_url || return 1
    ci_tools__read member "$row" second_member || return 1
  fi
  if [ -n "$member" ]; then
    archive=$(ci_tools__tempfile "$row-archive") || {
      printf 'this run could not make a temporary file for the archive at %s\n' "$url"
      return 1
    }
    target=$archive
  fi
  address=$("$seam" "$url")
  ci_tools_curl "$target" "$max_time" "$address" || status=$?
  if [ "$status" -ne 0 ]; then
    [ -z "$archive" ] || rm -f -- "$archive"
    ci_tools__curl_report "$status" "$target" "curl exit $status"
    return
  fi
  [ -n "$member" ] || return 0
  report=$(ci_tools_extract "$archive" "$member" "$file" "$url") || status=$?
  rm -f -- "$archive"
  if [ "$status" -ne 0 ]; then
    printf '%s\n' "$report"
    return 1
  fi
  return 0
}

ci_tools__fetch_release() {
  ci_tools__fetch_address "$1" "$2" "$3" "$4" ci_tools_github_url
}

ci_tools__fetch_url() {
  ci_tools__fetch_address "$1" "$2" "$3" "$4" ci_tools__seamed_url
}

ci_tools__source_fetch() {
  local row=$1 side=$2 word=$3 __variable=$4
  case "$side/$word" in
    */github-release) printf -v "$__variable" '%s' ci_tools__fetch_release ;;
    */pypi | */pulumi-releases | */helm-releases) printf -v "$__variable" '%s' ci_tools__fetch_url ;;
    second/ghcr-mirror) printf -v "$__variable" '%s' ci_tools__fetch_ghcr ;;
    second/npm) printf -v "$__variable" '%s' ci_tools__fetch_npm ;;
    primary/*)
      ci_tools__error "$row: the manifest's primary_source is '$word', and this file reads github-release, pypi, pulumi-releases and helm-releases as a primary"
      return 1
      ;;
    *)
      ci_tools__error "$row: the manifest's second_source is '$word', and this file reads github-release, ghcr-mirror, npm, pypi, pulumi-releases and helm-releases"
      return 1
      ;;
  esac
}

ci_tools__second_source() {
  local row=$1 dest=$2 primary_word=$3 primary_report=$4
  local second source fetch max_time file report status=0
  ci_tools__read second "$row" second_source || return 1
  ci_tools__read max_time "$row" max_time || return 1
  source=$second
  ci_tools__source_fetch "$row" second "$second" fetch || return 1
  file=$(ci_tools__tempfile "$row") || {
    ci_tools__error "$row: this run could not make a temporary file to fetch into"
    return 1
  }
  report=$("$fetch" "$row" second "$max_time" "$file") || status=$?
  if [ "$status" -ne 0 ]; then
    rm -f -- "$file"
    [ -n "$report" ] || report="the fetch failed (exit $status)"
    if [ "$status" -eq "$ci_tools__write_error" ]; then
      ci_tools__error "$row: $report — refusing"
      return 1
    fi
    if [ -n "$primary_word" ]; then
      ci_tools__error "$row: no source served the bytes; $primary_word: $primary_report; $source: $report"
    else
      ci_tools__error "$row: no source served the bytes; $source: $report"
    fi
    return 1
  fi
  ci_tools__place "$row" "$file" "$dest" "$source"
}

ci_tools__primary_digest() {
  local __row=$1 __digest=$2 __of=$3 __named
  ci_tools__read __named "$__row" primary_digest || return 1
  if [ -n "$__named" ]; then
    printf -v "$__digest" '%s' "$__named"
    ci_tools__read "$__of" "$__row" primary_digest_of || return 1
    return 0
  fi
  printf -v "$__of" '%s' ''
  ci_tools__read "$__digest" "$__row" digest
}

ci_tools__primary_open() {
  local row=$1 file=$2 url=$3 word=$4
  local digest of='' member extracted report status=0
  ci_tools__read digest "$row" primary_digest || return 1
  if [ -n "$digest" ]; then
    ci_tools__read of "$row" primary_digest_of || return 1
    ci_tools__hold "$row" "$file" "$word" "$digest" "$of" || return 1
  fi
  ci_tools__read member "$row" primary_member || return 1
  [ -n "$member" ] || return 0
  extracted=$(ci_tools__tempfile "$row-member") || {
    ci_tools__error "$row: this run could not make a temporary file for the $member it must take out"
    return 1
  }
  report=$(ci_tools_extract "$file" "$member" "$extracted" "$url") || status=$?
  if [ "$status" -ne 0 ]; then
    rm -f -- "$extracted"
    ci_tools__error "$row: $word served the bytes, and $report — refusing"
    return 1
  fi
  if ! mv -f -- "$extracted" "$file"; then
    rm -f -- "$extracted"
    ci_tools__error "$row: $word served the bytes, and this run could not keep the $member it took out of them — refusing"
    return 1
  fi
  return 0
}

ci_tools__ar_fetch() (
  { set +x; } 2>/dev/null
  local row=$1 dest=$2 kind=$3 base=$4
  local max_time digest registry package version member='' url token_url token token_file='' file='' archive=''
  local answer status=0 location bytes
  ci_tools__read max_time "$row" max_time || return 1
  ci_tools__read digest "$row" digest || return 1
  case "$kind" in
    ghcr-mirror)
      ci_tools__read registry "$row" registry || return 1
      url="${base%/}/${registry#*/}/blobs/sha256:$digest"
      ;;
    npm)
      ci_tools__read package "$row" npm_package || return 1
      ci_tools__read version "$row" version || return 1
      ci_tools__read member "$row" npm_member || return 1
      url="${base%/}/$package/-/${package##*/}-$version.tgz"
      ;;
  esac
  if ! ci_tools__store_address "$url"; then
    printf 'remote address is not HTTPS\n'
    return 1
  fi
  trap 'rm -f -- "$token_file" "$file" "$archive"' EXIT
  token_file=$(ci_tools__tempfile "$row-ar-token") || { printf 'could not create token file\n'; return 1; }
  token_url=${CI_TOOLS_AR_TOKEN_URL:-http://metadata.google.internal/computeMetadata/v1/instance/service-accounts/default/token}
  if ! curl -q -fsS --max-time "$max_time" -H 'Metadata-Flavor: Google' -o "$token_file" "$token_url" 2>/dev/null; then
    printf 'metadata token request failed\n'
    return 1
  fi
  token=$(PYTHONDONTWRITEBYTECODE=1 python3 -c '
import json, sys
try:
    with open(sys.argv[1]) as f:
        token = json.load(f)["access_token"]
    if not isinstance(token, str) or not token or any(ord(c) < 33 or ord(c) == 127 for c in token):
        raise ValueError()
    print(token)
except (OSError, ValueError, KeyError, TypeError):
    sys.exit(1)
' "$token_file" 2>/dev/null) || { printf 'metadata returned no usable token\n'; return 1; }
  file=$(ci_tools__tempfile "$row-ar") || { printf 'could not create download file\n'; return 1; }
  if [ -n "$member" ]; then
    archive=$(ci_tools__tempfile "$row-ar-archive") || { printf 'could not create archive file\n'; return 1; }
  fi
  local target=${archive:-$file}
  answer=$(printf 'Authorization: Bearer %s' "$token" |
    curl -q -fsS --max-time "$max_time" -o "$target" \
      -w '%{http_code} %{redirect_url}' -H @- "$url" 2>/dev/null) || status=$?
  if [ "$status" -ne 0 ]; then
    printf 'remote request failed (HTTP %s, curl exit %s)\n' "${answer%% *}" "$status"
    return 1
  fi
  case "$answer" in
    3*)
      location=${answer#* }
      if ! ci_tools__store_address "$location" || [[ "$location" == *"$token"* || "$location" == *$'\n'* || "$location" == *$'\r'* ]]; then
        printf 'remote redirect has no permitted address\n'
        return 1
      fi
      location=${location//\\/\\\\}
      location=${location//\"/\\\"}
      if ! printf 'url = "%s"\n' "$location" | curl -q -fsSL --retry 7 --retry-all-errors --retry-max-time 60 --max-time "$max_time" \
        --proto "$(ci_tools__store_proto)" --proto-redir "$(ci_tools__store_proto)" \
        -o "$target" -K - 2>/dev/null; then
        printf 'remote redirect download failed\n'
        return 1
      fi
      ;;
  esac
  bytes=$(wc -c < "$target") || { printf 'could not count downloaded bytes\n'; return 1; }
  bytes=${bytes//[[:space:]]/}
  if [ -n "$member" ]; then
    if ! ci_tools_extract "$archive" "$member" "$file" "$url" >/dev/null 2>&1; then
      printf 'remote archive did not yield the pinned member\n'
      return 1
    fi
  fi
  if ! ci_tools__verify_as "$row" "$file" ar-remote "$digest" '' >/dev/null 2>&1; then
    printf 'remote bytes failed digest verification\n'
    return 1
  fi
  if ! mv -f -- "$file" "$dest"; then
    printf 'could not place the remote bytes\n'
    return 1
  fi
  printf 'ci-tools: %s: ar-remote served %s bytes\n' "$row" "$bytes"
)

ci_tools_fetch() {
  if [ "$#" -ne 2 ]; then
    ci_tools__error "ci_tools_fetch takes a row and a destination, and this call gave $#"
    return 1
  fi
  local row=$1 dest=$2 primary word fetch max_time file report status=0
  if [ -n "${CI_TOOLS_AR_GHCR:-}${CI_TOOLS_AR_NPM:-}" ]; then
    local second ar_base=''
    ci_tools__read second "$row" second_source || return 1
    case "$second" in
      ghcr-mirror) ar_base=${CI_TOOLS_AR_GHCR:-} ;;
      npm) ar_base=${CI_TOOLS_AR_NPM:-} ;;
    esac
    if [ -n "$ar_base" ]; then
      if report=$(ci_tools__ar_fetch "$row" "$dest" "$second" "$ar_base"); then
        printf '%s\n' "$report"
        return 0
      fi
      printf 'ci-tools: %s: ar-remote %s; fell back to the row sources\n' "$row" "$report"
    fi
  fi
  ci_tools__read primary "$row" primary || return 1
  if [ -z "$primary" ]; then
    ci_tools__second_source "$row" "$dest" '' ''
    return
  fi
  ci_tools__read word "$row" primary_source || return 1
  ci_tools__read max_time "$row" max_time || return 1
  ci_tools__source_fetch "$row" primary "$word" fetch || return 1
  file=$(ci_tools__tempfile "$row") || {
    ci_tools__error "$row: this run could not make a temporary file to fetch into"
    return 1
  }
  report=$("$fetch" "$row" primary "$max_time" "$file") || status=$?
  if [ "$status" -eq 0 ]; then
    if ! ci_tools__primary_open "$row" "$file" "$primary" "$word"; then
      rm -f -- "$file"
      return 1
    fi
    ci_tools__place "$row" "$file" "$dest" "$word"
    return
  fi
  rm -f -- "$file"
  [ -n "$report" ] || report="the fetch failed (exit $status)"
  if [ "$status" -eq "$ci_tools__write_error" ]; then
    ci_tools__error "$row: $report — refusing"
    return 1
  fi
  printf 'ci-tools: %s: %s did not serve the bytes (%s); trying the second source\n' \
    "$row" "$word" "$report"
  ci_tools__second_source "$row" "$dest" "$word" "$report"
}

ci_tools_fetch_primary() {
  if [ "$#" -ne 2 ]; then
    ci_tools__error "ci_tools_fetch_primary takes a row and a destination, and this call gave $#"
    return 1
  fi
  local row=$1 dest=$2 primary word fetch max_time digest of file report status=0
  ci_tools__read primary "$row" primary || return 1
  if [ -z "$primary" ]; then
    ci_tools__error "$row: a third party fetches this row's primary bytes, so this file has no primary URL to read them from — refusing"
    return 1
  fi
  ci_tools__read word "$row" primary_source || return 1
  ci_tools__read max_time "$row" max_time || return 1
  ci_tools__source_fetch "$row" primary "$word" fetch || return 1
  ci_tools__primary_digest "$row" digest of || return 1
  file=$(ci_tools__tempfile "$row") || {
    ci_tools__error "$row: this run could not make a temporary file to fetch into"
    return 1
  }
  report=$("$fetch" "$row" primary "$max_time" "$file") || status=$?
  if [ "$status" -ne 0 ]; then
    rm -f -- "$file"
    [ -n "$report" ] || report="the fetch failed (exit $status)"
    if [ "$status" -eq "$ci_tools__write_error" ]; then
      ci_tools__error "$row: $report — refusing"
      return 1
    fi
    ci_tools__error "$row: $word did not serve the bytes ($report) — refusing"
    return 1
  fi
  ci_tools__place "$row" "$file" "$dest" "$word" "$digest" "$of"
}

ci_tools_fetch_fallback() {
  if [ "$#" -ne 2 ]; then
    ci_tools__error "ci_tools_fetch_fallback takes a row and a destination, and this call gave $#"
    return 1
  fi
  ci_tools__second_source "$1" "$2" '' ''
}
