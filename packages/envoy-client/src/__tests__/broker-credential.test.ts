import { expect, setDefaultTimeout, setSystemTime, spyOn, test } from "bun:test";
import { writeFileSync } from "node:fs";
import * as path from "node:path";
import * as cipherEnvironment from "@legion/cipher-client/environment";
import { METADATA_HOST_VAR } from "@legion/cipher-client/metadata-identity";
import { NoSignInClientError } from "@legion/cipher-client/signins";
import {
  signedIn,
  stubIssuer,
  thumbprintOf,
  writeSignIn,
} from "@legion/cipher-client/test/sign-ins";
import type { BrokerOperation } from "@legion/cipher-client/token-client";
import {
  FORM_AS_OF,
  FORM_LAUNCHER_CREDENTIAL,
  FORM_SCOPE,
  SCOPE_READ,
  SUBJECT_TOKEN_TYPE_PERSON,
} from "@legion/cipher-client/wire";
import { turnsUntil } from "@legion/test-fixtures/fake-clock";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { HANG_GUARD_MS } from "@legion/test-fixtures/hang-guard";
import { consumerDelivery } from "../../test/subscribe-answer";
import type { RequestCredential } from "../bearer";
import { brokerCredential, brokerTokenFor, forgetBrokerSession } from "../broker-credential";
import { type DispatchEnvironment, dispatchSettings } from "../dispatch-config";
import { DispatchClient } from "../dispatch-http";
import { readEnvoyConfig } from "../envoy-config";
import { envoySettings } from "../envoy-settings";
import { createEnvoyClient } from "../transport";
import { brokerStandIns } from "./broker-stand-ins";

setDefaultTimeout(HANG_GUARD_MS);

const { noFile, podEnvironment, projectedToken, servers, stubBroker, stubDispatch, tempDir } =
  brokerStandIns("broker-credential");

const PERSON_TOKEN = fixtureSecret("dsp");

test("a configured bearer is still the credential, whatever this machine could trade", async () => {
  const broker = stubBroker(600);
  const env = { ...podEnvironment(broker.url, "http://dispatch.test"), DISPATCH_TOKEN: "written" };
  const resolution = await dispatchSettings(env, await noFile(env));
  if (!resolution.enabled) throw new Error(`Dispatch is off: ${resolution.error}`);
  expect(resolution.credential.scheme).toBe("Bearer");
  expect(resolution.credential.secret()).toBe("written");
});

async function personalFile(env: DispatchEnvironment, serverUrl: string, token: string) {
  const file = path.join(tempDir(), "envoy.json");
  writeFileSync(file, JSON.stringify({ dispatch: { serverUrl, token } }));
  return readEnvoyConfig(file, env, { cwd: tempDir() });
}

test("told to hold its credential at the broker, a session reads no person's token", async () => {
  const broker = stubBroker(600);
  const env = podEnvironment(broker.url, "http://dispatch.test");
  const config = await personalFile(env, "http://dispatch.test", PERSON_TOKEN);

  const shadowed = await dispatchSettings(env, config, { session: "legion-demo-controller" });
  if (!shadowed.enabled) throw new Error(`Dispatch is off: ${shadowed.error}`);
  expect(shadowed.credential.secret()).toBe(PERSON_TOKEN);

  const forced = await dispatchSettings({ ...env, DISPATCH_TOKEN_BROKER: "1" }, config, {
    session: "legion-demo-controller",
  });
  if (!forced.enabled) throw new Error(`Dispatch is off: ${forced.error}`);
  expect(forced.credential.scheme).toBe("DPoP");
  expect(forced.url).toBe("http://dispatch.test");
});

test("told to hold its credential at the broker, a session reads no bearer variable either", async () => {
  const broker = stubBroker(600);
  const env = {
    ...podEnvironment(broker.url, "http://dispatch.test"),
    DISPATCH_TOKEN: PERSON_TOKEN,
    DISPATCH_TOKEN_BROKER: "1",
  };
  const resolution = await dispatchSettings(env, await noFile(env), {
    session: "legion-demo-controller",
  });
  if (!resolution.enabled) throw new Error(`Dispatch is off: ${resolution.error}`);
  expect(resolution.credential.scheme).toBe("DPoP");
});

