import { afterEach, describe, expect, test } from "bun:test";
import { until } from "@legion/test-fixtures/wait";
import type { ConnectionOptions, NatsConnection } from "@nats-io/nats-core";
import { connect } from "@nats-io/transport-node";
import { connectNats, natsConnectionOptions } from "../nats-connection";
import {
  type BrokerNatsCredential,
  brokerTokenRefusals,
  keepNatsCredential,
  type NatsCredential,
} from "../nats-credential";
import { type FakeNatsBehaviour, type FakeNatsServer, startFakeNats } from "./fake-nats-server";

// What a session does after each kind of NATS failure, on real nats.js and real sockets. A wrong
// act here is silent: a session that gives up where a redial would have cured it stays offline.
// A credential the auth service decides (`broker`) can be renewed between dials, so its refusals
// are dialed again, on the backoff; a seed's or no credential's (`none`) refuses every dial alike.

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

/** A broker credential whose token stays live, and how often a refusal counted against it. */
function liveToken(): { readonly credential: BrokerNatsCredential; counted(): number } {
  let counted = 0;
  const token = {
    ready: async () => {},
    renew: async () => {},
    authenticator: () => ({ auth_token: "token" }),
    expiresAt: () => new Date(Date.now() + 3_600_000),
    needsReconnect: () => false,
    tokenGeneration: () => 1,
    tokenSession: () => "ses_a",
    drop: () => {},
    admitted: () => {},
    admissions: () => ({ count: 0, dialedAt: undefined }),
  };
  const refusals = brokerTokenRefusals(token);
  return {
    credential: {
      ...token,
      refused: (error) => {
        const refusal = refusals.refused(error);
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

/** What `connectNats` does once its first dial failed, and whether that failure counted against
 *  the broker's token. */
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

/** What a dropped connection does when its next `times` dials meet `behaviour`. */
async function afterRedials(
  kind: Kind,
  behaviour: FakeNatsBehaviour,
  times: number
): Promise<{ readonly act: string; readonly counted: number }> {
  const token = liveToken();
  const server = serverOf((n) => (n > 0 && n <= times ? behaviour : "serve"));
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
  /** The act after a first dial that failed so, by credential. */
  readonly first: Record<Kind, string>;
  /** The act after a drop and two redials in a row that failed so, with a credential no auth
   *  service decides. */
  readonly redialed: "reconnects" | "closes for good";
  /** Whether each such failure counts toward the drop of the broker's token. */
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
      expect(await afterRedials("none", behaviour, 2)).toEqual({ act: redialed, counted: 0 });
      expect(await afterRedials("broker", behaviour, 2)).toEqual({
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
    ["an INFO whose version is none", unread('{"version":"no version","proto":1}'), "gives up"],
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
