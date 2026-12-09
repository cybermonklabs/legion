/**
 * The scan and the marks of the clone gate (packages/dispatch/web/scripts/clone-gate.ts, its
 * parts (1) and (2)), and the declared base its ratchet reads (part (3)). The scan finds a copy in
 * each file it lists, whatever ignore file, git attribute or jscpd configuration sits beside it,
 * and fails by name on a listed file it cannot
 * read. A copy kept on purpose passes only between a start mark that says why on its own line (up
 * to the first end of a block comment, a `*` followed by a `/`, or to the end of the line) and an
 * end mark, and the gate reads marks only in the files its scan reads, so a test file, which the
 * scan leaves out, holds no mark the gate reads.
 *
 * Each row runs the gate's own script, copied into a git repository of the row's own laid out as
 * packages/dispatch and packages/proof-editor are, which starts with a baseline that holds no
 * clone. Every row but the base-reading ones takes the head commit as the ratchet's base, so only
 * the scan and the marks decide it; those rows commit a baseline that grew and pass the immutable
 * base as CI_BASE_SHA, as the shard plan does, or pass the no-base fact of a local plan with no
 * base, CI_COMPARISON_KIND=none, under which the ratchet compares nothing and every other part
 * still decides. Base-selection policy is tested with
 * .github/scripts/edited-migrations-base.test.sh, outside this target.
 */
import { expect, test } from "bun:test";
import { copyFileSync, mkdirSync, rmSync, symlinkSync, writeFileSync } from "node:fs";
import { dirname, join, resolve } from "node:path";

import { hostTool } from "@legion/test-fixtures/host-tools";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { versionControlEnvironment } from "@legion/test-fixtures/version-control-environment";

const PACKAGE_DIR = resolve(import.meta.dir, "..", "..", "..");
const GATE = join(PACKAGE_DIR, "web", "scripts", "clone-gate.ts");
const START = "jscpd:ignore-start";
const END = "jscpd:ignore-end";

/** git and node themselves, never a mise shim, since each row's home is its own: jscpd's
 *  launcher runs under `#!/usr/bin/env node`. */
const GIT = hostTool("git");
const NODE = hostTool("node");

/** The jscpd that `bun install` linked, where the gate itself looks for it. */
const JSCPD = Bun.which("jscpd", {
  PATH: [
    join(PACKAGE_DIR, "node_modules", ".bin"),
    join(PACKAGE_DIR, "..", "..", "node_modules", ".bin"),
  ].join(":"),
});

const scratch = temporaryDirectories("clone-gate-marks-");

/** A function of well over the gate's 50 tokens, which the rows copy. */
const ORIGINAL = [
  "export function summarize(rows: { name: string; size: number; tags: string[] }[]): string[] {",
  "  const out: string[] = [];",
  "  for (const row of rows) {",
  "    const label = row.name.trim().toLowerCase();",
  '    if (label === "" || row.size <= 0) continue;',
  '    const tags = row.tags.filter((tag) => tag.length > 0).join(", ");',
  '    out.push(label + ": " + String(row.size) + " bytes" + (tags === "" ? "" : " (" + tags + ")"));',
  "  }",
  "  return out.sort((a, b) => a.localeCompare(b));",
  "}",
];

interface Repository {
  dispatch: string;
  env: Record<string, string>;
}

function run(cwd: string, env: Record<string, string>, cmd: string[], stdin?: Uint8Array): string {
  const done = Bun.spawnSync({ cmd, cwd, env, stdin, stdout: "pipe", stderr: "pipe" });
  const out = `${done.stdout.toString()}${done.stderr.toString()}`;
  if (done.exitCode !== 0) throw new Error(`${cmd.join(" ")} exited ${done.exitCode}: ${out}`);
  return out;
}

/** A repository whose one commit holds the gate, an empty baseline, the original function under
 *  the dashboard's src and a small file under the proof editor's. */
