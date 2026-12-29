import { afterEach, expect, jest, test } from "bun:test";
import { newDpopKey } from "@legion/cipher-client/dpop";
import type { BrokerToken } from "@legion/cipher-client/token-client";
import { turn } from "@legion/test-fixtures/fake-clock";
import type { NatsToken, NatsTokenFunctions } from "../nats-credential";
import type { SessionInfo } from "../transport";
import {
  createTransportPath,
  listTransportSessions,
  type NativePathCapabilities,
  type PathNotice,
  type TransportConnection,
  type TransportFactoryInput,
  tokenPathRequest,
} from "./transport-path";

const key = await newDpopKey();
const capabilities: NativePathCapabilities = {
  host: "claude",
  durableRecords: true,
  confirmsDurableWrites: true,
  removalRequestsAndReports: true,
  library: { roleMail: true, sessionMailR7ToR11: true },
  listenerSocket: false,
  codexTakeBackApproved: false,
};
const authority: NonNullable<BrokerToken["authority"]> = {
  scope: "",
  read_only: false,
  approve_only: false,
  projects: ["EXAMPLE"],
  binding_generation: 0,
  on_behalf_of: "service:example",
};
let number = 0;
function token(
  path: string,
  pathProblem = "",
  rights: BrokerToken["authority"] = authority
): NatsToken {
  return {
    session: "ses_current",
    key,
    renewsAt: Date.now() + 3_600_000,
    token: {
      accessToken: `token-${++number}`,
      tokenType: "DPoP",
      expiresAt: new Date(Date.now() + 7_200_000),
      credentialId: "credential",
      credentialExpiresAt: null,
      scope: "",
      approveRequest: null,
      path,
      pathProblem,
      authority: rights,
    },
  };
}

afterEach(() => jest.useRealTimers());

function rig(
  options: {
    readonly pending?: boolean;
    readonly capabilities?: NativePathCapabilities;
    readonly noBroker?: boolean;
  } = {}
) {
  const answers: (NatsToken | Error)[] = [];
  const notices: PathNotice[] = [];
  const errors: unknown[] = [];
  const events: string[] = [];
  let held: NatsToken | undefined;
  let closeGate: Promise<void> | undefined;
  let closeError: Error | undefined;
  let startError: Error | undefined;
  let startGate: Promise<void> | undefined;
  let admissions = 0;
  const context = { session: "ses_current", roles: ["builder"] };
  const connections: {
    path: "relay" | "native";
    input: TransportFactoryInput<typeof context>;
    frames: number[][];
    order(value: number): void;
    closes: number;
  }[] = [];
  const start = async (path: "relay" | "native", input: TransportFactoryInput<typeof context>) => {
    expect(input.context).toBe(context);
    events.push(`start ${path}`);
    await startGate;
    if (startError !== undefined) throw startError;
    let takeOrder: ((order: Uint8Array) => void) | undefined;
    const row = {
      path,
      input,
      frames: [] as number[][],
      order: (value: number) => takeOrder?.(Uint8Array.of(value)),
      closes: 0,
    };
    connections.push(row);
    const connection: TransportConnection = {
      close: async () => {
        row.closes++;
        events.push(`close ${path}`);
        await closeGate;
        if (closeError !== undefined) throw closeError;
        events.push(`closed ${path}`);
      },
      sendFrame: (frame) => {
        row.frames.push([...frame]);
        return true;
      },
      onOrder: (take) => {
        takeOrder = take;
      },
    };
    input.connection(true);
    return connection;
  };
  const broker = {
    trade: async () => {
      const answer = answers.shift();
      if (answer instanceof Error) throw answer;
      if (answer !== undefined) held = answer;
      if (held === undefined) throw new Error("no token answer");
      return held;
    },
    held: () => held,
    drop: (snapshot: NatsToken) => {
      if (held === snapshot) held = undefined;
    },
    admitted: () => {
      admissions++;
    },
  };
  const controller = createTransportPath({
    context,
    capabilities: options.capabilities ?? capabilities,
    firstConnectionStands: false,
    deliveryModes: options.pending
      ? { kind: "pending" }
      : { kind: "known", takes: ["aside", "steer"] },
    ...(options.noBroker ? {} : { broker }),
    startRelay: (input) => start("relay", input),
    startNative: (input) => start("native", input),
    tell: (notice) => notices.push(notice),
    onError: (error) => errors.push(error),
    random: () => 0,
  });
  const trades: Promise<unknown>[] = [];
  const trade = (at: number, answer: NatsToken | Error) => {
    answers.push(answer);
    const connection = connections[at];
    if (connection?.input.tokens === undefined) throw new Error("no token functions");
    const life = new AbortController();
    const work = connection.input.tokens.trade(life.signal);
    trades.push(work.catch(() => {}));
    return { work, end: () => life.abort() };
  };
  return {
    controller,
    answers,
    notices,
    errors,
    events,
    connections,
    trade,
    get admissions() {
      return admissions;
    },
    get tokens(): NatsTokenFunctions {
      const functions = connections.at(-1)?.input.tokens;
      if (functions === undefined) throw new Error("no connection token functions");
      return functions;
    },
    get held() {
      return held;
    },
    set closeGate(value: Promise<void> | undefined) {
      closeGate = value;
    },
    set closeError(value: Error | undefined) {
      closeError = value;
    },
    set startError(value: Error | undefined) {
      startError = value;
    },
    set startGate(value: Promise<void> | undefined) {
      startGate = value;
    },
    close: async () => {
      await controller.close();
      await Promise.all(trades);
    },
  };
}

