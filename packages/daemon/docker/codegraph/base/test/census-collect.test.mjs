// The f2 census collector (lib/census-collect.mjs) against a fake kubectl whose pod logs hold lines that the real tool
// wrote (census-report --log) in pods that this file builds: a clean worktree, a forced full build, a worktree that the
// pod step named and the walk cannot read, a store seeded over its limit. It reads each pod's log once; a pod with no
// line, a log it cannot read, a worktree named and not read, and a count that read no pod are UNKNOWN, never 0. The
// verdicts are read from the collector's own output with a parser of this file.
import assert from "node:assert/strict";
import { execFileSync } from "node:child_process";
import fs from "node:fs";
import path from "node:path";
import { test } from "node:test";
import { HISTORY } from "./flow-helpers.mjs";
import { env, FAKE_CLI, git, repo, run, tmpdir } from "./helpers.mjs";
import { fakeBase, gen, holdBase, MiB } from "./store-helpers.mjs";

// A pod of this file: its own walk roots, log and store, started a minute ago.
function podWorld() {
  const roots = tmpdir("cgb-census-roots.");
  const log = path.join(tmpdir("cgb-census-log."), "container.log");
  const start = Date.now() - 60_000;
  const e = env({
    CODEGRAPH_BASES_CENSUS_ROOTS: roots,
    CODEGRAPH_BASES_CENSUS_LOG: log,
    CODEGRAPH_BASES_POD_START: new Date(start).toISOString(),
  });
  return { e, roots, log, start };
}

function checkout(source, commit, dir) {
  fs.mkdirSync(path.dirname(dir), { recursive: true });
  execFileSync("git", ["clone", "--quiet", "--no-checkout", source, dir], { stdio: "ignore" });
  git(dir, "checkout", "--quiet", "--detach", commit);
  git(dir, "remote", "set-url", "origin", git(source, "config", "--get", "remote.origin.url"));
  return dir;
}

// One pass of the pod's loop: the report, where the loop writes it.
function pass(w) {
  const r = run(["census-report", "--log"], w.e);
  assert.equal(r.code, 0, `${r.stdout}${r.stderr}`);
}

// A pod whose one listed worktree holds no full build; with build, one full build forced after the pod started.
function worktreePod({ build = false } = {}) {
  const w = podWorld();
  const { dir, commits } = repo(HISTORY);
  const wt = checkout(dir, commits[0], path.join(w.roots, "src", "legion"));
  if (build) execFileSync(FAKE_CLI, ["init", wt], { stdio: "ignore" });
  pass(w);
  return w;
}

// The clean pod and the built pod, made once for the rows that only read their logs.
const made = {};
const cleanPod = () => {
  made.clean ??= worktreePod();
  return made.clean;
};
const builtPod = () => {
  made.built ??= worktreePod({ build: true });
  return made.built;
};

// A fake kubectl: `get pods` prints <dir>/<context>__<namespace>.tsv (Forbidden with no file); with --all-namespaces
// every <context>__*.tsv; `logs <pod>` prints <dir>/<context>__<namespace>__<pod>.log (Forbidden with no file). It logs
// its arguments, one call per line.
function cluster() {
  const dir = tmpdir("cgb-kube.");
  const calls = path.join(dir, "kubectl.calls");
  const kubectl = path.join(dir, "kubectl");
  fs.writeFileSync(
    kubectl,
    `#!/bin/sh
d='${dir}'
printf '%s\\n' "$*" >>"$d/kubectl.calls"
ctx= ns= pod= all=
while [ "$#" -gt 0 ]; do
  case "$1" in
    --context) ctx=$2; shift ;;
    --namespace) ns=$2; shift ;;
    logs) pod=$2; shift ;;
    --all-namespaces) all=1 ;;
  esac
  shift
done
if [ -n "$pod" ]; then
  f="$d/\${ctx}__\${ns}__\${pod}.log"
  [ -f "$f" ] || { echo 'Error from server (Forbidden): pods "x" is forbidden: cannot get resource "pods/log"' >&2; exit 1; }
  exec cat "$f"
fi
if [ -n "$all" ]; then
  for f in "$d/\${ctx}__"*.tsv; do [ -f "$f" ] && cat "$f"; done
  exit 0
fi
f="$d/\${ctx}__\${ns}.tsv"
[ -f "$f" ] || { echo "Error from server (Forbidden): pods is forbidden" >&2; exit 1; }
exec cat "$f"
`,
    { mode: 0o755 }
  );
  const places = [
    { context: "issue-cluster", namespace: "legion", kind: "legion-issue", selector: "app=legion" },
    { context: "session-cluster", namespace: "agent-sessions", kind: "session", selector: "app=s" },
  ];
  const consumers = path.join(dir, "consumers.json");
  fs.writeFileSync(consumers, JSON.stringify(places));
  // pods(context, namespace, [[name, phase, startMs, logText | null]]): the list and each pod's log.
  const pods = (context, namespace, rows) => {
    fs.writeFileSync(
      path.join(dir, `${context}__${namespace}.tsv`),
      rows
        .map(([name, phase, startMs]) =>
          [
            namespace,
            name,
            phase,
            new Date(startMs).toISOString().replace(/\.\d+Z$/, "Z"),
            `c0=docker-pullable://ghcr.io/x/y@sha256:${"a".repeat(64)},`,
            "{}",
          ].join("\t")
        )
        .map((l) => `${l}\n`)
        .join("")
    );
    for (const [name, , , text] of rows)
      if (text !== null)
        fs.writeFileSync(path.join(dir, `${context}__${namespace}__${name}.log`), text);
  };
  const census = (...extra) =>
    run(["census", "--consumers", consumers, ...extra], {
      ...env(),
      CODEGRAPH_BASES_KUBECTL: kubectl,
    });
  return { dir, calls, pods, census, consumers };
}

