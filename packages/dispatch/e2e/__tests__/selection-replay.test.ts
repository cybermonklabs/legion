/** `e2e/tools/selection-replay.ts`: how it reads a run (the BEP, the reports, the selection), how
 *  it turns a change into UNKNOWN or a resolved figure, how it judges the content-edit controls and
 *  sums the changes, and how it makes each change's patch in a repository of the test's own. Each
 *  of the three readings a wrong figure would hide is held by a check that a deliberately wrong
 *  implementation fails in the same file: an all-cached BEP read as executed, a change that does
 *  not apply read as zero, and an empty selection read as zero rows when the selection failed. */

import { afterAll, beforeAll, describe, expect, test } from "bun:test";
import {
  existsSync,
  mkdirSync,
  mkdtempSync,
  readdirSync,
  readFileSync,
  rmSync,
  writeFileSync,
} from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { fileURLToPath } from "node:url";
import { versionControlEnvironment } from "@legion/test-fixtures/version-control-environment";
import { gitBinary } from "@legion/test-fixtures/version-control-tools";

import * as selectionReplay from "../tools/selection-replay";
import {
  type Change,
  type ChangeResult,
  classify,
  controlEdit,
  importersOf,
  judgeControl,
  prepareChange,
  type RunRecord,
  readBep,
  readChanges,
  reportRowSeconds,
  resolveChange,
  summarize,
} from "../tools/selection-replay";
import { rowLimit, runBounded } from "./bounded-subprocess";

const fixtures = fileURLToPath(new URL("./fixtures/selection-replay/", import.meta.url));
const fixture = (name: string) => readFileSync(join(fixtures, name), "utf8");
const tool = fileURLToPath(new URL("../tools/selection-replay.ts", import.meta.url));

const root = mkdtempSync(join(tmpdir(), "selection-replay-test-"));
// The rows leave a few repositories of their own; on a loaded machine their removal outlasts the
// hook's default of five seconds, which would fail a run whose rows all passed.
afterAll(() => rmSync(root, { force: true, recursive: true }), 60_000);
let made = 0;
const scratch = () => {
  const dir = join(root, String(made++));
  mkdirSync(dir, { recursive: true });
  return dir;
};

/** The git binary `git` on PATH runs (`gitBinary`), read under this process's HOME. Each
 *  repository below runs git under a HOME of the row's, and so does the replay, which runs on this
 *  process's own Bun (`process.execPath`) and takes this git as `--git`: under such a HOME a
 *  version manager's shim of either finds no version and exits before the program runs. Only
 *  the describes whose rows run git read it (`readRealGit`), so a host with no git fails those
 *  alone. */
let realGit = "";
const readRealGit = () =>
  beforeAll(async () => {
    realGit = await gitBinary(root);
  });

const shard11 = "//packages/dispatch:e2e_pull_request_shard_11";
const shard12 = "//packages/dispatch:e2e_pull_request_shard_12";
const stub101 = "//packages/dispatch:e2e_pull_request_shard_101";
const shard13 = "//packages/dispatch:e2e_pull_request_shard_13";

type Classify = typeof classify;
type Resolve = typeof resolveChange;

/** Throws unless `read` sees every result of an all-cached BEP as reused: one a disk cache served
 *  (cachedRemotely) and one the Bazel server already held (cachedLocally). */
function checkCachedIsReused(read: Classify): void {
  const seen = read(readBep(fixture("bep-cached.jsonl")), [shard11, stub101]);
  if (seen.executed.length !== 0 || seen.missing.length !== 0 || seen.reused.length !== 2) {
    throw new Error(`an all-cached BEP read as ${JSON.stringify(seen)}`);
  }
}

/** Throws unless a change whose diff does not apply is UNKNOWN, with the cause, and never zero. */
function checkUnappliedIsUnknown(resolve: Resolve): void {
  const result = resolve({
    applyError: "error: patch failed: e2e/test.ts:4",
    jobExit: 0,
    reports: {},
  });
  if (result.kind !== "unknown" || !result.cause.includes("patch failed")) {
    throw new Error(`a change that does not apply read as ${JSON.stringify(result)}`);
  }
}

/** Throws unless an empty selection is zero rows where the selection succeeded, and UNKNOWN where
 *  it failed. */
function checkEmptySelectionNeedsASelection(resolve: Resolve): void {
  const succeeded = resolve({ jobExit: 0, reports: {}, selectExit: 0, selected: [] });
  if (
    succeeded.kind !== "resolved" ||
    succeeded.executed.length !== 0 ||
    succeeded.executedSeconds !== 0
  ) {
    throw new Error(`a successful empty selection read as ${JSON.stringify(succeeded)}`);
  }
  const failed = resolve({
    jobExit: 0,
    reports: {},
    selectCause: "::error::UNKNOWN: the change touches 2 file(s)",
    selectExit: 1,
    selected: [],
  });
  if (failed.kind !== "unknown" || !failed.cause.includes("UNKNOWN: the change touches")) {
    throw new Error(`a failed empty selection read as ${JSON.stringify(failed)}`);
  }
}

