import { afterAll, beforeAll, describe, expect, test } from "bun:test";
import { join } from "node:path";
import type { Subprocess } from "bun";

import { fakeBrokerAnswer, jwkThumbprint } from "./fake-broker-token";

const paneSessionType = "urn:envoy:params:oauth:token-type:pane-session";
const machineTokenType = "urn:envoy:params:oauth:token-type:kubernetes-service-account";

let server: Subprocess<"ignore", "pipe", "inherit"> | undefined;
let base = "";

async function startBroker(
  extra: Record<string, string> = {}
): Promise<{ broker: Subprocess<"ignore", "pipe", "inherit">; at: string }> {
  const env: Record<string, string | undefined> = {};
  for (const [name, value] of Object.entries(process.env)) {
    if (!name.startsWith("FAKE_BROKER_")) env[name] = value;
  }
  const broker = Bun.spawn(["bun", join(import.meta.dir, "fake-broker.ts")], {
    env: { ...env, ...extra },
    stdout: "pipe",
    stderr: "inherit",
  });
  const reader = broker.stdout.getReader();
  let printed = "";
  for (;;) {
    const { value, done } = await reader.read();
    if (done) throw new Error(`the fake broker ended before it said its port: ${printed}`);
    printed += new TextDecoder().decode(value);
    const port = /fake broker listener on 127\.0\.0\.1:(\d+)/.exec(printed)?.[1];
    if (port !== undefined) {
      reader.releaseLock();
      return { broker, at: `http://127.0.0.1:${port}` };
    }
  }
}

beforeAll(async () => {
  const started = await startBroker();
  server = started.broker;
  base = started.at;
});

afterAll(() => {
  server?.kill();
});

function machineToken(): string {
  return `dispatch-broker-subject-${crypto.randomUUID()}`;
}

async function paneKey(): Promise<{ dpop: string; jkt: string }> {
  const { privateKey, publicKey } = await crypto.subtle.generateKey(
    { name: "ECDSA", namedCurve: "P-256" },
    true,
    ["sign", "verify"]
  );
  const { kty, crv, x, y } = await crypto.subtle.exportKey("jwk", publicKey);
  const jwk = { kty, crv, x, y };
  const encode = (value: object) => Buffer.from(JSON.stringify(value)).toString("base64url");
  const signed = `${encode({ typ: "dpop+jwt", alg: "ES256", jwk })}.${encode({
    htm: "POST",
    htu: `${base}/v1/oauth/token`,
    iat: Math.floor(Date.now() / 1000),
    jti: crypto.randomUUID(),
  })}`;
  const signature = await crypto.subtle.sign(
    { name: "ECDSA", hash: "SHA-256" },
    privateKey,
    new TextEncoder().encode(signed)
  );
  return {
    dpop: `${signed}.${Buffer.from(new Uint8Array(signature)).toString("base64url")}`,
    jkt: await jwkThumbprint(jwk),
  };
}

type Answer = { status: number; body: Record<string, unknown> };

async function call(
  path: string,
  bearer: string,
  body: unknown,
  tokenType = machineTokenType,
  at = base
) {
  const response = await fetch(`${at}${path}`, {
    method: "POST",
    headers: {
      "Content-Type": "application/json",
      ...(bearer === "" ? {} : { Authorization: `Bearer ${bearer}` }),
      ...(tokenType === "" ? {} : { "X-Subject-Token-Type": tokenType }),
    },
    body: JSON.stringify(body),
  });
  return { status: response.status, body: (await response.json()) as Record<string, unknown> };
}

function register(bearer: string, body: unknown, tokenType?: string, at?: string): Promise<Answer> {
  return call("/v1/oauth/exchange/pane-sessions", bearer, body, tokenType, at);
}

function release(bearer: string, body: unknown, tokenType?: string, at?: string): Promise<Answer> {
  return call("/v1/oauth/exchange/pane-sessions/release", bearer, body, tokenType, at);
}

async function registered(
  bearer: string,
  body: Record<string, unknown>,
  at?: string
): Promise<string> {
  const answer = await register(bearer, body, undefined, at);
  expect(answer.status).toBe(200);
  return String(answer.body.machine);
}

