set -euo pipefail
out=/work/browser-inbox-d57
scratch=$(mktemp -d "$RUNNER_TEMP/browser-inbox-d57.XXXXXXXX")
mkdir -p "$out" "$scratch/bin" "$scratch/restore" "$scratch/evidence"
exec > >(tee "$out/summary.log") 2>&1
base=6aad29e32c440c9bcfb50eaf155a82f9d375d913
pin=4b8e416d2bd6ca0f83930a27b8c7c0307b760824
expected=dba8a65dc0499bd45548205c96fc375481b61071
test "$(git rev-parse HEAD)" = "$base"
tar -xzf "$RT_INPUTS/restore.tar.gz" -C "$scratch/restore" b0-final.patch paths
tar -xzf "$RT_INPUTS/evidence.tar.gz" -C "$scratch/evidence" first-page-evidence.ts check-load.py observe.py
git apply "$scratch/restore/b0-final.patch"
git add --pathspec-from-file="$scratch/restore/paths"
test "$(git write-tree)" = "$expected"
cp "$scratch/evidence/first-page-evidence.ts" packages/dispatch/e2e/
python3 - <<'PY'
from pathlib import Path


def replace(path, before, after):
    text = path.read_text()
    if text.count(before) != 1:
        raise SystemExit(f"{path}: expected one anchor {before!r}")
    path.write_text(text.replace(before, after))


replace(
    Path("packages/dispatch/e2e/test.ts"),
    'import { test as base } from "@playwright/test";',
    'import { evidenceTest as base } from "./first-page-evidence";',
)
replace(
    Path("packages/dispatch/BUILD.bazel"),
    '_BROWSER_GROUPS_RUN = [group for group in _BROWSER_GROUPS if group["specs"]]',
    '''_BROWSER_GROUPS_RUN = [group for group in _BROWSER_GROUPS if group["specs"]] + [{
    "id": "inbox_setup_probe",
    "mode": "real",
    "number": 49001,
    "seconds": 30,
    "size": "small",
    "specs": ["e2e/inbox-threads.e2e.ts"],
    "split": None,
}]''',
)
replace(
    Path("packages/dispatch/BUILD.bazel"),
    '"DISPATCH_E2E_CPU_BUDGET": str(_FULL_SHARD_WORKERS),',
    '"DISPATCH_E2E_CPU_BUDGET": "1" if group["id"] == "inbox_setup_probe" else str(_FULL_SHARD_WORKERS),',
)
replace(
    Path("packages/dispatch/e2e/harness-pool.ts"),
    '      const logDir = count === 1 ? undefined : join(runDir, `worker-${index}`, "log");',
    '''      const logDir =
        count === 1 && process.env.DISPATCH_E2E_KEEP_LOGS !== "1"
          ? undefined
          : join(runDir, `worker-${index}`, "log");''',
)
PY
git diff -- packages/dispatch/e2e/harness-pool.ts >"$out/single-worker-logs.diff"
git add packages/dispatch/BUILD.bazel packages/dispatch/e2e/{test,first-page-evidence,harness-pool}.ts
printf 'measurement tree %s\n' "$(git write-tree)"
source .github/scripts/ci-tools.sh
source bazel/full-suite.sh
ci_tools_fetch bazel "$scratch/bin/bazel"
chmod 755 "$scratch/bin/bazel"
export PATH="$scratch/bin:$PATH"
/work/bin/rt-npm-cache bun install --frozen-lockfile --ignore-scripts
python3 bazel/stage-change-base.py --fetch-missing-blobs "$base" "$scratch/snapshots"
mapfile -t resource_args < <(full_suite_resource_args /sys/fs/cgroup)
test "${#resource_args[@]}" -gt 0
flags=(--config=ci --keep_going "${resource_args[@]}" --repo_env=LEGION_BASE_SHA="$base" --repo_env=LEGION_BASE_KIND=pull-request --repo_env=LEGION_BASE_SNAPSHOTS="$scratch/snapshots" --test_tag_filters=-manual --test_timeout=60,300,900,4200 --nocache_test_results --nozip_undeclared_test_outputs)
bz() { bazel --host_jvm_args=-Xmx16g "$@"; }
run() {
  local arm=$1 result=0 cost=0 logs
  mkdir -p "$out/$arm/testlogs/packages/dispatch"
  bz test "${flags[@]}" --build_metadata=COMMIT_SHA="$pin" --build_event_json_file="$out/$arm/bep.json" //packages/dispatch:e2e_full_shard_49001 >"$out/$arm/bazel.log" 2>&1 || result=$?
  printf '%s\n' "$result" >"$out/$arm/exit"
  grep -E '^(ERROR: |//packages/|Executed )' "$out/$arm/bazel.log" || true
  logs=$(bz info --config=ci bazel-testlogs)
  test "$result" = 0
  cp -RL "$logs/packages/dispatch/e2e_full_shard_49001" "$out/$arm/testlogs/packages/dispatch/e2e_spec_inbox_threads"
  python3 "$scratch/evidence/check-load.py" "$out/$arm" >"$out/$arm/first-load.log" 2>&1 || cost=$?
  printf '%s\n' "$cost" >"$out/$arm/first-load-exit"
  cat "$out/$arm/first-load.log"
  test "$(grep -c '^receipt .* load$' "$out/$arm/first-load.log")" = 3
}
run original
test "$(cat "$out/original/first-load-exit")" = 1
grep -F 'AssertionError: cost gate' "$out/original/first-load.log"

