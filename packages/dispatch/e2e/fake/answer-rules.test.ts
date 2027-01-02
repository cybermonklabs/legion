import { afterEach, expect, test } from "bun:test";
import { connect } from "node:net";
import { JSON_REQUEST_MAX_BYTES } from "@legion/contracts/dispatch-api-constants";

import { ruleOf } from "./answer-rules";
import { answers, type Endpoint } from "./endpoint";
import { mediaTypeKey, mountedRoute, OWN_BODY_LIMITS, V1_UNKEYED_WRITES } from "./request-keys";
import type { Scenario } from "./scenarios/scenario";
import { shellScenario } from "./scenarios/shell";
import { type Fake, type FakeOptions, startFake } from "./server";

const started: Fake[] = [];

afterEach(async () => {
  await Promise.all(started.splice(0).map((fake) => fake.stop()));
});

function fake(
  scenario = shellScenario(),
  more: Pick<FakeOptions, "idleTimeout" | "log" | "sleep"> = {}
): Fake {
  const running = startFake({
    endpoints: scenario.endpoints,
    log: () => {},
    ...more,
    world: scenario.world,
  });
  started.push(running);
  return running;
}

const LEASE_ASK = "019a2c01-0000-7000-8000-000000000101";
const REPLY_PATH = "/api/v1/issues/CORE-12/comments";

function reply(running: Fake, body: unknown, path = REPLY_PATH, key?: string): Promise<Response> {
  return fetch(`${running.url}${path}`, {
    body: JSON.stringify(body),
    headers: {
      "content-type": "application/json",
      origin: running.url,
      ...(key === undefined ? {} : { "idempotency-key": key }),
    },
    method: "POST",
  });
}

function holding(): {
  entered: Promise<number>;
  release: () => void;
  sleep: (ms: number) => Promise<void>;
} {
  const entered = Promise.withResolvers<number>();
  const released = Promise.withResolvers<void>();
  return {
    entered: entered.promise,
    release: () => released.resolve(),
    sleep: (ms) => {
      entered.resolve(ms);
      return released.promise;
    },
  };
}

function noting(): { slept: number[]; sleep: (ms: number) => Promise<void> } {
  const slept: number[] = [];
  return {
    sleep: (ms) => {
      slept.push(ms);
      return Promise.resolve();
    },
    slept,
  };
}

function pending(held: Promise<Response>): () => boolean {
  let settled = false;
  const markSettled = () => {
    settled = true;
  };
  void held.then(markSettled, markSettled);
  return () => !settled;
}

function rule(running: Fake, given: unknown): Promise<Response> {
  return fetch(`${running.url}/__fake/answer`, {
    body: JSON.stringify(given),
    headers: { "content-type": "application/json" },
    method: "POST",
  });
}

async function read<Body>(running: Fake, path: string): Promise<Body> {
  return (await (await fetch(`${running.url}${path}`)).json()) as Body;
}

function report(
  running: Fake
): Promise<{ checked: number; hidden: string[]; offContract: string[]; unanswered: string[] }> {
  return read(running, "/__fake/report");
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
  expect(ruleOf({ delay_ms: 120_000, method: "GET", path: "/x" })).toMatchObject({
    delay_ms: 120_000,
  });
  expect(ruleOf({ delay_ms: 10, method: "GET", path: "/x?shape=counts" })).toStartWith(
    "path must be"
  );
  expect(
    ruleOf({
      delay_ms: null,
      method: "GET",
      path: "/x",
      refuse: { code: "CONFLICT", error: "", status: 409 },
    })
  ).toStartWith("delay_ms must be");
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
  expect(await read(running, "/__fake/answer")).toEqual({ rules: [] });
});

test("only JSON POSTs add rules, and invalid requests preserve existing rules", async () => {
  const running = fake();
  const address = `${running.url}/__fake/answer`;
  const body = JSON.stringify({ delay_ms: 50, method: "POST", path: REPLY_PATH });
  const post = (text: string, contentType: string) =>
    fetch(address, { body: text, headers: { "content-type": contentType }, method: "POST" });

  const refused = await post(body, "text/plain");
  expect(refused.status).toBe(415);
  expect(await refused.json()).toMatchObject({ code: "FAKE_RULE_INPUT" });
  expect(await read(running, "/__fake/answer")).toEqual({ rules: [] });
  expect((await post(body, "application/json; charset=utf-8")).status).toBe(201);
  for (const text of ["{", "[]", "null"]) {
    expect((await post(text, "application/json")).status).toBe(400);
  }
  const head = await fetch(address, { method: "HEAD" });
  expect(head.status).toBe(405);
  expect(head.headers.get("allow")).toBe("GET, POST, DELETE");
  expect(await read(running, "/__fake/answer")).toEqual({
    rules: [{ delay_ms: 50, method: "POST", path: REPLY_PATH, refuse: null }],
  });
});

test("a delayed request is held for its rule's delay, and a request no rule takes is answered meanwhile", async () => {
  const hold = holding();
  const running = fake(shellScenario(), { sleep: hold.sleep });
  expect(
    (await rule(running, { delay_ms: 600, method: "POST", path: "/api/v1/issues/{key}/comments" }))
      .status
  ).toBe(201);

  const delayed = reply(running, { ask_id: LEASE_ASK, body: "after a wait" });
  const stillHeld = pending(delayed);
  expect(await hold.entered).toBe(600);
  const read = await fetch(`${running.url}/api/v1/asks/${LEASE_ASK}`);
  const heldDuringRead = stillHeld();
  hold.release();

  expect(read.status).toBe(200);
  expect(heldDuringRead).toBe(true);
  expect((await delayed).status).toBe(201);
});

test("a reply held by a delay and then refused holds no other request", async () => {
  const hold = holding();
  const running = fake(shellScenario(), { sleep: hold.sleep });
  const refuse = { code: "CONFLICT", error: "the ask was withdrawn", status: 409 };
  await rule(running, {
    delay_ms: 800,
    method: "POST",
    path: "/api/v1/issues/{key}/comments",
    refuse,
  });

  const held = reply(running, { ask_id: LEASE_ASK, body: "Held, then refused." });
  const stillHeld = pending(held);
  expect(await hold.entered).toBe(800);
  const read = await fetch(`${running.url}/api/v1/asks/${LEASE_ASK}`);
  const heldDuringRead = stillHeld();
  hold.release();
  const refused = await held;

  expect(read.status).toBe(200);
  expect(heldDuringRead).toBe(true);
  expect(refused.status).toBe(409);
  expect(await refused.json()).toEqual({ code: refuse.code, error: refuse.error });
});

