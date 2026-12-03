import { expect, test } from "bun:test";
import { QueryClient } from "@tanstack/react-query";

import { issueAsk } from "../features/inbox/inbox-fixture";
import { issue as issueFixture } from "../features/margin/margin-fixture";
import { replyRow } from "../features/threads/replies-fixture";
import { eventRefreshTargets } from "./event-refresh";
import { dismissedThreadsQuery, inboxQuery, inboxThreadsQuery, issueQuery } from "./queries";
import { refreshQueries } from "./query-refresh";
import type { ApprovalGateLine, DispatchEvent, IssueDetails, MyRepliesResponse } from "./types";

const VIEWER = "alice@example.com";
const ISSUE_KEY = "CORE-1";
const SPEC_ID = `${ISSUE_KEY}-spec`;
const APPROVAL_GATE: ApprovalGateLine[] = [
  { approval: { latest_version: 1, state: "awaiting" }, artifact_id: SPEC_ID, step: "spec" },
];

function event(
  type: DispatchEvent["type"],
  payload: Record<string, unknown>,
  overrides: Partial<DispatchEvent> = {}
): DispatchEvent {
  return {
    actor: { id: "planner", kind: "session" },
    created_at: "2026-11-22T00:00:00Z",
    id: 12,
    issue_key: ISSUE_KEY,
    notify: true,
    payload,
    project: "CORE",
    seq: 4,
    type,
    ...overrides,
  } as DispatchEvent;
}

function review(type: "artifact.approved" | "artifact.changes_requested", issue: string) {
  const artifactId = `${issue}-spec`;
  return event(
    type,
    {
      actor: { id: "alice", kind: "user" },
      artifact_id: artifactId,
      ask_id: null,
      kind: "person",
      name: "spec.md",
      reason: type === "artifact.approved" ? null : "Name the rollback path.",
      version: 1,
    },
    { artifact_id: artifactId, issue_key: issue }
  );
}

function version(issue: string) {
  const artifactId = `${issue}-spec`;
  return event(
    "artifact.version",
    { artifact_id: artifactId, name: "spec.md", version: 2 },
    { artifact_id: artifactId, issue_key: issue }
  );
}

function ask(
  type: "ask.opened" | "ask.resolved",
  issue: string,
  { kind = "approval", logins = [] }: { kind?: string; logins?: string[] } = {}
) {
  const opened = issueAsk({
    id: `${issue}-request`,
    issue: { assignee: "alice", key: issue, title: issue },
    issue_key: issue,
    kind,
  });
  return event(
    type,
    {
      ...opened,
      ...(type === "ask.resolved"
        ? { resolution: { reason: "Superseded." }, state: "resolved" }
        : {}),
      thread_logins: logins,
    },
    { issue_key: issue }
  );
}

function projectUpdated(project: string) {
  return event(
    "project.updated",
    {
      created_at: "2026-11-01T00:00:00Z",
      gated_steps: ["criteria", "spec"],
      key: project,
      name: project,
      open_asks: 0,
    },
    { issue_key: null, project }
  );
}

const askRow = issueAsk({ approval_gate: APPROVAL_GATE });

function threadPage(id: string): MyRepliesResponse {
  const row = replyRow(id, { approval_gate: APPROVAL_GATE, project: "CORE" });
  return { as_of: "2026-11-21T00:00:00Z", limit: 0, offset: 0, rows: [row], total: 1 };
}

const EMPTY_THREADS: MyRepliesResponse = { ...threadPage("c1"), rows: [], total: 0 };

