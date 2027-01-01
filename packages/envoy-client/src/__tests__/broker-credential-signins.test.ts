import { expect, setDefaultTimeout, test } from "bun:test";
import { mkdirSync, writeFileSync } from "node:fs";
import { rm } from "node:fs/promises";
import * as path from "node:path";
import {
  PERSON_TRADE_VAR,
  type SignInRecord,
  signInSessionName,
} from "@legion/cipher-client/signins";
import {
  type IssuerAnswer,
  signedIn,
  signInPath,
  stubIssuer,
  thumbprintOf,
  writeSignIn,
} from "@legion/cipher-client/test/sign-ins";
import {
  ANSWER_PROJECTS_REQUIRED,
  FORM_PROJECTS,
  FORM_REQUESTED_TOKEN_TYPE,
  PLACEHOLDER_PREFIX,
  PROXY_APPROVE_NAME,
  SCOPE_APPROVE,
  SUBJECT_TOKEN_TYPE_KUBERNETES,
  SUBJECT_TOKEN_TYPE_PERSON,
  TOKEN_TYPE_PROXY_PLACEHOLDER,
} from "@legion/cipher-client/wire";
import { useRowGuard } from "@legion/test-fixtures/deadline";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { HANG_GUARD_MS } from "@legion/test-fixtures/hang-guard";
import { span } from "@legion/test-fixtures/wait";
import { keyedLayer } from "../../test/keyed-layer";
import { leastAnswerFor, problemAnswer } from "../../test/route-answers";
import { forgetBrokerClients } from "../broker-credential";
import { type DispatchEnvironment, dispatchSettings } from "../dispatch-config";
import { DispatchClient, DispatchWriteUnsettledError } from "../dispatch-http";
import { envoySettings } from "../envoy-settings";
import { brokerStandIns } from "./broker-stand-ins";

setDefaultTimeout(HANG_GUARD_MS);

const { noFile, podEnvironment, projectedToken, servers, stubBroker, stubDispatch, tempDir } =
  brokerStandIns("broker-credential-signins");

const PERSON = "ada@example.com";
const CLIENT_ID = "example-device-client";
const MACHINE_SESSION = "legion-demo-controller";
const REVOKED = `${PERSON} revoked this machine's sign-in, so the key this proof was signed with trades nothing. Sign in again with \`agent-secrets login\`.`;

interface ProvedTrade {
  readonly form: URLSearchParams;
  readonly thumbprint: string;
  readonly token: string | undefined;
}

function signInBroker(): {
  url: string;
  trades: ProvedTrade[];
  revoked: Set<string>;
  away: Set<string>;
  restricted: Set<string>;
} {
  const trades: ProvedTrade[] = [];
  const revoked = new Set<string>();
  const away = new Set<string>();
  const restricted = new Set<string>();
  const server = Bun.serve({
    port: 0,
    hostname: "127.0.0.1",
    fetch: async (request) => {
      if (new URL(request.url).pathname === "/v1/enrollments/self") {
        return Response.json({ enrollment_id: "enr-live" });
      }
      const header = (request.headers.get("DPoP") ?? "").split(".")[0] ?? "";
      const { jwk } = JSON.parse(Buffer.from(header, "base64url").toString("utf8"));
      const thumbprint = await thumbprintOf(jwk);
      if (away.has(thumbprint)) {
        trades.push({
          form: new URLSearchParams(await request.text()),
          thumbprint,
          token: undefined,
        });
        return new Response("the broker is away", { status: 503 });
      }
      const token = revoked.has(thumbprint) ? undefined : fixtureSecret("broker");
      const form = new URLSearchParams(await request.text());
      trades.push({ form, thumbprint, token });
      if (token === undefined) {
        return Response.json(
          { error: "invalid_grant", error_description: REVOKED },
          { status: 400 }
        );
      }
      return Response.json({
        access_token: token,
        issued_token_type: "urn:ietf:params:oauth:token-type:access_token",
        token_type: "DPoP",
        expires_in: 600,
        ...(restricted.has(thumbprint) && !form.has(FORM_PROJECTS)
          ? { [ANSWER_PROJECTS_REQUIRED]: true }
          : {}),
      });
    },
  });
  servers.push(server);
  return { url: `http://127.0.0.1:${server.port}`, trades, revoked, away, restricted };
}

async function issuerFor(answer?: (count: number) => IssuerAnswer | undefined) {
  const issuer = await stubIssuer({
    clientId: CLIENT_ID,
    person: PERSON,
    ...(answer === undefined ? {} : { answer }),
  });
  servers.push(issuer);
  return issuer;
}

