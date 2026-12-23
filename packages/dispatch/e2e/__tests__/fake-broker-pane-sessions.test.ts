import { afterAll, beforeAll, describe, expect, test } from "bun:test";
import { join } from "node:path";
import type { Subprocess } from "bun";

import { fakeBrokerAnswer, jwkThumbprint } from "../fake-broker-token";

// The fake broker's pane sessions (e2e/fake-broker-pane.ts), as a Legion daemon under the tmux
// runtime and dispatch_token_broker drives them: it registers an Oh My Pi pane's session and key at
// POST /v1/oauth/exchange/pane-sessions under the box's machine subject token as its bearer, and
// releases it at .../release; the pane trades at POST /v1/oauth/token naming the machine the
// registration answered as its subject, under the pane-session type, beside a DPoP proof of its
// key. The fake runs as lib/dispatch-broker.sh starts it, with no FAKE_BROKER_* variable at all,
// on a port the OS chooses. Each case pairs the answer the route gives with a planted control the
// route must refuse. Every test names sessions and bearers of its own: the run's order is random,
// and a session name stays bound to the bearer that first registered it.

const paneSessionType = "urn:envoy:params:oauth:token-type:pane-session";
/** The subject_token_type the daemon's placeholder identity presents under (lib/dispatch-broker.sh's
 *  AGENT_SECRETS_MACHINE_IDENTITY=kubernetes). */
const machineTokenType = "urn:envoy:params:oauth:token-type:kubernetes-service-account";

let server: Subprocess<"ignore", "pipe", "inherit"> | undefined;
let base = "";

beforeAll(async () => {
  const env: Record<string, string | undefined> = {};
  for (const [name, value] of Object.entries(process.env)) {
    if (!name.startsWith("FAKE_BROKER_")) env[name] = value;
  }
  server = Bun.spawn(["bun", join(import.meta.dir, "..", "fake-broker.ts")], {
    env,
    stdout: "pipe",
    stderr: "inherit",
  });
  const reader = server.stdout.getReader();
  let printed = "";
  for (;;) {
    const { value, done } = await reader.read();
    if (done) throw new Error(`the fake broker ended before it said its port: ${printed}`);
    printed += new TextDecoder().decode(value);
    const port = /fake broker listener on 127\.0\.0\.1:(\d+)/.exec(printed)?.[1];
    if (port !== undefined) {
      base = `http://127.0.0.1:${port}`;
      break;
    }
  }
  reader.releaseLock();
});

afterAll(() => {
  server?.kill();
});

/** A bearer of its own: the box's machine subject token, which the fake reads nothing of. */
function machineToken(): string {
  return `dispatch-broker-subject-${crypto.randomUUID()}`;
}

/** A pane's key and a DPoP proof of it, as the pane's broker client signs one. */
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

/** A daemon's call to a pane-session route: bearer "" sends no Authorization, and tokenType ""
 *  no X-Subject-Token-Type. */
