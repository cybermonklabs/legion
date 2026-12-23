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

function toolCallFields(part: Record<string, unknown>): Partial<AgentStreamPart> {
  const kind = readAgentStreamToolKind(part.kind);
  const status = readAgentStreamToolStatus(part.status);
  const view = readAgentStreamToolCallView(part.view);
  const { title, startedAt } = part;
  return {
    ...(kind === undefined ? {} : { kind }),
    ...(typeof title === "string" &&
    title.length <= AGENT_STREAM_TOOL_LIMITS.lineChars + AGENT_STREAM_TRUNCATION_SUFFIX.length
      ? { title }
      : {}),
    ...(status === undefined ? {} : { status }),
    ...(typeof startedAt === "number" && Number.isFinite(startedAt) ? { startedAt } : {}),
    ...(view === undefined ? {} : { view }),
  } as Partial<AgentStreamPart>;
}

function renderablePart(
  part: unknown,
  role: AgentStreamMessage["role"]
): AgentStreamPart | undefined {
  if (typeof part !== "object" || part === null) return undefined;
  const fields = part as Record<string, unknown>;
  if (fields.type === "text") {
    return typeof fields.text === "string" ? { text: fields.text, type: "text" } : undefined;
  }
  if (role !== "assistant") return undefined;
  if (fields.type === "reasoning") {
    return typeof fields.text === "string" ? { text: fields.text, type: "reasoning" } : undefined;
  }
  if (
    fields.type !== "tool-call" ||
    typeof fields.toolCallId !== "string" ||
    typeof fields.toolName !== "string" ||
    typeof fields.argsText !== "string"
  ) {
    return undefined;
  }
  return {
    argsText: fields.argsText,
    toolCallId: fields.toolCallId,
    toolName: fields.toolName,
    type: "tool-call",
    ...toolCallFields(fields),
  } as AgentStreamPart;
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
  const parts = message.parts.flatMap((part) => renderablePart(part, message.role) ?? []);
  const {
    eventKind: kind,
    images: _images,
    imagesOmitted: omitted,
    subagentIds: ids,
    ...rest
  } = message;
  const images = readAgentStreamImages(message.images);
  const imagesOmitted = readAgentStreamOmitted(omitted);
  const eventKind = readAgentStreamEventKind(kind);
  const subagentIds = readAgentStreamSubagentIds(ids);
  return {
    ...rest,
    parts,
    ...(images === undefined ? {} : { images }),
    ...(imagesOmitted === undefined ? {} : { imagesOmitted }),
    ...(eventKind === undefined ? {} : { eventKind }),
    ...(subagentIds === undefined ? {} : { subagentIds }),
  };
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
  const status = readAgentStreamToolStatus(result.status);
  const view = readAgentStreamToolResultView(result.view);
  const images = readAgentStreamImages(result.images);
  const imagesOmitted = readAgentStreamOmitted(result.imagesOmitted);
  const { endedAt } = result;
  return {
    at: result.at,
    isError: result.isError === true,
    output: result.output,
    toolCallId: result.toolCallId,
    toolName: result.toolName,
    ...(status === undefined ? {} : { status }),
    ...(typeof endedAt === "number" && Number.isFinite(endedAt) ? { endedAt } : {}),
    ...(view === undefined ? {} : { view }),
    ...(images === undefined ? {} : { images }),
    ...(imagesOmitted === undefined ? {} : { imagesOmitted }),
  };
}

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
      return result === undefined ? undefined : { ...frame, result };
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
      return message === undefined ? undefined : { ...frame, message };
    }
    default:
      return undefined;
  }
}

export function isRenderableFrame(value: unknown): value is RenderableFrame {
  return readRenderableFrame(value) !== undefined;
}
