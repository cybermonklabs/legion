// The pod's own census lines (lib/census.mjs), which the gc loop writes to the container log for the f2 census after
// the rollout (c-r10-count, c-r19's census arm). Each row reads what the real tool wrote to its log file, with a
// parser of its own, and checks it against what the row did: a full build it forced, a worktree it named and hid, a
// store it seeded over its limit, a path and a file name it planted.
import assert from "node:assert/strict";
import { execFileSync, spawnSync } from "node:child_process";
import fs from "node:fs";
import path from "node:path";
import { test } from "node:test";
import { writeWhole } from "../lib/census.mjs";
import { processAlive } from "../lib/holds.mjs";
import { HISTORY } from "./flow-helpers.mjs";
import { env, FAKE_CLI, git, repo, run, TOOL, tmpdir } from "./helpers.mjs";
import { fakeBase, gen, holdBase, MiB } from "./store-helpers.mjs";

const LEGION_ID = "1146927990";
const AGENT_INFRA_ID = "1418087578";

// A row's pod: its own walk roots, log file and census directory, and a pod that started a minute ago.
function pod(extra = {}) {
  const roots = tmpdir("cgb-census-roots.");
  const log = path.join(tmpdir("cgb-census-log."), "container.log");
  const e = env({
    CODEGRAPH_BASES_CENSUS_ROOTS: roots,
    CODEGRAPH_BASES_CENSUS_LOG: log,
    CODEGRAPH_BASES_POD_START: new Date(Date.now() - 60_000).toISOString(),
    ...extra,
  });
  return { e, roots, log };
}

// A checkout of source at dir (inside the pod's roots), with source's origin URL.
function checkout(source, commit, dir) {
  fs.mkdirSync(path.dirname(dir), { recursive: true });
  execFileSync("git", ["clone", "--quiet", "--no-checkout", source, dir], { stdio: "ignore" });
  git(dir, "checkout", "--quiet", "--detach", commit);
  git(dir, "remote", "set-url", "origin", git(source, "config", "--get", "remote.origin.url"));
  return dir;
}

// One pass's report, written where the loop writes it; returns this pass's lines as { field: value }, parsed here.
function pass(p) {
  const before = fs.existsSync(p.log) ? fs.readFileSync(p.log, "utf8").length : 0;
  const r = run(["census-report", "--log"], p.e);
  assert.equal(r.code, 0, `${r.stdout}${r.stderr}`);
  const text = fs.readFileSync(p.log, "utf8").slice(before);
  return text
    .split("\n")
    .filter((l) => l.startsWith("codegraph-census/1 "))
    .map((l) =>
      Object.fromEntries(
        l
          .split(" ")
          .slice(1)
          .map((kv) => kv.split("="))
      )
    );
}

function lineOf(lines, repoId) {
  const found = lines.filter((l) => l.repo === repoId);
  assert.equal(found.length, 1, `one line for repository ${repoId}: ${JSON.stringify(lines)}`);
  return found[0];
}

test("a full build forced in a listed worktree after the pod started counts 1, and stays counted after the worktree goes", () => {
  const p = pod();
  const { dir, commits } = repo(HISTORY);
  const wt = checkout(dir, commits[0], path.join(p.roots, "src", "legion"));
  const control = lineOf(pass(p), LEGION_ID);
  assert.deepEqual(
    [control["full-builds"], control.worktrees, control.read, control.walk],
    ["0", "1", "1", "complete"],
    "CONTROL: the walk finds the worktree, which holds no index and no full build"
  );
  execFileSync(FAKE_CLI, ["init", wt], { stdio: "ignore" });
  const built = lineOf(pass(p), LEGION_ID);
  assert.equal(built["full-builds"], "1", "the forced full build counts 1");
  assert.deepEqual([built.worktrees, built.read], ["1", "1"]);
  fs.rmSync(wt, { recursive: true, force: true });
  const gone = lineOf(pass(p), LEGION_ID);
  assert.deepEqual(
    [gone["full-builds"], gone.worktrees, gone.read, gone.earlier],
    ["1", "0", "0", "1"],
    "a full build stays counted after its worktree is removed"
  );
});

