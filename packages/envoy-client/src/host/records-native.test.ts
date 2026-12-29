import { describe, expect, test } from "bun:test";
import {
  type ConfirmedOutcome,
  createRecordProjection,
  type HostRecord,
  projectRecords,
} from "./records";
import { type NativeSession, type NativeSessionPayload, replacedChain } from "./records-native";
import {
  BINDING,
  completion,
  EFFECT,
  found,
  HOUR,
  optional,
  PERSON,
  T0,
} from "./records-test-fixtures";
import { savedFollows } from "./saved-follows";

const AT = { logId: "log-a", listSeq: "9007199254740993" };

const news = (id: string, payload: NativeSessionPayload): HostRecord<"native-session"> =>
  optional(BINDING, id, "native-session", payload);

const nativeOf = (...records: readonly HostRecord[]): NativeSession =>
  found(projectRecords(BINDING, records)).native;

describe("the changes of topics", () => {
  test("an answer strikes the changes that it names and no others", () => {
    const { changes } = nativeOf(
      news("asked", {
        changes: [
          { id: "a", topic: "deploys", kind: "follow" },
          { id: "b", topic: "deploys", kind: "unfollow" },
        ],
      }),
      news("later", {
        changes: [
          { id: "c", topic: "deploys", kind: "follow" },
          { id: "d", topic: "alerts", kind: "follow" },
        ],
      }),
      news("answered", { answered: ["b", "a", "an id that this record never held"] })
    );
    expect([...changes.values()]).toEqual([
      { id: "c", topic: "deploys", kind: "follow" },
      { id: "d", topic: "alerts", kind: "follow" },
    ]);
  });

  test("a whole list stays asked for until the library or a gap of sleeping topics ends it", () => {
    const asked = news("asked", {
      wholeList: "asked",
      changes: [{ id: "a", topic: "deploys", kind: "follow" }],
    });
    const gap = (followsSlept?: true): HostRecord<"gap"> =>
      optional(BINDING, "gap", "gap", {
        gapId: "loss",
        effect: EFFECT,
        detail: "a loss",
        followsSlept,
      });
    expect(nativeOf().wholeListAsked).toBe(false);
    expect(nativeOf(asked, gap()).wholeListAsked).toBe(true);
    expect(nativeOf(asked, gap(true)).wholeListAsked).toBe(false);
    expect(nativeOf(asked, news("over", { wholeList: "over" })).wholeListAsked).toBe(false);
  });
});

describe("one record for the follows and the native step", () => {
  const follows = { operation: "replace", topics: ["deploys"] } as const;
  const native = {
    answered: ["a"],
    list: { topics: ["deploys"], at: AT },
    notices: [{ id: "word", text: "a word" }],
  };
  const asked = news("asked", { changes: [{ id: "a", topic: "deploys", kind: "follow" }] });

  test("the native step counts, and the follows read as they do without it", () => {
    const both = found(
      projectRecords(BINDING, [
        asked,
        optional(BINDING, "both", "follow-change", { ...follows, native }),
        optional(BINDING, "shown", "notice-shown", { noticeId: "word", effect: EFFECT }),
      ])
    );
    expect(both.native.changes.size).toBe(0);
    expect(both.native.list).toEqual(native.list);
    expect(both.native.notices.size).toBe(0);
    const alone = found(
      projectRecords(BINDING, [optional(BINDING, "alone", "follow-change", follows)])
    );
    expect(savedFollows(both)).toEqual(savedFollows(alone));
  });

  test("the same record written twice does not bring back a topic that was ended", () => {
    const list = optional(BINDING, "list", "follow-change", { ...follows, native });
    const ended = optional(BINDING, "ended", "follow-change", {
      operation: "change",
      added: {},
      removed: { topics: follows.topics },
    });
    const view = found(projectRecords(BINDING, [list, ended, list]));
    expect(savedFollows(view).state?.topics).toEqual([]);
  });
});

