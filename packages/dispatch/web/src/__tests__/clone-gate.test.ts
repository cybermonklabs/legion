import { expect, test } from "bun:test";
import { chmodSync, copyFileSync, mkdirSync, rmSync, symlinkSync, writeFileSync } from "node:fs";
import { dirname, join, resolve } from "node:path";

import { hostTool } from "@legion/test-fixtures/host-tools";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { versionControlEnvironment } from "@legion/test-fixtures/version-control-environment";

const PACKAGE_DIR = resolve(import.meta.dir, "..", "..", "..");
const GATE = join(PACKAGE_DIR, "web", "scripts", "clone-gate.ts");
const SCRIPTS = resolve(PACKAGE_DIR, "..", "..", ".github", "scripts");
const START = "jscpd:ignore-start";
const END = "jscpd:ignore-end";

const GIT = hostTool("git");
const NODE = hostTool("node");

const JSCPD = Bun.which("jscpd", {
  PATH: [
    join(PACKAGE_DIR, "node_modules", ".bin"),
    join(PACKAGE_DIR, "..", "..", "node_modules", ".bin"),
  ].join(":"),
});

const scratch = temporaryDirectories("clone-gate-marks-");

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

function plant(repo: Repository, path: string, lines: string[]): void {
  const file = join(repo.dispatch, path);
  mkdirSync(dirname(file), { recursive: true });
  writeFileSync(file, `${lines.join("\n")}\n`);
}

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