describe("the BEP: a cached result is reuse, anything else executed", () => {
  test("every result of an all-cached BEP is reused", () => checkCachedIsReused(classify));

  test("control: a reader that sees only cachedLocally reads the disk cache's hit as executed", () => {
    const onlyLocal: Classify = (bep, selected) => {
      const real = classify(bep, selected);
      return {
        ...real,
        executed: [...real.executed, shard11],
        reused: real.reused.filter((label) => label !== shard11),
      };
    };
    expect(() => checkCachedIsReused(onlyLocal)).toThrow(/an all-cached BEP read as/);
  });

  test("an executed result, a failed one, a cached one and a selected target with no result", () => {
    const seen = classify(readBep(fixture("bep-mixed.jsonl")), [
      shard11,
      shard12,
      stub101,
      shard13,
    ]);
    expect(seen).toEqual({ executed: [shard11, shard12], missing: [shard13], reused: [stub101] });
  });

  test("a line that is no JSON is a refusal, not an empty run", () => {
    expect(() => readBep(`${fixture("bep-cached.jsonl")}{"id":`)).toThrow(
      /line 7 of the BEP is not JSON/
    );
  });
});

describe("a change's figure, or UNKNOWN with its cause", () => {
  const ran = (more: Partial<RunRecord>): RunRecord => ({
    bazelExit: "3",
    bep: fixture("bep-mixed.jsonl"),
    jobExit: 0,
    reports: {
      e2e_pull_request_shard_11: JSON.parse(fixture("report.json")),
      e2e_pull_request_shard_12: { config: {}, stats: {}, suites: [] },
    },
    selectExit: 0,
    selected: [shard11, shard12, stub101],
    universeBase: [shard11, shard12, stub101],
    universeHead: [shard11, shard12, stub101],
    ...more,
  });

  test("a change whose diff does not apply is UNKNOWN", () =>
    checkUnappliedIsUnknown(resolveChange));

  test("control: a resolver that counts a change it could not apply as zero is caught", () => {
    const zero: Resolve = (run) =>
      run.applyError === undefined
        ? resolveChange(run)
        : {
            executed: [],
            executedSeconds: 0,
            kind: "resolved",
            noRows: [],
            onlyBase: [],
            onlyHead: [],
            reused: [],
            rowSeconds: {},
            selected: [],
          };
    expect(() => checkUnappliedIsUnknown(zero)).toThrow(/a change that does not apply read as/);
  });

  test("an empty selection is zero rows only where the selection succeeded", () =>
    checkEmptySelectionNeedsASelection(resolveChange));

  test("control: a resolver that reads every empty selection as zero rows is caught", () => {
    const emptyIsZero: Resolve = (run) =>
      run.selected?.length === 0 ? resolveChange({ ...run, selectExit: 0 }) : resolveChange(run);
    expect(() => checkEmptySelectionNeedsASelection(emptyIsZero)).toThrow(
      /a failed empty selection read as/
    );
  });

  test("a failed Job, a run with no selection result and a selected target with no result are UNKNOWN", () => {
    expect(
      resolveChange(ran({ jobCause: "setup failed in the pod: fetch bazelisk", jobExit: 2 }))
    ).toEqual({
      cause: "the run failed (browser-job.sh exit 2): setup failed in the pod: fetch bazelisk",
      kind: "unknown",
    });
    expect(resolveChange(ran({ selectExit: undefined }))).toEqual({
      cause: "the run wrote no selection result",
      kind: "unknown",
    });
    expect(resolveChange(ran({ selected: [shard11, shard13] }))).toEqual({
      cause: `the run left 1 selected target with no result: ${shard13}`,
      kind: "unknown",
    });
    expect(resolveChange(ran({ bep: undefined }))).toEqual({
      cause: "the selection named 3 targets and the run wrote no BEP",
      kind: "unknown",
    });
  });

  test("an executed target that failed is executed, with the row-seconds its own report gives", () => {
    const result = resolveChange(
      ran({
        universeHead: [shard11, shard12, stub101, shard13],
        universeBase: [shard11, shard12, stub101],
      })
    );
    expect(result).toEqual({
      executed: [shard11, shard12],
      executedSeconds: 11,
      kind: "resolved",
      noRows: [shard12],
      onlyBase: [],
      onlyHead: [shard13],
      reused: [stub101],
      rowSeconds: { [shard11]: 11, [shard12]: 0 },
      selected: [shard11, shard12, stub101],
    });
  });

  // An executed target's row-seconds come from its own report, so one with no Playwright report
  // has unknown row-seconds, never zero; a reused target needs none.
  test("an executed target with no Playwright report is UNKNOWN, and a reused one is zero", () => {
    const bep = (cachedLocally: boolean) =>
      JSON.stringify({ id: { testResult: { label: shard11 } }, testResult: { cachedLocally } });
    const one = (reports: Record<string, unknown>, cached = false) =>
      resolveChange({
        bazelExit: "0",
        bep: bep(cached),
        jobExit: 0,
        reports,
        selectExit: 0,
        selected: [shard11],
      });
    const valid = one({ e2e_pull_request_shard_11: JSON.parse(fixture("report.json")) });
    expect(valid.kind === "resolved" ? valid.executedSeconds : valid).toBe(11);
    const missing = one({});
    const malformed = one({ e2e_pull_request_shard_11: { not: "a report" } });
    const unparsed = one({ e2e_pull_request_shard_11: null });
    for (const result of [missing, malformed, unparsed]) {
      expect(result).toEqual({
        cause: `the run executed 1 target and left no Playwright report for it, so its row-seconds are unknown: ${shard11}`,
        kind: "unknown",
      });
    }
    const reused = one({}, true);
    expect(reused.kind === "resolved" ? [reused.reused, reused.executedSeconds] : reused).toEqual([
      [shard11],
      0,
    ]);
    const change = (sha: string): Change => ({
      number: undefined,
      parents: ["0".repeat(40)],
      set: "last100",
      sha: sha.repeat(40),
      subject: sha,
    });
    const [summary] = summarize(
      [missing, malformed, reused].map((result, index) => ({
        change: change(String(index + 1)),
        mode: "revert" as const,
        result,
      })),
      { last100: 3 },
      11
    );
    expect([summary.unknown.length, summary.resolved, summary.executedShare]).toEqual([2, 1, 0]);
  });

  test("a test Bazel never ran (aborted, no testResult) is no result, and the change UNKNOWN", () => {
    const aborted = JSON.stringify({
      aborted: { description: "", reason: "INCOMPLETE" },
      id: { testResult: { label: shard11 } },
    });
    expect(readBep(aborted).has(shard11)).toBe(false);
    expect(resolveChange(ran({ bep: aborted, selected: [shard11] }))).toEqual({
      cause: `the run left 1 selected target with no result: ${shard11}`,
      kind: "unknown",
    });
  });

  test("a run whose bazel test exited other than 0 or 3 is UNKNOWN", () => {
    expect(resolveChange(ran({ bazelExit: "1" }))).toEqual({
      cause: "bazel test exited 1, so the selected targets were not all tested",
      kind: "unknown",
    });
    expect(resolveChange(ran({ bazelExit: undefined }))).toEqual({
      cause: "the selection named 3 targets and the run wrote no bazel exit",
      kind: "unknown",
    });
  });
});