test("an index built before the pod started counts 0", () => {
  const p = pod({ CODEGRAPH_BASES_POD_START: new Date(Date.now() + 60_000).toISOString() });
  const { dir, commits } = repo(HISTORY);
  const wt = checkout(dir, commits[0], path.join(p.roots, "work", "legion"));
  execFileSync(FAKE_CLI, ["init", wt], { stdio: "ignore" });
  const line = lineOf(pass(p), LEGION_ID);
  assert.deepEqual([line["full-builds"], line.read], ["0", "1"]);
});

test("a worktree that a receipt names and the census cannot read is counted as named and unread", () => {
  const p = pod();
  const { dir, commits } = repo(HISTORY);
  const seen = checkout(dir, commits[0], path.join(p.roots, "src", "seen"));
  // Outside the walk's roots: the pod step names it, the walk cannot find it.
  const hidden = checkout(dir, commits[0], path.join(tmpdir("cgb-census-elsewhere."), "hidden"));
  for (const wt of [seen, hidden]) {
    const r = run(["prepare", wt], p.e);
    assert.ok(r.json && r.json.state !== "unlisted", `the pod step ran: ${r.stdout}${r.stderr}`);
  }
  const line = lineOf(pass(p), LEGION_ID);
  assert.equal(line.receipts, "2", "both worktrees are named by the pod step");
  assert.equal(line["named-unread"], "1", "the hidden worktree is named and not read");
  assert.deepEqual([line.worktrees, line.read], ["1", "1"]);
  // A worktree that the walk finds and whose index it cannot read.
  fs.mkdirSync(path.join(seen, ".codegraph"));
  fs.writeFileSync(path.join(seen, ".codegraph", "codegraph.db"), "not a database");
  const broken = lineOf(pass(p), LEGION_ID);
  assert.deepEqual(
    [broken.worktrees, broken.read, broken["named-unread"]],
    ["1", "0", "2"],
    "an unreadable index is not read"
  );
});

test("a seeded store over its limit is over outside the exception; a read holding a base puts it inside, for one hour", async () => {
  const p = pod();
  const store = p.e.CODEGRAPH_BASES_STORE;
  // Three unheld bases of 1 MiB: 3 MiB against a limit of twice the largest, 2 MiB.
  fakeBase(store, gen(1), 1, MiB);
  fakeBase(store, gen(2), 2, MiB);
  fakeBase(store, gen(3), 3, MiB);
  const over = lineOf(pass(p), LEGION_ID);
  assert.deepEqual(
    [over.over, over.exception],
    ["1", "0"],
    "over the limit, outside the exception"
  );
  assert.ok(Number(over.bytes) > Number(over.limit), `${over.bytes} > ${over.limit}`);
  assert.equal(over.limit, String(2 * MiB));
  const read = await holdBase(store, gen(1));
  try {
    const held = lineOf(pass(p), LEGION_ID);
    assert.deepEqual([held.over, held.exception], ["1", "1"], "a read holds an older base");
  } finally {
    read.child.kill("SIGTERM");
    await read.ended;
  }
  const after = lineOf(pass(p), LEGION_ID);
  assert.deepEqual(
    [after.over, after.exception],
    ["1", "1"],
    "within one hour after the hold ended"
  );
  // The record of the last hold, moved back past the hour.
  const holds = path.join(`${store}.census`, "holds.json");
  fs.writeFileSync(
    holds,
    JSON.stringify({ [LEGION_ID]: new Date(Date.now() - 61 * 60_000).toISOString() })
  );
  const late = lineOf(pass(p), LEGION_ID);
  assert.deepEqual(
    [late.over, late.exception],
    ["1", "0"],
    "one hour after the hold, outside again"
  );
});

