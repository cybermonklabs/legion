import type { CheckWhen, DeliveryAttemptState, ResultCommitStands } from "@legion/contracts";
import { MAX_ISSUE_ADVANCES, MAX_ISSUE_BLOCKERS } from "@legion/contracts/dispatch-api-constants";

import type { Actor } from "../../api/types";
import { HANDOFF_DATA_TEXT_LABEL } from "../../components/scroller-labels";
import { DECISION_ACT_WORDS } from "../decision-card/decision-card-words";
import { DUE_DATE_REFUSAL_WORDS } from "../issue/due-date-words";
import { issueStatuses, statusLabel, statusText } from "../project/board-model";
import { ASK_RESOLUTION_WORDS, isViewer } from "../refs/actor";
import { POST_MARK_WORDS } from "../refs/post-marks";
import { notSentText } from "../writes/write-words";
import { NO_PULL_REQUEST_ON_BRANCHES_REASON } from "./check-facts";
import { freeze, HELP_LINES, KEY_REPORTS, MARGIN_SECTION_NAMES } from "./page-structure";
import { joinWords, PART_ANSWER_SOURCES, PART_UNASKED_SOURCES } from "./page-words-parts";
import { NO_VALUE_WORD, PROPERTY_LABELS } from "./property-labels";

export * from "./page-words-dashboard";
export * from "./page-words-j";
export * from "./page-words-l";
export * from "./page-words-m";
export * from "./page-words-n";
export * from "./page-words-s";
export * from "./page-words-t";
export * from "./page-words-threads";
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

export function nodeStateWords(type: NodeType): Readonly<Record<string, string>> | undefined {
  const byType: Partial<Record<NodeType, Readonly<Record<string, string>>>> = NODE_STATE_WORDS;
  return byType[type];
}

export type NodeState = AskState | CheckState | DecisionState;

const STATE_WORDS: Readonly<Record<NodeState, string>> = freeze({
  ...NODE_STATE_WORDS.ask,
  ...NODE_STATE_WORDS.check,
  ...NODE_STATE_WORDS.decision,
});

export function nodeStateWord(state: NodeState): string {
  return STATE_WORDS[state];
}

export function nodeTypeName(token: string): string {
  const names: Readonly<Record<string, string>> = NODE_TYPE_NAMES;
  return names[token] ?? token.replaceAll("_", " ");
}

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

export const CONTENTS_MARK_WORDS = joinWords("CONTENTS_MARK_WORDS", {
  children: "child issues",
  failing: "failing statements",
  for_review: "decisions to review",
  statements: "statements",
} as const);

export type ContentsMark = keyof typeof CONTENTS_MARK_WORDS;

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
  cycle: "Steps that need each other",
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
  no_estimate: "No estimate",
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
    comment: "comment",
    component: "component",
    issue: "issue",
    message: "message",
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
  conversation: "This issue holds nothing yet.",
  decisions: "This issue has no decisions yet.",
  files_filtered: "No file or document matches this filter.",
  no_match: "Nothing here holds these words.",
  plan: "This issue has no plan tasks yet.",
  spec: "This issue has no statements yet.",
  spec_no_decision_many: "No decision shaped these statements.",
  spec_no_decision_one: "No decision shaped this statement.",
  verification: "This issue has no checks yet.",
  verification_none: "No statement stands in this state.",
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

export function coverageGapKind(line: string): GapKind | undefined {
  return line.endsWith("has no check") ? "no_check" : undefined;
}

export const PROGRESS_NOUNS = joinWords("PROGRESS_NOUNS", {
  child: "child",
  children: "children",
  task: "item",
  tasks: "items",
} as const);

export const STATE_LINES = joinWords("STATE_LINES", {
  advances_at_cap: `An issue advances at most ${MAX_ISSUE_ADVANCES} priorities.`,
  closed: "This issue is closed.",
  no_pull_request_on_branches: NO_PULL_REQUEST_ON_BRANCHES_REASON,
  github_unreadable: "Details are unavailable for this repository.",
  subscription_wider:
    "Its subscription covers other issues and documents too, so it cannot be unsubscribed from this one alone.",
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
  /** What the Details Labels row says under the labels of an issue whose read serves
   *  `legion_label_by` as `unknown`: the issue carries the `legion` label and Dispatch does not
   *  know which event added it, so Legion does not take the label for a person's handover. */
  legion_label_unknown:
    "Legion label set; Dispatch does not know who set it, so it is not handed over. Set the label again to hand it over.",
  /** What the Details Labels row says under the labels of an issue in triage whose read serves a
   *  person's `legion` label with `status_seq` null: Dispatch does not know when the status last
   *  changed, so Legion does not take the label for a person's handover. */
  legion_status_move_unknown:
    "Legion label set; Dispatch does not know when the status last changed, so it is not handed over. To hand it over, move the issue out of triage and back, then set the label again.",
  /** What the Plan view says over its chart of the issue's steps read refused before it first
   *  answered, beside that read's Retry (`PlanFilterBody`): the runs Legion recorded, which the
   *  chart's actual bars are drawn from. */
  steps_unreadable: "Could not load Legion's runs.",
} as const);

