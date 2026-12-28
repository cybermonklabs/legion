import {
  afterAll,
  afterEach,
  beforeAll,
  describe,
  expect,
  setDefaultTimeout,
  test,
} from "bun:test";
import type { TokenAnswer } from "@legion/contracts/envoy-native";
import { HANG_GUARD_MS } from "@legion/test-fixtures/hang-guard";
import { until } from "@legion/test-fixtures/wait";
import {
  NATS_START_HOOK_MS,
  NATS_STOP_HOOK_MS,
  natsHookDeadline,
  natsServer,
  useNatsServerDirectory,
} from "../../test/nats-server";
import { brokerSignIn } from "../native/broker-sign-in";
import type { SignedIn } from "../native/role-links";
import type { BrokerNatsCredential, SessionNatsCredential } from "../nats-credential";

setDefaultTimeout(HANG_GUARD_MS);

const directory = useNatsServerDirectory();
const TOKEN_LIFE_MS = 60 * 60_000;

function rightsTo(...projects: readonly string[]): TokenAnswer {
  return {
    scope: "named",
    read_only: false,
    approve_only: false,
    projects,
    binding_generation: 0,
    on_behalf_of: "person:someone",
  };
}

class Broker {
  token = 1;
  authority: TokenAnswer | undefined;
  renewals = 0;
  due = Date.now() + TOKEN_LIFE_MS;

  constructor(authority: TokenAnswer | undefined) {
    this.authority = authority;
  }

  credential = (): BrokerNatsCredential => {
    let held = 0;
    let presented = 0;
    let authority: TokenAnswer | undefined;
    const take = async () => {
      held = this.token;
      authority = this.authority;
    };
    return {
      ready: take,
      renew: async () => {
        this.renewals += 1;
        this.due = Date.now() + TOKEN_LIFE_MS;
        await take();
      },
      authenticator: () => {
        presented = held;
        return { auth_token: `token-${held}` };
      },
      authority: () => authority,
      expiresAt: () => new Date(Date.now() + TOKEN_LIFE_MS),
      renewsAt: () => new Date(this.due),
      needsReconnect: () => presented !== held,
      tokenGeneration: () => held,
      tokenSession: () => "s1",
      refused: () => undefined,
      admitted: () => {},
      admissions: () => ({ count: 0, dialedAt: undefined }),
    };
  };
}

describe.skipIf(process.env.LEGION_E2E !== "1")("a sign-in at the broker", () => {
  const server = natsServer(directory);
  const signedIn: SignedIn[] = [];
  const stops: (() => void)[] = [];

  beforeAll(async () => {
    await server.start(natsHookDeadline(NATS_START_HOOK_MS));
  }, NATS_START_HOOK_MS);

  afterEach(async () => {
    for (const stop of stops.splice(0)) stop();
    await Promise.all(signedIn.splice(0).map(({ connection }) => connection.close()));
  });

  afterAll(async () => {
    await server.stop(natsHookDeadline(NATS_STOP_HOOK_MS));
  }, NATS_STOP_HOOK_MS);

  async function signIn(credential: () => SessionNatsCredential): Promise<SignedIn> {
    const made = await brokerSignIn({
      credential,
      servers: [server.url],
      connectionName: "a host",
      warn: () => {},
    })();
    signedIn.push(made);
    return made;
  }

  function follow({ connection, follow: start }: SignedIn) {
    const seen: string[] = [];
    stops.push(start(() => seen.push("changed")));
    void (async () => {
      for await (const { type } of connection.status()) {
        if (type === "reconnect") seen.push("reconnected");
      }
    })();
    return seen;
  }

  test("gives the connection and the rights of the token that opened it", async () => {
    const { connection, rights } = await signIn(new Broker(rightsTo("ACME")).credential);
    expect(rights?.projects).toEqual(["ACME"]);
    expect(connection.isClosed()).toBe(false);
  });

  test("states no rights where the broker names none, or ones that no request can state", async () => {
    expect((await signIn(new Broker(undefined).credential)).rights).toBeUndefined();
    const unknown = { ...rightsTo("ACME"), scope: "a-later-scope" };
    expect((await signIn(new Broker(unknown).credential)).rights).toBeUndefined();
  });

  test("a renewed token with the same rights keeps the connection, which comes back with it", async () => {
    const broker = new Broker(rightsTo("ACME"));
    broker.due = Date.now() + 50;
    const seen = follow(await signIn(broker.credential));
    broker.token = 2;
    await until("the connection to come back", () => seen.length > 0);
    expect([seen, broker.renewals]).toEqual([["reconnected"], 1]);
  });

  test("one with other rights leaves the connection as it is, and says so", async () => {
    const broker = new Broker(rightsTo("ACME"));
    broker.due = Date.now() + 50;
    const signed = await signIn(broker.credential);
    const seen = follow(signed);
    broker.token = 2;
    broker.authority = rightsTo("ACME", "OPS");
    await until("the word", () => seen.length > 0);
    await signed.connection.flush();
    expect([seen, signed.connection.stats().inMsgs]).toEqual([["changed"], 0]);
  });
});
