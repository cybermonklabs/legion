/**
 * What a session's publisher says about a tool call beyond its name and arguments, and the two
 * state frames a viewer pins: the session's to-do list (`plan`) and the subagents it started
 * (`subagents`). Each publisher reads these from its runtime's own structured records and maps its
 * runtime's tool names to one table of kinds, so a viewer draws each call by its kind and never by
 * a runtime's tool name, and never parses a call's `argsText`.
 *
 * The kinds and statuses take the Agent Client Protocol's names where it has one (`ToolKind`,
 * `ToolCallStatus`, `PlanEntryStatus`) and add Legion's own where it has none.
 *
 * Everything here rides in optional fields of frames an older viewer already reads, which it
 * ignores, or in the two state frames, which a replay carries only to a viewer that names them
 * (`AgentStreamControlMessage.frames`). A reader of each field drops the field, never the frame,
 * when it does not have the shape below: a newer publisher can send a shape this build does not
 * know, and the call still draws from its name and arguments.
 */

import {
  AGENT_STREAM_PROTOCOL,
  AGENT_STREAM_TRUNCATION_SUFFIX,
  type AgentStreamControlMessage,
  capAgentStreamText,
} from "./agent-stream";

/** The kinds a call takes: ACP's `ToolKind` subset Legion's runtimes need, and Legion's `plan`
 *  (a to-do update), `subagent` (a call that starts subagents) and `question` (a form that waits
 *  for the person in the session's own terminal). */
export const AGENT_STREAM_TOOL_KINDS = [
  "read",
  "edit",
  "search",
  "execute",
  "fetch",
  "other",
  "plan",
  "subagent",
  "question",
] as const;
export type AgentStreamToolKind = (typeof AGENT_STREAM_TOOL_KINDS)[number];

/** ACP's `ToolCallStatus`, and Legion's `incomplete`: a call whose turn ended with no result. */
export const AGENT_STREAM_TOOL_STATUSES = [
  "pending",
  "in_progress",
  "completed",
  "failed",
  "incomplete",
] as const;
export type AgentStreamToolStatus = (typeof AGENT_STREAM_TOOL_STATUSES)[number];

/** ACP's `PlanEntryStatus`, and Oh My Pi's `blocked` and `abandoned`. */
export const AGENT_STREAM_PLAN_STATUSES = [
  "pending",
  "in_progress",
  "completed",
  "blocked",
  "abandoned",
] as const;
export type AgentStreamPlanStatus = (typeof AGENT_STREAM_PLAN_STATUSES)[number];

/** A subagent's state, from its runtime's lifecycle records: `incomplete` for a child whose session
 *  process ended with no end record for it. */
export const AGENT_STREAM_SUBAGENT_STATES = [
  "pending",
  "running",
  "completed",
  "failed",
  "incomplete",
] as const;
export type AgentStreamSubagentState = (typeof AGENT_STREAM_SUBAGENT_STATES)[number];

/** The state frames a viewer names in its replay request, so a replay carries them only to a
 *  viewer that reads them: an older viewer counts a frame of a kind it does not know in a replay
 *  as an unreadable record. */
export const AGENT_STREAM_STATE_FRAMES = ["plan", "subagents"] as const;
export type AgentStreamStateFrameName = (typeof AGENT_STREAM_STATE_FRAMES)[number];

/** Caps on each structured field. A list past its cap keeps its first items, or the subagents
 *  `capAgentStreamSubagents` keeps, in their order, and counts the rest in a count beside it
 *  (`omitted`, `imagesOmitted`); a text past its cap is cut as `capAgentStreamText` cuts it. */
export const AGENT_STREAM_TOOL_LIMITS = {
  /** A call's one-line title, a path, a URL, a query or a command. */
  lineChars: 2_000,
  /** A question's words, a subagent's task. */
  entryChars: 2_000,
  planEntries: 100,
  /** One plan entry's words, and each of its other texts. */
  planEntryChars: 500,
  questionChoices: 50,
  /** The questions one form asks; Claude Code's form asks four at most. */
  questions: 4,
  /** Lines of one edit's diff, across its files. */
  diffLines: 400,
  /** Characters of one edit's diff lines, across its files, as `toolChars` bounds its arguments. */
  diffChars: 16_000,
  /** Subagents in one `subagents` frame, and those a session's adapter keeps. */
  subagents: 64,
  /** A subagent's last tool calls, as Happy shows them. */
  recentCalls: 3,
  /** A subagent's final words, which its starting call's result holds whole. */
  outcomeChars: 2_000,
  /** A subagent's latest activity. */
  activityChars: 500,
  /** The tasks one subagent call starts. */
  subagentTasks: 64,
  /** Images on one message or result. */
  images: 16,
  /** One `plan` or `subagents` frame, as JSON: both ride in every replay that names them, beside
   *  the conversation, inside its 512 KiB. A publisher keeps a plan's first entries, and the
   *  subagents `capAgentStreamSubagents` keeps first, that fit. */
  stateFrameBytes: 48 * 1024,
} as const;

