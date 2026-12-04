/** Job: bun test cannot verify the census CLI's baseline comparisons, revision reads, or base
 *  resolution on its own, so these rows run the census command in scratch git repositories.
 *
 *  The rows G-1 through G-24, I-1 and B-1 through B-8 hold the command of `e2e/tools/census/`,
 *  and A-1 through A-10 and F-1 through F-4 its `fixed-waits` rule. G-22 holds that a rewrite
 *  with no `--rule` takes `fixed-waits` too, and that the check with no `--rule` does not; G-24
 *  that the check prints the `fakes` listing and fails on a registry that drops a product. All
 *  planted rule inputs live in `fixtures/census/command.txt` (and F-1's in
 *  `fixtures/census/waits.txt`), so this test file holds no item of any census rule.
 *
 *  F-1 to F-4 read four reports of the pinned Biome kept under `fixtures/census/`, each written
 *  by the command beside its row from `packages/dispatch` and then formatted by Biome with the
 *  root config, so that `biome check` passes them; the JSON value is the one Biome printed.
 */

import { expect, test } from "bun:test";
import { mkdirSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { dirname, join, relative, resolve } from "node:path";
import { bunCacheOff } from "@legion/test-fixtures/bun-child-environment";
import { hostTool } from "@legion/test-fixtures/host-tools";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { versionControlEnvironment } from "@legion/test-fixtures/version-control-environment";
import {
  fakesRegistryPath,
  readRevisionPopulations,
  readWorkingTreePopulations,
} from "../tools/census/files";
import { type CensusFile, compareCodeUnit, type Item } from "../tools/census/rule";
import { rule as fixedWaits, waitsOfReport } from "../tools/census/rules/fixed-waits";
import { writeFiles } from "./census-cases";

const censusScript = resolve(import.meta.dir, "..", "tools", "census", "census.ts");
const fixturePath = join(import.meta.dir, "fixtures", "census", "command.txt");
const gitBin = hostTool("git") ?? "git";
const makeDir = temporaryDirectories("census-cmd");

const fixtures = loadFixtures();

function loadFixtures(): ReadonlyMap<string, string> {
  const sections = new Map<string, string>();
  let current: string | undefined;
  let lines: string[] = [];
  for (const line of readFileSync(fixturePath, "utf8").split("\n")) {
    if (line.startsWith("=== ")) {
      if (current !== undefined) sections.set(current, `${lines.join("\n")}\n`);
      current = line.slice(4).trim();
      lines = [];
    } else if (current !== undefined) {
      lines.push(line);
    }
  }
  if (current !== undefined) sections.set(current, `${lines.join("\n")}\n`);
  return sections;
}

function fixture(name: string): string {
  const text = fixtures.get(name);
  if (text === undefined) throw new Error(`missing fixture section ${name}`);
  return text;
}

/** Build a file holding `count` calls of the `spyon-api` fixture line. */
function spyonFile(count: number): string {
  const line = fixture("spyon-call-line").trim();
  const body = Array.from({ length: count }, () => line).join("\n");
  return `${fixture("spyon-header")}${body}\n`;
}

type RunResult = {
  readonly exitCode: number;
  readonly stdout: string;
  readonly stderr: string;
  readonly output: string;
};

type RepoHandle = {
  readonly root: string;
  readonly home: string;
  readonly env: Record<string, string>;
};

function makeEnv(home: string, extra?: Record<string, string | undefined>): Record<string, string> {
  const base: Record<string, string> = {
    PATH: process.env.PATH ?? "",
    TMPDIR: process.env.TMPDIR ?? "/tmp",
    ...bunCacheOff,
    ...versionControlEnvironment(home),
    GIT_AUTHOR_NAME: "Census Test",
    GIT_AUTHOR_EMAIL: "census-test@example.invalid",
    GIT_COMMITTER_NAME: "Census Test",
    GIT_COMMITTER_EMAIL: "census-test@example.invalid",
  };
  if (extra !== undefined) {
    for (const [key, value] of Object.entries(extra)) {
      if (value === undefined) delete base[key];
      else base[key] = value;
    }
  }
  return base;
}

function git(cwd: string, env: Record<string, string>, args: readonly string[]): string {
  const result = Bun.spawnSync([gitBin, ...args], {
    cwd,
    env,
    stdin: "ignore",
    stdout: "pipe",
    stderr: "pipe",
  });
  if (result.exitCode !== 0) {
    throw new Error(
      `git ${args.join(" ")} failed (${result.exitCode}): ${result.stderr.toString("utf8")}`
    );
  }
  return result.stdout.toString("utf8").trim();
}

/** The registry of the fakes the `fakes` rule lists, as `clean-fakes` plants it. */
const cleanFakes = JSON.parse(fixture("clean-fakes")) as {
  readonly fakes: readonly {
    readonly product: string;
    readonly fake: string;
    readonly contractTestFile: string;
  }[];
};

/** The registry, and a Go file for each fake's package and each contract test file it names. */
const fakesTree: Record<string, string> = {
  [fakesRegistryPath]: fixture("clean-fakes"),
  ...Object.fromEntries(
    cleanFakes.fakes.flatMap(({ fake, contractTestFile }) => [
      [`${fake}/fake.go`, fixture("clean-go")],
      [contractTestFile, fixture("clean-go")],
    ])
  ),
};

const minimalPopulations: Record<string, string> = {
  "packages/dispatch/web/src/clean.test.ts": fixture("clean-web-test"),
  "packages/dispatch/web/src/__tests__/support.ts": fixture("clean-web-support"),
  "packages/dispatch/e2e/clean.ts": fixture("clean-e2e"),
  "packages/dispatch/e2e/clean.sh": fixture("clean-shell"),
  "packages/proof-editor/tests/clean.test.ts": fixture("clean-proof-test"),
  ...fakesTree,
};

function createRepo(initialFiles?: Record<string, string>): RepoHandle {
  const scratch = makeDir("repo");
  const home = join(scratch, "home");
  const root = join(scratch, "work");
  mkdirSync(home, { recursive: true });
  mkdirSync(root, { recursive: true });
  const env = makeEnv(home);
  git(root, env, ["init", "-b", "main"]);
  writeFiles(root, { ...minimalPopulations, ...initialFiles });
  git(root, env, ["add", "."]);
  git(root, env, ["commit", "-m", "initial"]);
  return { root, home, env };
}

function commitAll(repo: RepoHandle, message: string): string {
  git(repo.root, repo.env, ["add", "-A"]);
  git(repo.root, repo.env, ["commit", "--allow-empty", "-m", message]);
  return git(repo.root, repo.env, ["rev-parse", "HEAD"]);
}

function createBareOrigin(source: RepoHandle): string {
  const origin = join(makeDir("origin"), "origin.git");
  git(source.root, source.env, ["clone", "--bare", source.root, origin]);
  git(origin, source.env, ["config", "uploadpack.allowFilter", "true"]);
  git(origin, source.env, ["config", "uploadpack.allowAnySHA1InWant", "true"]);
  git(source.root, source.env, ["remote", "add", "origin", `file://${origin}`]);
  return origin;
}

/** A clone of `origin` one commit deep, as CI checks one out: of `branch`, or of the default
 *  branch where none is named, in a scratch directory of its own with a home of its own. */
function shallowClone(
  name: string,
  origin: string,
  branch?: string
): RepoHandle & { readonly scratch: string } {
  const scratch = makeDir(name);
  const home = join(scratch, "home");
  const root = join(scratch, "work");
  mkdirSync(home, { recursive: true });
  const env = makeEnv(home);
  const at = branch === undefined ? [] : ["--branch", branch];
  git(scratch, env, ["clone", "--depth=1", ...at, `file://${origin}`, root]);
  return { root, home, env, scratch };
}

function runCensus(
  repo: RepoHandle,
  args: readonly string[],
  extraEnv?: Record<string, string | undefined>
): RunResult {
  const env = makeEnv(repo.home, extraEnv);
  const result = Bun.spawnSync([process.execPath, censusScript, ...args], {
    cwd: join(repo.root, "packages", "dispatch"),
    env,
    stdin: "ignore",
    stdout: "pipe",
    stderr: "pipe",
  });
  const stdout = result.stdout.toString("utf8");
  const stderr = result.stderr.toString("utf8");
  return {
    exitCode: result.exitCode,
    stdout,
    stderr,
    output: `${stdout}${stderr}`,
  };
}

function baselinePath(root: string, ruleId: string): string {
  return join(root, "packages", "dispatch", "e2e", "tools", "census", "baselines", `${ruleId}.txt`);
}

function headsPath(root: string): string {
  return join(root, "packages", "dispatch", "e2e", "tools", "census", "baselines", "heads.txt");
}

function writeBaseline(root: string, ruleId: string, lines: readonly string[]): void {
  const path = baselinePath(root, ruleId);
  mkdirSync(dirname(path), { recursive: true });
  const sorted = [...lines].sort(compareCodeUnit);
  writeFileSync(path, sorted.length === 0 ? "" : `${sorted.join("\n")}\n`, "utf8");
}

/** Writes the tree's `heads.txt`, its lines as they are given. */
function writeHeads(root: string, lines: readonly string[]): void {
  mkdirSync(dirname(headsPath(root)), { recursive: true });
  writeFileSync(headsPath(root), lines.length === 0 ? "" : `${lines.join("\n")}\n`, "utf8");
}

function readBaselineLines(root: string, ruleId: string): string[] {
  const text = readFileSync(baselinePath(root, ruleId), "utf8");
  return text === "" ? [] : text.replace(/\n$/, "").split("\n");
}

function countTrace2Fetches(traceFile: string): number {
  const text = readFileSync(traceFile, "utf8");
  let count = 0;
  for (const line of text.split("\n")) {
    if (line.trim() === "") continue;
    const record = JSON.parse(line) as { event?: string; name?: string };
    if (record.event === "cmd_name" && record.name === "fetch") {
      count += 1;
    }
  }
  return count;
}

const alphaFile = "packages/dispatch/web/src/alpha.test.ts";
const betaFile = "packages/dispatch/web/src/beta.test.ts";
const inboxFile = "packages/dispatch/web/src/features/inbox/Inbox.test.tsx";
const goingAnswerFile = "packages/proof-editor/tests/going-answer-no-link.test.ts";

/** The `stopped-write-note` baseline line of the one call the fixture `stopped-write-<name>`
 *  holds, as it stands in `file` (by default the file that name is planted in): the call's text,
 *  read from the fixture's line that names `name`. */
function itemLine(name: "alpha" | "beta", file = name === "alpha" ? alphaFile : betaFile): string {
  const callLine = fixture(`stopped-write-${name}`)
    .split("\n")
    .find((line) => line.includes(name))
    ?.trim()
    .replace(/^return\s+/, "")
    .replace(/;$/, "");
  if (callLine === undefined) throw new Error(`${name} fixture missing call line`);
  return `${file}\t${callLine}`;
}

/** A tree whose main holds alpha's note and 147 spies in the inbox test, with an origin, and
 *  three pull requests off main: #3924 adds beta's note, #6606 raises the spies to 151 and puts
 *  alpha's note in beta's file, and #2813 lowers the spies to 136 (below 147, so no numbered
 *  `spyon-api` line for #2813). Main is checked out again. `seedArgs` are the census's arguments
 *  that seed the baselines of `stopped-write-note` and `spyon-api` from the three. */
function threePullRequests(): {
  readonly repo: RepoHandle;
  readonly mainSha: string;
  readonly sha3924: string;
  readonly sha6606: string;
  readonly sha2813: string;
  readonly seedArgs: readonly string[];
} {
  const repo = createRepo({
    [alphaFile]: fixture("stopped-write-alpha"),
    [inboxFile]: spyonFile(147),
  });
  const mainSha = git(repo.root, repo.env, ["rev-parse", "HEAD"]);
  createBareOrigin(repo);
  git(repo.root, repo.env, ["fetch", "origin"]);

  git(repo.root, repo.env, ["checkout", "-b", "pr-3924", mainSha]);
  writeFiles(repo.root, { [betaFile]: fixture("stopped-write-beta") });
  const sha3924 = commitAll(repo, "pr 3924");

  git(repo.root, repo.env, ["checkout", "-b", "pr-6606", mainSha]);
  writeFiles(repo.root, {
    [inboxFile]: spyonFile(151),
    [betaFile]: fixture("stopped-write-alpha"),
  });
  const sha6606 = commitAll(repo, "pr 6606");

  git(repo.root, repo.env, ["checkout", "-b", "pr-2813", mainSha]);
  writeFiles(repo.root, { [inboxFile]: spyonFile(136) });
  const sha2813 = commitAll(repo, "pr 2813");

  git(repo.root, repo.env, ["checkout", "main"]);
  const seedArgs = [
    "--rule",
    "stopped-write-note",
    "--rule",
    "spyon-api",
    "--seed",
    `3924=${sha3924}`,
    "--seed",
    `6606=${sha6606}`,
    "--seed",
    `2813=${sha2813}`,
  ];
  return { repo, mainSha, sha3924, sha6606, sha2813, seedArgs };
}

test("G-1: items equal to the baseline, which equals the base's", () => {
  const repo = createRepo({
    [alphaFile]: fixture("stopped-write-alpha"),
  });
  writeBaseline(repo.root, "stopped-write-note", [itemLine("alpha")]);
  const base = commitAll(repo, "add baseline");

  const result = runCensus(repo, ["--rule", "stopped-write-note", "--base", base]);
  expect(result.exitCode).toBe(0);
  expect(result.output).toContain("web-tests:");
  expect(result.output).toContain("web-support:");
  expect(result.output).toContain("e2e:");
  expect(result.output).toContain("proof-editor-tests:");
  expect(result.output).toContain("stopped-write-note");
  expect(result.output).toContain(alphaFile);
  expect(result.output).toContain(itemLine("alpha").split("\t")[1]);
});

test("G-2: a new item fails naming rule, file, and content", () => {
  const repo = createRepo();
  writeBaseline(repo.root, "stopped-write-note", []);
  const base = commitAll(repo, "empty baseline");

  writeFiles(repo.root, { [alphaFile]: fixture("stopped-write-alpha") });

  const result = runCensus(repo, ["--rule", "stopped-write-note", "--base", base]);
  expect(result.exitCode).toBe(1);
  expect(result.output).toContain("new item");
  expect(result.output).toContain("stopped-write-note");
  expect(result.output).toContain(alphaFile);
  expect(result.output).toContain(itemLine("alpha").split("\t")[1]);
});

test("G-3: a stale baseline line and a count below baseline warn and exit 0", () => {
  const repo = createRepo({
    [alphaFile]: fixture("stopped-write-alpha"),
    [inboxFile]: spyonFile(3),
  });
  writeBaseline(repo.root, "stopped-write-note", [itemLine("alpha")]);
  writeBaseline(repo.root, "spyon-api", [`${inboxFile}\t3`]);
  const base = commitAll(repo, "with items and baselines");

  writeFiles(repo.root, {
    [alphaFile]: fixture("clean-web-test"),
    [inboxFile]: spyonFile(1),
  });

  const result = runCensus(repo, [
    "--rule",
    "stopped-write-note",
    "--rule",
    "spyon-api",
    "--base",
    base,
  ]);
  expect(result.exitCode).toBe(0);
  expect(result.output).toContain("stale");
  expect(result.output).toContain(alphaFile);
  expect(result.output).toContain(inboxFile);
});

test("G-4: a spyon-api count above baseline exits 1", () => {
  const repo = createRepo({
    [inboxFile]: spyonFile(2),
  });
  writeBaseline(repo.root, "spyon-api", [`${inboxFile}\t2`]);
  const base = commitAll(repo, "baseline 2");

  writeFiles(repo.root, { [inboxFile]: spyonFile(3) });

  const result = runCensus(repo, ["--rule", "spyon-api", "--base", base]);
  expect(result.exitCode).toBe(1);
  expect(result.output).toContain("spyon-api");
  expect(result.output).toContain(inboxFile);
});

test("G-5: swapping an old item for a new one in the baseline fails as added entry", () => {
  const repo = createRepo({
    [alphaFile]: fixture("stopped-write-alpha"),
  });
  writeBaseline(repo.root, "stopped-write-note", [itemLine("alpha")]);
  const base = commitAll(repo, "alpha baseline");

  writeFiles(repo.root, { [alphaFile]: fixture("stopped-write-beta") });
  writeBaseline(repo.root, "stopped-write-note", [itemLine("beta", alphaFile)]);

  const result = runCensus(repo, ["--rule", "stopped-write-note", "--base", base]);
  expect(result.exitCode).toBe(1);
  expect(result.output).toContain("added entry");
  expect(result.output).toContain("stopped-write-note");
  expect(result.output).toContain(alphaFile);
});

test("G-6: raising a file's spyon-api allowance by 1 fails as raised count (unnumbered and numbered)", () => {
  const repo = createRepo({
    [inboxFile]: spyonFile(5),
  });
  writeBaseline(repo.root, "spyon-api", [`${inboxFile}\t5`, `${inboxFile}\t7\t#6606`]);
  const base = commitAll(repo, "base counts");

  // Raise unnumbered line above every line at base
  writeFiles(repo.root, { [inboxFile]: spyonFile(8) });
  writeBaseline(repo.root, "spyon-api", [`${inboxFile}\t8`, `${inboxFile}\t7\t#6606`]);
  const unnumbered = runCensus(repo, ["--rule", "spyon-api", "--base", base]);
  expect(unnumbered.exitCode).toBe(1);
  expect(unnumbered.output).toContain(`spyon-api: raised count: ${inboxFile}\t8 (base 5)`);
  expect(unnumbered.output).not.toContain("added entry");

  // Raise numbered line above base
  writeBaseline(repo.root, "spyon-api", [`${inboxFile}\t5`, `${inboxFile}\t8\t#6606`]);
  const numbered = runCensus(repo, ["--rule", "spyon-api", "--base", base]);
  expect(numbered.exitCode).toBe(1);
  expect(numbered.output).toContain(`spyon-api: raised count: ${inboxFile}\t8\t#6606 (base 7)`);
  expect(numbered.output).not.toContain("added entry");
});

test("G-7: removing an item and its baseline line exits 0", () => {
  const repo = createRepo({
    [alphaFile]: fixture("stopped-write-alpha"),
  });
  writeBaseline(repo.root, "stopped-write-note", [itemLine("alpha")]);
  const base = commitAll(repo, "base with alpha");

  writeFiles(repo.root, { [alphaFile]: fixture("clean-web-test") });
  writeBaseline(repo.root, "stopped-write-note", []);

  const result = runCensus(repo, ["--rule", "stopped-write-note", "--base", base]);
  expect(result.exitCode).toBe(0);
});

test("G-8: inserting an unrelated line above an item exits 0", () => {
  const repo = createRepo({
    [alphaFile]: fixture("stopped-write-alpha"),
  });
  writeBaseline(repo.root, "stopped-write-note", [itemLine("alpha")]);
  const base = commitAll(repo, "base");

  writeFiles(repo.root, { [alphaFile]: fixture("stopped-write-alpha-shifted") });

  const result = runCensus(repo, ["--rule", "stopped-write-note", "--base", base]);
  expect(result.exitCode).toBe(0);
});

test("G-9: same content twice in one file listed twice passes; found three times fails", () => {
  const repo = createRepo({
    [alphaFile]: fixture("stopped-write-alpha-twice"),
  });
  writeBaseline(repo.root, "stopped-write-note", [itemLine("alpha"), itemLine("alpha")]);
  const base = commitAll(repo, "twice");

  const passResult = runCensus(repo, ["--rule", "stopped-write-note", "--base", base]);
  expect(passResult.exitCode).toBe(0);

  writeFiles(repo.root, { [alphaFile]: fixture("stopped-write-alpha-thrice") });
  const failResult = runCensus(repo, ["--rule", "stopped-write-note", "--base", base]);
  expect(failResult.exitCode).toBe(1);
  expect(failResult.output).toContain("new item");
});

test("G-10: renaming a file with its baseline line changed fails as added entry", () => {
  const repo = createRepo({
    [alphaFile]: fixture("stopped-write-alpha"),
  });
  writeBaseline(repo.root, "stopped-write-note", [itemLine("alpha", alphaFile)]);
  const base = commitAll(repo, "before rename");

  git(repo.root, repo.env, ["mv", alphaFile, betaFile]);
  writeBaseline(repo.root, "stopped-write-note", [itemLine("alpha", betaFile)]);
  commitAll(repo, "rename file");

  const result = runCensus(repo, ["--rule", "stopped-write-note", "--base", base]);
  expect(result.exitCode).toBe(1);
  expect(result.output).toContain("added entry");
  expect(result.output).toContain(betaFile);
});

test("G-11: moving an item to another file with its baseline line changed fails as added entry", () => {
  const repo = createRepo({
    [alphaFile]: fixture("stopped-write-alpha"),
    [betaFile]: fixture("clean-web-test"),
  });
  writeBaseline(repo.root, "stopped-write-note", [itemLine("alpha", alphaFile)]);
  const base = commitAll(repo, "before move");

  writeFiles(repo.root, {
    [alphaFile]: fixture("clean-web-test"),
    [betaFile]: fixture("stopped-write-alpha"),
  });
  writeBaseline(repo.root, "stopped-write-note", [itemLine("alpha", betaFile)]);

  const result = runCensus(repo, ["--rule", "stopped-write-note", "--base", base]);
  expect(result.exitCode).toBe(1);
  expect(result.output).toContain("added entry");
  expect(result.output).toContain(betaFile);
});

test("G-21: revision populations use git ls-tree; working tree uses untracked and excludes deleted", () => {
  const trackedFile = "packages/dispatch/web/src/tracked.test.ts";
  const untrackedFile = "packages/dispatch/web/src/untracked.test.ts";
  const repo = createRepo({
    [trackedFile]: fixture("clean-web-test"),
  });
  const rev = git(repo.root, repo.env, ["rev-parse", "HEAD"]);

  // Delete the tracked file on disk and add an untracked test file
  rmSync(join(repo.root, trackedFile));
  writeFiles(repo.root, { [untrackedFile]: fixture("clean-web-test") });

  const working = readWorkingTreePopulations(repo.root);
  const workingWebTests = working.get("web-tests")?.map((f) => f.path) ?? [];
  expect(workingWebTests).toContain(untrackedFile);
  expect(workingWebTests).not.toContain(trackedFile);

  const atRev = readRevisionPopulations(repo.root, rev);
  const revWebTests = atRev.get("web-tests")?.map((f) => f.path) ?? [];
  expect(revWebTests).toContain(trackedFile);
  expect(revWebTests).not.toContain(untrackedFile);
});

test("G-12: base with no baseline file validates against base tree and pinned heads.txt", () => {
  const source = createRepo({
    [alphaFile]: fixture("stopped-write-alpha"),
    [inboxFile]: spyonFile(2),
  });
  const baseSha = git(source.root, source.env, ["rev-parse", "HEAD"]);

  // Branch for PR #3924 adding beta once and raising inbox spyon count to 4
  git(source.root, source.env, ["checkout", "-b", "pr-3924"]);
  writeFiles(source.root, {
    [betaFile]: fixture("stopped-write-beta"),
    [inboxFile]: spyonFile(4),
  });
  const pr3924Sha = commitAll(source, "pr 3924");

  // Return to main and publish origin with refs/pull/3924/head
  git(source.root, source.env, ["checkout", "main"]);
  const origin = createBareOrigin(source);
  git(source.root, source.env, ["push", "origin", `${pr3924Sha}:refs/pull/3924/head`]);

  // Create a shallow depth=1 clone of main (as in CI)
  const repo = shallowClone("g12-clone", origin);

  // 1. A head line found at the base -> exit 0
  writeBaseline(repo.root, "stopped-write-note", [itemLine("alpha")]);
  writeHeads(repo.root, [`#3924\t${pr3924Sha}\t${baseSha}`]);
  const case1 = runCensus(repo, ["--rule", "stopped-write-note", "--base", baseSha]);
  expect(case1.exitCode).toBe(0);

  // 2. A head line not at the base (and held by the checked tree) -> exit 1
  writeFiles(repo.root, { [betaFile]: fixture("stopped-write-beta") });
  writeBaseline(repo.root, "stopped-write-note", [itemLine("alpha"), itemLine("beta")]);
  const case2 = runCensus(repo, ["--rule", "stopped-write-note", "--base", baseSha]);
  expect(case2.exitCode).toBe(1);
  rmSync(join(repo.root, betaFile));

  // 3. A line with #3924 whose item is added at the pinned commit -> exit 0 printing "accepted by #3924"
  // Also count fetches via GIT_TRACE2_EVENT in a fresh shallow clone to prove one fetch per missing revision.
  const freshRepo = shallowClone("g12-trace", origin);
  const traceFile = join(freshRepo.scratch, "trace2.jsonl");
  writeBaseline(freshRepo.root, "stopped-write-note", [
    itemLine("alpha"),
    `${itemLine("beta")}\t#3924`,
  ]);
  writeHeads(freshRepo.root, [`#3924\t${pr3924Sha}\t${baseSha}`]);
  const case3 = runCensus(freshRepo, ["--rule", "stopped-write-note", "--base", baseSha], {
    GIT_TRACE2_EVENT: traceFile,
  });
  expect(case3.exitCode).toBe(0);
  expect(case3.output).toContain("accepted by #3924");
  // baseSha is already present locally (HEAD of depth=1 clone); only pr3924Sha is missing -> 1 fetch.
  expect(countTrace2Fetches(traceFile)).toBe(1);

  // 4. A line with #3924 whose item is not at the pinned commit (false number) -> exit 1
  writeBaseline(repo.root, "stopped-write-note", [
    itemLine("alpha"),
    `${itemLine("alpha", betaFile)}\t#3924`,
  ]);
  const case4 = runCensus(repo, ["--rule", "stopped-write-note", "--base", baseSha]);
  expect(case4.exitCode).toBe(1);

  // 5. A spyon-api line with #3924 above that commit's count (4) -> exit 1
  writeBaseline(repo.root, "spyon-api", [`${inboxFile}\t2`, `${inboxFile}\t5\t#3924`]);
  const case5 = runCensus(repo, ["--rule", "spyon-api", "--base", baseSha]);
  expect(case5.exitCode).toBe(1);

  // 6. A line with #9999, which heads.txt does not pin -> exit 1
  writeBaseline(repo.root, "stopped-write-note", [itemLine("alpha"), `${itemLine("beta")}\t#9999`]);
  const case6 = runCensus(repo, ["--rule", "stopped-write-note", "--base", baseSha]);
  expect(case6.exitCode).toBe(1);
  expect(case6.output).toContain("#9999");

  // 7. A pinned commit that cannot be fetched -> exit 1
  const nonexistentSha = "1111111111111111111111111111111111111111";
  writeHeads(repo.root, [`#3924\t${nonexistentSha}\t${baseSha}`]);
  writeBaseline(repo.root, "stopped-write-note", [itemLine("alpha"), `${itemLine("beta")}\t#3924`]);
  const case7 = runCensus(repo, ["--rule", "stopped-write-note", "--base", baseSha]);
  expect(case7.exitCode).toBe(1);

  // 8. Two #3924 lines for an item that #3924 adds once -> exit 1 naming the second line
  writeHeads(repo.root, [`#3924\t${pr3924Sha}\t${baseSha}`]);
  writeBaseline(repo.root, "stopped-write-note", [
    itemLine("alpha"),
    `${itemLine("beta")}\t#3924`,
    `${itemLine("beta")}\t#3924`,
  ]);
  const case8 = runCensus(repo, ["--rule", "stopped-write-note", "--base", baseSha]);
  expect(case8.exitCode).toBe(1);
  expect(case8.output).toContain("#3924");
  expect(case8.output).toContain(betaFile);
});

test("G-13: an unreadable base exits 1 naming the base", () => {
  const repo = createRepo();
  writeBaseline(repo.root, "stopped-write-note", []);
  commitAll(repo, "baseline");

  const unknownBase = "deadbeefdeadbeefdeadbeefdeadbeefdeadbeef";
  const result = runCensus(repo, ["--rule", "stopped-write-note", "--base", unknownBase]);
  expect(result.exitCode).toBe(1);
  expect(result.output).toContain(unknownBase);
});

test("G-14: a population with 0 files prints UNKNOWN and exits 1", () => {
  const repo = createRepo();
  writeBaseline(repo.root, "stopped-write-note", []);
  const base = commitAll(repo, "baseline");

  // Remove the only proof-editor test file so proof-editor-tests has 0 files
  rmSync(join(repo.root, "packages/proof-editor/tests/clean.test.ts"));

  const result = runCensus(repo, ["--rule", "stopped-write-note", "--base", base]);
  expect(result.exitCode).toBe(1);
  expect(result.output).toContain("UNKNOWN");
  expect(result.output).toContain("proof-editor-tests");
});

test("G-15: --update drops stale unnumbered lines, lowers unnumbered counts, keeps numbered lines, adds nothing", () => {
  const repo = createRepo({
    [alphaFile]: fixture("clean-web-test"),
    [betaFile]: fixture("stopped-write-beta"),
    [inboxFile]: spyonFile(2),
  });
  writeBaseline(repo.root, "stopped-write-note", [
    itemLine("alpha", alphaFile),
    `${itemLine("alpha", betaFile)}\t#3924`,
  ]);
  writeBaseline(repo.root, "spyon-api", [`${inboxFile}\t5`, `${inboxFile}\t9\t#6606`]);
  commitAll(repo, "initial baselines");

  const result = runCensus(repo, [
    "--rule",
    "stopped-write-note",
    "--rule",
    "spyon-api",
    "--update",
  ]);
  expect(result.exitCode).toBe(0);

  // Unnumbered alpha dropped; numbered #3924 kept; new beta NOT added.
  expect(readBaselineLines(repo.root, "stopped-write-note")).toEqual([
    `${itemLine("alpha", betaFile)}\t#3924`,
  ]);
  // Unnumbered 5 lowered to 2; numbered #6606 kept.
  expect(readBaselineLines(repo.root, "spyon-api")).toEqual([
    `${inboxFile}\t2`,
    `${inboxFile}\t9\t#6606`,
  ]);
});

test("G-16: --seed over a tree and three revisions with Inbox.test.tsx counts (147; 147, 151, 136)", () => {
  const { repo, mainSha, sha3924, sha6606, sha2813, seedArgs } = threePullRequests();

  const result = runCensus(repo, seedArgs);
  expect(result.exitCode).toBe(0);

  // stopped-write-note: alpha (main, unnumbered), beta (#3924), alpha-in-beta (#6606).
  // alpha was at both PRs and merge base, so it gets NO number!
  expect(readBaselineLines(repo.root, "stopped-write-note")).toEqual(
    [
      itemLine("alpha", alphaFile),
      `${itemLine("beta", betaFile)}\t#3924`,
      `${itemLine("alpha", betaFile)}\t#6606`,
    ].sort(compareCodeUnit)
  );

  // spyon-api: 147 unnumbered, 151 #6606 only (147 and 136 are not > 147).
  expect(readBaselineLines(repo.root, "spyon-api")).toEqual([
    `${inboxFile}\t147`,
    `${inboxFile}\t151\t#6606`,
  ]);

  // heads.txt pins each revision and its merge base
  const headsLines = readFileSync(headsPath(repo.root), "utf8").trim().split("\n");
  expect(headsLines).toEqual([
    `#2813\t${sha2813}\t${mainSha}`,
    `#3924\t${sha3924}\t${mainSha}`,
    `#6606\t${sha6606}\t${mainSha}`,
  ]);
});

test("G-17: --drop 6606 over G-16 baselines drops #6606 only and passes against base", () => {
  const { repo, mainSha, sha3924, sha2813, seedArgs } = threePullRequests();
  const seed = runCensus(repo, seedArgs);
  expect(seed.exitCode).toBe(0);
  const seededBase = commitAll(repo, "seeded baselines");

  const drop = runCensus(repo, [
    "--rule",
    "stopped-write-note",
    "--rule",
    "spyon-api",
    "--drop",
    "6606",
  ]);
  expect(drop.exitCode).toBe(0);

  expect(readBaselineLines(repo.root, "spyon-api")).toEqual([`${inboxFile}\t147`]);
  expect(readBaselineLines(repo.root, "stopped-write-note")).toEqual(
    [itemLine("alpha", alphaFile), `${itemLine("beta", betaFile)}\t#3924`].sort(compareCodeUnit)
  );
  const headsLines = readFileSync(headsPath(repo.root), "utf8").trim().split("\n");
  expect(headsLines).toEqual([`#2813\t${sha2813}\t${mainSha}`, `#3924\t${sha3924}\t${mainSha}`]);

  const check = runCensus(repo, [
    "--rule",
    "stopped-write-note",
    "--rule",
    "spyon-api",
    "--base",
    seededBase,
  ]);
  expect(check.exitCode).toBe(0);
});

test("G-18: moving a numbered allowance to the unnumbered line fails as a raised count, and stripping #3924 as an added entry", () => {
  const repo = createRepo({
    [alphaFile]: fixture("stopped-write-alpha"),
    [betaFile]: fixture("stopped-write-beta"),
    [inboxFile]: spyonFile(151),
  });
  writeBaseline(repo.root, "spyon-api", [`${inboxFile}\t147`, `${inboxFile}\t151\t#6606`]);
  writeBaseline(repo.root, "stopped-write-note", [
    itemLine("alpha", alphaFile),
    `${itemLine("beta", betaFile)}\t#3924`,
  ]);
  const base = commitAll(repo, "seeded base");

  // 1. Replace 147 and 151 #6606 with 151 (unnumbered)
  writeBaseline(repo.root, "spyon-api", [`${inboxFile}\t151`]);
  const spyonRes = runCensus(repo, ["--rule", "spyon-api", "--base", base]);
  expect(spyonRes.exitCode).toBe(1);
  expect(spyonRes.output).toContain(`spyon-api: raised count: ${inboxFile}\t151 (base 147)`);
  expect(spyonRes.output).not.toContain("added entry");

  // 2. Strip #3924 from an item line
  writeBaseline(repo.root, "stopped-write-note", [
    itemLine("alpha", alphaFile),
    itemLine("beta", betaFile),
  ]);
  const itemRes = runCensus(repo, ["--rule", "stopped-write-note", "--base", base]);
  expect(itemRes.exitCode).toBe(1);
  expect(itemRes.output).toContain(
    `stopped-write-note: added entry: ${itemLine("beta", betaFile)}`
  );
  expect(itemRes.output).not.toContain("raised count");
});

test("G-19: a numbered line that no item matches warns naming the line and #2813 and exits 0", () => {
  const repo = createRepo();
  writeBaseline(repo.root, "stopped-write-note", [`${itemLine("beta", betaFile)}\t#2813`]);
  const base = commitAll(repo, "with #2813 line");

  const result = runCensus(repo, ["--rule", "stopped-write-note", "--base", base]);
  expect(result.exitCode).toBe(0);
  expect(result.output).toContain("stale");
  expect(result.output).toContain("#2813");
  expect(result.output).toContain(betaFile);
});

test("G-20: item held at merge base and pinned head but removed in working tree gets no --seed line and fails hand-written #3924 line", () => {
  const repo = createRepo({
    [goingAnswerFile]: fixture("going-answer-read"),
  });
  const baseSha = git(repo.root, repo.env, ["rev-parse", "HEAD"]);
  createBareOrigin(repo);
  git(repo.root, repo.env, ["fetch", "origin"]);

  // PR #3924 branches from baseSha and keeps going-answer-no-link.test.ts unchanged
  git(repo.root, repo.env, ["checkout", "-b", "pr-3924", baseSha]);
  writeFiles(repo.root, { "packages/dispatch/e2e/note.ts": "export const pr = 3924;\n" });
  const sha3924 = commitAll(repo, "pr 3924 keeps source read");

  // Working tree on a new branch removes the source read
  git(repo.root, repo.env, ["checkout", "-b", "cleanup", baseSha]);
  writeFiles(repo.root, { [goingAnswerFile]: fixture("clean-proof-test") });

  const seed = runCensus(repo, ["--rule", "source-text-read", "--seed", `3924=${sha3924}`]);
  expect(seed.exitCode).toBe(0);
  expect(readBaselineLines(repo.root, "source-text-read")).toEqual([]);

  // Hand-write a #3924 line for it and check against baseSha (which has no baseline file)
  const readLine = fixture("going-answer-read")
    .split("\n")
    .find((line) => line.includes("lib-headless"))
    ?.trim()
    .replace(/^export const sourceText = /, "")
    .replace(/;$/, "");
  if (readLine === undefined) throw new Error("missing readLine in fixture");
  writeBaseline(repo.root, "source-text-read", [`${goingAnswerFile}\t${readLine}\t#3924`]);

  const check = runCensus(repo, ["--rule", "source-text-read", "--base", baseSha]);
  expect(check.exitCode).toBe(1);
  expect(check.output).toContain("#3924");
});

test("G-23: landing rule warns on stale lines above base and tree, and fails on lines the tree holds above base", () => {
  const repo = createRepo({
    [alphaFile]: fixture("stopped-write-alpha"),
    [inboxFile]: spyonFile(1),
  });
  const baseSha = git(repo.root, repo.env, ["rev-parse", "HEAD"]);

  // Base holds no baselines; head lands baselines with an extra item (beta) and count (3, vs
  // base 1 and tree 1) — the RelatedItems shape after main removed items post-seeding.
  writeBaseline(repo.root, "stopped-write-note", [itemLine("alpha"), itemLine("beta")]);
  writeBaseline(repo.root, "spyon-api", [`${inboxFile}\t3`]);

  const stale = runCensus(repo, [
    "--rule",
    "stopped-write-note",
    "--rule",
    "spyon-api",
    "--base",
    baseSha,
  ]);
  expect(stale.exitCode).toBe(0);
  expect(stale.output).toContain(`stopped-write-note: stale: ${itemLine("beta")}`);
  expect(stale.output).toContain(
    `spyon-api: stale: ${inboxFile}: count 1 is below baseline allowance 3`
  );
  expect(stale.stderr).not.toContain("added entry");
  expect(stale.stderr).not.toContain("raised count");

  // When the checked tree itself holds the extra item and the raised count above base, landing fails.
  writeFiles(repo.root, {
    [betaFile]: fixture("stopped-write-beta"),
    [inboxFile]: spyonFile(3),
  });
  const added = runCensus(repo, [
    "--rule",
    "stopped-write-note",
    "--rule",
    "spyon-api",
    "--base",
    baseSha,
  ]);
  expect(added.exitCode).toBe(1);
  expect(added.stderr).toContain(
    `stopped-write-note: added entry: ${itemLine("beta")} (not at base)`
  );
  expect(added.stderr).toContain(`spyon-api: raised count: ${inboxFile}\t3 (base count 1)`);
});

test("G-24: the check with no --rule prints the fake of each product, and fails naming a product the registry drops", () => {
  const repo = createRepo();
  const base = git(repo.root, repo.env, ["rev-parse", "HEAD"]);

  const listed = runCensus(repo, ["--base", base]);
  expect(listed.exitCode).toBe(0);
  expect(listed.stdout).toContain("  fakes: 9\n");
  expect(listed.stdout).toContain(
    "fakes: the Go fake the browser harness starts for each product, its contract test file and the command that runs that test (4 items)"
  );
  for (const { product } of cleanFakes.fakes) {
    expect(listed.stdout).toContain(`  ${fakesRegistryPath}: ${product}: packages/envoy/`);
  }
  expect(listed.stdout).toContain(
    `  ${fakesRegistryPath}: broker: packages/envoy/cipherfake, contract test packages/envoy/cipherfake/conformance_test.go, run in packages/envoy with BROKER_TEST_DATABASE_URL set: go test -count=1 -run '^TestTheFakeAnswersAsTheBrokerDoes$' ./cipherfake/`
  );

  // The census reads the registry and the Go files it names at a revision as well.
  const atBase = readRevisionPopulations(repo.root, base, new Set(["fakes"]));
  expect(atBase.get("fakes")?.map((file) => file.path)).toEqual(
    Object.keys(fakesTree).sort(compareCodeUnit)
  );

  const dropped = {
    fakes: cleanFakes.fakes.filter(({ product }) => product !== "embedder"),
  };
  writeFiles(repo.root, { [fakesRegistryPath]: JSON.stringify(dropped) });
  const refused = runCensus(repo, ["--base", base]);
  expect(refused.exitCode).toBe(1);
  expect(refused.stderr).toContain(`error: ${fakesRegistryPath}: names no fake of embedder`);
});

test("I-1: web-tests population matches the files bun test collects under --reporter=junit", () => {
  const repo = createRepo();
  const webSrc = join(repo.root, "packages", "dispatch", "web", "src", "i1");
  mkdirSync(webSrc, { recursive: true });

  const endings = [".test", "_test", ".spec", "_spec"];
  const extensions = ["ts", "tsx", "js", "jsx", "mjs", "cjs", "mts", "cts"];
  const mixedCase = ["m.TEST.ts", "m.Test.ts", "m.SPEC.ts", "m_TEST.ts", "m.Spec.Ts", "m.test.TS"];
  const excluded = ["m.fixture.ts", "test.ts", "m.test.d.ts", "m-test.ts", "m.tests.ts"];

  const allRelPaths: string[] = [];
  for (const ending of endings) {
    for (const ext of extensions) {
      allRelPaths.push(`f${ending}.${ext}`);
    }
  }
  // Put each mixed-case filename in its own directory so Bun's module cache does not fold
  // case-colliding names like `m.TEST.ts` and `m.Test.ts` in the same folder.
  for (const [index, name] of mixedCase.entries()) {
    allRelPaths.push(`c${index}/${name}`);
  }
  allRelPaths.push(...excluded);

  const trivial = fixture("trivial-bun-test");
  for (const relPath of allRelPaths) {
    const full = join(webSrc, relPath);
    mkdirSync(dirname(full), { recursive: true });
    writeFileSync(full, trivial, "utf8");
  }

  // Run bun test over the scratch tree with junit output
  const reportDir = makeDir("i1-junit");
  const reportFile = join(reportDir, "report.xml");
  const bunRun = Bun.spawnSync(
    [process.execPath, "test", webSrc, "--reporter=junit", `--reporter-outfile=${reportFile}`],
    {
      cwd: repo.root,
      env: makeEnv(repo.home),
      stdin: "ignore",
      stdout: "pipe",
      stderr: "pipe",
    }
  );
  expect(bunRun.exitCode).toBe(0);

  // Extract file="..." paths without parsing XML tags
  const xml = readFileSync(reportFile, "utf8");
  const junitFiles = new Set<string>();
  for (const match of xml.matchAll(/\bfile="([^"]+)"/g)) {
    const raw = match[1];
    if (raw === undefined) continue;
    const abs = resolve(repo.root, raw);
    junitFiles.add(relative(repo.root, abs).replaceAll("\\", "/"));
  }

  const populations = readWorkingTreePopulations(repo.root);
  const censusI1 = (populations.get("web-tests") ?? [])
    .map((f) => f.path)
    .filter((p) => p.startsWith("packages/dispatch/web/src/i1/"))
    .sort(compareCodeUnit);

  const junitSorted = [...junitFiles].sort(compareCodeUnit);
  expect(junitSorted.length).toBe(38);
  expect(censusI1).toEqual(junitSorted);
});

