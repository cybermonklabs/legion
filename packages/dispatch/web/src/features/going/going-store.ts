import { REQUEST_DEADLINE_MS, type WriteBounds } from "../../api/client";
import { newSendKey } from "../../lib/send-key";

/** The bounds of one request of the bar: a key of its own, the asker's login, and the page's
 *  silence deadline, as the one keyed path takes every write of the page. */
export function goingBounds(login: string | undefined): WriteBounds {
  return {
    deadlineMs: REQUEST_DEADLINE_MS,
    key: newSendKey(),
    ...(login === undefined ? {} : { login }),
  };
}
