import type { AgentStreamSendState } from "@legion/contracts";
import { MOVED_ACCEPTED_SEND_REPLY } from "@legion/contracts/agent-stream";
import { DELIVERY_DUPLICATE_WINDOW_MS } from "@legion/contracts/dispatch-api-constants";

import type { Message, MessageDelivery } from "../../api/types";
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

export interface SendStatusContext {
  readonly listed: boolean | undefined;
  readonly now: number;
  readonly reportsSaved: boolean;
  readonly rowsSince: number | undefined;
  readonly sessionId: string;
  readonly state: AgentStreamSendState | undefined;
  readonly storedById: ReadonlyMap<string, Message>;
  readonly watched: boolean;
}

export function sendStateText(state: AgentStreamSendState): string {
  if (state.name === "refused") return `Not sent. ${state.reason}`;
  return state.name === "waiting"
    ? "The agent reads this at its next turn."
    : "A stop came before the agent read this. It goes in again with the agent's next turn.";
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

function isUnsaved(source: Message, latest: MessageDelivery, sessionId: string): boolean {
  return (
    source.author.kind === "user" &&
    source.target === `session:${sessionId}` &&
    source.broadcast_id === null &&
    latest.state === "sent" &&
    latest.accepted_as !== "user_turn" &&
    latest.reply_id == null &&
    latest.delivery !== "btw"
  );
}

export function sendStatusMarks(
  source: Message,
  { listed, now, reportsSaved, rowsSince, sessionId, state, storedById, watched }: SendStatusContext
): Pick<DispatchMarks, "sendAgainBody" | "sendStatus"> {
  const latest = latestAttempt(source, sessionId);
  if (latest?.withdrawn_at != null) return {};
  if (state !== undefined) return { sendStatus: sendStateText(state) };
  if (latest === undefined) return {};
  const seen = watched || rowsReachBack(rowsSince, source);
  if (reportsSaved && seen && isUnsaved(source, latest, sessionId)) {
    return { sendStatus: "The agent has not read this yet. It waits until the agent can take it." };
  }
  const [attempt] = deliveryAttempts([latest], THIS_SESSION, source.target);
  if (attempt === undefined) return {};
  const knownMode = deliveryMode(latest.delivery) !== undefined;
  const recipient = attempt.keptForRole === true ? (source.target ?? THIS_SESSION) : THIS_SESSION;
  const words = attemptParts(attempt, recipient).join("");
  const taken = attempt.acceptedAs === "user_turn";
  if (attempt.state === "failed") {
    const own = taken || (source.author.kind === "user" && latest.reply_id == null);
    return own ? { sendStatus: words } : {};
  }
  if (!taken) {
    const wait = unacceptedWait(source, latest);
    if (wait === undefined || now >= wait.end) return {};
    if (attempt.state === "queued" && listed === false) return { sendStatus: words };
    if (!seen || !knownMode || wait.start === undefined || now < wait.start) return {};
    const sent = attempt.state === "pending" ? "pending" : "sent";
    const waiting = attemptParts({ ...attempt, awaitsAccept: true, state: sent }, recipient);
    return { sendStatus: waiting.join("") };
  }
  if (latest.reply_id != null) {
    const reply = storedById.get(latest.reply_id);
    const moved = reply?.author.id === sessionId && reply.body === MOVED_ACCEPTED_SEND_REPLY;
    if (!moved || listed !== false) return {};
    return { sendAgainBody: source.body, sendStatus: closedBeforeSeenText };
  }
  if (reportsSaved) return {};
  if (listed === false) {
    return seen
      ? { sendAgainBody: source.body, sendStatus: unknownReadText }
      : { sendStatus: unknownReadFact };
  }
  return seen && knownMode ? { sendStatus: words } : {};
}