test("B-1: CENSUS_BASE selects the comparison base commit", () => {
  const repo = createRepo({ [alphaFile]: fixture("stopped-write-alpha") });
  writeBaseline(repo.root, "stopped-write-note", [itemLine("alpha")]);
  const firstBase = commitAll(repo, "first base");

  // Second commit adds beta item and its baseline line
  writeFiles(repo.root, { [betaFile]: fixture("stopped-write-beta") });
  writeBaseline(repo.root, "stopped-write-note", [itemLine("alpha"), itemLine("beta")]);
  commitAll(repo, "second commit");

  // With CENSUS_BASE=firstBase, beta's baseline entry is an added entry
  const result = runCensus(repo, ["--rule", "stopped-write-note"], { CENSUS_BASE: firstBase });
  expect(result.exitCode).toBe(1);
  expect(result.output).toContain("added entry");
  expect(result.output).toContain(betaFile);
});

test("B-2: GITHUB_EVENT_NAME=merge_group in a depth=1 clone resolves the main commit below it", () => {
  const source = createRepo({ [alphaFile]: fixture("stopped-write-alpha") });
  writeBaseline(source.root, "stopped-write-note", [itemLine("alpha")]);
  const mainTip = commitAll(source, "main tip");

  // Queue commit built on mainTip that adds beta + baseline line
  git(source.root, source.env, ["checkout", "-b", "queue-head", mainTip]);
  writeFiles(source.root, { [betaFile]: fixture("stopped-write-beta") });
  writeBaseline(source.root, "stopped-write-note", [itemLine("alpha"), itemLine("beta")]);
  commitAll(source, "queue commit");

  git(source.root, source.env, ["checkout", "main"]);
  const origin = createBareOrigin(source);
  git(source.root, source.env, ["push", "origin", "queue-head:refs/heads/queue-head"]);

  // Depth=1 clone of queue-head
  const repo = shallowClone("b2-clone", origin, "queue-head");

  const result = runCensus(repo, ["--rule", "stopped-write-note"], {
    GITHUB_EVENT_NAME: "merge_group",
  });
  expect(result.exitCode).toBe(1);
  expect(result.output).toContain("added entry");
  expect(result.output).toContain(betaFile);
});

