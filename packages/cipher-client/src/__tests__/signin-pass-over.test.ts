import { afterEach, expect, test } from "bun:test";
import { createPublicKey } from "node:crypto";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { compactVerify, importJWK, type JWK } from "jose";
import { serveMetadataIdentity } from "../../test/metadata-server";
import { boxes, CLIENT_ID, MACHINE_SESSION, signedIn, stubIssuer } from "../../test/sign-ins";
import { type BrokerEnvironment, brokerTokenClient } from "../environment";
import { SettingError } from "../error-text";
import { ENROLLMENT_SELF_PATH, enrollmentEnded } from "../signin-pass-over";
import { SIGNIN_CLIENT_ID_VAR, SIGNIN_CLIENT_SECRET_FILE_VAR } from "../signins";
import { BrokerTradeFailedError } from "../token-errors";
import {
  FORM_LAUNCHER_CREDENTIAL,
  FORM_LAUNCHER_CREDENTIAL_DECLINED,
  FORM_SESSION,
  SUBJECT_TOKEN_TYPE_GOOGLE,
  SUBJECT_TOKEN_TYPE_PERSON,
  TOKEN_PATH,
} from "../wire";
import { accepted, refusalOf } from "./stub";

const PERSON = "ada@example.com";
const MACHINE_TOKEN = fixtureSecret("machine");
const ENROLLMENT = "0f2c6b1e-6a4c-4f0e-9d1a-2b7c3d4e5f60";

const makeDirectory = temporaryDirectories("signin-pass-over");
serveMetadataIdentity(MACHINE_TOKEN);

const stops: (() => void)[] = [];
afterEach(() => {
  for (const stop of stops.splice(0)) stop();
});

interface Seen {
  readonly method: string;
  readonly path: string;
  readonly url: string;
  readonly proof: string;
  readonly form: URLSearchParams;
}

function standIn(self: {
  readonly status: number;
  readonly body: Record<string, unknown>;
  readonly headers?: Record<string, string>;
}) {
  const seen: Seen[] = [];
  const server = Bun.serve({
    port: 0,
    hostname: "127.0.0.1",
    fetch: async (request) => {
      const url = new URL(request.url);
      seen.push({
        method: request.method,
        path: url.pathname,
        url: request.url,
        proof: request.headers.get("Proof") ?? "",
        form: new URLSearchParams(await request.text()),
      });
      if (url.pathname === ENROLLMENT_SELF_PATH) {
        return Response.json(self.body, { status: self.status, headers: self.headers ?? {} });
      }
      if (url.pathname === TOKEN_PATH) return Response.json(accepted("broker-token", 600));
      return Response.json({ error: "no such route" }, { status: 404 });
    },
  });
  stops.push(() => server.stop(true));
  const url = `http://127.0.0.1:${server.port}`;
  return {
    url,
    seen,
    checks: () => seen.filter((one) => one.path === ENROLLMENT_SELF_PATH),
    trades: () => seen.filter((one) => one.path === TOKEN_PATH),
  };
}

const box = boxes(makeDirectory);

function unconfigured(env: BrokerEnvironment): BrokerEnvironment {
  return { ...env, [SIGNIN_CLIENT_ID_VAR]: undefined, [SIGNIN_CLIENT_SECRET_FILE_VAR]: undefined };
}

const NO_CLIENT = `a person is signed in on this machine, and this process's environment names no sign-in client to renew that sign-in with, and names no HOME to read the settings file under: set ${SIGNIN_CLIENT_ID_VAR} and ${SIGNIN_CLIENT_SECRET_FILE_VAR} in one of them`;

function expectMachineTrade(trade: Seen | undefined): void {
  expect(trade?.form.get("subject_token_type")).toBe(SUBJECT_TOKEN_TYPE_GOOGLE);
  expect(trade?.form.get("subject_token")).toBe(MACHINE_TOKEN);
  expect(trade?.form.has("actor_token")).toBe(false);
  expect(trade?.form.get(FORM_SESSION)).toBe(MACHINE_SESSION);
  expect(trade?.form.get(FORM_LAUNCHER_CREDENTIAL)).toBe(FORM_LAUNCHER_CREDENTIAL_DECLINED);
}

