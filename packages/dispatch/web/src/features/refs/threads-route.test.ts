/**
 * Threads' address (dispatch://INFRA-6935; content CH-5, SF-11, U3). The list's view rides in the
 * query of `/issues/<KEY>/threads` and of `/issues/<KEY>/threads/<id>`: `parseIssuePath(pathname,
 * search)` reads it into the `threads` arm of `IssueRoute` (`ThreadsRoute`, `page-routes.ts`), and
 * `buildIssuePath` writes it back with `lib/page-address.ts`'s kinds, as
 * `features/inbox/inbox-route.ts` reads and writes the Inbox's. Each parameter is absent while it
 * holds its default, a word this build does not know is dropped, and another page's parameter
 * (the new page's `issue_page`) names nothing. The builder writes them in this order:
 *
 * - `choice` (the route's `choice`): `waiting`, `mine`, `all` or `agents`, the switch's four parts
 *   (CH-1). No part is a default: while it is absent the view picks one (CH-2), so each is written.
 * - `q` (`q`): the search's words as typed, neither trimmed nor cut (SF-2); absent while empty.
 * - `kind` (`filters.kind`): a comma list of `question`, `approval`, `decision`, `comment`,
 *   `text` (Comment on text), `message` and `note` (SF-5).
 * - `state` (`filters.state`): a comma list of `open`, `answered` and `closed` (Closed without an
 *   answer) (SF-6).
 * - `with` (`filters.with`): one login or agent session id, as the routes' `author` takes it
 *   (SF-7); of a longer list the first stays.
 * - `sort` (`sort`): `started`; absent is `activity`, Last activity (SF-9).
 * - `order` (`order`): `oldest`; absent is `newest`, Newest first (SF-9).
 *
 * A filter's values are trimmed and kept in the order written; a repeat, an empty item and a word
 * outside the field's values are dropped; a field named twice is read as all of its lists; and a
 * field with no value is absent. The thread order is the reader's preference and stays out of the
 * address (U3).
 */
import { expect, test } from "bun:test";

import {
  buildIssuePath,
  type IssueRoute,
  type IssueTab,
  issueTabForRoute,
  parseIssuePath,
  type ThreadsRoute,
} from "./page-routes";
import { buildDispatchReference, parseDispatchReference, referenceRouteFromHref } from "./routes";

// Threads' addresses (dispatch://INFRA-5704/spec#b-r-addresses, R12): `/issues/<KEY>/threads` is
// the list, and `/issues/<KEY>/threads/<id>` a record of it. Both are pages of the new issue page
// alone, which no reader of text reads as a reference, and no tab of today's page.

/** A record's id as the server writes one. */
const RECORD = "0b6f3c1e-58a4-4d6e-9c41-7f2d8e1a9b30";
/** An agent's session id, as With names an agent. */
const AGENT = "7d2a9c4e-1f3b-4c8d-9e6a-2b5f8c1d3e70";

const THREADS = { key: "ACME-1", kind: "threads" } as const;
const LIST = "/issues/ACME-1/threads";
const OPEN = `${LIST}/${RECORD}`;

/** The route an address names, its path and its query read as the browser hands them over. */
function routeAt(address: string): IssueRoute | undefined {
  const url = new URL(address, "https://dispatch.test");
  return parseIssuePath(url.pathname, url.search);
}

test("/issues/<KEY>/threads is the Threads route, and names no record", () => {
  expect(parseIssuePath("/issues/ACME-1/threads")).toEqual({ key: "ACME-1", kind: "threads" });
});

test("/issues/<KEY>/threads/<id> is the Threads route of that record, as the address writes it", () => {
  expect(parseIssuePath(`/issues/ACME-1/threads/${RECORD}`)).toEqual({
    key: "ACME-1",
    kind: "threads",
    record: RECORD,
  });
  // The id is the address's own, decoded; the view says whether it names a record (R12).
  expect(parseIssuePath("/issues/ACME-1/threads/not%20a%20uuid")).toEqual({
    key: "ACME-1",
    kind: "threads",
    record: "not a uuid",
  });
  for (const path of ["/issues/ACME-1/threads/", `/issues/ACME-1/threads/${RECORD}/more`]) {
    expect(parseIssuePath(path), `${path} names a route`).toBeUndefined();
  }
});

