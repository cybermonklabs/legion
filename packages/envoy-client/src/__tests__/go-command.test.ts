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

async function expectGoOutputEnding(script: string, ending: string) {
  const command = standInGo(script);
  await expect(goOutput(["version"], command)).rejects.toThrow(
    `go version in ${command.cwd} ${ending}:\n`
  );
}

function expectGoOutputSyncEnding(script: string, ending: string) {
  const command = standInGo(script);
  expect(() => goOutputSync(["version"], { ...command, quiet: true })).toThrow(
    `go version in ${command.cwd} ${ending}:\n`
  );
}

describe.if(process.platform === "linux")("a real-time signal", () => {
  const numbered = [
    ["kill -36 $$", "was killed by signal 36"],
    ["kill -64 $$", "was killed by signal 64"],
  ] as const;

  test.each(numbered)(
    "goOutput fails a go that `%s` ends, saying how it ended",
    (script, ending) => expectGoOutputEnding(script, ending),
    20_000
  );

  test.each(numbered)(
    "goOutputSync fails a go that `%s` ends, saying how it ended",
    (script, ending) => expectGoOutputSyncEnding(script, ending),
    20_000
  );
});

const named = [
  ["kill -TERM $$", "was killed by signal SIGTERM"],
  ["exit 143", "exited 143"],
  ["exit 3", "exited 3"],
] as const;

test.each(named)(
  "goOutput fails a go that `%s` ends, saying how it ended",
  (script, ending) => expectGoOutputEnding(script, ending),
  20_000
);

test.each(named)(
  "goOutputSync fails a go that `%s` ends, saying how it ended",
  (script, ending) => expectGoOutputSyncEnding(script, ending),
  20_000
);

test("goOutput and goOutputSync return what a go that exits 0 printed", async () => {
  const command = standInGo("echo printed");
  expect(await goOutput(["version"], command)).toBe("printed\n");
  expect(goOutputSync(["version"], { ...command, quiet: true })).toBe("printed\n");
}, 20_000);

test("goOutput without an environment of its own finds go on PATH as the process has it then", async () => {
  const command = standInGo("echo the stand-in");
  const restore = captureEnvironment(["PATH"]);
  try {
    process.env.PATH = command.env.PATH;
    expect(await goOutput(["version"], { cwd: command.cwd })).toBe("the stand-in\n");
  } finally {
    restore();
  }
}, 20_000);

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
    expect(await ended).toStartWith(`go version in ${command.cwd} exited 7:\n`);
    expect(existsSync(join(command.cwd, "interrupted"))).toBe(true);
  } finally {
    stop.abort();
    const pid = existsSync(started) ? readFileSync(started, "utf8").trim() : "";
    if (pid !== "") Bun.spawnSync(["kill", "-KILL", pid], { stderr: "ignore" });
  }
}, 20_000);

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
  expect(JSON.parse(stdout)).toEqual({
    message: `go version in ${command.cwd} exited 3:\npartial\n--- standard error ---\ndiagnostic\n`,
    stderr: "diagnostic\n",
  });
}, 20_000);

test("goOutput keeps a byte-order mark at the start of what go printed", async () => {
  const command = standInGo("printf '\\357\\273\\277ok'");
  expect(await goOutput(["version"], command)).toBe("\uFEFFok");
}, 20_000);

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
  expect(stdout.split("\n")).toEqual([
    JSON.stringify("printed\n"),
    `go fail in ${command.cwd} exited 3:`,
    "",
  ]);
}, 20_000);
