import { afterEach, beforeEach, describe, expect, test } from "bun:test";
import { mkdtempSync, realpathSync, rmSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import {
  completedShellOutput,
  SHELL_COMMAND_REPORT_TEXT,
  SHELL_OUTPUT_MAX,
  shellCommandFrom,
} from "@legion/contracts/agent-stream";
import { until } from "@legion/test-fixtures/wait";
import {
  checkShellRefusal,
  createCommandScope,
  type RunningShellCommand,
  type ShellHostAdapter,
  type ShellSessionState,
} from "../shell-host";
import {
  runShellCommand,
  type ShellCommandResult,
  type ShellConfig,
  shellCommandBusyReport,
  shellCommandMessage,
  shellCommandMovedReport,
  shellCommandReport,
  shellCommandShutdownReport,
  shellCommandStaleReport,
  shellCommandWithheldReport,
} from "../typed-shell";

const testCommands = new Map<string, RunningShellCommand>();
const { executeCommand: executeShellCommand, stopAll: stopAllCommands } =
  createCommandScope(testCommands);

function scratch(): string {
  return mkdtempSync(join(tmpdir(), "shared-shell-test-"));
}

function alive(pid: number): boolean {
  try {
    process.kill(pid, 0);
    return true;
  } catch {
    return false;
  }
}

async function readChildPid(pidFile: string): Promise<number> {
  return until("child PID file", async () => {
    try {
      const pidStr = await Bun.file(pidFile).text();
      const pid = parseInt(pidStr.trim(), 10);
      return Number.isNaN(pid) ? undefined : pid;
    } catch {
      return undefined;
    }
  });
}

async function awaitProcessExit(pid: number): Promise<void> {
  await until("child process exit", () => !alive(pid));
}

const testShellConfig: ShellConfig = {
  shell: "/bin/sh",
  env: { ...process.env } as Record<string, string | undefined>,
};

function makeSessionState(overrides?: Partial<ShellSessionState>): ShellSessionState {
  return {
    sessionId: "ses_test_active",
    isShuttingDown: () => false,
    isSessionOpen: () => true,
    isSessionCurrent: () => true,
    getWorkingDirectory: () => process.cwd(),
    ...overrides,
  };
}

function makeAdapter(overrides?: {
  session?: Partial<ShellSessionState>;
  shellConfig?: () => ShellConfig;
  onCommandStarted?: ShellHostAdapter["onCommandStarted"];
  onReport?: ShellHostAdapter["onReport"];
}): ShellHostAdapter {
  return {
    session: makeSessionState(overrides?.session),
    shellConfig: overrides?.shellConfig ?? (() => testShellConfig),
    onCommandStarted: overrides?.onCommandStarted,
    onReport: overrides?.onReport,
  };
}

describe("shared shell runner", () => {
  let directory: string;

  beforeEach(() => {
    directory = scratch();
  });

  afterEach(async () => {
    await stopAllCommands();
    rmSync(directory, { recursive: true, force: true });
  });

  test("runs a command and returns its output", async () => {
    const result = await runShellCommand("printf hi", {
      cwd: directory,
      limitMs: 10_000,
      shellConfig: testShellConfig,
    });
    expect(result.output).toBe("hi");
    expect(result.cut).toBe(false);
    expect(result.status).toBeUndefined();
  });

  test("runs in the given working directory", async () => {
    const result = await runShellCommand("pwd -P", {
      cwd: directory,
      limitMs: 10_000,
      shellConfig: testShellConfig,
    });
    expect(result.output).toBe(realpathSync(directory));
  });

  test("does not leak BASH_ENV or ENV to the child", async () => {
    const configWithBashEnv: ShellConfig = {
      shell: "/bin/sh",
      env: {
        ...process.env,
        BASH_ENV: "/should/not/appear",
        ENV: "/should/not/appear/either",
      } as Record<string, string | undefined>,
    };
    const result = await runShellCommand('printf "[%s][%s]" "$BASH_ENV" "$ENV"', {
      cwd: directory,
      limitMs: 10_000,
      shellConfig: configWithBashEnv,
    });
    expect(result.output).toBe("[][]");
  });

  test("stops the command and its children at timeout", async () => {
    const result = await runShellCommand("sleep 300", {
      cwd: directory,
      limitMs: 200,
      shellConfig: testShellConfig,
    });
    expect(result.status).toBe(SHELL_COMMAND_REPORT_TEXT.timeout(200));
  });

  test("calls started callback and respects stop", async () => {
    const { promise: started, resolve: onStarted } = Promise.withResolvers<() => void>();
    const running = runShellCommand("sleep 300", {
      cwd: directory,
      limitMs: 10_000,
      shellConfig: testShellConfig,
      started: (stop) => {
        onStarted(stop);
      },
    });
    const stopFn = await started;
    stopFn();
    const result = await running;
    expect(result.status).toBe(SHELL_COMMAND_REPORT_TEXT.stopped);
  });

  test("reports the signal that ended a command", async () => {
    const signals = process.platform === "linux" ? ["TERM", "42"] : ["TERM"];
    for (const signal of signals) {
      const result = await runShellCommand(`kill -${signal} $$`, {
        cwd: directory,
        limitMs: 10_000,
        shellConfig: testShellConfig,
      });
      const expected = signal === "TERM" ? "SIGTERM" : "42";
      expect(result.status).toBe(`The command was killed by ${expected}.`);
      const report = shellCommandReport("!probe", result);
      expect(completedShellOutput(report, "!probe")).toContain(
        `The command was killed by ${expected}.`
      );
    }
  });

  test("captures exit status for non-zero exit", async () => {
    const result = await runShellCommand("exit 42", {
      cwd: directory,
      limitMs: 10_000,
      shellConfig: testShellConfig,
    });
    expect(result.status).toBe(SHELL_COMMAND_REPORT_TEXT.exitStatus(42));
  });

  test("cuts shared shell output before a character that would cross the limit", async () => {
    const face = String.fromCodePoint(0x1f600);
    for (const pad of [7998, 7999]) {
      const result = await runShellCommand(`printf '%0${pad}d%s' 0 '${face}x'`, {
        cwd: directory,
        limitMs: 10_000,
        shellConfig: testShellConfig,
      });
      expect(result.cut).toBe(true);
      const expected = "0".repeat(pad) + (pad === 7998 ? face : "");
      expect(result.output.length).toBe(expected.length);
      expect(result.output).toBe(expected);
    }
  });

  test("cuts output exceeding the limit", async () => {
    const bigCommand = `printf '%0${SHELL_OUTPUT_MAX + 100}d' 0`;
    const result = await runShellCommand(bigCommand, {
      cwd: directory,
      limitMs: 10_000,
      shellConfig: testShellConfig,
    });
    expect(result.cut).toBe(true);
    expect(result.output.length).toBeLessThanOrEqual(SHELL_OUTPUT_MAX);
  });
});

describe("shell command report formatting", () => {
  test("formats a report with output", () => {
    const result: ShellCommandResult = {
      output: "hello world",
      cut: false,
      status: undefined,
      keptBytes: 11,
    };
    const report = shellCommandReport("!echo hello world", result);
    expect(report).toContain("!echo hello world");
    expect(report).toContain("hello world");
  });

  test("formats a report for empty output", () => {
    const result: ShellCommandResult = {
      output: "",
      cut: false,
      status: undefined,
      keptBytes: 0,
    };
    const report = shellCommandReport("!true", result);
    expect(report).toContain(SHELL_COMMAND_REPORT_TEXT.empty);
  });

  test("formats withheld report", () => {
    const report = shellCommandWithheldReport("some report");
    expect(report).toContain(SHELL_COMMAND_REPORT_TEXT.withheld);
  });

  test("formats message with heading", () => {
    const message = shellCommandMessage("some report");
    expect(message).toContain("A person ran this shell command");
    expect(message).toContain("some report");
  });

  test("formats busy refusal", () => {
    const refusal = shellCommandBusyReport("!ls", "sleep 300");
    expect(refusal).toContain("still running");
    expect(refusal).toContain("sleep 300");
  });

  test("formats shutdown refusal", () => {
    const refusal = shellCommandShutdownReport("!ls");
    expect(refusal).toContain("shutting down");
  });

  test("formats moved refusal", () => {
    const refusal = shellCommandMovedReport("!ls");
    expect(refusal).toContain("no longer the one open");
  });

  test("formats stale session refusal", () => {
    const refusal = shellCommandStaleReport("!ls");
    expect(refusal).toContain("no longer current");
  });
});

describe("session lifecycle checks", () => {
  let directory: string;

  beforeEach(() => {
    directory = scratch();
  });

  afterEach(async () => {
    await stopAllCommands();
    rmSync(directory, { recursive: true, force: true });
  });

  test("refuses when session is shutting down", () => {
    const adapter = makeAdapter({
      session: { isShuttingDown: () => true },
    });
    const refusal = checkShellRefusal(adapter, "ses_test", "!ls", testCommands);
    expect(refusal).toBeDefined();
    expect(refusal?.reason).toBe("shutdown");
    expect(refusal?.refusal).toContain("shutting down");
  });

  test("refuses when session is stale", () => {
    const adapter = makeAdapter({
      session: { isSessionCurrent: () => false },
    });
    const refusal = checkShellRefusal(adapter, "ses_test", "!ls", testCommands);
    expect(refusal).toBeDefined();
    expect(refusal?.reason).toBe("stale");
    expect(refusal?.refusal).toContain("no longer current");
  });

  test("refuses when session is moved (not open)", () => {
    const adapter = makeAdapter({
      session: { isSessionOpen: () => false },
    });
    const refusal = checkShellRefusal(adapter, "ses_test", "!ls", testCommands);
    expect(refusal).toBeDefined();
    expect(refusal?.reason).toBe("moved");
  });

  test("allows command on active session with no running command", () => {
    const adapter = makeAdapter();
    const refusal = checkShellRefusal(adapter, "ses_test", "!ls", testCommands);
    expect(refusal).toBeUndefined();
  });

  test("refuses concurrent shell command on same session", async () => {
    const { promise: commandStarted, resolve: onStarted } = Promise.withResolvers<void>();
    const adapter = makeAdapter({
      session: {
        ...makeSessionState(),
        getWorkingDirectory: () => directory,
      },
      onCommandStarted: () => {
        onStarted();
      },
    });
    const longRunning = executeShellCommand(adapter, "ses_concurrent", "sleep 300", "!sleep 300", {
      limitMs: 10_000,
    });
    await commandStarted;

    const running = testCommands.get("ses_concurrent");
    expect(running).toBeDefined();
    expect(running?.command).toBe("sleep 300");

    const refusal = checkShellRefusal(adapter, "ses_concurrent", "!ls", testCommands);
    expect(refusal).toBeDefined();
    expect(refusal?.reason).toBe("busy");
    expect(refusal?.refusal).toContain("sleep 300");

    testCommands.get("ses_concurrent")?.stop();
    await longRunning;
  });

  test("executeShellCommand runs and returns report on idle session", async () => {
    const adapter = makeAdapter({
      session: {
        ...makeSessionState({ sessionId: "ses_idle" }),
        getWorkingDirectory: () => directory,
      },
    });
    const outcome = await executeShellCommand(adapter, "ses_idle", "printf hello", "!printf hello");
    expect(outcome.refusal).toBeUndefined();
    expect(outcome.report).toContain("hello");
    expect(outcome.result).toBeDefined();
    expect(outcome.result?.output).toBe("hello");
  });

  test("executeShellCommand returns refusal on shutdown", async () => {
    const adapter = makeAdapter({
      session: {
        ...makeSessionState(),
        isShuttingDown: () => true,
        getWorkingDirectory: () => directory,
      },
    });
    const outcome = await executeShellCommand(adapter, "ses_shutdown", "printf hi", "!printf hi");
    expect(outcome.refusal).toBe("shutdown");
    expect(outcome.report).toContain("shutting down");
    expect(outcome.result).toBeUndefined();
  });

  test("executeShellCommand withholds output when session closes during run", async () => {
    let open = true;
    const { promise: commandStarted, resolve: onStarted } = Promise.withResolvers<void>();
    const adapter = makeAdapter({
      session: {
        ...makeSessionState(),
        isSessionOpen: () => open,
        getWorkingDirectory: () => directory,
      },
      onCommandStarted: () => {
        onStarted();
      },
    });
    const running = executeShellCommand(
      adapter,
      "ses_closing",
      "sleep 0.05 && printf withheld_output",
      "!sleep 0.05 && printf withheld_output",
      { limitMs: 10_000 }
    );
    await commandStarted;
    open = false;
    const outcome = await running;
    expect(outcome.report).toContain(SHELL_COMMAND_REPORT_TEXT.withheld);
  });
});

describe("active vs idle session scenarios", () => {
  let directory: string;

  beforeEach(() => {
    directory = scratch();
  });

  afterEach(async () => {
    await stopAllCommands();
    rmSync(directory, { recursive: true, force: true });
  });

  test("a pending handover cannot hold the shell reply or the next command", async () => {
    const entered = Promise.withResolvers<void>();
    const release = Promise.withResolvers<void>();
    const adapter: ShellHostAdapter = {
      ...makeAdapter(),
      onContextInject: async () => {
        entered.resolve();
        await release.promise;
      },
    };
    const scope = createCommandScope(testCommands);
    const sid = adapter.session.sessionId;
    const first = scope.executeCommand(adapter, sid, "printf first", "!printf first", {
      messageId: "first",
    });
    try {
      await entered.promise;
      expect(scope.getRunning(sid)).toBeUndefined();
      expect((await first).report).toContain("first");
      const second = await scope.executeCommand(adapter, sid, "printf next", "!printf next");
      expect(second.result?.output).toBe("next");
    } finally {
      release.resolve();
      expect(await (await first).contextDelivered).toBe(true);
    }
  });

  test("idle session: command runs and completes normally", async () => {
    const adapter = makeAdapter({
      session: {
        ...makeSessionState({ sessionId: "ses_idle_proof" }),
        getWorkingDirectory: () => directory,
      },
    });
    const outcome = await executeShellCommand(
      adapter,
      "ses_idle_proof",
      "printf idle_result",
      "!printf idle_result"
    );
    expect(outcome.refusal).toBeUndefined();
    expect(outcome.result?.output).toBe("idle_result");
    expect(testCommands.get("ses_idle_proof")).toBeUndefined();
  });

  test("active session: second command is refused while first runs", async () => {
    const { promise: commandStarted, resolve: onStarted } = Promise.withResolvers<void>();
    const adapter = makeAdapter({
      session: {
        ...makeSessionState({ sessionId: "ses_active_proof" }),
        getWorkingDirectory: () => directory,
      },
      onCommandStarted: () => {
        onStarted();
      },
    });

    const first = executeShellCommand(adapter, "ses_active_proof", "sleep 300", "!sleep 300", {
      limitMs: 10_000,
    });
    await commandStarted;

    expect(testCommands.get("ses_active_proof")).toBeDefined();

    const second = await executeShellCommand(
      adapter,
      "ses_active_proof",
      "printf second",
      "!printf second"
    );
    expect(second.refusal).toBe("busy");
    expect(second.report).toContain("sleep 300");

    testCommands.get("ses_active_proof")?.stop();
    await first;
  });

  test("active session: command finishes, next command allowed", async () => {
    const adapter = makeAdapter({
      session: {
        ...makeSessionState({ sessionId: "ses_sequence" }),
        getWorkingDirectory: () => directory,
      },
    });

    const first = await executeShellCommand(
      adapter,
      "ses_sequence",
      "printf first",
      "!printf first"
    );
    expect(first.result?.output).toBe("first");
    expect(testCommands.get("ses_sequence")).toBeUndefined();

    const second = await executeShellCommand(
      adapter,
      "ses_sequence",
      "printf second",
      "!printf second"
    );
    expect(second.refusal).toBeUndefined();
    expect(second.result?.output).toBe("second");
  });

  test("stopping the command kills running command", async () => {
    const { promise: commandStarted, resolve: onStarted } = Promise.withResolvers<void>();
    const adapter = makeAdapter({
      session: {
        ...makeSessionState({ sessionId: "ses_stop_test" }),
        getWorkingDirectory: () => directory,
      },
      onCommandStarted: () => {
        onStarted();
      },
    });

    const running = executeShellCommand(adapter, "ses_stop_test", "sleep 300", "!sleep 300", {
      limitMs: 10_000,
    });
    await commandStarted;
    expect(testCommands.get("ses_stop_test")).toBeDefined();

    testCommands.get("ses_stop_test")?.stop();
    const outcome = await running;
    expect(outcome.result?.status).toBe(SHELL_COMMAND_REPORT_TEXT.stopped);
    expect(testCommands.get("ses_stop_test")).toBeUndefined();
  });

  test("stopAllCommands kills all running commands at shutdown", async () => {
    const { promise: started1, resolve: onStarted1 } = Promise.withResolvers<void>();
    const { promise: started2, resolve: onStarted2 } = Promise.withResolvers<void>();
    const _startCount = 0;
    const adapter1 = makeAdapter({
      session: {
        ...makeSessionState({ sessionId: "ses_all_1" }),
        getWorkingDirectory: () => directory,
      },
      onCommandStarted: () => {
        onStarted1();
      },
    });
    const adapter2 = makeAdapter({
      session: {
        ...makeSessionState({ sessionId: "ses_all_2" }),
        getWorkingDirectory: () => directory,
      },
      onCommandStarted: () => {
        onStarted2();
      },
    });

    const running1 = executeShellCommand(adapter1, "ses_all_1", "sleep 300", "!sleep 300", {
      limitMs: 10_000,
    });
    const running2 = executeShellCommand(adapter2, "ses_all_2", "sleep 300", "!sleep 300", {
      limitMs: 10_000,
    });
    await Promise.all([started1, started2]);

    await stopAllCommands();
    const [o1, o2] = await Promise.all([running1, running2]);
    expect(o1.result?.status).toBe(SHELL_COMMAND_REPORT_TEXT.stopped);
    expect(o2.result?.status).toBe(SHELL_COMMAND_REPORT_TEXT.stopped);
  });

  test("child process does not survive after stop", async () => {
    const pidFile = join(directory, "child.pid");
    const { promise: commandStarted, resolve: onStarted } = Promise.withResolvers<void>();
    const adapter = makeAdapter({
      session: {
        ...makeSessionState({ sessionId: "ses_child_cleanup" }),
        getWorkingDirectory: () => directory,
      },
      onCommandStarted: () => {
        onStarted();
      },
    });

    const running = executeShellCommand(
      adapter,
      "ses_child_cleanup",
      `sh -c 'echo $$ > ${JSON.stringify(pidFile)}; sleep 300'`,
      "!sh -c 'sleep 300'",
      { limitMs: 10_000 }
    );
    await commandStarted;

    const childPid = await readChildPid(pidFile);

    testCommands.get("ses_child_cleanup")?.stop();
    await running;

    await awaitProcessExit(childPid);
  });

  test("onCommandStarted and onReport callbacks fire", async () => {
    const started: string[] = [];
    const reports: { sessionId: string; report: string; messageId: string }[] = [];

    const adapter = makeAdapter({
      session: {
        ...makeSessionState({ sessionId: "ses_callbacks" }),
        getWorkingDirectory: () => directory,
      },
      onCommandStarted: (sessionId, claim) => {
        started.push(`${sessionId}:${claim.command}`);
      },
      onReport: (sessionId, report, messageId) => {
        reports.push({ sessionId, report, messageId });
      },
    });

    await executeShellCommand(
      adapter,
      "ses_callbacks",
      "printf callback_test",
      "!printf callback_test",
      { messageId: "msg_123" }
    );

    expect(started).toEqual(["ses_callbacks:printf callback_test"]);
    expect(reports).toHaveLength(1);
    expect(reports[0].sessionId).toBe("ses_callbacks");
    expect(reports[0].messageId).toBe("msg_123");
    expect(reports[0].report).toContain("callback_test");
  });

  test("shellCommandFrom detects ! commands", () => {
    expect(shellCommandFrom("!ls")).toBe("ls");
    expect(shellCommandFrom("!!echo hi")).toBe("!echo hi");
    expect(shellCommandFrom("ls")).toBeUndefined();
    expect(shellCommandFrom("")).toBeUndefined();
    expect(shellCommandFrom("!")).toBeUndefined();
    expect(shellCommandFrom("!   ")).toBeUndefined();
  });
});