async function signedInPod(
  brokerUrl: string,
  dispatchUrl: string,
  issuerUrl: string,
  records: readonly SignInRecord[]
): Promise<{ env: DispatchEnvironment; signins: string }> {
  const signins = path.join(tempDir(), "signins");
  for (const record of records) await writeSignIn(signins, record);
  const secret = path.join(tempDir(), "client-secret");
  writeFileSync(secret, `secret-${crypto.randomUUID()}\n`, { mode: 0o600 });
  return {
    env: {
      ...podEnvironment(brokerUrl, dispatchUrl),
      AGENT_SECRETS_SESSION: MACHINE_SESSION,
      AGENT_SECRETS_SIGNIN_DIR: signins,
      AGENT_SECRETS_SIGNIN_ISSUER: issuerUrl,
      AGENT_SECRETS_SIGNIN_CLIENT_ID: CLIENT_ID,
      AGENT_SECRETS_SIGNIN_CLIENT_SECRET_FILE: secret,
    },
    signins,
  };
}

async function dispatchOf(env: DispatchEnvironment, session?: string): Promise<DispatchClient> {
  const resolution = await dispatchSettings(
    env,
    await noFile(env),
    session === undefined ? {} : { session }
  );
  if (!resolution.enabled) throw new Error(`Dispatch is off: ${resolution.error}`);
  return new DispatchClient(resolution.url, resolution.credential);
}

async function refusalOf(call: Promise<unknown>): Promise<string> {
  return await call.then(
    () => {
      throw new Error("expected the call to be refused");
    },
    (error: unknown) => (error instanceof Error ? error.message : String(error))
  );
}

test("a person's trade asks under the caller's own session, else the sign-in's name, never AGENT_SECRETS_SESSION", async () => {
  const broker = signInBroker();
  const dispatch = stubDispatch();
  const issuer = await issuerFor();
  const record = await signedIn(PERSON, { client_id: CLIENT_ID });
  const { env } = await signedInPod(broker.url, dispatch.url, issuer.url, [record]);

  await (await dispatchOf(env)).listAllIssues({});
  await (await dispatchOf(env, "ses_01a9")).listAllIssues({});

  expect(
    broker.trades.map((trade) => [
      trade.form.get("subject_token_type"),
      trade.form.get("session"),
      trade.thumbprint,
    ])
  ).toEqual([
    [SUBJECT_TOKEN_TYPE_PERSON, signInSessionName(record), record.thumbprint],
    [SUBJECT_TOKEN_TYPE_PERSON, "ses_01a9", record.thumbprint],
  ]);
  expect(dispatch.asked.map((one) => one.authorization)).toEqual([
    `DPoP ${broker.trades[0]?.token}`,
    `DPoP ${broker.trades[1]?.token}`,
  ]);
});

test("a caller acting as no session and one acting as AGENT_SECRETS_SESSION's session trade apart, whichever calls first", async () => {
  const broker = signInBroker();
  const dispatch = stubDispatch();
  const issuer = await issuerFor();
  const record = await signedIn(PERSON, { client_id: CLIENT_ID });
  const { env } = await signedInPod(broker.url, dispatch.url, issuer.url, [record]);
  const asNone = async () => (await dispatchOf(env)).listAllIssues({});
  const asMachineSession = async () => (await dispatchOf(env, MACHINE_SESSION)).listAllIssues({});

  await asNone();
  await asMachineSession();
  await asNone();
  await asMachineSession();
  forgetBrokerClients();
  await asMachineSession();
  await asNone();
  await asMachineSession();
  await asNone();

  expect(broker.trades.map((trade) => trade.form.get("session"))).toEqual([
    signInSessionName(record),
    MACHINE_SESSION,
    MACHINE_SESSION,
    signInSessionName(record),
  ]);
  expect(dispatch.asked.map((one) => one.authorization)).toEqual([
    `DPoP ${broker.trades[0]?.token}`,
    `DPoP ${broker.trades[1]?.token}`,
    `DPoP ${broker.trades[0]?.token}`,
    `DPoP ${broker.trades[1]?.token}`,
    `DPoP ${broker.trades[2]?.token}`,
    `DPoP ${broker.trades[3]?.token}`,
    `DPoP ${broker.trades[2]?.token}`,
    `DPoP ${broker.trades[3]?.token}`,
  ]);
});