function repository(): Repository {
  if (GIT === null || NODE === null) throw new Error("this host has no git or no node");
  if (JSCPD === null) throw new Error("jscpd is not installed: run `bun install`");
  const root = scratch("repo");
  const env = {
    ...versionControlEnvironment(scratch("home")),
    PATH: [dirname(GIT), dirname(NODE), process.env.PATH ?? ""].join(":"),
  };
  const dispatch = join(root, "packages", "dispatch");
  for (const dir of ["web/scripts", "web/src", "node_modules/.bin"]) {
    mkdirSync(join(dispatch, dir), { recursive: true });
  }
  mkdirSync(join(root, "packages", "proof-editor", "src"), { recursive: true });
  copyFileSync(GATE, join(dispatch, "web", "scripts", "clone-gate.ts"));
  writeFileSync(
    join(dispatch, "web/scripts/jscpd-baseline.json"),
    `${JSON.stringify({ version: 1, fingerprints: {} }, null, 2)}\n`
  );
  writeFileSync(join(dispatch, "web", "src", "original.ts"), `${ORIGINAL.join("\n")}\n`);
  writeFileSync(
    join(root, "packages", "proof-editor", "src", "editor.ts"),
    "export const editor = 1;\n"
  );
  writeFileSync(join(root, ".gitignore"), "node_modules/\n");
  symlinkSync(JSCPD, join(dispatch, "node_modules", ".bin", "jscpd"));
  const repo = { dispatch, env };
  run(root, env, [GIT, "init", "-q"]);
  commit(repo, "fixture");
  return repo;
}

/** `lines` written to a file below packages/dispatch, left untracked as a change under review is. */
function plant(repo: Repository, path: string, lines: string[]): void {
  const file = join(repo.dispatch, path);
  mkdirSync(dirname(file), { recursive: true });
  writeFileSync(file, `${lines.join("\n")}\n`);
}

/** Every file of the row's repository committed, as a change that merged is. */
function commit(repo: Repository, message: string): void {
  if (GIT === null) throw new Error("this host has no git");
  const root = resolve(repo.dispatch, "..", "..");
  run(root, repo.env, [GIT, "add", "-A"]);
  run(root, repo.env, [
    GIT,
    "-c",
    "user.name=Legion Test",
    "-c",
    "user.email=legion-test@example.invalid",
    "commit",
    "-q",
    "-m",
    message,
  ]);
}

/** The gate with `--base HEAD`, or, given `ci`, with those variables and the arguments given,
 *  none by default, so it reads the declared CI_BASE_SHA or the no-base fact as a CI target does. */
function gate(
  repo: Repository,
  ci?: Record<string, string>,
  args: string[] = []
): { code: number; out: string } {
  const base = ci === undefined ? ["--base", "HEAD"] : args;
  const done = Bun.spawnSync({
    cmd: [process.execPath, join("web", "scripts", "clone-gate.ts"), ...base],
    cwd: repo.dispatch,
    env: ci === undefined ? repo.env : { ...repo.env, ...ci },
    stdout: "pipe",
    stderr: "pipe",
  });
  return { code: done.exitCode, out: `${done.stdout.toString()}${done.stderr.toString()}` };
}

test("a copy with no mark fails, naming both files", () => {
  const repo = repository();
  plant(repo, "web/src/planted.ts", ORIGINAL);
  const { code, out } = gate(repo);
  expect(out).toMatch(/clone scan: read [1-9]\d* files; found 1 clones, 1 new/);
  expect(out).toContain("packages/dispatch/web/src/planted.ts:1-10");
  expect(out).toContain("packages/dispatch/web/src/original.ts:1-10");
  expect(code).toBe(1);
});

test("a copy between a start mark that says why and an end mark passes", () => {
  const repo = repository();
  plant(repo, "web/src/planted.ts", [
    `// ${START} -- kept to show that a mark with a reason passes`,
    ...ORIGINAL,
    `// ${END}`,
  ]);
  const { code, out } = gate(repo);
  expect(out).toMatch(/clone scan: read [1-9]\d* files; found 0 clones, 0 new/);
  expect(out).toContain(`clone marks: 1 ${START} marks, 0 without a reason`);
  expect(code).toBe(0);
});

test("a start mark whose line says nothing fails, naming its file and line", () => {
  const repo = repository();
  plant(repo, "web/src/planted.ts", [`// ${START}`, ...ORIGINAL, `// ${END}`]);
  const { code, out } = gate(repo);
  expect(out).toContain(
    `packages/dispatch/web/src/planted.ts:1: this ${START} mark gives no reason`
  );
  expect(code).toBe(1);
});

test("a start mark whose comment closes before code on its line gives no reason", () => {
  const repo = repository();
  plant(repo, "web/src/planted.ts", [
    `/* ${START} */ export const after = 1;`,
    ...ORIGINAL,
    `/* ${END} */`,
  ]);
  const { code, out } = gate(repo);
  expect(out).toContain(
    `packages/dispatch/web/src/planted.ts:1: this ${START} mark gives no reason`
  );
  expect(code).toBe(1);
});

