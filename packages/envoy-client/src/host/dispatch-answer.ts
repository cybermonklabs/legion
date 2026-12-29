import { setTimeout as delay } from "node:timers/promises";
import type { DeliveryReplyArgs, DispatchDelivery } from "../delivery";
import {
  DISPATCH_WRITE_RETRY,
  type DispatchClientOptions,
  DispatchServiceError,
  DispatchUnreachableError,
  DispatchWriteLandedError,
  DispatchWriteOperation,
  DispatchWriteUnsettledError,
  refusedForGood,
  signInNotAccepted,
  writeOutcomeUnknown,
} from "../dispatch-http";
import { messageFor } from "../errors";
import { unstoredAnswerNotice, waitingAnswerNotice } from "../lost-answer";

const FIRST_WAIT_MS = 1_000;
const LONGEST_WAIT_MS = 60_000;
const SIGN_IN_NOTICE_MS = 10 * 60_000;
const ONE_REQUEST: DispatchClientOptions = {
  retryNoRoute: false,
  writeRetry: {
    ...DISPATCH_WRITE_RETRY,
    pausesMs: [],
    inFlightWithinMs: DISPATCH_WRITE_RETRY.silenceMs,
    runWithinMs: 0,
  },
};

export interface AnswerNotice {
  readonly id: string;
  readonly text: string;
  readonly beforeRecord: boolean;
}

interface DispatchAnswerSend {
  readonly delivery: DispatchDelivery;
  readonly result: DeliveryReplyArgs;
  readonly post: (client: DispatchClientOptions) => Promise<void>;
  readonly signal: AbortSignal;
  readonly tell: (notice: AnswerNotice) => Promise<void> | void;
  readonly log?: ((line: string) => void) | undefined;
}

export type DispatchAnswerEnd =
  | { readonly kind: "stored" }
  | { readonly kind: "unknown"; readonly error: DispatchWriteUnsettledError }
  | { readonly kind: "refused"; readonly error: DispatchServiceError };

function mayHaveStored(error: unknown): error is Error {
  return (
    writeOutcomeUnknown(error) ||
    (error instanceof DispatchUnreachableError && !error.reachedNothing)
  );
}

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
  let unsettled: DispatchWriteUnsettledError | undefined;
  const request = { ...ONE_REQUEST, signal, deliveryReplyWrite: new DispatchWriteOperation() };
  const { target } = delivery.replyFields;
  const answer = `${delivery.resource} ${delivery.id}`;
  const attempt = `${target === undefined ? answer : `${answer}:${target}`}:${delivery.attempt}`;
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
      await post(request);
      return { kind: "stored" };
    } catch (error) {
      if (error instanceof DispatchWriteUnsettledError && error.terminalReply) {
        const text = unstoredAnswerNotice(delivery, result, error);
        if (text !== undefined)
          await tell({ id: `answer-lost:${attempt}`, text, beforeRecord: true });
        return { kind: "unknown", error };
      }
      const refused = error instanceof DispatchServiceError && refusedForGood(error);
      if (refused || error instanceof DispatchWriteLandedError) {
        const text = unstoredAnswerNotice(delivery, result, refused ? (unsettled ?? error) : error);
        if (text !== undefined) {
          await tell({ id: `answer-lost:${attempt}`, text, beforeRecord: true });
        }
        return refused ? { kind: "refused", error } : { kind: "stored" };
      }
      signal.throwIfAborted();
      if (mayHaveStored(error)) unsettled ??= new DispatchWriteUnsettledError(error, 1, undefined);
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