test("a sign-in with no sign-in client and no enrollment is passed over: the machine trades as itself, and the broker is asked nothing about the sign-in", async () => {
  const broker = standIn({ status: 200, body: {} });
  const env = unconfigured(
    await box(broker.url, "https://accounts.example", [await signedIn(PERSON)])
  );
  const made = await brokerTokenClient(env);
  expect(made?.signIn).toBeUndefined();
  expect((await made?.client.token())?.accessToken).toBe("broker-token");
  expect(broker.checks()).toHaveLength(0);
  expect(broker.trades()).toHaveLength(1);
  expectMachineTrade(broker.trades()[0]);
});

test.each([
  ["ENROLLMENT_NOT_LIVE", { code: "ENROLLMENT_NOT_LIVE", error: "enrollment is not live" }],
  ["PROOF_INVALID with not live", { code: "PROOF_INVALID", error: "proof invalid: not live" }],
])(
  "a sign-in with no sign-in client whose enrollment the broker answers %s is passed over, after one signed check",
  async (_name, body) => {
    const broker = standIn({ status: 401, body });
    const record = await signedIn(PERSON, { enrollment_id: ENROLLMENT });
    const env = unconfigured(await box(`${broker.url}/`, "https://accounts.example", [record]));
    const made = await brokerTokenClient(env);
    expect(made?.signIn).toBeUndefined();
    await made?.client.token();
    expect(broker.checks()).toHaveLength(1);
    expectMachineTrade(broker.trades()[0]);
    const check = broker.checks()[0];
    expect(check?.method).toBe("GET");
    const [header, claims] = (check?.proof ?? "")
      .split(".")
      .slice(0, 2)
      .map(
        (part) =>
          JSON.parse(Buffer.from(part, "base64url").toString("utf8")) as Record<string, unknown>
      );
    const { kty, crv, x, y } = createPublicKey(record.box_key).export({ format: "jwk" });
    expect(header).toEqual({
      alg: "ES256",
      jwk: { kty, crv, x, y },
      typ: "agent-secrets-proof+jwt",
    });
    expect(claims?.["eid"]).toBe(ENROLLMENT);
    expect(claims?.["htm"]).toBe("GET");
    expect(claims?.["htu"]).toBe(`${broker.url}${ENROLLMENT_SELF_PATH}`);
    expect(typeof claims?.["jti"]).toBe("string");
    expect(typeof claims?.["iat"]).toBe("number");
    const verified = await compactVerify(
      check?.proof ?? "",
      await importJWK({ kty, crv, x, y } as JWK, "ES256")
    );
    expect(verified.protectedHeader.typ).toBe("agent-secrets-proof+jwt");
  }
);

// If this test fails because it is brittle, delete it.
test("a sign-in with no sign-in client whose enrollment is live is refused as before, and nothing trades", async () => {
  const broker = standIn({ status: 200, body: { enrollment_id: ENROLLMENT } });
  const record = await signedIn(PERSON, { enrollment_id: ENROLLMENT });
  const env = unconfigured(await box(broker.url, "https://accounts.example", [record]));
  const refusal = await brokerTokenClient(env).then(
    () => null,
    (error: unknown) => error as Error
  );
  expect(refusal?.message).toBe(NO_CLIENT);
  expect(broker.checks()).toHaveLength(1);
  expect(broker.trades()).toHaveLength(0);
});

// If this test fails because it is brittle, delete it.
test("a check the broker answers with anything but live or not live is refused naming the check, its status and its code, and never the broker's text", async () => {
  const broker = standIn({
    status: 503,
    body: { code: "ISSUER_UNAVAILABLE", error: "text a peer chose: secret-looking-words" },
  });
  const record = await signedIn(PERSON, { enrollment_id: ENROLLMENT });
  const env = unconfigured(await box(broker.url, "https://accounts.example", [record]));
  const refusal = await brokerTokenClient(env).then(
    () => null,
    (error: unknown) => error as Error
  );
  expect(refusal?.message).toBe(
    `ask the broker whether ${PERSON}'s sign-in holds a live enrollment, since this machine cannot renew it (GET ${ENROLLMENT_SELF_PATH}): HTTP 503 ISSUER_UNAVAILABLE`
  );
  expect(refusal?.message).not.toContain("secret-looking-words");
  expect(broker.trades()).toHaveLength(0);
});

test("an enrollment check refusal does not print a sign-in's non-email person", async () => {
  const broker = standIn({ status: 503, body: { code: "ISSUER_UNAVAILABLE" } });
  const person = fixtureSecret("person");
  const record = await signedIn(person, { enrollment_id: ENROLLMENT });
  const env = unconfigured(await box(broker.url, "https://accounts.example", [record]));
  const refusal = await refusalOf(() => brokerTokenClient(env));
  expect(refusal).toBeInstanceOf(BrokerTradeFailedError);
  expect(refusal?.message).toContain("a sign-in that names no email address");
  expect(refusal?.message).toContain("HTTP 503 ISSUER_UNAVAILABLE");
  expect(Bun.inspect(refusal)).not.toContain(person);
  expect(broker.checks()).toHaveLength(1);
  expect(broker.trades()).toHaveLength(0);
});

