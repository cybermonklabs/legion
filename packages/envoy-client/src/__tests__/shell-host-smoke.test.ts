import { afterEach, beforeEach, describe, expect, test } from "bun:test";
import { mkdtempSync, realpathSync, rmSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { SHELL_COMMAND_REPORT_TEXT, shellCommandFrom } from "@legion/contracts/agent-stream";
import { until } from "@legion/test-fixtures/wait";
import {
  checkShellRefusal,
  createCommandScope,
  type RunningShellCommand,
  type ShellHostAdapter,
  type ShellSessionState,
} from "../shell-host";
import type { ShellConfig } from "../typed-shell";
import { shellCommandMessage, shellCommandReport } from "../typed-shell";

const testCommands = new Map<string, RunningShellCommand>();
const { executeCommand: executeShellCommand, stopAll: stopAllCommands } =
  createCommandScope(testCommands);

function scratch(): string {
  return mkdtempSync(join(tmpdir(), "shell-smoke-"));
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

const defaultShellConfig: ShellConfig = {
  shell: "/bin/sh",
  env: { ...process.env } as Record<string, string | undefined>,
};

type HostKind = "pi" | "claude" | "codex";

interface HostState {
  sessionId: string;
  shuttingDown: boolean;
  open: boolean;
  current: boolean;
  cwd: string;
}

function makeHostAdapter(
  _host: HostKind,
  hostState: HostState,
  callbacks?: {
    beforeExecute?: ShellHostAdapter["beforeExecute"];
    onCommandStarted?: (resolve: () => void) => ShellHostAdapter["onCommandStarted"];
    onReport?: ShellHostAdapter["onReport"];
    onContextInject?: ShellHostAdapter["onContextInject"];
  }
): ShellHostAdapter {
  const session: ShellSessionState = {
    sessionId: hostState.sessionId,
    isShuttingDown: () => hostState.shuttingDown,
    isSessionOpen: () => hostState.open,
    isSessionCurrent: () => hostState.current,
    getWorkingDirectory: () => hostState.cwd,
  };
  return {
    session,
    shellConfig: () => defaultShellConfig,
    beforeExecute: callbacks?.beforeExecute,
    onCommandStarted: callbacks?.onCommandStarted?.(() => {}),
    onReport: callbacks?.onReport,
    onContextInject: callbacks?.onContextInject,
  };
}

function makeHostState(host: HostKind, cwd: string): HostState {
  const sessionId =
    host === "pi" ? "ses_pi_smoke" : host === "claude" ? "ses_claude_smoke" : "thread_codex_smoke";
  return {
    sessionId,
    shuttingDown: false,
    open: true,
    current: true,
    cwd,
  };
}

const HOSTS: HostKind[] = ["pi", "claude", "codex"];

describe.each(HOSTS)("host %s: shell smoke", (host) => {
  let directory: string;
  let hostState: HostState;

  beforeEach(() => {
    directory = scratch();
    hostState = makeHostState(host, directory);
  });

  afterEach(async () => {
    await stopAllCommands();
    rmSync(directory, { recursive: true, force: true });
  });

  test("idle: runs ! command and returns output", async () => {
    const adapter = makeHostAdapter(host, hostState);
    const outcome = await executeShellCommand(
      adapter,
      hostState.sessionId,
      "printf smoke_idle",
      "!printf smoke_idle"
    );
    expect(outcome.refusal).toBeUndefined();
    expect(outcome.result?.output).toBe("smoke_idle");
  });

  test("idle: preserves visible result in report", async () => {
    const adapter = makeHostAdapter(host, hostState);
    const outcome = await executeShellCommand(
      adapter,
      hostState.sessionId,
      "printf visible_result",
      "!printf visible_result"
    );
    expect(outcome.report).toContain("visible_result");
    expect(outcome.result).toBeDefined();
    if (outcome.result === undefined) throw new Error("expected result");
    const formatted = shellCommandReport("!printf visible_result", outcome.result);
    expect(formatted).toContain("visible_result");
  });

  test("idle: preserves next-turn context in message", async () => {
    const adapter = makeHostAdapter(host, hostState);
    const outcome = await executeShellCommand(
      adapter,
      hostState.sessionId,
      "printf context_data",
      "!printf context_data"
    );
    const message = shellCommandMessage(outcome.report);
    expect(message).toContain("A person ran this shell command");
    expect(message).toContain("context_data");
  });

  test("idle: no model request triggered (command runs outside turn path)", async () => {
    const command = shellCommandFrom("!printf no_turn");
    expect(command).toBeDefined();
    const adapter = makeHostAdapter(host, hostState);
    const outcome = await executeShellCommand(
      adapter,
      hostState.sessionId,
      command ?? "",
      "!printf no_turn"
    );
    expect(outcome.refusal).toBeUndefined();
    expect(outcome.result?.output).toBe("no_turn");
  });

  test("viewer stream: report is in outcome for Dispatch reply", async () => {
    const adapter = makeHostAdapter(host, hostState);
    const outcome = await executeShellCommand(
      adapter,
      hostState.sessionId,
      "printf viewer_sees_this",
      "!printf viewer_sees_this",
      { messageId: "msg_viewer" }
    );
    expect(outcome.report).toContain("viewer_sees_this");
    expect(outcome.refusal).toBeUndefined();
  });

  test("viewer stream: onReport fires once per command", async () => {
    const reports: { sessionId: string; report: string; messageId: string }[] = [];
    const adapter = makeHostAdapter(host, hostState, {
      onReport: (sid, report, mid) => {
        reports.push({ sessionId: sid, report, messageId: mid });
      },
    });
    await executeShellCommand(adapter, hostState.sessionId, "printf reported", "!printf reported", {
      messageId: `msg_${host}_123`,
    });
    expect(reports).toHaveLength(1);
    expect(reports[0].sessionId).toBe(hostState.sessionId);
    expect(reports[0].report).toContain("reported");
    expect(reports[0].messageId).toBe(`msg_${host}_123`);
  });

  test("context injection: onContextInject fires exactly once when session is open", async () => {
    const injections: { sessionId: string; report: string; messageId: string }[] = [];
    const adapter = makeHostAdapter(host, hostState, {
      onContextInject: async (sid, report, mid) => {
        injections.push({ sessionId: sid, report, messageId: mid });
      },
    });
    const outcome = await executeShellCommand(
      adapter,
      hostState.sessionId,
      "printf injected_context",
      "!printf injected_context",
      { messageId: `msg_inject_${host}` }
    );
    expect(await outcome.contextDelivered).toBe(true);
    expect(injections).toHaveLength(1);
    expect(injections[0].report).toContain("injected_context");
    expect(injections[0].messageId).toBe(`msg_inject_${host}`);
  });

  test("context injection: control — not called when session closed (withheld)", async () => {
    const injections: string[] = [];
    const { promise: started, resolve: onStarted } = Promise.withResolvers<void>();
    const adapter = makeHostAdapter(host, hostState, {
      onCommandStarted: () => () => {
        onStarted();
      },
      onContextInject: async (_sid, _report, mid) => {
        injections.push(mid);
      },
    });
    const running = executeShellCommand(
      adapter,
      hostState.sessionId,
      "sleep 0.05 && printf withheld_inject",
      "!sleep 0.05 && printf withheld_inject",
      { limitMs: 10_000, messageId: "msg_withheld" }
    );
    await started;
    hostState.open = false;
    const outcome = await running;
    expect(await outcome.contextDelivered).toBeFalsy();
    expect(injections).toHaveLength(0);
    expect(outcome.report).toContain(SHELL_COMMAND_REPORT_TEXT.withheld);
  });

  test("context injection: zero model turn — the shell path returns acceptedKind command", () => {
    const command = shellCommandFrom("!ls -la");
    expect(command).toBe("ls -la");
    expect(shellCommandFrom("ls -la")).toBeUndefined();
    expect(shellCommandFrom("/help")).toBeUndefined();
    expect(shellCommandFrom("hello world")).toBeUndefined();
  });

  test("active: refuses concurrent shell command", async () => {
    const { promise: started, resolve: onStarted } = Promise.withResolvers<void>();
    const adapter = makeHostAdapter(host, hostState, {
      onCommandStarted: (_resolve) => (_sid, _claim) => {
        onStarted();
      },
    });

    const first = executeShellCommand(adapter, hostState.sessionId, "sleep 300", "!sleep 300", {
      limitMs: 10_000,
    });
    await started;

    const second = await executeShellCommand(
      adapter,
      hostState.sessionId,
      "printf blocked",
      "!printf blocked"
    );
    expect(second.refusal).toBe("busy");
    expect(second.report).toContain("sleep 300");

    testCommands.get(hostState.sessionId)?.stop();
    await first;
  });

  test("active: running command finishes, next allowed", async () => {
    const adapter = makeHostAdapter(host, hostState);
    const first = await executeShellCommand(
      adapter,
      hostState.sessionId,
      "printf first_cmd",
      "!printf first_cmd"
    );
    expect(first.result?.output).toBe("first_cmd");

    const second = await executeShellCommand(
      adapter,
      hostState.sessionId,
      "printf second_cmd",
      "!printf second_cmd"
    );
    expect(second.refusal).toBeUndefined();
    expect(second.result?.output).toBe("second_cmd");
  });

  test("withheld: output withheld when session closes during command", async () => {
    const { promise: started, resolve: onStarted } = Promise.withResolvers<void>();
    const adapter = makeHostAdapter(host, hostState, {
      onCommandStarted: () => () => {
        onStarted();
      },
    });
    const running = executeShellCommand(
      adapter,
      hostState.sessionId,
      "sleep 0.05 && printf withheld",
      "!sleep 0.05 && printf withheld",
      { limitMs: 10_000 }
    );
    await started;
    hostState.open = false;
    const outcome = await running;
    expect(outcome.report).toContain(SHELL_COMMAND_REPORT_TEXT.withheld);
  });

  test("stop: stopping the command is distinct from turn stop", async () => {
    const { promise: started, resolve: onStarted } = Promise.withResolvers<void>();
    const adapter = makeHostAdapter(host, hostState, {
      onCommandStarted: () => () => {
        onStarted();
      },
    });
    const running = executeShellCommand(adapter, hostState.sessionId, "sleep 300", "!sleep 300", {
      limitMs: 10_000,
    });
    await started;

    expect(testCommands.get(hostState.sessionId)).toBeDefined();
    testCommands.get(hostState.sessionId)?.stop();
    const outcome = await running;
    expect(outcome.result?.status).toBe(SHELL_COMMAND_REPORT_TEXT.stopped);
    expect(testCommands.get(hostState.sessionId)).toBeUndefined();
  });

  test("timeout: command killed at time limit", async () => {
    const adapter = makeHostAdapter(host, hostState);
    const outcome = await executeShellCommand(
      adapter,
      hostState.sessionId,
      "sleep 300",
      "!sleep 300",
      { limitMs: 300 }
    );
    expect(outcome.result?.status).toBe(SHELL_COMMAND_REPORT_TEXT.timeout(300));
  });

  test("shutdown: refuses command during shutdown", () => {
    hostState.shuttingDown = true;
    const adapter = makeHostAdapter(host, hostState);
    const refusal = checkShellRefusal(adapter, hostState.sessionId, "!ls", testCommands);
    expect(refusal).toBeDefined();
    expect(refusal?.reason).toBe("shutdown");
  });

  test("stale: refuses command on stale session", () => {
    hostState.current = false;
    const adapter = makeHostAdapter(host, hostState);
    const refusal = checkShellRefusal(adapter, hostState.sessionId, "!ls", testCommands);
    expect(refusal).toBeDefined();
    expect(refusal?.reason).toBe("stale");
  });

  test("stale: executeShellCommand returns stale refusal", async () => {
    hostState.current = false;
    const adapter = makeHostAdapter(host, hostState);
    const outcome = await executeShellCommand(
      adapter,
      hostState.sessionId,
      "printf stale_should_not_run",
      "!printf stale_should_not_run",
      { messageId: "msg_stale" }
    );
    expect(outcome.refusal).toBe("stale");
    expect(outcome.result).toBeUndefined();
    expect(outcome.report).toContain("not run");
  });

  test("moved: refuses command on moved session", () => {
    hostState.open = false;
    const adapter = makeHostAdapter(host, hostState);
    const refusal = checkShellRefusal(adapter, hostState.sessionId, "!ls", testCommands);
    expect(refusal).toBeDefined();
    expect(refusal?.reason).toBe("moved");
  });

  test("descendant termination: descendants killed at shutdown", async () => {
    const pidFile = join(directory, `child-${host}.pid`);
    const { promise: started, resolve: onStarted } = Promise.withResolvers<void>();
    const adapter = makeHostAdapter(host, hostState, {
      onCommandStarted: () => () => {
        onStarted();
      },
    });

    const running = executeShellCommand(
      adapter,
      hostState.sessionId,
      `sh -c 'echo $$ > ${JSON.stringify(pidFile)}; sleep 300'`,
      "!sh -c 'sleep 300'",
      { limitMs: 10_000 }
    );
    await started;

    const childPid = await readChildPid(pidFile);

    await stopAllCommands();
    await running;

    await awaitProcessExit(childPid);
  });

  test("project switch: command uses current working directory", async () => {
    const projectA = mkdtempSync(join(tmpdir(), `${host}-project-a-`));
    const projectB = mkdtempSync(join(tmpdir(), `${host}-project-b-`));
    try {
      hostState.cwd = projectA;
      const adapter = makeHostAdapter(host, hostState);
      const inA = await executeShellCommand(adapter, hostState.sessionId, "pwd -P", "!pwd -P");
      expect(inA.result?.output).toBe(realpathSync(projectA));

      hostState.cwd = projectB;
      const inB = await executeShellCommand(adapter, hostState.sessionId, "pwd -P", "!pwd -P");
      expect(inB.result?.output).toBe(realpathSync(projectB));
    } finally {
      rmSync(projectA, { recursive: true, force: true });
      rmSync(projectB, { recursive: true, force: true });
    }
  });
});

describe("cross-host isolation", () => {
  let directory: string;

  beforeEach(() => {
    directory = scratch();
  });

  afterEach(async () => {
    await stopAllCommands();
    rmSync(directory, { recursive: true, force: true });
  });

  test("commands on different hosts run independently", async () => {
    const states = HOSTS.map((host) => makeHostState(host, directory));
    const startedSignals = states.map(() => Promise.withResolvers<void>());
    const adapters = states.map((state, i) =>
      makeHostAdapter(HOSTS[i], state, {
        onCommandStarted: () => () => {
          startedSignals[i].resolve();
        },
      })
    );

    const commands = adapters.map((adapter, i) =>
      executeShellCommand(adapter, states[i].sessionId, "sleep 300", "!sleep 300", {
        limitMs: 10_000,
      })
    );
    await Promise.all(startedSignals.map((s) => s.promise));

    for (const state of states) {
      expect(testCommands.get(state.sessionId)).toBeDefined();
    }

    testCommands.get(states[0].sessionId)?.stop();
    const piOutcome = await commands[0];
    expect(piOutcome.result?.status).toBe(SHELL_COMMAND_REPORT_TEXT.stopped);

    expect(testCommands.get(states[1].sessionId)).toBeDefined();
    expect(testCommands.get(states[2].sessionId)).toBeDefined();

    await stopAllCommands();
    const [, claudeOutcome, codexOutcome] = await Promise.all(commands);
    expect(claudeOutcome.result?.status).toBe(SHELL_COMMAND_REPORT_TEXT.stopped);
    expect(codexOutcome.result?.status).toBe(SHELL_COMMAND_REPORT_TEXT.stopped);
  });
});

describe("shared runner integration: beforeExecute and stopStart", () => {
  let directory: string;

  beforeEach(() => {
    directory = scratch();
  });

  afterEach(async () => {
    await stopAllCommands();
    rmSync(directory, { recursive: true, force: true });
  });

  test("beforeExecute hook fires before the command runs", async () => {
    const events: string[] = [];
    const state = makeHostState("pi", directory);
    const adapter = makeHostAdapter("pi", state, {
      beforeExecute: async () => {
        events.push("beforeExecute");
      },
      onCommandStarted: (resolve) => (_sid, _claim) => {
        events.push("started");
        resolve();
      },
    });

    const outcome = await executeShellCommand(adapter, state.sessionId, "true", "!true", {
      limitMs: 10_000,
    });

    expect(outcome.started).toBe(true);
    expect(events[0]).toBe("beforeExecute");
    expect(events[1]).toBe("started");
  });

  test("stopStart called during beforeExecute prevents command execution", async () => {
    const state = makeHostState("pi", directory);
    const adapter = makeHostAdapter("pi", state, {
      beforeExecute: async (sessionId) => {
        const running = testCommands.get(sessionId);
        if (!running) throw new Error("command missing before execution");
        running.stopStart();
      },
    });

    const outcome = await executeShellCommand(
      adapter,
      state.sessionId,
      "echo should_not_run",
      "!echo should_not_run",
      { limitMs: 10_000 }
    );

    expect(outcome.started).toBe(false);
    expect(outcome.refusal).toBe("stopped");
    expect(outcome.report).toContain("stopped before the command started");
  });

  test("scope.getRunning returns the running command claim", async () => {
    const state = makeHostState("pi", directory);
    const scope = createCommandScope(testCommands);
    const startedSignal = Promise.withResolvers<void>();
    const adapter = makeHostAdapter("pi", state, {
      onCommandStarted: () => () => {
        startedSignal.resolve();
      },
    });

    const command = scope.executeCommand(adapter, state.sessionId, "sleep 300", "!sleep 300", {
      limitMs: 10_000,
    });
    await startedSignal.promise;

    const running = scope.getRunning(state.sessionId);
    if (!running) throw new Error("command missing after start");
    expect(running.command).toBe("sleep 300");
    expect(typeof running.stopStart).toBe("function");

    running.stop();
    const outcome = await command;
    expect(outcome.result?.status).toBe(SHELL_COMMAND_REPORT_TEXT.stopped);
  });

  test("all three hosts use the same executeShellCommand path", async () => {
    const beforeExecuteCalls: string[] = [];
    for (const host of HOSTS) {
      const state = makeHostState(host, directory);
      const adapter = makeHostAdapter(host, state, {
        beforeExecute: async () => {
          beforeExecuteCalls.push(host);
        },
      });

      const outcome = await executeShellCommand(adapter, state.sessionId, "true", "!true", {
        limitMs: 10_000,
      });

      expect(outcome.started).toBe(true);
    }
    expect(beforeExecuteCalls).toEqual(["pi", "claude", "codex"]);
  });
});

describe("scope isolation: two scopes, same session id", () => {
  let directory: string;

  beforeEach(() => {
    directory = scratch();
  });

  afterEach(async () => {
    await stopAllCommands();
    rmSync(directory, { recursive: true, force: true });
  });

  test("busy refusal in scope B does not let B.stopAll stop scope A's command", async () => {
    const sessionId = "ses_shared";
    const scopeA = createCommandScope(testCommands);
    const scopeB = createCommandScope(testCommands);

    const stateA: HostState = {
      sessionId,
      shuttingDown: false,
      open: true,
      current: true,
      cwd: directory,
    };
    const startedA = Promise.withResolvers<void>();
    const adapterA = makeHostAdapter("pi", stateA, {
      onCommandStarted: (resolve) => () => {
        startedA.resolve();
        resolve();
      },
    });

    const commandA = scopeA.executeCommand(adapterA, sessionId, "sleep 300", "!sleep 300", {
      limitMs: 30_000,
    });
    await startedA.promise;

    expect(scopeA.getRunning(sessionId)).toBeDefined();
    expect(scopeB.getRunning(sessionId)).toBeUndefined();

    const stateB: HostState = {
      sessionId,
      shuttingDown: false,
      open: true,
      current: true,
      cwd: directory,
    };
    const adapterB = makeHostAdapter("pi", stateB);
    const outcomeB = await scopeB.executeCommand(
      adapterB,
      sessionId,
      "echo unreachable",
      "!echo unreachable",
      { limitMs: 10_000 }
    );

    expect(outcomeB.refusal).toBe("busy");
    expect(outcomeB.started).toBe(false);
    expect(scopeB.getRunning(sessionId)).toBeUndefined();

    await scopeB.stopAll();
    expect(testCommands.get(sessionId)).toBeDefined();
    expect(scopeA.getRunning(sessionId)).toBeDefined();

    scopeA.getRunning(sessionId)?.stop();
    const outcomeA = await commandA;
    expect(outcomeA.result?.status).toBe(SHELL_COMMAND_REPORT_TEXT.stopped);
    expect(testCommands.get(sessionId)).toBeUndefined();
  });

  test("busy refusal during beforeExecute gate does not adopt foreign claim", async () => {
    const sessionId = "ses_gated";
    const scopeA = createCommandScope(testCommands);
    const scopeB = createCommandScope(testCommands);

    const gateA = Promise.withResolvers<void>();
    const stateA: HostState = {
      sessionId,
      shuttingDown: false,
      open: true,
      current: true,
      cwd: directory,
    };
    const adapterA = makeHostAdapter("pi", stateA, {
      beforeExecute: async () => {
        await gateA.promise;
      },
    });

    const commandA = scopeA.executeCommand(adapterA, sessionId, "echo gated", "!echo gated", {
      limitMs: 10_000,
    });

    expect(scopeA.getRunning(sessionId)).toBeDefined();

    const stateB: HostState = {
      sessionId,
      shuttingDown: false,
      open: true,
      current: true,
      cwd: directory,
    };
    const adapterB = makeHostAdapter("pi", stateB);
    const outcomeB = await scopeB.executeCommand(adapterB, sessionId, "echo b", "!echo b", {
      limitMs: 10_000,
    });

    expect(outcomeB.refusal).toBe("busy");
    expect(scopeB.getRunning(sessionId)).toBeUndefined();

    await scopeB.stopAll();
    expect(scopeA.getRunning(sessionId)).toBeDefined();

    gateA.resolve();
    const outcomeA = await commandA;
    expect(outcomeA.started).toBe(true);
    expect(outcomeA.report).toContain("gated");
  });

  test("relay replacement during beforeExecute refuses with stale", async () => {
    const sessionId = "ses_relay_swap";
    const scope = createCommandScope(testCommands);

    let current = true;
    const state: HostState = {
      sessionId,
      shuttingDown: false,
      open: true,
      current: true,
      cwd: directory,
    };
    const adapter: ShellHostAdapter = {
      session: {
        sessionId,
        isShuttingDown: () => state.shuttingDown,
        isSessionOpen: () => state.open,
        isSessionCurrent: () => current,
        getWorkingDirectory: () => state.cwd,
      },
      shellConfig: () => defaultShellConfig,
      beforeExecute: async () => {
        current = false;
      },
    };

    const outcome = await scope.executeCommand(
      adapter,
      sessionId,
      "echo should_not_run",
      "!echo should_not_run",
      { limitMs: 10_000 }
    );

    expect(outcome.started).toBe(false);
    expect(outcome.refusal).toBe("stale");
    expect(outcome.report).toContain("no longer current");
    expect(testCommands.get(sessionId)).toBeUndefined();
  });
});

describe("onContextInject rejection propagation", () => {
  let directory: string;

  beforeEach(() => {
    directory = scratch();
  });

  afterEach(async () => {
    await stopAllCommands();
    rmSync(directory, { recursive: true, force: true });
  });

  test("async rejection in onContextInject marks delivery as failed", async () => {
    const state = makeHostState("pi", directory);
    const adapter: ShellHostAdapter = {
      session: {
        sessionId: state.sessionId,
        isShuttingDown: () => false,
        isSessionOpen: () => true,
        isSessionCurrent: () => true,
        getWorkingDirectory: () => directory,
      },
      shellConfig: () => defaultShellConfig,
      onContextInject: async () => {
        throw new Error("delivery rejected");
      },
    };

    const outcome = await executeShellCommand(
      adapter,
      state.sessionId,
      "echo injected_check",
      "!echo injected_check",
      { limitMs: 10_000, messageId: "mid_reject" }
    );

    expect(outcome.started).toBe(true);
    expect(await outcome.contextDelivered).toBe(false);
    expect(outcome.report).toContain("injected_check");
  });

  test("successful onContextInject confirms delivery", async () => {
    const state = makeHostState("pi", directory);
    const injectedReports: string[] = [];
    const adapter: ShellHostAdapter = {
      session: {
        sessionId: state.sessionId,
        isShuttingDown: () => false,
        isSessionOpen: () => true,
        isSessionCurrent: () => true,
        getWorkingDirectory: () => directory,
      },
      shellConfig: () => defaultShellConfig,
      onContextInject: async (_sid, report) => {
        injectedReports.push(report);
      },
    };

    const outcome = await executeShellCommand(
      adapter,
      state.sessionId,
      "echo inject_ok",
      "!echo inject_ok",
      { limitMs: 10_000, messageId: "mid_ok" }
    );

    expect(outcome.started).toBe(true);
    expect(await outcome.contextDelivered).toBe(true);
    expect(injectedReports.length).toBe(1);
    expect(injectedReports[0]).toContain("inject_ok");
  });

  test("onContextInject not called when session closed during execution", async () => {
    const state = makeHostState("codex", directory);
    let open = true;
    const injectedCalls: string[] = [];
    const adapter: ShellHostAdapter = {
      session: {
        sessionId: state.sessionId,
        isShuttingDown: () => false,
        isSessionOpen: () => open,
        isSessionCurrent: () => true,
        getWorkingDirectory: () => directory,
      },
      shellConfig: () => defaultShellConfig,
      onCommandStarted: () => {
        open = false;
      },
      onContextInject: async (_sid, report) => {
        injectedCalls.push(report);
      },
    };

    const outcome = await executeShellCommand(
      adapter,
      state.sessionId,
      "echo thread_closed",
      "!echo thread_closed",
      { limitMs: 10_000, messageId: "mid_closed" }
    );

    expect(outcome.started).toBe(true);
    expect(await outcome.contextDelivered).toBe(false);
    expect(injectedCalls.length).toBe(0);
    expect(outcome.report).toContain(SHELL_COMMAND_REPORT_TEXT.withheld);
  });
});

describe("codex thread switch: old thread gets result", () => {
  let directory: string;

  beforeEach(() => {
    directory = scratch();
  });

  afterEach(async () => {
    await stopAllCommands();
    rmSync(directory, { recursive: true, force: true });
  });

  test("thread open during execution delivers result to bound notifier", async () => {
    const threadId = "thread_codex_switch_open";
    const delivered: string[] = [];
    const adapter: ShellHostAdapter = {
      session: {
        sessionId: threadId,
        isShuttingDown: () => false,
        isSessionOpen: () => true,
        isSessionCurrent: () => true,
        getWorkingDirectory: () => directory,
      },
      shellConfig: () => defaultShellConfig,
      onContextInject: async (_sid, report) => {
        delivered.push(report);
      },
    };

    const outcome = await executeShellCommand(
      adapter,
      threadId,
      "echo old_thread_result",
      "!echo old_thread_result",
      { limitMs: 10_000, messageId: "mid_switch_open" }
    );

    expect(outcome.started).toBe(true);
    expect(await outcome.contextDelivered).toBe(true);
    expect(delivered.length).toBe(1);
    expect(delivered[0]).toContain("old_thread_result");
  });

  test("thread closed after command start withholds report", async () => {
    const threadId = "thread_codex_switch_closed";
    let threadOpen = true;
    const delivered: string[] = [];
    const adapter: ShellHostAdapter = {
      session: {
        sessionId: threadId,
        isShuttingDown: () => false,
        isSessionOpen: () => threadOpen,
        isSessionCurrent: () => true,
        getWorkingDirectory: () => directory,
      },
      shellConfig: () => defaultShellConfig,
      onCommandStarted: () => {
        threadOpen = false;
      },
      onContextInject: async (_sid, report) => {
        delivered.push(report);
      },
    };

    const outcome = await executeShellCommand(
      adapter,
      threadId,
      "echo switch_during_run",
      "!echo switch_during_run",
      { limitMs: 10_000, messageId: "mid_switch_closed" }
    );

    expect(outcome.started).toBe(true);
    expect(await outcome.contextDelivered).toBe(false);
    expect(delivered.length).toBe(0);
    expect(outcome.report).toContain(SHELL_COMMAND_REPORT_TEXT.withheld);
  });

  test("shutdown during execution stops new commands but delivers running result", async () => {
    const threadId = "thread_codex_shutdown";
    let shuttingDown = false;
    const delivered: string[] = [];
    const scope = createCommandScope(testCommands);
    const startedSignal = Promise.withResolvers<void>();

    const adapter: ShellHostAdapter = {
      session: {
        sessionId: threadId,
        isShuttingDown: () => shuttingDown,
        isSessionOpen: () => true,
        isSessionCurrent: () => !shuttingDown,
        getWorkingDirectory: () => directory,
      },
      shellConfig: () => defaultShellConfig,
      onCommandStarted: () => {
        startedSignal.resolve();
      },
      onContextInject: async (_sid, report) => {
        delivered.push(report);
      },
    };

    const command = scope.executeCommand(
      adapter,
      threadId,
      "echo shutdown_result",
      "!echo shutdown_result",
      { limitMs: 10_000, messageId: "mid_shutdown" }
    );

    await startedSignal.promise;
    shuttingDown = true;

    const outcome = await command;
    expect(outcome.started).toBe(true);
    expect(await outcome.contextDelivered).toBe(true);
    expect(delivered.length).toBe(1);
    expect(delivered[0]).toContain("shutdown_result");

    const refusal = checkShellRefusal(adapter, threadId, "!echo blocked", testCommands);
    expect(refusal).toBeDefined();
    expect(refusal?.reason).toBe("shutdown");
  });
});