// If this test fails because it is brittle, delete it.
test("told to hold a credential it cannot trade for, a session writes Dispatch with nothing", async () => {
  const broker = stubBroker(600);
  const env = {
    ...podEnvironment(broker.url, "http://dispatch.test"),
    DISPATCH_TOKEN: PERSON_TOKEN,
    DISPATCH_TOKEN_BROKER: "1",
  };

  const noBroker = await dispatchSettings({ ...env, AGENT_SECRETS_URL: "" }, await noFile(env));
  expect(noBroker.enabled).toBe(false);
  expect(noBroker.enabled === false && noBroker.error).toContain(
    "AGENT_SECRETS_URL names no secrets broker"
  );

  const noIdentity = await dispatchSettings(
    { ...env, AGENT_SECRETS_MACHINE_IDENTITY: "" },
    await noFile(env)
  );
  expect(noIdentity.enabled === false && noIdentity.error).toContain(
    "AGENT_SECRETS_MACHINE_IDENTITY names no identity this machine proves"
  );

  const pool = await dispatchSettings(
    { ...env, AGENT_SECRETS_MACHINE_IDENTITY: "pool" },
    await noFile(env)
  );
  expect(pool.enabled === false && pool.error).toContain(
    "AGENT_SECRETS_MACHINE_AUDIENCE is required by AGENT_SECRETS_MACHINE_IDENTITY=pool"
  );

  const halfNamed = await dispatchSettings(
    { ...env, AGENT_SECRETS_MACHINE_TOKEN_FILE: "" },
    await noFile(env)
  );
  expect(halfNamed.enabled === false && halfNamed.error).toContain(
    "AGENT_SECRETS_MACHINE_TOKEN_FILE is required"
  );
});

test("a DISPATCH_TOKEN_BROKER that is neither 1 nor unset is refused", async () => {
  const broker = stubBroker(600);
  const env = {
    ...podEnvironment(broker.url, "http://dispatch.test"),
    DISPATCH_TOKEN_BROKER: "true",
  };
  const resolution = await dispatchSettings(env, await noFile(env));
  expect(resolution.enabled).toBe(false);
  expect(resolution.enabled === false && resolution.error).toContain(
    "DISPATCH_TOKEN_BROKER takes 1"
  );
  expect(resolution.enabled === false && resolution.error).not.toContain('"true"');
});

async function dispatchOf(env: DispatchEnvironment, session: string): Promise<DispatchClient> {
  const resolution = await dispatchSettings(env, await noFile(env), { session });
  if (!resolution.enabled) throw new Error(`Dispatch is off: ${resolution.error}`);
  expect(resolution.credential.scheme).toBe("DPoP");
  return new DispatchClient(resolution.url, resolution.credential);
}

async function offError(env: DispatchEnvironment): Promise<string> {
  const resolution = await dispatchSettings(env, await noFile(env), { session: "session-one" });
  if (resolution.enabled) throw new Error("Dispatch is on");
  return resolution.error ?? `no error, the notice: ${resolution.notice}`;
}

test("DISPATCH_TOKEN_BROKER_READ=1 makes the Dispatch trade ask for scope read", async () => {
  const broker = stubBroker(600);
  const dispatch = stubDispatch();
  const env = { ...podEnvironment(broker.url, dispatch.url), DISPATCH_TOKEN_BROKER_READ: "1" };

  await (await dispatchOf(env, "example-reader-session")).listAllIssues({});

  expect(broker.trades).toHaveLength(1);
  expect(broker.trades[0]?.form.get(FORM_SCOPE)).toBe(SCOPE_READ);
  expect(broker.trades[0]?.form.has(FORM_AS_OF)).toBe(false);
  expect(broker.trades[0]?.form.get("session")).toBe("example-reader-session");
  expect(broker.trades[0]?.holder).toBe("");
  expect(dispatch.asked.map((one) => one.authorization)).toEqual([
    `DPoP ${broker.trades[0]?.token}`,
  ]);
});

test("DISPATCH_TOKEN_BROKER_AS_OF beside it asks for that cut", async () => {
  const broker = stubBroker(600);
  const dispatch = stubDispatch();
  const env = podEnvironment(broker.url, dispatch.url);
  const cuts = ["2026-11-19T08:30:00Z", "2026-11-19T09:30:00.123456+01:00"];
  for (const [at, cut] of cuts.entries()) {
    await (
      await dispatchOf(
        { ...env, DISPATCH_TOKEN_BROKER_READ: "1", DISPATCH_TOKEN_BROKER_AS_OF: ` ${cut} ` },
        `session-${at}`
      )
    ).listAllIssues({});
  }
  expect(
    broker.trades.map((trade) => [trade.form.get(FORM_SCOPE), trade.form.get(FORM_AS_OF)])
  ).toEqual(cuts.map((cut) => [SCOPE_READ, cut]));
});

