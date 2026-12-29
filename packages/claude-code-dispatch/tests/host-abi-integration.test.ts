import { afterAll, beforeAll, describe, expect, test } from "bun:test";
import { mkdirSync, mkdtempSync, rmSync, unlinkSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { dirname, join } from "node:path";
import {
  discoverSocketPath,
  HOST_ABI_POINTER_FILENAME,
  HostAbiClient,
  HostAbiError,
  type HostAbiServer,
  startHostAbiServer,
} from "@legion/host-abi";

function withStatefulHandlers(server: HostAbiServer, session: string) {
  let runningTurn: string | undefined;

  server.register({ session, major: 1, capabilities: ["turn", "stop", "conversation"] });
  server.onMethod("ping", async () => "pong");
  server.onMethod("conversation", async () => {
    const result: Record<string, unknown> = {
      state: "open",
      conversation: session,
      cwd: "/tmp",
    };
    if (runningTurn !== undefined) {
      result.turn = runningTurn;
    }
    return result;
  });
  server.onMethod("turn", async (_session, params) => {
    if (runningTurn !== undefined) {
      return { state: "busy", turn: runningTurn };
    }
    const p = params as { message?: string } | undefined;
    if (p?.message === undefined) {
      return { state: "refused", code: "not-open" };
    }
    const turn = `turn_${p.message}`;
    runningTurn = turn;
    return { state: "started", turn, proof: "turn" };
  });
  server.onMethod("stop", async (_session, params) => {
    const p = params as { turn?: string } | undefined;
    if (p?.turn === undefined || runningTurn === undefined) {
      return { state: "nothing" };
    }
    if (p.turn !== runningTurn) {
      return { state: "nothing" };
    }
    runningTurn = undefined;
    return { state: "stopped" };
  });

  return {
    get runningTurn() {
      return runningTurn;
    },
    endTurn() {
      runningTurn = undefined;
    },
  };
}

describe("dispatch plugin against host-abi", () => {
  let server: HostAbiServer;
  const socketDir = mkdtempSync(join(tmpdir(), "dispatch-host-abi-test-"));
  const SESSION = "dispatch-test-session";

  beforeAll(async () => {
    server = await startHostAbiServer({
      hostPid: process.pid,
      socketDir,
    });
    withStatefulHandlers(server, SESSION);
  });

  afterAll(async () => {
    await server.stop();
    rmSync(socketDir, { recursive: true, force: true });
  });

  test("ping succeeds for a registered session", async () => {
    const client = new HostAbiClient({ socketPath: server.socketPath });
    const ok = await client.ping(SESSION);
    expect(ok).toBe(true);
  });

  test("conversation returns open state with no running turn", async () => {
    const client = new HostAbiClient({ socketPath: server.socketPath });
    const result = (await client.call("conversation", SESSION)) as {
      state: string;
      conversation: string;
      turn?: string;
    };
    expect(result.state).toBe("open");
    expect(result.conversation).toBe(SESSION);
    expect(result.turn).toBeUndefined();
  });

  test("turn starts a person's turn and conversation reflects it", async () => {
    const client = new HostAbiClient({ socketPath: server.socketPath });
    const result = (await client.call("turn", SESSION, {
      conversation: SESSION,
      message: "msg_1",
      blocks: [{ type: "text", text: "Hello" }],
    })) as { state: string; turn: string; proof: string };
    expect(result.state).toBe("started");
    expect(result.turn).toBe("turn_msg_1");
    expect(result.proof).toBe("turn");

    const conv = (await client.call("conversation", SESSION)) as {
      state: string;
      turn?: string;
    };
    expect(conv.turn).toBe("turn_msg_1");
  });

  test("stop ends a running turn", async () => {
    const client = new HostAbiClient({ socketPath: server.socketPath });
    const result = (await client.call("stop", SESSION, {
      conversation: SESSION,
      turn: "turn_msg_1",
    })) as { state: string };
    expect(result.state).toBe("stopped");

    const conv = (await client.call("conversation", SESSION)) as {
      state: string;
      turn?: string;
    };
    expect(conv.turn).toBeUndefined();
  });
});

describe("busy handoff", () => {
  test("turn returns busy when another turn runs", async () => {
    const socketDir = mkdtempSync(join(tmpdir(), "dispatch-busy-test-"));
    const session = "busy-test-session";

    const server = await startHostAbiServer({
      hostPid: process.pid,
      socketDir,
    });

    withStatefulHandlers(server, session);

    try {
      const client = new HostAbiClient({ socketPath: server.socketPath });

      const first = (await client.call("turn", session, {
        conversation: "conv_1",
        message: "msg_first",
        blocks: [{ type: "text", text: "Person says hi" }],
      })) as { state: string; turn: string };
      expect(first.state).toBe("started");
      expect(first.turn).toBe("turn_msg_first");

      const second = (await client.call("turn", session, {
        conversation: "conv_1",
        message: "msg_second",
        blocks: [{ type: "text", text: "Person says more" }],
      })) as { state: string; turn: string };
      expect(second.state).toBe("busy");
      expect(second.turn).toBe("turn_msg_first");
    } finally {
      await server.stop();
      rmSync(socketDir, { recursive: true, force: true });
    }
  });
});

describe("natural end", () => {
  test("turn completes and conversation no longer shows it", async () => {
    const socketDir = mkdtempSync(join(tmpdir(), "dispatch-end-test-"));
    const session = "end-test-session";

    const server = await startHostAbiServer({
      hostPid: process.pid,
      socketDir,
    });

    const state = withStatefulHandlers(server, session);

    try {
      const client = new HostAbiClient({ socketPath: server.socketPath });

      const turn = (await client.call("turn", session, {
        conversation: "conv_1",
        message: "msg_end",
        blocks: [{ type: "text", text: "Person sends" }],
      })) as { state: string; turn: string };
      expect(turn.state).toBe("started");

      const before = (await client.call("conversation", session)) as {
        state: string;
        turn?: string;
      };
      expect(before.turn).toBe("turn_msg_end");

      state.endTurn();

      const after = (await client.call("conversation", session)) as {
        state: string;
        turn?: string;
      };
      expect(after.state).toBe("open");
      expect(after.turn).toBeUndefined();
    } finally {
      await server.stop();
      rmSync(socketDir, { recursive: true, force: true });
    }
  });
});

describe("stop behavior", () => {
  test("stop returns nothing when no turn runs", async () => {
    const socketDir = mkdtempSync(join(tmpdir(), "dispatch-stop-test-"));
    const session = "stop-test-session";

    const server = await startHostAbiServer({
      hostPid: process.pid,
      socketDir,
    });

    withStatefulHandlers(server, session);

    try {
      const client = new HostAbiClient({ socketPath: server.socketPath });
      const result = (await client.call("stop", session, {
        conversation: "conv_1",
        turn: "turn_nonexistent",
      })) as { state: string };
      expect(result.state).toBe("nothing");
    } finally {
      await server.stop();
      rmSync(socketDir, { recursive: true, force: true });
    }
  });

  test("stop returns nothing when turn ID does not match", async () => {
    const socketDir = mkdtempSync(join(tmpdir(), "dispatch-stop-mismatch-"));
    const session = "stop-mismatch-session";

    const server = await startHostAbiServer({
      hostPid: process.pid,
      socketDir,
    });

    const state = withStatefulHandlers(server, session);

    try {
      const client = new HostAbiClient({ socketPath: server.socketPath });

      await client.call("turn", session, {
        conversation: "conv_1",
        message: "msg_running",
        blocks: [{ type: "text", text: "Running" }],
      });

      const result = (await client.call("stop", session, {
        conversation: "conv_1",
        turn: "turn_wrong",
      })) as { state: string };
      expect(result.state).toBe("nothing");

      expect(state.runningTurn).toBe("turn_msg_running");
    } finally {
      await server.stop();
      rmSync(socketDir, { recursive: true, force: true });
    }
  });
});

describe("crash behavior", () => {
  test("client handles server socket disappearing", async () => {
    const socketDir = mkdtempSync(join(tmpdir(), "dispatch-crash-test-"));
    const session = "crash-test-session";

    const server = await startHostAbiServer({
      hostPid: process.pid,
      socketDir,
    });

    withStatefulHandlers(server, session);

    const client = new HostAbiClient({ socketPath: server.socketPath });
    const ok = await client.ping(session);
    expect(ok).toBe(true);

    try {
      unlinkSync(server.socketPath);
    } catch {}

    const afterCrash = await client.ping(session);
    expect(afterCrash).toBe(false);

    await server.stop().catch(() => undefined);
    rmSync(socketDir, { recursive: true, force: true });
  });
});

describe("envoy plugin missing", () => {
  test("unknown session is refused with HostAbiError", async () => {
    const socketDir = mkdtempSync(join(tmpdir(), "dispatch-refuse-test-"));

    const server = await startHostAbiServer({
      hostPid: process.pid,
      socketDir,
    });

    server.register({ session: "session-a", major: 1, capabilities: [] });
    server.onMethod("ping", async () => "pong");

    try {
      const client = new HostAbiClient({ socketPath: server.socketPath });
      await expect(client.call("ping", "session-b")).rejects.toThrow(HostAbiError);
    } finally {
      await server.stop();
      rmSync(socketDir, { recursive: true, force: true });
    }
  });
});

describe("sibling plugin discovery", () => {
  test("dispatch plugin discovers envoy pointer file through sibling data dir", async () => {
    const root = mkdtempSync(join(tmpdir(), "dispatch-sibling-test-"));
    const dispatchData = join(root, "plugins", "@sjawhar", "claude-code-dispatch", "data");
    const envoyData = join(root, "plugins", "@sjawhar", "claude-envoy", "data");
    mkdirSync(dispatchData, { recursive: true });
    mkdirSync(envoyData, { recursive: true });

    const socketDir = mkdtempSync(join(tmpdir(), "dispatch-sibling-abi-"));
    const server = await startHostAbiServer({
      hostPid: process.pid,
      socketDir,
    });
    server.register({ session: "test-session", major: 1, capabilities: [] });
    server.onMethod("ping", async () => "pong");

    const pointerFile = join(envoyData, HOST_ABI_POINTER_FILENAME);
    writeFileSync(pointerFile, server.socketPath);

    try {
      const scopeDir = dirname(dirname(dispatchData));
      const pluginsDir = dirname(scopeDir);
      const siblingEnvoyData = join(pluginsDir, "@sjawhar", "claude-envoy", "data");
      const client = new HostAbiClient({
        pointerFile: join(siblingEnvoyData, HOST_ABI_POINTER_FILENAME),
      });
      const ok = await client.ping("test-session");
      expect(ok).toBe(true);
    } finally {
      await server.stop();
      rmSync(socketDir, { recursive: true, force: true });
      rmSync(root, { recursive: true, force: true });
    }
  });
});

describe("sibling discovery: pointer file absent then present", () => {
  test("discoverSocketPath returns undefined before the pointer file is written, then finds it", async () => {
    const root = mkdtempSync(join(tmpdir(), "dispatch-absent-sibling-"));
    const dispatchData = join(root, "plugins", "@sjawhar", "claude-code-dispatch", "data");
    const envoyData = join(root, "plugins", "@sjawhar", "claude-envoy", "data");
    mkdirSync(dispatchData, { recursive: true });
    mkdirSync(envoyData, { recursive: true });

    const socketDir = mkdtempSync(join(tmpdir(), "dispatch-absent-abi-"));
    const server = await startHostAbiServer({
      hostPid: process.ppid,
      socketDir,
    });
    server.register({ session: "absent-session", major: 1, capabilities: [] });
    server.onMethod("ping", async () => "pong");

    const pointerFile = join(envoyData, HOST_ABI_POINTER_FILENAME);
    const original = process.env.CLAUDE_PLUGIN_DATA;
    process.env.CLAUDE_PLUGIN_DATA = dispatchData;

    try {
      const before = await discoverSocketPath();
      expect(before).toBeUndefined();

      writeFileSync(pointerFile, server.socketPath);

      const after = await discoverSocketPath();
      expect(after).toBe(server.socketPath);
    } finally {
      if (original === undefined) delete process.env.CLAUDE_PLUGIN_DATA;
      else process.env.CLAUDE_PLUGIN_DATA = original;
      await server.stop();
      rmSync(socketDir, { recursive: true, force: true });
      rmSync(root, { recursive: true, force: true });
    }
  });

  test("sibling host-abi server accepts caller whose ppid matches hostPid", async () => {
    const socketDir = mkdtempSync(join(tmpdir(), "dispatch-ppid-abi-"));
    const server = await startHostAbiServer({
      hostPid: process.ppid,
      socketDir,
    });
    server.register({ session: "ppid-session", major: 1, capabilities: [] });
    server.onMethod("ping", async () => "pong");

    try {
      const client = new HostAbiClient({ socketPath: server.socketPath });
      const ok = await client.ping("ppid-session");
      expect(ok).toBe(true);
    } finally {
      await server.stop();
      rmSync(socketDir, { recursive: true, force: true });
    }
  });
});

describe("v9 contract: stopped refusal", () => {
  test("turn handler returns stopped when person stopped before model read", async () => {
    const socketDir = mkdtempSync(join(tmpdir(), "dispatch-v9-stopped-"));
    const session = "v9-stopped-session";
    const server = await startHostAbiServer({ hostPid: process.pid, socketDir });

    let runningTurn: string | undefined;
    let personStopped = false;

    server.register({ session, major: 1, capabilities: ["turn", "stop", "conversation"] });
    server.onMethod("turn", async (_s, params) => {
      const p = params as { message?: string } | undefined;
      if (personStopped) {
        return { state: "refused", code: "stopped" };
      }
      if (runningTurn !== undefined) {
        return { state: "busy", turn: runningTurn };
      }
      const turn = `turn_${p?.message ?? "unknown"}`;
      runningTurn = turn;
      return { state: "started", turn, proof: "turn" };
    });
    server.onMethod("stop", async (_s, params) => {
      const p = params as { turn?: string } | undefined;
      if (p?.turn === runningTurn) {
        runningTurn = undefined;
        personStopped = true;
        return { state: "stopped" };
      }
      return { state: "nothing" };
    });

    try {
      const client = new HostAbiClient({ socketPath: server.socketPath });

      const first = (await client.call("turn", session, {
        conversation: session,
        message: "msg_1",
        blocks: [{ type: "text", text: "Hello" }],
      })) as { state: string; turn: string };
      expect(first.state).toBe("started");

      const stopResult = (await client.call("stop", session, {
        conversation: session,
        turn: first.turn,
      })) as { state: string };
      expect(stopResult.state).toBe("stopped");

      const retry = (await client.call("turn", session, {
        conversation: session,
        message: "msg_1",
        blocks: [{ type: "text", text: "Hello" }],
      })) as { state: string; code?: string };
      expect(retry.state).toBe("refused");
      expect(retry.code).toBe("stopped");
    } finally {
      await server.stop();
      rmSync(socketDir, { recursive: true, force: true });
    }
  });

  test("a later independent message gets a turn even after a stop (negative: not stopped)", async () => {
    const socketDir = mkdtempSync(join(tmpdir(), "dispatch-v9-after-stop-"));
    const session = "v9-after-stop-session";
    const server = await startHostAbiServer({ hostPid: process.pid, socketDir });

    let runningTurn: string | undefined;
    let stoppedMessage: string | undefined;

    server.register({ session, major: 1, capabilities: ["turn", "stop", "conversation"] });
    server.onMethod("turn", async (_s, params) => {
      const p = params as { message?: string } | undefined;
      if (stoppedMessage !== undefined && p?.message === stoppedMessage) {
        return { state: "refused", code: "stopped" };
      }
      if (runningTurn !== undefined) {
        return { state: "busy", turn: runningTurn };
      }
      const turn = `turn_${p?.message ?? "unknown"}`;
      runningTurn = turn;
      return { state: "started", turn, proof: "turn" };
    });
    server.onMethod("stop", async (_s, params) => {
      const p = params as { turn?: string; message?: string } | undefined;
      if (p?.turn === runningTurn) {
        stoppedMessage = runningTurn?.replace("turn_", "");
        runningTurn = undefined;
        return { state: "stopped" };
      }
      return { state: "nothing" };
    });

    try {
      const client = new HostAbiClient({ socketPath: server.socketPath });

      const first = (await client.call("turn", session, {
        conversation: session,
        message: "msg_stopped",
        blocks: [{ type: "text", text: "Will be stopped" }],
      })) as { state: string; turn: string };
      await client.call("stop", session, { conversation: session, turn: first.turn });

      const later = (await client.call("turn", session, {
        conversation: session,
        message: "msg_independent",
        blocks: [{ type: "text", text: "New message" }],
      })) as { state: string; turn: string };
      expect(later.state).toBe("started");
      expect(later.turn).toBe("turn_msg_independent");
    } finally {
      await server.stop();
      rmSync(socketDir, { recursive: true, force: true });
    }
  });
});

describe("v9 contract: existing without turn", () => {
  test("turn with existing.row but no existing.turn is accepted", async () => {
    const socketDir = mkdtempSync(join(tmpdir(), "dispatch-v9-existing-"));
    const session = "v9-existing-session";
    const server = await startHostAbiServer({ hostPid: process.pid, socketDir });

    server.register({ session, major: 1, capabilities: ["turn"] });
    server.onMethod("turn", async (_s, params) => {
      const p = params as
        | { message?: string; existing?: { turn?: string; row?: string } }
        | undefined;
      if (p?.existing !== undefined) {
        expect(p.existing.turn).toBeUndefined();
        expect(p.existing.row).toBe("row_42");
      }
      return { state: "started", turn: `turn_${p?.message ?? "u"}`, proof: "turn" };
    });

    try {
      const client = new HostAbiClient({ socketPath: server.socketPath });
      const result = (await client.call("turn", session, {
        conversation: session,
        message: "msg_restart",
        blocks: [{ type: "text", text: "After restart" }],
        existing: { row: "row_42" }, // turn is omitted -- v9 allows this
      })) as { state: string; turn: string; proof: string };
      expect(result.state).toBe("started");
      expect(result.proof).toBe("turn");
    } finally {
      await server.stop();
      rmSync(socketDir, { recursive: true, force: true });
    }
  });

  test("turn with existing.turn and existing.row is also accepted (positive control)", async () => {
    const socketDir = mkdtempSync(join(tmpdir(), "dispatch-v9-existing-both-"));
    const session = "v9-existing-both";
    const server = await startHostAbiServer({ hostPid: process.pid, socketDir });

    server.register({ session, major: 1, capabilities: ["turn"] });
    server.onMethod("turn", async (_s, params) => {
      const p = params as { existing?: { turn?: string; row?: string } } | undefined;
      expect(p?.existing?.turn).toBe("turn_prev");
      expect(p?.existing?.row).toBe("row_99");
      return { state: "started", turn: "turn_new", proof: "read" };
    });

    try {
      const client = new HostAbiClient({ socketPath: server.socketPath });
      const result = (await client.call("turn", session, {
        conversation: session,
        message: "msg_known",
        blocks: [{ type: "text", text: "Known message" }],
        existing: { turn: "turn_prev", row: "row_99" },
      })) as { state: string; proof: string };
      expect(result.state).toBe("started");
      expect(result.proof).toBe("read");
    } finally {
      await server.stop();
      rmSync(socketDir, { recursive: true, force: true });
    }
  });
});
