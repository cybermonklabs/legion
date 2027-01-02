import type { DeliveryReplyArgs, DispatchDelivery } from "../delivery";
import { messageFor } from "../errors";
import {
  type AnswerDebt,
  type AnswerKind,
  type AnswerNotice,
  answerEnd,
  type DispatchAnswerEnd,
  dispatchAnswer,
  sendDispatchAnswer,
} from "./dispatch-answer";
import type { HandledIdentity } from "./identity";
import type { ConfirmedOutcome } from "./records";
import { refusedFor } from "./saved-card";
import type { SessionMailHarness, StopEnd } from "./session-mail-host";
import { COMMAND_NOT_RUN } from "./session-mail-words";

const AGAIN_MS = 5_000;
const STOP_ENDS: readonly StopEnd[] = ["not-run", "not-known"];

export const STOPPED = "a person stopped the session before the agent had this message";
export const NOT_RUN_NOW: DeliveryReplyArgs = { body: COMMAND_NOT_RUN, followUp: true };

export const answerKindOf = ({ mode }: DispatchDelivery): AnswerKind =>
  mode === "btw" ? "answered-side-question" : "answered-command";

export interface OwedAnswersSetup {
  readonly sessionId: string;
  readonly harness: Pick<SessionMailHarness, "post" | "stopWords">;
  readonly signal: AbortSignal;
  readonly now: () => number;
  readonly pause: (ms: number, signal: AbortSignal) => Promise<void>;
  readonly log: (line: string) => void;
  readonly tell: (notice: AnswerNotice) => Promise<void>;
}

export interface OwedAnswers {
  stoppedAs(end: StopEnd, person: DispatchDelivery): ConfirmedOutcome;
  pay(
    identity: HandledIdentity,
    delivery: DispatchDelivery,
    debt: AnswerDebt,
    kind: AnswerKind,
    wasSent: boolean
  ): Promise<ConfirmedOutcome>;
}

export function createOwedAnswers(setup: OwedAnswersSetup): OwedAnswers {
  const { sessionId, harness, signal, now, pause, log, tell } = setup;
  const stopEndOf = ({ error }: DeliveryReplyArgs): StopEnd | undefined =>
    STOP_ENDS.find((end) => harness.stopWords[end] === error);
  const stoppedAs = (end: StopEnd, person: DispatchDelivery): ConfirmedOutcome =>
    end === "not-run"
      ? { kind: "withdrawn", shown: false, reason: STOPPED }
      : {
          kind: "stop-not-known",
          shown: false,
          answer: dispatchAnswer(sessionId, person, now()),
        };
  const send = async (
    delivery: DispatchDelivery,
    result: DeliveryReplyArgs,
    wasSent: boolean
  ): Promise<DispatchAnswerEnd> => {
    let mayBeStored = wasSent;
    for (;;) {
      try {
        return await sendDispatchAnswer({
          delivery,
          result,
          mayBeStored,
          isStopEnd: stopEndOf(result) !== undefined,
          signal,
          log,
          now,
          pause,
          post: (client) => harness.post(delivery, result, client),
          tell,
        });
      } catch (error) {
        signal.throwIfAborted();
        log(
          `envoy: the answer to ${delivery.resource} ${delivery.id} is not settled: ${messageFor(error)}`
        );
        mayBeStored = true;
        await pause(AGAIN_MS, signal);
      }
    }
  };
  return {
    stoppedAs,
    async pay(identity, delivery, { key, reply }, kind, wasSent) {
      const end = await send(delivery, { ...reply, key }, wasSent);
      if (reply.error !== undefined && identity.person === undefined)
        return refusedFor(reply.error);
      const stopEnd = stopEndOf(reply);
      if (stopEnd !== undefined) return stoppedAs(stopEnd, delivery);
      return answerEnd(
        kind,
        reply,
        end.kind === "refused"
          ? { refused: messageFor(end.error) }
          : dispatchAnswer(sessionId, delivery, now())
      );
    },
  };
}
