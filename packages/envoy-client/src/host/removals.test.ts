import { describe, expect, test } from "bun:test";
import { DispatchServiceError, type UnsubscribeRequest } from "../dispatch-http";
import { EnvoyApiError } from "../transport";
import { type HostRecord, hostRecord, projectRecords } from "./records";
import { BINDING, T0 } from "./records-test-fixtures";
import {
  createRemovals,
  REMOVAL_PAGE,
  type Removal,
  type RemovalHost,
  removalRequest,
  savedRemovals,
  type UnfollowAnswer,
  unfollowRefusal,
} from "./removals";
import { savedFollows } from "./saved-follows";

const TOPIC = "notifications.dispatch.issue.CORE-2.>";
const REQUEST = { eventId: "dispatch-7", topics: [TOPIC] };
const HOUR_MS = 60 * 60_000;

const row = (event_id: string, topics: readonly string[] = [TOPIC]): UnsubscribeRequest => ({
  event_id,
  topics,
  requested_at: "2026-12-30T12:00:00Z",
});
const refusal = (status: number, code: string) => new DispatchServiceError(code, status, code);

function removalHost(saved: ReadonlyMap<string, Removal> = new Map()) {
  const steps: string[] = [];
  const store = new Map(saved);
  const followed = new Set<string>();
  const pauses: { readonly ms: number; readonly end: () => void }[] = [];
  const stopping = new AbortController();
  const answers = {
    unfollow: async (): Promise<UnfollowAnswer> => "committed",
    open: async (_offset: number): Promise<readonly UnsubscribeRequest[]> => [],
    report: async (): Promise<void> => undefined,
  };
  const clock = { now: 0 };
  const save = async (removal: Removal): Promise<void> => {
    store.set(removal.eventId, removal);
    steps.push(`${removal.eventId} ${removal.state}`);
  };
  const host: RemovalHost = {
    sessionID: BINDING.sessionId,
    signal: stopping.signal,
    dispatch: async () => ({
      unsubscribeRequests: async (_session, { offset }) => {
        steps.push(`list from ${offset}`);
        return await answers.open(offset);
      },
      reportUnsubscribeRequest: async (_session, eventId) => {
        steps.push(`report ${eventId}`);
        await answers.report();
      },
    }),
    isFollowed: (topic) => followed.has(topic),
    async takeOut(removal) {
      for (const topic of removal.topics) followed.delete(topic);
      await save(removal);
    },
    save,
    async unfollow(topics) {
      steps.push(`unfollow ${topics.join(" ")}`);
      return await answers.unfollow();
    },
    tell: (text) => steps.push(`tell ${text}`),
    log: (text) => steps.push(`log ${text}`),
    pause: (ms, signal) => {
      const paused = Promise.withResolvers<void>();
      pauses.push({ ms, end: paused.resolve });
      signal.addEventListener("abort", () => paused.reject(signal.reason), { once: true });
      return paused.promise;
    },
    now: () => clock.now,
    random: () => 0,
  };
  return { host, steps, store, followed, pauses, answers, clock, stopping };
}

const settled = async (): Promise<void> => {
  for (let turn = 0; turn < 50; turn += 1) await Promise.resolve();
};
const told = (steps: readonly string[]): readonly string[] =>
  steps.filter((step) => step.startsWith("tell"));
const reports = (steps: readonly string[]): readonly string[] =>
  steps.filter((step) => step.startsWith("report"));