/** One line of a diff: `context`, `added` or `removed`, as assistant-ui's `CodeDiff` draws it. */
export interface AgentStreamDiffLine {
  readonly kind: "context" | "added" | "removed";
  readonly text: string;
}

/** One hunk of an edit, numbered as a unified diff numbers it. */
export interface AgentStreamDiffHunk {
  readonly oldStart: number;
  readonly newStart: number;
  readonly lines: readonly AgentStreamDiffLine[];
}

/** One file's change. A file the edit creates has no old lines; one it deletes has no new lines. */
export interface AgentStreamDiffFile {
  readonly path: string;
  readonly hunks: readonly AgentStreamDiffHunk[];
}

export interface AgentStreamDiff {
  readonly files: readonly AgentStreamDiffFile[];
  /** Diff lines past `diffLines` or `diffChars`, left out. */
  readonly omitted?: number;
}

export interface AgentStreamPlanEntry {
  /** The runtime's own id for the entry, where it keeps one (Claude Code's task id). */
  readonly id?: string;
  readonly content: string;
  readonly status: AgentStreamPlanStatus;
  /** The words of an entry in progress, where the runtime keeps them (Claude Code's
   *  `activeForm`). */
  readonly activeForm?: string;
  /** A blocked entry's blocker, in the runtime's words. */
  readonly blocker?: string;
  /** The phase the entry belongs to, where the runtime groups entries (Oh My Pi). */
  readonly phase?: string;
}

/** A to-do list, whole: a runtime sends its whole list each time and the newest replaces the
 *  last, as ACP's `plan` update does. */
export interface AgentStreamPlan {
  readonly entries: readonly AgentStreamPlanEntry[];
  /** Entries past `planEntries`, left out. */
  readonly omitted?: number;
}

/** A form that waits for the person in the session's own terminal. */
export interface AgentStreamQuestion {
  readonly question: string;
  readonly choices: readonly string[];
  readonly multiple?: boolean;
  /** Choices past `questionChoices`, left out. */
  readonly omitted?: number;
}

/** What a call's arguments say, by the call's kind. */
export type AgentStreamToolCallView =
  | { readonly kind: "execute"; readonly command: string; readonly cwd?: string }
  | {
      readonly kind: "read";
      readonly path: string;
      /** The first line read, from 1. */
      readonly line?: number;
      readonly limit?: number;
    }
  | { readonly kind: "edit"; readonly path: string; readonly diff?: AgentStreamDiff }
  | { readonly kind: "search"; readonly query: string; readonly path?: string }
  | { readonly kind: "fetch"; readonly url: string }
  | {
      readonly kind: "question";
      /** The form's first question, which an older viewer draws alone. */
      readonly question: AgentStreamQuestion;
      /** The form's later questions, in order, where it asks more than one. */
      readonly more?: readonly AgentStreamQuestion[];
      /** Questions past `questions`, counting the first, left out. */
      readonly omitted?: number;
    }
  | {
      readonly kind: "subagent";
      readonly tasks: readonly { readonly title: string; readonly agent?: string }[];
      readonly omitted?: number;
    }
  /** A to-do update whose arguments hold the whole list (Claude Code's `TodoWrite`). */
  | { readonly kind: "plan"; readonly plan?: AgentStreamPlan };

/** What only a call's result says, by the call's kind. An execute call's output is the result's
 *  own `output`, which the view draws as the terminal's output. */
export type AgentStreamToolResultView =
  | { readonly kind: "execute"; readonly exitCode?: number }
  | { readonly kind: "edit"; readonly diff: AgentStreamDiff }
  /** The whole list after this update. */
  | { readonly kind: "plan"; readonly plan: AgentStreamPlan }
  /** The ids of the children this call started (`AgentStreamSubagent.id`), with the count of
   *  those past `subagentTasks` left out. */
  | { readonly kind: "subagent"; readonly children: readonly string[]; readonly omitted?: number };

/** An image a message or a result holds. Its bytes stay off the stream: the viewer asks for them
 *  with the existing history request, `before` set to `cursor`, and each answer
 *  (`AgentStreamImagePiece`) holds one piece and the cursor of the next. */
export interface AgentStreamImage {
  readonly mimeType: string;
  readonly bytes: number;
  readonly cursor: string;
}

/** One piece of an image's bytes, base64, answered on a history request for an image's cursor.
 *  It is a history page with no frames because Dispatch's relay passes a session's answer to a
 *  history request only when it is a history page (`kind: "history"`, a `frames` array, the
 *  session's id), and every Dispatch already deployed has to pass it. `image` tells it apart: a
 *  viewer reads no page that carries `image` as turns, and no page of frames as a piece. */
export interface AgentStreamImagePiece {
  readonly v: 1;
  readonly kind: "history";
  readonly session_id: string;
  readonly frames: readonly [];
  readonly image: {
    readonly data: string;
    /** The cursor of the next piece; absent on the last. */
    readonly next?: string;
  };
}

