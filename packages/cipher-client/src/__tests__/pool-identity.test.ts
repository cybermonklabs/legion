import { afterEach, expect, test } from "bun:test";
import { randomBytes } from "node:crypto";
import { writeFile } from "node:fs/promises";
import { join } from "node:path";
import { URL_NOT_PRINTED } from "@legion/contracts/log-text";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { settled } from "@legion/test-fixtures/wait";
import { signedIn, stubIssuer } from "../../test/sign-ins";
import { importDpopKey } from "../dpop";
import {
  IDENTITY_VAR,
  MACHINE_AUDIENCE_VAR,
  MACHINE_TOKEN_FILE_VAR,
  machineIdentity,
  POOL_ACCOUNT_VAR,
  POOL_AUDIENCE_VAR,
} from "../environment";
import { personIdentity } from "../person-identity";
import { poolIdentity } from "../pool-identity";
import { projectedToken } from "../projected-token";
import { BrokerTokenClient } from "../token-client";
import { TradeRetryingError } from "../token-errors";
import {
  ACTOR_TOKEN_TYPE_MACHINE,
  SUBJECT_TOKEN_TYPE_GOOGLE,
  SUBJECT_TOKEN_TYPE_PERSON,
} from "../wire";
import { accepted, refusalOf, stubBroker } from "./stub";

const EXTERNAL_TOKEN = fixtureSecret("external");
const FEDERATED_TOKEN = fixtureSecret("fed");
const MINTED_TOKEN = fixtureSecret("minted");
const POOL_AUDIENCE =
  "//iam.googleapis.com/projects/000000000000/locations/global/workloadIdentityPools/example-pool/providers/example-provider";
const SERVICE_ACCOUNT = "example-fleet@example-project.iam.gserviceaccount.com";
const CLIENT_ID = "example-machine-client-id";
const PERSON = "ada@example.com";
const SIGNIN_CLIENT_ID = "example-device-client";
const SIGNIN_CLIENT_SECRET = fixtureSecret("client");

const makeDirectory = temporaryDirectories("pool-identity");

const stops: (() => void)[] = [];
afterEach(() => {
  for (const stop of stops.splice(0)) stop();
});

interface Posted {
  readonly method: string;
  readonly path: string;
  readonly contentType: string | null;
  readonly authorization: string | null;
  readonly body: unknown;
}

interface Answer {
  readonly status?: number;
  readonly body: Record<string, unknown> | string;
}

function stubService(answer: () => Answer): { readonly url: string; readonly posted: Posted[] } {
  const posted: Posted[] = [];
  const server = Bun.serve({
    port: 0,
    hostname: "127.0.0.1",
    fetch: async (request) => {
      posted.push({
        method: request.method,
        path: new URL(request.url).pathname,
        contentType: request.headers.get("Content-Type"),
        authorization: request.headers.get("Authorization"),
        body: await request.json(),
      });
      const given = answer();
      const status = given.status ?? 200;
      return typeof given.body === "string"
        ? new Response(given.body, { status })
        : Response.json(given.body, { status });
    },
  });
  stops.push(() => server.stop(true));
  return { url: `http://127.0.0.1:${server.port}`, posted };
}

const federating = (): Answer => ({
  body: {
    access_token: FEDERATED_TOKEN,
    issued_token_type: "urn:ietf:params:oauth:token-type:access_token",
    token_type: "Bearer",
    expires_in: 3600,
  },
});

const minting = (): Answer => ({ body: { token: MINTED_TOKEN } });

async function externalCredential(): Promise<string> {
  const path = join(makeDirectory(), "token");
  await writeFile(path, `${EXTERNAL_TOKEN}\n`, { mode: 0o600 });
  return path;
}

async function poolAt(
  sts: string,
  iam: string,
  fetchImpl?: typeof fetch,
  serviceAccount = SERVICE_ACCOUNT
) {
  return poolIdentity({
    subject: projectedToken(await externalCredential(), "AGENT_SECRETS_MACHINE_TOKEN_FILE"),
    audience: POOL_AUDIENCE,
    serviceAccount,
    tokenAudience: CLIENT_ID,
    securityTokenServiceUrl: `${sts}/v1/token`,
    iamCredentialsUrl: iam,
    fetch: fetchImpl,
  });
}

