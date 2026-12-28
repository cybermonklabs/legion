import { setTimeout as delay } from "node:timers/promises";
import type { DeliveryReplyArgs, DispatchDelivery } from "../delivery";
import {
  DispatchServiceError,
  DispatchWriteLandedError,
  refusedForGood,
  signInNotAccepted,
} from "../dispatch-http";
import { messageFor } from "../errors";
import { lostAnswerNotice, waitingAnswerNotice } from "../lost-answer";

const FIRST_WAIT_MS = 1_000;
const LONGEST_WAIT_MS = 60_000;
const SIGN_IN_NOTICE_MS = 10 * 60_000;

interface DispatchAnswerSend {
  readonly delivery: DispatchDelivery;
  readonly result: DeliveryReplyArgs;
  readonly post: () => Promise<void>;
  readonly signal: AbortSignal;
  readonly tell: (notice: string, onceAs?: string) => Promise<void> | void;
  readonly log?: ((line: string) => void) | undefined;
}

export type DispatchAnswerEnd =
  | { readonly kind: "stored" }
  | { readonly kind: "refused"; readonly error: DispatchServiceError };

export async function sendDispatchAnswer({
  delivery,
  result,
  post,
  signal,
  tell,
  log,
}: DispatchAnswerSend): Promise<DispatchAnswerEnd> {
  let wait = FIRST_WAIT_MS;
  let signInLostAt: number | undefined;
  let waitTold = false;
  const answer = `${delivery.resource} ${delivery.id}`;
  const tellWaiting = async (reason: string): Promise<void> => {
    const notice = waitingAnswerNotice(delivery, result, reason);
    if (notice === undefined) return;
    try {
      await tell(notice, `answer-waits:${answer}:${delivery.attempt}`);
    } catch (error) {
      waitTold = false;
      log?.(`the session was not told that the answer to ${answer} waits: ${messageFor(error)}`);
    }
  };
  for (;;) {
    try {
      await post();
      return { kind: "stored" };
    } catch (error) {
      const refused = error instanceof DispatchServiceError && refusedForGood(error);
      if (refused || error instanceof DispatchWriteLandedError) {
        const notice = lostAnswerNotice(delivery, result, error);
        if (notice !== undefined) await tell(notice);
        return refused ? { kind: "refused", error } : { kind: "stored" };
      }
      signal.throwIfAborted();
      log?.(
        `Dispatch has not confirmed the answer to ${answer}; it is sent again: ${messageFor(error)}`
      );
      if (signInNotAccepted(error)) {
        signInLostAt ??= Date.now();
        if (!waitTold && Date.now() - signInLostAt >= SIGN_IN_NOTICE_MS) {
          waitTold = true;
          void tellWaiting(messageFor(error));
        }
      }
    }
    await delay(wait, undefined, { signal });
    wait = Math.min(wait * 2, LONGEST_WAIT_MS);
  }
}