/** The largest image a viewer joins and shows: the most a session takes in through Dispatch's own
 *  picture reads (`PICTURE_SHOWN_MAX_BYTES`). A larger one shows its type and size. */
export const AGENT_STREAM_IMAGE_SHOWN_MAX_BYTES = 3_750_000;

/** One of a subagent's last tool calls. */
export interface AgentStreamSubagentCall {
  readonly toolName: string;
  readonly kind?: AgentStreamToolKind;
  readonly title?: string;
  readonly status?: AgentStreamToolStatus;
}

/** A subagent the session started, keyed by its runtime's own id (Oh My Pi's job or agent id,
 *  Claude Code's agent id, Codex's thread id), with the call that started it as a link: one Oh My
 *  Pi `task` call starts several children, and a Codex child outlives its `spawn_agent` call. Its
 *  state, outcome, times, tool count, latest activity and last calls come from the runtime's
 *  lifecycle records for that child, never from the starting call's status or result. */
export interface AgentStreamSubagent {
  readonly id: string;
  readonly toolCallId: string;
  /** Its task, as one line. */
  readonly title: string;
  /** The kind of agent, where the runtime names one (`general-purpose`, `task`, a nickname). */
  readonly agent?: string;
  readonly state: AgentStreamSubagentState;
  /** Its final words, folded by the view. */
  readonly outcome?: string;
  readonly startedAt?: number;
  readonly endedAt?: number;
  readonly toolCount?: number;
  /** What it does now, in one line. */
  readonly activity?: string;
  readonly recentCalls?: readonly AgentStreamSubagentCall[];
  /** Its own to-do list, where its runtime keeps one apart from the session's (Oh My Pi, Codex). */
  readonly plan?: AgentStreamPlan;
  /** A history cursor for the child's own rows, where the runtime records them. */
  readonly transcript?: string;
}

function isObject(value: unknown): value is Record<string, unknown> {
  return typeof value === "object" && value !== null && !Array.isArray(value);
}

function isMember<T extends string>(list: readonly T[], value: unknown): value is T {
  return typeof value === "string" && (list as readonly string[]).includes(value);
}

function isCount(value: unknown): value is number {
  return typeof value === "number" && Number.isSafeInteger(value) && value >= 0;
}

function isTime(value: unknown): value is number {
  return typeof value === "number" && Number.isFinite(value);
}

/** A capped text may end with the truncation marker past its cap (`capAgentStreamText`). */
function isText(value: unknown, limit: number): value is string {
  return typeof value === "string" && value.length <= limit + AGENT_STREAM_TRUNCATION_SUFFIX.length;
}

function optional<T>(value: unknown, read: (value: unknown) => value is T): boolean {
  return value === undefined || read(value);
}

export function readAgentStreamToolKind(value: unknown): AgentStreamToolKind | undefined {
  return isMember(AGENT_STREAM_TOOL_KINDS, value) ? value : undefined;
}

export function readAgentStreamToolStatus(value: unknown): AgentStreamToolStatus | undefined {
  return isMember(AGENT_STREAM_TOOL_STATUSES, value) ? value : undefined;
}

function isPlanEntry(value: unknown): value is AgentStreamPlanEntry {
  if (!isObject(value)) return false;
  const entryText = (v: unknown): v is string => isText(v, AGENT_STREAM_TOOL_LIMITS.planEntryChars);
  return (
    entryText(value["content"]) &&
    isMember(AGENT_STREAM_PLAN_STATUSES, value["status"]) &&
    optional(value["id"], entryText) &&
    optional(value["activeForm"], entryText) &&
    optional(value["blocker"], entryText) &&
    optional(value["phase"], entryText)
  );
}

/** The plan `value` holds, or undefined for any other shape. */
export function readAgentStreamPlan(value: unknown): AgentStreamPlan | undefined {
  if (!isObject(value)) return undefined;
  const { entries, omitted } = value;
  if (
    !Array.isArray(entries) ||
    entries.length > AGENT_STREAM_TOOL_LIMITS.planEntries ||
    !entries.every(isPlanEntry) ||
    !optional(omitted, isCount)
  ) {
    return undefined;
  }
  return value as unknown as AgentStreamPlan;
}

function isDiffLine(value: unknown): value is AgentStreamDiffLine {
  return (
    isObject(value) &&
    (value["kind"] === "context" || value["kind"] === "added" || value["kind"] === "removed") &&
    typeof value["text"] === "string"
  );
}

function isDiffHunk(value: unknown): value is AgentStreamDiffHunk {
  return (
    isObject(value) &&
    isCount(value["oldStart"]) &&
    isCount(value["newStart"]) &&
    Array.isArray(value["lines"]) &&
    value["lines"].every(isDiffLine)
  );
}

function isDiffFile(value: unknown): value is AgentStreamDiffFile {
  return (
    isObject(value) &&
    isText(value["path"], AGENT_STREAM_TOOL_LIMITS.lineChars) &&
    Array.isArray(value["hunks"]) &&
    value["hunks"].every(isDiffHunk)
  );
}

