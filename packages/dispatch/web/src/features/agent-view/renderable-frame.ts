import type {
  AgentStreamCommand,
  AgentStreamFrame,
  AgentStreamMessage,
  AgentStreamPart,
  AgentStreamToolResult,
} from "@legion/contracts";
import {
  AGENT_STREAM_LIMITS,
  AGENT_STREAM_PROTOCOL,
  AGENT_STREAM_TRUNCATION_SUFFIX,
  isAgentStreamTurnFrame,
  isTypableCommandName,
  readAgentStreamEventKind,
} from "@legion/contracts/agent-stream";
import {
  AGENT_STREAM_TOOL_LIMITS,
  readAgentStreamImages,
  readAgentStreamOmitted,
  readAgentStreamPlan,
  readAgentStreamRunningOmitted,
  readAgentStreamSubagentIds,
  readAgentStreamSubagents,
  readAgentStreamToolCallView,
  readAgentStreamToolKind,
  readAgentStreamToolResultView,
  readAgentStreamToolStatus,
} from "@legion/contracts/agent-stream-tools";

export type RenderableFrame = Exclude<AgentStreamFrame, { kind: "conversation" }>;

const COMMAND_SOURCES: Record<AgentStreamCommand["source"], true> = {
  builtin: true,
  extension: true,
  prompt: true,
  skill: true,
};

function isCommand(command: unknown): command is AgentStreamCommand {
  if (typeof command !== "object" || command === null) return false;
  if (
    !("name" in command) ||
    typeof command.name !== "string" ||
    !isTypableCommandName(command.name)
  ) {
    return false;
  }
  if (
    !("source" in command) ||
    typeof command.source !== "string" ||
    !Object.hasOwn(COMMAND_SOURCES, command.source)
  ) {
    return false;
  }
  if (
    "description" in command &&
    command.description !== undefined &&
    (typeof command.description !== "string" ||
      command.description.length >
        AGENT_STREAM_LIMITS.commandDescriptionChars + AGENT_STREAM_TRUNCATION_SUFFIX.length)
  ) {
    return false;
  }
  return (
    command.name.length <= AGENT_STREAM_LIMITS.commandNameChars &&
    (!("terminalOnly" in command) ||
      command.terminalOnly === undefined ||
      command.terminalOnly === true)
  );
}

function isStringList(value: unknown): value is readonly string[] {
  return Array.isArray(value) && value.every((entry) => typeof entry === "string");
}

function isSettings(frame: Record<string, unknown>): boolean {
  if (frame.reported === false) return true;
  if (frame.reported !== true) return false;
  if (frame.model !== undefined && typeof frame.model !== "string") return false;
  if (!isStringList(frame.models)) return false;
  const { thinking } = frame;
  if (thinking === null) return true;
  if (typeof thinking !== "object") return false;
  return (
    "level" in thinking &&
    (thinking.level === null || typeof thinking.level === "string") &&
    "levels" in thinking &&
    isStringList(thinking.levels)
  );
}

type FieldReaders = readonly (readonly [string, (value: unknown) => unknown])[];

function finiteNumber(value: unknown): number | undefined {
  return typeof value === "number" && Number.isFinite(value) ? value : undefined;
}

const CALL_FIELDS: FieldReaders = [
  ["kind", readAgentStreamToolKind],
  ["startedAt", finiteNumber],
  ["status", readAgentStreamToolStatus],
  [
    "title",
    (value) =>
      typeof value === "string" &&
      value.length <= AGENT_STREAM_TOOL_LIMITS.lineChars + AGENT_STREAM_TRUNCATION_SUFFIX.length
        ? value
        : undefined,
  ],
  ["view", readAgentStreamToolCallView],
];

const MESSAGE_FIELDS: FieldReaders = [
  ["eventKind", readAgentStreamEventKind],
  ["images", readAgentStreamImages],
  ["imagesOmitted", readAgentStreamOmitted],
  ["subagentIds", readAgentStreamSubagentIds],
];

