import { MOVED_ACCEPTED_SEND_REPLY } from "@legion/contracts/agent-stream";

import type { Message } from "../../api/types";
import {
  acceptedParts,
  closedBeforeSeenText,
  deliveryMode,
  queuedParts,
  unknownReadText,
} from "../conversation/delivery";
import type { DispatchMarks } from "./dispatch-marks";

const THIS_SESSION = "this session";

export function sendStatusMarks(
  source: Message,
  storedById: ReadonlyMap<string, Message>,
  sessionId: string,
  watched: boolean,
  listed: boolean | undefined
): Pick<DispatchMarks, "sendAgainBody" | "sendStatus"> {
  const latest = (source.deliveries ?? [])
    .filter((tried) => tried.session_id === sessionId || tried.session_id === "")
    .at(-1);
  if (latest === undefined || latest.withdrawn_at != null) return {};
  if (latest.accepted_as !== "user_turn") {
    return latest.state === "queued" ? { sendStatus: queuedParts(THIS_SESSION).join("") } : {};
  }
  if (latest.reply_id != null) {
    const reply = storedById.get(latest.reply_id);
    return reply?.author.id === sessionId && reply.body === MOVED_ACCEPTED_SEND_REPLY
      ? { sendAgainBody: source.body, sendStatus: closedBeforeSeenText }
      : {};
  }
  if (!watched) return {};
  if (listed === false) return { sendAgainBody: source.body, sendStatus: unknownReadText };
  const mode = deliveryMode(latest.delivery);
  return mode === undefined ? {} : { sendStatus: acceptedParts(THIS_SESSION, mode).join("") };
}