async function call(path: string, bearer: string, body: unknown, tokenType = machineTokenType) {
  const response = await fetch(`${base}${path}`, {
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

function register(bearer: string, body: unknown, tokenType?: string): Promise<Answer> {
  return call("/v1/oauth/exchange/pane-sessions", bearer, body, tokenType);
}

function release(bearer: string, body: unknown, tokenType?: string): Promise<Answer> {
  return call("/v1/oauth/exchange/pane-sessions/release", bearer, body, tokenType);
}

/** A registration the test needs to stand, answering the machine the fake named for bearer. */
async function registered(bearer: string, body: Record<string, unknown>): Promise<string> {
  const answer = await register(bearer, body);
  expect(answer.status).toBe(200);
  return String(answer.body.machine);
}

/** A pane's trade: machine, as the registration answered it, as the subject, the session and a
 *  DPoP proof, and nothing of the machine token. */
async function paneTrade(
  machine: string,
  session: string,
  dpop: string,
  extra: Record<string, string> = {}
): Promise<Answer> {
  const response = await fetch(`${base}/v1/oauth/token`, {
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

/** The refusal every pane trade the registrations do not admit gets, and no token. */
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
    // The same bearer is the same machine, and generation 0 is answered, not left out.
    const again = await register(bearer, { session: "pane-reg-2", thumbprint: jkt, generation: 0 });
    expect(again.status).toBe(200);
    expect(again.body).toMatchObject({ machine, session: "pane-reg-2", generation: 0 });
    // Control: another bearer is another machine.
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
    // Control: a write at a higher generation sets the row whole, so the old key trades no more.
    const higher = await register(bearer, {
      session: "pane-gen-1",
      thumbprint: second.jkt,
      generation: 4,
    });
    expect(higher.body).toMatchObject({ machine, thumbprint: second.jkt, generation: 4 });
    expect((await paneTrade(machine, "pane-gen-1", second.dpop)).status).toBe(200);
    expectRefused(await paneTrade(machine, "pane-gen-1", first.dpop));
  });

  test("binds a session name for good to the bearer that registered it first: another's write is 409", async () => {
    const holder = machineToken();
    const stranger = machineToken();
    const key = await paneKey();
    const machine = await registered(holder, {
      session: "pane-held-1",
      thumbprint: key.jkt,
      generation: 1,
    });
    const held = await register(stranger, {
      session: "pane-held-1",
      thumbprint: key.jkt,
      generation: 9,
    });
    expect({ status: held.status, code: held.body.code }).toEqual({
      status: 409,
      code: "SESSION_NAME_HELD_BY_ANOTHER_REGISTRAR",
    });
    expect(String(held.body.error)).toContain(machine);
    expect(String(held.body.error)).not.toContain(holder);
    // The holder's row stands as it was written.
    expect((await paneTrade(machine, "pane-held-1", key.dpop)).status).toBe(200);
    // Released, the name is still the holder's.
    expect((await release(holder, { session: "pane-held-1", generation: 1 })).body.released).toBe(
      1
    );
    expect(
      (await register(stranger, { session: "pane-held-1", thumbprint: key.jkt, generation: 9 }))
        .status
    ).toBe(409);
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
      // Each refusal is the broker's {code, error}; a body outside the shape is refused in
      // readJSON's words.
      expect({ name, keys: Object.keys(answer.body).sort() }).toEqual({
        name,
        keys: ["code", "error"],
      });
      expect({
        name,
        readJSON: String(answer.body.error).startsWith("body must be one valid JSON object: "),
      }).toEqual({ name, readJSON: code === "INVALID_REQUEST" });
    }
    // Control: the same bearer, key and name register once the body is the route's, and a body
    // with no generation is generation 0.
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
    // The machine is the one the fake names for the bearer; a registration of another session
    // reads it before this session is registered.
    const machine = await registered(bearer, {
      session: "pane-trade-0",
      thumbprint: other.jkt,
      generation: 1,
    });
    // Control: before the registration the trade is refused.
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
    // Control: another key, an unregistered session, another machine and the bearer itself as
    // the subject are each refused.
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
    // Control: the same proof's trade of the daemon's own session, under the daemon's own type, is
    // the token that holds legion-status.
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
      // Control: the registrations still decide the trade: another key, and a session the
      // machine never registered, are each refused.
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
    // An older launch's release leaves a later launch's registration live.
    const older = await release(bearer, { session: "pane-rel-1", generation: 4 });
    expect(older).toEqual({ status: 200, body: { session: "pane-rel-1", released: 0 } });
    expect((await paneTrade(machine, "pane-rel-1", key.dpop)).status).toBe(200);
    // Control: another bearer's release touches no registration of this one's.
    expect((await release(machineToken(), { session: "pane-rel-1", generation: 9 })).body).toEqual({
      session: "pane-rel-1",
      released: 0,
    });
    expect((await paneTrade(machine, "pane-rel-1", key.dpop)).status).toBe(200);
    const ended = await release(bearer, { session: "pane-rel-1", generation: 5 });
    expect(ended).toEqual({ status: 200, body: { session: "pane-rel-1", released: 1 } });
    expectRefused(await paneTrade(machine, "pane-rel-1", key.dpop));
    // A repeat answers the same.
    expect((await release(bearer, { session: "pane-rel-1", generation: 5 })).body.released).toBe(1);
    // The machine's next registration of the name makes it live again.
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
    // Control: a name nobody registered is released with nothing to release, and so is one no
    // registration could take and a body with no generation, which is generation 0.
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

describe("the fake broker's metadata and reset", () => {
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

  test("PUT /__fixture/reset forgets every registration and every name's binding", async () => {
    const holder = machineToken();
    const key = await paneKey();
    const machine = await registered(holder, {
      session: "pane-reset-1",
      thumbprint: key.jkt,
      generation: 1,
    });
    expect((await paneTrade(machine, "pane-reset-1", key.dpop)).status).toBe(200);
    expect((await fetch(`${base}/__fixture/reset`, { method: "PUT" })).status).toBe(200);
    expectRefused(await paneTrade(machine, "pane-reset-1", key.dpop));
    // Control: the name is free for another bearer.
    await registered(machineToken(), {
      session: "pane-reset-1",
      thumbprint: key.jkt,
      generation: 1,
    });
  });
});