test("the pool posts Go's JSON body to the security token service, the projected token as a jwt", async () => {
  const sts = stubService(federating);
  const iam = stubService(minting);
  await (await poolAt(sts.url, iam.url)).read();
  expect(sts.posted).toEqual([
    {
      method: "POST",
      path: "/v1/token",
      contentType: "application/json",
      authorization: null,
      body: {
        audience: POOL_AUDIENCE,
        grantType: "urn:ietf:params:oauth:grant-type:token-exchange",
        requestedTokenType: "urn:ietf:params:oauth:token-type:access_token",
        scope: "https://www.googleapis.com/auth/cloud-platform",
        subjectTokenType: "urn:ietf:params:oauth:token-type:jwt",
        subjectToken: EXTERNAL_TOKEN,
      },
    },
  ]);
});

test("generateIdToken is called on the pool's account, with the federated token as bearer and includeEmail", async () => {
  const sts = stubService(federating);
  const iam = stubService(minting);
  await (await poolAt(sts.url, iam.url)).read();
  expect(iam.posted).toEqual([
    {
      method: "POST",
      path: `/v1/projects/-/serviceAccounts/${SERVICE_ACCOUNT}:generateIdToken`,
      contentType: "application/json",
      authorization: `Bearer ${FEDERATED_TOKEN}`,
      body: { audience: CLIENT_ID, includeEmail: true },
    },
  ]);
});

test("the pool answers the token generateIdToken minted, as a machine's Google identity token", async () => {
  const sts = stubService(federating);
  const iam = stubService(minting);
  expect(await (await poolAt(sts.url, iam.url)).read()).toEqual({
    token: MINTED_TOKEN,
    tokenType: SUBJECT_TOKEN_TYPE_GOOGLE,
  });
});

// If this test fails because it is brittle, delete it.
test("a security token service that refuses is an error naming it, its status and its code", async () => {
  const reason = JSON.stringify({
    error: "invalid_grant",
    error_description: `the subject token ${EXTERNAL_TOKEN} is not this provider's`,
  });
  const sts = stubService(() => ({ status: 400, body: reason }));
  const iam = stubService(minting);
  const refusal = await refusalOf(async () => (await poolAt(sts.url, iam.url)).read());
  expect(refusal?.message).toBe(
    `trade this machine's credential at the security token service ${sts.url}/v1/token: HTTP 400 invalid_grant`
  );
  expect(Bun.inspect(refusal)).not.toContain(EXTERNAL_TOKEN);
  expect(iam.posted).toHaveLength(0);
});

test("a redirect from the security token service is refused, and its target is asked nothing", async () => {
  const elsewhere = stubService(federating);
  const moving = Bun.serve({
    port: 0,
    hostname: "127.0.0.1",
    fetch: () =>
      new Response(null, { status: 307, headers: { Location: `${elsewhere.url}/v1/token` } }),
  });
  stops.push(() => moving.stop(true));
  const iam = stubService(minting);
  const refusal = await refusalOf(async () =>
    (await poolAt(`http://127.0.0.1:${moving.port}`, iam.url)).read()
  );
  expect(refusal?.message).toBe(
    `trade this machine's credential at the security token service http://127.0.0.1:${moving.port}/v1/token: HTTP 307`
  );
  expect(elsewhere.posted).toHaveLength(0);
  expect(iam.posted).toHaveLength(0);
});

test("a security token service that redirects is refused with its status and nothing of its body", async () => {
  let followed = 0;
  const destination = Bun.serve({
    port: 0,
    hostname: "127.0.0.1",
    fetch: () => {
      followed += 1;
      return new Response(null, { status: 204 });
    },
  });
  stops.push(() => destination.stop(true));
  const path = `sign-in-${crypto.randomUUID()}`;
  const state = crypto.randomUUID();
  const target = `${destination.url.origin}/${path}?state=${state}`;
  const sts = Bun.serve({
    port: 0,
    hostname: "127.0.0.1",
    fetch: () =>
      new Response(`Found. Redirecting to ${target}`, {
        status: 302,
        headers: { Location: target, "Content-Type": "text/plain" },
      }),
  });
  stops.push(() => sts.stop(true));
  const iam = stubService(minting);
  const url = `http://127.0.0.1:${sts.port}`;
  const refusal = await refusalOf(async () => (await poolAt(url, iam.url)).read());
  expect(refusal?.message).toBe(
    `trade this machine's credential at the security token service ${url}/v1/token: HTTP 302`
  );
  expect(followed).toBe(0);
  expect(iam.posted).toHaveLength(0);
});

test("a security token service that answers no access_token is an error naming it", async () => {
  const sts = stubService(() => ({ body: { token_type: "Bearer", expires_in: 3600 } }));
  const iam = stubService(minting);
  const refusal = await refusalOf(async () => (await poolAt(sts.url, iam.url)).read());
  expect(refusal?.message).toBe(
    `the security token service ${sts.url}/v1/token answered no access_token`
  );
  expect(iam.posted).toHaveLength(0);
});

