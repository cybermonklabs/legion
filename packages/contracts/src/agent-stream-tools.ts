import {
  AGENT_STREAM_PLAN_STATUSES,
  AGENT_STREAM_PROTOCOL,
  AGENT_STREAM_SUBAGENT_STATES,
  AGENT_STREAM_TRUNCATION_SUFFIX,
  AGENT_STREAM_WORK_LIMITS,
  type AgentStreamPlanEntry,
  type AgentStreamPlanStatus,
  type AgentStreamSubagentState,
  capAgentStreamText,
  parseAgentStreamHistoryRequest,
} from "./agent-stream";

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

export const AGENT_STREAM_TOOL_STATUSES = [
  "pending",
  "in_progress",
  "completed",
  "failed",
  "incomplete",
] as const;
export type AgentStreamToolStatus = (typeof AGENT_STREAM_TOOL_STATUSES)[number];
export type AgentStreamToolEnd = Extract<
  AgentStreamToolStatus,
  "completed" | "failed" | "incomplete"
>;

export const AGENT_STREAM_TOOL_LIMITS = {
  lineChars: 2_000,
  questionChoices: 50,
  questions: 4,
  tasks: 64,
  diffLines: 400,
  diffChars: 16_000,
  viewBytes: 32 * 1024,
} as const;

export interface AgentStreamDiffLine {
  readonly kind: "context" | "added" | "removed";
  readonly text: string;
}

export interface AgentStreamDiffHunk {
  readonly oldStart: number;
  readonly newStart: number;
  readonly lines: readonly AgentStreamDiffLine[];
}

export interface AgentStreamDiffFile {
  readonly path: string;
  readonly hunks: readonly AgentStreamDiffHunk[];
}

export interface AgentStreamDiff {
  readonly files: readonly AgentStreamDiffFile[];
  readonly omitted?: number;
}

export interface AgentStreamQuestion {
  readonly question: string;
  readonly choices: readonly string[];
  readonly multiple?: boolean;
  readonly omitted?: number;
}

export interface AgentStreamPlan {
  readonly entries: readonly AgentStreamPlanEntry[];
  readonly omitted?: number;
}

export interface AgentStreamPlanChange {
  readonly content: string;
  readonly from?: AgentStreamPlanStatus;
  readonly to?: AgentStreamPlanStatus;
}

export interface AgentStreamToolChild {
  readonly id: string;
  readonly seq: number;
  readonly title: string;
  readonly agent?: string;
  readonly state: AgentStreamSubagentState;
  readonly transcriptCursor?: string;
}

export type AgentStreamToolCallView =
  | { readonly kind: "execute"; readonly command: string; readonly cwd?: string }
  | {
      readonly kind: "read";
      readonly path: string;
      readonly line?: number;
      readonly limit?: number;
    }
  | { readonly kind: "edit"; readonly path: string; readonly diff?: AgentStreamDiff }
  | { readonly kind: "search"; readonly query: string; readonly path?: string }
  | { readonly kind: "fetch"; readonly url: string; readonly query?: string }
  | { readonly kind: "fetch"; readonly url?: string; readonly query: string }
  | {
      readonly kind: "question";
      readonly question: AgentStreamQuestion;
      readonly more?: readonly AgentStreamQuestion[];
      readonly omitted?: number;
    }
  | {
      readonly kind: "subagent";
      readonly tasks: readonly { readonly title: string; readonly agent?: string }[];
      readonly omitted?: number;
    }
  | { readonly kind: "plan"; readonly plan?: AgentStreamPlan };

export type AgentStreamToolResultView =
  | { readonly kind: "execute"; readonly exitCode?: number }
  | { readonly kind: "edit"; readonly diff: AgentStreamDiff }
  | {
      readonly kind: "plan";
      readonly plan: AgentStreamPlan;
      readonly changes?: readonly AgentStreamPlanChange[];
      readonly changesOmitted?: number;
    }
  | {
      readonly kind: "subagent";
      readonly children: readonly AgentStreamToolChild[];
      readonly omitted?: number;
    };