function isDiff(value: unknown): value is AgentStreamDiff {
  if (!isObject(value) || !Array.isArray(value["files"]) || !optional(value["omitted"], isCount)) {
    return false;
  }
  if (!value["files"].every(isDiffFile)) return false;
  let lines = 0;
  let chars = 0;
  for (const file of value["files"] as AgentStreamDiffFile[]) {
    for (const hunk of file.hunks) {
      lines += hunk.lines.length;
      for (const line of hunk.lines) chars += line.text.length;
    }
  }
  return lines <= AGENT_STREAM_TOOL_LIMITS.diffLines && chars <= AGENT_STREAM_TOOL_LIMITS.diffChars;
}

function isQuestion(value: unknown): value is AgentStreamQuestion {
  return (
    isObject(value) &&
    isText(value["question"], AGENT_STREAM_TOOL_LIMITS.entryChars) &&
    Array.isArray(value["choices"]) &&
    value["choices"].length <= AGENT_STREAM_TOOL_LIMITS.questionChoices &&
    value["choices"].every((choice) => isText(choice, AGENT_STREAM_TOOL_LIMITS.entryChars)) &&
    optional(value["multiple"], (v): v is boolean => typeof v === "boolean") &&
    optional(value["omitted"], isCount)
  );
}

function isLine(value: unknown): value is string {
  return isText(value, AGENT_STREAM_TOOL_LIMITS.lineChars);
}

function isPositive(value: unknown): value is number {
  return isCount(value) && value > 0;
}

/** The view a call's part holds, or undefined for a shape this build does not know. */
export function readAgentStreamToolCallView(value: unknown): AgentStreamToolCallView | undefined {
  if (!isObject(value)) return undefined;
  switch (value["kind"]) {
    case "execute":
      return isLine(value["command"]) && optional(value["cwd"], isLine)
        ? (value as AgentStreamToolCallView)
        : undefined;
    case "read":
      return isLine(value["path"]) &&
        optional(value["line"], isPositive) &&
        optional(value["limit"], isPositive)
        ? (value as AgentStreamToolCallView)
        : undefined;
    case "edit":
      return isLine(value["path"]) && optional(value["diff"], isDiff)
        ? (value as AgentStreamToolCallView)
        : undefined;
    case "search":
      return isLine(value["query"]) && optional(value["path"], isLine)
        ? (value as AgentStreamToolCallView)
        : undefined;
    case "fetch":
      return isLine(value["url"]) ? (value as AgentStreamToolCallView) : undefined;
    case "question": {
      const more = value["more"];
      return isQuestion(value["question"]) &&
        (more === undefined ||
          (Array.isArray(more) &&
            more.length < AGENT_STREAM_TOOL_LIMITS.questions &&
            more.every(isQuestion))) &&
        optional(value["omitted"], isCount)
        ? (value as AgentStreamToolCallView)
        : undefined;
    }
    case "subagent": {
      const tasks = value["tasks"];
      return Array.isArray(tasks) &&
        tasks.length <= AGENT_STREAM_TOOL_LIMITS.subagentTasks &&
        tasks.every(
          (task) =>
            isObject(task) &&
            isText(task["title"], AGENT_STREAM_TOOL_LIMITS.entryChars) &&
            optional(task["agent"], isLine)
        ) &&
        optional(value["omitted"], isCount)
        ? (value as AgentStreamToolCallView)
        : undefined;
    }
    case "plan":
      return value["plan"] === undefined || readAgentStreamPlan(value["plan"]) !== undefined
        ? (value as AgentStreamToolCallView)
        : undefined;
    default:
      return undefined;
  }
}

/** The view a result holds, or undefined for a shape this build does not know. */
export function readAgentStreamToolResultView(
  value: unknown
): AgentStreamToolResultView | undefined {
  if (!isObject(value)) return undefined;
  switch (value["kind"]) {
    case "execute":
      return optional(value["exitCode"], (v): v is number => Number.isSafeInteger(v))
        ? (value as AgentStreamToolResultView)
        : undefined;
    case "edit":
      return isDiff(value["diff"]) ? (value as AgentStreamToolResultView) : undefined;
    case "plan":
      return readAgentStreamPlan(value["plan"]) === undefined
        ? undefined
        : (value as AgentStreamToolResultView);
    case "subagent": {
      const children = value["children"];
      return Array.isArray(children) &&
        children.length <= AGENT_STREAM_TOOL_LIMITS.subagentTasks &&
        children.every(isLine) &&
        optional(value["omitted"], isCount)
        ? (value as AgentStreamToolResultView)
        : undefined;
    }
    default:
      return undefined;
  }
}

function isImage(value: unknown): value is AgentStreamImage {
  return (
    isObject(value) &&
    isLine(value["mimeType"]) &&
    isCount(value["bytes"]) &&
    typeof value["cursor"] === "string" &&
    value["cursor"].length > 0
  );
}