describe("the list as Envoy last gave it", () => {
  test("its number comes back exactly, and the newest list counts, whatever its number", () => {
    const first = news("first", { list: { topics: ["deploys"], at: AT } });
    const newest = { topics: ["alerts"], at: { ...AT, listSeq: "3" } };
    expect(nativeOf(first).list).toEqual({ topics: ["deploys"], at: AT });
    expect(nativeOf(first, news("newest", { list: newest })).list).toEqual(newest);
    expect(nativeOf(news("asked", { wholeList: "asked" })).list).toBeUndefined();
  });

  test("it stays as it was saved while changes wait for an answer", () => {
    const list = {
      topics: ["deploys"],
      leavesOut: [{ topic: "deploys", what: ["a part of it"] }],
      at: AT,
    };
    const changes = [
      { id: "a", topic: "alerts", kind: "follow" },
      { id: "b", topic: "deploys", kind: "unfollow" },
    ] as const;
    const view = found(
      projectRecords(BINDING, [
        optional(BINDING, "list", "follow-change", {
          operation: "replace",
          topics: ["deploys"],
          native: { list },
        }),
        optional(BINDING, "wishes", "follow-change", {
          operation: "change",
          added: { topics: ["alerts"] },
          removed: { topics: ["deploys"] },
          native: { changes },
        }),
      ])
    );
    expect(savedFollows(view).state?.topics).toEqual(["alerts"]);
    expect([...view.native.changes.values()]).toEqual([...changes]);
    expect(view.native.list).toEqual(list);
  });

  test.each([
    ["no number", undefined],
    ["no listSeq", { logId: "log-a" }],
    ["no logId", { listSeq: "7" }],
    ["a listSeq that JSON has rounded", { logId: "log-a", listSeq: 7 }],
  ])("a list with %s is refused", (_name, at) => {
    const projection = createRecordProjection(BINDING);
    const line = JSON.stringify({
      ...news("half", {}),
      payload: { list: { topics: ["deploys"], at } },
    });
    expect(projection.prepare([line]).kind).toBe("unavailable");
    expect(found(projection.read()).native.list).toBeUndefined();
  });
});

describe("a notice that waits for its line", () => {
  const notice = { id: "refused:deploys:a", text: "This session does not follow deploys." };
  const saved = news("saved", { notices: [notice, { id: "word", text: "a word of its own" }] });
  const shown = optional(BINDING, "shown", "notice-shown", { noticeId: notice.id, effect: EFFECT });
  const wider = news("wider", {
    notices: [{ id: "wider", text: "a longer time", replaces: notice.id }],
  });

  test("it waits in order until its line stands, and the same id is never told again", () => {
    expect([...nativeOf(saved).notices.keys()]).toEqual([notice.id, "word"]);
    const again = news("again", { notices: [{ ...notice, text: "other words" }] });
    expect(nativeOf(saved, again).notices.get(notice.id)).toEqual(notice);
    const told = nativeOf(saved, shown, again);
    expect([...told.notices.keys()]).toEqual(["word"]);
    expect(told.noticeIds).toEqual(new Set([notice.id, "word"]));
  });

  test("a line for a notice that no record holds refuses the whole batch", () => {
    const projection = createRecordProjection(BINDING);
    const list = news("list", { list: { topics: ["deploys"], at: AT } });
    expect(projection.prepare([list, shown]).kind).toBe("unavailable");
    expect(found(projection.read()).native.list).toBeUndefined();
    expect(found(projection.append([list, saved, shown])).native.notices.size).toBe(1);
  });

  test("a notice ends one that still waits, and a line already on its way still counts", () => {
    expect([...nativeOf(saved, wider).notices.keys()]).toEqual(["word", "wider"]);
    const onItsWay = nativeOf(saved, wider, shown);
    expect([...onItsWay.notices.keys()]).toEqual(["word", "wider"]);
    expect(onItsWay.noticeIds).toEqual(new Set([notice.id, "word", "wider"]));
  });

  test("a correction of a notice that was already shown waits under its own id", () => {
    const { notices, noticeIds } = nativeOf(saved, shown, wider);
    expect([...notices.keys()]).toEqual(["word", "wider"]);
    expect(noticeIds).toEqual(new Set([notice.id, "word", "wider"]));
  });
});

