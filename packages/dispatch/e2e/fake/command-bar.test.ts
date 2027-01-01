import { afterEach, expect, setSystemTime, test } from "bun:test";

import type { Endpoint } from "./endpoint";
import { commandBarScenario } from "./scenarios/command-bar";
import { type Fake, startFake } from "./server";

const started: Fake[] = [];
/** How many requests the test sent to each fake, to hold against the answers it checked. */
const asked = new Map<Fake, number>();

afterEach(async () => {
  setSystemTime();
  asked.clear();
  await Promise.all(started.splice(0).map((fake) => fake.stop()));
});

function fake(change: (endpoints: readonly Endpoint[]) => readonly Endpoint[] = (same) => same) {
  const { endpoints, world } = commandBarScenario();
  const running = startFake({ endpoints: change(endpoints), log: () => {}, world });
  started.push(running);
  return running;
}

async function read(running: Fake, path: string, headers: Record<string, string> = {}) {
  asked.set(running, (asked.get(running) ?? 0) + 1);
  const response = await fetch(`${running.url}${path}`, { headers });
  const type = response.headers.get("content-type") ?? "";
  return type.includes("json") ? response.json() : response.text();
}

async function write(running: Fake, method: string, path: string, body?: unknown) {
  asked.set(running, (asked.get(running) ?? 0) + 1);
  const response = await fetch(`${running.url}${path}`, {
    body: body === undefined ? undefined : JSON.stringify(body),
    headers: { "content-type": "application/json", origin: running.url },
    method,
  });
  return response.json();
}

/**
 * Moves the clock a minute on, so every frame the run has written has landed,
 * and expects the run to rest in `state`. The fake runs in this process, so the
 * clock it reads is the one `setSystemTime` moves.
 */
async function until(running: Fake, run: string, state: string): Promise<void> {
  setSystemTime(new Date(Date.now() + 60_000));
  const { state: now } = await read(running, `/api/v2/going-runs/${run}`);
  expect(now).toBe(state);
}

const CONTEXT = { block: "", issue: "", path: "/", project: "CORE" };

/** Each route of the command bar, asked once in the order the page asks them. */
async function askEveryRoute(running: Fake): Promise<void> {
  await read(running, "/api/v1/going/capability");
  await read(running, "/api/v2/me/approval-mode");
  await write(running, "PUT", "/api/v2/me/approval-mode", { mode: "ask" });
  await write(running, "POST", "/api/v2/going-lines", { context: CONTEXT, words: "why?" });
  await read(running, "/api/v2/search-results?q=lease&limit=20");
  await read(running, "/api/v1/issues/CORE-12/summary");
  const request = await write(running, "POST", "/api/v2/going-requests", {
    context: CONTEXT,
    project: "CORE",
    words: "Which issues wait on the lease handover?",
  });
  await read(running, `/api/v2/going-requests/${request.id}/stream`);
  await write(running, "PUT", `/api/v2/going-requests/${request.id}/cancellation`, {
    reason: "stopped",
  });

  const asked = await write(running, "POST", "/api/v2/going-runs", {
    context: CONTEXT,
    line: "ask",
    words: "Which issues wait on the lease handover?",
  });
  await until(running, asked.id, "done");
  await read(running, `/api/v2/going-runs/${asked.id}/events`, { "last-event-id": "2" });

  const change = await write(running, "POST", "/api/v2/going-runs", {
    context: CONTEXT,
    line: "do",
    words: "Raise CORE-12 and CORE-9 to P1",
  });
  await until(running, change.id, "waiting");
  const { plan } = await read(running, `/api/v2/going-runs/${change.id}`);
  await write(running, "PUT", `/api/v2/going-runs/${change.id}/plan-review`, {
    decision: "approve",
    plan: plan.plan,
    version: plan.version,
  });
  await until(running, change.id, "done");
  await write(running, "PUT", `/api/v2/going-runs/${change.id}/reversal`);

  const stopped = await write(running, "POST", "/api/v2/going-runs", {
    context: CONTEXT,
    line: "do",
    words: "Raise CORE-9 to P2",
  });
  await write(running, "PUT", `/api/v2/going-runs/${stopped.id}/state`, { state: "stopped" });

  const { items } = await read(running, "/api/v2/going-conversations?limit=50&offset=0");
  await read(running, "/api/v2/going-conversations?limit=50&offset=0&state=waiting");
  await read(running, `/api/v2/going-conversations/${items[0].id}`);
}

test("the command bar's fake answers each route the bar asks, and each answer holds the contract", async () => {
  const running = fake();

  await askEveryRoute(running);

  expect(running.unanswered).toEqual([]);
  expect(running.offContract).toEqual([]);
  expect(running.checked()).toBe(asked.get(running) ?? 0);
  expect(running.checked()).toBeGreaterThan(0);
});

test("the same walk reports a route the fake does not answer and an answer off the contract", async () => {
  const running = fake((endpoints) =>
    endpoints
      .filter((endpoint) => endpoint.path !== "/api/v2/going-conversations/{id}")
      .map((endpoint) =>
        endpoint.path === "/api/v1/going/capability"
          ? { ...endpoint, answer: () => ({ body: { can_answer: "yes" }, status: 200 }) }
          : endpoint
      )
  );

  await askEveryRoute(running);

  expect(running.unanswered).toEqual([
    expect.stringMatching(/^GET \/api\/v2\/going-conversations\/[^ ]+: no endpoint takes/u),
  ]);
  expect(running.offContract).toEqual([
    expect.stringMatching(/^GET \/api\/v1\/going\/capability 200: the answer fails/u),
  ]);
});

test("a run's events after the last one read carry only the frames that landed since", async () => {
  const running = fake();
  const asked = await write(running, "POST", "/api/v2/going-runs", {
    context: CONTEXT,
    line: "ask",
    words: "Which issues wait on the lease handover?",
  });
  await until(running, asked.id, "done");

  const all = String(await read(running, `/api/v2/going-runs/${asked.id}/events`));
  const rest = String(
    await read(running, `/api/v2/going-runs/${asked.id}/events`, { "last-event-id": "2" })
  );

  expect(all).toStartWith("id: 1\nevent: call\n");
  expect(all).toEndWith('event: end\ndata: {"reason":"","state":"done"}\n\n');
  expect(rest).toStartWith("id: 3\n");
  expect(all.endsWith(rest)).toBe(true);
});
