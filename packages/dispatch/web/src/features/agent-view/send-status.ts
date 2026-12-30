import { MOVED_ACCEPTED_SEND_REPLY } from "@legion/contracts/agent-stream";
import { DELIVERY_DUPLICATE_WINDOW_MS } from "@legion/contracts/dispatch-api-constants";

import type { AgentComment, CommentDelivery } from "../../api/types";
import { answeredId } from "../agents/exchange-delivery";
import {
  acceptedAttemptFailure,
  acceptedParts,
  attemptsAsMade,
  attemptsToSession,
  closedBeforeSeenText,
  deliveryMode,
  KEPT_FOR_ROLE_WINDOW_MS,
  keptForRole,
  queuedAttemptParts,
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
  readonly storedById: ReadonlyMap<string, AgentComment>;
  readonly watched: boolean;
}

function latestAttempt(source: AgentComment, sessionId: string): CommentDelivery | undefined {
  const toSession = attemptsToSession(source.deliveries, sessionId);
  return attemptsAsMade(source.deliveries)
    .filter(
      (tried) =>
        toSession.includes(tried) ||
        (keptForRole(tried.target, tried.session_id) &&
          (toSession.length === 0 || toSession.some((reached) => reached.target === tried.target)))
    )
    .at(-1);
}

export function queuedLineEnd(source: AgentComment, sessionId: string): number | undefined {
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
  const kept = keptForRole(latest.target, latest.session_id ?? "");
  return opened + (kept ? KEPT_FOR_ROLE_WINDOW_MS : DELIVERY_DUPLICATE_WINDOW_MS);
}

function rowsReachBack(rowsSince: number | undefined, source: AgentComment): boolean {
  return (
    rowsSince !== undefined && rowsSince <= Date.parse(source.created_at) - SESSION_CLOCK_MARGIN_MS
  );
}

function sessionAnswered(
  source: AgentComment,
  storedById: SendStatusContext["storedById"]
): boolean {
  return [...storedById.values()].some(
    (post) =>
      post.author.kind === "session" &&
      answeredId(post) === source.id &&
      post.body !== MOVED_ACCEPTED_SEND_REPLY
  );
}

export function sendStatusMarks(
  source: AgentComment,
  { listed, now, rowsSince, sessionId, storedById, watched }: SendStatusContext
): Pick<DispatchMarks, "sendAgainBody" | "sendStatus"> {
  const latest = latestAttempt(source, sessionId);
  if (latest === undefined || latest.withdrawn_at != null) return {};
  if (latest.accepted_as !== "user_turn") {
    const end = queuedLineEnd(source, sessionId);
    if (end === undefined || listed !== false || now >= end) return {};
    const kept = keptForRole(latest.target, latest.session_id ?? "");
    const recipient = kept ? latest.target : THIS_SESSION;
    return { sendStatus: queuedAttemptParts(recipient, kept).join("") };
  }
  const failure = acceptedAttemptFailure(latest);
  if (failure !== undefined) return { sendStatus: failure };
  if (listed === false && sessionAnswered(source, storedById)) return {};
  if (latest.reply_id != null) {
    const reply = storedById.get(latest.reply_id);
    const moved = reply?.author.id === sessionId && reply.body === MOVED_ACCEPTED_SEND_REPLY;
    if (!moved || listed !== false) return {};
    return { sendAgainBody: source.body, sendStatus: closedBeforeSeenText };
  }
  const seen = watched || rowsReachBack(rowsSince, source);
  if (listed === false) {
    return seen
      ? { sendAgainBody: source.body, sendStatus: unknownReadText }
      : { sendStatus: unknownReadFact };
  }
  if (!seen) return {};
  const mode = deliveryMode(latest.delivery);
  return mode === undefined ? {} : { sendStatus: acceptedParts(THIS_SESSION, mode).join("") };
}