test("the library's record of projects comes back exactly as the newest one was given", () => {
  const first = news("first", { projectRecord: '{"v":1}' });
  const opaque = `${"é".repeat(32_759)}\u0000\ud800\n {"projects":`;
  expect(Buffer.byteLength(opaque)).toBe(65_536);
  const newest = news("newest", {
    projectRecord: opaque,
    notices: [{ id: "word", text: "a word that belongs to it" }],
  });
  const lines = [first, newest].map((record) => JSON.stringify(record));
  const { native } = found(projectRecords(BINDING, lines));
  expect(native.projectRecord).toBe(opaque);
  expect([...native.notices.keys()]).toEqual(["word"]);
  expect(nativeOf(first, news("other", { answered: ["a"] })).projectRecord).toBe('{"v":1}');
  expect(nativeOf().projectRecord).toBeUndefined();
});

describe("the sessions that this one replaced", () => {
  const handled = (
    id: string,
    logStoredAt?: number,
    outcome: ConfirmedOutcome = { kind: "passed-over", shown: false, reason: "late" }
  ): HostRecord<"completion"> => {
    const record = completion(
      { sessionId: BINDING.sessionId, source: "dispatch", eventId: id },
      outcome,
      id
    );
    return { ...record, payload: { ...record.payload, logStoredAt } };
  };

  test("the next session gets this one first, and each earlier one with its answer", () => {
    const held = { session: "answered", answer: "held", by: "another", since: T0 } as const;
    const view = found(
      projectRecords(BINDING, [
        news("replaces", {
          replaces: [
            { session: "earlier", path: "native", connectedAt: T0 - 5 * HOUR },
            { session: "answered", path: "native" },
            { session: "oldest", path: "relay" },
          ],
        }),
        news("connected", { connectedAt: T0 - HOUR }),
        news("connected-again", { connectedAt: T0 }),
        handled("newer", T0 + 2 * HOUR),
        handled("older", T0 + HOUR),
        handled("not-its-own-mailbox"),
        news("answer", { replaced: [held] }),
      ])
    );
    expect(view.native.replaced.map(({ session, answer }) => [session, answer?.by])).toEqual([
      ["earlier", undefined],
      ["answered", "another"],
      ["oldest", undefined],
    ]);
    const { replaces, replaced } = replacedChain(view, "native");
    expect(replaces).toEqual([
      {
        session: BINDING.sessionId,
        path: "native",
        connectedAt: T0 - HOUR,
        lastHandledStoredAt: T0 + 2 * HOUR,
      },
      { session: "earlier", path: "native", connectedAt: T0 - 5 * HOUR },
      { session: "answered", path: "native" },
      { session: "oldest", path: "relay" },
    ]);
    expect(replaced).toEqual([held]);
  });

  test("a refused message does not move the time of the last one that it handled", () => {
    const refused = { kind: "refused", shown: false, reason: "not for this session" } as const;
    const { lastHandledStoredAt } = nativeOf(
      handled("own", T0 + HOUR),
      handled("refused", T0 + 3 * HOUR, refused)
    );
    expect(lastHandledStoredAt).toBe(T0 + HOUR);
  });

  test("a further replacement keeps each earlier session with its saved answer", () => {
    const session = (sessionId: string, ...steps: readonly NativeSessionPayload[]) => {
      const binding = { sessionId, journalId: sessionId };
      return found(
        projectRecords(
          binding,
          steps.map((payload, index) =>
            optional(binding, `step-${index}`, "native-session", payload)
          )
        )
      );
    };
    const held = { session: "a", answer: "held", by: "elsewhere", since: T0 } as const;
    const a = session("a", { connectedAt: T0 });
    const b = session(
      "b",
      replacedChain(a, "native"),
      { connectedAt: T0 + HOUR },
      { replaced: [held] }
    );
    const { replaced } = session("c", replacedChain(b, "native")).native;
    expect(replaced).toEqual([
      { session: "b", path: "native", connectedAt: T0 + HOUR },
      { session: "a", path: "native", connectedAt: T0, answer: held },
    ]);
    const unanswered = replaced.filter(({ answer }) => answer === undefined);
    expect(unanswered.map((earlier) => earlier.session)).toEqual(["b"]);
  });

  test("the next session gets at most the newest thousand, and only their answers", () => {
    const replaces = Array.from({ length: 1_000 }, (_, index) => ({
      session: `earlier-${index}`,
      path: "native" as const,
    }));
    const replaced = replaces.map(({ session }) => ({ session, answer: "taken" as const }));
    const view = found(projectRecords(BINDING, [news("switch", { replaces, replaced })]));
    const chain = replacedChain(view, "native");
    expect(chain.replaces.map(({ session }) => session)).toEqual([
      BINDING.sessionId,
      ...replaces.slice(0, 999).map(({ session }) => session),
    ]);
    expect(chain.replaced).toEqual(replaced.slice(0, 999));
  });

  test("a session that never connected is told apart from one whose first connection is lost", () => {
    const { replaces } = replacedChain(
      found(
        projectRecords(BINDING, [
          news("replaces", {
            replaces: [
              { session: "never", path: "native" },
              { session: "lost", path: "native", connectedAt: "not-known" },
            ],
          }),
          news("connected", { connectedAt: T0 }),
          news("loss", { recordLostAt: T0 + 1 }),
          news("connected-again", { connectedAt: T0 + 2 }),
        ])
      ),
      "native"
    );
    expect(replaces.map(({ connectedAt }) => connectedAt)).toEqual([
      "not-known",
      undefined,
      "not-known",
    ]);
  });

  test("a switch that is written twice keeps the answer that has come", () => {
    const replaces = [{ session: "old", path: "native" as const }];
    const copied = { session: "old", answer: "later" as const };
    const answer = { session: "old", answer: "taken" as const };
    const { replaced } = nativeOf(
      news("switch", { replaces, replaced: [copied] }),
      news("answer", { replaced: [answer] }),
      news("switch-again", { replaces, replaced: [copied] })
    );
    expect(replaced).toEqual([{ session: "old", path: "native", answer }]);
  });
});