describe("row-seconds, as docs/testing/what-a-spec-costs-the-browser-lane.md counts them", () => {
  test("every attempt but a skipped one, in every nested suite", () => {
    expect(reportRowSeconds(JSON.parse(fixture("report.json")))).toBe(11);
  });
});

describe("the content-edit controls", () => {
  const result = (selected: string[], executed: string[]): ChangeResult => ({
    executed,
    executedSeconds: 0,
    kind: "resolved",
    noRows: [],
    onlyBase: [],
    onlyHead: [],
    reused: selected.filter((label) => !executed.includes(label)),
    rowSeconds: {},
    selected,
  });
  const all = [shard11, shard12, stub101];

  test("the witness edit passes where every target is selected and only the witness group executes", () => {
    expect(judgeControl(result(all, [shard12]), { executed: [shard12], selected: all })).toEqual(
      []
    );
  });

  test("a group that executed without a witness spec fails the witness edit and is named", () => {
    expect(
      judgeControl(result(all, [shard12, stub101]), { executed: [shard12], selected: all })
    ).toEqual([`executed ${stub101}, which the edit does not reach`]);
  });

  test("a target left out of the selection fails it", () => {
    expect(
      judgeControl(result([shard11, shard12], [shard12]), { executed: [shard12], selected: all })
    ).toEqual([`did not select ${stub101}`]);
  });

  test("an expectation of no executed target can never fail, so it fails, though targets the cache cannot serve ran", () => {
    expect(judgeControl(result(all, []), { executed: [], selected: all })).toEqual([
      "expects no executed target, so it shows nothing",
    ]);
    expect(
      judgeControl(result(all, [stub101]), { executed: [], selected: all, unreusable: [stub101] })
    ).toEqual(["expects no executed target, so it shows nothing"]);
  });

  test("the e2e/test.ts edit executes every selected target", () => {
    expect(judgeControl(result(all, all), { executed: "all", selected: all })).toEqual([]);
    expect(
      judgeControl(result(all, [shard11, shard12]), { executed: "all", selected: all })
    ).toEqual([`did not execute ${stub101}, which the edit reaches`]);
  });

  test("a selected target the fill's cache cannot serve executes in every control, and is expected", () => {
    const executed = [shard12, stub101];
    expect(
      judgeControl(result(all, executed), {
        executed: [shard12],
        selected: all,
        unreusable: [stub101],
      })
    ).toEqual([]);
    expect(
      judgeControl(result(all, [shard12]), {
        executed: [shard12],
        selected: all,
        unreusable: [stub101],
      })
    ).toEqual([`did not execute ${stub101}, which the edit reaches`]);
  });

  test("the targets a BEP's targetConfigured tags external or no-cache are never reused", () => {
    const configured = (label: string, tag: string[]) =>
      JSON.stringify({ configured: { tag }, id: { targetConfigured: { label } } });
    const bep = [
      configured(shard11, ["browser", "external", "no-sandbox"]),
      configured(shard12, ["browser", "no-cache"]),
      configured(stub101, ["browser", "cpu:4"]),
    ].join("\n");
    expect([...selectionReplay.unreusableTargets(bep)].sort()).toEqual([shard11, shard12]);
  });

  test("an UNKNOWN control fails with its cause", () => {
    expect(
      judgeControl({ cause: "the selection failed (exit 1)", kind: "unknown" }, { executed: "all" })
    ).toEqual(["UNKNOWN: the selection failed (exit 1)"]);
  });
});