// If this test fails because it is brittle, delete it.
test("generateIdToken refusing is an error naming it, its status and its code", async () => {
  const reason = JSON.stringify({
    error: {
      code: 403,
      message: `Permission iam.serviceAccounts.getOpenIdToken denied for ${FEDERATED_TOKEN}`,
      status: "PERMISSION_DENIED",
    },
  });
  const sts = stubService(federating);
  const iam = stubService(() => ({ status: 403, body: reason }));
  const refusal = await refusalOf(async () => (await poolAt(sts.url, iam.url)).read());
  expect(refusal?.message).toBe(
    `mint this machine's identity token at ${iam.url}/v1/projects/-/serviceAccounts/{AGENT_SECRETS_POOL_ACCOUNT}:generateIdToken: HTTP 403 PERMISSION_DENIED`
  );
  expect(Bun.inspect(refusal)).not.toContain(FEDERATED_TOKEN);
  expect(refusal?.message).not.toContain(FEDERATED_TOKEN);
});

test("generateIdToken answering no token is an error naming it", async () => {
  const sts = stubService(federating);
  const iam = stubService(() => ({ body: {} }));
  const refusal = await refusalOf(async () => (await poolAt(sts.url, iam.url)).read());
  expect(refusal?.message).toBe(
    `generateIdToken at ${iam.url}/v1/projects/-/serviceAccounts/{AGENT_SECRETS_POOL_ACCOUNT}:generateIdToken answered no token`
  );
});

// The token client prints the source's error whole while it retries a trade (`TradeRetryingError`),
// and the account may hold a secret pasted into AGENT_SECRETS_POOL_ACCOUNT: the mint's URL names
// it by its variable, though the call itself is made on the account as written.
test("an IAM Credentials refusal names the pool's account by its variable, never as written", async () => {
  const account = fixtureSecret("account");
  const sts = stubService(federating);
  const iam = stubService(() => ({ status: 404, body: '{"error":{"status":"NOT_FOUND"}}' }));
  const refusal = await refusalOf(async () =>
    (await poolAt(sts.url, iam.url, undefined, account)).read()
  );
  expect(Bun.inspect(refusal).toLowerCase(), "the refusal quotes the account").not.toContain(
    account.toLowerCase()
  );
  expect(refusal?.message).toBe(
    `mint this machine's identity token at ${iam.url}/v1/projects/-/serviceAccounts/{AGENT_SECRETS_POOL_ACCOUNT}:generateIdToken: HTTP 404 NOT_FOUND`
  );
  expect(iam.posted.map((one) => one.path)).toEqual([
    `/v1/projects/-/serviceAccounts/${account}:generateIdToken`,
  ]);
});

test("an answer that is not JSON is named without its text, which could be a token", async () => {
  const sts = stubService(() => ({ body: FEDERATED_TOKEN }));
  const iam = stubService(minting);
  const refusal = await refusalOf(async () => (await poolAt(sts.url, iam.url)).read());
  expect(refusal?.message).toBe(
    `trade this machine's credential at the security token service ${sts.url}/v1/token: HTTP 200: the answer is not JSON`
  );
  expect(refusal?.message).not.toContain(FEDERATED_TOKEN);
});

// If this test fails because it is brittle, delete it.
test("the security token service and IAM Credentials are named only where their URL is plain", async () => {
  const password = fixtureSecret("pw");
  const withUser = (url: string) => url.replace("http://", `http://operator:${password}@`);
  const unanswering = stubService(() => ({ body: { token_type: "Bearer", expires_in: 3600 } }));
  const sts = stubService(federating);
  const iam = stubService(() => ({ status: 403, body: '{"error":{"code":403}}' }));
  const empty = stubService(() => ({ body: {} }));
  const refusals = [
    await refusalOf(async () => (await poolAt(withUser(unanswering.url), iam.url)).read()),
    await refusalOf(async () => (await poolAt(sts.url, withUser(iam.url))).read()),
    await refusalOf(async () => (await poolAt(sts.url, withUser(empty.url))).read()),
  ];
  expect(refusals.map((refusal) => refusal?.message)).toEqual([
    `the security token service securityTokenServiceUrl ${URL_NOT_PRINTED} answered no access_token`,
    `mint this machine's identity token at iamCredentialsUrl ${URL_NOT_PRINTED}: HTTP 403`,
    `generateIdToken at iamCredentialsUrl ${URL_NOT_PRINTED} answered no token`,
  ]);
  for (const refusal of refusals) expect(Bun.inspect(refusal)).not.toContain(password);
});