python3 - <<'PY'
from pathlib import Path

path = Path("packages/dispatch/e2e/inbox-threads.e2e.ts")
text = path.read_text()


def replace(before, after):
    global text
    if text.count(before) != 1:
        raise SystemExit(f"{path}: expected one anchor {before!r}")
    text = text.replace(before, after)


start = text.index("const LONG_REPLY = [")
end = text.index("const LAST_LINE =", start)
long_reply = text[start:end]
text = text[:start] + text[end:]
replace('import { openAgents, setLiveSessions } from "./agents";\nimport { createIssue, createProject } from "./api";\n', 'import { openAgents } from "./agents";\n')
replace('import { replyRowId, seedCommentThread, seedThirteen, THREAD_SESSION } from "./inbox-threads";', 'import { replyRowId } from "./inbox-threads";\nimport { drawerSeed, longReplySeed } from "./inbox-threads.seeds";')
replace('import { asUser } from "./users";\n', 'import { asUser } from "./users";\n\ntest.use({ seededByBlock: true });\n')
replace('  browser,\n}) => {\n  await seedThirteen();', '  blockState,\n  browser,\n}) => {\n  await blockState(drawerSeed);')
replace('async ({ browser }) => {\n  await setLiveSessions([THREAD_SESSION]);\n  await createProject({ key: "CORE", name: "Core" });\n  const issue = await createIssue({ project: "CORE", title: "Replay budget" });\n  const thread = await seedCommentThread(issue.key, "How far does the replay go?", LONG_REPLY);', 'async ({ blockState, browser }) => {\n  const { thread } = await blockState(longReplySeed);')
path.write_text(text)
Path("packages/dispatch/e2e/inbox-threads.seeds.ts").write_text('''import { setLiveSessions } from "./agents";
import { seedCommentThread, seedThirteen, THREAD_SESSION } from "./inbox-threads";
import type { BlockSeed } from "./reset";

const restoreSession = () => setLiveSessions([THREAD_SESSION]);

export const drawerSeed: BlockSeed = {
  name: "Inbox drawer filter threads",
  params: {},
  run: async () => {
    await seedThirteen();
    return {};
  },
  fakes: restoreSession,
};

''' + long_reply + '''export const longReplySeed: BlockSeed<{ readonly thread: string }> = {
  name: "Inbox long reply",
  params: {},
  run: async (api) => {
    await restoreSession();
    await api.createProject({ key: "CORE", name: "Core" });
    const issue = await api.createIssue({ project: "CORE", title: "Replay budget" });
    const thread = await seedCommentThread(issue.key, "How far does the replay go?", LONG_REPLY);
    return { thread };
  },
  fakes: restoreSession,
};

export const runSeeds = [drawerSeed, longReplySeed];
''')
PY
git add -N packages/dispatch/e2e/inbox-threads.seeds.ts
git diff --binary -- packages/dispatch/e2e/inbox-threads{.e2e,.seeds}.ts >"$out/inbox-fixture.diff"
git diff --stat
run in-place
python3 - "$out" <<'PY'
from collections import Counter
import re
from pathlib import Path
import sys

root = Path(sys.argv[1])
arms = {name: (root / name / "first-load.log").read_text() for name in ("original", "in-place")}
rows = {name: Counter(re.findall(r"^receipt (.+) load$", log, re.MULTILINE)) for name, log in arms.items()}
assert rows["original"] and rows["original"] == rows["in-place"], rows
for name, log in arms.items():
    totals = re.findall(r"^setup (\d+) total (\d+) share (\S+) max (\d+) duplicates (\d+)$", log, re.MULTILINE)
    assert len(totals) == 1, name
    print(name, totals[0])
assert (root / "in-place" / "first-load-exit").read_text().strip() == "0", "Inbox sample exceeds an approved limit"
PY
