/**
 * The frame guard as a leaf with no UI import, so the e2e driver
 * (`scripts/e2e/lib/live-conversation-check.ts`) can check frames without compiling the dashboard.
 */
import type { AgentStreamCommand, AgentStreamFrame } from "@legion/contracts/agent-stream";
import {
  AGENT_STREAM_LIMITS,
  AGENT_STREAM_PROTOCOL,
  AGENT_STREAM_TRUNCATION_SUFFIX,
  isAgentStreamTurnFrame,
  isTypableCommandName,
} from "@legion/contracts/agent-stream";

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

/**
 * Whether a frame is one this build can render. Frames arrive as JSON off a bus any client can
 * publish on, and from a publisher that ships separately from this dashboard, so a shape this
 * code does not expect is a live possibility rather than a theoretical one. assistant-ui throws
 * on a tool-call or reasoning part attached to a user message and on any unknown role, and that
 * throw takes the whole page to the route's error screen — on every load, because the session's
 * ring serves the same frame again. A frame that does not check out is dropped instead.
 */
export function isRenderableFrame(
  value: unknown
): value is Exclude<AgentStreamFrame, { kind: "conversation" }> {
  if (typeof value !== "object" || value === null) return false;
  // Read as the frame it claims to be; every field below is checked before anything trusts it.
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
    // The whole list or nothing: a list missing one entry would tell the person a command they
    // could send does not exist.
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
    // The frame carries nothing beyond the version and the `seq`, both checked above.
    return true;
  }
  if (frame.kind === "context") {
    // Two finite figures or nothing. A window of zero is no window at all: the contract has a
    // host reporting one send `context-cleared`, which the view applies as no ring, so a frame
    // carrying one is a publisher this build does not know, and dropping it keeps the view from
    // drawing a ring at 0 percent.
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
  // A sender names a Dispatch message's author and its issue, so one longer than a part is no
  // sender a publisher wrote.
  if (
    message.sender !== undefined &&
    (typeof message.sender !== "string" || message.sender.length > AGENT_STREAM_LIMITS.partChars)
  ) {
    return false;
  }
  if (!Array.isArray(message.parts)) return false;
  return message.parts.every((part) => {
    // A JSON null or primitive in the list is no part at all.
    if (typeof part !== "object" || part === null) return false;
    if (part.type === "text") return typeof part.text === "string";
    // Text is the only part a user message may carry. assistant-ui throws
    // "Unsupported user message part type: reasoning" on the others, exactly as it does for a
    // tool call, and the throw takes the thread down with it.
    if (part.type === "reasoning") {
      return message.role === "assistant" && typeof part.text === "string";
    }
    if (part.type !== "tool-call") return false;
    return (
      message.role === "assistant" &&
      typeof part.toolCallId === "string" &&
      typeof part.toolName === "string" &&
      typeof part.argsText === "string"
    );
  });
}
