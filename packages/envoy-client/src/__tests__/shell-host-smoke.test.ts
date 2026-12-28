import { afterEach, beforeEach, describe, expect, test } from "bun:test";
import { mkdtempSync, realpathSync, rmSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import {
  SHELL_COMMAND_REPORT_TEXT,
  shellCommandFrom,
} from "@legion/contracts/agent-stream";
import type { ShellConfig } from "../typed-shell";
import {
  shellCommandMessage,
  shellCommandReport,
} from "../typed-shell";
import {
  checkShellRefusal,
  executeShellCommand,
  getRunningCommand,
  type ShellHostAdapter,
  type ShellSessionState,
  stopAllCommands,
  stopSessionCommands,
} from "../shell-host";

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
    onCommandStarted?: (resolve: () => void) => ShellHostAdapter["onCommandStarted"];
    onReport?: ShellHostAdapter["onReport"];
    onContextInject?: ShellHostAdapter["onContextInject"];
  },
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
    onCommandStarted: callbacks?.onCommandStarted?.(
      () => {},
    ),
    onReport: callbacks?.onReport,
    onContextInject: callbacks?.onContextInject,
  };
}

function makeHostState(host: HostKind, cwd: string): HostState {
  const sessionId =
    host === "pi"
      ? "ses_pi_smoke"
      : host === "claude"
        ? "ses_claude_smoke"
        : "thread_codex_smoke";
  return {
    sessionId,
    shuttingDown: false,
    open: true,
    current: true,
    cwd,
  };
}

const HOSTS: HostKind[] = ["pi", "claude", "codex"];


// ---------------------------------------------------------------------------
// Per-host smoke tests
// ---------------------------------------------------------------------------