async function paneTrade(
  machine: string,
  session: string,
  dpop: string,
  extra: Record<string, string> = {},
  at = base
): Promise<Answer> {
  const response = await fetch(`${at}/v1/oauth/token`, {
    method: "POST",
    headers: { "Content-Type": "application/x-www-form-urlencoded", DPoP: dpop },
    body: new URLSearchParams({
      grant_type: "urn:ietf:params:oauth:grant-type:token-exchange",
      client_id: "dispatch-token-exchange",
      subject_token: machine,
      subject_token_type: paneSessionType,
      session,
      ...extra,
    }),
  });
  return { status: response.status, body: (await response.json()) as Record<string, unknown> };
}

function expectRefused(answer: Answer) {
  expect({ status: answer.status, error: answer.body.error }).toEqual({
    status: 400,
    error: "invalid_grant",
  });
  expect(answer.body.access_token).toBeUndefined();
}

describe("POST /v1/oauth/exchange/pane-sessions", () => {
  test("registers the session for the key and answers the row, naming a machine the bearer stands for and never the bearer", async () => {
    const bearer = machineToken();
    const { jkt } = await paneKey();
    const before = Date.now();
    const { status, body } = await register(bearer, {
      session: "pane-reg-1",
      thumbprint: jkt,
      generation: 2,
    });
    expect(status).toBe(200);
    expect(Object.keys(body).sort()).toEqual([
      "expires_at",
      "generation",
      "machine",
      "session",
      "thumbprint",
    ]);
    expect(body).toMatchObject({ session: "pane-reg-1", thumbprint: jkt, generation: 2 });
    const machine = String(body.machine);
    expect(machine).not.toBe("");
    expect(machine).not.toContain(bearer);
    expect(machine).not.toContain(bearer.slice("dispatch-broker-subject-".length));
    const expires = Date.parse(String(body.expires_at));
    expect(expires - before).toBeGreaterThan(23 * 3600 * 1000);
    expect(expires - before).toBeLessThanOrEqual(24 * 3600 * 1000 + 60_000);
    const again = await register(bearer, { session: "pane-reg-2", thumbprint: jkt, generation: 0 });
    expect(again.status).toBe(200);
    expect(again.body).toMatchObject({ machine, session: "pane-reg-2", generation: 0 });
    const other = await register(machineToken(), {
      session: "pane-reg-3",
      thumbprint: jkt,
      generation: 0,
    });
    expect(other.status).toBe(200);
    expect(other.body.machine).not.toBe(machine);
  });

  test("a write of a lower generation than the live row's changes nothing and is answered the row", async () => {
    const bearer = machineToken();
    const first = await paneKey();
    const second = await paneKey();
    const machine = await registered(bearer, {
      session: "pane-gen-1",
      thumbprint: first.jkt,
      generation: 3,
    });
    const lower = await register(bearer, {
      session: "pane-gen-1",
      thumbprint: second.jkt,
      generation: 2,
    });
    expect(lower.status).toBe(200);
    expect(lower.body).toMatchObject({ machine, thumbprint: first.jkt, generation: 3 });
    expect((await paneTrade(machine, "pane-gen-1", first.dpop)).status).toBe(200);
    expectRefused(await paneTrade(machine, "pane-gen-1", second.dpop));
    const higher = await register(bearer, {
      session: "pane-gen-1",
      thumbprint: second.jkt,
      generation: 4,
    });
    expect(higher.body).toMatchObject({ machine, thumbprint: second.jkt, generation: 4 });
    expect((await paneTrade(machine, "pane-gen-1", second.dpop)).status).toBe(200);
    expectRefused(await paneTrade(machine, "pane-gen-1", first.dpop));
  });

  test("binds a session name to the person its first machine acts for: another machine of that person registers it, each under a row of its own", async () => {
    const first = machineToken();
    const second = machineToken();
    const firstKey = await paneKey();
    const secondKey = await paneKey();
    const firstMachine = await registered(first, {
      session: "pane-held-1",
      thumbprint: firstKey.jkt,
      generation: 3,
    });
    const again = await register(second, {
      session: "pane-held-1",
      thumbprint: secondKey.jkt,
      generation: 1,
    });
    expect(again.status).toBe(200);
    expect(again.body).toMatchObject({ thumbprint: secondKey.jkt, generation: 1 });
    const secondMachine = String(again.body.machine);
    expect(secondMachine).not.toBe(firstMachine);
    expect((await paneTrade(firstMachine, "pane-held-1", firstKey.dpop)).status).toBe(200);
    expect((await paneTrade(secondMachine, "pane-held-1", secondKey.dpop)).status).toBe(200);
    expectRefused(await paneTrade(secondMachine, "pane-held-1", firstKey.dpop));
    expect((await release(first, { session: "pane-held-1", generation: 3 })).body.released).toBe(1);
    expectRefused(await paneTrade(firstMachine, "pane-held-1", firstKey.dpop));
    expect((await paneTrade(secondMachine, "pane-held-1", secondKey.dpop)).status).toBe(200);
  });

  test("refuses each registration the broker refuses, in its order: any body outside the route's shape is INVALID_REQUEST, and only another caller's own name SESSION_INVALID", async () => {
    const bearer = machineToken();
    const { jkt } = await paneKey();
    const cases: [string, string, string, unknown, number, string][] = [
      [
        "no bearer",
        "",
        machineTokenType,
        { session: "pane-ref-1", thumbprint: jkt, generation: 1 },
        401,
        "MACHINE_TOKEN_INVALID",
      ],
      [
        "no subject token type",
        bearer,
        "",
        { session: "pane-ref-1", thumbprint: jkt, generation: 1 },
        401,
        "MACHINE_TOKEN_INVALID",
      ],
      [
        "an unknown member",
        bearer,
        machineTokenType,
        { session: "pane-ref-1", thumbprint: jkt, generation: 1, pane: "x" },
        400,
        "INVALID_REQUEST",
      ],
      [
        "a session that is no string",
        bearer,
        machineTokenType,
        { session: 7, thumbprint: jkt, generation: 1 },
        400,
        "INVALID_REQUEST",
      ],
      [
        "a generation that is no integer",
        bearer,
        machineTokenType,
        { session: "pane-ref-1", thumbprint: jkt, generation: 1.5 },
        400,
        "INVALID_REQUEST",
      ],
      [
        "no session",
        bearer,
        machineTokenType,
        { thumbprint: jkt, generation: 1 },
        400,
        "INVALID_REQUEST",
      ],
      [
        "a null session",
        bearer,
        machineTokenType,
        { session: null, thumbprint: jkt, generation: 1 },
        400,
        "INVALID_REQUEST",
      ],
      [
        "an empty session",
        bearer,
        machineTokenType,
        { session: "", thumbprint: jkt, generation: 1 },
        400,
        "INVALID_REQUEST",
      ],
      [
        "a name with white space",
        bearer,
        machineTokenType,
        { session: "has space", thumbprint: jkt, generation: 1 },
        400,
        "INVALID_REQUEST",
      ],
      [
        "a name with a wildcard",
        bearer,
        machineTokenType,
        { session: "pane-*", thumbprint: jkt, generation: 1 },
        400,
        "INVALID_REQUEST",
      ],
      [
        "a name of 201 bytes",
        bearer,
        machineTokenType,
        { session: "p".repeat(201), thumbprint: jkt, generation: 1 },
        400,
        "INVALID_REQUEST",
      ],
      [
        "a person's pod's prefix with no pod after it",
        bearer,
        machineTokenType,
        { session: "pod/", thumbprint: jkt, generation: 1 },
        400,
        "INVALID_REQUEST",
      ],
      [
        "no thumbprint",
        bearer,
        machineTokenType,
        { session: "pane-ref-1", generation: 1 },
        400,
        "INVALID_REQUEST",
      ],
      [
        "a null thumbprint",
        bearer,
        machineTokenType,
        { session: "pane-ref-1", thumbprint: null, generation: 1 },
        400,
        "INVALID_REQUEST",
      ],
      [
        "a malformed thumbprint",
        bearer,
        machineTokenType,
        { session: "pane-ref-1", thumbprint: "short", generation: 1 },
        400,
        "INVALID_REQUEST",
      ],
      [
        "a negative generation",
        bearer,
        machineTokenType,
        { session: "pane-ref-1", thumbprint: jkt, generation: -1 },
        400,
        "INVALID_REQUEST",
      ],
      [
        "a Legion daemon's session beside a malformed thumbprint, the body refused first",
        bearer,
        machineTokenType,
        { session: "legion-daemon:ACME", thumbprint: "short", generation: 1 },
        400,
        "INVALID_REQUEST",
      ],
      [
        "a Legion daemon's session",
        bearer,
        machineTokenType,
        { session: "legion-daemon:ACME", thumbprint: jkt, generation: 1 },
        400,
        "SESSION_INVALID",
      ],
      [
        "a person's pod's session",
        bearer,
        machineTokenType,
        { session: "pod/0b1c", thumbprint: jkt, generation: 1 },
        400,
        "SESSION_INVALID",
      ],
    ];
    for (const [name, sent, tokenType, body, status, code] of cases) {
      const answer = await register(sent, body, tokenType);
      expect({ name, status: answer.status, code: answer.body.code }).toEqual({
        name,
        status,
        code,
      });
      expect({ name, keys: Object.keys(answer.body).sort() }).toEqual({
        name,
        keys: ["code", "error"],
      });
      expect({
        name,
        readJSON: String(answer.body.error).startsWith("body must be one valid JSON object: "),
      }).toEqual({ name, readJSON: code === "INVALID_REQUEST" });
    }
    const machine = await registered(bearer, {
      session: "pane-ref-1",
      thumbprint: jkt,
      generation: 1,
    });
    expect(machine).not.toBe("");
    const unnumbered = await register(bearer, { session: "pane-ref-2", thumbprint: jkt });
    expect(unnumbered.status).toBe(200);
    expect(unnumbered.body).toMatchObject({ machine, session: "pane-ref-2", generation: 0 });
  });
});

