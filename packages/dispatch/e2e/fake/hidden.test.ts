import { afterEach, expect, test } from "bun:test";
import { DISPATCH_AS_OF_HEADER } from "@legion/contracts/dispatch-api-limits";

import { type Ask, type Endpoint, getEndpoint, respond } from "./endpoint";
import { agentStates } from "./endpoints/agents";
import { shellEndpoints } from "./endpoints/shell";
import { threadEndpoints } from "./endpoints/threads";
import { hiddenEndpoints, replacing } from "./hidden";
import { scenarios } from "./scenarios";
import { type Fake, startFake } from "./server";
import { person, world } from "./world";

const started: Fake[] = [];

afterEach(async () => {
  await Promise.all(started.splice(0).map((fake) => fake.stop()));
});

const OWN_COUNTS = { asks_waiting: 7, by_type: {}, needs_you: 7, threads_unread: 0 };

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

const SHELL_INBOX =
  "GET /api/v2/me/inbox of shellEndpoints (e2e/fake/endpoints/shell.ts), myInbox " +
  "(e2e/fake/endpoints/threads.ts)";
const SHELL_ADVICE =
  "To answer with a scenario's own endpoint in place of one of shellEndpoints, list " +
  "...replacing(shellEndpoints, <own endpoint>) where the scenario lists ...shellEndpoints; " +
  "otherwise remove one of the two.";

function ask(method: string, target: string): Ask {
  const url = new URL(target, "http://fake.test");
  return { body: null, method, path: url.pathname, query: url.searchParams };
}

function inboxOf(endpoints: readonly Endpoint[]) {
  return respond(endpoints, world(), ask("GET", "/api/v2/me/inbox"));
}

test("a scenario's own endpoint after a shared one that takes every request it would is named, with how to replace the shared one", () => {
  const endpoints = [...shellEndpoints, ownInbox];

  expect(hiddenEndpoints(endpoints, "agent-send")).toEqual([
    "GET /api/v2/me/inbox listed by scenario agent-send itself never answers: " +
      `${SHELL_INBOX} comes before it in the scenario's endpoints and takes every request it ` +
      `would. ${SHELL_ADVICE}`,
  ]);
  expect(inboxOf(endpoints)).not.toMatchObject({ body: { counts: OWN_COUNTS } });
});

test("a scenario's own endpoint before a shared one hides the shared one, and the check names it", () => {
  expect(hiddenEndpoints([ownInbox, ...shellEndpoints], "agent-send")).toEqual([
    `${SHELL_INBOX} never answers: GET /api/v2/me/inbox listed by scenario agent-send itself ` +
      `comes before it in the scenario's endpoints and takes every request it would. ${SHELL_ADVICE}`,
  ]);
});

test("a templated path hides a literal one listed after it; the reverse order, another method, a partial overlap and one endpoint listed twice hide nothing", () => {
  const any = getEndpoint("/api/v1/asks/{id}", () => ({}) as never);
  const open = getEndpoint("/api/v1/asks/open", () => ({}) as never);
  const write: Endpoint = { ...open, method: "PATCH" };
  const left = getEndpoint("/api/v1/issues/{key}/handoffs", () => [] as never);
  const right = getEndpoint("/api/v1/issues/CORE-1/{part}" as never, () => [] as never);

  expect(hiddenEndpoints([any, open])).toEqual([
    "GET /api/v1/asks/open listed by the scenario itself never answers: GET /api/v1/asks/{id} " +
      "listed by the scenario itself comes before it in the scenario's endpoints and takes every " +
      "request it would. Remove one of the two.",
  ]);
  expect(hiddenEndpoints([open, any])).toEqual([]);
  expect(hiddenEndpoints([any, write])).toEqual([]);
  expect(hiddenEndpoints([left, right])).toEqual([]);
  expect(hiddenEndpoints([agentStates, ...threadEndpoints, agentStates])).toEqual([]);
});

test("replacing answers with the scenario's own endpoint in place of the shared one, and nothing is hidden", () => {
  const endpoints = replacing(shellEndpoints, ownInbox);

  expect(inboxOf(endpoints)).toMatchObject({ body: { counts: OWN_COUNTS } });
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
  const message =
    "GET /api/v2/me/inbox listed by scenario agent-send itself never answers: " +
    `${SHELL_INBOX} comes before it in the scenario's endpoints and takes every request it ` +
    `would. ${SHELL_ADVICE}`;

  expect(lines).toEqual([`fake: hidden endpoint ${message}`]);
  const report = await (await fetch(`${hiding.url}/__fake/report`)).json();
  expect(report).toMatchObject({ hidden: [message] });
  expect(hiding.hidden).toEqual([message]);
  const answered = await (await fetch(`${replaced.url}/api/v2/me/inbox`)).json();
  expect(answered).toMatchObject({ counts: OWN_COUNTS });
  expect(await (await fetch(`${replaced.url}/__fake/report`)).json()).toEqual({
    checked: 1,
    hidden: [],
    offContract: [],
    unanswered: [],
  });
});

test("every scenario bun run ui can start lists no hidden endpoint", () => {
  for (const [name, make] of Object.entries(scenarios)) {
    expect({ hidden: hiddenEndpoints(make().endpoints, name), name }).toEqual({ hidden: [], name });
  }
});
