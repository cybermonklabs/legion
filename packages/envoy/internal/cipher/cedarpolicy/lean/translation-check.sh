#!/usr/bin/env bash
# Check that the theorems about the Go are about the Go in translation.lock.
#
# Three questions, in order, because a later answer means nothing without the earlier one:
#   1. is the Go source the digests of translation.lock name?
#   2. do the generators at those pins write the generated Lean the digests name?
#   3. does `proofgen` still write exactly the number of `sorry` declarations recorded?
# A theorem over the generated module is a theorem about whatever the generator read, so without
# (1) and (2) the claims are about an unknown program.
#
# It runs the generators, so run it on a build Job. It needs: the module's source at $MODULE, the
# cedar-go source at $CEDARGO, goose and proofgen on PATH, and a writable $WORK.
#
# Exit 0: every digest and count matches. Exit 1: one differs, and it is named.
# Exit 2: unknown — an input is missing, or a generator failed.
set -uo pipefail

here=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)
lock=$here/translation.lock
work=${WORK:?set WORK to a writable directory}
module=${MODULE:?set MODULE to the envoy module directory}
cedargo=${CEDARGO:?set CEDARGO to the cedar-go module directory}
commit=${COMMIT:-$(sed -n 's/^commit = "\(.*\)"$/\1/p' "$lock")}

unknown() { echo "UNKNOWN: $*" >&2; exit 2; }
differs() { echo "DIFFERS: $*" >&2; echo differs >>"$work/verdict"; }
mkdir -p "$work"
: >"$work/verdict"

command -v goose >/dev/null || unknown "goose is not on PATH"
command -v proofgen >/dev/null || unknown "proofgen is not on PATH"
[[ -f $lock ]] || unknown "no translation.lock beside this script"

# A digest table of the lock: every `"path" = "sha"` line of the section named by $1.
section() {
  awk -v want="[$1]" '$0 == want {inside = 1; next} /^\[/ {inside = 0} inside' "$lock" |
    sed -n 's/^"\(.*\)" = "\(.*\)"$/\2  \1/p'
}
# A table that names no file would let every comparison below pass over nothing.
rows() { local n; n=$(section "$1" | wc -l); [[ $n -gt 0 ]] || unknown "translation.lock has no [$1] rows"; echo "$n"; }

echo "== the Go source: $(rows source.sha256) files"
pkg=$(sed -n 's/^package = "\(.*\)"$/\1/p' "$lock")
while read -r want path; do
  file=$module/${pkg#packages/envoy/}/$path
  [[ -f $file ]] || { differs "$path is missing from the module"; continue; }
  got=$(sha256sum "$file" | cut -d' ' -f1)
  [[ $got == "$want" ]] || differs "$path: recorded $want, found $got"
done < <(section source.sha256)

echo "== the generators"
for name in perennial go lean; do
  printf '%s = %s\n' "$name" "$(sed -n "s/^$name = \"\(.*\)\"$/\1/p" "$lock")"
done

echo "== what they write: $(rows generated.sha256) files"
out=$work/out
rm -rf "$out" && mkdir -p "$out/Envoy/Code" "$out/Envoy/GeneratedProof" \
  "$out/Perennial/Code" "$out/Perennial/GeneratedProof" "$out/cfg/github_com/cedar_policy/cedar_go/x/exp" \
  "$out/cfgenvoy/github_com/sjawhar/envoy/internal/cipher"
{
  echo 'translate = ["!*"]'; echo 'translate_types = true'; echo 'imports = ["!*"]'
} >"$out/cfg/github_com/cedar_policy/cedar_go/types.toml"
{
  echo 'translate = ["!*"]'; echo 'translate_types = true'
  echo 'imports = ["github.com/cedar-policy/cedar-go/types"]'
} >"$out/cfg/github_com/cedar_policy/cedar_go/x/exp/ast.toml"
{
  echo 'translate = ["scopeCanMatch"]'; echo 'translate_types = true'
  echo 'imports = ["github.com/cedar-policy/cedar-go/types", "github.com/cedar-policy/cedar-go/x/exp/ast"]'
} >"$out/cfgenvoy/github_com/sjawhar/envoy/internal/cipher/cedarpolicy.toml"

for tool in goose proofgen; do
  dir=Code; [[ $tool == proofgen ]] && dir=GeneratedProof
  (cd "$cedargo" && GOTOOLCHAIN=local GOFLAGS= GOWORK=off GOOS=linux GOARCH=amd64 CGO_ENABLED=0 \
    "$tool" -out "$out/Perennial/$dir" -configdir "$out/cfg" -dir "$cedargo" ./types ./x/exp/ast) \
    >>"$work/generate.log" 2>&1 || unknown "$tool failed on cedar-go; see $work/generate.log"
  (cd "$module" && GOTOOLCHAIN=local GOFLAGS= GOWORK=off GOOS=linux GOARCH=amd64 CGO_ENABLED=0 \
    "$tool" -out "$out/Envoy/$dir" -configdir "$out/cfgenvoy" -dir "$module" \
    -lean-root github.com/sjawhar/envoy=Envoy ./internal/cipher/cedarpolicy) \
    >>"$work/generate.log" 2>&1 || unknown "$tool failed on the module; see $work/generate.log"
done

while read -r want path; do
  [[ -f $out/$path ]] || { differs "$path was not written"; continue; }
  got=$(sha256sum "$out/$path" | cut -d' ' -f1)
  [[ $got == "$want" ]] || differs "$path: recorded $want, found $got"
done < <(section generated.sha256)

echo "== the sorry declarations proofgen writes"
[[ $(sed -n '/^\[generated.sorry_declarations\]$/,$p' "$lock" | sed -n 's/^"\(.*\)" = \(.*\)$/\2/p' | wc -l) -gt 0 ]] ||
  unknown "translation.lock records no sorry counts"
while read -r want path; do
  [[ -f $out/$path ]] || { differs "$path was not written"; continue; }
  got=$(grep -c 'sorry' "$out/$path")
  [[ $got == "$want" ]] || differs "$path: recorded $want sorry declarations, found $got"
done < <(sed -n '/^\[generated.sorry_declarations\]$/,$p' "$lock" | sed -n 's/^"\(.*\)" = \(.*\)$/\2  \1/p')

if [[ -s $work/verdict ]]; then
  echo "the translation is not the one translation.lock records" >&2
  exit 1
fi
echo "the Go source, the generated Lean and the sorry counts are the ones translation.lock records"
