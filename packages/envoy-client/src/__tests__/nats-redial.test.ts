import { afterAll, beforeAll, describe, expect, jest, test } from "bun:test";
import { useRowGuard } from "@legion/test-fixtures/deadline";
import { turnsUntil } from "@legion/test-fixtures/fake-clock";
import { refusingOrigin } from "@legion/test-fixtures/refused-port";
import { recordTimers } from "@legion/test-fixtures/timer-record";
import { until } from "@legion/test-fixtures/wait";
import type { ConnectionOptions, NatsConnection } from "@nats-io/nats-core";
import { NatsConnectionImpl } from "@nats-io/nats-core/internal";
import { connect } from "@nats-io/transport-node";
import { natsFailureReason } from "../errors";
import {
  BROKER_REDIAL_CAP_MS,
  BROKER_REDIAL_FIRST_MS,
  BROKER_REDIAL_OUTAGE_GAP_MS,
  BROKER_REDIAL_POLL_MS,
  brokerRedialDelays,
  brokerRedialWaitBounds,
  connectNats,
  NATS_DIAL_PLAN,
  NATS_DIAL_TIMEOUT_MS,
  natsConnectionOptions,
  type RedialCredential,
} from "../nats-connection";
import {
  type BrokerNatsCredential,
  brokerNatsCredential,
  followNatsCredential,
  keepNatsCredential,
  type NatsAdmissions,
} from "../nats-credential";
import { natsBrokerStandIns } from "./broker-stand-ins";
import { type AuthHub, startAuthHub } from "./fake-nats-server";
import { NATS_ROOTS, natsUtilTimer } from "./held-nats-timers";

const { stubBroker, podEnvironment } = natsBrokerStandIns("nats-redial");

function handled(draw: () => number) {
  let at = 1_000_000;
  let generation = 0;
  let session = "ses_a";
  let presented = true;
  let admissions: NatsAdmissions = { count: 0, dialedAt: undefined };
  let listDiffers: string | undefined;
  const credential: RedialCredential = {
    listDiffers: () => listDiffers,
    needsReconnect: () => !presented,
    tokenGeneration: () => generation,
    tokenSession: () => session,
    admissions: () => admissions,
  };
  const handler = brokerRedialDelays(credential, draw, () => at);
  return {
    ask(ms: number) {
      at = 1_000_000 + ms;
      return handler();
    },
    hold(next: number | undefined, forSession = "ses_a") {
      if (next === undefined) {
        presented = true;
        return;
      }
      generation = next;
      session = forSession;
      presented = false;
    },
    anotherList(differs: string | undefined) {
      listDiffers = differs;
    },
    admit(dialedMs?: number) {
      admissions = {
        count: admissions.count + 1,
        dialedAt: dialedMs === undefined ? undefined : 1_000_000 + dialedMs,
      };
    },
  };
}

function plannedDials(draw: () => number, count: number, refusedAfterMs = 30): number[] {
  const clock = handled(draw);
  const dials: number[] = [];
  let at = 0;
  let lastDial = 0;
  while (dials.length < count) {
    const wait = clock.ask(at);
    if (wait === 0) {
      dials.push(at);
      lastDial = at;
      at += refusedAfterMs;
    } else {
      expect(lastDial + wait).toBeGreaterThan(at);
      expect(lastDial + wait).toBeLessThanOrEqual(at + BROKER_REDIAL_POLL_MS);
      at = lastDial + wait;
    }
  }
  return dials;
}

const gaps = (dials: number[]) => dials.slice(1).map((at, index) => at - (dials[index] ?? 0));

function scripted(draws: readonly number[]): () => number {
  let next = 0;
  return () => {
    const draw = draws[next];
    next += 1;
    if (draw === undefined) throw new Error(`draw ${next} was not scripted`);
    return draw;
  };
}

