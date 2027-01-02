import { afterEach, expect, jest, test } from "bun:test";
import type { BrokerToken } from "@legion/cipher-client/token-client";
import { TradeRetryingError } from "@legion/cipher-client/token-errors";
import { decodeSignInAuthority } from "@legion/contracts/envoy-native";
import { turn } from "@legion/test-fixtures/fake-clock";
import { NATIVE_CAPABLE, PATH_SERVERS, pathToken } from "../../test/native/path-token";
import type { PathServers } from "../envoy-settings";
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

const middle = (): number => 0.5;

function rig(
  options: {
    readonly pending?: boolean;
    readonly capabilities?: NativePathCapabilities;
    readonly servers?: PathServers;
    readonly noBroker?: boolean;
    readonly random?: () => number;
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
    path: "relay" | "native";
    input: TransportFactoryInput<typeof context>;
    frames: number[][];
    order(value: number): unknown;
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
    servers: options.servers ?? PATH_SERVERS,
    firstConnectionStands: false,
    deliveryModes: options.pending
      ? { kind: "pending" }
      : { kind: "known", takes: ["aside", "steer"] },
    ...(options.noBroker ? {} : { broker }),
    startRelay: (input) => start("relay", input),
    startNative: (input) => start("native", input),
    tell: (notice) => notices.push(notice),
    onError: (error) => errors.push(error),
    random: options.random ?? (() => 0),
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
    const host = rig({ random: middle });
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

test("an answer that lands while the old path closes decides which path starts", async () => {
  jest.useFakeTimers();
  const host = rig({ pending: true, random: middle });
  host.answers.push(token("legacy"));
  await host.controller.start();
  const blocked = host.trade(0, token("native"));
  await turn();
  const asked = Promise.withResolvers<void>();
  host.tradeGate = asked.promise;
  await pass(30_000);
  const closing = Promise.withResolvers<void>();
  host.closeGate = closing.promise;
  const switched = host.controller.setDeliveryModes({ kind: "known", takes: ["steer"] });
  await turn();
  expect(host.events).toEqual(["start relay", "close relay"]);
  host.answers.push(token("legacy"));
  asked.resolve();
  await turn();
  closing.resolve();
  await switched;
  await turn();
  expect(host.events).toEqual(["start relay", "close relay", "closed relay", "start relay"]);
  expect(host.controller.status()).toEqual({ kind: "connected", path: "relay" });
  await expect(blocked.work).rejects.toThrow();
  await host.close();
});

test("modes that turn pending again hold no native start back", async () => {
  const host = rig();
  host.answers.push(token("legacy"));
  await host.controller.start();
  const closing = Promise.withResolvers<void>();
  host.closeGate = closing.promise;
  const changed = host.trade(0, token("native"));
  await turn();
  await host.controller.setDeliveryModes({ kind: "pending" });
  closing.resolve();
  await turn();
  expect(host.controller.status()).toEqual({ kind: "connected", path: "native" });
  expect(host.connections[1]?.input.takes()).toEqual(["aside", "steer"]);
  await expect(changed.work).rejects.toThrow();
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

test("a second token that the server refuses leaves the standing connection up", async () => {
  const host = rig();
  host.answers.push(token("native"));
  await host.controller.start();
  const second = token("native");
  expect(await host.trade(0, second).work).toBe(second);
  host.tokens.drop(second);
  expect(host.held).toBeUndefined();
  expect(host.controller.status()).toEqual({ kind: "connected", path: "native" });
  expect(host.controller.sendFrame(Uint8Array.of(1))).toBe(true);
  const renewal = host.trade(0, token(""));
  await turn();
  expect(host.events).toEqual(["start native"]);
  await host.close();
  await expect(renewal.work).rejects.toThrow();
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

test("a failed close is tried again after a short wait, with the answer in hand", async () => {
  jest.useFakeTimers();
  const host = rig({ pending: true });
  host.answers.push(token("legacy"));
  await host.controller.start();
  const native = token("native");
  const blocked = host.trade(0, native);
  await turn();
  host.closeError = new Error("close refused");
  await host.controller.setDeliveryModes({ kind: "known", takes: ["steer"] });
  expect(host.controller.status()).toEqual({ kind: "close-failed", path: "relay" });
  host.closeError = undefined;
  await pass(2_000);
  expect(host.events).toEqual([
    "start relay",
    "close relay",
    "close relay",
    "closed relay",
    "start native",
  ]);
  expect(host.mints).toBe(2);
  expect(host.held).toBe(native);
  await expect(blocked.work).rejects.toThrow();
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
  expect(host.events).toEqual(["start native", "close native"]);
  expect(host.errors).toEqual([ordersRefused, closeRefused]);
  host.orderError = undefined;
  host.closeError = undefined;
  await pass(2_000);
  expect(host.events).toEqual([
    "start native",
    "close native",
    "close native",
    "closed native",
    "start native",
  ]);
  expect(host.controller.status()).toEqual({ kind: "connected", path: "native" });
  await host.close();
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
    let blocked: { readonly work: Promise<NatsToken>; readonly end: () => void } | undefined;
    if (failure === "close") {
      host.closeError = new Error("close unavailable");
      blocked = host.trade(0, token("legacy"));
      await turn();
    }
    await pass(119_000);
    expect(host.told).toEqual([]);
    await pass(1_000);
    expect(host.told).toEqual(["silent"]);
    expect(host.notices[0]?.text).toContain("since 2026-12-29T12:00:00Z.");
    if (failure === "trade") host.answers.push(token("native"));
    host.startError = undefined;
    host.closeError = undefined;
    if (failure === "modes") {
      await host.controller.setDeliveryModes({ kind: "known", takes: ["steer"] });
    }
    await pass(20_000);
    expect(host.controller.status().kind).toBe("connected");
    expect(host.told).toEqual(["silent", "recovered"]);
    await host.close();
    expect(host.told).toEqual(["silent", "recovered"]);
    if (blocked !== undefined) await expect(blocked.work).rejects.toThrow();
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

test.each([
  ["native", "has stood"],
  ["native", "has not stood yet"],
  ["relay", "has stood"],
  ["relay", "has not stood yet"],
] as const)(
  "three minutes without a connection tell nothing while a %s that %s runs",
  async (path, stood) => {
    jest.useFakeTimers();
    const host = rig();
    host.standsAtOnce = stood === "has stood";
    host.answers.push(token(path === "relay" ? "legacy" : "native"));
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
  ["with a broker", false],
  ["without a broker", true],
] as const)(
  "a relay %s whose first start fails for three minutes tells nothing",
  async (_name, noBroker) => {
    jest.useFakeTimers();
    const host = rig({ noBroker });
    host.startError = new Error("dial failed");
    host.answers.push(token("legacy"));
    await host.controller.start();
    await pass(180_000);
    expect(host.events.length).toBeGreaterThan(1);
    expect(host.connections).toEqual([]);
    expect(host.told).toEqual([]);
    host.startError = undefined;
    await pass(20_000);
    expect(host.controller.status()).toEqual({ kind: "connected", path: "relay" });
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
    const host = rig({ random: middle });
    host.answers.push(...Array.from({ length: 7 }, () => token(path, problem, rights)));
    await host.controller.start();
    await pass(180_000);
    expect(host.told).toEqual(["unknown"]);
    expect(host.notices[0]?.text).toContain(missing);
    host.answers.splice(0, host.answers.length, token("legacy"));
    await pass(30_000);
    expect(host.controller.status()).toEqual({ kind: "connected", path: "relay" });
    expect(host.told).toEqual(["unknown"]);
    await host.close();
  }
);

test.each([
  [0, 20_000],
  [1, 40_000],
])(
  "a session without a path asks again at a drawn time: the number %d",
  async (number, waitsMs) => {
    jest.useFakeTimers();
    const host = rig({ random: () => number });
    host.answers.push(token("", "try_again"), token("legacy"));
    await host.controller.start();
    await pass(waitsMs - 1_000);
    expect([host.mints, host.events]).toEqual([1, []]);
    await pass(1_000);
    expect([host.mints, host.events]).toEqual([2, ["start relay"]]);

    const blocked = host.trade(0, token("", "try_again"));
    await turn();
    host.answers.push(token("legacy"));
    await pass(waitsMs - 1_000);
    expect(host.mints).toBe(3);
    await pass(1_000);
    expect([host.mints, host.events]).toEqual([4, ["start relay"]]);
    blocked.end();
    await host.close();
  }
);

test("each form of an unusable answer is told once, with no reason that the broker did not give", async () => {
  jest.useFakeTimers();
  const host = rig({ random: middle });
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

test("stale live-view callbacks cannot reach the next path", async () => {
  const host = rig();
  host.answers.push(token("legacy"));
  await host.controller.start();
  const orders: number[][] = [];
  host.controller.onOrder((order) => {
    orders.push([...order]);
  });
  host.controller.sendFrame(Uint8Array.of(1));
  host.connections[0]?.order(11);
  host.connections[0]?.input.connection(false);
  host.connections[0]?.input.connection(true);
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
      capabilities: NATIVE_CAPABLE,
      servers: PATH_SERVERS,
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

test.each([
  ["records", { durableRecords: false }],
  ["durable writes", { confirmsDurableWrites: false }],
  ["R6", { removalRequestsAndReports: false }],
  ["role mail", { library: { roleMail: false, sessionMailR7ToR11: true } }],
  ["session mail", { library: { roleMail: true, sessionMailR7ToR11: false } }],
  ["listener socket", { listenerSocket: true }],
  ["a take-back of queued input", { takesBackQueued: false }],
] as const)(
  "a build missing %s advertises relay alone and cannot start native",
  async (_name, missing) => {
    const available = { ...NATIVE_CAPABLE, ...missing };
    expect(
      tokenPathRequest({
        capabilities: available,
        servers: PATH_SERVERS,
        firstConnectionStands: false,
        replaced: [],
      }).paths
    ).toEqual(["legacy"]);
    jest.useFakeTimers();
    const host = rig({ capabilities: available });
    host.answers.push(...Array.from({ length: 6 }, () => token("native")));
    await host.controller.start();
    expect(host.controller.status().kind).toBe("unavailable");
    expect(host.connections).toEqual([]);
    await pass(150_000);
    expect(host.told).toEqual(["unavailable"]);
    await host.close();
  }
);

test("a host without a server for the native path names only the relay, and a native answer starts no path and is told once", async () => {
  const servers = { ...PATH_SERVERS, native: undefined };
  const { paths } = tokenPathRequest({
    capabilities: NATIVE_CAPABLE,
    servers,
    firstConnectionStands: false,
    replaced: [],
  });
  expect(paths).toEqual(["legacy"]);
  jest.useFakeTimers();
  const host = rig({ servers });
  host.answers.push(...Array.from({ length: 6 }, () => token("native")));
  await host.controller.start();
  expect(host.controller.status().kind).toBe("unavailable");
  await pass(150_000);
  expect(host.connections).toEqual([]);
  expect(host.told).toEqual(["unavailable"]);
  await host.close();
});

test("a host without a server for the native path asks again by itself, and opens the relay once an answer names it", async () => {
  jest.useFakeTimers();
  const host = rig({ servers: { ...PATH_SERVERS, native: undefined } });
  host.answers.push(token("native"), token("native"), token("legacy"));
  await host.controller.start();
  expect([host.mints, host.connections]).toEqual([1, []]);
  await pass(600_000);
  expect(host.mints).toBe(3);
  expect(host.controller.status()).toEqual({ kind: "connected", path: "relay" });
  expect(host.connections.map(({ path, input }) => [path, input.servers])).toEqual([
    ["relay", PATH_SERVERS.relay],
  ]);
  expect(host.told).toEqual(["unavailable"]);
  await host.close();
});

test("each path opens with the servers of its own list", async () => {
  const host = rig();
  host.answers.push(token("native"));
  await host.controller.start();
  const moved = host.trade(0, token("legacy"));
  await expect(moved.work).rejects.toThrow();
  await turn();
  expect(host.controller.status()).toEqual({ kind: "connected", path: "relay" });
  expect(host.connections.map(({ path, input }) => [path, input.servers])).toEqual([
    ["native", PATH_SERVERS.native],
    ["relay", PATH_SERVERS.relay],
  ]);
  await host.close();
});

test("a host that takes queued messages back can use the native path", async () => {
  const available: NativePathCapabilities = { ...NATIVE_CAPABLE, takesBackQueued: true };
  expect(
    tokenPathRequest({
      capabilities: available,
      servers: PATH_SERVERS,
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

test("a session without a path names the trade that failed, and nothing before one did", async () => {
  let failure: Error | undefined;
  const trade = Promise.withResolvers<NatsToken>();
  const controller = createTransportPath({
    context: undefined,
    capabilities: NATIVE_CAPABLE,
    servers: PATH_SERVERS,
    firstConnectionStands: false,
    deliveryModes: { kind: "known", takes: [] },
    broker: {
      trade: () => trade.promise,
      held: () => undefined,
      drop: () => undefined,
      admitted: () => undefined,
      whyNone: () => failure,
    },
    startRelay: () => Promise.reject(new Error("no path was chosen")),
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

test("a recovered connection allows the same reason to be told for a later outage", async () => {
  jest.useFakeTimers();
  const host = rig({ random: middle });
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
  const host = rig({ random: middle });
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
  const host = rig({ pending: true, random: middle });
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

test("a held relay answer supersedes pending native and ends its retry before modes arrive", async () => {
  jest.useFakeTimers();
  const host = rig({ pending: true, random: middle });
  host.answers.push(token("legacy"));
  await host.controller.start();
  const waiting = host.trade(0, token("native"));
  await turn();
  host.connections[0]?.input.connection(false);
  const latest = token("legacy");
  host.held = latest;
  expect(host.tokens.held("ses_current")).toBe(latest);
  host.connections[0]?.input.connection(true);
  const requests = host.requests;
  await pass(30_000);
  expect(host.requests).toBe(requests);
  await host.controller.setDeliveryModes({ kind: "known", takes: ["aside"] });
  expect(host.events).toEqual(["start relay"]);
  expect(host.controller.status()).toEqual({ kind: "connected", path: "relay" });
  waiting.end();
  await expect(waiting.work).rejects.toThrow();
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
  expect(host.events).toEqual(["start native", "close native", "closed native"]);
});

test("failure waits grow and reset after a connection stands", async () => {
  jest.useFakeTimers();
  const host = rig();
  host.answers.push(token("legacy"));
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
  expect(host.controller.status()).toEqual({ kind: "connected", path: "relay" });
  host.startError = new Error("native dial failed");
  const changed = host.trade(0, token("native"));
  await turn();
  const beforeRetry = host.events.length;
  host.startError = undefined;
  jest.advanceTimersByTime(1_999);
  await turn();
  expect(host.events).toHaveLength(beforeRetry);
  jest.advanceTimersByTime(1);
  await turn();
  expect(host.controller.status()).toEqual({ kind: "connected", path: "native" });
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
