#!/usr/bin/env bash
# Sourced by ci-replacement.test.sh, using its scope/out/refusal_shape/all_true/holds/held/is/check
# helpers and the capture rows ($capture_rows) it produced through ci-replacement-record.test-helper.sh.
# REAL PRODUCER / CAPTURE / WRITER-TO-SELECTOR PROOFS (Decision 14, Verification v31).
# Each positive record below is the one INFRA-7845's producer rows (ci-ok-replace-capture-cases.sh)
# made: the checked-out base step and capture input, then the real verdict's writer
# (ci-ok-replace.sh / ci-ok-replace-work.sh). Each is handed to the real selector
# (ci-replacement.sh) byte for byte, with the real classifier (SCRIPTS=$script_dir).

# The rows' fixture repository: main M, the group ahead A (the event base) and this group's head G.
{
  read -r capture_head
  read -r capture_ref
  read -r capture_event
} < "$capture_rows/before-reader/identity"
capture_git() {
  env -u GIT_DIR -u GIT_WORK_TREE GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_NOSYSTEM=1 \
    GIT_AUTHOR_NAME='CI test' GIT_AUTHOR_EMAIL=ci-test@example.com GIT_COMMITTER_NAME='CI test' \
    GIT_COMMITTER_EMAIL=ci-test@example.com git -C "$capture_rows/origin.git" "$@"
}
capture_main=$(capture_git rev-parse main)
# A later commit of main beside the group (a stated addition to the fixture repository), so the
# canonical base the selector resolves (M), the event base (A) and the fetched main snapshot differ.
capture_later=$(capture_git commit-tree -p "$capture_main" -m 'main advances beside the group' \
  "$(capture_git rev-parse "$capture_main^{tree}")")
check 'the capture rows name distinct main, event base and head commits' \
  "$(is "$(printf '%s\n' "$capture_main" "$capture_event" "$capture_head" "$capture_later" | sort -u | wc -l)" 4)"

# capture_scope <row> [scope args...]: the real selector and classifier over the row's unchanged
# record, its jobs, its run object at the row's head and branch, and its GitHub files.
capture_scope() {
  local dir=$capture_rows/$1 head ref
  shift
  {
    read -r head
    read -r ref
  } < "$dir/identity"
  SCRIPTS=${WRITER_SCRIPTS:-$script_dir} scope JOB=changes GITHUB_REPOSITORY=o/r GITHUB_SHA="$head" \
    GITHUB_REF="$ref" HISTORY="$capture_rows/origin.git" \
    CI_RUNS_GH_REPLACED_RUN="$dir/run.json" CI_RUNS_GH_REPLACED_JOBS="$dir/jobs.json" \
    CI_RUNS_GH_WORK_RECORD="$dir/artifacts.json" CI_RUNS_GH_FALLBACK="$dir/gh-stand-in" WK_GH="$dir/gh" "$@"
}
capture_record() { echo "$capture_rows/$1/zip-15805860071/merge-group-work.json"; }
no_choice() { is "$([ -e "$scope_root/_temp/ci-replacement-choice.json" ] && echo exists || true)" ''; }

for row in base-running capture-running; do
  echo "case: writer-to-selector: changes lost at $row; the unchanged none record recovers full work"
  check "$row: the real writer wrote base_source none, a null base_sha, the event base and the head" \
    "$(is "$(jq -c '[.base_source, .base_sha, .event_base_sha, .head_sha, .changes.result]' "$(capture_record "$row")")" \
      "[\"none\",null,\"$capture_event\",\"$capture_head\",\"cancelled\"]")"
  capture_git update-ref refs/heads/main "$capture_later"
  capture_scope "$row"
  check "$row: accepted into explicit-none full work, the canonical base and main snapshot recorded" \
    "$(all_true "$(is "$status" 0)" "$(is "$(out refusal)" '')" \
      "$(is "$(out merge_group_base)|$(out merge_group_event_base)|$(out replacement_base)|$(out replacement_main)" \
        "$capture_main|$capture_event|$capture_main|$capture_later")" \
      "$(is "$(out matched_filters)|$(out every_job)|$(out requested_jobs)" 'all|true|')" \
      "$(holds "$said" "base_sha=$capture_main main_sha=$capture_later")")"
  check "$row: the choice file holds the new choice while the record stays null" \
    "$(all_true "$(is "$(jq -c '[.base_sha, .base_source]' "$(capture_record "$row")")" '[null,"none"]')" \
      "$(is "$(jq -r '[.base_sha, .main_sha, .head_sha] | join(" ")' "$scope_root/_temp/ci-replacement-choice.json")" \
        "$capture_main $capture_later $capture_head")")"
