/** Builders for issue list and issue detail answers, and the reads an issue page makes beside
 *  them. */
import { createHash } from "node:crypto";

import { defineBuilder, defineTextBuilder } from "../answer";
import type { AnswerBody } from "../contract";
import type { NonEmptyDisplayTree } from "../trees";

export const issuesList = defineBuilder(
  {
    name: "issuesList",
    route: "/api/v1/issues",
    method: "GET",
    status: 200,
  },
  []
);

/** The same route read in pages (`limit` and `offset`): one page of the listing with the count
 *  of every issue it matches (`api/issue_page.go`), by default a first page of none.
 *  `deriveIssueSummaryPage` (`get-entry.ts`) builds it from an `issuesList` answer. */
export const issueSummaryPage = defineBuilder(
  {
    name: "issueSummaryPage",
    route: "/api/v1/issues",
    method: "GET",
    status: 200,
  },
  { issues: [], total: 0, limit: 1, offset: 0 }
);

/** One row of `GET /api/v1/issues`. */
export type IssueSummaryRow = Extract<
  AnswerBody<"/api/v1/issues", "GET", 200>,
  readonly unknown[]
>[number];

/** One row of an issue list: by default a triage issue of `CORE` assigned to `alice`, with no
 *  label, ask, child or task. */
export function issueSummary(overrides: Partial<IssueSummaryRow> = {}): IssueSummaryRow {
  return {
    key: "CORE-1",
    title: "Ship the release",
    status: "triage",
    priority: null,
    resolved_priority: null,
    priority_from: null,
    rank: "U",
    labels: [],
    parent: null,
    blocked_by: [],
    needs: [],
    advances: [],
    advances_revision: 0,
    assignee: "alice",
    claim: null,
    components: { mode: "inherit", ids: [], unknown: [], reason: null, inherited_from: null },
    route: null,
    repo: null,
    resolved_repo: null,
    due_date: null,
    route_status: null,
    route_holder: null,
    route_status_reason: null,
    created_by: { kind: "user", id: "alice", proven: true },
    created_at: "2026-01-01T00:00:00Z",
    updated_at: "2026-01-01T00:00:00Z",
    closed_at: null,
    last_seq: 1,
    primary_artifact_id: "00000000-0000-4000-8000-000000000201",
    open_asks: 0,
    progress: { tasks: null, children: null },
    ...overrides,
  };
}

/** An issue as `GET /api/v1/issues/{key}` answers it: by default a triage issue with no spec,
 *  ask, child or comment. */
export const issueDetail = defineTextBuilder(
  {
    name: "issueDetail",
    route: "/api/v1/issues/{key}",
    method: "GET",
    status: 200,
  },
  {
    key: "CORE-1",
    project: "CORE",
    number: 1,
    title: "Ship the release",
    status: "triage",
    priority: null,
    resolved_priority: null,
    priority_from: null,
    rank: "U",
    labels: [],
    parent: null,
    blocked_by: [],
    needs: [],
    advances: [],
    advances_revision: 0,
    assignee: "alice",
    claim: null,
    components: {
      mode: "inherit",
      ids: [],
      unknown: [],
      reason: null,
      inherited_from: null,
    },
    external_links: [],
    route: null,
    repo: null,
    resolved_repo: null,
    due_date: null,
    created_by: { kind: "user", id: "alice", proven: true },
    created_at: "2026-01-01T00:00:00Z",
    updated_at: "2026-01-01T00:00:00Z",
    closed_at: null,
    primary_artifact_id: "",
    verification_artifact_id: "",
    plan_artifact_id: "",
    decisions_artifact_id: "",
    last_seq: 1,
    blocks: [],
    route_status: null,
    route_holder: null,
    route_status_reason: null,
    holder_state: null,
    last_seen: null,
    takeable_at: null,
    progress: { tasks: null, children: null },
    artifacts: [],
    open_asks: [],
    children: [],
    design_gates: [],
    referenced_by_count: 0,
  }
);

