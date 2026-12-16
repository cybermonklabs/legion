#!/usr/bin/env bash
# Tests for group-held.sh: which runs it reads a branch for, what two reads of a real bare
# repository (served through file:// at $GITHUB_SERVER_URL/$GITHUB_REPOSITORY.git) decide, that a
# read that failed or listed nothing never stops a run, and what --withhold asks of a stand-in gh.
# Then the wiring rows: the steps of ci.yaml and of the envoy-go workflows that run it, each with a
# control that removes or moves that step and must be named.
#
# It needs git, python3 with PyYAML, and no network.
#
# Run from anywhere: .github/scripts/group-held.test.sh
set -euo pipefail
shopt -s inherit_errexit

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
repo_root=$(cd "$script_dir/../.." && pwd)
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

# shellcheck source=.github/scripts/test-lib.sh
source "$script_dir/test-lib.sh"

export GIT_CONFIG_NOSYSTEM=1 HOME="$work/home"
mkdir -p "$HOME" "$work/bin"
git config --global user.email ci@example.com
git config --global user.name ci
git config --global init.defaultBranch main
git config --global protocol.file.allow always

# The served repository: o/r with main and two commits, `head` (the run's) and `other`.
server="$work/server"
mkdir -p "$server/o"
git init --quiet --bare "$server/o/r.git"
git init --quiet "$work/src"
git -C "$work/src" commit --quiet --allow-empty -m head
head=$(git -C "$work/src" rev-parse HEAD)
git -C "$work/src" commit --quiet --allow-empty -m other
other=$(git -C "$work/src" rev-parse HEAD)
git -C "$work/src" push --quiet "$server/o/r.git" HEAD:refs/heads/main "$head:refs/heads/keep"
queue=gh-readonly-queue/main/pr-17-0123456789abcdef0123456789abcdef01234567
train=force-march/keep-results-proof

# branch_at <branch> <commit or absent>: sets the served branch, or deletes it.
branch_at() {
  if [ "$2" = absent ]; then
    git -C "$server/o/r.git" update-ref -d "refs/heads/$1" 2>/dev/null || true
  else
    git -C "$server/o/r.git" update-ref "refs/heads/$1" "$2"
  fi
}

# The stand-in sleep: the pause between the reads runs the command in $work/between, if any, so a
# case moves the branch between the first read and the second. It never sleeps.
cat > "$work/bin/sleep" <<SH
#!/usr/bin/env bash
echo "sleep \$*" >> "$work/sleeps"
[ ! -s "$work/between" ] || bash "$work/between"
SH
# The stand-in gh: logs its arguments, and refuses when $work/gh-refuses exists.
cat > "$work/bin/gh" <<SH
#!/usr/bin/env bash
echo "gh \$*" >> "$work/calls"
if [ -e "$work/gh-refuses" ]; then
  echo "HTTP 403: Resource not accessible by integration" >&2
  exit 1
fi
SH
# The stand-in curl, for the compare of the run's head with the base: logs its arguments, answers
# {"status": <$work/compare-status>} (diverged unless a case writes another), and fails as curl -f
# does when $work/compare-refuses exists.
cat > "$work/bin/curl" <<SH
#!/usr/bin/env bash
echo "curl \$*" >> "$work/curls"
if [ -e "$work/compare-refuses" ]; then
  echo "curl: (22) The requested URL returned error: 403" >&2
  exit 22
fi
printf '{"status": "%s", "ahead_by": 1}\n' "\$(cat "$work/compare-status" 2>/dev/null || echo diverged)"
SH
chmod +x "$work/bin/sleep" "$work/bin/gh" "$work/bin/curl"

# run_held <event> <ref> [args...]: group-held.sh as a step of that run, its output in out and its
# exit in status. The variables after the case's own set the server and the repository.
run_held() {
  local event=$1 ref=$2
  shift 2
  set +e
  out=$(env -i PATH="$work/bin:$PATH" HOME="$HOME" GIT_CONFIG_NOSYSTEM=1 \
    GITHUB_EVENT_NAME="$event" GITHUB_REF="$ref" GITHUB_SHA="$head" GITHUB_RUN_ID=4242 \
    GITHUB_SERVER_URL="${SERVER_URL:-file://$server}" GITHUB_REPOSITORY="${REPOSITORY:-o/r}" \
    GITHUB_API_URL=https://api.example.test GH_TOKEN=test-token \
    GROUP_HELD_WAIT_SECONDS=0 timeout 60 "$script_dir/group-held.sh" "$@" 2>&1)
  status=$?
  set -e
}