describe("brokerRedialDelays", () => {
  // If this test fails because it is brittle, delete it.
  test("the waits double from 4 s to a 20 s cap, and stay there", () => {
    expect(BROKER_REDIAL_FIRST_MS).toBe(4_000);
    expect(BROKER_REDIAL_CAP_MS).toBe(20_000);
    expect([40, 2_000].map(brokerRedialWaitBounds)).toEqual([
      { lowestMs: 10_000, highestMs: 20_000 },
      { lowestMs: 10_000, highestMs: 20_000 },
    ]);
  });

  test("an outage's first redial is at once, and each later one waits its lowest at the lowest draw", () => {
    const dials = plannedDials(() => 0, 7);
    expect(dials[0]).toBe(0);
    expect(gaps(dials)).toEqual([2_000, 4_000, 8_000, 10_000, 10_000, 10_000]);
  });

  test("and its highest at the highest draw", () => {
    expect(gaps(plannedDials(() => 1 - 1e-12, 6))).toEqual([4_000, 8_000, 16_000, 20_000, 20_000]);
  });

  test("a refusal for another list in the middle of a longer wait ends that wait 4 s after the last dial", () => {
    const clock = handled(() => 1 - 1e-12);
    for (const at of [0, 4_000, 12_000]) expect(clock.ask(at)).toBe(0);
    clock.hold(2);
    expect(clock.ask(15_000)).toBe(0);
    clock.hold(undefined);
    clock.anotherList("projects");
    expect(clock.ask(15_030)).toBe(1_030);
    expect(clock.ask(16_030)).toBe(2_030);
    expect(clock.ask(18_900)).toBe(4_000);
    for (const at of [19_000, 23_000, 27_000]) expect(clock.ask(at), `at ${at}`).toBe(0);
    clock.anotherList(undefined);
    expect(clock.ask(31_000)).toBe(0);
    expect(clock.ask(35_000)).toBeGreaterThan(0);
  });

  test("while the token is of another list each wait is 4 s at most, and the next refusal for another cause waits longer again", () => {
    const highest = () => 1 - 1e-12;
    const clock = handled(highest);
    for (const at of [0, 4_000, 12_000]) expect(clock.ask(at)).toBe(0);
    clock.anotherList("");
    expect(clock.ask(28_000)).toBe(0);
    for (let at = 32_000; at < 72_000; at += 4_000) expect(clock.ask(at), `at ${at}`).toBe(0);
    clock.anotherList(undefined);
    expect(clock.ask(72_000)).toBe(0);
    expect(clock.ask(76_000)).toBeGreaterThan(0);
    expect(clock.ask(80_000)).toBe(0);
  });

  test("each wait reads a draw of its own, placed across its own range", () => {
    const draws = scripted([0, 0.5, 0.25, 0.75, 1 - 1e-12, 0]);
    expect(gaps(plannedDials(draws, 6))).toEqual([2_000, 6_000, 10_000, 17_500, 20_000]);
  });

  test("an answer other than 0 sleeps nats.js's loop at most a second, and never past the next dial due", () => {
    const clock = handled(() => 0);
    expect(clock.ask(0)).toBe(0);
    expect(clock.ask(30)).toBe(1_030);
    expect(clock.ask(1_030)).toBe(2_000);
    expect(clock.ask(1_900)).toBe(2_000);
    expect(clock.ask(1_950)).toBe(0);
  });

  // If this test fails because it is brittle, delete it.
  test("a call after the outage gap starts a new outage, at once; one inside it keeps its place", () => {
    expect(BROKER_REDIAL_OUTAGE_GAP_MS).toBe(60_000);
    expect(BROKER_REDIAL_OUTAGE_GAP_MS).toBeGreaterThan(
      5 * NATS_DIAL_TIMEOUT_MS + BROKER_REDIAL_POLL_MS
    );
    const clock = handled(() => 0);
    for (const at of [0, 30, 2_000, 2_030, 6_000]) clock.ask(at);
    const inside = 6_000 + BROKER_REDIAL_OUTAGE_GAP_MS;
    expect(clock.ask(inside)).toBe(0);
    expect(clock.ask(inside + 30)).toBe(1_030);
    expect(clock.ask(inside + 9_030)).toBe(10_000);
    const past = inside + 9_030 + BROKER_REDIAL_OUTAGE_GAP_MS + 1;
    expect(clock.ask(past)).toBe(0);
    expect(clock.ask(past + 30)).toBe(1_030);
    expect(clock.ask(past + 1_030)).toBe(2_000);
  });

  test("a connection lost less than a minute after the dial that opened it waits out the rest of that dial's wait", () => {
    const clock = handled(() => 0);
    expect(clock.ask(0)).toBe(0);
    expect(clock.ask(500)).toBe(1_500);
    expect(clock.ask(1_500)).toBe(2_000);
    expect(clock.ask(2_000)).toBe(0);
  });

  test("a renewal goes out at the next ask, within a second mid-wait, once per token and once in each wait, and moves no planned redial", () => {
    const clock = handled(() => 0);
    for (const at of [0, 30, 2_000, 2_030, 6_000]) clock.ask(at);
    expect(clock.ask(6_030)).toBe(1_030);
    clock.hold(1);
    expect(clock.ask(7_030)).toBe(0);
    expect(clock.ask(7_060)).toBe(1_030);
    clock.hold(2);
    expect(clock.ask(8_060)).toBe(2_030);
    expect(clock.ask(13_000)).toBe(6_970);
    expect(clock.ask(13_950)).toBe(0);
    expect(clock.ask(23_000)).toBe(10_000);
    clock.hold(3);
    expect(clock.ask(23_030)).toBe(0);
    clock.hold(undefined);
    expect(clock.ask(23_060)).toBe(920);
  });

  test("once a renewal's dial is admitted, the next renewal in the same wait goes out at once too; one refused still holds the next to the planned redial", () => {
    const clock = handled(() => 0);
    for (const at of [0, 30, 2_000, 2_030, 6_000]) clock.ask(at);
    clock.hold(1);
    expect(clock.ask(6_030)).toBe(0);
    clock.hold(undefined);
    clock.admit();
    clock.hold(2);
    expect(clock.ask(7_000)).toBe(0);
    clock.hold(3);
    expect(clock.ask(7_030)).toBe(1_030);
    expect(clock.ask(13_950)).toBe(0);
  });

  test("a session switch goes out at the next ask though a renewal went out in the same wait and was refused, and so does a second switch", () => {
    const clock = handled(() => 0);
    for (const at of [0, 30, 2_000, 2_030, 6_000]) clock.ask(at);
    clock.hold(1);
    expect(clock.ask(6_030)).toBe(0);
    expect(clock.ask(6_060)).toBe(1_030);
    clock.hold(2, "ses_b");
    expect(clock.ask(7_060)).toBe(0);
    clock.hold(3, "ses_c");
    expect(clock.ask(7_090)).toBe(0);
    clock.hold(4, "ses_c");
    expect(clock.ask(7_120)).toBe(1_030);
    expect(clock.ask(13_950)).toBe(0);
  });

  test("a connection a dial of connectNats opened times the next waits from that dial", () => {
    const clock = handled(() => 0);
    expect(clock.ask(0)).toBe(0);
    expect(clock.ask(1_000)).toBe(2_000);
    clock.admit(1_000);
    expect(clock.ask(1_500)).toBe(1_000);
    expect(clock.ask(2_000)).toBe(0);
  });

  test("tokens renewed every half second add at most one dial to each wait, and the waits still reach the cap", () => {
    const clock = handled(() => 0);
    const dials: number[] = [];
    let at = 0;
    let lastDial = 0;
    while (at < 120_000) {
      clock.hold(Math.floor(at / 500) + 1);
      const wait = clock.ask(at);
      if (wait === 0) {
        dials.push(at);
        lastDial = at;
        at += 30;
      } else at = lastDial + wait;
    }
    expect(dials.length).toBeLessThanOrEqual(2 * 14);
    expect(dials.filter((one) => one >= 90_000).length).toBeLessThanOrEqual(6);
  });
});

