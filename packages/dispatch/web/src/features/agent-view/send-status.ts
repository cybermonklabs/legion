import type { AgentStateRow, AgentStreamSendState, CommentDelivery } from "@legion/contracts";
import { MOVED_ACCEPTED_SEND_REPLY } from "@legion/contracts/agent-stream";
import { DELIVERY_DUPLICATE_WINDOW_MS } from "@legion/contracts/dispatch-api-constants";
import type { AgentComment } from "../../api/read-shapes";

import { deliveryAttempts, failedSend, latestAttempt } from "../agents/attempts";
import {
  closedBeforeSeenText,
  deferredForRole,
  deferredForRoleWindowMs,
  deliveryMode,
  notWrittenText,
  unknownReadFact,
  unknownReadText,
} from "../conversation/delivery";
import { attemptParts } from "../conversation/delivery-headline";
import type { DispatchMarks } from "./dispatch-marks";

const THIS_SESSION = "this session";

const SESSION_CLOCK_MARGIN_MS = 60_000;

const UNACCEPTED_LINE_AFTER_MS = 30_000;

const BUSY_TURN_AFTER_MS = 10_000;

const BUSY_TURN = "The agent is busy in a turn";

export type SessionHeld = NonNullable<AgentStateRow["held_messages"]>;

export interface SendStatusContext {
  readonly held?: SessionHeld | undefined;
  readonly listed: boolean | undefined;
  readonly now: number;
  readonly reportsSaved: boolean;
  readonly rowsSince: number | undefined;
  readonly sessionId: string;
  readonly state: AgentStreamSendState | undefined;
  readonly storedById: ReadonlyMap<string, AgentComment>;
  readonly turnRunning?: boolean | undefined;
  readonly watched: boolean;
}

export function sendStateText(state: AgentStreamSendState): string {
  if (state.name === "refused") return `Not sent. ${state.reason}`;
  return state.name === "waiting"
    ? "The agent reads this at its next turn."
    : "A stop came before the agent read this. It goes in again with the agent's next turn.";
}

export function heldLine(count: number, reason: string | undefined): string {
  const messages = `${count} ${count === 1 ? "message" : "messages"} held`;
  return reason === "record_unsaved"
    ? `${messages}: the session's record cannot be saved`
    : messages;
}

interface UnacceptedWait {
  readonly end: number;
  readonly start: number | undefined;
}

function unacceptedWait(source: AgentComment, latest: CommentDelivery): UnacceptedWait | undefined {
  if (
    latest.withdrawn_at != null ||
    latest.accepted_as === "user_turn" ||
    latest.state === "failed"
  ) {
    return undefined;
  }
  const opened = Date.parse(latest.created_at);
  if (!Number.isFinite(opened)) return undefined;
  const deferred = deferredForRole(latest.target, latest.session_id);
  const acceptable =
    source.direct_session_id != null &&
    source.broadcast_id == null &&
    source.author.kind === "user" &&
    latest.delivery !== "btw" &&
    latest.duplicate !== true &&
    latest.reply_id == null;
  if (latest.state !== "queued" && !acceptable) return undefined;
  const keptFor = deferred
    ? deferredForRoleWindowMs(latest.deferred_by)
    : DELIVERY_DUPLICATE_WINDOW_MS;
  return {
    end: opened + keptFor,
    start: acceptable && !deferred ? opened + UNACCEPTED_LINE_AFTER_MS : undefined,
  };
}

export function sendStatusTimes(source: AgentComment, sessionId: string): readonly number[] {
  const latest = latestAttempt(source, sessionId);
  if (latest === undefined) return [];
  const busy = Date.parse(latest.created_at) + BUSY_TURN_AFTER_MS;
  const waiting =
    latest.accepted_as === "user_turn" &&
    latest.reply_id == null &&
    latest.withdrawn_at == null &&
    latest.state !== "failed";
  if (waiting) return [busy];
  const wait = unacceptedWait(source, latest);
  if (wait === undefined) return [];
  return wait.start === undefined ? [wait.end] : [busy, wait.start, wait.end];
}