test("B-3: GITHUB_EVENT_NAME=pull_request in a depth=1 clone resolves head's merge base with main (plain and stacked)", () => {
  const source = createRepo({ [alphaFile]: fixture("stopped-write-alpha") });
  writeBaseline(source.root, "stopped-write-note", [itemLine("alpha")]);
  const forkBase = commitAll(source, "fork base on main");

  // Parent branch forks from forkBase
  git(source.root, source.env, ["checkout", "-b", "parent-branch", forkBase]);
  writeFiles(source.root, { "packages/dispatch/e2e/parent.ts": "export const parent = 1;\n" });
  const parentBase = commitAll(source, "parent commit");

  // Child stacked PR forks from parentBase and adds beta + baseline line
  git(source.root, source.env, ["checkout", "-b", "child-pr", parentBase]);
  writeFiles(source.root, { [betaFile]: fixture("stopped-write-beta") });
  writeBaseline(source.root, "stopped-write-note", [itemLine("alpha"), itemLine("beta")]);
  const childHead = commitAll(source, "child PR adds beta");

  // Meanwhile main advances with a new item (still on main, already baselined on main)
  git(source.root, source.env, ["checkout", "main"]);
  const mainExtraFile = "packages/dispatch/web/src/main-extra.test.ts";
  writeFiles(source.root, { [mainExtraFile]: fixture("stopped-write-beta") });
  writeBaseline(source.root, "stopped-write-note", [
    itemLine("alpha"),
    itemLine("beta", mainExtraFile),
  ]);
  const newerMain = commitAll(source, "newer main");

  // Parent branch merges newerMain AFTER child forked
  git(source.root, source.env, ["checkout", "parent-branch"]);
  git(source.root, source.env, ["merge", "--no-ff", "-m", "merge newer main", newerMain]);
  const parentTip = git(source.root, source.env, ["rev-parse", "HEAD"]);

  // GitHub builds a merge ref of childHead into parentTip (stacked PR)
  git(source.root, source.env, ["checkout", "-b", "pr-merge-ref", parentTip]);
  // Merge childHead keeping child's baseline + mainExtra's baseline in the merge ref
  git(source.root, source.env, [
    "merge",
    "--no-ff",
    "-X",
    "theirs",
    "-m",
    "merge child into parent",
    childHead,
  ]);
  writeBaseline(source.root, "stopped-write-note", [
    itemLine("alpha"),
    itemLine("beta"),
    itemLine("beta", mainExtraFile),
  ]);
  commitAll(source, "merge ref baseline");

  // Also create a plain PR on main (forking from newerMain, adding beta)
  git(source.root, source.env, ["checkout", "-b", "plain-pr", newerMain]);
  writeFiles(source.root, { [betaFile]: fixture("stopped-write-beta") });
  writeBaseline(source.root, "stopped-write-note", [
    itemLine("alpha"),
    itemLine("beta", mainExtraFile),
    itemLine("beta"),
  ]);
  const plainPrHead = commitAll(source, "plain pr adds beta");

  git(source.root, source.env, ["checkout", "-b", "plain-merge-ref", newerMain]);
  git(source.root, source.env, ["merge", "--no-ff", "-m", "merge plain pr", plainPrHead]);

  git(source.root, source.env, ["checkout", "main"]);
  const origin = createBareOrigin(source);
  git(source.root, source.env, ["push", "origin", "pr-merge-ref:refs/heads/pr-merge-ref"]);
  git(source.root, source.env, ["push", "origin", "plain-merge-ref:refs/heads/plain-merge-ref"]);
  git(source.root, source.env, ["push", "origin", `${childHead}:refs/heads/child-pr`]);
  git(source.root, source.env, ["push", "origin", `${plainPrHead}:refs/heads/plain-pr`]);

  // Case A: plain PR on main in a depth=1 clone
  {
    const clone = shallowClone("b3-plain", origin, "plain-merge-ref");
    const eventPath = join(clone.scratch, "event.json");
    writeFileSync(eventPath, JSON.stringify({ pull_request: { head: { sha: plainPrHead } } }));
    const result = runCensus(clone, ["--rule", "stopped-write-note"], {
      GITHUB_EVENT_NAME: "pull_request",
      GITHUB_EVENT_PATH: eventPath,
    });
    expect(result.exitCode).toBe(1);
    expect(result.stdout).toContain(`base: ${newerMain} `);
    expect(result.stderr).toContain("added entry");
    expect(result.stderr).toContain(betaFile);
    expect(result.stderr).not.toContain(mainExtraFile);
  }

  // Case B: stacked PR whose target branch merged newer main after child forked.
  // Base must be forkBase (where child forked from main), NOT parentTip or newerMain, and the
  // baseline check compares childHead's baselines (alpha, beta) with forkBase's (alpha).
  {
    const clone = shallowClone("b3-stacked", origin, "pr-merge-ref");
    const eventPath = join(clone.scratch, "event.json");
    writeFileSync(eventPath, JSON.stringify({ pull_request: { head: { sha: childHead } } }));
    const result = runCensus(clone, ["--rule", "stopped-write-note"], {
      GITHUB_EVENT_NAME: "pull_request",
      GITHUB_EVENT_PATH: eventPath,
    });
    expect(result.exitCode).toBe(1);
    expect(result.stdout).toContain(`base: ${forkBase} `);
    expect(result.stderr).toContain("added entry");
    expect(result.stderr).toContain(betaFile);
    expect(result.stderr).not.toContain(mainExtraFile);
  }
});

