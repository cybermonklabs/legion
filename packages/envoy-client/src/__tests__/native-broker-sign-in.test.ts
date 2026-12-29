import { expect, test } from "bun:test";
import { newDpopKey } from "@legion/cipher-client/dpop";
import type { BrokerToken } from "@legion/cipher-client/token-client";
import type { ConnectionOptions, NatsConnection } from "@nats-io/nats-core";
import { MemoryHub } from "../../test/native/memory-nats";
import { rightsTo, SESSION } from "../../test/native/hub-bench";
import { Timeline } from "../../test/native/role-mail-runs/timeline";
import { brokerSignIn } from "../native/broker-sign-in";
import type { BrokerNatsCredential, NatsToken, SessionNatsCredential } from "../nats-credential";

const key = await newDpopKey();
function rig() {
  const clock = new Timeline(1800000000000, 30);
  const hub = new MemoryHub(clock);
  let token: BrokerToken = {
    accessToken: "token-1",
    tokenType: "DPoP",
    expiresAt: new Date(Date.now() + 3600000),
    credentialId: "test",
    credentialExpiresAt: null,
    scope: "read",
    approveRequest: null,
    path: "",
    pathProblem: "",
    authority: rightsTo("ACME"),
  };
  let generation = 1;
  let presented = "";
  let renew = () => {};
  const credential: BrokerNatsCredential = {
    ready: async () => {},
    authenticator: () => {
      presented = token.accessToken;
      return { auth_token: presented };
    },
    expiresAt: () => token.expiresAt,
    renew: async () => renew(),
    needsReconnect: () => presented !== token.accessToken,
    tokenGeneration: () => generation,
    tokenSession: () => SESSION,
    asksAgain: () => false,
    awaitsAdmission: () => false,
    refused: () => undefined,
    admitted: () => {},
    admissions: () => ({ count: 0, dialedAt: undefined }),
  };
  return {
    clock,
    hub,
    credential,
    token: (): NatsToken => ({ token, key, session: SESSION }),
    change: (authority: BrokerToken["authority"] = rightsTo("ACME", "OPS")) => {
      generation += 1;
      token = { ...token, accessToken: `token-${generation}`, authority };
    },
    renews: (run: () => void) => {
      renew = run;
    },
  };
}

async function authenticate(options: ConnectionOptions): Promise<string> {
  if (typeof options.authenticator !== "function") throw new Error("no authenticator");
  const auth = await options.authenticator("nonce");
  if (auth === undefined || !("auth_token" in auth)) throw new Error("no broker token");
  return auth.auth_token;
}

test("A10: changed token during dial closes its connection before returning the new snapshot", async () => {
  const r = rig();
  const gate = Promise.withResolvers<void>();
  const connections: NatsConnection[] = [];
  const presented: string[] = [];
  const signIn = brokerSignIn({
    credential: () => r.credential,
    token: r.token,
    servers: ["nats://unused"],
    connectionName: "host",
    warn: () => {},
    clock: r.clock,
    dial: async (options) => {
      presented.push(await authenticate(options));
      const connection = r.hub.connect();
      connections.push(connection);
      if (connections.length === 1) await gate.promise;
      return connection;
    },
  });
  const signingIn = signIn();
  await r.clock.runUntil(r.clock.now());
  r.change();
  gate.resolve();
  const signed = await signingIn;
  expect(presented).toEqual(["token-1", "token-2"]);
  expect(connections.map((connection) => connection.isClosed())).toEqual([true, false]);
  expect(signed.rights?.projects).toEqual(["ACME", "OPS"]);
  expect(signed.current()).toBe(true);
  r.change();
  expect(signed.current()).toBe(false);
  await signed.connection.close();
});

test("A10: reading a changed snapshot before authentication cannot mix token and authority", async () => {
  const r = rig();
  const tokens: string[] = [];
  const signed = await brokerSignIn({
    credential: () => r.credential,
    token: r.token,
    servers: ["nats://unused"],
    connectionName: "host",
    warn: () => {},
    clock: r.clock,
    dial: async (options) => {
      if (tokens.length === 0) r.change();
      tokens.push(await authenticate(options));
      return r.hub.connect();
    },
  })();
  expect(tokens).toEqual(["token-1", "token-2"]);
  expect(signed.rights?.projects).toEqual(["ACME", "OPS"]);
  await signed.connection.close();
});

