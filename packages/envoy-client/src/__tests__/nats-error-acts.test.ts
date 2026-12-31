import { afterEach, describe, expect, spyOn, test } from "bun:test";
import dns from "node:dns";
import { until } from "@legion/test-fixtures/wait";
import type { ConnectionOptions, NatsConnection } from "@nats-io/nats-core";
import { connect } from "@nats-io/transport-node";
import { connectNats, natsConnectionOptions } from "../nats-connection";
import {
  type BrokerNatsCredential,
  keepNatsCredential,
  type NatsCredential,
} from "../nats-credential";
import { type FakeNatsBehaviour, type FakeNatsServer, startFakeNats } from "./fake-nats-server";
import { standIn } from "./nats-keeper-stand-ins";

const servers: FakeNatsServer[] = [];
const connections: NatsConnection[] = [];
const keepers: (() => void)[] = [];
afterEach(async () => {
  for (const stop of keepers.splice(0)) stop();
  for (const nc of connections.splice(0)) await nc.close().catch(() => undefined);
  for (const server of servers.splice(0)) server.stop();
});

function serverOf(behaviour: (n: number) => FakeNatsBehaviour): FakeNatsServer {
  const server = startFakeNats(behaviour);
  servers.push(server);
  return server;
}

function liveToken(): { readonly credential: BrokerNatsCredential; counted(): number } {
  let counted = 0;
  const token = standIn();
  return {
    credential: {
      ...token,
      refused: (error) => {
        const refusal = token.refused(error);
        if (refusal !== undefined) counted += 1;
        return refusal;
      },
    },
    counted: () => counted,
  };
}

const DIAL_BOUND_MS = 200;
const PLAN_WAIT_MS = 5;

type Kind = "none" | "broker";

async function afterFirstDial(
  kind: Kind,
  dialed: Partial<ConnectionOptions>
): Promise<{ readonly act: string; readonly counted: number }> {
  const token = liveToken();
  const credential: NatsCredential =
    kind === "broker" ? { kind, broker: token.credential } : { kind };
  let waited: number | undefined;
  await connectNats(
    connect,
    {
      ...natsConnectionOptions({ servers: ["127.0.0.1:1"], name: "acts", credential }),
      timeout: DIAL_BOUND_MS,
      ...dialed,
    },
    { firstDelayMs: PLAN_WAIT_MS, maxDelayMs: PLAN_WAIT_MS, budgetMs: 25_000 },
    {
      credential,
      random: () => 0,
      stopped: () => waited !== undefined,
      onRetry: (_error, delayMs) => {
        waited = delayMs;
      },
      delay: async () => {},
    }
  ).then(
    (nc) => {
      connections.push(nc);
      throw new Error("the dial connected");
    },
    () => undefined
  );
  const act =
    waited === undefined
      ? "gives up"
      : waited === PLAN_WAIT_MS
        ? "dials again"
        : "dials again on the backoff";
  return { act, counted: token.counted() };
}

async function afterRedials(
  kind: Kind,
  failures: readonly FakeNatsBehaviour[]
): Promise<{ readonly act: string; readonly counted: number }> {
  const token = liveToken();
  const server = serverOf((n) => failures[n - 1] ?? "serve");
  const nc = await connect({
    ...natsConnectionOptions({
      servers: [server.url],
      name: "acts",
      credential: kind === "broker" ? { kind, broker: token.credential } : { kind },
    }),
    timeout: DIAL_BOUND_MS,
    reconnectTimeWait: 10,
    reconnectJitter: 0,
    ...(kind === "broker" ? { reconnectDelayHandler: () => 10 } : {}),
  });
  connections.push(nc);
  if (kind === "broker") keepers.push(keepNatsCredential(nc, token.credential, () => {}));
  let act: string | undefined;
  void (async () => {
    for await (const status of nc.status()) if (status.type === "reconnect") act ??= "reconnects";
  })();
  void nc.closed().then(() => {
    act ??= "closes for good";
  });
  server.dropAll();
  const ended = await until("the reconnect, or the close for good", () => act);
  return { act: ended, counted: token.counted() };
}

interface Row {
  readonly failure: string;
  readonly behaviour: FakeNatsBehaviour;
  readonly first: Record<Kind, string>;
  readonly redialed: "reconnects" | "closes for good";
  readonly counts: boolean;
}

