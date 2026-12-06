#!/usr/bin/env bash
# The base-capture cases: read changes' steps from the file ci.yaml's changes job calls, evaluate
# their conditions through ci_router_outputs.py, run the base step in a local fixture repository,
# and store the capture action's actual input file under its actual artifact name. Four stopped
# jobs give only those stored artifacts to the real verdict and read merge-group-work.json.
# A fifth row gives the writer the recorded cancelled job and GitHub's unchanged artifact list
# and zip; its expected base comes from the recorded base-step log, never a sha in this test.
#
# Sourced, never run, by ci-ok-replace-work.test.sh after test-lib.sh and ci-ok-replace-work-test-lib.sh.
# Uses their wk_dir, wk_root, stand-in gh, checks and counters; makes no network request.
# These rows prove the producer and writer, not the selector or replacement of a none record.

# Fixture git inherits no pod configuration or repository. Every call names a directory of this
# family's own; only the writer uses the library's stand-in git, through wk_env.
wkb_git() (
  while IFS= read -r name; do unset "$name"; done < <(compgen -e GIT_)
  export GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_NOSYSTEM=1 GIT_ALLOW_PROTOCOL=file
  git "$@"
)

wkb_origin=$wk_root/capture-origin
mkdir -p "$wkb_origin"
wkb_git -C "$wkb_origin" init -q --bare origin.git
wkb_git -C "$wkb_origin/origin.git" fast-import --quiet <<'HISTORY'
commit refs/heads/main
mark :1
committer CI test <ci-test@example.com> 1700000001 +0000
data <<EOF
main
EOF

commit refs/heads/ahead
mark :2
committer CI test <ci-test@example.com> 1700000002 +0000
data <<EOF
the group ahead
EOF
from :1

commit refs/heads/group
committer CI test <ci-test@example.com> 1700000003 +0000
data <<EOF
this group
EOF
from :2

done
HISTORY
wkb_main=$(wkb_git -C "$wkb_origin/origin.git" rev-parse main)
wkb_ahead=$(wkb_git -C "$wkb_origin/origin.git" rev-parse ahead)
wkb_head=$(wkb_git -C "$wkb_origin/origin.git" rev-parse group)
wkb_branch=gh-readonly-queue/main/pr-2-$wkb_ahead
wkb_git -C "$wkb_origin/origin.git" update-ref "refs/heads/$wkb_branch" "$wkb_head"