test("the read settings take the broker route and read no DISPATCH_TOKEN", async () => {
  const broker = stubBroker(600);
  const dispatch = stubDispatch();
  const env = {
    ...podEnvironment(broker.url, dispatch.url),
    DISPATCH_TOKEN: PERSON_TOKEN,
    DISPATCH_TOKEN_BROKER_READ: "1",
  };
  const config = await personalFile(env, dispatch.url, PERSON_TOKEN);
  const resolution = await dispatchSettings(env, config, { session: "session-one" });
  if (!resolution.enabled) throw new Error(`Dispatch is off: ${resolution.error}`);
  expect(resolution.credential.scheme).toBe("DPoP");
  await new DispatchClient(resolution.url, resolution.credential).listAllIssues({});
  expect(broker.trades.map((trade) => trade.form.get(FORM_SCOPE))).toEqual([SCOPE_READ]);
  expect(dispatch.asked.map((one) => one.authorization)).toEqual([
    `DPoP ${broker.trades[0]?.token}`,
  ]);
  expect(JSON.stringify(dispatch.asked)).not.toContain(PERSON_TOKEN);

  const noBroker = await dispatchSettings({ ...env, AGENT_SECRETS_URL: "" }, config);
  expect(noBroker.enabled).toBe(false);
  expect(noBroker.enabled === false && noBroker.error).toContain(
    "DISPATCH_TOKEN_BROKER_READ is set, so this session's Dispatch credential is traded at the secrets broker"
  );
  expect(noBroker.enabled === false && noBroker.error).toContain(
    "AGENT_SECRETS_URL names no secrets broker"
  );
});

test("a cut without DISPATCH_TOKEN_BROKER_READ=1 turns Dispatch off naming both settings", async () => {
  const env = {
    ...podEnvironment("http://broker.test", "http://dispatch.test"),
    DISPATCH_TOKEN: PERSON_TOKEN,
    DISPATCH_TOKEN_BROKER_AS_OF: "2026-11-19T08:30:00Z",
  };
  for (const broken of [env, { ...env, DISPATCH_TOKEN_BROKER: "1" }]) {
    const error = await offError(broken);
    expect(error).toContain("DISPATCH_TOKEN_BROKER_AS_OF");
    expect(error).toContain("DISPATCH_TOKEN_BROKER_READ=1");
  }
});

test("DISPATCH_TOKEN_BROKER_READ other than 1 turns Dispatch off naming it", async () => {
  const env = {
    ...podEnvironment("http://broker.test", "http://dispatch.test"),
    DISPATCH_TOKEN: "written",
  };
  for (const value of ["true", "0", "yes", "read"]) {
    const error = await offError({ ...env, DISPATCH_TOKEN_BROKER_READ: value });
    expect(error).toContain("DISPATCH_TOKEN_BROKER_READ takes 1");
    expect(error).not.toContain(`"${value}"`);
    expect(error).not.toContain(`'${value}'`);
  }
  const blank = await dispatchSettings(
    { ...env, DISPATCH_TOKEN_BROKER_READ: "  " },
    await noFile(env)
  );
  expect(blank.enabled && blank.credential.scheme).toBe("Bearer");
});

test("a cut that is not RFC 3339, or is the zero time, turns Dispatch off naming it", async () => {
  const env = {
    ...podEnvironment("http://broker.test", "http://dispatch.test"),
    DISPATCH_TOKEN_BROKER_READ: "1",
  };
  for (const cut of [
    "yesterday",
    "2026-11-19",
    "2026-11-19T08:30:00",
    "2026-11-19 08:30:00Z",
    "2026-11-19t08:30:00z",
    "2026-11-19T08:30:00.1234567Z",
    "2026-11-19T08:30Z",
    "2026-02-30T08:30:00Z",
    "2026-13-01T08:30:00Z",
    "2026-11-19T24:00:00Z",
    "2026-11-19T08:60:00Z",
    "2026-11-19T08:30:00+0100",
    "1763541000",
    "0001-01-01T00:00:00Z",
    "0001-01-01T00:00:00.000000Z",
    "0001-01-01T01:00:00+01:00",
  ]) {
    const error = await offError({ ...env, DISPATCH_TOKEN_BROKER_AS_OF: cut });
    expect(error, cut).toContain("DISPATCH_TOKEN_BROKER_AS_OF is not an RFC 3339 time");
    expect(error, cut).not.toContain(cut);
  }
  const second = await dispatchSettings(
    { ...env, DISPATCH_TOKEN_BROKER_AS_OF: "0001-01-01T00:00:01Z" },
    await noFile(env),
    { session: "session-one" }
  );
  expect(second.enabled).toBe(true);
});

