import { type CatchupTailAnswer, decodeCatchup } from "@legion/contracts/envoy-native";
import { until } from "@legion/test-fixtures/wait";
import type { CatchupService } from "./catchup-service";
import type { NativeSessionUser } from "./cluster";
import type { DrivenClock } from "./driven-clock";

/** A context whose tail checks catch-up answers unavailable until a row lets it answer again. */
export interface RefusedTails {
  /** Waits until a tail check of the context was answered unavailable. */
  refused(): Promise<void>;
  /** Lets catch-up answer again, moves `clock` past the retry interval the last unavailable
   *  answer named, waits until the next tail check is answered otherwise, and returns how many
   *  were answered unavailable before it. */
  release(clock: DrivenClock): Promise<number>;
}

/**
 * Has `service` answer `user`'s tail checks unavailable, through an input of the service's own: a
 * chain of the session that its chain read refuses (a predecessor linked under another successor),
 * as for a role service whose chain cannot be read. The service answers each such check itself,
 * and `release` gives the session its empty chain again.
 */
export async function refuseTails(
  service: CatchupService,
  user: NativeSessionUser
): Promise<RefusedTails> {
  const before = service.requestsOf("tail", user).length;
  const answers = (): CatchupTailAnswer[] =>
    service
      .requestsOf("tail", user)
      .slice(before)
      .flatMap((tail) =>
        tail.answer === undefined ? [] : [decodeCatchup("CatchupTailAnswer", tail.answer)]
      );
  const unavailable = (answer: CatchupTailAnswer) =>
    "refusal" in answer && answer.refusal.code === "unavailable";
  await service.chains.set(user.sid, [
    {
      Successor: `${user.sid}-elsewhere`,
      Predecessor: `${user.sid}-before`,
      EffectiveEnd: new Date(0).toISOString(),
      State: "live",
    },
  ]);
  return {
    async refused() {
      await until("a tail check answered unavailable", () => answers().some(unavailable));
    },
    async release(clock) {
      const refusals = answers().filter(unavailable);
      const last = refusals.at(-1);
      const retry =
        last !== undefined && "refusal" in last ? (last.refusal.retry_after_ms ?? 0) : 0;
      await service.chains.set(user.sid, []);
      await until("the tail check's retry armed", () =>
        clock.pending().some((timer) => timer.ms === retry)
      );
      clock.advance(retry);
      await until("a tail check answered otherwise than unavailable", () =>
        answers().some((answer) => !unavailable(answer))
      );
      return refusals.length;
    },
  };
}
