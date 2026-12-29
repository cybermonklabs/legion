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
  { id: line, state: member(AGENT_STREAM_SUBAGENT_STATES), title: line },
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

export function readAgentStreamToolCallView(value: unknown): AgentStreamToolCallView | undefined {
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

export function readAgentStreamToolResultView(
  value: unknown
): AgentStreamToolResultView | undefined {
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