test("a line holds no path, file name or private repository name that the pod has", () => {
  const p = pod();
  const { dir, commits } = repo(
    [{ "planted_symbol_file.ts": "export const plantedSymbol = 1;\n" }],
    {
      origin: "https://github.com/theorem-labs/agent-infra.git",
    }
  );
  const wt = checkout(dir, commits[0], path.join(p.roots, "src", "planted-private-checkout"));
  execFileSync(FAKE_CLI, ["init", wt], { stdio: "ignore" });
  const r = run(["prepare", wt], p.e);
  assert.ok(r.json, r.stdout + r.stderr);
  const line = lineOf(pass(p), AGENT_INFRA_ID);
  assert.equal(line["full-builds"], "1", "CONTROL: the line is about the planted worktree");
  const text = fs.readFileSync(p.log, "utf8");
  for (const planted of [
    "planted-private-checkout",
    "planted_symbol_file",
    "plantedSymbol",
    "agent-infra",
    "theorem-labs",
    p.roots,
  ])
    assert.ok(!text.includes(planted), `the log holds ${planted}: ${text}`);
  assert.ok(!/\/(?!1 )/.test(text), `the log holds a slash other than the prefix's: ${text}`);
});

test("a pass that finds no repository writes one line for the pod, and no line goes out with the report off", () => {
  const p = pod();
  const lines = pass(p);
  assert.equal(lines.length, 1, JSON.stringify(lines));
  assert.deepEqual([lines[0].repo, lines[0].worktrees, lines[0].walk], ["none", "0", "complete"]);
  const off = run(["census-report", "--log"], { ...p.e, CODEGRAPH_BASES_CENSUS_LOG: "off" });
  assert.equal(off.code, 0, off.stderr);
  assert.equal(off.json.route, "off");
  assert.equal(fs.readFileSync(p.log, "utf8").split("\n").filter(Boolean).length, 1);
});

// What a terminal receives from the command after the script on its command line, run on a pseudo-terminal with
// python3's pty (the image's codegraph needs python3 too): the bytes on stdout, as the pod's container runtime reads them.
// With CENSUS_TEST_FULL=1 the command starts on a terminal whose output queue is full (written to until the kernel
// refused more), and nothing reads it for three seconds: as when the runtime falls behind while omp draws.
const ON_A_TERMINAL = `import os, pty, sys, time
full = os.environ.get("CENSUS_TEST_FULL") == "1"
pid, fd = pty.fork()
if pid == 0:
    if full:
        os.set_blocking(1, False)
        try:
            while True:
                os.write(1, b"." * 1024)
        except BlockingIOError:
            pass
        os.set_blocking(1, True)
    os.execv(sys.argv[1], sys.argv[1:])
if full:
    time.sleep(3)
seen = b""
while True:
    try:
        chunk = os.read(fd, 65536)
    except OSError:
        break
    if not chunk:
        break
    seen += chunk
os.waitpid(pid, 0)
sys.stdout.buffer.write(seen)
`;

// census-report --log on a terminal: what the terminal got, the census line, the bytes around the line, and the
// framing those bytes must be (a container runtime ends a log record at a newline alone; the terminal driver sends
// the newline as \r\n).
function reportOnATerminal(extra = {}) {
  const p = pod({ CODEGRAPH_BASES_CENSUS_LOG: "/dev/tty", ...extra });
  const args = [
    process.execPath,
    "--disable-warning=ExperimentalWarning",
    TOOL,
    "census-report",
    "--log",
  ];
  const r = spawnSync("python3", ["-I", "-c", ON_A_TERMINAL, ...args], {
    env: p.e,
    encoding: "latin1",
    timeout: 30_000,
  });
  assert.equal(r.status, 0, `python3 ran the report on a terminal: ${r.error ?? ""}${r.stderr}`);
  const seen = r.stdout;
  const tail = JSON.stringify(seen.slice(-400));
  assert.match(seen, /"route":"terminal"/, `the report wrote its lines to the terminal: ${tail}`);
  const osc = "\x1b]6812;";
  const at = seen.indexOf(`${osc}codegraph-census/1 `);
  const end = seen.indexOf("\x1b\\", at);
  assert.ok(at >= 0 && end > at, `CONTROL: the terminal got a census line: ${tail}`);
  const line = seen.slice(at + osc.length, end);
  const framed = seen.slice(Math.max(0, at - 5), end + 6);
  return { seen, line, framed, framing: `\x1b7\x1b[A${osc}${line}\x1b\\\r\n\x1b8` };
}

test("on a terminal each line ends in a newline, so the log takes it at once, inside a cursor save that leaves the screen as it was", () => {
  const { line, framed, framing } = reportOnATerminal();
  assert.equal(framed, framing, "save, up one row, the line, a newline, restore");
  assert.match(line, / repo=none .* walk=complete /);
});

