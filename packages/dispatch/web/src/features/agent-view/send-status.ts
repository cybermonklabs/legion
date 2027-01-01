import { MOVED_ACCEPTED_SEND_REPLY } from "@legion/contracts/agent-stream";
import { DELIVERY_DUPLICATE_WINDOW_MS } from "@legion/contracts/dispatch-api-constants";

import type { AgentStateRow, Message, MessageDelivery } from "../../api/types";
import { textMutedOnCanvas } from "../../theme/classes";
import { dangerText } from "../../theme/shell-classes";
import { deliveryAttempts } from "../agents/attempts";
import {
  closedBeforeSeenText,
  deliveryMode,
  KEPT_FOR_ROLE_WINDOW_MS,
  keptForRole,
  unknownReadFact,
  unknownReadText,
} from "../conversation/delivery";
import { attemptParts } from "../conversation/delivery-headline";
import type { DispatchMarks } from "./dispatch-marks";

const THIS_SESSION = "this session";

const SESSION_CLOCK_MARGIN_MS = 60_000;

const UNACCEPTED_LINE_AFTER_MS = 30_000;

export type SessionHeld = NonNullable<AgentStateRow["held_messages"]>;

export interface SendStatusContext {
  readonly held?: SessionHeld | undefined;
  readonly listed: boolean | undefined;
  readonly now: number;
  readonly rowsSince: number | undefined;
  readonly sessionId: string;
  readonly storedById: ReadonlyMap<string, Message>;
  readonly watched: boolean;
}

export interface HeldLine {
  readonly text: string;
  readonly tone: string;
}

export function heldLine(count: number, reason: string | undefined): HeldLine {
  const messages = `${count} ${count === 1 ? "message" : "messages"} held`;
  switch (reason) {
    case "record_unsaved":
      return { text: `${messages}: the session's record cannot be saved`, tone: dangerText };
    case "turn_running":
      return { text: `${messages}: the agent is busy in a turn`, tone: textMutedOnCanvas };
    default:
      return { text: messages, tone: dangerText };
  }
}

function latestAttempt(source: Message, sessionId: string): MessageDelivery | undefined {
  return (source.deliveries ?? [])
    .filter((tried) => tried.session_id === sessionId || tried.session_id === "")
    .at(-1);
}

interface UnacceptedWait {
  readonly end: number;
  readonly start: number | undefined;
}

function unacceptedWait(source: Message, latest: MessageDelivery): UnacceptedWait | undefined {
  if (
    latest.withdrawn_at != null ||
    latest.accepted_as === "user_turn" ||
    latest.state === "failed"
  ) {
    return undefined;
  }
  const opened = Date.parse(latest.created_at);
  if (!Number.isFinite(opened)) return undefined;
  const kept = keptForRole(source.target, latest.session_id);
  const acceptable =
    source.author.kind === "user" &&
    latest.delivery !== "btw" &&
    latest.duplicate !== true &&
    latest.reply_id == null;
  if (latest.state !== "queued" && !acceptable) return undefined;
  return {
    end: opened + (kept ? KEPT_FOR_ROLE_WINDOW_MS : DELIVERY_DUPLICATE_WINDOW_MS),
    start: acceptable && !kept ? opened + UNACCEPTED_LINE_AFTER_MS : undefined,
  };
}

export function sendStatusTimes(source: Message, sessionId: string): readonly number[] {
  const latest = latestAttempt(source, sessionId);
  const wait = latest === undefined ? undefined : unacceptedWait(source, latest);
  if (wait === undefined) return [];
  return wait.start === undefined ? [wait.end] : [wait.start, wait.end];
}

function rowsReachBack(rowsSince: number | undefined, source: Message): boolean {
  return (
    rowsSince !== undefined && rowsSince <= Date.parse(source.created_at) - SESSION_CLOCK_MARGIN_MS
  );
}

export function sendStatusMarks(
  source: Message,
  { held, listed, now, rowsSince, sessionId, storedById, watched }: SendStatusContext
): Pick<DispatchMarks, "sendAgainBody" | "sendStatus"> {
  const latest = latestAttempt(source, sessionId);
  if (latest === undefined || latest.withdrawn_at != null) return {};
  const seen = watched || rowsReachBack(rowsSince, source);
  const [attempt] = deliveryAttempts([latest], THIS_SESSION, source.target);
  if (attempt === undefined) return {};
  const knownMode = deliveryMode(latest.delivery) !== undefined;
  const recipient = attempt.keptForRole === true ? (source.target ?? THIS_SESSION) : THIS_SESSION;
  const words = attemptParts(attempt, recipient).join("");
  const taken = attempt.acceptedAs === "user_turn";
  const why =
    held !== undefined && held.count > 0 ? `. ${heldLine(held.count, held.reason).text}` : "";
  if (attempt.state === "failed") {
    const own = taken || (source.author.kind === "user" && latest.reply_id == null);
    return own ? { sendStatus: words } : {};
  }
  if (!taken) {
    const wait = unacceptedWait(source, latest);
    if (wait === undefined || now >= wait.end) return {};
    if (attempt.state === "queued" && listed === false) return { sendStatus: words };
    if (!seen || !knownMode || wait.start === undefined) return {};
    const state = attempt.state === "pending" ? "pending" : "sent";
    const waits = state === "pending" ? "" : why;
    if (now < wait.start && waits === "") return {};
    const waiting = attemptParts({ ...attempt, awaitsAccept: true, state }, recipient);
    return { sendStatus: `${waiting.join("")}${waits}` };
  }
  if (latest.reply_id != null) {
    const reply = storedById.get(latest.reply_id);
    const moved = reply?.author.id === sessionId && reply.body === MOVED_ACCEPTED_SEND_REPLY;
    if (!moved || listed !== false) return {};
    return { sendAgainBody: source.body, sendStatus: closedBeforeSeenText };
  }
  if (listed === false) {
    return seen
      ? { sendAgainBody: source.body, sendStatus: unknownReadText }
      : { sendStatus: unknownReadFact };
  }
  return seen && knownMode ? { sendStatus: `${words}${why}` } : {};
}