describe("the specs an edited module reaches, read from their imports", () => {
  test("only the specs whose imports reach the module, through any chain", () => {
    const dir = scratch();
    const files: Record<string, string> = {
      "e2e/concurrent-witness.e2e.ts":
        'import { test } from "./test";\nimport { rows } from "./witness/rows";\n',
      "e2e/inbox-threads.e2e.ts": "import { expect, test } from './test';\n",
      "e2e/later.e2e.ts": 'const witness = await import("./witness/index.js");\n',
      "e2e/table.stub.e2e.ts": 'export { x } from "./test.ts";\nimport "@playwright/test";\n',
      "e2e/test.ts": 'import { readFile } from "node:fs";\n',
      "e2e/witness/index.ts": 'export * from "./rows";\n',
      "e2e/witness/rows.ts": 'import { runWitness } from "./run";\n',
      "e2e/witness/run.ts": "export const runWitness = 1;\n",
    };
    for (const [path, text] of Object.entries(files)) {
      mkdirSync(join(dir, path, ".."), { recursive: true });
      writeFileSync(join(dir, path), text);
    }
    const specs = [
      "e2e/concurrent-witness.e2e.ts",
      "e2e/inbox-threads.e2e.ts",
      "e2e/later.e2e.ts",
      "e2e/table.stub.e2e.ts",
    ];
    expect(importersOf(dir, "e2e/witness/run.ts", specs)).toEqual([
      "e2e/concurrent-witness.e2e.ts",
      "e2e/later.e2e.ts",
    ]);
    expect(importersOf(dir, "e2e/test.ts", specs)).toEqual([
      "e2e/concurrent-witness.e2e.ts",
      "e2e/inbox-threads.e2e.ts",
      "e2e/table.stub.e2e.ts",
    ]);
  });
});

describe("the sums over the changes", () => {
  const change = (set: string, sha: string): Change => ({
    number: undefined,
    parents: ["0".repeat(40)],
    set,
    sha,
    subject: sha,
  });
  const resolved = (executedSeconds: number, onlyHead: string[] = []): ChangeResult => ({
    executed: executedSeconds > 0 ? [shard11] : [],
    executedSeconds,
    kind: "resolved",
    noRows: [],
    onlyBase: [],
    onlyHead,
    reused: [],
    rowSeconds: {},
    selected: [shard11],
  });

  test("the zero-row count, the UNKNOWN count and the executed share of each set's resolved changes", () => {
    const summary = summarize(
      [
        { change: change("last100", "a".repeat(40)), mode: "revert", result: resolved(0) },
        {
          change: change("last100", "b".repeat(40)),
          mode: "revert",
          result: resolved(500, [shard13]),
        },
        {
          change: change("last100", "c".repeat(40)),
          mode: "forward",
          result: { cause: "the revert does not apply", kind: "unknown" },
        },
        { change: change("today", "d".repeat(40)), mode: "revert", result: resolved(0) },
      ],
      { last100: 4, today: 1 },
      1000
    );
    expect(summary).toEqual([
      {
        changesWithAddedOrDeletedTargets: 1,
        changesWithUnrunnable: 0,
        executedSeconds: 500,
        executedShare: 0.25,
        forward: 1,
        planned: 4,
        resolved: 2,
        revert: 2,
        set: "last100",
        targetsWithNoRows: 0,
        unknown: [{ cause: "the revert does not apply", sha: "c".repeat(40) }],
        unrunnable: [],
        zeroRow: 1,
      },
      {
        changesWithAddedOrDeletedTargets: 0,
        changesWithUnrunnable: 0,
        executedSeconds: 0,
        executedShare: 0,
        forward: 0,
        planned: 1,
        resolved: 1,
        revert: 1,
        set: "today",
        targetsWithNoRows: 0,
        unknown: [],
        unrunnable: [],
        zeroRow: 1,
      },
    ]);
  });

  test("with no lane measured the share is unknown, not zero", () => {
    const [summary] = summarize(
      [{ change: change("last100", "a".repeat(40)), mode: "revert", result: resolved(10) }],
      { last100: 1 },
      undefined
    );
    expect(summary.executedShare).toBeUndefined();
  });
});

describe("changes.json", () => {
  test("each set's changes in order, with their parents", () => {
    expect(
      readChanges(fixture("changes.json")).map(({ number, set, sha }) => ({ number, set, sha }))
    ).toEqual([
      { number: undefined, set: "today", sha: "1".repeat(40) },
      { number: 10055, set: "last100", sha: "2".repeat(40) },
    ]);
  });

  test("a change with no full sha is refused by name", () => {
    expect(() => readChanges('{"last100": [{"sha": "abc", "parents": []}]}')).toThrow(
      /last100\[0\]\.sha "abc" is not a 40-hex commit/
    );
  });
});