/** The images `value` lists, or undefined for any other shape. */
export function readAgentStreamImages(value: unknown): readonly AgentStreamImage[] | undefined {
  return Array.isArray(value) &&
    value.length <= AGENT_STREAM_TOOL_LIMITS.images &&
    value.every(isImage)
    ? value
    : undefined;
}

/** The piece of an image's bytes `value` holds, answered on `sessionID`'s history request for an
 *  image's cursor, or undefined for any other shape, another session's answer and a page that
 *  holds frames. */
export function readAgentStreamImagePiece(
  value: unknown,
  sessionID: string
): AgentStreamImagePiece | undefined {
  if (
    !isObject(value) ||
    value["v"] !== AGENT_STREAM_PROTOCOL ||
    value["kind"] !== "history" ||
    value["session_id"] !== sessionID ||
    !Array.isArray(value["frames"]) ||
    value["frames"].length > 0 ||
    !isObject(value["image"])
  ) {
    return undefined;
  }
  const { data, next } = value["image"];
  return typeof data === "string" &&
    (next === undefined || (typeof next === "string" && next !== ""))
    ? (value as unknown as AgentStreamImagePiece)
    : undefined;
}

/** The count of what a capped list left out (`omitted`, `imagesOmitted`), or undefined for any
 *  value that is no such count. */
export function readAgentStreamOmitted(value: unknown): number | undefined {
  return isCount(value) ? value : undefined;
}

/** The count of running children a `subagents` frame left out (`runningOmitted`), or undefined
 *  for any value that is no such count or that counts more than the frame's `omitted`. */
export function readAgentStreamRunningOmitted(
  value: unknown,
  omitted: number | undefined
): number | undefined {
  return isCount(value) && value <= (omitted ?? 0) ? value : undefined;
}

function isSubagentCall(value: unknown): value is AgentStreamSubagentCall {
  return (
    isObject(value) &&
    isLine(value["toolName"]) &&
    optional(
      value["kind"],
      (v): v is AgentStreamToolKind => readAgentStreamToolKind(v) !== undefined
    ) &&
    optional(value["title"], isLine) &&
    optional(
      value["status"],
      (v): v is AgentStreamToolStatus => readAgentStreamToolStatus(v) !== undefined
    )
  );
}

function isSubagent(value: unknown): value is AgentStreamSubagent {
  if (!isObject(value)) return false;
  const outcome = (v: unknown): v is string => isText(v, AGENT_STREAM_TOOL_LIMITS.outcomeChars);
  const activity = (v: unknown): v is string => isText(v, AGENT_STREAM_TOOL_LIMITS.activityChars);
  const calls = value["recentCalls"];
  return (
    isLine(value["id"]) &&
    isLine(value["toolCallId"]) &&
    isText(value["title"], AGENT_STREAM_TOOL_LIMITS.entryChars) &&
    optional(value["agent"], isLine) &&
    isMember(AGENT_STREAM_SUBAGENT_STATES, value["state"]) &&
    optional(value["outcome"], outcome) &&
    optional(value["startedAt"], isTime) &&
    optional(value["endedAt"], isTime) &&
    optional(value["toolCount"], isCount) &&
    optional(value["activity"], activity) &&
    (calls === undefined ||
      (Array.isArray(calls) &&
        calls.length <= AGENT_STREAM_TOOL_LIMITS.recentCalls &&
        calls.every(isSubagentCall))) &&
    (value["plan"] === undefined || readAgentStreamPlan(value["plan"]) !== undefined) &&
    optional(value["transcript"], (v): v is string => typeof v === "string" && v.length > 0)
  );
}

/** The subagents `value` lists, or undefined for any other shape. */
export function readAgentStreamSubagents(
  value: unknown
): readonly AgentStreamSubagent[] | undefined {
  return Array.isArray(value) &&
    value.length <= AGENT_STREAM_TOOL_LIMITS.subagents &&
    value.every(isSubagent)
    ? value
    : undefined;
}

/** The state frame names a replay request carries, in the order given, each once, or undefined
 *  for a value that lists none of them; names this build does not know are dropped. */
export function readAgentStreamStateFrameNames(
  value: unknown
): readonly AgentStreamStateFrameName[] | undefined {
  if (!Array.isArray(value)) return undefined;
  const names: AgentStreamStateFrameName[] = [];
  for (const name of value) {
    if (isMember(AGENT_STREAM_STATE_FRAMES, name) && !names.includes(name)) names.push(name);
  }
  return names.length === 0 ? undefined : names;
}

/** A `replay` or `watch` control message, with the state frames a replay names, or null for any
 *  other message. A list of names that holds none this build knows reads as no list. */
export function parseAgentStreamControlMessage(value: unknown): AgentStreamControlMessage | null {
  if (!isObject(value) || value["v"] !== AGENT_STREAM_PROTOCOL) return null;
  const type = value["type"];
  if (type !== "replay" && type !== "watch") return null;
  const frames = type === "replay" ? readAgentStreamStateFrameNames(value["frames"]) : undefined;
  return { type, v: AGENT_STREAM_PROTOCOL, ...(frames === undefined ? {} : { frames }) };
}