export const ANSWER_LINES = joinWords("ANSWER_LINES", {
  loading_view: "Opening view…",
  copied: "Copied",
  copy_failed: "Copy failed",
  copy_failed_hint: "Copy failed - select the text",
  loading_priorities: "Loading priorities…",
  priorities_unreadable: "Could not load the priorities.",
  priorities_not_saved: "Could not save what this issue advances.",
  loading_handoff: "Loading handoff…",
  handoff_unreadable: "Could not load the handoff.",
  handoff_missing: "No such handoff exists.",
  handoffs_unreadable: "Could not load the handoffs.",
  legion_unreadable: "Could not load the Legion status.",
  references_loading: "Loading references…",
  references_unreadable: "Could not load the references.",
  change_not_sent: "Could not send the change.",
  change_not_confirmed:
    "Dispatch has not confirmed your change, which may have been posted, so Send posts it again as a new comment.",
  change_interrupted: notSentText(DECISION_ACT_WORDS.stopped.change),
  no_level_above: "This list has no level above this row.",
  saving_close: "Closing…",
  saving_components: "Saving components…",
  saving_field: "Saving…",
  saving_labels: "Saving labels…",
  saving_priorities: "Saving priorities…",
  saving_release: "Releasing…",
  saving_reopen: "Reopening…",
} as const);

export const CHECK_WHEN_WORDS = joinWords("CHECK_WHEN_WORDS", {
  after_merge: "after the merge",
  before_merge: "before the merge",
  default_branch: "on the default branch",
} as const satisfies Record<CheckWhen, string>);

export const RESULT_STANDS_WORDS = joinWords("RESULT_STANDS_WORDS", {
  at_basis: "Up to date",
  other_commit: NODE_STATE_WORDS.check.older,
  unknown: undefined,
} as const satisfies Record<ResultCommitStands["answer"], string | undefined>);

export const RESULT_VERDICT_WORDS = joinWords("RESULT_VERDICT_WORDS", {
  fail: "Fail",
  pass: "Pass",
} as const);

export const DELIVERY_STATE_WORDS = joinWords("DELIVERY_STATE_WORDS", {
  failed: "Not delivered",
  pending: "Sending",
  queued: "Queued",
  sent: "Delivered",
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
  also_under: "Also under",
  answer: "Answer",
  approval_document_criteria: "the verification",
  approval_document_decisions: "the decisions",
  approval_document_spec: "the spec",
  approval_latest: "latest",
  approval_request_changes_to: "to",
  approval_version_of: "of",
  cancel: "Cancel",
  change_answer: "Change answer",
  change_decision: "Change",
  children: "Children",
  control_name_of: "of",
  control_name_to: "to",
  count_of: "of",
  count_done: "done",
  close: "Close",
  close_document: "Back to the conversation",
  close_issue: "Close issue",
  components_inherited_from: "inherited from",
  components_none: "None",
  components_not_attached: "Not attached",
  components_retired: "retired",
  components_set: "Set components",
  contents: "Contents",
  composer_comment: "Comment",
  composer_question: "Question",
  copy: "Copy",
  copy_command: "Copy the command",
  copy_link: "Copy link",
  copy_reference: "Copy reference",
  diff_vs_current: "Diff vs current",
  details: "Details",
  deeper_row: "more row below",
  deeper_rows: "more rows below",
  history: "History",
  download_version: "Download version",
  edit: "Edit",
  editing: "Editing:",
  edit_parent: "Edit parent issue",
  edit_priorities: "Edit priorities",
  external_link_unsafe: "unsafe external link",
  filter: "Filter",
  filter_files: "Filter files and documents",
  fold: "Fold",
  folded_row: "row hidden inside",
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
  labels_left_one: "label",
  labels_left_many: "labels",
  route: "Route",
  name_version: "Name version",
  new_document: "New document",
  none: NO_VALUE_WORD,
  not_requested: "Not requested",
  no_repository: "No repository",
  not_running: "not running",
  other_nodes: "Files and documents",
  outline: "Outline",
  pin_issue: "Pin issue",
  post_deleted: POST_MARK_WORDS.deleted,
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
  save: "Save",
  save_blocked_by: "Save what it waits on",
  save_parent: "Save parent",
  save_route: "Save route",
  send_change: "Send change",
  send: "Send",
  serving_checks: "Checks serving it",
  serving_plan_tasks: "Plan tasks serving it",
  set_parent: "Set parent issue",
  show_version: "Show version",
  show_fields: "Show fields",
  hide_fields: "Hide fields",
  handoff_data: "Handoff data",
  handoff_data_text: HANDOFF_DATA_TEXT_LABEL,
  takeable: "free for another agent from",
  takeable_now: "free for another agent to take now",
  target_gone: "Deleted",
  target_stale: "Not updated since this decision changed",
  tree: "Issue tree",
  unassigned: "Unassigned",
  unchecked: "running state unknown",
  unfold: "Unfold",
  unpin_issue: "Unpin issue",
  unpin: "Unpin",
  whole_tree: "All issues under it",
  write: "Write to the conversation",
  write_placeholder: "Write at the top of the conversation…",
  reply_placeholder: "Your reply, under the row it answers…",
  edit_placeholder: "Your comment, as it should read…",
  write_on_issue: "Write on the issue instead",
  unsure: "Unsure",
  unnamed_author: "An agent",
  unknown_author: "Author unknown",
  unresponsive: "unresponsive",
  unresponsive_since: "since",
  upload: "Upload",
  upload_file: "Upload a file",
  version: "Version",
  written_by: "Written by",
  your_change: "Your change",
} as const);