describe("each change's patch, against the base", () => {
  readRealGit();
  // Each row runs a dozen git commands one after another; on a loaded machine they outlast the
  // runner's default of five seconds. The minute is their whole bound, not one command's.
  const gitRows = 60_000;
  /** A repository of the test's own: `steps` are commits, each a map of path to text (null
   *  deletes); answers a git runner, the repository and each commit's sha. */
  function history(...steps: readonly Record<string, string | null>[]) {
    const dir = scratch();
    const repo = join(dir, "repo");
    mkdirSync(repo);
    const env = { PATH: process.env.PATH ?? "", ...versionControlEnvironment(join(dir, "home")) };
    const git = (...args: string[]) => {
      const run = Bun.spawnSync(
        [
          realGit,
          "-c",
          "user.name=Legion Test",
          "-c",
          "user.email=legion-test@example.invalid",
          ...args,
        ],
        {
          cwd: repo,
          env,
          stderr: "pipe",
          stdout: "pipe",
        }
      );
      if (!run.success) throw new Error(`git ${args.join(" ")}: ${run.stderr.toString()}`);
      return run.stdout.toString().trim();
    };
    git("init", "-q");
    const shas: string[] = [];
    for (const step of steps) {
      for (const [path, text] of Object.entries(step)) {
        if (text === null) rmSync(join(repo, path));
        else {
          mkdirSync(join(repo, path, ".."), { recursive: true });
          writeFileSync(join(repo, path), text);
        }
      }
      git("add", "-A");
      git("commit", "-qm", `step ${shas.length}`);
      shas.push(git("rev-parse", "HEAD"));
    }
    return { env, git, repo, shas };
  }
  const changeAt = (shas: string[], index: number): Change => ({
    number: undefined,
    parents: [shas[index - 1]],
    set: "last100",
    sha: shas[index],
    subject: `step ${index}`,
  });

  test(
    "a change in the base's history is replayed as its revert",
    () => {
      const { env, repo, shas } = history(
        { "a.txt": "one\n" },
        { "a.txt": "two\n" },
        { "b.txt": "later\n" }
      );
      const prepared = prepareChange(repo, shas[2], changeAt(shas, 1), realGit, env);
      expect(prepared.mode).toBe("revert");
      expect(prepared.error).toBeUndefined();
      expect(prepared.patch).toContain("-two\n+one\n");
      expect(prepared.patch).not.toContain("b.txt");
    },
    gitRows
  );

  test(
    "a revert whose lines a later commit changed takes the change's parent's side and still differs in the change's file",
    () => {
      const { env, repo, shas } = history(
        { "a.txt": "head\nmiddle\ntail\n" },
        { "a.txt": "head\nchanged\ntail\n" },
        { "a.txt": "head\nchanged again\ntail\n" }
      );
      const prepared = prepareChange(repo, shas[2], changeAt(shas, 1), realGit, env);
      expect(prepared).toMatchObject({ mode: "revert" });
      expect(prepared.patch).toContain("-changed again\n+middle\n");
    },
    gitRows
  );

  test(
    "a revert of a file the change added and a later commit edited deletes it, as the parent had it",
    () => {
      const { env, repo, shas } = history(
        { "a.txt": "one\n" },
        { "new.txt": "added\n" },
        { "new.txt": "added\nand edited\n" }
      );
      const prepared = prepareChange(repo, shas[2], changeAt(shas, 1), realGit, env);
      expect(prepared).toMatchObject({ mode: "revert" });
      expect(prepared.patch).toContain("deleted file mode");
      expect(prepared.patch).toContain("new.txt");
    },
    gitRows
  );

  // A later commit deleted a file the change only edited: the revert leaves it deleted, where
  // the parent's copy would add back a whole spec and count its targets as the change's.
  test(
    "a revert of a file the change edited and a later commit deleted leaves it deleted",
    () => {
      const { env, repo, shas } = history(
        { "a.txt": "one\n", "spec.e2e.ts": "one\n" },
        { "a.txt": "two\n", "spec.e2e.ts": "one\ntwo\n" },
        { "spec.e2e.ts": null }
      );
      const prepared = prepareChange(repo, shas[2], changeAt(shas, 1), realGit, env);
      expect(prepared).toMatchObject({ mode: "revert" });
      expect(prepared.error).toBeUndefined();
      expect(prepared.patch).toContain("-two\n+one\n");
      expect(prepared.patch).not.toContain("spec.e2e.ts");
    },
    gitRows
  );

  test(
    "a change outside the base's history is applied forward, and one that does not apply is an error, not an empty patch",
    () => {
      const { env, git, repo, shas } = history({ "a.txt": "one\n" }, { "a.txt": "two\n" });
      git("checkout", "-q", "-b", "side", shas[0]);
      writeFileSync(join(repo, "a.txt"), "elsewhere\n");
      git("commit", "-qam", "side");
      const side = git("rev-parse", "HEAD");
      git("checkout", "-q", "-b", "clean", shas[0]);
      writeFileSync(join(repo, "c.txt"), "new\n");
      git("add", "c.txt");
      git("commit", "-qm", "clean");
      const clean = git("rev-parse", "HEAD");
      const forward = prepareChange(
        repo,
        shas[0],
        { number: undefined, parents: [shas[0]], set: "x", sha: clean, subject: "clean" },
        realGit,
        env
      );
      expect(forward).toMatchObject({ mode: "forward" });
      expect(forward.patch).toContain("+new\n");
      const conflict = prepareChange(
        repo,
        shas[1],
        { number: undefined, parents: [shas[0]], set: "x", sha: side, subject: "side" },
        realGit,
        env
      );
      expect(conflict.mode).toBe("forward");
      expect(conflict.patch).toBeUndefined();
      expect(conflict.error).toMatch(/does not apply/);
    },
    gitRows
  );

  test(
    "a control's one-line edit of a module",
    () => {
      const { env, repo, shas } = history({
        "packages/dispatch/e2e/test.ts": "export const x = 1;\n",
      });
      const patch = controlEdit(repo, shas[0], "packages/dispatch/e2e/test.ts", realGit, env);
      expect(patch).toContain("+// selection-replay control: a one-line edit\n");
      expect(readFileSync(join(repo, "packages/dispatch/e2e/test.ts"), "utf8")).toBe(
        "export const x = 1;\n"
      );
    },
    gitRows
  );
});

