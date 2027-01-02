import { describe, expect, test } from "bun:test";
import { SESSION_REFUSE_NEWER_FORMAT } from "@legion/contracts/envoy-native";
import { type CompletionFacts, createDeliveryCoordinator } from "./record-delivery";
import {
  type Binding,
  type ConfirmedOutcome,
  createRecordProjection,
  type DurableEffect,
  encodeRecords,
  type HostRecord,
  hostRecord,
  projectRecords,
} from "./records";
import {
  type MissingMailFacts,
  type MissingSince,
  missingSince,
  type NativeSession,
  type NativeSessionPayload,
  replacedChain,
  wasNative,
} from "./records-native";
import {
  BINDING,
  completion,
  deterministicStore,
  EFFECT,
  found,
  HOUR,
  immediate,
  PERSON,
  RECEIPT,
  ROW,
  T0,
} from "./records-test-fixtures";
import { savedFollows } from "./saved-follows";

const AT = {
  logId: "log-a",
  listSeq: "9007199254740993",
  write: "write-a",
  cameBy: "9007199254740995",
};

const news = (id: string, payload: NativeSessionPayload): HostRecord<"native-session"> =>
  hostRecord(BINDING, "native-session", payload, T0, id);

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

  test("a whole list stays asked for until the library ends it, and no gap does", () => {
    const asked = news("asked", {
      wholeList: "asked",
      changes: [{ id: "a", topic: "deploys", kind: "follow" }],
    });
    const gap = (gapId: string): HostRecord<"gap"> =>
      hostRecord(BINDING, "gap", { gapId, effect: EFFECT, detail: "a loss" }, T0, gapId);
    const told = [asked, gap("first"), gap("second")];
    expect(nativeOf().wholeListAsked).toBe(false);
    expect(nativeOf(...told).wholeListAsked).toBe(true);
    expect(nativeOf(...told, news("over", { wholeList: "over" })).wholeListAsked).toBe(false);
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
        hostRecord(BINDING, "follow-change", { ...follows, native }, T0, "both"),
        hostRecord(BINDING, "notice-shown", { noticeId: "word", effect: EFFECT }, T0, "shown"),
      ])
    );
    expect(both.native.changes.size).toBe(0);
    expect(both.native.list).toEqual(native.list);
    expect(both.native.notices.size).toBe(0);
    const alone = found(
      projectRecords(BINDING, [hostRecord(BINDING, "follow-change", follows, T0, "alone")])
    );
    expect(savedFollows(both)).toEqual(savedFollows(alone));
  });

  test("a record written twice counts once, and both copies keep their bytes", () => {
    const list = hostRecord(BINDING, "follow-change", { ...follows, native }, T0, "list");
    const ended = hostRecord(
      BINDING,
      "follow-change",
      {
        operation: "change",
        added: {},
        removed: { topics: follows.topics },
      },
      T0,
      "ended"
    );
    const lines = [list, ended, list].map((record) => `${JSON.stringify(record)}\n`);
    const view = found(projectRecords(BINDING, lines));
    expect(savedFollows(view).state?.topics).toEqual([]);
    expect(encodeRecords(view)).toBe(lines.join(""));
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

  test("its number comes back exactly as saved, also with fields that only a later build knows", () => {
    const later = { topics: ["deploys"], at: { ...AT, laterNumber: 0, laterText: "kept" } };
    const known = { topics: ["deploys"], at: AT };
    const lines = [later, known].map((list, at) => JSON.stringify(news(`list-${at}`, { list })));
    for (const [at, list] of [later, known].entries()) {
      const { native } = found(projectRecords(BINDING, lines.slice(0, at + 1)));
      expect(native.list).toStrictEqual(list);
    }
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
        hostRecord(
          BINDING,
          "follow-change",
          {
            operation: "replace",
            topics: ["deploys"],
            native: { list },
          },
          T0,
          "list"
        ),
        hostRecord(
          BINDING,
          "follow-change",
          {
            operation: "change",
            added: { topics: ["alerts"] },
            removed: { topics: ["deploys"] },
            native: { changes },
          },
          T0,
          "wishes"
        ),
      ])
    );
    expect(savedFollows(view).state?.topics).toEqual(["alerts"]);
    expect([...view.native.changes.values()]).toEqual([...changes]);
    expect(view.native.list).toEqual(list);
  });

  test.each([
    ["no number", undefined],
    ["no listSeq", { ...AT, listSeq: undefined }],
    ["no logId", { ...AT, logId: undefined }],
    ["no write", { ...AT, write: undefined }],
    ["a listSeq that JSON has rounded", { ...AT, listSeq: 7 }],
    ["a cameBy that JSON has rounded", { ...AT, cameBy: 7 }],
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

describe("the changes that the library made itself", () => {
  const list = { topics: ["deploys"], at: AT };
  const follow = (id: string, topic: string) => ({ id, topic, kind: "follow" }) as const;
  const openAfter = () => {
    const projection = createRecordProjection(BINDING);
    return (record: HostRecord) => {
      const { native } = found(projection.append([JSON.stringify(record)]));
      return [...native.changes.values()];
    };
  };

  test("they stand before the host's own, also where they are saved later or again", () => {
    const open = openAfter();
    const made = follow("made-for-the-list", "later");
    const ended = { id: "ended", topic: "later", kind: "unfollow" } as const;
    const newer = follow("newer", "alerts");
    const given = { list, libraryChanges: [made] };
    open(news("own", { changes: [ended] }));
    expect(open(news("list", given))).toEqual([made, ended]);
    open(news("later", { changes: [newer] }));
    expect(open(news("list-again", given))).toEqual([made, ended, newer]);
    expect(open(news("answered", { answered: [made.id, ended.id] }))).toEqual([newer]);
  });

  test.each(["changes", "libraryChanges"] as const)(
    "a change that is saved again in `%s` replaces the earlier copy and keeps its place",
    (field) => {
      const open = openAfter();
      const newer = follow("newer", "alerts");
      const told = ["waiting", "repeated"].map((id) => follow(id, "later"));
      const marked = told.map((change) => ({ ...change, wasFollowed: true as const }));
      open(news("newer", { changes: [newer] }));
      expect(open(news("wishes", { changes: marked }))).toEqual([newer, ...marked]);
      expect(open(news("taken", { list, [field]: told }))).toEqual([newer, ...told]);
      const answered = told.map(({ id }) => id);
      expect(open(news("over", { answered }))).toEqual([newer]);
    }
  );
});

describe("a notice that waits for its line", () => {
  const notice = { id: "refused:deploys:a", text: "This session does not follow deploys." };
  const saved = news("saved", { notices: [notice, { id: "word", text: "a word of its own" }] });
  const shown = hostRecord(
    BINDING,
    "notice-shown",
    { noticeId: notice.id, effect: EFFECT },
    T0,
    "shown"
  );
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

  test("a line for a notice that no record holds counts as shown and changes nothing else", () => {
    const list = news("list", { list: { topics: ["deploys"], at: AT } });
    const told = nativeOf(list, shown);
    expect(told).toEqual({ ...nativeOf(list), noticeIds: new Set([notice.id]) });
    expect([...nativeOf(list, shown, saved).notices.keys()]).toEqual(["word"]);
  });

  test("a line for a notice that only a later build can read lets the session take a new message", async () => {
    const store = deterministicStore(false);
    const lines = [{ ...saved, format: 2 }, shown].map((record) => JSON.stringify(record));
    store.raw.push(...lines);
    const records = store.open();
    expect(encodeRecords(found(await records.read(BINDING)))).toBe(`${lines.join("\n")}\n`);
    const outcome = { kind: "passed-over", shown: false, reason: "late" } as const;
    const work = createDeliveryCoordinator({ records, now: () => T0 }).deliver({
      binding: BINDING,
      identity: PERSON,
      effect: () => immediate(outcome),
    });
    expect(await work.effect).toEqual(outcome);
    expect(found(await records.read(BINDING)).completions).toMatchObject([{ identity: PERSON }]);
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

test("the newest path change that was saved is the one that counts", () => {
  const { pathChangeSaved } = nativeOf(
    news("first", { pathChangeSaved: "move-1" }),
    news("newest", { pathChangeSaved: "move-2" }),
    news("other", { answered: ["a"] })
  );
  expect(pathChangeSaved).toBe("move-2");
});

test("a first opening is unsure only by the record that saves its time", () => {
  const opened = news("opened", { connectedAt: T0 });
  const unsure = { connectedAt: T0 + HOUR, connectedAtUnsure: true } as const;
  expect(nativeOf(news("unsure", unsure), opened).connectedAtUnsure).toBe(true);
  expect(nativeOf(opened, news("later", unsure)).connectedAtUnsure).toBeUndefined();
  const alone = news("alone", { connectedAtUnsure: true });
  expect(nativeOf(alone, opened).connectedAtUnsure).toBeUndefined();
});

test("a session was on native once its mail opened there, and a lost record alone does not say so", () => {
  const was = (...records: readonly HostRecord[]) => wasNative({ native: nativeOf(...records) });
  const lost = news("lost", { recordLostAt: T0 });
  expect(was(lost)).toBe(false);
  expect(was(news("opened", { connectedAt: T0 }))).toBe(true);
  expect(was(lost, news("listed", { list: { topics: [], at: AT } }))).toBe(true);
});

describe("the sessions that this one replaced", () => {
  const list = { topics: ["deploys"], at: AT };
  const handled = (
    id: string,
    times: CompletionFacts,
    outcome: ConfirmedOutcome = { kind: "passed-over", shown: false, reason: "late" }
  ): HostRecord<"completion"> => {
    const record = completion(
      { sessionId: BINDING.sessionId, source: "dispatch", eventId: id },
      outcome,
      id
    );
    return { ...record, payload: { ...record.payload, ...times } };
  };

  test("the next session gets this one first, and each earlier one with its answer", () => {
    const held = { answer: "held", by: "another", since: T0 } as const;
    const view = found(
      projectRecords(BINDING, [
        news("replaces", {
          replaces: [
            { session: "earlier", path: "native", connectedAt: T0 - 5 * HOUR },
            { session: "answered", path: "native" },
            { session: "oldest", path: "relay" },
          ],
        }),
        news("connected", { connectedAt: T0 - HOUR, list }),
        news("connected-again", { connectedAt: T0 }),
        handled("newer", { logStoredAt: T0 + 2 * HOUR }),
        handled("older", { logStoredAt: T0 + HOUR, listConfirmedAt: T0 + HOUR }),
        handled("not-its-own-mailbox", { oldestOpenStoredAt: T0 }),
        news("answer", { replaced: [{ session: "answered", ...held }] }),
      ])
    );
    expect(replacedChain(view, "native")).toEqual([
      {
        session: BINDING.sessionId,
        path: "native",
        connectedAt: T0 - HOUR,
        lastHandledStoredAt: T0 + 2 * HOUR,
        oldestOpenStoredAt: T0,
        listConfirmedAt: T0 + HOUR,
      },
      { session: "earlier", path: "native", connectedAt: T0 - 5 * HOUR },
      { session: "answered", path: "native", answer: held },
      { session: "oldest", path: "relay" },
    ]);
  });

  test("a refused message does not move the time of the last one that it handled", () => {
    const refused = { kind: "refused", shown: false, reason: "not for this session" } as const;
    const { lastHandledStoredAt } = nativeOf(
      handled("own", { logStoredAt: T0 + HOUR }),
      handled("refused", { logStoredAt: T0 + 3 * HOUR }, refused)
    );
    expect(lastHandledStoredAt).toBe(T0 + HOUR);
  });

  const MINUTE = HOUR / 60;
  const connected = { connectedAt: T0 - HOUR, listConfirmedAt: T0 + 4 * HOUR };
  type Facts = MissingMailFacts & { readonly nothingMissingAt?: number };
  const times: readonly [string, Facts, MissingSince][] = [
    [
      "the oldest open message",
      { ...connected, lastHandledStoredAt: T0 + 2 * HOUR, oldestOpenStoredAt: T0 },
      { since: T0 - 5 * MINUTE, orEarlier: false },
    ],
    [
      "the newest handled message where none is open",
      { ...connected, lastHandledStoredAt: T0 + 2 * HOUR },
      { since: T0 + 2 * HOUR - 5 * MINUTE, orEarlier: false },
    ],
    [
      "the confirmed list where a direct message came after it",
      { ...connected, lastHandledStoredAt: T0 + 11 * MINUTE, listConfirmedAt: T0 },
      { since: T0 - 5 * MINUTE, orEarlier: false },
    ],
    [
      "the last answer that showed nothing missing",
      { ...connected, lastHandledStoredAt: T0, nothingMissingAt: T0 + 3 * HOUR },
      { since: T0 + 3 * HOUR - 5 * MINUTE, orEarlier: false },
    ],
    [
      "the first connection where nothing was handled",
      connected,
      { since: T0 - HOUR, orEarlier: false },
    ],
    [
      "an open message from before the first connection",
      { ...connected, oldestOpenStoredAt: T0 - 2 * HOUR },
      { since: T0 - 2 * HOUR, orEarlier: false },
    ],
    [
      "the first opening or earlier where that one is unsure",
      { ...connected, connectedAtUnsure: true },
      { since: T0 - HOUR, orEarlier: true },
    ],
    [
      "an open message or earlier where the first opening is unsure",
      { ...connected, connectedAtUnsure: true, oldestOpenStoredAt: T0 - 2 * HOUR },
      { since: T0 - 2 * HOUR, orEarlier: true },
    ],
    [
      "a handled message, also where the first opening is unsure",
      { ...connected, connectedAtUnsure: true, lastHandledStoredAt: T0 },
      { since: T0 - 5 * MINUTE, orEarlier: false },
    ],
    [
      "a time or earlier without a confirmed list",
      { connectedAt: T0 - HOUR, lastHandledStoredAt: T0 },
      { since: T0 - 5 * MINUTE, orEarlier: true },
    ],
    [
      "a time or earlier after a lost record",
      { ...connected, connectedAt: "not-known", lastHandledStoredAt: T0 },
      { since: T0 - 5 * MINUTE, orEarlier: true },
    ],
  ];
  test.each(times)("mail may be missing since %s", (_name, facts, since) => {
    expect(missingSince(facts)).toEqual(since);
  });

  const own = handled("own", {
    logStoredAt: T0 + 100 * MINUTE,
    oldestOpenStoredAt: T0 + 50 * MINUTE,
    listConfirmedAt: T0 + 120 * MINUTE,
  });

  test("a completion of the relay leaves the oldest open message of the native path", () => {
    const relayed = handled("relayed", {});
    const again = news("again", { connectedAt: T0 + 130 * MINUTE });
    for (const steps of [[own], [own, relayed], [own, relayed, again]]) {
      const view = found(projectRecords(BINDING, steps));
      const since = { since: T0 + 45 * MINUTE, orEarlier: false };
      expect(missingSince(view.native)).toEqual(since);
      expect(replacedChain(view, "native").map(missingSince)).toEqual([since]);
    }
  });

  test("a debt of the relay leaves the oldest open message of the native path", () => {
    const debt = { kind: "answer", key: "key-1", reply: { body: "Done." } } as const;
    const relayed = hostRecord(BINDING, "owed", { identity: PERSON, debt }, T0, "relayed");
    const { native } = found(projectRecords(BINDING, [own, relayed]));
    expect(missingSince(native)).toEqual({ since: T0 + 45 * MINUTE, orEarlier: false });
    const known = { ...relayed, id: "known", payload: { ...relayed.payload, messageId: "a" } };
    expect(nativeOf(own, relayed, known).oldestOpenStoredAt).toBeUndefined();
  });

  const refusal = { kind: "refused", shown: false, reason: "not for this session" } as const;
  test.each([
    ["with its message alone", handled("next", { messageId: "message-b" })],
    ["with its time in the log alone", handled("next", { logStoredAt: T0 })],
    ["that refuses a message", handled("next", { logStoredAt: T0 }, refusal)],
  ])("a completion of the native path %s says that none is open", (_what, next) => {
    expect(nativeOf(own, next).oldestOpenStoredAt).toBeUndefined();
  });

  test("after each record that a kill can leave as the last one, the time of missing mail is known", () => {
    const at = (minutes: number): number => T0 + minutes * MINUTE;
    const of = (to: Binding, record: HostRecord<"completion">): HostRecord<"completion"> => {
      const identity = { ...record.payload.identity, sessionId: to.sessionId };
      return { ...record, ...to, payload: { ...record.payload, identity } };
    };
    const ended = (sessionId: string, opening: NativeSessionPayload) => {
      const to = { sessionId, journalId: sessionId };
      const opened = hostRecord(to, "native-session", { ...opening, list }, T0);
      const role = of(to, handled("role", { listConfirmedAt: at(3) }));
      return replacedChain(found(projectRecords(to, [opened, role])), "native");
    };
    const unsure = ended("unsure", { connectedAt: at(1), connectedAtUnsure: true });
    const replaces = ended("sure", { connectedAt: at(2), replaces: unsure });
    const earlier = [
      { since: at(2), orEarlier: false },
      { since: at(1), orEarlier: true },
    ];
    const steps: readonly [HostRecord, MissingSince][] = [
      [
        news("opened", { connectedAt: at(10), connectedAtUnsure: true, replaces }),
        { since: at(10), orEarlier: true },
      ],
      [news("listed", { list }), { since: at(10), orEarlier: true }],
      [handled("role", { listConfirmedAt: at(12) }), { since: at(10), orEarlier: true }],
      [
        handled("newer", {
          logStoredAt: at(30),
          oldestOpenStoredAt: at(20),
          listConfirmedAt: at(40),
        }),
        { since: at(15), orEarlier: false },
      ],
      [handled("older", { logStoredAt: at(20) }), { since: at(25), orEarlier: false }],
      [handled("direct", { logStoredAt: at(51) }), { since: at(35), orEarlier: false }],
      [
        handled("confirmed", { logStoredAt: at(52), listConfirmedAt: at(60) }),
        { since: at(47), orEarlier: false },
      ],
      [news("again", { connectedAt: at(70) }), { since: at(47), orEarlier: false }],
    ];
    const lines: string[] = [];
    for (const [record, since] of steps) {
      lines.push(JSON.stringify(record));
      const view = found(projectRecords(BINDING, lines));
      expect(view.native.connectedAtUnsure).toBe(true);
      expect(missingSince(view.native)).toEqual(since);
      expect(replacedChain(view, "native").map(missingSince)).toEqual([since, ...earlier]);
    }
  });

  test("a further replacement keeps each earlier session with its saved answer", () => {
    const session = (sessionId: string, ...steps: readonly NativeSessionPayload[]) => {
      const binding = { sessionId, journalId: sessionId };
      return found(
        projectRecords(
          binding,
          steps.map((payload, index) =>
            hostRecord(binding, "native-session", payload, T0, `step-${index}`)
          )
        )
      );
    };
    const held = { answer: "held", by: "elsewhere", since: T0 } as const;
    const a = session("a", { connectedAt: T0, list });
    const b = session(
      "b",
      { replaces: replacedChain(a, "native") },
      { connectedAt: T0 + HOUR, list },
      { replaced: [{ session: "a", ...held }] }
    );
    const { replaced } = session("c", { replaces: replacedChain(b, "native") }).native;
    expect(replaced).toEqual([
      { session: "b", path: "native", connectedAt: T0 + HOUR },
      { session: "a", path: "native", connectedAt: T0, answer: held },
    ]);
    const unanswered = replaced.filter(({ answer }) => answer === undefined);
    expect(unanswered.map((earlier) => earlier.session)).toEqual(["b"]);
  });

  test("the next session gets at most the newest thousand, each of them once", () => {
    const replaces = Array.from({ length: 1_000 }, (_, index) => ({
      session: `earlier-${index}`,
      path: "native" as const,
      answer: { answer: "taken" as const },
    }));
    const twice = replaces.flatMap((earlier) => [
      earlier,
      { ...earlier, answer: { answer: "later" as const } },
    ]);
    const view = found(projectRecords(BINDING, [news("switch", { replaces: twice })]));
    expect(replacedChain(view, "native")).toEqual([
      { session: BINDING.sessionId, path: "native" },
      ...replaces.slice(0, 999),
    ]);
  });

  test("a session that never connected is told apart from one whose first connection is lost", () => {
    const chain = replacedChain(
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
    expect(chain.map(missingSince)).toEqual(["not-known", undefined, "not-known"]);
  });

  const opened = news("opened", { connectedAt: T0 });
  type Opening = [string, readonly HostRecord[], MissingMailFacts["connectedAt"], MissingSince];
  const openings: readonly Opening[] = [
    ["no connection without a saved list", [opened], undefined, undefined],
    [
      "an unsure first opening or earlier, also without a saved list",
      [news("unsure", { connectedAt: T0, connectedAtUnsure: true })],
      T0,
      { since: T0, orEarlier: true },
    ],
    [
      "its first opening with a saved list",
      [opened, news("list", { list })],
      T0,
      { since: T0, orEarlier: true },
    ],
    [
      "a connection that is not known after a lost record",
      [opened, news("loss", { recordLostAt: T0 + 1 })],
      "not-known",
      "not-known",
    ],
    [
      "the message that it handled, also without a saved list",
      [opened, handled("own", { logStoredAt: T0 + HOUR })],
      undefined,
      { since: T0 + HOUR - 5 * MINUTE, orEarlier: true },
    ],
  ];
  test.each(openings)("a session that opened its mail leaves %s", (_name, steps, first, since) => {
    const chain = replacedChain(found(projectRecords(BINDING, steps)), "native");
    expect(chain).toHaveLength(1);
    for (const entry of chain) {
      expect(entry.connectedAt).toBe(first);
      expect(missingSince(entry)).toEqual(since);
    }
  });

  test("the newest answer counts, also when the switch is written again", () => {
    const old = { session: "old", path: "native" } as const;
    const replaces = [{ ...old, answer: { answer: "later" } }] as const;
    const { replaced } = nativeOf(
      news("switch", { replaces }),
      news("answer", { replaced: [{ session: "old", answer: "held", by: "another" }] }),
      news("newer", { replaced: [{ session: "old", answer: "taken" }] }),
      news("switch-again", { replaces })
    );
    expect(replaced).toEqual([{ ...old, answer: { answer: "taken" } }]);
  });

  test("a replaced session, its answer and a notice keep the fields that only a later build knows", () => {
    const later = { laterNumber: 0, laterText: "kept" };
    const answered = { session: "answered", path: "native", ...later } as const;
    const asked = { session: "asked", path: "relay", ...later } as const;
    const answer = { answer: "held", by: "another", ...later } as const;
    const word = { id: "word", text: "a word", ...later };
    const lines = [
      news("switch", { replaces: [{ ...answered, answer }, asked], notices: [word] }),
      news("answer", { replaced: [{ session: "asked", ...answer }] }),
    ].map((record) => JSON.stringify(record));
    const view = found(projectRecords(BINDING, lines));
    const kept = [
      { ...answered, answer },
      { ...asked, answer },
    ];
    expect(view.native.replaced).toEqual(kept);
    expect(replacedChain(view, "native").slice(1)).toEqual(kept);
    expect(view.native.notices.get("word")).toEqual(word);
  });

  test("a replaced session whose answer cannot be read is refused", () => {
    const line = JSON.stringify({
      ...news("switch", {}),
      payload: { replaces: [{ session: "old", path: "native", answer: "taken" }] },
    });
    expect(createRecordProjection(BINDING).prepare([line]).kind).toBe("unavailable");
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
    hostRecord(BINDING, "operator-replay", { messageId, givenAt, effect: EFFECT }, T0, id);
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

test("a refusal keeps its case, and only a refused input has one", () => {
  const refused = (refusal: object): string => {
    const record = completion(PERSON, { kind: "refused", shown: false, reason: "not for it" });
    const outcome = { ...record.payload.outcome, refusal };
    return JSON.stringify({ ...record, payload: { ...record.payload, outcome } });
  };
  const refusal = { kind: "agent_input_refused", case: "other_session" };
  const { completions } = found(projectRecords(BINDING, [refused(refusal)]));
  expect(completions[0]?.outcome).toMatchObject({ kind: "refused", refusal });
  const other = { kind: "invalid_message" };
  expect(createRecordProjection(BINDING).prepare([refused(other)]).kind).toBe("found");
  for (const broken of [{ kind: refusal.kind }, { ...refusal, case: "" }, { ...refusal, ...other }])
    expect(createRecordProjection(BINDING).prepare([refused(broken)]).kind).toBe("unavailable");
});

test.each([
  ["a format that this build cannot read", { kind: SESSION_REFUSE_NEWER_FORMAT, format: 4 }],
  ["a case that only a later build knows", { kind: "agent_input_refused", case: "a_later_case" }],
  ["a kind that only a later build knows", { kind: "a_later_kind" }],
] as const)("a refusal can name %s", (_, refusal) => {
  const refused = { kind: "refused", shown: false, reason: "not for this one", refusal } as const;
  const { completions } = found(projectRecords(BINDING, [completion(PERSON, refused)]));
  expect(completions[0]?.outcome).toEqual(refused);
});

describe("what other builds and other sessions read", () => {
  const shownBy = (effect: DurableEffect) =>
    [
      hostRecord(BINDING, "notice-shown", { noticeId: "word", effect }, T0),
      hostRecord(BINDING, "operator-replay", { messageId: "a", givenAt: T0, effect }, T0),
    ] as const;

  test.each([news("list", { list: { topics: ["deploys"], at: AT } }), ...shownBy(EFFECT)])(
    "a $kind record that an older build would stop at is refused",
    (record) => {
      expect(createRecordProjection(BINDING).prepare([record]).kind).toBe("found");
      const refused = createRecordProjection(BINDING).prepare([{ ...record, required: true }]);
      expect(refused).toMatchObject({
        kind: "unavailable",
        reason: `Invalid ${record.kind} host record`,
      });
    }
  );

  const foreign = { sessionId: "forked-from", journalId: "journal-of-the-first" };
  const journal = { ...ROW.journal, journalId: foreign.journalId };
  const line = { ...EFFECT, row: { binding: foreign, journal, location: ROW.location } };
  test.each(shownBy({ ...line, receipt: { ...RECEIPT, binding: foreign, journal } }))(
    "a $kind record whose line stands in another session is refused",
    (record) => {
      expect(createRecordProjection(BINDING).prepare([record])).toEqual({
        kind: "unavailable",
        reason: "Record row belongs to another binding",
      });
    }
  );

  test("a list of another session is refused, alone and beside its follows", () => {
    const native = { list: { topics: ["deploys"], at: AT } };
    const follows = { operation: "replace", topics: ["deploys"], native } as const;
    for (const record of [
      hostRecord(foreign, "native-session", native, T0, "alone"),
      hostRecord(foreign, "follow-change", follows, T0, "beside"),
    ])
      expect(createRecordProjection(BINDING).prepare([record]).kind).toBe("unavailable");
  });
});
