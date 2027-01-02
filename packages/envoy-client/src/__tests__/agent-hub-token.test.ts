import { expect, test } from "bun:test";
import { createHash } from "node:crypto";
import { newDpopKey } from "@legion/cipher-client/dpop";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { until } from "@legion/test-fixtures/wait";
import { type FakeDispatchCall, fakeDispatchFetch } from "../../test/fake-dispatch";
import { agentHubTokens, type HubTokenRefusedError } from "../agent-hub-token";
import { bearerCredential } from "../bearer";

const SESSION = "ses_outside";
const AGENT_TOKEN = fixtureSecret("dsp");
const URL_OF_ROUTE = `https://dispatch.example.com/api/v2/agents/${SESSION}/envoy-tokens`;
const START = 1_800_000_000_000;
const KEY = await newDpopKey();

const refusal = (status: number, code: string, headers: Record<string, string> = {}) =>
  Response.json({ code, error: "the server's own words" }, { status, headers });
const token = (more: Record<string, unknown> = {}) =>
  Response.json(
    {
      access_token: fixtureSecret("hub"),
      token_type: "DPoP",
      expires_in: 900,
      envoy_path: "native",
      ...more,
    },
    { status: 201 }
  );

function rig(...answers: readonly (Response | Error)[]) {
  const left = [...answers];
  let now = START;
  const said: string[] = [];
  const waits: number[] = [];
  const inits: (RequestInit | undefined)[] = [];
  let mayGoOn = Promise.resolve();
  const refused: HubTokenRefusedError[] = [];
  const life = new AbortController();
  const { calls, fetchImpl } = fakeDispatchFetch({
    handler: () => {
      const answer = left.shift();
      if (answer === undefined) life.abort(new Error("one request too many"));
      if (answer === undefined || answer instanceof Error) throw answer;
      return answer;
    },
  });
  const tokens = agentHubTokens({
    dispatchUrl: "https://dispatch.example.com/",
    agentToken: bearerCredential(AGENT_TOKEN).secret(),
    session: SESSION,
    key: KEY,
    life: life.signal,
    say: (text) => said.push(text),
    refused: (error) => refused.push(error),
    fetchImpl: Object.assign(
      (input: Parameters<typeof fetch>[0], init?: RequestInit) => {
        inits.push(init);
        return fetchImpl(input, init);
      },
      { preconnect: fetchImpl.preconnect }
    ),
    now: () => now,
    wait: async (ms) => {
      waits.push(ms);
      await mayGoOn;
    },
  });
  return {
    calls,
    inits,
    holdWaits: () => {
      const { promise, resolve } = Promise.withResolvers<void>();
      mayGoOn = promise;
      return resolve;
    },
    life,
    refused,
    said,
    tokens,
    waits,
    pass: (ms: number) => {
      now += ms;
    },
  };
}

function claimsOf({ headers }: FakeDispatchCall): Record<string, unknown> {
  const [, claims = ""] = (headers.get("DPoP") ?? "").split(".");
  return JSON.parse(Buffer.from(claims, "base64url").toString("utf8"));
}

test("a request names the session, and proves the key and the agent token with a new proof each time", async () => {
  const r = rig(refusal(503, "TRY_AGAIN"), token());
  const { session, token: taken } = await r.tokens.trade();
  expect(r.calls.map(({ method, url }) => `${method} ${url}`)).toEqual([
    `POST ${URL_OF_ROUTE}`,
    `POST ${URL_OF_ROUTE}`,
  ]);
  const ath = createHash("sha256").update(AGENT_TOKEN).digest("base64url");
  const [first, second] = r.calls.map(claimsOf);
  for (const claims of [first, second])
    expect(claims).toMatchObject({ htm: "POST", htu: URL_OF_ROUTE, ath });
  expect(first?.["jti"]).not.toBe(second?.["jti"]);
  for (const init of r.inits) expect(init).toMatchObject({ keepalive: false, redirect: "manual" });
  for (const { body, headers } of r.calls) {
    expect(headers.get("Authorization")).toBe(`Bearer ${AGENT_TOKEN}`);
    expect(body).toBe("");
  }
  const [header = ""] = (r.calls[1]?.headers.get("DPoP") ?? "").split(".");
  expect(JSON.parse(Buffer.from(header, "base64url").toString("utf8"))).toMatchObject({
    alg: "ES256",
    jwk: KEY.publicJwk,
    typ: "dpop+jwt",
  });
  expect(session).toBe(SESSION);
  expect(taken).toMatchObject({
    path: "native",
    pathProblem: "",
    expiresAt: new Date(START + 900_000),
  });
});

