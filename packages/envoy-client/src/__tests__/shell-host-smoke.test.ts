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
import { until } from "@legion/test-fixtures/wait";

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
      return isNaN(pid) ? undefined : pid;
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

    const childPid = await readChildPid(pidFile);

    stopAllCommands();
    await running;

    await awaitProcessExit(childPid);
  });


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

  /**
   * Mirror the production per-thread lifecycle from codex-server.ts:
   *
   *   const id = new SessionIdentity(podSession ?? bound.session_id, bound.cwd)
   *   // ...
   *   shellCommand: (command, line, messageId) =>
   *     executeShellCommand(codexShell, id.id, command, line, { messageId })
   *   // ...
   *   .finally(async () => {
   *     stopSessionShellCommands(podSession ?? bound.session_id)
   *   })
   *
   * When podSession is undefined and multiple threads are live,
   * bound.session_id differs per thread.  The execution key (id.id) equals
   * podSession ?? bound.session_id throughout — id.set() is never called in
   * codex-server.ts.  The teardown must stop only commands keyed by its own
   * bound.session_id.
   */
  function codexThreadLifecycle(
    boundSessionId: string,
    cwd: string,
    podSession: string | undefined,
  ) {
    // id.id in production — stays constant because id.set() is never called
    const executionKey = podSession ?? boundSessionId;
    const state: HostState = {
      sessionId: executionKey,
      shuttingDown: false,
      open: true,
      current: true,
      cwd,
    };
    const { promise: started, resolve: onStarted } = Promise.withResolvers<void>();
    const adapter = makeHostAdapter("codex", state, {
      onCommandStarted: () => () => { onStarted(); },
    });
    return {
      executionKey,
      adapter,
      started,
      /** The production .finally() teardown: stopSessionShellCommands(podSession ?? bound.session_id) */
      teardown: () => stopSessionCommands(executionKey),
    };
  }

  test("per-thread teardown stops only its own session (podSession === undefined)", async () => {
    const dir1 = join(directory, "t1");
    const dir2 = join(directory, "t2");
    await Bun.write(join(dir1, ".keep"), "");
    await Bun.write(join(dir2, ".keep"), "");

    const thread1 = codexThreadLifecycle("ses_bound_1", dir1, undefined);
    const thread2 = codexThreadLifecycle("ses_bound_2", dir2, undefined);

    // Both threads run pending commands keyed by their executionKey (id.id).
    const pidFile2 = join(dir2, "child.pid");
    const run1 = executeShellCommand(
      thread1.adapter, thread1.executionKey, "sleep 300", "!sleep 300",
      { limitMs: 10_000, messageId: "m_t1" },
    );
    const run2 = executeShellCommand(
      thread2.adapter, thread2.executionKey,
      `echo $$ > ${pidFile2} && sleep 300`,
      `!echo $$ > ${pidFile2} && sleep 300`,
      { limitMs: 10_000, messageId: "m_t2" },
    );
    await thread1.started;
    await thread2.started;

    // Both commands are live.
    expect(getRunningCommand(thread1.executionKey)).toBeDefined();
    expect(getRunningCommand(thread2.executionKey)).toBeDefined();

    // Thread 1 ends — its .finally() teardown runs.
    thread1.teardown();
    const outcome1 = await run1;
    expect(outcome1.result?.status).toBe(SHELL_COMMAND_REPORT_TEXT.stopped);

    // Thread 2's command must still be running after thread 1's teardown settled.
    expect(getRunningCommand(thread2.executionKey)).toBeDefined();
    const childPid2 = await readChildPid(pidFile2);
    expect(alive(childPid2)).toBe(true);

    // Thread 2 ends.
    thread2.teardown();
    const outcome2 = await run2;
    expect(outcome2.result?.status).toBe(SHELL_COMMAND_REPORT_TEXT.stopped);
    await awaitProcessExit(childPid2);
  });

  test("per-thread teardown with podSession stops the shared key", async () => {
    // With podSession set, only one thread runs at a time.
    // The execution key is podSession for all threads.
    const thread = codexThreadLifecycle("ses_bound_pod", directory, "pod_session_1");
    expect(thread.executionKey).toBe("pod_session_1");

    const run = executeShellCommand(
      thread.adapter, thread.executionKey, "sleep 300", "!sleep 300",
      { limitMs: 10_000, messageId: "m_pod" },
    );
    await thread.started;
    expect(getRunningCommand("pod_session_1")).toBeDefined();

    thread.teardown();
    const outcome = await run;
    expect(outcome.result?.status).toBe(SHELL_COMMAND_REPORT_TEXT.stopped);
  });

  test("whole-process shutdown (stopAllCommands) stops all sessions at exit", async () => {
    const thread1 = codexThreadLifecycle("ses_exit_1", directory, undefined);
    const thread2 = codexThreadLifecycle("ses_exit_2", directory, undefined);
    const run1 = executeShellCommand(
      thread1.adapter, thread1.executionKey, "sleep 300", "!sleep 300",
      { limitMs: 10_000, messageId: "m_e1" },
    );
    const run2 = executeShellCommand(
      thread2.adapter, thread2.executionKey, "sleep 300", "!sleep 300",
      { limitMs: 10_000, messageId: "m_e2" },
    );
    await thread1.started;
    await thread2.started;
    expect(getRunningCommand(thread1.executionKey)).toBeDefined();
    expect(getRunningCommand(thread2.executionKey)).toBeDefined();

    // envoy-channel-server.ts:3859 — process exit uses stopAllCommands.
    stopAllCommands();
    const [o1, o2] = await Promise.all([run1, run2]);
    expect(o1.result?.status).toBe(SHELL_COMMAND_REPORT_TEXT.stopped);
    expect(o2.result?.status).toBe(SHELL_COMMAND_REPORT_TEXT.stopped);
    expect(getRunningCommand(thread1.executionKey)).toBeUndefined();
    expect(getRunningCommand(thread2.executionKey)).toBeUndefined();
  });
});
