import { afterEach, beforeEach, expect, jest, test } from "bun:test";
import { turn } from "@legion/test-fixtures/fake-clock";
import { DispatchNoRouteError, DispatchServiceError } from "../dispatch-http";
import { type HeldMessages, heldMessages, heldMessagesOfSessions } from "./held-messages";

beforeEach(() => {
  jest.useFakeTimers();
});

afterEach(() => {
  jest.useRealTimers();
});

const pass = async (ms: number, stepMs = 250): Promise<void> => {
  for (let passed = 0; passed < ms; passed += stepMs) {
    jest.advanceTimersByTime(Math.min(stepMs, ms - passed));
    await turn();
  }
  await turn();
};

function session(
  answer: (count: number) => Promise<void> = async () => undefined,
  open: (options: Parameters<typeof heldMessages>[0]) => HeldMessages = heldMessages
) {
  const startedAt = Date.now();
  const asked: { readonly at: number; readonly count: number; readonly reason: string }[] = [];
  const logs: string[] = [];
  const report = open({
    sessionID: "ses_held",
    dispatch: async () => ({
      async reportHeldMessages(session, count, reason) {
        expect(session).toBe("ses_held");
        asked.push({ at: Date.now() - startedAt, count, reason });
        await answer(count);
      },
    }),
    log: (message) => logs.push(message),
  });
  return {
    report,
    logs,
    counts: () => asked.map(({ count }) => count),
    times: () => asked.map(({ at }) => at),
    asked,
  };
}

test("a session reports the present value once at its start, with the reason, and then nothing while nothing waits", async () => {
  const { asked } = session();
  await turn();
  await pass(60_000, 1_000);
  expect(asked).toEqual([{ at: 0, count: 0, reason: "record_unsaved" }]);
});

test("a message that waits on the records is reported after 10 s, and 0 once nothing waits", async () => {
  const { counts, report, times } = session();
  await turn();
  const released = report.holds({});
  await pass(9_750);
  expect(counts()).toEqual([0]);
  await pass(250);
  expect(counts()).toEqual([0, 1]);
  expect(times()).toEqual([0, 10_000]);

  await pass(10_000);
  released();
  await turn();
  expect(counts()).toEqual([0, 1, 0]);
  expect(times()).toEqual([0, 10_000, 20_000]);
});

test("a wait shorter than 10 s is never reported", async () => {
  const { counts, report } = session();
  await turn();
  const released = report.holds({});
  await pass(9_000);
  released();
  await pass(60_000, 1_000);
  expect(counts()).toEqual([0]);
});

test("a change of the number goes out no sooner than 3 s after the report before it, with the newest number", async () => {
  const { counts, report, times } = session();
  await turn();
  report.holds({});
  await pass(10_000);
  report.holds({});
  await pass(500);
  const third = report.holds({});
  await pass(500);
  expect(counts()).toEqual([0, 1]);
  third();
  await pass(2_000);
  expect(counts()).toEqual([0, 1, 2]);
  expect(times()).toEqual([0, 10_000, 13_000]);
});

test("the oldest message's leave keeps the later ones shown, though they waited less than 10 s", async () => {
  const { counts, report } = session();
  await turn();
  const first = report.holds({});
  await pass(9_000);
  report.holds({});
  await pass(1_000);
  expect(counts()).toEqual([0, 2]);
  first();
  await pass(3_000);
  expect(counts()).toEqual([0, 2, 1]);
});

test("messages queued behind a head that waits on the records count with it, also one that joins later, until the head leaves", async () => {
  const { counts, report } = session();
  await turn();
  const [head, second, third] = [{}, {}, {}];
  const admitted = report.queued(head);
  report.queued(second);
  const released = report.holds(head);
  await pass(5_000);
  report.queued(third);
  await pass(5_000);
  expect(counts()).toEqual([0, 3]);
  released();
  admitted();
  await pass(3_000);
  expect(counts()).toEqual([0, 3, 0]);
});

test("messages queued behind a head that waits for something else do not count", async () => {
  const { counts, report } = session();
  await turn();
  const [head, second, elsewhere] = [{}, {}, {}];
  report.queued(head);
  report.queued(second);
  report.holds(elsewhere);
  await pass(10_000);
  expect(counts()).toEqual([0, 1]);
});