test("a mark in a file the scan leaves out is no mark the gate reads", () => {
  const repo = repository();
  plant(repo, "web/src/helper.test.ts", [`// ${START}`, "export const helper = 1;", `// ${END}`]);
  plant(repo, "web/src/__tests__/fixture.ts", [
    `// ${START}`,
    "export const fixture = 1;",
    `// ${END}`,
  ]);
  const { code, out } = gate(repo);
  expect(out).toMatch(/clone scan: read [1-9]\d* files; found 0 clones, 0 new/);
  expect(out).not.toContain("gives no reason");
  expect(code).toBe(0);
});

test("a mark with no reason fails in each kind of file the scan reads", () => {
  // jscpd's typescript format reads `.mts` and `.cts` files as well as `.ts`, and honours a mark
  // in them, so the gate reads the marks there too.
  for (const name of ["planted.mts", "planted.cts"]) {
    const unmarked = repository();
    plant(unmarked, `web/src/${name}`, ORIGINAL);
    const scanned = gate(unmarked);
    expect(scanned.out).toContain(`packages/dispatch/web/src/${name}:1-10`);
    expect(scanned.code).toBe(1);

    const repo = repository();
    plant(repo, `web/src/${name}`, [`// ${START}`, ...ORIGINAL, `// ${END}`]);
    const { code, out } = gate(repo);
    expect(out).toContain(
      `packages/dispatch/web/src/${name}:1: this ${START} mark gives no reason`
    );
    expect(code).toBe(1);
  }
});

test("a copy in a file an ignore file names is still read", () => {
  const ignored = repository();
  plant(ignored, "web/src/planted.ts", ORIGINAL);
  plant(ignored, "web/src/.ignore", ["planted.ts"]);
  const byIgnore = gate(ignored);
  expect(byIgnore.out).toContain("packages/dispatch/web/src/planted.ts:1-10");
  expect(byIgnore.code).toBe(1);

  const gitignored = repository();
  plant(gitignored, "web/src/planted.ts", ORIGINAL);
  commit(gitignored, "plant");
  plant(gitignored, "web/src/.gitignore", ["planted.ts"]);
  commit(gitignored, "ignore");
  const byGitignore = gate(gitignored);
  expect(byGitignore.out).toContain("packages/dispatch/web/src/planted.ts:1-10");
  expect(byGitignore.code).toBe(1);
});

test("a mark in a file git calls binary is still read", () => {
  const repo = repository();
  plant(repo, "web/src/planted.ts", [`// ${START}`, ...ORIGINAL, `// ${END}`]);
  plant(repo, "web/src/.gitattributes", ["planted.ts -diff"]);
  const { code, out } = gate(repo);
  expect(out).toContain(
    `packages/dispatch/web/src/planted.ts:1: this ${START} mark gives no reason`
  );
  expect(code).toBe(1);
});

test("a jscpd configuration beside the gate hides no copy", () => {
  // jscpd reads `.jscpd.json` and the `jscpd` key of `package.json` in the directory it runs in,
  // packages/dispatch, and merges them into the options the gate gives it.
  const byConfigFile = repository();
  plant(byConfigFile, "web/src/planted.ts", ORIGINAL);
  plant(byConfigFile, ".jscpd.json", [JSON.stringify({ ignore: ["**/planted.ts"] })]);
  const fromFile = gate(byConfigFile);
  expect(fromFile.out).toContain("packages/dispatch/web/src/planted.ts:1-10");
  expect(fromFile.code).toBe(1);

  const byPackageKey = repository();
  plant(byPackageKey, "web/src/planted.ts", ORIGINAL);
  plant(byPackageKey, "package.json", [
    JSON.stringify({ name: "fixture", private: true, jscpd: { ignore: ["**/planted.ts"] } }),
  ]);
  const fromPackage = gate(byPackageKey);
  expect(fromPackage.out).toContain("packages/dispatch/web/src/planted.ts:1-10");
  expect(fromPackage.code).toBe(1);
});

test("a start mark on a later line of a block comment that closes before code gives no reason", () => {
  const repo = repository();
  plant(repo, "web/src/planted.ts", [
    "/*",
    ` * ${START} */ export const after = 1;`,
    ...ORIGINAL,
    `/* ${END} */`,
  ]);
  const { code, out } = gate(repo);
  expect(out).toContain(
    `packages/dispatch/web/src/planted.ts:2: this ${START} mark gives no reason`
  );
  expect(code).toBe(1);
});