test("a service that does not answer is named by the class of the failure, with no cause", async () => {
  const host = `${randomBytes(9).toString("hex")}.invalid`;
  const asked: string[] = [];
  const unresolved = (async (input: string | URL | Request): Promise<Response> => {
    asked.push(String(input));
    throw Object.assign(new TypeError(`getaddrinfo ENOTFOUND ${host}`), {
      code: "ENOTFOUND",
      syscall: "getaddrinfo",
      hostname: host,
      errno: 4,
    });
  }) as typeof fetch;
  const iam = stubService(minting);
  const refusal = await refusalOf(async () =>
    (await poolAt(`http://${host}`, iam.url, unresolved)).read()
  );
  expect(asked).toEqual([`http://${host}/v1/token`]);
  expect(refusal?.message).toBe(
    `trade this machine's credential at the security token service http://${host}/v1/token: no answer: getaddrinfo ENOTFOUND`
  );
  expect(refusal?.cause).toBeUndefined();
  expect(iam.posted).toHaveLength(0);
  const sts = stubService(federating);
  const lost = await refusalOf(async () => (await poolAt(sts.url, "http://127.0.0.1:1")).read());
  expect(lost?.message).toBe(
    `mint this machine's identity token at http://127.0.0.1:1/v1/projects/-/serviceAccounts/{AGENT_SECRETS_POOL_ACCOUNT}:generateIdToken: no answer: ECONNREFUSED`
  );
  expect(lost?.cause).toBeUndefined();
});

test("an external credential that cannot be read stops the pool before either service is asked", async () => {
  const sts = stubService(federating);
  const iam = stubService(minting);
  const missing = join(makeDirectory(), "absent");
  const source = poolIdentity({
    subject: projectedToken(missing, "AGENT_SECRETS_MACHINE_TOKEN_FILE"),
    audience: POOL_AUDIENCE,
    serviceAccount: SERVICE_ACCOUNT,
    tokenAudience: CLIENT_ID,
    securityTokenServiceUrl: `${sts.url}/v1/token`,
    iamCredentialsUrl: iam.url,
  });
  const refusal = await refusalOf(() => source.read());
  expect(refusal?.message).toBe(
    "read the credential the workload identity pool federates: read the projected service-account token AGENT_SECRETS_MACHINE_TOKEN_FILE names: ENOENT"
  );
  expect(refusal?.message).not.toContain(missing);
  expect(sts.posted).toHaveLength(0);
  expect(iam.posted).toHaveLength(0);
});

const POOL_MACHINE = {
  [IDENTITY_VAR]: "pool",
  [MACHINE_TOKEN_FILE_VAR]: "/var/run/secrets/pool/token",
  [MACHINE_AUDIENCE_VAR]: CLIENT_ID,
  [POOL_AUDIENCE_VAR]: POOL_AUDIENCE,
  [POOL_ACCOUNT_VAR]: SERVICE_ACCOUNT,
};

// If this test fails because it is brittle, delete it.
test("AGENT_SECRETS_MACHINE_IDENTITY=pool with its four variables is the pool source", () => {
  expect(machineIdentity(POOL_MACHINE)?.describe()).toBe(
    `a Google identity token for the audience ${MACHINE_AUDIENCE_VAR} names minted through the workload identity pool ${POOL_AUDIENCE_VAR} names as the account ${POOL_ACCOUNT_VAR} names`
  );
  // Control: an audience that is a clean URL is named as written.
  expect(
    machineIdentity({
      ...POOL_MACHINE,
      [MACHINE_AUDIENCE_VAR]: "https://audience.example",
    })?.describe()
  ).toBe(
    `a Google identity token for https://audience.example minted through the workload identity pool ${POOL_AUDIENCE_VAR} names as the account ${POOL_ACCOUNT_VAR} names`
  );
});

test("a pool identity's words quote none of its three settings that may hold a secret", () => {
  // The token client prints `describe()` whole while it retries a trade (`TradeRetryingError`), so
  // a secret pasted into any of these variables would be printed.
  for (const name of [MACHINE_AUDIENCE_VAR, POOL_AUDIENCE_VAR, POOL_ACCOUNT_VAR]) {
    const pasted = fixtureSecret("pasted");
    const named = machineIdentity({ ...POOL_MACHINE, [name]: pasted })?.describe() ?? "";
    expect(named.toLowerCase(), `describe quotes ${name}`).not.toContain(pasted.toLowerCase());
    expect(named, name).toContain(`${name} names`);
  }
});

