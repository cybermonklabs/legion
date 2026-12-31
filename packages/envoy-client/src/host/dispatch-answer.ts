import { setTimeout as delay } from "node:timers/promises";
import type { DeliveryReplyArgs, DispatchDelivery } from "../delivery";
import {
  DISPATCH_WRITE_RETRY,
  type DispatchClientOptions,
  DispatchNoRouteError,
  DispatchServiceError,
  DispatchWriteLandedError,
  DispatchWriteUnsettledError,
  isNoRoute,
  refusedForGood,
  signInNotAccepted,
  writeOutcomeUnknown,
} from "../dispatch-http";
import { messageFor } from "../errors";
import { type AnswerWaitCause, unstoredAnswerNotice, waitingAnswerNotice } from "../lost-answer";
import { deliveryTarget } from "./frame-identity";
import { type HandledIdentity, isSameMessage } from "./identity";
import type { ConfirmedOutcome, Debt, DispatchAnswer, OwedPayload, RecordView } from "./records";

const FIRST_WAIT_MS = 1_000;
const LONGEST_WAIT_MS = 60_000;
const WAIT_NOTICE_MS = 10 * 60_000;
const ONE_REQUEST: DispatchClientOptions = {
  retryNoRoute: false,
  writeRetry: {
    ...DISPATCH_WRITE_RETRY,
    pausesMs: [],
    inFlightWithinMs: DISPATCH_WRITE_RETRY.silenceMs,
    runWithinMs: 0,
  },
};

export type AnswerDebt = Extract<Debt, { readonly kind: "answer" }>;
export type OwedAnswer = OwedPayload & { readonly debt: AnswerDebt };
export type AnswerKind = "answered-side-question" | "answered-command";

export const isAnswerOwed = (owed: OwedPayload): owed is OwedAnswer => owed.debt.kind === "answer";

export const owedAnswer = (
  { owed }: RecordView,
  identity: HandledIdentity
): OwedAnswer | undefined =>
  owed.filter(isAnswerOwed).find(({ identity: held }) => isSameMessage(held, identity));

export const dispatchAnswer = (
  sessionId: string,
  delivery: DispatchDelivery,
  confirmedAt: number
): DispatchAnswer => ({
  kind: "dispatch-answer",
  resource: delivery.resource,
  id: delivery.id,
  attempt: delivery.attempt,
  target: deliveryTarget(sessionId, delivery),
  mode: delivery.mode,
  confirmedAt,
});

export function answerEnd(
  kind: AnswerKind,
  { body, command_outcome: told, error }: DeliveryReplyArgs,
  answer: DispatchAnswer | { readonly refused: string }
): ConfirmedOutcome {
  if (error !== undefined) return { kind: "failed", shown: false, reason: error };
  if ("refused" in answer) return { kind: "failed", shown: false, reason: answer.refused };
  if (kind === "answered-side-question") return { kind, shown: true, answer };
  const commandOutcome = told === "ran" ? "completed" : told === undefined ? "not-known" : "failed";
  return { kind, shown: false, answer: { ...answer, body, commandOutcome } };
}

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
  readonly mayBeStored?: boolean | undefined;
  readonly isStopEnd?: boolean | undefined;
  readonly now?: (() => number) | undefined;
  readonly pause?: ((ms: number, signal: AbortSignal) => Promise<unknown>) | undefined;
}

export type DispatchAnswerEnd =
  | { readonly kind: "stored" }
  | { readonly kind: "refused"; readonly error: DispatchServiceError };

function waitCause(error: unknown): AnswerWaitCause | undefined {
  if (isNoRoute(error) || error instanceof DispatchNoRouteError) return { kind: "older-build" };
  return signInNotAccepted(error) ? { kind: "sign-in", error: messageFor(error) } : undefined;
}

export async function sendDispatchAnswer({
  delivery,
  result,
  post,
  signal,
  tell,
  log,
  mayBeStored,
  isStopEnd,
  now = Date.now,
  pause = (ms, signal) => delay(ms, undefined, { signal }),
}: DispatchAnswerSend): Promise<DispatchAnswerEnd> {
  let wait = FIRST_WAIT_MS;
  let waitingSince: number | undefined;
  let waitTold = false;
  let unsettled: unknown =
    mayBeStored === true
      ? new DispatchWriteUnsettledError(new Error("an earlier process sent it"), 1, result.key)
      : undefined;
  const { target } = delivery.replyFields;
  const answer = `${delivery.resource} ${delivery.id}`;
  const attempt = `${target === undefined ? answer : `${answer}:${target}`}:${delivery.attempt}`;
  const tellWaiting = async (cause: AnswerWaitCause): Promise<void> => {
    const text = waitingAnswerNotice(delivery, result, cause, isStopEnd);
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
      await post(ONE_REQUEST);
      return { kind: "stored" };
    } catch (error) {
      const refused = error instanceof DispatchServiceError && refusedForGood(error);
      if (refused || error instanceof DispatchWriteLandedError) {
        const reason = refused ? (unsettled ?? error) : error;
        const text = unstoredAnswerNotice(delivery, result, reason, isStopEnd);
        if (text !== undefined) {
          await tell({ id: `answer-lost:${attempt}`, text, beforeRecord: true });
        }
        return refused ? { kind: "refused", error } : { kind: "stored" };
      }
      signal.throwIfAborted();
      if (writeOutcomeUnknown(error)) unsettled ??= error;
      log?.(
        `Dispatch has not confirmed the answer to ${answer}; it is sent again: ${messageFor(error)}`
      );
      const cause = waitCause(error);
      if (cause !== undefined) {
        waitingSince ??= now();
        if (!waitTold && now() - waitingSince >= WAIT_NOTICE_MS) {
          waitTold = true;
          void tellWaiting(cause);
        }
      }
    }
    await pause(wait, signal);
    wait = Math.min(wait * 2, LONGEST_WAIT_MS);
  }
}
