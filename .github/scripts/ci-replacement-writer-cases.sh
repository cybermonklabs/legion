#!/usr/bin/env bash
# Sourced by ci-replacement.test.sh, using its scope/out/refusal_shape/all_true/holds/is/check helpers.
# REAL PRODUCER / CAPTURE / WRITER-TO-SELECTOR PROOFS (Decision 14 & Verification v31).
# Every positive manifest below is produced by the real checked-out base step, capture step and
# WK5 verdict writer (ci-ok-replace.sh verdict / ci-ok-replace-work.sh) and handed byte-for-byte
# unchanged into the real selector (ci-replacement.sh) with the real classifier (SCRIPTS=$script_dir).

writer_history=$work/writer-history
writer_git() {
  git -c protocol.file.allow=always -c user.name='CI writer test' -c user.email=ci-test@example.com \
    -C "$writer_history" "$@"
}
mkdir -p "$writer_history"
writer_git init -q -b main
printf 'common base\n' > "$writer_history/probe.txt"
writer_git add probe.txt
writer_git commit -qm 'common base B'
writer_B=$(writer_git rev-parse HEAD)
printf 'main snapshot M\n' > "$writer_history/main-only.txt"
writer_git add main-only.txt
writer_git commit -qm 'main snapshot M'
writer_M=$(writer_git rev-parse HEAD)
writer_git checkout -q -b group "$writer_B"
printf 'event base H1 edit\n' > "$writer_history/probe.txt"
writer_git add probe.txt
writer_git commit -qm 'event base H1'
writer_H1=$(writer_git rev-parse HEAD)
# H2 restores probe.txt so B..H2 has an empty diff; explicit-none recovery must still run full
# required merge-group work rather than a smaller diff-selected subset.
printf 'common base\n' > "$writer_history/probe.txt"
writer_git add probe.txt
writer_git commit -qm 'group head H2'
writer_H2=$(writer_git rev-parse HEAD)
writer_git checkout -q --detach "$writer_H2"
writer_ref="refs/heads/gh-readonly-queue/main/pr-writer-$writer_H2"

# writer_produce <case> <extra args...>: produce an unchanged real writer record under
# $work/writer/<case>/zip-15805860071/merge-group-work.json beside its artifacts.json.
writer_produce() {
  local name=$1 dir=$work/writer/$1
  shift
  mkdir -p "$dir/zip-15805860071"
  "$script_dir/ci-replacement-record.test-helper.sh" \
    "$dir/zip-15805860071/merge-group-work.json" "$writer_B" "$writer_H1" "$writer_H2" \
    --ref="$writer_ref" "$@"
  cp "$fixtures/artifacts-one.json" "$dir/artifacts.json"
}

# writer_scope <case> [extra scope args...]: run the real selector + real classifier over the
# unchanged real writer record of <case>.
writer_scope() {
  local name=$1 dir=$work/writer/$1 rec=$work/writer/$1/zip-15805860071/merge-group-work.json
  shift
  SCRIPTS=${WRITER_SCRIPTS:-$script_dir} scope \
    JOB=changes GITHUB_REPOSITORY=o/r GITHUB_SHA="$writer_H2" GITHUB_REF="$writer_ref" \
    HISTORY="$writer_history" \
    CI_RUNS_GH_REPLACED_RUN="$rec.run.json" CI_RUNS_GH_REPLACED_JOBS="$rec.jobs.json" \
    CI_RUNS_GH_WORK_RECORD="$dir/artifacts.json" \
    CI_RUNS_GH_FALLBACK="$rec.fixture/gh" WK_GH="$rec.fixture" "$@"
}

echo 'case: writer-to-selector: loss before base produces unchanged none manifest and freezes canonical full work'
writer_git update-ref refs/heads/main "$writer_M"
writer_produce before-base --loss=before-base --history="$writer_history"
before_base_rec=$work/writer/before-base/zip-15805860071/merge-group-work.json
check 'before-base real writer produced base_source=none, base_sha=null, event_base_sha=H1' \
  "$(is "$(jq -c '[.base_source, .base_sha, .event_base_sha, .head_sha, .changes.result]' "$before_base_rec")" \
    "[\"none\",null,\"$writer_H1\",\"$writer_H2\",\"failure\"]")"
