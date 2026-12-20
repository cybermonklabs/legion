import { afterAll, beforeAll, describe, expect, test } from "bun:test";
import { mkdtempSync, readFileSync, rmSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import type { Subprocess } from "bun";

import { readLauncherConfig } from "../fake-broker-launcher";
import { jwkThumbprint } from "../fake-broker-token";

// The fake broker's launcher routes (e2e/fake-broker-launcher.ts) as scripts/e2e/lib/kind-broker.sh
// runs them: over https under a CA of the test's own. The daemon logs in at
// POST /v1/launcher-credentials/token with its ServiceAccount token and a request object its key
// signs, then enrols, revokes and asks about its pods' keys at /v1/enrollments under launcher proofs
// of that key; a pod renews and reads itself under a session proof of its own key. Each case pairs
// the answer a route gives with a planted control the route must refuse.

const podAudience = "cipher";
const daemonAccount = "system:serviceaccount:legion:legion-daemon";
const workerAccount = "system:serviceaccount:legion:legion-worker";
const cacheAccount = "system:serviceaccount:legion:legion-cache";
const unlistedAccount = "system:serviceaccount:legion:unlisted";

let server: Subprocess<"ignore", "pipe", "inherit"> | undefined;
let base = "";
let ca = "";
let work = "";

/** A ServiceAccount token as the cluster issues one, unsigned: the fake reads the claims alone. */
function serviceToken(subject: string, podUID = "", lifetime = 3600): string {
  const encode = (value: object) => Buffer.from(JSON.stringify(value)).toString("base64url");
  const now = Math.floor(Date.now() / 1000);
  const claims = {
    iss: "https://kubernetes.default.svc.cluster.local",
    sub: subject,
    aud: [podAudience],
    iat: now,
    exp: now + lifetime,
    ...(podUID === ""
      ? {}
      : { "kubernetes.io": { namespace: "legion", pod: { name: `pod-${podUID}`, uid: podUID } } }),
  };
  return `${encode({ alg: "RS256", kid: "test" })}.${encode(claims)}.c2lnbmF0dXJl`;
}

interface Key {
  readonly privateKey: CryptoKey;
  readonly jwk: JsonWebKey;
  readonly jkt: string;
}

async function newKey(): Promise<Key> {
  const { privateKey, publicKey } = await crypto.subtle.generateKey(
    { name: "ECDSA", namedCurve: "P-256" },
    true,
    ["sign", "verify"]
  );
  const { kty, crv, x, y } = await crypto.subtle.exportKey("jwk", publicKey);
  const jwk = { kty, crv, x, y };
  return { privateKey, jwk, jkt: await jwkThumbprint(jwk) };
}

/** A compact ES256 JWS of typ over claims, embedding signer's public key, as envoy's record.Sign and
 *  proof.Sign write one; key, when given, signs it in place of signer (a planted forgery). */
async function jws(typ: string, claims: object, signer: Key, key: Key = signer): Promise<string> {
  const encode = (value: object) => Buffer.from(JSON.stringify(value)).toString("base64url");
  const signed = `${encode({ alg: "ES256", typ, jwk: signer.jwk })}.${encode(claims)}`;
  const signature = await crypto.subtle.sign(
    { name: "ECDSA", hash: "SHA-256" },
    key.privateKey,
    new TextEncoder().encode(signed)
  );
  return `${signed}.${Buffer.from(new Uint8Array(signature)).toString("base64url")}`;
}

function requestObject(
  key: Key,
  overrides: Record<string, unknown> = {},
  forger?: Key
): Promise<string> {
  const now = Math.floor(Date.now() / 1000);
  return jws(
    "agent-secrets-request+jwt",
    {
      iss: key.jkt,
      aud: base,
      jti: crypto.randomUUID(),
      iat: now,
      exp: now + 600,
      authorization_details: [
        { type: "launcher_credential", identifier: "legion-daemon", service: "legion-daemon" },
      ],
      ...overrides,
    },
    key,
    forger
  );
}

function proof(
  key: Key,
  method: string,
  path: string,
  subject: { lid: string } | { eid: string },
  forger?: Key
): Promise<string> {
  return jws(
    "agent-secrets-proof+jwt",
    {
      jti: crypto.randomUUID(),
      iat: Math.floor(Date.now() / 1000),
      htm: method,
      htu: `${base}${path}`,
      ...subject,
    },
    key,
    forger
  );
}

function openssl(...args: string[]) {
  const run = Bun.spawnSync(["openssl", ...args], { cwd: work, stderr: "pipe" });
  if (run.exitCode !== 0) throw new Error(`openssl ${args.join(" ")}: ${run.stderr.toString()}`);
}

beforeAll(async () => {
  work = mkdtempSync(join(tmpdir(), "fake-broker-launcher-"));
  openssl(
    "req",
    "-x509",
    "-newkey",
    "ec",
    "-pkeyopt",
    "ec_paramgen_curve:P-256",
    "-nodes",
    "-days",
    "1",
    "-subj",
    "/CN=fake broker test CA",
    "-keyout",
    "ca.key",
    "-out",
    "ca.pem"
  );
  openssl(
    "req",
    "-newkey",
    "ec",
    "-pkeyopt",
    "ec_paramgen_curve:P-256",
    "-nodes",
    "-subj",
    "/CN=127.0.0.1",
    "-keyout",
    "tls.key",
    "-out",
    "tls.csr"
  );
  Bun.write(join(work, "san.ext"), "subjectAltName=IP:127.0.0.1\nextendedKeyUsage=serverAuth\n");
  openssl(
    "x509",
    "-req",
    "-in",
    "tls.csr",
    "-CA",
    "ca.pem",
    "-CAkey",
    "ca.key",
    "-CAcreateserial",
    "-days",
    "1",
    "-extfile",
    "san.ext",
    "-out",
    "tls.crt"
  );
  ca = readFileSync(join(work, "ca.pem"), "utf8");
  server = Bun.spawn(["bun", join(import.meta.dir, "..", "fake-broker.ts")], {
    env: {
      ...process.env,
      FAKE_BROKER_PORT: undefined,
      FAKE_BROKER_TLS_CERT: join(work, "tls.crt"),
      FAKE_BROKER_TLS_KEY: join(work, "tls.key"),
      FAKE_BROKER_EXCHANGE_AUDIENCE: "legion-broker-exchange",
      FAKE_BROKER_POD_AUDIENCE: podAudience,
      FAKE_BROKER_POD_REGISTRARS: `${daemonAccount}=${workerAccount}`,
      FAKE_BROKER_EXCHANGE_ACCOUNTS: `${workerAccount}=ACME=ada@example.com`,
      FAKE_BROKER_SERVICE_LOGINS: `legion-daemon=${daemonAccount} legion-cache=${unlistedAccount}`,
      FAKE_BROKER_SERVICES: `legion-worker=${workerAccount} legion-cache=${cacheAccount}`,
      FAKE_BROKER_SERVICE_ENROLLERS: "legion-daemon=legion-worker",
    },
    stdout: "pipe",
    stderr: "inherit",
  });
  const reader = server.stdout.getReader();
  let printed = "";
  for (;;) {
    const { value, done } = await reader.read();
    if (done) throw new Error(`the fake broker ended before it said its port: ${printed}`);
    printed += new TextDecoder().decode(value);
    const port = /fake broker listener on 127\.0\.0\.1:(\d+) \(https\)/.exec(printed)?.[1];
    if (port !== undefined) {
      base = `https://127.0.0.1:${port}`;
      break;
    }
  }
  reader.releaseLock();
});

afterAll(() => {
  server?.kill();
  rmSync(work, { recursive: true, force: true });
});

async function call(
  method: string,
  path: string,
  body?: unknown,
  headers: Record<string, string> = {}
): Promise<{ status: number; body: Record<string, unknown> }> {
  const response = await fetch(`${base}${path}`, {
    method,
    headers: { ...(body === undefined ? {} : { "Content-Type": "application/json" }), ...headers },
    ...(body === undefined ? {} : { body: JSON.stringify(body) }),
    tls: { ca },
  } as RequestInit);
  const text = await response.text();
  return {
    status: response.status,
    body: text === "" ? {} : (JSON.parse(text) as Record<string, unknown>),
  };
}

async function login(key: Key, token = serviceToken(daemonAccount), request?: string) {
  return call("POST", "/v1/launcher-credentials/token", {
    token,
    request: request ?? (await requestObject(key)),
  });
}

async function enrol(key: Key, lid: string, body: Record<string, unknown>, forger?: Key) {
  return call("POST", "/v1/enrollments", body, {
    Proof: await proof(key, "POST", "/v1/enrollments", { lid }, forger),
  });
}

function podBody(
  podUID: string,
  thumbprint: string,
  account = workerAccount,
  session = "legion-acme-1-implementer"
) {
  return {
    kind: "pod",
    runtime_id: podUID,
    operator: null,
    thumbprint,
    session_id: session,
    pod_token: serviceToken(account, podUID),
    claim: "legion-acme-1-implementer",
  };
}

describe("the token login", () => {
  test("answers a listed account's credential, which a later login moves to its new key", async () => {
    const key = await newKey();
    const first = await login(key);
    expect(first.status).toBe(200);
    expect(typeof first.body.credential_id).toBe("string");
    const expires = Date.parse(first.body.expires_at as string);
    expect(expires).toBeGreaterThan(Date.now());
    expect(expires).toBeLessThanOrEqual(Date.now() + 3600 * 1000 + 5000);
    const moved = await login(await newKey());
    expect(moved.status).toBe(200);
    expect(moved.body.credential_id).toBe(first.body.credential_id);
  });

  test("refuses a token that lives longer than an hour, as a kubelet never issues one", async () => {
    const refused = await login(await newKey(), serviceToken(daemonAccount, "", 12 * 3600));
    expect(refused).toEqual({
      status: 401,
      body: expect.objectContaining({ code: "TOKEN_TOO_LONG_LIVED" }),
    });
  });

  test("refuses an account that does not log in as the service it names", async () => {
    const refused = await login(await newKey(), serviceToken(workerAccount));
    expect(refused).toEqual({
      status: 403,
      body: expect.objectContaining({ code: "ACCOUNT_NOT_LISTED" }),
    });
    const otherService = await login(await newKey(), serviceToken(unlistedAccount));
    expect(otherService).toEqual({
      status: 403,
      body: expect.objectContaining({ code: "ACCOUNT_NOT_LISTED" }),
    });
  });

  test("refuses a request object another key signed, one for another audience and a repeated jti", async () => {
    const key = await newKey();
    const forged = await login(key, undefined, await requestObject(key, {}, await newKey()));
    expect(forged).toEqual({
      status: 400,
      body: expect.objectContaining({ code: "REQUEST_INVALID" }),
    });
    const elsewhere = await login(
      key,
      undefined,
      await requestObject(key, { aud: "https://other.example" })
    );
    expect(elsewhere).toEqual({
      status: 400,
      body: expect.objectContaining({ code: "REQUEST_INVALID" }),
    });
    const once = await requestObject(key);
    expect((await login(key, undefined, once)).status).toBe(200);
    expect(await login(key, undefined, once)).toEqual({
      status: 400,
      body: expect.objectContaining({ code: "REQUEST_INVALID" }),
    });
  });
});

describe("the enrolments", () => {
  test("enrol a worker pod once, and give the same key its enrolment back", async () => {
    const daemon = await newKey();
    const lid = (await login(daemon)).body.credential_id as string;
    const pod = await newKey();
    const created = await enrol(daemon, lid, podBody("pod-uid-1", pod.jkt));
    expect(created.status).toBe(201);
    expect(typeof created.body.enrollment_id).toBe("string");
    const again = await enrol(daemon, lid, podBody("pod-uid-1", pod.jkt));
    expect(again).toEqual({
      status: 200,
      body: expect.objectContaining({ enrollment_id: created.body.enrollment_id }),
    });
    const other = await enrol(daemon, lid, podBody("pod-uid-1", (await newKey()).jkt));
    expect(other).toEqual({
      status: 409,
      body: expect.objectContaining({ code: "ALREADY_ENROLLED" }),
    });
  });

  test("refuse a proof another key signed, one for another route, and a pod its login does not launch", async () => {
    const daemon = await newKey();
    const lid = (await login(daemon)).body.credential_id as string;
    const pod = await newKey();
    const forged = await enrol(daemon, lid, podBody("pod-uid-2", pod.jkt), await newKey());
    expect(forged).toEqual({
      status: 401,
      body: expect.objectContaining({ code: "LAUNCHER_INVALID" }),
    });
    // A key of its own that signs a proof naming the daemon's credential: the signature verifies,
    // and only the credential's bound key refuses it.
    const thief = await enrol(await newKey(), lid, podBody("pod-uid-2", pod.jkt));
    expect(thief).toEqual({
      status: 401,
      body: expect.objectContaining({ code: "LAUNCHER_INVALID" }),
    });
    const elsewhere = await call("POST", "/v1/enrollments", podBody("pod-uid-2", pod.jkt), {
      Proof: await proof(daemon, "POST", "/v1/enrollments/carried", { lid }),
    });
    expect(elsewhere).toEqual({
      status: 401,
      body: expect.objectContaining({ code: "LAUNCHER_INVALID" }),
    });
    const cache = await enrol(daemon, lid, podBody("pod-uid-3", pod.jkt, cacheAccount));
    expect(cache).toEqual({
      status: 403,
      body: expect.objectContaining({ code: "POD_NOT_LAUNCHED" }),
    });
    const mismatch = await enrol(daemon, lid, {
      ...podBody("pod-uid-4", pod.jkt),
      pod_token: serviceToken(workerAccount, "pod-uid-5"),
    });
    expect(mismatch).toEqual({
      status: 403,
      body: expect.objectContaining({ code: "POD_IDENTITY_MISMATCH" }),
    });
    const extra = await enrol(daemon, lid, { ...podBody("pod-uid-6", pod.jkt), unknown: true });
    expect(extra).toEqual({
      status: 400,
      body: expect.objectContaining({ code: "INVALID_ENROLLMENT" }),
    });
  });

  test("name the live enrolment of a session until it is revoked", async () => {
    const daemon = await newKey();
    const lid = (await login(daemon)).body.credential_id as string;
    const pod = await newKey();
    const session = "legion-acme-7-tester";
    const created = await enrol(daemon, lid, podBody("pod-uid-7", pod.jkt, workerAccount, session));
    const id = created.body.enrollment_id as string;
    const ask = async () =>
      call(
        "POST",
        "/v1/enrollments/carried",
        { session_ids: [session] },
        {
          Proof: await proof(daemon, "POST", "/v1/enrollments/carried", { lid }),
        }
      );
    const carried = await ask();
    expect(carried.status).toBe(200);
    expect(carried.body.carried).toEqual([
      expect.objectContaining({ session_id: session, enrollment_id: id, state: "live" }),
    ]);
    const revoked = await call("DELETE", `/v1/enrollments/${id}`, undefined, {
      Proof: await proof(daemon, "DELETE", `/v1/enrollments/${id}`, { lid }),
    });
    expect(revoked.status).toBe(204);
    expect((await ask()).body.carried).toEqual([]);
    const none = await call(
      "POST",
      "/v1/enrollments/carried",
      { session_ids: [] },
      {
        Proof: await proof(daemon, "POST", "/v1/enrollments/carried", { lid }),
      }
    );
    expect(none).toEqual({
      status: 400,
      body: expect.objectContaining({ code: "INVALID_SESSION_IDS" }),
    });
  });

  test("let the pod renew and read itself with its own key, and no other", async () => {
    const daemon = await newKey();
    const lid = (await login(daemon)).body.credential_id as string;
    const pod = await newKey();
    const id = (await enrol(daemon, lid, podBody("pod-uid-8", pod.jkt))).body
      .enrollment_id as string;
    const self = await call("GET", "/v1/enrollments/self", undefined, {
      Proof: await proof(pod, "GET", "/v1/enrollments/self", { eid: id }),
    });
    expect(self).toEqual({
      status: 200,
      body: expect.objectContaining({ enrollment_id: id, kind: "pod", grants: [] }),
    });
    const renewed = await call(
      "POST",
      `/v1/enrollments/${id}/renew`,
      { pod_token: serviceToken(workerAccount, "pod-uid-8") },
      {
        Proof: await proof(pod, "POST", `/v1/enrollments/${id}/renew`, { eid: id }),
      }
    );
    expect(renewed.status).toBe(200);
    const byDaemon = await call("GET", "/v1/enrollments/self", undefined, {
      Proof: await proof(daemon, "GET", "/v1/enrollments/self", { eid: id }),
    });
    expect(byDaemon).toEqual({
      status: 401,
      body: expect.objectContaining({ code: "PROOF_INVALID" }),
    });
  });
});

describe("the pod-session routes", () => {
  test("refuse a registrar's token that lives longer than an hour", async () => {
    const register = (token: string) =>
      call(
        "POST",
        "/v1/oauth/exchange/pod-sessions",
        {
          pod_token: serviceToken(workerAccount, "pod-uid-9"),
          session: "legion-acme-9-implementer",
        },
        {
          Authorization: `Bearer ${token}`,
        }
      );
    expect((await register(serviceToken(daemonAccount))).status).toBe(200);
    expect(await register(serviceToken(daemonAccount, "", 12 * 3600))).toEqual({
      status: 401,
      body: expect.objectContaining({ code: "ACCOUNT_TOKEN_TOO_LONG_LIVED" }),
    });
  });
});

describe("the configuration", () => {
  test("refuses a namespace's default account, as the real broker does", () => {
    expect(() =>
      readLauncherConfig({
        FAKE_BROKER_SERVICES: "legion-worker=system:serviceaccount:legion:default",
      })
    ).toThrow(/default account/);
    expect(() =>
      readLauncherConfig({
        FAKE_BROKER_SERVICE_LOGINS: "legion-daemon=system:serviceaccount:legion:default",
      })
    ).toThrow(/default account/);
    expect(
      readLauncherConfig({ FAKE_BROKER_SERVICES: `legion-worker=${workerAccount}` }).services.get(
        workerAccount
      )
    ).toBe("legion-worker");
  });

  test("refuses an enroller no login logs in as", () => {
    expect(() =>
      readLauncherConfig({
        FAKE_BROKER_SERVICES: `legion-worker=${workerAccount}`,
        FAKE_BROKER_SERVICE_ENROLLERS: "legion-daemon=legion-worker",
      })
    ).toThrow(/no FAKE_BROKER_SERVICE_LOGINS entry/);
  });
});
