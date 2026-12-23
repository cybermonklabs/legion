// packages/envoy-client/src/__tests__/registration-retry.test.ts
//
// The retry a session owes after a registration failed (`../registration-retry.ts`), whichever
// path sent it: a registration that reached no listener is retried soon and again until one is
// accepted, one that may have reached it waits for the heartbeat's one extra call, a retry stays
// owed until a registration is sent, and an accepted registration or the session's stop drops
// what is owed.

import { afterEach, beforeEach, describe, expect, mock, spyOn, test } from "bun:test";
import { type RegistrationRetry, registrationRetry } from "../registration-retry";
import { EnvoyApiError, EnvoyUnreachedError } from "../transport";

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

/** A tracker on a timer the row runs by hand, which records each wait, whether it was dropped and
 *  whether it ran, beside how many retries the tracker ran and the timers still waiting. A dropped
 *  timer can still be run, as one a host cannot cancel still fires. Each retry's tick sends its
 *  registration, then ends, unless `sends` answers false. */
function trackerOnHand(sends: () => boolean = () => true): {
  readonly retry: RegistrationRetry;
  readonly scheduled: Scheduled[];
  readonly live: () => Scheduled[];
  readonly runs: () => number;
} {
  const scheduled: Scheduled[] = [];
  let runs = 0;
  const retry = registrationRetry({
    run: () => {
      runs += 1;
      if (sends()) retry.sending();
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
    const { retry, live, runs } = trackerOnHand();
    retry.refused(unreached());
    // A second one while the first retry waits starts no second retry.
    retry.refused(unreached());

    const waits: number[] = [];
    for (let each = 0; each < 6; each += 1) {
      expect(live()).toHaveLength(1);
      const [owed] = live();
      waits.push(owed?.delayMs ?? 0);
      // The retry runs, and its registration is sent and reaches no listener either.
      owed?.run();
      retry.refused(unreached());
    }
    expect(waits).toEqual([1_000, 2_000, 4_000, 8_000, 15_000, 15_000]);
    expect(runs()).toBe(6);
  });

  test("a retry whose tick ends having sent no registration stays owed, and comes again on the same wait", () => {
    let sends = false;
    const { retry, live, runs } = trackerOnHand(() => sends);
    retry.refused(unreached());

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
    retry.refused(unreached());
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
    retry.refused(unreached());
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
    retry.sending();
    ending?.();
    await Promise.resolve();
    expect(scheduled).toHaveLength(2);
    expect(retry.owed()).toBeUndefined();
  });

  test("a registration sent by any path spends the retry owed, and its own outcome decides the next", () => {
    const { retry, scheduled, live, runs } = trackerOnHand();
    retry.refused(unreached());

    retry.sending();
    expect(scheduled[0]?.dropped).toBe(true);
    expect(retry.owed()).toBeUndefined();
    // A timer its host could not cancel runs nothing.
    scheduled[0]?.run();
    expect(runs()).toBe(0);

    // No retry ran, so the next waits as long as the one it spent.
    retry.refused(unreached());
    expect(live().map(({ delayMs }) => delayMs)).toEqual([1_000]);
  });

  test("an accepted registration drops the retry owed, and the next one waits from 1 s again", () => {
    const { retry, live, runs } = trackerOnHand();
    retry.refused(unreached());
    live()[0]?.run();
    retry.sending();
    retry.refused(unreached());
    const [owed] = live();
    expect(owed?.delayMs).toBe(2_000);

    retry.accepted();
    expect(owed?.dropped).toBe(true);
    expect(retry.owed()).toBeUndefined();
    owed?.run();
    expect(runs()).toBe(1);

    retry.refused(unreached());
    expect(live().map(({ delayMs }) => delayMs)).toEqual([1_000]);
  });

  test("an extra call owed outlasts a registration another path sends that fails as one that may have reached the listener, and its own registration spends it", () => {
    const { retry, scheduled, live, runs } = trackerOnHand();
    retry.heartbeatFailed();

    // A tool's registration times out, then one answers 503, while the call waits.
    retry.sending();
    retry.refused(timedOut());
    retry.sending();
    retry.refused(unavailable());
    expect(scheduled[0]?.dropped).toBe(false);
    expect(retry.owed()).toEqual({ kind: "extra", delayMs: 40_000 });

    // The call runs and sends its registration, which meets the same listener: nothing more.
    live()[0]?.run();
    expect(runs()).toBe(1);
    retry.refused(timedOut());
    expect(retry.owed()).toBeUndefined();
    expect(live()).toEqual([]);

    // One that reached no listener owes the short retry in its place.
    retry.heartbeatFailed();
    retry.sending();
    retry.refused(unreached());
    expect(retry.owed()).toEqual({ kind: "unreached", delayMs: 1_000 });
  });

  test("a registration another path has accepted drops an extra call owed for a registration that failed, and not one owed for a later step of the heartbeat", () => {
    const failedRegistration = trackerOnHand();
    // The tick's registration timed out.
    failedRegistration.retry.refused(timedOut());
    failedRegistration.retry.heartbeatFailed();
    failedRegistration.retry.sending();
    failedRegistration.retry.accepted();
    expect(failedRegistration.scheduled[0]?.dropped).toBe(true);
    expect(failedRegistration.retry.owed()).toBeUndefined();

    const failedStep = trackerOnHand();
    // The tick's registration was accepted, and a step after it, such as its read of the
    // session's interests, failed: no registration redoes that step.
    failedStep.retry.accepted();
    failedStep.retry.heartbeatFailed();
    failedStep.retry.sending();
    failedStep.retry.accepted();
    expect(failedStep.retry.owed()).toEqual({ kind: "extra", delayMs: 40_000 });
    failedStep.live()[0]?.run();
    expect(failedStep.runs()).toBe(1);
    expect(failedStep.retry.owed()).toBeUndefined();
  });

  test("a failed heartbeat owes one extra call 20 to 40 s out, unless a retry is owed already", () => {
    const { retry, live, runs } = trackerOnHand();

    retry.heartbeatFailed();
    retry.heartbeatFailed();
    expect(live().map(({ delayMs }) => delayMs)).toEqual([40_000]);
    live()[0]?.run();
    expect(runs()).toBe(1);
    // The call was made: a listener that answers it no better is owed nothing more.
    retry.sending();
    retry.refused(timedOut());
    expect(retry.owed()).toBeUndefined();

    // The heartbeat's own registration reached no listener: its short retry stands.
    retry.refused(unreached());
    retry.heartbeatFailed();
    expect(live().map(({ delayMs }) => delayMs)).toEqual([1_000]);
    expect(retry.owed()).toEqual({ kind: "unreached", delayMs: 1_000 });
  });

  test("a failure that may have reached the listener puts the extra call in place of a short retry, and owes nothing on its own", () => {
    const { retry, scheduled, live, runs } = trackerOnHand();

    // Nothing owed: the heartbeat decides whether its failure buys the extra call.
    retry.refused(timedOut());
    retry.refused(unavailable());
    expect(scheduled).toEqual([]);

    // A registration sent before the short retry was owed answers 503: a listener under load is
    // not met again within a second.
    retry.refused(unreached());
    retry.refused(unavailable());
    expect(scheduled[0]?.dropped).toBe(true);
    expect(live().map(({ delayMs }) => delayMs)).toEqual([40_000]);
    scheduled[0]?.run();
    expect(runs()).toBe(0);

    // So is the short retry's own registration that met such a listener.
    retry.accepted();
    retry.refused(unreached());
    live()[0]?.run();
    retry.sending();
    retry.refused(unavailable());
    expect(retry.owed()).toEqual({ kind: "extra", delayMs: 40_000 });

    // One reaching no listener after it is retried soon again, on the backoff it had reached.
    live()[0]?.run();
    retry.sending();
    retry.refused(unreached());
    expect(retry.owed()).toEqual({ kind: "unreached", delayMs: 2_000 });
  });

  test("the session's stop drops what is owed, and nothing is owed after it", () => {
    const { retry, scheduled, runs } = trackerOnHand();
    retry.refused(unreached());

    retry.stop();
    expect(scheduled[0]?.dropped).toBe(true);
    expect(retry.owed()).toBeUndefined();
    retry.refused(unreached());
    retry.refused(unavailable());
    retry.heartbeatFailed();
    expect(scheduled).toHaveLength(1);
    scheduled[0]?.run();
    expect(runs()).toBe(0);
  });
});
