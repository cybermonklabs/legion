import { beforeAll, expect, spyOn, test } from "bun:test";
import type { IssueBriefDetail } from "@legion/contracts";
import { QueryClient, QueryObserver } from "@tanstack/react-query";

import { api } from "../api/client";
import { mergeIssue } from "../api/issue-cache";
import { issueBriefQuery, issueQuery } from "../api/queries";
import type { Issue, IssueDetails } from "../api/types";
import { issue as fixture } from "../features/margin/margin-fixture";
import { warmMarkdownRenderer } from "../features/refs/markdown-engine";
import { FIRST_LOAD_ISSUE, firstLoadRecord } from "./first-load-fixtures";

// The rows draw through the shared renderer, whose Markdown engine loads lazily, and they run in
// random order, so the file loads the engine before its first row, whichever row that is.
beforeAll(async () => {
  await warmMarkdownRenderer();
});

function cachedAfterPatch(before: IssueDetails, patch: Partial<IssueDetails>): IssueDetails {
  const queryClient = new QueryClient();
  queryClient.setQueryData(["issue", before.key], before);
  // A PATCH answers the `Issue` fields alone; the route's reach is never among them.
  const {
    route_status: _status,
    route_holder: _holder,
    route_status_reason: _reason,
    ...response
  } = { ...before, ...patch };
  mergeIssue(queryClient, response);
  const cached = queryClient.getQueryData<IssueDetails>(["issue", before.key]);
  if (cached === undefined) throw new Error("the merge dropped the cached issue");
  return cached;
}

const unheld: IssueDetails = { ...fixture, route: "role:sre", route_status: "no_holder" };

test("a PATCH that moves the route drops the old route's status instead of wearing it", () => {
  const cached = cachedAfterPatch(unheld, { route: "role:platform-po" });
  expect(cached.route).toBe("role:platform-po");
  expect(cached.route_status).toBeNull();
  expect(cached.route_holder).toBeNull();
});

test("a PATCH that leaves the route alone keeps its status until the next read", () => {
  const cached = cachedAfterPatch(unheld, { title: "Renamed" });
  expect(cached.title).toBe("Renamed");
  expect(cached.route_status).toBe("no_holder");
});

const refilling: IssueDetails = {
  ...fixture,
  route: "role:sre",
  route_status: "unknown",
  route_status_reason: "refilling",
};

test("a PATCH that moves the route drops why the old route was unknown", () => {
  const cached = cachedAfterPatch(refilling, { route: "role:platform-po" });
  expect(cached.route_status).toBeNull();
  expect(cached.route_status_reason).toBeNull();
});

test("a PATCH that leaves the route alone keeps why it is unknown", () => {
  const cached = cachedAfterPatch(refilling, { title: "Renamed" });
  expect(cached.route_status).toBe("unknown");
  expect(cached.route_status_reason).toBe("refilling");
});

// W35. A read already out when a write changed the issue - a slow GET started before a PATCH - can
// be answered after the PATCH's own answer was put in its place. Its issue is the older one (an
// earlier `updated_at`, read whole: `…00.1Z` is before `…00.123456Z`), so the cache keeps the
// PATCH's; a read that is not older replaces the cached issue as any read does.
test("a slow GET answered after a PATCH leaves the PATCH's answer in place", async () => {
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const read: IssueDetails = { ...fixture, status: "todo", updated_at: "2026-10-01T00:00:00.1Z" };
  const slow = Promise.withResolvers<IssueDetails>();
  const getIssue = spyOn(api, "getIssue")
    .mockResolvedValueOnce(read)
    .mockImplementationOnce(() => slow.promise);
  const observer = new QueryObserver(queryClient, issueQuery(read.key));
  const unsubscribe = observer.subscribe(() => {});
  const cached = () => queryClient.getQueryData<IssueDetails>(["issue", read.key]);
  try {
    await observer.refetch();
    expect(cached()?.status).toBe("todo");

    const refetch = observer.refetch();
    const { artifacts: _artifacts, children: _children, open_asks: _asks, ...issue } = read;
    mergeIssue(queryClient, {
      ...issue,
      status: "done",
      updated_at: "2026-10-01T00:00:00.123456Z",
    });
    slow.resolve(read);
    await refetch;
    expect(cached()).toMatchObject({ status: "done", updated_at: "2026-10-01T00:00:00.123456Z" });

    getIssue.mockResolvedValueOnce({
      ...read,
      status: "done",
      updated_at: "2026-10-01T00:00:00.2Z",
    });
    await observer.refetch();
    expect(cached()).toMatchObject({ status: "done", updated_at: "2026-10-01T00:00:00.2Z" });
  } finally {
    unsubscribe();
    getIssue.mockRestore();
  }
});