type Read = (value: unknown) => unknown;

function isObject(value: unknown): value is Record<string, unknown> {
  return typeof value === "object" && value !== null && !Array.isArray(value);
}

function isMember<T extends string>(list: readonly T[], value: unknown): value is T {
  return typeof value === "string" && (list as readonly string[]).includes(value);
}

function isText(value: unknown, limit: number): value is string {
  return (
    typeof value === "string" &&
    value !== "" &&
    value.length <= limit + AGENT_STREAM_TRUNCATION_SUFFIX.length
  );
}

const line: Read = (value) =>
  isText(value, AGENT_STREAM_TOOL_LIMITS.lineChars) ? value : undefined;

const workText: Read = (value) =>
  isText(value, AGENT_STREAM_WORK_LIMITS.textChars) ? value : undefined;

const diffText: Read = (value) =>
  typeof value === "string" &&
  value.length <= AGENT_STREAM_TOOL_LIMITS.lineChars + AGENT_STREAM_TRUNCATION_SUFFIX.length
    ? value
    : undefined;

const integer: Read = (value) =>
  typeof value === "number" && Number.isSafeInteger(value) ? value : undefined;

const start: Read = (value) =>
  typeof value === "number" && Number.isSafeInteger(value) && value >= 0 ? value : undefined;

const positive: Read = (value) =>
  typeof value === "number" && Number.isSafeInteger(value) && value > 0 ? value : undefined;

const count = positive;

const boolean: Read = (value) => (typeof value === "boolean" ? value : undefined);

const member =
  <T extends string>(list: readonly T[]): Read =>
  (value) =>
    isMember(list, value) ? value : undefined;

const planStatus = member(AGENT_STREAM_PLAN_STATUSES);

const cursor: Read = (value) =>
  typeof value === "string" &&
  parseAgentStreamHistoryRequest({ before: value, type: "history", v: AGENT_STREAM_PROTOCOL }) !==
    null
    ? value
    : undefined;

function fieldsOf(
  value: unknown,
  required: Readonly<Record<string, Read>>,
  optional: Readonly<Record<string, Read>> = {}
): Record<string, unknown> | undefined {
  if (!isObject(value)) return undefined;
  const read: Record<string, unknown> = {};
  for (const [field, reader] of Object.entries(required)) {
    const got = reader(value[field]);
    if (got === undefined) return undefined;
    read[field] = got;
  }
  for (const [field, reader] of Object.entries(optional)) {
    const got = value[field] === undefined ? undefined : reader(value[field]);
    if (got !== undefined) read[field] = got;
  }
  return read;
}

const record =
  (required: Readonly<Record<string, Read>>, optional?: Readonly<Record<string, Read>>): Read =>
  (value) =>
    fieldsOf(value, required, optional);

const list =
  (max: number, each: Read): Read =>
  (value) => {
    if (!Array.isArray(value) || value.length > max) return undefined;
    const read = value.map(each);
    return read.includes(undefined) ? undefined : read;
  };

const question = record(
  { choices: list(AGENT_STREAM_TOOL_LIMITS.questionChoices, line), question: line },
  { multiple: boolean, omitted: count }
);

const plan = record(
  {
    entries: list(
      AGENT_STREAM_WORK_LIMITS.planEntries,
      record({ content: workText, status: planStatus }, { blocker: workText, phase: workText })
    ),
  },
  { omitted: count }
);

const diffLine = record({ kind: member(["context", "added", "removed"]), text: diffText });

const diffFile = record({
  hunks: list(
    AGENT_STREAM_TOOL_LIMITS.diffLines,
    record({
      lines: list(AGENT_STREAM_TOOL_LIMITS.diffLines, diffLine),
      newStart: start,
      oldStart: start,
    })
  ),
  path: line,
});