test("with nobody signed in, a caller acting as no session and one acting as AGENT_SECRETS_SESSION's session both trade the machine under it", async () => {
  const broker = stubBroker(600);
  const dispatch = stubDispatch();
  const env = {
    ...podEnvironment(broker.url, dispatch.url),
    AGENT_SECRETS_SESSION: MACHINE_SESSION,
  };

  await (await dispatchOf(env)).listAllIssues({});
  await (await dispatchOf(env, MACHINE_SESSION)).listAllIssues({});
  forgetBrokerClients();
  await (await dispatchOf(env, MACHINE_SESSION)).listAllIssues({});
  await (await dispatchOf(env)).listAllIssues({});

  expect(broker.trades.length).toBeGreaterThan(0);
  for (const trade of broker.trades) {
    expect([trade.form.get("subject_token"), trade.form.get("session")]).toEqual([
      projectedToken,
      MACHINE_SESSION,
    ]);
  }
  expect(dispatch.asked).toHaveLength(4);
  const answered = broker.trades.map((trade) => `DPoP ${trade.token}`);
  for (const one of dispatch.asked) {
    expect(answered).toContain(one.authorization);
  }
});

// If this test fails because it is brittle, delete it.
test("a client the factory failed to make is not kept: a store the person corrected is read with no restart", async () => {
  const broker = signInBroker();
  const dispatch = stubDispatch();
  const issuer = await issuerFor();
  const ada = await signedIn(PERSON, { client_id: CLIENT_ID });
  const grace = await signedIn("grace@example.com", { client_id: CLIENT_ID });
  const { env, signins } = await signedInPod(broker.url, dispatch.url, issuer.url, [ada, grace]);
  const client = await dispatchOf(env, "ses_01a9");

  expect(await refusalOf(client.listAllIssues({}))).toBe(
    "2 people are signed in on this machine (ada@example.com, grace@example.com), so this session must say which one it acts for: set AGENT_SECRETS_PERSON to one of them"
  );
  expect(broker.trades).toHaveLength(0);

  await rm(signInPath(signins, grace.person));
  await client.listAllIssues({});
  expect(broker.trades.map((trade) => trade.thumbprint)).toEqual([ada.thumbprint]);
  expect(dispatch.asked.map((one) => one.authorization)).toEqual([
    `DPoP ${broker.trades[0]?.token}`,
  ]);
});

test("a sign-in client the environment lacks is read from the machine's settings file, at the next call of a running process", async () => {
  const broker = signInBroker();
  const dispatch = stubDispatch();
  const issuer = await issuerFor();
  const record = await signedIn(PERSON, { client_id: CLIENT_ID, enrollment_id: "enr-live" });
  const { env: configured } = await signedInPod(broker.url, dispatch.url, issuer.url, [record]);
  const {
    AGENT_SECRETS_SIGNIN_CLIENT_ID: clientId,
    AGENT_SECRETS_SIGNIN_CLIENT_SECRET_FILE: secretFile,
    ...env
  } = configured;
  const settings = path.join(env.HOME as string, ".config", "agent-secrets", "config");
  const client = await dispatchOf(env, "ses_01a9");

  expect(await refusalOf(client.listAllIssues({}))).toStartWith(
    "a person is signed in on this machine, and "
  );
  expect(broker.trades).toHaveLength(0);

  mkdirSync(path.dirname(settings), { recursive: true });
  writeFileSync(
    settings,
    `AGENT_SECRETS_SIGNIN_CLIENT_ID=${clientId}\nAGENT_SECRETS_SIGNIN_CLIENT_SECRET_FILE=${secretFile}\n`,
    { mode: 0o600 }
  );
  await client.listAllIssues({});
  expect(
    broker.trades.map((trade) => [
      trade.form.get("subject_token_type"),
      trade.form.get("session"),
      trade.thumbprint,
    ])
  ).toEqual([[SUBJECT_TOKEN_TYPE_PERSON, "ses_01a9", record.thumbprint]]);
  expect(dispatch.asked.map((one) => one.authorization)).toEqual([
    `DPoP ${broker.trades[0]?.token}`,
  ]);
});

