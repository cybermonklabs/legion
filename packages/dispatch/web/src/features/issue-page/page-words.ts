import type { Actor, DeliveryAttemptState } from "@legion/contracts";
import { MAX_ISSUE_ADVANCES, MAX_ISSUE_BLOCKERS } from "@legion/contracts/dispatch-api-constants";

import { HANDOFF_DATA_TEXT_LABEL } from "../../components/scroller-labels";
import { issueStatuses, statusLabel, statusText } from "../../lib/issue-status";
import { DECISION_ACT_WORDS } from "../decision-card/decision-card-words";
import { DUE_DATE_REFUSAL_WORDS } from "../issue/due-date-words";
import { ASK_RESOLUTION_WORDS, isViewer } from "../refs/actor";
import { POST_MARK_WORDS } from "../refs/post-marks";
import { notSentText } from "../writes/write-words";
import { BLOCK_ATTRIBUTE_TEXT, CHECK_WHEN_TEXT } from "./attribute-words";
import { freeze, HELP_LINES, KEY_REPORTS, PROPERTY_GROUP_NAMES } from "./page-structure";
import { joinWords, PART_ANSWER_SOURCES, PART_UNASKED_SOURCES } from "./page-words-parts";
import { NO_VALUE_WORD, PROPERTY_LABELS } from "./property-labels";
import { STEP_LINES } from "./step-lines";

export * from "./page-words-dashboard";
export * from "./page-words-j";
export * from "./page-words-l";
export * from "./page-words-m";
export * from "./page-words-n";
export * from "./page-words-s";
export * from "./page-words-t";
export * from "./page-words-u";
export * from "./page-words-w";
export * from "./page-words-x";
export * from "./page-words-y";
export * from "./page-words-z";

function keysOf<T extends object>(value: T): readonly (keyof T)[] {
  return Object.keys(value) as (keyof T)[];
}