test("a copy from a .ts file into a .tsx file fails, naming both files", () => {
  const repo = repository();
  plant(repo, "web/src/planted.tsx", ORIGINAL);
  const { code, out } = gate(repo);
  expect(out).toContain("packages/dispatch/web/src/planted.tsx:1-10");
  expect(out).toContain("packages/dispatch/web/src/original.ts:1-10");
  expect(code).toBe(1);
});

test("a file over 1 MiB is still scanned, and a file over the gate's size limit fails", () => {
  const large = repository();
  plant(large, "web/src/planted.ts", [...ORIGINAL, "//".padEnd(1_200_000, "x")]);
  const scanned = gate(large);
  expect(scanned.out).toContain("packages/dispatch/web/src/planted.ts:1-10");
  expect(scanned.code).toBe(1);

  const oversize = repository();
  writeFileSync(
    join(oversize.dispatch, "web", "src", "oversize.ts"),
    "//".padEnd(4 * 1024 * 1024 + 1, "x")
  );
  const refused = gate(oversize);
  expect(refused.out).toContain(
    "packages/dispatch/web/src/oversize.ts is 4194305 bytes, above the 4194304-byte limit"
  );
  expect(refused.code).toBe(1);
});

test("a file that is not valid UTF-8 fails by name", () => {
  const repo = repository();
  writeFileSync(
    join(repo.dispatch, "web", "src", "planted.ts"),
    Buffer.from(`${ORIGINAL.join("\n")}\n// caf\xe9\n`, "latin1")
  );
  const { code, out } = gate(repo);
  expect(out).toContain("packages/dispatch/web/src/planted.ts is not valid UTF-8");
  expect(code).toBe(1);
});

test("a listed path with non-UTF-8 bytes fails by name", () => {
  if (GIT === null) throw new Error("this host has no git");
  const repo = repository();
  const root = resolve(repo.dispatch, "..", "..");
  const blob = run(
    root,
    repo.env,
    [GIT, "hash-object", "-w", "--stdin"],
    Buffer.from("export const cafe = 1;\n")
  ).trim();
  // The path goes into the index alone, since a file system may refuse a name that is not UTF-8.
  run(
    root,
    repo.env,
    [GIT, "update-index", "--index-info"],
    Buffer.from(`100644 blob ${blob}\tpackages/dispatch/web/src/caf\xe9.ts\n`, "latin1")
  );
  const { code, out } = gate(repo);
  expect(out).toContain("listed path packages/dispatch/web/src/caf\uFFFD.ts holds non-UTF-8 bytes");
  expect(code).toBe(1);
});

test("a file whose name spells U+FFFD in valid UTF-8 is scanned", () => {
  const repo = repository();
  plant(repo, "web/src/ca\uFFFD.ts", ORIGINAL);
  const { code, out } = gate(repo);
  expect(out).toContain("packages/dispatch/web/src/ca\uFFFD.ts:1-10");
  expect(out).toContain("packages/dispatch/web/src/original.ts:1-10");
  expect(out).not.toContain("non-UTF-8");
  expect(code).toBe(1);
});

test("the declared CI_BASE_SHA compares the push with that commit, not an event's input", () => {
  if (GIT === null) throw new Error("this host has no git");
  const repo = repository();
  const root = resolve(repo.dispatch, "..", "..");
  const before = run(root, repo.env, [GIT, "rev-parse", "HEAD"]).trim();
  writeFileSync(
    join(repo.dispatch, "web/scripts/jscpd-baseline.json"),
    `${JSON.stringify({ version: 1, fingerprints: { ffffffffffffffff: 1 } }, null, 2)}\n`
  );
  commit(repo, "a push that grows the baseline");
  const compared = gate(repo, {
    CI_BASE_SHA: before,
    GITHUB_EVENT_NAME: "workflow_dispatch",
    GITHUB_EVENT_PATH: join(scratch("events"), "not-readable.json"),
  });
  expect(compared.out).toContain("fingerprint ffffffffffffffff is new");
  expect(compared.code).toBe(1);

  const head = run(root, repo.env, [GIT, "rev-parse", "HEAD"]).trim();
  const itself = gate(repo, { CI_BASE_SHA: head });
  expect(itself.code).toBe(0);
});