test("one token serves until half its life is over, and callers at once share one request", async () => {
  const r = rig(token(), token());
  const [one, other] = await Promise.all([r.tokens.trade(), r.tokens.trade()]);
  expect(other).toBe(one);
  r.pass(449_000);
  expect(await r.tokens.trade()).toBe(one);
  r.pass(1_000);
  const next = await r.tokens.trade();
  expect(next.token.accessToken).not.toBe(one.token.accessToken);
  expect(r.calls).toHaveLength(2);
  expect(r.tokens.held(SESSION)).toBe(next);
  expect(r.tokens.held("ses_other")).toBeUndefined();
  r.tokens.drop(one);
  expect(r.tokens.held(SESSION)).toBe(next);
  r.pass(900_000);
  expect(r.tokens.held(SESSION)).toBeUndefined();
});

test("while Dispatch is silent, the token in hand serves until its end", async () => {
  const r = rig(token(), new Error("no route"), token());
  const first = await r.tokens.trade();
  r.pass(460_000);
  const goOn = r.holdWaits();
  const giveUp = new AbortController();
  const early = r.tokens.trade(giveUp.signal);
  await until("the request without an answer", () => r.waits.length === 1);
  expect(await r.tokens.trade()).toBe(first);
  giveUp.abort(new Error("enough"));
  expect(await early).toBe(first);

  r.pass(440_000);
  const late = r.tokens.trade();
  goOn();
  const second = await late;
  expect(second).not.toBe(first);
  expect(await r.tokens.trade()).toBe(second);
  expect(r.calls).toHaveLength(3);
});

test("a token that names another list of projects says so to the connection", async () => {
  const problem = { envoy_path_problem: "another_list", envoy_list_differs: "projects new_part" };
  const r = rig(token({ ...problem, envoy_path_place: 4 }));
  expect((await r.tokens.trade()).token).toMatchObject({
    listDiffers: "projects",
    pathPlace: 4,
    pathProblem: "another_list",
  });
});

test.each([
  [401, "UNAUTHORIZED", "does not know this agent token"],
  [401, "TOKEN_EXPIRED", "has expired"],
  [401, "TOKEN_REVOKED", "was revoked"],
  [403, "AGENT_TOKEN_ENDED", "has ended"],
  [403, "AGENT_TOKEN_REQUIRED", "only to a person's agent token"],
  [403, "READ_ONLY_TOKEN", "may only read"],
  [403, "MEMBERSHIP_HELD", "on hold"],
  [403, "ACTOR_SESSION_MISMATCH", "Start a new session"],
  [400, "PROJECTS_REQUIRED", "lists its projects"],
  [400, "INVALID_INPUT", "Start a new session"],
  [400, "SESSION_TOKEN_INVALID", "Start a new session"],
  [409, "SESSION_TAKEN", "when its last token has ended"],
  [409, "NATIVE_PATH_REQUIRED", "some hours later"],
  [404, "FEATURE_OFF", "no Envoy for agents outside"],
  [404, "NO_ROUTE", "no token for Envoy yet"],
  [405, "", "no token for Envoy yet"],
  [418, "A_NEW_ONE", "HTTP 418: the server's own words"],
])("%d %s ends the work at once, in words for the person", async (status, code, words) => {
  const r = rig(refusal(status, code));
  const failure = await r.tokens.trade().catch((error: unknown) => error);
  expect(r.refused).toEqual([failure as HubTokenRefusedError]);
  expect(r.refused[0]?.message).toContain(words);
  expect(r.refused[0]?.message).toContain(code);
  expect(await r.tokens.trade().catch((error: unknown) => error)).toBe(failure);
  expect(r.calls).toHaveLength(1);
  expect(r.waits).toEqual([]);
});