/** A list of `items` cut to `limit`, with the count it left out. */
export function capAgentStreamList<T>(
  items: readonly T[],
  limit: number
): { readonly items: readonly T[]; readonly omitted?: number } {
  return items.length <= limit
    ? { items }
    : { items: items.slice(0, limit), omitted: items.length - limit };
}

/** `value` cut to `lineChars`: a title, a path, a URL, a query, a command, a name or an id. */
export function capAgentStreamLine(value: string): string {
  return capAgentStreamText(value, AGENT_STREAM_TOOL_LIMITS.lineChars);
}

/** The first line of `value` that holds words, trimmed, since a title is one line; `value`
 *  trimmed where no line holds any. */
export function agentStreamFirstLine(value: string): string {
  return (
    value
      .split("\n")
      .map((line) => line.trim())
      .find((line) => line !== "") ?? value.trim()
  );
}

/** `entries` as a whole plan: each text of each entry cut to `planEntryChars`, and the entries
 *  past `planEntries` left out and counted. */
export function capAgentStreamPlan(entries: readonly AgentStreamPlanEntry[]): AgentStreamPlan {
  const cap = (text: string) => capAgentStreamText(text, AGENT_STREAM_TOOL_LIMITS.planEntryChars);
  const kept = capAgentStreamList(entries, AGENT_STREAM_TOOL_LIMITS.planEntries);
  return {
    entries: kept.items.map((entry) => ({
      ...(entry.id === undefined ? {} : { id: cap(entry.id) }),
      content: cap(entry.content),
      status: entry.status,
      ...(entry.activeForm === undefined ? {} : { activeForm: cap(entry.activeForm) }),
      ...(entry.blocker === undefined ? {} : { blocker: cap(entry.blocker) }),
      ...(entry.phase === undefined ? {} : { phase: cap(entry.phase) }),
    })),
    ...(kept.omitted === undefined ? {} : { omitted: kept.omitted }),
  };
}

/** One question of a form: its words and each choice cut to `entryChars`, and its choices past
 *  `questionChoices` left out and counted. */
export function agentStreamQuestion(asked: {
  readonly question: string;
  readonly choices: readonly string[];
  readonly multiple?: boolean | undefined;
}): AgentStreamQuestion {
  const { entryChars, questionChoices } = AGENT_STREAM_TOOL_LIMITS;
  const kept = capAgentStreamList(asked.choices, questionChoices);
  return {
    choices: kept.items.map((choice) => capAgentStreamText(choice, entryChars)),
    question: capAgentStreamText(asked.question, entryChars),
    ...(asked.multiple === undefined ? {} : { multiple: asked.multiple }),
    ...(kept.omitted === undefined ? {} : { omitted: kept.omitted }),
  };
}

/** A form's questions, in order, as a `question` call's view: its first, which an older viewer
 *  draws alone, the later ones up to `questions` in all, and the count of the rest. Undefined
 *  for a form that asks none. */
export function agentStreamQuestionView(
  questions: readonly AgentStreamQuestion[]
): Extract<AgentStreamToolCallView, { kind: "question" }> | undefined {
  const kept = capAgentStreamList(questions, AGENT_STREAM_TOOL_LIMITS.questions);
  const [question, ...more] = kept.items;
  if (question === undefined) return undefined;
  return {
    kind: "question",
    question,
    ...(more.length === 0 ? {} : { more }),
    ...(kept.omitted === undefined ? {} : { omitted: kept.omitted }),
  };
}

/** The children a call started, by id, as its result's view: each id cut to `lineChars`, and the
 *  children past `subagentTasks` left out and counted. */
export function agentStreamChildrenView(
  ids: readonly string[]
): Extract<AgentStreamToolResultView, { kind: "subagent" }> {
  const kept = capAgentStreamList(ids, AGENT_STREAM_TOOL_LIMITS.subagentTasks);
  return {
    children: kept.items.map(capAgentStreamLine),
    kind: "subagent",
    ...(kept.omitted === undefined ? {} : { omitted: kept.omitted }),
  };
}

/** `files` as one edit's diff: its lines in order while they fit `diffLines` and `diffChars`
 *  across every file, up to the first line that does not fit, so the diff keeps no line past one
 *  it left out. Each line from that one on is counted as left out, and a hunk or a file that
 *  keeps no line goes with its lines. Undefined where no file has a line. */
