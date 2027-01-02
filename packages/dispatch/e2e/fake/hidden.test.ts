import { afterEach, expect, test } from "bun:test";
import { readdirSync } from "node:fs";
import { join } from "node:path";
import { DISPATCH_AS_OF_HEADER } from "@legion/contracts/dispatch-api-limits";

import { type Ask, answers, type Endpoint, getEndpoint, respond } from "./endpoint";
import { agentStates } from "./endpoints/agents";
import { shellEndpoints } from "./endpoints/shell";
import { threadEndpoints } from "./endpoints/threads";
import { hiddenEndpoints, replacing, SHARED_MODULES } from "./hidden";
import { DEFAULT_SCENARIO, scenarios } from "./scenarios";
import { type Fake, startFake } from "./server";
import { person, world } from "./world";

const started: Fake[] = [];

afterEach(async () => {
  await Promise.all(started.splice(0).map((fake) => fake.stop()));
});

const OWN_COUNTS = { asks_waiting: 7, by_type: {}, needs_you: 7, threads_unread: 0 };
const SHELL_COUNTS = { asks_waiting: 0, by_type: {}, needs_you: 0, threads_unread: 0 };

const ownInbox: Endpoint = {
  answer: () => ({
    body: { counts: OWN_COUNTS, items: [], total: 0 },
    headers: { [DISPATCH_AS_OF_HEADER]: "2027-01-01T00:00:00Z" },
    status: 200,
  }),
  method: "GET",
  path: "/api/v2/me/inbox",
  queries: ["shape"],
};

const SHELL_INBOX_OF =
  "of shellEndpoints (e2e/fake/endpoints/shell.ts), myInbox (e2e/fake/endpoints/threads.ts))";
const SHELL_ADVICE =
  "To answer with the scenario's own endpoint in place of the shared one on purpose, list it " +
  "only through ...replacing(shellEndpoints, <own endpoint>) in place of ...shellEndpoints; " +
  "otherwise remove one of the two.";
const AFTER_SHELL =
  `GET /api/v2/me/inbox (entry ${shellEndpoints.length + 1} of the scenario's endpoints, listed ` +
  "by scenario agent-send itself) never answers: GET /api/v2/me/inbox (entry 2 of the " +
  `scenario's endpoints, ${SHELL_INBOX_OF} comes before it and takes every request it would. ` +
  SHELL_ADVICE;

function ask(method: string, target: string): Ask {
  const url = new URL(target, "http://fake.test");
  return {
    body: null,
    headers: new Headers(),
    method,
    path: url.pathname,
    query: url.searchParams,
  };
}

function marked(path: string, mark: string): Endpoint {
  return { answer: () => answers({ mark }), method: "GET", path };
}

function inboxOf(endpoints: readonly Endpoint[]) {
  return respond(endpoints, world(), ask("GET", "/api/v2/me/inbox"));
}

test("a scenario's own endpoint after a shared one that takes every request it would is named, with both positions and how to replace the shared one", () => {
  const endpoints = [...shellEndpoints, ownInbox];

  expect(hiddenEndpoints(endpoints, "agent-send")).toEqual([AFTER_SHELL]);
  expect(inboxOf(endpoints)).toMatchObject({ body: { counts: SHELL_COUNTS }, status: 200 });
});

test("a scenario's own endpoint before a shared one hides the shared one, and the check names it", () => {
  expect(hiddenEndpoints([ownInbox, ...shellEndpoints], "agent-send")).toEqual([
    "GET /api/v2/me/inbox (entry 3 of the scenario's endpoints, " +
      `${SHELL_INBOX_OF} never answers: GET /api/v2/me/inbox (entry 1 of the scenario's ` +
      "endpoints, listed by scenario agent-send itself) comes before it and takes every request " +
      `it would. ${SHELL_ADVICE}`,
  ]);
});

test("a templated path hides a literal one listed after it; the reverse order, another method and a partial overlap hide nothing", () => {
  const any = marked("/api/v1/asks/{id}", "any");
  const open = marked("/api/v1/asks/open", "open");
  const write: Endpoint = { ...open, method: "PATCH" };
  const left = marked("/api/v1/issues/{key}/handoffs", "left");
  const right = marked("/api/v1/issues/CORE-1/{part}", "right");

  expect(hiddenEndpoints([any, open])).toEqual([
    "GET /api/v1/asks/open (entry 2 of the scenario's endpoints, listed by the scenario itself) " +
      "never answers: GET /api/v1/asks/{id} (entry 1 of the scenario's endpoints, listed by the " +
      "scenario itself) comes before it and takes every request it would. Remove one of the two.",
  ]);
  expect(hiddenEndpoints([open, any])).toEqual([]);
  expect(hiddenEndpoints([any, write])).toEqual([]);
  expect(hiddenEndpoints([left, right])).toEqual([]);
});

test("a literal that equals no other value never hides a templated segment, and replacing keeps the template", () => {
  const nul = marked("/api/v1/asks/\u0000", "nul");
  const any = marked("/api/v1/asks/{id}", "any");
  const endpoints = replacing([any], nul);

  expect(hiddenEndpoints([nul, any])).toEqual([]);
  expect(endpoints).toEqual([nul, any]);
  expect(respond(endpoints, world(), ask("GET", "/api/v1/asks/other"))).toEqual(
    answers({ mark: "any" })
  );
});

test("the check agrees with how the fake picks an endpoint for a percent-escaped literal", () => {
  const escaped = marked("/api/v1/asks/%6Fpen", "escaped");
  const plain = marked("/api/v1/asks/open", "plain");
  const answer = respond([escaped, plain], world(), ask("GET", "/api/v1/asks/open"));

  expect(answer).toHaveProperty("body");
  const plainAnswers = Bun.deepEquals(answer, answers({ mark: "plain" }));
  expect(hiddenEndpoints([escaped, plain]).length).toBe(plainAnswers ? 0 : 1);
});