function diffSize(files: unknown): { readonly lines: number; readonly chars: number } {
  let lines = 0;
  let chars = 0;
  for (const file of Array.isArray(files) ? files : []) {
    const hunks = isObject(file) ? file["hunks"] : undefined;
    for (const hunk of Array.isArray(hunks) ? hunks : []) {
      const rows = isObject(hunk) ? hunk["lines"] : undefined;
      for (const row of Array.isArray(rows) ? rows : []) {
        const text = isObject(row) ? row["text"] : undefined;
        lines += 1;
        chars += typeof text === "string" ? text.length : 0;
      }
    }
  }
  return { chars, lines };
}

const diff: Read = (value) => {
  const read = fieldsOf(
    value,
    { files: list(AGENT_STREAM_TOOL_LIMITS.diffLines, diffFile) },
    { omitted: count }
  );
  if (read === undefined) return undefined;
  const { chars, lines } = diffSize(read["files"]);
  return lines <= AGENT_STREAM_TOOL_LIMITS.diffLines && chars <= AGENT_STREAM_TOOL_LIMITS.diffChars
    ? read
    : undefined;
};

const task = record({ title: line }, { agent: line });

const planChange: Read = (value) => {
  if (!isObject(value)) return undefined;
  const { content, from, to } = value;
  if (workText(content) === undefined || from === to) return undefined;
  if (from !== undefined && planStatus(from) === undefined) return undefined;
  if (to !== undefined && planStatus(to) === undefined) return undefined;
  return { content, ...(from !== undefined && { from }), ...(to !== undefined && { to }) };
};

const child = record(
  { id: line, seq: positive, state: member(AGENT_STREAM_SUBAGENT_STATES), title: line },
  { agent: line, transcriptCursor: cursor }
);

export function readAgentStreamToolKind(value: unknown): AgentStreamToolKind | undefined {
  return isMember(AGENT_STREAM_TOOL_KINDS, value) ? value : undefined;
}

export function readAgentStreamToolStatus(value: unknown): AgentStreamToolStatus | undefined {
  return isMember(AGENT_STREAM_TOOL_STATUSES, value) ? value : undefined;
}

export function readAgentStreamToolEnd(value: unknown): AgentStreamToolEnd | undefined {
  return value === "completed" || value === "failed" || value === "incomplete" ? value : undefined;
}

export type AgentStreamToolResultStatus = AgentStreamToolEnd | "in_progress";

export function readAgentStreamToolResultStatus(
  value: unknown
): AgentStreamToolResultStatus | undefined {
  return value === "in_progress" ? value : readAgentStreamToolEnd(value);
}

export function readAgentStreamToolTime(value: unknown): number | undefined {
  return typeof value === "number" && Number.isFinite(value) ? value : undefined;
}

function view<T>(
  kind: string,
  value: Record<string, unknown>,
  required: Readonly<Record<string, Read>>,
  optional?: Readonly<Record<string, Read>>
): T | undefined {
  const read = fieldsOf(value, required, optional);
  return read === undefined ? undefined : ({ kind, ...read } as T);
}

function callView(value: unknown): AgentStreamToolCallView | undefined {
  if (!isObject(value)) return undefined;
  const call = (
    required: Readonly<Record<string, Read>>,
    optional?: Readonly<Record<string, Read>>
  ) => view<AgentStreamToolCallView>(String(value["kind"]), value, required, optional);
  switch (value["kind"]) {
    case "execute":
      return call({ command: line }, { cwd: line });
    case "read":
      return call({ path: line }, { limit: positive, line: positive });
    case "edit":
      return call({ path: line }, { diff });
    case "search":
      return call({ query: line }, { path: line });
    case "fetch": {
      const read = call({}, { query: line, url: line });
      return read !== undefined && ("url" in read || "query" in read) ? read : undefined;
    }
    case "question":
      return call(
        { question },
        { more: list(AGENT_STREAM_TOOL_LIMITS.questions - 1, question), omitted: count }
      );
    case "subagent":
      return call({ tasks: list(AGENT_STREAM_TOOL_LIMITS.tasks, task) }, { omitted: count });
    case "plan":
      return call({}, { plan });
    default:
      return undefined;
  }
}

