import { describe, expect, test } from "bun:test";
import { DispatchServiceError, type UnsubscribeRequest } from "../dispatch-http";
import { EnvoyApiError } from "../transport";
import { FollowedTopics } from "./followed-topics";
import { type HostRecord, hostRecord, projectRecords, type RecordView } from "./records";
import { BINDING, T0 } from "./records-test-fixtures";
import {
  createFollowWriter,
  createRemovals,
  type FollowRecords,
  REMOVAL_PAGE,
  type Removal,
  type RemovalHost,
  removalClaim,
  removalRequest,
  savedRemovals,
  type UnfollowAnswer,
  unfollowRefusal,
} from "./removals";
import { followChange, savedFollows } from "./saved-follows";

const ISSUE = "notifications.dispatch.issue.CORE-2";
const TOPIC = `${ISSUE}.>`;
const TEAM = "notifications.team.alpha";
const REQUEST = { eventId: "dispatch-7", topics: [TOPIC] };
const OTHER_ISSUE = "notifications.dispatch.issue.CORE.CORE-2";
const OTHER_TOPIC = `${OTHER_ISSUE}.>`;
const UNFOLLOW = `unfollow ${ISSUE} ${TOPIC} ${OTHER_ISSUE} ${OTHER_TOPIC}`;
const HOUR_MS = 60 * 60_000;

const row = (event_id: string, topics: readonly string[] = [TOPIC]): UnsubscribeRequest => ({
  event_id,
  topics,
  requested_at: "2026-12-30T12:00:00Z",
});
const refusal = (status: number, code: string) => new DispatchServiceError(code, status, code);

function viewOf(records: readonly HostRecord[]): RecordView {
  const view = projectRecords(BINDING, records);
  if (view.kind !== "found") throw new Error(`no records: ${view.kind}`);
  return view.value;
}
const followRecord = (topics: readonly string[], asked: readonly string[] = []) => {
  const change = { operation: "change", added: { topics, asked }, removed: {} } as const;
  return hostRecord(BINDING, "follow-change", change, T0);
};

const followRecords = (
  records: readonly HostRecord[],
  add: (batch: readonly HostRecord[]) => void
): FollowRecords => ({
  binding: BINDING,
  now: () => T0,
  inOrder: (write) => write(),
  saved: async () => savedFollows(viewOf(records)).state,
  append: async (change) => add([hostRecord(BINDING, "follow-change", change, T0)]),
  async appendIf(batch, may) {
    const isAllowed = may(viewOf(records));
    if (isAllowed) add(batch);
    return isAllowed;
  },
});

