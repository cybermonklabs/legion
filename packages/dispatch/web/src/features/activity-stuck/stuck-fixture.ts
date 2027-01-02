import type { ActivityIssueRow, ActivityStuckAnswer, StuckLine } from "./stuck-answer";

export const STUCK_AS_OF = "2027-01-02T05:00:00Z";

export const STUCK_WINDOW = { from: "2027-01-01T05:00:00Z", to: "2027-01-02T05:00:00Z" };

const SESSION_ID = "01JQ8Z3M7K9P2R4T6V8X0Y2A4C";

const OTHER_SESSION_ID = "01JQ8Z3M7K9P2R4T6V8X0Y2B5D";

function line(parts: Partial<StuckLine> & Pick<StuckLine, "next_actor" | "waits_on">): StuckLine {
  return {
    last_moved_at: "2026-12-31T22:10:00Z",
    last_moved_by: "Moved by Rhea Okafor",
    last_moved_reason: null,
    ...parts,
  };
}

const PERSON = {
  basis: "The pull request's author.",
  kind: "person",
  label: "Rhea Okafor",
  login: "rokafor",
  reason: null,
  session: null,
  url: null,
};

const HOLDER = {
  basis: "The session holds the claim on the issue.",
  kind: "session",
  label: "Session stuck-list-worker",
  login: null,
  reason: null,
  session: SESSION_ID,
  url: null,
};

const NO_ACTOR = {
  basis: null,
  kind: "none",
  label: null,
  login: null,
  reason: "No session holds the issue and the record names no reviewer.",
  session: null,
  url: null,
};

const MERGE_QUEUE = {
  basis: "The pull request is in the queue.",
  kind: "merge_queue",
  label: "Merge queue",
  login: null,
  reason: null,
  session: null,
  url: "https://github.com/theorem/legion/queue/main",
};