test("a sign-in the broker refused for good fails every later call in its words, asking nothing and never trading the machine", async () => {
  const broker = signInBroker();
  const dispatch = stubDispatch();
  const issuer = await issuerFor();
  const record = await signedIn(PERSON, { client_id: CLIENT_ID });
  const { env } = await signedInPod(broker.url, dispatch.url, issuer.url, [record]);
  broker.revoked.add(record.thumbprint);

  const refused = await refusalOf((await dispatchOf(env, "ses_01a9")).listAllIssues({}));
  expect(refused).toBe(
    `the secrets broker refused ${PERSON}'s sign-in on this machine: HTTP 400 invalid_grant: ${REVOKED}`
  );
  const asked = issuer.requests.length;

  expect(await refusalOf((await dispatchOf(env, "ses_01a9")).listAllIssues({}))).toBe(refused);
  const listener = await envoySettings(env, await noFile(env), {
    nats: false,
    session: "ses_01a9",
  });
  if (!listener.enabled) throw new Error("Envoy is off");
  expect(
    await refusalOf(
      Promise.resolve(listener.credential?.headers("POST", `${dispatch.url}/v1/roles/set`))
    )
  ).toBe(refused);
  expect(issuer.requests).toHaveLength(asked);
  expect(dispatch.asked).toHaveLength(0);
  expect(broker.trades.map((trade) => trade.form.get("subject_token_type"))).toEqual([
    SUBJECT_TOKEN_TYPE_PERSON,
  ]);
});

test("a restricted member who names no project is told what to set before Dispatch is asked, and with a project the same sign-in is used at once", async () => {
  const broker = signInBroker();
  const dispatch = stubDispatch();
  const issuer = await issuerFor();
  const record = await signedIn(PERSON, { client_id: CLIENT_ID });
  const { env } = await signedInPod(broker.url, dispatch.url, issuer.url, [record]);
  broker.restricted.add(record.thumbprint);

  const told = await refusalOf((await dispatchOf(env, "ses_01a9")).listAllIssues({}));
  expect(told).toContain("set AGENT_SECRETS_PROJECTS to those that this session works on");
  expect(await refusalOf((await dispatchOf(env, "ses_01a9")).listAllIssues({}))).toBe(told);
  expect(broker.trades).toHaveLength(1);
  expect(dispatch.asked).toHaveLength(0);

  const named = { ...env, AGENT_SECRETS_PROJECTS: "PRIV" };
  await (await dispatchOf(named, "ses_01a9")).listAllIssues({});
  expect(broker.trades.map((trade) => trade.thumbprint)).toEqual([
    record.thumbprint,
    record.thumbprint,
  ]);
  expect(dispatch.asked.map((one) => one.authorization)).toEqual([
    `DPoP ${broker.trades[1]?.token}`,
  ]);
});

test("after a refusal, a new sign-in with a new box key gets a client of its own, which trades with that key", async () => {
  const broker = signInBroker();
  const dispatch = stubDispatch();
  const issuer = await issuerFor();
  const record = await signedIn(PERSON, { client_id: CLIENT_ID });
  const { env, signins } = await signedInPod(broker.url, dispatch.url, issuer.url, [record]);
  broker.revoked.add(record.thumbprint);
  const client = await dispatchOf(env, "ses_01a9");
  expect(await refusalOf(client.listAllIssues({}))).toContain("agent-secrets login");

  const renewed = await signedIn(PERSON, { client_id: CLIENT_ID });
  await writeSignIn(signins, renewed);
  await client.listAllIssues({});

  expect(broker.trades.map((trade) => trade.thumbprint)).toEqual([
    record.thumbprint,
    renewed.thumbprint,
  ]);
  expect(dispatch.asked.map((one) => one.authorization)).toEqual([
    `DPoP ${broker.trades[1]?.token}`,
  ]);
});

test("a write whose person signs out between two attempts ends unsettled, presenting nothing as the machine", async () => {
  const broker = signInBroker();
  const issuer = await issuerFor();
  const revoked = await signedIn(PERSON, { client_id: CLIENT_ID });
  const asked: { readonly authorization: string; readonly key: string }[] = [];
  let signins = "";
  let renewed: SignInRecord | undefined;
  const dispatch = Bun.serve({
    port: 0,
    hostname: "127.0.0.1",
    fetch: async (request) => {
      const key = request.headers.get("Idempotency-Key") ?? "";
      asked.push({ authorization: request.headers.get("Authorization") ?? "", key });
      if (request.method === "POST" && asked.length === 1) {
        await rm(signInPath(signins, (renewed as SignInRecord).person));
        return Response.json(
          { code: "UNAVAILABLE", error: "the database is restarting" },
          { status: 503, headers: { "Idempotency-Key": key } }
        );
      }
      return Response.json(
        { comment: { id: "c-1" } },
        { status: 201, headers: { "Idempotency-Key": key } }
      );
    },
  });
  servers.push(dispatch);
  const pod = await signedInPod(broker.url, `http://127.0.0.1:${dispatch.port}`, issuer.url, [
    revoked,
  ]);
  signins = pod.signins;
  broker.revoked.add(revoked.thumbprint);
  const client = await dispatchOf(pod.env, "ses_01a9");
  expect(await refusalOf(client.listAllIssues({}))).toContain("agent-secrets login");
  renewed = await signedIn(PERSON, { client_id: CLIENT_ID });
  await writeSignIn(signins, renewed);

  const error = await client
    .comment("DSP-1", { body: "Shipped.", actor: { kind: "session", id: "ses_01a9" } })
    .then(
      () => undefined,
      (caught: unknown) => caught
    );

  expect(error).toBeInstanceOf(DispatchWriteUnsettledError);
  expect((error as DispatchWriteUnsettledError).key).toBe(asked[0]?.key as string);
  expect((error as DispatchWriteUnsettledError).last.message).toContain(
    "would present as another identity"
  );
  expect(asked).toHaveLength(1);
  expect(
    broker.trades.map((trade) => [trade.form.get("subject_token_type"), trade.thumbprint])
  ).toEqual([
    [SUBJECT_TOKEN_TYPE_PERSON, revoked.thumbprint],
    [SUBJECT_TOKEN_TYPE_PERSON, renewed.thumbprint],
    [SUBJECT_TOKEN_TYPE_KUBERNETES, broker.trades[2]?.thumbprint],
  ]);
  expect(asked[0]?.authorization).toBe(`DPoP ${broker.trades[1]?.token}`);
});

