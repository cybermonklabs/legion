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

/** Who wrote a stored message, when it was not the viewer: its author as Dispatch recorded it
 *  (a session's stamped title with it, for `AgentName` to name it by), and its issue if any. */
export function otherAuthor(
  message: Message,
  viewer: string | undefined
): DispatchAuthor | undefined {
  return isViewer(message.author, viewer)
    ? undefined
    : { actor: message.author, issue: message.issue_key ?? undefined };
}

/** The marks a stored message carries once its author corrected it, wherever it is drawn: at its
 *  own time or at the turn that took it. */
export function correctionMarks(message: Message): DispatchMarks {
  return { deleted: postDeletion(message) ?? undefined, edited: message.edited_at ?? undefined };
}

type ContentPart = Exclude<KeyedMessage["content"], string>[number];

function storedPart(data: DispatchMessageData): ContentPart {
  return { data, name: DISPATCH_MESSAGE_PART, type: "data" };
}

/** Whether `part` is a line that names a picture of a person's message in place of listing it:
 *  an older plugin's copy lists none and names each so, and an older web draws those lines as
 *  words (`toThreadMessages` drops them from a copy that lists its pictures). */
function namesPicture(part: ContentPart): boolean {
  return part.type === "text" && part.text === PICTURE_PLACEHOLDER;
}

/** The words of a session's copy of a person's message, without the lines naming its pictures. */
function copyWords(content: readonly ContentPart[]): string {
  return content
    .flatMap((part) => (part.type === "text" && !namesPicture(part) ? [part.text] : []))
    .join("\n");
}

/** A row of a stored message outside the viewer's own Send rows: the stored message as Dispatch
 *  holds it (`DispatchMessageData`) under `sender`, then the reports of the `!command` the row
 *  holds. A row whose session's copy lists as many pictures as the stored body embeds draws that
 *  copy, as the live row does, and the stored body beside it draws its words alone. A copy that
 *  lists fewer cannot say which it holds, since its images name no address, so the row then
 *  draws every picture the stored body embeds and not the copy. A copy that names its pictures
 *  only by lines of their own is drawn as it came, those lines after its words, as the viewer's
 *  own Send row and an older web draw it. A deleted message draws its deleted line alone. */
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

/** A turn tagged with a Dispatch message, its words in the stored part with no sender and any
 *  line naming a picture after it: the parts a read that names the message draws it in, so the
 *  row keeps its drawing when that read comes or goes. A turn with no words, as a card's event
 *  row, stays as it is. */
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

/** An exact takeover uses the original Markdown part, with the shell report in a terminal part of
 *  its own (`shellOutputPart`). When the stream represents part of the body differently (e.g.
 *  pictures as placeholders), leave that content as the stream supplied it. */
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

/** Whether this session answered its accepted attempt of `source` with the reply it posts when its
 *  relay closed before the host took the message (`MOVED_ACCEPTED_SEND_REPLY`): no direct turn of
 *  this session follows that reply, though the session can still take the message as a card. A
 *  session also replies before a turn it does take (a `/force` command's output, say), so only
 *  that exact text from this session to `source` counts. */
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

/** When no direct turn of session `sessionId` can take `source` any more, by Dispatch's record of
 *  it. `true` at once: the session's latest attempt was withdrawn or answered with the moved reply
 *  (`closedBeforeTurn`), another session accepted an attempt, or none was accepted and the
 *  message's latest attempt failed or went to another session, since Dispatch lets only the
 *  latest attempt's own session accept it. While none was accepted, otherwise, Dispatch's time
 *  past which it refuses that attempt's accept (`DELIVERY_ACCEPT_WINDOW_MS`). `false` while a
 *  direct turn can still take it: this session accepted an attempt, or none was opened. */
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

/** `noTurn`: the stored message shows that no direct turn of the session will take this Send (the
 *  session's moved reply, or a Stop's withdrawal). That ends the wait of a Send still in its
 *  pre-binding window. A bound Send waits on for a take, which only an observed take gives it,
 *  unless `neverTaken`: no frame will take it, since no direct turn can (`directTurnEnd`) and the
 *  session does not say it streams the card of a Dispatch message
 *  (`AgentStreamReplay.dispatchCards`). It then stands at its stored time, as a reload draws it. */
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
  // The stored message is drawn, and no write of it is out to keep its controls on screen.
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
  /** Each report of the command, by the text the session wrote. */
  readonly outputs: Map<string, ShellCommandReport>;
}

export interface StoredShellReports {
  readonly byCommand: ReadonlyMap<string, StoredShellReport>;
  readonly replies: ReadonlySet<string>;
}

/** Whether two parts of a row draw the same: one text, or one shell report. */
function samePart(before: ContentPart, part: ContentPart): boolean {
  if (before.type === "text" && part.type === "text") return before.text === part.text;
  const report = shellReportOf(part);
  return report !== undefined && shellReportOf(before) === report;
}

/** The person's line, then each report of it as a terminal part (`shellOutputPart`). Reuse the
 *  parts that are already drawn. */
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

/** A person's `!command` turn as their line and the report in a terminal part, where a completed
 *  report follows the line: the session writes the line, the separator and the report
 *  (`shellCommandReport`), and a line can hold a separator of its own, so the line ends at the
 *  first separator after which a completed report stands. Any other turn as it is. */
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

/** Each person's turn's row as `shellReported` gives it, by the converted message, which
 *  `toThreadMessages` keeps while its frame is unchanged. */
const REPORTED = new WeakMap<StreamMessage, StreamMessage>();

/** Each tagged turn that is a person's `!command` report, as their line and the report in a
 *  terminal part (`shellReported`): the parts the stored command draws in (`shellContent`), so the
 *  row has that form before any stored read names the command. */
export function withShellReports(
  stream: StreamMessage[],
  turns: ReadonlyMap<string, DispatchTurn>
): StreamMessage[] {
  for (const [index, message] of stream.entries()) {
    if (turns.get(message.id)?.via !== "turn") continue;
    let reported = REPORTED.get(message);
    if (reported === undefined) {
      reported = shellReported(message);
      REPORTED.set(message, reported);
    }
    stream[index] = reported;
  }
  return stream;
}

export interface ShellEcho {
  readonly frame: StreamMessage;
  readonly drawn: TranscriptMessage | undefined;
  readonly output: ShellCommandReport | undefined;
}

/** Only a reply from this session to the exact stored command can supply its output. A reply's
 *  parent is the Dispatch id it names, not necessarily the root read that contains it. */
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
