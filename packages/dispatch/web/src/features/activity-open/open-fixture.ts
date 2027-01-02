import type {
  IssueRow,
  OpenPage,
  OpenRow,
  PageOfIssueRow,
} from "@legion/contracts/dispatch-api-v2";

import type { OpenAnswer } from "./open-read";

export const OPEN_AS_OF = "2027-01-02T05:42:00Z";

export const OPEN_WINDOW = { from: "2026-12-26T05:42:00Z", to: "2027-01-02T05:42:00Z" };

function row(
  key: string,
  title: string,
  open: Pick<OpenRow, "group" | "tone" | "words"> & Partial<OpenRow>
): IssueRow {
  return {
    key,
    open: {
      blockers: [],
      closed_at: null,
      due: null,
      moved_at: null,
      questions: [],
      ...open,
    },
    parent: "ACT-10",
    state:
      open.group === "finished" ? "done" : open.group === "not_started" ? "todo" : "in_progress",
    title,
  };
}

export const OPEN_ROWS: readonly IssueRow[] = [
  row("ACT-11", "Ship the quarterly export (phase two)", {
    due: "2026-12-31",
    group: "late",
    tone: "bad",
    words: "late 1 d · due 31 Dec",
  }),
  row("ACT-12", "Pick the retention window: thirty or ninety days", {
    group: "person",
    questions: ["Which window do we keep?", "Who signs off on the change?"],
    tone: "bad",
    words: "2 questions for dana · 5 h",
  }),
  row("ACT-13", "Name the export columns", {
    group: "person",
    questions: ["Is the old column name still needed?"],
    tone: "bad",
    words: "1 question for lee · 2 h",
  }),
  row("ACT-14", "Move the reader to the new table", {
    blockers: [
      { key: "ACT-20", status: "in_progress", title: "Create the new table - with its indexes" },
      { key: "ACT-21", status: "backlog", title: "Backfill the new table" },
    ],
    group: "blocked",
    tone: "plain",
    words: "waits for ACT-20 (in progress) +1",
  }),
  row("ACT-15", "Fix the flaky export test", {
    group: "moving",
    tone: "work",
    words: "comment 12 min ago · check failed on #41207 · 3 h",
  }),
  row("ACT-16", "Write the migration guide", {
    group: "close",
    tone: "plain",
    words: "waits for review · 3/3 done · quiet 3 d",
  }),
  row("ACT-17", "Rebuild the search index", {
    group: "still",
    tone: "still",
    words: "agent stopped · 40 h",
  }),
  row("ACT-18", "Trim the nightly job", {
    group: "still",
    tone: "bad",
    words: "check failed on #39811 +1 · 10 h",
  }),
  row("ACT-19", "Plan the second export", { group: "not_started", tone: "plain", words: "todo" }),
  row("ACT-22", "Drop the old table", {
    group: "not_started",
    tone: "plain",
    words: "backlog · quiet 5 d",
  }),
  row("ACT-23", "Add the export button", {
    closed_at: "2027-01-01T15:04:00Z",
    group: "finished",
    tone: "plain",
    words: "done 1 Jan 15:04",
  }),
];

export const OPEN_PAGE: OpenPage = {
  as_of: OPEN_AS_OF,
  below: { done: 7, total: 17 },
  counts: {
    agents_at_work: 4,
    blocked: 1,
    close: 1,
    dated: 1,
    earlier: 6,
    finished: 1,
    late: 1,
    moving: 1,
    not_started: 2,
    open: 10,
    person: 2,
    questions: 3,
    still: 2,
  },
  not_started: [
    { count: 1, status: "todo" },
    { count: 1, status: "backlog" },
  ],
  digest: "open-page",
  notes: [],
  root: { key: "ACT-10", title: "Export the account data" },
};

export function openAnswer(
  rows: readonly IssueRow[] = OPEN_ROWS,
  page: OpenPage = OPEN_PAGE,
  more: Partial<Omit<PageOfIssueRow, "open">> = {}
): OpenAnswer {
  return {
    items: [...rows],
    limit: 200,
    offset: 0,
    open: page,
    telemetry: { note: null, state: "configured" },
    total: rows.length,
    total_unknown: null,
    window: OPEN_WINDOW,
    ...more,
  };
}

export const QUIET_PAGE: OpenPage = {
  ...OPEN_PAGE,
  below: { done: 0, total: 2 },
  counts: {
    ...OPEN_PAGE.counts,
    agents_at_work: 1,
    blocked: 0,
    close: 0,
    dated: 0,
    earlier: 0,
    finished: 0,
    late: 0,
    moving: 1,
    not_started: 1,
    open: 2,
    person: 0,
    questions: 0,
    still: 0,
  },
  not_started: [{ count: 1, status: "backlog" }],
  digest: "many-page",
  notes: ["pull requests not read from GitHub", "1 issue with no Dispatch record"],
  root: null,
};

export const BACKLOG_ROW = row("ACT-22", "Drop the old table", {
  group: "not_started",
  tone: "plain",
  words: "backlog",
});

export const QUIET_ROWS: readonly IssueRow[] = [
  row("ACT-15", "Fix the flaky export test", {
    group: "moving",
    tone: "work",
    words: "status 20 min ago",
  }),
  BACKLOG_ROW,
];