// A close with include_children or unlink_children commits each child's step for good before the
// named issue's checks can refuse it, so a 503 close refusal is not an answer that wrote nothing.
// Dispatch keys a resend by login, so another login's resend would run the steps again under a new
// request and leave the committed child out of its answer. A close of the named issue alone writes
// nothing when its checks refuse it, so its next attempt may present another login.
test.each([
  ["include_children", 1, { key: "DSP-2", status: "done", parent: "DSP-1" }],
  ["unlink_children", 1, { key: "DSP-2", status: "in_progress", parent: null }],
  ["no option", 2, undefined],
] as const)(
  "a close with %s that Dispatch refuses with 503 ISSUE_CHECKS_CHANGED, whose person signs out before the next attempt, sends %d request(s)",
  async (option, requests, child) => {
    const broker = signInBroker();
    const issuer = await issuerFor();
    const revoked = await signedIn(PERSON, { client_id: CLIENT_ID });
    const asked: { readonly authorization: string; readonly key: string }[] = [];
    let signins = "";
    let renewed: SignInRecord | undefined;
    const dispatch = Bun.serve({
      port: 0,
      hostname: "127.0.0.1",
      fetch: async (request) => {
        const key = request.headers.get("Idempotency-Key") ?? "";
        asked.push({ authorization: request.headers.get("Authorization") ?? "", key });
        if (asked.length === 1) {
          await rm(signInPath(signins, (renewed as SignInRecord).person));
          const refusal = problemAnswer(503, {
            code: "ISSUE_CHECKS_CHANGED",
            error:
              "The inputs to the issue's Verification checks changed while Dispatch read them for the close. Retry the close.",
            ...(child === undefined ? {} : { changed: [child] }),
          });
          refusal.headers.set("Idempotency-Key", key);
          return refusal;
        }
        return Response.json(
          { key: "DSP-1", status: "done", due_date: null },
          { headers: { "Idempotency-Key": key } }
        );
      },
    });
    servers.push(dispatch);
    const pod = await signedInPod(broker.url, `http://127.0.0.1:${dispatch.port}`, issuer.url, [
      revoked,
    ]);
    signins = pod.signins;
    broker.revoked.add(revoked.thumbprint);
    const client = await dispatchOf(pod.env, "ses_01a9");
    expect(await refusalOf(client.listAllIssues({}))).toContain("agent-secrets login");
    renewed = await signedIn(PERSON, { client_id: CLIENT_ID });
    await writeSignIn(signins, renewed);

    const close = { status: "done", actor: { kind: "session", id: "ses_01a9" } } as const;
    const sent: Promise<unknown> = {
      include_children: () =>
        client.changeIssueStatus("DSP-1", { ...close, include_children: true }),
      unlink_children: () => client.changeIssueStatus("DSP-1", { ...close, unlink_children: true }),
      "no option": () => client.updateIssue("DSP-1", close),
    }[option]();
    const error = await sent.then(
      () => undefined,
      (caught: unknown) => caught
    );

    const machine = broker.trades.find(
      (trade) => trade.form.get("subject_token_type") === SUBJECT_TOKEN_TYPE_KUBERNETES
    );
    expect(asked.map((one) => one.authorization)).toEqual(
      [`DPoP ${broker.trades[1]?.token}`, `DPoP ${machine?.token}`].slice(0, requests)
    );
    expect(new Set(asked.map((one) => one.key)).size).toBe(1);
    if (requests === 2) {
      expect(error).toBeUndefined();
      return;
    }
    expect(error).toBeInstanceOf(DispatchWriteUnsettledError);
    expect((error as DispatchWriteUnsettledError).key).toBe(asked[0]?.key as string);
    expect((error as DispatchWriteUnsettledError).last.message).toContain(
      "would present as another identity"
    );
  }
);

