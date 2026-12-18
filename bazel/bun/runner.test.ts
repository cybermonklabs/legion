import { afterEach, expect, test } from "bun:test";
import { spawn } from "node:child_process";
import { mkdirSync, mkdtempSync, readFileSync, symlinkSync, writeFileSync } from "node:fs";
import path from "node:path";

// The rows of //bazel/bun:runner_test: runner.sh's copy of a target's files, run on a runfiles tree
// this file builds. A BUN_RUNNER_RUNFILE_ONLY_ file stays out of the copy when --runfile-kinds
// lists it as generated, and the runner refuses one it lists as a source file, or does not list,
// however the tree holds it: the kind is Bazel's (File.is_source), not the file's place. And the
// command it runs: its input, its status, and the TERM, INT and HUP that stop a run.

const runner = path.join(import.meta.dir, "runner.sh");

/** A runfiles tree under a fresh directory: its _main holds a declared source, a source held as a
 * link, one held as a real file, and two outputs of an action (a file and a directory), each under
 * bazel-out as Bazel writes them; and the kinds list the target's rule would write. */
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
  const kinds = path.join(main, "kinds.txt");
  writeFileSync(
    kinds,
    [
      "_main/generated-binary\tgenerated",
      "_main/generated-tree\tgenerated",
      "_main/kinds.txt\tgenerated",
      "_main/linked-source\tsource",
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
};

test("a file and a directory the kinds list as generated stay out of the copy and are read from the runfiles", () => {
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

test("the command reads the runner's input, and its status is the runner's", () => {
  const { runfiles, temp } = tree();
  const result = Bun.spawnSync(
    [
      "bash",
      runner,
      "_main/unused-bun",
      "-",
      ".",
      "--",
      "bash",
      "-c",
      'read -r line && [ "$line" = input ] && exit 3',
    ],
    {
      stdin: Buffer.from("input\n"),
      env: { PATH: process.env.PATH ?? "/usr/bin:/bin", TEST_SRCDIR: runfiles, TEST_TMPDIR: temp },
    }
  );
  expect(result.stderr.toString()).toBe("");
  expect(result.exitCode).toBe(3);
});

// The command of the process-group rows, given the signal's name. Once its traps are set it starts
// a sleeper that ignores TERM, INT and HUP, so that the group's signal does not end the sleeper and
// wake the command before its trap; the sleeper prints `ready`. The command waits for it in the
// wait builtin, which runs a trap as soon as its signal comes, where a blocking read can hold a
// signal that comes just before it. The signal ends the command with status 75: its trap notes the
// signal in record.txt, and its cleanup, the EXIT trap, then notes `cleaned`. The runner keeps
// record.txt in the outputs (--output-file) only after the command has exited.
const cleansUp = [
  'trap "echo cleaned >> record.txt" EXIT',
  'trap "echo $0 >> record.txt; exit 75" "$0"',
  '(trap "" TERM INT HUP; echo ready; exec sleep infinity > /dev/null 2>&1) &',
  "wait $!",
].join("\n");

// The command of the row that signals the runner alone: it notes each TERM it gets in record.txt
// and goes on. It makes $TEST_TMPDIR/release, a FIFO, prints `ready`, and ends with status 3 once
// the row writes a line to the FIFO; its cleanup then notes `cleaned`.
const waitsForRelease = [
  'trap "echo cleaned >> record.txt" EXIT',
  'trap "echo TERM >> record.txt" TERM',
  'mkfifo "$TEST_TMPDIR/release"',
  'exec 4<> "$TEST_TMPDIR/release"',
  "echo ready",
  "until read -r -u 4 _; do :; done",
  "exit 3",
].join("\n");

/** KILL to the process group `pid` leads, as test-setup.sh sends to what is left of a test's. */
function killGroup(pid: number) {
  try {
    process.kill(-pid, "SIGKILL");
  } catch (error) {
    if ((error as NodeJS.ErrnoException).code !== "ESRCH") throw error;
  }
}

// The group of each runner a row starts. A row that fails by timing out never reaches ended(),
// and its runner and command, in a session of their own, would run on after the test run.
const groups = new Set<number>();
afterEach(() => {
  for (const pid of groups) killGroup(pid);
  groups.clear();
});

/** runner.sh in a process group of its own, as Bazel's test-setup.sh starts a test (`set -m`),
 * running `command` with `name` as its $0; resolves once the command has printed `ready`. */
async function started(command: string, name: string) {
  const { runfiles, temp } = tree();
  const outputs = path.join(temp, "outputs");
  mkdirSync(outputs);
  const child = spawn(
    "bash",
    [
      runner,
      "_main/unused-bun",
      "-",
      ".",
      "--output-file",
      "record.txt",
      "--",
      "bash",
      "-c",
      command,
      name,
    ],
    {
      detached: true,
      env: {
        PATH: process.env.PATH ?? "/usr/bin:/bin",
        TEST_SRCDIR: runfiles,
        TEST_TMPDIR: temp,
        TEST_UNDECLARED_OUTPUTS_DIR: outputs,
      },
      stdio: ["ignore", "pipe", "pipe"],
    }
  );
  groups.add(child.pid as number);
  let stderr = "";
  child.stderr.on("data", (chunk) => {
    stderr += chunk;
  });
  const exit = Promise.withResolvers<{ code: number | null; signal: string | null }>();
  child.on("exit", (code, signal) => exit.resolve({ code, signal }));
  const ready = Promise.withResolvers<void>();
  let stdout = "";
  child.stdout.on("data", (chunk) => {
    stdout += chunk;
    if (/^ready$/m.test(stdout)) ready.resolve();
  });
  exit.promise.then(() =>
    ready.reject(new Error(`runner.sh exited before its command was ready: ${stderr}`))
  );
  await ready.promise;
  const pid = child.pid as number;
  return {
    pid,
    temp,
    outputs,
    stderr: () => stderr,
    /** The runner's end; then, as test-setup.sh does once the test's main process has exited, KILL
     * to what is left of its group. */
    async ended() {
      const result = await exit.promise;
      killGroup(pid);
      return result;
    },
  };
}

// runner.sh says why it passes no signal on. Each row signals the test's whole process group, as
// Bazel's timeout, deadline.sh's and a terminal's Ctrl-C do: the command gets the signal once, and
// the runner ends after the command's cleanup, with its status and its output file. A runner that
// ended at the signal would keep no output file.
for (const signal of ["TERM", "INT", "HUP"]) {
  test(`${signal} to the test's process group reaches the command once, and the runner ends after its cleanup, with its status`, async () => {
    const run = await started(cleansUp, signal);
    process.kill(-run.pid, `SIG${signal}` as NodeJS.Signals);
    expect(await run.ended()).toEqual({ code: 75, signal: null });
    expect(readFileSync(path.join(run.outputs, "record.txt"), "utf8")).toBe(`${signal}\ncleaned\n`);
    expect(run.stderr()).toBe("");
  });
}

// No parent signals the runner alone. The runner ignores TERM while its command runs, so the kernel
// drops a TERM sent to it, and no trap of the runner's can pass one on. The row reads that in SigIgn
// of /proc/<pid>/status (TERM is signal 15, bit 14) before it sends one: a runner that caught TERM
// would leave the row's release racing its trap.
test("TERM to the runner alone does not reach its command, and the runner keeps its status", async () => {
  const run = await started(waitsForRelease, "waitsForRelease");
  const ignored = /^SigIgn:\s+([0-9a-f]+)$/m.exec(
    readFileSync(`/proc/${run.pid}/status`, "utf8")
  )?.[1];
  expect((BigInt(`0x${ignored}`) >> 14n) & 1n).toBe(1n);
  process.kill(run.pid, "SIGTERM");
  writeFileSync(path.join(run.temp, "release"), "release\n");
  expect(await run.ended()).toEqual({ code: 3, signal: null });
  expect(readFileSync(path.join(run.outputs, "record.txt"), "utf8")).toBe("cleaned\n");
  expect(run.stderr()).toBe("");
});
