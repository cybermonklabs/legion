import { describe, expect, test } from "bun:test";
import { NO_ROUTE_MESSAGE_PREFIX } from "@legion/contracts";
import { turn } from "@legion/test-fixtures/fake-clock";
import { until } from "@legion/test-fixtures/wait";
import { keyedLayer } from "../../test/keyed-layer";
import { bearerCredential } from "../bearer";
import { DispatchClient, DispatchServiceError, type UnsubscribeRequest } from "../dispatch-http";
import {
  EnvoyApiError,
  EnvoyNoAnswerError,
  EnvoyStoppingError,
  EnvoyUnansweredError,
  EnvoyUnreachedError,
  roleClaimMayLand,
  type UnsubscribeInput,
} from "../transport";
import { FollowedTopics, removalTopics } from "./followed-topics";
import { FOLLOW_CLOCK_ALLOWANCE_MS } from "./follows";
import {
  type FollowPayload,
  type HostRecord,
  hostRecord,
  projectRecords,
  type RecordView,
} from "./records";
import { BINDING, T0 } from "./records-test-fixtures";
import {
  createFollowWriter,
  createRemovals,
  createRoleHandBacks,
  createTopicTurns,
  type FollowRecords,
  isAskedAfter,
  type Removal,
  type RemovalHost,
  removalClaim,
  removalRequest,
  removeTopics,
  savedRemovals,
  type TopicTurns,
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
const REQUESTED_AT = "2026-12-30T12:00:00Z";
const ASKED = Date.parse(REQUESTED_AT);
const MINUTE_MS = 60_000;
const OTHER_TEAM_TOPIC = "notifications.dispatch.issue.CORE-9.>";
const endedByList = (...topics: readonly string[]) =>
  `A person asked to end this session's subscription to ${topics.join(", ")}. That subscription ` +
  "has ended. This comes from Dispatch's list of requests, since the message about it is no longer " +
  "kept.";

const row = (event_id: string, topics: readonly string[] = [TOPIC]): UnsubscribeRequest => ({
  event_id,
  topics,
  requested_at: REQUESTED_AT,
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

const isFollowedAfter = (turns: TopicTurns, topic: string, askedAt: number): boolean =>
  isAskedAfter(askedAt, turns.lastAskAt(topic));

const followRecords = (
  records: readonly HostRecord[],
  add: (batch: readonly HostRecord[]) => void
): FollowRecords => ({
  binding: BINDING,
  now: () => T0,
  inOrder: (write) => write(),
  saved: async () => savedFollows(viewOf(records)).state,
  current: async () => savedFollows(viewOf(records)),
  append: async (batch) => add(batch),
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
  const turns = createTopicTurns();
  const topicsOfAgent = new FollowedTopics();
  const followed: Set<string> = topicsOfAgent;
  const owed = new Set<string>();
  const pauses: { readonly ms: number; readonly end: () => void }[] = [];
  const stopping = new AbortController();
  const answers = {
    unfollow: async (): Promise<UnfollowAnswer> => "committed",
    open: async (): Promise<readonly UnsubscribeRequest[]> => [],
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
  const { claim } = createFollowWriter(followRecords(records, saves), turns.lastAskAt);
  const host: RemovalHost = {
    sessionID: BINDING.sessionId,
    signal: stopping.signal,
    dispatch: async () => ({
      unsubscribeRequests: async () => {
        steps.push("list");
        return await answers.open();
      },
      reportUnsubscribeRequest: async (_session, eventId) => {
        steps.push(`report ${eventId}`);
        await answers.report();
      },
    }),
    followed: topicsOfAgent,
    turns,
    isFollowed: (topic) => followed.has(topic),
    lastAskAt: turns.lastAskAt,
    async cleared(topics) {
      for (const topic of topics) owed.delete(topic);
    },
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
  const follow = (topic: string, at = 1): void => {
    followed.add(topic);
    turns.follow([topic], at);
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
    turns,
    owed,
    pauses,
    answers,
    clock,
    stopping,
  };
}

function servedBy(
  { host }: ReturnType<typeof removalHost>,
  open: UnsubscribeRequest[],
  perPage: number
) {
  const list = `/api/internal/agents/${BINDING.sessionId}/unsubscribe-requests`;
  const calls: string[] = [];
  const landed: string[] = [];
  const missing = new Set<"list" | "report">();
  const answer = async (input: string | URL | Request, init?: RequestInit): Promise<Response> => {
    const { pathname, searchParams } = new URL(String(input));
    const method = init?.method ?? "GET";
    const reported = pathname.startsWith(`${list}/`)
      ? pathname.slice(list.length + 1, -"/report".length)
      : undefined;
    calls.push(reported === undefined ? "list" : `report ${reported}`);
    const isServed =
      method === "GET"
        ? pathname === list && !missing.has("list")
        : pathname === `${list}/${reported}/report` && !missing.has("report");
    if (!isServed) {
      const error = `${NO_ROUTE_MESSAGE_PREFIX}${method} ${pathname}`;
      return Response.json({ code: "NO_ROUTE", error }, { status: 404 });
    }
    if (reported !== undefined) {
      const at = open.findIndex(({ event_id }) => event_id === reported);
      open.splice(at, 1);
      landed.push(reported);
      return new Response(null, { status: 204 });
    }
    const from = open.findIndex(({ event_id }) => event_id === searchParams.get("page_token")) + 1;
    const items = open.slice(from, from + perPage);
    const last = items.at(-1)?.event_id;
    const next =
      from + perPage < open.length
        ? `${list}?limit=${searchParams.get("limit")}&page_token=${last}`
        : null;
    return Response.json({ items, total: open.length, next });
  };
  const dispatch = async () =>
    new DispatchClient(
      "http://dispatch.test",
      bearerCredential("test"),
      keyedLayer(answer) as typeof fetch,
      { retryNoRoute: false }
    );
  return { host: { ...host, dispatch }, calls, landed, missing };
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

  test("leaves a follow that was made and saved while the request waited for its own save, here and in the records", async () => {
    const f = removalHost();
    const { claim } = f.host;
    f.follow(TOPIC);
    await createRemovals({
      ...f.host,
      claim: async (request, isKept) => {
        f.follow(TOPIC);
        return await claim(request, isKept);
      },
    }).carryOut(REQUEST);
    expect(f.followed).toEqual(new Set([TOPIC]));
    expect(savedFollows(viewOf(f.records)).state?.topics).toEqual([TOPIC]);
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

  test("of the wide form counts as an unfollow of a topic whose own name another process of the session dropped", async () => {
    const f = removalHost();
    f.ask(ISSUE);
    f.follow(TOPIC);
    const dropped = {
      operation: "change",
      added: {},
      removed: { topics: [ISSUE], asked: [ISSUE] },
    } as const;
    f.records.push(hostRecord(BINDING, "follow-change", dropped, T0));
    expect(isFollowedAfter(f.turns, ISSUE, -HOUR_MS)).toBe(true);
    await createRemovals(f.host).carryOut(REQUEST);
    expect(f.followed).toEqual(new Set());
    expect(isFollowedAfter(f.turns, ISSUE, -HOUR_MS)).toBe(false);
  });

  test.each([
    ["first took its wide form", true],
    ["comes alone", false],
  ] as const)(
    "leaves a topic that another process of the session named and that was followed after it, where a request %s",
    async (_, isAfterTheWideForm) => {
      const f = removalHost();
      f.follow(ISSUE);
      f.follow(TOPIC);
      f.records.push(followRecord([], [ISSUE]));
      const removals = createRemovals(f.host);
      if (isAfterTheWideForm) await removals.carryOut({ ...REQUEST, askedAt: HOUR_MS });
      await removals.carryOut({ eventId: "dispatch-8", topics: [ISSUE], askedAt: -HOUR_MS });
      expect(f.followed).toEqual(new Set(isAfterTheWideForm ? [ISSUE] : [ISSUE, TOPIC]));
    }
  );

  test("overtakes a follow that waits, during its save for each topic and after it for those that it ended", async () => {
    const f = removalHost();
    f.records.push(followRecord([ISSUE, TOPIC], [ISSUE]));
    const waiting = f.turns.wait([TOPIC], ASKED);
    const overtaken = () => [ISSUE, TOPIC].map(waiting.isOvertaken);
    const { claim } = f.host;
    const during: boolean[][] = [];
    await createRemovals({
      ...f.host,
      claim: async (...asked) => {
        during.push(overtaken());
        return await claim(...asked);
      },
    }).carryOut(REQUEST);
    expect({ during, after: overtaken() }).toEqual({
      during: [[true, true]],
      after: [false, true],
    });
  });

  test("overtakes no follow that was asked for after the request and waits, during its save or after it", async () => {
    const f = removalHost();
    f.follow(TOPIC, ASKED - 10 * MINUTE_MS);
    const waiting = f.turns.wait([TOPIC], ASKED + 3_000);
    const { claim } = f.host;
    const during: boolean[] = [];
    await createRemovals({
      ...f.host,
      claim: async (...asked) => {
        during.push(waiting.isOvertaken(TOPIC));
        return await claim(...asked);
      },
    }).carryOut({ ...REQUEST, askedAt: ASKED });
    expect({ during, after: waiting.isOvertaken(TOPIC) }).toEqual({
      during: [false],
      after: false,
    });
  });

  test("waits for its save while an unsubscribe of its topic is answered: that call's debt is cleared, and only an older follow is overtaken", async () => {
    const f = removalHost();
    f.owed.add(TOPIC);
    const answer = Promise.withResolvers<UnfollowAnswer>();
    const saved = Promise.withResolvers<void>();
    const { claim } = f.host;
    const removals = createRemovals({
      ...f.host,
      claim: async (...asked) => {
        await saved.promise;
        return await claim(...asked);
      },
    });
    f.turns.remove([TOPIC]);
    const unsubscribing = removeTopics(f.turns, {
      topics: [TOPIC],
      isFollowed: (topic) => f.followed.has(topic),
      send: () => answer.promise,
      cleared: f.host.cleared,
    });
    const older = f.turns.wait([TOPIC], ASKED);
    const carried = removals.carryOut(REQUEST);
    await settled();
    const newer = f.turns.wait([TOPIC], ASKED);
    const overtaken = () => [older, newer].map(({ isOvertaken }) => isOvertaken(TOPIC));

    answer.resolve("committed");
    await unsubscribing;
    expect({ owed: [...f.owed], overtaken: overtaken() }).toEqual({
      owed: [],
      overtaken: [true, false],
    });
    f.follow(TOPIC);
    newer.end();
    saved.resolve();
    await carried;
    expect({ followed: [...f.followed], overtaken: overtaken() }).toEqual({
      followed: [TOPIC],
      overtaken: [false, false],
    });
  });

  test("whose save failed leaves the time of a follow, and a follow that waits", async () => {
    const f = removalHost();
    f.follow(TOPIC, ASKED);
    const waiting = f.turns.wait([ISSUE], ASKED);
    const removals = createRemovals({
      ...f.host,
      claim: async () => {
        throw new Error("the records did not answer");
      },
    });
    await expect(removals.carryOut(REQUEST)).rejects.toThrow("the records did not answer");
    expect(isFollowedAfter(f.turns, TOPIC, ASKED - HOUR_MS)).toBe(true);
    expect(waiting.isOvertaken(ISSUE)).toBe(false);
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

  test("that another process of the session carried out leaves the time of a follow that the records hold again, so an older request leaves it too", async () => {
    const first = removalHost();
    const second = removalHost(undefined, first.records);
    for (const { follow } of [first, second]) follow(TOPIC);
    const request = { ...REQUEST, askedAt: HOUR_MS };
    await createRemovals(first.host).carryOut(request);
    first.follow(TOPIC);
    const waiting = second.turns.wait([TOPIC], -HOUR_MS);
    const during: boolean[] = [];
    const { claim } = second.host;
    const removals = createRemovals({
      ...second.host,
      claim: async (...asked) => {
        during.push(waiting.isOvertaken(TOPIC));
        return await claim(...asked);
      },
    });
    await removals.carryOut(request);
    const overtaken = [...during, waiting.isOvertaken(TOPIC)];
    waiting.end();
    await removals.carryOut({ eventId: "dispatch-8", topics: [TOPIC], askedAt: -HOUR_MS });
    expect({ overtaken, followed: [...second.followed] }).toEqual({
      overtaken: [true, false],
      followed: [TOPIC],
    });
  });

  describe("is judged at the newest ask that the records hold", () => {
    const at = { own: T0, request: T0 + 10 * MINUTE_MS, other: T0 + 20 * MINUTE_MS };
    const besideAnother = (otherAsksAt: number) => {
      const f = removalHost();
      f.clock.now = T0 + HOUR_MS;
      f.follow(TOPIC, at.own);
      f.records.push(
        hostRecord(
          BINDING,
          "follow-change",
          {
            operation: "change",
            added: { topics: [OTHER_TOPIC], asked: [OTHER_TOPIC] },
            removed: {},
          },
          otherAsksAt
        )
      );
      return f;
    };
    const carriesOut = async (f: ReturnType<typeof removalHost>): Promise<readonly string[]> => {
      await createRemovals(f.host).carryOut({ ...REQUEST, askedAt: at.request });
      return savedFollows(viewOf(f.records)).state?.topics ?? [];
    };

    test("so one of another process since keeps the topic, which this process has not read", async () => {
      const f = besideAnother(at.other);
      expect(await carriesOut(f)).toEqual([TOPIC, OTHER_TOPIC]);
      expect([...f.followed]).toEqual([TOPIC]);
    });

    test("so one of another process from before it does not", async () => {
      expect(await carriesOut(besideAnother(at.request - MINUTE_MS))).toEqual([]);
    });

    test.each([
      ["before", "stays", -MINUTE_MS, [TOPIC, OTHER_TOPIC]],
      ["after", "ends", MINUTE_MS, []],
    ] as const)(
      "so where that ask is ahead of the clock, a topic that the person asks to end %s this process began %s",
      async (_when, _what, offset, topics) => {
        const f = besideAnother(T0 + 2 * HOUR_MS);
        const removals = createRemovals(f.host);
        const askedAt = f.clock.now + offset;
        f.clock.now += 10 * MINUTE_MS;
        await removals.carryOut({ ...REQUEST, askedAt });
        expect(savedFollows(viewOf(f.records)).state?.topics ?? []).toEqual([...topics]);
      }
    );

    test("so one of this process does not that a newer one followed after the clock was set back", async () => {
      const f = besideAnother(at.other);
      for (const askedAt of [at.other, at.own]) {
        const waiting = f.turns.wait([TOPIC], askedAt);
        f.turns.follow([TOPIC], askedAt, waiting.turn);
        waiting.end();
      }
      expect(await carriesOut(f)).toEqual([]);
    });

    test("so one of another process keeps the topic also while an older ask of this process waits", async () => {
      const f = besideAnother(at.other);
      const waiting = f.turns.wait([TOPIC], at.own);
      expect(await carriesOut(f)).toEqual([TOPIC, OTHER_TOPIC]);
      expect(waiting.isOvertaken(TOPIC)).toBe(false);
      waiting.end();
    });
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

  test.each(["as a message", "in Dispatch's list"] as const)(
    "that comes %s after its topic was followed again ends only what was followed before it",
    async (how) => {
      const f = removalHost();
      f.follow(TOPIC, ASKED - 10 * MINUTE_MS);
      f.follow(ISSUE, ASKED + 10 * MINUTE_MS);
      const removals = createRemovals(f.host);
      if (how === "as a message") await removals.carryOut({ ...REQUEST, askedAt: ASKED });
      else {
        f.answers.open = async () => [row(REQUEST.eventId)];
        removals.start();
      }
      await settled();
      expect([...f.followed]).toEqual([ISSUE]);
      expect(savedFollows(viewOf(f.records)).state?.topics).toEqual([ISSUE]);
      expect(f.store.get(REQUEST.eventId)?.topics).toEqual([TOPIC, OTHER_TOPIC]);
      expect(f.steps.filter((step) => step.startsWith("unfollow"))).toEqual([
        `unfollow ${TOPIC} ${OTHER_TOPIC}`,
      ]);
      expect(reports(f.steps)).toEqual(["report dispatch-7"]);
    }
  );

  test("whose topics were all followed after it is reported, and the listener is not asked", async () => {
    const f = removalHost();
    for (const topic of [ISSUE, TOPIC]) f.follow(topic, ASKED + 10 * MINUTE_MS);
    await createRemovals(f.host).carryOut({ ...REQUEST, askedAt: ASKED });
    await settled();
    expect([...f.followed]).toEqual([ISSUE, TOPIC]);
    expect(savedFollows(viewOf(f.records)).state?.topics).toEqual([ISSUE, TOPIC]);
    expect(f.steps).toEqual([
      "dispatch-7 taken-out",
      "dispatch-7 committed",
      "report dispatch-7",
      "dispatch-7 reported",
    ]);
  });

  test("that is newer than the follow still takes it, after a start adopted the topic's other spelling with no time", async () => {
    const f = removalHost();
    f.follow(TOPIC, ASKED - 10 * MINUTE_MS);
    f.follow(OTHER_TOPIC, 0);
    await createRemovals(f.host).carryOut({ ...REQUEST, askedAt: ASKED });
    await settled();
    expect([...f.followed]).toEqual([]);
    expect(f.steps.filter((step) => step.startsWith("unfollow"))).toEqual([UNFOLLOW]);
  });

  test("leaves a follow that was made while its save waited", async () => {
    const f = removalHost();
    const { claim } = f.host;
    const saved = Promise.withResolvers<void>();
    f.follow(TOPIC);
    const carried = createRemovals({
      ...f.host,
      claim: async (removal) => {
        const earlier = await claim(removal);
        await saved.promise;
        return earlier;
      },
    }).carryOut(REQUEST);
    await settled();
    f.follow(TOPIC);
    saved.resolve();
    await carried;
    await settled();
    expect([...f.followed]).toEqual([TOPIC]);
    expect(savedFollows(viewOf(f.records)).state?.topics).toEqual([TOPIC]);
  });

  test("whose answer comes late clears no debt that a newer unfollow left", async () => {
    const f = removalHost();
    const answer = Promise.withResolvers<UnfollowAnswer>();
    f.answers.unfollow = () => answer.promise;
    f.follow(TOPIC);
    await createRemovals(f.host).carryOut(REQUEST);
    await settled();
    f.follow(TOPIC);
    f.turns.remove([TOPIC]);
    f.followed.delete(TOPIC);
    f.owed.add(TOPIC);
    answer.resolve("committed");
    await settled();
    expect([...f.owed]).toEqual([TOPIC]);
    expect(reports(f.steps)).toEqual(["report dispatch-7"]);
  });

  test("whose repeat is answered clears the debt of an unfollow from before that repeat", async () => {
    const f = removalHost();
    f.answers.unfollow = async () => "unanswered";
    f.follow(TOPIC);
    await createRemovals(f.host).carryOut(REQUEST);
    await settled();
    f.follow(TOPIC);
    f.turns.remove([TOPIC]);
    f.followed.delete(TOPIC);
    f.owed.add(TOPIC);
    f.answers.unfollow = async () => "committed";
    f.pauses[0]?.end();
    await settled();
    expect([...f.owed]).toEqual([]);
    expect(reports(f.steps)).toEqual(["report dispatch-7"]);
  });

  test("waits until the start has brought the follows back, and the question for requests does not", async () => {
    const other = "notifications.dispatch.issue.CORE-3.message";
    const f = removalHost(
      new Map([["dispatch-6", { eventId: "dispatch-6", topics: [other], state: "taken-out" }]])
    );
    const back = Promise.withResolvers<void>();
    f.answers.open = async () => [row(REQUEST.eventId)];
    createRemovals({ ...f.host, followsBack: back.promise }, f.store).start();
    await settled();
    expect(f.steps).toEqual(["list"]);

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
      expect(f.steps).toEqual(["list", ...(what === "the save" ? ["dispatch-7 taken-out"] : [])]);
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

  test("that goes on after a kill leaves a follow that waits for its turn", async () => {
    const f = removalHost(new Map([[REQUEST.eventId, { ...REQUEST, state: "taken-out" }]]));
    const waiting = f.turns.wait([TOPIC], 1);
    createRemovals(f.host, f.store).start();
    await settled();
    expect(waiting.isOvertaken(TOPIC)).toBe(false);
    expect(reports(f.steps)).toEqual(["report dispatch-7"]);
  });

  test("of the wide form leaves the turn of a follow that waits and names the topic itself", async () => {
    const f = removalHost();
    f.ask(TOPIC);
    const waiting = f.turns.wait([OTHER_ISSUE], ASKED);
    await createRemovals(f.host).carryOut(REQUEST);
    await settled();
    expect(waiting.isOvertaken(ISSUE)).toBe(false);
    expect([...f.followed]).toEqual([]);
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
    ["a Dispatch without the address", refusal(404, "NO_ROUTE"), "committed", 1],
    ["a Dispatch whose route has ended", refusal(410, "API_ROUTE_ENDED"), "committed", 1],
    ["a request that is not known", refusal(404, "UNSUBSCRIBE_REQUEST_NOT_FOUND"), "reported", 0],
    ["another session's credential", refusal(403, "SESSION_SCOPE"), "committed", 0],
    [
      "another session's credential, in the code of every new address",
      refusal(403, "ACTOR_SESSION_MISMATCH"),
      "committed",
      0,
    ],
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
    expect(f.steps).toEqual(["list", "report dispatch-7"]);
    expect(f.followed).toEqual(new Set([TOPIC]));
  });
});

describe("the question for open requests", () => {
  test("reads every page before the first report, and reports each request once", async () => {
    const f = removalHost();
    const ids = Array.from({ length: 6 }, (_, n) => `dispatch-${n}`);
    const served = servedBy(
      f,
      ids.map((id) => row(id)),
      2
    );
    createRemovals(
      served.host,
      new Map([["dispatch-0", { eventId: "dispatch-0", topics: [TOPIC], state: "committed" }]])
    ).start();
    await until("each request to be reported", () =>
      ids.every((id) => f.store.get(id)?.state === "reported")
    );
    const first = served.calls.indexOf("list");
    expect(served.calls.slice(first, first + 3)).toEqual(["list", "list", "list"]);
    expect(served.calls.filter((call) => call === "list")).toHaveLength(3);
    expect(served.landed.toSorted()).toEqual(ids);
  });

  test("goes again after a Dispatch without the address, and its request then ends and is reported once", async () => {
    const f = removalHost();
    f.follow(TOPIC);
    const served = servedBy(f, [row(REQUEST.eventId)], 200);
    served.missing.add("list");
    createRemovals(served.host).start();
    await until("the next question to wait", () => f.pauses.length === 1);
    expect([...f.followed]).toEqual([TOPIC]);
    expect(f.store.size).toBe(0);

    served.missing.clear();
    f.pauses[0]?.end();
    await until("the report", () => f.store.get(REQUEST.eventId)?.state === "reported");
    expect([...f.followed]).toEqual([]);
    expect(served.calls).toEqual(["list", "list", "report dispatch-7"]);
  });

  test("leaves a report that meets a Dispatch without the address owed, until one takes it once", async () => {
    const f = removalHost();
    f.follow(TOPIC);
    const served = servedBy(f, [row(REQUEST.eventId)], 200);
    served.missing.add("report");
    createRemovals(served.host).start();
    await until("the next report to wait", () => f.pauses.length === 1);
    expect(f.store.get(REQUEST.eventId)?.state).toBe("committed");
    expect(served.landed).toEqual([]);

    served.missing.clear();
    f.pauses[0]?.end();
    await until("the report", () => f.store.get(REQUEST.eventId)?.state === "reported");
    expect(served.landed).toEqual(["dispatch-7"]);
    expect(f.steps.filter((step) => step.startsWith("unfollow"))).toHaveLength(1);
  });

  test.each(["SESSION_SCOPE", "ACTOR_SESSION_MISMATCH"])(
    "ends at %s, which the log tells, and a later one brings the request",
    async (code) => {
      const f = removalHost();
      f.answers.open = async () => {
        throw refusal(403, code);
      };
      const removals = createRemovals(f.host);
      removals.start();
      await settled();
      expect(f.pauses).toEqual([]);
      expect(f.steps).toEqual([
        "list",
        `log Dispatch refused to list the unsubscribe requests: ${code}`,
      ]);
      f.answers.open = async () => [row(REQUEST.eventId)];
      removals.ask();
      await settled();
      expect(f.store.get(REQUEST.eventId)?.state).toBe("reported");
    }
  );

  test("brings a request whose time is Go's empty time, which ends a follow as one without a time does", async () => {
    const f = removalHost();
    f.follow(TOPIC, ASKED);
    const open = { ...row(REQUEST.eventId), requested_at: "0001-01-01T00:00:00Z" };
    f.answers.open = async () => [open];
    createRemovals(f.host).ask();
    await settled();
    expect(f.followed).toEqual(new Set());
    expect(reports(f.steps)).toEqual(["report dispatch-7"]);
  });

  test.each([
    [
      "73 hours ago, so its message is gone, names",
      REQUESTED_AT,
      [`tell ended.dispatch-7 ${endedByList(TOPIC)}`],
    ],
    [
      "at no known time, names",
      "0001-01-01T00:00:00Z",
      [`tell ended.dispatch-7 ${endedByList(TOPIC)}`],
    ],
    ["an hour ago, so its message still comes, leaves", "2027-01-02T12:00:00Z", []],
  ] as const)(
    "that finds a request made %s to the agent the topic that it ended, once",
    async (_, requested_at, words) => {
      const f = removalHost();
      f.follow(TOPIC, ASKED - MINUTE_MS);
      f.clock.now = ASKED + 73 * HOUR_MS;
      f.answers.open = async () => [
        { ...row(REQUEST.eventId, [TOPIC, OTHER_TEAM_TOPIC]), requested_at },
      ];
      const removals = createRemovals(f.host);
      removals.ask();
      await settled();
      removals.ask();
      await settled();
      createRemovals(f.host, f.store).start();
      await settled();
      expect(f.followed).toEqual(new Set());
      expect(told(f.steps)).toEqual([...words]);
    }
  );

  test("that finds an old request names each topic that it ended in one line to the agent", async () => {
    const f = removalHost();
    const topics = [TOPIC, OTHER_TEAM_TOPIC];
    for (const topic of topics) f.follow(topic, ASKED - MINUTE_MS);
    f.clock.now = ASKED + 73 * HOUR_MS;
    f.answers.open = async () => [row(REQUEST.eventId, topics)];
    createRemovals(f.host).ask();
    await settled();
    expect(f.followed).toEqual(new Set());
    expect(told(f.steps)).toEqual([`tell ended.dispatch-7 ${endedByList(...topics)}`]);
  });

  test("that finds an old request tells the agent nothing where the topic was followed after it, or was not followed", async () => {
    const f = removalHost();
    f.clock.now = ASKED + 73 * HOUR_MS;
    f.answers.open = async () => [row(REQUEST.eventId)];
    createRemovals(f.host).ask();
    await settled();
    f.follow(TOPIC, ASKED + HOUR_MS);
    f.answers.open = async () => [row("dispatch-8")];
    createRemovals(f.host).ask();
    await settled();
    expect(f.followed).toEqual(new Set([TOPIC]));
    expect(told(f.steps)).toEqual([]);
  });

  test("goes again at growing times, at most once an hour, until Dispatch answers", async () => {
    const f = removalHost();
    f.answers.open = async () => {
      throw refusal(404, "NO_ROUTE");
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
    expect(f.steps).toEqual(["list"]);
    f.clock.now = 72 * HOUR_MS;
    removals.connected();
    await settled();
    expect(f.steps).toEqual(["list", "list"]);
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
    removalRequest({ data: raw, storedAtMs: ASKED }, sessionID, (line) => logged.push(line));
  expect(requestIn(event({}))).toEqual({ ...REQUEST, askedAt: ASKED });
  expect(requestIn(event({ reported: true }))).toBeUndefined();
  expect(requestIn(event({}), "another session")).toBeUndefined();
  expect(logged).toEqual([]);

  const { event_id: _, ...unnamed } = JSON.parse(event({}));
  expect(requestIn(JSON.stringify(unnamed))).toBeUndefined();
  expect(logged).toEqual([expect.stringContaining(TOPIC)]);
});

test.each([
  ["Dispatch's own time", "2026-12-30T11:00:00.250Z", ASKED - HOUR_MS + 250],
  ["the frame's stored time where Dispatch names none", undefined, ASKED],
  ["the frame's stored time where Dispatch's cannot be read", "yesterday", ASKED],
  ["the frame's stored time where Dispatch's is Go's empty time", "0001-01-01T00:00:00Z", ASKED],
] as const)("a removal event was asked at %s", (_, created_at, askedAt) => {
  const data = JSON.stringify({
    event_id: "dispatch-7",
    source: "dispatch",
    payload: JSON.stringify({
      type: "subscription.removed",
      issue_key: "CORE-2",
      created_at,
      actor: { kind: "user", id: "alice" },
      payload: {
        session_id: BINDING.sessionId,
        by: { kind: "user", id: "alice" },
        topics: [TOPIC],
      },
    }),
  });
  const request = removalRequest({ data, storedAtMs: ASKED }, BINDING.sessionId, () => undefined);
  expect(request).toEqual({ ...REQUEST, askedAt });
});

test("the topics of a removal are named once each, with the base of a wildcard and both spellings", () => {
  expect(removalTopics(["dispatch.issue.CORE-2.>", OTHER_ISSUE])).toEqual([
    ISSUE,
    TOPIC,
    OTHER_ISSUE,
    OTHER_TOPIC,
  ]);
  expect(removalTopics([TEAM])).toEqual([TEAM]);
  expect(removalTopics([])).toEqual([]);
});

describe("a session's own removal", () => {
  function ownRemoval(turns: TopicTurns, topics: readonly string[]) {
    const followed = new Set<string>();
    const sent: (readonly string[])[] = [];
    const cleared: (readonly string[])[] = [];
    const answer = Promise.withResolvers<UnfollowAnswer>();
    const ask = (shortKeys?: readonly string[]) => {
      turns.remove(topics);
      return removeTopics(turns, {
        topics,
        ...(shortKeys === undefined ? {} : { shortKeys }),
        isFollowed: (topic) => followed.has(topic),
        send: (left) => {
          sent.push(left);
          return answer.promise;
        },
        cleared: async (left) => {
          cleared.push(left);
        },
      });
    };
    return { followed, sent, cleared, answer, ask };
  }

  test("sends exactly what is not followed, says what went and what stayed, and clears its debt", async () => {
    const f = ownRemoval(createTopicTurns(), [ISSUE, TOPIC, TEAM]);
    f.followed.add(OTHER_ISSUE);
    const removing = f.ask();
    expect(f.sent).toEqual([[TOPIC, TEAM]]);
    expect(f.cleared).toEqual([]);
    f.answer.resolve("committed");
    expect(await removing).toEqual({ went: [TOPIC, TEAM], stayed: [ISSUE], answer: "committed" });
    expect(f.cleared).toEqual([[TOPIC, TEAM]]);
  });

  test("with nothing left sends nothing, and one that names a raw key of the row does", async () => {
    const f = ownRemoval(createTopicTurns(), [TEAM]);
    f.followed.add(TEAM);
    f.answer.resolve("committed");
    expect(await f.ask()).toEqual({ went: [], stayed: [TEAM], answer: "committed" });
    expect(f.sent).toEqual([]);
    await f.ask(["team.alpha"]);
    expect(f.sent).toEqual([[]]);
  });

  test.each([
    ["unanswered", async () => "unanswered" as const],
    ["refused", async () => ({ refused: "the topic is locked" })],
  ])("that the listener left %s keeps its debt", async (_, answered) => {
    const f = ownRemoval(createTopicTurns(), [TEAM]);
    f.answer.resolve(await answered());
    expect((await f.ask()).answer).toEqual(await answered());
    expect(f.cleared).toEqual([]);
  });

  test.each([
    ["followed again", (turns: TopicTurns) => turns.follow([OTHER_ISSUE])],
    [
      "followed and removed again",
      (turns: TopicTurns) => {
        turns.follow([ISSUE]);
        turns.remove([OTHER_ISSUE]);
      },
    ],
  ] as const)("clears nothing of a topic that was %s before its answer", async (_, newer) => {
    const turns = createTopicTurns();
    const f = ownRemoval(turns, [ISSUE, TEAM]);
    const removing = f.ask();
    newer(turns);
    f.answer.resolve("committed");
    await removing;
    expect(f.cleared).toEqual([[TEAM]]);
  });

  test("clears the debt of a topic for which a newer follow only waits, also where that follow is given up", async () => {
    for (const givesUp of [false, true]) {
      const turns = createTopicTurns();
      const f = ownRemoval(turns, [ISSUE, TEAM]);
      const removing = f.ask();
      const waiting = turns.wait([OTHER_ISSUE], ASKED);
      if (givesUp) waiting.end();
      f.answer.resolve("committed");
      await removing;
      expect(f.cleared).toEqual([[ISSUE, TEAM]]);
    }
  });

  test("keeps the debt of a topic that the call left out for a follow that waits", async () => {
    const turns = createTopicTurns();
    const f = ownRemoval(turns, [ISSUE, TEAM]);
    turns.wait([ISSUE], ASKED);
    f.followed.add(ISSUE);
    f.answer.resolve("committed");
    expect(await f.ask()).toMatchObject({ went: [TEAM], stayed: [ISSUE] });
    expect(f.cleared).toEqual([[TEAM]]);
  });

  test("clears its debt though the same topic was removed once more before its answer", async () => {
    const turns = createTopicTurns();
    const f = ownRemoval(turns, [ISSUE, TEAM]);
    const removing = f.ask();
    turns.remove([OTHER_ISSUE]);
    f.answer.resolve("committed");
    await removing;
    expect(f.cleared).toEqual([[ISSUE, TEAM]]);
  });
});

test.each([
  [ISSUE, OTHER_ISSUE],
  [OTHER_ISSUE, ISSUE],
])("a follow in one spelling is the newest wish for the other one: %s", (follow, other) => {
  const turns = createTopicTurns();
  const removal = turns.remove([other]);
  expect(turns.isFollowedAgain(follow, removal)).toBe(false);
  turns.follow([follow], ASKED);
  expect(turns.isFollowedAgain(other, removal)).toBe(true);
  expect(isFollowedAfter(turns, other, ASKED - MINUTE_MS)).toBe(true);
  expect(isFollowedAfter(turns, other, ASKED)).toBe(false);
  turns.remove([follow]);
  expect(turns.isFollowedAgain(other, removal)).toBe(true);
  expect(isFollowedAfter(turns, other, ASKED - MINUTE_MS)).toBe(false);
});

test.each([
  ["no call for it was lost", undefined, []],
  ["one was lost before its removal", -1_000, [TEAM]],
  ["one was lost after its removal was asked for", 1_000, [TEAM]],
  ["one was lost so long before its removal that it cannot arrive after it", -20_000, []],
])(
  "a removed topic on the row is the work of a late call only where one can still arrive: %s",
  (_case, lostAt, named) => {
    const clock = { now: ASKED };
    const turns = createTopicTurns(() => clock.now);
    turns.follow([TEAM]);
    for (const at of [-20_000, -1_000, 0, 1_000]) {
      clock.now = ASKED + at;
      if (at === lostAt) turns.expectLateCall("", [TEAM]);
      if (at === 0) turns.remove([TEAM]);
    }
    clock.now = ASKED + MINUTE_MS;
    expect(turns.returned([TEAM])).toEqual(named);
  }
);

test("a removed topic that the row holds again is named once, when no call from before the removal can still arrive, and not where it is followed again or a follow of it waits", () => {
  const clock = { now: ASKED };
  const turns = createTopicTurns(() => clock.now);
  const waits = "notifications.team.waits";
  const row = [
    ISSUE,
    TEAM,
    waits,
    "notifications.team.never-removed",
    "notifications.role.reviewer",
  ];
  turns.expectLateCall("", row);
  turns.remove([OTHER_ISSUE, TEAM, waits, "notifications.role.reviewer"]);
  const early = turns.returned(row);
  turns.follow([TEAM], ASKED);
  turns.wait([waits], ASKED);
  clock.now += 20_000;
  const topics = turns.returned(row);
  const turn = turns.newest();
  expect({ early, topics, again: turns.returned(row) }).toEqual({
    early: [],
    topics: [ISSUE],
    again: [],
  });
  expect(turns.isFollowedAgain(ISSUE, turn)).toBe(false);
  turns.follow([ISSUE], clock.now);
  expect(turns.isFollowedAgain(ISSUE, turn)).toBe(true);
});

test("a follow that waits for its turn stands over an older removal, is overtaken by a newer one, and leaves nothing behind", () => {
  const turns = createTopicTurns();
  turns.remove([ISSUE]);
  const waiting = turns.wait([ISSUE], ASKED);
  const seen = () => [turns.isAwaited(OTHER_ISSUE), waiting.isOvertaken(OTHER_ISSUE)];
  expect(seen()).toEqual([true, false]);
  turns.remove([OTHER_ISSUE]);
  expect(seen()).toEqual([false, true]);
  waiting.end();
  expect(seen()).toEqual([false, true]);
});

test("a removal that ends after a newer one of its topic leaves the newer one's number", () => {
  const turns = createTopicTurns();
  const older = turns.waitToRemove([TOPIC, TEAM]);
  const waiting = turns.wait([TOPIC, TEAM], ASKED);
  const newer = turns.waitToRemove([TOPIC]);
  newer.end([TOPIC]);
  older.end([TOPIC, TEAM]);
  expect([TOPIC, TEAM].map(waiting.isOvertaken)).toEqual([true, false]);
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

  test.each([
    ["was asked for", T0 - HOUR_MS, T0 - HOUR_MS],
    ["is saved, where Dispatch's clock is ahead", T0 + HOUR_MS, T0],
    ["is saved, where it does not say when it was asked for", undefined, T0],
  ])("ends its topics at the time at which it %s", async (_when, askedAt, leftAt) => {
    const saved: HostRecord[] = [followed];
    const records = followRecords(saved, (batch) => saved.push(...batch));
    await createFollowWriter(records, () => undefined).claim({ ...REQUEST, askedAt });
    expect(savedFollows(viewOf(saved)).leftAt.get(TOPIC)).toBe(leftAt);
    expect(saved.at(-1)).toMatchObject({ kind: "removal", recordedAt: T0 });
  });

  test("leaves a topic that the agent asked for by a name that no save holds yet", async () => {
    const saved: HostRecord[] = [followRecord([ISSUE, TOPIC])];
    const writer = createFollowWriter(
      {
        ...followRecords(saved, (batch) => saved.push(...batch)),
        append: async () => {
          throw new Error("the disk is full");
        },
      },
      () => undefined
    );
    const list = { topics: [ISSUE, TOPIC], asked: [ISSUE] };
    await expect(writer.save(list)).rejects.toThrow("the disk is full");
    expect(await writer.claim(REQUEST)).toEqual({
      eventId: REQUEST.eventId,
      topics: [TOPIC, OTHER_TOPIC],
      state: "taken-out",
    });
    expect(savedFollows(viewOf(saved)).state?.topics).toEqual([ISSUE]);
  });

  test("that a kill cuts in two leaves the topic out and the request open", () => {
    const cut = viewOf([followed, ...records.slice(0, 1)]);
    expect(savedFollows(cut).state?.topics).toEqual([]);
    expect(savedRemovals(cut).size).toBe(0);
  });
});

describe("the save of a list beside another process of the session", () => {
  function beside(...topics: readonly string[]) {
    const asks = new Map<string, number>();
    const saved: HostRecord[] = [followRecord(topics)];
    let writes: Promise<unknown> = Promise.resolve();
    const writer = createFollowWriter(
      {
        ...followRecords(saved, (batch) => saved.push(...batch)),
        saved: async (known) => known ?? { topics: [...topics] },
        inOrder(write) {
          const written = writes.then(write);
          writes = written;
          return written;
        },
      },
      (topic) => asks.get(topic)
    );
    const read = () => writer.takeChanges(() => ({ topics: [] }));
    const other = (kind: "added" | "removed", topic: string) => {
      const lists = { added: {}, removed: {}, [kind]: { topics: [topic] } };
      const change: FollowPayload = { operation: "change", ...lists };
      saved.push(hostRecord(BINDING, "follow-change", change, T0));
    };
    return {
      asks,
      writer,
      read,
      other,
      saved,
      topics: () => savedFollows(viewOf(saved)).state?.topics,
    };
  }

  test("gives each topic that it keeps from an unsubscribe of the other one the time of its own ask", async () => {
    const { asks, writer, other, saved } = beside(TOPIC, TEAM);
    other("removed", TOPIC);
    other("removed", TEAM);
    asks.set(TOPIC, T0 + 5).set(TEAM, T0 + 2);
    const askedAt = new Map(asks);
    await writer.takeChanges(({ left }) => ({ topics: [...left], asked: [...left], askedAt }));
    const { state, lastAskAt } = savedFollows(viewOf(saved));
    expect(new Set(state?.topics)).toEqual(new Set([TOPIC, TEAM]));
    expect([...askedAt.keys()].map((topic) => lastAskAt.get(topic))).toEqual([T0 + 5, T0 + 2]);
  });

  test("gives a topic the time of its ask also where the process forgets that time before the write", async () => {
    const { asks, writer, saved } = beside();
    asks.set(TOPIC, T0 - 5);
    const saving = writer.save({ topics: [TOPIC], asked: [TOPIC] });
    asks.clear();
    await saving;
    expect(savedFollows(viewOf(saved)).lastAskAt.get(TOPIC)).toBe(T0 - 5);
  });

  test("writes the lines of two asks at once, and a topic that nobody asked for has none", async () => {
    const appends: unknown[] = [];
    const asks = new Map([
      [TOPIC, T0 - 5],
      [OTHER_TOPIC, T0 - 5],
      [TEAM, T0 - 2],
    ]);
    const saved: HostRecord[] = [followRecord([])];
    const records = followRecords(saved, (batch) => {
      appends.push(batch.length);
      saved.push(...batch);
    });
    const listed = "notifications.team.listed";
    const role = "notifications.team.of-a-role";
    asks.set(role, T0 - 2);
    const writer = createFollowWriter(records, (topic) => asks.get(topic));
    const topics = [TOPIC, TEAM, role, listed];
    await writer.save({ topics, asked: [TOPIC, TEAM] });
    const { state, lastAskAt, addedAt } = savedFollows(viewOf(saved));
    expect({
      appends,
      topics: new Set(state?.topics),
      asked: new Set(state?.asked),
      asks: topics.map((topic) => lastAskAt.get(topic)),
      added: addedAt.get(listed),
    }).toEqual({
      appends: [3],
      topics: new Set(topics),
      asked: new Set([TOPIC, TEAM]),
      asks: [T0 - 5, T0 - 2, T0 - 2, undefined],
      added: T0,
    });
  });

  test("gives a name without a known ask no time, and its topic that of the save", async () => {
    const saved: HostRecord[] = [followRecord([])];
    const records = followRecords(saved, (batch) => saved.push(...batch));
    await createFollowWriter(records, () => undefined).save({ topics: [TEAM], asked: [TEAM] });
    const { state, lastAskAt, addedAt } = savedFollows(viewOf(saved));
    expect([state, lastAskAt.get(TEAM), addedAt.get(TEAM)]).toEqual([
      { topics: [TEAM], asked: [TEAM] },
      0,
      T0,
    ]);
  });

  test("gives a topic that comes back the time of its first ask since as the start of its mail, and that of the last one as its ask", async () => {
    const { asks, writer, other, saved } = beside(TOPIC);
    other("removed", TOPIC);
    asks.set(TOPIC, T0 + 6);
    const before = saved.length;
    await writer.takeChanges(({ left }) => ({
      topics: [...left],
      asked: [...left],
      askedAt: new Map([[TOPIC, T0 + 3]]),
    }));
    const { addedAt, lastAskAt } = savedFollows(viewOf(saved));
    expect([saved.length - before, addedAt.get(TOPIC), lastAskAt.get(TOPIC)]).toEqual([
      2,
      T0 + 3,
      T0 + 6,
    ]);
  });

  test("leaves a topic that a read before it finds, where the list was made before that read", async () => {
    const { writer, read, other, topics } = beside(TOPIC);
    other("added", TEAM);
    await Promise.all([read(), writer.save({ topics: [TOPIC, OTHER_TOPIC] })]);
    expect(topics()).toEqual([TOPIC, TEAM, OTHER_TOPIC]);
  });

  test("leaves a topic that the other one left, and followed again after this one read that", async () => {
    const { writer, read, other, topics } = beside(TOPIC, TEAM);
    other("removed", TEAM);
    await read();
    other("added", TEAM);
    await writer.save({ topics: [TOPIC, OTHER_TOPIC] });
    expect(topics()).toEqual([TOPIC, TEAM, OTHER_TOPIC]);
  });

  test("gives each topic that was left the time of its leave, and one without a known time that of the save", async () => {
    const saved: HostRecord[] = [followRecord([TOPIC, OTHER_TOPIC, TEAM])];
    const leaves = new Map([
      [TOPIC, T0 - 5],
      [OTHER_TOPIC, T0 - 2],
      [ISSUE, T0 - 9],
    ]);
    const waits = Promise.withResolvers<void>();
    const writer = createFollowWriter(
      {
        ...followRecords(saved, (batch) => saved.push(...batch)),
        inOrder: async (write) => {
          await waits.promise;
          return await write();
        },
      },
      () => undefined,
      () => new Map(leaves)
    );
    const writing = writer.save({ topics: [ISSUE], unfollowed: [TOPIC] });
    leaves.clear();
    waits.resolve();
    await writing;
    const { state, leftAt, addedAt } = savedFollows(viewOf(saved));
    expect({ state, leftAt, added: addedAt.get(ISSUE) }).toEqual({
      state: { topics: [ISSUE], unfollowed: [TOPIC] },
      leftAt: new Map([
        [TOPIC, T0 - 5],
        [OTHER_TOPIC, T0 - 2],
        [TEAM, T0],
      ]),
      added: T0,
    });
  });

  test("gives its line the time at which the save was asked for, where the save waits", async () => {
    const times: unknown[] = [];
    const turn = Promise.withResolvers<void>();
    let now = T0;
    const writer = createFollowWriter(
      {
        ...followRecords([followRecord([TOPIC])], () => undefined),
        now: () => now,
        inOrder: async (write) => {
          await turn.promise;
          return await write();
        },
        append: async (batch) => times.push(...batch.map(({ recordedAt }) => recordedAt)),
      },
      () => undefined
    );
    const saved = writer.save({ topics: [] });
    now += 5_000;
    turn.resolve();
    await saved;
    expect(times).toEqual([T0]);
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

describe("a role's hand-back", () => {
  const HELD = { role: "CORE.reviewer", sessionID: "ses_a", leftBy: "process-1", epoch: 7 };
  const CALL: UnsubscribeInput = {
    sessionID: "ses_a",
    topics: ["notifications.role.CORE.reviewer"],
    clientInstanceID: "process-1",
    holderEpochs: { "CORE.reviewer": 7 },
  };
  const answered = (status: number, afterUnanswered = false) =>
    new EnvoyApiError(
      { method: "POST", url: "http://listener/v1", status, responseBody: "" },
      { afterUnanswered }
    );
  const timedOut = () => new EnvoyUnansweredError("the listener did not answer");

  function listener(...answers: (Error | undefined)[]) {
    const calls: UnsubscribeInput[] = [];
    const handBacks = createRoleHandBacks(async (input) => {
      calls.push(input);
      const answer = answers.shift();
      if (answer !== undefined) throw answer;
    });
    const send = (handBack = HELD) => handBacks.send(handBack).catch((error: unknown) => error);
    return { calls, handBacks, send };
  }

  test("that got no answer is sent once more, as it was, before the role is claimed again", async () => {
    const lost = timedOut();
    const { calls, handBacks, send } = listener(lost);
    expect(await send()).toBe(lost);
    expect(handBacks.isUnanswered("CORE.reviewer", "ses_a")).toBe(true);
    expect(await handBacks.settle("CORE.reviewer", "ses_a")).toBe(true);
    expect(calls).toEqual([CALL, CALL]);
    expect(handBacks.isUnanswered("CORE.reviewer", "ses_a")).toBe(false);
    expect(await handBacks.settle("CORE.reviewer", "ses_a")).toBe(false);
    expect(calls).toHaveLength(2);
  });

  test("whose claim the listener gave no epoch names none", async () => {
    const { calls, send } = listener();
    const { epoch: _, ...unnumbered } = HELD;
    await send(unnumbered as typeof HELD);
    expect(calls).toEqual([
      { sessionID: "ses_a", topics: CALL.topics, clientInstanceID: "process-1" },
    ]);
  });

  test.each([
    ["no answer", timedOut()],
    ["a 503", answered(503)],
    ["a 408", answered(408)],
    ["a 401", answered(401)],
    ["a 429", answered(429)],
    ["a 429 after a try without an answer", answered(429, true)],
    ["a refusal after a try without an answer", answered(400, true)],
    ["a call that was not sent", new EnvoyNoAnswerError("it waited past its deadline")],
  ])(
    "whose repeat meets %s stays owed, and the claim that waits for it did not land",
    async (_, answer) => {
      const { calls, handBacks, send } = listener(timedOut(), answer);
      await send();
      const failure = await handBacks.settle("CORE.reviewer", "ses_a").catch((error) => error);
      expect(failure).toBeInstanceOf(EnvoyUnreachedError);
      expect(failure.message).toContain("CORE.reviewer");
      expect(failure.message).toContain(answer.message);
      expect(roleClaimMayLand(failure)).toBe(false);
      expect(await handBacks.settle("CORE.reviewer", "ses_a")).toBe(true);
      expect(calls).toEqual([CALL, CALL, CALL]);
    }
  );

  test("whose repeat the listener refuses holds no claim up", async () => {
    const { handBacks, send } = listener(timedOut(), answered(400));
    await send();
    expect(await handBacks.settle("CORE.reviewer", "ses_a")).toBe(true);
    expect(await handBacks.settle("CORE.reviewer", "ses_a")).toBe(false);
  });

  test("whose repeat a stop cuts off ends the claim as the stop does", async () => {
    const stopping = new EnvoyStoppingError("unsubscribe", "POST", "http://listener/v1");
    const { handBacks, send } = listener(timedOut(), stopping);
    await send();
    const settling = handBacks.settle("CORE.reviewer", "ses_a").catch((error: unknown) => error);
    expect(await settling).toBe(stopping);
  });

  test.each([
    ["was answered", undefined],
    ["never reached the listener", new EnvoyUnreachedError("connection refused")],
    ["was refused", answered(400)],
  ])("that %s needs no repeat", async (_, answer) => {
    const { calls, handBacks, send } = listener(answer);
    await send();
    expect(await handBacks.settle("CORE.reviewer", "ses_a")).toBe(false);
    expect(calls).toHaveLength(1);
  });

  test("holds up only the claims of its own role and session, in either spelling of the role", async () => {
    const { calls, handBacks, send } = listener(timedOut());
    await send({ ...HELD, role: "_.reviewer" });
    expect(await handBacks.settle("reviewer", "ses_b")).toBe(false);
    expect(await handBacks.settle("merger", "ses_a")).toBe(false);
    expect(calls).toHaveLength(1);
    expect(await handBacks.settle("reviewer", "ses_a")).toBe(true);
  });

  test.each([
    ["an answer", undefined, 1],
    ["no answer", timedOut(), 2],
  ])("that is still open holds the claim up until it has %s", async (_, answer, sent) => {
    const open = Promise.withResolvers<void>();
    const calls: UnsubscribeInput[] = [];
    const handBacks = createRoleHandBacks((input) => {
      calls.push(input);
      return calls.length === 1 ? open.promise : Promise.resolve();
    });
    const sending = handBacks.send(HELD).catch((error: unknown) => error);
    let isSettled = false;
    const settling = handBacks.settle("CORE.reviewer", "ses_a").then(() => {
      isSettled = true;
    });
    await turn();
    expect(isSettled).toBe(false);
    expect(handBacks.isUnanswered("CORE.reviewer", "ses_a")).toBe(true);
    if (answer === undefined) open.resolve();
    else open.reject(answer);
    await Promise.all([sending, settling]);
    expect(calls).toHaveLength(sent);
    expect(handBacks.isUnanswered("CORE.reviewer", "ses_a")).toBe(false);
  });

  test("that is answered later settles the one before it", async () => {
    const { handBacks, send } = listener(timedOut());
    await send();
    await send();
    expect(handBacks.isUnanswered("CORE.reviewer", "ses_a")).toBe(false);
  });
});

describe("a follow that waits for its answer", () => {
  const topic = "notifications.dispatch.issue.CORE-41";

  test("is awaited until it ends or a later removal overtakes it", () => {
    const turns = createTopicTurns();
    expect(turns.isAwaited(topic)).toBe(false);
    const ended = turns.wait([topic], 1);
    expect(turns.isAwaited(topic)).toBe(true);
    ended.end();
    expect(turns.isAwaited(topic)).toBe(false);
    turns.wait([topic], 2);
    turns.remove([topic]);
    expect(turns.isAwaited(topic)).toBe(false);
    turns.wait([topic], 3);
    expect(turns.isAwaited(topic)).toBe(true);
  });

  test("is listed with each topic that it still waits for, in the spelling it was asked in", () => {
    const turns = createTopicTurns();
    const waiting = turns.wait([OTHER_TOPIC, TEAM], 1);
    expect(turns.awaited()).toEqual([OTHER_ISSUE, OTHER_TOPIC, TEAM]);
    turns.remove([ISSUE]);
    expect(turns.awaited()).toEqual([OTHER_TOPIC, TEAM]);
    waiting.end();
    expect(turns.awaited()).toEqual([]);
  });

  const unfollowed = (
    turns: TopicTurns,
    topics: readonly string[],
    named = topics,
    asked = turns.askToUnfollow()
  ) => turns.unfollow(topics, named, asked);

  test("is left a topic by an unfollow of the wide form only where it names the topic itself, in either spelling", () => {
    const turns = createTopicTurns();
    const wide = turns.wait([TOPIC], 1);
    expect(unfollowed(turns, [ISSUE, TOPIC], [TOPIC])).toEqual([ISSUE, TOPIC]);
    expect([ISSUE, OTHER_TOPIC].map(wide.isOvertaken)).toEqual([true, true]);
    const named = turns.wait([OTHER_ISSUE], 2);
    expect(unfollowed(turns, [ISSUE, TOPIC], [TOPIC])).toEqual([TOPIC]);
    expect(named.isOvertaken(ISSUE)).toBe(false);
    expect(unfollowed(turns, [ISSUE])).toEqual([ISSUE]);
    expect(named.isOvertaken(OTHER_ISSUE)).toBe(true);
  });

  test.each([
    ["an unfollow from after it", "before", "waits", { ended: [ISSUE], isOvertaken: true }],
    ["an unfollow from before it", "after", "waits", { ended: [], isOvertaken: false }],
    [
      "an unfollow from after it, where it was carried out first",
      "before",
      "carried out",
      { ended: [ISSUE], isOvertaken: true },
    ],
    [
      "an unfollow from before it, where it was carried out first",
      "after",
      "carried out",
      { ended: [], isOvertaken: false },
    ],
  ] as const)(
    "is ended at the turn of an unfollow by the order of the asks: %s",
    (_, asked, state, end) => {
      const turns = createTopicTurns();
      const first = asked === "after" ? turns.askToUnfollow() : undefined;
      const follow = turns.wait([ISSUE], 1);
      const unfollow = first ?? turns.askToUnfollow();
      expect([turns.isAwaited(ISSUE), follow.isOvertaken(ISSUE)]).toEqual([true, false]);
      if (state === "carried out") turns.follow([ISSUE], 1, follow.turn);
      const ended = turns.unfollow([ISSUE], [ISSUE], unfollow);
      expect({ ended, isOvertaken: follow.isOvertaken(ISSUE) }).toEqual({
        ended: [...end.ended],
        isOvertaken: end.isOvertaken,
      });
    }
  );

  test("is no newer ask where the program makes it while the agent's unfollow waits, and hides none that the agent made", () => {
    const turns = createTopicTurns();
    const older = turns.askToUnfollow();
    turns.follow([TEAM]);
    expect(unfollowed(turns, [TEAM], [TEAM], older)).toEqual([TEAM]);
    const before = turns.askToUnfollow();
    const follow = turns.wait([TEAM], 1);
    turns.follow([TEAM], 1, follow.turn);
    follow.end();
    turns.follow([TEAM]);
    expect(unfollowed(turns, [TEAM], [TEAM], before)).toEqual([]);
  });

  test("is new to a removal that was sent before it was carried out, whenever it was asked for", () => {
    const turns = createTopicTurns();
    const follow = turns.wait([ISSUE], 1);
    const sentAt = turns.newest();
    turns.follow([ISSUE], 1, follow.turn);
    expect(turns.isFollowedAgain(ISSUE, sentAt)).toBe(true);
  });

  test("gives a topic back that an unfollow left to it, unless it was carried out or the topic was unfollowed since", () => {
    const turns = createTopicTurns();
    const endAfter = (change: () => void) => {
      const waiting = turns.wait([ISSUE], 1);
      expect(unfollowed(turns, [ISSUE], [TOPIC])).toEqual([]);
      expect(turns.leftToWaiting()).toEqual([ISSUE]);
      change();
      const left = turns.leftToWaiting();
      expect(waiting.end()).toEqual(left);
      return left;
    };
    expect(endAfter(() => undefined)).toEqual([ISSUE]);
    expect(endAfter(() => turns.follow([OTHER_ISSUE]))).toEqual([]);
    expect(endAfter(() => turns.remove([ISSUE]))).toEqual([]);
  });

  test("gives a topic back though an older follow of it was carried out while that unfollow waited", () => {
    const turns = createTopicTurns();
    const older = turns.wait([ISSUE], 1);
    const unfollow = turns.askToUnfollow();
    const newer = turns.wait([ISSUE], 2);
    turns.follow([ISSUE], 1, older.turn);
    older.end();
    expect(turns.unfollow([ISSUE], [ISSUE], unfollow)).toEqual([]);
    expect(newer.end()).toEqual([ISSUE]);
  });

  test("hands a topic that was left to it on to another one of its session, also a later one", () => {
    const turns = createTopicTurns();
    turns.moveTo("ses_a", true);
    const first = turns.wait([ISSUE], 1);
    const wide = turns.wait([TOPIC], 1);
    unfollowed(turns, [ISSUE], [TOPIC]);
    const later = turns.wait([OTHER_ISSUE], 2);
    expect([wide.end(), first.end()]).toEqual([[], []]);
    turns.moveTo("ses_b", false);
    const elsewhere = turns.wait([ISSUE], 3);
    expect(turns.leftToWaiting()).toEqual([]);
    expect([later.end(), elsewhere.end()]).toEqual([[ISSUE], []]);
  });

  test("hands a topic that was left to it on to a wide follow only from after the unfollow that left it last", () => {
    const turns = createTopicTurns();
    const named = turns.wait([ISSUE], 1);
    const before = turns.wait([TOPIC], 1);
    unfollowed(turns, [ISSUE, TOPIC], [TOPIC]);
    const wide = turns.wait([TOPIC], 2);
    const namedAgain = turns.wait([OTHER_ISSUE], 2);
    expect([before.end(), named.end()]).toEqual([[], []]);
    const last = turns.wait([TOPIC], 3);
    unfollowed(turns, [ISSUE, TOPIC], [TOPIC]);
    expect([wide.end(), namedAgain.end(), last.end()]).toEqual([[], [ISSUE], []]);
  });

  test("stands over a removal of the wide form only where it names the topic itself, in either spelling", () => {
    const turns = createTopicTurns();
    const wide = turns.wait([TOPIC], 1);
    const named = turns.wait([OTHER_ISSUE], 2);
    turns.waitToRemove([ISSUE, TOPIC], { named: [TOPIC] }).end([ISSUE, TOPIC]);
    expect([ISSUE, TOPIC, OTHER_TOPIC].map(wide.isOvertaken)).toEqual([true, true, true]);
    expect([ISSUE, OTHER_ISSUE].map(named.isOvertaken)).toEqual([false, false]);
    turns.remove([ISSUE]);
    expect(named.isOvertaken(OTHER_ISSUE)).toBe(true);
  });

  test("stands over a request from before it, unless an unfollow after it ends it, whichever of the two is settled first", () => {
    const turns = createTopicTurns();
    const follow = () => turns.wait([TEAM], ASKED);
    const older = { named: [TEAM], askedAt: ASKED - MINUTE_MS };
    const alone = follow();
    const request = turns.waitToRemove([TEAM], older);
    const during = alone.isOvertaken(TEAM);
    request.end([TEAM]);
    expect([during, alone.isOvertaken(TEAM), turns.isAwaited(TEAM)]).toEqual([false, false, true]);
    turns.remove([TEAM]);
    expect(alone.isOvertaken(TEAM)).toBe(true);

    const unfollowedFirst = follow();
    turns.remove([TEAM]);
    turns.waitToRemove([TEAM], older).end([TEAM]);
    expect(unfollowedFirst.isOvertaken(TEAM)).toBe(true);

    const unfollowedLast = follow();
    const unfollow = turns.waitToRemove([TEAM]);
    turns.waitToRemove([TEAM], older).end([TEAM]);
    unfollow.end([TEAM]);
    expect(unfollowedLast.isOvertaken(TEAM)).toBe(true);
  });

  test.each([
    ["in the order in which they came", false],
    ["the newer one first", true],
  ] as const)("stands over two requests from before it that are settled %s", (_, isReversed) => {
    const turns = createTopicTurns();
    const waiting = turns.wait([TEAM], ASKED);
    const older = { named: [TEAM], askedAt: ASKED - MINUTE_MS };
    const requests = [turns.waitToRemove([TEAM], older), turns.waitToRemove([TEAM], older)];
    if (isReversed) requests.reverse();
    for (const { end } of requests) end([TEAM]);
    expect([waiting.isOvertaken(TEAM), turns.isAwaited(TEAM)]).toEqual([false, true]);
  });

  test("does not stand over a request that the clocks may have put before it", () => {
    const turns = createTopicTurns();
    const overtakenBy = (askedAt: number): boolean => {
      const waiting = turns.wait([TEAM], ASKED);
      turns.waitToRemove([TEAM], { named: [TEAM], askedAt }).end([TEAM]);
      waiting.end();
      return waiting.isOvertaken(TEAM);
    };
    expect([ASKED - 2_000, ASKED - 2_001].map(overtakenBy)).toEqual([true, false]);
  });

  test("keeps its turn through what the session ends on its own, which still counts for the other topics", () => {
    const turns = createTopicTurns();
    turns.follow([topic, TEAM]);
    const waiting = turns.wait([topic], 1);
    turns.removeUnawaited([topic, TEAM]);
    const turn = turns.newest();
    expect(waiting.isOvertaken(topic)).toBe(false);
    expect(turns.isFollowedAgain(TEAM, turn)).toBe(false);
    const team = turns.wait([TEAM], 2);
    turns.remove([TEAM]);
    expect(team.isOvertaken(TEAM)).toBe(true);
  });

  test("is newer than a request from before it only once it is carried out, and a follow that has ended is not", () => {
    const turns = createTopicTurns(() => 100_000);
    turns.follow([topic]);
    expect(isFollowedAfter(turns, topic, 50_000)).toBe(true);
    turns.remove([topic]);
    expect(isFollowedAfter(turns, topic, 50_000)).toBe(false);
    turns.wait([topic], 100_000);
    expect(isFollowedAfter(turns, topic, 50_000)).toBe(false);
    turns.follow([topic], 100_000);
    expect(isFollowedAfter(turns, topic, 50_000)).toBe(true);
  });
});

describe("what a process keeps for each session that it opens", () => {
  const inSession = () => {
    const clock = { now: ASKED };
    const turns = createTopicTurns(() => clock.now);
    turns.moveTo("ses_a", true);
    return { clock, turns };
  };

  test("a late call of a session takes a topic off no other session's row, also where the call ends after the move", () => {
    const { clock, turns } = inSession();
    turns.expectLateCall("ses_a", [TEAM]);
    turns.remove([TEAM, TOPIC]);
    turns.moveTo("ses_b", false);
    turns.expectLateCall("ses_a", [TOPIC]);
    clock.now += MINUTE_MS;
    const inOther = turns.returned([TEAM, TOPIC]);
    turns.moveTo("ses_a", false);
    expect({ inOther, back: turns.returned([TEAM, TOPIC]) }).toEqual({
      inOther: [],
      back: [TEAM, TOPIC],
    });
  });

  test("a follow in the session between does not hide a topic that came back in the session that left it", () => {
    const { clock, turns } = inSession();
    turns.expectLateCall("ses_a", [TEAM]);
    turns.remove([TEAM]);
    turns.moveTo("ses_b", false);
    turns.follow([TEAM]);
    turns.moveTo("ses_a", false);
    clock.now += MINUTE_MS;
    expect(turns.returned([TEAM])).toEqual([TEAM]);
  });

  test("a follow that still waits in the session that was left is awaited there alone, and a removal that was asked there overtakes it", () => {
    const { turns } = inSession();
    const waiting = turns.wait([TEAM, TOPIC], ASKED);
    const removal = turns.waitToRemove([TOPIC]);
    turns.moveTo("ses_b", false);
    const inOther = [turns.isAwaited(TEAM), turns.awaited()];
    turns.follow([TOPIC], ASKED);
    removal.end([TOPIC]);
    expect({
      inOther,
      overtaken: [TEAM, TOPIC].map(waiting.isOvertaken),
      followedThere: isFollowedAfter(turns, TOPIC, ASKED - MINUTE_MS),
    }).toEqual({ inOther: [false, []], overtaken: [false, true], followedThere: true });
    waiting.end();
    turns.moveTo("ses_a", false);
    expect(turns.awaited()).toEqual([]);
  });

  test("a session that continues another one keeps the times of its follows", () => {
    const { turns } = inSession();
    turns.follow([TEAM], ASKED);
    turns.moveTo("ses_fork", true);
    expect(isFollowedAfter(turns, TEAM, ASKED - MINUTE_MS)).toBe(true);
    turns.moveTo("ses_b", false);
    expect(isFollowedAfter(turns, TEAM, ASKED - MINUTE_MS)).toBe(false);
  });
});

describe("the time of a follow", () => {
  const TOPIC = "notifications.team.tester-allowance";
  const FOLLOWED_AT = 1_000_000;

  test("a removal counts as older than a follow only beyond the difference that two clocks may have", () => {
    const turns = createTopicTurns(() => FOLLOWED_AT);
    turns.follow([TOPIC]);

    expect({
      within: isFollowedAfter(turns, TOPIC, FOLLOWED_AT - FOLLOW_CLOCK_ALLOWANCE_MS),
      beyond: isFollowedAfter(turns, TOPIC, FOLLOWED_AT - FOLLOW_CLOCK_ALLOWANCE_MS - 1),
    }).toEqual({ within: false, beyond: true });
  });

  test("a topic that comes back has the start of its oldest ask since, also where that ask waited longer", () => {
    const turns = createTopicTurns(() => FOLLOWED_AT);
    turns.follow([TOPIC], FOLLOWED_AT - 1);
    turns.follow([TOPIC], FOLLOWED_AT - 3);

    expect(turns.ownAskAt(TOPIC, FOLLOWED_AT - 5)).toBe(FOLLOWED_AT - 3);
  });

  test("a follow that takes a restored topic's other spelling without a time keeps the restored time", () => {
    const turns = createTopicTurns(() => FOLLOWED_AT);
    turns.follow(["notifications.dispatch.issue.CORE-2"], FOLLOWED_AT);
    turns.follow(["notifications.dispatch.issue.CORE.CORE-2"], 0);

    expect(
      isFollowedAfter(
        turns,
        "notifications.dispatch.issue.CORE-2",
        FOLLOWED_AT - FOLLOW_CLOCK_ALLOWANCE_MS - 1
      )
    ).toBe(true);
  });

  test("is the time of the newest follow where the clock was set back since the one before", () => {
    const clock = { now: FOLLOWED_AT };
    const turns = createTopicTurns(() => clock.now);
    turns.follow([TOPIC]);
    clock.now -= 3_000;
    turns.follow([TOPIC]);
    expect(
      [0, FOLLOW_CLOCK_ALLOWANCE_MS + 1].map((ms) => isFollowedAfter(turns, TOPIC, clock.now - ms))
    ).toEqual([false, true]);
  });

  test.each([
    ["without a time", 0],
    ["with an earlier time", FOLLOWED_AT - MINUTE_MS],
  ])(
    "of a topic that another clock put a little ahead is not lost to its other spelling, restored %s",
    (_what, at) => {
      const turns = createTopicTurns(() => FOLLOWED_AT);
      turns.follow([ISSUE], FOLLOWED_AT + 500);
      turns.follow([OTHER_ISSUE], at);
      expect([-3_000, 3_000].map((ms) => isFollowedAfter(turns, ISSUE, FOLLOWED_AT + ms))).toEqual([
        true,
        false,
      ]);
    }
  );

  test("is none for a topic that was followed with no ask", () => {
    const turns = createTopicTurns(() => FOLLOWED_AT);
    turns.follow([TOPIC], 0);
    expect([turns.lastAskAt(TOPIC), turns.ownAskAt(TOPIC, Number.NEGATIVE_INFINITY)]).toEqual([
      undefined,
      undefined,
    ]);
  });

  test("since a removal is the earliest one after it, also where the clock was set back between two asks", () => {
    const clock = { now: FOLLOWED_AT };
    const turns = createTopicTurns(() => clock.now);
    for (const at of [FOLLOWED_AT, FOLLOWED_AT + 9, FOLLOWED_AT + 4]) {
      clock.now = FOLLOWED_AT + 9;
      const waiting = turns.wait([TOPIC], at);
      turns.follow([TOPIC], at, waiting.turn);
      waiting.end();
    }
    expect(
      [FOLLOWED_AT + 1, Number.NEGATIVE_INFINITY].map((leftAt) => turns.ownAskAt(TOPIC, leftAt))
    ).toEqual([FOLLOWED_AT + 4, FOLLOWED_AT]);
  });

  describe("beside a later one that the records hold", () => {
    const OWN_AT = FOLLOWED_AT;
    const SAVED_AT = FOLLOWED_AT + MINUTE_MS;
    const ALLOWED = FOLLOW_CLOCK_ALLOWANCE_MS;

    test.each([
      ["the saved one counts where it is later", OWN_AT, SAVED_AT, SAVED_AT + ALLOWED],
      ["the saved one counts where there is no own one", undefined, SAVED_AT, SAVED_AT + ALLOWED],
      ["the own one counts where it is later", SAVED_AT, OWN_AT, SAVED_AT - ALLOWED - 1],
      ["the own one counts where its own line says the same", OWN_AT, OWN_AT, OWN_AT - ALLOWED - 1],
      ["the own one counts where no line has a time", OWN_AT, undefined, OWN_AT - ALLOWED - 1],
    ])("%s, each with its own rule for two clocks", (_what, own, saved, last) => {
      expect([last, last + 1].map((askedAt) => isAskedAfter(askedAt, own, saved))).toEqual([
        true,
        false,
      ]);
    });
  });

  test("is forgotten with the session that made it, and its number and the wait for a late call stay", () => {
    let now = FOLLOWED_AT;
    const turns = createTopicTurns(() => now);
    const [left, again] = ["notifications.team.left", "notifications.team.again"];
    turns.expectLateCall("", [left, again]);
    const before = turns.remove([left, again]);
    turns.follow([TOPIC, again]);
    now += 60_000;

    turns.forgetFollowTimes();
    expect(turns.returned([left, again])).toEqual([left]);
    expect(isFollowedAfter(turns, TOPIC, 0)).toBe(false);
    expect([left, again].map((topic) => turns.isFollowedAgain(topic, before))).toEqual([
      false,
      true,
    ]);

    turns.follow([TOPIC], FOLLOWED_AT - 60_000);
    expect(isFollowedAfter(turns, TOPIC, FOLLOWED_AT - 30_000)).toBe(false);
    expect(isFollowedAfter(turns, TOPIC, FOLLOWED_AT - 90_000)).toBe(true);
  });
});