test.each([
  ["", "", null, "relay"],
  ["legacy", "", null, "relay"],
  ["native", "", authority, "native"],
  ["native", "program_too_old", authority, "native"],
  ["", "try_again", authority, undefined],
  ["native", "", null, undefined],
  ["future", "", authority, undefined],
] as const)(
  "an initial answer %s / %s starts only its selectable path",
  async (path, problem, rights, expected) => {
    const host = rig();
    host.answers.push(token(path, problem, rights));
    await host.controller.start();
    expect(host.connections.map(({ path }) => path)).toEqual(
      expected === undefined ? [] : [expected]
    );
    expect(host.notices).toHaveLength(expected === undefined ? 1 : 0);
    await host.close();
  }
);

test("the relay receives pathless renewals, but native holds them until the trade ends", async () => {
  const relay = rig();
  relay.answers.push(token(""));
  await relay.controller.start();
  const renewal = token("");
  expect(await relay.trade(0, renewal).work).toBe(renewal);
  expect(relay.tokens.held("ses_current")).toBe(renewal);
  await relay.close();

  const native = rig();
  native.answers.push(token("native"));
  await native.controller.start();
  const blocked = native.trade(0, token(""));
  let settled = false;
  void blocked.work.then(
    () => {
      settled = true;
    },
    () => {
      settled = true;
    }
  );
  await turn();
  expect(settled).toBe(false);
  expect(native.tokens.held("ses_current")).toBeUndefined();
  expect(native.connections[0]?.closes).toBe(0);
  expect(native.notices).toEqual([]);
  blocked.end();
  await expect(blocked.work).rejects.toThrow();
  await native.close();
});

test.each(["relay", "native"] as const)(
  "incomplete answers never reach an up %s, but close it while down",
  async (path) => {
    jest.useFakeTimers();
    const host = rig();
    host.answers.push(token(path === "relay" ? "legacy" : "native"));
    await host.controller.start();
    const blocked = host.trade(0, token("", "try_again"));
    await turn();
    expect(host.connections[0]?.closes).toBe(0);
    expect(host.tokens.held("ses_current")).toBeUndefined();
    expect(host.notices).toEqual([]);
    host.answers.push(token("native", "", null));
    host.connections[0]?.input.connection(false);
    jest.advanceTimersByTime(30_000);
    await turn();
    expect(host.connections[0]?.closes).toBe(1);
    expect(host.notices.map(({ kind }) => kind)).toEqual(["unknown"]);
    blocked.end();
    await host.close();
  }
);

test("a selectable change closes the old path before starting the other without awaiting its trade", async () => {
  const host = rig();
  host.answers.push(token("legacy"));
  await host.controller.start();
  const gate = Promise.withResolvers<void>();
  host.closeGate = gate.promise;
  const change = host.trade(0, token("native"));
  await turn();
  expect(host.events).toEqual(["start relay", "close relay"]);
  expect(host.controller.sendFrame(Uint8Array.of(1))).toBe(false);
  gate.resolve();
  await turn();
  expect(host.events).toEqual(["start relay", "close relay", "closed relay", "start native"]);
  await expect(change.work).rejects.toThrow();
  await host.close();
});

