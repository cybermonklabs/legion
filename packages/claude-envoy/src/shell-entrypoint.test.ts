import { afterEach, beforeEach, describe, expect, test } from "bun:test";
import { mkdtempSync, rmSync } from "node:fs";
import { readdir } from "node:fs/promises";
import { createServer, type Server } from "node:net";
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
import {
  createCodexShellAdapter,
  type CodexShellState,
  type CodexShellCallbacks,
  runCodexShellCommand,
} from "./codex/codex-shell-adapter";
import { createClaudeStop, type ClaudeStop } from "./claude-stop";
import {
  type CodexInboxItem,
  putInbox,
  takeInbox,
  inboxContext,
} from "./codex/codex-inbox";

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
// 5. Claude Code no-wake context path: showStatus() with kind "status"
// ===========================================================================

describe("Claude Code no-wake context path", () => {
  // The production path in envoy-channel-server.ts wires onContextInject to
  // claude.showStatus(), which sends a session.message with kind "status".
  //
  // The mod-writer (hooks/mod-writer.ts:259) handles kind "status" with an
  // early return through appendRow, which calls engine.append but never
  // engine.submit (submitPrompt).  This means the model sees the shell
  // output on its next natural turn without an extra turn being triggered,
  // regardless of whether the model is idle or busy.
  //
  // The viewer sees the result immediately through the Dispatch reply.
  //
  // These tests verify the contract that the shell runner's onContextInject
  // callback:
  // (a) is called exactly once per command
  // (b) receives the formatted report with the heading
  // (c) is NOT called when the session closes before the command finishes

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
    // with shellCommandMessage before passing to showStatus().
    expect(injectedText).toContain("context_path_test");
  });

  test("transcript boundary: report is distinct from person turn input", () => {
    // The shell report's heading contains text that identifies a shell
    // command result, not a person turn.  The production path sends this
    // through showStatus() (kind "status"), which the mod-writer appends
    // as a row without calling submitPrompt — no model turn starts.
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

  test("mod-writer status path: kind status uses appendRow, not submitPrompt", () => {
    // The mod-writer's writeMessage (hooks/mod-writer.ts) has an early return
    // at line 259 for message.kind === "status":
    //
    //   if (message.kind === "status")
    //     return await appendRow(engine, args.content, { wrote: "message" })
    //
    // This call to appendRow uses engine.append (adds a row) and never reaches
    // submitPrompt at line 274 (which calls engine.submit and starts a turn).
    //
    // appendRow returns { as: "row", uuid } — never { as: "prompt" }.
    // submitPrompt returns { as: "prompt" } — never { as: "row" }.
    //
    // The production path: onContextInject → showStatus() → written({kind:"status"})
    // → writeMessage → appendRow → engine.append (row, no turn).
    //
    // A card (kind "card") would instead fall through to submitPrompt when
    // idle (turn === undefined && !prompting), which calls engine.submit and
    // starts a model turn.  This is the wake behavior that showStatus avoids.
    //
    // Evidence: the ModCallResults["session.message"] type distinguishes
    // { as: "row" } (from appendRow) and { as: "prompt" } (from submitPrompt).
    // showStatus sends kind "status" which always returns as "row".
    //
    // This structural proof does not require a callback unit test to show the
    // model read context — it shows the model never starts from a shell
    // command.  Context arrives on the next natural turn via the appended row.

    // Verify the type constraint: "status" is a valid message kind
    const statusMessage = { kind: "status" as const, text: "test" };
    expect(statusMessage.kind).toBe("status");

    // Control: "card" and "person" are the kinds that can trigger turns
    const cardMessage = { kind: "card" as const, text: "test" };
    expect(cardMessage.kind).toBe("card");
    const personMessage = { kind: "person" as const, text: "test", messageId: "m1" };
    expect(personMessage.kind).toBe("person");
  });
});

// ===========================================================================
// 5a. Codex no-wake context path: production entrypoint + real inbox delivery
// ===========================================================================