describe("the command line", () => {
  test(
    "no argument prints the usage and exits 2",
    async () => {
      const ran = await runBounded({ argv: ["bun", tool], bound: "short", from: import.meta.url });
      expect(ran.code).toBe(2);
      expect(ran.stderr).toContain(
        "usage: bun e2e/tools/selection-replay.ts --base <sha> --changes <json>"
      );
    },
    rowLimit("short")
  );

  test(
    "a --base that is no full sha exits 2 and names it",
    async () => {
      const ran = await runBounded({
        argv: ["bun", tool, "--base", "abc", "--changes", join(fixtures, "changes.json")],
        bound: "short",
        from: import.meta.url,
      });
      expect(ran.code).toBe(2);
      expect(ran.stderr).toContain("--base abc is not a 40-hex commit");
    },
    rowLimit("short")
  );

  test(
    "a --git that names no program exits 2 and names it, before the run makes anything",
    async () => {
      const out = join(scratch(), "out");
      const missing = join(scratch(), "no-git");
      const ran = await runBounded({
        argv: [
          "bun",
          tool,
          ...["--base", "a".repeat(40), "--changes", join(fixtures, "changes.json")],
          ...["--git", missing, "--out", out],
        ],
        bound: "short",
        from: import.meta.url,
      });
      expect(ran.code).toBe(2);
      expect(ran.stderr).toContain(`--git ${missing}: no such program`);
      expect(existsSync(out)).toBe(false);
    },
    rowLimit("short")
  );
});