function resultView(value: unknown): AgentStreamToolResultView | undefined {
  if (!isObject(value)) return undefined;
  const result = (
    required: Readonly<Record<string, Read>>,
    optional?: Readonly<Record<string, Read>>
  ) => view<AgentStreamToolResultView>(String(value["kind"]), value, required, optional);
  switch (value["kind"]) {
    case "execute":
      return result({}, { exitCode: integer });
    case "edit":
      return result({ diff });
    case "plan": {
      const changes = list(AGENT_STREAM_WORK_LIMITS.planEntries, planChange)(value["changes"]);
      return result(
        { plan },
        changes === undefined ? {} : { changes: () => changes, changesOmitted: count }
      );
    }
    case "subagent":
      return result({ children: list(AGENT_STREAM_TOOL_LIMITS.tasks, child) }, { omitted: count });
    default:
      return undefined;
  }
}

const encoder = new TextEncoder();
const SEPARATOR_BYTES = 1;
const EMPTY_OBJECT_BYTES = 2;
const FIT_ROUNDS = 4;

function jsonBytes(value: unknown): number {
  return encoder.encode(JSON.stringify(value)).length;
}

function withinViewBytes(value: unknown): boolean {
  return jsonBytes(value) <= AGENT_STREAM_TOOL_LIMITS.viewBytes;
}

function keyBytes(key: string, empty: unknown): number {
  return jsonBytes({ [key]: empty }) - EMPTY_OBJECT_BYTES + SEPARATOR_BYTES;
}

class ViewRoom {
  readonly #budget: number;
  #left: number;
  #open = true;

  constructor(budget: number) {
    this.#budget = budget;
    this.#left = budget;
  }

  get charged(): number {
    return this.#budget - this.#left;
  }