function gate(
  repo: Repository,
  ci?: Record<string, string>,
  args: string[] = ci === undefined ? ["--base", "HEAD"] : []
): { code: number; out: string } {
  const done = Bun.spawnSync({
    cmd: [process.execPath, join("web", "scripts", "clone-gate.ts"), ...args],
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

test("a workflow_dispatch that names migration-base compares the push with that commit", () => {
  const { repo, before } = grownBaseline();
  const events = scratch("events");
  const named = join(events, "named.json");
  writeFileSync(named, JSON.stringify({ inputs: { "migration-base": before } }));
  const compared = gate(repo, { GITHUB_EVENT_NAME: "workflow_dispatch", GITHUB_EVENT_PATH: named });
  expect(compared.out).toContain("fingerprint ffffffffffffffff is new");
  expect(compared.code).toBe(1);

  const unnamed = join(events, "unnamed.json");
  writeFileSync(unnamed, JSON.stringify({ inputs: {} }));
  const itself = gate(repo, { GITHUB_EVENT_NAME: "workflow_dispatch", GITHUB_EVENT_PATH: unnamed });
  expect(itself.out).toContain("is its own base");
  expect(itself.out).not.toContain("is new");
  expect(itself.code).toBe(0);
});

test("a pull request reads its base's baseline in the checkout CI makes, and a checkout without the base is refused", () => {
  if (GIT === null) throw new Error("this host has no git");
  const repo = repository();
  const root = resolve(repo.dispatch, "..", "..");
  run(root, repo.env, [GIT, "branch", "-M", "main"]);
  const base = run(root, repo.env, [GIT, "rev-parse", "HEAD"]).trim();
  const baseFile = run(root, repo.env, [
    GIT,
    "rev-parse",
    "HEAD:packages/dispatch/web/scripts/jscpd-baseline.json",
  ]).trim();
  run(root, repo.env, [GIT, "checkout", "-q", "-b", "topic"]);
  writeFileSync(
    join(repo.dispatch, "web/scripts/jscpd-baseline.json"),
    `${JSON.stringify({ version: 1, fingerprints: { ffffffffffffffff: 1 } }, null, 2)}\n`
  );
  commit(repo, "the pull request, which grows the baseline");
  run(root, repo.env, [GIT, "checkout", "-q", "main"]);
  run(root, repo.env, [
    GIT,
    "-c",
    "user.name=Legion Test",
    "-c",
    "user.email=legion-test@example.invalid",
    "merge",
    "-q",
    "--no-ff",
    "--no-edit",
    "topic",
  ]);

  const checkout = ciCheckout(repo, root, true);
  expect(holds(checkout, `${base}^{commit}`)).toBe(true);
  expect(holds(checkout, baseFile)).toBe(false);
  const pulled = gate(checkout, { GITHUB_EVENT_NAME: "pull_request" });
  expect(pulled.out).toContain(`base ${base.slice(0, 12)} holds`);
  expect(pulled.out).toContain("fingerprint ffffffffffffffff is new");
  expect(pulled.code).toBe(1);
  expect(holds(checkout, baseFile)).toBe(true);

  const cut = ciCheckout(repo, root, false);
  expect(holds(cut, `${base}^{commit}`)).toBe(false);
  const refused = gate(cut, { GITHUB_EVENT_NAME: "pull_request" });
  expect(refused.out).toContain(
    `could not read the base: the commit GitHub built this pull request's merge ref on (${base}) is no commit this checkout holds: a CI job's step that runs .github/scripts/fetch-main-history.sh`
  );
  expect(refused.code).toBe(1);
  expect(holds(cut, `${base}^{commit}`)).toBe(false);
});

test("a merge group behind another holds the ratchet to main's commit under it, not to the head of the group ahead", () => {
  if (GIT === null) throw new Error("this host has no git");
  const repo = repository();
  const root = resolve(repo.dispatch, "..", "..");
  baseScripts(root);
  commit(repo, "the base script");
  run(root, repo.env, [GIT, "branch", "-M", "main"]);
  const main = run(root, repo.env, [GIT, "rev-parse", "HEAD"]).trim();
  run(root, repo.env, [GIT, "checkout", "-q", "-b", "gh-readonly-queue/main/pr-2-ahead"]);
  writeFileSync(
    join(repo.dispatch, "web/scripts/jscpd-baseline.json"),
    `${JSON.stringify({ version: 1, fingerprints: { ffffffffffffffff: 1 } }, null, 2)}\n`
  );
  commit(repo, "the first entry, which grows the baseline");
  const ahead = run(root, repo.env, [GIT, "rev-parse", "HEAD"]).trim();
  writeFileSync(join(repo.dispatch, "web", "src", "second.ts"), "export const second = 2;\n");
  commit(repo, "the second entry, which grows nothing");
  originMain(repo, root);
  const payload = join(scratch("events"), "group.json");
  writeFileSync(payload, JSON.stringify({ merge_group: { base_sha: ahead } }));
  const behind = gate(repo, { GITHUB_EVENT_NAME: "merge_group", GITHUB_EVENT_PATH: payload });
  expect(behind.out).toContain(`edited-migrations base: ${main}, the merge base of HEAD`);
  expect(behind.out).toContain(`base ${main.slice(0, 12)} holds`);
  expect(behind.out).toContain("fingerprint ffffffffffffffff is new");
  expect(behind.out).not.toContain(`base ${ahead.slice(0, 12)} holds`);
  expect(behind.code).toBe(1);
});

test("a dispatch of a merge-group ref holds the ratchet to main's commit under it, not to an older migration-base", () => {
  if (GIT === null) throw new Error("this host has no git");
  const repo = repository();
  const root = resolve(repo.dispatch, "..", "..");
  baseScripts(root);
  writeFileSync(
    join(repo.dispatch, "web/scripts/jscpd-baseline.json"),
    `${JSON.stringify({ version: 1, fingerprints: { ffffffffffffffff: 1 } }, null, 2)}\n`
  );
  commit(repo, "an older main, whose baseline holds a copy");
  run(root, repo.env, [GIT, "branch", "-M", "main"]);
  const older = run(root, repo.env, [GIT, "rev-parse", "HEAD"]).trim();
  writeFileSync(
    join(repo.dispatch, "web/scripts/jscpd-baseline.json"),
    `${JSON.stringify({ version: 1, fingerprints: {} }, null, 2)}\n`
  );
  commit(repo, "main removes the copy");
  const main = run(root, repo.env, [GIT, "rev-parse", "HEAD"]).trim();
  const ref = `gh-readonly-queue/main/pr-3-${main}`;
  run(root, repo.env, [GIT, "checkout", "-q", "-b", ref]);
  writeFileSync(
    join(repo.dispatch, "web/scripts/jscpd-baseline.json"),
    `${JSON.stringify({ version: 1, fingerprints: { ffffffffffffffff: 1 } }, null, 2)}\n`
  );
  commit(repo, "the entry, which re-adds the copy");
  originMain(repo, root);
  const payload = join(scratch("events"), "dispatch.json");
  writeFileSync(payload, JSON.stringify({ inputs: { "migration-base": older } }));
  const dispatched = gate(repo, {
    GITHUB_EVENT_NAME: "workflow_dispatch",
    GITHUB_EVENT_PATH: payload,
    GITHUB_REF: `refs/heads/${ref}`,
  });
  expect(dispatched.out).toContain(`edited-migrations base: ${main}, the merge base of HEAD`);
  expect(dispatched.out).toContain(`base ${main.slice(0, 12)} holds`);
  expect(dispatched.out).toContain("fingerprint ffffffffffffffff is new");
  expect(dispatched.out).not.toContain(`base ${older.slice(0, 12)} holds`);
  expect(dispatched.code).toBe(1);
});

function baseScripts(root: string): void {
  const into = join(root, ".github", "scripts", "edited-migrations-base.sh");
  mkdirSync(dirname(into), { recursive: true });
  copyFileSync(join(SCRIPTS, "edited-migrations-base.sh"), into);
  chmodSync(into, 0o755);
}

function originMain(repo: Repository, root: string): void {
  if (GIT === null) throw new Error("this host has no git");
  run(root, repo.env, [GIT, "update-ref", "refs/remotes/origin/main", "refs/heads/main"]);
}

function ciCheckout(repo: Repository, root: string, history: boolean): Repository {
  if (GIT === null || JSCPD === null) throw new Error("this host has no git or no jscpd");
  run(root, repo.env, [GIT, "config", "uploadpack.allowFilter", "true"]);
  run(root, repo.env, [GIT, "config", "uploadpack.allowReachableSHA1InWant", "true"]);
  const into = scratch(history ? "checkout" : "checkout-without-history");
  run(root, repo.env, [
    GIT,
    "clone",
    "-q",
    "--depth=1",
    "--no-tags",
    "--single-branch",
    "--branch",
    "main",
    `file://${root}`,
    into,
  ]);
  if (history) {
    const stubs = scratch("history-stubs");
    for (const tool of ["pkill", "pgrep"]) {
      writeFileSync(join(stubs, tool), "#!/usr/bin/env bash\nexit 1\n");
      chmodSync(join(stubs, tool), 0o755);
    }
    run(into, { ...repo.env, PATH: `${stubs}:${repo.env.PATH ?? ""}` }, [
      join(SCRIPTS, "fetch-main-history.sh"),
    ]);
  }
  const dispatch = join(into, "packages", "dispatch");
  mkdirSync(join(dispatch, "node_modules", ".bin"), { recursive: true });
  symlinkSync(JSCPD, join(dispatch, "node_modules", ".bin", "jscpd"));
  return { dispatch, env: repo.env };
}

function holds(repo: Repository, object: string): boolean {
  if (GIT === null) throw new Error("this host has no git");
  const done = Bun.spawnSync({
    cmd: [GIT, "cat-file", "-e", object],
    cwd: repo.dispatch,
    env: { ...repo.env, GIT_NO_LAZY_FETCH: "1" },
    stdout: "pipe",
    stderr: "pipe",
  });
  return done.exitCode === 0;
}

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

test("the no-base fact compares no base and reads no event, and the scan, marks and head baseline still decide", () => {
  const { repo, before } = grownBaseline();
  const local = gate(repo, {});
  expect(local.out).toContain("a local run's base is `git merge-base HEAD origin/main`");
  expect(local.code).toBe(1);
  expect(gate(repo, undefined, ["--base", before]).out).toContain(
    "fingerprint ffffffffffffffff is new"
  );
  const none = gate(repo, { CI_COMPARISON_KIND: "none" });
  expect(none.out).toContain(
    "clone baseline: this run has no base (CI_COMPARISON_KIND=none), so the ratchet compares no base's baseline; head holds"
  );
  expect(none.out).toMatch(/clone scan: read [1-9]\d* files/);
  expect(none.out).not.toContain("is new");
  expect(none.code).toBe(0);
  const event = gate(repo, {
    CI_COMPARISON_KIND: "none",
    GITHUB_EVENT_NAME: "workflow_dispatch",
    GITHUB_EVENT_PATH: join(scratch("events"), "absent.json"),
  });
  expect(event.code).toBe(0);

  plant(repo, "web/src/planted.ts", ORIGINAL);
  const copied = gate(repo, { CI_COMPARISON_KIND: "none" });
  expect(copied.out).toContain("packages/dispatch/web/src/planted.ts:1-10");
  expect(copied.code).toBe(1);
  plant(repo, "web/src/planted.ts", [`// ${START}`, ...ORIGINAL, `// ${END}`]);
  expect(gate(repo, { CI_COMPARISON_KIND: "none" }).code).toBe(1);
  rmSync(join(repo.dispatch, "web/src/planted.ts"));
  rmSync(join(repo.dispatch, "web/scripts/jscpd-baseline.json"));
  const unwritten = gate(repo, { CI_COMPARISON_KIND: "none" });
  expect(unwritten.out).toContain("the head has no baseline at");
  expect(unwritten.code).toBe(1);
});

test("the no-base fact beside --base, and the fact of another value, fail", () => {
  const { repo } = grownBaseline();
  const beside = gate(repo, { CI_COMPARISON_KIND: "none" }, ["--base", "HEAD"]);
  expect(beside.out).toContain(
    "--base HEAD names a base, and CI_COMPARISON_KIND=none says this run has none"
  );
  expect(beside.code).toBe(1);
  for (const kind of ["commit", "", "NONE"]) {
    const other = gate(repo, { CI_COMPARISON_KIND: kind }, ["--base", "HEAD"]);
    expect(other.out).toContain(`CI_COMPARISON_KIND is "${kind}": a run with no base passes none`);
    expect(other.code).toBe(1);
  }
  expect(gate(repo).code).toBe(0);
});