describe("a pane's trade at POST /v1/oauth/token", () => {
  test("is admitted only under a live registration of its machine, session and key, as that session's own token", async () => {
    const bearer = machineToken();
    const key = await paneKey();
    const other = await paneKey();
    const machine = await registered(bearer, {
      session: "pane-trade-0",
      thumbprint: other.jkt,
      generation: 1,
    });
    expectRefused(await paneTrade(machine, "pane-trade-1", key.dpop));
    expect(
      await registered(bearer, { session: "pane-trade-1", thumbprint: key.jkt, generation: 1 })
    ).toBe(machine);
    const { status, body } = await paneTrade(machine, "pane-trade-1", key.dpop);
    expect(status).toBe(200);
    expect(body.token_type).toBe("DPoP");
    expect(typeof body.expires_in === "number" && body.expires_in > 0).toBe(true);
    const introspected = await fetch(`${base}/v1/oauth/introspect`, {
      method: "POST",
      headers: { "Content-Type": "application/x-www-form-urlencoded" },
      body: new URLSearchParams({ token: String(body.access_token) }),
    });
    const answer = (await introspected.json()) as Record<string, unknown>;
    expect(answer).toEqual({ ...fakeBrokerAnswer(String(body.access_token)) });
    expect(answer).toMatchObject({
      active: true,
      client_id: "dispatch-token-exchange",
      jkt: key.jkt,
      session: "pane-trade-1",
    });
    expect(answer.scope).toBeUndefined();
    expectRefused(await paneTrade(machine, "pane-trade-1", other.dpop));
    expectRefused(await paneTrade(machine, "pane-trade-2", key.dpop));
    const stranger = await registered(machineToken(), {
      session: "pane-trade-3",
      thumbprint: key.jkt,
      generation: 1,
    });
    expectRefused(await paneTrade(stranger, "pane-trade-1", key.dpop));
    expectRefused(await paneTrade(bearer, "pane-trade-1", key.dpop));
  });

  test("never trades a Legion daemon's session, so no pane holds legion-status", async () => {
    const key = await paneKey();
    const machine = await registered(machineToken(), {
      session: "pane-daemon-1",
      thumbprint: key.jkt,
      generation: 1,
    });
    expectRefused(await paneTrade(machine, "legion-daemon:ACME", key.dpop));
    const daemon = await fetch(`${base}/v1/oauth/token`, {
      method: "POST",
      headers: { "Content-Type": "application/x-www-form-urlencoded", DPoP: key.dpop },
      body: new URLSearchParams({
        grant_type: "urn:ietf:params:oauth:grant-type:token-exchange",
        subject_token: "a-subject-token-the-fake-never-checks",
        subject_token_type: machineTokenType,
        session: "legion-daemon:ACME",
      }),
    });
    expect(daemon.status).toBe(200);
    const { access_token } = (await daemon.json()) as { access_token: string };
    expect(fakeBrokerAnswer(access_token).scope).toBe("legion-status");
  });

  test("holds a pane's trade that asks for read or carries an actor token to the registrations alone, as a pod's", async () => {
    const key = await paneKey();
    const other = await paneKey();
    const machine = await registered(machineToken(), {
      session: "pane-actor-1",
      thumbprint: key.jkt,
      generation: 1,
    });
    const extras: Record<string, string>[] = [
      { scope: "read" },
      {
        actor_token: "an-actor",
        actor_token_type: "urn:ietf:params:oauth:token-type:access_token",
      },
    ];
    for (const extra of extras) {
      const admitted = await paneTrade(machine, "pane-actor-1", key.dpop, extra);
      expect({ extra, status: admitted.status }).toEqual({ extra, status: 200 });
      expect(fakeBrokerAnswer(String(admitted.body.access_token))).toMatchObject({
        active: true,
        jkt: key.jkt,
        session: "pane-actor-1",
      });
      expectRefused(await paneTrade(machine, "pane-actor-1", other.dpop, extra));
      expectRefused(await paneTrade(machine, "pane-actor-2", key.dpop, extra));
    }
  });
});