// The new issue page reads the issue brief (`issueBriefQuery`, dispatch://INFRA-6679 K2): each
// artifact with its newest version alone. A PATCH's answer lands in that read as in the whole one,
// and the brief read keeps its own artifacts, so it stays brief even where the answer carries the
// whole ones. Both reads are the real server's (`first-load-fixtures.ts`).
test("a PATCH's answer lands in the brief issue read too, which stays brief", () => {
  const whole = firstLoadRecord<IssueDetails>("issue").body;
  const brief = firstLoadRecord<IssueBriefDetail>("issue.artifacts-brief").body;
  const client = new QueryClient();
  client.setQueryData(issueQuery(FIRST_LOAD_ISSUE).queryKey, whole);
  client.setQueryData(issueBriefQuery(FIRST_LOAD_ISSUE).queryKey, brief);
  const { artifacts, children: _children, open_asks: _asks, ...fields } = whole;
  const answer: Issue = Object.assign(
    { ...fields, status: "done", updated_at: "2030-01-01T00:00:00Z" },
    { artifacts }
  );
  mergeIssue(client, answer);
  const cached = client.getQueryData<IssueBriefDetail>(issueBriefQuery(FIRST_LOAD_ISSUE).queryKey);
  expect(cached).toMatchObject({ status: "done", updated_at: "2030-01-01T00:00:00Z" });
  expect(cached?.artifacts).toEqual(brief.artifacts);
  expect(
    (cached?.artifacts ?? []).every(
      (artifact) => (artifact.versions?.length ?? 0) <= 1 && artifact.version_count > 0
    )
  ).toBe(true);
  expect(client.getQueryData<IssueDetails>(issueQuery(FIRST_LOAD_ISSUE).queryKey)).toMatchObject({
    artifacts: whole.artifacts,
    status: "done",
  });
});

// W35 for the brief read: a brief read already out when a PATCH's answer landed answers the issue
// as it was before the write, and the cache keeps the PATCH's answer over it.
test("a slow brief read answered after a PATCH leaves the PATCH's answer in place", async () => {
  const brief = firstLoadRecord<IssueBriefDetail>("issue.artifacts-brief").body;
  const read: IssueBriefDetail = { ...brief, status: "todo", updated_at: "2026-10-01T00:00:00.1Z" };
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const slow = Promise.withResolvers<IssueBriefDetail>();
  const getIssueBrief = spyOn(api, "getIssueBrief")
    .mockResolvedValueOnce(read)
    .mockImplementationOnce(() => slow.promise);
  const observer = new QueryObserver(queryClient, issueBriefQuery(FIRST_LOAD_ISSUE));
  const unsubscribe = observer.subscribe(() => {});
  const cached = () =>
    queryClient.getQueryData<IssueBriefDetail>(issueBriefQuery(FIRST_LOAD_ISSUE).queryKey);
  try {
    await observer.refetch();
    expect(cached()?.status).toBe("todo");
    const refetch = observer.refetch();
    const whole = firstLoadRecord<IssueDetails>("issue").body;
    const { artifacts: _artifacts, children: _children, open_asks: _asks, ...fields } = whole;
    mergeIssue(queryClient, {
      ...fields,
      status: "done",
      updated_at: "2026-10-01T00:00:00.123456Z",
    });
    slow.resolve(read);
    await refetch;
    expect(cached()).toMatchObject({ status: "done", updated_at: "2026-10-01T00:00:00.123456Z" });
    expect(cached()?.artifacts).toEqual(brief.artifacts);
  } finally {
    unsubscribe();
    getIssueBrief.mockRestore();
  }
});
