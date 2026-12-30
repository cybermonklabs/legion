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
import type { NatsConnection } from "@nats-io/nats-core";
import { connect } from "@nats-io/transport-node";
import { StandInBroker } from "../../test/native/stand-in-broker";
import {
  NATS_START_HOOK_MS,
  NATS_STOP_HOOK_MS,
  natsHookDeadline,
  natsServer,
  useNatsServerDirectory,
} from "../../test/nats-server";
import { brokerSignIn } from "../native/broker-sign-in";
import type { SignedIn } from "../native/role-links";
import type { SessionNatsCredential } from "../nats-credential";

setDefaultTimeout(HANG_GUARD_MS);

const directory = useNatsServerDirectory();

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
    const { connection, rights } = await signIn(new StandInBroker(rightsTo("ACME")).credential);
    expect(rights?.projects).toEqual(["ACME"]);
    expect(connection.isClosed()).toBe(false);
  });

  test("states no rights where the broker names none, or ones that no request can state", async () => {
    expect((await signIn(new StandInBroker(undefined).credential)).rights).toBeUndefined();
    const unknown = { ...rightsTo("ACME"), scope: "a-later-scope" };
    expect((await signIn(new StandInBroker(unknown).credential)).rights).toBeUndefined();
  });

  test("a renewed token with the same rights keeps the connection, which comes back with it", async () => {
    const broker = new StandInBroker(rightsTo("ACME"));
    broker.due = Date.now() + 50;
    const seen = follow(await signIn(broker.credential));
    broker.token = 2;
    await until("the connection to come back", () => seen.length > 0);
    expect([seen, broker.renewals]).toEqual([["reconnected"], 1]);
  });

  test("one with other rights leaves the connection as it is, and says so", async () => {
    const broker = new StandInBroker(rightsTo("ACME"));
    broker.due = Date.now() + 50;
    const signed = await signIn(broker.credential);
    const seen = follow(signed);
    broker.token = 2;
    broker.authority = rightsTo("ACME", "OPS");
    await until("the word", () => seen.length > 0);
    await signed.connection.flush();
    expect([seen, signed.connection.stats().inMsgs]).toEqual([["changed"], 0]);
  });

  test("closes a connection whose rights change after it presents its token, and opens another", async () => {
    const broker = new StandInBroker(rightsTo("ACME"));
    const credential = broker.credential();
    const presented: unknown[] = [];
    const changeRights = () => {
      broker.token = 2;
      broker.authority = rightsTo("ACME", "OPS");
      void credential.renew();
    };
    const dialled: NatsConnection[] = [];
    const signed = await brokerSignIn({
      credential: () => ({
        ...credential,
        authenticator: () => {
          const auth = credential.authenticator();
          presented.push(auth);
          if (presented.length === 1) queueMicrotask(changeRights);
          return auth;
        },
      }),
      servers: [server.url],
      connectionName: "a host",
      warn: () => {},
      dial: async (options) => {
        const connection = await connect(options);
        dialled.push(connection);
        return connection;
      },
    })();
    signedIn.push(signed);
    expect(presented).toEqual([{ auth_token: "token-1" }, { auth_token: "token-2" }]);
    expect(signed.rights?.projects).toEqual(["ACME", "OPS"]);
    expect(dialled.map((each) => each.isClosed())).toEqual([true, false]);
    expect(signed.connection === dialled[1]).toBe(true);
  });
});