// SLOW(>=2s): The hold must outlast Bun's four-second idle timer.
test("a long-held request keeps its refusal while later requests use changed rules", async () => {
  const path = `/api/v1/asks/${LEASE_ASK}`;
  const entered = Promise.withResolvers<void>();
  const delayMs = 4_250;
  const running = fake(shellScenario(), {
    idleTimeout: 1,
    log: (line) => {
      if (line.startsWith(`fake: delaying GET ${path} `)) entered.resolve();
    },
  });
  const url = `${running.url}${path}`;
  const refuse = { code: "CONFLICT", error: "after a long wait", status: 409 };
  const install = await rule(running, { delay_ms: delayMs, method: "GET", path, refuse });
  expect(install.status).toBe(201);

  const began = performance.now();
  const held = fetch(url, { keepalive: false });
  const stillHeld = pending(held);
  await Promise.race([
    entered.promise,
    held.then(() => {
      throw new Error("request answered before entering the delay");
    }),
  ]);
  try {
    await rule(running, { method: "GET", path, refuse: { ...refuse, status: 422 } });
    expect(stillHeld()).toBe(true);
    expect((await fetch(url)).status).toBe(422);
    expect(stillHeld()).toBe(true);
    await fetch(`${running.url}/__fake/answer`, { method: "DELETE" });
    expect((await fetch(url)).status).toBe(200);
  } finally {
    const response = await held;
    expect(response.status).toBe(409);
    expect(await response.json()).toEqual({ code: refuse.code, error: refuse.error });
    expect(performance.now() - began).toBeGreaterThanOrEqual(delayMs - 10);
  }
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
  const thread = await read<{ replies: { body: string }[] }>(running, `/api/v1/asks/${LEASE_ASK}`);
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

test("internal refusals have problem bodies and count against the internal contract", async () => {
  const running = fake();
  const path = "/api/%69nternal/issues/CORE-12/workflow";
  const refuse = { code: "EXAMPLE", error: "try again", status: 400 };
  expect((await rule(running, { method: "GET", path, refuse })).status).toBe(201);
  const response = await fetch(`${running.url}${path}`);
  expect(response.status).toBe(400);
  expect(response.headers.get("content-type")).toBe("application/problem+json");
  expect(await response.json()).toMatchObject({
    code: "EXAMPLE",
    detail: "try again",
    status: 400,
  });
  expect(await report(running)).toMatchObject({ checked: 1, offContract: [] });

  const draft = "/api/internal/unmodelled-answer-rule-test";
  expect((await rule(running, { method: "GET", path: draft, refuse })).status).toBe(201);
  expect((await fetch(`${running.url}${draft}`)).status).toBe(400);
  const checked = await report(running);
  expect(checked.checked).toBe(2);
  expect(checked.offContract).toEqual([expect.stringContaining(`GET ${draft} 400`)]);
});

test("GET and HEAD take separate rules on the same endpoint", async () => {
  const running = fake();
  const path = `/api/v1/asks/${LEASE_ASK}`;
  const url = `${running.url}${path}`;
  const refuse = { code: "CONFLICT", error: "get only", status: 409 };
  await rule(running, { method: "GET", path, refuse });
  await rule(running, { delay_ms: 1, method: "HEAD", path });

  const head = await fetch(url, { method: "HEAD" });
  expect(head.status).toBe(200);
  expect(await head.text()).toBe("");
  expect((await fetch(url)).status).toBe(409);

  await rule(running, { method: "HEAD", path, refuse: { ...refuse, status: 422 } });
  const refused = await fetch(url, { method: "HEAD" });
  expect(refused.status).toBe(422);
  expect(refused.headers.get("content-type")).toBe("application/json");
  expect(await refused.text()).toBe("");
  expect((await fetch(url)).status).toBe(409);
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
  const listed = await read<{ rules: unknown[] }>(running, "/__fake/answer");
  expect(listed.rules).toHaveLength(1);

  await fetch(`${running.url}/__fake/answer`, { method: "DELETE" });

  expect((await reply(running, { ask_id: LEASE_ASK, body: "x" })).status).toBe(201);
});

test("escaped literals match the decoded path, and the newest matching rule wins", async () => {
  const running = fake();
  const pattern = "/api/v1/issues/{key}/comments";
  const encoded = "/api/v1/issues/CORE%2D12/comments";
  const body = { ask_id: LEASE_ASK, body: "x" };
  const refuse = { code: "REFUSED", error: "no", status: 409 };
  await rule(running, { method: "POST", path: pattern, refuse });
  await rule(running, { method: "POST", path: encoded, refuse: { ...refuse, status: 422 } });
  expect((await reply(running, body)).status).toBe(422);
  expect((await reply(running, body, `${encoded}?ignored=1`)).status).toBe(422);
  await rule(running, { method: "POST", path: pattern, refuse: { ...refuse, status: 404 } });
  expect((await reply(running, body)).status).toBe(404);
});

test("a rule does not pass a write the Origin check refuses", async () => {
  const { sleep, slept } = noting();
  const running = fake(shellScenario(), { sleep });
  await rule(running, { delay_ms: 5_000, method: "POST", path: "/api/v1/issues/{key}/comments" });

  const foreign = await fetch(`${running.url}${REPLY_PATH}`, {
    body: JSON.stringify({ ask_id: LEASE_ASK, body: "x" }),
    headers: { "content-type": "application/json", origin: "http://evil.test" },
    method: "POST",
  });

  expect(foreign.status).toBe(403);
  expect(slept).toEqual([]);
});

test("Host is checked before both answer rules and their control", async () => {
  const running = fake();
  const refuse = { code: "REFUSED", error: "no", status: 409 };
  await rule(running, { method: "POST", path: REPLY_PATH, refuse });
  const headers = { host: "localhost:1", origin: "http://other.test" };
  const rejected = await fetch(`${running.url}${REPLY_PATH}`, { headers, method: "POST" });
  expect(rejected.status).toBe(421);
  expect(await rejected.json()).toMatchObject({ code: "HOST_MISMATCH" });
  const clear = await fetch(`${running.url}/__fake/answer`, { headers, method: "DELETE" });
  expect(clear.status).toBe(421);
  expect((await reply(running, { ask_id: LEASE_ASK, body: "x" })).status).toBe(409);
});

test("a reply on an ask is kept: the answer holds the contract, and the ask and its Inbox row show it", async () => {
  const running = fake();
  type Counts = { counts: { needs_you: number; threads_unread: number } };
  const before = await read<Counts>(running, "/api/v2/me/inbox?shape=counts");

  const posted = await reply(running, { ask_id: LEASE_ASK, body: "Ship it **after** lunch." });

  expect(posted.status).toBe(201);
  const comment = (await posted.json()) as {
    id: string;
    body: string;
    ask_id: string;
    created_at: string;
  };
  expect(comment).toMatchObject({ ask_id: LEASE_ASK, body: "Ship it **after** lunch." });
  expect(comment).not.toHaveProperty("body_tree");
  expect(await report(running)).toMatchObject({ checked: 2, offContract: [] });
  const thread = await read<{ replies: { id: string; body: string }[] }>(
    running,
    `/api/v1/asks/${LEASE_ASK}`
  );
  expect(thread.replies.at(-1)).toMatchObject({ body: "Ship it **after** lunch.", id: comment.id });
  expect(thread.replies.at(-1)).not.toHaveProperty("body_tree");
  const rows = await read<{
    rows: { thread_id: string; read_through: string; unread_count: number }[];
  }>(running, "/api/v1/me/replies?state=inbox");
  const row = rows.rows.find((held) => held.thread_id === LEASE_ASK);
  expect(row).toMatchObject({ read_through: comment.created_at, unread_count: 0 });
  const after = await read<Counts>(running, "/api/v2/me/inbox?shape=counts");
  expect(before.counts.threads_unread).toBeGreaterThan(0);
  expect(after.counts).toMatchObject({
    needs_you: before.counts.needs_you - 1,
    threads_unread: before.counts.threads_unread - 1,
  });
});

test("the issue's comments read back a posted reply with its ask's other replies, in the contract's form", async () => {
  const running = fake();
  const path = "/api/v2/issues/CORE-12/comments";
  const before = await read<{ items: { body: string }[] }>(running, path);

  const posted = await reply(running, { ask_id: LEASE_ASK, body: "Listed **after** posting." });

  const { id } = (await posted.json()) as { id: string };
  const { items: listed } = await read<{ items: { body: string }[] }>(running, path);
  const thread = await read<{ replies: { body: string }[] }>(running, `/api/v1/asks/${LEASE_ASK}`);
  expect(before.items.map(({ body }) => body)).not.toContain("Listed **after** posting.");
  expect(listed.map(({ body }) => body)).toEqual(thread.replies.map(({ body }) => body));
  expect(listed.at(-1)).toMatchObject({ ask_id: LEASE_ASK, body: "Listed **after** posting.", id });
  expect(listed.at(-1)).not.toHaveProperty("body_tree");
  expect(await read(running, `${path}?limit=1&offset=${listed.length - 1}`)).toEqual({
    items: listed.slice(-1),
    limit: 1,
    offset: listed.length - 1,
    total: listed.length,
  });
  expect(await read(running, `${path}?artifact=some-document`)).toMatchObject({
    items: [],
    total: 0,
  });
  expect(await read(running, "/api/v2/issues/CORE-12/comment-threads?limit=20&person=in")).toEqual({
    items: [],
    limit: 20,
    offset: 0,
    total: 0,
  });
  expect(await report(running)).toMatchObject({ checked: 7, offContract: [], unanswered: [] });
});

test("a comment read by id answers a posted reply in the contract's form, and an ask's id is not found", async () => {
  const running = fake();
  const posted = await reply(running, { ask_id: LEASE_ASK, body: "Read **by id**." });
  const { id } = (await posted.json()) as { id: string };

  const { replies, ...shown } = await read<Record<string, unknown>>(
    running,
    `/api/v2/comments/${id}`
  );
  const seeded = await read<{ replies: { id: string }[] }>(running, `/api/v1/asks/${LEASE_ASK}`);
  const first = await read<{ id: string }>(running, `/api/v2/comments/${seeded.replies[0]?.id}`);
  const missing = await fetch(`${running.url}/api/v2/comments/${LEASE_ASK}`);

  expect(shown).toMatchObject({
    ask_id: LEASE_ASK,
    body: "Read **by id**.",
    id,
    issue_key: "CORE-12",
  });
  expect(shown).not.toHaveProperty("body_tree");
  expect(replies).toEqual([]);
  expect(first.id).toBe(seeded.replies[0]?.id ?? "");
  expect(missing.status).toBe(404);
  expect(await missing.json()).toMatchObject({
    code: "COMMENT_NOT_FOUND",
    error: `no comment has the id ${LEASE_ASK}`,
  });
  expect(await report(running)).toMatchObject({ checked: 5, offContract: [], unanswered: [] });
});

test("a repeat under the same key replays the first reply, and a changed body under it is refused", async () => {
  const running = fake();
  const body = { ask_id: LEASE_ASK, body: "Once only." };

  const first = await reply(running, body, REPLY_PATH, "reply-1");
  const again = await reply(running, body, REPLY_PATH, "reply-1");
  const changed = await reply(running, { ...body, body: "Twice?" }, REPLY_PATH, "reply-1");

  expect(first.status).toBe(201);
  expect(first.headers.get("idempotency-key")).toBe("reply-1");
  expect(first.headers.get("idempotency-replayed")).toBeNull();
  const comment = (await first.json()) as { id: string };
  expect(again.status).toBe(201);
  expect(again.headers.get("idempotency-key")).toBe("reply-1");
  expect(again.headers.get("idempotency-replayed")).toBe("?1");
  expect(await again.json()).toMatchObject({ id: comment.id });
  expect(changed.status).toBe(422);
  expect(changed.headers.get("idempotency-key")).toBe("reply-1");
  expect(await changed.json()).toEqual({
    code: "KEY_REUSED",
    error:
      'Idempotency-Key "reply-1" was already used for a different request; this request was not run: a changed request needs a new key',
  });
  expect(await report(running)).toMatchObject({ checked: 3, offContract: [] });
  const thread = await read<{ replies: { body: string }[] }>(running, `/api/v1/asks/${LEASE_ASK}`);
  expect(thread.replies.filter((given) => given.body === "Once only.")).toHaveLength(1);
  expect(thread.replies.map((given) => given.body)).not.toContain("Twice?");
});

test("a repeat while the first reply waits is told to ask again, and the first lands once", async () => {
  const hold = holding();
  const running = fake(shellScenario(), { sleep: hold.sleep });
  await rule(running, { delay_ms: 500, method: "POST", path: "/api/v1/issues/{key}/comments" });
  const body = { ask_id: LEASE_ASK, body: "The slow one." };

  const first = reply(running, body, REPLY_PATH, "slow-1");
  await hold.entered;
  const repeat = await reply(running, body, REPLY_PATH, "slow-1");
  hold.release();

  expect(repeat.status).toBe(409);
  expect(repeat.headers.get("retry-after")).toBe("1");
  expect(repeat.headers.get("idempotency-key")).toBe("slow-1");
  expect(await repeat.json()).toMatchObject({ code: "KEY_IN_FLIGHT" });
  expect((await first).status).toBe(201);
  const after = await reply(running, body, REPLY_PATH, "slow-1");
  expect(after.status).toBe(201);
  expect(after.headers.get("idempotency-replayed")).toBe("?1");
  const thread = await read<{ replies: { body: string }[] }>(running, `/api/v1/asks/${LEASE_ASK}`);
  expect(thread.replies.filter((given) => given.body === "The slow one.")).toHaveLength(1);
});

test("a refused keyed reply names its key; a 4xx refusal is kept for the key and a 503 is not", async () => {
  const running = fake();
  const path = "/api/v1/issues/{key}/comments";
  const kept = { ask_id: LEASE_ASK, body: "A kept refusal." };
  const outage = { ask_id: LEASE_ASK, body: "An outage." };
  await rule(running, {
    method: "POST",
    path,
    refuse: { code: "DECISION_BLOCK_IN_BODY", error: "no ask blocks in a reply", status: 400 },
  });
  const refused = await reply(running, kept, REPLY_PATH, "refuse-1");
  await rule(running, {
    method: "POST",
    path,
    refuse: { code: "UNAVAILABLE", error: "ask again later", status: 503 },
  });
  const unavailable = await reply(running, outage, REPLY_PATH, "refuse-2");
  await fetch(`${running.url}/__fake/answer`, { method: "DELETE" });

  const replayed = await reply(running, kept, REPLY_PATH, "refuse-1");
  const rerun = await reply(running, outage, REPLY_PATH, "refuse-2");

  expect(refused.status).toBe(400);
  expect(refused.headers.get("idempotency-key")).toBe("refuse-1");
  expect(unavailable.status).toBe(503);
  expect(unavailable.headers.get("idempotency-key")).toBe("refuse-2");
  expect(replayed.status).toBe(400);
  expect(replayed.headers.get("idempotency-replayed")).toBe("?1");
  expect(await replayed.json()).toMatchObject({ code: "DECISION_BLOCK_IN_BODY" });
  expect(rerun.status).toBe(201);
  expect(rerun.headers.get("idempotency-replayed")).toBeNull();
});

test("a keyed graph write releases a 4xx refusal so the next attempt sees the new answer", async () => {
  const running = fake();
  for (const version of ["v1", "v2"]) {
    const path = `/api/${version}/issues/CORE-12/constraints`;
    const send = () => post(running, path, "{}", { "idempotency-key": `constraint-${version}` });
    const refuse = (error: string) =>
      rule(running, {
        method: "POST",
        path,
        refuse: { code: "CONSTRAINT_INPUT", error, status: 400 },
      });
    expect((await refuse("First refusal")).status).toBe(201);
    const first = await send();
    expect(first.status).toBe(400);
    expect(first.headers.get("idempotency-key")).toBe(`constraint-${version}`);
    expect(await first.json()).toMatchObject({ error: "First refusal" });

    expect((await refuse("Second refusal")).status).toBe(201);
    const second = await send();
    expect(second.status).toBe(400);
    expect(second.headers.get("idempotency-replayed")).toBeNull();
    expect(await second.json()).toMatchObject({ error: "Second refusal" });
  }
});

test("a kept refusal over one MiB replays ANSWER_NOT_KEPT at its original status", async () => {
  const running = fake();
  const send = () => reply(running, { ask_id: LEASE_ASK, body: "Refusal" }, REPLY_PATH, "large");
  const payload = "á".repeat(524_288);
  expect(
    (
      await rule(running, {
        method: "POST",
        path: REPLY_PATH,
        refuse: { code: "DECISION_BLOCK_IN_BODY", error: payload, status: 400 },
      })
    ).status
  ).toBe(201);

  const first = await send();
  expect(first.status).toBe(400);
  const original = (await first.json()) as { code: string; error: string };
  expect(original.code).toBe("DECISION_BLOCK_IN_BODY");
  expect(Buffer.byteLength(original.error)).toBe(1_048_576);

  const second = await send();
  expect(second.status).toBe(400);
  expect(second.headers.get("idempotency-key")).toBe("large");
  expect(second.headers.get("idempotency-replayed")).toBe("?1");
  const repeated = (await second.json()) as { code: string; error: string };
  expect(repeated.code).toBe("ANSWER_NOT_KEPT");
  expect(repeated.error).toContain("the request wrote nothing");
});

test("a successful answer at one MiB replays, and an answer one byte over preserves only its verdict", async () => {
  const limit = 1_048_576;
  let calls = 0;
  const running = fake(
    scenarioWith({
      answer: (_world, request) => {
        calls += 1;
        const length = request.query.has("over") ? limit + 1 : limit;
        return {
          ...answers("x".repeat(length), 201),
          headers: { "content-type": "text/plain" },
        };
      },
      method: "POST",
      path: "/api/v1/issues/{key}/comments",
      queries: ["over"],
    })
  );
  const body = { ask_id: LEASE_ASK, body: "Wrote once" };
  for (const [suffix, expected] of [
    ["", limit],
    ["?over=1", limit + 1],
  ] as const) {
    const sent = () => reply(running, body, `${REPLY_PATH}${suffix}`, `size-${expected}`);
    const first = await sent();
    expect(first.status).toBe(201);
    expect((await first.arrayBuffer()).byteLength).toBe(expected);
    const beforeReplay = await report(running);
    const second = await sent();
    expect(second.status).toBe(201);
    expect(second.headers.get("idempotency-replayed")).toBe("?1");
    if (expected === limit) {
      expect((await second.arrayBuffer()).byteLength).toBe(limit);
    } else {
      expect(second.headers.get("content-type")).toBe("application/json");
      expect(await second.json()).toMatchObject({
        code: "ANSWER_NOT_KEPT",
        error: expect.stringContaining("read what the request wrote"),
      });
      expect((await report(running)).offContract).toEqual(beforeReplay.offContract);
    }
  }
  expect(calls).toBe(2);
});

test("an ordinary 201 with an answer-not-kept body is still off contract", async () => {
  const running = fake({
    ...shellScenario(),
    endpoints: [
      {
        answer: () => ({
          ...answers({ code: "ANSWER_NOT_KEPT", error: "Not a replay." }, 201),
          headers: { "idempotency-replayed": "?1" },
        }),
        method: "POST",
        path: "/api/v1/issues/{key}/comments",
      },
    ],
  });
  const response = await reply(running, { ask_id: LEASE_ASK, body: "An ordinary write." });
  expect(response.status).toBe(201);
  expect(await response.json()).toMatchObject({ code: "ANSWER_NOT_KEPT" });
  expect(await report(running)).toEqual({
    checked: 1,
    hidden: [],
    offContract: [
      `POST ${REPLY_PATH} 201: the answer fails the contract's schema - data must have required property 'id'`,
    ],
    unanswered: [],
  });
});

for (const [code, kept] of [
  ["ANCHOR_MISSING", false],
  ["PARENT_CONTENDED", false],
  ["CONFLICT", true],
] as const) {
  const outcome = kept
    ? "is kept for the key and replayed"
    : "releases the key, so the same request runs again";
  test(`a 409 ${code} ${outcome}`, async () => {
    const running = fake();
    const body = { ask_id: LEASE_ASK, body: `After ${code}.` };
    await rule(running, {
      method: "POST",
      path: "/api/v1/issues/{key}/comments",
      refuse: { code, error: "refused once", status: 409 },
    });
    const refused = await reply(running, body, REPLY_PATH, "conflict-1");
    await fetch(`${running.url}/__fake/answer`, { method: "DELETE" });

    const again = await reply(running, body, REPLY_PATH, "conflict-1");

    expect(refused.status).toBe(409);
    expect(again.status).toBe(kept ? 409 : 201);
    expect(again.headers.get("idempotency-replayed")).toBe(kept ? "?1" : null);
    const thread = await read<{ replies: { body: string }[] }>(
      running,
      `/api/v1/asks/${LEASE_ASK}`
    );
    expect(thread.replies.filter((given) => given.body === body.body)).toHaveLength(kept ? 0 : 1);
  });
}

test("a malformed key is refused before any rule or handler runs", async () => {
  const { sleep, slept } = noting();
  const running = fake(shellScenario(), { sleep });
  await rule(running, { delay_ms: 5_000, method: "POST", path: "/api/v1/issues/{key}/comments" });

  const refused = await reply(running, { ask_id: LEASE_ASK, body: "x" }, REPLY_PATH, "two words");

  expect(refused.status).toBe(400);
  expect(await refused.json()).toMatchObject({ code: "KEY_INVALID" });
  expect(slept).toEqual([]);
  const thread = await read<{ replies: { body: string }[] }>(running, `/api/v1/asks/${LEASE_ASK}`);
  expect(thread.replies.map((given) => given.body)).not.toContain("x");
});

function post(
  running: Fake,
  path: string,
  body: string,
  headers: Record<string, string> = {}
): Promise<Response> {
  return fetch(`${running.url}${path}`, {
    body,
    headers: { "content-type": "application/json", origin: running.url, ...headers },
    method: "POST",
  });
}

async function leaseReplies(running: Fake): Promise<string[]> {
  const thread = await read<{ replies: { body: string }[] }>(running, `/api/v1/asks/${LEASE_ASK}`);
  return thread.replies.map((given) => given.body);
}

test("a write pressed by another login is refused 409 LOGIN_CHANGED before its rule and its key, and the corrected write runs under that key", async () => {
  const { sleep, slept } = noting();
  const running = fake(shellScenario(), { sleep });
  await rule(running, { delay_ms: 1, method: "POST", path: "/api/v1/issues/{key}/comments" });
  const body = JSON.stringify({ ask_id: LEASE_ASK, body: "Pressed by alice." });
  const pressed = (login: string) =>
    post(running, REPLY_PATH, body, { "dispatch-login": login, "idempotency-key": "pressed-1" });

  const bob = await pressed("bob");
  const blank = await pressed("");
  const alice = await pressed(" Alice ");

  expect(bob.status).toBe(409);
  expect(bob.headers.get("idempotency-key")).toBeNull();
  expect(await bob.json()).toEqual({
    code: "LOGIN_CHANGED",
    error:
      'this write was pressed by "bob" and its request is not signed in as them: nothing ran; it goes only as the person who pressed it',
  });
  expect(blank.status).toBe(409);
  expect(alice.status).toBe(201);
  expect(alice.headers.get("idempotency-key")).toBe("pressed-1");
  expect(alice.headers.get("idempotency-replayed")).toBeNull();
  expect(slept).toEqual([1]);
  expect((await leaseReplies(running)).filter((text) => text === "Pressed by alice.")).toHaveLength(
    1
  );
  expect(await report(running)).toMatchObject({ checked: 4, offContract: [] });
});

test("a body over Dispatch's JSON limit is refused 413 before its rule and its key, and a body at the limit runs under that key", async () => {
  const { sleep, slept } = noting();
  const running = fake(shellScenario(), { sleep });
  await rule(running, { delay_ms: 1, method: "POST", path: "/api/v1/issues/{key}/comments" });
  const frame = JSON.stringify({ ask_id: LEASE_ASK, body: "" }).length;
  const sized = (bytes: number) =>
    JSON.stringify({ ask_id: LEASE_ASK, body: "x".repeat(bytes - frame) });

  const over = await post(running, REPLY_PATH, sized(JSON_REQUEST_MAX_BYTES + 1), {
    "idempotency-key": "large-1",
  });
  const within = await post(running, REPLY_PATH, sized(JSON_REQUEST_MAX_BYTES), {
    "idempotency-key": "large-1",
  });

  expect(over.status).toBe(413);
  expect(over.headers.get("idempotency-key")).toBeNull();
  expect(await over.json()).toEqual({
    code: "REQUEST_TOO_LARGE",
    error: `request body exceeds ${JSON_REQUEST_MAX_BYTES} bytes`,
  });
  expect(within.status).toBe(201);
  expect(within.headers.get("idempotency-replayed")).toBeNull();
  expect(slept).toEqual([1]);
  expect(await report(running)).toMatchObject({ checked: 2, offContract: [] });
});

test("a key is read only on a route Dispatch keys: elsewhere even a malformed key is ignored", async () => {
  const running = fake();
  const refuse = { code: "EXAMPLE", error: "the handler ran", status: 400 };
  const routes = [
    ["POST", "/api/v2/me/capability-checks"],
    ["POST", "/api/v1/delivery-rank"],
    ["POST", "/api/v1/not-a-route"],
    ["PUT", "/api/v2/settings/new-issue"],
    ["POST", "/api/v2/issues"],
  ] as const;
  const answered: Record<string, unknown> = {};
  for (const [method, path] of routes) {
    await rule(running, { method, path, refuse });
    const answer = await fetch(`${running.url}${path}`, {
      body: "{}",
      headers: {
        "content-type": "application/json",
        "idempotency-key": "two words",
        origin: running.url,
      },
      method,
    });
    answered[`${method} ${path}`] = {
      body: await answer.json(),
      echo: answer.headers.get("idempotency-key"),
      status: answer.status,
    };
  }

  const ran = { body: expect.objectContaining({ code: "EXAMPLE" }), echo: null, status: 400 };
  const refused = {
    body: expect.objectContaining({ code: "KEY_INVALID" }),
    echo: null,
    status: 400,
  };
  expect(answered).toEqual({
    "POST /api/v1/delivery-rank": ran,
    "POST /api/v1/not-a-route": ran,
    "POST /api/v2/issues": refused,
    "POST /api/v2/me/capability-checks": ran,
    "PUT /api/v2/settings/new-issue": refused,
  });
});

test("an unkeyed v2 write runs twice when sent with the same valid key", async () => {
  const running = fake();
  const path = "/api/v2/issues/CORE-12/close";
  const body = JSON.stringify({
    expected_revision: 0,
    request_id: "019a2c01-0000-7000-8000-000000000001",
  });
  for (const error of ["first request", "second request"]) {
    const changed = await rule(running, {
      method: "POST",
      path,
      refuse: { code: "EXAMPLE", error, status: 400 },
    });
    expect(changed.status).toBe(201);
    const answer = await post(running, path, body, { "idempotency-key": "ignored-twice" });
    expect(answer.status).toBe(400);
    expect(answer.headers.get("idempotency-key")).toBeNull();
    expect(answer.headers.get("idempotency-replayed")).toBeNull();
    expect(await answer.json()).toMatchObject({ error });
  }
});

test("a v1 key is echoed as Dispatch reads it, and a v2 key as it was sent", async () => {
  const running = fake();
  const body = JSON.stringify({ ask_id: LEASE_ASK, body: "Quoted key." });
  await rule(running, {
    method: "POST",
    path: "/api/v2/issues",
    refuse: { code: "EXAMPLE", error: "kept", status: 400 },
  });

  const quoted = await post(running, REPLY_PATH, body, { "idempotency-key": '"quoted-1"' });
  const bare = await post(running, REPLY_PATH, body, { "idempotency-key": "quoted-1" });
  const v2Quoted = await post(running, "/api/v2/issues", "{}", { "idempotency-key": '"v2-1"' });
  const v2Bare = await post(running, "/api/v2/issues", "{}", { "idempotency-key": "v2-1" });

  expect(quoted.status).toBe(201);
  expect(quoted.headers.get("idempotency-key")).toBe("quoted-1");
  expect(bare.headers.get("idempotency-key")).toBe("quoted-1");
  expect(bare.headers.get("idempotency-replayed")).toBe("?1");
  expect(v2Quoted.headers.get("idempotency-key")).toBe('"v2-1"');
  expect(v2Bare.headers.get("idempotency-key")).toBe("v2-1");
  expect(v2Bare.headers.get("idempotency-replayed")).toBe("?1");
});

test("an equivalent escaped path and media type replay the first reply, and a changed media type is a changed request", async () => {
  const running = fake();
  const body = JSON.stringify({ ask_id: LEASE_ASK, body: "Equivalent." });
  const sent = (path: string, contentType: string, key = "same-1") =>
    post(running, path, body, { "content-type": contentType, "idempotency-key": key });

  const first = await sent(REPLY_PATH, "application/json");
  const escaped = await sent("/api/v1/issues/CORE%2D12/comments", "application/json");
  const cased = await sent(REPLY_PATH, "Application/JSON");
  const charset = await sent(REPLY_PATH, "application/json; charset=utf-8");
  const spaced = await sent(REPLY_PATH, "application/json; charset=utf-8", "same-2");
  const unspaced = await sent(REPLY_PATH, "application/json;charset=utf-8", "same-2");

  expect(first.status).toBe(201);
  const { id } = (await first.json()) as { id: string };
  for (const repeat of [escaped, cased, unspaced]) {
    expect(repeat.status).toBe(201);
    expect(repeat.headers.get("idempotency-replayed")).toBe("?1");
  }
  expect(await escaped.json()).toMatchObject({ id });
  expect(charset.status).toBe(422);
  expect(await charset.json()).toMatchObject({ code: "KEY_REUSED" });
  expect(spaced.status).toBe(201);
  expect((await leaseReplies(running)).filter((text) => text === "Equivalent.")).toHaveLength(2);
});

test("a query is compared by name, with each name's values in their order", async () => {
  const running = fake();
  await rule(running, {
    method: "POST",
    path: REPLY_PATH,
    refuse: { code: "EXAMPLE", error: "kept", status: 400 },
  });
  const body = JSON.stringify({ ask_id: LEASE_ASK, body: "Query." });
  const sent = (query: string) =>
    post(running, `${REPLY_PATH}?${query}`, body, { "idempotency-key": "query-1" });

  const first = await sent("b=2&a=1&a=0");
  const sorted = await sent("a=1&a=0&b=2");
  const escaped = await sent("%61=1&a=0&b=%32&c=%zz");
  const swapped = await sent("a=0&a=1&b=2");

  expect(first.status).toBe(400);
  expect(sorted.headers.get("idempotency-replayed")).toBe("?1");
  expect(escaped.headers.get("idempotency-replayed")).toBe("?1");
  expect(swapped.status).toBe(422);
});

test("a media type is normalized as Go's mime package writes it", () => {
  expect(
    [
      "",
      "Application/JSON",
      "application/json ; charset = utf-8",
      'Multipart/Form-Data; Boundary=abc; charset="utf-8"',
      'application/json; b="a b"; a=1',
      'application/json; charset="utf\\-8"',
      "application/json;;",
      " text/plain ; ",
      "text/plain; a=1; A=2",
      "text/",
    ].map(mediaTypeKey)
  ).toEqual([
    "",
    "application/json",
    "application/json; charset=utf-8",
    "multipart/form-data; charset=utf-8",
    'application/json; a=1; b="a b"',
    'application/json; charset="utf\\\\-8"',
    "application/json;;",
    "text/plain",
    "text/plain; a=1; A=2",
    "text/",
  ]);
});

test("each route the key and body-limit tables name is a route of Dispatch's contract", () => {
  const named = [...Object.keys(V1_UNKEYED_WRITES), ...Object.keys(OWN_BODY_LIMITS)];
  const unmounted = named.filter((name) => {
    const [method = "", pattern = ""] = name.split(" ");
    return mountedRoute(method, pattern)?.name !== name;
  });
  expect(named.length).toBeGreaterThan(0);
  expect(unmounted).toEqual([]);
});

function scenarioWith(endpoint: Endpoint): Scenario {
  const scenario = shellScenario();
  return { ...scenario, endpoints: [endpoint, ...scenario.endpoints] };
}

test("an answer the fake cannot write is not kept: the write that landed keeps its outcome, and a repeat is told so", async () => {
  let calls = 0;
  const running = fake(
    scenarioWith({
      answer: () => {
        calls += 1;
        const cyclic: Record<string, unknown> = {};
        cyclic.self = cyclic;
        return answers(cyclic, 201);
      },
      method: "POST",
      path: "/api/v1/issues/{key}/comments",
    })
  );
  const body = JSON.stringify({ ask_id: LEASE_ASK, body: "Lost answer." });
  const sent = () => post(running, REPLY_PATH, body, { "idempotency-key": "lost-1" });

  const first = await sent();
  const again = await sent();

  expect(first.status).toBe(500);
  expect(await first.json()).toMatchObject({ code: "FAKE_FAILED" });
  expect(again.status).toBe(409);
  expect(again.headers.get("idempotency-key")).toBe("lost-1");
  expect(await again.json()).toEqual({
    code: "KEY_COMMITTED",
    error:
      'the write under Idempotency-Key "lost-1" (POST /api/v1/issues/CORE-12/comments) landed, but Dispatch lost its answer, so it is not run again and has no answer to replay: read what it wrote',
  });
  expect(calls).toBe(1);
});

test("a handler that throws releases its key, so the same request runs again", async () => {
  let calls = 0;
  const running = fake(
    scenarioWith({
      answer: () => {
        calls += 1;
        if (calls === 1) throw new Error("the first run fails");
        return answers({ ran: calls }, 201);
      },
      method: "POST",
      path: "/api/v1/issues/{key}/comments",
    })
  );
  const body = JSON.stringify({ ask_id: LEASE_ASK, body: "Thrown." });
  const sent = () => post(running, REPLY_PATH, body, { "idempotency-key": "thrown-1" });

  const first = await sent();
  const again = await sent();

  expect(first.status).toBe(500);
  expect(await first.json()).toEqual({
    code: "FAKE_FAILED",
    error: "the fake failed to answer: the first run fails",
  });
  expect(again.status).toBe(201);
  expect(again.headers.get("idempotency-replayed")).toBeNull();
  expect(await again.json()).toEqual({ ran: 2 });
  expect(calls).toBe(2);
});

test("a reply the fake cannot place is unanswered, not invented", async () => {
  const running = fake();

  const wrongPath = "/api/v1/issues/INFRA-7/comments";
  const wrongIssue = await reply(running, { ask_id: LEASE_ASK, body: "x" }, wrongPath);
  const extraField = await reply(running, { ask_id: LEASE_ASK, body: "x", reply_to: "c1" });
  const empty = await reply(running, { ask_id: LEASE_ASK, body: "  " });
  const missing = await reply(running, { body: "x" });
  const wrongType = await reply(running, { ask_id: { toString: 1 }, body: "x" });
  const noBody = await reply(running, { ask_id: LEASE_ASK });

  const refusals = await Promise.all(
    [wrongIssue, extraField, empty, missing, wrongType, noBody].map(async (response) => {
      expect(response.status).toBe(501);
      const { code, error } = (await response.json()) as { code: string; error: string };
      expect(code).toBe("FAKE_UNANSWERED");
      return error;
    })
  );
  expect(refusals.map((entry) => entry.split(": ", 1)[0])).toEqual([
    `POST ${wrongPath}`,
    `POST ${REPLY_PATH}`,
    `POST ${REPLY_PATH}`,
    `POST ${REPLY_PATH}`,
    `POST ${REPLY_PATH}`,
    `POST ${REPLY_PATH}`,
  ]);
  const expectedReport = [...new Set(refusals)].sort();
  expect([...running.unanswered].sort()).toEqual(expectedReport);
});

test("the installed reply credits the person signed in and reaches both readers of the ask", async () => {
  const running = fake();
  const signin = await fetch(`${running.url}/auth/_dev/signin?login=Bob`, { redirect: "manual" });
  expect(signin.status).toBe(302);
  const cookie = signin.headers.get("set-cookie")?.split(";")[0] ?? "";
  const posted = await fetch(`${running.url}${REPLY_PATH}`, {
    body: JSON.stringify({ ask_id: LEASE_ASK, body: "Bob's reply" }),
    headers: { "content-type": "application/json", cookie, origin: running.url },
    method: "POST",
  });
  expect(posted.status).toBe(201);
  expect(await posted.json()).toMatchObject({ author: { id: "bob", kind: "user", proven: true } });
  const path = `/api/v1/asks/${LEASE_ASK}`;
  const bob = await fetch(`${running.url}${path}`, { headers: { cookie } });
  const thread = await read<{ replies: { body: string }[] }>(running, path);
  expect(await bob.json()).toMatchObject({
    replies: [
      expect.objectContaining({ body: "CI is green on the final head." }),
      expect.objectContaining({ body: "Bob's reply" }),
    ],
  });
  expect(thread.replies.map(({ body }) => body)).toEqual([
    "CI is green on the final head.",
    "Bob's reply",
  ]);
});

test("ask reads order posted and seeded replies, and issue counts include each ask", async () => {
  const scenario = shellScenario();
  const [lease, other] = scenario.world.threads;
  if (lease === undefined || other === undefined) throw new Error("missing fixture threads");
  const seeded = lease.replies.map((reply) => ({
    ...reply,
    at: new Date(Date.now() + 60_000).toISOString(),
  }));
  const running = fake({
    ...scenario,
    world: {
      ...scenario.world,
      threads: [
        { ...lease, replies: seeded },
        { ...other, issue: lease.issue },
      ],
    },
  });
  const posted = await reply(running, { ask_id: LEASE_ASK, body: "One\r\nTwo" });
  expect(posted.status).toBe(201);
  expect(await posted.json()).toMatchObject({ body: "One\nTwo" });
  const detail = await read<{ replies: { body: string }[] }>(running, `/api/v1/asks/${LEASE_ASK}`);
  expect(detail.replies.map(({ body }) => body)).toEqual([
    "One\nTwo",
    "CI is green on the final head.",
  ]);
  const issue = await read(
    running,
    "/api/v1/issues/CORE-12?artifacts=documents&versions=latest&referenced_by_count=none"
  );
  expect(issue).toMatchObject({ comment_count: 4 });
  const { items: comments } = await read<{ items: { ask_id: string; created_at: string }[] }>(
    running,
    "/api/v2/issues/CORE-12/comments"
  );
  const times = comments.map(({ created_at }) => Date.parse(created_at));
  expect(comments).toHaveLength(4);
  expect(new Set(comments.map(({ ask_id }) => ask_id)).size).toBe(2);
  expect(times).toEqual([...times].sort((left, right) => left - right));
});

test("a fast reader clock cannot mark a future reply as read", async () => {
  const scenario = shellScenario();
  const [lease] = scenario.world.threads;
  if (lease === undefined) throw new Error("missing fixture thread");
  const now = Date.now();
  const seeded = lease.replies.map((reply) => ({
    ...reply,
    at: new Date(now + 30_000).toISOString(),
  }));
  const running = fake({
    ...scenario,
    world: { ...scenario.world, threads: [{ ...lease, replies: seeded }] },
  });
  const marked = await fetch(`${running.url}/api/v1/me/threads/${LEASE_ASK}/read`, {
    body: JSON.stringify({ read_through: new Date(now + 45_000).toISOString() }),
    headers: { "content-type": "application/json", origin: running.url },
    method: "PUT",
  });
  expect(marked.status).toBe(204);
  const inbox = await read(running, "/api/v1/me/replies?state=inbox");
  expect(inbox).toMatchObject({ rows: [{ thread_id: LEASE_ASK, unread_count: 1 }] });
});

function put(running: Fake, path: string, body: string, headers: Record<string, string> = {}) {
  return fetch(`${running.url}${path}`, {
    body,
    headers: { "content-type": "application/json", origin: running.url, ...headers },
    method: "PUT",
  });
}

test("an endpoint that refuses without writing releases its key, so a repeat runs again", async () => {
  let calls = 0;
  const running = fake(
    scenarioWith({
      answer: () => {
        calls += 1;
        return answers({ code: "UNAVAILABLE", error: "try again" }, 503);
      },
      method: "POST",
      path: "/api/v1/issues/{key}/comments",
    })
  );
  const body = JSON.stringify({ ask_id: LEASE_ASK, body: "Busy." });

  const first = await post(running, REPLY_PATH, body, { "idempotency-key": "busy-1" });
  const again = await post(running, REPLY_PATH, body, { "idempotency-key": "busy-1" });

  expect([first.status, again.status]).toEqual([503, 503]);
  expect(await again.json()).toEqual({ code: "UNAVAILABLE", error: "try again" });
  expect(calls).toBe(2);
});

test("malformed JSON on a decoded route is refused before its key, and a required key before the rule", async () => {
  const running = fake();
  const refuse = { code: "CONFLICT", error: "the rule", status: 409 };
  await rule(running, { method: "POST", path: "/api/v2/issues", refuse });
  const reports = "/api/v2/issues/CORE-12/runs/run-1/reports";
  await rule(running, { method: "PUT", path: reports, refuse });

  const broken = await post(running, "/api/v2/issues", "{not json", {
    "idempotency-key": "json-1",
  });
  const mended = await post(running, "/api/v2/issues", "{}", { "idempotency-key": "json-1" });
  const unkeyed = await put(running, reports, "{}");

  expect(broken.status).toBe(400);
  expect(broken.headers.get("idempotency-key")).toBeNull();
  expect(await broken.json()).toMatchObject({ code: "INVALID_JSON" });
  expect(mended.status).toBe(409);
  expect(await mended.json()).toMatchObject({ code: "CONFLICT" });
  expect(unkeyed.status).toBe(400);
  expect(await unkeyed.json()).toMatchObject({ error: "Idempotency-Key is required" });
});

function withheld(running: Fake, headers: Record<string, string>): Promise<string> {
  const { host, hostname, port } = new URL(running.url);
  const lines = Object.entries({
    "content-type": "application/json",
    expect: "100-continue",
    host,
    origin: running.url,
    ...headers,
  }).map(([name, value]) => `${name}: ${value}\r\n`);
  const { promise, resolve } = Promise.withResolvers<string>();
  let got = "";
  const socket = connect(Number(port), hostname, () => {
    socket.write(`POST ${REPLY_PATH} HTTP/1.1\r\n${lines.join("")}\r\n`);
  });
  socket.on("data", (chunk) => {
    got += chunk.toString("latin1");
    if (!/^HTTP\/1\.1 [2-5]\d\d /mu.test(got)) return;
    socket.destroy();
    resolve(got);
  });
  return promise;
}

test("a write that can be refused from its head is refused before the body is asked for", async () => {
  const running = fake();

  const login = await withheld(running, { "content-length": "40", "dispatch-login": "mallory" });
  const large = await withheld(running, { "content-length": String(JSON_REQUEST_MAX_BYTES + 1) });

  expect(login).toMatch(/^HTTP\/1\.1 409 /mu);
  expect(login).toContain("LOGIN_CHANGED");
  expect(large).toMatch(/^HTTP\/1\.1 413 /mu);
});

test("a media type whose parameter repeats with the same value, in any case, is the same media type", () => {
  const plain = mediaTypeKey("application/json; charset=utf-8");

  expect(mediaTypeKey("application/json; charset=utf-8; CHARSET=utf-8")).toBe(plain);
  expect(mediaTypeKey("application/json; charset=utf-8; charset=latin1")).toBe(
    "application/json; charset=utf-8; charset=latin1"
  );
});

test("comment reads refuse a malformed id and page size as Dispatch does, and read an upper-case id", async () => {
  const running = fake();
  const seeded = await read<{ replies: { id: string }[] }>(running, `/api/v1/asks/${LEASE_ASK}`);
  const id = seeded.replies[0]?.id ?? "";

  const malformed = await fetch(`${running.url}/api/v2/comments/not-an-id`);
  const upper = await read<{ id: string }>(running, `/api/v2/comments/${id.toUpperCase()}`);
  const wide = await fetch(
    `${running.url}/api/v2/issues/CORE-12/comment-threads?limit=101&person=in`
  );

  expect(malformed.status).toBe(404);
  expect(await malformed.json()).toMatchObject({
    code: "COMMENT_NOT_FOUND",
    error: "no comment has the id not-an-id",
  });
  expect(upper.id).toBe(id);
  expect(wide.status).toBe(400);
  expect(await wide.json()).toMatchObject({
    code: "INVALID_LIMIT",
    error: "limit must be one integer from 1 to 100",
  });
  expect(await report(running)).toMatchObject({ offContract: [], unanswered: [] });
});

test("a comment list refuses a page that Dispatch refuses, and a list of threads leaves a malformed narrowing unanswered", async () => {
  const running = fake();
  const comments = "/api/v2/issues/CORE-12/comments";
  const threads = "/api/v2/issues/CORE-12/comment-threads";
  const limit = { code: "INVALID_LIMIT", error: "limit must be one integer from 1 to 5000" };
  const offset = { code: "INVALID_OFFSET", error: "offset must be one integer of 0 or more" };

  for (const [query, refused] of [
    ["limit=0", limit],
    ["limit=5001", limit],
    ["limit=ten", limit],
    ["limit=", limit],
    ["offset=-1", offset],
    ["offset=1.5", offset],
  ] as const) {
    const response = await fetch(`${running.url}${comments}?${query}`);
    const answer = { query, status: response.status, ...(await response.json()) };
    expect(answer).toMatchObject({ query, status: 400, ...refused });
  }
  expect((await fetch(`${running.url}${comments}?limit=5000&offset=0`)).status).toBe(200);
  const malformed = ["before=yesterday", "author=", "person=out"];
  for (const query of malformed) {
    expect((await fetch(`${running.url}${threads}?${query}`)).status).toBe(501);
  }
  expect(await report(running)).toMatchObject({
    offContract: [],
    unanswered: malformed.map((query) => `GET ${threads}?${query}: the server refuses ${query}`),
  });
});
