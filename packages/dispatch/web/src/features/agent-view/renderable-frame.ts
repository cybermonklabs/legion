import type {
  AgentStreamAuthor,
  AgentStreamCommand,
  AgentStreamFrame,
  AgentStreamPart,
  AgentStreamSendState,
} from "@legion/contracts";
import {
  AGENT_STREAM_LIMITS,
  AGENT_STREAM_PROTOCOL,
  AGENT_STREAM_TRUNCATION_SUFFIX,
  isAgentStreamPlanFrame,
  isAgentStreamSubagentsFrame,
  isAgentStreamTurnFrame,
  isTypableCommandName,
} from "@legion/contracts/agent-stream";

const COMMAND_SOURCES: Record<AgentStreamCommand["source"], true> = {
  builtin: true,
  extension: true,
  prompt: true,
  skill: true,
};

const PART_TYPES: Record<AgentStreamPart["type"], true> = {
  reasoning: true,
  text: true,
  "tool-call": true,
};

const AUTHOR_KINDS: Record<AgentStreamAuthor["kind"], true> = {
  session: true,
  system: true,
  user: true,
};

function isAuthor(author: unknown): author is AgentStreamAuthor {
  return (
    typeof author === "object" &&
    author !== null &&
    "id" in author &&
    typeof author.id === "string" &&
    "kind" in author &&
    typeof author.kind === "string" &&
    Object.hasOwn(AUTHOR_KINDS, author.kind)
  );
}

function isSendState(state: unknown): state is AgentStreamSendState {
  if (typeof state !== "object" || state === null || !("name" in state)) return false;
  if (state.name !== "refused") return state.name === "waiting" || state.name === "dropped";
  return (
    "reason" in state &&
    typeof state.reason === "string" &&
    state.reason.length <=
      AGENT_STREAM_LIMITS.stopReasonChars + AGENT_STREAM_TRUNCATION_SUFFIX.length
  );
}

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
  if (frame.settable !== undefined && frame.settable !== true) return false;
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

export function isRenderableFrame(
  value: unknown
): value is Exclude<AgentStreamFrame, { kind: "conversation" }> {
  if (typeof value !== "object" || value === null) return false;
  const frame = value as AgentStreamFrame;
  if (frame.v !== AGENT_STREAM_PROTOCOL || typeof frame.seq !== "number") return false;
  if (frame.kind === "conversation-cleared") return Number.isSafeInteger(frame.seq);
  if (
    (frame.kind === "message" || frame.kind === "tool-result") &&
    frame.conversationSeq !== undefined &&
    (!Number.isSafeInteger(frame.conversationSeq) ||
      frame.conversationSeq <= 0 ||
      frame.conversationSeq >= frame.seq)
  ) {
    return false;
  }
  if (frame.kind === "turn") return isAgentStreamTurnFrame(frame);
  if (frame.kind === "plan") return isAgentStreamPlanFrame(frame);
  if (frame.kind === "subagents") return isAgentStreamSubagentsFrame(frame);
  if (frame.kind === "tool-result") {
    const { result } = frame;
    return (
      typeof result?.toolCallId === "string" &&
      typeof result.toolName === "string" &&
      typeof result.output === "string" &&
      typeof result.at === "number"
    );
  }
  if (frame.kind === "commands") {
    return (
      Array.isArray(frame.commands) &&
      frame.commands.length <= AGENT_STREAM_LIMITS.commands &&
      frame.commands.every(isCommand)
    );
  }
  if (frame.kind === "settings") {
    return isSettings(frame as unknown as Record<string, unknown>);
  }
  if (frame.kind === "context-cleared") {
    return true;
  }
  if (frame.kind === "context") {
    return (
      typeof frame.tokens === "number" &&
      Number.isFinite(frame.tokens) &&
      frame.tokens >= 0 &&
      typeof frame.contextWindow === "number" &&
      Number.isFinite(frame.contextWindow) &&
      frame.contextWindow > 0
    );
  }
  if (frame.kind !== "message") return false;
  const { message } = frame;
  if (message === undefined || message === null) return false;
  if (typeof message.id !== "string" || !Number.isFinite(message.at)) return false;
  if (message.role !== "user" && message.role !== "assistant") return false;
  if (message.model !== undefined && typeof message.model !== "string") return false;
  if (
    message.sender !== undefined &&
    (typeof message.sender !== "string" || message.sender.length > AGENT_STREAM_LIMITS.partChars)
  ) {
    return false;
  }
  if (message.author !== undefined && !isAuthor(message.author)) return false;
  if (message.state !== undefined && !isSendState(message.state)) return false;
  if (message.takeBackCursor !== undefined && typeof message.takeBackCursor !== "string")
    return false;
  if (!Array.isArray(message.parts)) return false;
  return message.parts.every((part) => {
    if (typeof part !== "object" || part === null) return false;
    if (part.type === "text") return typeof part.text === "string";
    if (part.type === "reasoning") {
      return message.role === "assistant" && typeof part.text === "string";
    }
    if (part.type !== "tool-call") return false;
    return (
      message.role === "assistant" &&
      typeof part.toolCallId === "string" &&
      typeof part.toolName === "string" &&
      typeof part.argsText === "string" &&
      (part.title === undefined || typeof part.title === "string")
    );
  });
}

function isUnknownPart(part: unknown): boolean {
  return (
    typeof part === "object" &&
    part !== null &&
    "type" in part &&
    typeof part.type === "string" &&
    !Object.hasOwn(PART_TYPES, part.type)
  );
}

function withoutUnknownParts(value: unknown): unknown {
  if (typeof value !== "object" || value === null || !("message" in value)) return value;
  const { message } = value;
  if (typeof message !== "object" || message === null || !("parts" in message)) return value;
  const { parts } = message;
  if (!Array.isArray(parts) || !parts.some(isUnknownPart)) return value;
  const known = parts.filter((part) => !isUnknownPart(part));
  return known.length === 0 ? value : { ...value, message: { ...message, parts: known } };
}

export function readRenderableFrame(
  value: unknown
): Exclude<AgentStreamFrame, { kind: "conversation" }> | undefined {
  const frame = withoutUnknownParts(value);
  return isRenderableFrame(frame) ? frame : undefined;
}