test("messages queued behind a later message that waits on the records count with it, though the head waits for something else", async () => {
  const { counts, report } = session();
  await turn();
  const [head, second, third] = [{}, {}, {}];
  report.queued(head);
  report.queued(second);
  report.queued(third);
  report.holds(second);
  await pass(10_000);
  expect(counts()).toEqual([0, 2]);
});

test("a message that two waits hold counts once, and until the last of them ends", async () => {
  const { counts, report } = session();
  await turn();
  const message = {};
  const first = report.holds(message);
  const second = report.holds(message);
  await pass(10_000);
  expect(counts()).toEqual([0, 1]);
  first();
  first();
  await pass(10_000);
  expect(counts()).toEqual([0, 1]);
  second();
  await pass(3_000);
  expect(counts()).toEqual([0, 1, 0]);
});

test("turns that leave the number as it was send nothing", async () => {
  const { counts, report } = session();
  await turn();
  const message = {};
  report.holds(message);
  await pass(10_000);
  expect(counts()).toEqual([0, 1]);
  for (let turns = 0; turns < 20; turns++) {
    const saved = report.holds(message);
    const passing = {};
    const admitted = report.queued(passing);
    await pass(3_000);
    saved();
    admitted();
  }
  await pass(60_000, 1_000);
  expect(counts()).toEqual([0, 1]);
});

test("one request at a time: a report that does not answer holds the next, which then says the newest number", async () => {
  const answers: (() => void)[] = [];
  const { counts, report } = session(async (count) => {
    if (count === 0) return;
    const answer = Promise.withResolvers<void>();
    answers.push(answer.resolve);
    await answer.promise;
  });
  await turn();
  const first = report.holds({});
  await pass(10_000);
  const second = report.holds({});
  await pass(30_000, 1_000);
  expect(counts()).toEqual([0, 1]);
  first();
  second();
  await pass(1_000);
  answers[0]?.();
  await pass(1_000);
  expect(counts()).toEqual([0, 1, 0]);
});

test("a report that fails goes again after a pause that grows, while Dispatch may hold another value", async () => {
  let failures = 4;
  const { counts, times } = session(async () => {
    if (failures === 0) return;
    failures -= 1;
    throw new Error("connection reset");
  });
  await turn();
  await pass(120_000, 1_000);
  expect(counts()).toEqual([0, 0, 0, 0, 0]);
  expect(times()).toEqual([0, 3_000, 9_000, 21_000, 45_000]);
});

test("a number that changes while a failed report waits to go again goes as the newest number", async () => {
  let failures = 1;
  const { counts, report, times } = session(async (count) => {
    if (count === 0 || failures === 0) return;
    failures -= 1;
    throw new Error("connection reset");
  });
  await turn();
  report.holds({});
  await pass(10_000);
  report.holds({});
  await pass(3_000);
  expect(counts()).toEqual([0, 1, 2]);
  expect(times()).toEqual([0, 10_000, 13_000]);
});

test("a report that fails may still have reached Dispatch, so a return to the value before it goes out too", async () => {
  let failures = 1;
  const { counts, report, times } = session(async (count) => {
    if (count === 0 || failures === 0) return;
    failures -= 1;
    throw new Error("connection reset");
  });
  await turn();
  const released = report.holds({});
  await pass(11_000);
  released();
  await pass(10_000);
  expect(counts()).toEqual([0, 1, 0]);
  expect(times()).toEqual([0, 10_000, 13_000]);
});

test("a Dispatch without the route keeps the session quiet until its next start, with no line in the log", async () => {
  const { counts, logs, report } = session(async () => {
    throw new DispatchNoRouteError();
  });
  await turn();
  report.holds({});
  await pass(60_000, 1_000);
  expect(counts()).toEqual([0]);
  expect(logs).toEqual([]);
  await report.end();
  expect(counts()).toEqual([0]);

  const next = session();
  await turn();
  expect(next.counts()).toEqual([0]);
});

test.each([
  ["405", new DispatchServiceError("METHOD_NOT_ALLOWED", 405, "the address takes no PATCH")],
  ["410 API_ROUTE_ENDED", new DispatchServiceError("API_ROUTE_ENDED", 410, "the route ended")],
] as const)(
  "a Dispatch that answers %s keeps the session quiet until its next start",
  async (_, error) => {
    const { counts, logs, report } = session(async () => {
      throw error;
    });
    await turn();
    report.holds({});
    await pass(60_000, 1_000);
    expect(counts()).toEqual([0]);
    expect(logs).toEqual([]);
  }
);