export function capAgentStreamDiff(
  files: readonly AgentStreamDiffFile[]
): AgentStreamDiff | undefined {
  const { diffChars, diffLines, lineChars } = AGENT_STREAM_TOOL_LIMITS;
  let lines = 0;
  let chars = 0;
  let omitted = 0;
  let full = false;
  let changed = false;
  const kept: AgentStreamDiffFile[] = [];
  for (const file of files) {
    const hunks: AgentStreamDiffHunk[] = [];
    for (const hunk of file.hunks) {
      let fit = 0;
      for (const line of hunk.lines) {
        if (full || lines === diffLines || chars + line.text.length > diffChars) {
          full = true;
          break;
        }
        lines += 1;
        chars += line.text.length;
        fit += 1;
      }
      changed ||= hunk.lines.length > 0;
      omitted += hunk.lines.length - fit;
      if (fit === hunk.lines.length && fit > 0) hunks.push(hunk);
      else if (fit > 0) hunks.push({ ...hunk, lines: hunk.lines.slice(0, fit) });
    }
    if (hunks.length > 0) kept.push({ hunks, path: capAgentStreamText(file.path, lineChars) });
  }
  if (!changed) return undefined;
  return omitted === 0 ? { files: kept } : { files: kept, omitted };
}

/** Whether a subagent in `state` has ended, so the bar no longer pins it. */
export function agentStreamSubagentEnded(
  state: AgentStreamSubagentState
): state is Exclude<AgentStreamSubagentState, "pending" | "running"> {
  return state !== "pending" && state !== "running";
}

/** The child a list of subagents past its cap leaves out first: the oldest that has ended, else
 *  the oldest. A child that still runs goes only once no ended one is left, never for its place
 *  in the list alone. */
export function agentStreamSubagentToEvict<T extends { readonly state: AgentStreamSubagentState }>(
  children: Iterable<T>
): T | undefined {
  let oldest: T | undefined;
  for (const child of children) {
    if (agentStreamSubagentEnded(child.state)) return child;
    oldest ??= child;
  }
  return oldest;
}

/** `subagents` cut to `limit` as `agentStreamSubagentToEvict` leaves children out, in their
 *  order, with the count it left out. */
export function capAgentStreamSubagents<T extends { readonly state: AgentStreamSubagentState }>(
  subagents: readonly T[],
  limit: number = AGENT_STREAM_TOOL_LIMITS.subagents
): { readonly items: readonly T[]; readonly omitted?: number } {
  const excess = subagents.length - limit;
  if (excess <= 0) return { items: subagents };
  const ended = subagents.filter((child) => agentStreamSubagentEnded(child.state)).length;
  let endedLeft = Math.min(excess, ended);
  let runningLeft = excess - endedLeft;
  const items = subagents.filter((child) => {
    if (agentStreamSubagentEnded(child.state)) {
      if (endedLeft === 0) return true;
      endedLeft -= 1;
      return false;
    }
    if (runningLeft === 0) return true;
    runningLeft -= 1;
    return false;
  });
  return { items, omitted: excess };
}

/** How many forgotten children an `AgentStreamSubagentRoster` remembers by id, the newest, and
 *  how many calls whose children it forgot: enough for every child a long session starts, while a
 *  session that never ends keeps a bounded set. */
const FORGOTTEN_SUBAGENTS = 4_096;

/** What a roster holds of the children it forgot that one call started. */
interface ForgottenOfCall {
  /** Those with no recorded end. */
  running: number;
  /** Whether one ended failed, and whether one ended with no record of its end. */
  failed: boolean;
  incomplete: boolean;
}

/**
 * The subagents a session's adapter keeps for its `subagents` frame, by id in the order it first
 * hears of each, at most `limit`. Past it, the roster forgets the child `agentStreamSubagentToEvict`
 * picks and remembers its id, so a later record that names a forgotten child neither makes it
 * again nor counts it again: `omitted` counts each child it forgot once.
 *
 * A child forgotten while it runs is counted apart (`runningOmitted`), and holds its call in
 * progress (`callStatus`), until a record of its end reaches `leftOutEnded` or the session's
 * process ends (`endLeftOut`): the frame no longer lists it, so no reader can take its end from the
 * list. The roster remembers only the newest forgotten ids, so a child whose id it no longer
 * remembers stays counted as running until the process ends.
 */
export class AgentStreamSubagentRoster<T extends { readonly toolCallId: string }> {
  readonly #children = new Map<string, T>();
  /** Each forgotten child, oldest first: the call that started it while it has no recorded end,
   *  else undefined. */
  readonly #forgotten = new Map<string, string | undefined>();
  /** By call, oldest first. */
  readonly #calls = new Map<string, ForgottenOfCall>();
  readonly #state: (child: T) => AgentStreamSubagentState;
  readonly #forget: ((child: T) => void) | undefined;
  readonly #limit: number;
  #omitted = 0;
  #runningOmitted = 0;

  constructor(options: {
    /** The state a child shows now, by which the roster picks the child it forgets. */
    readonly state: (child: T) => AgentStreamSubagentState;
    /** Lets go of what the adapter holds for a child the roster forgets. */
    readonly forget?: (child: T) => void;
    readonly limit?: number;
  }) {
    this.#state = options.state;
    this.#forget = options.forget;
    this.#limit = options.limit ?? AGENT_STREAM_TOOL_LIMITS.subagents;
  }

  /** The children kept, oldest first. */
  values(): IterableIterator<T> {
    return this.#children.values();
  }

  get(id: string): T | undefined {
    return this.#children.get(id);
  }