writer_scope before-base
check 'before-base unchanged manifest accepted into explicit-none full work with frozen B and main snapshot M' \
  "$(all_true "$(is "$status" 0)" "$(is "$(out refusal)" '')" \
    "$(is "$(out merge_group_base)|$(out merge_group_event_base)|$(out replacement_base)|$(out replacement_main)" \
      "$writer_B|$writer_H1|$writer_B|$writer_M")" \
    "$(is "$(out matched_filters)|$(out every_job)|$(out requested_jobs)" 'all|true|')" \
    "$(holds "$said" "base_sha=$writer_B main_sha=$writer_M")")"
check 'before-base choice file written separately while input manifest stays null' \
  "$(all_true "$(is "$(jq -c '[.base_sha, .base_source]' "$before_base_rec")" '[null,"none"]')" \
    "$(is "$(jq -r '[.base_sha,.main_sha,.head_sha] | join(" ")' "$scope_root/_temp/ci-replacement-choice.json")" \
      "$writer_B $writer_M $writer_H2")")"
before_base_checkout=$scope_root
cp "$scope_root/output" "$work/writer-before-base.output"
# Advance main to H1 after choice freeze; every downstream consumer must still receive frozen B,
# priority-conflicts must retain H1 and B, and the probe must stay disabled.
writer_git update-ref refs/heads/main "$writer_H1"
PYTHONDONTWRITEBYTECODE=1 PYTHONPATH="$script_dir" python3 "$script_dir/ci-replacement-component.test.py" \
  "$ci" "$work/writer-before-base.output" "$writer_B" "$writer_H1" "$writer_M" "$writer_H2" "$before_base_checkout"

echo 'case: writer-to-selector: loss before publication produces unchanged none manifest and recovers full work'
writer_git update-ref refs/heads/main "$writer_M"
writer_produce before-publication --loss=before-publication --history="$writer_history"
before_pub_rec=$work/writer/before-publication/zip-15805860071/merge-group-work.json
check 'before-publication real writer produced base_source=none, base_sha=null despite local file' \
  "$(is "$(jq -c '[.base_source, .base_sha, .event_base_sha]' "$before_pub_rec")" "[\"none\",null,\"$writer_H1\"]")"
writer_scope before-publication
check 'before-publication unchanged manifest accepted into explicit-none full work' \
  "$(all_true "$(is "$status" 0)" "$(is "$(out refusal)" '')" \
    "$(is "$(out merge_group_base)|$(out merge_group_event_base)|$(out replacement_base)|$(out replacement_main)" \
      "$writer_B|$writer_H1|$writer_B|$writer_M")" \
    "$(is "$(out matched_filters)|$(out every_job)" 'all|true')")"

echo 'case: writer-to-selector: publication without acknowledgement commits base and never recalculates'
writer_git update-ref refs/heads/main "$writer_M"
writer_produce published-unack --loss=published-unack --history="$writer_history"
pub_unack_rec=$work/writer/published-unack/zip-15805860071/merge-group-work.json
check 'published-unack real writer committed calculated B with base_source=changes-base' \
  "$(is "$(jq -c '[.base_source, .base_sha, .event_base_sha]' "$pub_unack_rec")" "[\"changes-base\",\"$writer_B\",\"$writer_H1\"]")"
# Move main to H1 before the selector runs: committed base B must be reused unchanged.
writer_git update-ref refs/heads/main "$writer_H1"
writer_scope published-unack
check 'published-unack unchanged manifest reuses committed B without invoking new-choice resolution' \
  "$(all_true "$(is "$status" 0)" "$(is "$(out refusal)" '')" \
    "$(is "$(out merge_group_base)|$(out merge_group_event_base)|$(out replacement_base)|$(out replacement_main)|$(out every_job)|$(out matched_filters)" \
      "$writer_B|$writer_H1||||")" \
    "$(is "$([ -e "$scope_root/_temp/ci-replacement-choice.json" ] && echo exists || true)" '')")"

echo 'case: writer-to-selector: loss after capture reuses committed base B after main advances'
writer_git update-ref refs/heads/main "$writer_M"
writer_produce captured --loss=captured --history="$writer_history"
captured_rec=$work/writer/captured/zip-15805860071/merge-group-work.json
check 'captured real writer committed calculated B with base_source=changes-base' \
  "$(is "$(jq -c '[.base_source, .base_sha, .event_base_sha]' "$captured_rec")" "[\"changes-base\",\"$writer_B\",\"$writer_H1\"]")"