test("pending modes keep relay, and current native presence reads changes without a restart", async () => {
  const host = rig({ pending: true });
  host.answers.push(token("legacy"));
  await host.controller.start();
  const blocked = host.trade(0, token("native"));
  await turn();
  expect(host.connections[0]?.closes).toBe(0);
  await host.controller.setDeliveryModes({ kind: "known", takes: ["aside", "btw", "steer"] });
  expect(host.connections.map(({ path }) => path)).toEqual(["relay", "native"]);
  const native = host.connections[1];
  expect(native?.input.takes()).toEqual(["aside", "btw", "steer"]);
  await host.controller.setDeliveryModes({ kind: "pending" });
  expect(native?.input.takes()).toEqual(["aside", "btw", "steer"]);
  await host.controller.setDeliveryModes({ kind: "known", takes: ["steer"] });
  expect(native?.input.takes()).toEqual(["steer"]);
  expect(native?.closes).toBe(0);
  await expect(blocked.work).rejects.toThrow();
  await host.close();
});

test("a same-path drop retains the factory object and a trade failure leaves it alone", async () => {
  const host = rig();
  host.answers.push(token("native"));
  await host.controller.start();
  const first = host.connections[0];
  first?.input.connection(false);
  const next = token("native");
  expect(await host.trade(0, next).work).toBe(next);
  first?.input.connection(true);
  await expect(host.trade(0, new Error("broker away")).work).rejects.toThrow("broker away");
  expect(host.connections).toHaveLength(1);
  expect(first?.closes).toBe(0);
  expect(host.controller.status()).toEqual({ kind: "connected", path: "native" });
  await host.close();
});

test("native switches to relay for a pathless answer only after its connection drops", async () => {
  const host = rig();
  host.answers.push(token("native"));
  await host.controller.start();
  host.connections[0]?.input.connection(false);
  const changed = host.trade(0, token("", "", null));
  await turn();
  expect(host.connections.map(({ path }) => path)).toEqual(["native", "relay"]);
  await expect(changed.work).rejects.toThrow();
  await host.close();
});

test("a close failure cannot overlap paths and session close can retry", async () => {
  jest.useFakeTimers();
  const host = rig();
  host.answers.push(token("legacy"));
  await host.controller.start();
  host.closeError = new Error("close refused");
  const changed = host.trade(0, token("native"));
  await turn();
  expect(host.connections).toHaveLength(1);
  expect(host.controller.status().kind).toBe("close-failed");
  await expect(host.controller.close()).rejects.toThrow("close refused");
  host.closeError = undefined;
  await host.close();
  expect(host.connections[0]?.closes).toBe(3);
  expect(host.controller.status()).toEqual({ kind: "closed" });
  await expect(changed.work).rejects.toThrow();
});

test("first dial failures back off, and an immediate up/down never creates another factory", async () => {
  jest.useFakeTimers();
  const host = rig();
  host.answers.push(token("legacy"));
  host.startError = new Error("dial failed");
  await host.controller.start();
  expect(host.events).toHaveLength(1);
  jest.advanceTimersByTime(1_999);
  await turn();
  expect(host.events).toHaveLength(1);
  jest.advanceTimersByTime(1);
  await turn();
  expect(host.events).toHaveLength(2);
  host.startError = undefined;
  jest.advanceTimersByTime(4_000);
  await turn();
  expect(host.connections).toHaveLength(1);
  host.connections[0]?.input.connection(false);
  jest.advanceTimersByTime(20_000);
  await turn();
  expect(host.connections).toHaveLength(1);
  await host.close();
});