export const NODE_TYPE_NAMES = joinWords("NODE_TYPE_NAMES", {
  ask: "question",
  callout: "note",
  check: "check",
  child_issue: "child issue",
  comment: "comment",
  component: "component",
  conclusion: "conclusion",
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

export type NodeType = keyof typeof NODE_TYPE_NAMES;

export const BLOCK_TYPE_NAMES = joinWords("BLOCK_TYPE_NAMES", {
  requirement: "requirement",
} as const);

export const NODE_STATE_WORDS = joinWords("NODE_STATE_WORDS", {
  ask: {
    answered: "Answered",
    open: "Open",
    ...ASK_RESOLUTION_WORDS,
  },
  check: {
    failed: "Failed",
    "no-result": "No result",
    older: "Out of date",
    passed: "Passed",
    retracted: "Retracted",
    unmarked: "Cannot tell",
    unreadable: "Could not read",
  },
  decision: {
    change_requested: "Change requested",
    kept: "Kept by",
    replaced: "Replaced",
    waiting_review: "Waiting for review",
  },
} as const);

export type AskState = keyof typeof NODE_STATE_WORDS.ask;

export type CheckState = keyof typeof NODE_STATE_WORDS.check;

export type DecisionState = keyof typeof NODE_STATE_WORDS.decision;

export const NODE_TYPES: readonly NodeType[] = freeze(keysOf(NODE_TYPE_NAMES));

export type NodeState = AskState | CheckState | DecisionState;

export function sentenceCase(name: string): string {
  return name === "" ? name : `${name[0]?.toUpperCase() ?? ""}${name.slice(1)}`;
}

export const PRESET_ORDER = freeze([
  "dashboard",
  "conversation",
  "spec",
  "verification",
  "plan",
  "decisions",
  "threads",
] as const);

export type Preset = (typeof PRESET_ORDER)[number];

export const PRESET_NAMES = joinWords("PRESET_NAMES", {
  conversation: "Conversation",
  dashboard: "Dashboard",
  decisions: "Decisions",
  plan: "Plan",
  spec: "Spec",
  threads: "Threads",
  verification: "Verification",
} as const satisfies Record<Preset, string>);

export const FILTER_SIGNAL_WORDS = joinWords("FILTER_SIGNAL_WORDS", {
  failing: "failing",
  steps: "steps",
  to_review: "to review",
} as const);

export const SPEC_WORDS = joinWords("SPEC_WORDS", {
  because: "because:",
  changed_since: "Changed since",
  chose: "chose",
  decided_by: "Decided by",
  informed_by: "informed by",
  no_check: "no check",
  said_agent: "Because an agent decided",
  said_person: "Because a person said",
  said_you: "Because you said",
  whole_answer: "whole answer",
  whole_decision: "whole decision",
} as const);

export const DECISIONS_WORDS = joinWords("DECISIONS_WORDS", {
  agents_many: "agent decisions that no statement rests on",
  agents_one: "agent decision that no statement rests on",
  change: "change asked for",
  declined: "declined to answer",
  in_conversation: "in the conversation",
  informs: "informs",
  parts: {
    open_questions: "Open questions",
    others: "Decided by others",
    review: "Waiting for your review",
    yours: "Your decisions",
  },
} as const);

export const VERIFICATION_WORDS = joinWords("VERIFICATION_WORDS", {
  all: "All",
  checks: "Checks",
  commit: "Commit",
  covered: "covered",
  earlier_many: "earlier results",
  earlier_one: "earlier result",
  elsewhere_many: "more checks elsewhere",
  elsewhere_one: "more check elsewhere",
  latest_result: "Latest result",
  of: "of",
  states: {
    met: "Met",
    not_met: "Not met",
    unknown: "Unknown",
  },
  stands: "Counts for this check",
} as const);

export type StatementState = keyof typeof VERIFICATION_WORDS.states;

export const PLAN_WORDS = joinWords("PLAN_WORDS", {
  chart: "Chart",
  cycle: STEP_LINES.cycle,
  /** Before the date of the due mark: the end of the issue's due day. */
  due: "Due",
  /** Before the instant a row's actual times end. */
  ended: "Ended",
  /** The chart's row of Legion's task `default`, the one task Legion runs on an issue with no
   *  owner's plan, which carries the plan's tasks Legion does not run on their own
   *  (`plan-filter/gantt-rows.ts`' `planTaskRows`). */
  legion_run: "Legion's run",
  needs: "needs",
  /** A row that holds no estimate: a task with no size, in its track and its facts, and under
   *  Steps. */
  no_estimate: STEP_LINES.no_estimate,
  /** Before the instant the issue closed, in the track of a task that never ran: neither it nor
   *  the default that carries it has a record. */
  not_run: "Not run; the issue closed",
  /** In the track of a task with an estimate, no record of its own and no planned start, that is
   *  ended with no end (`GanttReason`'s last case): the chart draws no bar and writes no time. */
  no_time: "No time recorded for this task",
  /** The line that marks now on the chart's axis. */
  now: "Now",
  /** A row still open after its planned end: what its overrun, from that end to now, shows. */
  past_planned_end: "Past its planned end",
  serves: "Serves",
  /** After the instant a row ended, in the track of a row whose end is known and whose start is
   *  not: a record of its end landed, and none of its start. */
  start_not_recorded: "; start not recorded",
  /** Before the instant a row's actual times start. */
  started: "Started",
  /** Before the label of a row this row is blocked by, which had not ended when this row
   *  started: what the arrow between them in the warning colour shows. */
  started_before_end_of: "Started before the end of",
  steps: "Steps",
  tasks: "Tasks",
  /** Before the row a row waits on, whose end is not known, so its own end is not known either. */
  waits_on: "Waits on",
} as const);

export const NODE_REFERENCES_WORDS = joinWords("NODE_REFERENCES_WORDS", {
  edges: {
    anchored_to: "anchored item",
    answers: "answer",
    attached_to: "attached document",
    blocked_by: "blocked issue",
    child_of: "child issue",
    followed_by: "follower",
    needs: "needed by",
    owned_by: "owned item",
    replies_to: "reply",
    serves: "served by",
  },
  kinds: {
    artifact: "document",
    ask: "question",
    block: "document",
    check: "check",
    comment: "comment",
    component: "component",
    issue: "issue",
    message: "message",
    person: "person",
    requirement: "requirement",
    role: "role",
    session: "agent",
  },
  what_references: "What references this row",
} as const);

const ISSUE_STATUS_WORDS: Readonly<Record<string, string>> = freeze(
  Object.fromEntries(issueStatuses.map((status) => [status, statusLabel(status)]))
);

export function issueStatusWord(token: string): string {
  return statusText(token);
}

export const EMPTY_STATE_LINES = joinWords("EMPTY_STATE_LINES", {
  no_match: STEP_LINES.no_match,
  plan: "This issue has no plan tasks yet.",
  spec_no_decision_many: "No decision shaped these statements.",
  spec_no_decision_one: "No decision shaped this statement.",
  verification: "This issue has no checks yet.",
} as const);

export const GAP_LINES = joinWords("GAP_LINES", {
  no_check: "No check serves this statement.",
  nobody_asked: "This task names no statement it serves and nothing a person asked for.",
  serves_not_requirement: "What this says it serves is not a statement.",
  shaped_disagreement: "A decision says it shaped this, but this says it came from somewhere else.",
} as const);

export type GapKind = keyof typeof GAP_LINES;

export const GAP_WORDS = joinWords("GAP_WORDS", {
  no_check: "No check",
  nobody_asked: "No reason given",
  serves_not_requirement: "Not a statement",
  shaped_disagreement: "Sources disagree",
} as const) satisfies Record<GapKind, string>;

export const PROGRESS_NOUNS = joinWords("PROGRESS_NOUNS", {
  child: "child",
  children: "children",
  task: "item",
  tasks: "items",
} as const);

export const STATE_LINES = joinWords("STATE_LINES", {
  advances_at_cap: `An issue advances at most ${MAX_ISSUE_ADVANCES} priorities.`,
  closed: "This issue is closed.",
  other_change_saving: "Another change to this issue is being saved.",
  github_unreadable: "Details are unavailable for this repository.",
  asks_unreadable: "Could not load the questions.",
  comments_unreadable: "Could not load the comments.",
  messages_unreadable: "Could not load the messages.",
  asks_not_refreshed: "Could not refresh the questions. Showing what was last loaded.",
  comments_not_refreshed: "Could not refresh the comments. Showing what was last loaded.",
  messages_not_refreshed: "Could not refresh the messages. Showing what was last loaded.",
  plan_unreadable: "Could not load the plan.",
  verification_unreadable: "Could not load the verification document.",
} as const);

export const ANSWER_LINES = joinWords("ANSWER_LINES", {
  copied: "Copied",
  copy_failed: "Copy failed",
  loading_priorities: "Loading priorities…",
  priorities_unreadable: "Could not load the priorities.",
  priorities_not_saved: "Could not save what this issue advances.",
  loading_handoff: "Loading handoff…",
  handoff_unreadable: "Could not load the handoff.",
  handoff_missing: "No such handoff exists.",
  handoffs_unreadable: "Could not load the handoffs.",
  legion_unreadable: "Could not load the Legion status.",
  steps_loading: "Loading Legion's runs…",
  pin_event_loading: "Loading this event…",
  pin_event_withheld: "You can no longer see this event.",
  references_loading: "Loading references…",
  references_unreadable: "Could not load the references.",
  change_interrupted: notSentText(DECISION_ACT_WORDS.stopped.change),
  saving_close: "Closing…",
  saving_components: "Saving components…",
  saving_field: "Saving…",
  saving_labels: "Saving labels…",
  saving_priorities: "Saving priorities…",
  saving_release: "Releasing…",
  saving_reopen: "Reopening…",
} as const);

export const CHECK_WHEN_WORDS = joinWords("CHECK_WHEN_WORDS", CHECK_WHEN_TEXT);

export const DELIVERY_STATE_WORDS = joinWords("DELIVERY_STATE_WORDS", {
  failed: "Not delivered",
  pending: "Sending",
  queued: "Queued",
  sent: "Sent",
} as const satisfies Record<DeliveryAttemptState, string>);

export const BLOCKED_BY_REFUSALS = joinWords("BLOCKED_BY_REFUSALS", {
  cycle: {
    after:
      " would then wait on itself, through the issues it waits on, its parent or its children.",
    before: "",
  },
  itself: { after: " is this issue, and an issue cannot wait on itself.", before: "" },
  not_found: { after: ".", before: "There is no issue " },
  too_deep: {
    after: "",
    before:
      "These issues wait on one another through more links than Dispatch follows, so it cannot check them for a loop.",
  },
  too_many: { after: "", before: `An issue can wait on at most ${MAX_ISSUE_BLOCKERS} issues.` },
} as const);

export type BlockedByRefusalWords = keyof typeof BLOCKED_BY_REFUSALS;

export const DUE_DATE_REFUSALS = joinWords("DUE_DATE_REFUSALS", DUE_DATE_REFUSAL_WORDS);

const APPROVAL_STATE_WORDS = joinWords("APPROVAL_STATE_WORDS", {
  approved: "Approved",
  awaiting: "Awaiting approval",
  changes_requested: "Changes requested",
  draft: "Draft",
  stale: "Approved, and changed since",
} as const);

export const CONTROL_LABELS = joinWords("CONTROL_LABELS", {
  accept: "Accept",
  add: "Add",
  add_label: "Add a label",
  add_priority: "Add a priority",
  advances_inherited: "inherited",
  agents_following: "Agents following",
  also_under: "Also under",
  approval_document_criteria: "the verification",
  approval_document_decisions: "the decisions",
  approval_document_spec: "the spec",
  approval_latest: "latest",
  approval_request_changes_to: "to",
  approval_version_of: "of",
  cancel: "Cancel",
  change_decision: "Change",
  children: "Children",
  control_name_of: "of",
  control_name_to: "to",
  count_of: "of",
  count_done: "done",
  close: "Close",
  close_issue: "Close issue",
  components_inherited_from: "inherited from",
  components_none: "None",
  components_not_attached: "Not attached",
  components_retired: "retired",
  components_set: "Set components",
  copy_command: "Copy the command",
  copy_reference: "Copy reference",
  details: "Details",
  deeper_row: "more row below",
  deeper_rows: "more rows below",
  history: "History",
  edit: "Edit",
  edit_parent: "Edit parent issue",
  edit_priorities: "Edit priorities",
  external_link_unsafe: "unsafe external link",
  fold: "Fold",
  folded_rows: "rows hidden inside",
  focus_branch: "Focus branch",
  github_checks: "checks",
  in_short_what: "What it is:",
  in_short_why: "Why it matters:",
  in_short_done: "Done when:",
  in_short: "In short",
  issue_actions: "Issue actions",
  keep_decision: "Keep",
  keep_open: "Keep open",
  keys: "Keys",
  legion: {
    heading: "Legion status",
    since: "since",
    since_before: "since before",
    at_work: "At work",
    place_of: "of",
    in_line: "in line",
    ordinal_endings: { one: "st", two: "nd", three: "rd", other: "th" },
    waits_for: "Waits for",
    waits_on_person: "Waits on a person",
    past_review: "Past review",
    not_started: "Not started",
    read_at: "Read from Legion at",
    read_failed: { before: "Legion's read at", after: "failed" },
  },
  let_close: "Let it close",
  pin: "Pin",
  pinned: "Pinned",
  route: "Route",
  none: NO_VALUE_WORD,
  not_requested: "Not requested",
  no_repository: "No repository",
  not_running: "not running",
  outline: "Outline",
  pin_issue: "Pin issue",
  post_deleted_by: POST_MARK_WORDS.deleted_by,
  post_edited: POST_MARK_WORDS.edited,
  presets: "Filters",
  priority_from: "from",
  priority_to_advance: "Priority to advance",
  release_claim: "Release",
  reject: "Reject",
  read_more: "more",
  read_less: "less",
  read_more_words: "words",
  reopen_into_backlog: "Reopen into Backlog",
  reopen_thread: "Reopen",
  reply: "Reply",
  replying_to: "Replying to:",
  resolve: "Resolve",
  retry: "Retry",
  repository_inherited: "inherited or the project's default",
  save_blocked_by: "Save what it waits on",
  save_parent: "Save parent",
  save_route: "Save route",
  send_change: "Send change",
  send: "Send",
  see_check_in: "See check-in",
  set_parent: "Set parent issue",
  show_fields: "Show fields",
  hide_fields: "Hide fields",
  handoff_data: "Handoff data",
  handoff_data_text: HANDOFF_DATA_TEXT_LABEL,
  takeable: "free for another agent from",
  takeable_now: "free for another agent to take now",
  tree: "Issue tree",
  unassigned: "Unassigned",
  unchecked: "running state unknown",
  unfold: "Unfold",
  unpin_issue: "Unpin issue",
  unpin: "Unpin",
  whole_tree: "All under it",
  unsure: "Unsure",
  unnamed_author: "An agent",
  unknown_author: "Author unknown",
  unresponsive: "unresponsive",
  unresponsive_since: "since",
  version: "Version",
  written_by: "Written by",
  your_change: "Your change",
} as const);

export const BLOCK_ATTRIBUTE_LABELS = joinWords("BLOCK_ATTRIBUTE_LABELS", BLOCK_ATTRIBUTE_TEXT);

export type AuthorKind = "agent" | "person" | "unknown";

export function authorKind(actor: Actor | undefined): AuthorKind {
  if (actor === undefined) return "unknown";
  return actor.kind === "user" ? "person" : "agent";
}

export function isReader(actor: Actor | undefined, reader: string | undefined): boolean {
  return actor !== undefined && isViewer(actor, reader) && (actor.act?.session ?? "") === "";
}

export const AUTHOR_KIND_WORDS = joinWords("AUTHOR_KIND_WORDS", {
  agent: "an agent",
  person: "a person",
  unknown: "an author nobody recorded",
} as const satisfies Record<AuthorKind, string>);

export const FILE_WORDS = joinWords("FILE_WORDS", {
  doc: "document",
  file: "file",
  image: "image",
  primary: "Primary",
} as const);

export const GLYPH_TOKENS = joinWords("GLYPH_TOKENS", {
  authors: {
    agent: "author-agent",
    person: "author-person",
    unknown: "author-unknown",
  },
  states: {
    ask: {
      answered: "ask-answered",
      declined: "ask-declined",
      document_deleted: "ask-document-deleted",
      open: "ask-open",
      resolved: "ask-resolved",
      retracted: "ask-retracted",
      withdrawn: "ask-withdrawn",
    },
    check: {
      failed: "check-failed",
      "no-result": "check-no-result",
      older: "check-older",
      passed: "check-passed",
      retracted: "check-retracted",
      unmarked: "check-unmarked",
      unreadable: "check-unreadable",
    },
    decision: {
      change_requested: "decision-change-requested",
      kept: "decision-kept",
      replaced: "decision-replaced",
      waiting_review: "decision-waiting-review",
    },
  },
  no_check: "statement-no-check",
  statements: {
    met: "statement-met",
    not_met: "statement-not-met",
    unknown: "statement-unknown",
  },
  types: {
    ask: "ask",
    callout: "callout",
    check: "check",
    child_issue: "child-issue",
    comment: "comment",
    component: "component",
    conclusion: "conclusion",
    decision: "decision",
    document: "document",
    handoff: "handoff",
    image: "image",
    issue: "issue",
    message: "message",
    plan_role: "plan-role",
    plan_task: "plan-task",
    reading: "reading",
    requirement: "requirement",
    result: "result",
  },
} as const) satisfies {
  readonly authors: Record<AuthorKind, string>;
  readonly no_check: string;
  readonly states: {
    readonly ask: Record<AskState, string>;
    readonly check: Record<CheckState, string>;
    readonly decision: Record<DecisionState, string>;
  };
  readonly statements: Record<StatementState, string>;
  readonly types: Record<NodeType, string>;
};

const STATE_TYPES = freeze(keysOf(NODE_STATE_WORDS));

function stateWordAfterColon(word: string): string {
  const rest = word.slice(1);
  return rest === rest.toLowerCase() ? `${word.slice(0, 1).toLowerCase()}${rest}` : word;
}

function glyphNames(): Readonly<Record<string, string>> {
  const names: Record<string, string> = {};
  for (const type of NODE_TYPES) {
    names[GLYPH_TOKENS.types[type]] = NODE_TYPE_NAMES[type];
  }
  for (const type of STATE_TYPES) {
    const words: Readonly<Record<string, string>> = NODE_STATE_WORDS[type];
    const tokens: Readonly<Record<string, string>> = GLYPH_TOKENS.states[type];
    for (const [state, word] of Object.entries(words)) {
      const token = tokens[state];
      if (token !== undefined) {
        const stateWord = stateWordAfterColon(word.replace(/ by$/u, ""));
        names[token] = `${sentenceCase(NODE_TYPE_NAMES[type])}: ${stateWord}`;
      }
    }
  }
  for (const state of keysOf(GLYPH_TOKENS.statements)) {
    names[GLYPH_TOKENS.statements[state]] = VERIFICATION_WORDS.states[state];
  }
  names[GLYPH_TOKENS.no_check] = GAP_WORDS.no_check;
  for (const kind of keysOf(GLYPH_TOKENS.authors)) {
    names[GLYPH_TOKENS.authors[kind]] = `${CONTROL_LABELS.written_by} ${AUTHOR_KIND_WORDS[kind]}`;
  }
  return names;
}

export const GLYPH_NAMES: Readonly<Record<string, string>> = freeze(glyphNames());

export function wordsIn(text: string): readonly string[] {
  return text.toLowerCase().match(/[\p{L}\p{N}]+(?:'[\p{L}\p{N}]+)*/gu) ?? [];
}

function phrasesIn(value: unknown): readonly string[] {
  if (typeof value === "string") {
    return [value];
  }
  if (typeof value === "object" && value !== null) {
    return Object.values(value).flatMap(phrasesIn);
  }
  return [];
}

const UNASKED_SOURCES: readonly unknown[] = freeze([
  NODE_TYPE_NAMES,
  BLOCK_TYPE_NAMES,
  NODE_STATE_WORDS,
  PRESET_NAMES,
  FILTER_SIGNAL_WORDS,
  ISSUE_STATUS_WORDS,
  EMPTY_STATE_LINES,
  STATE_LINES,
  GAP_LINES,
  GAP_WORDS,
  PROGRESS_NOUNS,
  CHECK_WHEN_WORDS,
  DELIVERY_STATE_WORDS,
  APPROVAL_STATE_WORDS,
  CONTROL_LABELS,
  PROPERTY_LABELS,
  PROPERTY_GROUP_NAMES,
  BLOCK_ATTRIBUTE_LABELS,
  AUTHOR_KIND_WORDS,
  FILE_WORDS,
  SPEC_WORDS,
  DECISIONS_WORDS,
  VERIFICATION_WORDS,
  PLAN_WORDS,
  NODE_REFERENCES_WORDS,
  ...PART_UNASKED_SOURCES,
]);

const ANSWER_SOURCES: readonly unknown[] = freeze([
  ANSWER_LINES,
  BLOCKED_BY_REFUSALS,
  DUE_DATE_REFUSALS,
  HELP_LINES,
  KEY_REPORTS,
  ...PART_ANSWER_SOURCES,
]);

const WORD_SOURCES: readonly unknown[] = [...UNASKED_SOURCES, ...ANSWER_SOURCES];

export const DECLARED_WORDS: readonly string[] = freeze(
  [...new Set(WORD_SOURCES.flatMap(phrasesIn).flatMap(wordsIn))].sort()
);
