import type { MessageDelivery, MessageDeliveryMode } from "../../api/types";
import {
  attemptOutcome,
  deliveryMode,
  deliveryOutcome,
  keptForRole,
} from "../conversation/delivery";
import type { ReplyDelivery } from "../conversation/ReplyTurn";
import type { TargetedMessageAttempt } from "../conversation/TargetedMessageCard";
import type { AgentPart } from "../refs/AgentName";

/** The latest attempt of `message` that went to `sessionId`. Dispatch reads a message with every
 *  attempt it has, so after a role hands off, a later attempt can name another session. An
 *  attempt goes to the session it names. One that names none was written before any session was
 *  resolved, such as a send whose listener read failed, and Dispatch sends it to the message's
 *  own target, so it goes to `sessionId` only when the message is addressed to that session.
 *  Dispatch lists attempts in ascending order. */
export function latestAttemptTo(
  message: {
    readonly deliveries?: readonly MessageDelivery[] | null;
    readonly target: string | null;
  },
  sessionId: string
): MessageDelivery | undefined {
  const deliveries = message.deliveries ?? [];
  const addressed = message.target === `session:${sessionId}`;
  for (let index = deliveries.length - 1; index >= 0; index -= 1) {
    const attempt = deliveries[index];
    if (attempt === undefined) continue;
    if (attempt.session_id === sessionId || (addressed && attempt.session_id === "")) {
      return attempt;
    }
  }
  return undefined;
}

/** Whether a Stop withdrew the message from this session, by the same outcome classifier the
 *  card and live view read. A stored body or non-expiry error reply wins over withdrawal. Only
 *  the latest attempt to this session (`latestAttemptTo`) can mark the message. */
export function withdrawnFromSession(
  message: Parameters<typeof latestAttemptTo>[0],
  sessionId: string
): boolean {
  const latest = latestAttemptTo(message, sessionId);
  return latest !== undefined && attemptOutcome(deliveryOutcome(latest)) === "withdrawn";
}

/** A message's delivery attempts as `TargetedMessageCard` shows them. Each names the session it
 *  reached (an agent part, drawn by `AgentName`), so an earlier attempt keeps naming that session
 *  after a role hands off; an attempt that recorded none names `targetName`. `target` is the
 *  message's address, which says whether a queued attempt that recorded no session was kept for
 *  a role (`keptForRole`). */
export function deliveryAttempts(
  deliveries: readonly MessageDelivery[],
  targetName: AgentPart,
  target: string | null,
  liveAgents?: readonly { readonly session_id: string }[]
): TargetedMessageAttempt[] {
  return deliveries.map((attempt) => {
    const outcome = deliveryOutcome(attempt);
    return {
      ...outcome,
      attempt: attempt.attempt,
      sessionGone:
        liveAgents !== undefined &&
        !liveAgents.some((agent) => agent.session_id === attempt.session_id),
      // A mode the route table leaves a plain string, narrowed to the closed list the picker
      // offers; Dispatch writes no other, and the card's own default for a missing mode is Send.
      delivery: deliveryMode(attempt.delivery) ?? "steer",
      keptForRole: outcome.state === "queued" && keptForRole(target, attempt.session_id),
      targetName:
        attempt.session_id === ""
          ? targetName
          : { sessionId: attempt.session_id, storedTitle: undefined },
    };
  });
}

/** The Retry row a delivered reply's turn offers (`ReplyTurn`): the modes its target takes, read
 *  off the capabilities it advertises (`capabilitiesForTarget`; undefined, every capability
 *  unknown, offers each), and the write that retries it. */
export function replyRetry(
  capabilities: readonly string[] | undefined,
  retry: { readonly mutate: (delivery: MessageDeliveryMode) => void; readonly isPending: boolean }
): NonNullable<ReplyDelivery["retry"]> {
  return {
    canAside: capabilities?.includes("aside") !== false,
    canBtw: capabilities?.includes("btw") !== false,
    canSteer: capabilities?.includes("steer") !== false,
    onRetry: retry.mutate,
    retrying: retry.isPending,
  };
}