test.each(["trade", "factory", "modes", "close"] as const)(
  "a two-minute %s outage reports its elapsed recovery or end",
  async (failure) => {
    jest.useFakeTimers();
    const host = rig({ pending: failure === "modes" });
    host.answers.push(failure === "trade" ? new Error("broker away") : token("native"));
    if (failure === "factory") host.startError = new Error("library unavailable");
    await host.controller.start();
    let blocked: { readonly work: Promise<NatsToken>; readonly end: () => void } | undefined;
    if (failure === "close") {
      host.closeError = new Error("close unavailable");
      blocked = host.trade(0, token("legacy"));
      await turn();
    }
    jest.advanceTimersByTime(120_000);
    await turn();
    expect(host.notices.filter(({ kind }) => kind === "silent")).toHaveLength(1);
    host.closeError = undefined;
    await host.close();
    const last = host.notices.at(-1);
    expect(last?.kind).toBe("ended");
    if (last?.kind === "ended") expect(last.elapsedMs).toBeGreaterThanOrEqual(120_000);
    if (blocked !== undefined) await expect(blocked.work).rejects.toThrow();
  }
);

test("an outage recovers once, and stale live-view callbacks cannot reach the next path", async () => {
  jest.useFakeTimers();
  const host = rig();
  host.answers.push(token("legacy"));
  await host.controller.start();
  const orders: number[][] = [];
  host.controller.onOrder((order) => orders.push([...order]));
  host.controller.sendFrame(Uint8Array.of(1));
  host.connections[0]?.order(11);
  host.connections[0]?.input.connection(false);
  jest.advanceTimersByTime(120_000);
  await turn();
  host.connections[0]?.input.connection(true);
  expect(host.notices.map(({ kind }) => kind)).toEqual(["silent", "recovered"]);
  const changed = host.trade(0, token("native"));
  await turn();
  host.connections[0]?.order(99);
  host.connections[0]?.input.connection(false);
  host.connections[1]?.order(12);
  host.controller.sendFrame(Uint8Array.of(2));
  expect(orders).toEqual([[11], [12]]);
  expect(host.connections.map(({ frames }) => frames)).toEqual([[[1]], [[2]]]);
  expect(host.controller.status()).toEqual({ kind: "connected", path: "native" });
  expect(host.admissions).toBe(1);
  await expect(changed.work).rejects.toThrow();
  await host.close();
});

test("replacement requests keep only the newest sixteen unanswered predecessors before admission", () => {
  const replaced = [
    { session: "newest" },
    { session: "answered", answer: "taken" },
    ...Array.from({ length: 18 }, (_, i) => ({ session: `old-${i}` })),
  ];
  expect(
    tokenPathRequest({ capabilities, firstConnectionStands: false, replaced }).replaces
  ).toEqual([
    "newest",
    "old-0",
    "old-1",
    "old-2",
    "old-3",
    "old-4",
    "old-5",
    "old-6",
    "old-7",
    "old-8",
    "old-9",
    "old-10",
    "old-11",
    "old-12",
    "old-13",
    "old-14",
  ]);
  expect(
    tokenPathRequest({ capabilities, firstConnectionStands: true, replaced }).replaces
  ).toBeUndefined();
});

test.each([
  ["records", { durableRecords: false }],
  ["durable writes", { confirmsDurableWrites: false }],
  ["R6", { removalRequestsAndReports: false }],
  ["role mail", { library: { roleMail: false, sessionMailR7ToR11: true } }],
  ["session mail", { library: { roleMail: true, sessionMailR7ToR11: false } }],
  ["listener socket", { listenerSocket: true }],
  ["Codex", { host: "codex" }],
] as const)(
  "a build missing %s advertises relay alone and cannot start native",
  async (_name, missing) => {
    const available = { ...capabilities, ...missing };
    expect(
      tokenPathRequest({
        capabilities: available,
        firstConnectionStands: false,
        replaced: [],
      }).paths
    ).toEqual(["legacy"]);
    const host = rig({ capabilities: available });
    host.answers.push(token("native"));
    await host.controller.start();
    expect(host.controller.status().kind).toBe("unavailable");
    expect(host.connections).toEqual([]);
    expect(host.notices).toHaveLength(1);
    await host.close();
  }
);

test("only an approved Codex take-back decision permits native capability", async () => {
  const available: NativePathCapabilities = {
    ...capabilities,
    host: "codex",
    codexTakeBackApproved: true,
  };
  expect(
    tokenPathRequest({
      capabilities: available,
      firstConnectionStands: false,
      replaced: [],
    }).paths
  ).toEqual(["legacy", "native"]);
  const host = rig({ capabilities: available });
  host.answers.push(token("native"));
  await host.controller.start();
  expect(host.connections.map(({ path }) => path)).toEqual(["native"]);
  await host.close();
});

