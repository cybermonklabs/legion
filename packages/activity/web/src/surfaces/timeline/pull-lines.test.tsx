import { expect, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import {
  type PullLine,
  type PullLines,
  pullLinesPath,
} from "../../../../server/surfaces/timeline/pull-lines-contract";
import type { Receipt, Selection } from "../../../../shared/contract";
import type { IssueRow, RoleRow, SessionRow } from "../../../../shared/timeline";
import { registerDom } from "../../../test/dom";
import type { Target } from "./inspector";

const { render, within } = await registerDom("http://activity.test/");
// The inspector imports React DOM, which must load after the DOM registration above.
const { Inspector, transcriptPages } = await import("./inspector");

const span = { from: "2026-12-22T21:00:00.000Z", to: "2026-12-23T21:00:00.000Z" };
const selection: Selection = { scope: { kind: "roots", roots: ["DEMO-1"] }, window: span };
const receipt: Receipt = {
  ...selection,
  window: span,
  label: "DEMO-1",
  generation: "generation-1",
  publishedAt: "2026-12-23T21:00:00.000Z",
  coverage: [],
  refreshError: null,
};
const issue: IssueRow = {
  key: "DEMO-2",
  title: "Ship the widgets",
  status: "in_progress",
  sessions: 1,
  buckets: [0],
  timeByState: null,
  timeByPart: null,
  partialWorkSessions: 0,
  activityThrough: null,
  marks: [],
};
const role: RoleRow = {
  role: "implementer",
  sessions: 1,
  buckets: [0],
  timeByState: null,
  timeByPart: null,
  partialWorkSessions: 0,
  activityThrough: null,
};
const session: SessionRow = {
  host: "host-a",
  sessionId: "session-a",
  title: "Ship the widgets",
  startedAt: "2026-12-23T07:00:00.000Z",
  endedAt: "2026-12-23T12:00:00.000Z",
  evidence: ["claim"],
  buckets: [0],
  timeByState: null,
  timeByPart: null,
  partialWorkSessions: 0,
  activityThrough: null,
};
const group = { kind: "issue", key: issue.key, row: issue } as const;

const repo = "example/widgets";
const head = "1".repeat(40);
const older = "9".repeat(40);
const base: PullLine = {
  repo,
  number: 1,
  title: "Add the widget",
  titleReason: null,
  href: `https://github.com/${repo}/pull/1`,
  issues: ["DEMO-2"],
  state: "open",
  stateReason: null,
  head: { sha: head, short: head.slice(0, 7), href: `https://github.com/${repo}/commit/${head}` },
  headReason: null,
  checks: {
    verdict: "passing",
    failing: [],
    running: [],
    since: "2026-12-23T10:30:00.000Z",
    reason: null,
  },
  approval: {
    verdict: "approved",
    by: "alice",
    at: "2026-12-23T11:00:00.000Z",
    commit: head.slice(0, 7),
    href: `https://github.com/${repo}/pull/1#pullrequestreview-101`,
    reason: null,
  },
  queue: {
    state: "waiting",
    action: "enqueued",
    detail: null,
    since: null,
    sinceReason: "GitHub's queue record does not give the time the pull request entered the queue.",
    recordedAt: "2026-12-23T12:00:00.000Z",
    reason: null,
  },
  reason: null,
};
const lines: PullLine[] = [
  base,
  {
    ...base,
    number: 2,
    title: "Fix the widget",
    href: `https://github.com/${repo}/pull/2`,
    checks: {
      verdict: "failing",
      failing: [
        {
          name: "test",
          outcome: "failure",
          href: `https://github.com/${repo}/actions/runs/500/job/22`,
        },
        { name: "types", outcome: "timed_out", href: null },
      ],
      running: [],
      since: "2026-12-23T11:00:00.000Z",
      reason: null,
    },
    approval: {
      verdict: "approved_older",
      by: "bob",
      at: "2026-12-23T09:30:00.000Z",
      commit: older.slice(0, 7),
      href: `https://github.com/${repo}/pull/2#pullrequestreview-201`,
      reason: null,
    },
    queue: {
      state: "not_waiting",
      action: "dequeued",
      detail: "CI_FAILURE",
      since: null,
      sinceReason: null,
      recordedAt: "2026-12-23T11:05:00.000Z",
      reason: null,
    },
  },
  {
    ...base,
    number: 3,
    title: "Build the widget",
    href: `https://github.com/${repo}/pull/3`,
    state: "draft",
    checks: {
      verdict: "running",
      failing: [],
      running: [{ name: "build", outcome: null, href: null }],
      since: "2026-12-23T11:30:00.000Z",
      reason:
        "The store keeps only each check's newest status, so 1 started check has no state recorded at this time.",
    },
    approval: {
      verdict: "changes_requested",
      by: "carol",
      at: "2026-12-23T12:30:00.000Z",
      commit: head.slice(0, 7),
      href: `https://github.com/${repo}/pull/3#pullrequestreview-301`,
      reason: null,
    },
    queue: {
      state: "no_record",
      action: null,
      detail: null,
      since: null,
      sinceReason: null,
      recordedAt: null,
      reason: "The saved records hold no merge queue or auto-merge action for this pull request.",
    },
  },
  {
    ...base,
    number: 6,
    title: null,
    titleReason: "The saved pull request records hold no title.",
    href: `https://github.com/${repo}/pull/6`,
    state: null,
    stateReason: "No pull state record is saved at or before this time.",
    head: null,
    headReason: "The saved pull state records do not name the current head.",
    checks: {
      verdict: "none",
      failing: [],
      running: [],
      since: null,
      reason: "The saved pull state records do not name the current head, so no check matches it.",
    },
    approval: {
      verdict: "none",
      by: null,
      at: null,
      commit: null,
      href: null,
      reason: "No approval is in the saved review records.",
    },
    queue: {
      state: "no_record",
      action: null,
      detail: null,
      since: null,
      sinceReason: null,
      recordedAt: null,
      reason: "The saved records hold no merge queue or auto-merge action for this pull request.",
    },
    reason: "Activity has not read this pull request's GitHub records yet.",
  },
];

function page(target: PullLines["target"], rule: string): PullLines {
  return {
    receipt,
    observedAt: "2026-12-23T21:00:00.000Z",
    target,
    rule,
    notes: ["The store could not verify that it has every pull request credit."],
    rows: lines,
    next: null,
  };
}

function renderInspector(target: Target, pulls: Record<string, string>, data: PullLines) {
  const client = new QueryClient({
    defaultOptions: { queries: { staleTime: Infinity, retry: false } },
  });
  client.setQueryData([pullLinesPath, selection, { ...pulls, generation: receipt.generation }], {
    pages: [data],
    pageParams: [null],
  });
  if (target.kind === "session")
    client.setQueryData(transcriptPages(target, selection, receipt).queryKey, {
      pages: [{ receipt, entries: { rows: [], next: null } }],
      pageParams: [null],
    });
  render(
    <QueryClientProvider client={client}>
      <Inspector
        target={target}
        selection={selection}
        receipt={receipt}
        initialTab="summary"
        backLabel="Back to Timeline"
        close={() => undefined}
        headingRef={null}
        reload={() => undefined}
        ask={() => undefined}
      />
    </QueryClientProvider>
  );
  return within(document.body);
}

function field(pull: number, name: string) {
  const line = document.querySelector(`[data-pull="${repo}#${pull}"]`);
  if (!line) throw new Error(`No line for #${pull}.`);
  return {
    value: line.querySelector(`[data-value="${name}"]`)?.textContent ?? null,
    reasons: [...line.querySelectorAll(`[data-reason="${name}"]`)].map((node) => node.textContent),
    links: [...line.querySelectorAll(`[data-value="${name}"] a`)].map((node) =>
      node.getAttribute("href")
    ),
  };
}

/** Each field's words and reasons, as both the issue and the session detail must show them. */
function expectFields() {
  expect(field(1, "state").value).toBe("Open");
  expect(field(3, "state").value).toBe("Draft");
  expect(field(6, "state")).toMatchObject({
    value: "Not recorded",
    reasons: ["No pull state record is saved at or before this time."],
  });
  expect(field(1, "head")).toMatchObject({
    value: head.slice(0, 7),
    links: [`https://github.com/${repo}/commit/${head}`],
  });
  expect(field(6, "head")).toMatchObject({
    value: "Not recorded",
    reasons: ["The saved pull state records do not name the current head."],
  });
  expect(field(1, "checks").value).toBe("Passing since 23 Dec, 10:30 UTC");
  expect(field(2, "checks")).toMatchObject({
    value: "Failing since 23 Dec, 11:00 UTC: test, types (timed out)",
    links: [`https://github.com/${repo}/actions/runs/500/job/22`],
  });
  expect(field(3, "checks")).toMatchObject({
    value: "Running since 23 Dec, 11:30 UTC: build",
    reasons: [
      "The store keeps only each check's newest status, so 1 started check has no state recorded at this time.",
    ],
  });
  expect(field(6, "checks")).toMatchObject({
    value: "None recorded",
    reasons: ["The saved pull state records do not name the current head, so no check matches it."],
  });
  expect(field(1, "approval")).toMatchObject({
    value: "Approved by alice at 23 Dec, 11:00 UTC",
    links: [`https://github.com/${repo}/pull/1#pullrequestreview-101`],
  });
  expect(field(2, "approval").value).toBe(
    `None on this head. bob approved an older commit ${older.slice(0, 7)} at 23 Dec, 09:30 UTC.`
  );
  expect(field(3, "approval").value).toBe("Changes requested by carol at 23 Dec, 12:30 UTC");
  expect(field(6, "approval")).toMatchObject({
    value: "None on this head",
    reasons: ["No approval is in the saved review records."],
  });
  expect(field(1, "queue")).toMatchObject({
    value: "Waiting in the queue. Record received 23 Dec, 12:00 UTC.",
    reasons: ["GitHub's queue record does not give the time the pull request entered the queue."],
  });
  expect(field(2, "queue").value).toBe(
    "Not waiting: removed from the queue (ci failure). Record received 23 Dec, 11:05 UTC."
  );
  expect(field(3, "queue")).toMatchObject({
    value: "No queue record",
    reasons: ["The saved records hold no merge queue or auto-merge action for this pull request."],
  });
  // The field reads GitHub's merge queue and auto-merge only, and says so in its label.
  expect(
    document.querySelector(`[data-pull="${repo}#1"] [data-field="queue"] dt`)?.textContent
  ).toBe("GitHub merge queue");
  expect(field(6, "title").reasons).toEqual(["The saved pull request records hold no title."]);
  expect(field(6, "line").reasons).toEqual([
    "Activity has not read this pull request's GitHub records yet.",
  ]);
  // One line: the link and every field's verdict share one row; reasons stand below it, named.
  const line = document.querySelector(`[data-pull="${repo}#6"]`);
  const row = line?.querySelector(":scope > dl");
  expect(row?.querySelector(`a[href="https://github.com/${repo}/pull/6"]`)).not.toBeNull();
  expect(
    [...(row?.querySelectorAll("[data-field]") ?? [])].map((node) =>
      node.getAttribute("data-field")
    )
  ).toEqual(["state", "head", "checks", "approval", "queue"]);
  expect(row?.querySelector("[data-reason]")).toBeNull();
  expect(line?.querySelector(':scope > ul [data-reason="head"]')?.parentElement?.textContent).toBe(
    "Head: The saved pull state records do not name the current head."
  );
}

// Fails if the issue detail drops a field of a line, its reason, or its link.
test("issue detail shows one line per pull request with each field and its reason", () => {
  const view = renderInspector(
    { kind: "group", group },
    { issue: issue.key },
    page({ kind: "issue", issue: issue.key }, "The pull requests that Dispatch credits to DEMO-2.")
  );
  const section = within(view.getByRole("region", { name: "Pull requests" }));
  expect(section.getByRole("link", { name: "#1 Add the widget" }).getAttribute("href")).toBe(
    `https://github.com/${repo}/pull/1`
  );
  expect(section.getByRole("link", { name: "#6" })).toBeDefined();
  expect(
    section.getByText(
      /The pull requests that Dispatch credits to DEMO-2\. As of 23 Dec, 21:00 UTC\./
    )
  ).toBeDefined();
  expect(
    section.getByText("The store could not verify that it has every pull request credit.")
  ).toBeDefined();
  expectFields();
});

// Fails if the session detail drops the lines, the claims they come from, or the credited issues.
test("session detail shows the lines of the issues the session claimed", () => {
  const rule =
    "No saved record names the session that opened or pushed a pull request, so this list holds the pull requests Dispatch credits to the issues this session claimed.";
  const view = renderInspector(
    { kind: "session", group, role, session },
    { session: session.sessionId },
    page(
      {
        kind: "session",
        session: session.sessionId,
        claims: [{ issue: "DEMO-2", at: "2026-12-23T07:00:00.000Z" }],
      },
      rule
    )
  );
  const section = within(view.getByRole("region", { name: "Pull requests" }));
  expect(section.getByText(new RegExp(`^${rule.replace(/[.]/g, "\\.")}`))).toBeDefined();
  expect(section.getByText("Claimed: DEMO-2 (23 Dec, 07:00 UTC).")).toBeDefined();
  expect(section.getAllByText(`${repo} · credited to DEMO-2`)).toHaveLength(lines.length);
  expectFields();
});

// Fails if a role, which has no pull requests of its own, shows the section.
test("role detail shows no pull request section", () => {
  const view = renderInspector(
    { kind: "role", group, role },
    { issue: issue.key },
    page({ kind: "issue", issue: issue.key }, "unused")
  );
  expect(view.queryByRole("region", { name: "Pull requests" })).toBeNull();
});

// Fails if an experiment's session, whose inspector shows no issue facts, shows the section.
test("an experiment session's detail shows no pull request section", () => {
  const experiment = {
    kind: "experiment",
    key: "exp-alpha",
    row: {
      id: "exp-alpha",
      sessions: 1,
      buckets: [0],
      timeByState: null,
      timeByPart: null,
      partialWorkSessions: 0,
      activityThrough: null,
      marks: [],
    },
  } as const satisfies Target["group"];
  const view = renderInspector(
    { kind: "session", group: experiment, role, session },
    { session: session.sessionId },
    page({ kind: "session", session: session.sessionId, claims: [] }, "unused")
  );
  expect(view.getByText("Recorded from")).toBeDefined();
  expect(view.queryByRole("region", { name: "Pull requests" })).toBeNull();
});