done
# Main then advances onto the group ahead: every consumer keeps the frozen base, priority-conflicts
# keeps the event base beside it, and the probe stays off (the shared evaluator, no second one).
cp "$scope_root/output" "$work/capture-none.output"
capture_git update-ref refs/heads/main "$capture_event"
PYTHONDONTWRITEBYTECODE=1 PYTHONPATH="$script_dir" python3 "$script_dir/ci-replacement-component.test.py" \
  "$ci" "$work/capture-none.output" "$capture_main" "$capture_event" "$capture_later" "$capture_head" "$scope_root"

# The committed rows, read with main on the group ahead: a recalculation would give A, not M.
for row in before-reader after-reader published-unack; do
  echo "case: writer-to-selector: changes lost at $row; the unchanged changes-base record is reused"
  check "$row: the real writer wrote base_source changes-base and the base the real base step printed" \
    "$(is "$(jq -c '[.base_source, .base_sha, .event_base_sha, .head_sha]' "$(capture_record "$row")")" \
      "[\"changes-base\",\"$capture_main\",\"$capture_event\",\"$capture_head\"]")"
  capture_scope "$row"
  check "$row: accepted over the committed base with main moved, and no new choice" \
    "$(all_true "$(is "$status" 0)" "$(is "$(out refusal)" '')" \
      "$(is "$(out merge_group_base)|$(out merge_group_event_base)|$(out replacement_base)|$(out every_job)|$(out matched_filters)" \
        "$capture_main|$capture_event|||")" "$(no_choice)")"
done

echo 'case: writer-to-selector: recorded run 47647512949: the published changes-base reaches the selector unchanged'
recorded_base=$(sed -n 's/.*edited-migrations base: \([0-9a-f]\{40\}\),.*/\1/p' \
  "$jobs_fixtures/base-capture-job-146075747212.base-step.log")
recorded_event=$(sed -n 3p "$capture_rows/recorded/identity")
check 'recorded: the real writer read the base the recorded base step printed' \
  "$(is "$(jq -c '[.base_source, .base_sha, .event_base_sha]' "$(capture_record recorded)")" \
    "[\"changes-base\",\"$recorded_base\",\"$recorded_event\"]")"
SCRIPTS=$script_dir scope JOB=changes GITHUB_REPOSITORY=o/r \
  CI_RUNS_GH_REPLACED_RUN="$capture_rows/recorded/run.json" CI_RUNS_GH_REPLACED_JOBS="$capture_rows/recorded/jobs.json" \
  CI_RUNS_GH_WORK_RECORD="$capture_rows/recorded/artifacts.json" \
  CI_RUNS_GH_FALLBACK="$capture_rows/recorded/gh-stand-in" WK_GH="$capture_rows/recorded/gh"
check 'recorded: accepted over the published base, with no new choice' \
  "$(all_true "$(is "$status" 0)" "$(is "$(out refusal)" '')" \
    "$(is "$(out merge_group_base)|$(out merge_group_event_base)|$(out replacement_base)|$(out every_job)" "$recorded_base|$recorded_event||")" \
    "$(no_choice)")"

echo 'case: writer-to-selector: a successful router writes changes-outputs and replaces exactly its lost work'
success_dir=$work/capture-success
"$script_dir/ci-replacement-record.test-helper.sh" "$success_dir/zip-15805860071/merge-group-work.json" \
  "$capture_main" "$capture_event" "$capture_head" --ref="$capture_ref" --selector-input="$success_dir" \
  test=true go_notices=false 'matched_filters=["test"]'
cp "$fixtures/artifacts-one.json" "$success_dir/artifacts.json"
check 'successful: the real writer wrote changes-outputs with the distinct selection and event bases' \
  "$(is "$(jq -c '[.base_source, .base_sha, .event_base_sha, .changes.result]' "$success_dir/zip-15805860071/merge-group-work.json")" \
    "[\"changes-outputs\",\"$capture_main\",\"$capture_event\",\"success\"]")"
mkdir -p "$capture_rows/successful"
cp -R "$success_dir/." "$capture_rows/successful/"
capture_scope successful JOB=test
check 'successful: lost test is accepted with exactly its recorded flags and the distinct bases' \
  "$(all_true "$(is "$status" 0)" "$(is "$(out refusal)" '')" \
    "$(is "$(out requested_jobs)|$(out test)|$(out go_notices)|$(out matched_filters)" '["test"]|true||["test"]')" \
    "$(is "$(out merge_group_base)|$(out merge_group_event_base)" "$capture_main|$capture_event")")"
capture_scope successful JOB=lint
check 'successful: lint, which succeeded, is refused' "$(all_true "$(refusal_shape)" "$(holds "$(out refusal)" 'no work')")"
capture_scope successful JOB=changes
check 'successful: job=changes on a successful router is refused' \
  "$(all_true "$(refusal_shape)" "$(holds "$(out refusal)" 'no work')")"

