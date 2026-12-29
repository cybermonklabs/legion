import { describe, expect, test } from "bun:test";
import { chmodSync, mkdirSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { type HarnessListener, printedPort } from "./harness-listeners";
import { crashReport, startHarness } from "./harness-start";

const makeDirectory = temporaryDirectories("harness-start");

const reported = "echo listening on 127.0.0.1:1";

function standIn(script: string, held = false): HarnessListener {
  return {
    argv: ["sh", "-c", script],
    deployed: false,
    id: "stand-in",
    key: "fakeModel",
    name: "the stand-in",
    report: printedPort(/^listening on 127\.0\.0\.1:(\d+)$/),
    ...(held ? { heldAhead: { keeperEnv: "STAND_IN_KEEPER", portEnv: "STAND_IN_PORT" } } : {}),
  };
}

async function refusal(listener: HarnessListener, env?: Record<string, string>): Promise<string> {
  try {
    const harness = await startHarness({ env, listeners: [listener], logDir: makeDirectory() });
    await harness.stop();
    return "started";
  } catch (error) {
    return error instanceof Error ? error.message : String(error);
  }
}

function keeperOnPath(script: string): Record<string, string> {
  const bin = join(makeDirectory(), "bin");
  mkdirSync(bin);
  writeFileSync(join(bin, "python3"), `#!/bin/sh\n${script}\n`);
  chmodSync(join(bin, "python3"), 0o755);
  return { PATH: `${bin}:${process.env.PATH}` };
}

describe.if(process.platform === "linux")("a real-time signal", () => {
  test.each([36, 64])("signal %d ends a harness process that reported its port", async (number) => {
    const harness = await startHarness({
      listeners: [standIn(`${reported}; exec sleep 60`)],
      logDir: makeDirectory(),
    });
    try {
      const [entry] = harness.processes;
      const exit = harness.firstExit().catch((error: unknown) => String(error));
      if (entry?.child.pid === undefined) throw new Error("the stand-in has no pid");
      process.kill(entry.child.pid, number);
      const said = await exit;
      expect(entry.child).toMatchObject({ exitCode: null, signalCode: number });
      expect(said).toContain("stand-in");
      expect(said).toMatch(new RegExp(`\\bsignal ${number}\\b`));
      expect(said).toMatch(/\bwhile\b.*\bup\b/);
    } finally {
      await harness.stop();
    }
  });

  test("the harness refuses a process that signal 36 ends before it reports its port", async () => {
    const said = await refusal(standIn("kill -36 $$"));
    expect(said).toContain("stand-in");
    expect(said).toMatch(/\bsignal 36\b/);
    expect(said).toMatch(/\bbefore\b.*\bport\b/);
  });

  test("the harness refuses a port keeper that signal 36 ends", async () => {
    const said = await refusal(standIn(reported, true), keeperOnPath("kill -36 $$"));
    expect(said).toContain("the port keeper");
    expect(said).toMatch(/\bsignal 36\b/);
  });
});

test("the harness refuses a process that exits 3 before it reports its port", async () => {
  const said = await refusal(standIn("exit 3"));
  expect(said).toContain("stand-in");
  expect(said).toMatch(/\bexited 3\b/);
  expect(said).toMatch(/\bbefore\b.*\bport\b/);
});

test("the harness refuses a port keeper that exits 3", async () => {
  const said = await refusal(standIn(reported, true), keeperOnPath("echo held >&2; exit 3"));
  expect(said).toContain("the port keeper");
  expect(said).toMatch(/\bexited 3\b/);
  expect(said).toContain("held");
});

async function crashOf(ending: string, signal?: number | NodeJS.Signals) {
  const go = join(makeDirectory(), "go");
  const harness = await startHarness({
    env: { STAND_IN_GO: go },
    listeners: [
      standIn(
        `echo last; ${reported}; until [ -e "$STAND_IN_GO" ]; do sleep 0.05; done; ${ending}`
      ),
    ],
    logDir: makeDirectory(),
  });
  try {
    const [entry] = harness.processes;
    if (entry?.child.pid === undefined) throw new Error("the stand-in has no pid");
    harness.firstExit().catch(() => {});
    if (signal === undefined) writeFileSync(go, "");
    else process.kill(entry.child.pid, signal);
    await entry.exited;
    await entry.drained;
    return crashReport(entry);
  } finally {
    await harness.stop();
  }
}

describe.if(process.platform === "linux")("a real-time signal", () => {
  test.each([
    ["36", 36],
    ["SIGTERM", "SIGTERM"],
  ] as const)(
    "the crash report names the signal %s that ended a harness process, with its last lines",
    async (name, signal) => {
      const report = await crashOf("exit 0", signal);
      expect(report).toContain("stand-in");
      expect(report).toMatch(new RegExp(`\\bsignal ${name}\\b`));
      expect(report).toContain("last\nlistening on 127.0.0.1:1");
    }
  );
});

test("the crash report gives the status that a harness process exited with, with its last lines", async () => {
  const report = await crashOf("exit 3");
  expect(report).toContain("stand-in");
  expect(report).toMatch(/\bexited 3\b/);
  expect(report).toContain("last\nlistening on 127.0.0.1:1");
});

test("the crash report says nothing of a harness process that exits 0", async () => {
  expect(await crashOf("exit 0")).toBeUndefined();
});
