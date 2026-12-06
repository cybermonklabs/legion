#!/usr/bin/env bash
# Sourced by ci-replacement.test.sh, using its scope/records/record_dir/facts helpers.
# SYNTHETIC SELECTOR INPUTS ONLY. Nothing here is a writer/capture/recovery proof. The unchanged
# ff7f93d6 writer positives still run and fail separately until the real producer head arrives.
# The selector, base resolver, git fetch/deepening and shared workflow evaluator are real. Only
# GitHub answers and classification are the existing harness stand-ins. No second evaluator.

component_refuse() {
  local name=$1 expression=$2 cause=$3
  shift 3
  refused_row "component: $name" 3 - "$cause" \
    CI_RUNS_GH_WORK_RECORD="$(record_dir "component-$name" "$expression")" "$@"
}
echo 'case: component: strict successful-router selection, distinct from real writer proof'
scope
check 'component changes-outputs selects exactly recorded test work and gates' \
  "$(accepted_shape test "$component_record")"
scope CI_RUNS_GH_WORK_RECORD="$accepted_record"
check 'component strict guard refuses the unchanged old writer missing base_source' \
  "$(all_true "$(refusal_shape)" "$(holds "$(out refusal)" 'base_source')")"
echo 'case: component: provenance, JSON types and router-state consistency'
for source in missing unknown null; do
  case $source in
    missing) expression='del(.base_source)' ;;
    unknown) expression='.base_source = "unknown"' ;;
    null) expression='.base_source = null' ;;
  esac
  component_refuse "source-$source" "$expression" base_source
done
component_refuse source-number '.base_source = 123' base_source
component_refuse committed-null '.base_sha = null' inconsistent
component_refuse captured-null '.base_source = "changes-base" | .base_sha = null | .changes = {result: "cancelled"}' inconsistent
component_refuse none-committed '.base_source = "none" | .changes = {result: "cancelled"}' inconsistent
component_refuse successful-none '.base_source = "none" | .base_sha = null' inconsistent
component_refuse successful-capture '.base_source = "changes-base"' inconsistent
component_refuse lost-outputs '.changes = {result: "cancelled"}' inconsistent
component_refuse missing-base 'del(.base_sha)' inconsistent
component_refuse missing-none-base 'del(.base_sha) | .base_source = "none" | .changes = {result: "cancelled"}' inconsistent
for field in head_sha event_base_sha base_sha; do
  for value in 123 1111111111111111111111111111111111111111 true '[]' '{}'; do
    component_refuse "$field-$value" ".$field = $value" "$field"
  done
done

# A real fixture history, wholly separate from historical captures: B is the common base; H1
# changes a file and H2 restores it. The fetched main snapshot M is on another child of B, so
# effective base B, event base H1 and main snapshot M are all distinct.
component_history=$work/component-history
component_git() {
  git -c protocol.file.allow=always -c user.name='CI component test' -c user.email=ci-test@example.com \
    -C "$component_history" "$@"
}
mkdir -p "$component_history"
component_git init -q -b main
printf 'base\n' > "$component_history/change.txt"
component_git add change.txt
component_git commit -qm B
component_B=$(component_git rev-parse HEAD)
printf 'changed\n' > "$component_history/change.txt"
component_git commit -qam H1
component_H1=$(component_git rev-parse HEAD)
printf 'base\n' > "$component_history/change.txt"
component_git commit -qam H2
component_H2=$(component_git rev-parse HEAD)
component_git checkout -q --detach "$component_B"
printf 'main snapshot\n' > "$component_history/main.txt"
component_git add main.txt
component_git commit -qm M
component_M=$(component_git rev-parse HEAD)
component_git update-ref refs/heads/main "$component_M"
component_branch=gh-readonly-queue/main/pr-1-$component_B
component_git update-ref "refs/heads/$component_branch" "$component_H2"
component_git checkout -q --detach "$component_H2"
jq --arg branch "$component_branch" --arg head "$component_H2" '.head_branch = $branch | .head_sha = $head' \
  "$fixtures/run-$replaced.json" > "$work/component-run.json"
component_none=$(raw_record_dir component-none merge-group-work.json \
  "$(jq -n --arg head "$component_H2" --arg event "$component_H1" \
    '{head_sha: $head, event_base_sha: $event, base_sha: null, base_source: "none", changes: {result: "cancelled"}}')")
component_outside=$(classes_like component-lost-router '.changes = "outside"')
component_args=(JOB=changes GITHUB_SHA="$component_H2" GITHUB_REF="refs/heads/$component_branch"
  CI_RUNS_GH_REPLACED_RUN="$work/component-run.json" CI_RUNS_GH_WORK_RECORD="$component_none"
  CI_REPLACEMENT_CLASSES="$component_outside" HISTORY="$component_history")