test("A5: a token with no authority enables no role mail", async () => {
  const r = rig();
  r.change(null);
  const signed = await brokerSignIn({
    credential: () => r.credential,
    token: r.token,
    servers: ["nats://unused"],
    connectionName: "host",
    warn: () => {},
    clock: r.clock,
    dial: async (options) => {
      await authenticate(options);
      return r.hub.connect();
    },
  })();
  expect(signed.rights).toBeUndefined();
  await signed.connection.close();
});

test("A5: a token without rights is renewed on its connection until one states them", async () => {
  const r = rig();
  r.change(null);
  let dials = 0;
  const signIn = brokerSignIn({
    credential: () => ({ ...r.credential, renewsAt: () => new Date() }),
    token: r.token,
    servers: ["nats://unused"],
    connectionName: "host",
    warn: () => {},
    clock: r.clock,
    dial: async (options) => {
      dials += 1;
      await authenticate(options);
      return Object.assign(r.hub.connect(), { reconnect: () => authenticate(options) });
    },
  });
  const signed = await signIn();
  let renewals = 0;
  r.renews(() => {
    renewals += 1;
    r.change(renewals < 3 ? null : rightsTo("ACME"));
  });
  const { promise, resolve } = Promise.withResolvers<void>();
  const unfollow = signed.follow?.(resolve);
  await promise;
  unfollow?.();
  expect(renewals).toBe(3);
  expect(dials).toBe(1);
  expect((await signIn()).rights?.projects).toEqual(["ACME"]);
  await signed.connection.close();
});

test("A5: a warning that the host throws on does not end the renewal", async () => {
  const r = rig();
  r.change(null);
  const { promise, resolve, reject } = Promise.withResolvers<void>();
  process.on("unhandledRejection", reject);
  const signed = await brokerSignIn({
    credential: () => ({
      ...r.credential,
      renewsAt: () => new Date(),
      expiresAt: () => new Date(Date.now() + 1),
    }),
    token: r.token,
    servers: ["nats://unused"],
    connectionName: "host",
    warn: () => {
      throw new Error("the log is full");
    },
    clock: r.clock,
    dial: async (options) => {
      await authenticate(options);
      return r.hub.connect();
    },
  })();
  let tries = 0;
  r.renews(() => {
    tries += 1;
    if (tries === 1) throw new Error("the broker is away");
    r.change(rightsTo("ACME"));
  });
  const unfollow = signed.follow?.(resolve);
  try {
    await promise;
  } finally {
    process.off("unhandledRejection", reject);
    unfollow?.();
    await signed.connection.close();
  }
  expect(tries).toBe(2);
});

test("A5: a token from a file states no rights, and is not followed for them", async () => {
  const r = rig();
  const signed = await brokerSignIn({
    credential: () => ({ ...r.credential, file: true }) as unknown as SessionNatsCredential,
    token: r.token,
    servers: ["nats://unused"],
    connectionName: "host",
    warn: () => {},
    clock: r.clock,
    dial: async () => r.hub.connect(),
  })();
  expect(signed.rights).toBeUndefined();
  expect(signed.follow).toBeUndefined();
  await signed.connection.close();
});

test("A11: an old connection redials with its old snapshot while replacement sign-in hangs", async () => {
  const r = rig();
  const options: ConnectionOptions[] = [];
  const gate = Promise.withResolvers<NatsConnection>();
  const signIn = brokerSignIn({
    credential: () => r.credential,
    token: r.token,
    servers: ["nats://unused"],
    connectionName: "host",
    warn: () => {},
    clock: r.clock,
    dial: async (dialOptions) => {
      options.push(dialOptions);
      await authenticate(dialOptions);
      return options.length === 1 ? r.hub.connect() : gate.promise;
    },
  });
  const old = await signIn();
  r.change();
  const replacement = signIn();
  await r.clock.runUntil(r.clock.now());
  const first = options[0];
  if (first === undefined) throw new Error("no first dial");
  expect(await authenticate(first)).toBe("token-1");
  expect(old.rights?.projects).toEqual(["ACME"]);
  const next = r.hub.connect();
  gate.resolve(next);
  const newer = await replacement;
  expect(newer.rights?.projects).toEqual(["ACME", "OPS"]);
  const second = options[1];
  if (second === undefined) throw new Error("no second dial");
  expect(await authenticate(second)).toBe("token-2");
  await old.connection.close();
  await newer.connection.close();
});