const untraded = {
  kind: "broker",
  broker: {
    authenticator: () => undefined,
    needsReconnect: () => false,
    tokenGeneration: () => 0,
    tokenSession: () => "ses_a",
    admissions: () => ({ count: 0, dialedAt: undefined }),
    listDiffers: () => undefined,
  } as unknown as BrokerNatsCredential,
} as const;

describe("natsConnectionOptions' redials", () => {
  function handler() {
    const redial = natsConnectionOptions({
      servers: ["nats://127.0.0.1:4222"],
      name: "test",
      credential: untraded,
    }).reconnectDelayHandler;
    if (redial === undefined) throw new Error("the broker's redial handler is missing");
    return redial;
  }

  test("a callout scenario can give broker connection options a shorter redial wait", () => {
    const key = Symbol.for("legion.test.nats-broker-redial-wait");
    const globals = globalThis as typeof globalThis & { [key]?: () => number };
    const now = jest.spyOn(Date, "now").mockReturnValue(1_000_000);
    globals[key] = () => 250;
    try {
      const redial = handler();
      expect(redial()).toBe(0);
      now.mockReturnValue(1_000_100);
      expect(redial()).toBe(250);
      now.mockReturnValue(1_000_250);
      expect(redial()).toBe(0);
    } finally {
      delete globals[key];
      now.mockRestore();
    }
  });

  test("each broker connection gets its own production redial handler", () => {
    const now = jest.spyOn(Date, "now").mockReturnValue(1_000_000);
    const draw = jest.spyOn(Math, "random").mockReturnValue(0);
    try {
      const one = handler();
      const two = handler();
      expect(one).not.toBe(two);
      expect(one()).toBe(0);
      expect(one()).toBeGreaterThanOrEqual(BROKER_REDIAL_POLL_MS);
      now.mockReturnValue(1_001_900);
      expect(one()).toBe(2_000);
      expect(two()).toBe(0);
    } finally {
      draw.mockRestore();
      now.mockRestore();
    }
  });
});

function without(options: ConnectionOptions, key: keyof ConnectionOptions): ConnectionOptions {
  const copy = { ...options };
  delete copy[key];
  return copy;
}

interface Client {
  readonly name: string;
  readonly connection: NatsConnection;
  readonly credential: BrokerNatsCredential;
  readonly session: { name: string };
  readonly reconnected: number[];
  readonly closed: Promise<{ at: number; error: unknown }>;
  readonly dialsAnswered: number[];
}

