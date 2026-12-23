// packages/envoy-client/src/__tests__/registration-retry.test.ts
//
// The retry a session owes after a registration failed (`../registration-retry.ts`), whichever
// path sent it: a registration that reached no listener is retried soon and again until one is
// accepted, one that may have reached it waits for the heartbeat's one extra call, a retry stays
// owed until a registration is sent, each outcome counts only for the registration and the
// session it covers, and an accepted registration or the session's stop drops what is owed.

import { afterEach, beforeEach, describe, expect, mock, spyOn, test } from "bun:test";
import {
  type RegistrationOutcome,
  type RegistrationRetry,
  registrationRetry,
} from "../registration-retry";
import { EnvoyApiError, EnvoyUnreachedError } from "../transport";

/** The session a row registers, by its own agent subject, and the one a host moves it to. */
const A = "notifications.agent.ses_a";
const B = "notifications.agent.ses_b";

/** What a registration whose listener's name did not resolve throws. */
const unreached = () =>
  new EnvoyUnreachedError(
    "POST http://listener/v1/interests/subscribe got no answer: getaddrinfo ENOTFOUND"
  );
/** What a registration the listener may have had in hand throws: no answer before the deadline. */
const timedOut = () =>
  new Error("POST http://listener/v1/interests/subscribe got no answer: TimeoutError");
const unavailable = () =>
  new EnvoyApiError({
    method: "POST",
    url: "http://listener/v1/interests/subscribe",
    status: 503,
    responseBody: JSON.stringify({ error: "listener overloaded" }),
  });

interface Scheduled {
  readonly delayMs: number;
  readonly run: () => void;
  dropped: boolean;
  ran: boolean;
}

/**
 * A tracker on a timer the row runs by hand, which records each wait, whether it was dropped and
 * whether it ran, beside how many retries the tracker ran and the timers still waiting. A dropped
 * timer can still be run, as one a host cannot cancel still fires. Each retry's tick sends a
 * registration of session A, whose outcome the row reports through `ticked`, then ends, unless
 * `sends` answers false. `stillOwed` is what the last tick was handed to read before it sends.
 */
function trackerOnHand(sends: () => boolean = () => true): {
  readonly retry: RegistrationRetry;
  readonly scheduled: Scheduled[];
  readonly live: () => Scheduled[];
  readonly runs: () => number;
  readonly ticked: () => RegistrationOutcome | undefined;
  readonly stillOwed: () => boolean | undefined;
} {
  const scheduled: Scheduled[] = [];
  let runs = 0;
  let ticked: RegistrationOutcome | undefined;
  let stillOwed: (() => boolean) | undefined;
  const retry = registrationRetry({
    run: (owed) => {
      runs += 1;
      stillOwed = owed;
      ticked = sends() ? retry.sending(A) : undefined;
      return undefined;
    },
    schedule: (run, delayMs) => {
      const entry: Scheduled = {
        delayMs,
        run: () => {
          entry.ran = true;
          run();
        },
        dropped: false,
        ran: false,
      };
      scheduled.push(entry);
      return () => {
        entry.dropped = true;
      };
    },
  });
  return {
    retry,
    scheduled,
    live: () => scheduled.filter((each) => !each.dropped && !each.ran),
    runs: () => runs,
    ticked: () => ticked,
    stillOwed: () => stillOwed?.(),
  };
}

