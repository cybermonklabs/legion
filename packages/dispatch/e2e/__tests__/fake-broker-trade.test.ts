import { afterAll, beforeAll, describe, expect, test } from "bun:test";
import { join } from "node:path";
import type { Subprocess } from "bun";

import { fakeBrokerAnswer, jwkThumbprint } from "../fake-broker-token";

// The fake broker's RFC 8693 trade (`POST /v1/oauth/token`, e2e/fake-broker.ts's tradeAnswer), as a
// Legion daemon on dispatch_token_broker makes it: a form naming the session, beside a DPoP proof
// whose header carries the client's public key. The fake runs as the harness starts it, on a port
// the OS chooses.

let server: Subprocess<"ignore", "pipe", "inherit"> | undefined;
let base = "";

beforeAll(async () => {
  const env: Record<string, string | undefined> = { ...process.env, FAKE_BROKER_PORT: undefined };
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

/** A fresh P-256 key's public JWK and a DPoP proof of it for the trade, as cipherclient signs one. */
async function proof(): Promise<{ jwk: JsonWebKey; dpop: string }> {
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
  return { jwk, dpop: `${signed}.${Buffer.from(new Uint8Array(signature)).toString("base64url")}` };
}

/** The trade of session with headers, its status and its answer. */
async function trade(form: Record<string, string>, headers: Record<string, string>) {
  const response = await fetch(`${base}/v1/oauth/token`, {
    method: "POST",
    headers: { "Content-Type": "application/x-www-form-urlencoded", ...headers },
    body: new URLSearchParams({
      grant_type: "urn:ietf:params:oauth:grant-type:token-exchange",
      client_id: "dispatch-token-exchange",
      subject_token: "a-subject-token-the-fake-never-checks",
      subject_token_type: "urn:ietf:params:oauth:token-type:jwt",
      ...form,
    }),
  });
  return { status: response.status, body: (await response.json()) as Record<string, unknown> };
}

describe("the fake broker's trade", () => {
  test("mints a daemon's own token for legion-daemon:<P>, bound to the proof's key", async () => {
    const { jwk, dpop } = await proof();
    const { status, body } = await trade({ session: "legion-daemon:ACME" }, { DPoP: dpop });
    expect(status).toBe(200);
    expect(body.token_type).toBe("DPoP");
    expect(typeof body.expires_in === "number" && body.expires_in > 0).toBe(true);
    expect(body.refresh_token).toBeUndefined();
    const answer = fakeBrokerAnswer(String(body.access_token));
    expect(answer).toMatchObject({
      active: true,
      client_id: "dispatch-token-exchange",
      jkt: await jwkThumbprint(jwk),
      person: "fake-broker-operator@example.com",
      project_scope: "named",
      projects: ["ACME"],
      scope: "legion-status",
      session: "legion-daemon:ACME",
    });
    // Dispatch reads the token back at introspection, which answers what the token says.
    const introspected = await fetch(`${base}/v1/oauth/introspect`, {
      method: "POST",
      headers: { "Content-Type": "application/x-www-form-urlencoded" },
      body: new URLSearchParams({ token: String(body.access_token) }),
    });
    expect(await introspected.json()).toEqual(answer as Record<string, unknown>);
  });

  test("mints any other session's token with no project and no legion-status", async () => {
    const { dpop } = await proof();
    const { status, body } = await trade(
      { session: "legion-acme-acme-1-implementer" },
      { DPoP: dpop }
    );
    expect(status).toBe(200);
    const answer = fakeBrokerAnswer(String(body.access_token));
    expect(answer.session).toBe("legion-acme-acme-1-implementer");
    expect(answer.scope).toBeUndefined();
    expect(answer.projects).toBeUndefined();
  });

  test("refuses a trade with no DPoP proof, or with no session", async () => {
    const noProof = await trade({ session: "legion-daemon:ACME" }, {});
    expect(noProof.status).toBe(400);
    expect(noProof.body.error).toBe("invalid_dpop_proof");
    expect(noProof.body.access_token).toBeUndefined();
    const { dpop } = await proof();
    const noSession = await trade({}, { DPoP: dpop });
    expect(noSession.status).toBe(400);
    expect(noSession.body.error).toBe("invalid_request");
    expect(noSession.body.access_token).toBeUndefined();
  });
});