test("B-4: GITHUB_EVENT_NAME=workflow_dispatch resolves fork on a branch, and HEAD on main", () => {
  const source = createRepo({ [alphaFile]: fixture("stopped-write-alpha") });
  writeBaseline(source.root, "stopped-write-note", [itemLine("alpha")]);
  const mainTip = commitAll(source, "main tip");

  // Branch forked from main adds beta + baseline line
  git(source.root, source.env, ["checkout", "-b", "feature", mainTip]);
  writeFiles(source.root, { [betaFile]: fixture("stopped-write-beta") });
  writeBaseline(source.root, "stopped-write-note", [itemLine("alpha"), itemLine("beta")]);
  commitAll(source, "feature commit");

  git(source.root, source.env, ["checkout", "main"]);
  createBareOrigin(source);
  git(source.root, source.env, ["fetch", "origin"]);

  // On feature branch -> base is mainTip -> fails on added entry
  git(source.root, source.env, ["checkout", "feature"]);
  const onBranch = runCensus(source, ["--rule", "stopped-write-note"], {
    GITHUB_EVENT_NAME: "workflow_dispatch",
  });
  expect(onBranch.exitCode).toBe(1);
  expect(onBranch.output).toContain("added entry");
  expect(onBranch.output).toContain(betaFile);

  // On main itself -> base is HEAD -> passes trivially
  git(source.root, source.env, ["checkout", "main"]);
  const onMain = runCensus(source, ["--rule", "stopped-write-note"], {
    GITHUB_EVENT_NAME: "workflow_dispatch",
  });
  expect(onMain.exitCode).toBe(0);
});

