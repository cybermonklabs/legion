import { afterEach, expect, mock, setSystemTime, spyOn, test } from "bun:test";
import { generateKeyPairSync } from "node:crypto";
import { mkdtempSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { setImmediate as nextTurn } from "node:timers/promises";
import { newDpopKey } from "@legion/cipher-client/dpop";
import type { BrokerToken } from "@legion/cipher-client/token-client";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { until } from "@legion/test-fixtures/wait";
import { type ConnectionOptions, errors, type NatsConnection } from "@nats-io/nats-core";
import { rightsTo, SESSION } from "../../test/native/hub-bench";
import { type MemoryConnection, MemoryHub } from "../../test/native/memory-nats";
import { NATIVE_CAPABLE, PATH_SERVERS } from "../../test/native/path-token";
import { Timeline } from "../../test/native/role-mail-runs/timeline";
import { brokerCredential, heldTokenFor } from "../broker-credential";
import { messageFor } from "../errors";
import { createTransportPath } from "../host/transport-path";
import { brokerSignIn } from "../native/broker-sign-in";
import type { SignedIn } from "../native/mail-connection";
import { NatsListHeldError } from "../nats-connection";
import { type NatsToken, type NatsTokenFunctions, sharedTokenFunctions } from "../nats-credential";
import { natsBrokerStandIns } from "./broker-stand-ins";

const key = await newDpopKey();
const REFUSED = "'Authorization Violation'";
const TOKEN_LIFE_MS = 3600000;
const { podEnvironment } = natsBrokerStandIns("native-broker-sign-in");

afterEach(() => {
  setSystemTime();
  mock.restore();
});

function rig(about: { readonly expiresInMs?: number; readonly renewsAtOnce?: boolean } = {}) {
  const clock = new Timeline(1800000000000, 30);
  const hub = new MemoryHub(clock);
  let made = 0;
  let onTrade = () => {};
  const next = (authority: BrokerToken["authority"], sends = ""): NatsToken => {
    made += 1;
    return {
      token: {
        accessToken: `token-${made}`,
        tokenType: "DPoP",
        expiresAt: new Date(Date.now() + (about.expiresInMs ?? TOKEN_LIFE_MS)),
        credentialId: "test",
        credentialExpiresAt: null,
        scope: "read",
        approveRequest: null,
        path: "",
        pathPlace: null,
        pathProblem: "",
        listDiffers: "",
        sends,
        authority,
      },
      key,
      session: SESSION,
      ...(about.renewsAtOnce && { renewsAt: Date.now() }),
    };
  };
  let inHand = next(rightsTo("ACME"));
  const dropped: string[] = [];
  const tokens: NatsTokenFunctions = {
    trade: async () => {
      onTrade();
      return inHand;
    },
    held: () => inHand,
    drop: ({ token }) => dropped.push(token.accessToken),
  };
  return {
    clock,
    hub,
    dropped,
    options: {
      env: {},
      session: SESSION,
      tokens,
      servers: { urls: ["nats://unused"], setting: "ENVOY_NATIVE_NATS_URL" },
      connectionName: "host",
      warn: () => {},
      clock,
    },
    change: (authority: BrokerToken["authority"] = rightsTo("ACME", "OPS"), sends = "") => {
      inHand = next(authority, sends);
    },
    trades: (run: () => void) => {
      onTrade = run;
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
    ...r.options,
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
  expect(signed.current()).toBe(true);
  r.change(rightsTo("OPS"));
  expect(signed.current()).toBe(false);
  await signed.connection.close();
});

test("the present token says whether the session stores its own messages, on the same connection", async () => {
  const r = rig();
  const signed = await brokerSignIn({ ...r.options, dial: async () => r.hub.connect() })();
  expect(signed.ownSends?.()).toBe(false);
  r.change(rightsTo("ACME"), "own");
  expect(signed.ownSends?.()).toBe(true);
  expect(signed.current()).toBe(true);
  r.change(rightsTo("ACME"), "a word of a newer broker");
  expect(signed.ownSends?.()).toBe(false);
  await signed.connection.close();
});

test("A10: reading a changed snapshot before authentication cannot mix token and authority", async () => {
  const r = rig();
  const tokens: string[] = [];
  const signed = await brokerSignIn({
    ...r.options,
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
    ...r.options,
    dial: async (options) => {
      await authenticate(options);
      return r.hub.connect();
    },
  })();
  expect(signed.rights).toBeUndefined();
  await signed.connection.close();
});

test("A5: a token without rights is renewed on its connection until one states them", async () => {
  const r = rig({ renewsAtOnce: true });
  r.change(null);
  let dials = 0;
  const signIn = brokerSignIn({
    ...r.options,
    dial: async (options) => {
      dials += 1;
      await authenticate(options);
      return Object.assign(r.hub.connect(), { reconnect: () => authenticate(options) });
    },
  });
  const signed = await signIn();
  let renewals = 0;
  r.trades(() => {
    renewals += 1;
    r.change(renewals < 3 ? null : rightsTo("ACME"));
  });
  const { promise, resolve } = Promise.withResolvers<void>();
  const unfollow = signed.follow?.(resolve);
  await promise;
  unfollow?.();
  expect(renewals).toBe(3);
  expect(dials).toBe(1);
  r.trades(() => {});
  expect((await signIn()).rights?.projects).toEqual(["ACME"]);
  await signed.connection.close();
});

test("the host's log tells a native connection that is gone for 60 s, and its end", async () => {
  const r = rig();
  const warned: string[] = [];
  const connection = r.hub.connect();
  const signed = await brokerSignIn({
    ...r.options,
    warn: (text) => warned.push(text),
    dial: async (options) => {
      await authenticate(options);
      return connection;
    },
  })();
  connection.break();
  await nextTurn();
  await r.clock.runUntil(r.clock.now() + 59_999);
  expect(warned).toEqual([]);
  await r.clock.runUntil(r.clock.now() + 1);
  connection.comeBack();
  await until("the line of the end", () => warned.length > 1);
  expect(warned).toEqual([
    `the session ${SESSION} has had no NATS connection for 60 s (dials: 0)`,
    `the session ${SESSION} has a NATS connection again, after 60 s without one (dials: 0)`,
  ]);
  await signed.connection.close();
});

test("A5: a warning that the host throws on does not end the renewal", async () => {
  const r = rig({ renewsAtOnce: true, expiresInMs: 500 });
  r.change(null);
  const { promise, resolve, reject } = Promise.withResolvers<void>();
  process.on("unhandledRejection", reject);
  const signed = await brokerSignIn({
    ...r.options,
    warn: () => {
      throw new Error("the log is full");
    },
    dial: async (options) => {
      await authenticate(options);
      return r.hub.connect();
    },
  })();
  let tries = 0;
  r.trades(() => {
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
  const dir = mkdtempSync(join(tmpdir(), "role-key-"));
  const { privateKey } = generateKeyPairSync("ec", { namedCurve: "P-256" });
  writeFileSync(join(dir, "key.pem"), privateKey.export({ type: "pkcs8", format: "pem" }), {
    mode: 0o600,
  });
  writeFileSync(
    join(dir, "token"),
    JSON.stringify({
      access_token: "file-token",
      token_type: "DPoP",
      expires_at: new Date(Date.now() + 3600000).toISOString(),
      session: SESSION,
    })
  );
  const signed = await brokerSignIn({
    ...r.options,
    env: {
      AGENT_SECRETS_MACHINE_IDENTITY: "token-file",
      CIPHER_TOKEN_FILE: join(dir, "token"),
      AGENT_SECRETS_SESSION: SESSION,
      AGENT_SECRETS_KEY_DIR: dir,
    },
    dial: async () => r.hub.connect(),
  })();
  rmSync(dir, { recursive: true });
  expect(signed.rights).toBeUndefined();
  expect(signed.follow).toBeUndefined();
  await signed.connection.close();
});

test("A10: the hub's refusals drop the token that the connection presents, not one before it", async () => {
  const r = rig();
  const dials: MemoryConnection[] = [];
  const signed = await brokerSignIn({
    ...r.options,
    dial: async (options) => {
      await authenticate(options);
      if (dials.length === 0) r.change();
      const connection = r.hub.connect();
      dials.push(connection);
      return connection;
    },
  })();
  const unfollow = signed.follow?.(() => {});
  for (const _ of [1, 2]) dials[1]?.report(new errors.AuthorizationError(REFUSED));
  await until("a token to be dropped", () => r.dropped.length > 0);
  expect(r.dropped).toEqual(["token-2"]);
  unfollow?.();
  await signed.connection.close();
});

test("A10: a hub that refuses every dial has one token dropped until a connection stands", async () => {
  const r = rig();
  let works = false;
  const signIn = brokerSignIn({
    ...r.options,
    dial: async (options) => {
      await authenticate(options);
      if (!works) throw new errors.AuthorizationError(REFUSED);
      return r.hub.connect();
    },
  });
  const attempt = async () => {
    const ends = signIn().then(
      (signed) => signed.connection.close(),
      () => "refused"
    );
    await r.clock.runUntil(r.clock.now() + 60_000);
    return ends;
  };
  for (const _ of [1, 2, 3]) expect(await attempt()).toBe("refused");
  expect(r.dropped).toEqual(["token-1"]);
  works = true;
  await attempt();
  works = false;
  await attempt();
  expect(r.dropped).toEqual(["token-1", "token-1"]);
});

test("a failed dial names the setting of its servers, and no address of them", async () => {
  const r = rig();
  const secret = fixtureSecret("nats");
  const url = `nats://${secret}@native.example.com:4222`;
  const failure = await brokerSignIn({
    ...r.options,
    servers: { urls: [url], setting: "ENVOY_NATIVE_NATS_URL" },
    dial: async () => {
      throw new Error(`no route to ${url}`);
    },
  })().then(() => "signed in", messageFor);
  expect(failure).toContain("ENVOY_NATIVE_NATS_URL");
  expect(failure).not.toContain(secret);
  expect(failure).not.toContain("native.example.com");
});

test("A10: a connection that opened is closed where the token in hand cannot be read", async () => {
  const r = rig();
  let isOpen = false;
  const signingIn = brokerSignIn({
    ...r.options,
    tokens: {
      ...r.options.tokens,
      held: (name) => {
        if (isOpen) throw new Error("no token can be read");
        return r.options.tokens.held(name);
      },
    },
    dial: async (options) => {
      await authenticate(options);
      isOpen = true;
      return r.hub.connect();
    },
  })();
  await expect(signingIn).rejects.toThrow("no token can be read");
  expect(r.hub.connected).toBe(0);
});

test("rule 14: a host's token client keeps its methods and its state", async () => {
  const r = rig();
  class Client implements NatsTokenFunctions {
    readonly #tokens = r.options.tokens;
    trade(signal?: AbortSignal, waitForReady?: boolean) {
      return this.#tokens.trade(signal, waitForReady);
    }
    held(session: string) {
      return this.#tokens.held(session);
    }
    drop(token: NatsToken) {
      this.#tokens.drop(token);
    }
  }
  let connection: MemoryConnection | undefined;
  const signed = await brokerSignIn({
    ...r.options,
    tokens: new Client(),
    dial: async (options) => {
      await authenticate(options);
      const made = r.hub.connect();
      connection = made;
      return made;
    },
  })();
  const unfollow = signed.follow?.(() => {});
  for (const _ of [1, 2]) connection?.report(new errors.AuthorizationError(REFUSED));
  await until("a token to be dropped", () => r.dropped.length > 0);
  expect(r.dropped).toEqual(["token-1"]);
  unfollow?.();
  await signed.connection.close();
});

test("A11: an old connection whose token has lapsed never presents one of other rights", async () => {
  const r = rig();
  let dialled: ConnectionOptions | undefined;
  const signed = await brokerSignIn({
    ...r.options,
    dial: async (options) => {
      dialled = options;
      await authenticate(options);
      return r.hub.connect();
    },
  })();
  setSystemTime(new Date(Date.now() + TOKEN_LIFE_MS));
  r.change();
  if (dialled === undefined) throw new Error("no dial");
  await expect(authenticate(dialled)).rejects.toThrow("no broker token");
  r.change(rightsTo("ACME"));
  expect(await authenticate(dialled)).toBe("token-3");
  await signed.connection.close();
});

test("A11: a renewal that lands other rights leaves the old connection its own token", async () => {
  const r = rig({ renewsAtOnce: true });
  let dialled: ConnectionOptions | undefined;
  const warned: string[] = [];
  const signed = await brokerSignIn({
    ...r.options,
    warn: (text) => warned.push(text),
    dial: async (options) => {
      dialled = options;
      await authenticate(options);
      return r.hub.connect();
    },
  })();
  r.trades(() => r.change());
  const { promise, resolve } = Promise.withResolvers<void>();
  const unfollow = signed.follow?.(resolve);
  await promise;
  await nextTurn();
  expect(signed.current()).toBe(false);
  if (dialled === undefined) throw new Error("no dial");
  expect(await authenticate(dialled)).toBe("token-1");
  expect(warned).toEqual([]);
  unfollow?.();
  await signed.connection.close();
});

test("A11: an old connection redials with its old snapshot while replacement sign-in hangs", async () => {
  const r = rig();
  const options: ConnectionOptions[] = [];
  const gate = Promise.withResolvers<NatsConnection>();
  const signIn = brokerSignIn({
    ...r.options,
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

test("a redial trades before it presents an admitted token again, where the host's tokens ask for that", async () => {
  const r = rig();
  let isDropped = false;
  let dialled: ConnectionOptions | undefined;
  const signed = await brokerSignIn({
    ...r.options,
    tokens: {
      ...r.options.tokens,
      tradeBeforeRedial: true,
      held: (name) => (isDropped ? undefined : r.options.tokens.held(name)),
      drop: (token) => {
        isDropped = true;
        r.options.tokens.drop(token);
      },
    },
    dial: async (options) => {
      dialled = options;
      await authenticate(options);
      return r.hub.connect();
    },
  })();
  r.trades(() => {
    r.change(rightsTo("ACME"));
    isDropped = false;
  });
  if (dialled === undefined) throw new Error("no dial");
  const redial = await authenticate(dialled).catch(() => "no token until the trade answers");
  expect(redial).toBe("no token until the trade answers");
  await nextTurn();
  expect(await authenticate(dialled)).toBe("token-2");
  expect(r.dropped).toEqual(["token-1"]);
  await signed.connection.close();
});

test("a sign-in whose rights change before its first CONNECT starts again at once, where the host's tokens ask for a trade", async () => {
  const r = rig();
  const shown: string[] = [];
  let dials = 0;
  const signingIn = brokerSignIn({
    ...r.options,
    tokens: { ...r.options.tokens, tradeBeforeRedial: true },
    dial: async (options) => {
      dials += 1;
      if (dials === 1) r.change();
      shown.push(await authenticate(options));
      return r.hub.connect();
    },
  })();
  await nextTurn();
  expect(shown).toEqual(["token-2"]);
  const signed = await signingIn;
  expect(signed.rights?.projects).toEqual(["ACME", "OPS"]);
  await signed.connection.close();
});

async function pathHost(tokens?: NatsTokenFunctions) {
  const r = rig();
  let rights = rightsTo("ACME");
  let held: NatsToken | undefined;
  let refuses = false;
  let path = "native";
  let gate: Promise<void> | undefined;
  let reports = (_up: boolean) => {};
  let signIn: () => Promise<SignedIn> = () => Promise.reject(new Error("no native start"));
  const shown: string[] = [];
  const dropped: string[] = [];
  const starts: string[] = [];
  const controller = createTransportPath({
    onPath: () => undefined,
    context: {},
    capabilities: NATIVE_CAPABLE,
    servers: PATH_SERVERS,
    firstConnectionStands: true,
    deliveryModes: { kind: "known", takes: [] },
    broker: {
      admitted: () => {},
      trade: async () => {
        if (held !== undefined) return held;
        r.change(rights);
        const next = await r.options.tokens.trade();
        held = { ...next, token: { ...next.token, path } };
        return held;
      },
      held: () => held,
      drop: (token) => {
        if (token !== held) return;
        dropped.push(token.token.accessToken);
        held = undefined;
      },
      ...tokens,
    },
    startRelay: async ({ connection }) => {
      starts.push("relay");
      connection(true);
      return { close: async () => {}, sendFrame: () => true, onOrder: () => {} };
    },
    startNative: async ({ tokens, connection }) => {
      if (tokens === undefined) throw new Error("no token functions");
      starts.push("native");
      reports = connection;
      signIn = brokerSignIn({
        ...r.options,
        tokens,
        dial: async (options) => {
          shown.push(await authenticate(options));
          if (refuses) throw new errors.AuthorizationError(REFUSED);
          const opened = r.hub.connect();
          const release = gate;
          gate = undefined;
          await release;
          return opened;
        },
      });
      const signed = await signIn();
      connection(true);
      return {
        close: () => signed.connection.close(),
        sendFrame: () => true,
        onOrder: () => {},
      };
    },
    tell: () => {},
    onError: (error) => {
      throw error;
    },
  });
  await controller.start();
  return {
    controller,
    clock: r.clock,
    shown,
    dropped,
    starts,
    signIn: () => signIn(),
    reports: (up: boolean) => reports(up),
    renewsWith: (projects: readonly string[]) => {
      rights = rightsTo(...projects);
      held = undefined;
    },
    movesTo: (next: string) => {
      path = next;
    },
    holdsNextDial: () => {
      const { promise, resolve } = Promise.withResolvers<void>();
      gate = promise;
      return resolve;
    },
    refuse: () => {
      refuses = true;
    },
  };
}

test("a session's next sign-in never repeats the token of one that took over with other rights", async () => {
  const host = await pathHost();
  host.renewsWith(["ACME", "OPS"]);
  const second = await host.signIn();
  expect(second.rights?.projects).toEqual(["ACME", "OPS"]);
  host.reports(false);
  await second.connection.close();
  const third = await host.signIn();
  expect(host.shown).toEqual(["token-2", "token-3", "token-4"]);
  expect(host.starts).toEqual(["native"]);
  await third.connection.close();
  await host.controller.close();
});

test("a refused sign-in with other rights leaves the session's standing connection up", async () => {
  const host = await pathHost();
  host.renewsWith(["ACME", "OPS"]);
  host.refuse();
  const ended = host.signIn().then(
    () => "signed in",
    () => "refused"
  );
  await host.clock.runUntil(host.clock.now() + 60_000);
  expect(await ended).toBe("refused");
  expect(host.dropped).toEqual(["token-3"]);
  expect(host.controller.status()).toEqual({ kind: "connected", path: "native" });
  expect(host.controller.sendFrame(Uint8Array.of(1))).toBe(true);
  await host.controller.close();
});

test("two sign-ins that stand in the other order leave neither token to be shown again", async () => {
  const host = await pathHost();
  const release = host.holdsNextDial();
  host.renewsWith(["ACME"]);
  const first = host.signIn();
  await until("the first sign-in's open dial", () => host.shown.length === 2);
  host.renewsWith(["ACME"]);
  const second = await host.signIn();
  release();
  await (await first).connection.close();
  await second.connection.close();
  host.reports(false);
  host.movesTo("legacy");
  const third = await host.signIn().then(
    () => "signed in",
    () => "refused"
  );
  await nextTurn();
  expect(host.shown).toEqual(["token-2", "token-3", "token-4"]);
  expect(third).toBe("refused");
  expect(host.starts).toEqual(["native", "relay"]);
  expect(host.controller.status()).toEqual({ kind: "connected", path: "relay" });
  await host.controller.close();
});

test("a new token whose answer names no path does not hold up the next request for one", async () => {
  const host = await pathHost();
  const signed = await host.signIn();
  const asksAnew = async () => {
    const ends = signed.refresh?.(new AbortController().signal).catch(() => "none came");
    await host.clock.runUntil(host.clock.now() + 20_000);
    return Promise.race([ends, nextTurn().then(() => "it still waits")]);
  };
  host.movesTo("elsewhere");
  host.renewsWith(["ACME"]);
  expect(await asksAnew()).toBe("none came");
  expect(host.controller.status()).toEqual({ kind: "connected", path: "native" });
  host.movesTo("native");
  host.renewsWith(["ACME"]);
  expect(await asksAnew()).toBe(true);
  await signed.connection.close();
  await host.controller.close();
});

for (const isBehindPath of [false, true])
  test(`a token that another user of the shared client asked for before the call is not the new one${isBehindPath ? ", also where the host selects the path" : ""}`, async () => {
    const env = podEnvironment("http://broker.test");
    let requests = 0;
    const arrived = Promise.withResolvers<void>();
    const gate = Promise.withResolvers<void>();
    const answer = async () => {
      requests += 1;
      const number = requests;
      if (number === 2) {
        arrived.resolve();
        await gate.promise;
      }
      return Response.json({
        access_token: `shared-${number}`,
        issued_token_type: "urn:ietf:params:oauth:token-type:access_token",
        token_type: "DPoP",
        expires_in: 600,
        envoy_path: "native",
        authority: rightsTo("ACME"),
      });
    };
    spyOn(globalThis, "fetch").mockImplementation(answer as unknown as typeof fetch);
    const tokens = sharedTokenFunctions(env, SESSION);
    const r = rig();
    const host = isBehindPath ? await pathHost(tokens) : undefined;
    const signIn =
      host?.signIn ??
      brokerSignIn({
        ...r.options,
        tokens,
        dial: async (options) => {
          await authenticate(options);
          return r.hub.connect();
        },
      });
    const signed = await signIn();
    const other = brokerCredential(env, SESSION);
    const headers = await other.headers("GET", "http://dispatch.test/");
    other.stale?.(undefined, headers);
    const others = other.headers("GET", "http://dispatch.test/");
    await arrived.promise;
    const isSame = signed.refresh?.(new AbortController().signal);
    await nextTurn();
    gate.resolve();
    await others;
    expect(await isSame).toBe(true);
    expect(requests).toBe(3);
    expect(heldTokenFor(env, SESSION)?.token.accessToken).toBe("shared-3");
    await signed.connection.close();
    await host?.controller.close();
  });

test("RI17: after one renewal at once, each new token waits for a pause, until a valid one comes", async () => {
  const r = rig();
  const asked: number[] = [];
  const from = r.clock.now();
  const problem = (isOver: boolean) => {
    r.change(rightsTo("OPS"));
    Object.assign(r.options.tokens.held(SESSION)?.token ?? {}, {
      pathProblem: isOver ? "" : "try_again",
    });
  };
  problem(false);
  r.trades(() => {
    asked.push(r.clock.now());
    problem(asked.length > 3);
  });
  const signingIn = brokerSignIn({
    ...r.options,
    dial: async (options) => {
      await authenticate(options);
      if (asked.length <= 3) throw new errors.AuthorizationError(REFUSED);
      return r.hub.connect();
    },
  });
  let signed: SignedIn | undefined;
  while (signed === undefined) {
    const ends = signingIn().catch(() => undefined);
    await r.clock.runUntil(r.clock.now() + 60_000);
    signed = await ends;
  }
  expect(signed.rights?.projects).toEqual(["OPS"]);
  const [first = 0, ...later] = asked.map((at, one) => at - (asked[one - 1] ?? from));
  expect(first).toBeLessThan(1_000);
  expect(later).toHaveLength(3);
  expect(Math.min(...later)).toBeGreaterThanOrEqual(2_000);
  expect(r.dropped).toEqual([]);
  await signed.connection.close();
});

test("RI14: a token of another list ends the dial at its first refusal, with the parts that differ", async () => {
  const r = rig();
  Object.assign(r.options.tokens.held(SESSION)?.token ?? {}, {
    pathProblem: "another_list",
    listDiffers: "projects",
  });
  let dials = 0;
  const signingIn = brokerSignIn({
    ...r.options,
    dial: async (options) => {
      dials += 1;
      await authenticate(options);
      throw new errors.AuthorizationError(REFUSED);
    },
  })();
  const error = await signingIn.catch((error: unknown) => error);
  expect(error).toBeInstanceOf(NatsListHeldError);
  expect(error).toMatchObject({ listDiffers: "projects" });
  expect(dials).toBe(1);
});