# wkb_steps <stop>: each step in the real file's order, with outputs from completed preceding
# steps alone. Every non-base, non-capture step is a recording stand-in that writes no outputs.
# Importing the router's runs/Evaluator evaluates even unnamed duplicate uses steps by position,
# without renaming steps or constructing a second workflow for --step-if to read.
wkb_steps() {
  local stop=$1
  wkb_run=$wk_root/capture-$stop
  mkdir -p "$wkb_run/runner-temp" "$wkb_run/store"
  wkb_git -C "$wkb_run" clone -q --depth=1 --single-branch --branch "$wkb_branch" \
    "file://$wkb_origin/origin.git" checkout
  mkdir -p "$wkb_run/checkout/.github"
  ln -s "$wk_dir" "$wkb_run/checkout/.github/scripts"
  yq -o=json '.' "$wk_checkout" > "$wkb_run/workflow.json"
  PYTHONDONTWRITEBYTECODE=1 timeout 120 python3 - "$wk_dir" "$wkb_run" "$stop" "$wk_head_ref" "$wk_head_sha" "$wk_base_sha" "$wk_checkout" <<'PY'
import json
import os
from pathlib import Path
import re
import shutil
import signal
import subprocess
import sys

scripts, root, stop, ref, head, event_base, workflow = sys.argv[1:]
root = Path(root)
sys.path.insert(0, scripts)
import ci_router_outputs as router
from workflow_paths import router as router_reading

document = json.loads((root / "workflow.json").read_text())
# The router's steps live in the file ci.yaml's changes job calls (INFRA-8107); read them, and the
# inputs that call passes, through the shared reading rather than ci.yaml's own job mapping.
reading = router_reading(workflow)
steps = reading.job["steps"]
context = {
    "github": {"event_name": "merge_group", "ref": ref, "sha": head,
               "run_id": "47251097814", "token": router.TOKEN_PLACEHOLDER,
               "event": {"pull_request": {"number": None, "labels": [], "base": {"sha": None}},
                         "merge_group": {"base_sha": event_base, "head_sha": head}, "inputs": None}},
    "runner": {"temp": str(root / "runner-temp")},
    "inputs": router.dispatch_inputs(document, "merge_group", []),
    "steps": {str(step["id"]): {"outputs": {}} for step in steps if step.get("id")},
}
if str((document["jobs"].get("changes") or {}).get("uses", "")).startswith("./"):
    _, _, context["inputs"], _ = router.called_workflow_and_inputs(workflow, document, "changes", {}, context, "success")
base_ref = re.compile(r"\bsteps\.base\.outputs(?:\.[A-Za-z0-9_-]+)?", re.I)
ran, artifacts = [], []
base_log = ""
stopped = None
for index, step in enumerate(steps):
    name = step.get("name") or step.get("uses") or step.get("id")
    evaluator = router.Evaluator(context)
    if not router.runs(step, evaluator, f"changes step {index + 1}: {name}"):
        if step.get("id"):
            context["steps"][str(step["id"])] = {"outputs": router.Skipped()}
        continue
    capture = (str(step.get("uses", "")).startswith("actions/upload-artifact@")
               and (step.get("with") or {}).get("name") == "changes-base")
    text = json.dumps({key: step.get(key) for key in ("if", "env", "with", "run")})
    reads = {match.group(): evaluator.lookup(match.group()) for match in base_ref.finditer(text)}
    reader = bool(reads) and not capture and step.get("id") != "base"
    if reader and stop == "before-reader":
        stopped = stop
        break
    if capture and stop == "capture-running":
        # The upload has not finished: nothing is visible in the artifact store yet.
        stopped = stop
        break
    if step.get("id") == "base":
        output = root / "base-output"
        output.touch()
        env = {key: value for key, value in os.environ.items() if not key.startswith("GIT_")}
        env.update(GIT_CONFIG_GLOBAL="/dev/null", GIT_CONFIG_NOSYSTEM="1", GIT_ALLOW_PROTOCOL="file",
                   GITHUB_EVENT_NAME="merge_group", GITHUB_REF=ref, GITHUB_SHA=head,
                   GITHUB_OUTPUT=str(output), RUNNER_TEMP=context["runner"]["temp"])
        if stop == "base-running":
            # Block the script's last echo opening this fifo. The real script has found its sha,
            # but the base step is still running, so the runner has published no step outputs.
            os.mkfifo(root / "runner-temp" / "changes-base.txt")
            child = subprocess.Popen(["bash", "-e", "-c", step["run"]], cwd=root / "checkout",
                                     env=env, stdout=subprocess.DEVNULL, stderr=subprocess.PIPE,
                                     text=True, start_new_session=True)
            for line in child.stderr:
                base_log += line
                if re.search(r"edited-migrations base: [0-9a-f]{40},", line):
                    if child.poll() is not None:
                        raise RuntimeError("the base step ended before the interruption")
                    os.killpg(child.pid, signal.SIGTERM)
                    base_log += child.communicate()[1]
                    stopped = stop
                    break
            if stopped is None:
                raise RuntimeError("the interrupted base step printed no base")
            break
        done = subprocess.run(["bash", "-e", "-c", step["run"]], cwd=root / "checkout", env=env,
                              capture_output=True, text=True, check=True)
        base_log = done.stderr
        context["steps"]["base"]["outputs"] = dict(
            line.split("=", 1) for line in output.read_text().splitlines())
    elif capture:
        with_ = step["with"]
        artifact_name = router.text_of(router.interpolate(with_["name"], evaluator))
        path = Path(router.text_of(router.interpolate(with_["path"], evaluator)))
        stored = root / "store" / artifact_name / path.name
        stored.parent.mkdir(parents=True, exist_ok=True)
        shutil.copyfile(path, stored)
        artifacts.append({"name": artifact_name, "file": str(stored), "member": path.name})
    kind = "base" if step.get("id") == "base" else "capture" if capture else "stand-in"
    ran.append({"index": index, "name": name, "kind": kind, "reads": reads})
    if reader and stop == "after-reader":
        stopped = stop
        break
(root / "base.log").write_text(base_log)
(root / "artifacts.json").write_text(json.dumps(artifacts))
(root / "steps.json").write_text(json.dumps(ran))
(root / "stop").write_text(str(stopped))
PY
}

