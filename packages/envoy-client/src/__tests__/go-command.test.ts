import { describe, expect, test } from "bun:test";
import { existsSync, mkdirSync, readFileSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { captureEnvironment } from "@legion/test-fixtures/environment";
import { goOutput, goOutputSync } from "@legion/test-fixtures/go-command";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { until } from "@legion/test-fixtures/wait";

const makeDirectory = temporaryDirectories("go-command");

function standInGo(script: string) {
  const cwd = makeDirectory();
  const bin = join(cwd, "bin");
  mkdirSync(bin);
  writeFileSync(join(bin, "go"), `#!/bin/sh\n${script}\n`, { mode: 0o755 });
  return { cwd, env: { ...process.env, PATH: `${bin}:${process.env.PATH}` } };
}

function expectGoDiagnostic(message: string, args: string, cwd: string, ending: RegExp): void {
  const [headline] = message.split("\n", 1);
  expect(headline).toContain(`go ${args}`);
  expect(headline).toContain(cwd);
  expect(headline).toMatch(ending);
}

async function expectGoOutputEnding(script: string, ending: RegExp) {
  const command = standInGo(script);
  const error = await goOutput(["version"], command).catch((failure: unknown) => failure);
  expect(error).toBeInstanceOf(Error);
  expectGoDiagnostic((error as Error).message, "version", command.cwd, ending);
}

function expectGoOutputSyncEnding(script: string, ending: RegExp) {
  const command = standInGo(script);
  try {
    goOutputSync(["version"], { ...command, quiet: true });
  } catch (error) {
    expect(error).toBeInstanceOf(Error);
    expectGoDiagnostic((error as Error).message, "version", command.cwd, ending);
    return;
  }
  throw new Error("goOutputSync accepted the failed command");
}

describe.if(process.platform === "linux")("a real-time signal", () => {
  const numbered = [
    ["kill -36 $$", /\bsignal 36\b/],
    ["kill -64 $$", /\bsignal 64\b/],
  ] as const;

  test.each(numbered)("goOutput fails a go that `%s` ends, saying how it ended", (script, ending) =>
    expectGoOutputEnding(script, ending)
  );

  test.each(numbered)(
    "goOutputSync fails a go that `%s` ends, saying how it ended",
    (script, ending) => expectGoOutputSyncEnding(script, ending)
  );
});

const named = [
  ["kill -TERM $$", /\bsignal SIGTERM\b/],
  ["exit 143", /\bexited 143\b/],
  ["exit 3", /\bexited 3\b/],
] as const;

test.each(named)("goOutput fails a go that `%s` ends, saying how it ended", (script, ending) =>
  expectGoOutputEnding(script, ending)
);

test.each(named)("goOutputSync fails a go that `%s` ends, saying how it ended", (script, ending) =>
  expectGoOutputSyncEnding(script, ending)
);

test("goOutput and goOutputSync return what a go that exits 0 printed", async () => {
  const command = standInGo("echo printed");
  expect(await goOutput(["version"], command)).toBe("printed\n");
  expect(goOutputSync(["version"], { ...command, quiet: true })).toBe("printed\n");
});

test("goOutput without an environment of its own finds go on PATH as the process has it then", async () => {
  const command = standInGo("echo the stand-in");
  const restore = captureEnvironment(["PATH"]);
  try {
    process.env.PATH = command.env.PATH;
    expect(await goOutput(["version"], { cwd: command.cwd })).toBe("the stand-in\n");
  } finally {
    restore();
  }
});

test("goOutput interrupts a go it is told to stop with SIGINT, as go build expects", async () => {
  const command = standInGo(
    "trap 'echo > interrupted; exit 7' INT\nmkfifo hold || exit 1\nexec 3<> hold\necho $$ > started\nread -r ignored <&3"
  );
  const started = join(command.cwd, "started");
  const stop = new AbortController();
  const ended = goOutput(["version"], { ...command, signal: stop.signal }).then(
    () => "resolved",
    (error: unknown) => (error instanceof Error ? error.message : String(error))
  );
  try {
    await until(
      "the stand-in go to start",
      () => existsSync(started) && readFileSync(started, "utf8").trim()
    );
    stop.abort();
    expectGoDiagnostic(await ended, "version", command.cwd, /\bexited 7\b/);
    expect(existsSync(join(command.cwd, "interrupted"))).toBe(true);
  } finally {
    stop.abort();
    const pid = existsSync(started) ? readFileSync(started, "utf8").trim() : "";
    if (pid !== "") Bun.spawnSync(["kill", "-KILL", pid], { stderr: "ignore" });
  }
});

test("goOutput prints go's standard error and keeps both streams when go fails", async () => {
  const command = standInGo("echo partial; echo diagnostic >&2; exit 3");
  const module = import.meta.resolve("@legion/test-fixtures/go-command");
  const script = `import { goOutput } from ${JSON.stringify(module)};
const command = { cwd: ${JSON.stringify(command.cwd)}, env: { ...process.env } };
try { await goOutput(["version"], command); }
catch (error) { console.log(JSON.stringify({ message: error.message, stderr: error.stderr })); }`;
  const child = Bun.spawn([process.execPath, "-e", script], {
    env: command.env,
    stdout: "pipe",
    stderr: "pipe",
  });
  const [stdout, stderr] = await Promise.all([
    new Response(child.stdout).text(),
    new Response(child.stderr).text(),
    child.exited,
  ]);
  expect({ code: child.exitCode, stderr }).toEqual({ code: 0, stderr: "diagnostic\n" });
  const failure = JSON.parse(stdout);
  expect(failure.stderr).toBe("diagnostic\n");
  expectGoDiagnostic(failure.message, "version", command.cwd, /\bexited 3\b/);
  expect(failure.message.split("\n")).toContain("partial");
  expect(failure.message.split("\n")).toContain("diagnostic");
});

test("goOutput keeps a byte-order mark at the start of what go printed", async () => {
  const command = standInGo("printf '\\357\\273\\277ok'");
  expect(await goOutput(["version"], command)).toBe("\uFEFFok");
});

test("goOutput runs under Node, which loads the Dispatch e2e harness", async () => {
  const command = standInGo('if [ "$1" = fail ]; then exit 3; fi; echo printed');
  const module = join(import.meta.dir, "..", "..", "..", "test-fixtures", "src", "go-command.ts");
  const script = `import { goOutput } from ${JSON.stringify(module)};
const command = { cwd: ${JSON.stringify(command.cwd)}, env: process.env };
console.log(JSON.stringify(await goOutput(["version"], command)));
console.log(await goOutput(["fail"], command).then(() => "resolved", (error) => error.message.split("\\n")[0]));`;
  const child = Bun.spawn(["node", "--input-type=module", "-e", script], {
    env: command.env,
    stdout: "pipe",
    stderr: "pipe",
  });
  const [stdout, stderr] = await Promise.all([
    new Response(child.stdout).text(),
    new Response(child.stderr).text(),
    child.exited,
  ]);
  expect(child.exitCode, stderr).toBe(0);
  const [success, failure, rest] = stdout.split("\n");
  expect(success).toBe(JSON.stringify("printed\n"));
  expect(rest).toBe("");
  expectGoDiagnostic(failure ?? "", "fail", command.cwd, /\bexited 3\b/);
});
