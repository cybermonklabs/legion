import type { AgentConversationMessage, ShellCommandReport } from "@legion/contracts";
import { MOVED_ACCEPTED_SEND_REPLY } from "@legion/contracts/agent-stream";
import { DELIVERY_ACCEPT_WINDOW_MS } from "@legion/contracts/dispatch-api-constants";
import { PICTURE_PLACEHOLDER, pictureSyntax } from "@legion/contracts/dispatch-text-rules";
import {
  readShellCommandReport,
  SHELL_COMMAND_REPORT_SEPARATOR,
} from "@legion/contracts/shell-command-report";
import type { Message } from "../../api/types";
import { sendRowId } from "../../lib/dispatch-turn-id";
import { compareTimestamps } from "../../lib/timestamps";
import { withdrawnFromSession } from "../agents/attempts";
import { isViewer } from "../refs/actor";
import { postDeletion } from "../refs/post-marks";
import {
  AGENT_IMAGES_PART,
  type AgentImagesData,
  type StreamMessage,
  type StreamPosition,
} from "./conversation";
import {
  DISPATCH_MESSAGE_PART,
  type DispatchAuthor,
  type DispatchMarks,
  type DispatchMessageData,
  dispatchMetadata,
  type KeyedMessage,
} from "./dispatch-marks";
import type { DispatchTurn } from "./dispatch-turns";
import { shellOutputPart, shellReportOf } from "./parts/shell-output";
import {
  type ReconciledRows,
  type SendSlot,
  type TranscriptMessage,
  type TranscriptSend,
  takesTurn,
} from "./use-send-rows";

export function otherAuthor(
  message: Message,
  viewer: string | undefined
): DispatchAuthor | undefined {
  return isViewer(message.author, viewer)
    ? undefined
    : { actor: message.author, issue: message.issue_key ?? undefined };
}

export function correctionMarks(message: Message): DispatchMarks {
  return { deleted: postDeletion(message) ?? undefined, edited: message.edited_at ?? undefined };
}

type ContentPart = Exclude<KeyedMessage["content"], string>[number];

function storedPart(data: DispatchMessageData): ContentPart {
  return { data, name: DISPATCH_MESSAGE_PART, type: "data" };
}

function namesPicture(part: ContentPart): boolean {
  return part.type === "text" && part.text === PICTURE_PLACEHOLDER;
}

function copyWords(content: readonly ContentPart[]): string {
  return content
    .flatMap((part) => (part.type === "text" && !namesPicture(part) ? [part.text] : []))
    .join("\n");
}

export function storedContent(
  content: KeyedMessage["content"],
  message: Message,
  sender: DispatchMessageData["sender"]
): ContentPart[] {
  const { deleted, edited } = correctionMarks(message);
  const parts = typeof content === "string" ? [] : content;
  const embedded = message.body.match(pictureSyntax())?.length ?? 0;
  const named = embedded === 0 ? [] : parts.filter(namesPicture);
  const copy = parts.find((part) => part.type === "data" && part.name === AGENT_IMAGES_PART);
  const listed: AgentImagesData | undefined = copy?.type === "data" ? copy.data : undefined;
  const images = listed !== undefined && listed.images.length >= embedded ? copy : undefined;
  let body = message.body;
  if (named.length > 0) body = copyWords(parts);
  else if (images !== undefined) body = message.body.replace(pictureSyntax(), "").trimEnd();
  const head = storedPart({ body, deleted, edited, sender });
  if (deleted !== undefined || typeof content === "string") return [head];
  const reports = content.filter((part) => shellReportOf(part) !== undefined);
  return images === undefined ? [head, ...named, ...reports] : [head, ...reports, images];
}

export function taggedTurn(message: StreamMessage): StreamMessage {
  const { content } = message;
  if (typeof content === "string") return message;
  if (!content.some((part) => part.type === "text" && !namesPicture(part))) return message;
  return {
    ...message,
    content: [
      storedPart({ body: copyWords(content) }),
      ...content.filter((part) => part.type !== "text" || namesPicture(part)),
    ],
  };
}

export function localSendContent(
  content: KeyedMessage["content"],
  body: string,
  exact: boolean,
  report: ShellCommandReport | undefined
): KeyedMessage["content"] {
  if (report === undefined && !exact) return content;
  const original = { text: body, type: "text" as const };
  return report === undefined ? [original] : [original, shellOutputPart(report, body)];
}

export function closedBeforeTurn(
  source: Message,
  storedById: ReconciledRows["storedById"],
  sessionId: string
): boolean {
  return (
    source.deliveries?.some((attempt) => {
      if (
        attempt.session_id !== sessionId ||
        attempt.accepted_as !== "user_turn" ||
        attempt.reply_id === null
      ) {
        return false;
      }
      const reply = storedById.get(attempt.reply_id);
      return (
        reply?.author.kind === "session" &&
        reply.author.id === sessionId &&
        reply.in_reply_to === source.id &&
        reply.body === MOVED_ACCEPTED_SEND_REPLY
      );
    }) === true
  );
}

