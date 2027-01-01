import { afterEach, expect, test } from "bun:test";

import { ruleOf } from "./answer-rules";
import { shellScenario } from "./scenarios/shell";
import { type Fake, startFake } from "./server";

const started: Fake[] = [];

afterEach(async () => {
  await Promise.all(started.splice(0).map((fake) => fake.stop()));
});

function fake(): Fake {
  const scenario = shellScenario();
  const running = startFake({
    endpoints: scenario.endpoints,
    log: () => {},
    world: scenario.world,
  });
  started.push(running);
  return running;
}

const LEASE_ASK = "019a2c01-0000-7000-8000-000000000101";
const REPLY_PATH = "/api/v1/issues/CORE-12/comments";

function reply(running: Fake, body: unknown, path = REPLY_PATH): Promise<Response> {
  return fetch(`${running.url}${path}`, {
    body: JSON.stringify(body),
    headers: { "content-type": "application/json", origin: running.url },
    method: "POST",
  });
}

function rule(running: Fake, given: unknown): Promise<Response> {
  return fetch(`${running.url}/__fake/answer`, {
    body: JSON.stringify(given),
    headers: { "content-type": "application/json" },
    method: "POST",
  });
}

async function report(running: Fake): Promise<{ checked: number; offContract: string[] }> {
  return (await (await fetch(`${running.url}/__fake/report`)).json()) as {
    checked: number;
    offContract: string[];
  };
}

test("a rule needs a known method, a path, and a delay or a refusal within bounds", () => {
  expect(ruleOf({ delay_ms: 10, method: "POST", path: "/api/v1/x" })).toEqual({
    delay_ms: 10,
    method: "POST",
    path: "/api/v1/x",
    refuse: null,
  });
  expect(ruleOf({ method: "POST", path: "/api/v1/x" })).toBe(
    "a rule needs delay_ms, refuse or both"
  );
  expect(ruleOf({ delay_ms: 10, method: "FETCH", path: "/x" })).toStartWith(
    "method must be one of"
  );
  expect(ruleOf({ delay_ms: 10, method: "GET", path: "x" })).toBe("path must start with /");
  expect(ruleOf({ delay_ms: -1, method: "GET", path: "/x" })).toStartWith("delay_ms must be");
  expect(ruleOf({ delay_ms: 120_001, method: "GET", path: "/x" })).toStartWith("delay_ms must be");
  expect(ruleOf({ delay: 10, method: "GET", path: "/x" })).toBe("unknown field: delay");
  expect(ruleOf({ method: "GET", path: "/x", refuse: { code: "X", error: "", status: 302 } })).toBe(
    "refuse.status must be a whole number from 400 to 599"
  );
  expect(ruleOf({ method: "GET", path: "/x", refuse: { error: "", status: 409 } })).toBe(
    "refuse.code must be a nonempty string"
  );
});

test("the control refuses a malformed rule with 400 and keeps no rule", async () => {
  const running = fake();

  const refused = await rule(running, { method: "POST", path: REPLY_PATH });

  expect(refused.status).toBe(400);
  expect(await refused.json()).toEqual({
    code: "FAKE_RULE_INPUT",
    error: "a rule needs delay_ms, refuse or both",
  });
  expect(await (await fetch(`${running.url}/__fake/answer`)).json()).toEqual({ rules: [] });
});

test("a delayed request waits its delay, and a request no rule takes does not wait", async () => {
  const running = fake();
  expect(
    (await rule(running, { delay_ms: 600, method: "POST", path: "/api/v1/issues/{key}/comments" }))
      .status
  ).toBe(201);

  const began = performance.now();
  const delayed = await reply(running, { ask_id: LEASE_ASK, body: "after a wait" });
  const waited = performance.now() - began;
  const control = performance.now();
  const read = await fetch(`${running.url}/api/v1/asks/${LEASE_ASK}`);
  const undelayed = performance.now() - control;

  expect(delayed.status).toBe(201);
  expect(waited).toBeGreaterThanOrEqual(590);
  expect(read.status).toBe(200);
  expect(undelayed).toBeLessThan(300);
});

test("a refused reply gets Dispatch's refusal form, checked against the contract, and is not kept", async () => {
  const running = fake();
  const refusal = { code: "CONFLICT", error: "the ask was withdrawn", status: 409 };
  await rule(running, { method: "POST", path: "/api/v1/issues/{key}/comments", refuse: refusal });

  const refused = await reply(running, { ask_id: LEASE_ASK, body: "refused words" });

  expect(refused.status).toBe(409);
  expect(refused.headers.get("content-type")).toBe("application/json");
  expect(await refused.json()).toEqual({ code: "CONFLICT", error: "the ask was withdrawn" });
  expect(await report(running)).toMatchObject({ checked: 1, offContract: [] });
  const thread = (await (await fetch(`${running.url}/api/v1/asks/${LEASE_ASK}`)).json()) as {
    replies: { body: string }[];
  };
  expect(thread.replies.map((given) => given.body)).not.toContain("refused words");
});