// The log of a pod whose loop wrote w's lines among other output: a Legion role's prefix, or a session pod's terminal.
const AGENT_NOISE = "agent: working\nagent: \x1b[32mdone\x1b[0m\n";
function asLegionLog(w) {
  const lines = fs.readFileSync(w.log, "utf8").split("\n").filter(Boolean);
  return `${AGENT_NOISE}${lines.map((l) => `worker: ${l}\n`).join("")}${AGENT_NOISE}`;
}
// A session pod's log as the runtime records its terminal: each census line ends its record (the runtime drops the
// \r of the terminal's \r\n), and the cursor restore after it begins the next record.
function asSessionLog(w) {
  const lines = fs.readFileSync(w.log, "utf8").split("\n").filter(Boolean);
  const framed = lines.map((l) => `\x1b7\x1b[A\x1b]6812;${l}\x1b\\\n\x1b8`);
  return `\x1b[2J TUI ${framed.join("TUI ")} more TUI\n`;
}

// The two check lines of the collector's output: { r10: {verdict, podsRead, ...}, r19: {...} }, read here.
function verdicts(out) {
  const r10 = out.match(
    /^c-r10-count: (PASS|FAIL|UNKNOWN) pods-read=(\d+) worktrees-read=(\d+) earlier=(\d+) full-builds=(\d+)/m
  );
  const r19 = out.match(
    /^c-r19: (PASS|FAIL|UNKNOWN) pods-read=(\d+) stores-read=(\d+) over-outside-exception=(\d+)/m
  );
  assert.ok(r10 && r19, out);
  return {
    r10: {
      verdict: r10[1],
      podsRead: Number(r10[2]),
      worktreesRead: Number(r10[3]),
      fullBuilds: Number(r10[5]),
      text: r10[0],
    },
    r19: { verdict: r19[1], podsRead: Number(r19[2]), overOutside: Number(r19[4]) },
    lines: out.split("\n"),
  };
}

function podLine(out, pod) {
  const found = out.split("\n").filter((l) => l.startsWith(`pod ${pod} `));
  assert.equal(found.length, 1, out);
  return found[0];
}

test("a clean pod of each kind passes c-r10-count with the pods and worktrees read; a forced full build in the same run fails it with 1", () => {
  const clean = cleanPod();
  const built = builtPod();
  const c = cluster();
  const k8s = (w) => w.start - 30_000;
  c.pods("issue-cluster", "legion", [["legion-a", "Running", k8s(clean), asLegionLog(clean)]]);
  c.pods("session-cluster", "agent-sessions", [
    ["s-a", "Running", k8s(clean), asSessionLog(clean)],
  ]);
  const ok = c.census();
  const v = verdicts(ok.stdout);
  assert.deepEqual(
    [v.r10.verdict, v.r10.podsRead, v.r10.worktreesRead, v.r10.fullBuilds, ok.code],
    ["PASS", 2, 2, 0, 0],
    "CONTROL: two clean pods pass"
  );
  assert.equal(v.r19.verdict, "PASS");
  // Each pod's log read once.
  const logs = fs
    .readFileSync(c.calls, "utf8")
    .split("\n")
    .filter((l) => l.split(" ").includes("logs"));
  assert.equal(logs.length, 2, logs.join("\n"));
  c.pods("session-cluster", "agent-sessions", [
    ["s-a", "Running", k8s(clean), asSessionLog(clean)],
    ["s-built", "Running", k8s(built), asSessionLog(built)],
  ]);
  const bad = c.census();
  const b = verdicts(bad.stdout);
  assert.deepEqual([b.r10.verdict, b.r10.fullBuilds, bad.code], ["FAIL", 1, 1], bad.stdout);
  assert.match(b.r10.text, /^c-r10-count: FAIL/);
  assert.match(
    podLine(bad.stdout, "session-cluster/agent-sessions/s-built"),
    /c-r10-count FAIL full-builds=1/
  );
});

