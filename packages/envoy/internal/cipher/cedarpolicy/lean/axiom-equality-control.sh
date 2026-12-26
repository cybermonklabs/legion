#!/usr/bin/env bash
# Show that upstream.patch changes no statement, no definition and no assumption of cedar-spec.
#
# A hash of a term compares only within one toolchain, so the comparison has two steps:
#   original  the pinned revision as it is, on cedar-spec's own toolchain and batteries
#   patched   the same, with upstream.patch: isolates the patch. Every constant is compared.
#   project   patched, on this project's toolchain and batteries: isolates the move. The printed
#             statement and the axioms of each theorem below are compared with `original`.
#
# Exit 0: the only differences are the recorded ones. Exit 1: another difference.
# Exit 2: unknown, because a side did not build, a readout is incomplete or a control did not fire.
#
# It builds cedar-spec four times, so run it on a build Job, with elan on PATH.
set -uo pipefail

here=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)
work=${1:?usage: axiom-equality-control.sh WORKDIR}
mkdir -p "$work"

rev=031ba9512ee863f709a3497b19133da7186c64ab
upstream_toolchain=leanprover/lean4:v4.36.0
project_toolchain=leanprover/lean4:v4.37.0
project_batteries=18769424d1fbdc9c879be31a1c59d2f3aa5622b1
unknown() { echo "UNKNOWN: $*" >&2; exit 2; }

# What CipherProof/Proof/Slice.lean applies, what that rests on, and each patched theorem that has a
# public name. `original` against `patched` covers the private one.
theorems=(
  Cedar.Thm.isAuthorized_eq_for_sound_policy_slice
  Cedar.Thm.is_sound_policy_slice_def_equiv
  Cedar.Thm.action_scope_false_then_policy_false
  Cedar.Thm.resource_scope_false_then_policy_false
  Cedar.Thm.satisfiedPolicies_eq_for_sound_policy_slice
  Cedar.Thm.errorPolicies_eq_for_sound_policy_slice
  Cedar.Thm.asEntityUID_of_uid
  "Int64.ofInt?_some_toInt"
  Cedar.Data.Set.empty_iff_not_exists
)

project() { # label toolchain batteries-revision-or-empty patch(yes|no)
  local label=$1 toolchain=$2 batteries=$3 patch=$4
  local p=$work/$label
  mkdir -p "$p"
  printf '%s\n' "$toolchain" >"$p/lean-toolchain"
  {
    printf 'name = "readout"\n'
    if [[ -n $batteries ]]; then
      printf '\n[[require]]\nname = "batteries"\ngit = "https://github.com/leanprover-community/batteries"\nrev = "%s"\n' "$batteries"
    fi
    printf '\n[[require]]\nname = "Cedar"\ngit = "https://github.com/cedar-policy/cedar-spec"\nrev = "%s"\nsubDir = "cedar-lean"\n' "$rev"
  } >"$p/lakefile.toml"
  (cd "$p" && lake update) >"$work/$label-update.log" 2>&1 || unknown "$label: lake update failed"
  if [[ $patch == yes ]]; then
    bash "$here/apply-upstream-patch.sh" "$p/.lake/packages/Cedar/cedar-lean" \
      >"$work/$label-patch.log" 2>&1 || unknown "$label: the patch did not apply"
  fi
  (cd "$p" && lake build Cedar.Thm.PolicySlice) >"$work/$label-build.log" 2>&1 || unknown "$label: build failed"
}

constants() { # label import: every constant of cedar-spec that the import reaches
  local label=$1 import=$2
  sed "s/^import Cedar\.Thm\.PolicySlice$/import $import/" "$here/EnvReadout.lean" >"$work/$label/EnvReadout.lean"
  (cd "$work/$label" && READOUT_FILE="$work/$label-$import.constants" lake env lean EnvReadout.lean) \
    >"$work/$label-$import.log" 2>&1 || unknown "$label: the constants of $import were not read"
  [[ -s $work/$label-$import.constants ]] || unknown "$label: $import declares no constant"
}

