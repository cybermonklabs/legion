/**
 * The node names, states, block labels and failed-read lines that today's pages read before the
 * issue page's full word catalog loads. It holds the base words; `page-words.ts` joins those
 * tables under their own names and spreads `OUTLINE_STATE_LINES` into `STATE_LINES`.
 * Parts may extend open tables in the full catalog; early readers use only the base words.
 *
 * Keep words needed by early readers here. This module loads only the shared ask-resolution
 * words and the check state label shared with today's Verification tab (`check-facts.ts`), not
 * the catalog, its parts or the page's structural vocabulary. Its catalog imports
 * are types only: presets follow the filter order, and gap kinds include the parts' additions.
 */

import type { CheckWhen, ResultCommitStands } from "@legion/contracts";

import { ASK_RESOLUTION_WORDS } from "../refs/actor";
import { NOT_YET_DUE_LABEL } from "./check-facts";
import type { GAP_LINES, Preset } from "./page-words";

/** Freezes `value` and everything it holds, so no caller can change the page's vocabulary. */
export function freeze<T>(value: T): T {
  for (const held of Object.values(value as Record<string, unknown>)) {
    if (typeof held === "object" && held !== null) {
      freeze(held);
    }
  }
  return Object.freeze(value);
}

/** Every node kind, in the order the page walks them, named in lowercase for rows and sentences. */
export const NODE_TYPE_NAMES = freeze({
  ask: "question",
  callout: "note",
  check: "check",
  child_issue: "child issue",
  comment: "comment",
  decision: "decision",
  document: "document",
  handoff: "handoff",
  image: "image",
  issue: "issue",
  message: "message",
  plan_role: "plan role",
  plan_task: "plan task",
  reading: "reading",
  requirement: "statement",
  result: "result",
} as const);

/** One kind of node the page draws, by the model's own token for it. */
export type NodeType = keyof typeof NODE_TYPE_NAMES;

/** Every node kind, in one list, for a caller that walks them all. */
export const NODE_TYPES: readonly NodeType[] = freeze(Object.keys(NODE_TYPE_NAMES) as NodeType[]);

/** Only node types whose model holds a state have state words. */
export const NODE_STATE_WORDS = freeze({
  ask: {
    answered: "Answered",
    open: "Open",
    // How an ask was closed rather than answered, in the words of `ASK_RESOLUTION_WORDS`: the
    // table `askResolutionBadge` (`features/refs/actor.ts`) draws the card's badge from, and the
    // test `each way a question is closed has one word on its card and in the list` holds the two
    // equal. An ask whose `state` is `resolved` stands in the state its resolution
    // names, so a declined question reads "Declined" on its row and "Declined" on its card.
    // `resolved` is both the block state the schema declares and the kind of a plain
    // resolution, under the one word.
    ...ASK_RESOLUTION_WORDS,
  },
  check: {
    failed: "Failed",
    "no-result": "No result",
    "not-yet-due": NOT_YET_DUE_LABEL,
    /** The newest result no longer speaks for the work at the check's commit or wording. */
    older: "Out of date",
    passed: "Passed",
    /** Every recorded result was withdrawn; the check did not fail. */
    retracted: ASK_RESOLUTION_WORDS.retracted,
    /** Dispatch cannot tell whether a pass of the check stands, so the page will not say that
     *  it passed. For a check read at its basis there is a result, and Dispatch could not read
     *  the repository or could not place the commit a pass was recorded at. For a check that
     *  reads the current deploy of its program (`statement-rules.ts`'s `liveStanding`), the
     *  server says it cannot tell with or without a result: there is no deploy of the program,
     *  no result since its deploy, a program the check leaves unnamed, a deploy at a commit that
     *  does not hold the merge, or a read that failed. The word says Dispatch cannot tell, which
     *  "No result" does not: either there is a result to tell about, or what a result is read
     *  against is not known. */
    unmarked: "Cannot tell",
    /** The payload carries no answer over the check's results: the server sent no `pass_stands`.
     *  This says the page could not read how the check stands, not what the check did, so no
     *  other check-state word may be drawn for it. Guessing would state a verdict nobody recorded. */
    unreadable: "Could not read",
  },
  decision: {
    change_requested: "Change requested",
    kept: "Kept by",
    replaced: "Replaced",
    waiting_review: "Waiting for review",
  },
} as const);

/** How an ask stands, by the state the server writes into its block. */
export type AskState = keyof typeof NODE_STATE_WORDS.ask;