describe("registrationRetry", () => {
  // Every draw is the high end of its range, so each wait below is its range's top.
  beforeEach(() => {
    spyOn(Math, "random").mockReturnValue(1);
  });
  afterEach(() => {
    mock.restore();
  });

  test("a registration that reached no listener is retried within 1 s, and each retry refused so waits up to twice as long, to 15 s, one retry at a time", () => {
    const { retry, live, runs, ticked } = trackerOnHand();
    retry.sending(A).refused(unreached());
    // A second one while the first retry waits starts no second retry.
    retry.sending(A).refused(unreached());

    const waits: number[] = [];
    for (let each = 0; each < 6; each += 1) {
      expect(live()).toHaveLength(1);
      const [owed] = live();
      waits.push(owed?.delayMs ?? 0);
      // The retry runs, and its registration is sent and reaches no listener either.
      owed?.run();
      ticked()?.refused(unreached());
    }
    expect(waits).toEqual([1_000, 2_000, 4_000, 8_000, 15_000, 15_000]);
    expect(runs()).toBe(6);
  });

  test("a retry whose tick ends having sent no registration stays owed, and comes again on the same wait", () => {
    let sends = false;
    const { retry, live, runs, ticked } = trackerOnHand(() => sends);
    retry.sending(A).refused(unreached());

    // The host's tick found its own registration work still under way, or failed before it
    // registered: it sent nothing.
    live()[0]?.run();
    expect(retry.owed()).toEqual({ kind: "unreached", delayMs: 1_000 });
    live()[0]?.run();
    expect(live().map(({ delayMs }) => delayMs)).toEqual([1_000]);
    expect(runs()).toBe(2);

    // A tick that sends its registration spends it, and the next retry waits twice as long.
    sends = true;
    live()[0]?.run();
    expect(live()).toEqual([]);
    expect(retry.owed()).toBeUndefined();
    ticked()?.refused(unreached());
    expect(live().map(({ delayMs }) => delayMs)).toEqual([2_000]);
  });

  test("a retry whose tick is still under way stays owed until the tick sends a registration or ends", async () => {
    let ending: (() => void) | undefined;
    const scheduled: Scheduled[] = [];
    const retry = registrationRetry({
      run: () => {
        const tick = Promise.withResolvers<void>();
        ending = tick.resolve;
        return tick.promise;
      },
      schedule: (run, delayMs) => {
        const entry: Scheduled = { delayMs, run, dropped: false, ran: false };
        scheduled.push(entry);
        return () => {
          entry.dropped = true;
        };
      },
    });
    retry.sending(A).refused(unreached());
    scheduled[0]?.run();
    // While the tick runs, nothing more is scheduled, and the retry is still owed.
    expect(scheduled).toHaveLength(1);
    expect(retry.owed()).toEqual({ kind: "unreached", delayMs: 1_000 });
    ending?.();
    await Promise.resolve();
    // The tick ended having sent nothing: the retry comes again.
    expect(scheduled.map(({ delayMs }) => delayMs)).toEqual([1_000, 1_000]);

    // This time the tick sends its registration before it ends: nothing comes again.
    scheduled[1]?.run();
    retry.sending(A);
    ending?.();
    await Promise.resolve();
    expect(scheduled).toHaveLength(2);
    expect(retry.owed()).toBeUndefined();
  });

  test("a registration sent by any path spends the short retry owed, and its own outcome decides the next", () => {
    const { retry, scheduled, live, runs } = trackerOnHand();
    retry.sending(A).refused(unreached());

    const other = retry.sending(A);
    expect(scheduled[0]?.dropped).toBe(true);
    expect(retry.owed()).toBeUndefined();
    // A timer its host could not cancel runs nothing.
    scheduled[0]?.run();
    expect(runs()).toBe(0);

    // No retry ran, so the next waits as long as the one it spent.
    other.refused(unreached());
    expect(live().map(({ delayMs }) => delayMs)).toEqual([1_000]);
  });

  test("a retry's tick reads before it sends whether the retry is still owed, which another registration that took its place ends", () => {
    const { retry, live, stillOwed } = trackerOnHand(() => false);
    retry.sending(A).refused(unreached());
    live()[0]?.run();
    // Its own registration is not sent yet: the retry is still owed.
    expect(stillOwed()).toBe(true);

    // A pass ahead of it sends one, which meets a listener under load: the extra call takes its
    // place, and the retry's tick, queued behind that pass, sends nothing.
    retry.sending(A).refused(unavailable());
    expect(stillOwed()).toBe(false);
    expect(retry.owed()).toEqual({ kind: "extra", delayMs: 40_000 });

    // Nor once one was accepted.
    const accepted = trackerOnHand(() => false);
    accepted.retry.sending(A).refused(unreached());
    accepted.live()[0]?.run();
    accepted.retry.sending(A).accepted();
    expect(accepted.stillOwed()).toBe(false);
  });

  test("an accepted registration drops the retry owed, and the next one waits from 1 s again", () => {
    const { retry, live, runs, ticked } = trackerOnHand();
    retry.sending(A).refused(unreached());
    live()[0]?.run();
    ticked()?.refused(unreached());
    const [owed] = live();
    expect(owed?.delayMs).toBe(2_000);

    retry.sending(A).accepted();
    expect(owed?.dropped).toBe(true);
    expect(retry.owed()).toBeUndefined();
    owed?.run();
    expect(runs()).toBe(1);

    retry.sending(A).refused(unreached());
    expect(live().map(({ delayMs }) => delayMs)).toEqual([1_000]);
  });

  test("of two registrations of one session under way at once, the later one sent decides, whichever ends first", () => {
    // The later one is accepted: the earlier one's failure, before or after it, owes nothing.
    for (const order of ["earlier ends first", "later ends first"] as const) {
      const { retry, live } = trackerOnHand();
      const earlier = retry.sending(A);
      const later = retry.sending(A);
      if (order === "earlier ends first") {
        earlier.refused(unreached());
        later.accepted();
      } else {
        later.accepted();
        expect(earlier.superseded()).toBe(true);
        earlier.refused(unreached());
      }
      expect({ order, owed: retry.owed(), live: live().length }).toEqual({
        order,
        owed: undefined,
        live: 0,
      });
    }

    // The later one reached no listener: the earlier one's acceptance, before or after it, does
    // not drop the retry the later one owes, since it carried less.
    for (const order of ["earlier ends first", "later ends first"] as const) {
      const { retry } = trackerOnHand();
      const earlier = retry.sending(A);
      const later = retry.sending(A);
      if (order === "earlier ends first") {
        earlier.accepted();
        later.refused(unreached());
      } else {
        later.refused(unreached());
        earlier.accepted();
      }
      expect({ order, owed: retry.owed() }).toEqual({
        order,
        owed: { kind: "unreached", delayMs: 1_000 },
      });
    }
  });

  test("a registration of a session the host has left counts for nothing, whichever ends first", () => {
    // A's registration is still under way when the host moves to B, whose registration reaches
    // no listener: A's acceptance drops none of B's retry, and A's failure owes none.
    for (const order of ["a ends first", "b ends first"] as const) {
      for (const aEnds of ["accepted", "refused"] as const) {
        const { retry } = trackerOnHand();
        const ofA = retry.sending(A);
        const ofB = retry.sending(B);
        const endA = () => (aEnds === "accepted" ? ofA.accepted() : ofA.refused(unreached()));
        if (order === "a ends first") {
          endA();
          ofB.refused(unreached());
        } else {
          ofB.refused(unreached());
          endA();
        }
        expect(ofA.superseded()).toBe(true);
        expect(ofB.superseded()).toBe(false);
        expect({ order, aEnds, owed: retry.owed() }).toEqual({
          order,
          aEnds,
          owed: { kind: "unreached", delayMs: 1_000 },
        });
      }
    }

    // A retry owed for A goes when the host registers B: the next outcome is B's.
    const { retry, scheduled } = trackerOnHand();
    retry.sending(A).refused(unavailable());
    retry.heartbeatFailed(true);
    retry.sending(B);
    expect(scheduled[0]?.dropped).toBe(true);
    expect(retry.owed()).toBeUndefined();
  });

  test("an extra call owed outlasts a registration another path sends that fails as one that may have reached the listener, and its own registration spends it", () => {
    const { retry, scheduled, live, runs, ticked } = trackerOnHand();
    retry.sending(A).refused(timedOut());
    retry.heartbeatFailed(true);

    // A tool's registration times out, then one answers 503, while the call waits.
    retry.sending(A).refused(timedOut());
    retry.sending(A).refused(unavailable());
    expect(scheduled[0]?.dropped).toBe(false);
    expect(retry.owed()).toEqual({ kind: "extra", delayMs: 40_000 });

    // The call runs and sends its registration, which meets the same listener: nothing more.
    live()[0]?.run();
    expect(runs()).toBe(1);
    ticked()?.refused(timedOut());
    expect(retry.owed()).toBeUndefined();
    expect(live()).toEqual([]);

    // One that reached no listener owes the short retry in its place.
    retry.heartbeatFailed(true);
    retry.sending(A).refused(unreached());
    expect(retry.owed()).toEqual({ kind: "unreached", delayMs: 1_000 });
  });

  test("a registration another path has accepted drops an extra call owed for a heartbeat that failed at its registration, and not one owed for a later step", () => {
    const atRegistration = trackerOnHand();
    atRegistration.retry.sending(A).refused(timedOut());
    atRegistration.retry.heartbeatFailed(true);
    atRegistration.retry.sending(A).accepted();
    expect(atRegistration.scheduled[0]?.dropped).toBe(true);
    expect(atRegistration.retry.owed()).toBeUndefined();

    const atStep = trackerOnHand();
    // The tick's registration was accepted, and a step after it, such as its read of the
    // session's interests, failed: no registration redoes that step.
    atStep.retry.sending(A).accepted();
    atStep.retry.heartbeatFailed(false);
    atStep.retry.sending(A).accepted();
    expect(atStep.retry.owed()).toEqual({ kind: "extra", delayMs: 40_000 });
    atStep.live()[0]?.run();
    expect(atStep.runs()).toBe(1);
    expect(atStep.retry.owed()).toBeUndefined();
  });

  test("a failed heartbeat owes one extra call 20 to 40 s out, unless a retry is owed already", () => {
    const { retry, live, runs, ticked } = trackerOnHand();

    retry.heartbeatFailed(true);
    retry.heartbeatFailed(true);
    expect(live().map(({ delayMs }) => delayMs)).toEqual([40_000]);
    live()[0]?.run();
    expect(runs()).toBe(1);
    // The call was made: a listener that answers it no better is owed nothing more.
    ticked()?.refused(timedOut());
    expect(retry.owed()).toBeUndefined();

    // The heartbeat's own registration reached no listener: its short retry stands.
    retry.sending(A).refused(unreached());
    retry.heartbeatFailed(true);
    expect(live().map(({ delayMs }) => delayMs)).toEqual([1_000]);
    expect(retry.owed()).toEqual({ kind: "unreached", delayMs: 1_000 });
  });

  test("a failure that may have reached the listener puts the extra call in place of a short retry, and owes nothing on its own", () => {
    const { retry, scheduled, live, runs, ticked } = trackerOnHand();

    // Nothing owed: the heartbeat decides whether its failure buys the extra call.
    retry.sending(A).refused(timedOut());
    retry.sending(A).refused(unavailable());
    expect(scheduled).toEqual([]);

    // A registration sent before the short retry was owed answers 503: a listener under load is
    // not met again within a second.
    const earlier = retry.sending(A);
    retry.sending(A).refused(unreached());
    earlier.refused(unavailable());
    expect(scheduled[0]?.dropped).toBe(true);
    expect(live().map(({ delayMs }) => delayMs)).toEqual([40_000]);
    scheduled[0]?.run();
    expect(runs()).toBe(0);

    // So is the short retry's own registration that met such a listener.
    retry.sending(A).accepted();
    retry.sending(A).refused(unreached());
    live()[0]?.run();
    ticked()?.refused(unavailable());
    expect(retry.owed()).toEqual({ kind: "extra", delayMs: 40_000 });

    // One reaching no listener after it is retried soon again, on the backoff it had reached.
    live()[0]?.run();
    ticked()?.refused(unreached());
    expect(retry.owed()).toEqual({ kind: "unreached", delayMs: 2_000 });
  });

  test("the words of a failure's line say the retry owed, else what the host says", () => {
    const { retry } = trackerOnHand();
    expect(retry.retryingText("the next heartbeat retries")).toBe("the next heartbeat retries");
    retry.sending(A).refused(unreached());
    expect(retry.retryingText("the next heartbeat retries")).toBe(
      "retrying within 15 s until a registration is accepted"
    );
    retry.sending(A).accepted();
    retry.sending(A).refused(timedOut());
    retry.heartbeatFailed(true);
    expect(retry.retryingText("retrying at the next heartbeat")).toBe(
      "retrying once in 40 s, then every heartbeat"
    );
  });

  test("the session's stop drops what is owed, and nothing is owed after it", () => {
    const { retry, scheduled, runs } = trackerOnHand();
    retry.sending(A).refused(unreached());

    retry.stop();
    expect(scheduled[0]?.dropped).toBe(true);
    expect(retry.owed()).toBeUndefined();
    retry.sending(A).refused(unreached());
    retry.sending(A).refused(unavailable());
    retry.heartbeatFailed(true);
    expect(scheduled).toHaveLength(1);
    scheduled[0]?.run();
    expect(runs()).toBe(0);
  });
});
