import { expect, test } from "bun:test";
import type { BrokerToken } from "@legion/cipher-client/token-client";
import { turn } from "@legion/test-fixtures/fake-clock";
import type { SessionInfo } from "../transport";
import {
  createTransportPath,
  type NativePathCapabilities,
  type PathToken,
  type TokenPathRequest,
  type TokenReplacement,
  type TransportConnection,
  tokenPathRequest,
} from "./transport-path";

const capable: NativePathCapabilities = {
  host: "pi",
  durableRecords: true,
  confirmsDurableWrites: true,
  removalRequestsAndReports: true,
  library: { roleMail: true, sessionMailR7ToR11: true },
  listenerSocket: false,
  codexTakeBackApproved: false,
};

const rights: NonNullable<BrokerToken["authority"]> = {
  scope: "",
  read_only: false,
  approve_only: false,
  projects: ["EXAMPLE"],
  binding_generation: 0,
  on_behalf_of: "service:example",
};

interface Token extends PathToken {
  readonly number: number;
}

interface TestConnection {
  readonly path: "relay" | "native";
  readonly port: TransportConnection<Token>;
  readonly frames: number[][];
  readonly tokens: (Token | undefined)[];
  order(value: number): void;
  disconnect(): void;
}

function answer(
  path: string,
  pathProblem = "",
  authority: BrokerToken["authority"] = rights,
  number = 1
): Token {
  return { token: { path, pathProblem, authority }, number };
}

function rig(
  options: {
    capabilities?: NativePathCapabilities;
    noBroker?: boolean;
    pendingModes?: boolean;
    firstConnectionStands?: boolean;
    replaced?: readonly TokenReplacement[];
  } = {}
) {
  const context = { session: { id: "ses_current" }, roles: [{ role: "builder" }] };
  const answers: (Token | Error)[] = [];
  const requests: TokenPathRequest[] = [];
  const freshReads: boolean[] = [];
  const notices: string[] = [];
  const errors: unknown[] = [];
  const events: string[] = [];
  const connections: TestConnection[] = [];
  const retries = new Set<() => void>();
  let admitted = 0;
  let live = 0;
  let maximum = 0;
  let closeGate: Promise<void> | undefined;
  let startGate: Promise<void> | undefined;
  let closeError: Error | undefined;
  let readyGate: Promise<void> | undefined;
  let startError: Error | undefined;
  let sessions: readonly SessionInfo[] = [];
  function connection(path: "relay" | "native", token: Token | undefined): TestConnection {
    const ended = Promise.withResolvers<void>();
    const frames: number[][] = [];
    const tokens = [token];
    let takeOrder: ((order: Uint8Array) => void) | undefined;
    let closed = false;
    const port: TransportConnection<Token> = {
      ready: readyGate ?? Promise.resolve(),
      closed: ended.promise,
      close: async () => {
        events.push(`close ${path}`);
        await closeGate;
        if (closeError !== undefined) throw closeError;
        if (!closed) {
          closed = true;
          live--;
          ended.resolve();
          events.push(`closed ${path}`);
        }
      },
      updateToken: (next) => {
        tokens.push(next);
      },
      sendFrame: (frame) => {
        if (closed) throw new Error("a closed connection sent a frame");
        frames.push([...frame]);
        return true;
      },
      onOrder: (take) => {
        takeOrder = take;
      },
    };
    return {
      path,
      port,
      frames,
      tokens,
      order: (value: number) => takeOrder?.(Uint8Array.of(value)),
      disconnect: () => {
        if (!closed) {
          closed = true;
          live--;
        }
        ended.resolve();
      },
    };
  }
  const start = async (
    path: "relay" | "native",
    token: Token | undefined,
    given: typeof context
  ) => {
    expect(given).toBe(context);
    events.push(`start ${path}`);
    await startGate;
    if (startError !== undefined) throw startError;
    live++;
    maximum = Math.max(maximum, live);
    const made = connection(path, token);
    connections.push(made);
    return made.port;
  };
  const takes: unknown[] = [];
  const listener = {
    send: async () => "sent by listener",
    publish: async () => "published by listener",
    listSessions: async () => sessions,
  };
  const selector = createTransportPath({
    context,
    capabilities: options.capabilities ?? capable,
    firstConnectionStands: options.firstConnectionStands ?? false,
    replaced: options.replaced ?? [],
    deliveryModes: options.pendingModes
      ? { kind: "pending" }
      : { kind: "known", takes: ["aside", "steer"] },
    broker: options.noBroker
      ? undefined
      : {
          read: async (
            request: TokenPathRequest,
            _signal: AbortSignal,
            fresh: boolean
          ): Promise<Token> => {
            requests.push(request);
            freshReads.push(fresh);
            const next = answers.shift();
            if (next === undefined) throw new Error("no scripted token answer");
            if (next instanceof Error) throw next;
            return next;
          },
          admitted: () => {
            admitted++;
          },
        },
    startRelay: ({ token, context: given }) => start("relay", token, given),
    startNative: ({ token, context: given, takes: modes }) => {
      takes.push(modes);
      return start("native", token, given);
    },
    listener,
    isNativeSession: (session) => session.delivery === "native",
    tell: (notice) => notices.push(notice.text),
    onError: (error) => errors.push(error),
    scheduleRetry: (retry) => {
      retries.add(retry);
      return () => {
        retries.delete(retry);
      };
    },
  });
  return {
    selector,
    answers,
    requests,
    freshReads,
    notices,
    errors,
    events,
    connections,
    takes,
    listener,
    get admitted() {
      return admitted;
    },
    get maximum() {
      return maximum;
    },
    get retryCount() {
      return retries.size;
    },
    set closeGate(gate: Promise<void> | undefined) {
      closeGate = gate;
    },
    set startGate(gate: Promise<void> | undefined) {
      startGate = gate;
    },
    set closeError(error: Error | undefined) {
      closeError = error;
    },
    set readyGate(gate: Promise<void> | undefined) {
      readyGate = gate;
    },
    set startError(error: Error | undefined) {
      startError = error;
    },
    set sessions(value: readonly SessionInfo[]) {
      sessions = value;
    },
    retry: async () => {
      for (const retry of [...retries]) {
        retries.delete(retry);
        retry();
      }
      await turn();
    },
  };
}

