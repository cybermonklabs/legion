import { REQUEST_DEADLINE_MS, type WriteBounds } from "../../api/client";
import { newSendKey } from "../../lib/send-key";

export function goingBounds(login: string | undefined): WriteBounds {
  return {
    deadlineMs: REQUEST_DEADLINE_MS,
    key: newSendKey(),
    ...(login === undefined ? {} : { login }),
  };
}
