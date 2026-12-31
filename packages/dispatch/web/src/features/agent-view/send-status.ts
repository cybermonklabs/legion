import type { AgentStreamSendState } from "@legion/contracts";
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
  unknownReadFact,
  unknownReadText,
} from "../conversation/delivery";
import type { DispatchMarks } from "./dispatch-marks";

const THIS_SESSION = "this session";

const SESSION_CLOCK_MARGIN_MS = 60_000;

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
  const reachBack = rowsReachBack(rowsSince, source);
  if (reportsSaved && (watched || reachBack) && isUnsaved(source, latest, sessionId)) {
    return { sendStatus: "The agent has not read this yet. It waits until the agent can take it." };
  }
  if (latest.accepted_as !== "user_turn") {
    const end = queuedLineEnd(source, sessionId);
    if (end === undefined || listed !== false || now >= end) return {};
    const kept = keptForRole(source.target, latest.session_id);
    const recipient = kept ? (source.target ?? THIS_SESSION) : THIS_SESSION;
    return { sendStatus: queuedAttemptParts(recipient, kept).join("") };
  }
  const failure = acceptedAttemptFailure(latest);
  if (failure !== undefined) return { sendStatus: failure };
  const seen = watched || (reachBack && !reportsSaved);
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
  const mode = deliveryMode(latest.delivery);
  return mode === undefined ? {} : { sendStatus: acceptedParts(THIS_SESSION, mode).join("") };
}