test("a 403 keeps the session quiet until its next start, with one line in the log", async () => {
  let isRefused = false;
  const { counts, logs, report } = session(async () => {
    if (isRefused) throw new DispatchServiceError("SESSION_SCOPE", 403, "not this session");
  });
  await turn();
  report.holds({});
  await pass(10_000);
  expect(counts()).toEqual([0, 1]);
  isRefused = true;
  report.holds({});
  await pass(60_000, 1_000);
  expect(counts()).toEqual([0, 1, 2]);
  expect(logs).toEqual(["envoy: Dispatch refused this session's report of the messages it holds"]);
  await report.end();
  expect(counts()).toEqual([0, 1, 2]);
});

test("a clean end reports 0 where the session reported more, after the report in flight", async () => {
  const answer = Promise.withResolvers<void>();
  const { counts, report } = session(async (count) => {
    if (count === 1) await answer.promise;
  });
  await turn();
  report.holds({});
  await pass(10_000);
  const ended = report.end();
  await turn();
  expect(counts()).toEqual([0, 1]);
  answer.resolve();
  await ended;
  expect(counts()).toEqual([0, 1, 0]);
  expect(report.end()).toBe(ended);
});

test("a clean end sends nothing where the session reported no more than 0", async () => {
  const { counts, report } = session();
  await turn();
  const released = report.holds({});
  await pass(5_000);
  released();
  await report.end();
  await pass(60_000, 1_000);
  expect(counts()).toEqual([0]);
});

test("a late answer of an ended session changes nothing", async () => {
  const answer = Promise.withResolvers<void>();
  const { counts, logs, report } = session(async () => {
    await answer.promise;
  });
  const ended = report.end();
  report.holds({});
  answer.reject(new DispatchServiceError("SESSION_SCOPE", 403, "not this session"));
  await ended;
  await pass(60_000, 1_000);
  expect(counts()).toEqual([0]);
  expect(logs).toEqual([]);
});

test("an end that owes no 0 does not wait for the start's report", async () => {
  const { counts, report } = session(() => new Promise(() => undefined));
  await turn();
  let isEnded = false;
  void report.end().then(() => {
    isEnded = true;
  });
  await turn();
  expect(isEnded).toBe(true);
  expect(counts()).toEqual([0]);
});

test("the last 0 that fails does not hold the end, and goes again until Dispatch has it", async () => {
  let failures = 2;
  let stored = 0;
  const { counts, report, times } = session(async (count) => {
    if (count === 0 && stored > 0 && failures > 0) {
      failures -= 1;
      throw new DispatchServiceError("UNAVAILABLE", 503, "starting");
    }
    stored = count;
  });
  await turn();
  report.holds({});
  await pass(10_000);
  await report.end();
  expect(stored).toBe(1);
  await pass(60_000, 1_000);
  expect(stored).toBe(0);
  expect(counts()).toEqual([0, 1, 0, 0, 0]);
  expect(times()).toEqual([0, 10_000, 10_000, 13_000, 19_000]);
});

test("a Dispatch that answers the report in flight at the end with no route gets no further request", async () => {
  const answer = Promise.withResolvers<void>();
  const { counts, report } = session(async (count) => {
    if (count === 1) await answer.promise;
  });
  await turn();
  report.holds({});
  await pass(10_000);
  const ended = report.end();
  answer.reject(new DispatchNoRouteError());
  await ended;
  await pass(60_000, 1_000);
  expect(counts()).toEqual([0, 1]);
});

test("a session that opens again reports a number only after the 0 of its earlier end, so Dispatch keeps the newer one", async () => {
  const open = heldMessagesOfSessions();
  const lastZero = Promise.withResolvers<void>();
  let stored = 0;
  const first = session(async (count) => {
    if (stored > 0) await lastZero.promise;
    stored = count;
  }, open);
  await turn();
  first.report.holds({});
  await pass(10_000);
  void first.report.end();
  await turn();
  expect(first.counts()).toEqual([0, 1, 0]);

  const second = session(async (count) => {
    stored = count;
  }, open);
  second.report.holds({});
  await pass(12_000);
  expect(second.counts()).toEqual([0]);
  lastZero.resolve();
  await pass(3_000);
  expect(second.counts()).toEqual([0, 1]);
  expect(stored).toBe(1);
});

