import { afterEach, expect, jest, test } from "bun:test";
import type { BrokerToken } from "@legion/cipher-client/token-client";
import { TradeRetryingError } from "@legion/cipher-client/token-errors";
import { decodeSignInAuthority } from "@legion/contracts/envoy-native";
import { turn } from "@legion/test-fixtures/fake-clock";
import { NATIVE_CAPABLE, NATIVE_SERVERS, pathToken } from "../../test/native/path-token";
import type { NatsToken, NatsTokenFunctions } from "../nats-credential";
import {
  createTransportPath,
  type NativePathCapabilities,
  noPathYet,
  type PathNotice,
  type TransportConnection,
  type TransportFactoryInput,
  tokenPathRequest,
} from "./transport-path";

const authority: BrokerToken["authority"] =
  decodeSignInAuthority(
    JSON.stringify({
      authority: {
        scope: "named",
        read_only: false,
        approve_only: false,
        projects: ["EXAMPLE"],
        binding_generation: 0,
        on_behalf_of: "service:example",
      },
    })
  ) ?? null;
let number = 0;
function token(
  path: string,
  pathProblem = "",
  rights: BrokerToken["authority"] = authority
): NatsToken {
  const given = pathToken(`token-${++number}`, path, pathProblem);
  return { ...given, session: "ses_current", token: { ...given.token, authority: rights } };
}

afterEach(() => jest.useRealTimers());

async function pass(ms: number): Promise<void> {
  for (let left = ms; left > 0; left -= 1_000) {
    jest.advanceTimersByTime(1_000);
    await turn();
  }
}

