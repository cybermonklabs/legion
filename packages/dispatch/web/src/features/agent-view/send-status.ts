import { MOVED_ACCEPTED_SEND_REPLY } from "@legion/contracts/agent-stream";
import { DELIVERY_DUPLICATE_WINDOW_MS } from "@legion/contracts/dispatch-api-constants";

import type { AgentComment, CommentDelivery } from "../../api/types";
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
  readonly rowsSince: number | undefined;
  readonly sessionId: string;
  readonly storedById: ReadonlyMap<string, AgentComment>;
  readonly watched: boolean;
}

function latestAttempt(source: AgentComment, sessionId: string): CommentDelivery | undefined {
  const attempts = source.deliveries ?? [];
  const targets = new Set(
    attempts
      .filter((tried) => tried.session_id === sessionId || tried.target === `session:${sessionId}`)
      .map((tried) => tried.target)
  );
  return attempts
    .filter(
      (tried) =>
        tried.session_id === sessionId ||
        ((tried.session_id ?? "") === "" && (targets.size === 0 || targets.has(tried.target)))
    )
    .at(-1);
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
  const kept = keptForRole(latest.target, latest.session_id);
  const acceptable =
    source.direct_session_id != null &&
    source.broadcast_id == null &&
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

export function sendStatusTimes(source: AgentComment, sessionId: string): readonly number[] {
  const latest = latestAttempt(source, sessionId);
  const wait = latest === undefined ? undefined : unacceptedWait(source, latest);
  if (wait === undefined) return [];
  return wait.start === undefined ? [wait.end] : [wait.start, wait.end];
}

function rowsReachBack(rowsSince: number | undefined, source: AgentComment): boolean {
  return (
    rowsSince !== undefined && rowsSince <= Date.parse(source.created_at) - SESSION_CLOCK_MARGIN_MS
  );
}

export function sendStatusMarks(
  source: AgentComment,
  { listed, now, rowsSince, sessionId, storedById, watched }: SendStatusContext
): Pick<DispatchMarks, "sendAgainBody" | "sendStatus"> {
  const latest = latestAttempt(source, sessionId);
  if (latest === undefined || latest.withdrawn_at != null) return {};
  const seen = watched || rowsReachBack(rowsSince, source);
  const [attempt] = deliveryAttempts([latest], THIS_SESSION);
  if (attempt === undefined) return {};
  const knownMode = deliveryMode(latest.delivery) !== undefined;
  const recipient = attempt.keptForRole === true ? latest.target : THIS_SESSION;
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
    const state = attempt.state === "pending" ? "pending" : "sent";
    const waiting = attemptParts({ ...attempt, awaitsAccept: true, state }, recipient);
    return { sendStatus: waiting.join("") };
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
  return seen && knownMode ? { sendStatus: words } : {};
}
