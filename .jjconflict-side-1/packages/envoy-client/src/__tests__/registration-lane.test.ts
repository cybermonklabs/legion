import { afterEach, beforeEach, describe, expect, jest, mock, spyOn, test } from "bun:test";
import { turn } from "@legion/test-fixtures/fake-clock";
import { projectRefusal } from "../../test/subscribe-answer";
import { inboundUnavailable } from "../inbound-outage";
import {
  type OwnRegistration,
  type RegistrationLane,
  type RegistrationSend,
  RegistrationSessionChangedError,
  registrationLane,
} from "../registration-lane";
import {
  NoRelaySubjectError,
  RegistrationStoppingError,
  registerWithRelay,
} from "../relay-registration";
import { createEnvoyClient, EnvoyApiError, EnvoyUnreachedError } from "../transport";

const A = "ses_a";
const B = "ses_b";
const SLOW = "notifications.team.slow";

const unreached = () =>
  new EnvoyUnreachedError(
    "POST http://listener/v1/interests/subscribe got no answer: getaddrinfo ENOTFOUND"
  );
const answered = (status: number, body: unknown) =>
  new EnvoyApiError({
    method: "POST",
    url: "http://listener/v1/interests/subscribe",
    status,
    responseBody: JSON.stringify(body),
  });
const unavailable = () => answered(503, { error: "listener overloaded" });
const timedOut = () =>
  createEnvoyClient({
    baseUrl: "http://listener",
    retry: false,
    fetch: (async () => {
      throw new DOMException("The operation timed out.", "TimeoutError");
    }) as unknown as typeof fetch,
  })
    .getInterest(A)
    .then(
      () => new Error("the read was answered"),
      (error: Error) => error
    );

interface Answer {
  readonly by: string;
  readonly session: string;
  readonly dropped: readonly string[];
}

interface Call {
  readonly by: string;
  readonly session: string;
  readonly atMs: number;
  counted?: boolean;
  readonly accept: (dropped?: readonly string[]) => Promise<void>;
  readonly refuse: (error: Error) => Promise<void>;
}

interface Watched<T> {
  value?: T;
  error?: unknown;
  readonly settled: () => boolean;
}

function watch<T>(pending: Promise<T>): Watched<T> {
  let done = false;
  const watched: Watched<T> = { settled: () => done };
  pending.then(
    (value) => {
      done = true;
      watched.value = value;
    },
    (error: unknown) => {
      done = true;
      watched.error = error;
    }
  );
  return watched;
}

async function flush(): Promise<void> {
  for (let each = 0; each < 6; each += 1) await turn();
}

async function advance(ms: number): Promise<void> {
  jest.advanceTimersByTime(ms);
  await flush();
}

function chainOfWrites() {
  let chain: Promise<unknown> = Promise.resolve();
  return {
    serialize: <T>(write: () => Promise<T>): Promise<T> => {
      const result = chain.then(write);
      chain = result.catch(() => undefined);
      return result;
    },
  };
}

function laneOnHand(
  options: {
    readonly relay?: boolean;
    readonly serialize?: <T>(send: () => Promise<T>) => Promise<T>;
  } = {}
) {
  let current = A;
  let now = 0;
  const calls: Call[] = [];
  const scheduled: { readonly delayMs: number; dropped: boolean; ran: boolean }[] = [];
  const dropped: string[] = [];
  let extraTicks = 0;
  const call = (
    by: string,
    sent: { readonly counts: () => boolean },
    inside?: () => void
  ): Promise<Answer> => {
    const answer = Promise.withResolvers<Answer>();
    const session = current;
    const entry: Call = {
      by,
      session,
      atMs: now,
      accept: async (dropped = []) => {
        inside?.();
        entry.counted = sent.counts();
        answer.resolve({ by, session, dropped });
        await flush();
      },
      refuse: async (error) => {
        entry.counted = sent.counts();
        answer.reject(error);
        await flush();
      },
    };
    calls.push(entry);
    return answer.promise;
  };
  const relayed = (by: string, sent: RegistrationSend): Promise<Answer> =>
    registerWithRelay({
      relay: {
        setFollowed: () => undefined,
        unfollow: () => undefined,
        registration: () => ({ consumer: true, epoch: "epoch-1" }) as const,
      },
      ownAgentSubject: `notifications.agent.${current}`,
      followed: () => (dropped.includes(SLOW) ? [] : [SLOW]),
      outage: inboundUnavailable(() => undefined),
      counts: sent.counts,
      send: () => call(by, sent),
      answered: () => undefined,
      drop: (topics) => {
        dropped.push(...topics);
      },
      log: () => undefined,
      stopping: () => sent.fenced?.() === true,
    });
  const lane: RegistrationLane<Answer> = registrationLane<Answer>({
    session: () => current,
    register: (sent) => (options.relay === true ? relayed("state", sent) : call("state", sent)),
    ...(options.serialize === undefined ? {} : { serialize: options.serialize }),
    schedule: (run, delayMs) => {
      const entry = { delayMs, dropped: false, ran: false };
      scheduled.push(entry);
      const timer = setTimeout(() => {
        entry.ran = true;
        run();
      }, delayMs);
      return () => {
        entry.dropped = true;
        clearTimeout(timer);
      };
    },
    extraTick: () => {
      extraTicks += 1;
    },
  });
  const own = (by: string, extra: Partial<OwnRegistration<Answer>> = {}, inside?: () => void) =>
    watch(lane.register({ send: (sent) => call(by, sent, inside), ...extra }));
  return {
    lane,
    calls,
    own,
    relayedOwn: (by: string) => watch(lane.register({ send: (sent) => relayed(by, sent) })),
    dropped,
    state: () => watch(lane.register()),
    switchTo: (id: string) => {
      current = id;
    },
    live: () => scheduled.filter((each) => !each.dropped && !each.ran),
    scheduled,
    extraTicks: () => extraTicks,
    advance: async (ms: number) => {
      now += ms;
      await advance(ms);
    },
  };
}