test("a session that opens again takes over a last 0 that failed, and a quick end still sends it", async () => {
  const open = heldMessagesOfSessions();
  let isDown = false;
  const first = session(async () => {
    if (isDown) throw new DispatchServiceError("UNAVAILABLE", 503, "starting");
  }, open);
  await turn();
  first.report.holds({});
  await pass(10_000);
  isDown = true;
  await first.report.end();
  expect(first.counts()).toEqual([0, 1, 0]);

  const second = session(async () => undefined, open);
  await second.report.end();
  await pass(60_000, 1_000);
  expect(second.counts()).toEqual([0]);
  expect(first.counts()).toEqual([0, 1, 0]);
});

test("a session that opens again while its last 0 is not answered clears the old number at once", async () => {
  const open = heldMessagesOfSessions();
  let stored = 0;
  const first = session(async (count) => {
    if (stored > 0) await new Promise(() => undefined);
    stored = count;
  }, open);
  await turn();
  first.report.holds({});
  await pass(10_000);
  void first.report.end();
  await turn();
  expect(stored).toBe(1);

  const second = session(async (count) => {
    stored = count;
  }, open);
  await turn();
  expect(stored).toBe(0);
  await pass(60_000, 1_000);
  expect(second.counts()).toEqual([0]);
  await second.report.end();
  expect(second.counts()).toEqual([0]);
});

test("a session that opens again while its last 0 is on its way ends only once Dispatch has a 0", async () => {
  const open = heldMessagesOfSessions();
  const lastZero = Promise.withResolvers<void>();
  const secondZero = Promise.withResolvers<void>();
  let stored = 0;
  const first = session(async (count) => {
    if (stored > 0) await lastZero.promise;
    stored = count;
  }, open);
  await turn();
  first.report.holds({});
  await pass(10_000);
  void first.report.end();
  await turn();

  const second = session(async (count) => {
    await secondZero.promise;
    stored = count;
  }, open);
  let isEnded = false;
  const ended = second.report.end().then(() => {
    isEnded = true;
  });
  await turn();
  lastZero.reject(new DispatchServiceError("UNAVAILABLE", 503, "starting"));
  await turn();
  expect(isEnded).toBe(false);
  secondZero.resolve();
  await ended;
  expect(stored).toBe(0);
  expect(second.counts()).toEqual([0]);
});

test("a session that opens again and ends does not wait for the first report of its earlier opening", async () => {
  const open = heldMessagesOfSessions();
  session(() => new Promise(() => undefined), open);
  const second = session(async () => undefined, open);
  await second.report.end();
  expect(second.counts()).toEqual([]);
});

test("another session's reports do not wait for this one's", async () => {
  const open = heldMessagesOfSessions();
  session(() => new Promise(() => undefined), open);
  const asked: string[] = [];
  open({
    sessionID: "ses_other",
    dispatch: async () => ({
      async reportHeldMessages(id) {
        asked.push(id);
      },
    }),
    log: () => undefined,
  });
  await turn();
  expect(asked).toEqual(["ses_other"]);
});

test("a session whose Dispatch is not set up asks nothing, and its holds still end", async () => {
  let clients = 0;
  const report = heldMessages({
    sessionID: "ses_held",
    dispatch: async () => {
      clients += 1;
      return undefined;
    },
    log: () => undefined,
  });
  await turn();
  const released = report.holds({});
  await pass(60_000, 1_000);
  released();
  await report.end();
  expect(clients).toBe(1);
});

test("a Dispatch client that cannot be made neither throws at a hold nor ends the reports", async () => {
  let isBroken = true;
  const asked: number[] = [];
  const report = heldMessages({
    sessionID: "ses_held",
    dispatch: async () => {
      if (isBroken) throw new Error("the session's Dispatch settings cannot be read");
      return {
        async reportHeldMessages(_session, count) {
          asked.push(count);
        },
      };
    },
    log: () => undefined,
  });
  const released = report.holds({});
  await pass(1_000);
  isBroken = false;
  await pass(10_000);
  expect(asked).toEqual([0, 1]);
  released();
  await pass(3_000);
  expect(asked).toEqual([0, 1, 0]);
});