function rig(
  options: {
    readonly pending?: boolean;
    readonly capabilities?: NativePathCapabilities;
  } = {}
) {
  const answers: (NatsToken | Error)[] = [];
  const notices: PathNotice[] = [];
  const errors: unknown[] = [];
  const events: string[] = [];
  let held: NatsToken | undefined;
  let isRenewalDue = false;
  let mints = 0;
  let requests = 0;
  let tradeGate: Promise<void> | undefined;
  let closeGate: Promise<void> | undefined;
  let closeError: Error | undefined;
  let startError: Error | undefined;
  let startGate: Promise<void> | undefined;
  let orderError: Error | undefined;
  let standsAtOnce = true;
  let admissions = 0;
  const context = { session: "ses_current", roles: ["builder"] };
  const connections: {
    input: TransportFactoryInput<typeof context>;
    frames: number[][];
    order(value: number): unknown;
    closes: number;
  }[] = [];
  const start = async (input: TransportFactoryInput<typeof context>) => {
    expect(input.context).toBe(context);
    events.push("start");
    await startGate;
    if (startError !== undefined) throw startError;
    let takeOrder: ((order: Uint8Array) => void) | undefined;
    const row = {
      input,
      frames: [] as number[][],
      order: (value: number) => takeOrder?.(Uint8Array.of(value)),
      closes: 0,
    };
    connections.push(row);
    const connection: TransportConnection = {
      close: async () => {
        row.closes++;
        events.push("close");
        await closeGate;
        if (closeError !== undefined) throw closeError;
        events.push("closed");
      },
      sendFrame: (frame) => {
        row.frames.push([...frame]);
        return true;
      },
      onOrder: (take) => {
        if (orderError !== undefined) throw orderError;
        takeOrder = take;
      },
    };
    if (standsAtOnce) input.connection(true);
    return connection;
  };
  const broker = {
    trade: async () => {
      requests++;
      if (held !== undefined && !isRenewalDue) return held;
      isRenewalDue = false;
      mints++;
      await tradeGate;
      const answer = answers.shift() ?? new Error("no token answer");
      held = answer instanceof Error ? undefined : answer;
      if (answer instanceof Error) throw answer;
      return answer;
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
    capabilities: options.capabilities ?? NATIVE_CAPABLE,
    servers: NATIVE_SERVERS,
    firstConnectionStands: false,
    deliveryModes: options.pending
      ? { kind: "pending" }
      : { kind: "known", takes: ["aside", "steer"] },
    broker,
    startNative: start,
    tell: (notice) => notices.push(notice),
    onError: (error) => errors.push(error),
    random: () => 0,
  });
  const trades: Promise<unknown>[] = [];
  const trade = (at: number, answer: NatsToken | Error) => {
    answers.push(answer);
    isRenewalDue = true;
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
    get told() {
      return notices.map(({ kind }) => kind);
    },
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
    set held(answer: NatsToken | undefined) {
      held = answer;
    },
    get requests() {
      return requests;
    },
    get mints() {
      return mints;
    },
    set tradeGate(value: Promise<void> | undefined) {
      tradeGate = value;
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
    set orderError(value: Error | undefined) {
      orderError = value;
    },
    set standsAtOnce(value: boolean) {
      standsAtOnce = value;
    },
    close: async () => {
      await controller.close();
      await Promise.all(trades);
    },
  };
}

test.each([
  ["", "", null, false],
  ["legacy", "", null, false],
  ["legacy", "", authority, false],
  ["native", "", authority, true],
  ["native", "program_too_old", authority, true],
  ["", "try_again", authority, false],
  ["native", "", null, false],
  ["future", "", authority, false],
] as const)(
  "an initial answer %s / %s starts the library only where it names the native path and its rights",
  async (path, problem, rights, starts) => {
    const host = rig();
    host.answers.push(token(path, problem, rights));
    await host.controller.start();
    expect(host.connections).toHaveLength(starts ? 1 : 0);
    expect(host.notices).toHaveLength(starts ? 0 : 1);
    await host.close();
  }
);

test("a pathless renewal is held back until its trade ends", async () => {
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

test(
  "incomplete answers never reach a connection that is up, but close one that is down",
  async () => {
    jest.useFakeTimers();
    const host = rig();
    host.answers.push(token("native"));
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

test("a token for the old path closes the library at once, starts nothing, and says once what to do", async () => {
  jest.useFakeTimers();
  const host = rig();
  host.answers.push(token("native"));
  await host.controller.start();
  const moved = host.trade(0, token("legacy"));
  await turn();
  await expect(moved.work).rejects.toThrow();
  expect(host.events).toEqual(["start", "close", "closed"]);
  expect(host.controller.sendFrame(Uint8Array.of(1))).toBe(false);
  expect(host.controller.status().kind).toBe("unavailable");
  host.answers.push(...Array.from({ length: 4 }, () => token("legacy")));
  await pass(120_000);
  expect(host.events).toEqual(["start", "close", "closed"]);
  expect(host.notices).toEqual([
    {
      kind: "unavailable",
      text:
        "Receiving is off: this session stands on Envoy's old path, through the listener, which this version cannot read. " +
        "Have the session moved to the native path (`envoy-admin session move ses_current --to native`), " +
        "or install the older version of this plugin. Sending still works. The session asks again by itself.",
    },
  ]);
  host.answers.splice(0, host.answers.length, token("native"));
  await pass(30_000);
  expect(host.controller.status()).toEqual({ kind: "connected" });
  expect(host.told).toEqual(["unavailable"]);
  await host.close();
});

test("pending modes hold the start back, and the library reads later modes without a restart", async () => {
  const host = rig({ pending: true });
  host.answers.push(token("native"));
  await host.controller.start();
  expect(host.connections).toEqual([]);
  await host.controller.setDeliveryModes({ kind: "known", takes: ["aside", "btw", "steer"] });
  expect(host.connections).toHaveLength(1);
  const [native] = host.connections;
  expect(native?.input.takes()).toEqual(["aside", "btw", "steer"]);
  await host.controller.setDeliveryModes({ kind: "pending" });
  expect(native?.input.takes()).toEqual(["aside", "btw", "steer"]);
  await host.controller.setDeliveryModes({ kind: "known", takes: ["steer"] });
  expect(native?.input.takes()).toEqual(["steer"]);
  expect(native?.closes).toBe(0);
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
  expect(host.controller.status()).toEqual({ kind: "connected" });
  await host.close();
});

test("a second token that the server refuses leaves the standing connection up", async () => {
  const host = rig();
  host.answers.push(token("native"));
  await host.controller.start();
  const second = token("native");
  expect(await host.trade(0, second).work).toBe(second);
  host.tokens.drop(second);
  expect(host.held).toBeUndefined();
  expect(host.controller.status()).toEqual({ kind: "connected" });
  expect(host.controller.sendFrame(Uint8Array.of(1))).toBe(true);
  const renewal = host.trade(0, token(""));
  await turn();
  expect(host.events).toEqual(["start"]);
  await host.close();
  await expect(renewal.work).rejects.toThrow();
});

test("a close failure starts nothing, and the session close tries it again", async () => {
  jest.useFakeTimers();
  const host = rig();
  host.answers.push(token("native"));
  await host.controller.start();
  host.closeError = new Error("close refused");
  const changed = host.trade(0, token("legacy"));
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

test("a failed close is tried again after a short wait, with the answer in hand", async () => {
  jest.useFakeTimers();
  const host = rig();
  host.answers.push(token("native"));
  await host.controller.start();
  host.closeError = new Error("close refused");
  const moved = host.trade(0, token("legacy"));
  await turn();
  expect(host.controller.status()).toEqual({ kind: "close-failed" });
  host.closeError = undefined;
  await pass(2_000);
  expect(host.events).toEqual(["start", "close", "close", "closed"]);
  expect(host.controller.status().kind).toBe("unavailable");
  expect(host.mints).toBe(2);
  await expect(moved.work).rejects.toThrow();
  await host.close();
});

test("a connection that refuses to give its orders is closed before the next start", async () => {
  jest.useFakeTimers();
  const host = rig();
  host.answers.push(token("native"));
  const ordersRefused = new Error("orders refused");
  const closeRefused = new Error("close refused");
  host.orderError = ordersRefused;
  host.closeError = closeRefused;
  await host.controller.start();
  await turn();
  expect(host.events).toEqual(["start", "close"]);
  expect(host.errors).toEqual([ordersRefused, closeRefused]);
  host.orderError = undefined;
  host.closeError = undefined;
  await pass(2_000);
  expect(host.events).toEqual([
    "start",
    "close",
    "close",
    "closed",
    "start",
  ]);
  expect(host.controller.status()).toEqual({ kind: "connected" });
  await host.close();
});

test("first dial failures back off, and an immediate up/down never creates another factory", async () => {
  jest.useFakeTimers();
  const host = rig();
  host.answers.push(token("native"));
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

test.each(["trade", "factory", "modes"] as const)(
  "two minutes with no transport after a %s failure are told once, and so is their end",
  async (failure) => {
    jest.useFakeTimers({ now: Date.parse("2026-12-29T12:00:00Z") });
    const host = rig({ pending: failure === "modes" });
    if (failure === "trade") host.answers.push(new Error("broker away"));
    else host.answers.push(token("native"));
    if (failure === "modes") {
      host.answers.push(...Array.from({ length: 4 }, () => token("native")));
    }
    if (failure === "factory") host.startError = new Error("library unavailable");
    await host.controller.start();
    await pass(119_000);
    expect(host.told).toEqual([]);
    await pass(1_000);
    expect(host.told).toEqual(["silent"]);
    expect(host.notices[0]?.text).toContain("since 2026-12-29T12:00:00Z.");
    if (failure === "trade") host.answers.push(token("native"));
    host.startError = undefined;
    if (failure === "modes") {
      await host.controller.setDeliveryModes({ kind: "known", takes: ["steer"] });
    }
    await pass(20_000);
    expect(host.controller.status().kind).toBe("connected");
    expect(host.told).toEqual(["silent", "recovered"]);
    await host.close();
    expect(host.told).toEqual(["silent", "recovered"]);
  }
);

test("closing the session during a told silence tells nothing more", async () => {
  jest.useFakeTimers();
  const host = rig();
  host.answers.push(new Error("broker away"));
  await host.controller.start();
  await pass(120_000);
  expect(host.told).toEqual(["silent"]);
  await host.close();
  expect(host.told).toEqual(["silent"]);
});

test.each(["has stood", "has not stood yet"] as const)(
  "three minutes without a connection tell nothing while a library that %s runs",
  async (stood) => {
    jest.useFakeTimers();
    const host = rig();
    host.standsAtOnce = stood === "has stood";
    host.answers.push(token("native"));
    await host.controller.start();
    host.connections[0]?.input.connection(false);
    await expect(host.trade(0, new Error("broker away")).work).rejects.toThrow("broker away");
    await pass(180_000);
    expect(host.told).toEqual([]);
    expect(host.connections.map(({ closes }) => closes)).toEqual([0]);
    host.connections[0]?.input.connection(true);
    expect(host.told).toEqual([]);
    await host.close();
  }
);

test.each([
  ["had stood", "2026-12-29T12:01:00Z"],
  ["had not stood", "2026-12-29T12:00:00Z"],
] as const)(
  "the two minutes begin when a library that %s stops, and the line names when messages stopped",
  async (stood, since) => {
    jest.useFakeTimers({ now: Date.parse("2026-12-29T12:00:00Z") });
    const host = rig();
    host.standsAtOnce = stood === "had stood";
    host.answers.push(token("native"));
    await host.controller.start();
    await pass(60_000);
    host.connections[0]?.input.connection(false);
    await pass(180_000);
    host.closeError = new Error("close unavailable");
    const changed = host.trade(0, token("legacy"));
    await turn();
    expect(host.controller.status().kind).toBe("close-failed");
    await pass(119_000);
    expect(host.told).toEqual([]);
    await pass(1_000);
    expect(host.told).toEqual(["silent"]);
    expect(host.notices[0]?.text).toContain(`since ${since}.`);
    await expect(changed.work).rejects.toThrow();
    host.closeError = undefined;
    await host.close();
  }
);

test("a start that is still open after two minutes is told only once it fails", async () => {
  jest.useFakeTimers();
  const host = rig();
  const opening = Promise.withResolvers<void>();
  host.startGate = opening.promise;
  host.startError = new Error("dial failed");
  host.answers.push(token("native"));
  const started = host.controller.start();
  await pass(150_000);
  expect(host.told).toEqual([]);
  opening.resolve();
  await started;
  await pass(1_000);
  expect(host.told).toEqual(["silent"]);
  await host.close();
});

test.each([
  ["", "try_again", authority, "does not say on which path this session is (try_again)."],
  ["future", "", authority, "does not say on which path this session is."],
  ["native", "", null, "does not say what this session may see."],
  ["native", "try_again", null, "does not say what this session may see (try_again)."],
] as const)(
  "an unusable answer %s / %s tells once what is missing, with no silence beside it",
  async (path, problem, rights, missing) => {
    jest.useFakeTimers();
    const host = rig();
    host.answers.push(...Array.from({ length: 7 }, () => token(path, problem, rights)));
    await host.controller.start();
    await pass(180_000);
    expect(host.told).toEqual(["unknown"]);
    expect(host.notices[0]?.text).toContain(missing);
    host.answers.splice(0, host.answers.length, token("native"));
    await pass(30_000);
    expect(host.controller.status()).toEqual({ kind: "connected" });
    expect(host.told).toEqual(["unknown"]);
    await host.close();
  }
);

test("each form of an unusable answer is told once, with no reason that the broker did not give", async () => {
  jest.useFakeTimers();
  const host = rig();
  host.answers.push(token("future"), token("native", "", null), token("future"));
  await host.controller.start();
  await pass(60_000);
  expect(host.notices).toEqual([
    {
      kind: "unknown",
      text: "No messages arrive now: Envoy's sign-in does not say on which path this session is. The session asks again by itself.",
    },
    {
      kind: "unknown",
      text: "No messages arrive now: Envoy's sign-in does not say what this session may see. The session asks again by itself.",
    },
  ]);
  expect(host.mints).toBe(3);
  await host.close();
});

test("stale live-view callbacks cannot reach the next library", async () => {
  jest.useFakeTimers();
  const host = rig();
  host.answers.push(token("native"));
  await host.controller.start();
  const orders: number[][] = [];
  host.controller.onOrder((order) => {
    orders.push([...order]);
  });
  host.controller.sendFrame(Uint8Array.of(1));
  host.connections[0]?.order(11);
  host.connections[0]?.input.connection(false);
  host.connections[0]?.input.connection(true);
  const changed = host.trade(0, token("legacy"));
  await turn();
  host.answers.push(token("native"));
  await pass(30_000);
  host.connections[0]?.order(99);
  host.connections[0]?.input.connection(false);
  host.connections[1]?.order(12);
  host.controller.sendFrame(Uint8Array.of(2));
  expect(orders).toEqual([[11], [12]]);
  expect(host.connections.map(({ frames }) => frames)).toEqual([[[1]], [[2]]]);
  expect(host.controller.status()).toEqual({ kind: "connected" });
  expect(host.admissions).toBe(1);
  await expect(changed.work).rejects.toThrow();
  await host.close();
});

test("a path hears of an order that the host fails on only after a wait", async () => {
  const host = rig();
  host.answers.push(token("native"));
  await host.controller.start();
  host.controller.onOrder(async () => {
    await turn();
    throw new Error("the view is gone");
  });
  await expect(host.connections[0]?.order(11)).rejects.toThrow("the view is gone");
  await host.close();
});

test("replacement requests keep only the newest sixteen unanswered predecessors before admission", () => {
  const replaced = [
    { session: "newest" },
    { session: "answered", answer: "taken" },
    ...Array.from({ length: 18 }, (_, i) => ({ session: `old-${i}` })),
  ];
  const replaces = (firstConnectionStands: boolean) =>
    tokenPathRequest({
      firstConnectionStands,
      replaced,
    }).replaces;
  expect(replaces(false)).toEqual([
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
  expect(replaces(true)).toBeUndefined();
});

test("a token request names the native path alone", () => {
  expect(tokenPathRequest({ firstConnectionStands: false, replaced: [] })).toEqual({
    paths: ["native"],
  });
});

test.each([
  ["records", { durableRecords: false }],
  ["durable writes", { confirmsDurableWrites: false }],
  ["R6", { removalRequestsAndReports: false }],
  ["role mail", { library: { roleMail: false, sessionMailR7ToR11: true } }],
  ["session mail", { library: { roleMail: true, sessionMailR7ToR11: false } }],
  ["a take-back of queued input", { takesBackQueued: false }],
] as const)("a build missing %s asks for no token, starts nothing and says so once", async (_, missing) => {
  jest.useFakeTimers();
  const host = rig({ capabilities: { ...NATIVE_CAPABLE, ...missing } });
  host.answers.push(token("native"));
  await host.controller.start();
  expect(host.controller.status().kind).toBe("unavailable");
  await pass(150_000);
  expect(host.connections).toEqual([]);
  expect(host.requests).toBe(0);
  expect(host.told).toEqual(["unavailable"]);
  await host.close();
});

test("a session without a path names the trade that failed, and nothing before one did", async () => {
  let failure: Error | undefined;
  const trade = Promise.withResolvers<NatsToken>();
  const controller = createTransportPath({
    context: undefined,
    capabilities: NATIVE_CAPABLE,
    servers: NATIVE_SERVERS,
    firstConnectionStands: false,
    deliveryModes: { kind: "known", takes: [] },
    broker: {
      trade: () => trade.promise,
      held: () => undefined,
      drop: () => undefined,
      admitted: () => undefined,
      whyNone: () => failure,
    },
    startNative: () => Promise.reject(new Error("no path was chosen")),
    tell: () => undefined,
    onError: () => undefined,
  });
  const starting = controller.start();
  await turn();
  expect(controller.status()).toEqual({ kind: "disconnected" });
  failure = new TradeRetryingError("the broker is away");
  expect(noPathYet(controller.status()).message).toContain("the broker is away");
  const closing = controller.close();
  trade.reject(failure);
  await Promise.all([starting, closing]);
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
  expect(host.events).toEqual(["start", "close", "closed"]);
  expect(host.admissions).toBe(0);
});

test("a recovered connection allows the same reason to be told for a later outage", async () => {
  jest.useFakeTimers();
  const host = rig();
  host.answers.push(token("", "try_again"));
  await host.controller.start();
  expect(host.notices.map(({ kind }) => kind)).toEqual(["unknown"]);
  host.answers.push(token("native"));
  jest.advanceTimersByTime(30_000);
  await turn();
  expect(host.controller.status()).toEqual({ kind: "connected" });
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

test("a stale connection cannot drop the next library's held token", async () => {
  jest.useFakeTimers();
  const host = rig();
  host.answers.push(token("native"));
  await host.controller.start();
  const previous = host.tokens;
  const moved = host.trade(0, token("legacy"));
  await turn();
  await expect(moved.work).rejects.toThrow();
  const next = token("native");
  host.answers.push(next);
  await pass(30_000);
  previous.drop(next);
  expect(host.tokens.held("ses_current")).toBe(next);
  expect(host.controller.status()).toEqual({ kind: "connected" });
  await host.close();
});

test("a second sign-in while up keeps the broker-held token that already stood", async () => {
  const host = rig();
  const first = token("native");
  host.answers.push(first, token("native"));
  await host.controller.start();
  host.tokens.stood?.(first);
  expect(await host.tokens.trade()).toBe(first);
  expect(host.held).toBe(first);
  expect(host.controller.sendFrame(Uint8Array.of(1))).toBe(true);
  await host.close();
});

test("closing before a pending silence cancels its notice", async () => {
  jest.useFakeTimers();
  const host = rig({ pending: true });
  host.answers.push(token("native"));
  await host.controller.start();
  await host.close();
  await pass(180_000);
  expect(host.notices).toEqual([]);
  expect(host.controller.status()).toEqual({ kind: "closed" });
});

test("closing an active transport starts no new silence", async () => {
  jest.useFakeTimers();
  const host = rig();
  host.answers.push(token("native"));
  await host.controller.start();
  await host.close();
  await pass(180_000);
  expect(host.notices).toEqual([]);
  expect(host.events).toEqual(["start", "close", "closed"]);
});

test("failure waits grow and reset after a connection stands", async () => {
  jest.useFakeTimers();
  const host = rig();
  host.answers.push(token("native"));
  host.startError = new Error("dial failed");
  await host.controller.start();
  let starts = 1;
  for (const wait of [2_000, 4_000, 8_000, 10_000]) {
    jest.advanceTimersByTime(wait - 1);
    await turn();
    expect(host.events).toHaveLength(starts);
    jest.advanceTimersByTime(1);
    await turn();
    starts++;
    expect(host.events).toHaveLength(starts);
  }
  host.startError = undefined;
  jest.advanceTimersByTime(10_000);
  await turn();
  expect(host.controller.status()).toEqual({ kind: "connected" });
  host.startError = new Error("dial failed again");
  const changed = host.trade(0, token("legacy"));
  await turn();
  host.answers.push(token("native"));
  await pass(30_000);
  const beforeRetry = host.events.length;
  host.startError = undefined;
  jest.advanceTimersByTime(1_999);
  await turn();
  expect(host.events).toHaveLength(beforeRetry);
  jest.advanceTimersByTime(1);
  await turn();
  expect(host.controller.status()).toEqual({ kind: "connected" });
  await expect(changed.work).rejects.toThrow();
  await host.close();
});

test.each([
  ["try_again", true],
  ["future_reason", true],
  ["try_again).\nInjected test line (outside", false],
  ["try_again\n", false],
  ["try_again\r", false],
  ["two words", false],
  ["a".repeat(33), false],
] as const)("a broker reason %j is included only as a short word", async (reason, included) => {
  const host = rig();
  host.answers.push(token("", reason));
  await host.controller.start();
  const text = host.notices[0]?.text ?? "";
  expect(text.split(/[\r\n]/)).toHaveLength(1);
  expect(text.includes(`(${reason})`)).toBe(included);
  if (!included) expect(text).not.toContain(reason);
  await host.close();
});