test("an invalid sign-in key stops the enrollment check with a setting diagnostic", async () => {
  const broker = standIn({ status: 200, body: {} });
  const person = fixtureSecret("person");
  const key = fixtureSecret("key");
  const record = await signedIn(person, { enrollment_id: ENROLLMENT, box_key: key });
  const env = unconfigured(await box(broker.url, "https://accounts.example", [record]));
  const refusal = await refusalOf(() => brokerTokenClient(env));
  expect(refusal).toBeInstanceOf(SettingError);
  expect(refusal?.message).toContain("box key");
  expect(Bun.inspect(refusal)).not.toContain(person);
  expect(Bun.inspect(refusal)).not.toContain(key);
  expect(broker.checks()).toHaveLength(0);
  expect(broker.trades()).toHaveLength(0);
});

// If this test fails because it is brittle, delete it.
test.each([
  ["key is not the enrolled key"],
  ["iat outside 1m0s"],
  ["htm/htu do not match the request"],
])(
  "a PROOF_INVALID that does not say not live (%s) is refused naming the check, and nothing trades",
  async (reason) => {
    const broker = standIn({
      status: 401,
      body: { code: "PROOF_INVALID", error: `proof invalid: ${reason}` },
    });
    const record = await signedIn(PERSON, { enrollment_id: ENROLLMENT });
    const env = unconfigured(await box(broker.url, "https://accounts.example", [record]));
    const refusal = await brokerTokenClient(env).then(
      () => null,
      (error: unknown) => error as Error
    );
    expect(refusal?.message).toBe(
      `ask the broker whether ${PERSON}'s sign-in holds a live enrollment, since this machine cannot renew it (GET ${ENROLLMENT_SELF_PATH}): HTTP 401 PROOF_INVALID`
    );
    expect(broker.checks()).toHaveLength(1);
    expect(broker.trades()).toHaveLength(0);
  }
);

test.each([[302], [307]])(
  "a redirect (%d) is no answer of the broker's, whatever its body says: the check is refused, its target is asked nothing, and nothing trades",
  async (status) => {
    const target = standIn({
      status: 401,
      body: { code: "ENROLLMENT_NOT_LIVE", error: "not live" },
    });
    const broker = standIn({
      status,
      body: { code: "ENROLLMENT_NOT_LIVE", error: "not live" },
      headers: { Location: `${target.url}${ENROLLMENT_SELF_PATH}` },
    });
    const record = await signedIn(PERSON, { enrollment_id: ENROLLMENT });
    const env = unconfigured(await box(broker.url, "https://accounts.example", [record]));
    const refusal = await brokerTokenClient(env).then(
      () => null,
      (error: unknown) => error as Error
    );
    expect(refusal?.message).toBe(
      `ask the broker whether ${PERSON}'s sign-in holds a live enrollment, since this machine cannot renew it (GET ${ENROLLMENT_SELF_PATH}): HTTP ${status}, a redirect, which this check does not follow`
    );
    expect(broker.checks()).toHaveLength(1);
    expect(target.seen).toHaveLength(0);
    expect(broker.trades()).toHaveLength(0);
  }
);

// If this test fails because it is brittle, delete it.
test("a code that is not one word of the broker's form is left out of the refusal", async () => {
  const broker = standIn({
    status: 401,
    body: { code: "x\nagent-secrets: a forged line https://user:pw@evil.example", error: "denied" },
  });
  const record = await signedIn(PERSON, { enrollment_id: ENROLLMENT });
  const env = unconfigured(await box(broker.url, "https://accounts.example", [record]));
  const refusal = await brokerTokenClient(env).then(
    () => null,
    (error: unknown) => error as Error
  );
  expect(refusal?.message).toBe(
    `ask the broker whether ${PERSON}'s sign-in holds a live enrollment, since this machine cannot renew it (GET ${ENROLLMENT_SELF_PATH}): HTTP 401`
  );
});