test("the Threads route builds its own path back, with and without a record", () => {
  for (const path of ["/issues/ACME-1/threads", `/issues/ACME-1/threads/${RECORD}`]) {
    const route = parseIssuePath(path);
    if (route === undefined) throw new Error(`${path} names no route`);
    expect(buildIssuePath(route)).toBe(path);
  }
  expect(buildIssuePath({ key: "ACME-1", kind: "threads", record: "a/b" })).toBe(
    "/issues/ACME-1/threads/a%2Fb"
  );
});

test("dispatch://<KEY>/threads and Threads' pages read in text as no reference", () => {
  // The server's `text` indexes neither form, so neither cites anything here, as Dashboard's
  // page cites nothing.
  for (const reference of ["dispatch://ACME-1/threads", `dispatch://ACME-1/threads/${RECORD}`]) {
    expect(parseDispatchReference(reference), reference).toBeUndefined();
  }
  for (const path of ["/issues/ACME-1/threads", `/issues/ACME-1/threads/${RECORD}`]) {
    expect(
      referenceRouteFromHref(`https://dispatch.test${path}`, ["https://dispatch.test"]),
      path
    ).toBeUndefined();
  }
});

test("the Threads route's own reference is the issue", () => {
  expect(buildDispatchReference({ key: "ACME-1", kind: "threads" })).toBe("dispatch://ACME-1");
  expect(buildDispatchReference({ key: "ACME-1", kind: "threads", record: RECORD })).toBe(
    "dispatch://ACME-1"
  );
});

// R18: each address today's page answers keeps the tab it opened, so the threads route changes
// nothing that today's page draws for them.
test("each address of today's page opens the tab it opened before the Threads route", () => {
  const tabs: readonly (readonly [string, IssueTab])[] = [
    ["/issues/ACME-1", "spec"],
    ["/issues/ACME-1/spec", "spec"],
    ["/issues/ACME-1/verification", "verification"],
    ["/issues/ACME-1/plan", "plan"],
    ["/issues/ACME-1/steps", "steps"],
    ["/issues/ACME-1/activity", "activity"],
    ["/issues/ACME-1/children", "children"],
    ["/issues/ACME-1/artifacts", "artifacts"],
    ["/issues/ACME-1/collaborators", "collaborators"],
    ["/issues/ACME-1/conversation", "conversation"],
    ["/issues/ACME-1/decisions", "decisions"],
    ["/issues/ACME-1/dashboard", "dashboard"],
    ["/issues/ACME-1/artifacts/notes-md", "artifacts"],
    ["/issues/ACME-1/asks/ask-1", "conversation"],
    ["/issues/ACME-1/comments/comment-1", "conversation"],
    ["/issues/ACME-1/messages/message-1", "conversation"],
  ];
  for (const [path, tab] of tabs) {
    const route: IssueRoute | undefined = parseIssuePath(path);
    if (route === undefined) throw new Error(`${path} names no route`);
    expect(issueTabForRoute(route, undefined), path).toBe(tab);
  }
});

// Threads' own preset control (`issue-address.ts`), Dashboard's "Open the whole thread" link and
// the outline's `/messages/<id>` fallback build a bare address, which opens every default.
test("a bare Threads address, with or without a record, parses to every default", () => {
  expect(routeAt(LIST)).toEqual(THREADS);
  expect(routeAt(OPEN)).toEqual({ ...THREADS, record: RECORD });
  expect(routeAt(`${LIST}?issue_page=new`)).toEqual(THREADS);
  expect(routeAt(`${OPEN}?q=&kind=&state=&with=&sort=activity&order=newest`)).toEqual({
    ...THREADS,
    record: RECORD,
  });
  expect(
    buildIssuePath({
      ...THREADS,
      filters: { kind: [], state: [], with: [] },
      order: "newest",
      q: "",
      sort: "activity",
    })
  ).toBe(LIST);
});