fresh() {
  rm -f "$work/sleeps" "$work/calls" "$work/between" "$work/gh-refuses" "$work/curls" "$work/compare-status" "$work/compare-refuses"
  branch_at "$queue" absent
  branch_at "$train" absent
}

lines() { [ -e "$1" ] && wc -l < "$1" | tr -d ' ' || echo 0; }

echo "case: a pull request's run tests no queue group, and nothing is read"
fresh
SERVER_URL=file:///nonexistent run_held pull_request refs/pull/17/merge
check "it exits 0" "$(is "$status" 0)"
check "it says the run tests no queue group" "$(contains "$out" 'tests no queue group')"
check "no read warned" "$(is "$(contains "$out" '::warning::')" false)"

echo "case: a dispatch of another branch tests no queue group"
fresh
SERVER_URL=file:///nonexistent run_held workflow_dispatch refs/heads/feature
check "it exits 0" "$(is "$status" 0)"
check "it says so" "$(contains "$out" 'tests no queue group')"

echo "case: the group's branch is at the run's head: held, after one read"
fresh
branch_at "$queue" "$head"
run_held merge_group "refs/heads/$queue"
check "it exits 0" "$(is "$status" 0)"
check "it names the branch at the head" "$(contains "$out" "is at this run's head $head")"
check "it read once, with no pause" "$(is "$(lines "$work/sleeps")" 0)"

echo "case: the group's branch is gone at both reads: gone"
fresh
run_held merge_group "refs/heads/$queue"
check "it exits 1" "$(is "$status" 1)"
check "the error names the branch absent at both reads and the head" \
  "$(contains "$out" "^::error::the merge queue no longer holds this run's group: $queue was absent, and 10 s later absent, where this run's head is $head")"
check "it paused 10 s between the reads" "$(is "$(cat "$work/sleeps")" "sleep 10")"
check "it compared the head with main once, with the token" \
  "$(is "$(cat "$work/curls")" "curl -fsS --max-time 30 -H Authorization: Bearer test-token -H Accept: application/vnd.github+json https://api.example.test/repos/o/r/compare/$head...main?per_page=1")"

echo "case: the group's branch is gone and main holds the run's head: the group merged, held"
for answer in ahead identical; do
  fresh
  echo "$answer" > "$work/compare-status"
  run_held merge_group "refs/heads/$queue"
  check "compare answered $answer: it exits 0" "$(is "$status" 0)"
  check "compare answered $answer: it says the group merged" "$(contains "$out" "is gone and main holds this run's head $head: the group merged, so this run goes on")"
  check "compare answered $answer: no error" "$(is "$(contains "$out" '::error::')" false)"
done

echo "case: the group's branch is gone and main is behind the run's head: gone"
fresh
echo behind > "$work/compare-status"
run_held merge_group "refs/heads/$queue"
check "it exits 1" "$(is "$status" 1)"

echo "case: the branch is gone and the compare fails: the run goes on"
fresh
touch "$work/compare-refuses"
run_held merge_group "refs/heads/$queue"
check "it exits 0" "$(is "$status" 0)"
check "it warns that the compare failed" "$(contains "$out" "^::warning::group-held: the compare of $head with main failed (exit 22)")"
check "it says the compare saw nothing" "$(contains "$out" 'the compare of .* saw nothing, so this run goes on')"

echo "case: the branch is gone and the compare answers no status: the run goes on"
fresh
echo "" > "$work/compare-status"
run_held merge_group "refs/heads/$queue"
check "it exits 0" "$(is "$status" 0)"
check "it warns UNKNOWN" "$(contains "$out" '^::warning::group-held: UNKNOWN: the compare of .* answered no status')"

echo "case: the branch is at another commit at both reads: gone"
fresh
branch_at "$queue" "$other"
run_held merge_group "refs/heads/$queue"
check "it exits 1" "$(is "$status" 1)"
check "the error names the other commit" "$(contains "$out" "was at $other, and 10 s later at $other")"