statements() { # label
  local label=$1 n
  {
    printf 'import Cedar.Thm.PolicySlice\n\n'
    printf '#check @%s\n' "${theorems[@]}"
    printf '#print axioms %s\n' "${theorems[@]}"
  } >"$work/$label/Statements.lean"
  # Read first, filter second: a pipe would report grep's exit code and hide lean's. lake prints a
  # warning naming the checkout path when the patch is applied, which is noise about where the run
  # happened rather than about what the statements say.
  (cd "$work/$label" && lake env lean Statements.lean) >"$work/$label.raw" 2>&1 ||
    unknown "$label: lean exited non-zero reading the statements"
  grep -v -e '^warning: Cedar: repository has local changes:' \
          -e '^  .*/\.lake/packages/Cedar$' "$work/$label.raw" >"$work/$label.statements"
  [[ -s $work/$label.statements ]] || unknown "$label: the statements were not read"
  n=$(grep -cE "depends on axioms|does not depend on any axioms" "$work/$label.statements")
  [[ $n == "${#theorems[@]}" ]] || unknown "$label: $n axiom readouts, want ${#theorems[@]}"
  # The last line of a statement: absent when the readout is truncated.
  grep -qF 'isAuthorized req entities slice = Cedar.Spec.isAuthorized req entities policies' \
    "$work/$label.statements" || unknown "$label: the readout does not hold whole statements"
}

differences() { # left right out
  diff "$1" "$2" >"$3.diff"
  [[ $? -le 1 ]] || unknown "diff failed"
  sed -n '/^[<>]/p' "$3.diff" >"$3"
}

project original "$upstream_toolchain" "" no
project patched "$upstream_toolchain" "" yes
project project "$project_toolchain" "$project_batteries" yes

for label in original patched; do constants "$label" Cedar.Thm.PolicySlice; done
for label in original project; do statements "$label"; done

# Three faults, one of each kind, in a copy of `patched`. The readout must show all three.
cp -a "$work/patched" "$work/faulty"
python3 - "$work/faulty/.lake/packages/Cedar/cedar-lean/Cedar" <<'PY' || unknown "a control was not planted"
import sys
root = sys.argv[1]
def edit(path, old, new):
    text = open(f"{root}/{path}").read()
    assert text.count(old) == 1, (path, old, text.count(old))
    open(f"{root}/{path}", "w").write(text.replace(old, new, 1))
edit("Spec/Authorizer.lean",
     "(evaluate policy.toExpr req entities) = .ok true", "(evaluate policy.toExpr req entities) ≠ .ok false")
edit("Data/Int64.lean",
     "(h : ofInt? n = some i) : i.toInt = n := by\n",
     "(h : ofInt? n = some i) (_planted : True) : i.toInt = n := by\n")
edit("Data/Int64.lean",
     "public theorem toInt_nonneg_of_ge_zero {v : Int64} (h : v ≥ 0) : v.toInt ≥ 0 := by\n",
     "axiom plantedAxiom : True\n\n"
     "public theorem toInt_nonneg_of_ge_zero {v : Int64} (h : v ≥ 0) : v.toInt ≥ 0 := by\n"
     "  have _planted := plantedAxiom\n")
PY
(cd "$work/faulty" && lake build Cedar.Spec) >"$work/faulty-build.log" 2>&1 || unknown "faulty: build failed"
for label in patched faulty; do constants "$label" Cedar.Spec; done
differences "$work/patched-Cedar.Spec.constants" "$work/faulty-Cedar.Spec.constants" "$work/faulty.differences"
grep -q '^> def Cedar.Spec.satisfied ' "$work/faulty.differences" || unknown "a changed definition did not show"
grep -q '^> theorem Int64.ofInt?_some_toInt ' "$work/faulty.differences" || unknown "a changed statement did not show"
grep -q '^> theorem Int64.toInt_nonneg_of_ge_zero .*plantedAxiom' "$work/faulty.differences" ||
  unknown "a new assumption did not show"

differences "$work/original-Cedar.Thm.PolicySlice.constants" "$work/patched-Cedar.Thm.PolicySlice.constants" "$work/patch.differences"
differences "$work/original.statements" "$work/project.statements" "$work/move.differences"
{
  echo "# the patch, on one toolchain: every constant"
  cat "$work/patch.differences"
  echo "# the move to this project's toolchain and batteries: the statements"
  cat "$work/move.differences"
} >"$work/differences.txt"
printf 'compared %s constants and %s theorems\n' \
  "$(wc -l <"$work/original-Cedar.Thm.PolicySlice.constants")" "${#theorems[@]}"
grep -v '^#' "$here/axiom-equality-expected.txt" >"$work/expected.txt"
grep -v '^#' "$work/differences.txt" >"$work/found.txt"
if diff "$work/expected.txt" "$work/found.txt"; then
  echo "the only differences are the recorded ones"
  exit 0
fi
echo "a difference that axiom-equality-expected.txt does not record" >&2
exit 1
