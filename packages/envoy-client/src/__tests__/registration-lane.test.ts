import { expect, test } from "bun:test";
import { turn } from "@legion/test-fixtures/fake-clock";
import {
  type OwnRegistration,
  RegistrationSessionChangedError,
  RegistrationStoppingError,
  registrationLane,
} from "../registration-lane";

interface Call {
  readonly by: string;
  readonly session: string;
  readonly counts: () => boolean;
  readonly answer: () => void;
  readonly refuse: (error: Error) => void;
}

async function settle(): Promise<void> {
  for (let each = 0; each < 6; each += 1) await turn();
}

function laneOnHand() {
  let current = "ses_a";
  let extraTicks = 0;
  const calls: Call[] = [];
  const waits: { readonly delayMs: number; readonly run: () => void; isDropped: boolean }[] = [];
  const call = (by: string, counts: () => boolean): Promise<string> => {
    const answer = Promise.withResolvers<string>();
    calls.push({
      by,
      session: current,
      counts,
      answer: () => answer.resolve(by),
      refuse: answer.reject,
    });
    return answer.promise;
  };
  const lane = registrationLane<string>({
    session: () => current,
    register: (sent) => call("state", sent.counts),
    schedule: (run, delayMs) => {
      const wait = { delayMs, run, isDropped: false };
      waits.push(wait);
      return () => {
        wait.isDropped = true;
      };
    },
    extraTick: () => {
      extraTicks += 1;
    },
  });
  return {
    lane,
    calls,
    waits,
    own: (by: string, extra: Partial<OwnRegistration<string>> = {}): Promise<unknown> =>
      lane
        .register({ send: (sent) => call(by, sent.counts), ...extra })
        .catch((error: unknown) => error),
    state: (): Promise<unknown> => lane.register().catch((error: unknown) => error),
    moveTo: (session: string) => {
      current = session;
    },
    extraTicks: () => extraTicks,
  };
}

test("registrations go out one at a time in their order, and a state-only one joins the next and gets its answer", async () => {
  const { calls, own, state } = laneOnHand();
  const first = own("first");
  const second = own("second");
  const joined = state();
  expect(calls.map(({ by }) => by)).toEqual(["first"]);
  calls[0]?.answer();
  await settle();
  expect(calls.map(({ by }) => by)).toEqual(["first", "second"]);
  calls[1]?.answer();
  expect(await Promise.all([first, second, joined])).toEqual(["first", "second", "second"]);
  expect(calls).toHaveLength(2);
});

test("a registration that fails is its caller's alone, and the next one still goes", async () => {
  const { calls, own } = laneOnHand();
  const first = own("first");
  const second = own("second");
  const failure = new Error("no answer");
  calls[0]?.refuse(failure);
  expect(await first).toBe(failure);
  await settle();
  calls[1]?.answer();
  expect(await second).toBe("second");
});

test("a change of session refuses what waits and what is on the wire, and carries a state-only request over", async () => {
  const { lane, calls, own, state, moveTo } = laneOnHand();
  const onWire = own("first");
  const waiting = own("second");
  const mark = lane.sent();
  moveTo("ses_b");
  const joined = state();
  expect(await waiting).toBeInstanceOf(RegistrationSessionChangedError);
  expect(calls[0]?.counts()).toBe(false);
  calls[0]?.answer();
  expect(await onWire).toBeInstanceOf(RegistrationSessionChangedError);
  expect(lane.acceptedAfter(mark - 1)).toBe(false);
  await settle();
  expect(calls.map(({ by, session }) => [by, session])).toEqual([
    ["first", "ses_a"],
    ["state", "ses_b"],
  ]);
  calls[1]?.answer();
  expect(await joined).toBe("state");
  expect(lane.acceptedAfter(mark)).toBe(true);
});

test("a registration whose fence has ended is not sent, and the one behind it goes", async () => {
  const { calls, own } = laneOnHand();
  const first = own("first");
  const ended = new Error("the follow was given up");
  const fenced = own("fenced", {
    fence: () => {
      throw ended;
    },
  });
  const third = own("third");
  calls[0]?.answer();
  await first;
  expect(await fenced).toBe(ended);
  await settle();
  expect(calls.map(({ by }) => by)).toEqual(["first", "third"]);
  calls[1]?.answer();
  expect(await third).toBe("third");
});

test("a visit ends when the host leaves its session, also where the host comes back", () => {
  const { lane, moveTo } = laneOnHand();
  const visit = lane.visit();
  expect(lane.visit()).toBe(visit);
  moveTo("ses_b");
  expect(lane.visit()).not.toBe(visit);
  moveTo("ses_a");
  expect(lane.visit()).not.toBe(visit);
});

test("a heartbeat that failed owes one extra tick, which a later heartbeat that lands takes back", () => {
  const { lane, waits, extraTicks } = laneOnHand();
  lane.heartbeatFailed();
  lane.heartbeatFailed();
  expect(waits).toHaveLength(1);
  expect(lane.retryingText("every heartbeat")).toContain("then every heartbeat");
  waits[0]?.run();
  expect(extraTicks()).toBe(1);
  expect(lane.retryingText("every heartbeat")).toBe("every heartbeat");

  const landsBefore = lane.heartbeatBegan();
  lane.heartbeatFailed();
  landsBefore();
  expect(waits[1]?.isDropped).toBe(false);
  lane.heartbeatBegan()();
  expect(waits[1]?.isDropped).toBe(true);
});

test("the wait for a session's registration on the wire ends with it, and there is none for another session", async () => {
  const { lane, calls, own } = laneOnHand();
  const first = own("first");
  let isOver = false;
  void lane.onWire("ses_a").then(() => {
    isOver = true;
  });
  await lane.onWire("ses_b");
  await settle();
  expect(isOver).toBe(false);
  calls[0]?.answer();
  await first;
  await settle();
  expect(isOver).toBe(true);
});

test("a stop refuses what waits and each later registration, and drops the extra tick", async () => {
  const { lane, calls, waits, own, state } = laneOnHand();
  void own("first");
  const waiting = own("second");
  const joined = state();
  lane.heartbeatFailed();
  lane.stop();
  for (const refused of [waiting, joined, own("third")]) {
    expect(await refused).toBeInstanceOf(RegistrationStoppingError);
  }
  expect(waits[0]?.isDropped).toBe(true);
  calls[0]?.answer();
  await settle();
  expect(calls).toHaveLength(1);
});