/** How a check stands over every result recorded against it. */
export type CheckState = keyof typeof NODE_STATE_WORDS.check;

/** How a decision stands with the reader, from the decisions read. */
export type DecisionState = keyof typeof NODE_STATE_WORDS.decision;

/** Every state a node can hold; types with no state draw no state badge. */
export type NodeState = AskState | CheckState | DecisionState;

/** The name of each control of the filter row. */
export const PRESET_NAMES = freeze({
  conversation: "Conversation",
  dashboard: "Dashboard",
  decisions: "Decisions",
  plan: "Plan",
  spec: "Spec",
  threads: "Threads",
  verification: "Verification",
} as const satisfies Record<Preset, string>);

/** Each failed outline read's line, in the order `STATE_LINES` holds them, beside its Retry. */
export const OUTLINE_STATE_LINES = freeze({
  names_unreadable: "Could not load the names this issue's rows cite.",
  coverage_unreadable: "Could not load which checks serve each statement.",
  issue_decisions_unreadable: "Could not load this issue's decisions.",
  results_unreadable: "Could not load the checks' results.",
  asks_unreadable: "Could not load the questions.",
  comments_unreadable: "Could not load the comments.",
  messages_unreadable: "Could not load the messages.",
  spec_unreadable: "Could not load the spec.",
  plan_unreadable: "Could not load the plan.",
  verification_unreadable: "Could not load the verification document.",
} as const);

/** Each `when` choice of a check block as words, held to the API's choices. */
export const CHECK_WHEN_WORDS = freeze({
  after_merge: "after the merge",
  before_merge: "before the merge",
  default_branch: "on the default branch",
} as const satisfies Record<CheckWhen, string>);

/** Where a result's commit stands; older work says the same as its check's state. */
export const RESULT_STANDS_WORDS = freeze({
  at_basis: "Up to date",
  other_commit: NODE_STATE_WORDS.check.older,
  unknown: undefined,
} as const satisfies Record<ResultCommitStands["answer"], string | undefined>);

/** A recorded result's verdict in the page's words, not the wire's `pass` and `fail`. */
export const RESULT_VERDICT_WORDS = freeze({
  fail: "Fail",
  pass: "Pass",
} as const);

/** Block attributes named in the page's own words, lowercase unless they hold an initialism. */
export const BLOCK_ATTRIBUTE_LABELS = freeze({
  answer: "answer",
  answered_at: "answered at",
  answered_by: "answered by",
  branches: "branches",
  ci_check: "CI check",
  ci_repo: "CI repository",
  copied_from: "copied from",
  copied_from_document: "copied from document",
  decided_by: "decided by",
  docs: "documents",
  from_ask: "from question",
  invalid: "problem",
  /** The workflow supplying the task, not the issue whose page the reader has open. */
  issue: "source workflow",
  kept_by: "kept by",
  kept_text_sum: "sum of the kept words",
  kind: "kind",
  merges: "merges",
  model: "model",
  multiple: "more than one answer",
  needs: "needs",
  negative_control: "negative control",
  /** The role a plan task names as its sub-owner (`owner`), which writes and changes the task's
   *  parts. The issue has an owner of its own, so "owner" alone would read as that one, and a
   *  label holds no hyphenated word. */
  owner: "task owner",
  parent: "stands under",
  program: "program",
  replaced: "replaced",
  run: "run",
  selected: "selected",
  serves: "serves",
  shaped: "shaped",
  size: "size",
  skills: "skills",
  state: "state",
  steps: "steps",
  subject: "subject",
  surface: "surface",
  title: "title",
  type: "type",
  uncertainty: "uncertainty",
  uncertainty_reason: "why unsure",
  urgency: "urgency",
  when: "when",
} as const);

/** An unknown attribute reads as its name with spaces in place of underscores. */
export function blockAttributeLabel(name: string): string {
  const labels: Readonly<Record<string, string>> = BLOCK_ATTRIBUTE_LABELS;
  return labels[name] ?? name.replaceAll("_", " ");
}

/** One kind of gap the page names, including every part's additions to `GAP_LINES`. */
export type GapKind = keyof typeof GAP_LINES;

/** A coverage line names a drawn gap only when it says a statement has no check. */
export function coverageGapKind(line: string): GapKind | undefined {
  return line.endsWith("has no check") ? "no_check" : undefined;
}