test("a pod whose log holds no census line is UNKNOWN, never 0, and so is the total", () => {
  const clean = cleanPod();
  const c = cluster();
  c.pods("issue-cluster", "legion", [
    ["legion-a", "Running", clean.start - 30_000, asLegionLog(clean)],
  ]);
  c.pods("session-cluster", "agent-sessions", [["s-quiet", "Running", clean.start, AGENT_NOISE]]);
  const r = c.census();
  const v = verdicts(r.stdout);
  assert.deepEqual([v.r10.verdict, v.r19.verdict, r.code], ["UNKNOWN", "UNKNOWN", 3], r.stdout);
  assert.equal(v.r10.podsRead, 1);
  assert.match(
    podLine(r.stdout, "session-cluster/agent-sessions/s-quiet"),
    /c-r10-count UNKNOWN \(no census line in the window\); c-r19 UNKNOWN/
  );
});

test("a pod whose log cannot be read is UNKNOWN with the reason", () => {
  const clean = cleanPod();
  const c = cluster();
  c.pods("issue-cluster", "legion", [["legion-a", "Running", clean.start, null]]);
  c.pods("session-cluster", "agent-sessions", [
    ["s-a", "Running", clean.start - 30_000, asSessionLog(clean)],
  ]);
  const r = c.census();
  const v = verdicts(r.stdout);
  assert.deepEqual([v.r10.verdict, v.r19.verdict, r.code], ["UNKNOWN", "UNKNOWN", 3], r.stdout);
  assert.match(
    podLine(r.stdout, "issue-cluster/legion/legion-a"),
    /cannot read the pod's log: .*Forbidden/
  );
});

test("a count that reads no pod is UNKNOWN, never 0", () => {
  const c = cluster();
  // Both places list without error and hold no pod; their labels' cover lists are read.
  c.pods("issue-cluster", "legion", []);
  c.pods("session-cluster", "agent-sessions", []);
  const r = c.census();
  const v = verdicts(r.stdout);
  assert.deepEqual(
    [v.r10.verdict, v.r10.podsRead, v.r19.verdict, v.r19.podsRead, r.code],
    ["UNKNOWN", 0, "UNKNOWN", 0, 3],
    r.stdout
  );
  assert.match(r.stdout, /c-r10-count: UNKNOWN .*no pod was read/);
});

