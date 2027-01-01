import { afterEach, expect, test } from "bun:test";
import { DISPATCH_AS_OF_HEADER } from "@legion/contracts/dispatch-api-limits";

import { readDocument, routeTable } from "./contract";
import type { Endpoint } from "./endpoint";
import { shellEndpoints } from "./endpoints/shell";
import { replacing } from "./hidden";
import { missingHeader, REQUIRED_HEADERS } from "./required-headers";
import { type Fake, startFake } from "./server";
import { person, world } from "./world";

const started: Fake[] = [];

afterEach(async () => {
  await Promise.all(started.splice(0).map((fake) => fake.stop()));
});

const AS_OF = "2027-01-01T00:00:00Z";
const INBOX_WITHOUT_AS_OF =
  "GET /api/v2/me/inbox 200: the answer has no Dispatch-As-Of header, which Dispatch sends on " +
  "GET /api/v2/me/inbox and without which the page fails the read";

function inbox(headers: Record<string, string>): Endpoint {
  return {
    answer: () => ({
      body: {
        counts: { asks_waiting: 0, by_type: {}, needs_you: 0, threads_unread: 0 },
        items: [],
        total: 0,
      },
      headers,
      status: 200,
    }),
    method: "GET",
    path: "/api/v2/me/inbox",
    queries: ["shape"],
  };
}

test("an Inbox answer without Dispatch-As-Of is named with its route and header; one with it, a refusal and another route are not", () => {
  expect(missingHeader("GET", "/api/v2/me/inbox", 200, new Headers())).toBe(INBOX_WITHOUT_AS_OF);
  expect(
    missingHeader("GET", "/api/v2/me/inbox", 200, new Headers({ [DISPATCH_AS_OF_HEADER]: AS_OF }))
  ).toBeUndefined();
  expect(missingHeader("GET", "/api/v2/me/inbox", 401, new Headers())).toBeUndefined();
  expect(missingHeader("POST", "/api/v2/me/inbox", 200, new Headers())).toBeUndefined();
  expect(missingHeader("GET", "/api/v2/me/inbox/extra", 200, new Headers())).toBeUndefined();
});

test("a comment body answer needs a strong ETag, as the page reads it", () => {
  const path = "/api/v2/comments/c1/body";
  const without =
    "GET /api/v2/comments/c1/body 200: the answer has no strong ETag header, which Dispatch " +
    "sends on GET /api/v2/comments/{id}/body and without which the page fails the read";

  expect(missingHeader("GET", path, 200, new Headers())).toBe(without);
  expect(missingHeader("GET", path, 200, new Headers({ etag: 'W/"3"' }))).toBe(without);
  expect(missingHeader("GET", path, 200, new Headers({ etag: '"3-abc"' }))).toBeUndefined();
});

test("each header the fake requires is on a route and method Dispatch's contract declares", () => {
  const routes = routeTable(readDocument("dispatch-openapi-v2.json"));

  expect(REQUIRED_HEADERS.length).toBeGreaterThan(0);
  for (const { method, route } of REQUIRED_HEADERS) {
    expect({
      declared: routes.some(
        (held) => held.route === route && held.methods.has(method.toLowerCase())
      ),
      route,
    }).toEqual({ declared: true, route });
  }
});

test("the fake lists an Inbox answer without Dispatch-As-Of in offContract, and the page still gets it", async () => {
  const lines: string[] = [];
  const bare = startFake({
    endpoints: replacing(shellEndpoints, inbox({})),
    log: (line) => lines.push(line),
    world: world({ signedInAs: person("alice") }),
  });
  const timed = startFake({
    endpoints: replacing(shellEndpoints, inbox({ [DISPATCH_AS_OF_HEADER]: AS_OF })),
    log: (line) => lines.push(line),
    world: world({ signedInAs: person("alice") }),
  });
  const shell = startFake({ endpoints: shellEndpoints, log: () => {}, world: world() });
  started.push(bare, timed, shell);

  const sent = await fetch(`${bare.url}/api/v2/me/inbox`);
  await fetch(`${timed.url}/api/v2/me/inbox`);
  await fetch(`${shell.url}/api/v2/me/inbox?shape=counts`);

  expect(sent.status).toBe(200);
  expect(sent.headers.get(DISPATCH_AS_OF_HEADER)).toBeNull();
  expect(await (await fetch(`${bare.url}/__fake/report`)).json()).toEqual({
    checked: 1,
    hidden: [],
    offContract: [INBOX_WITHOUT_AS_OF],
    unanswered: [],
  });
  expect(lines).toEqual([`fake: off contract ${INBOX_WITHOUT_AS_OF}`]);
  expect(timed.offContract).toEqual([]);
  expect(shell.offContract).toEqual([]);
  expect(shell.checked()).toBe(1);
});
