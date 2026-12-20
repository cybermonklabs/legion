import { afterAll, beforeAll, describe, expect, test } from "bun:test";
import { mkdtempSync, readFileSync, rmSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import type { Subprocess } from "bun";

import { fakeBrokerAnswer, jwkThumbprint } from "../fake-broker-token";

// The fake broker's pod exchange (e2e/fake-broker-exchange.ts) as scripts/e2e/lib/kind-broker.sh
// runs it: over https under a CA of the test's own, with a pod exchange configured. The daemon
// registers a pod's session at POST /v1/oauth/exchange/pod-sessions and releases it at
// .../release under its own ServiceAccount token; the pod trades its exchange token at
// POST /v1/oauth/token beside a DPoP proof of its role's key. Each case pairs the answer the
// route gives with a planted control the route must refuse.

const podAudience = "cipher";
const exchangeAudience = "legion-broker-exchange";
const daemonAccount = "system:serviceaccount:legion:legion-daemon";
const otherDaemon = "system:serviceaccount:legion:other-daemon";
const rolesAccount = "system:serviceaccount:legion:legion-worker";
const unlistedAccount = "system:serviceaccount:legion:unlisted";
const daemonPodAccount = "system:serviceaccount:legion-system:legion-daemon-exchange";

let server: Subprocess<"ignore", "pipe", "inherit"> | undefined;
let base = "";
let ca = "";
let work = "";

/** A ServiceAccount token as the cluster issues one, unsigned: the fake reads the claims alone. */
function serviceToken(subject: string, audience: string, podUID = "", lifetime = 3600): string {
  const encode = (value: object) => Buffer.from(JSON.stringify(value)).toString("base64url");
  const now = Math.floor(Date.now() / 1000);
  const claims = {
    iss: "https://kubernetes.default.svc.cluster.local",
    sub: subject,
    aud: [audience],
    iat: now,
    exp: now + lifetime,
    ...(podUID === ""
      ? {}
      : { "kubernetes.io": { namespace: "legion", pod: { name: `pod-${podUID}`, uid: podUID } } }),
  };
  return `${encode({ alg: "RS256", kid: "test" })}.${encode(claims)}.c2lnbmF0dXJl`;
}

function openssl(...args: string[]) {
  const run = Bun.spawnSync(["openssl", ...args], { cwd: work, stderr: "pipe" });
  if (run.exitCode !== 0) throw new Error(`openssl ${args.join(" ")}: ${run.stderr.toString()}`);
}

beforeAll(async () => {
  work = mkdtempSync(join(tmpdir(), "fake-broker-pod-sessions-"));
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
      FAKE_BROKER_EXCHANGE_AUDIENCE: exchangeAudience,
      FAKE_BROKER_POD_AUDIENCE: podAudience,
      FAKE_BROKER_POD_REGISTRARS: `${daemonAccount}=${rolesAccount} ${otherDaemon}=${rolesAccount} ${daemonAccount}=${unlistedAccount} ${daemonAccount}=${daemonPodAccount}`,
      FAKE_BROKER_EXCHANGE_ACCOUNTS: `${rolesAccount}=ACME=ada@example.com ${daemonPodAccount}=ACME=ada@example.com=legion-daemon:ACME`,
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

/** A call to the fake over https, trusting the test's CA alone. */
function call(path: string, init: RequestInit = {}): Promise<Response> {
  return fetch(`${base}${path}`, { ...init, tls: { ca } } as RequestInit);
}

/** A role's key and a DPoP proof of it, as the pod's broker client signs one. */
async function roleKey(): Promise<{ jwk: JsonWebKey; dpop: string; jkt: string }> {
  const { privateKey, publicKey } = await crypto.subtle.generateKey(
    { name: "ECDSA", namedCurve: "P-256" },
    true,
    ["sign", "verify"]
  );
  const { kty, crv, x, y } = await crypto.subtle.exportKey("jwk", publicKey);
  const jwk = { kty, crv, x, y };
  const encode = (value: object) => Buffer.from(JSON.stringify(value)).toString("base64url");
  const signed = `${encode({ typ: "dpop+jwt", alg: "ES256", jwk })}.${encode({ htm: "POST", htu: `${base}/v1/oauth/token`, iat: Math.floor(Date.now() / 1000), jti: crypto.randomUUID() })}`;
  const signature = await crypto.subtle.sign(
    { name: "ECDSA", hash: "SHA-256" },
    privateKey,
    new TextEncoder().encode(signed)
  );
  return {
    jwk,
    dpop: `${signed}.${Buffer.from(new Uint8Array(signature)).toString("base64url")}`,
    jkt: await jwkThumbprint(jwk),
  };
}

async function register(
  bearer: string,
  body: unknown
): Promise<{ status: number; body: Record<string, unknown> }> {
  const response = await call("/v1/oauth/exchange/pod-sessions", {
    method: "POST",
    headers: {
      "Content-Type": "application/json",
      ...(bearer === "" ? {} : { Authorization: `Bearer ${bearer}` }),
    },
    body: JSON.stringify(body),
  });
  return { status: response.status, body: (await response.json()) as Record<string, unknown> };
}

async function release(
  bearer: string,
  body: unknown
): Promise<{ status: number; body: Record<string, unknown> }> {
  const response = await call("/v1/oauth/exchange/pod-sessions/release", {
    method: "POST",
    headers: { "Content-Type": "application/json", Authorization: `Bearer ${bearer}` },
    body: typeof body === "string" ? body : JSON.stringify(body),
  });
  return { status: response.status, body: (await response.json()) as Record<string, unknown> };
}

async function podTrade(
  subject: string,
  session: string,
  dpop: string
): Promise<{ status: number; body: Record<string, unknown> }> {
  const response = await call("/v1/oauth/token", {
    method: "POST",
    headers: { "Content-Type": "application/x-www-form-urlencoded", DPoP: dpop },
    body: new URLSearchParams({
      grant_type: "urn:ietf:params:oauth:grant-type:token-exchange",
      client_id: "dispatch-token-exchange",
      subject_token: subject,
      subject_token_type: "urn:envoy:params:oauth:token-type:kubernetes-service-account",
      ...(session === "" ? {} : { session }),
    }),
  });
  return { status: response.status, body: (await response.json()) as Record<string, unknown> };
}

const daemonToken = () => serviceToken(daemonAccount, podAudience);

describe("the fake broker over https", () => {
  test("answers a client that trusts the run's CA, and no client that does not", async () => {
    expect((await call("/healthz")).status).toBe(200);
    // Control: the system's roots do not hold the run's CA, so a plain fetch fails its handshake.
    let refused = "";
    try {
      await fetch(`${base}/healthz`);
    } catch (error) {
      refused = String(error);
    }
    expect(refused).not.toBe("");
  });
});

describe("POST /v1/oauth/exchange/pod-sessions", () => {
  test("registers the pod its token names for the session, bound to the role's key, and answers it as it stands", async () => {
    const { jkt } = await roleKey();
    const before = Date.now();
    const { status, body } = await register(daemonToken(), {
      pod_token: serviceToken(rolesAccount, podAudience, "pod-reg-1"),
      session: "reg-session-1",
      thumbprint: jkt,
      generation: 3,
    });
    expect(status).toBe(200);
    expect(body).toMatchObject({
      pod_uid: "pod-reg-1",
      session: "reg-session-1",
      thumbprint: jkt,
      generation: 3,
    });
    const expires = Date.parse(String(body.expires_at));
    expect(expires - before).toBeGreaterThan(23 * 3600 * 1000);
    // A write of a lower generation changes nothing and is answered the row unchanged.
    const { jkt: other } = await roleKey();
    const lower = await register(daemonToken(), {
      pod_token: serviceToken(rolesAccount, podAudience, "pod-reg-1"),
      session: "reg-session-1",
      thumbprint: other,
      generation: 2,
    });
    expect(lower.status).toBe(200);
    expect(lower.body).toMatchObject({ thumbprint: jkt, generation: 3 });
    // A write naming no key keeps the live row's.
    const keyless = await register(daemonToken(), {
      pod_token: serviceToken(rolesAccount, podAudience, "pod-reg-1"),
      session: "reg-session-1",
      generation: 4,
    });
    expect(keyless.body).toMatchObject({ thumbprint: jkt, generation: 4 });
  });

  test("refuses each registration the broker refuses, in its order", async () => {
    const { jkt } = await roleKey();
    const pod = serviceToken(rolesAccount, podAudience, "pod-ref-1");
    const cases: [string, string, unknown, number, string][] = [
      [
        "no bearer",
        "",
        { pod_token: pod, session: "ref-1", thumbprint: jkt },
        401,
        "ACCOUNT_TOKEN_INVALID",
      ],
      [
        "a bearer of another audience",
        serviceToken(daemonAccount, exchangeAudience),
        { pod_token: pod, session: "ref-1", thumbprint: jkt },
        401,
        "ACCOUNT_TOKEN_INVALID",
      ],
      [
        "an expired bearer",
        serviceToken(daemonAccount, podAudience, "", -60),
        { pod_token: pod, session: "ref-1", thumbprint: jkt },
        401,
        "ACCOUNT_TOKEN_EXPIRED",
      ],
      [
        "an unknown member",
        daemonToken(),
        { pod_token: pod, session: "ref-1", thumbprint: jkt, pod_uid: "x" },
        400,
        "INVALID_REQUEST",
      ],
      [
        "a pod token of the exchange's audience",
        daemonToken(),
        { pod_token: serviceToken(rolesAccount, exchangeAudience, "pod-ref-1"), session: "ref-1" },
        401,
        "POD_TOKEN_INVALID",
      ],
      [
        "an expired pod token",
        daemonToken(),
        { pod_token: serviceToken(rolesAccount, podAudience, "pod-ref-1", -60), session: "ref-1" },
        401,
        "POD_TOKEN_EXPIRED",
      ],
      [
        "a registrar the list does not pair with the account",
        serviceToken("system:serviceaccount:legion:stranger", podAudience),
        { pod_token: pod, session: "ref-1" },
        403,
        "POD_REGISTRAR_NOT_LISTED",
      ],
      [
        "a malformed thumbprint",
        daemonToken(),
        { pod_token: pod, session: "ref-1", thumbprint: "short" },
        400,
        "THUMBPRINT_INVALID",
      ],
      [
        "a negative generation",
        daemonToken(),
        { pod_token: pod, session: "ref-1", generation: -1 },
        400,
        "GENERATION_INVALID",
      ],
      [
        "a token bound to no pod",
        daemonToken(),
        { pod_token: serviceToken(rolesAccount, podAudience), session: "ref-1" },
        400,
        "POD_NOT_BOUND",
      ],
      [
        "an account the exchange does not list",
        daemonToken(),
        { pod_token: serviceToken(unlistedAccount, podAudience, "pod-ref-2"), session: "ref-1" },
        403,
        "POD_ACCOUNT_NOT_LISTED",
      ],
      [
        "an account whose entry fixes its session",
        daemonToken(),
        { pod_token: serviceToken(daemonPodAccount, podAudience, "pod-ref-3"), session: "ref-1" },
        409,
        "SESSION_FIXED",
      ],
      [
        "a name no request could name",
        daemonToken(),
        { pod_token: pod, session: "has space" },
        400,
        "SESSION_INVALID",
      ],
    ];
    for (const [name, bearer, body, status, code] of cases) {
      const answer = await register(bearer, body);
      expect({ name, status: answer.status, code: answer.body.code }).toEqual({
        name,
        status,
        code,
      });
    }
    // The name is bound to the registrar that registered it first, for good.
    expect(
      (await register(daemonToken(), { pod_token: pod, session: "ref-held", thumbprint: jkt }))
        .status
    ).toBe(200);
    const held = await register(serviceToken(otherDaemon, podAudience), {
      pod_token: serviceToken(rolesAccount, podAudience, "pod-ref-9"),
      session: "ref-held",
    });
    expect({ status: held.status, code: held.body.code }).toEqual({
      status: 409,
      code: "SESSION_NAME_HELD_BY_ANOTHER_REGISTRAR",
    });
  });
});

describe("a pod's trade at POST /v1/oauth/token", () => {
  test("is admitted only under a live registration bound to the proof's key, and names the entry's project and person", async () => {
    const role = await roleKey();
    const exchangeToken = serviceToken(rolesAccount, exchangeAudience, "pod-trade-1");
    // Control: before the registration the trade is the refusal a later trade cures.
    const early = await podTrade(exchangeToken, "trade-session-1", role.dpop);
    expect(early.status).toBe(400);
    expect(early.body.error).toBe("invalid_grant");
    expect(String(early.body.error_description).startsWith("pod_session_not_registered:")).toBe(
      true
    );
    expect(early.body.access_token).toBeUndefined();
    const registered = await register(daemonToken(), {
      pod_token: serviceToken(rolesAccount, podAudience, "pod-trade-1"),
      session: "trade-session-1",
      thumbprint: role.jkt,
      generation: 1,
    });
    expect(registered.status).toBe(200);
    const { status, body } = await podTrade(exchangeToken, "trade-session-1", role.dpop);
    expect(status).toBe(200);
    expect(body.token_type).toBe("DPoP");
    const answer = fakeBrokerAnswer(String(body.access_token));
    expect(answer).toMatchObject({
      active: true,
      client_id: "dispatch-token-exchange",
      jkt: role.jkt,
      person: "ada@example.com",
      project_scope: "named",
      projects: ["ACME"],
      session: "trade-session-1",
    });
    expect(answer.scope).toBeUndefined();
    // Control: a sibling role's key is refused the session for good.
    const sibling = await roleKey();
    const stolen = await podTrade(exchangeToken, "trade-session-1", sibling.dpop);
    expect(stolen.status).toBe(400);
    expect(String(stolen.body.error_description)).toContain("is bound to another key");
    expect(String(stolen.body.error_description).startsWith("pod_session_not_registered:")).toBe(
      false
    );
    // Control: another pod of the account holds no registration of the session.
    const otherPod = await podTrade(
      serviceToken(rolesAccount, exchangeAudience, "pod-trade-2"),
      "trade-session-1",
      role.dpop
    );
    expect(String(otherPod.body.error_description).startsWith("pod_session_not_registered:")).toBe(
      true
    );
    // Control: the pod's token for the registration's audience is not one the exchange trades.
    const wrongAudience = await podTrade(
      serviceToken(rolesAccount, podAudience, "pod-trade-1"),
      "trade-session-1",
      role.dpop
    );
    expect(wrongAudience.status).toBe(400);
    expect(String(wrongAudience.body.error_description)).toContain(
      `not minted for ${exchangeAudience}`
    );
  });

  test("gives legion-status only to the session legion-daemon:<P> an entry fixes", async () => {
    const role = await roleKey();
    const daemon = await podTrade(
      serviceToken(daemonPodAccount, exchangeAudience, "pod-daemon-1"),
      "",
      role.dpop
    );
    expect(daemon.status).toBe(200);
    expect(fakeBrokerAnswer(String(daemon.body.access_token))).toMatchObject({
      session: "legion-daemon:ACME",
      projects: ["ACME"],
      scope: "legion-status",
    });
    // Control: a role pod may not take the name an entry fixes, even with a registration of it.
    expect(
      (
        await register(daemonToken(), {
          pod_token: serviceToken(rolesAccount, podAudience, "pod-daemon-2"),
          session: "legion-daemon:ACME",
          thumbprint: role.jkt,
        })
      ).status
    ).toBe(200);
    const taken = await podTrade(
      serviceToken(rolesAccount, exchangeAudience, "pod-daemon-2"),
      "legion-daemon:ACME",
      role.dpop
    );
    expect(taken.status).toBe(400);
    expect(taken.body.access_token).toBeUndefined();
    expect(String(taken.body.error_description)).toContain("belongs to another identity");
    // Control: the fixed account trades under no other name.
    const elsewhere = await podTrade(
      serviceToken(daemonPodAccount, exchangeAudience, "pod-daemon-1"),
      "legion-daemon:OTHER",
      role.dpop
    );
    expect(elsewhere.status).toBe(400);
    expect(elsewhere.body.access_token).toBeUndefined();
  });
});

describe("POST /v1/oauth/exchange/pod-sessions/release", () => {
  test("releases the caller's registrations of each name, and the pod's trade under them ends", async () => {
    const role = await roleKey();
    for (const pod of ["pod-rel-1", "pod-rel-2"]) {
      expect(
        (
          await register(daemonToken(), {
            pod_token: serviceToken(rolesAccount, podAudience, pod),
            session: "rel-session-1",
            thumbprint: role.jkt,
          })
        ).status
      ).toBe(200);
    }
    const exchangeToken = serviceToken(rolesAccount, exchangeAudience, "pod-rel-1");
    expect((await podTrade(exchangeToken, "rel-session-1", role.dpop)).status).toBe(200);
    const { status, body } = await release(daemonToken(), {
      sessions: ["rel-session-1", "rel-session-1", "never-registered"],
    });
    expect(status).toBe(200);
    expect(body).toEqual({ sessions: 2, released: 2 });
    const after = await podTrade(exchangeToken, "rel-session-1", role.dpop);
    expect(after.status).toBe(400);
    expect(String(after.body.error_description)).toContain("was released");
    expect(String(after.body.error_description).startsWith("pod_session_not_registered:")).toBe(
      false
    );
    // The registrar's next write of the pod and the name makes that registration live again.
    expect(
      (
        await register(daemonToken(), {
          pod_token: serviceToken(rolesAccount, podAudience, "pod-rel-1"),
          session: "rel-session-1",
          thumbprint: role.jkt,
        })
      ).status
    ).toBe(200);
    expect((await podTrade(exchangeToken, "rel-session-1", role.dpop)).status).toBe(200);
  });

  test("refuses a body outside the route's shape", async () => {
    const cases: [string, unknown, number, string][] = [
      ["a null entry", { sessions: ["a", null] }, 400, "INVALID_REQUEST"],
      ["an entry that is no string", { sessions: [1] }, 400, "INVALID_REQUEST"],
      ["an unknown member", { sessions: ["a"], names: [] }, 400, "INVALID_REQUEST"],
      ["an empty list", { sessions: [] }, 400, "SESSIONS_INVALID"],
      ["no list", {}, 400, "SESSIONS_INVALID"],
    ];
    for (const [name, body, status, code] of cases) {
      const answer = await release(daemonToken(), body);
      expect({ name, status: answer.status, code: answer.body.code }).toEqual({
        name,
        status,
        code,
      });
    }
    // Control: another registrar's release touches no registration of this one's.
    expect(
      (await release(serviceToken(otherDaemon, podAudience), { sessions: ["reg-session-1"] })).body
    ).toEqual({ sessions: 1, released: 0 });
  });
});