test("a session without a broker starts only the relay and trades nothing", async () => {
  const host = rig({ noBroker: true, pending: true });
  await host.controller.start();
  expect(host.connections.map(({ path }) => path)).toEqual(["relay"]);
  expect(host.connections[0]?.input.tokens).toBeUndefined();
  expect(host.admissions).toBe(0);
  await host.close();
});

test("closing during an unfinished start closes that connection and starts nothing else", async () => {
  const host = rig();
  const opening = Promise.withResolvers<void>();
  host.startGate = opening.promise;
  host.answers.push(token("native"));
  const started = host.controller.start();
  await turn();
  const closed = host.controller.close();
  opening.resolve();
  await started;
  await closed;
  expect(host.controller.status()).toEqual({ kind: "closed" });
  expect(host.events).toEqual(["start native", "close native", "closed native"]);
  expect(host.admissions).toBe(0);
});

test("a native-free listener list warns that missing sessions can still be live", async () => {
  let sessions: readonly SessionInfo[] = [];
  const listener = { listSessions: async () => sessions };
  const nativeSession = (session: SessionInfo) => session.delivery === "native";
  const empty = await listTransportSessions(listener, nativeSession);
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
  sessions = [native];
  expect(await listTransportSessions(listener, nativeSession)).toEqual({ sessions });
});

test("a recovered connection allows the same reason to be told for a later outage", async () => {
  jest.useFakeTimers();
  const host = rig();
  host.answers.push(token("", "try_again"));
  await host.controller.start();
  expect(host.notices.map(({ kind }) => kind)).toEqual(["unknown"]);
  host.answers.push(token("legacy"));
  jest.advanceTimersByTime(30_000);
  await turn();
  expect(host.controller.status()).toEqual({ kind: "connected", path: "relay" });
  host.connections[0]?.input.connection(false);
  const blocked = host.trade(0, token("", "try_again"));
  await turn();
  expect(host.notices.map(({ kind }) => kind)).toEqual(["unknown", "unknown"]);
  await host.close();
  await expect(blocked.work).rejects.toThrow();
});

test("a redial discards a held incomplete answer and clears its retry after a fresh selection", async () => {
  jest.useFakeTimers();
  const host = rig();
  const first = token("native");
  host.answers.push(first);
  await host.controller.start();
  const blockedAnswer = token("");
  const blocked = host.trade(0, blockedAnswer);
  await turn();
  expect(host.tokens.held("ses_current")).toBeUndefined();
  host.tokens.drop(first);
  expect(host.held).toBeUndefined();
  const fresh = token("native");
  host.answers.push(fresh);
  expect(await host.tokens.trade()).toBe(fresh);
  expect(host.tokens.held("ses_current")).toBe(fresh);
  host.connections[0]?.input.connection(true);
  jest.advanceTimersByTime(30_000);
  await turn();
  expect(host.tokens.held("ses_current")).toBe(fresh);
  expect(host.connections).toHaveLength(1);
  expect(host.connections[0]?.closes).toBe(0);
  blocked.end();
  await expect(blocked.work).rejects.toThrow();
  await host.close();
});

test("a stale connection cannot drop the current path's held token", async () => {
  const host = rig();
  host.answers.push(token("legacy"));
  await host.controller.start();
  const previous = host.tokens;
  const next = token("native");
  const changed = host.trade(0, next);
  await turn();
  await expect(changed.work).rejects.toThrow();
  previous.drop(next);
  expect(host.tokens.held("ses_current")).toBe(next);
  expect(host.controller.status()).toEqual({ kind: "connected", path: "native" });
  await host.close();
});

test("a new path answer can choose relay while initial native delivery modes remain pending", async () => {
  jest.useFakeTimers();
  const host = rig({ pending: true });
  host.answers.push(token("native"));
  await host.controller.start();
  expect(host.connections).toEqual([]);
  host.answers.push(token("legacy"));
  jest.advanceTimersByTime(30_000);
  await turn();
  expect(host.connections.map(({ path }) => path)).toEqual(["relay"]);
  expect(host.controller.status()).toEqual({ kind: "connected", path: "relay" });
  await host.close();
});