  /** How many children the roster forgot. */
  get omitted(): number {
    return this.#omitted;
  }

  /** How many of the children the roster forgot have no recorded end. */
  get runningOmitted(): number {
    return this.#runningOmitted;
  }

  /** The ids of the forgotten children with no recorded end that the roster still remembers,
   *  oldest first. */
  leftOutRunning(): string[] {
    return [...this.#forgotten].flatMap(([id, call]) => (call === undefined ? [] : [id]));
  }

  /** The child `id`: the one the roster keeps, else `make()`'s, kept as the newest. Undefined for
   *  a child the roster forgot, now or before. */
  child(id: string, make: () => T): T | undefined {
    const known = this.#children.get(id);
    if (known !== undefined || this.#forgotten.has(id)) return known;
    this.#children.set(id, make());
    while (this.#children.size > this.#limit) {
      const shown = [...this.#children].map(([key, child]) => ({
        child,
        key,
        state: this.#state(child),
      }));
      const evicted = agentStreamSubagentToEvict(shown);
      if (evicted === undefined) break;
      this.#children.delete(evicted.key);
      this.#remember(evicted.key, evicted.child.toolCallId, evicted.state);
      this.#omitted += 1;
      this.#forget?.(evicted.child);
    }
    return this.#children.get(id);
  }

  /** A record says the child `id` is in `state`: a forgotten child with no recorded end that has
   *  now ended moves from the running children left out to the ended ones. Whether it moved. */
  leftOutEnded(id: string, state: AgentStreamSubagentState): boolean {
    const toolCallId = this.#forgotten.get(id);
    if (toolCallId === undefined || !agentStreamSubagentEnded(state)) return false;
    this.#forgotten.set(id, undefined);
    this.#runningOmitted -= 1;
    const call = this.#calls.get(toolCallId);
    if (call !== undefined) {
      call.running -= 1;
      call.failed ||= state === "failed";
      call.incomplete ||= state === "incomplete";
    }
    return true;
  }

  /** The session's process ended: each forgotten child with no recorded end, its id remembered
   *  or not, ended with none (`incomplete`). */
  endLeftOut(): void {
    for (const [id, call] of this.#forgotten) {
      if (call !== undefined) this.#forgotten.set(id, undefined);
    }
    for (const call of this.#calls.values()) {
      if (call.running === 0) continue;
      call.running = 0;
      call.incomplete = true;
    }
    this.#runningOmitted = 0;
  }

  /** The status the children of the call `toolCallId` give it, those kept and those forgotten:
   *  in progress while one has no recorded end, else failed where one failed, incomplete where
   *  one ended with no record of its end, else completed. Undefined for a call none of whose
   *  children the roster keeps, and whose forgotten ones it no longer remembers. */
  callStatus(toolCallId: string): AgentStreamToolStatus | undefined {
    const states: AgentStreamSubagentState[] = [];
    for (const child of this.#children.values()) {
      if (child.toolCallId === toolCallId) states.push(this.#state(child));
    }
    const forgotten = this.#calls.get(toolCallId);
    if (states.length === 0 && forgotten === undefined) return undefined;
    if ((forgotten?.running ?? 0) > 0 || states.some((state) => !agentStreamSubagentEnded(state))) {
      return "in_progress";
    }
    if (forgotten?.failed === true || states.includes("failed")) return "failed";
    return forgotten?.incomplete === true || states.includes("incomplete")
      ? "incomplete"
      : "completed";
  }

  /** Forgets every child, and whom it forgot; whether it held any. */
  clear(): boolean {
    const held = this.#children.size > 0 || this.#omitted > 0;
    this.#children.clear();
    this.#forgotten.clear();
    this.#calls.clear();
    this.#omitted = 0;
    this.#runningOmitted = 0;
    return held;
  }

  /** Remembers the forgotten child `id`, of the call `toolCallId`, in `state`. An id the roster
   *  stops remembering keeps its count: its end can no longer be told, so only the end of the
   *  process ends it. Past the bound, it lets go of the oldest call whose forgotten children have
   *  all ended. */
  #remember(id: string, toolCallId: string, state: AgentStreamSubagentState): void {
    const ended = agentStreamSubagentEnded(state);
    this.#forgotten.set(id, ended ? undefined : toolCallId);
    if (this.#forgotten.size > FORGOTTEN_SUBAGENTS) {
      this.#forgotten.delete(this.#forgotten.keys().next().value as string);
    }
    let call = this.#calls.get(toolCallId);
    if (call === undefined) {
      call = { failed: false, incomplete: false, running: 0 };
      this.#calls.set(toolCallId, call);
      if (this.#calls.size > FORGOTTEN_SUBAGENTS) {
        for (const [key, held] of this.#calls) {
          if (held.running > 0) continue;
          this.#calls.delete(key);
          break;
        }
      }
    }
    if (!ended) {
      call.running += 1;
      this.#runningOmitted += 1;
    }
    call.failed ||= state === "failed";
    call.incomplete ||= state === "incomplete";
  }
}