describe("an unsubscribe request", () => {
  test("ends the follow, and is reported once the listener confirmed", async () => {
    const f = removalHost();
    const committed = Promise.withResolvers<UnfollowAnswer>();
    f.answers.unfollow = () => committed.promise;
    f.followed.add(TOPIC);
    const removals = createRemovals(f.host);
    await removals.carryOut(REQUEST);
    expect(f.followed).toEqual(new Set());
    await settled();
    expect(f.steps).toEqual(["dispatch-7 taken-out", `unfollow ${TOPIC}`]);

    committed.resolve("committed");
    await settled();
    expect(f.steps.slice(2)).toEqual([
      "dispatch-7 committed",
      "report dispatch-7",
      "dispatch-7 reported",
    ]);
  });

  test("is asked of the listener while its save waits, and is reported once it is saved", async () => {
    const f = removalHost();
    const saved = Promise.withResolvers<void>();
    const takeOut = f.host.takeOut;
    const host: RemovalHost = {
      ...f.host,
      takeOut: async (removal) => {
        await saved.promise;
        await takeOut(removal);
      },
    };
    const carried = createRemovals(host).carryOut(REQUEST);
    await settled();
    expect(f.steps).toEqual([`unfollow ${TOPIC}`]);

    saved.resolve();
    await carried;
    await settled();
    expect(f.steps.slice(1)).toEqual([
      "dispatch-7 taken-out",
      "dispatch-7 committed",
      "report dispatch-7",
      "dispatch-7 reported",
    ]);
  });

  test("whose save failed is carried out when it comes again", async () => {
    const f = removalHost();
    const takeOut = f.host.takeOut;
    let failures = 1;
    const removals = createRemovals({
      ...f.host,
      takeOut: async (removal) => {
        failures -= 1;
        if (failures >= 0) throw new Error("the records did not answer");
        await takeOut(removal);
      },
    });
    await expect(removals.carryOut(REQUEST)).rejects.toThrow("the records did not answer");
    await settled();
    expect(f.store.size).toBe(0);
    expect(reports(f.steps)).toEqual([]);

    await expect(removals.carryOut(REQUEST)).resolves.toBeUndefined();
    await settled();
    expect(f.store.get(REQUEST.eventId)?.state).toBe("reported");
  });

  test("that comes again leaves a follow made since, also after a restart", async () => {
    const f = removalHost();
    const removals = createRemovals(f.host);
    await removals.carryOut(REQUEST);
    await settled();
    f.followed.add(TOPIC);
    await removals.carryOut(REQUEST);
    await createRemovals(f.host, f.store).carryOut(REQUEST);
    await settled();
    expect(f.followed).toEqual(new Set([TOPIC]));
    expect(f.steps.filter((step) => step.startsWith("unfollow"))).toHaveLength(1);
  });

  test("that comes as a message and in the answer at once is carried out once", async () => {
    const f = removalHost();
    f.answers.open = async () => [row(REQUEST.eventId)];
    const removals = createRemovals(f.host);
    removals.start();
    await removals.carryOut(REQUEST);
    await settled();
    expect(f.steps.filter((step) => step.endsWith("taken-out"))).toHaveLength(1);
  });

  test("goes on after a kill that came before the listener answered", async () => {
    const f = removalHost(new Map([[REQUEST.eventId, { ...REQUEST, state: "taken-out" }]]));
    createRemovals(f.host, f.store).start();
    await settled();
    expect(f.steps).toContain(`unfollow ${TOPIC}`);
    expect(f.store.get(REQUEST.eventId)?.state).toBe("reported");
  });

  test("is reported without an unfollow where the session follows the topic again", async () => {
    const f = removalHost(new Map([[REQUEST.eventId, { ...REQUEST, state: "taken-out" }]]));
    f.followed.add(TOPIC);
    createRemovals(f.host, f.store).start();
    await settled();
    expect(f.steps).not.toContain(`unfollow ${TOPIC}`);
    expect(reports(f.steps)).toEqual(["report dispatch-7"]);
  });

  test("asks a listener that does not answer again, and reports nothing before", async () => {
    const f = removalHost();
    f.answers.unfollow = async () => "unanswered";
    await createRemovals(f.host).carryOut(REQUEST);
    for (const expected of [1_000, 2_000, 4_000]) {
      await settled();
      expect(f.pauses.at(-1)?.ms).toBe(expected);
      f.pauses.at(-1)?.end();
    }
    await settled();
    expect(reports(f.steps)).toEqual([]);
    f.answers.unfollow = async () => "committed";
    f.pauses.at(-1)?.end();
    await settled();
    expect(reports(f.steps)).toEqual(["report dispatch-7"]);
  });

  test("that the listener refuses is told once and tried at the next start", async () => {
    const f = removalHost();
    f.answers.unfollow = async () => ({ refused: "the topic is locked" });
    await createRemovals(f.host).carryOut(REQUEST);
    await settled();
    expect(f.store.get(REQUEST.eventId)?.state).toBe("refused");
    expect(told(f.steps)).toHaveLength(1);
    createRemovals(f.host, f.store).start();
    await settled();
    expect(told(f.steps)).toHaveLength(1);
    expect(reports(f.steps)).toEqual([]);

    f.answers.unfollow = async () => "committed";
    createRemovals(f.host, f.store).start();
    await settled();
    expect(f.store.get(REQUEST.eventId)?.state).toBe("reported");
  });
});