const refusal = (words: string, row: Omit<Row, "failure" | "behaviour">): Row => ({
  failure: `-ERR '${words}'`,
  behaviour: { refusal: words },
  ...row,
});
const REFUSED: Pick<Row, "first" | "redialed"> = {
  first: { none: "gives up", broker: "dials again on the backoff" },
  redialed: "closes for good",
};
const PASSING: Omit<Row, "failure" | "behaviour"> = {
  first: { none: "dials again", broker: "dials again" },
  redialed: "reconnects",
  counts: false,
};

const ROWS: readonly Row[] = [
  refusal("Authorization Violation", { ...REFUSED, counts: true }),
  refusal("User Authentication Expired", { ...REFUSED, counts: false }),
  refusal("Account Authentication Expired", { ...REFUSED, counts: false }),
  refusal("Authentication Timeout", PASSING),
  refusal('Permissions Violation for Publish to "a.b"', PASSING),
  refusal("maximum connections exceeded", PASSING),
  refusal("Stale Connection", PASSING),
  refusal("Unknown Protocol Operation", PASSING),
  refusal("invalid server info: Unexpected token", PASSING),
  { failure: "a close after INFO", behaviour: "close", ...PASSING },
  { failure: "a close after CONNECT", behaviour: "close-after-connect", ...PASSING },
  { failure: "no INFO within the dial's bound", behaviour: "silent", ...PASSING },
];

describe("a failure the server answers a dial with", () => {
  for (const { failure, behaviour, first, redialed, counts } of ROWS) {
    test(`${failure}: a first dial ${first.none}, or with a broker token ${first.broker}; two redials in a row and the connection ${redialed}, or with a broker token reconnects; it ${counts ? "counts" : "does not count"} against the token`, async () => {
      const server = serverOf(() => behaviour);
      const counted = counts ? 1 : 0;
      const dialed = { servers: [server.url] };
      expect(await afterFirstDial("none", dialed)).toEqual({ act: first.none, counted: 0 });
      expect(await afterFirstDial("broker", dialed)).toEqual({ act: first.broker, counted });
      expect(await afterRedials("none", [behaviour, behaviour])).toEqual({
        act: redialed,
        counted: 0,
      });
      expect(await afterRedials("broker", [behaviour, behaviour])).toEqual({
        act: "reconnects",
        counted: 2 * counted,
      });
    });
  }
});

describe("a failure of the dial's own", () => {
  const failing = (error: Error) => ({
    authenticator: () => {
      throw error;
    },
  });
  const served = () => ({ servers: [serverOf(() => "serve").url] });
  const unread = (info: string) => () => {
    const peer = Bun.listen({
      hostname: "127.0.0.1",
      port: 0,
      socket: {
        open: (socket) => void socket.write(`INFO ${info}\r\n`),
        data() {},
      },
    });
    servers.push({ stop: () => peer.stop(true) } as FakeNatsServer);
    return { servers: [`nats://127.0.0.1:${peer.port}`] };
  };
  const rows: readonly (readonly [string, () => Partial<ConnectionOptions>, string])[] = [
    ["a port nothing listens on", () => ({ servers: ["nats://127.0.0.1:1"] }), "dials again"],
    [
      "the last of two servers, which never answers",
      () => ({
        servers: ["nats://127.0.0.1:1", serverOf(() => "silent").url],
        noRandomize: true,
        timeout: 1_000,
      }),
      "dials again",
    ],
    ["an INFO that is no JSON", unread("{"), "gives up"],
    ["an INFO whose version is none", unread('{"version":"no version","proto":1}'), "dials again"],
    ["TLS asked of a server without it", () => ({ ...served(), tls: {} }), "gives up"],
    ["a port out of range", () => ({ servers: ["nats://127.0.0.1:99999"] }), "gives up"],
    ["an address that is no URL", () => ({ servers: ["nats://exa mple:4222"] }), "gives up"],
    ["options nats.js refuses", () => ({ ...served(), port: 4222 }), "gives up"],
    [
      "an authenticator that throws",
      () => ({ ...served(), ...failing(new Error("no seed")) }),
      "gives up",
    ],
  ];
  for (const [failure, dialed, act] of rows) {
    test(`${failure}: a first dial ${act}, with a broker token too`, async () => {
      expect(await afterFirstDial("none", dialed())).toEqual({ act, counted: 0 });
      expect(await afterFirstDial("broker", dialed())).toEqual({ act, counted: 0 });
    });
  }
});