test("a new sign-in closes the client it replaces, so a client whose trades were failing trades no more", async () => {
  useRowGuard(HANG_GUARD_MS);
  const broker = signInBroker();
  const dispatch = stubDispatch();
  const issuer = await issuerFor();
  const revoked = await signedIn(PERSON, { client_id: CLIENT_ID });
  const { env, signins } = await signedInPod(broker.url, dispatch.url, issuer.url, [revoked]);
  broker.revoked.add(revoked.thumbprint);
  const client = await dispatchOf(env, "ses_01a9");
  expect(await refusalOf(client.listAllIssues({}))).toContain("agent-secrets login");
  const failing = await signedIn(PERSON, { client_id: CLIENT_ID });
  broker.away.add(failing.thumbprint);
  await writeSignIn(signins, failing);
  expect(await refusalOf(client.listAllIssues({}))).toContain("HTTP 503");
  const working = await signedIn(PERSON, { client_id: CLIENT_ID });
  await writeSignIn(signins, working);
  await client.listAllIssues({});
  const tradesOf = (thumbprint: string) =>
    broker.trades.filter((trade) => trade.thumbprint === thumbprint);
  expect(tradesOf(working.thumbprint)).toHaveLength(1);
  expect(tradesOf(failing.thumbprint)).toHaveLength(1);
  await span(
    16_000,
    "a closed client leaves no state to read, and its next trade is its own timer's: one slot of 15 s at its longest runs in it"
  );
  expect(tradesOf(failing.thumbprint)).toHaveLength(1);
});

test("a sign-in the issuer has ended is remembered too: no trade at the broker, and no second refresh", async () => {
  const broker = signInBroker();
  const dispatch = stubDispatch();
  const issuer = await issuerFor(() => ({
    status: 400,
    body: { error: "invalid_grant", error_description: "Token has been expired or revoked." },
  }));
  const record = await signedIn(PERSON, { client_id: CLIENT_ID });
  const { env } = await signedInPod(broker.url, dispatch.url, issuer.url, [record]);

  const ended = await refusalOf((await dispatchOf(env, "ses_01a9")).listAllIssues({}));
  expect(ended).toBe(
    `${issuer.url} no longer honours ${PERSON}'s sign-in on this machine; run: agent-secrets login`
  );
  const refreshes = issuer.requests.filter((one) => one.path === "/token").length;
  expect(refreshes).toBe(1);

  expect(await refusalOf((await dispatchOf(env, "ses_01a9")).listAllIssues({}))).toBe(ended);
  expect(issuer.requests.filter((one) => one.path === "/token")).toHaveLength(refreshes);
  expect(broker.trades).toHaveLength(0);
  expect(dispatch.asked).toHaveLength(0);
});

test("a process that turns the person trade off writes Dispatch as the machine where a person signed in, and the same process without it as the person", async () => {
  const broker = signInBroker();
  const dispatch = stubDispatch();
  const issuer = await issuerFor();
  const record = await signedIn(PERSON, { client_id: CLIENT_ID });
  const { env } = await signedInPod(broker.url, dispatch.url, issuer.url, [record]);

  await (await dispatchOf({ ...env, [PERSON_TRADE_VAR]: "off" }, "ses_01a9")).listAllIssues({});
  expect(issuer.requests).toHaveLength(0);
  await (await dispatchOf(env, "ses_01a9")).listAllIssues({});

  expect(
    broker.trades.map((trade) => [
      trade.form.get("subject_token_type"),
      trade.form.get("subject_token"),
      trade.form.has("actor_token"),
      trade.form.get("session"),
    ])
  ).toEqual([
    [SUBJECT_TOKEN_TYPE_KUBERNETES, projectedToken, false, "ses_01a9"],
    [SUBJECT_TOKEN_TYPE_PERSON, issuer.idTokens[0], true, "ses_01a9"],
  ]);
  expect(broker.trades[0]?.thumbprint).not.toBe(record.thumbprint);
  expect(broker.trades[1]?.thumbprint).toBe(record.thumbprint);
  expect(dispatch.asked.map((one) => one.authorization)).toEqual([
    `DPoP ${broker.trades[0]?.token}`,
    `DPoP ${broker.trades[1]?.token}`,
  ]);
});