/** Check the three actual cache shapes: open asks, Inbox threads and paged Dismissed threads. */
function refreshed(
  event: DispatchEvent,
  { empty = false, issues = [] }: { empty?: boolean; issues?: IssueDetails[] } = {}
) {
  const client = new QueryClient();
  const asks = inboxQuery().queryKey;
  const inbox = inboxThreadsQuery().queryKey;
  const dismissed = dismissedThreadsQuery().queryKey;
  try {
    client.setQueryData(asks, empty ? [] : [askRow]);
    client.setQueryData(inbox, empty ? EMPTY_THREADS : threadPage("c1"));
    client.setQueryData(dismissed, {
      pageParams: [undefined],
      pages: [empty ? EMPTY_THREADS : threadPage("c2")],
    });
    for (const issue of issues) client.setQueryData(issueQuery(issue.key).queryKey, issue);
    refreshQueries(client, eventRefreshTargets(event, VIEWER));
    const stale = (key: readonly unknown[]) => client.getQueryState(key)?.isInvalidated === true;
    return {
      asks: stale(asks),
      dismissed: stale(dismissed),
      inbox: stale(inbox),
      issues: issues.map((issue) => stale(issueQuery(issue.key).queryKey)),
    };
  } finally {
    client.clear();
  }
}

const MOVED = { asks: true, dismissed: true, inbox: true };
const UNCHANGED = { asks: false, dismissed: false, inbox: false };

for (const type of ["artifact.approved", "artifact.changes_requested"] as const) {
  test(`${type} refreshes both reads of rows that hold a row of its issue, and neither for another issue`, () => {
    expect(refreshed(review(type, ISSUE_KEY))).toMatchObject(MOVED);
    expect(refreshed(review(type, "CORE-2"))).toMatchObject(UNCHANGED);
  });
}

test("artifact.version of a gate document refreshes both reads of rows that hold a row of its issue, and neither for another issue", () => {
  expect(refreshed(version(ISSUE_KEY))).toMatchObject(MOVED);
  expect(refreshed(version("CORE-2"))).toMatchObject(UNCHANGED);
});

test("ask.opened of an approval request refreshes both reads of rows of its issue whoever holds a reply, and the Dismissed read of no other issue", () => {
  for (const logins of [[], [VIEWER]]) {
    expect(refreshed(ask("ask.opened", ISSUE_KEY, { logins })), `logins ${logins}`).toMatchObject(
      MOVED
    );
  }
  // The unfiltered ask read can gain a new ask even when that issue has no row yet.
  expect(refreshed(ask("ask.opened", "CORE-2"))).toMatchObject({
    asks: true,
    dismissed: false,
    inbox: false,
  });
});

test("ask.resolved of a request no review decided refreshes both reads of rows of its issue whoever holds a reply, and neither for another issue", () => {
  for (const logins of [[], [VIEWER]]) {
    expect(refreshed(ask("ask.resolved", ISSUE_KEY, { logins })), `logins ${logins}`).toMatchObject(
      MOVED
    );
  }
  expect(refreshed(ask("ask.resolved", "CORE-2"))).toMatchObject(UNCHANGED);
});

test("ask.opened of a question still refreshes the Inbox read whatever it holds", () => {
  const opened = ask("ask.opened", "CORE-2", { kind: "question" });
  expect(refreshed(opened).asks).toBe(true);
  expect(refreshed(opened, { empty: true }).asks).toBe(true);
});

test("moving an issue under a parent refreshes approval on its cached Inbox rows", () => {
  const moved = { ancestors: ["CORE-9"], changed: ["parent"], parent: "CORE-9" };
  expect(refreshed(event("issue.updated", moved))).toMatchObject(MOVED);
  expect(refreshed(event("issue.updated", moved, { issue_key: "CORE-2" }))).toMatchObject(
    UNCHANGED
  );
});

test("project.updated refreshes both reads of rows that hold a row of its project and every issue read of it, and neither of the two reads for another project", () => {
  const core = { ...issueFixture, key: ISSUE_KEY, project: "CORE" };
  expect(refreshed(projectUpdated("CORE"), { issues: [core] })).toEqual({
    ...MOVED,
    issues: [true],
  });
  // The existing default-repository rule refreshes every issue read, even in other projects.
  expect(refreshed(projectUpdated("OTHER"), { issues: [core] })).toEqual({
    ...UNCHANGED,
    issues: [true],
  });
  const unlisted = { ...core, key: "CORE-9" };
  expect(refreshed(projectUpdated("CORE"), { empty: true, issues: [unlisted] })).toEqual({
    ...UNCHANGED,
    issues: [true],
  });
});