describe("POST /v1/oauth/exchange/pane-sessions/release", () => {
  test("releases the registration at or below its generation, and the pane's trade under it ends", async () => {
    const bearer = machineToken();
    const key = await paneKey();
    const machine = await registered(bearer, {
      session: "pane-rel-1",
      thumbprint: key.jkt,
      generation: 5,
    });
    expect((await paneTrade(machine, "pane-rel-1", key.dpop)).status).toBe(200);
    const older = await release(bearer, { session: "pane-rel-1", generation: 4 });
    expect(older).toEqual({ status: 200, body: { session: "pane-rel-1", released: 0 } });
    expect((await paneTrade(machine, "pane-rel-1", key.dpop)).status).toBe(200);
    expect((await release(machineToken(), { session: "pane-rel-1", generation: 9 })).body).toEqual({
      session: "pane-rel-1",
      released: 0,
    });
    expect((await paneTrade(machine, "pane-rel-1", key.dpop)).status).toBe(200);
    const ended = await release(bearer, { session: "pane-rel-1", generation: 5 });
    expect(ended).toEqual({ status: 200, body: { session: "pane-rel-1", released: 1 } });
    expectRefused(await paneTrade(machine, "pane-rel-1", key.dpop));
    expect((await release(bearer, { session: "pane-rel-1", generation: 5 })).body.released).toBe(1);
    await registered(bearer, { session: "pane-rel-1", thumbprint: key.jkt, generation: 5 });
    expect((await paneTrade(machine, "pane-rel-1", key.dpop)).status).toBe(200);
  });

  test("refuses a caller with no bearer and a body outside the route's shape", async () => {
    const bearer = machineToken();
    const cases: [string, string, unknown, number, string][] = [
      ["no bearer", "", { session: "pane-rel-2", generation: 1 }, 401, "MACHINE_TOKEN_INVALID"],
      [
        "an unknown member",
        bearer,
        { session: "pane-rel-2", generation: 1, sessions: [] },
        400,
        "INVALID_REQUEST",
      ],
      [
        "a generation that is no integer",
        bearer,
        { session: "pane-rel-2", generation: "1" },
        400,
        "INVALID_REQUEST",
      ],
      [
        "a negative generation",
        bearer,
        { session: "pane-rel-2", generation: -1 },
        400,
        "INVALID_REQUEST",
      ],
    ];
    for (const [name, sent, body, status, code] of cases) {
      const answer = await release(sent, body);
      expect({ name, status: answer.status, code: answer.body.code }).toEqual({
        name,
        status,
        code,
      });
      expect({ name, keys: Object.keys(answer.body).sort() }).toEqual({
        name,
        keys: ["code", "error"],
      });
      expect({
        name,
        readJSON: String(answer.body.error).startsWith("body must be one valid JSON object: "),
      }).toEqual({ name, readJSON: code === "INVALID_REQUEST" });
    }
    for (const body of [
      { session: "pane-rel-2", generation: 1 },
      { session: "has space", generation: 1 },
      { session: "pane-rel-2" },
    ]) {
      expect(await release(bearer, body)).toEqual({
        status: 200,
        body: { session: body.session, released: 0 },
      });
    }
  });
});