test("the messages that this record knows are those that it ended and those that repeat them", () => {
  const ended = completion(PERSON, { kind: "passed-over", shown: false, reason: "late" });
  const { messageIds, recordLostAt } = nativeOf(
    { ...ended, payload: { ...ended.payload, messageId: "message-a" } },
    news("repeats", { repeats: ["message-b"] }),
    news("loss", { recordLostAt: T0 }),
    news("second-loss", { recordLostAt: T0 + HOUR })
  );
  expect(messageIds).toEqual(new Set(["message-a", "message-b"]));
  expect(recordLostAt).toBe(T0 + HOUR);
});

test("a copy that an operator gives again counts once for each time that he gives it", () => {
  const replay = (id: string, messageId: string, givenAt: number) =>
    optional(BINDING, id, "operator-replay", { messageId, givenAt, effect: EFFECT });
  const { replays } = nativeOf(
    replay("first", "message-a", T0),
    replay("again", "message-a", T0 + 1),
    replay("other", "message-b", T0)
  );
  expect(replays).toEqual(
    new Map([
      ["message-a", new Set([T0, T0 + 1])],
      ["message-b", new Set([T0])],
    ])
  );
});

test("a refusal keeps its case, and a refused input is not saved without one", () => {
  const refused = (refusal: object): string => {
    const record = completion(PERSON, { kind: "refused", shown: false, reason: "not for it" });
    const outcome = { ...record.payload.outcome, refusal };
    return JSON.stringify({ ...record, payload: { ...record.payload, outcome } });
  };
  const refusal = { kind: "agent_input_refused", case: "other_session" };
  const { completions } = found(projectRecords(BINDING, [refused(refusal)]));
  expect(completions[0]?.outcome).toMatchObject({ kind: "refused", refusal });
  for (const broken of [{ kind: refusal.kind }, { ...refusal, case: "" }])
    expect(createRecordProjection(BINDING).prepare([refused(broken)]).kind).toBe("unavailable");
});

describe("what other builds and other sessions read", () => {
  const list = news("list", { list: { topics: ["deploys"], at: AT } });

  test("a native record that an older build would stop at is refused", () => {
    expect(createRecordProjection(BINDING).prepare([list]).kind).toBe("found");
    expect(createRecordProjection(BINDING).prepare([{ ...list, required: true }]).kind).toBe(
      "unavailable"
    );
  });

  test("a list of another session is refused, alone and beside its follows", () => {
    const first = { sessionId: "forked-from", journalId: "journal-of-the-first" };
    const native = { list: { topics: ["deploys"], at: AT } };
    const follows = { operation: "replace", topics: ["deploys"], native } as const;
    for (const foreign of [
      optional(first, "alone", "native-session", native),
      optional(first, "beside", "follow-change", follows),
    ])
      expect(createRecordProjection(BINDING).prepare([foreign]).kind).toBe("unavailable");
  });
});