test("a place that cannot be listed makes both checks UNKNOWN", () => {
  const clean = cleanPod();
  const c = cluster();
  c.pods("session-cluster", "agent-sessions", [
    ["s-a", "Running", clean.start - 30_000, asSessionLog(clean)],
  ]);
  const r = c.census();
  const v = verdicts(r.stdout);
  assert.deepEqual(
    [v.r10.verdict, v.r19.verdict, v.r10.podsRead],
    ["UNKNOWN", "UNKNOWN", 1],
    r.stdout
  );
  assert.match(
    r.stdout,
    /place issue-cluster\/legion \(legion-issue\): UNKNOWN \(cannot list pods/
  );
});

test("a worktree that the pod step named and the pod could not read makes the pod UNKNOWN", () => {
  const w = podWorld();
  const { dir, commits } = repo(HISTORY);
  checkout(dir, commits[0], path.join(w.roots, "src", "seen"));
  const hidden = checkout(dir, commits[0], path.join(tmpdir("cgb-census-elsewhere."), "hidden"));
  const named = run(["prepare", hidden], w.e);
  assert.ok(named.json && named.json.state !== "unlisted", named.stdout + named.stderr);
  pass(w);
  const c = cluster();
  c.pods("issue-cluster", "legion", [["legion-a", "Running", w.start - 30_000, asLegionLog(w)]]);
  c.pods("session-cluster", "agent-sessions", []);
  const r = c.census();
  const v = verdicts(r.stdout);
  assert.deepEqual(
    [v.r10.verdict, v.r10.podsRead, v.r10.fullBuilds, r.code],
    ["UNKNOWN", 1, 0, 3],
    r.stdout
  );
  assert.match(
    podLine(r.stdout, "issue-cluster/legion/legion-a"),
    /c-r10-count UNKNOWN \(repository 1146927990: 1 worktrees that receipts or state lines name were not read\)/
  );
});

test("a pod whose own start is long after Kubernetes' start of it is UNKNOWN", () => {
  const clean = cleanPod();
  const c = cluster();
  // Kubernetes started the pod ten minutes before the pod's own start.
  c.pods("issue-cluster", "legion", [
    ["legion-a", "Running", clean.start - 600_000, asLegionLog(clean)],
  ]);
  c.pods("session-cluster", "agent-sessions", []);
  const r = c.census();
  assert.match(
    podLine(r.stdout, "issue-cluster/legion/legion-a"),
    /c-r10-count UNKNOWN \(the pod's own start is \d+ s after Kubernetes' start\)/
  );
  assert.equal(verdicts(r.stdout).r10.verdict, "UNKNOWN");
});

test("a store seeded over its limit outside the exception fails c-r19 and names the pod; a held base passes", async () => {
  const w = podWorld();
  const { dir, commits } = repo(HISTORY);
  checkout(dir, commits[0], path.join(w.roots, "src", "legion"));
  const store = w.e.CODEGRAPH_BASES_STORE;
  fakeBase(store, gen(1), 1, MiB);
  fakeBase(store, gen(2), 2, MiB);
  fakeBase(store, gen(3), 3, MiB);
  pass(w);
  const over = fs.readFileSync(w.log, "utf8");
  const read = await holdBase(store, gen(1));
  try {
    pass(w);
  } finally {
    read.child.kill("SIGTERM");
    await read.ended;
  }
  const held = fs.readFileSync(w.log, "utf8").slice(over.length);
  const c = cluster();
  c.pods("issue-cluster", "legion", [
    ["legion-seeded", "Running", w.start - 30_000, `worker: ${over}`],
  ]);
  c.pods("session-cluster", "agent-sessions", []);
  const r = c.census();
  const v = verdicts(r.stdout);
  assert.deepEqual([v.r19.verdict, v.r19.overOutside, r.code], ["FAIL", 1, 1], r.stdout);
  assert.match(r.stdout, /^c-r19: FAIL .*issue-cluster\/legion\/legion-seeded/m);
  assert.match(
    podLine(r.stdout, "issue-cluster/legion/legion-seeded"),
    /c-r19 FAIL stores=1 over-outside-exception=1/
  );
  c.pods("issue-cluster", "legion", [
    ["legion-seeded", "Running", w.start - 30_000, `${over}${held}`],
  ]);
  const ok = c.census();
  const o = verdicts(ok.stdout);
  assert.deepEqual(
    [o.r19.verdict, o.r19.overOutside, o.r10.verdict],
    ["PASS", 0, "PASS"],
    ok.stdout
  );
});

test("a pod whose walk stopped at its bound is UNKNOWN, walk-incomplete, and its walk's cost is shown", () => {
  const w = podWorld();
  const { dir, commits } = repo(HISTORY);
  checkout(dir, commits[0], path.join(w.roots, "a", "legion"));
  fs.mkdirSync(path.join(w.roots, "z", "y", "x"), { recursive: true });
  // The walk reads the roots, a, z and the checkout, finds the checkout, and stops before y and x.
  w.e = { ...w.e, CODEGRAPH_BASES_CENSUS_WALK_DIRS: "4" };
  pass(w);
  const c = cluster();
  c.pods("issue-cluster", "legion", [["legion-a", "Running", w.start - 30_000, asLegionLog(w)]]);
  c.pods("session-cluster", "agent-sessions", []);
  const r = c.census();
  const v = verdicts(r.stdout);
  assert.deepEqual([v.r10.verdict, v.r10.worktreesRead, r.code], ["UNKNOWN", 1, 3], r.stdout);
  assert.match(
    podLine(r.stdout, "issue-cluster/legion/legion-a"),
    /c-r10-count UNKNOWN \(repository 1146927990: walk-incomplete .*; walk incomplete \d+ ms 4 dirs$/
  );
});