test("B-5: no origin/main to fetch exits 1 naming main", () => {
  const repo = createRepo();
  writeBaseline(repo.root, "stopped-write-note", []);
  commitAll(repo, "no origin");

  const result = runCensus(repo, ["--rule", "stopped-write-note"]);
  expect(result.exitCode).toBe(1);
  expect(result.output.toLowerCase()).toContain("main");
});

test("B-6: GITHUB_EVENT_NAME=pull_request on an open PR forked before baselines landed passes against main's baselines", () => {
  const source = createRepo({ [alphaFile]: fixture("clean-web-test") });
  const forkBase = commitAll(source, "main before baselines landed");

  // Open PR (like #2813 or an unrelated Go PR) forked from forkBase and touches no baseline.
  git(source.root, source.env, ["checkout", "-b", "open-pr", forkBase]);
  writeFiles(source.root, { "packages/daemon/open-pr.go": "package daemon\n" });
  const openPrHead = commitAll(source, "open PR unrelated change");

  // Later on main, before the census lands, main holds an existing item; then the census lands its baseline.
  git(source.root, source.env, ["checkout", "main"]);
  writeFiles(source.root, { [alphaFile]: fixture("stopped-write-alpha") });
  commitAll(source, "main gains an item before census lands");
  writeBaseline(source.root, "stopped-write-note", [itemLine("alpha")]);
  writeHeads(source.root, []);
  const mainWithBaselines = commitAll(source, "main lands census baselines");

  // GitHub checks out the synthetic merge commit merge(mainWithBaselines, openPrHead).
  git(source.root, source.env, ["checkout", "-b", "open-pr-merge-ref", mainWithBaselines]);
  git(source.root, source.env, ["merge", "--no-ff", "-m", "merge open PR into main", openPrHead]);

  git(source.root, source.env, ["checkout", "main"]);
  const origin = createBareOrigin(source);
  git(source.root, source.env, [
    "push",
    "origin",
    "open-pr-merge-ref:refs/heads/open-pr-merge-ref",
  ]);
  git(source.root, source.env, ["push", "origin", `${openPrHead}:refs/heads/open-pr`]);

  const clone = shallowClone("b6-pre-baseline-pr", origin, "open-pr-merge-ref");
  const eventPath = join(clone.scratch, "event.json");
  writeFileSync(eventPath, JSON.stringify({ pull_request: { head: { sha: openPrHead } } }));
  const result = runCensus(clone, ["--rule", "stopped-write-note"], {
    GITHUB_EVENT_NAME: "pull_request",
    GITHUB_EVENT_PATH: eventPath,
  });
  expect(result.exitCode).toBe(0);
  expect(result.stderr).not.toContain("added entry");
});