describe("registrationLane", () => {
  beforeEach(() => {
    jest.useFakeTimers();
    spyOn(Math, "random").mockReturnValue(1);
  });
  afterEach(() => {
    jest.useRealTimers();
    mock.restore();
  });

  describe("round 1", () => {
    test("a /clear's DELETE of the old id waits for its registration in flight, and the new id's registration goes after it and is retried within 1 s once it reaches no listener", async () => {
      const lane = laneOnHand();
      lane.state();
      lane.switchTo(B);
      let removed = 0;
      const removal = watch(
        lane.lane.deregister(A, async () => {
          removed += 1;
        })
      );
      lane.state();
      await flush();
      expect(removed).toBe(0);
      expect(lane.calls.map(({ session }) => session)).toEqual([A]);

      await lane.calls[0]?.accept();
      expect(removed).toBe(1);
      expect(removal.settled()).toBe(true);
      expect(lane.calls.map(({ session }) => session)).toEqual([A, B]);

      await lane.calls[1]?.refuse(unreached());
      expect(lane.live().map(({ delayMs }) => delayMs)).toEqual([1_000]);
      await lane.advance(1_000);
      expect(lane.calls.map(({ by, session }) => `${by}@${session}`)).toEqual([
        "state@ses_a",
        "state@ses_b",
        "state@ses_b",
      ]);
    });

    test("a switch's registration is sent once the registration in flight ends, and the outcome of the session the host left counts for nothing", async () => {
      const lane = laneOnHand();
      lane.own("tool");
      lane.switchTo(B);
      const pass = lane.own("pass");
      await flush();
      expect(lane.calls).toHaveLength(1);

      await lane.calls[0]?.refuse(unreached());
      expect(lane.calls[0]?.counted).toBe(false);
      expect(lane.scheduled).toEqual([]);
      expect(lane.calls.map(({ by, session }) => `${by}@${session}`)).toEqual([
        "tool@ses_a",
        "pass@ses_b",
      ]);

      await lane.calls[1]?.accept();
      expect(pass.value).toEqual({ by: "pass", session: B, dropped: [] });
      expect(lane.scheduled).toEqual([]);
    });

    test("a pass's own registration that reaches no listener owes a short retry that the pass's settle does not drop, and the retry is one registration", async () => {
      const lane = laneOnHand();
      lane.own("pass");
      await lane.calls[0]?.refuse(unreached());
      lane.lane.heartbeatBegan()();
      expect(lane.live().map(({ delayMs }) => delayMs)).toEqual([1_000]);

      await lane.advance(1_000);
      expect(lane.calls.map(({ by }) => by)).toEqual(["pass", "state"]);
      expect(lane.extraTicks()).toBe(0);
    });

    test("a short retry that comes while another registration is in flight sends nothing of its own and reads that registration's outcome as its own", async () => {
      const lane = laneOnHand();
      lane.state();
      await lane.calls[0]?.refuse(unreached());
      lane.own("pass");
      await flush();
      await lane.advance(1_000);
      expect(lane.calls.map(({ by }) => by)).toEqual(["state", "pass"]);

      await lane.calls[1]?.refuse(unreached());
      expect(lane.live().map(({ delayMs }) => delayMs)).toEqual([2_000]);
      await lane.advance(2_000);
      expect(lane.calls.map(({ by }) => by)).toEqual(["state", "pass", "state"]);
      await lane.calls[2]?.accept();
      expect(lane.live()).toEqual([]);
    });
  });

  describe("round 2", () => {
    test("two sessions' registrations are sent one after the other, and when the left session's is accepted and the new one's reaches no listener, the new one is retried", async () => {
      const lane = laneOnHand();
      const tool = lane.own("tool");
      lane.switchTo(B);
      lane.own("pass");
      await flush();
      expect(lane.calls).toHaveLength(1);

      await lane.calls[0]?.accept();
      expect(tool.error).toBeInstanceOf(RegistrationSessionChangedError);
      expect(lane.calls[0]?.counted).toBe(false);
      await lane.calls[1]?.refuse(unreached());
      expect(lane.calls[1]?.counted).toBe(true);
      await lane.advance(1_000);
      expect(lane.calls.map(({ by, session }) => `${by}@${session}`)).toEqual([
        "tool@ses_a",
        "pass@ses_b",
        "state@ses_b",
      ]);
    });

    test("two sessions' registrations are sent one after the other, and when the left session's reaches no listener and the new one's is accepted, nothing is owed", async () => {
      const lane = laneOnHand();
      lane.own("tool");
      lane.switchTo(B);
      lane.own("pass");
      await flush();
      expect(lane.calls).toHaveLength(1);

      await lane.calls[0]?.refuse(unreached());
      await lane.calls[1]?.accept();
      expect(lane.scheduled).toEqual([]);
      await lane.advance(40_000);
      expect(lane.calls).toHaveLength(2);
    });

    test("a short retry that comes while a pass's registration is in flight takes that registration's 503 as its own, owes the extra tick, and sends nothing more until it", async () => {
      const lane = laneOnHand();
      lane.state();
      await lane.calls[0]?.refuse(unreached());
      lane.own("pass");
      await flush();
      await lane.advance(1_000);
      await lane.calls[1]?.refuse(unavailable());

      expect(lane.live().map(({ delayMs }) => delayMs)).toEqual([40_000]);
      await lane.advance(39_999);
      expect(lane.calls).toHaveLength(2);
      expect(lane.extraTicks()).toBe(0);
      await lane.advance(1);
      expect(lane.extraTicks()).toBe(1);
    });
  });

  describe("round 3", () => {
    test("A1: a registration of the left session that its edge refused a topic of and sent again holds the new session's registration until the resend ends, and the new session's retry stays owed", async () => {
      const lane = laneOnHand();
      const tool = lane.relayedOwn("tool");
      await flush();
      lane.switchTo(B);
      lane.own("pass");
      await lane.calls[0]?.refuse(answered(403, projectRefusal([SLOW], "topic_not_in_project")));
      expect(lane.calls.map(({ by }) => by)).toEqual(["tool", "tool"]);
      expect(lane.dropped).toEqual([SLOW]);

      await lane.calls[1]?.accept();
      expect(tool.error).toBeInstanceOf(RegistrationSessionChangedError);
      expect(lane.calls.at(-1)).toMatchObject({ by: "pass", session: B });
      await lane.calls[2]?.refuse(unreached());
      expect(lane.live().map(({ delayMs }) => delayMs)).toEqual([1_000]);
      await lane.advance(1_000);
      expect(lane.calls.at(-1)).toMatchObject({ by: "state", session: B });
    });

    test("A2: registrations made together are sent one at a time in order, so an older one's acceptance never drops a newer one's retry", async () => {
      const lane = laneOnHand();
      lane.state();
      lane.own("tool");
      lane.own("subscribe");
      await flush();
      expect(lane.calls).toHaveLength(1);

      await lane.calls[0]?.refuse(unreached());
      await lane.calls[1]?.accept();
      expect(lane.live()).toEqual([]);
      await lane.calls[2]?.refuse(unreached());
      expect(lane.live().map(({ delayMs }) => delayMs)).toEqual([1_000]);
      await lane.advance(1_000);
      expect(lane.calls.map(({ by }) => by)).toEqual(["state", "tool", "subscribe", "state"]);
    });

    test("A3: a retry's registration whose edge refused a topic, sent again and answered 503, owes the extra tick", async () => {
      const lane = laneOnHand({ relay: true });
      lane.state();
      await lane.calls[0]?.refuse(unreached());
      await lane.advance(1_000);
      await lane.calls[1]?.refuse(answered(403, projectRefusal([SLOW], "topic_not_in_project")));
      expect(lane.calls.map(({ by }) => by)).toEqual(["state", "state", "state"]);
      await lane.calls[2]?.refuse(unavailable());
      expect(lane.live().map(({ delayMs }) => delayMs)).toEqual([40_000]);
      await lane.advance(40_000);
      expect(lane.extraTicks()).toBe(1);
      expect(lane.calls).toHaveLength(3);
    });

    test("A4 and the extra tick: an interval tick's failure owes one extra tick 20 to 40 s later, a tick whose own registration reached nothing keeps the short retry that registration owes, another path's timeout or 5xx owes nothing, another path's acceptance keeps it, and a settled tick drops it", async () => {
      const failed = laneOnHand();
      failed.lane.heartbeatFailed();
      failed.lane.heartbeatFailed();
      expect(failed.live().map(({ delayMs }) => delayMs)).toEqual([40_000]);
      failed.own("tool");
      await failed.calls[0]?.accept();
      await failed.advance(40_000);
      expect(failed.extraTicks()).toBe(1);
      await failed.advance(40_000);
      expect(failed.extraTicks()).toBe(1);

      const elsewhere = laneOnHand();
      elsewhere.own("tool");
      await elsewhere.calls[0]?.refuse(await timedOut());
      elsewhere.own("subscribe");
      await elsewhere.calls[1]?.refuse(unavailable());
      expect(elsewhere.scheduled).toEqual([]);

      const reachedNothing = laneOnHand();
      reachedNothing.own("pass");
      await reachedNothing.calls[0]?.refuse(unreached());
      reachedNothing.lane.heartbeatFailed(true);
      expect(reachedNothing.live().map(({ delayMs }) => delayMs)).toEqual([1_000]);

      const settled = laneOnHand();
      settled.lane.heartbeatFailed();
      settled.lane.heartbeatBegan()();
      expect(settled.live()).toEqual([]);
      await settled.advance(40_000);
      expect(settled.extraTicks()).toBe(0);
    });

    test("A5: a start's registration made while a retry's is in flight waits for it, so one registration is in flight at a time", async () => {
      const lane = laneOnHand();
      lane.state();
      await lane.calls[0]?.refuse(unreached());
      await lane.advance(1_000);
      expect(lane.calls).toHaveLength(2);
      const start = lane.own("start");
      await flush();
      expect(lane.calls).toHaveLength(2);

      await lane.calls[1]?.refuse(unavailable());
      expect(lane.calls.map(({ by }) => by)).toEqual(["state", "state", "start"]);
      await lane.calls[2]?.accept();
      expect(start.value).toEqual({ by: "start", session: A, dropped: [] });
    });

    test("B1: a retry asks for one registration, so it registers though no heartbeat has started and the pass that owed it has ended", async () => {
      const lane = laneOnHand();
      let open = true;
      const fence = () => {
        if (!open) throw new Error("the pass was abandoned at its deadline");
      };
      lane.own("start", { fence });
      await flush();
      open = false;
      await lane.calls[0]?.refuse(unreached());
      expect(lane.live().map(({ delayMs }) => delayMs)).toEqual([1_000]);
      await lane.advance(1_000);
      expect(lane.calls.map(({ by }) => by)).toEqual(["start", "state"]);
      expect(lane.extraTicks()).toBe(0);
    });

    test("B2: a DELETE that reaches no listener owes nothing, and the retry owed sends a registration and no DELETE", async () => {
      const lane = laneOnHand();
      lane.state();
      await lane.calls[0]?.refuse(unreached());
      let removes = 0;
      const removal = watch(
        lane.lane.deregister(B, async () => {
          removes += 1;
          throw unreached();
        })
      );
      await flush();
      expect(removal.error).toBeInstanceOf(EnvoyUnreachedError);
      expect(lane.live().map(({ delayMs }) => delayMs)).toEqual([1_000]);
      await lane.advance(1_000);
      await lane.calls[1]?.refuse(unreached());
      await lane.advance(2_000);
      expect(removes).toBe(1);
      expect(lane.calls.map(({ by }) => by)).toEqual(["state", "state", "state"]);
    });

    test("C: the start ends at the first acceptance of the current session after it began, never at one from before the host went A to B and back", async () => {
      const lane = laneOnHand();
      const began = lane.lane.sent();
      expect(lane.lane.acceptedAfter(began)).toBe(false);
      lane.state();
      await lane.calls[0]?.accept();
      expect(lane.lane.acceptedAfter(began)).toBe(true);

      lane.switchTo(B);
      lane.state();
      await lane.calls[1]?.refuse(unavailable());
      lane.switchTo(A);
      expect(lane.lane.acceptedAfter(began)).toBe(false);
      lane.state();
      await lane.calls[2]?.refuse(unavailable());
      expect(lane.lane.acceptedAfter(began)).toBe(false);
      lane.state();
      await lane.calls[3]?.accept();
      expect(lane.lane.acceptedAfter(began)).toBe(true);

      const left = laneOnHand();
      const leftBegan = left.lane.sent();
      left.state();
      await left.calls[0]?.accept();
      left.switchTo(B);
      await left.lane.deregister(A, async () => undefined);
      left.switchTo(A);
      expect(left.lane.acceptedAfter(leftBegan)).toBe(false);
    });
  });

  describe("settlements", () => {
    test("a short retry chain doubles from 1 s to 15 s, and a retry that ends in a timeout or a 5xx owes the extra tick, which ends the chain", async () => {
      const lane = laneOnHand();
      lane.state();
      await lane.calls[0]?.refuse(unreached());
      const waits: number[] = [];
      for (let each = 0; each < 5; each += 1) {
        const [owed] = lane.live();
        waits.push(owed?.delayMs ?? 0);
        await lane.advance(owed?.delayMs ?? 0);
        await lane.calls.at(-1)?.refuse(unreached());
      }
      expect(waits).toEqual([1_000, 2_000, 4_000, 8_000, 15_000]);

      await lane.advance(15_000);
      await lane.calls.at(-1)?.refuse(await timedOut());
      expect(lane.live().map(({ delayMs }) => delayMs)).toEqual([40_000]);
      await lane.advance(40_000);
      expect(lane.extraTicks()).toBe(1);

      lane.state();
      await lane.calls.at(-1)?.refuse(unreached());
      expect(lane.live().map(({ delayMs }) => delayMs)).toEqual([1_000]);
    });

    test("only a short retry that ends in a timeout or a 5xx owes the extra tick; one that ends in a 4xx, a stop, no relay subject or a failure before its call owes nothing", async () => {
      const endings: readonly [string, () => Error | Promise<Error>, boolean][] = [
        ["timeout", timedOut, true],
        ["503", unavailable, true],
        [
          "403",
          () => answered(403, { error: "token not admitted", reason: "token_not_admitted" }),
          false,
        ],
        ["stop", () => new RegistrationStoppingError(), false],
        ["no relay", () => new NoRelaySubjectError("no relay subject"), false],
        ["before the call", () => new Error("flushing NATS timed out"), false],
      ];
      for (const [name, ending, owesTick] of endings) {
        const lane = laneOnHand();
        lane.state();
        await lane.calls[0]?.refuse(unreached());
        await lane.advance(1_000);
        await lane.calls[1]?.refuse(await ending());
        expect({ name, owed: lane.live().map(({ delayMs }) => delayMs) }).toEqual({
          name,
          owed: owesTick ? [40_000] : [],
        });
      }
    });

    test.each([
      ["the new session's first registration owes no extra tick for its 503", unavailable, []],
      ["the new session's backoff starts at its first step", unreached, [1_000]],
    ] as const)(
      "a short retry owed for the session the host left owes nothing when it comes, so %s",
      async (_then, ending, owed) => {
        const lane = laneOnHand();
        lane.state();
        await lane.calls[0]?.refuse(unreached());
        lane.own("tool");
        await flush();
        lane.switchTo(B);
        lane.own("pass");
        await lane.advance(1_000);
        await lane.calls[1]?.accept();
        expect(lane.calls.at(-1)).toMatchObject({ by: "pass", session: B });
        await lane.calls[2]?.refuse(ending());
        expect(lane.live().map(({ delayMs }) => delayMs)).toEqual([...owed]);
      }
    );

    test("a request dropped because the host changed session is told the session changed, and the state-only request carried with the left session's registration goes on the new session's", async () => {
      const lane = laneOnHand();
      const rider = lane.state();
      const tool = lane.own("tool");
      lane.switchTo(B);
      await lane.calls[0]?.accept();
      expect(tool.error).toBeInstanceOf(RegistrationSessionChangedError);
      expect(lane.calls.map(({ by, session }) => `${by}@${session}`)).toEqual([
        "state@ses_a",
        "state@ses_b",
      ]);
      await lane.calls[1]?.accept();
      expect(rider.value?.session).toBe(B);
    });

    test("a DELETE sent after the registration in flight ends never lets a pending registration of that session follow it", async () => {
      const lane = laneOnHand();
      lane.own("pass");
      const pending = lane.own("tool");
      lane.switchTo(B);
      let removed = 0;
      void lane.lane.deregister(A, async () => {
        removed += 1;
      });
      await flush();
      expect(pending.error).toBeInstanceOf(RegistrationSessionChangedError);

      await lane.calls[0]?.accept();
      expect(removed).toBe(1);
      expect(lane.calls.map(({ session }) => session)).toEqual([A]);
    });

    test("a DELETE whose registration in flight outlasts the settle bound is sent at the bound, and the late answer and every pending registration of that session come after it unsent", async () => {
      const lane = laneOnHand();
      lane.own("pass");
      const pending = lane.own("tool");
      lane.switchTo(B);
      let removed = 0;
      void lane.lane.deregister(
        A,
        async () => {
          removed += 1;
        },
        5_000
      );
      await lane.advance(4_999);
      expect(removed).toBe(0);
      await lane.advance(1);
      expect(removed).toBe(1);
      await lane.calls[0]?.accept();
      expect(pending.error).toBeInstanceOf(RegistrationSessionChangedError);
      expect(lane.calls.map(({ session }) => session)).toEqual([A]);
    });

    test("a registration of a session asked for before its DELETE is never sent, though the host comes back to that session", async () => {
      const lane = laneOnHand();
      lane.own("pass");
      const pending = lane.own("tool");
      lane.switchTo(B);
      let removed = 0;
      void lane.lane.deregister(A, async () => {
        removed += 1;
      });
      lane.switchTo(A);
      await lane.calls[0]?.accept();
      expect(removed).toBe(1);
      expect(pending.error).toBeInstanceOf(RegistrationSessionChangedError);
      expect(lane.calls.map(({ by }) => by)).toEqual(["pass"]);
    });

    test("a registration of a session whose DELETE is in flight waits for that DELETE to end", async () => {
      const lane = laneOnHand();
      lane.switchTo(B);
      const deleting = Promise.withResolvers<void>();
      void lane.lane.deregister(A, () => deleting.promise);
      lane.switchTo(A);
      lane.state();
      await flush();
      expect(lane.calls).toEqual([]);
      deleting.resolve();
      await flush();
      expect(lane.calls.map(({ session }) => session)).toEqual([A]);
    });

    test("a state-only request joined to a tool's registration gets that registration's drops and outcome, and only state-only requests go through the session's own register function", async () => {
      const lane = laneOnHand();
      lane.state();
      const tool = lane.own("tool");
      const joined = lane.state();
      const alsoJoined = lane.state();
      await flush();
      expect(lane.calls).toHaveLength(1);

      await lane.calls[0]?.accept();
      expect(lane.calls.map(({ by }) => by)).toEqual(["state", "tool"]);
      await lane.calls[1]?.accept(["notifications.team.slow"]);
      expect(tool.value).toEqual({ by: "tool", session: A, dropped: ["notifications.team.slow"] });
      expect(joined.value).toBe(tool.value);
      expect(alsoJoined.value).toBe(tool.value);
      expect(lane.calls).toHaveLength(2);

      const onlyState = laneOnHand();
      onlyState.state();
      const second = onlyState.state();
      const third = onlyState.state();
      await onlyState.calls[0]?.accept();
      await onlyState.calls[1]?.accept();
      expect(onlyState.calls.map(({ by }) => by)).toEqual(["state", "state"]);
      expect(third.value).toBe(second.value);
    });

    test("a request whose fence ended is dropped at send time and its riders go on the next registration, while one whose fence ends in flight is answered and its outcome counts", async () => {
      const lane = laneOnHand();
      lane.state();
      let open = true;
      const fenceError = new Error("the pass's session is no longer the open one");
      const fence = () => {
        if (!open) throw fenceError;
      };
      const pass = lane.own("pass", { fence });
      const rider = lane.state();
      open = false;
      await lane.calls[0]?.accept();
      expect(pass.error).toBe(fenceError);
      expect(lane.calls.map(({ by }) => by)).toEqual(["state", "state"]);
      await lane.calls[1]?.accept();
      expect(rider.value?.by).toBe("state");

      open = true;
      const inFlight = lane.own("pass", { fence });
      await flush();
      open = false;
      await lane.calls[2]?.refuse(unreached());
      expect(inFlight.error).toBeInstanceOf(EnvoyUnreachedError);
      expect(lane.calls[2]?.counted).toBe(true);
      expect(lane.live().map(({ delayMs }) => delayMs)).toEqual([1_000]);
    });

    test("a state-only request waits for the registration in flight to end, and an own-input request for that one and each own-input request ahead of it", async () => {
      const lane = laneOnHand();
      lane.state();
      const state = lane.state();
      const first = lane.own("pass");
      const second = lane.own("tool");
      await flush();
      expect(lane.calls.map(({ by }) => by)).toEqual(["state"]);
      await lane.calls[0]?.refuse(unreached());
      expect(lane.calls.map(({ by }) => by)).toEqual(["state", "pass"]);
      await lane.calls[1]?.accept();
      expect(state.value).toBe(first.value);
      expect(lane.calls.map(({ by }) => by)).toEqual(["state", "pass", "tool"]);
      await lane.calls[2]?.refuse(unreached());
      expect(second.error).toBeInstanceOf(EnvoyUnreachedError);
      expect(lane.live().map(({ delayMs }) => delayMs)).toEqual([1_000]);
    });

    test("a registration that outlives a whole call budget, as a resend after a project refusal does, holds the lane, so the next is sent only once it has ended", async () => {
      const lane = laneOnHand();
      lane.relayedOwn("tool");
      const rider = lane.state();
      await lane.advance(60_000);
      await lane.calls[0]?.refuse(answered(403, projectRefusal([SLOW], "topic_not_in_project")));
      await lane.advance(60_000);
      expect(lane.calls.map(({ by }) => by)).toEqual(["tool", "tool"]);
      await lane.calls[1]?.accept();
      expect(lane.calls.map(({ by }) => by)).toEqual(["tool", "tool", "state"]);
      await lane.calls[2]?.accept();
      expect(rider.value?.by).toBe("state");
    });

    test("a session switch during a call that hangs registers the new session once that call ends", async () => {
      const lane = laneOnHand();
      lane.state();
      lane.switchTo(B);
      const pass = lane.own("pass");
      await lane.advance(60_000);
      expect(lane.calls.map(({ by }) => by)).toEqual(["state"]);
      await lane.calls[0]?.refuse(await timedOut());
      expect(lane.calls.map(({ by, session }) => `${by}@${session}`)).toEqual([
        "state@ses_a",
        "pass@ses_b",
      ]);
      await lane.calls[1]?.accept();
      expect(pass.value).toEqual({ by: "pass", session: B, dropped: [] });
    });

    test("with a chain of registry writes, a request waits for the steps ahead of the registration in flight and then for that registration", async () => {
      const chain = chainOfWrites();
      const lane = laneOnHand({ serialize: chain.serialize });
      const step = Promise.withResolvers<void>();
      void chain.serialize(() => step.promise);
      lane.state();
      const next = lane.own("tool");
      await flush();
      expect(lane.calls).toEqual([]);
      step.resolve();
      await flush();
      expect(lane.calls.map(({ by }) => by)).toEqual(["state"]);
      await lane.calls[0]?.accept();
      expect(lane.calls.map(({ by }) => by)).toEqual(["state", "tool"]);
      await lane.calls[1]?.accept();
      expect(next.value?.by).toBe("tool");
    });

    test("a request made from inside a registration's answer joins the next registration, so nothing deadlocks", async () => {
      const lane = laneOnHand();
      let inner: Watched<Answer> | undefined;
      const outer = lane.own("tool", {}, () => {
        inner = lane.state();
      });
      await flush();
      await lane.calls[0]?.accept();
      expect(outer.value).toEqual({ by: "tool", session: A, dropped: [] });
      expect(inner?.settled()).toBe(false);
      expect(lane.calls.map(({ by }) => by)).toEqual(["tool", "state"]);
      await lane.calls[1]?.accept();
      expect(inner?.value).toEqual({ by: "state", session: A, dropped: [] });
    });

    test("the stop drops every pending request with RegistrationStoppingError, drops what is owed, and its DELETE waits only for the registration in flight", async () => {
      const lane = laneOnHand();
      lane.state();
      await lane.calls[0]?.refuse(unreached());
      const inFlight = lane.own("pass");
      const pending = lane.own("tool");
      const rider = lane.state();
      await flush();
      lane.lane.stop();
      expect(lane.live()).toEqual([]);
      await flush();
      expect(pending.error).toBeInstanceOf(RegistrationStoppingError);
      expect(rider.error).toBeInstanceOf(RegistrationStoppingError);
      let removed = 0;
      void lane.lane.deregister(A, async () => {
        removed += 1;
      });
      await flush();
      expect(removed).toBe(0);

      await lane.calls[1]?.accept();
      expect(inFlight.value).toEqual({ by: "pass", session: A, dropped: [] });
      expect(removed).toBe(1);
      expect(lane.calls).toHaveLength(2);
      expect(await lane.lane.register().catch((error: unknown) => error)).toBeInstanceOf(
        RegistrationStoppingError
      );
      lane.lane.heartbeatFailed();
      expect(lane.live()).toEqual([]);
    });

    test("the words of a failure's line name the retry owed, else what the host says", async () => {
      const lane = laneOnHand();
      expect(lane.lane.retryingText("retrying at the next heartbeat")).toBe(
        "retrying at the next heartbeat"
      );
      lane.state();
      await lane.calls[0]?.refuse(unreached());
      expect(lane.lane.retryingText("retrying at the next heartbeat")).toBe(
        "the session registers again within 15 s until a registration is accepted"
      );
      lane.state();
      await lane.calls[1]?.accept();
      lane.lane.heartbeatFailed();
      expect(lane.lane.retryingText("retrying at the next heartbeat")).toBe(
        "retrying once in 40 s, then every heartbeat"
      );
    });
  });

  describe("the session's change, its DELETE and the extra tick", () => {
    test("a registration of a session that ends after the host went from it and back counts for nothing, so a start does not end on it", async () => {
      const lane = laneOnHand();
      const began = lane.lane.sent();
      lane.state();
      await flush();
      lane.switchTo(B);
      void lane.lane.deregister(A, async () => undefined);
      lane.switchTo(A);
      await lane.calls[0]?.accept();
      expect(lane.calls[0]?.counted).toBe(false);
      expect(lane.lane.acceptedAfter(began)).toBe(false);
    });

    test("a retry owed for a session whose timer fires while a chain step runs registers nothing once the host has moved to another session", async () => {
      const chain = chainOfWrites();
      const lane = laneOnHand({ serialize: chain.serialize });
      lane.state();
      await flush();
      await lane.calls[0]?.refuse(unreached());
      const step = Promise.withResolvers<void>();
      void chain.serialize(() => step.promise);
      await lane.advance(1_000);
      lane.switchTo(B);
      step.resolve();
      await flush();
      expect(lane.calls.map(({ by, session }) => `${by}@${session}`)).toEqual(["state@ses_a"]);
    });

    test("a heartbeat's settle drops the extra tick owed before it began, never one a short retry's 503 owed after", async () => {
      const lane = laneOnHand();
      const settleEarlierTick = lane.lane.heartbeatBegan();
      lane.state();
      await lane.calls[0]?.refuse(unreached());
      await lane.advance(1_000);
      await lane.calls[1]?.refuse(unavailable());
      settleEarlierTick();
      expect(lane.live().map(({ delayMs }) => delayMs)).toEqual([40_000]);
      lane.lane.heartbeatBegan()();
      expect(lane.live()).toEqual([]);
    });

    test("a DELETE fences its session's registration on the wire, so a resend after a project refusal is not sent after it", async () => {
      const lane = laneOnHand();
      const tool = lane.relayedOwn("tool");
      await flush();
      lane.switchTo(B);
      void lane.lane.deregister(A, async () => undefined);
      await lane.calls[0]?.refuse(answered(403, projectRefusal([SLOW], "topic_not_in_project")));
      expect(lane.calls.map(({ by, session }) => `${by}@${session}`)).toEqual(["tool@ses_a"]);
      expect(tool.error).toBeInstanceOf(RegistrationSessionChangedError);
    });

    test("a DELETE asked for inside a chain step neither waits for nor fences a registration queued behind that step, which goes for the session the step moved to", async () => {
      const chain = chainOfWrites();
      const lane = laneOnHand({ serialize: chain.serialize });
      const step = Promise.withResolvers<void>();
      let removed = false;
      void chain.serialize(async () => {
        await step.promise;
        await lane.lane.deregister(A, async () => {
          removed = true;
        });
        lane.switchTo(B);
      });
      const rider = lane.state();
      await flush();
      step.resolve();
      await flush();
      expect(removed).toBe(true);
      expect(lane.calls.map(({ by, session }) => `${by}@${session}`)).toEqual(["state@ses_b"]);
      await lane.calls[0]?.accept();
      expect(rider.value?.session).toBe(B);
    });

    test("a change of session keeps the extra tick an interval tick's failure owes", async () => {
      const lane = laneOnHand();
      lane.state();
      await lane.calls[0]?.accept();
      lane.lane.heartbeatFailed();
      lane.switchTo(B);
      lane.state();
      expect(lane.live().map(({ delayMs }) => delayMs)).toEqual([40_000]);
      await lane.advance(40_000);
      expect(lane.extraTicks()).toBe(1);
    });

    test("once an interval tick's failure owes the extra tick, a registration that reaches nothing owes and sends no short retry, and the extra tick still comes", async () => {
      const lane = laneOnHand();
      lane.lane.heartbeatFailed();
      lane.state();
      await lane.calls[0]?.refuse(unreached());
      expect(lane.live().map(({ delayMs }) => delayMs)).toEqual([40_000]);
      await lane.advance(39_999);
      expect(lane.calls).toHaveLength(1);
      await lane.advance(1);
      expect(lane.extraTicks()).toBe(1);
      expect(lane.calls).toHaveLength(1);
    });
  });

  describe("visits, removals and the extra tick's window", () => {
    test("a DELETE of the session the host is still on ends that visit at once: its queued registration is told the session changed, its acceptance is cleared, its registration in flight counts for nothing, and a state-only request goes on the next visit's registration", async () => {
      const lane = laneOnHand();
      const began = lane.lane.sent();
      lane.state();
      await lane.calls[0]?.accept();
      expect(lane.lane.acceptedAfter(began)).toBe(true);
      const pass = lane.own("pass");
      const queued = lane.own("tool");
      const rider = lane.state();
      await flush();
      let removed = false;
      void lane.lane.deregister(A, async () => {
        removed = true;
      });
      expect(lane.lane.acceptedAfter(began)).toBe(false);
      await flush();
      expect(queued.error).toBeInstanceOf(RegistrationSessionChangedError);

      lane.switchTo(B);
      await lane.calls[1]?.accept();
      expect(lane.calls[1]?.counted).toBe(false);
      expect(pass.error).toBeInstanceOf(RegistrationSessionChangedError);
      expect(removed).toBe(true);
      expect(lane.calls.map(({ by, session }) => `${by}@${session}`)).toEqual([
        "state@ses_a",
        "pass@ses_a",
        "state@ses_b",
      ]);
      await lane.calls[2]?.accept();
      expect(rider.value?.session).toBe(B);
    });

    test("a registration answered after the host went from its session and back is answered to its own caller as the left session's, so a pass cannot establish the session on it", async () => {
      const lane = laneOnHand();
      const pass = lane.own("pass");
      await flush();
      lane.switchTo(B);
      void lane.lane.deregister(A, async () => undefined);
      lane.switchTo(A);
      await lane.calls[0]?.accept();
      expect(pass.error).toBeInstanceOf(RegistrationSessionChangedError);
      expect(lane.calls[0]?.counted).toBe(false);
    });

    test("a registration of a session waits until every DELETE of it has ended, though a later DELETE ends first", async () => {
      const lane = laneOnHand();
      const first = Promise.withResolvers<void>();
      const second = Promise.withResolvers<void>();
      lane.switchTo(B);
      void lane.lane.deregister(A, () => first.promise);
      lane.switchTo(A);
      lane.state();
      lane.switchTo(B);
      void lane.lane.deregister(A, () => second.promise);
      lane.switchTo(A);
      lane.state();
      await flush();
      expect(lane.calls).toEqual([]);

      second.resolve();
      await flush();
      expect(lane.calls).toEqual([]);
      first.resolve();
      await flush();
      expect(lane.calls.map(({ session }) => session)).toEqual([A]);
    });

    test("a heartbeat that begins while a short retry is on the wire keeps the extra tick that retry's 503 owes once it ends", async () => {
      const lane = laneOnHand();
      lane.state();
      await lane.calls[0]?.refuse(unreached());
      await lane.advance(1_000);
      expect(lane.calls).toHaveLength(2);
      const settleTick = lane.lane.heartbeatBegan();
      await lane.calls[1]?.refuse(unavailable());
      settleTick();
      expect(lane.live().map(({ delayMs }) => delayMs)).toEqual([40_000]);
      await lane.advance(40_000);
      expect(lane.extraTicks()).toBe(1);
    });

    test("an interval tick's failure drops the short retry owed and owes the extra tick in its place, and nothing is sent before it", async () => {
      const lane = laneOnHand();
      lane.state();
      await lane.calls[0]?.refuse(unreached());
      expect(lane.live().map(({ delayMs }) => delayMs)).toEqual([1_000]);
      lane.lane.heartbeatFailed();
      expect(lane.live().map(({ delayMs }) => delayMs)).toEqual([40_000]);
      await lane.advance(39_999);
      expect(lane.calls).toHaveLength(1);
      await lane.advance(1);
      expect(lane.extraTicks()).toBe(1);
      expect(lane.calls).toHaveLength(1);
    });

    test("a tick whose own registration reached nothing keeps its short chain even after the short timer fired and its retry is on the wire", async () => {
      const lane = laneOnHand();
      lane.own("pass");
      await lane.calls[0]?.refuse(unreached());
      await lane.advance(1_000);
      expect(lane.calls).toHaveLength(2);
      lane.lane.heartbeatFailed(true);
      expect(lane.live()).toEqual([]);
      await lane.calls[1]?.refuse(unreached());
      expect(lane.live().map(({ delayMs }) => delayMs)).toEqual([2_000]);
      await lane.advance(2_000);
      await lane.calls[2]?.accept();
      expect(lane.live()).toEqual([]);
      expect(lane.extraTicks()).toBe(0);
    });

    test("a visit is the same while the host stays on its session, and a new one begins at each change of session and at each DELETE of the session the host is on", async () => {
      const lane = laneOnHand();
      const first = lane.lane.visit();
      expect(first.session).toBe(A);
      expect(lane.lane.visit()).toBe(first);
      lane.switchTo(B);
      const second = lane.lane.visit();
      expect(second.session).toBe(B);
      lane.switchTo(A);
      const third = lane.lane.visit();
      expect([third.session, third === first]).toEqual([A, false]);
      void lane.lane.deregister(B, async () => undefined);
      expect(lane.lane.visit()).toBe(third);
      void lane.lane.deregister(A, async () => undefined);
      const fourth = lane.lane.visit();
      expect([fourth.session, fourth === third]).toEqual([A, false]);
    });

    test.each(["retry", "own", "rider"] as const)(
      "a host wait rechecks lane demand after retry ownership ends, preserving an independent %s",
      async (demand) => {
        const release = Promise.withResolvers<void>();
        const sent: string[] = [];
        let waiting = false;
        const send = async (registration: RegistrationSend): Promise<string> => {
          if (!waiting) throw unreached();
          await release.promise;
          registration.check();
          sent.push(demand);
          return demand;
        };
        const lane = registrationLane<string>({
          session: () => A,
          register: send,
          schedule: (run, delayMs) => {
            const timer = setTimeout(run, delayMs);
            return () => clearTimeout(timer);
          },
          extraTick: () => undefined,
        });
        await lane.register().catch(() => undefined);
        waiting = true;
        const caller =
          demand === "retry"
            ? undefined
            : watch(demand === "own" ? lane.register({ send }) : lane.register());
        await advance(1_000);
        lane.heartbeatFailed();
        release.resolve();
        await flush();
        expect(sent).toEqual(demand === "retry" ? [] : [demand]);
        if (caller !== undefined) expect(caller.value).toBe(demand);
        lane.stop();
      }
    );

    test("a short retry queued behind a chain step sends nothing once an interval tick's failure owes the extra tick, while a tool's registration queued behind it still goes", async () => {
      const chain = chainOfWrites();
      const lane = laneOnHand({ serialize: chain.serialize });
      lane.state();
      await flush();
      await lane.calls[0]?.refuse(unreached());
      const step = Promise.withResolvers<void>();
      void chain.serialize(() => step.promise);
      await lane.advance(1_000);
      const tool = lane.own("tool");
      lane.lane.heartbeatFailed();
      step.resolve();
      await flush();
      expect(lane.calls.map(({ by }) => by)).toEqual(["state", "tool"]);
      await lane.calls[1]?.accept();
      expect(tool.value?.by).toBe("tool");
      expect(lane.live().map(({ delayMs }) => delayMs)).toEqual([40_000]);
      await lane.advance(40_000);
      expect(lane.extraTicks()).toBe(1);
      expect(lane.calls).toHaveLength(2);
    });
  });
});