interface Switched {
  readonly before: number;
  readonly startedAt: number;
  readonly endedAt: number;
  readonly error: unknown;
}

interface Outage {
  readonly hub: AuthHub;
  readonly dropped: number;
  readonly clients: Readonly<Record<string, Client>>;
  readonly switches: Readonly<Record<string, Switched>>;
}

function answersTo(outage: Outage, client: Client) {
  return outage.hub.answered.filter((one) => one.name === client.name && one.at >= outage.dropped);
}

function switchedDials(outage: Outage, client: Client, switched: Switched) {
  return outage.hub.answered.filter(
    (one) =>
      one.name === client.name &&
      one.at >= switched.startedAt &&
      one.token !== 0 &&
      one.token !== switched.before
  );
}

interface OutageFixture {
  hub: AuthHub | undefined;
  readonly connections: NatsConnection[];
}

const REDIAL_SLEEP = natsUtilTimer("delay");

interface Watched {
  readonly name: string;
  readonly protocol: NatsConnectionImpl["protocol"];
  sleep: number | undefined;
  owesDisconnect: boolean;
}

function atRest(one: Watched): boolean {
  const { protocol } = one;
  if (protocol.isClosed() || one.sleep !== undefined) return true;
  return (
    protocol.connected &&
    protocol.connectPromise === null &&
    protocol.heartbeats.pendings.length === 0 &&
    !one.owesDisconnect
  );
}

interface OutageClock {
  until(what: string, done: () => boolean): Promise<void>;
  after(ms: number, what: string): Promise<void>;
  settle<T>(what: string, promise: Promise<T>): Promise<T>;
  watch(name: string, connection: NatsConnection): void;
  dropping(): void;
  following(
    connection: NatsConnection
  ): Pick<NatsConnection, "reconnect" | "isClosed" | "closed" | "status" | "flush" | "stats">;
  trading(credential: BrokerNatsCredential): BrokerNatsCredential;
  stop(): void;
}

function outageClock(): OutageClock {
  const watched = new Map<NatsConnection, Watched>();
  let answered: Watched | undefined;
  let trades = 0;
  const stop = recordTimers(NATS_ROOTS, (step) => {
    const asked = answered;
    answered = undefined;
    if (asked !== undefined && "timer" in step && step.from === REDIAL_SLEEP) {
      asked.sleep = step.timer;
    }
    if (!("fired" in step)) return;
    for (const one of watched.values()) if (one.sleep === step.fired) one.sleep = undefined;
  });
  const state = () => {
    const each = [...watched.values()].map((one) => {
      const { protocol } = one;
      if (protocol.isClosed()) return `${one.name} closed`;
      if (one.sleep !== undefined) return `${one.name} asleep`;
      if (!protocol.connected) return `${one.name} dialing`;
      return `${one.name} up${atRest(one) ? "" : ", not at rest"}`;
    });
    return `${each.join("; ")}; ${trades} trades in flight; ${jest.getTimerCount()} timers`;
  };
  const until = (what: string, done: () => boolean): Promise<void> =>
    turnsUntil(what, done, {
      state,
      each: () => {
        if (trades === 0 && [...watched.values()].every(atRest)) jest.advanceTimersToNextTimer();
      },
    });
  return {
    until,
    after: (ms, what) => {
      let passed = false;
      setTimeout(() => {
        passed = true;
      }, ms);
      return until(what, () => passed);
    },
    settle: async (what, promise) => {
      let ended = false;
      const end = () => {
        ended = true;
      };
      void promise.then(end, end);
      await until(what, () => ended);
      return promise;
    },
    watch: (name, connection) => {
      if (!(connection instanceof NatsConnectionImpl)) {
        throw new Error(`${name}'s connection is no nats.js one`);
      }
      const { protocol } = connection;
      const one: Watched = { name, protocol, sleep: undefined, owesDisconnect: false };
      watched.set(connection, one);
      const handler = protocol.options.reconnectDelayHandler;
      if (handler === undefined) throw new Error(`${name}'s connection has no redial handler`);
      protocol.options.reconnectDelayHandler = () => {
        const wait = handler();
        answered = one;
        return wait;
      };
      void (async () => {
        for await (const status of connection.status()) {
          if (status.type === "disconnect") one.owesDisconnect = false;
        }
      })();
    },
    dropping: () => {
      for (const one of watched.values()) if (one.protocol.connected) one.owesDisconnect = true;
    },
    following: (connection) => {
      const one = watched.get(connection);
      if (one === undefined) throw new Error("the outage's clock does not watch that connection");
      return {
        reconnect: () => {
          if (one.protocol.connected) one.owesDisconnect = true;
          return connection.reconnect();
        },
        status: () => connection.status(),
        isClosed: () => connection.isClosed(),
        closed: () => connection.closed(),
        flush: () => connection.flush(),
        stats: () => connection.stats(),
      };
    },
    trading: (credential) => ({
      ...credential,
      renew: (signal, waitForReady) => {
        trades += 1;
        return credential.renew(signal, waitForReady).finally(() => {
          trades -= 1;
        });
      },
    }),
    stop,
  };
}