test("native waits for known delivery modes and reads the token again when they become known", async () => {
  const host = rig({ pendingModes: true });
  host.answers.push(answer("native"), answer("native", "", rights, 2));
  await host.selector.start();
  expect(host.selector.status()).toEqual({ kind: "waiting-modes", path: "native" });
  expect(host.connections).toHaveLength(0);
  expect(host.notices).toEqual([]);
  await host.selector.setDeliveryModes({ kind: "known", takes: ["aside", "btw", "steer"] });
  expect(host.requests).toHaveLength(2);
  expect(host.takes).toEqual([["aside", "btw", "steer"]]);
  expect(host.connections[0]?.tokens[0]?.number).toBe(2);
  await host.selector.close();
});

test.each([
  ["old sign-in", answer("", "", null), "connected", "relay"],
  ["relay", answer("legacy", "", null), "connected", "relay"],
  ["native", answer("native"), "connected", "native"],
  ["native with a problem too", answer("native", "program_too_old"), "connected", "native"],
  ["reason instead of path", answer("", "try_again"), "unknown", undefined],
  ["native without rights", answer("native", "", null), "unknown", undefined],
  ["unknown future path", answer("future"), "unknown", undefined],
] as const)("token answer: %s", async (_name, token, kind, path) => {
  const host = rig();
  host.answers.push(token);
  await host.selector.start();
  expect(host.selector.status().kind).toBe(kind);
  expect(host.connections.map((connection) => connection.path)).toEqual(path ? [path] : []);
  expect(host.notices).toHaveLength(kind === "unknown" ? 1 : 0);
  expect(host.retryCount).toBe(kind === "unknown" ? 1 : 0);
  await host.selector.close();
});