echo "case: the branch is gone at the first read and back at the head at the second: held"
fresh
echo "git -C '$server/o/r.git' update-ref 'refs/heads/$queue' '$head'" > "$work/between"
run_held merge_group "refs/heads/$queue"
check "it exits 0" "$(is "$status" 0)"
check "it says the branch is at the head again" "$(contains "$out" 'again at the second read')"

echo "case: the branch is at the head at the first read and gone at the second: held at the first"
fresh
branch_at "$queue" "$head"
echo "git -C '$server/o/r.git' update-ref -d 'refs/heads/$queue'" > "$work/between"
run_held merge_group "refs/heads/$queue"
check "it exits 0" "$(is "$status" 0)"
check "it made no second read" "$(is "$(lines "$work/sleeps")" 0)"

echo "case: the branch is gone at the first read and the second read fails: the run goes on"
fresh
echo "mv '$server/o/r.git' '$server/o/r.moved'" > "$work/between"
run_held merge_group "refs/heads/$queue"
mv "$server/o/r.moved" "$server/o/r.git"
check "it exits 0" "$(is "$status" 0)"
check "it warns that the second read failed" "$(contains "$out" '^::warning::group-held: the second read of .* failed')"
check "it says the second read saw nothing" "$(contains "$out" 'the second read of .* saw nothing, so this run goes on')"

echo "case: a read that fails never stops a run"
fresh
REPOSITORY=o/missing run_held merge_group "refs/heads/$queue"
check "it exits 0" "$(is "$status" 0)"
check "it warns that the first read failed" "$(contains "$out" '^::warning::group-held: the first read of .*o/missing.git failed')"

echo "case: a read that lists no HEAD saw nothing, and never stops a run"
fresh
git init --quiet --bare "$server/o/empty.git"
REPOSITORY=o/empty run_held merge_group "refs/heads/$queue"
check "it exits 0" "$(is "$status" 0)"
check "it warns UNKNOWN" "$(contains "$out" '^::warning::group-held: UNKNOWN: the first read of .*o/empty.git listed no HEAD')"

echo "case: the train's branch deleted: gone"
fresh
run_held workflow_dispatch "refs/heads/$train"
check "it exits 1" "$(is "$status" 1)"
check "the error names the train's branch" "$(contains "$out" "^::error::the merge queue no longer holds this run's group: $train was absent")"

echo "case: the merge bot's dispatch on a queue branch whose group is gone: gone"
fresh
run_held workflow_dispatch "refs/heads/$queue"
check "it exits 1" "$(is "$status" 1)"
check "the error names the queue branch" "$(contains "$out" "^::error::the merge queue no longer holds this run's group: $queue was absent")"

echo "case: --withhold, a dispatch on a queue branch whose group is gone: the run is force-cancelled"
fresh
run_held workflow_dispatch "refs/heads/$queue" --withhold
check "it force-cancelled run 4242 once" \
  "$(is "$(cat "$work/calls")" "gh api --silent --method POST repos/o/r/actions/runs/4242/force-cancel")"

echo "case: --withhold, every read fails: ci-ok fails UNKNOWN, after four reads, with no call to GitHub"
fresh
REPOSITORY=o/missing run_held merge_group "refs/heads/$queue" --withhold
check "it exits 1" "$(is "$status" 1)"
check "it says UNKNOWN and posts no verdict" "$(contains "$out" '^::error::group-held: UNKNOWN: 4 tries of the first read of .* saw nothing, so ci-ok posts no verdict')"
check "four failed reads warned" "$(is "$(grep -c '^::warning::group-held: the first read of .*o/missing.git failed' <<<"$out")" 4)"
check "it paused three times" "$(is "$(lines "$work/sleeps")" 3)"
check "it made no gh call" "$(is "$(lines "$work/calls")" 0)"

