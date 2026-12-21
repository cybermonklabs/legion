import { expect, test } from "bun:test";
import { mkdirSync, mkdtempSync, symlinkSync, writeFileSync } from "node:fs";
import path from "node:path";

// The rows of //bazel/bun:runner_test: runner.sh's copy of a target's files, run on a runfiles tree
// this file builds. A BUN_RUNNER_RUNFILE_ONLY_ file stays out of the copy when --runfile-kinds
// lists it as generated, and the runner refuses one it lists as a source file, or does not list,
// however the tree holds it: the kind is Bazel's (File.is_source), not the file's place. The
// install the copy runs on is its declared outputs' (or, with --store-in-copy, its declared
// archive's), never an undeclared tree beside them.

const runner = path.join(import.meta.dir, "runner.sh");

/** A runfiles tree under a fresh directory: its _main holds a declared source, a source held as a
 * link, one held as a real file, and three outputs of an action (a file and a directory at the top,
 * and a file in a directory beside a source the copy keeps), each under bazel-out as Bazel writes
 * them; and the kinds list the target's rule would write. */
function tree() {
  const dir = mkdtempSync(path.join(process.env.TEST_TMPDIR ?? "/tmp", "runner-"));
  const main = path.join(dir, "runfiles", "_main");
  const out = path.join(dir, "bazel-out", "k8-fastbuild", "bin");
  mkdirSync(main, { recursive: true });
  mkdirSync(path.join(out, "generated-tree"), { recursive: true });
  writeFileSync(path.join(main, "declared-source"), "source");
  writeFileSync(path.join(dir, "linked-source"), "a source");
  symlinkSync(path.join(dir, "linked-source"), path.join(main, "linked-source"));
  writeFileSync(path.join(main, "real-source"), "a source held as a real file");
  writeFileSync(path.join(out, "generated-binary"), "binary");
  symlinkSync(path.join(out, "generated-binary"), path.join(main, "generated-binary"));
  writeFileSync(path.join(out, "generated-tree", "parser"), "parser");
  symlinkSync(path.join(out, "generated-tree"), path.join(main, "generated-tree"));
  mkdirSync(path.join(main, "nested"));
  writeFileSync(path.join(main, "nested", "kept-source"), "kept");
  writeFileSync(path.join(out, "nested-binary"), "nested binary");
  symlinkSync(path.join(out, "nested-binary"), path.join(main, "nested", "generated-binary"));
  const kinds = path.join(main, "kinds.txt");
  writeFileSync(
    kinds,
    [
      "_main/generated-binary\tgenerated",
      "_main/generated-tree\tgenerated",
      "_main/kinds.txt\tgenerated",
      "_main/linked-source\tsource",
      "_main/nested/generated-binary\tgenerated",
      "_main/real-source\tsource",
      "",
    ].join("\n")
  );
  const temp = path.join(dir, "temp");
  mkdirSync(temp);
  return { runfiles: path.join(dir, "runfiles"), temp };
}

/** runner.sh over that tree with the given variables and options; its command checks the copy. */
function run(
  variables: Record<string, string>,
  options: string[] = ["--runfile-kinds", "_main/kinds.txt"]
) {
  const { runfiles, temp } = tree();
  const check = [
    'test "$(cat declared-source)" = source',
    "test ! -e generated-binary",
    "test ! -e generated-tree",
    "test ! -e kinds.txt",
    'test "$(cat nested/kept-source)" = kept',
    "test ! -e nested/generated-binary",
    'test "$(cat "$TEST_SRCDIR/_main/generated-binary")" = binary',
    'test "$(cat "$TEST_SRCDIR/_main/generated-tree/parser")" = parser',
  ].join(" && ");
  const result = Bun.spawnSync(
    ["bash", runner, "_main/unused-bun", "-", ".", ...options, "--", "bash", "-c", check],
    {
      env: {
        PATH: process.env.PATH ?? "/usr/bin:/bin",
        TEST_SRCDIR: runfiles,
        TEST_TMPDIR: temp,
        BUN_RUNNER_RUNFILE_ONLY_KINDS: "_main/kinds.txt",
        ...variables,
      },
    }
  );
  return { code: result.exitCode, stderr: result.stderr.toString() };
}

const generated = {
  BUN_RUNNER_RUNFILE_ONLY_FIXTURE: "_main/generated-binary",
  BUN_RUNNER_RUNFILE_ONLY_TREE: "_main/generated-tree",
  BUN_RUNNER_RUNFILE_ONLY_NESTED: "_main/nested/generated-binary",
};

test("files and a directory the kinds list as generated stay out of the copy, at its top and below a directory it keeps, and are read from the runfiles", () => {
  const result = run(generated);
  expect(result.stderr).toBe("");
  expect(result.code).toBe(0);
});