const PROXY_PASSWORD = fixtureSecret("airlock");

function placeholderBroker({
  scope,
  refusePlaceholder = false,
}: {
  scope?: string;
  refusePlaceholder?: boolean;
} = {}): { url: string; trades: ProvedTrade[] } {
  const trades: ProvedTrade[] = [];
  const server = Bun.serve({
    port: 0,
    hostname: "127.0.0.1",
    fetch: async (request) => {
      const header = (request.headers.get("DPoP") ?? "").split(".")[0] ?? "";
      const { jwk } = JSON.parse(Buffer.from(header, "base64url").toString("utf8"));
      const form = new URLSearchParams(await request.text());
      const placeholder = `${PLACEHOLDER_PREFIX}approve-${"C".repeat(32)}`;
      if (form.get(FORM_REQUESTED_TOKEN_TYPE) === TOKEN_TYPE_PROXY_PLACEHOLDER) {
        if (refusePlaceholder) {
          trades.push({ form, thumbprint: await thumbprintOf(jwk), token: undefined });
          return Response.json({ error: "invalid_request" }, { status: 400 });
        }
        trades.push({ form, thumbprint: await thumbprintOf(jwk), token: placeholder });
        return Response.json({
          access_token: placeholder,
          issued_token_type: TOKEN_TYPE_PROXY_PLACEHOLDER,
          token_type: "N_A",
          expires_in: 900,
          grant_id: "approve:5f070414-1a7c-43a3-8818-cf76eded9806",
          proxy: {
            proxy_url: "http://proxy.example:3128",
            ca_certificate: "-----BEGIN CERTIFICATE-----\nproxy\n-----END CERTIFICATE-----\n",
            proxy_password: PROXY_PASSWORD,
            names: {
              [PROXY_APPROVE_NAME]: {
                value: placeholder,
                slots: { value: placeholder },
                hosts: ["dispatch.example"],
              },
            },
          },
        });
      }
      const token = fixtureSecret("broker");
      trades.push({ form, thumbprint: await thumbprintOf(jwk), token });
      return Response.json({
        access_token: token,
        issued_token_type: "urn:ietf:params:oauth:token-type:access_token",
        token_type: "DPoP",
        expires_in: 600,
        scope,
      });
    },
  });
  servers.push(server);
  return { url: `http://127.0.0.1:${server.port}`, trades };
}

test("a sign-in whose token holds approve has no approve route and trades no placeholder", async () => {
  const broker = placeholderBroker({ scope: `person ${SCOPE_APPROVE}` });
  const dispatch = stubDispatch();
  const issuer = await issuerFor();
  const record = await signedIn(PERSON, { client_id: CLIENT_ID });
  const { env } = await signedInPod(broker.url, dispatch.url, issuer.url, [record]);
  const resolution = await dispatchSettings(env, await noFile(env), {});
  if (!resolution.enabled) throw new Error(`Dispatch is off: ${resolution.error}`);

  expect(await resolution.credential.approveRoute?.()).toBeUndefined();
  expect(broker.trades.map(({ form }) => form.get(FORM_REQUESTED_TOKEN_TYPE))).toEqual([null]);
});

test("a review and an ask's answer by a sign-in holding approve reach Dispatch with the session's own DPoP headers", async () => {
  const reviewPath = "/api/v2/artifacts/artifact-1/reviews";
  const answerPath = "/api/v2/asks/ask-1/state";
  const asked: { method: string; pathname: string; authorization: string | null; proof: string }[] =
    [];
  const dispatch = Bun.serve({
    port: 0,
    hostname: "127.0.0.1",
    fetch: keyedLayer((request: Request) => {
      const { pathname } = new URL(request.url);
      const { method, headers } = request;
      asked.push({
        method,
        pathname,
        authorization: headers.get("Authorization"),
        proof: headers.get("DPoP") ?? "",
      });
      const answer = leastAnswerFor(method, pathname);
      return answer === undefined
        ? new Response(null, { status: 404 })
        : Response.json(answer.body, { status: answer.status });
    }),
  });
  servers.push(dispatch);
  const broker = placeholderBroker({ scope: `${SCOPE_APPROVE} person` });
  const issuer = await issuerFor();
  const record = await signedIn(PERSON, { client_id: CLIENT_ID });
  const { env } = await signedInPod(broker.url, dispatch.url.origin, issuer.url, [record]);
  const client = await dispatchOf(env, "ses_01a9");

  await client.reviewArtifact("artifact-1", 3, { state: "approved" });
  await client.sendRoute(
    "PUT",
    answerPath,
    JSON.stringify({ state: "answered", selected: ["Yes"], expected_edited_at: null })
  );

  expect(broker.trades.map(({ form }) => form.get(FORM_REQUESTED_TOKEN_TYPE))).toEqual([null]);
  expect(broker.trades[0]?.form.get("session")).toBe("ses_01a9");
  expect(asked.map(({ method, pathname }) => [method, pathname])).toEqual([
    ["POST", reviewPath],
    ["PUT", answerPath],
  ]);
  for (const { authorization, method, pathname, proof } of asked) {
    expect(authorization).toBe(`DPoP ${broker.trades[0]?.token}`);
    const [header, payload] = proof.split(".");
    const { jwk } = JSON.parse(Buffer.from(header ?? "", "base64url").toString("utf8"));
    expect(await thumbprintOf(jwk)).toBe(record.thumbprint);
    const claims = JSON.parse(Buffer.from(payload ?? "", "base64url").toString("utf8"));
    expect(claims).toMatchObject({ htm: method, htu: dispatch.url.origin + pathname });
  }
});