echo "case: --withhold, a read that lists no HEAD is made again, and the next read at the head is held"
fresh
branch_at "$queue" "$head"
git -C "$server/o/r.git" symbolic-ref HEAD refs/heads/nowhere
echo "git -C '$server/o/r.git' symbolic-ref HEAD refs/heads/main" > "$work/between"
run_held merge_group "refs/heads/$queue" --withhold
git -C "$server/o/r.git" symbolic-ref HEAD refs/heads/main
check "it exits 0" "$(is "$status" 0)"
check "the first read warned UNKNOWN" "$(contains "$out" '^::warning::group-held: UNKNOWN: the first read of .* listed no HEAD')"
check "the second try saw the branch at the head" "$(contains "$out" "is at this run's head $head, so this run goes on")"
check "it made no gh call" "$(is "$(lines "$work/calls")" 0)"
echo "case: --withhold, held: no call to GitHub"
fresh
branch_at "$queue" "$head"
run_held merge_group "refs/heads/$queue" --withhold
check "it exits 0" "$(is "$status" 0)"
check "it made no gh call" "$(is "$(lines "$work/calls")" 0)"

echo "case: --withhold, the branch gone and main holding the head: ci-ok judges, with no force-cancel"
fresh
echo ahead > "$work/compare-status"
run_held merge_group "refs/heads/$queue" --withhold
check "it exits 0" "$(is "$status" 0)"
check "it says the group merged" "$(contains "$out" 'the group merged, so this run goes on')"
check "it made no gh call" "$(is "$(lines "$work/calls")" 0)"

echo "case: --withhold, the branch gone and every compare failing: ci-ok fails UNKNOWN, with no force-cancel"
fresh
touch "$work/compare-refuses"
run_held merge_group "refs/heads/$queue" --withhold
check "it exits 1" "$(is "$status" 1)"
check "it says UNKNOWN and posts no verdict" "$(contains "$out" '^::error::group-held: UNKNOWN: 4 tries of the compare of .* saw nothing, so ci-ok posts no verdict')"
check "it compared four times" "$(is "$(lines "$work/curls")" 4)"
check "it made no gh call" "$(is "$(lines "$work/calls")" 0)"

echo "case: the train's branch gone and main holding the head: held"
fresh
echo ahead > "$work/compare-status"
run_held workflow_dispatch "refs/heads/$train"
check "it exits 0" "$(is "$status" 0)"
check "it compared with main" "$(contains "$(cat "$work/curls")" "compare/$head...main?per_page=1$")"

echo "case: --withhold, gone: one force-cancel of this run, then a wait for GitHub to end the job"
fresh
run_held merge_group "refs/heads/$queue" --withhold
check "it force-cancelled run 4242 once" \
  "$(is "$(cat "$work/calls")" "gh api --silent --method POST repos/o/r/actions/runs/4242/force-cancel")"
check "it waited for the job to end" "$(is "$(tail -n 1 "$work/sleeps")" "sleep 0")"
check "a job still running after the wait fails ci-ok, which posts no pass" "$(is "$status" 1)"
check "it says the run still runs" "$(contains "$out" '^::error::group-held: run 4242 still runs 0 s after GitHub accepted its force-cancel')"

echo "case: --withhold, gone, the force-cancel refused: ci-ok fails"
fresh
touch "$work/gh-refuses"
run_held merge_group "refs/heads/$queue" --withhold
check "it exits 1" "$(is "$status" 1)"
check "it names the refusal" "$(contains "$out" '^::error::group-held: GitHub refused the force-cancel of run 4242')"
check "it did not wait" "$(is "$(lines "$work/sleeps")" 1)"

echo "case: an argument other than --withhold is refused"
fresh
run_held merge_group "refs/heads/$queue" --now
check "it exits 2" "$(is "$status" 2)"
check "it prints the usage" "$(contains "$out" '^::error::usage: group-held.sh \[--withhold\]')"