test("the Envoy listener's and NATS's trades ask for no scope under the read settings", async () => {
  const broker = stubBroker(600);
  const dispatch = stubDispatch();
  const cut = "2026-11-19T08:30:00Z";
  const env = {
    ...podEnvironment(broker.url, dispatch.url),
    DISPATCH_TOKEN_BROKER_READ: "1",
    DISPATCH_TOKEN_BROKER_AS_OF: cut,
  };
  await (await dispatchOf(env, "session-one")).listAllIssues({});
  const envoy = await envoySettings(env, await noFile(env), {
    nats: false,
    session: "session-one",
  });
  if (!envoy.enabled) throw new Error(`Envoy is off: ${envoy.error ?? envoy.notice}`);
  const listener = await envoy.credential?.headers("GET", `${dispatch.url}/v1/interests/a`);
  const nats = await brokerTokenFor(env, "session-one")();
  await (await dispatchOf(env, "session-one")).listAllIssues({});

  expect(
    broker.trades.map((trade) => [
      trade.form.get("session"),
      trade.form.get(FORM_SCOPE),
      trade.form.get(FORM_AS_OF),
    ])
  ).toEqual([
    ["session-one", SCOPE_READ, cut],
    ["session-one", null, null],
  ]);
  expect(listener?.Authorization).toBe(`DPoP ${broker.trades[1]?.token}`);
  expect(nats.token.accessToken).toBe(broker.trades[1]?.token);
  expect(dispatch.asked.map((one) => one.authorization)).toEqual([
    `DPoP ${broker.trades[0]?.token}`,
    `DPoP ${broker.trades[0]?.token}`,
  ]);
});

test("a person's trade under the read setting sends no launcher_credential", async () => {
  const broker = stubBroker(600);
  const dispatch = stubDispatch();
  const clientId = "example-device-client";
  const issuer = await stubIssuer({ clientId, person: "ada@example.com" });
  servers.push(issuer);
  const record = await signedIn("ada@example.com", { client_id: clientId });
  const signins = path.join(tempDir(), "signins");
  await writeSignIn(signins, record);
  const secret = path.join(tempDir(), "client-secret");
  writeFileSync(secret, `secret-${crypto.randomUUID()}\n`, { mode: 0o600 });
  const env = {
    ...podEnvironment(broker.url, dispatch.url),
    AGENT_SECRETS_SIGNIN_DIR: signins,
    AGENT_SECRETS_SIGNIN_ISSUER: issuer.url,
    AGENT_SECRETS_SIGNIN_CLIENT_ID: clientId,
    AGENT_SECRETS_SIGNIN_CLIENT_SECRET_FILE: secret,
    DISPATCH_TOKEN_BROKER_READ: "1",
  };

  await (await dispatchOf(env, "session-one")).listAllIssues({});

  const [trade] = broker.trades;
  expect(broker.trades).toHaveLength(1);
  expect(trade?.form.get("subject_token_type")).toBe(SUBJECT_TOKEN_TYPE_PERSON);
  expect(trade?.form.get(FORM_SCOPE)).toBe(SCOPE_READ);
  expect(trade?.form.has(FORM_LAUNCHER_CREDENTIAL)).toBe(false);
  const [holderJwk, dispatchJwk] = [trade?.holder, dispatch.asked[0]?.proof].map(
    (proof) =>
      JSON.parse(Buffer.from((proof ?? "").split(".")[0] ?? "", "base64url").toString("utf8"))
        .jwk as JsonWebKey
  );
  if (dispatchJwk === undefined) throw new Error("Dispatch was sent no proof");
  expect(dispatchJwk).toEqual(holderJwk);
  expect(await thumbprintOf(dispatchJwk)).not.toBe(record.thumbprint);
});

test("with no bearer at all, the session's credential is its own identity traded at the broker", async () => {
  const broker = stubBroker(600);
  const dispatch = stubDispatch();
  const env = podEnvironment(broker.url, dispatch.url);
  const resolution = await dispatchSettings(env, await noFile(env), {
    session: "example-worker-session",
  });
  if (!resolution.enabled) throw new Error(`Dispatch is off: ${resolution.error}`);
  expect(resolution.credential.scheme).toBe("DPoP");

  await new DispatchClient(resolution.url, resolution.credential).listAllIssues({});

  expect(broker.trades.length).toBe(1);
  expect(broker.trades[0]?.form.get("subject_token")).toBe(projectedToken);
  expect(broker.trades[0]?.form.get("session")).toBe("example-worker-session");
  const asked = dispatch.asked[0];
  expect(asked?.authorization).toBe(`DPoP ${broker.trades[0]?.token}`);
  const claims = JSON.parse(
    Buffer.from(asked?.proof.split(".")[1] ?? "", "base64url").toString("utf8")
  );
  expect(claims.htm).toBe("GET");
  expect(claims.htu).toBe(`${dispatch.url}/api/v1/issues`);
  const digest = await crypto.subtle.digest(
    "SHA-256",
    new TextEncoder().encode(broker.trades[0]?.token ?? "")
  );
  expect(claims.ath).toBe(Buffer.from(digest).toString("base64url"));
});