async function runOutage(fixture: OutageFixture, time: OutageClock): Promise<Outage> {
  const hub = startAuthHub();
  fixture.hub = hub;
  const broker = stubBroker(600);
  const env = podEnvironment(broker.url);
  let shift = 0;
  const clock = () => Date.now() + shift;
  const clients: Record<string, Client> = {};
  const dial = async (
    name: string,
    shape: (
      options: ConnectionOptions,
      credential: BrokerNatsCredential,
      counted: (handler: () => number) => () => number
    ) => ConnectionOptions
  ): Promise<Client> => {
    const session = { name: `ses_${name}` };
    const credential = brokerNatsCredential(env, () => session.name);
    await credential.ready();
    const dialsAnswered: number[] = [];
    const counted = (handler: () => number) => () => {
      const wait = handler();
      if (wait === 0) dialsAnswered.push(Date.now());
      return wait;
    };
    const options = natsConnectionOptions({
      servers: [hub.url],
      name,
      credential: { kind: "broker", broker: credential },
    });
    const connection = await connect(shape(options, credential, counted));
    fixture.connections.push(connection);
    time.watch(name, connection);
    const reconnected: number[] = [];
    void (async () => {
      for await (const status of connection.status()) {
        if (status.type !== "reconnect") continue;
        reconnected.push(Date.now());
        credential.admitted();
      }
    })();
    const closed = connection.closed().then((error) => ({ at: Date.now(), error }));
    const client = { name, connection, credential, session, reconnected, closed, dialsAnswered };
    clients[name] = client;
    return client;
  };
  const follow = async (client: Client): Promise<Switched> => {
    const startedAt = Date.now();
    const before = hub.answered.filter((one) => one.name === client.name).at(-1)?.token ?? 0;
    client.session.name = `${client.session.name}_next`;
    const error = await followNatsCredential(
      time.following(client.connection),
      time.trading(client.credential)
    ).then(
      () => undefined,
      (failed: unknown) => failed
    );
    return { before, startedAt, endedAt: Date.now(), error };
  };
  const backoff = await dial("redial-backoff", (options, credential, counted) => ({
    ...options,
    reconnectDelayHandler: counted(brokerRedialDelays(credential, () => 0, clock)),
  }));
  await dial("redial-flat", (options) => without(options, "reconnectDelayHandler"));
  await dial("redial-abort", (options, credential) => ({
    ...without(options, "ignoreAuthErrorAbort"),
    reconnectDelayHandler: brokerRedialDelays(credential, () => 0, clock),
  }));
  const switching = await dial("redial-switch", (options, credential) => ({
    ...options,
    reconnectDelayHandler: brokerRedialDelays(credential, () => 0, clock),
  }));
  const blind: RedialCredential = {
    needsReconnect: () => false,
    tokenGeneration: () => 0,
    tokenSession: () => "",
    admissions: () => ({ count: 0, dialedAt: undefined }),
    listDiffers: () => undefined,
  };
  const switchingBlind = await dial("redial-switch-blind", (options) => ({
    ...options,
    reconnectDelayHandler: brokerRedialDelays(
      blind,
      (() => {
        let draws = 0;
        return () => (++draws <= 4 ? 0 : 1 - 1e-12);
      })(),
      clock
    ),
  }));
  const highest = () => 1 - 1e-12;
  const r = await dial("redial-mid-wait", (options, credential) => ({
    ...options,
    reconnectDelayHandler: brokerRedialDelays(credential, highest, clock),
  }));
  const q = await dial("redial-mid-wait-once", (options, credential) => ({
    ...options,
    reconnectDelayHandler: brokerRedialDelays(credential, highest, clock),
  }));
  const rUnseen = await dial("redial-mid-wait-unseen", (options, credential) => ({
    ...options,
    reconnectDelayHandler: brokerRedialDelays(
      {
        needsReconnect: () => credential.needsReconnect(),
        tokenGeneration: () => credential.tokenGeneration(),
        tokenSession: () => "",
        admissions: () => ({ count: 0, dialedAt: undefined }),
        listDiffers: () => credential.listDiffers(),
      },
      highest,
      clock
    ),
  }));
  const unpolled = await dial("redial-mid-wait-unpolled", (options, credential) => ({
    ...options,
    reconnectDelayHandler: brokerRedialDelays(credential, highest, clock, Number.POSITIVE_INFINITY),
  }));

  await time.after(1, "a millisecond past the clients' first dials");
  shift = BROKER_REDIAL_OUTAGE_GAP_MS + 1;
  const dropped = Date.now();
  time.dropping();
  hub.refuseAndDrop();
  const refusing = [backoff, switching, switchingBlind, r, q, rUnseen, unpolled];
  const refusedThrice = (one: Client) =>
    hub.answered.filter(
      (answer) => answer.name === one.name && answer.at >= dropped && !answer.admitted
    ).length >= 3;
  const admitBy = dropped + 45_000;
  await time.until(
    "the hub's third refusal of each client that keeps redialing",
    () => refusing.every(refusedThrice) || Date.now() > admitBy
  );
  if (!refusing.every(refusedThrice)) {
    throw new Error(
      `the hub did not refuse each client three times in 45 s: ${JSON.stringify(hub.answered)}`
    );
  }
  const admitted = Date.now();
  hub.admit();
  await time.after(200, "200 ms past the admit");
  const rFirst = follow(r);
  const rUnseenFirst = follow(rUnseen);
  const unpolledSwitch = follow(unpolled);
  const rSecondAndQ = rFirst.then(() => Promise.all([follow(r), follow(q)]));
  const rUnseenSecond = rUnseenFirst.then(() => follow(rUnseen));
  const deadline = admitted + BROKER_REDIAL_CAP_MS + 2_000;
  const back = (client: Client) => client.reconnected.length > 0;
  await time.until(
    "the switching session and its control back",
    () => (back(switching) && back(switchingBlind)) || Date.now() >= deadline
  );
  const [switched, switchedBlind] = await time.settle(
    "the switches once the session is back",
    Promise.all([follow(switching), follow(switchingBlind)])
  );
  const [rSecond, qFirst] = await time.settle("R's second switch and Q's first", rSecondAndQ);
  const unseenSecond = await time.settle("R's control's second switch", rUnseenSecond);
  const unpolledSwitched = await time.settle("the unpolled control's switch", unpolledSwitch);
  await time.until("the backoff back", () => back(backoff) || Date.now() >= deadline);
  return {
    hub,
    dropped,
    clients,
    switches: {
      switched,
      switchedBlind,
      rFirst: await rFirst,
      rSecond,
      qFirst,
      rUnseenFirst: await rUnseenFirst,
      rUnseenSecond: unseenSecond,
      unpolled: unpolledSwitched,
    },
  };
}