test("the choice rides in the address under each of its four parts, and an unknown one is dropped", () => {
  for (const choice of ["waiting", "mine", "all", "agents"] as const) {
    expect(buildIssuePath({ ...THREADS, choice })).toBe(`${LIST}?choice=${choice}`);
    expect(routeAt(`${LIST}?choice=${choice}`)).toEqual({ ...THREADS, choice });
    expect(buildIssuePath({ ...THREADS, choice, record: RECORD })).toBe(`${OPEN}?choice=${choice}`);
    expect(routeAt(`${OPEN}?choice=${choice}`)).toEqual({ ...THREADS, choice, record: RECORD });
  }
  expect(buildIssuePath({ ...THREADS, q: "ship" })).toBe(`${LIST}?q=ship`);
  expect(routeAt(`${LIST}?choice=later&q=ship`)).toEqual({ ...THREADS, q: "ship" });
  expect(routeAt(`${LIST}?choice=All&q=ship`)).toEqual({ ...THREADS, q: "ship" });
});

test("the search rides in the address as typed, and is absent while empty", () => {
  expect(buildIssuePath({ ...THREADS, q: "two words" })).toBe(`${LIST}?q=two+words`);
  expect(routeAt(`${LIST}?q=two+words`)).toEqual({ ...THREADS, q: "two words" });
  // Neither trimmed nor cut: a reader mid-word has a trailing space, part of what they typed.
  expect(routeAt(`${LIST}?q=two+`)).toEqual({ ...THREADS, q: "two " });
  // The phrase, OR and -word forms the thread pages read (SF-2) come back whole.
  const words = '"store aware" OR migrate -legacy';
  expect(routeAt(buildIssuePath({ ...THREADS, q: words, record: RECORD }))).toEqual({
    ...THREADS,
    q: words,
    record: RECORD,
  });
  expect(routeAt(`${LIST}?q=&choice=mine`)).toEqual({ ...THREADS, choice: "mine" });
  expect(buildIssuePath({ ...THREADS, choice: "mine", q: "" })).toBe(`${LIST}?choice=mine`);
});

test("Kind rides in the address as one comma list of the seven kinds, dropping a word it does not know", () => {
  const kinds = ["question", "approval", "decision", "comment", "text", "message", "note"] as const;
  for (const kind of kinds) {
    expect(buildIssuePath({ ...THREADS, filters: { kind: [kind] } })).toBe(`${LIST}?kind=${kind}`);
    expect(routeAt(`${LIST}?kind=${kind}`)).toEqual({ ...THREADS, filters: { kind: [kind] } });
  }
  expect(
    buildIssuePath({ ...THREADS, filters: { kind: ["question", "text"] }, record: RECORD })
  ).toBe(`${OPEN}?kind=question%2Ctext`);
  expect(routeAt(`${OPEN}?kind=question,text`)).toEqual({
    ...THREADS,
    filters: { kind: ["question", "text"] },
    record: RECORD,
  });
  expect(routeAt(`${LIST}?kind=+note+,,note,rumour&kind=decision`)).toEqual({
    ...THREADS,
    filters: { kind: ["note", "decision"] },
  });
  expect(routeAt(`${LIST}?kind=rumour&q=ship`)).toEqual({ ...THREADS, q: "ship" });
});

test("State rides in the address as one comma list of open, answered and closed", () => {
  for (const state of ["open", "answered", "closed"] as const) {
    expect(buildIssuePath({ ...THREADS, filters: { state: [state] } })).toBe(
      `${LIST}?state=${state}`
    );
    expect(routeAt(`${LIST}?state=${state}`)).toEqual({ ...THREADS, filters: { state: [state] } });
  }
  expect(
    buildIssuePath({ ...THREADS, filters: { state: ["open", "closed"] }, record: RECORD })
  ).toBe(`${OPEN}?state=open%2Cclosed`);
  expect(routeAt(`${OPEN}?state=open,closed`)).toEqual({
    ...THREADS,
    filters: { state: ["open", "closed"] },
    record: RECORD,
  });
  expect(routeAt(`${LIST}?state=answered,pending,answered`)).toEqual({
    ...THREADS,
    filters: { state: ["answered"] },
  });
  expect(routeAt(`${LIST}?state=pending&q=ship`)).toEqual({ ...THREADS, q: "ship" });
});