function removalHost(
  saved: ReadonlyMap<string, Removal> = new Map(),
  records: HostRecord[] = [...saved.values()].map((removal) =>
    hostRecord(BINDING, "removal", removal, T0)
  )
) {
  const steps: string[] = [];
  const store = new Map(saved);
  const topicsOfAgent = new FollowedTopics();
  const followed: Set<string> = topicsOfAgent;
  const pauses: { readonly ms: number; readonly end: () => void }[] = [];
  const stopping = new AbortController();
  const answers = {
    unfollow: async (): Promise<UnfollowAnswer> => "committed",
    open: async (_offset: number): Promise<readonly UnsubscribeRequest[]> => [],
    report: async (): Promise<void> => undefined,
    tell: async (): Promise<void> => undefined,
  };
  const clock = { now: 0 };
  let turn: Promise<unknown> = Promise.resolve();
  const saves = (batch: readonly HostRecord[]): void => {
    records.push(...batch);
    for (const record of batch) {
      if (record.kind !== "removal") continue;
      store.set(record.payload.eventId, record.payload);
      steps.push(`${record.payload.eventId} ${record.payload.state}`);
    }
  };
  const { claim } = createFollowWriter(followRecords(records, saves));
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
    claim,
    async takeOut(topics) {
      for (const topic of topics) followed.delete(topic);
    },
    async save(removal) {
      saves([hostRecord(BINDING, "removal", removal, T0)]);
    },
    inTurn(_topics, ask) {
      const asked = turn.then(ask);
      turn = asked.catch(() => undefined);
      return asked;
    },
    async unfollow(topics) {
      steps.push(`unfollow ${topics.join(" ")}`);
      return await answers.unfollow();
    },
    async tell(text, eventId) {
      steps.push(`tell ${eventId} ${text}`);
      await answers.tell();
    },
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
  const follow = (topic: string): void => {
    followed.add(topic);
    records.push(followRecord([topic]));
  };
  const ask = (topic: string): void => {
    follow(topic);
    topicsOfAgent.ask([topic]);
    records.push(followRecord([], [topic]));
  };
  const asked = () => topicsOfAgent.asked();
  return {
    host,
    steps,
    store,
    records,
    followed,
    follow,
    ask,
    asked,
    pauses,
    answers,
    clock,
    stopping,
  };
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
    f.followed.add(ISSUE).add(TOPIC);
    const removals = createRemovals(f.host);
    await removals.carryOut(REQUEST);
    expect(f.followed).toEqual(new Set());
    await settled();
    expect(f.steps).toEqual(["dispatch-7 taken-out", UNFOLLOW]);

    committed.resolve("committed");
    await settled();
    expect(f.steps.slice(2)).toEqual([
      "dispatch-7 committed",
      "report dispatch-7",
      "dispatch-7 reported",
    ]);
  });

  test("asks the listener only once its save stands, and is reported after that", async () => {
    const f = removalHost();
    const saved = Promise.withResolvers<void>();
    const { claim } = f.host;
    const host: RemovalHost = {
      ...f.host,
      claim: async (request) => {
        await saved.promise;
        return await claim(request);
      },
    };
    f.followed.add(TOPIC);
    const carried = createRemovals(host).carryOut(REQUEST);
    await settled();
    expect(f.steps).toEqual([]);
    expect(f.followed).toEqual(new Set([TOPIC]));

    saved.resolve();
    await carried;
    await settled();
    expect(f.steps).toEqual([
      "dispatch-7 taken-out",
      UNFOLLOW,
      "dispatch-7 committed",
      "report dispatch-7",
      "dispatch-7 reported",
    ]);
  });

  test("whose save failed is carried out when it comes again", async () => {
    const f = removalHost();
    const { claim } = f.host;
    let failures = 1;
    const removals = createRemovals({
      ...f.host,
      claim: async (request) => {
        failures -= 1;
        if (failures >= 0) throw new Error("the records did not answer");
        return await claim(request);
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

  test.each([
    ["the longer", TOPIC, OTHER_TOPIC],
    ["the shorter", OTHER_TOPIC, TOPIC],
  ] as const)("ends a follow in %s spelling of its topic", async (_, named, topic) => {
    const f = removalHost();
    f.follow(topic);
    await createRemovals(f.host).carryOut({ ...REQUEST, topics: [named] });
    await settled();
    expect(f.followed).toEqual(new Set());
    expect(savedFollows(viewOf(f.records)).state?.topics).toEqual([]);
    expect(reports(f.steps)).toEqual(["report dispatch-7"]);
  });

  test.each([
    ["the same", ISSUE],
    ["the other", OTHER_ISSUE],
  ] as const)(
    "of the wide form leaves a topic that the agent asked for by its own name in %s spelling",
    async (_, topic) => {
      const f = removalHost();
      for (const each of [topic, TOPIC]) f.ask(each);
      await createRemovals(f.host).carryOut(REQUEST);
      await settled();
      expect(f.followed).toEqual(new Set([topic]));
      expect(f.asked()).toEqual([topic]);
      expect(savedFollows(viewOf(f.records)).state).toMatchObject({
        topics: [topic],
        asked: [topic],
      });
      expect(f.steps).toContain(`unfollow ${TOPIC} ${OTHER_TOPIC}`);
      expect(reports(f.steps)).toEqual(["report dispatch-7"]);
    }
  );

  test("of a topic by its own name ends it in either spelling, and its wide form stays", async () => {
    const f = removalHost();
    for (const each of [ISSUE, TOPIC]) f.ask(each);
    await createRemovals(f.host).carryOut({ ...REQUEST, topics: [OTHER_ISSUE] });
    await settled();
    expect(f.followed).toEqual(new Set([TOPIC]));
    expect(f.steps).toContain(`unfollow ${OTHER_ISSUE} ${ISSUE}`);
  });

  test("leaves in another process of the session what the first one kept for its name", async () => {
    const first = removalHost();
    const second = removalHost(undefined, first.records);
    for (const { follow } of [first, second]) for (const topic of [ISSUE, TOPIC]) follow(topic);
    first.ask(ISSUE);
    await createRemovals(first.host).carryOut(REQUEST);
    await settled();
    await createRemovals(second.host).carryOut(REQUEST);
    expect(second.followed).toEqual(new Set([ISSUE]));
    expect(savedFollows(viewOf(first.records)).state?.topics).toEqual([ISSUE]);
  });

  test("asks the listener for no topic that another process of the session named in the other spelling", async () => {
    const first = removalHost();
    const second = removalHost(undefined, first.records);
    for (const topic of [ISSUE, TOPIC]) second.follow(topic);
    first.ask(OTHER_ISSUE);
    await createRemovals(second.host).carryOut(REQUEST);
    await settled();
    expect(second.steps).toContain(`unfollow ${TOPIC} ${OTHER_TOPIC}`);
    expect(reports(second.steps)).toEqual(["report dispatch-7"]);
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

  test.each([
    ["ends no follow that was saved since", true],
    ["still ends the follow that the records say is out", false],
  ] as const)("that another process of the session carried out %s", async (_, isFollowedAgain) => {
    const first = removalHost();
    const second = removalHost(undefined, first.records);
    for (const { follow } of [first, second]) follow(TOPIC);
    await createRemovals(first.host).carryOut(REQUEST);
    await settled();
    expect(first.store.get(REQUEST.eventId)?.state).toBe("reported");
    if (isFollowedAgain) first.follow(TOPIC);

    await createRemovals(second.host).carryOut(REQUEST);
    await settled();
    const kept = isFollowedAgain ? [TOPIC] : [];
    expect([...second.followed]).toEqual(kept);
    expect(savedFollows(viewOf(first.records)).state?.topics).toEqual(kept);
    expect(second.steps).toEqual([]);
  });

  test("leaves at the listener what another process of the session follows since in the other spelling", async () => {
    const first = removalHost();
    const second = removalHost(undefined, first.records);
    for (const { follow } of [first, second]) follow(TOPIC);
    first.answers.unfollow = async () => "unanswered";
    await createRemovals(first.host).carryOut(REQUEST);
    await settled();
    for (const topic of [OTHER_ISSUE, OTHER_TOPIC]) first.follow(topic);

    await createRemovals(second.host).carryOut(REQUEST);
    await settled();
    expect(second.steps).toEqual([
      "dispatch-7 committed",
      "report dispatch-7",
      "dispatch-7 reported",
    ]);
  });

  test.each([
    ["the same", [ISSUE, TOPIC]],
    ["the other", [OTHER_ISSUE, OTHER_TOPIC]],
  ] as const)(
    "leaves at the listener a follow made again in %s spelling before its turn there",
    async (_, again) => {
      const f = removalHost();
      const busy = Promise.withResolvers<void>();
      void f.host.inTurn([], () => busy.promise);
      f.followed.add(ISSUE).add(TOPIC);
      await createRemovals(f.host).carryOut(REQUEST);
      for (const topic of again) f.followed.add(topic);
      busy.resolve();
      await settled();
      expect(f.steps.filter((step) => step.startsWith("unfollow"))).toEqual([]);
      expect(reports(f.steps)).toEqual(["report dispatch-7"]);
    }
  );

  test("waits until the start has brought the follows back, and the question for requests does not", async () => {
    const other = "notifications.dispatch.issue.CORE-3.message";
    const f = removalHost(
      new Map([["dispatch-6", { eventId: "dispatch-6", topics: [other], state: "taken-out" }]])
    );
    const back = Promise.withResolvers<void>();
    f.answers.open = async () => [row(REQUEST.eventId)];
    createRemovals({ ...f.host, followsBack: back.promise }, f.store).start();
    await settled();
    expect(f.steps).toEqual(["list from 0"]);

    f.followed.add(other).add(ISSUE).add(TOPIC);
    back.resolve();
    await settled();
    expect(f.followed).toEqual(new Set([other]));
    expect(f.steps.filter((step) => step.startsWith("unfollow"))).toEqual([UNFOLLOW]);
    expect([...reports(f.steps)].sort()).toEqual(["report dispatch-6", "report dispatch-7"]);
  });

  test.each(["Dispatch's answer", "the save"] as const)(
    "ends no follow where the session was left before %s came",
    async (what) => {
      const f = removalHost();
      const waits = Promise.withResolvers<void>();
      const { claim } = f.host;
      f.answers.open = async () => {
        if (what === "Dispatch's answer") await waits.promise;
        return [row(REQUEST.eventId)];
      };
      const host: RemovalHost = {
        ...f.host,
        claim: async (request) => {
          const claimed = await claim(request);
          if (what === "the save") await waits.promise;
          return claimed;
        },
      };
      createRemovals(host).start();
      await settled();
      f.stopping.abort(new Error("the session was left"));
      f.followed.add(ISSUE).add(TOPIC);
      waits.resolve();
      await settled();
      expect(f.followed).toEqual(new Set([ISSUE, TOPIC]));
      expect(f.steps).toEqual([
        "list from 0",
        ...(what === "the save" ? ["dispatch-7 taken-out"] : []),
      ]);
    }
  );

  test("asks the listener nothing where the session was left before its turn", async () => {
    const f = removalHost();
    const busy = Promise.withResolvers<void>();
    void f.host.inTurn([], () => busy.promise);
    await createRemovals(f.host).carryOut(REQUEST);
    f.stopping.abort(new Error("the session was left"));
    busy.resolve();
    await settled();
    expect(f.steps).toEqual(["dispatch-7 taken-out"]);
  });

  test.each(["as a message", "in Dispatch's list"] as const)(
    "that comes %s ends only follows of Dispatch's topics",
    async (how) => {
      const f = removalHost();
      const requests = [
        { eventId: "dispatch-6", topics: [TEAM] },
        { eventId: "dispatch-7", topics: [TEAM, TOPIC] },
      ];
      f.followed.add(TEAM).add(ISSUE).add(TOPIC);
      const removals = createRemovals(f.host);
      if (how === "as a message") for (const request of requests) await removals.carryOut(request);
      else {
        f.answers.open = async () => requests.map(({ eventId, topics }) => row(eventId, topics));
        removals.start();
      }
      await settled();
      expect(f.followed).toEqual(new Set([TEAM]));
      expect(f.steps.filter((step) => step.startsWith("unfollow"))).toEqual([UNFOLLOW]);
      expect(reports(f.steps)).toEqual(["report dispatch-7"]);
    }
  );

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

  test.each([
    ["was not shown before a kill", () => new Promise<void>(() => undefined)],
    ["could not be shown", () => Promise.reject(new Error("the terminal is gone"))],
    [
      "was cut off as the session was left",
      async (stopping: AbortController) => stopping.abort(new Error("the session was left")),
    ],
  ] as const)("whose refusal %s is told at the next start", async (_, tell) => {
    const refused = async (): Promise<UnfollowAnswer> => ({ refused: "the topic is locked" });
    const first = removalHost();
    first.answers.unfollow = refused;
    first.answers.tell = () => tell(first.stopping);
    await createRemovals(first.host).carryOut(REQUEST);
    await settled();
    expect(told(first.steps)).toHaveLength(1);
    expect(first.store.get(REQUEST.eventId)?.state).toBe("taken-out");

    const next = removalHost(first.store);
    next.answers.unfollow = refused;
    createRemovals(next.host, next.store).start();
    await settled();
    expect(told(next.steps)).toEqual(told(first.steps));
    expect(next.store.get(REQUEST.eventId)?.state).toBe("refused");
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

describe("the save of a request", () => {
  const followed = followRecord([TOPIC]);
  const { records } = removalClaim(BINDING, { ...REQUEST, state: "taken-out" }, T0);

  test("is an unfollow by itself, and a later follow stays", () => {
    const out = viewOf([followed, ...records]);
    const unfollowed = { topics: [], unfollowed: [TOPIC] };
    expect(savedRemovals(out).get(REQUEST.eventId)?.state).toBe("taken-out");
    expect(savedFollows(out).state).toEqual(unfollowed);
    expect(followChange(savedFollows(out).state, unfollowed)).toBeUndefined();
    const again = viewOf([followed, ...records, followRecord([TOPIC])]);
    expect(savedFollows(again).state).toEqual({ topics: [TOPIC] });
  });

  test("leaves a topic that the agent asked for by a name that no save holds yet", async () => {
    const saved: HostRecord[] = [followRecord([ISSUE, TOPIC])];
    const writer = createFollowWriter({
      ...followRecords(saved, (batch) => saved.push(...batch)),
      append: async () => {
        throw new Error("the disk is full");
      },
    });
    const list = { topics: [ISSUE, TOPIC], asked: [ISSUE] };
    await expect(writer.save(list)).rejects.toThrow("the disk is full");
    expect(await writer.claim(REQUEST)).toEqual({ ...REQUEST, state: "taken-out" });
    expect(savedFollows(viewOf(saved)).state?.topics).toEqual([ISSUE]);
  });

  test("that a kill cuts in two leaves the topic out and the request open", () => {
    const cut = viewOf([followed, ...records.slice(0, 1)]);
    expect(savedFollows(cut).state?.topics).toEqual([]);
    expect(savedRemovals(cut).size).toBe(0);
  });
});

test.each([404, 503, 401])("the listener's %d to an unfollow confirms nothing", (status) => {
  const details = { method: "POST", url: "http://listener/v1", status, responseBody: "" };
  expect(unfollowRefusal(new EnvoyApiError(details))).toBe("unanswered");
});

test("the listener's 400 to an unfollow is a refusal for good", () => {
  const details = { method: "POST", url: "http://listener/v1", status: 400, responseBody: "" };
  expect(unfollowRefusal(new EnvoyApiError(details))).toHaveProperty("refused");
});