test("a session without a broker starts only the relay and trades nothing", async () => {
  const host = rig({ noBroker: true, pendingModes: true });
  await host.selector.start();
  expect(host.requests).toEqual([]);
  expect(host.connections.map((connection) => connection.path)).toEqual(["relay"]);
  expect(host.takes).toEqual([]);
  await host.selector.close();
});

test("a failed trade stays disconnected, then retries without a relay fallback", async () => {
  const host = rig();
  host.answers.push(new Error("the broker is away"), answer("native"));
  await host.selector.start();
  expect(host.selector.status()).toEqual({ kind: "disconnected" });
  expect(host.connections).toEqual([]);
  expect(host.retryCount).toBe(1);
  await host.retry();
  expect(host.connections.map((connection) => connection.path)).toEqual(["native"]);
  await host.selector.close();
});

test("unknown path and missing rights each tell once while asking again, then start when answered", async () => {
  const host = rig();
  host.answers.push(
    answer("", "try_again"),
    answer("", "try_again"),
    answer("native", "", null),
    answer("native", "", null),
    answer("native")
  );
  await host.selector.start();
  await host.retry();
  expect(host.notices).toHaveLength(1);
  await host.retry();
  await host.retry();
  expect(host.notices).toHaveLength(2);
  expect(host.connections).toEqual([]);
  await host.retry();
  expect(host.connections.map((connection) => connection.path)).toEqual(["native"]);
  expect(host.retryCount).toBe(0);
  await host.selector.close();
});

test.each(["relay", "native"] as const)(
  "failed and pathless renewals keep a running %s until it disconnects",
  async (path) => {
    const host = rig();
    const initial = answer(path === "relay" ? "legacy" : "native");
    host.answers.push(
      initial,
      new Error("renewal failed"),
      answer("", "", null),
      answer("", "try_again")
    );
    await host.selector.start();
    const connection = host.connections[0];
    await host.selector.renew();
    await host.selector.renew();
    await host.selector.renew();
    host.answers.push(answer("native", "", null), answer("future"));
    await host.selector.renew();
    await host.selector.renew();
    expect(host.connections).toHaveLength(1);
    expect(connection?.tokens).toEqual([initial]);
    expect(host.selector.status()).toEqual({ kind: "connected", path });
    host.answers.push(new Error("new trade failed"));
    connection?.disconnect();
    await turn();
    expect(host.selector.status()).toEqual({ kind: "disconnected" });
    expect(host.requests).toHaveLength(7);
    host.answers.push(answer("native"));
    await host.retry();
    expect(host.selector.status()).toEqual({ kind: "connected", path: "native" });
    await host.selector.close();
  }
);

test("same-path renewal passes the new token object to the existing connection", async () => {
  const host = rig();
  const first = answer("native");
  const renewed = answer("native", "", { ...rights, projects: [] }, 2);
  host.answers.push(first, renewed);
  await host.selector.start();
  await host.selector.renew();
  expect(host.connections).toHaveLength(1);
  expect(host.connections[0]?.tokens).toEqual([first, renewed]);
  expect(host.connections[0]?.tokens[1]).toBe(renewed);
  await host.selector.close();
});

test("path changes wait for close in both directions without overlapping delivery", async () => {
  const host = rig();
  host.answers.push(answer("legacy"), answer("native"), answer("legacy"));
  await host.selector.start();
  const closing = Promise.withResolvers<void>();
  host.closeGate = closing.promise;
  const native = host.selector.renew();
  await turn();
  expect(host.events).toEqual(["start relay", "close relay"]);
  expect(host.selector.sendFrame(Uint8Array.of(1))).toBe(false);
  closing.resolve();
  await native;
  await host.selector.renew();
  expect(host.events).toEqual([
    "start relay",
    "close relay",
    "closed relay",
    "start native",
    "close native",
    "closed native",
    "start relay",
  ]);
  expect(host.maximum).toBe(1);
  await host.selector.close();
});

