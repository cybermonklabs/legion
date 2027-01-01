import { describe, expect, test } from "bun:test";
import {
  declareWait,
  isLauncherManaged,
  LAUNCHER_SOCKET_VARIABLE,
  launcherSocketPath,
  queryAgentIdentity,
} from "../dispatch-launcher-identity";
import type { LauncherSocket, LauncherWireLine } from "../launcher-client";

function fakeSocket(
  respond: (kind: string, fields: Record<string, unknown>) => LauncherWireLine
): LauncherSocket {
  return {
    send(request: Record<string, unknown>) {
      return Promise.resolve(respond(request["kind"] as string, request));
    },
    subscribe() {
      return () => {};
    },
    connect() {},
    destroy() {},
    get connected() {
      return true;
    },
    get destroyed() {
      return false;
    },
    socketPath: "/fake.sock",
  } as unknown as LauncherSocket;
}

function rejectingSocket(error: Error): LauncherSocket {
  return {
    send() {
      return Promise.reject(error);
    },
    subscribe() {
      return () => {};
    },
    connect() {},
    destroy() {},
    get connected() {
      return false;
    },
    get destroyed() {
      return true;
    },
    socketPath: "/fake.sock",
  } as unknown as LauncherSocket;
}

describe("launcherSocketPath", () => {
  test("returns undefined when not set", () => {
    expect(launcherSocketPath({})).toBeUndefined();
  });

  test("returns undefined when empty", () => {
    expect(launcherSocketPath({ [LAUNCHER_SOCKET_VARIABLE]: "" })).toBeUndefined();
  });

  test("returns the path when set", () => {
    expect(launcherSocketPath({ [LAUNCHER_SOCKET_VARIABLE]: "/tmp/sock" })).toBe("/tmp/sock");
  });
});

describe("isLauncherManaged", () => {
  test("false when unset", () => {
    expect(isLauncherManaged({})).toBe(false);
  });

  test("true when set", () => {
    expect(isLauncherManaged({ [LAUNCHER_SOCKET_VARIABLE]: "/tmp/sock" })).toBe(true);
  });
});

describe("queryAgentIdentity", () => {
  test("returns identity fields from an ok answer", async () => {
    const socket = fakeSocket(() => ({
      id: "req-1",
      state: "ok",
      issue: "INFRA-100",
      task_issue: "INFRA-100",
      role: "implementer",
      session: "session-abc",
      attempt: "run-1",
      launch: 1,
      binding_id: "bind-1",
      saved: "/tmp/saved",
    }));

    const identity = await queryAgentIdentity(socket);
    expect(identity.issue).toBe("INFRA-100");
    expect(identity.role).toBe("implementer");
    expect(identity.session).toBe("session-abc");
    expect(identity.attempt).toBe("run-1");
    expect(identity.launch).toBe(1);
    expect(identity.binding_id).toBe("bind-1");
    expect(identity.saved).toBe("/tmp/saved");
  });

  test("throws on a non-ok state", async () => {
    const socket = fakeSocket(() => ({
      id: "req-1",
      state: "refused",
    }));

    await expect(queryAgentIdentity(socket)).rejects.toThrow("refused");
  });

  test("throws when socket is destroyed (kill before request)", async () => {
    const socket = rejectingSocket(new Error("launcher socket destroyed"));
    await expect(queryAgentIdentity(socket)).rejects.toThrow("destroyed");
  });

  test("throws on connection loss (kill during request)", async () => {
    const socket = rejectingSocket(new Error("launcher socket /tmp/test.sock closed"));
    await expect(queryAgentIdentity(socket)).rejects.toThrow("closed");
  });
});

describe("declareWait", () => {
  test("rejects the obsolete launcher answer", async () => {
    const socket = fakeSocket((_kind, _fields) => ({
      id: "req-1",
      state: "answered",
      status: 200,
      body: '{"ok":true}',
    }));

    await expect(declareWait(socket, "wait-key-1")).rejects.toThrow(
      "declare-wait refused: answered"
    );
  });

  test("returns saved when no immediate answer", async () => {
    const socket = fakeSocket(() => ({
      id: "req-1",
      state: "saved",
    }));

    const result = await declareWait(socket, "wait-key-2");
    expect(result.state).toBe("saved");
  });

  test("throws when socket is destroyed (kill)", async () => {
    const socket = rejectingSocket(new Error("launcher socket destroyed"));
    await expect(declareWait(socket, "wait-key-3")).rejects.toThrow("destroyed");
  });
});