/** The refusal of `GET /api/v1/issues/{key}` for a key no issue has. */
export const issueNotFound = defineBuilder(
  {
    name: "issueNotFound",
    route: "/api/v1/issues/{key}",
    method: "GET",
    status: 404,
  },
  {
    code: "NOT_FOUND",
    error: "not found",
  }
);

/** `GET /api/v1/issues/{key}/summary`: what a reference to an issue shows, by default a triage
 *  issue of `CORE` whose one document is its spec. */
export const issueReferenceSummary = defineBuilder(
  {
    name: "issueReferenceSummary",
    route: "/api/v1/issues/{key}/summary",
    method: "GET",
    status: 200,
  },
  {
    key: "CORE-1",
    project: "CORE",
    title: "Ship the release",
    status: "triage",
    documents: [
      {
        id: "00000000-0000-4000-8000-000000000201",
        slug: "spec",
        name: "spec.md",
        kind: "doc",
        latest_version: 1,
        primary: true,
      },
    ],
  }
);

/** The refusal of `GET /api/v1/issues/{key}/summary` for a key no issue has: a reference chip the
 *  page draws for a key it read in a text, such as a session title naming another deployment's
 *  issue. */
export const issueSummaryNotFound = defineBuilder(
  {
    name: "issueSummaryNotFound",
    route: "/api/v1/issues/{key}/summary",
    method: "GET",
    status: 404,
  },
  {
    code: "NOT_FOUND",
    error: "not found",
  }
);

export const issueCoverage = defineTextBuilder(
  {
    name: "issueCoverage",
    route: "/api/v1/issues/{key}/coverage",
    method: "GET",
    status: 200,
  },
  {
    issue: "CORE-1",
    spec_artifact_id: "00000000-0000-4000-8000-000000000201",
    has_plan: false,
    requirements: [],
    gaps: ["the spec marks no requirements"],
  }
);

/** `GET /api/v1/issues/{key}/results`: the checks of the issue's Verification document, each
 *  with its results; by default a Verification document with no check. */
export const issueResults = defineTextBuilder(
  {
    name: "issueResults",
    route: "/api/v1/issues/{key}/results",
    method: "GET",
    status: 200,
  },
  {
    issue: "CORE-1",
    verification_artifact_id: "00000000-0000-4000-8000-000000000202",
    checks: [],
  }
);

/** `GET /api/v1/issues/{key}/steps`: the plan's tasks with their steps; by default none. */
export const issueSteps = defineBuilder(
  {
    name: "issueSteps",
    route: "/api/v1/issues/{key}/steps",
    method: "GET",
    status: 200,
  },
  { issue: "CORE-1", tasks: [] }
);

/** `GET /api/v1/issues/{key}/map`: the issue's tree as cards in lanes; by default none. */
export const issueMap = defineBuilder(
  {
    name: "issueMap",
    route: "/api/v1/issues/{key}/map",
    method: "GET",
    status: 200,
  },
  { lanes: [], arrows: [], outside: [] }
);

/** `GET /api/v1/issues/{key}/decisions`: the Decisions read, by default that of an issue that
 *  holds no ask and no decision: no entry, no open question of its spec, no decision of the
 *  release before's `decisions` member, and no decisions document (`api/decisions.go`). */
export const issueDecisions = defineTextBuilder(
  {
    name: "issueDecisions",
    route: "/api/v1/issues/{key}/decisions",
    method: "GET",
    status: 200,
  },
  {
    entries: [],
    document: null,
    open_questions: [],
    decisions: [],
  }
);

/** One entry of the Decisions read's `entries`. */
export type DecisionEntryRow = NonNullable<
  AnswerBody<"/api/v1/issues/{key}/decisions", "GET", 200>["entries"]
>[number];

/** A text's sum as a decision read serves it (`text_sha256`): the SHA-256 of the text, in hex. */
export const textSum = (text: string): string => createHash("sha256").update(text).digest("hex");

