import { describe, expect, test } from "bun:test";
import { existsSync, mkdirSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";

const makeDirectory = temporaryDirectories("harness-child-diagnostics");

function fixture() {
  const directory = makeDirectory();
  const bin = join(directory, "bin");
  mkdirSync(bin);
  return {
    directory,
    env: { ...process.env, PATH: bin, TMPDIR: directory },
    program: (name: string, script: string) => {
      writeFileSync(join(bin, name), `#!/bin/sh\n${script}\n`, { mode: 0o755 });
    },
  };
}

function run(args: string[], env: NodeJS.ProcessEnv) {
  const child = Bun.spawnSync([process.execPath, ...args], {
    cwd: import.meta.dir,
    env,
    stdin: "ignore",
    stdout: "pipe",
    stderr: "pipe",
    timeout: 10_000,
  });
  return {
    code: child.exitCode,
    signal: child.signalCode ?? null,
    stdout: child.stdout.toString(),
    stderr: child.stderr.toString(),
  };
}

const query = `
import { openPsql } from "./psql.ts";
const session = openPsql("postgres://postgres@/db?host=/nowhere");
const pending = setTimeout(() => process.exit(2), 5000);
try {
  console.log(await session.query("select 7;"));
} catch (error) {
  console.error(error.message);
  process.exitCode = 1;
} finally {
  clearTimeout(pending);
  session.close();
}
`;

const reaperStart = `
import { reaperStarted } from "./harness-reaper.ts";
try {
  await reaperStarted();
  console.log("ready");
} catch (error) {
  console.error(error.message);
  process.exitCode = 1;
}
`;

describe.if(process.platform === "linux")("subprocess diagnostics", () => {
  test("a psql session refuses a query cut off before its answer", () => {
    const { env, program } = fixture();
    program(
      "psql",
      'while IFS= read -r line; do\n  [ "$line" != "select 7;" ] || kill -36 $$\ndone'
    );
    const result = run(["-e", query], env);
    expect(result).toMatchObject({ code: 1, signal: null, stdout: "" });
    expect(result.stderr).toContain("psql");
    expect(result.stderr).toMatch(/\bclosed\b.*\bquery\b/);
  });

  test("a psql session still reads an answer on its open pipes", () => {
    const { env, program } = fixture();
    program(
      "psql",
      `while IFS= read -r line; do
  case "$line" in
    'select 7;') printf '%s\\n' '7' ;;
    '\\echo :e2e_verdict :ERROR') printf '%s\\n' 'false false' ;;
    '\\echo '*) printf '%s\\n' "\${line#* }" ;;
    '\\warn '*) printf '%s\\n' "\${line#* }" >&2 ;;
  esac
 done`
    );
    expect(run(["-e", query], env)).toEqual({ code: 0, signal: null, stdout: "7\n", stderr: "" });
  });

  test("a reaper killed before readiness reports the signal", () => {
    const { env, program } = fixture();
    program("bun", "kill -36 $$");
    const result = run(["-e", reaperStart], env);
    expect(result).toMatchObject({ code: 1, signal: null, stdout: "" });
    expect(result.stderr).toContain("reaper");
    expect(result.stderr).toMatch(/\bsignal 36\b/);
    expect(result.stderr).toMatch(/\bbefore\b.*\bready\b/);
  });

  test("a missing reaper executable fails to start", () => {
    const { env } = fixture();
    const result = run(["-e", reaperStart], env);
    expect(result).toMatchObject({ code: 1, signal: null, stdout: "" });
    expect(result.stderr).toContain("did not start:");
    expect(result.stderr).toContain("bun");
  });

  test("a reaper keeps its input pipe open until its parent exits", () => {
    const { env, program, directory } = fixture();
    const completed = join(directory, "reaped");
    program("mark", `: > '${completed}'`);
    program("bun", `exec '${process.execPath}' "$@"`);
    const result = run(
      [
        "-e",
        `import { reapIfAbandoned, reaperStarted } from "./harness-reaper.ts";
       await reaperStarted();
       reapIfAbandoned("fixture", {commands: [["mark"]]});
       console.log("registered");`,
      ],
      env
    );
    expect(result).toMatchObject({ code: 0, signal: null, stdout: "registered\n" });
    expect(existsSync(completed)).toBe(true);
  });

  test("the reaper names a cleanup command's signal and keeps running the list", () => {
    const { directory, env, program } = fixture();
    program("interrupted", "echo partial >&2; kill -36 $$");
    program("ordinary", "echo refused >&2; exit 3");
    program("finished", `: > '${join(directory, "finished")}'`);
    const parent = join(directory, "reaper");
    mkdirSync(parent);
    const list = join(parent, "list.json");
    writeFileSync(
      list,
      JSON.stringify([["cleanup", { commands: [["interrupted"], ["ordinary"], ["finished"]] }]])
    );
    const result = run(["reaper.ts", list, "parent"], env);
    expect(result).toMatchObject({ code: 0, signal: null, stdout: "e2e/reaper.ts: ready\n" });
    const lines = result.stderr.split("\n");
    const interrupted = lines.find((line) => line.includes("`interrupted`"));
    const ordinary = lines.find((line) => line.includes("`ordinary`"));
    expect(interrupted).toMatch(/\bsignal 36\b/);
    expect(interrupted).toContain("partial");
    expect(ordinary).toMatch(/\bexited 3\b/);
    expect(ordinary).toContain("refused");
    expect(existsSync(join(directory, "finished"))).toBe(true);
  });

  test.each(["gh", "unzip"])("shard weights refuse partial stdout from a killed %s", (killed) => {
    const { directory, env, program } = fixture();
    const artifacts = JSON.stringify({
      artifacts: [
        { id: 2, expired: false, workflow_run: { id: 1, head_branch: "main", head_sha: "abc" } },
      ],
    });
    program(
      "gh",
      `case "$2" in
  */zip) echo 'stand-in archive' ;;
  *) printf '%s\\n' '${artifacts}' ;;
esac
${killed === "gh" ? "kill -36 $$" : "exit 0"}`
    );
    program("unzip", "echo '{\"suites\":[]}'; echo partial >&2; kill -36 $$");
    const result = run(["tools/shard-weights.ts", "--main", "1", "--cache", directory], env);
    expect(result).toMatchObject({ code: 1, signal: null, stdout: "" });
    expect(result.stderr).toContain(`${killed} `);
    expect(result.stderr).toMatch(/\bsignal 36\b/);
    if (killed === "unzip") expect(result.stderr).toContain("partial");
    expect(existsSync(join(directory, "1.json"))).toBe(false);
  });
});