test("an endpoint listed again later is judged where it first answers, and each hidden entry gets its own row", () => {
  const first = marked("/api/v1/asks/open", "first");
  const second = marked("/api/v1/asks/open", "second");
  const third = marked("/api/v1/asks/open", "third");

  expect(hiddenEndpoints([agentStates, ...threadEndpoints, agentStates])).toEqual([]);
  expect(
    hiddenEndpoints([first, second, first]).map((line) => line.split(" never answers")[0])
  ).toEqual([
    "GET /api/v1/asks/open (entry 2 of the scenario's endpoints, listed by the scenario itself)",
  ]);
  expect(
    hiddenEndpoints([first, second, third]).map((line) => line.split(" never answers")[0])
  ).toEqual([
    "GET /api/v1/asks/open (entry 2 of the scenario's endpoints, listed by the scenario itself)",
    "GET /api/v1/asks/open (entry 3 of the scenario's endpoints, listed by the scenario itself)",
  ]);
});

test("the advice names replacing only for a group the scenario spreads", () => {
  const ownStates = getEndpoint("/api/v2/agents/states", () => ({}) as never);
  const direct = hiddenEndpoints([agentStates, ownStates], "states");
  const spread = hiddenEndpoints([...threadEndpoints, ownStates], "states");

  expect(hiddenEndpoints([agentStates, ownStates, ...threadEndpoints], "states")[0]).toEndWith(
    "comes before it and takes every request it would. Remove one of the two."
  );
  expect(direct).toHaveLength(1);
  expect(direct[0]).toEndWith(
    "comes before it and takes every request it would. Remove one of the two."
  );
  expect(spread).toHaveLength(1);
  expect(spread[0]).toContain(
    "...replacing(threadEndpoints, <own endpoint>) in place of ...threadEndpoints"
  );
});

test("replacing answers with the scenario's own endpoint in place of the shared one, and nothing is hidden", () => {
  const endpoints = replacing(shellEndpoints, ownInbox);

  expect(inboxOf(endpoints)).toMatchObject({ body: { counts: OWN_COUNTS }, status: 200 });
  expect(hiddenEndpoints(endpoints, "agent-send")).toEqual([]);
  expect(endpoints).toHaveLength(shellEndpoints.length);
  expect(endpoints.filter((endpoint) => !shellEndpoints.includes(endpoint))).toEqual([ownInbox]);
});

test("replacing puts a narrower endpoint before the group's templated one and keeps that one for the rest", () => {
  const open = getEndpoint("/api/v1/asks/open", () => ({ open: true }) as never);
  const endpoints = replacing(threadEndpoints, open);

  expect(respond(endpoints, world(), ask("GET", "/api/v1/asks/open"))).toEqual({
    body: { open: true },
    status: 200,
  });
  expect(respond(endpoints, world(), ask("GET", "/api/v1/asks/a1"))).toEqual({
    unanswered: "ask absent from the fixture",
  });
  expect(hiddenEndpoints(endpoints)).toEqual([]);
});

test("replacing refuses an endpoint that takes no request of the group", () => {
  const sketched = getEndpoint("/api/v2/sketched" as never, () => ({}) as never);

  expect(() => replacing(shellEndpoints, sketched)).toThrow(
    "replacing: GET /api/v2/sketched takes no request an endpoint of the group takes, so it " +
      "replaces nothing; list it beside the group instead"
  );
});

test("the fake prints each hidden endpoint at start and lists it in the report, and a replacing scenario's report lists none", async () => {
  const lines: string[] = [];
  const hiding = startFake({
    endpoints: [...shellEndpoints, ownInbox],
    log: (line) => lines.push(line),
    scenario: "agent-send",
    world: world({ signedInAs: person("alice") }),
  });
  const replaced = startFake({
    endpoints: replacing(shellEndpoints, ownInbox),
    log: (line) => lines.push(line),
    scenario: "agent-send-fixed",
    world: world({ signedInAs: person("alice") }),
  });
  started.push(hiding, replaced);

  expect(lines).toEqual([`fake: hidden endpoint ${AFTER_SHELL}`]);
  const report = await (await fetch(`${hiding.url}/__fake/report`)).json();
  expect(report).toMatchObject({ hidden: [AFTER_SHELL] });
  expect(hiding.hidden).toEqual([AFTER_SHELL]);
  const answered = await fetch(`${replaced.url}/api/v2/me/inbox`);
  expect(answered.status).toBe(200);
  expect(await answered.json()).toMatchObject({ counts: OWN_COUNTS });
  expect(await (await fetch(`${replaced.url}/__fake/report`)).json()).toEqual({
    checked: 1,
    hidden: [],
    offContract: [],
    unanswered: [],
  });
});

test("every scenario bun run ui can start lists no hidden endpoint", () => {
  const names = Object.keys(scenarios);

  expect(names).toContain(DEFAULT_SCENARIO);
  for (const name of names) {
    const make = scenarios[name] as (typeof scenarios)[string];
    expect({ hidden: hiddenEndpoints(make().endpoints, name), name }).toEqual({ hidden: [], name });
  }
});

test("the shared endpoint modules that a message names are the files of endpoints/", () => {
  const files = readdirSync(join(import.meta.dir, "endpoints"))
    .filter((file) => file.endsWith(".ts") && !file.endsWith(".test.ts"))
    .sort();
  expect(Object.keys(SHARED_MODULES)).toEqual(files);
});
