# shellcheck shell=bash
# shellcheck disable=SC2016,SC2034,SC2154 # the world, its names, its helpers and the output and status a run sets are the test's; each single-quoted $name is a jq variable, not the shell's
# operator-token-minters/test-rows-run-3.sh: the rows of operator-token-minters.test.sh on the run
# as a whole: no part of the check can vanish from a run, and a role file it cannot read stops it.
# Sourced by the test after its world and helpers; its header says what the fakes model. The rows:
#
#   (sc) no part can vanish from a run: a copy with any one part emptied (each step file, library
#        and jq file) prints "UNKNOWN run" naming it and exits 2 before any step runs; past that
#        guard (a copy without it), the step census names each step file emptied, "ran and reported
#        nothing", and one that never ran, and the run does not exit 0; a clean run's --report lists
#        each step file reported but live: audited clusters, quiet without its flag; control: a copy
#        without the guard and the census exits 0 with step-admin-tag.sh emptied;
#   (rl) a role file the permission check cannot read stops the run with an UNKNOWN naming the role.

# --- (sc) No part of the check can vanish from a run that exits 0. An empty file sources as a
# clean no-op under set -e, and an empty jq program is `.`: at 042cb479c40 an emptied
# step-admin-tag.sh, step-code-rbac.sh, step-gke-iam.sh, step-live-iam.sh, step-permission-names.sh,
# step-workload-identity.sh, step-audited-clusters.sh, node-escape.sh or become-rights.jq each left
# (a)'s world at exit 0, measured. The guard refuses an empty part before any step runs; the census
# names a step file that ran and reported nothing, or never ran. check_parts is every part the
# guard holds, and step_files the step files in the order the check runs them (its STEP_FILES). ---
readonly check_parts=(output.sh rights.sh principals.sh checks.sh broker-uid.sh reviews.sh admission-backends.sh broker-fence.sh
  iam-analysis.sh node-escape.sh step-permission-names.sh step-code-secrets.sh step-code-rbac.sh step-clusters.sh step-code-iam.sh
  step-gke-iam.sh step-rbac.sh step-workload-identity.sh step-audited-clusters.sh step-live-iam.sh step-admin-tag.sh analysis.jq
  become-rights.jq broker-fence.jq broker-fence.json code-iam.jq code-rbac.jq custom.jq custom-rights.jq fleet.jq guard-rights.jq
  binding-rights.jq rec.jq review-answer.jq review-request.jq webhook-backends.jq)
readonly step_files=(step-permission-names.sh step-code-secrets.sh step-code-rbac.sh step-clusters.sh step-code-iam.sh step-gke-iam.sh
  step-rbac.sh step-workload-identity.sh step-audited-clusters.sh step-live-iam.sh step-admin-tag.sh)