const OUTAGE_GUARD_MS = 90_000;

describe("broker-token sessions a hub refuses three times each and then admits, on real nats.js", () => {
  const fixture: OutageFixture = { hub: undefined, connections: [] };
  let outage: Outage | undefined;
  beforeAll(async () => {
    useRowGuard(OUTAGE_GUARD_MS);
    jest.useFakeTimers();
    const time = outageClock();
    try {
      outage = await runOutage(fixture, time);
    } finally {
      time.stop();
      jest.useRealTimers();
    }
  }, OUTAGE_GUARD_MS);
  afterAll(async () => {
    for (const connection of fixture.connections) {
      await connection.close().catch(() => {});
    }
    fixture.hub?.stop();
  });
  const ran = (): Outage => {
    if (outage === undefined) throw new Error("the outage did not run");
    return outage;
  };
  const client = (name: string): Client => {
    const found = ran().clients[name];
    if (found === undefined) throw new Error(`no client ${name}`);
    return found;
  };
  const switched = (name: string): Switched => {
    const found = ran().switches[name];
    if (found === undefined) throw new Error(`no switch ${name}`);
    return found;
  };
  const trace = () =>
    JSON.stringify(ran().hub.answered.map((one) => ({ ...one, at: one.at - ran().dropped })));

  test("the backoff dials when its handler answers 0 and at no other time, is refused twice and more, and comes back by itself", async () => {
    const backoff = client("redial-backoff");
    const answers = answersTo(ran(), backoff);
    expect(backoff.dialsAnswered.filter((at) => at >= ran().dropped).length, trace()).toBe(
      answers.length
    );
    expect(answers.filter((one) => !one.admitted).length, trace()).toBeGreaterThanOrEqual(2);
    expect(answers.at(-1)?.admitted, trace()).toBe(true);
    expect(backoff.reconnected.length, trace()).toBeGreaterThanOrEqual(1);
    expect(backoff.connection.isClosed()).toBe(false);
    expect(await backoff.connection.rtt()).toBeGreaterThanOrEqual(0);
  });

  test("without ignoreAuthErrorAbort the connection closes at the second refusal and stays closed", async () => {
    const abort = client("redial-abort");
    expect(answersTo(ran(), abort).filter((one) => !one.admitted).length, trace()).toBe(2);
    expect(abort.connection.isClosed()).toBe(true);
    expect(String((await abort.closed).error)).toContain("Authorization Violation");
    expect(abort.reconnected).toEqual([]);
  });

  test("the flat 2 s asks the refusing hub more often than the backoff", () => {
    const refused = (name: string) =>
      answersTo(ran(), client(name)).filter((one) => !one.admitted).length;
    expect(refused("redial-flat"), trace()).toBeGreaterThan(refused("redial-backoff"));
    expect(client("redial-flat").connection.isClosed()).toBe(false);
  });

  test("a switch once the session is back presents its token before the switch ends; a handler that never sees it does not", () => {
    const done = switched("switched");
    expect(done.error, trace()).toBeUndefined();
    expect(
      switchedDials(ran(), client("redial-switch"), done).some(
        (one) => one.admitted && one.at <= done.endedAt
      ),
      trace()
    ).toBe(true);
    const blind = switched("switchedBlind");
    expect(String(blind.error), trace()).toContain(
      "the NATS connection did not come back as the new session within"
    );
    expect(
      switchedDials(ran(), client("redial-switch-blind"), blind).filter(
        (one) => one.at <= blind.endedAt
      ),
      trace()
    ).toEqual([]);
  });

  test("a switch while the session waits presents its token before the switch ends; a loop with no poll does not", () => {
    const done = switched("rFirst");
    expect(done.error, trace()).toBeUndefined();
    expect(
      switchedDials(ran(), client("redial-mid-wait"), done).some(
        (one) => one.admitted && one.at <= done.endedAt
      ),
      trace()
    ).toBe(true);
    const unpolled = switched("unpolled");
    expect(String(unpolled.error), trace()).toContain(
      "the NATS connection did not come back as the new session within"
    );
    expect(
      switchedDials(ran(), client("redial-mid-wait-unpolled"), unpolled).filter(
        (one) => one.at <= unpolled.endedAt
      ),
      trace()
    ).toEqual([]);
  });

  test("a second switch in the wait its first went out in presents its token before it ends; a handler as at 34dc6bbefd does not", () => {
    const second = switched("rSecond");
    expect(second.error, trace()).toBeUndefined();
    expect(
      switchedDials(ran(), client("redial-mid-wait"), second).some(
        (one) => one.admitted && one.at <= second.endedAt
      ),
      trace()
    ).toBe(true);
    expect(switched("qFirst").error, trace()).toBeUndefined();
    expect(switched("rUnseenFirst").error, trace()).toBeUndefined();
    const unseen = switched("rUnseenSecond");
    expect(String(unseen.error), trace()).toContain(
      "the NATS connection did not come back as the new session within"
    );
    expect(
      switchedDials(ran(), client("redial-mid-wait-unseen"), unseen).filter(
        (one) => one.at <= unseen.endedAt
      ),
      trace()
    ).toEqual([]);
  });
});

