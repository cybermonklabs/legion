import { MOVED_ACCEPTED_SEND_REPLY } from "@legion/contracts/agent-stream";

import type { Message } from "../../api/types";
import {
  acceptedParts,
  closedBeforeSeenText,
  deliveryMode,
  insideDuplicateWindow,
  keptForRole,
  queuedAttemptParts,
  rowAnsweredWithError,
  unknownReadText,
} from "../conversation/delivery";
import type { DispatchMarks } from "./dispatch-marks";

const THIS_SESSION = "this session";

export interface SendStatusContext {
  readonly listed: boolean | undefined;
  readonly now: number;
  readonly sessionId: string;
  readonly storedById: ReadonlyMap<string, Message>;
  readonly watched: boolean;
}

export function sendStatusMarks(
  source: Message,
  { listed, now, sessionId, storedById, watched }: SendStatusContext
): Pick<DispatchMarks, "sendAgainBody" | "sendStatus"> {
  const latest = (source.deliveries ?? [])
    .filter((tried) => tried.session_id === sessionId || tried.session_id === "")
    .at(-1);
  if (latest === undefined || latest.withdrawn_at != null) return {};
  if (latest.accepted_as !== "user_turn") {
    if (latest.state !== "queued" || listed === true) return {};
    if (!insideDuplicateWindow(latest.created_at, now)) return {};
    const kept = keptForRole(source.target, latest.session_id);
    const recipient = kept ? (source.target ?? THIS_SESSION) : THIS_SESSION;
    return { sendStatus: queuedAttemptParts(recipient, kept).join("") };
  }
  if (rowAnsweredWithError(latest)) {
    return { sendStatus: `The session answered: ${latest.error ?? "the attempt failed"}` };
  }
  if (latest.reply_id != null) {
    const reply = storedById.get(latest.reply_id);
    const moved = reply?.author.id === sessionId && reply.body === MOVED_ACCEPTED_SEND_REPLY;
    return moved && listed === false
      ? { sendAgainBody: source.body, sendStatus: closedBeforeSeenText }
      : {};
  }
  if (listed === false) return { sendAgainBody: source.body, sendStatus: unknownReadText };
  if (!watched) return {};
  const mode = deliveryMode(latest.delivery);
  return mode === undefined ? {} : { sendStatus: acceptedParts(THIS_SESSION, mode).join("") };
}