describe("the report", () => {
  test.each([
    ["an error of the server", refusal(500, "INTERNAL"), "committed", 1],
    ["an older Dispatch", refusal(404, "NOT_FOUND"), "committed", 1],
    ["a request that is not known", refusal(404, "UNSUBSCRIBE_REQUEST_NOT_FOUND"), "reported", 0],
    ["another session's credential", refusal(403, "SESSION_SCOPE"), "committed", 0],
  ] as const)("after %s", async (_, error, state, waits) => {
    const f = removalHost();
    f.answers.report = async () => {
      throw error;
    };
    await createRemovals(f.host).carryOut(REQUEST);
    await settled();
    expect(f.store.get(REQUEST.eventId)?.state).toBe(state);
    expect(f.pauses).toHaveLength(waits);
    f.answers.report = async () => undefined;
    createRemovals(f.host, f.store).start();
    await settled();
    expect(f.store.get(REQUEST.eventId)?.state).toBe("reported");
  });

  test("of an empty topic ends in one report, and the request behind it is carried out", async () => {
    const f = removalHost();
    f.followed.add(TOPIC);
    f.answers.open = async () => [row("dispatch-6", [""]), row(REQUEST.eventId)];
    createRemovals(f.host).start();
    await settled();
    expect(reports(f.steps)).toEqual(["report dispatch-6", "report dispatch-7"]);
    expect(f.followed).toEqual(new Set());
    expect(f.store.get("dispatch-6")?.topics).toEqual([]);
  });

  test("goes again for a request that Dispatch still lists, and ends no later follow", async () => {
    const f = removalHost(new Map([[REQUEST.eventId, { ...REQUEST, state: "reported" }]]));
    f.answers.open = async () => [row(REQUEST.eventId)];
    f.followed.add(TOPIC);
    createRemovals(f.host, f.store).start();
    await settled();
    expect(f.steps).toEqual(["list from 0", "report dispatch-7"]);
    expect(f.followed).toEqual(new Set([TOPIC]));
  });
});