writer_git update-ref refs/heads/main "$writer_H1"
writer_scope captured
check 'captured unchanged manifest reuses committed B and writes no choice file' \
  "$(all_true "$(is "$status" 0)" "$(is "$(out refusal)" '')" \
    "$(is "$(out merge_group_base)|$(out merge_group_event_base)|$(out replacement_base)|$(out every_job)" "$writer_B|$writer_H1||")" \
    "$(is "$([ -e "$scope_root/_temp/ci-replacement-choice.json" ] && echo exists || true)" '')")"

echo 'case: writer-to-selector: recorded published changes-base capture flows unchanged through writer and selector'
writer_produce recorded-capture --loss=recorded-capture
recorded_rec=$work/writer/recorded-capture/zip-15805860071/merge-group-work.json
recorded_sha=bb52199cff82465100dfe1bc49bd1651fd220774
check 'recorded-capture real writer read published zip sha with base_source=changes-base' \
  "$(is "$(jq -c '[.base_source, .base_sha, .event_base_sha]' "$recorded_rec")" "[\"changes-base\",\"$recorded_sha\",\"$writer_H1\"]")"
writer_scope recorded-capture
check 'recorded-capture unchanged manifest accepted over published base without choice file' \
  "$(all_true "$(is "$status" 0)" "$(is "$(out refusal)" '')" \
    "$(is "$(out merge_group_base)|$(out merge_group_event_base)|$(out replacement_base)|$(out every_job)" "$recorded_sha|$writer_H1||")" \
    "$(is "$([ -e "$scope_root/_temp/ci-replacement-choice.json" ] && echo exists || true)" '')")"

echo 'case: writer-to-selector: successful router produces changes-outputs and runs exact lost work with real classifier'
writer_produce successful-outputs test=true go_notices=false 'matched_filters=["test"]'
succ_rec=$work/writer/successful-outputs/zip-15805860071/merge-group-work.json
check 'successful-outputs real writer produced base_source=changes-outputs with distinct B and H1' \
  "$(is "$(jq -c '[.base_source, .base_sha, .event_base_sha, .changes.result]' "$succ_rec")" \
    "[\"changes-outputs\",\"$writer_B\",\"$writer_H1\",\"success\"]")"
writer_scope successful-outputs JOB=test
check 'successful-outputs unchanged manifest + real classifier accepts lost test with exact recorded flags and distinct bases' \
  "$(all_true "$(is "$status" 0)" "$(is "$(out refusal)" '')" \
    "$(is "$(out requested_jobs)|$(out test)|$(out go_notices)|$(out matched_filters)" '["test"]|true||["test"]')" \
    "$(is "$(out merge_group_base)|$(out merge_group_event_base)" "$writer_B|$writer_H1")")"
writer_scope successful-outputs JOB=lint
check 'successful-outputs unchanged manifest + real classifier refuses successful lint' \
  "$(all_true "$(refusal_shape)" "$(holds "$(out refusal)" 'no work')")"
writer_scope successful-outputs JOB=changes
check 'successful-outputs unchanged manifest + real classifier refuses job=changes on successful router' \
  "$(all_true "$(refusal_shape)" "$(holds "$(out refusal)" 'no work')")"

echo 'case: writer-to-selector: real explicit-none identity refusals and committed-only negative selector copy'
writer_git update-ref refs/heads/main "$writer_M"
# Negative control: a real mutated copy of ci-replacement.sh that checks identity (actors, queue
# ref, replaced run branch/SHA, checkout HEAD, manifest head_sha) only on the committed path,
# bypassing those guards when base_source == none.
neg_selector=$work/scripts-committed-only-identity
mkdir -p "$neg_selector"
for entry in "$script_dir"/*; do ln -s "$entry" "$neg_selector/${entry##*/}"; done
rm "$neg_selector/ci-replacement.sh"
python3 - "$script_dir/ci-replacement.sh" "$neg_selector/ci-replacement.sh" <<'PY'
from pathlib import Path
import sys