export function directTurnEnd(
  source: Message,
  storedById: ReconciledRows["storedById"],
  sessionId: string
): boolean | number {
  const attempts = source.deliveries ?? [];
  const latest = attempts.at(-1);
  if (latest === undefined) return false;
  if (
    withdrawnFromSession(attempts, sessionId) ||
    closedBeforeTurn(source, storedById, sessionId)
  ) {
    return true;
  }
  const accepted = attempts.find((attempt) => attempt.accepted_as === "user_turn");
  if (accepted !== undefined) return accepted.session_id !== sessionId;
  if (latest.session_id !== sessionId || latest.state === "failed") return true;
  const opened = Date.parse(latest.created_at);
  return Number.isFinite(opened) ? opened + DELIVERY_ACCEPT_WINDOW_MS : false;
}

export function sendRow(
  slot: SendSlot,
  message: Omit<TranscriptMessage, "id">,
  marks: DispatchMarks,
  storedAt?: string,
  stream?: StreamPosition,
  noTurn = false,
  neverTaken = false
): TranscriptSend {
  const held = slot.kind === "held" || (slot.kind === "bound" && slot.held);
  const bound = slot.kind === "bound" && !slot.held;
  const waits = bound ? !neverTaken : !noTurn;
  return {
    awaitsTurn: stream === undefined && waits && takesTurn(slot) ? true : undefined,
    bound: bound ? true : undefined,
    message: {
      ...message,
      id: sendRowId(slot.rowKey),
      metadata: dispatchMetadata({ ...marks, heldSendRowKey: held ? slot.rowKey : undefined }),
    },
    restored: slot.restored,
    storedAt,
    stream,
  };
}

interface StoredShellReport {
  firstAt: string;
  readonly outputs: Map<string, ShellCommandReport>;
}

export interface StoredShellReports {
  readonly byCommand: ReadonlyMap<string, StoredShellReport>;
  readonly replies: ReadonlySet<string>;
}

function samePart(before: ContentPart, part: ContentPart): boolean {
  if (before.type === "text" && part.type === "text") return before.text === part.text;
  const report = shellReportOf(part);
  return report !== undefined && shellReportOf(before) === report;
}

export function shellContent(
  body: string,
  outputs: Iterable<ShellCommandReport>,
  previous: KeyedMessage["content"] | undefined
): KeyedMessage["content"] {
  const content: ContentPart[] = [
    { text: body, type: "text" },
    ...Array.from(outputs, (report) => shellOutputPart(report, body)),
  ];
  if (previous === undefined || typeof previous === "string") return content;
  let unchanged = previous.length === content.length;
  for (const [index, part] of content.entries()) {
    const before = previous[index];
    if (before !== undefined && samePart(before, part)) content[index] = before;
    else unchanged = false;
  }
  return unchanged ? previous : content;
}

function shellReported(message: StreamMessage): StreamMessage {
  const { content } = message;
  if (typeof content === "string" || content.length !== 1) return message;
  const [part] = content;
  if (part?.type !== "text" || !part.text.startsWith("!")) return message;
  const { text } = part;
  for (
    let end = text.indexOf(SHELL_COMMAND_REPORT_SEPARATOR);
    end !== -1;
    end = text.indexOf(SHELL_COMMAND_REPORT_SEPARATOR, end + 1)
  ) {
    const line = text.slice(0, end);
    const report = readShellCommandReport(text, line);
    if (report !== undefined) {
      return { ...message, content: [{ text: line, type: "text" }, shellOutputPart(report, line)] };
    }
  }
  return message;
}

export function withShellReports(
  stream: StreamMessage[],
  turns: ReadonlyMap<string, DispatchTurn>
): StreamMessage[] {
  for (const [index, message] of stream.entries()) {
    if (turns.get(message.id)?.via !== "turn") continue;
    stream[index] = shellReported(message);
  }
  return stream;
}

export interface ShellEcho {
  readonly frame: StreamMessage;
  readonly drawn: TranscriptMessage | undefined;
  readonly output: ShellCommandReport | undefined;
}

export function collectStoredShellReports(
  stored: readonly AgentConversationMessage[],
  storedById: ReconciledRows["storedById"],
  sessionId: string
): StoredShellReports {
  const byCommand = new Map<string, StoredShellReport>();
  const replies = new Set<string>();
  for (const reply of stored) {
    if (
      reply.author.kind !== "session" ||
      reply.author.id !== sessionId ||
      reply.in_reply_to === null
    ) {
      continue;
    }
    const command = storedById.get(reply.in_reply_to);
    if (command?.author.kind !== "user") continue;
    const output = readShellCommandReport(reply.body, command.body);
    if (output === undefined) continue;
    const report = byCommand.get(command.id);
    if (report === undefined) {
      byCommand.set(command.id, {
        firstAt: reply.created_at,
        outputs: new Map([[output.report, output]]),
      });
    } else {
      if (compareTimestamps(reply.created_at, report.firstAt) < 0)
        report.firstAt = reply.created_at;
      if (!report.outputs.has(output.report)) report.outputs.set(output.report, output);
    }
    replies.add(reply.id);
  }
  return { byCommand, replies };
}