empty_part_row() {
  local script report="$temporary_dir/sc-$1.json"
  base_world
  script="$(script_copy "sc-$1")"
  : >"$(dirname "$script")/operator-token-minters/$1"
  run_script="$script" run --report "$report"
  want_status 2 "a copy whose $1 is empty"
  want_text "UNKNOWN run: the parts $1 of " "a copy whose $1 is empty"
  want_text "cannot be read or are empty, so no step runs" "a copy whose $1 is empty"
  [ "$(count_prefix 'PASS ')" -eq 0 ] || fail "a copy whose $1 is empty ran a step"
  jq -e --arg p "$1" --argjson steps "${#step_files[@]}" '.findings == [] and any(.unknown[]; .step == "run" and (.reason | contains($p)))
    and (.steps | length) == $steps and all(.steps[]; .state == "not run")' "$report" >/dev/null 2>&1 ||
    fail "a copy whose $1 is empty: the report does not hold the UNKNOWN run and every step not run: $(cat "$report" 2>&1)"
}
# census_row ITEM: a copy without the empty-part guard, with the step file ITEM emptied, or (never-ran)
# with step-admin-tag.sh's line taken out, or (census-off) without the census too and
# step-admin-tag.sh emptied.
census_row() {
  local script lib target="$1"
  base_world
  script="$(script_copy "census-$1")"
  lib="$(dirname "$script")/operator-token-minters"
  plant "$script" '[ -r "$LIB/$part" ] && [ -s "$LIB/$part" ] ||' '[ -r "$LIB/$part" ] ||'
  case "$1" in
    never-ran)
      target="step-admin-tag.sh"
      plant "$script" '. "$LIB/step-admin-tag.sh"' ':'
      plant "$script" 'census_end step-admin-tag.sh' ':'
      ;;
    census-off)
      target="step-admin-tag.sh"
      : >"$lib/$target"
      plant "$lib/output.sh" 'census_end() {' 'census_end() { return 0;'
      plant "$lib/output.sh" 'census_close() {' 'census_close() { return 0;'
      ;;
    *) : >"$lib/$1" ;;
  esac
  run_script="$script" run
  case "$1" in
    census-off)
      want_status 0 "a copy without the guard and the census, step-admin-tag.sh emptied"
      [ "$(count_prefix 'UNKNOWN ')" -eq 0 ] || fail "a copy without the guard and the census read UNKNOWN"
      ;;
    never-ran)
      [ "$status" -ne 0 ] || fail "a copy that never runs step-admin-tag.sh exited 0"
      want_line "UNKNOWN run: the step file step-admin-tag.sh never ran, so what it checks is unread" "a copy that never runs step-admin-tag.sh"
      ;;
    *)
      [ "$status" -ne 0 ] || fail "a copy whose $target is empty exited 0"
      want_line "UNKNOWN run: the step file $target ran and reported nothing, no PASS, FINDING, UNKNOWN or credit, and gave no reason, so what it checks is unread" \
        "a copy whose $target is empty"
      ;;
  esac
}
if row sc; then
  each empty_part_row "${check_parts[@]}"
  passed "(sc) a copy with any one of its ${#check_parts[@]} parts empty prints UNKNOWN run naming it, runs no step, reports each step not run, and exits 2"
  each census_row "${step_files[@]}" never-ran census-off
  passed "(sc) past the guard, the census names each of the ${#step_files[@]} step files emptied, and one that never ran, and the run does not exit 0; a copy without the census exits 0"
  base_world
  run --report "$temporary_dir/sc-clean.json"
  want_status 0 "a clean run's step census"
  jq -e '[.steps[] | "\(.step)=\(.state)"] == ([$ARGS.positional[] | if . == "step-audited-clusters.sh" then "\(.)=quiet: no --audited-cluster: the step does not run" else "\(.)=reported" end])' \
    "$temporary_dir/sc-clean.json" --args "${step_files[@]}" >/dev/null ||
    fail "a clean run's --report does not list each step file reported: $(jq -c .steps "$temporary_dir/sc-clean.json")"
  passed "(sc) a clean run's --report lists each step file reported, and live: audited clusters quiet without its flag"
fi

# --- (rl) A role file the permission check cannot read stops the run with an UNKNOWN naming the
# role, never a quiet stop or a role read as listing nothing: a copy whose role_listed reads a file
# that is not there. ---
if row rl; then
  base_world
  copy="$(script_copy role-unread)"
  plant "$(dirname "$copy")/operator-token-minters/checks.sh" 'ROLE_LISTED["$ROLE_FILE $permission"]=1; done <"$ROLE_FILE"; }' \
    'ROLE_LISTED["$ROLE_FILE $permission"]=1; done <"$ROLE_FILE.gone"; }'
  run_script="$copy" run
  want_status 2 "a role file that cannot be read"
  want_text "UNKNOWN run: the permissions file of role roles_container.admin (role_perms) could not be read" "a role file that cannot be read"
  want_text "UNKNOWN run: the run stopped before its end (exit 2)" "a role file that cannot be read"
  passed "(rl) a role file that cannot be read stops the run with an UNKNOWN naming the role"
fi
