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

export interface AnswerNotice {
  /** The same for each notice of its kind about one attempt, also after a restart. */
  readonly id: string;
  readonly text: string;
  /** Whether the answer's record follows, so that `tell` must end only once a kill cannot lose the notice. */
  readonly beforeRecord: boolean;
}

interface DispatchAnswerSend {
  readonly delivery: DispatchDelivery;
  readonly result: DeliveryReplyArgs;
  readonly post: () => Promise<void>;
  readonly signal: AbortSignal;
  readonly tell: (notice: AnswerNotice) => Promise<void> | void;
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
  const attempt = `${answer}:${delivery.attempt}`;
  const tellWaiting = async (reason: string): Promise<void> => {
    const text = waitingAnswerNotice(delivery, result, reason);
    if (text === undefined) return;
    try {
      await tell({ id: `answer-waits:${attempt}`, text, beforeRecord: false });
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
        const text = lostAnswerNotice(delivery, result, error);
        if (text !== undefined) {
          await tell({ id: `answer-lost:${attempt}`, text, beforeRecord: true });
        }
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