test("AGENT_SECRETS_MACHINE_IDENTITY=pool with any of its four variables missing is refused naming it", () => {
  for (const name of [
    MACHINE_TOKEN_FILE_VAR,
    MACHINE_AUDIENCE_VAR,
    POOL_AUDIENCE_VAR,
    POOL_ACCOUNT_VAR,
  ]) {
    expect(() => machineIdentity({ ...POOL_MACHINE, [name]: " " })).toThrow(
      `${name} is required by ${IDENTITY_VAR}=pool`
    );
  }
});

async function personOnPoolMachine(
  sts: string,
  iam: string,
  brokerUrl: string,
  sleep?: (ms: number, signal?: AbortSignal) => Promise<void>
) {
  const issuer = await stubIssuer({ clientId: SIGNIN_CLIENT_ID, person: PERSON });
  stops.push(issuer.stop);
  const record = await signedIn(PERSON, { client_id: SIGNIN_CLIENT_ID });
  const client = new BrokerTokenClient({
    brokerUrl,
    key: await importDpopKey(record.box_key, `${PERSON}'s box key`),
    subject: personIdentity(record, {
      issuer: issuer.url,
      clientId: SIGNIN_CLIENT_ID,
      clientSecret: SIGNIN_CLIENT_SECRET,
    }),
    actor: await poolAt(sts, iam),
    session: "ses_01a9",
    log: () => {},
    sleep,
  });
  return { client, issuer };
}

test("a person's trade on a pool machine shows the broker the minted token as the machine actor", async () => {
  const sts = stubService(federating);
  const iam = stubService(minting);
  const broker = stubBroker(() => ({ body: accepted("dispatch-token-for-ada", 600) }));
  stops.push(broker.stop);
  const { client, issuer } = await personOnPoolMachine(sts.url, iam.url, broker.url);
  expect((await client.token()).accessToken).toBe("dispatch-token-for-ada");
  expect(broker.trades).toHaveLength(1);
  const form = broker.trades[0]?.form;
  expect(form?.get("subject_token")).toBe(issuer.idTokens[0] as string);
  expect(form?.get("subject_token_type")).toBe(SUBJECT_TOKEN_TYPE_PERSON);
  expect(form?.get("actor_token")).toBe(MINTED_TOKEN);
  expect(form?.get("actor_token_type")).toBe(ACTOR_TOKEN_TYPE_MACHINE);
});

async function stoppedAtFirstRetry(sts: string, iam: string, brokerUrl: string) {
  const entered = Promise.withResolvers<void>();
  const life = new AbortController();
  const { client } = await personOnPoolMachine(sts, iam, brokerUrl, (_ms, signal) => {
    const hold = Promise.withResolvers<void>();
    if (signal?.aborted) hold.resolve();
    else signal?.addEventListener("abort", () => hold.resolve(), { once: true });
    entered.resolve();
    return hold.promise;
  });
  try {
    const result = refusalOf(() => client.token(life.signal, { waitForReady: true }));
    await settled("the first retry after a pool failure", entered.promise);
    life.abort();
    return await result;
  } finally {
    client.close();
  }
}

test("with the security token service refusing, a person's trade fails naming it and the broker is asked nothing", async () => {
  const sts = stubService(() => ({ status: 400, body: '{"error":"invalid_grant"}' }));
  const iam = stubService(minting);
  const broker = stubBroker(() => ({ body: accepted("never", 600) }));
  stops.push(broker.stop);
  const refusal = await stoppedAtFirstRetry(sts.url, iam.url, broker.url);
  expect(refusal).toBeInstanceOf(TradeRetryingError);
  expect(refusal?.message).toContain(
    `the security token service ${sts.url}/v1/token: HTTP 400 invalid_grant`
  );
  expect(broker.trades).toHaveLength(0);
  expect(iam.posted).toHaveLength(0);
});

test("with generateIdToken refusing, a person's trade fails naming it and the broker is asked nothing", async () => {
  const reason = '{"error":{"code":403,"message":"Permission denied"}}';
  const sts = stubService(federating);
  const iam = stubService(() => ({ status: 403, body: reason }));
  const broker = stubBroker(() => ({ body: accepted("never", 600) }));
  stops.push(broker.stop);
  const refusal = await stoppedAtFirstRetry(sts.url, iam.url, broker.url);
  expect(refusal).toBeInstanceOf(TradeRetryingError);
  expect(refusal?.message).toContain(
    `mint this machine's identity token at ${iam.url}/v1/projects/-/serviceAccounts/{AGENT_SECRETS_POOL_ACCOUNT}:generateIdToken: HTTP 403`
  );
  expect(sts.posted).toHaveLength(1);
  expect(broker.trades).toHaveLength(0);
});
