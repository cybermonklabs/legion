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
shift 8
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
work=$(mktemp -d "$PWD/dispatch-contract.XXXXXX")
trap 'chmod -R u+w -- "$work" 2>/dev/null; rm -rf -- "$work"' EXIT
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