test.each([
  ["SESSION_PROOF_INVALID", 400, "the clock of this machine is right, and that DISPATCH_URL", []],
  ["PROJECT_NOT_VISIBLE", 403, "can no longer see", [1_000]],
])("%s is asked again once, and then ends the work", async (code, status, words, waits) => {
  const passes = rig(refusal(status, code), token());
  await passes.tokens.trade();
  expect(passes.refused).toEqual([]);
  const r = rig(refusal(status, code), refusal(status, code));
  await expect(r.tokens.trade()).rejects.toThrow(words);
  expect(r.calls).toHaveLength(2);
  expect(r.waits).toEqual(waits);
});

test("what can pass is asked again, later each time or when Dispatch says, and is told once", async () => {
  const r = rig(
    refusal(503, "ISSUER_UNAVAILABLE"),
    new Response("<html>", { status: 502 }),
    new TypeError("fetch failed"),
    refusal(429, "RATE_LIMITED", { "Retry-After": "7" }),
    refusal(408, ""),
    token()
  );
  await r.tokens.trade();
  expect(r.waits).toEqual([1_000, 2_000, 4_000, 7_000, 16_000]);
  expect(r.said).toEqual([
    "Dispatch gives no token for Envoy now (HTTP 503 ISSUER_UNAVAILABLE). This command asks again by itself.",
    "Dispatch gives tokens for Envoy again.",
  ]);
  expect(r.refused).toEqual([]);
});

test.each([
  ["a sign-in page", new Response(null, { status: 302, headers: { Location: "/login" } }), "302"],
  ["a page of something else", new Response("<html>"), "HTTP 200"],
  ["a token of another form", Response.json({ access_token: 1 }, { status: 201 }), "cannot read"],
])("%s in the place of an answer ends the work", async (_, answer, words) => {
  const r = rig(answer);
  await expect(r.tokens.trade()).rejects.toThrow(words);
  expect(r.calls).toHaveLength(1);
});

test("a caller that gives up leaves the request to the others, and the end of the work ends it", async () => {
  const gate = Promise.withResolvers<Response>();
  const life = new AbortController();
  const tokens = agentHubTokens({
    dispatchUrl: "https://dispatch.example.com",
    agentToken: AGENT_TOKEN,
    session: SESSION,
    key: KEY,
    life: life.signal,
    say: () => {},
    refused: () => {},
    fetchImpl: (async (_url: string, { signal }: RequestInit) => {
      const aborted = Promise.withResolvers<never>();
      signal?.addEventListener("abort", () => aborted.reject(signal.reason), { once: true });
      return await Promise.race([gate.promise, aborted.promise]);
    }) as unknown as typeof fetch,
  });
  const hasty = new AbortController();
  const given = tokens.trade(hasty.signal).catch((error: Error) => error.message);
  const waiting = tokens.trade().catch((error: Error) => error.message);
  hasty.abort(new Error("no time"));
  expect(await given).toBe("no time");
  life.abort(new Error("the end"));
  expect(await waiting).toBe("the end");
});

test("no word of a refusal shows the agent token or a token for Envoy", async () => {
  const given = fixtureSecret("hub");
  const error = `no ${AGENT_TOKEN} and no ${given}`;
  const r = rig(
    token({ access_token: given }),
    Response.json({ code: "A_NEW_ONE", error }, { status: 400 })
  );
  await r.tokens.trade();
  r.pass(450_000);
  const failure = await r.tokens.trade().catch((error: Error) => error.message);
  expect(failure).toContain("HTTP 400");
  expect(failure).not.toContain(AGENT_TOKEN);
  expect(failure).not.toContain(given);
});