# wkb_lost: stated mutations of F-i: changes is F-a under changes' name (CL7, with its unchanged
# cancel evidence); test / test is F-c (a lost runner, CL8); the other judged jobs were skipped.
# The group's main, event base, head and queue ref are the local fixture's distinct commits.
wkb_lost() {
  wk_base_sha=$wkb_ahead wk_head_sha=$wkb_head wk_branch=$wkb_branch wk_head_ref=refs/heads/$wkb_branch
  printf '%s\t%s\n' "$wk_head_sha" "$wk_head_ref" > "$wk_root/gh/refs"
  wk_before 'small | map(if .name == "changes" then $fa elif .name == "test / test" then $fc
    elif .name == "ci-ok" or .name == "pr-title" then . else to("skipped") end)' \
    --argjson fa "$(wk_record "$wk_fa" '.name = "changes"')" \
    --argjson fc "$(wk_record "$wk_fc" '.name = "test / test"')"
  wk_serve "$wk_fa"
  wk_serve "$wk_fc"
}

for wkb_stop in base-running capture-running before-reader after-reader; do
  wk_case "capture: changes stopped at $wkb_stop"
  wkb_lost
  wkb_steps "$wkb_stop"
  check "the ordered step runner reached $wkb_stop" "$(is "$(cat "$wkb_run/stop")" "$wkb_stop")"
  wkb_printed=$(sed -n 's/.*edited-migrations base: \([0-9a-f]\{40\}\),.*/\1/p' "$wkb_run/base.log")
  check "the real base step printed main's commit under the group, not the event base" \
    "$(is "$wkb_printed|$([ "$wkb_printed" != "$wk_base_sha" ] && echo true || echo false)" "$wkb_main|true")"
  # Feed only completed uploads to gh. An explicit empty list is a complete artifact-list read.
  echo '[]' > "$wk_root/gh/artifacts/$wk_run_id.json"
  while IFS=$'\t' read -r name file member; do
    wk_listed "$wk_run_id" 900301 "$name" 2026-12-04T02:55:40Z "$file" "$member"
  done < <(jq -r '.[] | [.name, .file, .member] | @tsv' "$wkb_run/artifacts.json")
  wk_verdict
  check "the real verdict reads changes CL7 and the lost test CL8 and requests their one record" \
    "$(is "$wk_status|$(wk_is_class changes CL7)|$(wk_is_class 'test / test' CL8)|$(wk_lines upload)" \
      "0|true|true|$(wk_owed_all)")"
  wkb_source=none wkb_base=null
  case $wkb_stop in
    before-reader | after-reader) wkb_source=changes-base wkb_base=$wkb_printed ;;
  esac
  wkb_actual=$(jq -r '[.base_source, (.base_sha // "null")] | join("/")' "$wk_root/state/merge-group-work/merge-group-work.json")
  check "$wkb_stop: base_source/base_sha are $wkb_source/$wkb_base (got $wkb_actual)" \
    "$(is "$wkb_actual" "$wkb_source/$wkb_base")"
  check "the whole record keeps the event base, head and cancelled changes without outputs" \
    "$(jq -r --arg source "$wkb_source" --arg base "$wkb_base" --arg event "$wk_base_sha" --arg head "$wk_head_sha" \
      '. == {base_sha: (if $base == "null" then null else $base end), base_source: $source,
        event_base_sha: $event, head_sha: $head, changes: {result: "cancelled"}}' \
      "$wk_root/state/merge-group-work/merge-group-work.json")"
  case $wkb_stop in
    before-reader)
      check "after the capture upload, no other step that reads the base outputs has run" \
        "$(jq -r 'any(.[]; .kind == "capture") and all(.[]; .kind == "capture" or .reads == {})' "$wkb_run/steps.json")"
      ;;
    after-reader)
      check "the first other reader ran once and received the sha the base step printed" \
        "$(jq -r --arg base "$wkb_printed" '[.[] | select(.kind != "capture" and .reads != {})]
          | length == 1 and (.[0].reads | length > 0 and all(.[]; . == $base))' "$wkb_run/steps.json")"
      ;;
  esac
done