const RESULT_FIELDS: FieldReaders = [
  ["endedAt", finiteNumber],
  ["images", readAgentStreamImages],
  ["imagesOmitted", readAgentStreamOmitted],
  ["status", readAgentStreamToolStatus],
  ["view", readAgentStreamToolResultView],
];

const TEXT_KEYS = ["text", "type"] as const;
const CALL_KEYS = ["argsText", "toolCallId", "toolName", "type"] as const;
const RESULT_KEYS = ["at", "isError", "output", "toolCallId", "toolName"] as const;

function holdsOnly(fields: object, keys: readonly string[], held: number): boolean {
  return Object.keys(fields).length === keys.length + held;
}

function picked<K extends string>(
  fields: Record<string, unknown>,
  keys: readonly K[]
): Record<K, unknown> {
  const copy = {} as Record<K, unknown>;
  for (const key of keys) copy[key] = fields[key];
  return copy;
}

/** How many of the fields `readers` names `fields` holds, or undefined where one of them would
 *  read as something else or is held as undefined, so that a copy would differ. */
function heldFields(fields: object, readers: FieldReaders): number | undefined {
  let held = 0;
  for (const [name, read] of readers) {
    const value = (fields as Record<string, unknown>)[name];
    if (value === undefined) {
      if (Object.hasOwn(fields, name)) return undefined;
    } else if (read(value) === value) {
      held += 1;
    } else {
      return undefined;
    }
  }
  return held;
}

function withReadFields<T extends object>(copy: T, fields: object, readers: FieldReaders): T {
  for (const [name, read] of readers) {
    const value = read((fields as Record<string, unknown>)[name]);
    if (value !== undefined) (copy as Record<string, unknown>)[name] = value;
  }
  return copy;
}

function textPart(fields: Record<string, unknown>): AgentStreamPart {
  return holdsOnly(fields, TEXT_KEYS, 0)
    ? (fields as AgentStreamPart)
    : (picked(fields, TEXT_KEYS) as AgentStreamPart);
}

function renderablePart(
  part: unknown,
  role: AgentStreamMessage["role"]
): AgentStreamPart | undefined {
  if (typeof part !== "object" || part === null) return undefined;
  const fields = part as Record<string, unknown>;
  if (fields.type === "text") {
    return typeof fields.text === "string" ? textPart(fields) : undefined;
  }
  if (role !== "assistant") return undefined;
  if (fields.type === "reasoning") {
    return typeof fields.text === "string" ? textPart(fields) : undefined;
  }
  if (
    fields.type !== "tool-call" ||
    typeof fields.toolCallId !== "string" ||
    typeof fields.toolName !== "string" ||
    typeof fields.argsText !== "string"
  ) {
    return undefined;
  }
  const held = heldFields(fields, CALL_FIELDS);
  if (held !== undefined && holdsOnly(fields, CALL_KEYS, held)) return fields as AgentStreamPart;
  return withReadFields(picked(fields, CALL_KEYS) as AgentStreamPart, fields, CALL_FIELDS);
}

function renderableMessage(value: unknown): AgentStreamMessage | undefined {
  if (typeof value !== "object" || value === null) return undefined;
  const message = value as AgentStreamMessage;
  if (typeof message.id !== "string" || !Number.isFinite(message.at)) return undefined;
  if (message.role !== "user" && message.role !== "assistant") return undefined;
  if (message.model !== undefined && typeof message.model !== "string") return undefined;
  if (
    message.sender !== undefined &&
    (typeof message.sender !== "string" || message.sender.length > AGENT_STREAM_LIMITS.partChars)
  ) {
    return undefined;
  }
  if (!Array.isArray(message.parts)) return undefined;
  let parts: AgentStreamPart[] | undefined;
  for (const [index, part] of message.parts.entries()) {
    const read = renderablePart(part, message.role);
    if (parts === undefined && read === part && read !== undefined) continue;
    parts ??= message.parts.slice(0, index);
    if (read !== undefined) parts.push(read);
  }
  if (parts === undefined && heldFields(message, MESSAGE_FIELDS) !== undefined) return message;
  const {
    eventKind: _kind,
    images: _images,
    imagesOmitted: _omitted,
    subagentIds: _ids,
    ...rest
  } = message;
  return withReadFields<AgentStreamMessage>(
    { ...rest, parts: parts ?? message.parts },
    message,
    MESSAGE_FIELDS
  );
}

