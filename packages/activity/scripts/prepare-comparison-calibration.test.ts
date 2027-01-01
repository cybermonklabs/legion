import { afterEach, expect, test } from "bun:test";
import { createHash } from "node:crypto";
import { mkdirSync, mkdtempSync, readFileSync, rmSync, symlinkSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";

let scratch: string | undefined;
afterEach(() => {
  if (scratch) rmSync(scratch, { recursive: true, force: true });
  scratch = undefined;
});

function fixture() {
  const root = mkdtempSync(join(tmpdir(), "comparison-replay-test-"));
  scratch = root;
  const data = join(root, "data");
  const main = join(root, "main");
  mkdirSync(data);
  mkdirSync(main);
  const paths = {
    sessionHours: join(data, "hours.tsv"),
    members: join(data, "members.tsv"),
    toolwork: join(data, "work.tsv"),
    toolstate: join(data, "state.tsv"),
    merges: join(data, "merges.tsv"),
    issues: join(data, "issues-example.tsv"),
    "merge-credit": join(data, "merge-credit-example.tsv"),
  };
  for (const path of Object.values(paths)) writeFileSync(path, "1\n");
  const manifest = join(root, "manifest.tsv");
  const inputHash = createHash("sha256").update("1\n").digest("hex");
  function recordInputs(omit?: keyof typeof paths) {
    const rows = Object.entries(paths)
      .filter(([kind]) => kind !== omit)
      .map(([kind, path]) => `example\t${kind}\t${path}\t2\t${inputHash}\t-`);
    writeFileSync(
      manifest,
      ["population\tkind\tpath\tbytes\tsha256\tmtime_utc", ...rows].join("\n")
    );
  }
  recordInputs();
  let runs = 0;
  const pool = {
    name: "example",
    sessionHours: [paths.sessionHours],
    members: [paths.members],
    toolwork: [paths.toolwork],
    toolstate: [paths.toolstate],
    merges: paths.merges,
  };
  writeFileSync(
    join(main, "data75.ts"),
    `
    import { readFileSync, writeFileSync } from "node:fs";
    export function loadPopulation(config, _sha, name) {
      const pool = JSON.parse(readFileSync(config, "utf8")).pools.find(p => p.name === name);
      for (const path of [...pool.sessionHours, ...pool.members, ...pool.toolwork, ...pool.toolstate, pool.merges]) {
        readFileSync(path);
      }
      const replace = process.env.CALIBRATION_FIXTURE_REPLACE;
      if (replace) writeFileSync(replace, "2\\n");
      return { pool: { name, T: 0 } };
    }
    export function buildWindow() { throw new Error("This fixture has no eligible window."); }
  `
  );
  writeFileSync(
    join(main, "issues75.ts"),
    `
    import { existsSync, readFileSync } from "node:fs";
    import { join } from "node:path";
    export function loadIssueData([pool], dir) {
      const credit = join(dir, "merge-credit-" + pool.name + ".tsv");
      if (existsSync(credit)) readFileSync(credit);
      const lines = Number(readFileSync(join(dir, "issues-" + pool.name + ".tsv"), "utf8"));
      return { counts: new Map([[pool.name, { lines, sumMismatch: 0, unmatched: 0 }]]) };
    }
  `
  );
  writeFileSync(
    join(main, "lib75.ts"),
    "export function changeShare() { throw new Error('No window.'); }"
  );
  // Each run writes its own configuration file, so two runs can go at once.
  async function run(studyRoot = root, replace = "") {
    const configText = JSON.stringify({ pools: [pool] });
    const config = join(root, `config-${runs++}.json`);
    writeFileSync(config, configText);
    const child = Bun.spawn({
      cmd: [
        process.execPath,
        join(import.meta.dir, "prepare-comparison-calibration.ts"),
        studyRoot,
        config,
        createHash("sha256").update(configText).digest("hex"),
        manifest,
      ],
      env: { ...process.env, CALIBRATION_FIXTURE_REPLACE: replace },
      stdout: "pipe",
      stderr: "pipe",
    });
    const [status, , stderr] = await Promise.all([
      child.exited,
      new Response(child.stdout).text(),
      new Response(child.stderr).text(),
    ]);
    return { status, stderr };
  }
  return { root, main, paths, pool, recordInputs, run };
}

test("refuses substituted issue data under an unchanged manifest", async () => {
  const { root, main, run } = fixture();
  const substitute = join(root, "substitute");
  mkdirSync(join(substitute, "data"), { recursive: true });
  symlinkSync(main, join(substitute, "main"));
  writeFileSync(join(substitute, "data/issues-example.tsv"), "2\n");
  // The unchanged study and the substitute are read at once: the row waits for one process start.
  const [unchanged, result] = await Promise.all([run(), run(substitute)]);
  expect(unchanged.status).toBe(0);
  expect(result.status).not.toBe(0);
  expect(result.stderr).toMatch(/manifest.*issues/i);
});

test.each(["sessionHours", "members", "toolwork", "toolstate", "merges"] as const)(
  "refuses an unlisted configured %s path even when its bytes match a listed file",
  async (kind) => {
    const { root, pool, run } = fixture();
    const other = join(root, "other.tsv");
    writeFileSync(other, "1\n");
    if (kind === "merges") pool.merges = other;
    else pool[kind] = [other];
    const result = await run();
    expect(result.status).not.toBe(0);
    expect(result.stderr).toMatch(new RegExp(`manifest.*${kind}`, "i"));
  }
);

test("refuses unlisted merge attribution when the archive loader would read it", async () => {
  const { recordInputs, run } = fixture();
  recordInputs("merge-credit");
  const result = await run();
  expect(result.status).not.toBe(0);
  expect(result.stderr).toMatch(/manifest.*merge-credit/i);
});

test("reads the verified issue bytes if the source changes before the loader opens it", async () => {
  const { root, paths, run } = fixture();
  const result = await run(root, paths.issues);
  expect(readFileSync(paths.issues, "utf8")).toBe("2\n");
  expect(result.status).toBe(0);
  expect(result.stderr).toContain('"issue_counts":{"lines":1,');
});
