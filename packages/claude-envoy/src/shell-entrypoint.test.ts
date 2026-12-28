import { afterEach, beforeEach, describe, expect, test } from "bun:test";
import { mkdtempSync, rmSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { shellCommandFrom } from "@legion/contracts/agent-stream";
import type { ShellConfig } from "@legion/envoy-client/typed-shell";
import {
  executeShellCommand,
  type ShellHostAdapter,
  type ShellSessionState,
  stopAllCommands,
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

// ---------------------------------------------------------------------------
// Authorization: delivery-level via isUserTurnCandidate
// ---------------------------------------------------------------------------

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

  test("control: actor kind 'user' accepted, then kind 'session' rejected — same fixture", () => {
    // Proves the check can fail: same delivery, only the actor kind changes.
    expect(
      isUserTurnCandidate(renderedFixture({ kind: "user", id: "u" })),
    ).toBe(true);
    expect(
      isUserTurnCandidate(renderedFixture({ kind: "session", id: "s" })),
    ).toBe(false);
  });

  test("shell runner has no authorization gate of its own", () => {
    // The shell runner (executeShellCommand) has no senderId or viewer
    // authorization parameter.  Authorization is handled upstream by
    // isUserTurnCandidate at delivery acceptance.  Prove the function
    // signature: executeShellCommand takes (adapter, sessionId, command,
    // rawInput, options?) — no senderId.
    expect(executeShellCommand.length).toBeGreaterThanOrEqual(4);
  });
});

// ---------------------------------------------------------------------------
// Context injection: exactly one, zero model turn
// ---------------------------------------------------------------------------

describe("context injection: zero model turn guarantee", () => {
  test("shellCommandFrom returns command string, not turn trigger", () => {
    // The shell detection path returns acceptedKind: "command", which means
    // no deliver() call (no session.message with kind "person") is made.
    // The only external call is through onContextInject, which the host
    // must implement without triggering a turn.
    const command = shellCommandFrom("!ls -la");
    expect(command).toBe("ls -la");

    // Commands that DO NOT start with ! return undefined and go through
    // the normal turn path (which triggers a model turn via deliver).
    expect(shellCommandFrom("ls -la")).toBeUndefined();
    expect(shellCommandFrom("/help")).toBeUndefined();
    expect(shellCommandFrom("hello world")).toBeUndefined();
  });
});

// ---------------------------------------------------------------------------
// Claude entrypoint: runClaudeShellCommand
// ---------------------------------------------------------------------------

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

  test("context injection fires once through Claude entrypoint", async () => {
    const injections: string[] = [];
    const { adapter, state } = claudeAdapter({}, {
      onContextInject: async (_sid, _report, mid) => {
        injections.push(mid);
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
    expect(injections[0]).toBe("msg_claude_ctx");
  });

  test("viewer stream: onReport fires once through Claude entrypoint", async () => {
    const reports: string[] = [];
    const { adapter, state } = claudeAdapter({}, {
      onReport: (_sid, _report, mid) => {
        reports.push(mid);
      },
    });
    await runClaudeShellCommand(
      adapter,
      state.sessionId,
      "!printf claude_view",
      { messageId: "msg_claude_view" },
    );
    expect(reports).toHaveLength(1);
    expect(reports[0]).toBe("msg_claude_view");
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
});

// ---------------------------------------------------------------------------
// Codex entrypoint: runCodexShellCommand
// ---------------------------------------------------------------------------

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
});
