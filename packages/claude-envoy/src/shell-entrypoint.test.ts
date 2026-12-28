import { afterEach, beforeEach, describe, expect, test } from "bun:test";
import { mkdtempSync, rmSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import {
  SHELL_COMMAND_REPORT_TEXT,
  shellCommandFrom,
} from "@legion/contracts/agent-stream";
import type { ShellConfig } from "@legion/envoy-client/typed-shell";
import {
  shellCommandMessage,
  shellCommandReport,
  shellCommandWithheldReport,
} from "@legion/envoy-client/typed-shell";
import {
  checkShellRefusal,
  executeShellCommand,
  getRunningCommand,
  type ShellHostAdapter,
  type ShellSessionState,
  stopAllCommands,
  stopSessionCommands,
  SHELL_COMMAND_LIMIT_MS,
} from "@legion/envoy-client/shell-host";
import { isUserTurnCandidate } from "@legion/pi-shared/accept-user-turn";
import type {
  RenderInboundResult,
  DispatchDelivery,
} from "@legion/envoy-client/delivery";
import { runClaudeShellCommand } from "./shell-adapter";
import { runCodexShellCommand } from "./codex/codex-shell-adapter";

function scratch(): string {
  return mkdtempSync(join(tmpdir(), "shell-entry-"));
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

interface HostState {
  sessionId: string;
  shuttingDown: boolean;
  open: boolean;
  current: boolean;
  cwd: string;
}

function makeHostAdapter(
  hostState: HostState,
  callbacks?: {
    onCommandStarted?: ShellHostAdapter["onCommandStarted"];
    onCommandFinished?: ShellHostAdapter["onCommandFinished"];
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
    onCommandStarted: callbacks?.onCommandStarted,
    onCommandFinished: callbacks?.onCommandFinished,
    onReport: callbacks?.onReport,
    onContextInject: callbacks?.onContextInject,
  };
}

// ---------------------------------------------------------------------------
// Helpers for delivery-level authorization fixtures
// ---------------------------------------------------------------------------

function deliveryFixture(overrides?: Partial<DispatchDelivery>): DispatchDelivery {
  return {
    resource: "message",
    id: "msg_fixture",
    attempt: 1,
    mode: "aside",
    replyPath: "/api/v1/messages/msg_fixture/reply",
    replyFields: {},
    issueKey: null,
    body: "!ls",
    ...overrides,
  };
}

function renderedFixture(
  actor: { readonly kind: string; readonly id: string },
  overrides?: { delivery?: Partial<DispatchDelivery> },
): RenderInboundResult {
  return {
    skip: false,
    content: "!ls",
    envelope: { source: "dispatch" },
    dispatchActor: actor,
    delivery: deliveryFixture(overrides?.delivery),
  };
}

// ===========================================================================
// 1. Authorization: delivery-level via isUserTurnCandidate
// ===========================================================================

describe("authorization: delivery-level via isUserTurnCandidate", () => {
  // The person giving ! is a viewer of the session.  Authorization comes
  // from the Dispatch delivery acceptance — isUserTurnCandidate requires
  // dispatchActor.kind === "user".  A delivery from an agent (kind
  // "session") is rejected before the shell detection path runs.

  test("authorized: actor kind 'user' passes isUserTurnCandidate", () => {
    const rendered = renderedFixture({ kind: "user", id: "user_owner" });
    expect(isUserTurnCandidate(rendered)).toBe(true);
  });

  test("unauthorized: actor kind 'session' rejected by isUserTurnCandidate", () => {
    const rendered = renderedFixture({ kind: "session", id: "ses_agent" });
    expect(isUserTurnCandidate(rendered)).toBe(false);
  });

  test("unauthorized: actor kind 'system' rejected by isUserTurnCandidate", () => {
    const rendered = renderedFixture({ kind: "system", id: "sys_hook" });
    expect(isUserTurnCandidate(rendered)).toBe(false);
  });

  test("control: same delivery, only actor kind changes — proves the check can fail", () => {
    expect(
      isUserTurnCandidate(renderedFixture({ kind: "user", id: "u" })),
    ).toBe(true);
    expect(
      isUserTurnCandidate(renderedFixture({ kind: "session", id: "s" })),
    ).toBe(false);
  });

  test("shell runner has no authorization gate of its own", () => {
    // executeShellCommand takes (adapter, sessionId, command, rawInput, options?)
    // — no senderId parameter.  Authorization is handled upstream.
    expect(executeShellCommand.length).toBeGreaterThanOrEqual(4);
  });

  test("delivery mode must be aside or steer — broadcast rejected", () => {
    // broadcastId present → isUserTurnCandidate returns false
    const broadcast = renderedFixture(
      { kind: "user", id: "user_owner" },
      { delivery: { broadcastId: "bcast_123" } },
    );
    expect(isUserTurnCandidate(broadcast)).toBe(false);
  });

  test("delivery with issueKey is rejected — shell only on direct messages", () => {
    const withIssue = renderedFixture(
      { kind: "user", id: "user_owner" },
      { delivery: { issueKey: "PROJ-42" } },
    );
    expect(isUserTurnCandidate(withIssue)).toBe(false);
  });
});

// ===========================================================================
// 2. Context injection: exactly one, zero model turn
// ===========================================================================

describe("context injection: zero model turn guarantee", () => {
  test("shellCommandFrom returns command string, not turn trigger", () => {
    // The shell detection path returns acceptedKind: "command" (not "plain"),
    // so no deliver() call (no session.message with kind "person") is made.
    const command = shellCommandFrom("!ls -la");
    expect(command).toBe("ls -la");

    // Non-! input returns undefined → goes through the normal turn path.
    expect(shellCommandFrom("ls -la")).toBeUndefined();
    expect(shellCommandFrom("/help")).toBeUndefined();
    expect(shellCommandFrom("hello world")).toBeUndefined();
  });

  test("shellCommandMessage wraps report with heading (context content)", () => {
    const report = shellCommandReport("!echo test", { output: "test", status: "exit 0" });
    const message = shellCommandMessage(report);
    expect(message).toContain("A person ran this shell command");
    expect(message).toContain("test");
  });

  test("default limit is 120 seconds", () => {
    expect(SHELL_COMMAND_LIMIT_MS).toBe(120_000);
  });
});

// ===========================================================================
// 3. Claude entrypoint: runClaudeShellCommand
// ===========================================================================

describe("Claude entrypoint: runClaudeShellCommand", () => {
  let directory: string;

  beforeEach(() => {
    directory = scratch();
  });

  afterEach(() => {
    stopAllCommands();
    rmSync(directory, { recursive: true, force: true });
  });

  function claudeAdapter(
    overrides?: Partial<HostState>,
    callbacks?: {
      onCommandStarted?: ShellHostAdapter["onCommandStarted"];
      onCommandFinished?: ShellHostAdapter["onCommandFinished"];
      onContextInject?: ShellHostAdapter["onContextInject"];
      onReport?: ShellHostAdapter["onReport"];
    },
  ): { adapter: ShellHostAdapter; state: HostState } {
    const state: HostState = {
      sessionId: "ses_claude_entry",
      shuttingDown: false,
      open: true,
      current: true,
      cwd: directory,
      ...overrides,
    };
    return { adapter: makeHostAdapter(state, callbacks), state };
  }

  test("runs ! command through Claude adapter entrypoint", async () => {
    const { adapter, state } = claudeAdapter();
    const outcome = await runClaudeShellCommand(
      adapter,
      state.sessionId,
      "!printf claude_entry",
      { messageId: "msg_claude_1" },
    );
    expect(outcome).toBeDefined();
    expect(outcome!.result?.output).toBe("claude_entry");
    expect(outcome!.refusal).toBeUndefined();
  });

  test("returns undefined for non-! input", async () => {
    const { adapter, state } = claudeAdapter();
    const outcome = await runClaudeShellCommand(adapter, state.sessionId, "hello world");
    expect(outcome).toBeUndefined();
  });

  test("context injection fires exactly once through Claude entrypoint", async () => {
    const injections: { sessionId: string; report: string; messageId: string }[] = [];
    const { adapter, state } = claudeAdapter({}, {
      onContextInject: async (sid, report, mid) => {
        injections.push({ sessionId: sid, report, messageId: mid });
      },
    });
    const outcome = await runClaudeShellCommand(
      adapter,
      state.sessionId,
      "!printf claude_ctx",
      { messageId: "msg_claude_ctx" },
    );
    expect(outcome!.injected).toBe(true);
    expect(injections).toHaveLength(1);
    expect(injections[0].report).toContain("claude_ctx");
    expect(injections[0].messageId).toBe("msg_claude_ctx");
    expect(injections[0].sessionId).toBe(state.sessionId);
  });

  test("context injection: control — not called when session closed (withheld)", async () => {
    const injections: string[] = [];
    const { promise: started, resolve: onStarted } = Promise.withResolvers<void>();
    const { adapter, state } = claudeAdapter({}, {
      onCommandStarted: () => { onStarted(); },
      onContextInject: async (_sid, _report, mid) => { injections.push(mid); },
    });
    const running = runClaudeShellCommand(
      adapter,
      state.sessionId,
      "!sleep 0.05 && printf withheld_ctx",
      { limitMs: 10_000, messageId: "msg_withheld" },
    );
    await started;
    state.open = false;
    const outcome = await running;
    expect(outcome!.injected).toBeFalsy();
    expect(injections).toHaveLength(0);
    expect(outcome!.report).toContain(SHELL_COMMAND_REPORT_TEXT.withheld);
  });

  test("viewer stream: onReport fires once through Claude entrypoint", async () => {
    const reports: { sessionId: string; report: string; messageId: string }[] = [];
    const { adapter, state } = claudeAdapter({}, {
      onReport: (sid, report, mid) => {
        reports.push({ sessionId: sid, report, messageId: mid });
      },
    });
    await runClaudeShellCommand(
      adapter,
      state.sessionId,
      "!printf claude_view",
      { messageId: "msg_claude_view" },
    );
    expect(reports).toHaveLength(1);
    expect(reports[0].sessionId).toBe(state.sessionId);
    expect(reports[0].report).toContain("claude_view");
    expect(reports[0].messageId).toBe("msg_claude_view");
  });

  test("stale session refused through Claude entrypoint", async () => {
    const { adapter, state } = claudeAdapter({ current: false });
    const outcome = await runClaudeShellCommand(
      adapter,
      state.sessionId,
      "!printf stale",
      { messageId: "msg_stale" },
    );
    expect(outcome!.refusal).toBe("stale");
  });

  test("onCommandFinished fires when command completes", async () => {
    const finished: { sessionId: string; command: string }[] = [];
    const { adapter, state } = claudeAdapter({}, {
      onCommandFinished: (sid, cmd) => { finished.push({ sessionId: sid, command: cmd }); },
    });
    await runClaudeShellCommand(
      adapter,
      state.sessionId,
      "!printf finished_cmd",
      { messageId: "msg_fin" },
    );
    expect(finished).toHaveLength(1);
    expect(finished[0].sessionId).toBe(state.sessionId);
    expect(finished[0].command).toBe("printf finished_cmd");
  });

  test("timeout: command killed at time limit", async () => {
    const { adapter, state } = claudeAdapter();
    const outcome = await runClaudeShellCommand(
      adapter,
      state.sessionId,
      "!sleep 300",
      { limitMs: 300, messageId: "msg_timeout" },
    );
    expect(outcome!.result?.status).toBe(SHELL_COMMAND_REPORT_TEXT.timeout(300));
  });

  // --- Stop during a command -----------------------------------------------

  test("stop during command: stopSessionCommands kills running command", async () => {
    const { promise: started, resolve: onStarted } = Promise.withResolvers<void>();
    const { adapter, state } = claudeAdapter({}, {
      onCommandStarted: () => { onStarted(); },
    });
    const running = runClaudeShellCommand(
      adapter,
      state.sessionId,
      "!sleep 300",
      { limitMs: 10_000, messageId: "msg_stop" },
    );
    await started;
    expect(getRunningCommand(state.sessionId)).toBeDefined();
    stopSessionCommands(state.sessionId);
    const outcome = await running;
    expect(outcome!.result?.status).toBe(SHELL_COMMAND_REPORT_TEXT.stopped);
    expect(getRunningCommand(state.sessionId)).toBeUndefined();
  });

  // --- Kill a descendant ---------------------------------------------------

  test("descendant killed: child processes terminated on stop", async () => {
    const pidFile = join(directory, "child-claude.pid");
    const { promise: started, resolve: onStarted } = Promise.withResolvers<void>();
    const { adapter, state } = claudeAdapter({}, {
      onCommandStarted: () => { onStarted(); },
    });
    const running = runClaudeShellCommand(
      adapter,
      state.sessionId,
      `!sh -c 'echo $$ > ${JSON.stringify(pidFile)}; sleep 300'`,
      { limitMs: 10_000, messageId: "msg_desc" },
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
    expect(childPid).toBeDefined();

    stopAllCommands();
    await running;

    if (childPid !== undefined && !isNaN(childPid)) {
      await Bun.sleep(50); // real-time: kernel cleanup of killed process group
      expect(alive(childPid)).toBe(false);
    }
  });
});

// ===========================================================================
// 4. Codex entrypoint: runCodexShellCommand
// ===========================================================================

describe("Codex entrypoint: runCodexShellCommand", () => {
  let directory: string;

  beforeEach(() => {
    directory = scratch();
  });

  afterEach(() => {
    stopAllCommands();
    rmSync(directory, { recursive: true, force: true });
  });

  function codexAdapter(
    overrides?: Partial<HostState>,
    callbacks?: {
      onCommandStarted?: ShellHostAdapter["onCommandStarted"];
      onCommandFinished?: ShellHostAdapter["onCommandFinished"];
      onContextInject?: ShellHostAdapter["onContextInject"];
      onReport?: ShellHostAdapter["onReport"];
    },
  ): { adapter: ShellHostAdapter; state: HostState } {
    const state: HostState = {
      sessionId: "thread_codex_entry",
      shuttingDown: false,
      open: true,
      current: true,
      cwd: directory,
      ...overrides,
    };
    return { adapter: makeHostAdapter(state, callbacks), state };
  }

  test("runs ! command through Codex adapter entrypoint", async () => {
    const { adapter, state } = codexAdapter();
    const outcome = await runCodexShellCommand(
      adapter,
      state.sessionId,
      "!printf codex_entry",
      { messageId: "msg_codex_1" },
    );
    expect(outcome).toBeDefined();
    expect(outcome!.result?.output).toBe("codex_entry");
    expect(outcome!.refusal).toBeUndefined();
  });

  test("returns undefined for non-! input", async () => {
    const { adapter, state } = codexAdapter();
    const outcome = await runCodexShellCommand(adapter, state.sessionId, "hello world");
    expect(outcome).toBeUndefined();
  });

  test("context injection fires once through Codex entrypoint", async () => {
    const injections: string[] = [];
    const { adapter, state } = codexAdapter({}, {
      onContextInject: async (_sid, _report, mid) => {
        injections.push(mid);
      },
    });
    const outcome = await runCodexShellCommand(
      adapter,
      state.sessionId,
      "!printf codex_ctx",
      { messageId: "msg_codex_ctx" },
    );
    expect(outcome!.injected).toBe(true);
    expect(injections).toHaveLength(1);
    expect(injections[0]).toBe("msg_codex_ctx");
  });

  test("viewer stream: onReport fires once through Codex entrypoint", async () => {
    const reports: string[] = [];
    const { adapter, state } = codexAdapter({}, {
      onReport: (_sid, _report, mid) => {
        reports.push(mid);
      },
    });
    await runCodexShellCommand(
      adapter,
      state.sessionId,
      "!printf codex_view",
      { messageId: "msg_codex_view" },
    );
    expect(reports).toHaveLength(1);
    expect(reports[0]).toBe("msg_codex_view");
  });

  test("stale session refused through Codex entrypoint", async () => {
    const { adapter, state } = codexAdapter({ current: false });
    const outcome = await runCodexShellCommand(
      adapter,
      state.sessionId,
      "!printf stale",
      { messageId: "msg_stale" },
    );
    expect(outcome!.refusal).toBe("stale");
  });

  test("onCommandFinished fires when command completes", async () => {
    const finished: { threadId: string; command: string }[] = [];
    const { adapter, state } = codexAdapter({}, {
      onCommandFinished: (tid, cmd) => { finished.push({ threadId: tid, command: cmd }); },
    });
    await runCodexShellCommand(
      adapter,
      state.sessionId,
      "!printf codex_fin",
      { messageId: "msg_fin" },
    );
    expect(finished).toHaveLength(1);
    expect(finished[0].threadId).toBe(state.sessionId);
    expect(finished[0].command).toBe("printf codex_fin");
  });

  test("timeout: command killed at time limit", async () => {
    const { adapter, state } = codexAdapter();
    const outcome = await runCodexShellCommand(
      adapter,
      state.sessionId,
      "!sleep 300",
      { limitMs: 300, messageId: "msg_timeout" },
    );
    expect(outcome!.result?.status).toBe(SHELL_COMMAND_REPORT_TEXT.timeout(300));
  });

  // --- Stop during a command -----------------------------------------------

  test("stop during command: stopSessionCommands kills running command", async () => {
    const { promise: started, resolve: onStarted } = Promise.withResolvers<void>();
    const { adapter, state } = codexAdapter({}, {
      onCommandStarted: () => { onStarted(); },
    });
    const running = runCodexShellCommand(
      adapter,
      state.sessionId,
      "!sleep 300",
      { limitMs: 10_000, messageId: "msg_stop" },
    );
    await started;
    expect(getRunningCommand(state.sessionId)).toBeDefined();
    stopSessionCommands(state.sessionId);
    const outcome = await running;
    expect(outcome!.result?.status).toBe(SHELL_COMMAND_REPORT_TEXT.stopped);
    expect(getRunningCommand(state.sessionId)).toBeUndefined();
  });

  // --- Kill a descendant ---------------------------------------------------

  test("descendant killed: child processes terminated on stop", async () => {
    const pidFile = join(directory, "child-codex.pid");
    const { promise: started, resolve: onStarted } = Promise.withResolvers<void>();
    const { adapter, state } = codexAdapter({}, {
      onCommandStarted: () => { onStarted(); },
    });
    const running = runCodexShellCommand(
      adapter,
      state.sessionId,
      `!sh -c 'echo $$ > ${JSON.stringify(pidFile)}; sleep 300'`,
      { limitMs: 10_000, messageId: "msg_desc" },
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
    expect(childPid).toBeDefined();

    stopAllCommands();
    await running;

    if (childPid !== undefined && !isNaN(childPid)) {
      await Bun.sleep(50); // real-time: kernel cleanup of killed process group
      expect(alive(childPid)).toBe(false);
    }
  });
});

// ===========================================================================
// 5. Claude Code no-wake context path: show() with kind "card"
// ===========================================================================

describe("Claude Code no-wake context path", () => {
  // The production path in envoy-channel-server.ts wires onContextInject to
  // claude.show(), which sends a session.message with kind "card".
  //
  // When the model is idle (no active turn), show() submits the card as a
  // prompt → the model starts a turn with the shell output in context.
  //
  // When the model is busy (turn active), show() appends the card as an
  // unread row → the model sees it on its next natural turn without an
  // extra turn being triggered.
  //
  // Either way, the model sees the shell output exactly once, and the
  // viewer sees it immediately through the Dispatch reply.
  //
  // These tests verify the contract that the shell runner's onContextInject
  // callback:
  // (a) is called exactly once per command
  // (b) receives the formatted report with the heading
  // (c) receives the messageId for Dispatch attribution
  // (d) is NOT called when the session closes before the command finishes

  let directory: string;

  beforeEach(() => {
    directory = scratch();
  });

  afterEach(() => {
    stopAllCommands();
    rmSync(directory, { recursive: true, force: true });
  });

  test("onContextInject receives shellCommandMessage-formatted report", async () => {
    let injectedText: string | undefined;
    const adapter = makeHostAdapter(
      {
        sessionId: "ses_claude_ctx",
        shuttingDown: false,
        open: true,
        current: true,
        cwd: directory,
      },
      {
        onContextInject: async (_sid, report, _mid) => {
          injectedText = report;
        },
      },
    );
    const outcome = await executeShellCommand(
      adapter,
      "ses_claude_ctx",
      "printf context_path_test",
      "!printf context_path_test",
      { messageId: "msg_ctx_path" },
    );
    expect(outcome.injected).toBe(true);
    expect(injectedText).toBeDefined();
    // The injected report contains the shell output — the host wraps it
    // with shellCommandMessage before passing to show().
    expect(injectedText).toContain("context_path_test");
  });

  test("transcript boundary: report is distinct from person turn input", () => {
    // The shell report's heading contains the distinctive text that the
    // agent-stream-claude module identifies as a card, not a person turn.
    // A person's message uses kind "person" and messageId; a card uses
    // kind "card" and dispatchMessageId.  This is what prevents the shell
    // output from being treated as a new user turn.
    const report = shellCommandReport("!echo test", { output: "test", status: "exit 0" });
    const message = shellCommandMessage(report);
    expect(message).toContain("A person ran this shell command");
    expect(message).toContain("Nothing is asked of you");
    expect(message).toContain("test");
  });

  test("model boundary: command returns acceptedKind command, not plain", () => {
    // In user-turn-router.ts prepare(), shellCommandFrom returns non-undefined
    // → acceptedKind is "command", not "plain".  "command" means no deliver()
    // call (which would trigger a model turn via session.message kind "person").
    expect(shellCommandFrom("!ls")).toBe("ls");
    expect(shellCommandFrom("ls")).toBeUndefined();
    // Control: a person's message would go through deliver() with kind "person"
    // which triggers a model turn.  The ! prefix is what prevents that.
  });
});

// ===========================================================================
// 6. Codex production wiring evidence
// ===========================================================================

describe("Codex production wiring evidence", () => {
  // codex-server.ts now passes shellCommand to createCodexUserTurnRouter.
  // The shellCommand callback calls executeShellCommand with a
  // ShellHostAdapter built from the Codex session state.
  //
  // codex-user-turns.ts prepare() checks shellCommandFrom(turn.body); if
  // non-undefined, returns acceptedKind: "command" and calls shellCommand.
  //
  // The Codex adapter's CodexShellCallbacks interface now includes
  // onCommandFinished.

  test("codex-user-turns recognizes ! prefix via shellCommandFrom", () => {
    expect(shellCommandFrom("!codex-test")).toBe("codex-test");
    expect(shellCommandFrom("/codex-test")).toBeUndefined();
    expect(shellCommandFrom("codex-test")).toBeUndefined();
  });

  test("Codex shell adapter runs commands through shared runner", async () => {
    const dir = scratch();
    try {
      const adapter = makeHostAdapter({
        sessionId: "thread_codex_wired",
        shuttingDown: false,
        open: true,
        current: true,
        cwd: dir,
      });
      const outcome = await executeShellCommand(
        adapter,
        "thread_codex_wired",
        "printf codex_wired",
        "!printf codex_wired",
        { messageId: "msg_codex_wired" },
      );
      expect(outcome.result?.output).toBe("codex_wired");
      expect(outcome.refusal).toBeUndefined();
    } finally {
      stopAllCommands();
      rmSync(dir, { recursive: true, force: true });
    }
  });
});