test("a close that fails cannot start the other transport", async () => {
  const host = rig();
  host.answers.push(answer("legacy"), answer("native"), answer("native"));
  await host.selector.start();
  host.closeError = new Error("close did not confirm");
  await expect(host.selector.renew()).rejects.toThrow("close did not confirm");
  expect(host.connections.map((connection) => connection.path)).toEqual(["relay"]);
  host.closeError = undefined;
  await host.selector.reconnect();
  expect(host.connections.map((connection) => connection.path)).toEqual(["relay", "native"]);
  expect(host.maximum).toBe(1);
  await host.selector.close();
});

test("a native start failure is an error, not a relay fallback", async () => {
  const host = rig();
  host.answers.push(answer("native"));
  host.startError = new Error("native could not connect");
  await expect(host.selector.start()).rejects.toThrow("native could not connect");
  expect(host.events).toEqual(["start native"]);
  expect(host.connections).toEqual([]);
  host.startError = undefined;
  await host.selector.close();
});

test("closing during an unfinished start closes that connection and starts nothing else", async () => {
  const host = rig();
  const opening = Promise.withResolvers<void>();
  host.startGate = opening.promise;
  host.answers.push(answer("native"));
  const started = host.selector.start();
  await turn();
  const closed = host.selector.close();
  opening.resolve();
  await started;
  await closed;
  expect(host.selector.status()).toEqual({ kind: "closed" });
  expect(host.events).toEqual(["start native", "close native", "closed native"]);
  expect(host.admitted).toBe(0);
});

test.each([
  ["records", { durableRecords: false }],
  ["durable writes", { confirmsDurableWrites: false }],
  ["R6", { removalRequestsAndReports: false }],
  ["role mail", { library: { roleMail: false, sessionMailR7ToR11: true } }],
  ["session mail", { library: { roleMail: true, sessionMailR7ToR11: false } }],
  ["listener socket", { listenerSocket: true }],
  ["Codex", { host: "codex" as const }],
] as const)(
  "a build missing %s advertises relay alone and cannot start native",
  async (_name, missing) => {
    const capabilities = { ...capable, ...missing };
    expect(
      tokenPathRequest({ capabilities, firstConnectionStands: false, replaced: [] }).paths
    ).toEqual(["legacy"]);
    const host = rig({ capabilities });
    host.answers.push(answer("native"));
    await host.selector.start();
    expect(host.selector.status().kind).toBe("unavailable");
    expect(host.connections).toEqual([]);
    expect(host.notices).toHaveLength(1);
    await host.selector.close();
  }
);

test("only an approved Codex take-back decision permits native capability", () => {
  expect(
    tokenPathRequest({
      capabilities: { ...capable, host: "codex", codexTakeBackApproved: true },
      firstConnectionStands: false,
      replaced: [],
    }).paths
  ).toEqual(["legacy", "native"]);
});

test("replacements retain unanswered history, newest first, and stop at sixteen until admission", async () => {
  const replaced = [
    { session: "ses_newest" },
    { session: "ses_answered", answer: { answer: "taken" } },
    ...Array.from({ length: 18 }, (_, i) => ({ session: `ses_${18 - i}` })),
  ];
  const host = rig({ replaced });
  host.answers.push(answer("", "try_again"), answer("native"), answer("native"));
  await host.selector.start();
  expect(host.requests[0]?.replaces).toEqual([
    "ses_newest",
    "ses_18",
    "ses_17",
    "ses_16",
    "ses_15",
    "ses_14",
    "ses_13",
    "ses_12",
    "ses_11",
    "ses_10",
    "ses_9",
    "ses_8",
    "ses_7",
    "ses_6",
    "ses_5",
    "ses_4",
  ]);
  await host.retry();
  expect(host.requests[1]?.replaces).toEqual(host.requests[0]?.replaces);
  expect(host.admitted).toBe(1);
  await host.selector.reconnect();
  expect(host.requests[2]?.replaces).toBeUndefined();
  await host.selector.close();
});

test("a resumed admitted session never advertises replacements again", () => {
  expect(
    tokenPathRequest({
      capabilities: capable,
      firstConnectionStands: true,
      replaced: [{ session: "ses_old" }],
    })
  ).toEqual({ paths: ["legacy", "native"] });
});