test("B-7: CENSUS_HEAD and --head name the commit whose baselines are compared with the base", () => {
  const repo = createRepo({ [alphaFile]: fixture("stopped-write-alpha") });
  writeBaseline(repo.root, "stopped-write-note", [itemLine("alpha")]);
  const baseSha = commitAll(repo, "base with alpha");

  // Head commit edits no baseline.
  writeFiles(repo.root, { "packages/dispatch/web/src/unrelated.ts": "export const u = 1;\n" });
  const headSha = commitAll(repo, "head touches no baseline");

  // The checked tree adds beta and its baseline line.
  writeFiles(repo.root, { [betaFile]: fixture("stopped-write-beta") });
  writeBaseline(repo.root, "stopped-write-note", [itemLine("alpha"), itemLine("beta")]);

  // Without CENSUS_HEAD / --head, the checked tree's baselines are compared -> added entry.
  const withoutHead = runCensus(repo, ["--rule", "stopped-write-note", "--base", baseSha]);
  expect(withoutHead.exitCode).toBe(1);
  expect(withoutHead.stdout).toContain("head: the checked tree ");
  expect(withoutHead.stderr).toContain("added entry");
  expect(withoutHead.stderr).toContain(betaFile);

  // With CENSUS_HEAD, headSha's baselines (alpha alone) are compared with baseSha's -> exit 0.
  const viaEnv = runCensus(repo, ["--rule", "stopped-write-note", "--base", baseSha], {
    CENSUS_HEAD: headSha,
  });
  expect(viaEnv.exitCode).toBe(0);
  expect(viaEnv.stdout).toContain(`head: ${headSha} `);
  expect(viaEnv.stderr).not.toContain("added entry");

  // With --head, the same.
  const viaCli = runCensus(repo, [
    "--rule",
    "stopped-write-note",
    "--base",
    baseSha,
    "--head",
    headSha,
  ]);
  expect(viaCli.exitCode).toBe(0);
  expect(viaCli.stdout).toContain(`head: ${headSha} `);
  expect(viaCli.stderr).not.toContain("added entry");
});