test("a session past its token's life trades again, with nothing restarted", async () => {
  const broker = stubBroker(1);
  const dispatch = stubDispatch();
  const env = podEnvironment(broker.url, dispatch.url);
  const resolution = await dispatchSettings(env, await noFile(env), {
    session: "example-worker-session",
  });
  if (!resolution.enabled) throw new Error(`Dispatch is off: ${resolution.error}`);
  const client = new DispatchClient(resolution.url, resolution.credential);

  await client.listAllIssues({});
  setSystemTime(new Date(Date.now() + 1_000));
  try {
    await client.listAllIssues({});
  } finally {
    setSystemTime();
  }

  expect(broker.trades.length).toBe(2);
  expect(dispatch.asked.map((one) => one.authorization)).toEqual([
    `DPoP ${broker.trades[0]?.token}`,
    `DPoP ${broker.trades[1]?.token}`,
  ]);
});

test("each session of one process trades under its own name, read at every trade", async () => {
  const broker = stubBroker(600);
  const dispatch = stubDispatch();
  const env = podEnvironment(broker.url, dispatch.url);
  let current = "session-one";
  const resolution = await dispatchSettings(env, await noFile(env), { session: () => current });
  if (!resolution.enabled) throw new Error(`Dispatch is off: ${resolution.error}`);

  await new DispatchClient(resolution.url, resolution.credential).listAllIssues({});
  current = "session-two";
  await new DispatchClient(resolution.url, resolution.credential).listAllIssues({});
  current = "session-one";
  await new DispatchClient(resolution.url, resolution.credential).listAllIssues({});

  expect(broker.trades.map((trade) => trade.form.get("session"))).toEqual([
    "session-one",
    "session-two",
  ]);
  expect(dispatch.asked.map((one) => one.authorization)).toEqual([
    `DPoP ${broker.trades[0]?.token}`,
    `DPoP ${broker.trades[1]?.token}`,
    `DPoP ${broker.trades[0]?.token}`,
  ]);
});

test("two environments that differ only in GCE_METADATA_HOST are two clients", async () => {
  const broker = stubBroker(600);
  const env = podEnvironment(broker.url, "http://dispatch.test");
  const one = { ...env, [METADATA_HOST_VAR]: "127.0.0.1:8169" };
  const other = { ...env, [METADATA_HOST_VAR]: "127.0.0.1:8170" };

  const first = await brokerTokenFor(one, "session-one")();
  const second = await brokerTokenFor(other, "session-one")();

  expect(broker.trades).toHaveLength(2);
  expect(second.identity).not.toBe(first.identity);
  expect(second.token.accessToken).toBe(broker.trades[1]?.token);
});

test("two environments alike in every variable, GCE_METADATA_HOST among them, are one client", async () => {
  const broker = stubBroker(600);
  const env = {
    ...podEnvironment(broker.url, "http://dispatch.test"),
    [METADATA_HOST_VAR]: "127.0.0.1:8169",
  };

  const first = await brokerTokenFor(env, "session-one")();
  const second = await brokerTokenFor({ ...env }, "session-one")();

  expect(broker.trades).toHaveLength(1);
  expect(second.identity).toBe(first.identity);
  expect(second.token.accessToken).toBe(first.token.accessToken);
});

test("the listener takes the same credential, and a configured bearer still wins", async () => {
  const broker = stubBroker(600);
  const env = podEnvironment(broker.url, "http://listener.test");
  const brokered = await envoySettings(env, await noFile(env), {
    nats: false,
    session: "session-one",
  });
  if (!brokered.enabled) throw new Error("Envoy is off");
  expect(brokered.credential?.scheme).toBe("DPoP");

  const listenerToken = fixtureSecret("listener");
  const written = await envoySettings({ ...env, ENVOY_TOKEN: listenerToken }, await noFile(env), {
    nats: false,
  });
  if (!written.enabled) throw new Error("Envoy is off");
  expect(written.credential?.scheme).toBe("Bearer");
  expect(written.credential?.secret()).toBe(listenerToken);
});

function sessionBroker(): { url: string; sessions: string[]; sessionOf: Map<string, string> } {
  const sessions: string[] = [];
  const sessionOf = new Map<string, string>();
  const server = Bun.serve({
    port: 0,
    hostname: "127.0.0.1",
    fetch: async (request) => {
      const session = new URLSearchParams(await request.text()).get("session") ?? "";
      sessions.push(session);
      const token = fixtureSecret("broker");
      sessionOf.set(token, session);
      return Response.json({
        access_token: token,
        issued_token_type: "urn:ietf:params:oauth:token-type:access_token",
        token_type: "DPoP",
        expires_in: 600,
      });
    },
  });
  servers.push(server);
  return { url: `http://127.0.0.1:${server.port}`, sessions, sessionOf };
}

interface Acted {
  readonly path: string;
  readonly body: string;
  readonly token: string;
}