test("live-view frames and orders use only the selected connection and ignore a closed path's orders", async () => {
  const host = rig();
  const orders: number[][] = [];
  host.selector.onOrder((order) => orders.push([...order]));
  host.answers.push(answer("legacy"), answer("native"), answer("legacy"));
  expect(host.selector.sendFrame(Uint8Array.of(0))).toBe(false);
  await host.selector.start();
  host.selector.sendFrame(Uint8Array.of(1));
  host.connections[0]?.order(11);
  await host.selector.renew();
  host.selector.sendFrame(Uint8Array.of(2));
  host.connections[0]?.order(99);
  host.connections[1]?.order(12);
  await host.selector.renew();
  host.selector.sendFrame(Uint8Array.of(3));
  host.connections[1]?.order(99);
  host.connections[2]?.order(13);
  expect(host.connections.map((connection) => connection.frames)).toEqual([[[1]], [[2]], [[3]]]);
  expect(orders).toEqual([[11], [12], [13]]);
  expect(host.takes).toHaveLength(1);
  expect(host.selector.listener).toBe(host.listener);
  await host.selector.close();
  expect(host.selector.sendFrame(Uint8Array.of(4))).toBe(false);
});

test("a native-free listener list warns that missing sessions can still be live", async () => {
  const host = rig();
  const empty = await host.selector.listSessions();
  expect(empty.sessions).toEqual([]);
  expect(empty.notice).toContain("missing");
  const native: SessionInfo = {
    session_id: "ses_elsewhere",
    machine_id: "example",
    dir: "/work",
    port: 0,
    title: "example",
    topics: [],
    roles: [],
    capabilities: [],
    self_subscribed: false,
    state: "live",
    delivery: "native",
  };
  host.sessions = [native];
  expect(await host.selector.listSessions()).toEqual({ sessions: [native] });
  await host.selector.close();
});

test("an unanswered native sign-in keeps replacements and can change paths before admission", async () => {
  const host = rig({ replaced: [{ session: "ses_old" }] });
  const ready = Promise.withResolvers<void>();
  host.readyGate = ready.promise;
  host.answers.push(answer("native"), answer("legacy"));
  await host.selector.start();
  expect(host.selector.status()).toEqual({ kind: "connecting", path: "native" });
  expect(host.admitted).toBe(0);
  host.readyGate = undefined;
  await host.selector.renew();
  expect(host.requests.map((request) => request.replaces)).toEqual([["ses_old"], ["ses_old"]]);
  expect(host.selector.status()).toEqual({ kind: "connected", path: "relay" });
  expect(host.admitted).toBe(1);
  ready.resolve();
  await turn();
  expect(host.selector.status()).toEqual({ kind: "connected", path: "relay" });
  expect(host.admitted).toBe(1);
  expect(host.maximum).toBe(1);
  await host.selector.close();
});

test("a reconnect requires a fresh token answer, not the held answer of a renewal", async () => {
  const host = rig();
  host.answers.push(answer("native"), answer("native"), answer("legacy"));
  await host.selector.start();
  await host.selector.renew();
  await host.selector.reconnect();
  expect(host.freshReads).toEqual([true, false, true]);
  expect(host.connections.map((connection) => connection.path)).toEqual(["native", "relay"]);
  await host.selector.close();
});

test("unchanged modes keep native, and a mode that can arrive later is never refused", async () => {
  const host = rig();
  host.answers.push(answer("native"), answer("native"), answer("native"));
  await host.selector.start();
  await host.selector.setDeliveryModes({ kind: "known", takes: ["steer", "aside"] });
  expect(host.connections).toHaveLength(1);
  await host.selector.setDeliveryModes({ kind: "pending" });
  expect(host.selector.status()).toEqual({ kind: "waiting-modes", path: "native" });
  expect(host.connections).toHaveLength(1);
  await host.selector.setDeliveryModes({ kind: "known", takes: ["aside", "btw", "steer"] });
  expect(host.takes).toEqual([
    ["aside", "steer"],
    ["aside", "btw", "steer"],
  ]);
  expect(host.notices).toEqual([]);
  expect(host.maximum).toBe(1);
  await host.selector.close();
});