describe("a broker-token session's first dials refused by its hub", () => {
  for (const [token, pathProblem, listDiffers, said] of [
    ["the token", "", "", "Authorization Violation"],
    [
      "the token of another list",
      "another_list",
      "projects access",
      "Authorization Violation: another connection of this session holds another list of projects, which differs in: projects, access",
    ],
    [
      "the token of another list, whose parts are not known",
      "another_list",
      "words\nof a newer broker",
      "Authorization Violation: another connection of this session holds another list of projects",
    ],
  ] as const) {
    test(`drop ${token} at its second refusal and present the next one, once for the session until the hub admits it`, async () => {
      const hub = startAuthHub();
      hub.refuseAndDrop();
      const broker = stubBroker(600);
      Object.assign(broker.state, { pathProblem, listDiffers });
      const credential = brokerNatsCredential(podEnvironment(broker.url), "ses_first_dial");
      await credential.ready();
      const presenting = { kind: "broker", broker: credential } as const;
      const failures: unknown[] = [];
      const pass = (dials: number) => {
        let began = 0;
        return connectNats(
          (options) => {
            began += 1;
            return connect(options);
          },
          natsConnectionOptions({ servers: [hub.url], name: "first-dial", credential: presenting }),
          { ...NATS_DIAL_PLAN, budgetMs: Number.POSITIVE_INFINITY },
          {
            credential: presenting,
            random: () => 0,
            delay: () => credential.ready(),
            stopped: () => began >= dials,
            onRetry: (error) => failures.push(error),
          }
        );
      };
      const refusedPass = async (dials: number) => {
        const error = await pass(dials).then(
          () => undefined,
          (failed: unknown) => failed
        );
        failures.push(error);
        const refused = error as { name?: unknown; message?: unknown } | undefined;
        return [refused?.name, refused?.message];
      };
      let connection: NatsConnection | undefined;
      try {
        const first = await refusedPass(5);
        const second = await refusedPass(3);
        hub.admit();
        connection = await pass(1);
        const trace = JSON.stringify(hub.answered);
        expect(first, trace).toEqual(["AuthorizationError", said]);
        expect(second, trace).toEqual(["AuthorizationError", said]);
        expect(
          hub.answered.map((one) => one.token),
          trace
        ).toEqual([1, 1, 2, 2, 2, 2, 2, 2, 2]);
        expect(broker.state.minted.length, trace).toBe(2);
        expect(failures.map(natsFailureReason)).toEqual(Array.from({ length: 8 }, () => said));
      } finally {
        await connection?.close();
        hub.stop();
      }
    });
  }

  async function roundsRefused(
    servers: readonly string[],
    rounds: number,
    told: { pathProblem?: string; listDiffers?: string } = {}
  ) {
    const broker = stubBroker(600);
    Object.assign(broker.state, told);
    const credential = brokerNatsCredential(podEnvironment(broker.url), "ses_two_servers");
    await credential.ready();
    const presenting = { kind: "broker", broker: credential } as const;
    const waits: number[] = [];
    const dropped: unknown[] = [];
    let began = 0;
    await connectNats(
      (options) => {
        began += 1;
        return connect(options);
      },
      {
        ...natsConnectionOptions({ servers, name: "two-servers", credential: presenting }),
        noRandomize: true,
      },
      { ...NATS_DIAL_PLAN, budgetMs: Number.POSITIVE_INFINITY },
      {
        credential: presenting,
        random: () => 0,
        delay: (ms) => {
          waits.push(ms);
          return credential.ready();
        },
        stopped: () => began >= rounds,
        onTokenDropped: (error, round) => dropped.push([round, error]),
      }
    ).catch(() => undefined);
    return { waits, dropped };
  }

  const tokensAt = (hub: AuthHub) => hub.answered.map((one) => one.token);

  test.each([
    ["before", (hub: string, down: string) => [hub, down]],
    ["after", (hub: string, down: string) => [down, hub]],
  ] as const)("count a hub's refusal, listed %s a server that is down", async (_where, listed) => {
    const hub = startAuthHub();
    hub.refuseAndDrop();
    const down = `nats://${new URL(refusingOrigin()).host}`;
    try {
      const run = await roundsRefused(listed(hub.url, down), 3);
      expect(tokensAt(hub)).toEqual([1, 1, 2]);
      expect(run.waits).toEqual([2_000, 4_000]);
      expect(run.dropped).toEqual([
        [2, expect.objectContaining({ message: "Authorization Violation" })],
      ]);
    } finally {
      hub.stop();
    }
  });

  test("wait as after the first one each time, while the token is of another list", async () => {
    const hub = startAuthHub();
    hub.refuseAndDrop();
    try {
      const run = await roundsRefused([hub.url], 5, {
        pathProblem: "another_list",
        listDiffers: "projects",
      });
      expect(run.waits).toEqual([2_000, 2_000, 2_000, 2_000]);
    } finally {
      hub.stop();
    }
  });

  test("count each of two hubs that refuse in one round, and wait once for the round", async () => {
    const hubs = [startAuthHub(), startAuthHub()] as const;
    for (const hub of hubs) hub.refuseAndDrop();
    try {
      const run = await roundsRefused(
        hubs.map((hub) => hub.url),
        3
      );
      expect(hubs.map(tokensAt)).toEqual([
        [1, 2, 2],
        [1, 2, 2],
      ]);
      expect(run.waits).toEqual([2_000, 4_000]);
      expect(run.dropped).toEqual([
        [1, expect.objectContaining({ message: "Authorization Violation" })],
      ]);
    } finally {
      for (const hub of hubs) hub.stop();
    }
  });

  test("a refusal after the admission counts once, for the keeper, and the token stays", async () => {
    const hub = startAuthHub();
    const broker = stubBroker(600);
    const credential = brokerNatsCredential(podEnvironment(broker.url), "ses_kept");
    await credential.ready();
    const presenting = { kind: "broker", broker: credential } as const;
    const connection = await connectNats(
      connect,
      {
        ...natsConnectionOptions({ servers: [hub.url], name: "kept", credential: presenting }),
        reconnectDelayHandler: () => 200,
      },
      NATS_DIAL_PLAN,
      { credential: presenting }
    );
    const stop = keepNatsCredential(connection, credential, () => {});
    try {
      hub.refuseAndDrop();
      await until("the hub's refusal", () => hub.answered.length === 2);
      hub.admit();
      await until("the next admission", () => credential.admissions().count === 2);
      expect(tokensAt(hub)).toEqual([1, 1, 1]);
      expect(broker.state.minted).toHaveLength(1);
    } finally {
      stop();
      await connection.close();
      hub.stop();
    }
  });
});