describe("a whole replay, with a stand-in for browser-job.sh", () => {
  readRealGit();
  /** A replay's own repository: its directory, git's environment there, the last commit (the
   *  base), the changes file and the copy of the tool. */
  interface ReplayRepository {
    readonly changesFile: string;
    readonly dir: string;
    readonly env: Record<string, string>;
    readonly head: string;
    readonly replay: string;
  }

  /** A repository of the test's own holding a small harness, a server file and docs, one commit
   *  for each of `changes` after it (a path and its new text), and selection-replay.ts with the
   *  stand-in beside it. */
  function replayRepository(changes: readonly [string, string][]): ReplayRepository {
    const dir = scratch();
    const repo = join(dir, "repo");
    const files: Record<string, string> = {
      "docs/readme.md": "docs\n",
      "packages/dispatch/e2e/concurrent-witness.e2e.ts":
        'import { test } from "./test";\nimport { rows } from "./witness/rows";\n',
      "packages/dispatch/e2e/inbox-threads.e2e.ts": 'import { test } from "./test";\n',
      "packages/dispatch/e2e/plain.e2e.ts": 'import { test } from "./test";\n',
      "packages/dispatch/e2e/table.stub.e2e.ts": 'import { test } from "./test";\n',
      "packages/dispatch/e2e/test.ts": "export const test = 1;\n",
      "packages/dispatch/e2e/witness/rows.ts": 'export { runWitness as rows } from "./run";\n',
      "packages/dispatch/e2e/witness/run.ts": "export const runWitness = 1;\n",
      "packages/envoy/main.go": "package main\n",
    };
    const env = { PATH: process.env.PATH ?? "", ...versionControlEnvironment(join(dir, "home")) };
    const git = (...args: string[]) => {
      const run = Bun.spawnSync(
        [
          realGit,
          "-c",
          "user.name=Legion Test",
          "-c",
          "user.email=legion-test@example.invalid",
          ...args,
        ],
        {
          cwd: repo,
          env,
          stderr: "pipe",
          stdout: "pipe",
        }
      );
      if (!run.success) throw new Error(`git ${args.join(" ")}: ${run.stderr.toString()}`);
      return run.stdout.toString().trim();
    };
    const write = (path: string, text: string) => {
      mkdirSync(join(repo, path, ".."), { recursive: true });
      writeFileSync(join(repo, path), text);
    };
    mkdirSync(repo, { recursive: true });
    for (const [path, text] of Object.entries(files)) write(path, text);
    git("init", "-q");
    git("add", "-A");
    git("commit", "-qm", "harness");
    const shas = [git("rev-parse", "HEAD")];
    for (const [path, text] of changes) {
      write(path, text);
      git("add", "-A");
      git("commit", "-qm", `edit ${path}`);
      shas.push(git("rev-parse", "HEAD"));
    }
    const tools = join(repo, "packages/dispatch/e2e/tools");
    mkdirSync(tools, { recursive: true });
    // The tool and the modules it imports, which sit beside it.
    for (const file of ["selection-replay.ts", "bep.ts", "population-index.ts"]) {
      writeFileSync(join(tools, file), readFileSync(join(tool, "..", file), "utf8"));
    }
    writeFileSync(join(tools, "browser-job.sh"), fixture("fake-browser-job.sh"));
    const changesFile = join(dir, "changes.json");
    writeFileSync(
      changesFile,
      JSON.stringify({
        last100: shas.slice(1).map((sha, index) => ({
          number: index + 1,
          parents: [shas[index]],
          sha,
          subject: `change ${index + 1}`,
        })),
      })
    );
    return {
      changesFile,
      dir,
      env,
      head: shas.at(-1) as string,
      replay: join(tools, "selection-replay.ts"),
    };
  }

  const replay = (made: ReplayRepository, extra: Record<string, string> = {}) =>
    runBounded({
      argv: [
        process.execPath,
        made.replay,
        "--base",
        made.head,
        "--changes",
        made.changesFile,
        "--parallel",
        "1",
        "--out",
        join(made.dir, "out"),
        "--git",
        realGit,
      ],
      bound: "generation",
      env: {
        ...made.env,
        FAKE_POPULATION: join(fixtures, "population.json"),
        TMPDIR: made.dir,
        ...extra,
      },
      from: import.meta.url,
    });

  test(
    "the controls pass, a change that reaches the server executes two groups, a docs change runs no row, and a failed selection is UNKNOWN",
    async () => {
      const made = replayRepository([
        ["packages/envoy/main.go", "package main\n\nfunc main() {}\n"],
        ["docs/readme.md", "more docs\n"],
        ["docs/broken.md", "a file the stand-in's selection refuses\n"],
      ]);
      const ran = await replay(made);
      expect(ran.stdout).toContain("control: the e2e/witness/run.ts edit: PASS");
      expect(ran.stdout).toContain("control: the e2e/test.ts edit: PASS");
      expect(ran.stdout).toContain("control: the e2e/inbox-threads.e2e.ts edit: PASS");
      expect(ran.stdout).toContain("control: the e2e/test.ts edit against an emptied cache: PASS");
      expect(ran.stdout).toContain(
        "lane: 33.0 row-seconds, the fill's report of the 3 targets the e2e/test.ts edit selects"
      );
      expect(ran.stdout).toMatch(
        /change 1\/3 last100 #1 [0-9a-f]{12} revert: selected 2, reused 0, executed 2, executed row-seconds 22\.0, executed stubbed targets 0\n/
      );
      expect(ran.stdout).toMatch(
        /change 2\/3 last100 #2 [0-9a-f]{12} revert: selected 0, reused 0, executed 0, executed row-seconds 0\.0/
      );
      expect(ran.stdout).toMatch(
        /change 3\/3 last100 #3 [0-9a-f]{12} revert: UNKNOWN: the selection failed \(exit 1\): ::error::UNKNOWN: the change touches 1 file\(s\)/
      );
      expect(ran.stdout).toContain(
        "set last100: planned 3, resolved 2 (3 replayed as a revert, 0 applied forward), UNKNOWN 1, zero-row 1, executed row-seconds 22.0, executed share 33.3%"
      );
      expect(ran.stdout).toContain(
        "set last100: partial: diagnostic only, not an acceptance figure"
      );
      expect(ran.code).toBe(1);
    },
    rowLimit("generation")
  );

  test(
    "a control that fails stops the replay before any change",
    async () => {
      const made = replayRepository([
        ["packages/envoy/main.go", "package main\n\nfunc main() {}\n"],
      ]);
      const ran = await replay(made, { FAKE_WITNESS_EXTRA: stub101 });
      expect(ran.stdout).toContain(
        `control: the e2e/witness/run.ts edit: FAIL: executed ${stub101}, which the edit does not reach`
      );
      expect(ran.stdout).toContain(
        "stopped: a control failed, so no change's figure can be trusted"
      );
      expect(ran.stdout).not.toMatch(/^change /m);
      expect(ran.code).toBe(1);
    },
    rowLimit("generation")
  );

  test(
    "more than 10 UNKNOWN changes stop the run, and the rest do not run",
    async () => {
      const made = replayRepository(
        Array.from({ length: 12 }, (_, index): [string, string] => [
          `docs/broken-${index}.md`,
          "refused\n",
        ])
      );
      const ran = await replay(made);
      expect(ran.stdout).toContain(
        "stopped: 11 changes are UNKNOWN, more than 10; 1 changes did not run"
      );
      expect(ran.stdout).not.toContain("change 12/12");
      expect(ran.stdout).toContain(
        "set last100: planned 12, resolved 0 (11 replayed as a revert, 0 applied forward), UNKNOWN 11"
      );
      expect(ran.code).toBe(1);
    },
    rowLimit("generation")
  );

  // The alone and bus step targets are tagged external, and a target that failed in the fill is
  // not cached: Bazel runs either whenever it is selected, so the witness and spec controls must
  // expect it to execute, or they fail by construction on the default suite.
  test(
    "a selected target the fill's cache cannot serve executes in every control, which expects it; the fill's Job has --deadline and every other Job --change-deadline",
    async () => {
      const made = replayRepository([
        ["packages/envoy/main.go", "package main\n\nfunc main() {}\n"],
      ]);
      const ran = await replay(made, { FAKE_EXTERNAL: stub101, FAKE_FILL_FAILED: shard11 });
      expect(ran.stdout).toContain(
        "fill: 1 targets are never taken from a cache (external or no-cache), so every change that selects them executes them: e2e_pull_request_shard_101"
      );
      expect(ran.stdout).toContain(
        "fill: 1 targets did not pass and are not cached, so every change that selects them executes them: e2e_pull_request_shard_11"
      );
      expect(ran.stdout).toContain("control: the e2e/witness/run.ts edit: PASS");
      expect(ran.stdout).toContain("control: the e2e/inbox-threads.e2e.ts edit: PASS");
      expect(ran.stdout).toContain("control: the e2e/test.ts edit against an emptied cache: PASS");
      expect(ran.stdout).toContain("set last100: complete");
      expect(ran.code).toBe(0);
      const deadline = (...path: string[]) =>
        readFileSync(join(made.dir, "out", ...path, "deadline"), "utf8").trim();
      const [change] = readdirSync(join(made.dir, "out", "changes"));
      expect([
        deadline("fill"),
        ...["witness", "test", "spec", "emptied"].map((name) => deadline("controls", name)),
        deadline("changes", change),
      ]).toEqual(["43200", "14400", "14400", "14400", "14400", "14400"]);
    },
    rowLimit("generation")
  );

  test(
    "a change that executed a target whose report merge failed (BJ-REPORT-FAILED) is UNKNOWN, not zero",
    async () => {
      const made = replayRepository([
        ["packages/envoy/main.go", "package main\n\nfunc main() {}\n"],
      ]);
      const ran = await replay(made, { FAKE_REPORT_FAILED: shard12 });
      expect(ran.stdout).toMatch(
        /change 1\/1 last100 #1 [0-9a-f]{12} revert: UNKNOWN: the run executed 1 target and left no Playwright report for it, so its row-seconds are unknown: \/\/packages\/dispatch:e2e_pull_request_shard_12\n/
      );
      expect(ran.stdout).toContain(
        "set last100: partial: diagnostic only, not an acceptance figure"
      );
      expect(ran.code).toBe(1);
    },
    rowLimit("generation")
  );

  test(
    "a lane whose fill report is missing is UNKNOWN, so no set is complete and the run exits 1",
    async () => {
      const made = replayRepository([
        ["packages/envoy/main.go", "package main\n\nfunc main() {}\n"],
      ]);
      const ran = await replay(made, { FAKE_FILL_REPORT_FAILED: shard12 });
      expect(ran.stdout).toContain(
        "lane: UNKNOWN: the fill wrote no Playwright report for e2e_pull_request_shard_12"
      );
      expect(ran.stdout).toContain(
        "set last100: planned 1, resolved 1 (1 replayed as a revert, 0 applied forward), UNKNOWN 0, zero-row 0, executed row-seconds 22.0, executed share UNKNOWN"
      );
      expect(ran.stdout).toContain(
        "set last100: partial: diagnostic only, not an acceptance figure"
      );
      expect(ran.code).toBe(1);
    },
    rowLimit("generation")
  );

  // A replay stopped by a signal ends each browser-job.sh run it started, so their traps delete
  // their Jobs, rather than leaving them to their deadlines.
  test(
    "a SIGTERM ends every browser-job.sh run the replay started before it exits",
    async () => {
      const made = replayRepository([
        ["packages/envoy/main.go", "package main\n\nfunc main() {}\n"],
      ]);
      const running = replay(made, { FAKE_HANG: "1" });
      const controls = ["witness", "test", "spec", "emptied"].map((name) =>
        join(made.dir, "out", "controls", name)
      );
      // The stand-ins are processes of the replay's, not of this test's: the file each writes is
      // the only sign it is waiting, so the test reads for it.
      const until = performance.now() + 60_000;
      while (
        !controls.every((dir) => existsSync(join(dir, "hanging"))) &&
        performance.now() < until
      )
        await Bun.sleep(100);
      expect(controls.filter((dir) => !existsSync(join(dir, "hanging")))).toEqual([]);
      process.kill(Number(readFileSync(join(controls[0], "hanging"), "utf8")), "SIGTERM");
      const ran = await running;
      expect(ran.stdout).toContain(
        "stopped by SIGTERM: ending 4 browser-job.sh runs, whose traps delete their Jobs"
      );
      expect(ran.stdout).toContain("stopped by SIGTERM during the controls");
      expect(controls.filter((dir) => !existsSync(join(dir, "terminated")))).toEqual([]);
      expect(ran.code).toBe(1);
    },
    rowLimit("generation")
  );

  // CI places the targets that need the host's Docker in a test-x86_64 leg, and the pod has no
  // Docker: such a target is UNKNOWN by name, in no figure, and no cause to stop the run.
  test(
    "a selected target the pod cannot run is UNKNOWN by name and in no figure, and the change resolves on the rest",
    async () => {
      const made = replayRepository([
        ["packages/dispatch/e2e/test.ts", "export const test = 2;\n"],
        ["packages/envoy/main.go", "package main\n\nfunc main() {}\n"],
      ]);
      const ran = await replay(made, { FAKE_UNRUNNABLE: stub101 });
      expect(ran.stdout).toContain("control: the e2e/test.ts edit: PASS");
      expect(ran.stdout).toContain(
        "lane: 22.0 row-seconds, the fill's report of the 2 targets the e2e/test.ts edit selects, and not of e2e_pull_request_shard_101, which the pod cannot run"
      );
      expect(ran.stdout).toMatch(
        /change 1\/2 last100 #1 [0-9a-f]{12} revert: selected 2, reused 0, executed 2, executed row-seconds 22\.0, executed stubbed targets 0\n/
      );
      expect(ran.stdout).toContain(
        "  selected and not run, since the pod cannot run them: UNKNOWN: e2e_pull_request_shard_101"
      );
      expect(ran.stdout).toContain(
        "  UNKNOWN in 1 changes, in no figure, since the pod cannot run them: e2e_pull_request_shard_101"
      );
      // The change that selected it has no result for it: UNKNOWN for the set, never zero cost.
      expect(ran.stdout).toContain(
        "set last100: planned 2, resolved 1 (2 replayed as a revert, 0 applied forward), UNKNOWN 1, zero-row 0, executed row-seconds 22.0, executed share 100.0%"
      );
      expect(ran.stdout).toMatch(
        / {2}UNKNOWN [0-9a-f]{12}: selected 1 target the pod cannot run \(each needs the host's Docker\), so its cost is unknown: \/\/packages\/dispatch:e2e_pull_request_shard_101\n/
      );
      expect(ran.stdout).toContain(
        "set last100: partial: diagnostic only, not an acceptance figure"
      );
      expect(ran.code).toBe(1);
    },
    rowLimit("generation")
  );
});