function rowsReachBack(rowsSince: number | undefined, source: AgentComment): boolean {
  return (
    rowsSince !== undefined && rowsSince <= Date.parse(source.created_at) - SESSION_CLOCK_MARGIN_MS
  );
}

function isUnsaved(source: AgentComment, latest: CommentDelivery, sessionId: string): boolean {
  return (
    source.author.kind === "user" &&
    source.direct_session_id === sessionId &&
    latest.target?.startsWith("role:") !== true &&
    source.broadcast_id == null &&
    latest.state === "sent" &&
    latest.duplicate !== true &&
    latest.accepted_as !== "user_turn" &&
    latest.reply_id == null &&
    latest.delivery !== "btw"
  );
}

export function sendStatusMarks(
  source: AgentComment,
  {
    held,
    listed,
    now,
    reportsSaved,
    rowsSince,
    sessionId,
    state,
    storedById,
    turnRunning,
    watched,
  }: SendStatusContext
): Pick<DispatchMarks, "sendAgainBody" | "sendStatus"> {
  const latest = latestAttempt(source, sessionId);
  if (latest?.withdrawn_at != null) return {};
  if (state !== undefined) return { sendStatus: sendStateText(state) };
  if (latest === undefined) return {};
  if (latest.state === "failed") {
    const failed = failedSend(source, latest);
    return failed === undefined ? {} : { sendStatus: failed };
  }
  const seen = watched || rowsReachBack(rowsSince, source);
  if (reportsSaved && seen && isUnsaved(source, latest, sessionId)) {
    return { sendStatus: "The agent has not read this yet. It waits until the agent can take it." };
  }
  const [attempt] = deliveryAttempts([latest], THIS_SESSION);
  if (attempt === undefined) return {};
  const knownMode = deliveryMode(latest.delivery) !== undefined;
  const recipient = attempt.deferredForRole === true ? latest.target : THIS_SESSION;
  const words = attemptParts(attempt, recipient).join("");
  const taken = attempt.acceptedAs === "user_turn";
  const busy = turnRunning === true && now >= Date.parse(latest.created_at) + BUSY_TURN_AFTER_MS;
  const why =
    held !== undefined && held.count > 0
      ? `. ${heldLine(held.count, held.reason)}`
      : busy
        ? `. ${BUSY_TURN}`
        : "";
  if (!taken) {
    const wait = unacceptedWait(source, latest);
    if (wait === undefined || now >= wait.end) return {};
    if (attempt.state === "queued" && listed === false) return { sendStatus: words };
    if (!seen || !knownMode || wait.start === undefined) return {};
    const sent = attempt.state === "pending" ? "pending" : "sent";
    const waits = attempt.state === "sent" ? why : "";
    if (now < wait.start && waits === "") return {};
    const waiting = attemptParts({ ...attempt, awaitsAccept: true, state: sent }, recipient);
    return { sendStatus: `${waiting.join("")}${waits}` };
  }
  if (latest.reply_id != null) {
    const reply = storedById.get(latest.reply_id);
    const moved = reply?.author.id === sessionId && reply.body === MOVED_ACCEPTED_SEND_REPLY;
    if (!moved || listed !== false) return {};
    return { sendAgainBody: source.body, sendStatus: closedBeforeSeenText };
  }
  if (latest.write_receipt === "written") return {};
  if (latest.write_receipt === "not_written") {
    return { sendAgainBody: source.body, sendStatus: notWrittenText };
  }
  if (reportsSaved) return {};
  if (listed === false) {
    return seen
      ? { sendAgainBody: source.body, sendStatus: unknownReadText }
      : { sendStatus: unknownReadFact };
  }
  return seen && knownMode ? { sendStatus: `${words}${why}` } : {};
}