echo 'case: component: explicit-none full-work identity guards run before resolution'
# The existing wrapper seam supplies the valid identities a guardless selector would assume;
# it still executes the real explicit-none resolver and policy, never an echo of acceptance.
control component-identity-repaired "export GITHUB_ACTOR='$bot' GITHUB_TRIGGERING_ACTOR='$bot'
export GITHUB_REF='refs/heads/$component_branch' GITHUB_SHA='$component_H2'
export CI_RUNS_GH_REPLACED_RUN='$work/component-run.json' CI_RUNS_GH_WORK_RECORD='$component_none'
printf '%s\n' '$component_H2' > .git/HEAD"
component_identity_holds() {
  all_true "$(refusal_shape)" "$(holds "$(out refusal)" "$cause")" \
    "$(is "$([ -e "$scope_root/_temp/ci-replacement-choice.json" ] && echo exists || true)" '')"
}
for change in actor triggering-actor queue-ref original-branch original-sha manifest-head checkout; do
  args=("${component_args[@]}")
  case $change in
    actor) args+=(GITHUB_ACTOR=not-the-bot); cause=actor ;;
    triggering-actor) args+=(GITHUB_TRIGGERING_ACTOR=not-the-bot); cause=actor ;;
    queue-ref) args+=(GITHUB_REF=refs/heads/feature); cause=ref ;;
    original-branch|original-sha)
      if [ "$change" = original-branch ]; then
        jq '.head_branch = "gh-readonly-queue/main/other"' "$work/component-run.json" > "$work/component-wrong-run.json"
      else
        jq --arg sha "$component_B" '.head_sha = $sha' "$work/component-run.json" > "$work/component-wrong-run.json"
      fi
      args+=(CI_RUNS_GH_REPLACED_RUN="$work/component-wrong-run.json"); cause=run ;;
    manifest-head)
      wrong=$(raw_record_dir component-wrong-head merge-group-work.json \
        "$(jq --arg head "$component_B" '.head_sha = $head' <<<"$(record_of "$component_none")")")
      args+=(CI_RUNS_GH_WORK_RECORD="$wrong"); cause=head_sha ;;
    checkout) args+=(CHECKOUT="$component_B"); cause=checked-out ;;
  esac
  scope "${args[@]}"
  identity_held=$(component_identity_holds)
  check "component none $change: refuses before work or choice" "$identity_held"
  check "component none $change: repaired-identity negative control defeats the refusal" \
    "$(held "$identity_held" "$(against component-identity-repaired component_identity_holds "${args[@]}")")"
done
scope "${component_args[@]}" JOB=test
check 'component none cannot replace unrelated test work' \
  "$(all_true "$(refusal_shape)" "$(holds "$(out refusal)" 'only job=changes')")"
scope "${component_args[@]}" CI_REPLACEMENT_CLASSES="$fixtures/classes-$replaced.json"
check 'component none requires an actually lost router' \
  "$(all_true "$(refusal_shape)" "$(holds "$(out refusal)" 'no work')")"

scope "${component_args[@]}" CHOICE_FAILURE=1
check 'component none refuses a choice it cannot record, with no marker or flag' \
  "$(all_true "$(refusal_shape)" "$(holds "$(out refusal)" 'record')")"
# The group has no merge base with this origin/main: resolver failure is a refusal, never all work.
component_git checkout -q --orphan unrelated
component_git rm -q -rf .
printf 'unrelated\n' > "$component_history/unrelated.txt"
component_git add unrelated.txt
component_git commit -qm unrelated
component_git update-ref refs/heads/main "$(component_git rev-parse HEAD)"
component_git checkout -q --detach "$component_H2"
scope "${component_args[@]}"
check 'component none refuses failure to resolve a base, with no marker or flag' \
  "$(all_true "$(refusal_shape)" "$(holds "$(out refusal)" 'resolve')")"
component_git update-ref refs/heads/main "$component_M"

echo 'case: component: explicit-none freezes a new base and snapshot before full work'
scope "${component_args[@]}"
check 'component none accepts with distinct effective/event bases and main snapshot' \
  "$(all_true "$(is "$status" 0)" "$(is "$(out refusal)" '')" \
    "$(is "$(out merge_group_base)|$(out merge_group_event_base)|$(out replacement_base)|$(out replacement_main)" \
      "$component_B|$component_H1|$component_B|$component_M")")"
check 'component none preserves the input manifest as null and records a separate choice' \
  "$(all_true "$(is "$(jq -c '[.base_sha, .base_source]' <<<"$(record_of "$component_none")")" '[null,"none"]')" \
    "$(is "$(jq -r '[.base_sha,.main_sha] | join(" ")' "$scope_root/_temp/ci-replacement-choice.json")" "$component_B $component_M")")"
check 'component none records the snapshot/base annotation and uses all, never a diff subset' \
  "$(all_true "$(holds "$said" "base_sha=$component_B main_sha=$component_M")" \
    "$(is "$(out matched_filters)|$(out every_job)|$(out requested_jobs)" 'all|true|')")"
component_scope=$scope_root/output
cp "$component_scope" "$work/component-frozen-output"
# Main advances to H1 after this choice. Every consumer below uses the already captured outputs,
# never another execution of scope or of the base resolver.
component_git update-ref refs/heads/main "$component_H1"
PYTHONDONTWRITEBYTECODE=1 PYTHONPATH="$script_dir" python3 "$script_dir/ci-replacement-component.test.py" \
  "$ci" "$work/component-frozen-output" "$component_B" "$component_H1" "$component_M" "$component_H2" "${component_scope%/output}"

echo 'case: component: a committed lost-router base is never recalculated from later main'
component_committed=$(raw_record_dir component-committed merge-group-work.json \
  "$(jq -n --arg head "$component_H2" --arg base "$component_B" --arg event "$component_H1" \
    '{head_sha: $head, base_sha: $base, event_base_sha: $event, base_source: "changes-base", changes: {result: "cancelled"}}')")
scope "${component_args[@]}" CI_RUNS_GH_WORK_RECORD="$component_committed"
check 'component changes-base retains B and event H1 with main now at H1, without a new choice' \
  "$(all_true "$(is "$(out refusal)" '')" \
    "$(is "$(out merge_group_base)|$(out merge_group_event_base)|$(out replacement_main)" "$component_B|$component_H1|")" \
    "$(is "$([ -e "$scope_root/_temp/ci-replacement-choice.json" ] && echo exists || true)" '')")"
