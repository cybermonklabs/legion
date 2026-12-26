#!/usr/bin/env bash
# Build the pinned cedar-spec twice and compare what its lemmas say and what they rest on.
#
#   unpatched  the pinned revision as it is, on 4.36.0, the toolchain cedar-spec itself pins
#   patched    the pinned revision with upstream.patch, on 4.37.0, Perennial's toolchain
#
# Exit 0: the only differences are the lines of axiom-equality-expected.txt.
# Exit 1: another difference. Exit 2: unknown, because a side did not build, a readout is
# incomplete, or a control did not fire.
#
# It builds two copies of cedar-spec, so run it on a build Job, with elan on PATH.
set -uo pipefail

here=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)
work=${1:?usage: axiom-equality-control.sh WORKDIR}
mkdir -p "$work"

rev=031ba9512ee863f709a3497b19133da7186c64ab
unknown() { echo "UNKNOWN: $*" >&2; exit 2; }

theorems=(
  Cedar.Thm.isAuthorized_eq_for_sound_policy_slice
  Cedar.Thm.is_sound_policy_slice_def_equiv
  Cedar.Thm.action_scope_false_then_policy_false
  Cedar.Thm.resource_scope_false_then_policy_false
  Cedar.Thm.satisfiedPolicies_eq_for_sound_policy_slice
  Cedar.Thm.errorPolicies_eq_for_sound_policy_slice
  Cedar.Thm.asEntityUID_of_uid
)

side() { # label toolchain patch(yes|no)
  local label=$1 toolchain=$2 patch=$3
  local p=$work/$label
  mkdir -p "$p/Readout"
  printf '%s\n' "$toolchain" >"$p/lean-toolchain"
  cat >"$p/lakefile.toml" <<TOML
name = "readout"

[[require]]
name = "Cedar"
git = "https://github.com/cedar-policy/cedar-spec"
rev = "$rev"
subDir = "cedar-lean"

[[lean_lib]]
name = "Readout"
globs = ["Readout.Axioms"]
TOML
  {
    printf 'module\n\npublic import Cedar.Thm.PolicySlice\npublic import Cedar.Thm.Authorization.Authorizer\n\n'
    printf '#check @%s\n' "${theorems[@]}"
    printf '#print axioms %s\n' "${theorems[@]}"
  } >"$p/Readout/Axioms.lean"
  (cd "$p" && lake update) >"$work/$label-update.log" 2>&1 || unknown "$label: lake update failed"
  if [[ $patch == yes ]]; then
    bash "$here/apply-upstream-patch.sh" "$p/.lake/packages/Cedar/cedar-lean" \
      >"$work/$label-patch.log" 2>&1 || unknown "$label: the patch did not apply"
  fi
  (cd "$p" && lake build Readout.Axioms) >"$work/$label-build.log" 2>&1 || unknown "$label: build failed"
  # A statement spans lines, so keep everything from the first readout line to the end.
  sed -n '/Readout\/Axioms\.lean:/,$p' "$work/$label-build.log" |
    sed -e 's#^info: Readout/Axioms\.lean:[0-9]*:[0-9]*: ##' -e '/^Build completed/d' >"$work/$label.txt"
  local n
  n=$(grep -c 'depends on axioms' "$work/$label.txt")
  [[ $n == "${#theorems[@]}" ]] || unknown "$label: $n axiom readouts, want ${#theorems[@]}"
  # The last line of a statement: absent when the readout is truncated.
  grep -qF 'isAuthorized req entities slice = Cedar.Spec.isAuthorized req entities policies' "$work/$label.txt" ||
    unknown "$label: the readout does not hold whole statements"
}

side unpatched leanprover/lean4:v4.36.0 no
side patched leanprover/lean4:v4.37.0 yes

cat >>"$work/patched/Readout/Axioms.lean" <<'LEAN'

axiom plantedControl : True
theorem plantedUser : True := plantedControl
#print axioms plantedUser
LEAN
(cd "$work/patched" && lake build Readout.Axioms) >"$work/planted.log" 2>&1
# The module system renames a theorem that is not public, so match the readout's tail.
grep -qF "plantedUser' depends on axioms: [plantedControl]" "$work/planted.log" ||
  unknown "the readout did not show a planted axiom"

diff "$work/unpatched.txt" "$work/patched.txt" >"$work/compare.diff"
[[ $? -le 1 ]] || unknown "diff failed"
grep '^[<>]' "$work/compare.diff" >"$work/differences.txt"
if diff "$here/axiom-equality-expected.txt" "$work/differences.txt"; then
  echo "statements and axioms agree, but for the recorded difference:"
  cat "$work/differences.txt"
  exit 0
fi
echo "a difference that axiom-equality-expected.txt does not record" >&2
exit 1