function sessionBoundListener(sessionOf: ReadonlyMap<string, string>): {
  url: string;
  acted: Acted[];
} {
  const acted: Acted[] = [];
  const server = Bun.serve({
    port: 0,
    hostname: "127.0.0.1",
    fetch: async (request) => {
      const token = (request.headers.get("Authorization") ?? "").replace(/^DPoP /, "");
      const sent: unknown = JSON.parse(await request.text());
      const named =
        typeof sent === "object" && sent !== null && "session_id" in sent ? sent.session_id : "";
      const body = typeof named === "string" ? named : "";
      acted.push({ path: new URL(request.url).pathname, body, token });
      if (sessionOf.get(token) !== body) {
        return Response.json(
          { error: `this request acts as session ${body}, and its credential names another` },
          { status: 403 }
        );
      }
      return Response.json({
        session_id: body,
        machine_id: "box",
        dir: "/work",
        topics: [],
        delivery: consumerDelivery(body),
      });
    },
  });
  servers.push(server);
  return { url: `http://127.0.0.1:${server.port}`, acted };
}

test("a role handed back for the session this process left presents that session's credential", async () => {
  const broker = sessionBroker();
  const listener = sessionBoundListener(broker.sessionOf);
  const env = podEnvironment(broker.url, listener.url);
  let current = "session-one";
  const resolution = await envoySettings(env, await noFile(env), {
    nats: false,
    session: () => current,
  });
  if (!resolution.enabled)
    throw new Error(`Envoy is off: ${resolution.error ?? resolution.notice}`);
  const client = createEnvoyClient({
    baseUrl: resolution.url,
    fetch,
    ...(resolution.credential === undefined ? {} : { credential: resolution.credential }),
  });

  await client.setRole({ sessionID: "session-one", role: "controller" });
  current = "session-two";
  await client.unsubscribe({
    sessionID: "session-one",
    topics: ["notifications.role.controller"],
  });
  await client.subscribe({
    sessionID: "session-two",
    directory: "/work",
    topics: [],
    port: 0,
    title: "",
    driving: false,
    plugin: { name: "@sjawhar/pi-envoy", version: "0.0.0" },
    delivery: { consumer: true, epoch: "epoch-1" },
  });

  expect(
    listener.acted.map((one) => [one.path, one.body, broker.sessionOf.get(one.token)])
  ).toEqual([
    ["/v1/roles/set", "session-one", "session-one"],
    ["/v1/interests/unsubscribe", "session-one", "session-one"],
    ["/v1/interests/subscribe", "session-two", "session-two"],
  ]);
  expect(broker.sessions).toEqual(["session-one", "session-two"]);
});

test("a session the host has left keeps no key and no renewing token", async () => {
  const broker = sessionBroker();
  const listener = sessionBoundListener(broker.sessionOf);
  const env = podEnvironment(broker.url, listener.url);
  let current = "session-one";
  const resolution = await envoySettings(env, await noFile(env), {
    nats: false,
    session: () => current,
  });
  if (!resolution.enabled)
    throw new Error(`Envoy is off: ${resolution.error ?? resolution.notice}`);
  const client = createEnvoyClient({
    baseUrl: resolution.url,
    fetch,
    ...(resolution.credential === undefined ? {} : { credential: resolution.credential }),
  });
  const subscribeAs = (sessionID: string) =>
    client.subscribe({
      sessionID,
      directory: "/work",
      topics: [],
      port: 0,
      title: "",
      driving: false,
      plugin: { name: "@sjawhar/pi-envoy", version: "0.0.0" },
      delivery: { consumer: true, epoch: "epoch-1" },
    });

  await client.setRole({ sessionID: "session-one", role: "controller" });
  current = "session-two";
  await subscribeAs("session-two");
  expect(broker.sessions).toEqual(["session-one", "session-two"]);

  forgetBrokerSession("session-one");
  await client.unsubscribe({
    sessionID: "session-one",
    topics: ["notifications.role.controller"],
  });
  await subscribeAs("session-two");
  expect(broker.sessions).toEqual(["session-one", "session-two", "session-one"]);
});

test("a pool machine has a route: Dispatch and the listener are given its broker credential", async () => {
  const broker = stubBroker(600);
  const env = {
    ...podEnvironment(broker.url, "http://listener.test"),
    AGENT_SECRETS_MACHINE_IDENTITY: "pool",
    AGENT_SECRETS_MACHINE_AUDIENCE: "example-machine-client-id",
    AGENT_SECRETS_POOL_AUDIENCE:
      "//iam.googleapis.com/projects/000000000000/locations/global/workloadIdentityPools/example-pool/providers/example-provider",
    AGENT_SECRETS_POOL_ACCOUNT: "example-fleet@example-project.iam.gserviceaccount.com",
  };
  const envoy = await envoySettings(env, await noFile(env), {
    nats: false,
    session: "session-one",
  });
  if (!envoy.enabled) throw new Error(`Envoy is off: ${envoy.error ?? envoy.notice}`);
  expect(envoy.credential?.scheme).toBe("DPoP");
  const dispatch = await dispatchSettings(env, await noFile(env), { session: "session-one" });
  if (!dispatch.enabled) throw new Error(`Dispatch is off: ${dispatch.error}`);
  expect(dispatch.credential.scheme).toBe("DPoP");

  const unknown = await envoySettings(
    { ...env, AGENT_SECRETS_MACHINE_IDENTITY: "nonsense" },
    await noFile(env),
    { nats: false }
  );
  expect(unknown.enabled).toBe(false);
});

