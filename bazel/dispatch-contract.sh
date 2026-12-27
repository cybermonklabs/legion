#!/usr/bin/env bash
set -euo pipefail

mode=$1
go=$(readlink -f "$2")
generator=$(readlink -f "$3")
archive=$4
proxy=$5
output=$PWD/$6
state=$7
revision=$8
migrations=$9
shift 9
mkdir -p "$output"
if [ "$mode" = base ]; then
  read -r kind < "$state"
  read -r revision < "$revision" || true
  case $kind in
    base) ;;
    none | unset)
      if [ "$archive" != - ] || [ "$proxy" != - ] || [ -n "$revision" ]; then
        echo "dispatch-contract: $kind base holds source, dependencies or a revision" >&2
        exit 1
      fi
      printf '%s\n' "$kind" > "$output/state"
      printf '\n' > "$output/revision"
      exit 0
      ;;
    *) echo "dispatch-contract: unknown base state $kind" >&2; exit 1 ;;
  esac
elif [ "$mode" != release ]; then
  echo "dispatch-contract: mode must be base or release, not $mode" >&2
  exit 2
fi
if [[ ! $revision =~ ^([0-9a-f]{40}|[0-9a-f]{64})$ ]] || [ "$archive" = - ] || [ "$proxy" = - ]; then
  echo "dispatch-contract: historical summary needs an exact revision, its source archive and module proxy" >&2
  exit 1
fi
archive=$(readlink -f "$archive")
proxy=$(readlink -f "$proxy")
if [ "$mode" = base ]; then migrations=$(readlink -f "$migrations"); fi
work=$(mktemp -d "$PWD/dispatch-contract.XXXXXX")
trap 'chmod -R u+w -- "$work" 2>/dev/null; rm -rf -- "$work"' EXIT
if [ "$mode" = base ]; then
  tar -tf "$archive" | sed 's,^\./,,' > "$work/base-files"
  if [ ! -s "$migrations" ]; then
    echo "dispatch-contract: the head's list of migrations is empty" >&2
    exit 1
  fi
  grep -Fxv -f "$work/base-files" "$migrations" > "$work/added" || [ "$?" -eq 1 ]
  if [ ! -s "$work/added" ]; then
    printf 'unchanged\n' > "$output/state"
    printf '%s\n' "$revision" > "$output/revision"
    echo "dispatch-contract: the change adds no migration, so nothing reads the base's summary"
    exit 0
  fi
fi
mkdir -p "$work/root" "$work/home" "$work/tmp" "$work/bin"
tar -xf "$archive" -C "$work/root"
ln -s "$go" "$work/bin/go"
export PATH="$work/bin:/usr/bin:/bin" HOME="$work/home" TMPDIR="$work/tmp"
export GOROOT="${go%/bin/go}" GOTOOLCHAIN=local GOWORK=off CGO_ENABLED=0 GOENV=off
export GOPROXY="file://$proxy" GOSUMDB=off GONOSUMDB= GONOPROXY= GOPRIVATE= GOINSECURE=
export GOMEMLIMIT=6GiB
export GOMODCACHE="$work/modcache" GOCACHE="$work/cache" GOPATH="$work/path" GOFLAGS=-modcacherw
role=previous-release
if [ "$mode" = base ]; then role=base; fi
"$generator" --summarize --source-root "$work/root" --revision "$revision" \
  --summary-out "$output/summary.json" --coverage-out "$output/coverage.json" \
  --binding-out "$output/binding.json" --comparison-role "$role" \
  --goos linux --goarch amd64 "$@"
printf '%s\n' "$mode" > "$output/state"
printf '%s\n' "$revision" > "$output/revision"
