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
});

test("a session that stops while two messages are held leaves Dispatch's 2, and the next process's first report replaces it", async () => {
  let stored: number | undefined;
  const store = async (count: number): Promise<void> => {
    stored = count;
  };
  const stopped = session(store);
  await turn();
  const releases = [stopped.report.holds({}), stopped.report.holds({})];
  await pass(10_000);
  expect(stored).toBe(2);
  stopped.report.end();
  for (const release of releases) release();
  await pass(60_000, 1_000);
  expect(stopped.counts()).toEqual([0, 2]);
  expect(stored).toBe(2);

  const next = session(store);
  await turn();
  expect(next.counts()).toEqual([0]);
  expect(stored).toBe(0);
});

test("a late answer of an ended session changes nothing", async () => {
  const answer = Promise.withResolvers<void>();
  const { counts, logs, report } = session(async () => {
    await answer.promise;
  });
  report.end();
  report.holds({});
  answer.reject(new DispatchServiceError("SESSION_SCOPE", 403, "not this session"));
  await pass(60_000, 1_000);
  expect(counts()).toEqual([0]);
  expect(logs).toEqual([]);
});

test("a session that opens again sends its first report only once the request in flight of its earlier run is answered, so Dispatch keeps the newer value", async () => {
  const open = heldMessagesOfSessions();
  const inFlight = Promise.withResolvers<void>();
  let stored: number | undefined;
  const first = session(async (count) => {
    if (count === 1) await inFlight.promise;
    stored = count;
  }, open);
  await turn();
  first.report.holds({});
  await pass(10_000);
  first.report.end();
  expect(first.counts()).toEqual([0, 1]);

  const second = session(async (count) => {
    stored = count;
  }, open);
  await pass(12_000);
  expect(second.counts()).toEqual([]);
  inFlight.resolve();
  await pass(1_000);
  expect(second.counts()).toEqual([0]);
  expect(stored).toBe(0);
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
  report.end();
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