describe("the question for open requests", () => {
  test("reads every page before the first report", async () => {
    const f = removalHost();
    const rows = Array.from({ length: REMOVAL_PAGE + 1 }, (_, n) => row(`dispatch-${n}`));
    f.answers.open = async (offset) => rows.slice(offset, offset + REMOVAL_PAGE);
    createRemovals(f.host, new Map([["dispatch-0", { ...REQUEST, state: "committed" }]])).start();
    const isDone = () => f.store.get(`dispatch-${REMOVAL_PAGE}`)?.state === "reported";
    for (let round = 0; round < 1_000 && !isDone(); round += 1) await settled();
    const last = f.steps.indexOf(`list from ${REMOVAL_PAGE}`);
    expect(last).toBeGreaterThan(0);
    expect(f.steps.slice(f.steps.indexOf("list from 0"), last)).toEqual(["list from 0"]);
    expect(isDone()).toBe(true);
  });

  test("goes again at growing times, at most once an hour, until Dispatch answers", async () => {
    const f = removalHost();
    f.answers.open = async () => {
      throw refusal(404, "NOT_FOUND");
    };
    createRemovals(f.host).start();
    for (let minutes = 1; minutes < 64; minutes *= 2) {
      await settled();
      expect(f.pauses.at(-1)?.ms).toBe(minutes * 60_000);
      f.pauses.at(-1)?.end();
    }
    await settled();
    expect(f.pauses.at(-1)?.ms).toBe(HOUR_MS);
    f.answers.open = async () => [];
    f.pauses.at(-1)?.end();
    await settled();
    expect(f.pauses).toHaveLength(7);
  });

  test("goes again at a connection three days after the last answer, and not sooner", async () => {
    const f = removalHost();
    const removals = createRemovals(f.host);
    removals.start();
    await settled();
    f.clock.now = 71 * HOUR_MS;
    removals.connected();
    await settled();
    expect(f.steps).toEqual(["list from 0"]);
    f.clock.now = 72 * HOUR_MS;
    removals.connected();
    await settled();
    expect(f.steps).toEqual(["list from 0", "list from 0"]);
  });
});

test("a removal event that is itself the report, or has no id, is no request, and the log names the second", () => {
  const event = (extra: object) =>
    JSON.stringify({
      event_id: "dispatch-7",
      source: "dispatch",
      payload: JSON.stringify({
        type: "subscription.removed",
        issue_key: "CORE-2",
        actor: { kind: "user", id: "alice" },
        payload: {
          session_id: BINDING.sessionId,
          by: { kind: "user", id: "alice" },
          topics: [TOPIC],
          ...extra,
        },
      }),
    });
  const logged: string[] = [];
  const requestIn = (raw: string, sessionID: string = BINDING.sessionId) =>
    removalRequest(raw, sessionID, (line) => logged.push(line));
  expect(requestIn(event({}))).toEqual(REQUEST);
  expect(requestIn(event({ reported: true }))).toBeUndefined();
  expect(requestIn(event({}), "another session")).toBeUndefined();
  expect(logged).toEqual([]);

  const { event_id: _, ...unnamed } = JSON.parse(event({}));
  expect(requestIn(JSON.stringify(unnamed))).toBeUndefined();
  expect(logged).toEqual([expect.stringContaining(TOPIC)]);
});

test("the saved removal takes the topic out of the saved follows, and a later follow stays", () => {
  const follow = (id: string) =>
    hostRecord(
      BINDING,
      "follow-change",
      { operation: "change", added: { topics: [TOPIC] }, removed: {} },
      T0,
      id
    );
  const removal = hostRecord(BINDING, "removal", { ...REQUEST, state: "taken-out" }, T0, "removal");
  const topicsAfter = (records: readonly HostRecord[]) => {
    const view = projectRecords(BINDING, records);
    if (view.kind !== "found") throw new Error(`no records: ${view.kind}`);
    expect(savedRemovals(view.value).get(REQUEST.eventId)?.state).toBe("taken-out");
    return savedFollows(view.value).state?.topics;
  };
  expect(topicsAfter([follow("a"), removal])).toEqual([]);
  expect(topicsAfter([follow("a"), removal, follow("b")])).toEqual([TOPIC]);
});

test.each([
  [404, "committed"],
  [503, "unanswered"],
  [401, "unanswered"],
] as const)("the listener's %d to an unfollow means %s", (status, answer) => {
  const details = { method: "POST", url: "http://listener/v1", status, responseBody: "" };
  expect(unfollowRefusal(new EnvoyApiError(details))).toBe(answer);
});

test("the listener's 400 to an unfollow is a refusal for good", () => {
  const details = { method: "POST", url: "http://listener/v1", status: 400, responseBody: "" };
  expect(unfollowRefusal(new EnvoyApiError(details))).toHaveProperty("refused");
});