# The wiring: each job that starts work for a group runs group-held.sh: targets before it selects,
# pr-title before its text check, private-names before its scan, each test leg before its first
# setup step and again right before its ordinary bazel test, each envoy-go leg right after its
# checkout and again right before its go test, and ci-ok, with --withhold under always(), right
# before it judges, holding actions: write. A check that cannot stop its job is a fault too: one
# with continue-on-error, or with an if: other than pr-title's checkout's own (no schedule), and a
# test step that a status function (always(), failure(), cancelled()) lets run after a stop.
# wiring prints one fault a line, nothing when every step is in place.
wiring() {
  python3 - "$1" "$2" "$3" <<'PY'
import re, sys, yaml

ci, envoy_go, race_docs = (yaml.safe_load(open(path)) for path in sys.argv[1:4])
faults = []
STATUS = re.compile(r"\b(always|failure|cancelled)\(\)")

def held(step, withhold=False):
    run = str(step.get("run", ""))
    return ".github/scripts/group-held.sh" in run and (("--withhold" in run) == withhold)

def index(steps, match):
    return next((i for i, step in enumerate(steps) if match(step)), None)

def before(job, steps, first, then, what):
    i, j = index(steps, first), index(steps, then)
    if i is None:
        faults.append(f"{job} runs no group-held.sh {what}")
    elif j is not None and i > j:
        faults.append(f"{job} runs group-held.sh after {what.removeprefix('before ')}")

def stops(job, steps):
    for step in steps:
        if held(step) and (step.get("continue-on-error") or str(step.get("if", "")) not in ("", "github.event_name != 'schedule'")):
            faults.append(f"{job}'s check can let its work go on (if: {step.get('if', '')!r}, continue-on-error: {step.get('continue-on-error', False)!r})")

def runs_after_stop(job, step):
    if STATUS.search(str(step.get("if", ""))):
        faults.append(f"{job}'s step '{step.get('name')}' runs after group-held.sh stopped the leg")

jobs = ci["jobs"]
before("targets", jobs["targets"]["steps"], held, lambda s: "targets.py select" in str(s.get("run", "")), "before its selection")
before("pr-title", jobs["pr-title"]["steps"], held, lambda s: "pr-title-check.sh" in str(s.get("run", "")), "before its text check")
before("private-names", jobs["private-names"]["steps"], held, lambda s: "check-private-names.sh" in str(s.get("run", "")), "before its scan")
for job in ("targets", "pr-title", "private-names"):
    stops(job, jobs[job]["steps"])
# targets' own graph checks run under !cancelled(), which a failed check does not stop.
for step in jobs["targets"]["steps"]:
    if "graph-checks.sh" in str(step.get("run", "")) and "steps.held.outcome != 'failure'" not in str(step.get("if", "")):
        faults.append(f"targets' step '{step.get('name')}' runs after group-held.sh stopped the job")
for job in ("test-arm64", "test-x86_64", "test-browser"):
    steps = jobs[job]["steps"]
    stops(job, steps)
    before(job, steps, held, lambda s: "steps.restores" in str(s.get("if", "")), "before its first setup step")
    ordinary = index(steps, lambda s: "ci-leg.sh ordinary" in str(s.get("run", "")))
    if ordinary is None or ordinary == 0 or not held(steps[ordinary - 1]):
        faults.append(f"{job} runs no group-held.sh right before its ordinary bazel test")
    else:
        runs_after_stop(job, steps[ordinary])
    for step in steps:
        if "graph-checks.sh" in str(step.get("run", "")) or str(step.get("name", "")).endswith("for the graph checks"):
            condition = str(step.get("if", ""))
            if "steps.held.outcome != 'failure'" not in condition or "steps.held-test.outcome != 'failure'" not in condition:
                faults.append(f"{job}'s step '{step.get('name')}' runs after group-held.sh stopped the leg")
for name, document, test in (("ci-job-envoy-go.yaml", envoy_go, "Unit test envoy Go package"),
                             ("ci-job-envoy-go-race-docs.yaml", race_docs, "Race-test the document service")):
    for job, body in document["jobs"].items():
        steps = body["steps"]
        stops(f"{name} {job}", steps)
        checkout = index(steps, lambda s: str(s.get("uses", "")).startswith("actions/checkout@"))
        if checkout is None or checkout + 1 >= len(steps) or not held(steps[checkout + 1]):
            faults.append(f"{name} {job} runs no group-held.sh right after its checkout")
        tested = index(steps, lambda s: s.get("name") == test)
        if not tested or not held(steps[tested - 1]):
            faults.append(f"{name} {job} runs no group-held.sh right before its step '{test}'")
        else:
            runs_after_stop(f"{name} {job}", steps[tested])
ci_ok = jobs["ci-ok"]
steps = ci_ok["steps"]
withheld = index(steps, lambda s: held(s, withhold=True))
judge = index(steps, lambda s: s.get("name") == "Judge every job of this run")
if withheld is None:
    faults.append("ci-ok runs no group-held.sh --withhold")
elif judge is None or withheld != judge - 1 or "always()" not in str(steps[withheld].get("if", "")) \
        or steps[withheld].get("continue-on-error"):
    faults.append("ci-ok does not run group-held.sh --withhold under always() right before it judges")
if (ci_ok.get("permissions") or {}).get("actions") != "write":
    faults.append("ci-ok does not hold actions: write, which its force-cancel needs")
# Each check passes the job's token to its compare of the run's head with the base: without it the
# compare is unauthenticated, rate-limited per address, and a merged group's ci-ok fails UNKNOWN.
for name, document in (("ci.yaml", ci), ("ci-job-envoy-go.yaml", envoy_go), ("ci-job-envoy-go-race-docs.yaml", race_docs)):
    for job, body in document["jobs"].items():
        for step in body.get("steps", []):
            if (held(step) or held(step, withhold=True)) and (step.get("env") or {}).get("GH_TOKEN") != "${{ github.token }}":
                faults.append(f"{name} {job}'s step '{step.get('name')}' passes no GH_TOKEN to its compare")
print("\n".join(faults))
PY
}