test("B-8: pull_request fails on a baseline line the head adds even when the merge ref does not hold it", () => {
  const source = createRepo({ [alphaFile]: fixture("stopped-write-alpha") });
  writeBaseline(source.root, "stopped-write-note", [itemLine("alpha")]);
  const forkBase = commitAll(source, "main with alpha");

  // PR head adds beta and its baseline line.
  git(source.root, source.env, ["checkout", "-b", "pr-head", forkBase]);
  writeFiles(source.root, { [betaFile]: fixture("stopped-write-beta") });
  writeBaseline(source.root, "stopped-write-note", [itemLine("alpha"), itemLine("beta")]);
  const prHead = commitAll(source, "pr adds beta and baseline line");

  // Merge ref carries main's tree (alpha + alpha's baseline only; no beta item and no beta line).
  git(source.root, source.env, ["checkout", "-b", "pr-merge-ref", forkBase]);
  git(source.root, source.env, [
    "merge",
    "--no-ff",
    "-s",
    "ours",
    "-m",
    "merge ref without head baseline line",
    prHead,
  ]);

  git(source.root, source.env, ["checkout", "main"]);
  const origin = createBareOrigin(source);
  git(source.root, source.env, ["push", "origin", "pr-merge-ref:refs/heads/pr-merge-ref"]);
  git(source.root, source.env, ["push", "origin", `${prHead}:refs/heads/pr-head`]);

  const clone = shallowClone("b8-head-only-baseline", origin, "pr-merge-ref");
  const eventPath = join(clone.scratch, "event.json");
  writeFileSync(eventPath, JSON.stringify({ pull_request: { head: { sha: prHead } } }));
  const result = runCensus(clone, ["--rule", "stopped-write-note"], {
    GITHUB_EVENT_NAME: "pull_request",
    GITHUB_EVENT_PATH: eventPath,
  });
  expect(result.exitCode).toBe(1);
  expect(result.stdout).toContain(`base: ${forkBase} `);
  expect(result.stdout).toContain(`head: ${prHead} `);
  expect(result.stderr).toContain("added entry");
  expect(result.stderr).toContain(betaFile);
  expect(result.stderr).not.toContain("new item");
});

const waitsFile = "packages/dispatch/web/src/waits.test.ts";

/** The items `fixed-waits` finds in one planted file, by the rule's own Biome run. */
async function waitsIn(path: string, text: string): Promise<Item[]> {
  return [...(await fixedWaits.find([{ path, text }]))];
}

/** An item's line of a baseline without a number. */
function entryOf(item: Item): string {
  return `${item.file}\t${item.content}`;
}

/** A repository whose base lists the one wait of `wait-once` in the allow-list. */
async function allowListedWait(): Promise<{ repo: RepoHandle; base: string; wait: Item }> {
  const repo = createRepo({ [waitsFile]: fixture("wait-once") });
  const [wait, ...more] = await waitsIn(waitsFile, fixture("wait-once"));
  if (wait === undefined || more.length > 0) throw new Error("wait-once holds one wait");
  writeBaseline(repo.root, "fixed-waits", [entryOf(wait)]);
  const base = commitAll(repo, "the allow-list lists the wait");
  return { repo, base, wait };
}

test("G-22: a rewrite with no --rule takes fixed-waits too, and the check with no --rule does not", async () => {
  const repo = createRepo({ [waitsFile]: fixture("wait-once") });
  const [wait] = await waitsIn(waitsFile, fixture("wait-once"));
  const [gone] = await waitsIn("packages/dispatch/e2e/gone.ts", fixture("wait-module"));
  if (wait === undefined || gone === undefined) throw new Error("the fixtures hold a wait each");
  writeBaseline(repo.root, "fixed-waits", [entryOf(wait), entryOf(gone)]);
  commitAll(repo, "an allow-list with a stale line");

  const update = runCensus(repo, ["--update"]);
  expect(update.exitCode).toBe(0);
  expect(readBaselineLines(repo.root, "fixed-waits")).toEqual([entryOf(wait)]);

  writeBaseline(repo.root, "fixed-waits", []);
  const base = commitAll(repo, "an empty allow-list");
  const check = runCensus(repo, ["--base", base]);
  expect(check.output).not.toContain("fixed-waits");
  expect(check.exitCode).toBe(0);
});

test("A-1: an old wait listed in the allow-list passes", async () => {
  const { repo, base, wait } = await allowListedWait();
  expect(wait.line).toBe(3);
  const result = runCensus(repo, ["--rule", "fixed-waits", "--base", base]);
  expect(result.exitCode).toBe(0);
  expect(result.output).toContain("no-fixed-wait");
  expect(result.output).toContain(`${waitsFile}:3: ${wait.content}`);
});

test("A-2: an identical second call in the same file fails, naming both lines", async () => {
  const { repo, base, wait } = await allowListedWait();
  writeFiles(repo.root, { [waitsFile]: fixture("wait-twice") });
  const result = runCensus(repo, ["--rule", "fixed-waits", "--base", base]);
  expect(result.exitCode).toBe(1);
  expect(result.output).toContain(
    `fixed-waits: new item: ${waitsFile}: ${wait.content} (lines 3, 4)`
  );
});

test("A-3: adding the second call's line to the allow-list fails against the base", async () => {
  const { repo, base, wait } = await allowListedWait();
  writeFiles(repo.root, { [waitsFile]: fixture("wait-twice") });
  writeBaseline(repo.root, "fixed-waits", [entryOf(wait), entryOf(wait)]);
  const result = runCensus(repo, ["--rule", "fixed-waits", "--base", base]);
  expect(result.exitCode).toBe(1);
  expect(result.output).toContain(`fixed-waits: added entry: ${entryOf(wait)}`);
  expect(result.output).not.toContain("new item");
});

test("A-4: a removed wait leaves a warning and passes", async () => {
  const { repo, base, wait } = await allowListedWait();
  writeFiles(repo.root, { [waitsFile]: fixture("clean-web-test") });
  const result = runCensus(repo, ["--rule", "fixed-waits", "--base", base]);
  expect(result.exitCode).toBe(0);
  expect(result.output).toContain(`fixed-waits: stale: ${entryOf(wait)}`);
});