// The queue builds the second group on the head of the first, E1, which the second group's
// payload names as its base_sha. Compared with E1, the second group's own entry grows nothing and
// passes; the queue could then land E1's grown baseline on the second group's pass.
test("a merge group behind another holds the ratchet to main's commit under it, not to the head of the group ahead", () => {
  if (GIT === null) throw new Error("this host has no git");
  const repo = repository();
  const root = resolve(repo.dispatch, "..", "..");
  run(root, repo.env, [GIT, "branch", "-M", "main"]);
  const main = run(root, repo.env, [GIT, "rev-parse", "HEAD"]).trim();
  run(root, repo.env, [GIT, "checkout", "-q", "-b", "gh-readonly-queue/main/pr-2-ahead"]);
  writeFileSync(
    join(repo.dispatch, "web/scripts/jscpd-baseline.json"),
    `${JSON.stringify({ version: 1, fingerprints: { ffffffffffffffff: 1 } }, null, 2)}\n`
  );
  commit(repo, "the first entry, which grows the baseline");
  writeFileSync(join(repo.dispatch, "web", "src", "second.ts"), "export const second = 2;\n");
  commit(repo, "the second entry, which grows nothing");
  // origin is the repository itself, whose main is still at the commit under both entries.
  run(root, repo.env, [GIT, "remote", "add", "origin", root]);
  const behind = gate(repo, {
    CI_BASE_SHA: main,
    GITHUB_EVENT_NAME: "merge_group",
    GITHUB_EVENT_PATH: join(scratch("events"), "not-readable.json"),
  });
  expect(behind.out).toContain("fingerprint ffffffffffffffff is new");
  expect(behind.code).toBe(1);
});

/** A repository whose head commits a baseline that grew: the ratchet refuses it against its
 *  first commit, which it returns. */
function grownBaseline(): { repo: Repository; before: string } {
  if (GIT === null) throw new Error("this host has no git");
  const repo = repository();
  const root = resolve(repo.dispatch, "..", "..");
  const before = run(root, repo.env, [GIT, "rev-parse", "HEAD"]).trim();
  writeFileSync(
    join(repo.dispatch, "web/scripts/jscpd-baseline.json"),
    `${JSON.stringify({ version: 1, fingerprints: { ffffffffffffffff: 1 } }, null, 2)}\n`
  );
  commit(repo, "a push that grows the baseline");
  return { repo, before };
}

test("the no-base fact runs no ratchet and no merge-base lookup, and the scan, marks and head baseline still decide", () => {
  const { repo, before } = grownBaseline();
  // The repository has no origin, so the local run's `git merge-base HEAD origin/main` fails.
  expect(gate(repo, {}).code).toBe(1);
  expect(gate(repo, { CI_BASE_SHA: before }).code).toBe(1);
  const none = gate(repo, { CI_COMPARISON_KIND: "none" });
  expect(none.out).toContain("CI_COMPARISON_KIND=none");
  expect(none.out).toMatch(/clone scan: read [1-9]\d* files/);
  expect(none.code).toBe(0);

  plant(repo, "web/src/planted.ts", ORIGINAL);
  expect(gate(repo, { CI_COMPARISON_KIND: "none" }).code).toBe(1);
  plant(repo, "web/src/planted.ts", [`// ${START}`, ...ORIGINAL, `// ${END}`]);
  expect(gate(repo, { CI_COMPARISON_KIND: "none" }).code).toBe(1);
  rmSync(join(repo.dispatch, "web/src/planted.ts"));
  rmSync(join(repo.dispatch, "web/scripts/jscpd-baseline.json"));
  expect(gate(repo, { CI_COMPARISON_KIND: "none" }).code).toBe(1);
});

test("the no-base fact beside a base, the fact of another value, and an empty CI_BASE_SHA fail", () => {
  const { repo, before } = grownBaseline();
  expect(gate(repo, { CI_COMPARISON_KIND: "none", CI_BASE_SHA: before }).code).toBe(1);
  expect(gate(repo, { CI_COMPARISON_KIND: "none" }, ["--base", "HEAD"]).code).toBe(1);
  for (const kind of ["commit", "", "NONE"]) {
    expect(gate(repo, { CI_COMPARISON_KIND: kind }, ["--base", "HEAD"]).code).toBe(1);
  }
  expect(gate(repo, { CI_BASE_SHA: "" }).code).toBe(1);
  // The control: the same tree compared with itself passes.
  expect(gate(repo, undefined).code).toBe(0);
});