echo 'case: writer-to-selector: explicit-none identity refusals, and a selector copy that checks them only on the committed path'
capture_git update-ref refs/heads/main "$capture_later"
# Negative control: a copy of ci-replacement.sh that checks the actors, queue ref, replaced run's
# branch and head, checkout and record head only when base_source is not none.
neg_selector=$work/scripts-committed-only-identity
mkdir -p "$neg_selector"
for entry in "$script_dir"/*; do ln -s "$entry" "$neg_selector/${entry##*/}"; done
rm "$neg_selector/ci-replacement.sh"
python3 - "$script_dir/ci-replacement.sh" "$neg_selector/ci-replacement.sh" <<'PY'
from pathlib import Path
import sys

src = Path(sys.argv[1]).read_text()
guards = [
    '[ "$GITHUB_TRIGGERING_ACTOR" = "$bot" ] ||\n  refuse "this run\'s triggering actor is $GITHUB_TRIGGERING_ACTOR, and only $bot runs a replacement"',
    '[ "$GITHUB_ACTOR" = "$bot" ] || refuse "this run\'s actor is $GITHUB_ACTOR, and only $bot dispatches a replacement"',
    '[[ $GITHUB_REF == refs/heads/gh-readonly-queue/* ]] ||\n  refuse "the ref $GITHUB_REF is no refs/heads/gh-readonly-queue/ branch, where the merge queue runs a replacement"',
    '[ "$run_branch" = "${GITHUB_REF#refs/heads/}" ] || refuse "run $replaces is a run of $run_branch, not of this run\'s ${GITHUB_REF#refs/heads/}"',
    '[ "$run_head" = "$GITHUB_SHA" ] || refuse "run $replaces is a run at $run_head, not at this run\'s commit $GITHUB_SHA"',
    'checkout=$(git rev-parse HEAD)\n[ "$checkout" = "$GITHUB_SHA" ] || refuse "the checked-out commit $checkout is not this run\'s commit $GITHUB_SHA"',
    'jq -e --arg head "$GITHUB_SHA" \'.head_sha | type == "string" and . == $head\' <<<"$record" > /dev/null ||\n  refuse "the record\'s head_sha $record_head is not this run\'s commit $GITHUB_SHA as a JSON string"',
]
for guard in guards:
    assert src.count(guard) == 1, f"missing guard: {guard}"
    src = src.replace(guard, "# moved under the committed path by this negative control")
anchor = 'source=$(jq -r \'.base_source // ""\' <<<"$record")'
assert src.count(anchor) == 1
src = src.replace(anchor, anchor + '\nif [ "$source" != none ]; then\n' + "\n".join(guards) + "\nfi")
Path(sys.argv[2]).write_text(src)
PY
chmod +x "$neg_selector/ci-replacement.sh"
identity_refused() { all_true "$(refusal_shape)" "$(no_choice)"; }
none_dir=$capture_rows/base-running
for boundary in actor triggering-actor queue-ref original-branch original-sha manifest-head checkout; do
  extra=()
  case $boundary in
    actor) extra+=(GITHUB_ACTOR=not-the-bot) ;;
    triggering-actor) extra+=(GITHUB_TRIGGERING_ACTOR=not-the-bot) ;;
    queue-ref) extra+=(GITHUB_REF=refs/heads/feature) ;;
    original-branch)
      jq '.head_branch = "gh-readonly-queue/main/other"' "$none_dir/run.json" > "$work/capture-wrong-run.json"
      extra+=(CI_RUNS_GH_REPLACED_RUN="$work/capture-wrong-run.json")
      ;;
    original-sha)
      jq --arg sha "$capture_main" '.head_sha = $sha' "$none_dir/run.json" > "$work/capture-wrong-run.json"
      extra+=(CI_RUNS_GH_REPLACED_RUN="$work/capture-wrong-run.json")
      ;;
    manifest-head)
      # A negative input made from the row's record, never a positive one.
      mkdir -p "$work/capture-wrong-head/zip-15805860071"
      cp "$fixtures/artifacts-one.json" "$work/capture-wrong-head/artifacts.json"
      jq --arg head "$capture_main" '.head_sha = $head' "$(capture_record base-running)" \
        > "$work/capture-wrong-head/zip-15805860071/merge-group-work.json"
      extra+=(CI_RUNS_GH_WORK_RECORD="$work/capture-wrong-head/artifacts.json")
      ;;
    checkout) extra+=(CHECKOUT="$capture_main") ;;
  esac
  capture_scope base-running "${extra[@]}"
  real_held=$(identity_refused)
  check "none $boundary: refused before any choice or work" "$real_held"
  QUIET=1 WRITER_SCRIPTS=$neg_selector capture_scope base-running "${extra[@]}"
  neg_held=$(identity_refused)
  QUIET=''
  check "none $boundary: the committed-path-only copy accepts it, so the case fails on that copy" \
    "$(held "$real_held" "$neg_held")"
done
# test / test was lost too (F-c, CL8), but a record whose changes did not succeed replaces changes alone.
capture_scope base-running JOB=test
check 'none: job=test is refused, since only job=changes replaces a lost router' \
  "$(all_true "$(identity_refused)" "$(holds "$(out refusal)" 'so only job=changes replaces')")"