test("A-5: a listed multi-line new Promise whose timer changes is a new item and a stale line", async () => {
  const repo = createRepo({ [waitsFile]: fixture("wait-promise-50") });
  const [before] = await waitsIn(waitsFile, fixture("wait-promise-50"));
  const [after] = await waitsIn(waitsFile, fixture("wait-promise-60"));
  if (before === undefined || after === undefined) throw new Error("each fixture holds a wait");
  expect(before.content).toContain("50");
  writeBaseline(repo.root, "fixed-waits", [entryOf(before)]);
  const base = commitAll(repo, "the allow-list lists the 50 ms wait");

  writeFiles(repo.root, { [waitsFile]: fixture("wait-promise-60") });
  const result = runCensus(repo, ["--rule", "fixed-waits", "--base", base]);
  expect(result.exitCode).toBe(1);
  expect(result.output).toContain(`fixed-waits: new item: ${after.file}: ${after.content}`);
  expect(result.output).toContain(`fixed-waits: stale: ${entryOf(before)}`);
});

test("A-6: a wait in product code is no item", () => {
  const repo = createRepo({ "packages/dispatch/web/src/features/x/y.tsx": fixture("wait-module") });
  writeBaseline(repo.root, "fixed-waits", []);
  const base = commitAll(repo, "product code");
  const result = runCensus(repo, ["--rule", "fixed-waits", "--base", base]);
  expect(result.exitCode).toBe(0);
  expect(result.output).toContain("(0 items)");
});

/** Runs `fixed-waits` over a tree that plants `wait-module` at each of `paths`, with an empty
 *  allow-list, and holds that each is a new item: so the census handed each to Biome. */
async function eachHandedToBiome(paths: readonly string[]): Promise<void> {
  const repo = createRepo(Object.fromEntries(paths.map((path) => [path, fixture("wait-module")])));
  writeBaseline(repo.root, "fixed-waits", []);
  const base = commitAll(repo, "a wait in each file");
  const result = runCensus(repo, ["--rule", "fixed-waits", "--base", base]);
  expect(result.exitCode).toBe(1);
  for (const path of paths) {
    const [wait] = await waitsIn(path, fixture("wait-module"));
    if (wait === undefined) throw new Error(`wait-module holds a wait at ${path}`);
    expect(result.output).toContain(`fixed-waits: new item: ${path}: ${wait.content} (line 2)`);
  }
}

test("A-7: a wait in each of x.spec.mts, x_test.cts and x.Test.TS under web/src is an item each", async () => {
  await eachHandedToBiome([
    "packages/dispatch/web/src/x.spec.mts",
    "packages/dispatch/web/src/x_test.cts",
    "packages/dispatch/web/src/x.Test.TS",
  ]);
});

test("A-8: the census hands Biome acceptance drivers, upper-case extensions and its own files", async () => {
  await eachHandedToBiome([
    "packages/dispatch/e2e/acceptance/x.mts",
    "packages/dispatch/e2e/x.JS",
    "packages/dispatch/e2e/__tests__/census.test.ts",
    "packages/dispatch/e2e/tools/census/census.ts",
  ]);
});

/** Runs `fixed-waits` over one planted file, with an empty allow-list, and holds that it fails
 *  naming the file's one wait, its file and its line. */
async function failsNaming(path: string, text: string, line: number): Promise<void> {
  const repo = createRepo({ [path]: text });
  writeBaseline(repo.root, "fixed-waits", []);
  const base = commitAll(repo, "an unlisted wait");
  const [wait, ...more] = await waitsIn(path, text);
  if (wait === undefined || more.length > 0) throw new Error(`${path} holds one wait`);
  expect(wait.line).toBe(line);
  const result = runCensus(repo, ["--rule", "fixed-waits", "--base", base]);
  expect(result.exitCode).toBe(1);
  expect(result.output).toContain(`${path}:${line}: ${wait.content}`);
  expect(result.output).toContain(`fixed-waits: new item: ${path}: ${wait.content} (line ${line})`);
}

test("A-9: an unlisted wait under a biome-ignore of the plugin fails, naming it", async () => {
  await failsNaming(waitsFile, fixture("wait-under-ignore"), 4);
});

test("A-10: an unlisted wait in a file that starts with biome-ignore-all fails, naming it", async () => {
  await failsNaming(waitsFile, fixture("wait-under-ignore-all"), 4);
});

test("A-10: an unlisted wait inside a biome-ignore-start range fails, naming it", async () => {
  await failsNaming(waitsFile, fixture("wait-in-ignore-range"), 4);
});

test("A-10: F-2's file, whose biome-ignore names another rule, passes", () => {
  // F-2's file holds a biome-ignore of a root-config rule; its comment is planted as it stands.
  const otherRule =
    "packages/dispatch/web/src/features/issue-page/shared-controls.options.test.tsx";
  const repo = createRepo({ [otherRule]: fixture("ignore-other-rule") });
  writeBaseline(repo.root, "fixed-waits", []);
  const base = commitAll(repo, "a biome-ignore of another rule");
  const result = runCensus(repo, ["--rule", "fixed-waits", "--base", base]);
  expect(result.exitCode).toBe(0);
  expect(result.output).toContain("(0 items)");
});

const capturedDirectory = join(import.meta.dir, "fixtures", "census");

function captured(name: string): string {
  return readFileSync(join(capturedDirectory, name), "utf8");
}

/** The one path a captured report names: the path its input was handed to Biome under. */
function reportedPath(report: string): string {
  const { diagnostics } = JSON.parse(report) as {
    readonly diagnostics: readonly { readonly location: { readonly path: string } }[];
  };
  const paths = [...new Set(diagnostics.map((diagnostic) => diagnostic.location.path))];
  expect(paths.length).toBe(1);
  return paths[0] ?? "";
}

// F-1, captured from packages/dispatch, $scratch a directory of `mktemp -d`:
//   cp e2e/__tests__/fixtures/census/waits.txt "$scratch/x.e2e.ts"
//   ../../node_modules/.bin/biome lint --config-path=biome/fixed-waits.json --reporter=json \
//     --max-diagnostics=none "$scratch/x.e2e.ts" > e2e/__tests__/fixtures/census/biome-plugin.json
test("F-1: the reader makes each plugin diagnostic of a captured report an item", () => {
  const report = captured("biome-plugin.json");
  const path = "packages/dispatch/e2e/x.e2e.ts";
  const file: CensusFile = { path, text: captured("waits.txt") };
  expect(waitsOfReport(report, new Map([[reportedPath(report), file]]))).toEqual([
    { file: path, content: "page.waitForTimeout(500)", line: 9 },
    { file: path, content: "Bun.sleep(100)", line: 10 },
    { file: path, content: "sleep(20)", line: 11 },
    { file: path, content: "new Promise((resolve) => setTimeout(resolve, 50) )", line: 12 },
  ]);
});

// F-2, captured from packages/dispatch:
//   ../../node_modules/.bin/biome lint --config-path=biome/fixed-waits.json --reporter=json \
//     --max-diagnostics=none web/src/features/issue-page/shared-controls.options.test.tsx \
//     > e2e/__tests__/fixtures/census/biome-unused-suppression.json
test("F-2: an unused suppression of a root-config rule is no item and no error", () => {
  const report = captured("biome-unused-suppression.json");
  expect(report).toContain('"category": "suppressions/unused"');
  const named = "web/src/features/issue-page/shared-controls.options.test.tsx";
  const file: CensusFile = { path: `packages/dispatch/${named}`, text: "" };
  expect(waitsOfReport(report, new Map([[named, file]]))).toEqual([]);
});

// F-3, captured from packages/dispatch, $scratch a directory of `mktemp -d`:
//   printf 'const = ;\n' > "$scratch/x.ts"
//   ../../node_modules/.bin/biome lint --config-path=biome/fixed-waits.json --reporter=json \
//     --max-diagnostics=none "$scratch/x.ts" > e2e/__tests__/fixtures/census/biome-parse-error.json
test("F-3: a parse error fails the rule by name, in the reader and in the command", () => {
  const report = captured("biome-parse-error.json");
  const path = "packages/dispatch/e2e/x.ts";
  const file: CensusFile = { path, text: fixture("malformed-code") };
  const named = `fixed-waits: Biome reported parse at ${path}:1:7`;
  expect(() => waitsOfReport(report, new Map([[reportedPath(report), file]]))).toThrow(named);

  const repo = createRepo({ [path]: fixture("malformed-code") });
  writeBaseline(repo.root, "fixed-waits", []);
  const base = commitAll(repo, "a malformed code file");
  const result = runCensus(repo, ["--rule", "fixed-waits", "--base", base]);
  expect(result.exitCode).toBe(1);
  expect(result.output).toContain(named);
});

// F-4, captured from packages/dispatch, $scratch an empty directory of `mktemp -d`:
//   ../../node_modules/.bin/biome lint --config-path=biome/fixed-waits.json --reporter=json \
//     --max-diagnostics=none "$scratch" > e2e/__tests__/fixtures/census/biome-no-files.json
test("F-4: a report that checked no file fails the rule by name", () => {
  expect(() => waitsOfReport(captured("biome-no-files.json"), new Map())).toThrow(
    "fixed-waits: Biome's report checked no file"
  );
});