const REFUSALS = [
  "Authorization Violation",
  "User Authentication Expired",
  "Account Authentication Expired",
] as const;

describe("two different refusals, one after the other", () => {
  for (const first of REFUSALS) {
    for (const second of REFUSALS.filter((words) => words !== first)) {
      test(`${first}, then ${second}: the connection reconnects`, async () => {
        const failures = [{ refusal: first }, { refusal: second }];
        expect(await afterRedials("none", failures)).toEqual({ act: "reconnects", counted: 0 });
      });
    }
  }

  test("a first dial goes on to the third server", async () => {
    const list = [{ refusal: REFUSALS[0] }, { refusal: REFUSALS[1] }, "serve" as const];
    const nc = await connect({
      servers: list.map((behaviour) => serverOf(() => behaviour).url),
      noRandomize: true,
    });
    connections.push(nc);
    expect(nc.isClosed()).toBe(false);
  });
});

describe("one name with two addresses: a failure that can pass decides on another dial, and each refusal counts", () => {
  const VIOLATION = { refusal: "Authorization Violation" };
  const LATE = { refusal: "Authentication Timeout" };
  const rows = [
    {
      name: "a violation, then a refused port",
      at: [VIOLATION, undefined],
      none: "dials again",
      broker: "dials again on the backoff",
      counted: 1,
    },
    {
      name: "an authentication timeout, then a violation",
      at: [LATE, VIOLATION],
      none: "dials again",
      broker: "dials again on the backoff",
      counted: 1,
    },
    {
      name: "a violation, then an authentication timeout",
      at: [VIOLATION, LATE],
      none: "dials again",
      broker: "dials again on the backoff",
      counted: 1,
    },
  ] as const;
  for (const { name, at, none, broker, counted } of rows) {
    test(`${name}: a first dial ${none}, or with a broker token ${broker}`, async () => {
      const port = serverOf(() => "serve").port;
      for (const server of servers.splice(0)) server.stop();
      const addresses = ["127.0.0.1", "127.0.0.2"] as const;
      for (const [index, behaviour] of at.entries()) {
        if (behaviour === undefined) continue;
        servers.push(startFakeNats(() => behaviour, { hostname: addresses[index], port }));
      }
      const lookup = spyOn(dns, "lookup").mockImplementation(((
        _name: string,
        _options: object,
        answer: (error: null, found: dns.LookupAddress[]) => void
      ) => {
        answer(
          null,
          addresses.map((address) => ({ address, family: 4 }))
        );
      }) as typeof dns.lookup);
      try {
        const dialed = { servers: [`nats://two.test:${port}`], noRandomize: true };
        expect(await afterFirstDial("none", dialed)).toEqual({ act: none, counted: 0 });
        expect(await afterFirstDial("broker", dialed)).toEqual({ act: broker, counted });
      } finally {
        lookup.mockRestore();
      }
    });
  }
});

test("a name that cannot be looked up now, before a server without the TLS it is asked for: a first dial dials again, with a broker token too", async () => {
  const lookup = spyOn(dns, "lookup").mockImplementation(((
    name: string,
    _options: object,
    answer: (error: Error) => void
  ) => {
    answer(Object.assign(new Error(`getaddrinfo EAI_AGAIN ${name}`), { code: "EAI_AGAIN" }));
  }) as typeof dns.lookup);
  try {
    const dialed = {
      servers: ["nats://away.test:4222", serverOf(() => "serve").url],
      noRandomize: true,
      tls: {},
    };
    for (const kind of ["none", "broker"] as const) {
      expect(await afterFirstDial(kind, dialed)).toEqual({ act: "dials again", counted: 0 });
    }
  } finally {
    lookup.mockRestore();
  }
});

test("with two servers, the first redial waits as every later one does", async () => {
  const waitMs = 300;
  const pair = [serverOf(() => "serve"), serverOf(() => "serve")];
  const startedAt = performance.now();
  const nc = await connect({
    servers: pair.map(({ url }) => url),
    noRandomize: true,
    reconnectDelayHandler: () => waitMs,
  });
  connections.push(nc);
  const back = (async () => {
    for await (const status of nc.status()) if (status.type === "reconnect") return;
  })();
  pair[0]?.dropAll();
  await back;
  expect(performance.now() - startedAt).toBeGreaterThan(waitMs - 1);
});