  take(bytes: number): boolean {
    if (!this.#open) return false;
    if (bytes > this.#left) {
      this.#open = false;
      return false;
    }
    this.#left -= bytes;
    return true;
  }
}

function cutList<T>(
  room: ViewRoom,
  items: readonly T[],
  open = 0
): { readonly items: readonly T[]; readonly omitted: number } {
  const kept: T[] = [];
  if (room.take(open)) {
    for (const item of items) {
      if (!room.take(jsonBytes(item) + (kept.length === 0 ? 0 : SEPARATOR_BYTES))) break;
      kept.push(item);
    }
  }
  return { items: kept, omitted: items.length - kept.length };
}

function bareQuestion(asked: AgentStreamQuestion): AgentStreamQuestion {
  const omitted = (asked.omitted ?? 0) + asked.choices.length;
  return { ...asked, choices: [], ...(omitted > 0 && { omitted }) };
}

function cutChoices(room: ViewRoom, asked: AgentStreamQuestion): AgentStreamQuestion {
  const cut = cutList(room, asked.choices);
  const omitted = (asked.omitted ?? 0) + cut.omitted;
  return { ...asked, choices: cut.items, ...(omitted > 0 && { omitted }) };
}

function emptyPlan(entries: AgentStreamPlan): AgentStreamPlan {
  const omitted = (entries.omitted ?? 0) + entries.entries.length;
  return { entries: [], ...(omitted > 0 && { omitted }) };
}

function cutPlanEntries(room: ViewRoom, entries: AgentStreamPlan, open: number): AgentStreamPlan {
  const cut = cutList(room, entries.entries, open);
  const omitted = (entries.omitted ?? 0) + cut.omitted;
  return { entries: cut.items, ...(omitted > 0 && { omitted }) };
}

function diffLineCount(files: readonly AgentStreamDiffFile[]): number {
  let lines = 0;
  for (const file of files) {
    for (const hunk of file.hunks) lines += hunk.lines.length;
  }
  return lines;
}

function emptyDiff(changed: AgentStreamDiff): AgentStreamDiff {
  const omitted = (changed.omitted ?? 0) + diffLineCount(changed.files);
  return { files: [], ...(omitted > 0 && { omitted }) };
}

function cutDiffLines(room: ViewRoom, changed: AgentStreamDiff, open: number): AgentStreamDiff {
  const space = room.take(open);
  let omitted = changed.omitted ?? 0;
  const files: AgentStreamDiffFile[] = [];
  for (const file of changed.files) {
    const fileSpace =
      space &&
      room.take(
        jsonBytes({ hunks: [], path: file.path }) + (files.length === 0 ? 0 : SEPARATOR_BYTES)
      );
    const hunks: AgentStreamDiffHunk[] = [];
    for (const hunk of file.hunks) {
      const { newStart, oldStart } = hunk;
      const hunkSpace =
        fileSpace &&
        room.take(
          jsonBytes({ lines: [], newStart, oldStart }) + (hunks.length === 0 ? 0 : SEPARATOR_BYTES)
        );
      const lines: AgentStreamDiffLine[] = [];
      for (const each of hunk.lines) {
        const cost = jsonBytes(each) + (lines.length === 0 ? 0 : SEPARATOR_BYTES);
        if (hunkSpace && room.take(cost)) lines.push(each);
        else omitted += 1;
      }
      if (lines.length > 0) hunks.push({ lines, newStart, oldStart });
    }
    if (hunks.length > 0) files.push({ hunks, path: file.path });
  }
  return omitted > 0 ? { files, omitted } : { files };
}

function cutCallView(room: ViewRoom, read: AgentStreamToolCallView): AgentStreamToolCallView {
  switch (read.kind) {
    case "question": {
      const more = read.more ?? [];
      const left = (read.omitted ?? 0) + more.length;
      room.take(
        jsonBytes({
          kind: "question",
          question: bareQuestion(read.question),
          ...(left > 0 && { omitted: left }),
        })
      );
      const asked = cutChoices(room, read.question);
      const kept: AgentStreamQuestion[] = [];
      let omitted = read.omitted ?? 0;
      for (const each of more) {
        const open = kept.length === 0 ? keyBytes("more", []) : SEPARATOR_BYTES;
        if (room.take(jsonBytes(bareQuestion(each)) + open)) kept.push(cutChoices(room, each));
        else omitted += 1;
      }
      return {
        kind: "question",
        question: asked,
        ...(kept.length > 0 && { more: kept }),
        ...(omitted > 0 && { omitted }),
      };
    }
    case "subagent": {
      const left = (read.omitted ?? 0) + read.tasks.length;
      room.take(jsonBytes({ kind: "subagent", tasks: [], ...(left > 0 && { omitted: left }) }));
      const cut = cutList(room, read.tasks);
      const omitted = (read.omitted ?? 0) + cut.omitted;
      return { kind: "subagent", tasks: cut.items, ...(omitted > 0 && { omitted }) };
    }
    case "plan": {
      room.take(jsonBytes({ kind: "plan" }));
      const entries = read.plan;
      return {
        kind: "plan",
        ...(entries !== undefined && {
          plan: cutPlanEntries(room, entries, keyBytes("plan", emptyPlan(entries))),
        }),
      };
    }
    case "edit": {
      room.take(jsonBytes({ kind: "edit", path: read.path }));
      const changed = read.diff;
      return {
        kind: "edit",
        path: read.path,
        ...(changed !== undefined && {
          diff: cutDiffLines(room, changed, keyBytes("diff", emptyDiff(changed))),
        }),
      };
    }
    default:
      return read;
  }
}

function cutResultView(room: ViewRoom, read: AgentStreamToolResultView): AgentStreamToolResultView {
  switch (read.kind) {
    case "edit":
      room.take(jsonBytes({ diff: emptyDiff(read.diff), kind: "edit" }));
      return { diff: cutDiffLines(room, read.diff, 0), kind: "edit" };
    case "plan": {
      const changes = read.changes;
      const left = (read.changesOmitted ?? 0) + (changes?.length ?? 0);
      room.take(
        jsonBytes({
          kind: "plan",
          plan: emptyPlan(read.plan),
          ...(changes !== undefined && {
            changes: [],
            ...(left > 0 && { changesOmitted: left }),
          }),
        })
      );
      const fitted = cutPlanEntries(room, read.plan, 0);
      const cut = cutList(room, changes ?? []);
      const omitted = (read.changesOmitted ?? 0) + cut.omitted;
      return {
        kind: "plan",
        plan: fitted,
        ...(changes !== undefined && { changes: cut.items }),
        ...(omitted > 0 && { changesOmitted: omitted }),
      };
    }
    case "subagent": {
      const left = (read.omitted ?? 0) + read.children.length;
      room.take(jsonBytes({ children: [], kind: "subagent", ...(left > 0 && { omitted: left }) }));
      const cut = cutList(room, read.children);
      const omitted = (read.omitted ?? 0) + cut.omitted;
      return { children: cut.items, kind: "subagent", ...(omitted > 0 && { omitted }) };
    }
    default:
      return read;
  }
}

export function readAgentStreamToolCallView(value: unknown): AgentStreamToolCallView | undefined {
  const read = callView(value);
  return read !== undefined && withinViewBytes(read) ? read : undefined;
}

export function readAgentStreamToolResultView(
  value: unknown
): AgentStreamToolResultView | undefined {
  const read = resultView(value);
  return read !== undefined && withinViewBytes(read) ? read : undefined;
}

function fittedView<T>(cut: (room: ViewRoom) => T): T | undefined {
  let kept: T | undefined;
  let allowance = AGENT_STREAM_TOOL_LIMITS.viewBytes;
  for (let round = 0; round < FIT_ROUNDS; round += 1) {
    const fitted = cut(new ViewRoom(allowance));
    if (!withinViewBytes(fitted)) return kept;
    kept = fitted;
    const spare = AGENT_STREAM_TOOL_LIMITS.viewBytes - jsonBytes(fitted);
    if (spare <= 0) return kept;
    allowance += spare;
  }
  return kept;
}

export function fitAgentStreamToolCallView(value: unknown): AgentStreamToolCallView | undefined {
  const read = callView(value);
  if (read === undefined || withinViewBytes(read)) return read;
  return fittedView((room) => cutCallView(room, read));
}

export function fitAgentStreamToolResultView(
  value: unknown
): AgentStreamToolResultView | undefined {
  const read = resultView(value);
  if (read === undefined || withinViewBytes(read)) return read;
  return fittedView((room) => cutResultView(room, read));
}

export function capAgentStreamToolText(text: string): string {
  return capAgentStreamText(text, AGENT_STREAM_TOOL_LIMITS.lineChars);
}

export function capAgentStreamList<T>(
  items: readonly T[],
  max: number
): { readonly items: readonly T[]; readonly omitted?: number } {
  return items.length <= max
    ? { items }
    : { items: items.slice(0, max), omitted: items.length - max };
}

export function capAgentStreamDiff(
  files: readonly AgentStreamDiffFile[]
): AgentStreamDiff | undefined {
  let lines = 0;
  let chars = 0;
  let omitted = 0;
  const room = (line: AgentStreamDiffLine): boolean => {
    if (
      omitted === 0 &&
      lines < AGENT_STREAM_TOOL_LIMITS.diffLines &&
      chars + line.text.length <= AGENT_STREAM_TOOL_LIMITS.diffChars
    ) {
      lines += 1;
      chars += line.text.length;
      return true;
    }
    omitted += 1;
    return false;
  };
  const cut = files.flatMap((file) => {
    const hunks = file.hunks.flatMap((hunk) => {
      const kept = hunk.lines.filter(room);
      return kept.length === 0 ? [] : [{ ...hunk, lines: kept }];
    });
    return hunks.length === 0 ? [] : [{ hunks, path: capAgentStreamToolText(file.path) }];
  });
  if (cut.length === 0) return undefined;
  return omitted === 0 ? { files: cut } : { files: cut, omitted };
}
