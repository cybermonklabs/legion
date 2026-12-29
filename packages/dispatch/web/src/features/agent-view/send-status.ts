import { MOVED_ACCEPTED_SEND_REPLY } from "@legion/contracts/agent-stream";
import { DELIVERY_DUPLICATE_WINDOW_MS } from "@legion/contracts/dispatch-api-constants";

import type { Message, MessageDelivery } from "../../api/types";
import {
  acceptedParts,
  answeredErrorText,
  closedBeforeSeenFact,
  closedBeforeSeenText,
  deliveryMode,
  KEPT_FOR_ROLE_WINDOW_MS,
  keptForRole,
  queuedAttemptParts,
  rowAnsweredWithError,
  unknownReadFact,
  unknownReadText,
} from "../conversation/delivery";
import type { DispatchMarks } from "./dispatch-marks";

const THIS_SESSION = "this session";

const SESSION_CLOCK_MARGIN_MS = 60_000;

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

export function queuedLineEnd(source: Message, sessionId: string): number | undefined {
  const latest = latestAttempt(source, sessionId);
  if (
    latest === undefined ||
    latest.withdrawn_at != null ||
    latest.accepted_as === "user_turn" ||
    latest.state !== "queued"
  ) {
    return undefined;
  }
  const opened = Date.parse(latest.created_at);
  if (!Number.isFinite(opened)) return undefined;
  const kept = keptForRole(source.target, latest.session_id);
  return opened + (kept ? KEPT_FOR_ROLE_WINDOW_MS : DELIVERY_DUPLICATE_WINDOW_MS);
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
  if (latest.accepted_as !== "user_turn") {
    const end = queuedLineEnd(source, sessionId);
    if (end === undefined || listed !== false || now >= end) return {};
    const kept = keptForRole(source.target, latest.session_id);
    const recipient = kept ? (source.target ?? THIS_SESSION) : THIS_SESSION;
    return { sendStatus: queuedAttemptParts(recipient, kept).join("") };
  }
  if (rowAnsweredWithError(latest)) return { sendStatus: answeredErrorText(latest.error) };
  const seen = watched || rowsReachBack(rowsSince, source);
  if (latest.reply_id != null) {
    const reply = storedById.get(latest.reply_id);
    const moved = reply?.author.id === sessionId && reply.body === MOVED_ACCEPTED_SEND_REPLY;
    if (!moved || listed !== false) return {};
    return seen
      ? { sendAgainBody: source.body, sendStatus: closedBeforeSeenText }
      : { sendStatus: closedBeforeSeenFact };
  }
  if (listed === false) {
    return seen
      ? { sendAgainBody: source.body, sendStatus: unknownReadText }
      : { sendStatus: unknownReadFact };
  }
  if (!seen) return {};
  const mode = deliveryMode(latest.delivery);
  return mode === undefined ? {} : { sendStatus: acceptedParts(THIS_SESSION, mode).join("") };
}