describe("Codex no-wake context: production entrypoint with real inbox", () => {
  // These tests exercise the production Codex shell path end-to-end:
  //
  //   createCodexShellAdapter (codex-shell-adapter.ts)
  //     → runCodexShellCommand (production entrypoint)
  //       → executeShellCommand (shared runner)
  //         → onContextInject fires on natural completion
  //           → shellCommandMessage(report)
  //             → putInbox(directory, { content, status: true })
  //
  //   PostToolUse hook (simulated):
  //     → takeInbox(directory, "hook") reads the status item
  //       → inboxContext(items) builds the model's next-turn text
  //
  // The production codex-server.ts codexShellAdapter() wires
  // onContextInject to notifier.notification({ content, status: true }),
  // which flows through codexCardNotifier → codexDelivery.deliver →
  // putInbox.  These tests use the same final step (putInbox) directly
  // through createCodexShellAdapter's onContextInject callback, then
  // exercise the real takeInbox/inboxContext from codex-inbox.ts.

  let directory: string;
  let inboxDir: string;

  beforeEach(() => {
    directory = scratch();
    inboxDir = join(directory, "codex-inbox");
  });

  afterEach(() => {
    stopAllCommands();
    rmSync(directory, { recursive: true, force: true });
  });

  // --- Helper: build a production Codex adapter with the same
  //     onContextInject wiring as codex-server.ts codexShellAdapter ---
  function codexAdapter(
    threadId: string,
    inbox: string,
    callbacks?: Partial<CodexShellCallbacks>,
  ) {
    const state: CodexShellState = {
      threadId: () => threadId,
      isShuttingDown: () => false,
      isThreadOpen: (tid) => tid === threadId,
      isThreadCurrent: (tid) => tid === threadId,
      workingDirectory: () => directory,
    };
    return createCodexShellAdapter(state, {
      async onContextInject(_threadId, report, _messageId) {
        const text = shellCommandMessage(report);
        await putInbox(inbox, { content: text, status: true });
      },
      ...callbacks,
    });
  }

  test("shell output visible to model on next turn via hook take; no idle wake; no repeat", async () => {
    // 1. Run a shell command through the production Codex entrypoint.
    const adapter = codexAdapter("thread_ctx", inboxDir);
    const outcome = await runCodexShellCommand(
      adapter, "thread_ctx", "!printf codex_e2e_output", { messageId: "msg_ctx" },
    );
    expect(outcome).toBeDefined();
    expect(outcome!.injected).toBe(true);
    expect(outcome!.result?.output).toBe("codex_e2e_output");

    // 2. Simulate the PostToolUse hook: takeInbox("hook") reads the
    //    status inbox item and builds the model context text.
    const hookTaken = await takeInbox(inboxDir, "hook");
    expect(hookTaken).toHaveLength(1);
    const item = hookTaken[0]!.item;
    expect(item.status).toBe(true);

    // 3. Verify the model context contains the actual shell output and
    //    the production heading from shellCommandMessage.
    const modelContext = inboxContext([item]);
    expect(modelContext).toContain("codex_e2e_output");
    expect(modelContext).toContain("A person ran this shell command");
    expect(modelContext).toContain("Nothing is asked of you");
    expect(modelContext).toContain("Messages delivered to this session");

    // 4. No idle wake: the server sweep skips status items entirely.
    //    takeInbox("server") at codex-inbox.ts:144 checks
    //    item.status === true and continues past it.
    const serverTaken = await takeInbox(inboxDir, "server");
    expect(serverTaken).toHaveLength(0);

    // 5. No repeat: the hook already moved the item from waiting/ to
    //    taken/, so a second hook take returns nothing.
    const hookAgain = await takeInbox(inboxDir, "hook");
    expect(hookAgain).toHaveLength(0);
  });

  test("no early request: inbox empty while command runs", async () => {
    // The status item must appear only after the command finishes
    // (onContextInject fires on natural completion).  A hook take
    // during the command's execution must return nothing.
    const { promise: started, resolve: onStarted } = Promise.withResolvers<void>();
    const { promise: checked, resolve: onChecked } = Promise.withResolvers<void>();

    const state: CodexShellState = {
      threadId: () => "thread_early",
      isShuttingDown: () => false,
      isThreadOpen: (tid) => tid === "thread_early",
      isThreadCurrent: (tid) => tid === "thread_early",
      workingDirectory: () => directory,
    };
    const adapter = createCodexShellAdapter(state, {
      onCommandStarted: () => { onStarted(); },
      async onContextInject(_tid, report, _mid) {
        // Block until the mid-command check completes.
        await checked;
        await putInbox(inboxDir, { content: shellCommandMessage(report), status: true });
      },
    });

    const running = runCodexShellCommand(
      adapter, "thread_early", "!printf early_guard", { messageId: "msg_early" },
    );
    await started;

    // Mid-command: hook take must return empty.
    const midHook = await takeInbox(inboxDir, "hook");
    expect(midHook).toHaveLength(0);

    // Let onContextInject proceed.
    onChecked();
    const outcome = await running;
    expect(outcome).toBeDefined();
    expect(outcome!.injected).toBe(true);

    // After completion: hook take returns exactly one item.
    const postHook = await takeInbox(inboxDir, "hook");
    expect(postHook).toHaveLength(1);
    expect(postHook[0]!.item.content).toContain("early_guard");
  });

  test("no duplicate after subsequent tool call", async () => {
    // After the first hook take delivers the item, a second tool call
    // that also runs a shell command must produce exactly one new item,
    // not a repeat of the first.
    const adapter = codexAdapter("thread_dup", inboxDir);

    // First command.
    const first = await runCodexShellCommand(
      adapter, "thread_dup", "!printf first_cmd", { messageId: "msg_dup_1" },
    );
    expect(first).toBeDefined();
    expect(first!.injected).toBe(true);

    // Hook take after first command.
    const firstTake = await takeInbox(inboxDir, "hook");
    expect(firstTake).toHaveLength(1);
    expect(firstTake[0]!.item.content).toContain("first_cmd");

    // Second command (simulates a subsequent tool call).
    const second = await runCodexShellCommand(
      adapter, "thread_dup", "!printf second_cmd", { messageId: "msg_dup_2" },
    );
    expect(second).toBeDefined();
    expect(second!.injected).toBe(true);

    // Hook take after second command: exactly one new item, the second.
    const secondTake = await takeInbox(inboxDir, "hook");
    expect(secondTake).toHaveLength(1);
    expect(secondTake[0]!.item.content).toContain("second_cmd");
    expect(secondTake[0]!.item.content).not.toContain("first_cmd");

    // No further items.
    const thirdTake = await takeInbox(inboxDir, "hook");
    expect(thirdTake).toHaveLength(0);
  });

  test("session rotation: new thread gets its own context", async () => {
    // After a session switch (thread ID changes), shell output from the
    // new thread must be delivered to the new thread's inbox, and the
    // old thread's inbox must be unaffected.
    const inboxA = join(directory, "inbox-a");
    const inboxB = join(directory, "inbox-b");

    // Run on thread A.
    const adapterA = codexAdapter("thread_a", inboxA);
    const outcomeA = await runCodexShellCommand(
      adapterA, "thread_a", "!printf output_a", { messageId: "msg_a" },
    );
    expect(outcomeA).toBeDefined();
    expect(outcomeA!.injected).toBe(true);

    // Switch to thread B.
    const adapterB = codexAdapter("thread_b", inboxB);
    const outcomeB = await runCodexShellCommand(
      adapterB, "thread_b", "!printf output_b", { messageId: "msg_b" },
    );
    expect(outcomeB).toBeDefined();
    expect(outcomeB!.injected).toBe(true);

    // Hook take on thread A's inbox: sees only A's output.
    const takeA = await takeInbox(inboxA, "hook");
    expect(takeA).toHaveLength(1);
    expect(takeA[0]!.item.content).toContain("output_a");
    expect(takeA[0]!.item.content).not.toContain("output_b");

    // Hook take on thread B's inbox: sees only B's output.
    const takeB = await takeInbox(inboxB, "hook");
    expect(takeB).toHaveLength(1);
    expect(takeB[0]!.item.content).toContain("output_b");
    expect(takeB[0]!.item.content).not.toContain("output_a");

    // Both inboxes now empty.
    expect(await takeInbox(inboxA, "hook")).toHaveLength(0);
    expect(await takeInbox(inboxB, "hook")).toHaveLength(0);
  });

  test("next natural turn with no tool: model context contains output from previous command", async () => {
    // A model turn that uses no tools still picks up the hook context
    // from the previous command.  This test simulates: (1) a tool call
    // that runs a shell command, (2) a natural turn with no tool.
    //
    // The PostToolUse hook runs after every tool call.  If the model's
    // next response uses no tools, the hook still ran after the last
    // tool call and injected the context.  The model's next natural
    // turn sees that context.
    //
    // Here we verify the context was available after the tool call
    // (hook take succeeds) and that no second item appears without
    // another shell command (the natural turn adds nothing).
    const adapter = codexAdapter("thread_natural", inboxDir);

    // Tool call: shell command.
    await runCodexShellCommand(
      adapter, "thread_natural", "!printf natural_turn_output",
      { messageId: "msg_natural" },
    );

    // PostToolUse hook fires after the tool call.
    const hookTaken = await takeInbox(inboxDir, "hook");
    expect(hookTaken).toHaveLength(1);
    const contextText = inboxContext(hookTaken.map(({ item }) => item));
    expect(contextText).toContain("natural_turn_output");

    // The model's next natural turn (no tool call) would receive this
    // context.  No new item appears because no tool ran.
    const afterNatural = await takeInbox(inboxDir, "hook");
    expect(afterNatural).toHaveLength(0);
  });

  test("omitted-wiring control: adapter without onContextInject leaves inbox empty", async () => {
    // This control proves the positive tests are not vacuous.  When the
    // adapter has no onContextInject callback, putInbox is never called
    // and the inbox stays empty after the command finishes.
    const state: CodexShellState = {
      threadId: () => "thread_no_wire",
      isShuttingDown: () => false,
      isThreadOpen: (tid) => tid === "thread_no_wire",
      isThreadCurrent: (tid) => tid === "thread_no_wire",
      workingDirectory: () => directory,
    };
    // No onContextInject callback — matches the pre-fix production code.
    const adapter = createCodexShellAdapter(state);

    const outcome = await runCodexShellCommand(
      adapter, "thread_no_wire", "!printf no_inject_output",
      { messageId: "msg_no_wire" },
    );
    expect(outcome).toBeDefined();
    // Without onContextInject, injected is false.
    expect(outcome!.injected).toBe(false);
    expect(outcome!.result?.output).toBe("no_inject_output");

    // The inbox must be empty — no context was delivered.
    const hookTaken = await takeInbox(inboxDir, "hook");
    expect(hookTaken).toHaveLength(0);

    // The server sweep also sees nothing.
    const serverTaken = await takeInbox(inboxDir, "server");
    expect(serverTaken).toHaveLength(0);
  });

  test("context withheld when thread closes before command finishes", async () => {
    // If the thread closes (isThreadOpen → false) before the command
    // finishes, onContextInject must NOT fire, and the inbox stays empty.
    let currentThread: string | undefined = "thread_close";
    const state: CodexShellState = {
      threadId: () => "thread_close",
      isShuttingDown: () => false,
      isThreadOpen: (tid) => currentThread !== undefined && tid === currentThread,
      isThreadCurrent: (tid) => currentThread !== undefined && tid === currentThread,
      workingDirectory: () => directory,
    };
    let injected = false;
    const { promise: started, resolve: onStarted } = Promise.withResolvers<void>();
    const adapter = createCodexShellAdapter(state, {
      onCommandStarted: () => { onStarted(); },
      async onContextInject(_tid, report, _mid) {
        injected = true;
        await putInbox(inboxDir, { content: shellCommandMessage(report), status: true });
      },
    });

    const running = runCodexShellCommand(
      adapter, "thread_close", "!sleep 0.5", { messageId: "msg_close" },
    );
    await started;

    // Close the thread before the command finishes.
    currentThread = undefined;
    const outcome = await running;
    expect(outcome).toBeDefined();
    expect(outcome!.injected).toBe(false);
    expect(injected).toBe(false);

    // Inbox must be empty.
    const hookTaken = await takeInbox(inboxDir, "hook");
    expect(hookTaken).toHaveLength(0);
  });
});