test.each([["ECONNREFUSED"], ["ConnectionRefused"]])(
  "a check that reaches no broker (%s) is refused naming the check and the runtime's code, and passes nothing over",
  async (code) => {
    const record = await signedIn(PERSON, { enrollment_id: ENROLLMENT });
    const refused = (async () => {
      throw Object.assign(new TypeError("connect to broker.invalid refused"), { code });
    }) as unknown as typeof fetch;
    const refusal = await enrollmentEnded("https://broker.invalid", record, refused).then(
      () => null,
      (error: unknown) => error as Error
    );
    expect(refusal?.message).toBe(
      `ask the broker whether ${PERSON}'s sign-in holds a live enrollment, since this machine cannot renew it (GET ${ENROLLMENT_SELF_PATH}): ${code}`
    );
    expect(refusal?.message).not.toContain("broker.invalid");
    expect(refusal).toBeInstanceOf(BrokerTradeFailedError);
  }
);

test("a check whose answer's body stalls is refused naming the timeout, not the status", async () => {
  const server = Bun.serve({
    port: 0,
    hostname: "127.0.0.1",
    fetch: () =>
      new Response(
        new ReadableStream({
          start(controller) {
            controller.enqueue(new TextEncoder().encode('{"code":"ENROLLMENT_NOT_LI'));
          },
        }),
        { status: 401, headers: { "Content-Type": "application/json" } }
      ),
  });
  stops.push(() => server.stop(true));
  const record = await signedIn(PERSON, { enrollment_id: ENROLLMENT });
  const partial = Promise.withResolvers<Uint8Array>();
  const abort = new AbortController();
  const observingFetch = (async (request, init) => {
    const response = await fetch(request, init);
    const reader = response.clone().body?.getReader();
    if (reader === undefined) throw new Error("The enrollment response has no body");
    void reader
      .read()
      .then(({ value }) => {
        if (value === undefined) throw new Error("The enrollment response was empty");
        partial.resolve(value);
      })
      .catch(partial.reject)
      .finally(() => void reader.cancel().catch(() => undefined));
    return response;
  }) as typeof fetch;
  const checking = enrollmentEnded(
    `http://127.0.0.1:${server.port}`,
    record,
    observingFetch,
    abort.signal
  );
  const result = checking.catch((error: unknown) => error);
  try {
    const chunk = await Promise.race([partial.promise, checking]);
    if (!(chunk instanceof Uint8Array)) throw new Error("The check ended before receiving bytes");
    expect(chunk.byteLength).toBeGreaterThan(0);
    expect('{"code":"ENROLLMENT_NOT_LI').toStartWith(new TextDecoder().decode(chunk));
  } finally {
    abort.abort(new DOMException("Enrollment check deadline", "TimeoutError"));
  }
  const refusal = await result;
  expect(refusal).toBeInstanceOf(BrokerTradeFailedError);
  expect((refusal as Error).message).toBe(
    `ask the broker whether ${PERSON}'s sign-in holds a live enrollment, since this machine cannot renew it (GET ${ENROLLMENT_SELF_PATH}): TimeoutError (message withheld)`
  );
});

test("a sign-in made with another client than this machine has, holding no enrollment, is passed over", async () => {
  const broker = standIn({ status: 200, body: {} });
  const record = await signedIn(PERSON, { client_id: "another-device-client" });
  const made = await brokerTokenClient(await box(broker.url, "https://accounts.example", [record]));
  expect(made?.signIn).toBeUndefined();
  await made?.client.token();
  expect(broker.checks()).toHaveLength(0);
  expectMachineTrade(broker.trades()[0]);
});

test.each([
  ["names this machine's client", CLIENT_ID],
  ["names no client", ""],
])(
  "control: a sign-in this machine can renew (its record %s) is the person's, and the broker is asked nothing about its enrollment",
  async (_name, clientId) => {
    const broker = standIn({
      status: 401,
      body: { code: "ENROLLMENT_NOT_LIVE", error: "not live" },
    });
    const issuer = await stubIssuer({ clientId: CLIENT_ID, person: PERSON });
    stops.push(issuer.stop);
    const record = await signedIn(PERSON, { client_id: clientId, enrollment_id: ENROLLMENT });
    const made = await brokerTokenClient(await box(broker.url, issuer.url, [record]), "ses_01a9");
    expect(made?.signIn).toEqual({ person: PERSON, thumbprint: record.thumbprint });
    await made?.client.token();
    expect(broker.checks()).toHaveLength(0);
    expect(broker.trades()[0]?.form.get("subject_token_type")).toBe(SUBJECT_TOKEN_TYPE_PERSON);
  }
);