test("a refusal under /api/v2 is a problem, as Dispatch writes it", async () => {
  const running = fake();
  await rule(running, {
    method: "GET",
    path: "/api/v2/me/inbox",
    refuse: { code: "OVERLOADED", error: "try again", status: 503 },
  });

  const refused = await fetch(`${running.url}/api/v2/me/inbox`);

  expect(refused.status).toBe(503);
  expect(refused.headers.get("content-type")).toBe("application/problem+json");
  expect(await refused.json()).toEqual({
    code: "OVERLOADED",
    detail: "try again",
    error: "try again",
    status: 503,
    title: "Service Unavailable",
    type: "https://cybermonklabs.github.io/legion/dispatch/reference/problems/#overloaded",
  });
});

test("a rule takes only its method and path shape; a new rule for the same shape replaces it, and DELETE removes all", async () => {
  const running = fake();
  const refuse = (status: number) => ({ code: "REFUSED", error: "no", status });
  await rule(running, {
    method: "POST",
    path: "/api/v1/issues/{key}/comments",
    refuse: refuse(409),
  });
  await rule(running, {
    method: "POST",
    path: "/api/v1/issues/{key}/comments",
    refuse: refuse(422),
  });

  expect((await reply(running, { ask_id: LEASE_ASK, body: "x" })).status).toBe(422);
  expect((await fetch(`${running.url}/api/v1/asks/${LEASE_ASK}`)).status).toBe(200);
  const listed = (await (await fetch(`${running.url}/__fake/answer`)).json()) as {
    rules: unknown[];
  };
  expect(listed.rules).toHaveLength(1);

  await fetch(`${running.url}/__fake/answer`, { method: "DELETE" });

  expect((await reply(running, { ask_id: LEASE_ASK, body: "x" })).status).toBe(201);
});

test("a rule does not pass a write the Origin check refuses", async () => {
  const running = fake();
  await rule(running, { delay_ms: 5_000, method: "POST", path: "/api/v1/issues/{key}/comments" });

  const began = performance.now();
  const foreign = await fetch(`${running.url}${REPLY_PATH}`, {
    body: JSON.stringify({ ask_id: LEASE_ASK, body: "x" }),
    headers: { "content-type": "application/json", origin: "http://evil.test" },
    method: "POST",
  });

  expect(foreign.status).toBe(403);
  expect(performance.now() - began).toBeLessThan(1_000);
});

test("a reply on an ask is kept: the answer holds the contract, and the ask and its Inbox row show it", async () => {
  const running = fake();

  const posted = await reply(running, { ask_id: LEASE_ASK, body: "Ship it after lunch." });

  expect(posted.status).toBe(201);
  const comment = (await posted.json()) as { id: string; body: string; ask_id: string };
  expect(comment).toMatchObject({ ask_id: LEASE_ASK, body: "Ship it after lunch." });
  expect(await report(running)).toMatchObject({ checked: 1, offContract: [] });
  const thread = (await (await fetch(`${running.url}/api/v1/asks/${LEASE_ASK}`)).json()) as {
    replies: { id: string; body: string }[];
  };
  expect(thread.replies.at(-1)).toMatchObject({ body: "Ship it after lunch.", id: comment.id });
  const rows = (await (await fetch(`${running.url}/api/v1/me/replies?state=inbox`)).json()) as {
    rows: { thread_id: string; read_through: string; unread_count: number }[];
  };
  const row = rows.rows.find((held) => held.thread_id === LEASE_ASK);
  expect(row).toMatchObject({
    read_through: (comment as unknown as { created_at: string }).created_at,
    unread_count: 0,
  });
});

test("a reply the fake cannot place is unanswered, not invented", async () => {
  const running = fake();

  const wrongIssue = await reply(
    running,
    { ask_id: LEASE_ASK, body: "x" },
    "/api/v1/issues/INFRA-7/comments"
  );
  const extraField = await reply(running, { ask_id: LEASE_ASK, body: "x", reply_to: "c1" });
  const empty = await reply(running, { ask_id: LEASE_ASK, body: "  " });

  expect([wrongIssue.status, extraField.status, empty.status]).toEqual([501, 501, 501]);
  expect(running.unanswered).toEqual([
    `POST /api/v1/issues/INFRA-7/comments: no ask ${LEASE_ASK} on INFRA-7 in this world`,
    "POST /api/v1/issues/CORE-12/comments: unmodelled comment field: reply_to",
    "POST /api/v1/issues/CORE-12/comments: expected a body with text",
  ]);
});