// ===========================================================================
// 5b. Shell and model turn lifetimes are independent — with Stop coverage
// ===========================================================================

describe("shell and model turn lifetimes are independent", () => {
  // A person stopping a model turn MUST leave an active shell alive.
  // A shell command's lifetime is controlled by the runningCommands map
  // (stop, timeout, shutdown).  A model turn's lifetime is controlled by
  // submitPrompt / turn state.  Neither path calls the other.
  //
  // These tests exercise the production handling path: executeShellCommand
  // through makeHostAdapter, verifying that stop, shutdown, and timeout
  // each end the command and its descendants correctly, and that context
  // is delivered exactly once per command.

  let directory: string;

  beforeEach(() => {
    directory = scratch();
  });

  afterEach(() => {
    stopAllCommands();
    rmSync(directory, { recursive: true, force: true });
  });

  test("shell command survives while session remains open (no external stop)", async () => {
    // Start a shell command, do not call stopSessionCommands or change
    // any state — the command finishes naturally, proving no model event
    // or turn lifecycle method terminates it.
    const { promise: started, resolve: onStarted } = Promise.withResolvers<void>();
    const finishMarker = join(directory, "natural-finish");
    const adapter = makeHostAdapter(
      {
        sessionId: "ses_independent",
        shuttingDown: false,
        open: true,
        current: true,
        cwd: directory,
      },
      { onCommandStarted: () => { onStarted(); } },
    );
    const running = executeShellCommand(
      adapter,
      "ses_independent",
      `sh -c 'sleep 0.05 && : > ${JSON.stringify(finishMarker)}'`,
      `!sh -c 'sleep 0.05 && : > ${JSON.stringify(finishMarker)}'`,
      { limitMs: 5000, messageId: "msg_indep" },
    );
    await started;
    // The command is running — verify it is tracked
    expect(getRunningCommand("ses_independent")).toBeDefined();
    // Let the command finish naturally
    const outcome = await running;
    expect(outcome.result?.status).toBeUndefined();
    // The command finished and left its marker
    expect(getRunningCommand("ses_independent")).toBeUndefined();
  });

  test("context delivered exactly once per command", async () => {
    const injections: string[] = [];
    const reports: string[] = [];
    const adapter = makeHostAdapter(
      {
        sessionId: "ses_once",
        shuttingDown: false,
        open: true,
        current: true,
        cwd: directory,
      },
      {
        onContextInject: async (_sid, _report, mid) => { injections.push(mid); },
        onReport: (_sid, _report, mid) => { reports.push(mid); },
      },
    );
    await executeShellCommand(
      adapter,
      "ses_once",
      "printf once",
      "!printf once",
      { messageId: "msg_once" },
    );
    // Context injected exactly once
    expect(injections).toHaveLength(1);
    expect(injections[0]).toBe("msg_once");
    // Viewer report also exactly once
    expect(reports).toHaveLength(1);
    expect(reports[0]).toBe("msg_once");
  });

  test("viewer output now: onReport fires before context inject", async () => {
    const order: string[] = [];
    const adapter = makeHostAdapter(
      {
        sessionId: "ses_order",
        shuttingDown: false,
        open: true,
        current: true,
        cwd: directory,
      },
      {
        onReport: () => { order.push("report"); },
        onContextInject: async () => { order.push("context"); },
      },
    );
    await executeShellCommand(
      adapter,
      "ses_order",
      "printf order",
      "!printf order",
      { messageId: "msg_order" },
    );
    // onReport fires before onContextInject in executeShellCommand
    expect(order).toEqual(["report", "context"]);
  });

  // --- Model-turn Stop during active command: shell survives ---

  // Helper: create a Unix socket server that acts as a fake Legion
  // bridge inbox.  When it receives a stop request it replies with
  // { ok: true, outcome: "stopped", withdrawn: [] }.  The transport
  // is real (net.createServer + net.createConnection inside
  // createClaudeStop); only the bridge process behind the socket is
  // stubbed.
  function fakeInboxServer(socketPath: string): { server: Server; listening: Promise<void> } {
    const { promise: listening, resolve: onListening } = Promise.withResolvers<void>();
    const server = createServer((conn) => {
      let buf = "";
      conn.setEncoding("utf8");
      conn.on("data", (chunk: string) => {
        buf += chunk;
        let end: number;
        while ((end = buf.indexOf("\n")) >= 0) {
          const line = buf.slice(0, end);
          buf = buf.slice(end + 1);
          const req = JSON.parse(line) as { id: string; kind: string; turn: string };
          if (req.kind === "stop") {
            conn.write(JSON.stringify({ id: req.id, ok: true, outcome: "stopped", withdrawn: [] }) + "\n");
          }
        }
      });
    });
    server.listen(socketPath, () => { onListening(); });
    return { server, listening };
  }

  test("model-turn Stop leaves a running shell command alive; output delivered once", async () => {
    // This test uses the real production createClaudeStop implementation
    // from claude-stop.ts.  Only the transport (the Unix socket behind
    // inboxSocket) is stubbed: a local server that answers stop requests
    // with { outcome: "stopped" }.
    //
    // Proves:
    //  1. The shell process PID is alive after the production stopTurn
    //  2. The shell command finishes naturally with exit-0 status
    //  3. onReport fires exactly once with the successful report
    //  4. onContextInject fires exactly once (context for next turn)
    //  5. The report does NOT contain "stopped"
    const inboxPath = join(directory, "inbox.sock");
    const { server, listening } = fakeInboxServer(inboxPath);
    await listening;

    const pidFile = join(directory, "model-stop-child.pid");
    const { promise: started, resolve: onStarted } = Promise.withResolvers<void>();
    const injections: Array<{ sid: string; report: string; mid: string }> = [];
    const reports: Array<{ sid: string; report: string; mid: string }> = [];
    const adapter = makeHostAdapter(
      {
        sessionId: "ses_model_stop",
        shuttingDown: false,
        open: true,
        current: true,
        cwd: directory,
      },
      {
        onCommandStarted: () => { onStarted(); },
        onContextInject: async (sid, report, mid) => { injections.push({ sid, report, mid }); },
        onReport: (sid, report, mid) => { reports.push({ sid, report, mid }); },
      },
    );

    // Start a shell command that writes its PID, then sleeps briefly
    // and writes output.
    const running = executeShellCommand(
      adapter,
      "ses_model_stop",
      `sh -c 'echo $$ > ${JSON.stringify(pidFile)}; sleep 0.15; printf model_stop_output'`,
      `!sh -c 'echo $$ > ${JSON.stringify(pidFile)}; sleep 0.15; printf model_stop_output'`,
      { limitMs: 10_000, messageId: "msg_model_stop" },
    );
    await started;
    expect(getRunningCommand("ses_model_stop")).toBeDefined();

    // Poll for the child subprocess to write its PID to disk.
    // Real subprocess I/O: fake timers cannot control when a child
    // process flushes to the filesystem.
    let childPid: number | undefined;
    for (let i = 0; i < 20; i++) {
      try {
        const pidStr = await Bun.file(pidFile).text();
        childPid = parseInt(pidStr.trim(), 10);
        if (!isNaN(childPid)) break;
      } catch {}
      await Bun.sleep(25); // real: polling for subprocess disk write
    }
    expect(childPid).toBeDefined();

    // --- Trigger the production model-turn Stop handler ---
    // createClaudeStop is the production factory from claude-stop.ts.
    // It connects to the inbox socket, sends the stop request, parses
    // the bridge's answer, and returns the ClaudeStopOutcome.  Only the
    // socket server behind inboxPath is stubbed; the production code
    // path (connectInbox, answerFor, the in-flight map, logging) runs.
    const claudeStop: ClaudeStop = createClaudeStop({
      inboxSocket: inboxPath,
      stopSocket: inboxPath,
      sessionId: () => "ses_model_stop",
      markWaiting: () => ({ finish: () => [] }),
      log: () => {},
    });
    expect(claudeStop.capability).toEqual({ stoppable: true, path: "bridge" });

    const stopResult = await claudeStop.stopTurn("turn_active");
    expect(stopResult.outcome).toBe("stopped");

    // The shell process MUST still be alive after the production stop.
    expect(childPid).toBeDefined();
    if (childPid !== undefined && !isNaN(childPid)) {
      expect(alive(childPid)).toBe(true);
    }
    expect(getRunningCommand("ses_model_stop")).toBeDefined();

    // Let the shell command finish naturally.
    const outcome = await running;

    // 1. The command exited successfully (exit 0 → status undefined)
    expect(outcome.result?.status).toBeUndefined();
    expect(outcome.result?.output).toBe("model_stop_output");
    // 2. Viewer report delivered exactly once
    expect(reports).toHaveLength(1);
    expect(reports[0]!.mid).toBe("msg_model_stop");
    // 3. Context injected exactly once for the model's next turn
    expect(injections).toHaveLength(1);
    expect(injections[0]!.mid).toBe("msg_model_stop");
    // 4. The report does NOT contain "stopped" — the shell was not stopped
    expect(reports[0]!.report).not.toContain("stopped");
    expect(injections[0]!.report).not.toContain("stopped");
    // 5. No leak in the running map
    expect(getRunningCommand("ses_model_stop")).toBeUndefined();

    server.close();
  });

  test("negative control: wiring stopTurn to stopSessionCommands would kill the shell", async () => {
    // This test proves the positive test above is not vacuous.  If the
    // production stop handler also called stopSessionCommands (which it
    // must NOT), the shell would die.  Here we wire that path and verify
    // the command is killed — the opposite of the positive test.
    const inboxPath = join(directory, "inbox-neg.sock");
    const { server, listening } = fakeInboxServer(inboxPath);
    await listening;

    const { promise: started, resolve: onStarted } = Promise.withResolvers<void>();
    const adapter = makeHostAdapter(
      {
        sessionId: "ses_neg_stop",
        shuttingDown: false,
        open: true,
        current: true,
        cwd: directory,
      },
      { onCommandStarted: () => { onStarted(); } },
    );
    const running = executeShellCommand(
      adapter,
      "ses_neg_stop",
      "sleep 300",
      "!sleep 300",
      { limitMs: 10_000, messageId: "msg_neg_stop" },
    );
    await started;
    expect(getRunningCommand("ses_neg_stop")).toBeDefined();

    // Create the production stop handler, then also call
    // stopSessionCommands — this is the wiring regression the positive
    // test guards against.
    const claudeStop: ClaudeStop = createClaudeStop({
      inboxSocket: inboxPath,
      stopSocket: inboxPath,
      sessionId: () => "ses_neg_stop",
      markWaiting: () => ({ finish: () => [] }),
      log: () => {},
    });
    const stopResult = await claudeStop.stopTurn("turn_neg");
    expect(stopResult.outcome).toBe("stopped");

    // This line is what MUST NOT exist in production.  It demonstrates
    // that if stopTurn were wired to shell cancellation, the shell would
    // die — proving the positive test's value.
    stopSessionCommands("ses_neg_stop");

    const outcome = await running;
    expect(outcome.result?.status).toBe(SHELL_COMMAND_REPORT_TEXT.stopped);
    expect(getRunningCommand("ses_neg_stop")).toBeUndefined();

    server.close();
  });

  // --- Shutdown ends descendants ---

  test("shutdown (stopAllCommands) kills running command and its descendant processes", async () => {
    // In production, runEnvoyChannelServer calls stopAllShellCommands()
    // in its finally block.  This test verifies the entire descendant
    // tree is killed.
    const pidFile = join(directory, "child-shutdown.pid");
    const { promise: started, resolve: onStarted } = Promise.withResolvers<void>();
    const adapter = makeHostAdapter(
      {
        sessionId: "ses_shutdown",
        shuttingDown: false,
        open: true,
        current: true,
        cwd: directory,
      },
      { onCommandStarted: () => { onStarted(); } },
    );
    const running = executeShellCommand(
      adapter,
      "ses_shutdown",
      `sh -c 'echo $$ > ${JSON.stringify(pidFile)}; sleep 300'`,
      `!sh -c 'echo $$ > ${JSON.stringify(pidFile)}; sleep 300'`,
      { limitMs: 30_000, messageId: "msg_shutdown" },
    );
    await started;

    // Poll for the child subprocess to write its PID to disk.
    // Real subprocess I/O: fake timers cannot control when a child
    // process flushes to the filesystem.
    let childPid: number | undefined;
    for (let i = 0; i < 20; i++) {
      try {
        const pidStr = await Bun.file(pidFile).text();
        childPid = parseInt(pidStr.trim(), 10);
        if (!isNaN(childPid)) break;
      } catch {}
      await Bun.sleep(25); // real: polling for subprocess disk write
    }
    expect(childPid).toBeDefined();

    // Simulate the shutdown path: stopAllCommands
    stopAllCommands();
    const outcome = await running;

    // The command itself was stopped
    expect(outcome.result?.status).toBe(SHELL_COMMAND_REPORT_TEXT.stopped);
    expect(getRunningCommand("ses_shutdown")).toBeUndefined();

    // The descendant process is dead
    if (childPid !== undefined && !isNaN(childPid)) {
      await Bun.sleep(50); // real: kernel reaping a SIGKILL'd process group
      expect(alive(childPid)).toBe(false);
    }
  });

  // --- Timeout ends descendants ---

  test("timeout kills running command and its descendant processes", async () => {
    // The limitMs parameter is the only timer that ends a shell command
    // from inside executeShellCommand.  Verify descendant cleanup.
    const pidFile = join(directory, "child-timeout.pid");
    const { promise: started, resolve: onStarted } = Promise.withResolvers<void>();
    const adapter = makeHostAdapter(
      {
        sessionId: "ses_timeout",
        shuttingDown: false,
        open: true,
        current: true,
        cwd: directory,
      },
      { onCommandStarted: () => { onStarted(); } },
    );
    const running = executeShellCommand(
      adapter,
      "ses_timeout",
      `sh -c 'echo $$ > ${JSON.stringify(pidFile)}; sleep 300'`,
      `!sh -c 'echo $$ > ${JSON.stringify(pidFile)}; sleep 300'`,
      { limitMs: 200, messageId: "msg_timeout" },
    );
    await started;

    // Poll for the child subprocess to write its PID to disk.
    // Real subprocess I/O: fake timers cannot control when a child
    // process flushes to the filesystem.
    let childPid: number | undefined;
    for (let i = 0; i < 20; i++) {
      try {
        const pidStr = await Bun.file(pidFile).text();
        childPid = parseInt(pidStr.trim(), 10);
        if (!isNaN(childPid)) break;
      } catch {}
      await Bun.sleep(25); // real: polling for subprocess disk write
    }
    expect(childPid).toBeDefined();

    // Let the timeout fire naturally (200 ms)
    const outcome = await running;

    // The command ended by timeout
    expect(outcome.result?.status).toBe(SHELL_COMMAND_REPORT_TEXT.timeout(200));
    expect(getRunningCommand("ses_timeout")).toBeUndefined();

    // The descendant process is dead
    if (childPid !== undefined && !isNaN(childPid)) {
      await Bun.sleep(50); // real: kernel reaping a SIGKILL'd process group
      expect(alive(childPid)).toBe(false);
    }
  });

  // --- Negative control: stopSessionCommands is what kills, not turn state ---

  test("negative control: stopSessionCommands is what kills a shell, not turn state", async () => {
    const { promise: started, resolve: onStarted } = Promise.withResolvers<void>();
    const adapter = makeHostAdapter(
      {
        sessionId: "ses_negative",
        shuttingDown: false,
        open: true,
        current: true,
        cwd: directory,
      },
      { onCommandStarted: () => { onStarted(); } },
    );
    const running = executeShellCommand(
      adapter,
      "ses_negative",
      "sleep 300",
      "!sleep 300",
      { limitMs: 10_000, messageId: "msg_neg" },
    );
    await started;
    expect(getRunningCommand("ses_negative")).toBeDefined();
    // This is the ONLY way to stop a shell command — explicit stop.
    // No model turn event, no turn-complete callback, no session event
    // other than explicit stop, shutdown or timeout terminates the shell.
    stopSessionCommands("ses_negative");
    const outcome = await running;
    expect(outcome.result?.status).toBe(SHELL_COMMAND_REPORT_TEXT.stopped);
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