/** An ask as an entry of the Decisions read (`api/decision_entries.go`): the ask's own node, which
 *  the entry links to, that node's state (`live`, as every ask the seed makes stands), its question
 *  as its text, its wording and its answer state. By default an open question of medium urgency
 *  that offers no option and lies in no document's block. */
export function askDecisionEntry(ask: {
  readonly issueKey: string;
  readonly id: string;
  /** The question with its tree, as `displayText` reads them from `trees.json`. */
  readonly question: { readonly markdown: string; readonly tree: NonEmptyDisplayTree };
  readonly options?: readonly { readonly label: string; readonly description?: string }[];
  readonly urgency?: "low" | "med" | "high";
  /** The document block that holds the ask, and the version of its document, with that
   *  version's time, that the block last changed in. An ask in no block has version 0. */
  readonly block?: {
    readonly document: NonNullable<DecisionEntryRow["document"]>;
    readonly version: number;
    readonly at: string;
  };
  /** The person who answered, when, and the options they picked. */
  readonly answered?: {
    readonly by: string;
    readonly at: string;
    readonly selected: readonly string[];
  };
}) {
  return {
    node: { kind: "ask", id: ask.id },
    ref: `dispatch://${ask.issueKey}/ask/${ask.id}`,
    document: ask.block?.document ?? null,
    kind: "person",
    state: "live" as const,
    text: ask.question.markdown,
    text_tree: ask.question.tree,
    text_sha256: textSum(ask.question.markdown),
    question: ask.question.markdown,
    options: (ask.options ?? []).map((option) => ({ ...option })),
    urgency: ask.urgency ?? "med",
    multiple: false,
    answer_state: ask.answered === undefined ? "open" : "answered",
    answer: null,
    selected: ask.answered === undefined ? null : [...ask.answered.selected],
    answered_by: ask.answered?.by ?? null,
    answered_at: ask.answered?.at ?? null,
    resolution: null,
    declined: false,
    declined_note: null,
    uncertainty: null,
    uncertainty_reason: null,
    decided_by: ask.answered === undefined ? null : { kind: "person", id: ask.answered.by },
    kept_by: null,
    kept_text_sum: null,
    replaced: false,
    kept: null,
    waiting_review: false,
    changed_version: ask.block?.version ?? 0,
    changed_at: ask.block?.at ?? null,
    shaped: [],
    from_ask: [],
    readings: [],
  };
}

export const issueEvents = defineBuilder(
  {
    name: "issueEvents",
    route: "/api/v1/issues/{key}/events",
    method: "GET",
    status: 200,
  },
  []
);

export const issueHandoffs = defineBuilder(
  {
    name: "issueHandoffs",
    route: "/api/v1/issues/{key}/handoffs",
    method: "GET",
    status: 200,
  },
  []
);

export const issueMessages = defineTextBuilder(
  {
    name: "issueMessages",
    route: "/api/v1/issues/{key}/messages",
    method: "GET",
    status: 200,
  },
  []
);

export const issueSubscribers = defineBuilder(
  {
    name: "issueSubscribers",
    route: "/api/v1/issues/{key}/subscribers",
    method: "GET",
    status: 200,
  },
  []
);

export const issueCollaborators = defineBuilder(
  {
    name: "issueCollaborators",
    route: "/api/v1/issues/{key}/collaborators",
    method: "GET",
    status: 200,
  },
  {
    issue_key: "CORE-1",
    people: [{ kind: "user", login: "alice", reasons: ["assignee"], last_at: null }],
    agents: [],
    legion_registry: "ok",
  }
);

/** The caller's own state on each issue it holds one for, by key; empty by default. */
export const meState = defineBuilder(
  {
    name: "meState",
    route: "/api/v1/me/state",
    method: "GET",
    status: 200,
  },
  {}
);

export const putMeIssueState = defineBuilder(
  {
    name: "putMeIssueState",
    route: "/api/v1/me/issues/{key}/state",
    method: "PUT",
    status: 200,
  },
  {
    pinned: false,
    last_read_seq: 1,
    dismissed: [],
    seq: 1,
  }
);
