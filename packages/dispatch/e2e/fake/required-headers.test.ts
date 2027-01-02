import { afterEach, expect, test } from "bun:test";
import { DISPATCH_AS_OF_HEADER } from "@legion/contracts/dispatch-api-limits";

import { coveredByContract, readDocument, routeTable } from "./contract";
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

function inboxWithout(path: string, status = 200): string {
  return (
    `GET ${path} ${status}: the answer has no Dispatch-As-Of header, which Dispatch sends on ` +
    "GET /api/v2/me/inbox; the page fails the Inbox read without it. To fix it, add it to the " +
    "answer's headers with the time the answer reads the world at, such as world.at."
  );
}

function bodyWithout(path: string, status = 200): string {
  return (
    `GET ${path} ${status}: the answer has no strong ETag header, which Dispatch sends on ` +
    "GET /api/v2/comments/{id}/body; the page refuses a comment body without one and sends it " +
    "back when it saves an edit. To fix it, add it to the answer's headers as a quoted tag " +
    'without W/, such as "1".'
  );
}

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

function commentBody(headers: Record<string, string>): Endpoint {
  return {
    answer: () => ({
      body: { blocks: null, body: "a reply", id: "c1", indexed: true },
      headers,
      status: 200,
    }),
    method: "GET",
    path: "/api/v2/comments/{id}/body",
  };
}

function fake(endpoints: readonly Endpoint[], lines: string[] = []): Fake {
  const running = startFake({
    endpoints,
    log: (line) => lines.push(line),
    world: world({ signedInAs: person("alice") }),
  });
  started.push(running);
  return running;
}

test("an Inbox answer without Dispatch-As-Of is named with its route, its header and the fix; one with it, a refusal and another route are not", () => {
  const none = new Headers();

  expect(missingHeader("GET", "/api/v2/me/inbox", 200, none)).toBe(
    inboxWithout("/api/v2/me/inbox")
  );
  expect(missingHeader("GET", "/api/v2/me/inbox", 304, none)).toBe(
    inboxWithout("/api/v2/me/inbox", 304)
  );
  expect(
    missingHeader("GET", "/api/v2/me/inbox", 200, new Headers({ [DISPATCH_AS_OF_HEADER]: AS_OF }))
  ).toBeUndefined();
  expect(missingHeader("GET", "/api/v2/me/inbox", 401, none)).toBeUndefined();
  expect(missingHeader("POST", "/api/v2/me/inbox", 200, none)).toBeUndefined();
  expect(missingHeader("GET", "/api/v2/me/inbox/extra", 200, none)).toBeUndefined();
});

test("a comment body answer needs a strong ETag: present, quoted, not weak and of tag characters only", () => {
  const path = "/api/v2/comments/c1/body";

  expect(missingHeader("GET", path, 200, new Headers())).toBe(bodyWithout(path));
  expect(missingHeader("GET", path, 200, new Headers({ etag: 'W/"3"' }))).toBe(bodyWithout(path));
  expect(missingHeader("GET", path, 200, new Headers({ etag: "not-a-tag" }))).toBe(
    bodyWithout(path)
  );
  expect(missingHeader("GET", path, 200, new Headers({ etag: '"a b"' }))).toBe(bodyWithout(path));
  expect(missingHeader("GET", path, 200, new Headers({ etag: '"3-abc"' }))).toBeUndefined();
});

test("each header the fake requires is on a route and method Dispatch's contract declares", () => {
  const routes = routeTable(readDocument("dispatch-api-v2/openapi.json"));

  expect(REQUIRED_HEADERS.length).toBeGreaterThan(0);
  for (const { method, route } of REQUIRED_HEADERS) {
    const declared = routes.some(
      (held) => held.route === route && held.methods.has(method.toLowerCase())
    );
    expect({ declared, route }).toEqual({ declared: true, route });
  }
});

test("the fake lists an Inbox answer without Dispatch-As-Of in offContract, and the page still gets it", async () => {
  const lines: string[] = [];
  const bare = fake(replacing(shellEndpoints, inbox({})), lines);
  const timed = fake(replacing(shellEndpoints, inbox({ [DISPATCH_AS_OF_HEADER]: AS_OF })));
  const shell = fake(shellEndpoints);

  const sent = await fetch(`${bare.url}/api/v2/me/inbox`);
  const kept = await fetch(`${timed.url}/api/v2/me/inbox`);
  const own = await fetch(`${shell.url}/api/v2/me/inbox?shape=counts`);

  expect(sent.status).toBe(200);
  expect(sent.headers.get(DISPATCH_AS_OF_HEADER)).toBeNull();
  expect(await (await fetch(`${bare.url}/__fake/report`)).json()).toEqual({
    checked: 1,
    hidden: [],
    offContract: [inboxWithout("/api/v2/me/inbox")],
    unanswered: [],
  });
  expect(lines).toEqual([`fake: off contract ${inboxWithout("/api/v2/me/inbox")}`]);
  expect([kept.status, kept.headers.get(DISPATCH_AS_OF_HEADER)]).toEqual([200, AS_OF]);
  expect(timed.offContract).toEqual([]);
  expect(own.status).toBe(200);
  expect(own.headers.get(DISPATCH_AS_OF_HEADER)).not.toBeNull();
  expect(shell.offContract).toEqual([]);
  expect(shell.checked()).toBe(1);
});

test("the fake lists a comment body answer without a strong ETag, and not one with it", async () => {
  const bare = fake([commentBody({})]);
  const tagged = fake([commentBody({ etag: '"1"' })]);

  const sent = await fetch(`${bare.url}/api/v2/comments/c1/body`);
  const kept = await fetch(`${tagged.url}/api/v2/comments/c1/body`);

  expect(sent.status).toBe(200);
  expect(bare.offContract).toEqual([bodyWithout("/api/v2/comments/c1/body")]);
  expect([kept.status, kept.headers.get("etag")]).toEqual([200, '"1"']);
  expect(tagged.offContract).toEqual([]);
  expect(tagged.checked()).toBe(1);
});

test("an answer under a percent-escaped API root is read against the contract and the header rules", async () => {
  const bare = fake(replacing(shellEndpoints, inbox({})));

  expect(coveredByContract("/%61pi/v2/me/inbox")).toBe(true);
  expect(coveredByContract("/api%2Fv2/me/inbox")).toBe(false);
  const sent = await fetch(`${bare.url}/%61pi/v%32/me/inbox`);

  expect(sent.status).toBe(200);
  expect(bare.offContract).toEqual([inboxWithout("/%61pi/v%32/me/inbox")]);
  expect(bare.checked()).toBe(1);
});