export const BLOCK_ATTRIBUTE_LABELS = joinWords("BLOCK_ATTRIBUTE_LABELS", {
  about: "about",
  agent: "agent",
  answer: "answer",
  answered_at: "answered at",
  answered_by: "answered by",
  attests: "attests",
  base: "written against version",
  branches: "branches",
  ci_check: "CI check",
  ci_repo: "CI repository",
  copied_from: "copied from",
  copied_from_document: "copied from document",
  decided_by: "decided by",
  difference: "difference",
  docs: "documents",
  fixes_defect: "fixes defect",
  from_ask: "from question",
  invalid: "problem",
  issue: "source workflow",
  job: "job",
  joins: "joins",
  kept_by: "kept by",
  kept_text_sum: "sum of the kept words",
  kind: "kind",
  merges: "merges",
  model: "model",
  multiple: "more than one answer",
  name: "name",
  needs: "needs",
  negative_control: "negative control",
  no_statement: "no statement",
  owner: "task owner",
  parent: "stands under",
  procedure: "procedure",
  program: "program",
  pull_request: "pull request",
  removes: "removes",
  replaced: "replaced",
  role: "role",
  run: "run",
  runner: "runner",
  selected: "selected",
  selector: "selector",
  serves: "serves",
  shaped: "shaped",
  size: "size",
  skills: "skills",
  state: "state",
  statement: "statement",
  steps: "steps",
  subject: "subject",
  supports: "supports",
  surface: "surface",
  time_limit: "time limit",
  title: "title",
  type: "type",
  uncertainty: "uncertainty",
  uncertainty_reason: "why unsure",
  under: "under",
  urgency: "urgency",
  when: "when",
  workspace: "workspace",
} as const);

export function blockAttributeLabel(name: string): string {
  const labels: Readonly<Record<string, string>> = BLOCK_ATTRIBUTE_LABELS;
  return labels[name] ?? name.replaceAll("_", " ");
}

export const NODE_FACT_LABELS = joinWords("NODE_FACT_LABELS", {
  ci_unproved: "why no result",
  commit: "commit",
  compared_nothing: "why no comparison",
  excluded: "excluded",
  failed: "failed",
  not_counted: "counts for nothing",
  role: "role",
  screenshot: "screenshot",
  skipped: "skipped",
  stands: "how it stands",
  verdict: "verdict",
} as const);

export function nodeFactLabel(name: string): string {
  const labels: Readonly<Record<string, string>> = NODE_FACT_LABELS;
  return labels[name] ?? blockAttributeLabel(name);
}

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
  CONTENTS_MARK_WORDS,
  ISSUE_STATUS_WORDS,
  EMPTY_STATE_LINES,
  STATE_LINES,
  GAP_LINES,
  GAP_WORDS,
  PROGRESS_NOUNS,
  CHECK_WHEN_WORDS,
  RESULT_STANDS_WORDS,
  RESULT_VERDICT_WORDS,
  DELIVERY_STATE_WORDS,
  APPROVAL_STATE_WORDS,
  CONTROL_LABELS,
  PROPERTY_LABELS,
  MARGIN_SECTION_NAMES,
  BLOCK_ATTRIBUTE_LABELS,
  NODE_FACT_LABELS,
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