test("a sign-in whose token lacks approve trades the placeholder", async () => {
  const broker = placeholderBroker({ scope: `person ${SCOPE_APPROVE}-other` });
  const dispatch = stubDispatch();
  const issuer = await issuerFor();
  const record = await signedIn(PERSON, { client_id: CLIENT_ID });
  const { env } = await signedInPod(broker.url, dispatch.url, issuer.url, [record]);
  const resolution = await dispatchSettings(env, await noFile(env), {});
  if (!resolution.enabled) throw new Error(`Dispatch is off: ${resolution.error}`);

  const route = await resolution.credential.approveRoute?.();
  expect(route?.placeholder.startsWith(PLACEHOLDER_PREFIX)).toBe(true);
  expect(route?.proxyPassword).toBe(PROXY_PASSWORD);
  expect(route?.proxyUrl).toBe("http://proxy.example:3128");
  expect(route?.hosts).toEqual(["dispatch.example"]);
  expect(
    broker.trades.map((trade) => [
      trade.form.get(FORM_REQUESTED_TOKEN_TYPE),
      trade.form.get("subject_token_type"),
      trade.form.get("session"),
      trade.thumbprint,
    ])
  ).toEqual([
    [null, SUBJECT_TOKEN_TYPE_PERSON, signInSessionName(record), record.thumbprint],
    [
      TOKEN_TYPE_PROXY_PLACEHOLDER,
      SUBJECT_TOKEN_TYPE_PERSON,
      signInSessionName(record),
      record.thumbprint,
    ],
  ]);
  expect(dispatch.asked).toHaveLength(0);
});

test("against a broker that refuses the placeholder, a review fails, names agent-secrets login --approve, and sends Dispatch nothing", async () => {
  const broker = placeholderBroker({ refusePlaceholder: true });
  const dispatch = stubDispatch();
  const issuer = await issuerFor();
  const record = await signedIn(PERSON, { client_id: CLIENT_ID });
  const { env } = await signedInPod(broker.url, dispatch.url, issuer.url, [record]);
  const client = await dispatchOf(env);

  const refusal = await refusalOf(client.reviewArtifact("artifact-1", 3, { state: "approved" }));
  expect(refusal).toContain("agent-secrets login --approve");
  expect(refusal).toContain("No review was sent");
  expect(refusal).toContain("confirmed in Dispatch sends reviews straight to Dispatch");
  expect(broker.trades.map(({ form }) => form.get(FORM_REQUESTED_TOKEN_TYPE))).toEqual([
    null,
    TOKEN_TYPE_PROXY_PLACEHOLDER,
  ]);
  expect(dispatch.asked).toHaveLength(0);
});

test("with nobody signed in there is no approve route, and nothing is traded for one", async () => {
  const broker = placeholderBroker();
  const dispatch = stubDispatch();
  const env = {
    ...podEnvironment(broker.url, dispatch.url),
    AGENT_SECRETS_SESSION: MACHINE_SESSION,
  };
  const resolution = await dispatchSettings(env, await noFile(env), {});
  if (!resolution.enabled) throw new Error(`Dispatch is off: ${resolution.error}`);
  expect(await resolution.credential.approveRoute?.()).toBeUndefined();
  expect(
    broker.trades.filter((trade) => trade.form.get(FORM_REQUESTED_TOKEN_TYPE) !== null)
  ).toHaveLength(0);
});