wk_case "capture: the recorded cancelled changes leaves the base named in its log"
# This real workflow_dispatch run was cancelled whole by POST actions/runs/47647512949/cancel.
# A verdict on its jobs would make no record (WK19). This producer/writer-only row therefore
# drives the real record writer, not the verdict, with the recorded job unchanged: no invented
# annotation or cancel line. GitHub's whole artifact list and zip are served byte-for-byte.
wkb_job=$wk_fixtures/base-capture-job-146075747212.json
wk_run_id=$(jq -r .run_id "$wkb_job")
cp "$wk_fixtures/base-capture-artifacts-47647512949.json" "$wk_root/gh/artifacts/$wk_run_id.json"
wkb_artifact=$(jq -r '.[] | select(.name == "changes-base") | .id' "$wk_root/gh/artifacts/$wk_run_id.json")
cp "$wk_fixtures/base-capture-changes-base-47647512949.zip" "$wk_root/gh/zips/$wkb_artifact.zip"
wkb_printed=$(sed -n 's/.*edited-migrations base: \([0-9a-f]\{40\}\),.*/\1/p' \
  "$wk_fixtures/base-capture-job-146075747212.base-step.log")
check "the recorded job is cancelled and its base-step log names one commit sha" \
  "$(is "$(jq -r .conclusion "$wkb_job")|$([[ $wkb_printed =~ ^[0-9a-f]{40}$ ]] && echo true || echo false)" 'cancelled|true')"
if wk_env bash -euo pipefail -c '
  source "$1/ci-ok-replace.sh"
  replace_scratch=$2/recorded-writer
  _rw_tmp=$replace_scratch
  _rw_state=$2/state/replace/state.json
  record_dir=$2/state/merge-group-work
  mkdir -p "$_rw_tmp" "${_rw_state%/*}"
  echo "{\"works\":{}}" > "$_rw_state"
  missing= outputs=null
  changes_result=$(jq -r .conclusion "$3")
  _replace_work_first changes "[]" "{}"
' capture-writer "$wk_dir" "$wk_root" "$wkb_job" > "$wk_root/recorded-result" 2> "$wk_root/err"; then
  wk_status=0
else
  wk_status=$?
fi
check "the real writer succeeds and requests the record upload" \
  "$(is "$wk_status|$(jq -r .state "$wk_root/recorded-writer/results")" '0|upload')"
wkb_actual=$(jq -r '[.base_source, (.base_sha // "null")] | join("/")' "$wk_root/state/merge-group-work/merge-group-work.json")
check "recorded run: base_source/base_sha are changes-base/$wkb_printed (got $wkb_actual)" \
  "$(is "$wkb_actual" "changes-base/$wkb_printed")"
check "the recorded row keeps the whole record and no changes outputs" \
  "$(jq -r --arg base "$wkb_printed" --arg event "$wk_base_sha" --arg head "$wk_head_sha" \
    '. == {base_sha: $base, base_source: "changes-base", event_base_sha: $event,
      head_sha: $head, changes: {result: "cancelled"}}' "$wk_root/state/merge-group-work/merge-group-work.json")"

# A listed invalid artifact proves no absence. The expired row keeps both its URL and a valid
# served zip, so only the expiry flag prevents that download; the no-URL row remains unexpired.
for wkb_invalid in no-url expired; do
  wk_case "record: a listed changes-base that is $wkb_invalid gives the work changes no replacement"
  wk_changes_lost
  wk_base_artifact 900401 2026-12-01T22:04:08Z "$wk_changes_base"
  # Stated mutations of the listed artifact alone; its otherwise valid zip is unchanged.
  if [ "$wkb_invalid" = no-url ]; then
    wkb_mutation='map(if .id == 900401 then del(.archive_download_url) else . end)'
    wkb_warning='has no archive_download_url'
  else
    wkb_mutation='map(if .id == 900401 then .expired = true else . end)'
    wkb_warning='is expired'
  fi
  jq -c "$wkb_mutation" "$wk_root/gh/artifacts/$wk_run_id.json" > "$wk_root/gh/artifacts.next"
  mv "$wk_root/gh/artifacts.next" "$wk_root/gh/artifacts/$wk_run_id.json"
  wk_base_unknown "the download of run $wk_run_id's changes-base artifact failed, so the base changes committed is unknown" "$wkb_warning"
  check "$wkb_invalid: no artifact download request" \
    "$(is "$(contains "$(cat "$wk_root/gh/calls")" 'artifacts/900401/zip')" false)"
done