test("stale() has the session's client drop its token, so its next headers() trades afresh", async () => {
  const broker = stubBroker(600);
  const env = podEnvironment(broker.url, "http://dispatch.test");
  const credential = brokerCredential(env, "session-one");
  const url = "http://dispatch.test/api/v1/issues";

  await credential.headers("GET", url);
  await credential.headers("GET", url);
  expect(broker.trades).toHaveLength(1);
  credential.stale?.();
  expect((await credential.headers("GET", url)).Authorization).toBe(
    `DPoP ${broker.trades[1]?.token}`
  );

  await credential.headers("POST", url, "session-two");
  credential.stale?.("session-two");
  expect((await credential.headers("POST", url, "session-two")).Authorization).toBe(
    `DPoP ${broker.trades[3]?.token}`
  );
  expect((await credential.headers("GET", url)).Authorization).toBe(
    `DPoP ${broker.trades[1]?.token}`
  );
  expect(broker.trades.map((trade) => trade.form.get("session"))).toEqual([
    "session-one",
    "session-one",
    "session-two",
    "session-two",
  ]);
});

test("stale() for a presentation drops that presentation's token alone, never the current session's or a fresher one", async () => {
  const broker = stubBroker(600);
  const env = podEnvironment(broker.url, "http://dispatch.test");
  let session = "session-one";
  const credential = brokerCredential(env, () => session);
  const url = "http://dispatch.test/api/v1/issues";

  const deadOne = await credential.headers("GET", url);
  session = "session-two";
  const two = await credential.headers("GET", url);
  expect(broker.trades).toHaveLength(2);

  credential.stale?.(undefined, deadOne);
  expect((await credential.headers("GET", url)).Authorization).toBe(two.Authorization);
  expect(broker.trades).toHaveLength(2);
  session = "session-one";
  expect((await credential.headers("GET", url)).Authorization).toBe(
    `DPoP ${broker.trades[2]?.token}`
  );
  expect(broker.trades).toHaveLength(3);

  const fresher = await credential.headers("GET", url);
  credential.stale?.(undefined, deadOne);
  expect((await credential.headers("GET", url)).Authorization).toBe(fresher.Authorization);
  expect(broker.trades).toHaveLength(3);
});

interface Owning {
  readonly operation: BrokerOperation;
  readonly owed: Promise<void>[];
  end(reason: Error): void;
}

function owning(): Owning {
  const ends = new AbortController();
  const owed: Promise<void>[] = [];
  return {
    operation: {
      signal: ends.signal,
      owe: (settlement) => {
        owed.push(settlement);
      },
    },
    owed,
    end: (reason) => ends.abort(reason),
  };
}

function watched(call: Promise<unknown>): { outcome?: { readonly value: unknown } } {
  const box: { outcome?: { readonly value: unknown } } = {};
  call.then(
    (value) => {
      box.outcome = { value };
    },
    (error: unknown) => {
      box.outcome = { value: error };
    }
  );
  return box;
}

const ISSUES_URL = "http://dispatch.test/api/v1/issues";

interface EnrollmentCheck {
  readonly order: string[];
  asked(): number;
  stopped(): boolean;
  windDown(): void;
  answerLive(): void;
  restore(): void;
}

function standInEnrollmentCheck(): EnrollmentCheck {
  const order: string[] = [];
  const windDown = Promise.withResolvers<void>();
  const live = Promise.withResolvers<void>();
  let asked = 0;
  let stopped = false;
  const spy = spyOn(globalThis, "fetch").mockImplementation((async (
    input: string | URL | Request,
    init?: RequestInit
  ) => {
    const url = new URL(input instanceof Request ? input.url : String(input));
    if (url.pathname !== "/v1/enrollments/self") {
      throw new Error(`no request but the enrollment check leaves this test: ${url.pathname}`);
    }
    asked += 1;
    const signal = init?.signal ?? undefined;
    const { promise, resolve, reject } = Promise.withResolvers<Response>();
    void live.promise.then(() => resolve(Response.json({ enrollment_id: "enr-1" })));
    signal?.addEventListener(
      "abort",
      () => {
        stopped = true;
        void windDown.promise.then(() => {
          order.push("the check ended");
          reject(signal.reason);
        });
      },
      { once: true }
    );
    return await promise;
  }) as typeof fetch);
  return {
    order,
    asked: () => asked,
    stopped: () => stopped,
    windDown: () => windDown.resolve(),
    answerLive: () => live.resolve(),
    restore: () => {
      windDown.resolve();
      live.resolve();
      spy.mockRestore();
    },
  };
}

