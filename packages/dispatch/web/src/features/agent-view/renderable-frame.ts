/**
 * The frame guard as a leaf with no UI import, so the e2e driver
 * (`scripts/e2e/lib/live-conversation-check.ts`) can check frames without compiling the dashboard.
 */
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

/** A frame this build renders: every frame but the chain's announcement, which the stream's
 *  reader takes apart from the conversation. */
export type RenderableFrame = Exclude<AgentStreamFrame, { kind: "conversation" }>;

/** Where a command's `source` may come from, as the contract lists them. */
const COMMAND_SOURCES: Record<AgentStreamCommand["source"], true> = {
  builtin: true,
  extension: true,
  prompt: true,
  skill: true,
};

/** Whether one listed command has the contract's shape. The list is the bus's like any frame, and
 *  the composer renders every field of it. A name a person could not type is no command the
 *  session lists (`isTypableCommandName`, which pi-envoy's `setCommands` applies too). */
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

/** Whether every value is a string: the settings frame's lists, which a pick sends verbatim. */
function isStringList(value: unknown): value is readonly string[] {
  return Array.isArray(value) && value.every((entry) => typeof entry === "string");
}

/** Whether a `settings` frame has the contract's shape, every field of it. The header renders
 *  each field and a pick sends a listed model as typed input, so a frame with any field of the
 *  wrong type is dropped whole and the header keeps what the session reported before. */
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

/** The optional fields a call's part carries that check out, each dropped alone where it does not:
 *  a newer publisher can send a shape this build does not know, and the call still draws from its
 *  name and arguments. */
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

/**
 * The part as this build renders it, or undefined for a part it drops. Text is the only part a
 * user message may carry: assistant-ui throws "Unsupported user message part type: reasoning" on
 * the others, exactly as it does for a tool call, and the throw takes the thread down with it. A
 * part of a type this build does not know is dropped and the message kept, so a publisher can add
 * a part type without blanking the message in this build.
 */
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

/** The message as this build renders it, or undefined for one whose own fields do not check out. */
function renderableMessage(value: unknown): AgentStreamMessage | undefined {
  if (typeof value !== "object" || value === null) return undefined;
  const message = value as AgentStreamMessage;
  if (typeof message.id !== "string" || !Number.isFinite(message.at)) return undefined;
  if (message.role !== "user" && message.role !== "assistant") return undefined;
  if (message.model !== undefined && typeof message.model !== "string") return undefined;
  // A sender names a Dispatch message's author and its issue, so one longer than a part is no
  // sender a publisher wrote.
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

/**
 * The frame as this build renders it, or undefined for one it cannot. Frames arrive as JSON off a
 * bus any client can publish on, and from a publisher that ships separately from this dashboard,
 * so a shape this code does not expect is a live possibility rather than a theoretical one.
 * assistant-ui throws on a tool-call or reasoning part attached to a user message and on any
 * unknown role, and that throw takes the whole page to the route's error screen — on every load,
 * because the session's ring serves the same frame again. A frame whose own fields do not check
 * out is dropped instead; a part or an optional field that does not is dropped alone.
 */
export function readRenderableFrame(value: unknown): RenderableFrame | undefined {
  if (typeof value !== "object" || value === null) return undefined;
  // Read as the frame it claims to be; every field below is checked before anything trusts it.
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
      // The whole list or nothing: a list missing one entry would tell the person a command they
      // could send does not exist.
      return Array.isArray(frame.commands) &&
        frame.commands.length <= AGENT_STREAM_LIMITS.commands &&
        frame.commands.every(isCommand)
        ? frame
        : undefined;
    case "settings":
      return isSettings(frame as unknown as Record<string, unknown>) ? frame : undefined;
    case "context-cleared":
      // The frame carries nothing beyond the version and the `seq`, both checked above.
      return frame;
    case "context":
      // Two finite figures or nothing. A window of zero is no window at all: the contract has a
      // host reporting one send `context-cleared`, which the view applies as no ring, so a frame
      // carrying one is a publisher this build does not know, and dropping it keeps the view from
      // drawing a ring at 0 percent.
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

/** Whether `value` is a frame this build renders (`readRenderableFrame`). The guard narrows to the
 *  frame's shape, but a part or field the build drops is still in `value`: a caller that applies
 *  the frame applies the one `readRenderableFrame` answers. */
export function isRenderableFrame(value: unknown): value is RenderableFrame {
  return readRenderableFrame(value) !== undefined;
}