const ITEMS: ActivityIssueRow[] = [
  {
    key: "DEMO-2",
    parent: null,
    state: "in_progress",
    stuck: {
      line: line({
        last_moved_by: "Moved by Session stuck-list-worker",
        last_moved_reason: "The session wrote the plan.",
        next_actor: HOLDER,
        waits_on: {
          ask: null,
          issue: "DEMO-9",
          kind: "blocker",
          label: "Blocked by DEMO-9",
          reason: null,
          session: null,
          since: "2026-12-30T09:00:00Z",
          since_basis: "The block was recorded on DEMO-2.",
          since_unknown: null,
          url: null,
        },
      }),
      pulls: [
        {
          issues: ["DEMO-2", "DEMO-4"],
          line: line({
            last_moved_at: "2026-12-31T18:40:00Z",
            last_moved_by: "Moved by Rhea Okafor",
            last_moved_reason: "The author pushed a commit.",
            next_actor: PERSON,
            waits_on: {
              ask: null,
              issue: null,
              kind: "check",
              label: "Check dispatch-web is failing",
              reason: null,
              session: null,
              since: "2026-12-31T19:02:00Z",
              since_basis: "The check ended at this time.",
              since_unknown: null,
              url: "https://github.com/theorem/legion/pull/20881/checks",
            },
          }),
          number: 20881,
          repo: "theorem/legion",
          title: "Answer the activity route",
          url: "https://github.com/theorem/legion/pull/20881",
        },
      ],
    },
    title: "Move the stuck list into Dispatch",
  },
  {
    key: "DEMO-4",
    parent: "DEMO-2",
    state: "in_progress",
    stuck: {
      line: line({
        next_actor: PERSON,
        waits_on: {
          ask: "8af1836c-7367-4dbf-a291-70ed2258c7a5",
          issue: "DEMO-4",
          kind: "ask",
          label: "Ask: which window does the list read?",
          reason: null,
          session: null,
          since: null,
          since_basis: null,
          since_unknown: {
            detail: "The ask holds no opened-at time in the record.",
            reason: "ask_opened_at_missing",
          },
          url: null,
        },
      }),
      pulls: [],
    },
    title: "Seed the stuck list from the schema",
  },
  {
    key: "DEMO-5",
    parent: "DEMO-2",
    state: "in_review",
    stuck: {
      line: line({
        next_actor: NO_ACTOR,
        waits_on: {
          ask: null,
          issue: null,
          kind: "changes_requested",
          label: "Changes requested on theorem/legion #20902",
          reason: "The reviewer asked for changes and no push followed.",
          session: null,
          since: "2026-12-29T14:20:00Z",
          since_basis: "The review was submitted at this time.",
          since_unknown: null,
          url: "https://github.com/theorem/legion/pull/20902",
        },
      }),
      pulls: [],
    },
    title: "Draw the wait of every stuck line",
  },
  {
    key: "DEMO-6",
    parent: "DEMO-2",
    state: "in_review",
    stuck: {
      line: line({
        next_actor: MERGE_QUEUE,
        waits_on: {
          ask: null,
          issue: null,
          kind: "queue",
          label: "Waiting in the merge queue",
          reason: null,
          session: null,
          since: "2027-01-02T01:05:00Z",
          since_basis: "The pull request entered the queue at this time.",
          since_unknown: null,
          url: "https://github.com/theorem/legion/queue/main",
        },
      }),
      pulls: [],
    },
    title: "Keep the window of the read",
  },
  {
    key: "DEMO-7",
    parent: "DEMO-2",
    state: "in_review",
    stuck: {
      line: line({
        next_actor: HOLDER,
        waits_on: {
          ask: null,
          issue: null,
          kind: "merge",
          label: "Approved and not merged",
          reason: null,
          session: null,
          since: "2026-12-28T11:45:00Z",
          since_basis: "The approval was recorded at this time.",
          since_unknown: null,
          url: "https://github.com/theorem/legion/pull/20877",
        },
      }),
      pulls: [],
    },
    title: "State the rule of the list",
  },
  {
    key: "DEMO-8",
    parent: null,
    state: "in_review",
    stuck: {
      line: line({
        next_actor: PERSON,
        waits_on: {
          ask: null,
          issue: null,
          kind: "review",
          label: "Review not started",
          reason: null,
          session: null,
          since: "2026-12-30T07:30:00Z",
          since_basis: "The review was asked for at this time.",
          since_unknown: null,
          url: "https://github.com/theorem/legion/pull/20860",
        },
      }),
      pulls: [],
    },
    title: "Show the pull requests of an issue",
  },
  {
    key: "DEMO-9",
    parent: null,
    state: "in_progress",
    stuck: {
      line: line({
        last_moved_by: "Moved by Session window-reader",
        next_actor: {
          basis: "The session last held the claim.",
          kind: "session",
          label: "Session window-reader",
          login: null,
          reason: null,
          session: OTHER_SESSION_ID,
          url: null,
        },
        waits_on: {
          ask: null,
          issue: null,
          kind: "agent",
          label: "Agent stopped: Session window-reader",
          reason: "The session stopped and wrote no result.",
          session: OTHER_SESSION_ID,
          since: "2027-01-01T23:12:00Z",
          since_basis: "The session was last seen at this time.",
          since_unknown: null,
          url: null,
        },
      }),
      pulls: [],
    },
    title: "Read the window of the request",
  },
  {
    key: "DEMO-10",
    parent: null,
    state: "open",
    stuck: {
      line: line({
        next_actor: NO_ACTOR,
        waits_on: {
          ask: null,
          issue: null,
          kind: "unclaimed",
          label: "No one has claimed it",
          reason: null,
          session: null,
          since: "2026-12-27T08:00:00Z",
          since_basis: "The issue was opened at this time.",
          since_unknown: null,
          url: null,
        },
      }),
      pulls: [],
    },
    title: "Name the next actor of a line",
  },
  {
    key: "DEMO-11",
    parent: null,
    state: "open",
    stuck: {
      line: line({
        next_actor: NO_ACTOR,
        waits_on: {
          ask: null,
          issue: null,
          kind: "none",
          label: "Nothing is named as the wait",
          reason: "The records name no wait for this issue.",
          session: null,
          since: null,
          since_basis: null,
          since_unknown: {
            detail: "The records name no wait, so no wait start exists.",
            reason: "no_wait",
          },
          url: null,
        },
      }),
      pulls: [],
    },
    title: "Keep a line with no named wait",
  },
];

export const STUCK_ANSWER: ActivityStuckAnswer = {
  items: ITEMS,
  limit: 50,
  offset: 0,
  stuck: {
    as_of: STUCK_AS_OF,
    inactivity_ms: 7_200_000,
    lines: 10,
    movement: {
      issues:
        "a comment, an ask, an answer, a state change, a claim, a spec or plan version, or a linked pull request",
      pulls: "a commit, a review, a check result, a comment, a merge, or a queue entry",
    },
    notes: [],
  },
  telemetry: { note: null, state: "configured" },
  total: 9,
  total_unknown: null,
  window: STUCK_WINDOW,
};