function renderableResult(value: unknown): AgentStreamToolResult | undefined {
  if (typeof value !== "object" || value === null) return undefined;
  const result = value as Record<string, unknown>;
  if (
    typeof result.toolCallId !== "string" ||
    typeof result.toolName !== "string" ||
    typeof result.output !== "string" ||
    typeof result.at !== "number"
  ) {
    return undefined;
  }
  const held = typeof result.isError === "boolean" ? heldFields(result, RESULT_FIELDS) : undefined;
  if (held !== undefined && holdsOnly(result, RESULT_KEYS, held)) {
    return value as AgentStreamToolResult;
  }
  const copy = picked(result, RESULT_KEYS);
  copy.isError = result.isError === true;
  return withReadFields(copy as AgentStreamToolResult, result, RESULT_FIELDS);
}

/** A frame reading drops nothing from comes back as given, so a frame read again costs no copy and
 *  keeps the identity the view's caches key on. */
export function readRenderableFrame(value: unknown): RenderableFrame | undefined {
  if (typeof value !== "object" || value === null) return undefined;
  const frame = value as AgentStreamFrame;
  if (frame.v !== AGENT_STREAM_PROTOCOL || typeof frame.seq !== "number") return undefined;
  if (frame.kind === "conversation-cleared") {
    return Number.isSafeInteger(frame.seq) ? frame : undefined;
  }
  if (
    (frame.kind === "message" || frame.kind === "tool-result") &&
    frame.conversationSeq !== undefined &&
    (!Number.isSafeInteger(frame.conversationSeq) ||
      frame.conversationSeq <= 0 ||
      frame.conversationSeq >= frame.seq)
  ) {
    return undefined;
  }
  switch (frame.kind) {
    case "turn":
      return isAgentStreamTurnFrame(frame) ? frame : undefined;
    case "tool-result": {
      const result = renderableResult(frame.result);
      if (result === undefined) return undefined;
      return result === frame.result ? frame : { ...frame, result };
    }
    case "commands":
      return Array.isArray(frame.commands) &&
        frame.commands.length <= AGENT_STREAM_LIMITS.commands &&
        frame.commands.every(isCommand)
        ? frame
        : undefined;
    case "settings":
      return isSettings(frame as unknown as Record<string, unknown>) ? frame : undefined;
    case "context-cleared":
      return frame;
    case "context":
      return typeof frame.tokens === "number" &&
        Number.isFinite(frame.tokens) &&
        frame.tokens >= 0 &&
        typeof frame.contextWindow === "number" &&
        Number.isFinite(frame.contextWindow) &&
        frame.contextWindow > 0
        ? frame
        : undefined;
    case "plan": {
      const plan = readAgentStreamPlan(frame.plan);
      if (plan === undefined || !Number.isSafeInteger(frame.seq)) return undefined;
      return typeof frame.toolCallId === "string"
        ? { kind: "plan", plan, seq: frame.seq, toolCallId: frame.toolCallId, v: frame.v }
        : { kind: "plan", plan, seq: frame.seq, v: frame.v };
    }
    case "subagents": {
      const subagents = readAgentStreamSubagents(frame.subagents);
      const omitted = readAgentStreamOmitted(frame.omitted);
      const runningOmitted = readAgentStreamRunningOmitted(frame.runningOmitted, omitted);
      return subagents === undefined || !Number.isSafeInteger(frame.seq)
        ? undefined
        : {
            kind: "subagents",
            seq: frame.seq,
            subagents,
            v: frame.v,
            ...(omitted === undefined ? {} : { omitted }),
            ...(runningOmitted === undefined ? {} : { runningOmitted }),
          };
    }
    case "message": {
      const message = renderableMessage(frame.message);
      if (message === undefined) return undefined;
      return message === frame.message ? frame : { ...frame, message };
    }
    default:
      return undefined;
  }
}

export function isRenderableFrame(value: unknown): value is RenderableFrame {
  return readRenderableFrame(value) !== undefined;
}