test("a terminal whose output queue is full gets the whole line once the queue drains, never part of it", () => {
  const { seen, line, framed, framing } = reportOnATerminal({ CENSUS_TEST_FULL: "1" });
  assert.ok(
    seen.startsWith(".".repeat(1024)),
    "CONTROL: the queue was filled before the report started"
  );
  assert.equal(framed, framing, "the line whole, in its save and restore");
  assert.match(line, / repo=none .* walk=complete /);
});

test("a write that stops short is followed by writes for the rest, and one that makes no progress is an error", () => {
  const text = `${"census ".repeat(40)}\n`;
  const got = [];
  writeWhole(7, text, (fd, bytes, offset, length) => {
    assert.equal(fd, 7);
    const n = Math.min(length, 13);
    got.push(Buffer.from(bytes.subarray(offset, offset + n)));
    return n;
  });
  assert.ok(got[0].length < Buffer.byteLength(text), "CONTROL: the fake write stopped short");
  assert.equal(Buffer.concat(got).toString(), text, "the rest went out in further writes");
  assert.throws(() => writeWhole(7, text, () => 0), { code: "ESHORT" });
});

test("the gc loop writes its lines to the log after each pass", async () => {
  const p = pod({ CODEGRAPH_BASES_GC_LOOP: "", CODEGRAPH_BASES_GC_INTERVAL_MS: "300" });
  const store = p.e.CODEGRAPH_BASES_STORE;
  fs.mkdirSync(store, { recursive: true });
  const started = run(["gc-loop", "--ensure"], p.e);
  assert.equal(started.json?.state, "started", started.stdout + started.stderr);
  const census = () =>
    fs.existsSync(p.log)
      ? fs
          .readFileSync(p.log, "utf8")
          .split("\n")
          .filter((l) => l.startsWith("codegraph-census/1 "))
      : [];
  const stateFile = path.join(store, "gc-loop.json");
  let loop = null;
  try {
    const deadline = Date.now() + 30_000;
    while (Date.now() < deadline && census().length < 2)
      await new Promise((resolve) => setTimeout(resolve, 100));
    loop = JSON.parse(fs.readFileSync(stateFile, "utf8"));
    const lines = census();
    assert.ok(lines.length >= 2, `two passes wrote ${lines.length} lines`);
    assert.ok(new Set(lines.map((l) => l.split(" ")[1])).size >= 2, "from two passes");
    assert.equal(loop.lastReport?.route, "stream", JSON.stringify(loop.lastReport));
    // The loop's CPU priority as the kernel reads it: field 19 of /proc/<pid>/stat, nice.
    const stat = fs.readFileSync(`/proc/${loop.pid}/stat`, "utf8");
    const nice = Number(stat.slice(stat.lastIndexOf(")") + 2).split(" ")[16]);
    assert.equal(nice, 19, "the loop runs at the lowest CPU priority");
  } finally {
    // The loop ends once its store is gone.
    fs.rmSync(store, { recursive: true, force: true });
    const deadline = Date.now() + 15_000;
    while (loop && processAlive(loop.pid, loop.startTicks) && Date.now() < deadline)
      await new Promise((resolve) => setTimeout(resolve, 100));
  }
  assert.ok(!processAlive(loop.pid, loop.startTicks), "the loop ended with its store");
});

test("a line shows what the walk cost, and a walk cut short at its bound says incomplete", () => {
  const p = pod();
  // The roots and three directories under them: the walk reads four directories.
  for (const d of ["a/b", "c"]) fs.mkdirSync(path.join(p.roots, d), { recursive: true });
  const whole = lineOf(pass(p), "none");
  assert.deepEqual([whole.walk, whole["walk-dirs"]], ["complete", "4"]);
  assert.match(whole["walk-ms"], /^[0-9]+$/);
  const cut = lineOf(pass({ ...p, e: { ...p.e, CODEGRAPH_BASES_CENSUS_WALK_DIRS: "2" } }), "none");
  assert.deepEqual([cut.walk, cut["walk-dirs"]], ["incomplete", "2"]);
});
