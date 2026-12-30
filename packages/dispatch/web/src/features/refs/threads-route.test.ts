import { expect, test } from "bun:test";

import { issueOfPage, scopeOfPage, scopeOfProject } from "../search/bar-scope";
import {
  buildIssuePath,
  type IssueRoute,
  type IssueTab,
  issueTabForRoute,
  parseIssuePath,
  routeHasMargin,
  threadsTabOn,
  threadsTabRoute,
  unknownToShell,
} from "./page-routes";
import { buildDispatchReference, parseDispatchReference, referenceRouteFromHref } from "./routes";

const RECORD = "0b6f3c1e-58a4-4d6e-9c41-7f2d8e1a9b30";

test("/issues/<KEY>/threads is the Threads route, and names no record", () => {
  expect(parseIssuePath("/issues/ACME-1/threads")).toEqual({ key: "ACME-1", kind: "threads" });
});

test("/issues/<KEY>/threads/<id> is the Threads route of that record, as the address writes it", () => {
  expect(parseIssuePath(`/issues/ACME-1/threads/${RECORD}`)).toEqual({
    key: "ACME-1",
    kind: "threads",
    record: RECORD,
  });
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

test("each address of today's page opens the tab it opened before the Threads route", () => {
  const tabs: readonly (readonly [string, IssueTab])[] = [
    ["/issues/ACME-1", "spec"],
    ["/issues/ACME-1/spec", "spec"],
    ["/issues/ACME-1/verification", "verification"],
    ["/issues/ACME-1/plan", "plan"],
    ["/issues/ACME-1/steps", "plan"],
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

test("the Threads route opens the Threads tab", () => {
  for (const path of ["/issues/ACME-1/threads", `/issues/ACME-1/threads/${RECORD}`]) {
    const route = parseIssuePath(path);
    if (route === undefined) throw new Error(`${path} names no route`);
    expect(issueTabForRoute(route, undefined), path).toBe("threads");
  }
});

test("today's page knows the Threads route only behind ?threads=1", () => {
  const path = `/issues/ACME-1/threads/${RECORD}`;
  expect(unknownToShell(path, "")).toBe(true);
  expect(unknownToShell(path, "?threads=0")).toBe(true);
  expect(unknownToShell(path, "?threads=1")).toBe(false);
  expect(unknownToShell(path, "?q=x&threads=1")).toBe(false);
  expect(unknownToShell(path, "", true)).toBe(false);
  expect(unknownToShell("/issues/ACME-1/conversation", "")).toBe(false);
  expect(threadsTabOn("?threads=1")).toBe(true);
  expect(threadsTabOn("?threads=true")).toBe(false);
  expect(threadsTabRoute(path, "?threads=1")).toBe(true);
  expect(threadsTabRoute("/issues/ACME-1/conversation", "?threads=1")).toBe(false);
  expect(threadsTabRoute(path, "")).toBe(false);
});

test("behind ?threads=1 the Threads route keeps its issue's search scope and project, and like the Inbox draws no margin", () => {
  const path = `/issues/ACME-1/threads/${RECORD}`;
  expect(routeHasMargin(path, "?threads=1")).toBe(false);
  expect(issueOfPage(path, "?threads=1")).toBe("ACME-1");
  expect(scopeOfPage(path, "?threads=1", undefined, [])).toBe("ACME-1");
  expect(scopeOfProject(path, "?threads=1")).toBe("the project ACME");
  expect(issueOfPage(path, "")).toBeUndefined();
  expect(scopeOfPage(path, "", undefined, [])).toBeUndefined();
  expect(scopeOfProject(path, "")).toBeUndefined();
});

test("a Threads tab the tree draws, with no ?threads=1, keeps its issue's search scope and project", () => {
  const path = `/issues/ACME-1/threads/${RECORD}`;
  expect(unknownToShell(path, "", false, true)).toBe(false);
  expect(issueOfPage(path, "", false, true)).toBe("ACME-1");
  expect(scopeOfPage(path, "", undefined, [], false, true)).toBe("ACME-1");
  expect(scopeOfProject(path, "", false, true)).toBe("the project ACME");
});
