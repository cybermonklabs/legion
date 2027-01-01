import { MOVED_ACCEPTED_SEND_REPLY } from "@legion/contracts/agent-stream";
import { DELIVERY_DUPLICATE_WINDOW_MS } from "@legion/contracts/dispatch-api-constants";

import type { Message, MessageDelivery } from "../../api/types";
import {
  acceptedAttemptFailure,
  acceptedParts,
  closedBeforeSeenText,
  deliveryMode,
  KEPT_FOR_ROLE_WINDOW_MS,
  keptForRole,
  queuedAttemptParts,
  unacceptedParts,
  unknownReadFact,
  unknownReadText,
} from "../conversation/delivery";
import { failedText } from "../conversation/delivery-headline";
import type { DispatchMarks } from "./dispatch-marks";

const THIS_SESSION = "this session";

const SESSION_CLOCK_MARGIN_MS = 60_000;

const UNACCEPTED_LINE_AFTER_MS = 30_000;

export interface SendStatusContext {
  readonly listed: boolean | undefined;
  readonly now: number;
  readonly rowsSince: number | undefined;
  readonly sessionId: string;
  readonly storedById: ReadonlyMap<string, Message>;
  readonly watched: boolean;
}

function latestAttempt(source: Message, sessionId: string): MessageDelivery | undefined {
  return (source.deliveries ?? [])
    .filter((tried) => tried.session_id === sessionId || tried.session_id === "")
    .at(-1);
}

interface UnacceptedWait {
  readonly end: number;
  readonly kept: boolean;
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
    kept,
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
  { listed, now, rowsSince, sessionId, storedById, watched }: SendStatusContext
): Pick<DispatchMarks, "sendAgainBody" | "sendStatus"> {
  const latest = latestAttempt(source, sessionId);
  if (latest === undefined || latest.withdrawn_at != null) return {};
  const seen = watched || rowsReachBack(rowsSince, source);
  const mode = deliveryMode(latest.delivery);
  if (latest.accepted_as !== "user_turn") {
    if (latest.state === "failed") {
      if (source.author.kind !== "user" || latest.reply_id != null) return {};
      const { error, first_tried_at: firstTriedAt, stopped_at: stoppedAt } = latest;
      return { sendStatus: failedText({ error, firstTriedAt, stoppedAt }) };
    }
    const wait = unacceptedWait(source, latest);
    if (wait === undefined || now >= wait.end) return {};
    if (latest.state === "queued" && listed === false) {
      const recipient = wait.kept ? (source.target ?? THIS_SESSION) : THIS_SESSION;
      return { sendStatus: queuedAttemptParts(recipient, wait.kept).join("") };
    }
    if (!seen || mode === undefined || wait.start === undefined || now < wait.start) return {};
    const state = latest.state === "pending" ? "pending" : "sent";
    return { sendStatus: unacceptedParts(THIS_SESSION, mode, state).join("") };
  }
  const failure = acceptedAttemptFailure(latest);
  if (failure !== undefined) return { sendStatus: failure };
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
  if (!seen) return {};
  return mode === undefined ? {} : { sendStatus: acceptedParts(THIS_SESSION, mode).join("") };
}
