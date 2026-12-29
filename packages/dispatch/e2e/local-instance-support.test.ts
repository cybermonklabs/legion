import { describe, expect, test } from "bun:test";
import { existsSync, readFileSync } from "node:fs";
import { join } from "node:path";
import { text } from "node:stream/consumers";
import { setTimeout as sleep } from "node:timers/promises";
import { endedAs } from "@legion/test-fixtures/child-ending";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { Interrupted, Supervisor, startCheck, watchOutput } from "./local-instance-support";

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

async function pipedEnding(argv: readonly string[]) {
  const directory = makeDirectory();
  const supervisor = new Supervisor();
  const exit = supervisor.firstExit().catch((error: unknown) => String(error));
  try {
    const running = supervisor.startPiped("the stand-in", argv, directory, process.env);
    const watched = watchOutput(running, join(directory, "stand-in.log"), () => {});
    const check = startCheck(watched, supervisor, "the stand-in", (reason) => {
      return new Error(`the stand-in ${reason}`);
    });
    let refused: string | undefined;
    while (refused === undefined) {
      await check("said it was ready").catch((error: unknown) => {
        refused = String(error);
      });
    }
    return { ending: endedAs(running.child), exit: await exit, refused };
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
  test.each([36, 64])("the harness supervisor says signal %d ended a piped child", async (number) => {
    expect(await pipedEnding(["sh", "-c", `kill -${number} $$`])).toEqual({
      ending: `signal ${number}`,
      exit: `Error: the stand-in was killed by signal ${number} while the harness was up`,
      refused: `Error: the stand-in was killed by signal ${number} before it said it was ready`,
    });
  });
});

test.each([
  ["exit 3", "3", "exited 3"],
  ["kill -TERM $$", "signal SIGTERM", "was killed by signal SIGTERM"],
])("the harness supervisor says how a piped child that `%s` ended", async (script, ending, how) => {
  expect(await pipedEnding(["sh", "-c", script])).toEqual({
    ending,
    exit: `Error: the stand-in ${how} while the harness was up`,
    refused: `Error: the stand-in ${how} before it said it was ready`,
  });
});

test("the harness supervisor refuses a piped child whose program is missing", async () => {
  const { ending, exit, refused } = await pipedEnding([join(makeDirectory(), "missing-program")]);
  expect({ ending, exit: exit.includes("ENOENT"), refused }).toEqual({
    ending: undefined,
    exit: true,
    refused: expect.stringMatching(/^Error: the stand-in could not be started: .*ENOENT/),
  });
});

test("the harness supervisor pipes a child's output", async () => {
  const directory = makeDirectory();
  const supervisor = new Supervisor();
  try {
    const script = "echo out; echo err >&2";
    const read = supervisor.startPiped("the reader", ["sh", "-c", script], directory, process.env);
    const errors = supervisor.startPiped("the writer", ["sh", "-c", script], directory, process.env);
    const stderr = text(errors.child.stderr);
    const watched = watchOutput(read, join(directory, "reader.log"), () => {});
    await watched.drained;
    expect({
      log: readFileSync(join(directory, "reader.log"), "utf8").split("\n").sort(),
      stderr: await stderr,
      tail: [...watched.tail].sort(),
    }).toEqual({ log: ["", "err", "out"], stderr: "err\n", tail: ["err", "out"] });
  } finally {
    await supervisor.stop();
  }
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