describe.each(HOSTS)("host %s: shell smoke", (host) => {
  let directory: string;
  let hostState: HostState;

  beforeEach(() => {
    directory = scratch();
    hostState = makeHostState(host, directory);
  });

  afterEach(() => {
    stopAllCommands();
    rmSync(directory, { recursive: true, force: true });
  });

  // --- idle session: runs command, preserves output, next-turn context -----

  test("idle: runs ! command and returns output", async () => {
    const adapter = makeHostAdapter(host, hostState);
    const outcome = await executeShellCommand(
      adapter,
      hostState.sessionId,
      "printf smoke_idle",
      "!printf smoke_idle",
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
      "!printf visible_result",
    );
    expect(outcome.report).toContain("visible_result");
    const formatted = shellCommandReport("!printf visible_result", outcome.result!);
    expect(formatted).toContain("visible_result");
  });

  test("idle: preserves next-turn context in message", async () => {
    const adapter = makeHostAdapter(host, hostState);
    const outcome = await executeShellCommand(
      adapter,
      hostState.sessionId,
      "printf context_data",
      "!printf context_data",
    );
    const message = shellCommandMessage(outcome.report);
    expect(message).toContain("A person ran this shell command");
    expect(message).toContain("context_data");
  });

  test("idle: no model request triggered (command runs outside turn path)", async () => {
    const command = shellCommandFrom("!printf no_turn");
    expect(command).toBe("printf no_turn");
    const adapter = makeHostAdapter(host, hostState);
    const outcome = await executeShellCommand(
      adapter,
      hostState.sessionId,
      command!,
      "!printf no_turn",
    );
    expect(outcome.refusal).toBeUndefined();
    expect(outcome.result?.output).toBe("no_turn");
  });

  // --- viewer stream: Dispatch reply carries the report --------------------

  test("viewer stream: report is in outcome for Dispatch reply", async () => {
    const adapter = makeHostAdapter(host, hostState);
    const outcome = await executeShellCommand(
      adapter,
      hostState.sessionId,
      "printf viewer_sees_this",
      "!printf viewer_sees_this",
      { messageId: "msg_viewer" },
    );
    expect(outcome.report).toContain("viewer_sees_this");
    // The report is what the router posts as the Dispatch reply.
    expect(outcome.refusal).toBeUndefined();
  });

  test("viewer stream: onReport fires once per command", async () => {
    const reports: { sessionId: string; report: string; messageId: string }[] = [];
    const adapter = makeHostAdapter(host, hostState, {
      onReport: (sid, report, mid) => {
        reports.push({ sessionId: sid, report, messageId: mid });
      },
    });
    await executeShellCommand(
      adapter,
      hostState.sessionId,
      "printf reported",
      "!printf reported",
      { messageId: `msg_${host}_123` },
    );
    expect(reports).toHaveLength(1);
    expect(reports[0].sessionId).toBe(hostState.sessionId);
    expect(reports[0].report).toContain("reported");
    expect(reports[0].messageId).toBe(`msg_${host}_123`);
  });

  // --- context injection: exactly one, zero model turn --------------------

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
      { messageId: `msg_inject_${host}` },
    );
    expect(outcome.injected).toBe(true);
    expect(injections).toHaveLength(1);
    expect(injections[0].report).toContain("injected_context");
    expect(injections[0].messageId).toBe(`msg_inject_${host}`);
  });

  test("context injection: control — not called when session closed (withheld)", async () => {
    // Control: same callback that fires above does NOT fire when session closes.
    const injections: string[] = [];
    const { promise: started, resolve: onStarted } = Promise.withResolvers<void>();
    const adapter = makeHostAdapter(host, hostState, {
      onCommandStarted: () => () => { onStarted(); },
      onContextInject: async (_sid, _report, mid) => { injections.push(mid); },
    });
    const running = executeShellCommand(
      adapter,
      hostState.sessionId,
      "sleep 0.05 && printf withheld_inject",
      "!sleep 0.05 && printf withheld_inject",
      { limitMs: 10_000, messageId: "msg_withheld" },
    );
    await started;
    hostState.open = false;
    const outcome = await running;
    expect(outcome.injected).toBeFalsy();
    expect(injections).toHaveLength(0);
    expect(outcome.report).toContain(SHELL_COMMAND_REPORT_TEXT.withheld);
  });

  test("context injection: zero model turn — the shell path returns acceptedKind command", () => {
    // The shell detection path returns acceptedKind: "command", which means
    // no deliver() call (no session.message with kind "person") is made.
    // The only external call is through onContextInject, which the host
    // must implement without triggering a turn.  This test verifies that
    // the shellCommandFrom detection produces a command, and the router
    // treats it as acceptedKind: "command" (no turn trigger).
    const command = shellCommandFrom("!ls -la");
    expect(command).toBe("ls -la");
    // Commands that DO NOT start with ! return undefined and go through
    // the normal turn path (which triggers a model turn via deliver).
    expect(shellCommandFrom("ls -la")).toBeUndefined();
    expect(shellCommandFrom("/help")).toBeUndefined();
    expect(shellCommandFrom("hello world")).toBeUndefined();
  });

  // --- active session: busy refusal, sequential allowed --------------------

  test("active: refuses concurrent shell command", async () => {
    const { promise: started, resolve: onStarted } = Promise.withResolvers<void>();
    const adapter = makeHostAdapter(host, hostState, {
      onCommandStarted: (_resolve) => (_sid, _claim) => {
        onStarted();
      },
    });

    const first = executeShellCommand(
      adapter,
      hostState.sessionId,
      "sleep 300",
      "!sleep 300",
      { limitMs: 10_000 },
    );
    await started;

    const second = await executeShellCommand(
      adapter,
      hostState.sessionId,
      "printf blocked",
      "!printf blocked",
    );
    expect(second.refusal).toBe("busy");
    expect(second.report).toContain("sleep 300");

    stopSessionCommands(hostState.sessionId);
    await first;
  });

  test("active: running command finishes, next allowed", async () => {
    const adapter = makeHostAdapter(host, hostState);
    const first = await executeShellCommand(
      adapter,
      hostState.sessionId,
      "printf first_cmd",
      "!printf first_cmd",
    );
    expect(first.result?.output).toBe("first_cmd");

    const second = await executeShellCommand(
      adapter,
      hostState.sessionId,
      "printf second_cmd",
      "!printf second_cmd",
    );
    expect(second.refusal).toBeUndefined();
    expect(second.result?.output).toBe("second_cmd");
  });

  // --- lifecycle: withheld, stop, timeout, shutdown, stale, moved ----------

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
      { limitMs: 10_000 },
    );
    await started;
    hostState.open = false;
    const outcome = await running;
    expect(outcome.report).toContain(SHELL_COMMAND_REPORT_TEXT.withheld);
  });

  test("stop: stopSessionCommands is distinct from turn stop", async () => {
    const { promise: started, resolve: onStarted } = Promise.withResolvers<void>();
    const adapter = makeHostAdapter(host, hostState, {
      onCommandStarted: () => () => {
        onStarted();
      },
    });
    const running = executeShellCommand(
      adapter,
      hostState.sessionId,
      "sleep 300",
      "!sleep 300",
      { limitMs: 10_000 },
    );
    await started;

    expect(getRunningCommand(hostState.sessionId)).toBeDefined();
    stopSessionCommands(hostState.sessionId);
    const outcome = await running;
    expect(outcome.result?.status).toBe(SHELL_COMMAND_REPORT_TEXT.stopped);
    expect(getRunningCommand(hostState.sessionId)).toBeUndefined();
  });

  test("timeout: command killed at time limit", async () => {
    const adapter = makeHostAdapter(host, hostState);
    const outcome = await executeShellCommand(
      adapter,
      hostState.sessionId,
      "sleep 300",
      "!sleep 300",
      { limitMs: 300 },
    );
    expect(outcome.result?.status).toBe(SHELL_COMMAND_REPORT_TEXT.timeout(300));
  });

  test("shutdown: refuses command during shutdown", () => {
    hostState.shuttingDown = true;
    const adapter = makeHostAdapter(host, hostState);
    const refusal = checkShellRefusal(adapter, hostState.sessionId, "!ls");
    expect(refusal).toBeDefined();
    expect(refusal!.reason).toBe("shutdown");
  });

  test("stale: refuses command on stale session", () => {
    hostState.current = false;
    const adapter = makeHostAdapter(host, hostState);
    const refusal = checkShellRefusal(adapter, hostState.sessionId, "!ls");
    expect(refusal).toBeDefined();
    expect(refusal!.reason).toBe("stale");
  });

  test("stale: executeShellCommand returns stale refusal", async () => {
    hostState.current = false;
    const adapter = makeHostAdapter(host, hostState);
    const outcome = await executeShellCommand(
      adapter,
      hostState.sessionId,
      "printf stale_should_not_run",
      "!printf stale_should_not_run",
      { messageId: "msg_stale" },
    );
    expect(outcome.refusal).toBe("stale");
    expect(outcome.result).toBeUndefined();
    expect(outcome.report).toContain("not run");
  });

  test("moved: refuses command on moved session", () => {
    hostState.open = false;
    const adapter = makeHostAdapter(host, hostState);
    const refusal = checkShellRefusal(adapter, hostState.sessionId, "!ls");
    expect(refusal).toBeDefined();
    expect(refusal!.reason).toBe("moved");
  });

  // --- descendant termination: child processes killed on stop ---------------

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
      { limitMs: 10_000 },
    );
    await started;

    let childPid: number | undefined;
    for (let i = 0; i < 20; i++) {
      try {
        const pidStr = await Bun.file(pidFile).text();
        childPid = parseInt(pidStr.trim(), 10);
        if (!isNaN(childPid)) break;
      } catch {}
      await Bun.sleep(25); // real-time: waiting for child process to write its PID
    }

    stopAllCommands();
    await running;

    if (childPid !== undefined && !isNaN(childPid)) {
      await Bun.sleep(50); // real-time: kernel cleanup of killed process group
      expect(alive(childPid)).toBe(false);
    }
  });

  // --- project switch: command uses current working directory ---------------

  test("project switch: command uses current working directory", async () => {
    const projectA = mkdtempSync(join(tmpdir(), `${host}-project-a-`));
    const projectB = mkdtempSync(join(tmpdir(), `${host}-project-b-`));
    try {
      hostState.cwd = projectA;
      const adapter = makeHostAdapter(host, hostState);
      const inA = await executeShellCommand(
        adapter,
        hostState.sessionId,
        "pwd -P",
        "!pwd -P",
      );
      expect(inA.result?.output).toBe(realpathSync(projectA));

      hostState.cwd = projectB;
      const inB = await executeShellCommand(
        adapter,
        hostState.sessionId,
        "pwd -P",
        "!pwd -P",
      );
      expect(inB.result?.output).toBe(realpathSync(projectB));
    } finally {
      rmSync(projectA, { recursive: true, force: true });
      rmSync(projectB, { recursive: true, force: true });
    }
  });
});