describe("the fake broker's metadata", () => {
  test("names the pane-session subject token type", async () => {
    const document = (await (
      await fetch(`${base}/.well-known/oauth-authorization-server`)
    ).json()) as {
      subject_token_types_supported: string[];
    };
    expect(document.subject_token_types_supported).toContain(paneSessionType);
    expect(document.subject_token_types_supported).toContain(
      "urn:ietf:params:oauth:token-type:access_token"
    );
  });
});

describe("a pane session name's person, as the machines' exchange entries name it", () => {
  const graceBox = "system:serviceaccount:boxes:grace-box";
  const adaBox = "system:serviceaccount:boxes:ada-box";
  const adaPod = "system:serviceaccount:pods:ada-pod";
  let personServer: Subprocess<"ignore", "pipe", "inherit"> | undefined;
  let at = "";

  beforeAll(async () => {
    const started = await startBroker({
      FAKE_BROKER_EXCHANGE_AUDIENCE: "fake-broker-pane-test-exchange",
      FAKE_BROKER_POD_AUDIENCE: "fake-broker-pane-test-pods",
      FAKE_BROKER_EXCHANGE_ACCOUNTS: [
        `${graceBox}=PANES=grace@example.com`,
        `${adaBox}=PANES=ada@example.com`,
        `${adaPod}=PANES=ADA@Example.com`,
      ].join(" "),
    });
    personServer = started.broker;
    at = started.at;
  });

  afterAll(() => {
    personServer?.kill();
  });

  function accountToken(subject: string): string {
    const encode = (value: object) => Buffer.from(JSON.stringify(value)).toString("base64url");
    return `${encode({ alg: "RS256" })}.${encode({ sub: subject, jti: crypto.randomUUID() })}.unsigned`;
  }

  test("refuses a machine that acts for another person 409, naming the session and not the machine that holds it, also after the holder's release", async () => {
    const holder = accountToken(graceBox);
    const key = await paneKey();
    const machine = await registered(
      holder,
      { session: "pane-person-1", thumbprint: key.jkt, generation: 1 },
      at
    );
    const strangers: [string, string][] = [
      ["a machine whose entry names another person", accountToken(adaBox)],
      ["a machine no entry lists, which acts for the fake's operator", machineToken()],
    ];
    for (const [who, stranger] of strangers) {
      const held = await register(
        stranger,
        { session: "pane-person-1", thumbprint: key.jkt, generation: 9 },
        undefined,
        at
      );
      expect({ who, status: held.status, code: held.body.code }).toEqual({
        who,
        status: 409,
        code: "SESSION_NAME_HELD_BY_ANOTHER_REGISTRAR",
      });
      expect(String(held.body.error)).toContain("pane-person-1");
      expect(String(held.body.error)).not.toContain(machine);
    }
    expect((await paneTrade(machine, "pane-person-1", key.dpop, {}, at)).status).toBe(200);
    expect(
      (await release(holder, { session: "pane-person-1", generation: 1 }, undefined, at)).body
        .released
    ).toBe(1);
    expect(
      (
        await register(
          accountToken(adaBox),
          { session: "pane-person-1", thumbprint: key.jkt, generation: 9 },
          undefined,
          at
        )
      ).status
    ).toBe(409);
    const sibling = await registered(
      accountToken(graceBox),
      { session: "pane-person-1", thumbprint: key.jkt, generation: 0 },
      at
    );
    expect(sibling).not.toBe(machine);
  });

  test("compares the persons without regard to ASCII case", async () => {
    const key = await paneKey();
    const box = await registered(
      accountToken(adaBox),
      { session: "pane-person-2", thumbprint: key.jkt, generation: 1 },
      at
    );
    const pod = await registered(
      accountToken(adaPod),
      { session: "pane-person-2", thumbprint: key.jkt, generation: 1 },
      at
    );
    expect(pod).not.toBe(box);
  });

  test("PUT /__fixture/reset forgets every registration and every name's person", async () => {
    const key = await paneKey();
    const machine = await registered(
      accountToken(graceBox),
      { session: "pane-reset-1", thumbprint: key.jkt, generation: 1 },
      at
    );
    expect((await paneTrade(machine, "pane-reset-1", key.dpop, {}, at)).status).toBe(200);
    expect((await fetch(`${at}/__fixture/reset`, { method: "PUT" })).status).toBe(200);
    expectRefused(await paneTrade(machine, "pane-reset-1", key.dpop, {}, at));
    await registered(
      accountToken(adaBox),
      { session: "pane-reset-1", thumbprint: key.jkt, generation: 1 },
      at
    );
  });
});
