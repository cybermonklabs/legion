import { describe, expect, test } from "bun:test";
import { existsSync, readFileSync } from "node:fs";
import { join } from "node:path";
import { setTimeout as sleep } from "node:timers/promises";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { Interrupted, Supervisor } from "./local-instance-support";

const makeDirectory = temporaryDirectories("local-instance-support");

async function stepEnding(argv: readonly string[]): Promise<string> {
  const supervisor = new Supervisor();
  try {
    await supervisor.run(argv, makeDirectory());
    return "finished";
  } catch (error) {
    return error instanceof Error ? error.message : String(error);
  } finally {
    await supervisor.stop();
  }
}

describe.if(process.platform === "linux")("a real-time signal", () => {
  test.each([
    ["kill -36 $$", "sh -c kill -36 $$ was killed by signal 36"],
    ["kill -64 $$", "sh -c kill -64 $$ was killed by signal 64"],
  ])("the harness supervisor fails a step that `%s` ends", async (script, message) => {
    expect(await stepEnding(["sh", "-c", script])).toBe(message);
  });
});

test.each([
  ["exit 0", "finished"],
  ["exit 3", "sh -c exit 3 exited 3"],
  ["kill -TERM $$", "sh -c kill -TERM $$ was killed by signal SIGTERM"],
])("the harness supervisor says how a step that `%s` ended", async (script, message) => {
  expect(await stepEnding(["sh", "-c", script])).toBe(message);
});

test("the harness supervisor refuses a step whose program is missing", async () => {
  expect(await stepEnding([join(makeDirectory(), "missing-program")])).toContain("ENOENT");
});

test("the harness supervisor's stop ends a step that still runs", async () => {
  const directory = makeDirectory();
  const pidFile = join(directory, "pid");
  const supervisor = new Supervisor();
  const step = supervisor.run(["sh", "-c", `echo $$ > ${pidFile}; exec sleep 60`], directory);
  const outcome = step.then(
    () => "finished",
    (error: unknown) => error
  );
  while (!existsSync(pidFile) || readFileSync(pidFile, "utf8").trim() === "") await sleep(10);
  const pid = Number(readFileSync(pidFile, "utf8").trim());
  await supervisor.stop();
  expect(await outcome).toBeInstanceOf(Interrupted);
  expect(() => process.kill(pid, 0)).toThrow();
});