workflows="$repo_root/.github/workflows"
copy() {
  mkdir -p "$work/wf"
  cp "$workflows/ci.yaml" "$workflows/ci-job-envoy-go.yaml" "$workflows/ci-job-envoy-go-race-docs.yaml" "$work/wf/"
}
run_wiring() { out=$(wiring "$work/wf/ci.yaml" "$work/wf/ci-job-envoy-go.yaml" "$work/wf/ci-job-envoy-go-race-docs.yaml"); }

# mutate <file> <python statement over document d>: rewrites the copy with the statement applied.
mutate() {
  python3 - "$work/wf/$1" "$2" <<'PY'
import sys, yaml
path, statement = sys.argv[1], sys.argv[2]
d = yaml.safe_load(open(path))
exec(statement)
yaml.safe_dump(d, open(path, "w"), sort_keys=False)
PY
}

echo "case: workflow: every job that starts work for a group runs group-held.sh where it must"
copy
run_wiring
check "no fault" "$(is "$out" "")"

echo "case: workflow: a test leg without its pre-test check is named (control)"
copy
mutate ci.yaml 's = d["jobs"]["test-x86_64"]["steps"]; i = next(i for i, x in enumerate(s) if "ci-leg.sh ordinary" in str(x.get("run", ""))); del s[i - 1]'
run_wiring
check "the fault names test-x86_64" "$(is "$out" "test-x86_64 runs no group-held.sh right before its ordinary bazel test")"

echo "case: workflow: targets, pr-title and private-names without their checks are named (control)"
copy
mutate ci.yaml 'for j in ("targets", "pr-title", "private-names"): d["jobs"][j]["steps"] = [x for x in d["jobs"][j]["steps"] if "group-held.sh" not in str(x.get("run", ""))]'
run_wiring
check "the three faults are named" "$(is "$out" "targets runs no group-held.sh before its selection
pr-title runs no group-held.sh before its text check
private-names runs no group-held.sh before its scan")"

echo "case: workflow: a check that cannot stop its job is named (control)"
copy
# A step the file shares through a YAML anchor is one object here, so each mutation replaces the
# step with a changed copy, which changes that one job alone.
mutate ci.yaml 's = d["jobs"]["test-browser"]["steps"]; i = next(i for i, x in enumerate(s) if x.get("id") == "held-test"); s[i] = {**s[i], "if": "false"}; t = d["jobs"]["private-names"]["steps"]; j = next(i for i, x in enumerate(t) if "group-held.sh" in str(x.get("run", ""))); t[j] = {**t[j], "continue-on-error": True}'
run_wiring
check "both faults are named" "$(is "$out" "private-names's check can let its work go on (if: '', continue-on-error: True)
test-browser's check can let its work go on (if: 'false', continue-on-error: False)")"