async function signedInCredential(): Promise<RequestCredential> {
  const signins = path.join(tempDir(), "signins");
  await writeSignIn(signins, await signedIn("ada@example.com", { enrollment_id: "enr-1" }));
  return brokerCredential(
    {
      ...podEnvironment("http://broker.test", "http://dispatch.test"),
      AGENT_SECRETS_SIGNIN_DIR: signins,
    },
    "box-session"
  );
}

function presented(credential: RequestCredential, operation?: BrokerOperation) {
  return watched(
    Promise.resolve(credential.headers("GET", ISSUES_URL, undefined, undefined, operation))
  );
}

test("an operation that lets the making of a broker client go last is handed a settlement that resolves only once the making's step has ended", async () => {
  const credential = await signedInCredential();
  const check = standInEnrollmentCheck();
  try {
    const command = owning();
    const call = presented(credential, command.operation);
    await turnsUntil("the making to ask about the sign-in's enrollment", () => check.asked() === 1);
    const ended = new Error("the command's deadline");
    command.end(ended);
    await turnsUntil("the call to end with its operation", () => call.outcome !== undefined);
    expect(call.outcome?.value).toBe(ended);
    expect(command.owed).toHaveLength(1);
    void Promise.all(command.owed).then(() => check.order.push("the making settled"));
    await turnsUntil("the check to be told to stop", () => check.stopped());
    check.windDown();
    await turnsUntil("the making to settle", () => check.order.includes("the making settled"));
    expect(check.order).toEqual(["the check ended", "the making settled"]);
  } finally {
    check.restore();
  }
});

test("a making two live operations share goes on when the first ends, and only the second, which lets it go last, is handed its settlement", async () => {
  const credential = await signedInCredential();
  const check = standInEnrollmentCheck();
  try {
    const first = owning();
    const second = owning();
    const early = presented(credential, first.operation);
    const late = presented(credential, second.operation);
    await turnsUntil("the shared making to ask about the enrollment", () => check.asked() === 1);
    first.end(new Error("the first command's deadline"));
    await turnsUntil("the first call to end", () => early.outcome !== undefined);
    expect(first.owed).toEqual([]);
    expect(check.stopped()).toBe(false);
    expect(late.outcome).toBeUndefined();
    second.end(new Error("the second command's deadline"));
    expect(second.owed).toHaveLength(1);
    void Promise.all(second.owed).then(() => check.order.push("the making settled"));
    await turnsUntil("the check to be told to stop", () => check.stopped());
    check.windDown();
    await turnsUntil("the making to settle", () => check.order.includes("the making settled"));
    expect(check.order).toEqual(["the check ended", "the making settled"]);
    expect(check.asked()).toBe(1);
  } finally {
    check.restore();
  }
});

test("a making a call with no operation also holds goes on after an operation ends, which is handed nothing to wait for", async () => {
  const credential = await signedInCredential();
  const check = standInEnrollmentCheck();
  try {
    const command = owning();
    const bounded = presented(credential, command.operation);
    const unbounded = presented(credential);
    await turnsUntil("the shared making to ask about the enrollment", () => check.asked() === 1);
    command.end(new Error("the command's deadline"));
    await turnsUntil("the bounded call to end", () => bounded.outcome !== undefined);
    expect(command.owed).toEqual([]);
    expect(check.stopped()).toBe(false);
    check.answerLive();
    await turnsUntil("the making to end for the call with no operation", () => {
      return unbounded.outcome !== undefined;
    });
    expect(unbounded.outcome?.value).toBeInstanceOf(NoSignInClientError);
    expect(check.asked()).toBe(1);
  } finally {
    check.restore();
  }
});

test("an operation that has already ended starts no making and is handed nothing to wait for", async () => {
  const credential = await signedInCredential();
  const check = standInEnrollmentCheck();
  try {
    const setup = spyOn(cipherEnvironment, "brokerTokenClient");
    try {
      const command = owning();
      const ended = new Error("the command's deadline");
      command.end(ended);
      const call = presented(credential, command.operation);
      expect(setup).not.toHaveBeenCalled();
      await turnsUntil("the call to end with its operation", () => call.outcome !== undefined);
      expect(call.outcome?.value).toBe(ended);
      expect(command.owed).toEqual([]);
      const later = presented(credential);
      await turnsUntil(
        "a later call's making to ask about the enrollment",
        () => check.asked() > 0
      );
      expect(setup).toHaveBeenCalled();
      expect(check.asked()).toBe(1);
      check.answerLive();
      await turnsUntil("the later call to end", () => later.outcome !== undefined);
      expect(later.outcome?.value).toBeInstanceOf(NoSignInClientError);
    } finally {
      setup.mockRestore();
    }
  } finally {
    check.restore();
  }
});