test("a source file held as a link is refused", () => {
  const result = run({ ...generated, BUN_RUNNER_RUNFILE_ONLY_FIXTURE: "_main/linked-source" });
  expect(result.code).toBe(2);
  expect(result.stderr).toContain(
    "names linked-source, a source file the copy would then not hold"
  );
});

// A runfiles tree of real files, as a remote executor or another sandbox makes it, holds a source
// file as no link at all: a check of the link's target lets it through.
test("a source file held as a real file is refused", () => {
  const result = run({ ...generated, BUN_RUNNER_RUNFILE_ONLY_FIXTURE: "_main/real-source" });
  expect(result.code).toBe(2);
  expect(result.stderr).toContain("names real-source, a source file the copy would then not hold");
});

test("a file the kinds do not list is refused", () => {
  const result = run({ ...generated, BUN_RUNNER_RUNFILE_ONLY_FIXTURE: "_main/declared-source" });
  expect(result.code).toBe(2);
  expect(result.stderr).toContain("names declared-source, which --runfile-kinds does not list");
});

test("runfile-only variables with no --runfile-kinds are refused", () => {
  const result = run(generated, []);
  expect(result.code).toBe(2);
  expect(result.stderr).toContain("no --runfile-kinds says what kind each is");
});

/** An install as @bun_checkout holds it. Its build outputs (bazel/bun/store.bzl) are at their real
 * place, outputs/store, whose store says `declared`; the runfiles tree holds them under
 * install_repo/store/ as a sandbox does, each file a link to its real place and each declared link
 * as itself, with members.txt and install.tar, the same install archived, beside them. Beside those
 * is a node_modules no target declares, whose store says `undeclared`, as the pinned install's own
 * repository holds one. */
function install() {
  const { runfiles, temp } = tree();
  const outputs = path.join(temp, "outputs", "store");
  const repository = path.join(runfiles, "install_repo");
  const store = path.join(repository, "store");
  for (const root of [outputs, store, repository]) {
    mkdirSync(path.join(root, "node_modules", ".bun", "pkg"), { recursive: true });
    symlinkSync(".bun/pkg", path.join(root, "node_modules", "dep"));
  }
  for (const root of [outputs, store]) {
    mkdirSync(path.join(root, "packages", "example", "node_modules"), { recursive: true });
    symlinkSync("../../../node_modules/.bun/pkg", path.join(root, "packages", "example", "node_modules", "dep"));
  }
  writeFileSync(path.join(outputs, ".root"), "");
  writeFileSync(path.join(outputs, "node_modules", ".bun", "pkg", "value"), "declared");
  for (const file of [".root", "node_modules/.bun/pkg/value"]) symlinkSync(path.join(outputs, file), path.join(store, file));
  writeFileSync(path.join(repository, "node_modules", ".bun", "pkg", "value"), "undeclared");
  writeFileSync(path.join(repository, "members.txt"), "node_modules\npackages/example/node_modules\n");
  writeFileSync(path.join(repository, "workspaces.txt"), "packages/example\n");
  const packed = Bun.spawnSync(["tar", "-cf", path.join(repository, "install.tar"), "-C", outputs, "node_modules", "packages"]);
  expect(packed.exitCode).toBe(0);
  return { runfiles, temp, outputs };
}

function runInstalled(runfiles: string, temp: string, args: string[], check: string[]) {
  const result = Bun.spawnSync(["bash", runner, "_main/unused-bun", ...args, "--", "bash", "-c", check.join(" && ")], {
    env: { PATH: process.env.PATH ?? "/usr/bin:/bin", TEST_SRCDIR: runfiles, TEST_TMPDIR: temp },
  });
  return { code: result.exitCode, stderr: result.stderr.toString() };
}

const declaredValues = [
  'test "$(cat node_modules/dep/value)" = declared',
  'test "$(cat packages/example/node_modules/dep/value)" = declared',
];

test("the install links to its declared outputs where they really are, not to the undeclared tree beside them", () => {
  const { runfiles, temp, outputs } = install();
  const result = runInstalled(runfiles, temp, ["install_repo/members.txt", "."], [
    ...declaredValues,
    `test "$(readlink node_modules/.bun)" = '${outputs}/node_modules/.bun'`,
  ]);
  expect(result.stderr).toBe("");
  expect(result.code).toBe(0);
});

test("store_in_copy extracts the declared archive into the copy", () => {
  const { runfiles, temp } = install();
  const result = runInstalled(runfiles, temp, ["install_repo/install.tar", ".", "--store-in-copy"], [
    ...declaredValues,
    'case "$(readlink -f node_modules/dep/value)" in "$TEST_TMPDIR/ws/"*) ;; *) exit 1 ;; esac',
  ]);
  expect(result.stderr).toBe("");
  expect(result.code).toBe(0);
});