echo "case: workflow: a test step that runs after a stop is named (control)"
copy
mutate ci.yaml 's = d["jobs"]["test-arm64"]["steps"]; i = next(i for i, x in enumerate(s) if "ci-leg.sh ordinary" in str(x.get("run", ""))); s[i] = {**s[i], "if": "always()"}'
run_wiring
check "the fault names the ordinary test" "$(is "$out" "test-arm64's step 'Run this leg's ordinary bazel test' runs after group-held.sh stopped the leg")"

echo "case: workflow: ci-ok withholding before its accounting, and without actions: write, is named (control)"
copy
mutate ci.yaml 's = d["jobs"]["ci-ok"]["steps"]; i = next(i for i, x in enumerate(s) if "--withhold" in str(x.get("run", ""))); s.insert(2, s.pop(i)); d["jobs"]["ci-ok"]["permissions"]["actions"] = "read"'
run_wiring
check "both faults are named" "$(is "$out" "ci-ok does not run group-held.sh --withhold under always() right before it judges
ci-ok does not hold actions: write, which its force-cancel needs")"

echo "case: workflow: ci-ok withholding without always() is named (control)"
copy
mutate ci.yaml 'next(x for x in d["jobs"]["ci-ok"]["steps"] if "--withhold" in str(x.get("run", ""))).pop("if")'
run_wiring
check "the fault is named" "$(is "$out" "ci-ok does not run group-held.sh --withhold under always() right before it judges")"

echo "case: workflow: the graph checks running after a stopped leg are named (control)"
copy
# shellcheck disable=SC2016 # the ${{ }} is the workflow's expression, written into the copy as text
mutate ci.yaml 's = next(x for x in d["jobs"]["test-arm64"]["steps"] if "graph-checks.sh" in str(x.get("run", ""))); s["if"] = "${{ !cancelled() && matrix.leg == 1 }}"'
run_wiring
check "the fault names the step" "$(contains "$out" "^test-arm64's step 'Check the graph, its inputs, the image triggers and the Go test name lists' runs after group-held.sh stopped the leg$")"

echo "case: workflow: targets' graph checks running after a stop are named (control)"
copy
# shellcheck disable=SC2016 # the ${{ }} is the workflow's expression, written into the copy as text
mutate ci.yaml 's = next(x for x in d["jobs"]["targets"]["steps"] if "graph-checks.sh" in str(x.get("run", ""))); s["if"] = s["if"].replace("steps.held.outcome != '"'"'failure'"'"' && ", "")'
run_wiring
check "the fault names the step" "$(is "$out" "targets' step 'Check the graph, its inputs, the image triggers and the Go test name lists' runs after group-held.sh stopped the job")"

echo "case: workflow: an envoy-go leg without its checks is named (control)"
copy
mutate ci-job-envoy-go.yaml 'j = next(iter(d["jobs"].values())); j["steps"] = [x for x in j["steps"] if "group-held.sh" not in str(x.get("run", ""))]'
run_wiring
check "both of its checks are named" "$(is "$out" "ci-job-envoy-go.yaml envoy-go-legs runs no group-held.sh right after its checkout
ci-job-envoy-go.yaml envoy-go-legs runs no group-held.sh right before its step 'Unit test envoy Go package'")"

echo "case: workflow: a check that passes no token is named (control)"
copy
mutate ci.yaml 's = d["jobs"]["test-x86_64"]["steps"]; i = next(i for i, x in enumerate(s) if x.get("id") == "held"); s[i] = {k: v for k, v in s[i].items() if k != "env"}'
mutate ci-job-envoy-go-race-docs.yaml 'j = d["jobs"]["envoy-go-race-docs-legs"]; s = j["steps"] = list(j["steps"]); i = next(i for i, x in enumerate(s) if "group-held.sh" in str(x.get("run", ""))); s[i] = {k: v for k, v in s[i].items() if k != "env"}'
run_wiring
check "both faults are named" "$(is "$out" "ci.yaml test-x86_64's step 'Stop when the queue no longer holds this run's group' passes no GH_TOKEN to its compare
ci-job-envoy-go-race-docs.yaml envoy-go-race-docs-legs's step 'Stop when the queue no longer holds this run's group' passes no GH_TOKEN to its compare")"

summary "group-held.sh: the reads, the decision, --withhold, and the steps that run it"
