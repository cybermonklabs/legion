import { afterEach, expect, test } from "bun:test";

import { ruleOf } from "./answer-rules";
import { shellScenario } from "./scenarios/shell";
import { type Fake, type FakeOptions, startFake } from "./server";

const started: Fake[] = [];

afterEach(async () => {
  await Promise.all(started.splice(0).map((fake) => fake.stop()));
});

function fake(scenario = shellScenario(), more: Pick<FakeOptions, "log" | "sleep"> = {}): Fake {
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
  void held.finally(() => {
    settled = true;
  });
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

function report(running: Fake): Promise<{ checked: number; offContract: string[] }> {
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

// SLOW(>=2s): The delayed answer must outlast Bun's idle timeout.
test("a long-held request keeps its refusal while later requests use changed rules", async () => {
  const path = `/api/v1/asks/${LEASE_ASK}`;
  const entered = Promise.withResolvers<void>();
  const running = fake(shellScenario(), {
    log: (line) => {
      if (line.startsWith(`fake: delaying GET ${path} `)) entered.resolve();
    },
  });
  const url = `${running.url}${path}`;
  const refuse = { code: "CONFLICT", error: "after a long wait", status: 409 };
  const install = await rule(running, { delay_ms: 15_000, method: "GET", path, refuse });
  expect(install.status).toBe(201);

  const began = performance.now();
  const held = fetch(url);
  await Promise.race([
    entered.promise,
    held.then(() => {
      throw new Error("request answered before entering the delay");
    }),
  ]);
  try {
    await rule(running, { method: "GET", path, refuse: { ...refuse, status: 422 } });
    expect((await fetch(url)).status).toBe(422);
    await fetch(`${running.url}/__fake/answer`, { method: "DELETE" });
    expect((await fetch(url)).status).toBe(200);
  } finally {
    const response = await held;
    expect(response.status).toBe(409);
    expect(await response.json()).toEqual({ code: refuse.code, error: refuse.error });
    expect(performance.now() - began).toBeGreaterThanOrEqual(14_990);
  }
}, 25_000);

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

test("a reply the fake cannot place is unanswered, not invented", async () => {
  const running = fake();

  const wrongIssue = await reply(
    running,
    { ask_id: LEASE_ASK, body: "x" },
    "/api/v1/issues/INFRA-7/comments"
  );
  const extraField = await reply(running, { ask_id: LEASE_ASK, body: "x", reply_to: "c1" });
  const empty = await reply(running, { ask_id: LEASE_ASK, body: "  " });
  const missing = await reply(running, { body: "x" });
  const wrongType = await reply(running, { ask_id: { toString: 1 }, body: "x" });
  const noBody = await reply(running, { ask_id: LEASE_ASK });

  const statuses = [wrongIssue, extraField, empty, missing, wrongType, noBody].map(
    ({ status }) => status
  );
  expect(statuses).toEqual([501, 501, 501, 501, 501, 501]);
  expect(running.unanswered).toEqual([
    `POST /api/v1/issues/INFRA-7/comments: no ask ${LEASE_ASK} on INFRA-7 in this world`,
    "POST /api/v1/issues/CORE-12/comments: unmodelled comment field: reply_to",
    "POST /api/v1/issues/CORE-12/comments: expected a body with text",
    "POST /api/v1/issues/CORE-12/comments: expected ask_id as a nonempty string",
  ]);
});

test("a reply is attributed to the signed-in person and stays in that person's world", async () => {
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
  expect(thread.replies.map(({ body }) => body)).toEqual(["CI is green on the final head."]);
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