// SF-7: one pick, because each thread page refuses `author` given twice.
test("With rides in the address as one person or agent, as the thread pages' author takes it", () => {
  expect(buildIssuePath({ ...THREADS, filters: { with: ["person-1"] } })).toBe(
    `${LIST}?with=person-1`
  );
  expect(routeAt(`${LIST}?with=person-1`)).toEqual({ ...THREADS, filters: { with: ["person-1"] } });
  expect(buildIssuePath({ ...THREADS, filters: { with: [AGENT] }, record: RECORD })).toBe(
    `${OPEN}?with=${AGENT}`
  );
  expect(routeAt(`${OPEN}?with=${AGENT}`)).toEqual({
    ...THREADS,
    filters: { with: [AGENT] },
    record: RECORD,
  });
  expect(routeAt(`${LIST}?with=+person-1+`)).toEqual({
    ...THREADS,
    filters: { with: ["person-1"] },
  });
  expect(routeAt(`${LIST}?with=person-1,person-2`)).toEqual({
    ...THREADS,
    filters: { with: ["person-1"] },
  });
  expect(routeAt(`${LIST}?with=+&q=ship`)).toEqual({ ...THREADS, q: "ship" });
});

test("Sort by rides in the address as sort=started, and Last activity is absent", () => {
  expect(buildIssuePath({ ...THREADS, sort: "started" })).toBe(`${LIST}?sort=started`);
  expect(routeAt(`${LIST}?sort=started`)).toEqual({ ...THREADS, sort: "started" });
  expect(buildIssuePath({ ...THREADS, record: RECORD, sort: "started" })).toBe(
    `${OPEN}?sort=started`
  );
  expect(routeAt(`${OPEN}?sort=started`)).toEqual({ ...THREADS, record: RECORD, sort: "started" });
  expect(buildIssuePath({ ...THREADS, q: "ship", sort: "activity" })).toBe(`${LIST}?q=ship`);
  expect(routeAt(`${LIST}?sort=activity&q=ship`)).toEqual({ ...THREADS, q: "ship" });
  expect(routeAt(`${LIST}?sort=replies&q=ship`)).toEqual({ ...THREADS, q: "ship" });
});

test("Sort order rides in the address as order=oldest, and Newest first is absent", () => {
  expect(buildIssuePath({ ...THREADS, order: "oldest" })).toBe(`${LIST}?order=oldest`);
  expect(routeAt(`${LIST}?order=oldest`)).toEqual({ ...THREADS, order: "oldest" });
  expect(buildIssuePath({ ...THREADS, order: "oldest", record: RECORD })).toBe(
    `${OPEN}?order=oldest`
  );
  expect(routeAt(`${OPEN}?order=oldest`)).toEqual({ ...THREADS, order: "oldest", record: RECORD });
  expect(buildIssuePath({ ...THREADS, order: "newest", q: "ship" })).toBe(`${LIST}?q=ship`);
  expect(routeAt(`${LIST}?order=newest&q=ship`)).toEqual({ ...THREADS, q: "ship" });
  expect(routeAt(`${LIST}?order=sideways&q=ship`)).toEqual({ ...THREADS, q: "ship" });
});

// A row's link, Previous and Next thread, and "Back to the list" each keep the list's query, so
// the list comes back as it was (plan v21, the address's readers and writers).
test("every parameter together rides one address in one order, with and without a record", () => {
  const list: ThreadsRoute = {
    ...THREADS,
    choice: "mine",
    filters: { kind: ["question", "note"], state: ["open"], with: ["person-1"] },
    order: "oldest",
    q: "two words",
    sort: "started",
  };
  const query =
    "?choice=mine&q=two+words&kind=question%2Cnote&state=open&with=person-1&sort=started&order=oldest";
  expect(buildIssuePath(list)).toBe(`${LIST}${query}`);
  expect(routeAt(`${LIST}${query}`)).toEqual(list);
  const open: ThreadsRoute = { ...list, record: RECORD };
  expect(buildIssuePath(open)).toBe(`${OPEN}${query}`);
  expect(routeAt(`${OPEN}${query}`)).toEqual(open);
  // Read in any order, the address is written back in the builder's.
  const shuffled =
    "?order=oldest&with=person-1&sort=started&state=open&kind=question,note&q=two+words&choice=mine";
  const read = routeAt(`${OPEN}${shuffled}`);
  if (read === undefined) throw new Error("the shuffled address names no route");
  expect(buildIssuePath(read)).toBe(`${OPEN}${query}`);
});