src = Path(sys.argv[1]).read_text()
# Remove early actor/ref/run-branch/run-head/checkout/record-head checks and re-apply them ONLY
# when base_source != "none".
early_guards = [
    '[ "$GITHUB_TRIGGERING_ACTOR" = "$bot" ] ||\n  refuse "this run\'s triggering actor is $GITHUB_TRIGGERING_ACTOR, and only $bot runs a replacement"',
    '[ "$GITHUB_ACTOR" = "$bot" ] || refuse "this run\'s actor is $GITHUB_ACTOR, and only $bot dispatches a replacement"',
    '[[ $GITHUB_REF == refs/heads/gh-readonly-queue/* ]] ||\n  refuse "the ref $GITHUB_REF is no refs/heads/gh-readonly-queue/ branch, where the merge queue runs a replacement"',
    '[ "$run_branch" = "${GITHUB_REF#refs/heads/}" ] || refuse "run $replaces is a run of $run_branch, not of this run\'s ${GITHUB_REF#refs/heads/}"',
    '[ "$run_head" = "$GITHUB_SHA" ] || refuse "run $replaces is a run at $run_head, not at this run\'s commit $GITHUB_SHA"',
    'checkout=$(git rev-parse HEAD)\n[ "$checkout" = "$GITHUB_SHA" ] || refuse "the checked-out commit $checkout is not this run\'s commit $GITHUB_SHA"',
    'jq -e --arg head "$GITHUB_SHA" \'.head_sha | type == "string" and . == $head\' <<<"$record" > /dev/null ||\n  refuse "the record\'s head_sha $record_head is not this run\'s commit $GITHUB_SHA as a JSON string"',
]
for guard in early_guards:
    assert src.count(guard) == 1, f"missing guard: {guard}"
    src = src.replace(guard, '# moved to committed-only in negative control')
anchor = 'source=$(jq -r \'.base_source // ""\' <<<"$record")'
assert src.count(anchor) == 1
committed_only = anchor + '\nif [ "$source" != none ]; then\n' + '\n'.join(early_guards) + '\nfi'
src = src.replace(anchor, committed_only)
Path(sys.argv[2]).write_text(src)
PY
chmod +x "$neg_selector/ci-replacement.sh"

writer_identity_refused() {
  all_true "$(refusal_shape)" \
    "$(is "$([ -e "$scope_root/_temp/ci-replacement-choice.json" ] && echo exists || true)" '')"
}
for boundary in actor triggering-actor queue-ref original-branch original-sha manifest-head checkout; do
  extra=()
  case $boundary in
    actor) extra+=(GITHUB_ACTOR=not-the-bot) ;;
    triggering-actor) extra+=(GITHUB_TRIGGERING_ACTOR=not-the-bot) ;;
    queue-ref) extra+=(GITHUB_REF=refs/heads/feature) ;;
    original-branch)
      jq '.head_branch = "gh-readonly-queue/main/other"' "$before_base_rec.run.json" > "$work/writer-wrong-run.json"
      extra+=(CI_RUNS_GH_REPLACED_RUN="$work/writer-wrong-run.json")
      ;;
    original-sha)
      jq --arg sha "$writer_B" '.head_sha = $sha' "$before_base_rec.run.json" > "$work/writer-wrong-run.json"
      extra+=(CI_RUNS_GH_REPLACED_RUN="$work/writer-wrong-run.json")
      ;;
    manifest-head)
      mkdir -p "$work/writer-wrong-head/zip-15805860071"
      cp "$fixtures/artifacts-one.json" "$work/writer-wrong-head/artifacts.json"
      jq --arg head "$writer_B" '.head_sha = $head' "$before_base_rec" \
        > "$work/writer-wrong-head/zip-15805860071/merge-group-work.json"
      extra+=(CI_RUNS_GH_WORK_RECORD="$work/writer-wrong-head/artifacts.json")
      ;;
    checkout) extra+=(CHECKOUT="$writer_B") ;;
  esac
  writer_scope before-base "${extra[@]}"
  real_held=$(writer_identity_refused)
  check "real writer none $boundary: refuses before choice or work" "$real_held"
  QUIET=1 WRITER_SCRIPTS=$neg_selector writer_scope before-base "${extra[@]}"
  neg_held=$(writer_identity_refused)
  QUIET=''
  check "real writer none $boundary: negative selector copy checking identity only on committed path fails refusal" \
    "$(held "$real_held" "$neg_held")"
done

writer_scope before-base JOB=test
check 'real writer none refuses unrelated lost job (JOB=test)' \
  "$(all_true "$(writer_identity_refused)" "$(holds "$(out refusal)" 'no work')")"