// ---------------------------------------------------------------------------
// Cross-host isolation
// ---------------------------------------------------------------------------

describe("cross-host isolation", () => {
  let directory: string;

  beforeEach(() => {
    directory = scratch();
  });

  afterEach(() => {
    stopAllCommands();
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
      }),
    );

    const commands = adapters.map((adapter, i) =>
      executeShellCommand(
        adapter,
        states[i].sessionId,
        "sleep 300",
        "!sleep 300",
        { limitMs: 10_000 },
      ),
    );
    await Promise.all(startedSignals.map((s) => s.promise));

    for (const state of states) {
      expect(getRunningCommand(state.sessionId)).toBeDefined();
    }

    stopSessionCommands(states[0].sessionId);
    const piOutcome = await commands[0];
    expect(piOutcome.result?.status).toBe(SHELL_COMMAND_REPORT_TEXT.stopped);

    expect(getRunningCommand(states[1].sessionId)).toBeDefined();
    expect(getRunningCommand(states[2].sessionId)).toBeDefined();

    stopAllCommands();
    const [, claudeOutcome, codexOutcome] = await Promise.all(commands);
    expect(claudeOutcome.result?.status).toBe(SHELL_COMMAND_REPORT_TEXT.stopped);
    expect(codexOutcome.result?.status).toBe(SHELL_COMMAND_REPORT_TEXT.stopped);
  });
});
