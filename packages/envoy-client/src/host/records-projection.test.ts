import { describe, expect, test } from "bun:test";
import { z } from "zod";
import type { DispatchDelivery } from "../delivery";
import type { LedgerState } from "../delivery-ledger";
import {
  attemptKey,
  decideDelivery,
  type HandledIdentity,
  type WordsKey,
  wordsKey,
} from "./identity";
import {
  createRecordProjection,
  type Debt,
  decodeHostRecord,
  encodeRecords,
  type HostRecord,
  hostRecord,
  InvalidRecordError,
  type PersonRowAttribution,
  projectRecords,
  receiptCoversRow,
  sameRow,
} from "./records";
import {
  ANSWER,
  BINDING,
  completion,
  EFFECT,
  found,
  HOUR,
  PERSON,
  RECEIPT,
  ROW,
  T0,
} from "./records-test-fixtures";
import { followChange, relayPosition, savedFollows } from "./saved-follows";

describe("a record that an older build wrote of a message", () => {
  const replaced = (record: HostRecord, change: (post: object) => object): HostRecord =>
    JSON.parse(
      JSON.stringify(record, (_key, value) =>
        typeof value === "object" && value !== null && "resource" in value ? change(value) : value
      )
    );
  const delivery: DispatchDelivery = {
    resource: "comment",
    id: PERSON.person.id,
    attempt: 1,
    mode: "steer",
    replyFields: {},
    issueKey: "CORE-1",
    body: "Look at the build.",
  };
  const debt: Debt = { kind: "answer", key: "key-1", reply: { body: "Done." }, delivery };

  test.each([
    [
      "the row it took",
      hostRecord(BINDING, "person-row", { identity: PERSON, attribution: ROW.person }, T0),
    ],
    ["its answer", completion(PERSON, { kind: "answered-command", shown: false, answer: ANSWER })],
    ["its owed answer on an issue", hostRecord(BINDING, "owed", { identity: PERSON, debt }, T0)],
  ])("reads as one of its comment in %s", (_, record) => {
    const saved = replaced(record, (post) => ({ ...post, resource: "message" }));
    const read = replaced(record, (post) =>
      "issueKey" in post ? post : { ...post, direct: true }
    );
    expect(found(decodeHostRecord(JSON.stringify(saved))).record).toEqual(read);
  });
});

describe("a new record", () => {
  const outcome = { kind: "passed-over", shown: false, reason: "late" } as const;
  const passedOver = { identity: PERSON, confirmation: "confirmed", outcome } as const;

  test("names its session and its journal, and has an id of its own where none is given", () => {
    const made = (id?: string) => hostRecord(BINDING, "completion", passedOver, T0, id);
    expect(made("done")).toEqual(completion(PERSON, outcome, "done"));
    expect(made().id).not.toBe(made().id);
  });

  test("is not made where its schema refuses it", () => {
    const follows = (topic: string) => () =>
      hostRecord(BINDING, "follow-change", { operation: "replace", topics: [topic] }, T0);
    expect(follows("notifications.team.alpha")).not.toThrow();
    expect(follows("")).toThrow(InvalidRecordError);
  });

  test("lets a build that does not know its kind pass over it only where nothing is lost by that", () => {
    const debt: Debt = { kind: "answer", key: "key-1", reply: { body: "Done." } };
    const process = { pid: 1 };
    const queued = { identity: PERSON, thread: "thread-a", digest: "digest-a", process };
    const word = { noticeId: "word", effect: EFFECT };
    const replay = { messageId: "message-a", givenAt: T0, effect: EFFECT };
    expect(hostRecord(BINDING, "completion", passedOver, T0).required).toBe(true);
    expect(hostRecord(BINDING, "owed", { identity: PERSON, debt }, T0).required).toBe(false);
    expect(hostRecord(BINDING, "queued-input", queued, T0).required).toBe(false);
    expect(hostRecord(BINDING, "hand-over", { identity: PERSON }, T0).required).toBe(false);
    expect(hostRecord(BINDING, "session-thread", { thread: "a" }, T0).required).toBe(false);
    expect(hostRecord(BINDING, "native-session", {}, T0).required).toBe(false);
    expect(hostRecord(BINDING, "notice-shown", word, T0).required).toBe(false);
    expect(hostRecord(BINDING, "operator-replay", replay, T0).required).toBe(false);
  });
});

describe("the process that started a command", () => {
  const process = { pid: 7, started: "then" };
  const command = { identity: PERSON, command: "!once" };

  test("leaves the command when a Stop takes back its start", () => {
    const started = { ...command, state: "started", process } as const;
    const start = hostRecord(BINDING, "command-state", started, T0);
    const commandsOf = (...records: readonly HostRecord[]) => [
      ...found(projectRecords(BINDING, records)).commands.values(),
    ];
    expect(commandsOf(start)).toEqual([started]);
    const withdrawn = { kind: "withdrawn", shown: false, reason: "a Stop" } as const;
    const takenBack = commandsOf(start, completion(PERSON, withdrawn));
    expect(takenBack).toEqual([{ ...command, state: "queued" }]);
  });

  test.each(["queued", "result-not-known"] as const)(
    "is passed over where an older record names it on a command that is %s",
    (state) => {
      const record = hostRecord(BINDING, "command-state", { ...command, state }, T0);
      const older = JSON.stringify({ ...record, payload: { ...record.payload, process } });
      expect(found(decodeHostRecord(older)).record?.payload).toMatchObject({ ...command, state });
      const read = found(createRecordProjection(BINDING).append([older]));
      expect([...read.commands.values()]).toMatchObject([{ ...command, state }]);
    }
  );
});

describe("append only record projection", () => {
  test("retains 20001 completions and identities older than 72 hours without count eviction", () => {
    const records = Array.from({ length: 20_001 }, (_, index) =>
      completion(
        {
          sessionId: BINDING.sessionId,
          source: "dispatch",
          eventId: `event-${index}`,
        },
        { kind: "conversation", shown: true, effect: EFFECT },
        `completion-${index}`
      )
    );
    const view = found(projectRecords(BINDING, records));
    expect(view.completions).toHaveLength(20_001);
    for (const eventId of ["event-0", "event-10000", "event-20000"]) {
      expect(
        decideDelivery(
          view,
          { sessionId: BINDING.sessionId, source: "dispatch", eventId },
          undefined,
          T0 + 1000 * HOUR
        ).kind
      ).toBe("handled");
    }
  });

  describe("what a host owes", () => {
    const card = (eventId: string): HandledIdentity => ({
      sessionId: BINDING.sessionId,
      source: "github",
      eventId,
    });
    const owes = (identity: HandledIdentity, debt: Debt, id: string): HostRecord => ({
      format: 1,
      required: false,
      ...BINDING,
      id,
      recordedAt: T0,
      kind: "owed",
      payload: { identity, debt },
    });
    const text = (raw: string): Debt => ({ kind: "card", subject: "notifications.team.a", raw });
    const passedOver = { kind: "passed-over", shown: false, reason: "late" } as const;
    const owedOf = (...records: readonly HostRecord[]) =>
      found(projectRecords(BINDING, records)).owed.map(({ identity, debt }) => [
        identity.eventId,
        debt,
      ]);

    test("stands in the order of its first save, each message once with what was saved last", () => {
      expect(
        owedOf(
          owes(card("one"), text("first"), "1"),
          owes(card("two"), text("second"), "2"),
          owes(card("one"), text("first, saved again"), "3")
        )
      ).toEqual([
        ["one", text("first, saved again")],
        ["two", text("second")],
      ]);
    });

    test("ends with a completion of the message, also where the save lands after it", () => {
      const done = completion(card("one"), passedOver, "done");
      expect(owedOf(owes(card("one"), text("first"), "1"), done)).toEqual([]);
      expect(owedOf(done, owes(card("one"), text("first"), "1"))).toEqual([]);
      expect(owedOf(owes(card("two"), text("second"), "2"), done)).toHaveLength(1);
    });

    test("ends with a completion of its attempt in another mode, but not where that copy was only passed over", () => {
      const sent: HandledIdentity = { ...PERSON, person: { ...PERSON.person, mode: "steer" } };
      const answer: Debt = { kind: "answer", key: "key-1", reply: { body: "Done." } };
      const shown = completion(
        sent,
        { kind: "conversation", shown: true, effect: EFFECT },
        "shown"
      );
      expect(owedOf(owes(PERSON, answer, "1"), shown)).toEqual([]);
      expect(owedOf(shown, owes(PERSON, answer, "1"))).toEqual([]);
      expect(owedOf(owes(PERSON, answer, "1"), completion(sent, passedOver, "late"))).toHaveLength(
        1
      );
      expect(owedOf(owes(sent, answer, "1"), owes(PERSON, answer, "2"))).toHaveLength(1);
    });

    test("stays owed when only a copy that shows to nobody was handled", () => {
      const quiet = completion({ ...card("one"), silent: true }, passedOver, "quiet");
      expect(owedOf(owes(card("one"), text("first"), "1"), quiet)).toHaveLength(1);
      expect(owedOf(quiet, owes(card("one"), text("first"), "1"))).toHaveLength(1);
    });

    test("ends without a completion where another session took it over", () => {
      const view = found(
        projectRecords(BINDING, [
          owes(card("one"), text("first"), "1"),
          owes(card("one"), { kind: "none", movedTo: "session-after-clear" }, "2"),
        ])
      );
      expect(view.owed).toEqual([]);
      expect(decideDelivery(view, card("one"), undefined, T0).kind).toBe("unseen");
    });

    test("does not make its message a handled one", () => {
      const view = found(projectRecords(BINDING, [owes(card("one"), text("first"), "1")]));
      expect(decideDelivery(view, card("one"), undefined, T0).kind).toBe("unseen");
    });

    test("keeps an answer exactly as it was sent, with its key", () => {
      const answer: Debt = {
        kind: "answer",
        key: "key-1",
        reply: { body: "Done.", command_outcome: "ran", followUp: true },
        mayBeStored: true,
      };
      const written = JSON.stringify(owes(PERSON, answer, "1"));
      expect(found(projectRecords(BINDING, [written])).owed).toEqual([
        { identity: PERSON, debt: answer },
      ]);
    });

    test("of another recipient is refused", () => {
      const stranger = { ...card("one"), sessionId: "recipient-b" };
      expect(projectRecords(BINDING, [owes(stranger, text("first"), "1")]).kind).toBe(
        "unavailable"
      );
    });
  });

  test("preserves optional unknown raw records and optional fields byte for byte", () => {
    const unknown =
      ' { "format":9,"required":false,"sessionId":"recipient-a","journalId":"journal-a","id":"future-a","recordedAt":1,"kind":"future-kind","payload":{"future":true} }\n';
    const known = `${JSON.stringify({ ...completion(PERSON, { kind: "passed-over", shown: false, reason: "late" }), future: { words: "kept" } })}\n`;
    const view = found(projectRecords(BINDING, [unknown, known]));
    expect(encodeRecords(view)).toBe(unknown + known);
    expect(view.records[0]?.record).toBeUndefined();
    expect(view.completions).toHaveLength(1);
    expect(
      decideDelivery(
        view,
        { sessionId: BINDING.sessionId, source: "dispatch", eventId: "future-a" },
        undefined,
        T0
      ).kind
    ).toBe("unseen");
  });

  test.each([
    ["an outcome", "completion", { outcome: { kind: "future", shown: false } }],
    [
      "a mode",
      "completion",
      { identity: { ...PERSON, person: { ...PERSON.person, mode: "future" } } },
    ],
    ["a follow operation", "follow-change", { operation: "future" }],
    [
      "an outcome of a queue run",
      "person-row",
      {
        attribution: {
          ...PERSON.person,
          recipient: BINDING.sessionId,
          uuid: "input",
          queueOutcome: "future",
        },
      },
    ],
  ] as const)(
    "a later build that adds %s gives that record the next format, since this one stops at it in its own",
    (_, kind, added) => {
      const known = completion(PERSON, { kind: "passed-over", shown: false, reason: "late" });
      const later = {
        ...known,
        id: "later",
        required: false,
        kind,
        payload: { ...known.payload, ...added },
      };
      expect(projectRecords(BINDING, [JSON.stringify(later), known]).kind).toBe("unavailable");
      const next = JSON.stringify({ ...later, format: 2 });
      const view = found(projectRecords(BINDING, [next, known]));
      expect(view.completions).toHaveLength(1);
      expect(encodeRecords(view)).toStartWith(next);
    }
  );

  test("blocks mandatory unsupported records complete corruption and inconsistent outcomes", () => {
    const base = completion(PERSON, { kind: "passed-over", shown: false, reason: "late" });
    for (const value of [
      { ...base, format: 2 },
      { ...base, kind: "future-required" },
      {
        ...base,
        payload: {
          identity: PERSON,
          confirmation: "confirmed",
          outcome: { kind: "conversation", shown: false, effect: EFFECT },
        },
      },
      {
        ...base,
        payload: {
          identity: PERSON,
          confirmation: "confirmed",
          outcome: { kind: "withdrawn", shown: true, reason: "no" },
        },
      },
      { ...base, journalId: "another-journal" },
      "{complete invalid json}\n",
    ])
      expect(
        projectRecords(BINDING, [
          JSON.stringify(value) === undefined
            ? ""
            : typeof value === "string"
              ? value
              : JSON.stringify(value),
        ]).kind
      ).toBe("unavailable");
    expect(decodeHostRecord({ ...base, required: false, payload: { malformed: true } }).kind).toBe(
      "unavailable"
    );
  });

  test("binds byte receipts to exact bytes and rejects rewritten or wrong owner references", () => {
    const row = {
      ...ROW,
      location: {
        kind: "bytes",
        fileId: "/canonical/transcript.jsonl",
        startByte: 4,
        endByteExclusive: 32,
        digest: "a".repeat(64),
      },
    } as const;
    const receipt = { ...RECEIPT, frontier: { ...row.location } };
    expect(receiptCoversRow(receipt, row)).toBe(true);
    expect(
      receiptCoversRow({ ...receipt, frontier: { ...row.location, digest: "b".repeat(64) } }, row)
    ).toBe(false);
    expect(receiptCoversRow({ ...receipt, frontier: { ...row.location, startByte: 0 } }, row)).toBe(
      false
    );
    expect(
      receiptCoversRow({ ...receipt, frontier: { ...row.location, endByteExclusive: 64 } }, row)
    ).toBe(false);
    expect(sameRow(row, { ...row, journal: { ...row.journal, incarnation: "rewritten" } })).toBe(
      false
    );
    const malformed = {
      ...completion(PERSON, { kind: "conversation", shown: true, effect: EFFECT }),
      payload: {
        identity: PERSON,
        confirmation: "confirmed",
        outcome: {
          kind: "conversation",
          shown: true,
          effect: {
            ...EFFECT,
            receipt: { ...RECEIPT, fence: { kind: "keeper", generation: "keeper-7" } },
          },
        },
      },
    };
    expect(decodeHostRecord(malformed).kind).toBe("unavailable");
  });

  test("updates display without changing stop outcome and starts the window at late confirmation", () => {
    const stop = completion(PERSON, { kind: "stop-not-known", shown: false, answer: ANSWER });
    const before = found(projectRecords(BINDING, [stop]));
    const next = { ...PERSON, eventId: "later-attempt", person: { ...PERSON.person, attempt: 2 } };
    expect(decideDelivery(before, next, undefined, T0 + HOUR).kind).toBe("unseen");
    const view = found(
      projectRecords(BINDING, [
        stop,
        {
          format: 1,
          required: true,
          ...BINDING,
          id: "late-display",
          recordedAt: T0 + 100 * HOUR,
          kind: "display-confirmed",
          payload: { completionId: stop.id, effect: { ...EFFECT, confirmedAt: T0 + 100 * HOUR } },
        },
      ])
    );
    expect(view.completions[0]?.outcome).toEqual({
      kind: "stop-not-known",
      shown: false,
      answer: ANSWER,
    });
    expect(view.completions[0]?.shown).toBe(true);
    expect(decideDelivery(view, next, undefined, T0 + 171 * HOUR).kind).toBe("handled");
    expect(decideDelivery(view, next, undefined, T0 + 173 * HOUR).kind).toBe("unseen");
  });

  test("keeps attribution and acceptance nonterminal and folds follows gaps positions and batched comment metadata", () => {
    const view = found(
      projectRecords(BINDING, [
        {
          format: 1,
          required: true,
          ...BINDING,
          id: "accept",
          recordedAt: T0,
          kind: "acceptance-attempt",
          payload: { identity: PERSON, acceptedAt: T0 },
        },
        {
          format: 1,
          required: true,
          ...BINDING,
          id: "attribute",
          recordedAt: T0,
          kind: "person-row",
          payload: { identity: PERSON, attribution: ROW.person },
        },
        {
          format: 1,
          required: true,
          ...BINDING,
          id: "follow",
          recordedAt: T0,
          kind: "follow-change",
          payload: { operation: "replace", topics: ["X", "R"] },
        },
        {
          format: 1,
          required: true,
          ...BINDING,
          id: "unfollow",
          recordedAt: T0,
          kind: "follow-change",
          payload: { operation: "change", added: {}, removed: { topics: ["X"] } },
        },
        {
          format: 1,
          required: true,
          ...BINDING,
          id: "position-2",
          recordedAt: T0,
          kind: "relay-position",
          payload: { consumer: "mail", sequence: 2 },
        },
        {
          format: 1,
          required: true,
          ...BINDING,
          id: "position-1",
          recordedAt: T0,
          kind: "relay-position",
          payload: { consumer: "mail", sequence: 1 },
        },
        {
          format: 1,
          required: true,
          ...BINDING,
          id: "gap",
          recordedAt: T0,
          kind: "gap",
          payload: { gapId: "loss-a", effect: EFFECT, detail: "one loss" },
        },
      ])
    );
    expect(decideDelivery(view, PERSON, undefined, T0).kind).toBe("unseen");
    expect(view.personRows.size).toBe(0);
    const texts: readonly [HandledIdentity, PersonRowAttribution | undefined][] = [
      [{ ...PERSON, person: { ...PERSON.person, mode: "steer" } }, ROW.person],
      [{ ...PERSON, person: { ...PERSON.person, edited_at: "2026-12-27T12:01:00Z" } }, undefined],
    ];
    for (const [copy, attribution] of texts) {
      expect(view.personAttributions.get(wordsKey(copy) as WordsKey)).toEqual(attribution);
      expect(view.attempts.has(attemptKey(copy) ?? "")).toBe(true);
    }
    expect(savedFollows(view).state).toEqual({ topics: ["R"] });
    expect(view.relayPositions.get("mail")).toBe(2);
    expect(view.gaps.size).toBe(1);
  });

  test("a Stop saved on an attempt is read with it, and a field of a later build stays in the attempt", () => {
    const attempt = (id: string, added: object) => ({
      format: 1,
      required: true,
      ...BINDING,
      id,
      recordedAt: T0,
      kind: "acceptance-attempt",
      payload: { identity: PERSON, acceptedAt: T0, ...added },
    });
    const saved = [
      attempt("asked", {}),
      attempt("stopped", { stoppedAt: T0 + 1 }),
      attempt("asked-again", { future: "kept" }),
    ].map((record) => `${JSON.stringify(record)}\n`);
    const view = found(projectRecords(BINDING, saved));
    const payload = view.attempts.get(attemptKey(PERSON) ?? "")?.payload;
    expect(payload).toEqual({ identity: PERSON, acceptedAt: T0, stoppedAt: T0 + 1 });
    expect(encodeRecords(view)).toBe(saved.join(""));
  });

  test("tells what became of a text by the copy that showed after one that was passed over", () => {
    const late = { kind: "passed-over", shown: false, reason: "a late side question" } as const;
    const sent: HandledIdentity = { ...PERSON, person: { ...PERSON.person, mode: "steer" } };
    const view = found(
      projectRecords(BINDING, [
        completion(PERSON, late, "late"),
        completion(PERSON, late, "late-again"),
        completion(sent, { kind: "conversation", shown: true, effect: EFFECT }, "shown"),
      ])
    );
    expect(view.completionByAttempt.get(wordsKey(PERSON) as WordsKey)?.id).toBe("shown");
  });
});

test("prepares append batches without mutating decisions and commits only after storage accepts", () => {
  const projection = createRecordProjection(BINDING);
  const record = completion(PERSON, { kind: "conversation", shown: true, effect: EFFECT });
  const prepared = found(projection.prepare([record]));
  expect(found(projection.read()).completions).toHaveLength(0);
  expect(decideDelivery(found(projection.read()), PERSON, undefined, T0).kind).toBe("unseen");
  expect(found(prepared.commit()).completions).toHaveLength(1);
  expect(decideDelivery(found(projection.read()), PERSON, undefined, T0).kind).toBe("handled");
  const invalid = projection.prepare([
    {
      ...record,
      payload: {
        identity: PERSON,
        confirmation: "confirmed",
        outcome: { kind: "failed", shown: false, reason: "different same id" },
      },
    },
  ]);
  expect(invalid.kind).toBe("unavailable");
  expect(found(projection.read()).completions).toHaveLength(1);
});

test("rejects invalid cross record batches without exposing earlier records", () => {
  const projection = createRecordProjection(BINDING);
  const record = completion(PERSON, { kind: "conversation", shown: true, effect: EFFECT });
  const invalid = projection.prepare([
    record,
    {
      format: 1,
      required: true,
      ...BINDING,
      id: "orphan-display",
      recordedAt: T0,
      kind: "display-confirmed",
      payload: { completionId: "missing-completion", effect: EFFECT },
    },
  ]);
  expect(invalid.kind).toBe("unavailable");
  expect(found(projection.read()).completions).toHaveLength(0);
  const valid = found(
    projection.prepare([
      record,
      {
        format: 1,
        required: true,
        ...BINDING,
        id: "display",
        recordedAt: T0,
        kind: "display-confirmed",
        payload: { completionId: record.id, effect: EFFECT },
      },
    ])
  );
  expect(found(valid.commit()).completions).toHaveLength(1);
});

test("an invalid follow record refuses the whole append before changing owed topics", () => {
  for (const invalid of [-1, "yesterday", null]) {
    for (const [kind, payload] of [
      [
        "follow-change",
        { operation: "replace", topics: ["new-topic"], since: { "new-topic": invalid } },
      ],
      [
        "follow-change",
        { operation: "replace", topics: ["new-topic"], ended: { "new-topic": invalid } },
      ],
      ["follow-change", { operation: "change", added: { topics: invalid }, removed: {} }],
      ["follow-change", { operation: "change", added: {}, removed: { topics: invalid } }],
      ["relay-position", { consumer: "mail", sequence: 9, follows: { "old-topic": invalid } }],
      ["relay-position", { consumer: "mail", sequence: 9, ended: { "old-topic": invalid } }],
    ] as const) {
      const projection = createRecordProjection(BINDING);
      const base = { format: 1, required: true, ...BINDING, recordedAt: T0 };
      found(
        projection.append([
          JSON.stringify({
            ...base,
            id: "old-follow",
            kind: "follow-change",
            payload: { operation: "replace", topics: ["old-topic"] },
          }),
        ])
      );
      const batch = projection.prepare([
        JSON.stringify({
          ...base,
          id: "new-follow",
          kind: "follow-change",
          payload: { operation: "change", added: { topics: ["new-topic"] }, removed: {} },
        }),
        JSON.stringify({ ...base, id: "invalid", kind, payload }),
      ]);
      expect(batch.kind).toBe("unavailable");
      expect(savedFollows(found(projection.read())).state?.topics).toEqual(["old-topic"]);
    }
  }
});

test("a topic that was left keeps its follow time until a position says when that ended", () => {
  const record = (id: string, kind: string, payload: unknown) =>
    JSON.stringify({ format: 1, required: true, ...BINDING, recordedAt: T0, id, kind, payload });
  const position = (times: object) => ({ consumer: "mail", sequence: 1, ...times });
  const killedBeforeTheEnd = [
    record("follow", "follow-change", { operation: "replace", topics: ["role"] }),
    record("position", "relay-position", position({ follows: { role: T0 - HOUR } })),
    record("left", "follow-change", {
      operation: "change",
      added: {},
      removed: { topics: ["role"] },
    }),
  ];
  const left = savedFollows(found(projectRecords(BINDING, killedBeforeTheEnd)));
  expect(left.state).toEqual({ topics: [] });
  expect(left.position?.follows).toEqual({ role: T0 - HOUR });

  const drained = record("drained", "relay-position", position({ follows: {} }));
  const later = savedFollows(found(projectRecords(BINDING, [...killedBeforeTheEnd, drained])));
  expect(later.position?.follows).toEqual({});
});

describe("the time of a follow, where more than one process saves it", () => {
  const T = "notifications.team.deploys";
  const followed = { operation: "change", added: { topics: [T] }, removed: {} };
  const left = { operation: "change", added: {}, removed: { topics: [T] } };
  const at = (since?: number) => ({
    consumer: "mail",
    sequence: 1,
    follows: since === undefined ? {} : { [T]: since },
  });

  const LEFT_AT = 40;

  test.each([
    ["the other process follows the topic too", [followed, at(10), followed, at(30)], 10],
    ["the other process saves a later time with its position", [followed, at(10), at(30)], 10],
    ["the other process saves a position without the topic", [followed, at(10), at()], 10],
    ["the topic was left and followed again", [followed, at(10), left, followed, at(50)], 50],
    [
      "the other process saves the earlier time after that of the new follow",
      [followed, at(10), left, followed, at(50), at(10)],
      50,
    ],
    [
      "the other process saves the earlier time before that of the new follow",
      [followed, at(10), left, followed, at(10), at(50)],
      50,
    ],
    [
      "the topic was left twice",
      [followed, at(10), left, followed, left, followed, at(10), at(70), at(90)],
      70,
    ],
    [
      "the new follow saves its position before its line, and the other process the earlier time after both",
      [followed, at(10), left, at(50), followed, at(10)],
      50,
    ],
    [
      "the other process saves the earlier time between the position and the line of the new follow",
      [followed, at(10), left, at(50), at(10), followed, at(50)],
      50,
    ],
    [
      "the other process saves a later time of the follow that has ended",
      [followed, at(10), left, at(30), followed, at(50)],
      50,
    ],
    ["the topic was left for good", [followed, at(10), left, at()], undefined],
  ] as const)("where %s", (_what, payloads, since) => {
    const lines = payloads.map((payload, index) =>
      JSON.stringify({
        format: 1,
        required: true,
        ...BINDING,
        recordedAt: LEFT_AT,
        id: `record-${index}`,
        kind: "operation" in payload ? "follow-change" : "relay-position",
        payload,
      })
    );
    const { position } = savedFollows(found(projectRecords(BINDING, lines)));
    expect(position?.follows).toEqual(since === undefined ? {} : { [T]: since });
  });
});

test("a topic has the time of the line that left it last", () => {
  const T = "notifications.team.deploys";
  const follow = { operation: "change", added: { topics: [T] }, removed: {} };
  const leave = { operation: "change", added: {}, removed: { topics: [T] } };
  const replace = { operation: "replace", topics: [] };
  const made = (fields: object = {}) => ({ ...replace, takenFrom: "state", ...fields });
  const fileAt = (ms: number) => `state@${ms}000000`;
  const leftAt = (...payloads: readonly unknown[]) =>
    savedFollows(
      found(
        projectRecords(
          BINDING,
          payloads.map((payload, index) =>
            JSON.stringify({
              format: 1,
              required: true,
              ...BINDING,
              recordedAt: T0 + index,
              id: `record-${index}`,
              kind: "follow-change",
              payload,
            })
          )
        )
      )
    ).leftAt.get(T);
  expect([
    leftAt(follow),
    leftAt(follow, leave, leave),
    leftAt(follow, leave, follow, leave),
    leftAt(follow, replace),
    leftAt(follow, leave, follow, made()),
    leftAt(follow, made({ unfollowed: [T] })),
    leftAt(follow, made({ unfollowed: [T], takenFrom: fileAt(T0 - HOUR) })),
    leftAt(follow, made({ unfollowed: [T], takenFrom: fileAt(T0 + HOUR) })),
    leftAt(follow, made({ since: {}, ended: { [T]: T0 - HOUR } })),
  ]).toEqual([undefined, T0 + 1, T0 + 3, T0 + 1, undefined, T0 + 1, T0 - HOUR, T0 + 1, undefined]);
});

describe("the names that the agent asked for", () => {
  const TOPIC = "notifications.team.deploys";
  const WIDE = `${TOPIC}.>`;
  const both = {
    operation: "change",
    added: { topics: [TOPIC, WIDE], asked: [TOPIC, WIDE] },
    removed: {},
  };
  const change = (added: object, removed: object) => ({ operation: "change", added, removed });
  const saved = (payloads: readonly unknown[]) =>
    savedFollows(
      found(
        projectRecords(
          BINDING,
          payloads.map((payload, index) =>
            JSON.stringify({
              format: 1,
              required: true,
              ...BINDING,
              recordedAt: T0,
              id: `follow-${index}`,
              kind: "follow-change",
              payload,
            })
          )
        )
      )
    ).state;

  const rows: readonly (readonly [string, readonly unknown[], LedgerState])[] = [
    [
      "a record without names gives none",
      [{ operation: "replace", topics: [TOPIC, WIDE] }],
      { topics: [TOPIC, WIDE] },
    ],
    [
      "a change of the names alone counts",
      [change({ topics: [TOPIC, WIDE], asked: [WIDE] }, {}), change({ asked: [TOPIC] }, {})],
      { topics: [TOPIC, WIDE], asked: [WIDE, TOPIC] },
    ],
    [
      "a removed wide form leaves the name of its topic",
      [both, change({}, { topics: [WIDE], asked: [WIDE] })],
      { topics: [TOPIC], asked: [TOPIC] },
    ],
    [
      "a removal that says nothing about names ends the names of its topics, also for a later follow",
      [both, change({}, { topics: [TOPIC, WIDE] }), change({ topics: [TOPIC, WIDE] }, {})],
      { topics: [TOPIC, WIDE] },
    ],
    [
      "a new list without names ends each name",
      [both, { operation: "replace", topics: [TOPIC, WIDE] }],
      { topics: [TOPIC, WIDE] },
    ],
  ];
  test.each(rows)("%s", (_, payloads, state) => {
    expect(saved(payloads)).toEqual(state);
  });

  test("a reader whose form has no names follows the same topics, in each record of a run", () => {
    const text = z.string();
    const lists = z.object({
      topics: z.array(text).optional(),
      unfollowed: z.array(text).optional(),
      unreleasedShortKeys: z.array(text).optional(),
    });
    const withoutNames = z.discriminatedUnion("operation", [
      lists.extend({ operation: z.literal("replace"), topics: z.array(text) }),
      z.object({ operation: z.literal("change"), added: lists, removed: lists }),
    ]);
    const states: readonly LedgerState[] = [
      { topics: [TOPIC, WIDE], asked: [WIDE] },
      { topics: [TOPIC, WIDE], asked: [WIDE, TOPIC] },
      { topics: [TOPIC], asked: [TOPIC], unfollowed: [WIDE] },
      { topics: [], unfollowed: [WIDE, TOPIC] },
    ];
    const written = states.map((state, index) => followChange(states[index - 1], state));
    for (const [index, { asked: _names, ...state }] of states.entries()) {
      const run = written.slice(0, index + 1);
      expect(saved(run)).toEqual(states[index]);
      expect(saved(run.map((payload) => withoutNames.parse(payload)))).toEqual(state);
    }
  });

  test("a save holds only the names that changed", () => {
    const before = { topics: [TOPIC, WIDE], asked: [WIDE] };
    expect(followChange(before, { ...before, asked: [TOPIC, WIDE] })).toEqual({
      operation: "change",
      added: { asked: [TOPIC] },
      removed: {},
    });
  });
});

test("a damaged list of owed frames refuses the append instead of forgetting what a topic is owed", () => {
  const base = { format: 1, required: true, ...BINDING, recordedAt: T0 };
  const owed = { seq: 5, subject: "notifications.team.deploys", stored_at: "2026-12-27T00:00:00Z" };
  const position = (drain: unknown) =>
    JSON.stringify({
      ...base,
      id: "position",
      kind: "relay-position",
      payload: {
        consumer: "mail",
        sequence: 4,
        ended: { "notifications.team.deploys": T0 },
        drain,
      },
    });
  for (const damaged of [
    { owed: [{ ...owed, seq: "5" }] },
    { owed: [{ ...owed, subject: "" }] },
    { owed: [{ seq: 5, subject: owed.subject }] },
    {},
  ])
    expect(createRecordProjection(BINDING).prepare([position(damaged)]).kind).toBe("unavailable");
  expect(createRecordProjection(BINDING).prepare([position({ owed: [owed] })]).kind).toBe("found");
});

describe("gap state round trip through relay-position records", () => {
  const record = (id: string, kind: string, payload: unknown) =>
    JSON.stringify({ format: 1, required: true, ...BINDING, recordedAt: T0, id, kind, payload });
  const position = (fields: object) => ({ consumer: "stream-1", sequence: 5, ...fields });

  test("gap_floor and gap_pending survive a full position write and read", () => {
    const records = [
      record(
        "p1",
        "relay-position",
        position({
          follows: { topic: T0 },
          gap_floor: 150,
          gap_pending: true,
        })
      ),
    ];
    const result = savedFollows(found(projectRecords(BINDING, records)));
    expect(result.position?.gap_floor).toBe(150);
    expect(result.position?.gap_pending).toBe(true);
    expect(result.position?.resume).toEqual({ stream_id: "stream-1", seq: 5 });
  });

  test("a compact position (cursor only) preserves gap state from an earlier full write", () => {
    const records = [
      record(
        "p1",
        "relay-position",
        position({
          follows: { topic: T0 },
          gap_floor: 100,
          gap_pending: true,
        })
      ),
      record("p2", "relay-position", { consumer: "stream-1", sequence: 6 }),
    ];
    const result = savedFollows(found(projectRecords(BINDING, records)));
    expect(result.position?.resume).toEqual({ stream_id: "stream-1", seq: 6 });
    expect(result.position?.follows).toEqual({ topic: T0 });
    expect(result.position?.gap_floor).toBe(100);
    expect(result.position?.gap_pending).toBe(true);
  });

  test("a full write that clears gap_pending is not revived by a later compact position", () => {
    const records = [
      record(
        "p1",
        "relay-position",
        position({
          follows: { topic: T0 },
          gap_floor: 100,
          gap_pending: true,
        })
      ),
      record(
        "p2",
        "relay-position",
        position({
          follows: { topic: T0 },
          gap_floor: 100,
        })
      ),
      record("p3", "relay-position", { consumer: "stream-1", sequence: 7 }),
    ];
    const result = savedFollows(found(projectRecords(BINDING, records)));
    expect(result.position?.resume).toEqual({ stream_id: "stream-1", seq: 7 });
    expect(result.position?.gap_floor).toBe(100);
    expect(result.position?.gap_pending).toBeUndefined();
  });

  test("a stream change clears gap state from the earlier stream", () => {
    const records = [
      record(
        "p1",
        "relay-position",
        position({
          follows: { topic: T0 },
          gap_floor: 150,
          gap_pending: true,
        })
      ),
      record("p2", "relay-position", {
        consumer: "stream-2",
        sequence: 3,
        follows: { topic: T0 },
      }),
    ];
    const result = savedFollows(found(projectRecords(BINDING, records)));
    expect(result.position?.resume).toEqual({ stream_id: "stream-2", seq: 3 });
    expect(result.position?.gap_floor).toBeUndefined();
    expect(result.position?.gap_pending).toBeUndefined();
  });

  test("a cleared gap_pending does not revive from an earlier record", () => {
    const records = [
      record(
        "p1",
        "relay-position",
        position({
          follows: { topic: T0 },
          gap_floor: 150,
          gap_pending: true,
        })
      ),
      record(
        "p2",
        "relay-position",
        position({
          follows: { topic: T0 },
          gap_floor: 150,
        })
      ),
    ];
    const result = savedFollows(found(projectRecords(BINDING, records)));
    expect(result.position?.gap_floor).toBe(150);
    expect(result.position?.gap_pending).toBeUndefined();
  });

  test("gap_pending true on a different stream after a cleared one does not leak backward", () => {
    const records = [
      record(
        "p1",
        "relay-position",
        position({
          follows: { topic: T0 },
          gap_floor: 150,
          gap_pending: true,
        })
      ),
      record(
        "p2",
        "relay-position",
        position({
          follows: { topic: T0 },
          gap_floor: 150,
        })
      ),
      record("p3", "relay-position", {
        consumer: "stream-2",
        sequence: 1,
        follows: { topic: T0 },
        gap_pending: true,
      }),
    ];
    const result = savedFollows(found(projectRecords(BINDING, records)));
    expect(result.position?.resume).toEqual({ stream_id: "stream-2", seq: 1 });
    expect(result.position?.gap_floor).toBeUndefined();
    expect(result.position?.gap_pending).toBe(true);
  });

  test("a compact position on a different stream does not inherit the prior stream's gap flags", () => {
    const records = [
      record(
        "p1",
        "relay-position",
        position({
          follows: { topic: T0 },
          gap_floor: 150,
          gap_pending: true,
        })
      ),
      record("p2", "relay-position", { consumer: "stream-2", sequence: 1 }),
    ];
    const result = savedFollows(found(projectRecords(BINDING, records)));
    expect(result.position?.resume).toEqual({ stream_id: "stream-2", seq: 1 });
    expect(result.position?.follows).toEqual({ topic: T0 });
    expect(result.position?.gap_floor).toBeUndefined();
    expect(result.position?.gap_pending).toBeUndefined();
  });

  test("a compact position on a different stream preserves follows but clears gap state", () => {
    const records = [
      record(
        "p1",
        "relay-position",
        position({
          follows: { alpha: T0, beta: T0 - HOUR },
          ended: { gamma: T0 },
          gap_floor: 200,
          gap_pending: true,
        })
      ),
      record("p2", "relay-position", { consumer: "stream-2", sequence: 3 }),
    ];
    const result = savedFollows(found(projectRecords(BINDING, records)));
    expect(result.position?.resume).toEqual({ stream_id: "stream-2", seq: 3 });
    expect(result.position?.follows).toEqual({ alpha: T0, beta: T0 - HOUR });
    expect(result.position?.ended).toEqual({ gamma: T0 });
    expect(result.position?.gap_floor).toBeUndefined();
    expect(result.position?.gap_pending).toBeUndefined();
  });
});

describe("relayPosition serialization round trip", () => {
  const serialize = (id: string, snapshot: Parameters<typeof relayPosition>[0]) =>
    JSON.stringify({
      format: 1,
      required: true,
      ...BINDING,
      recordedAt: T0,
      id,
      kind: "relay-position",
      payload: relayPosition(snapshot),
    });

  test("a full snapshot survives the production serializer and reader", () => {
    const snapshot = {
      resume: { stream_id: "stream-1", seq: 10 },
      gap_floor: 200,
      gap_pending: true,
      follows: { topic: T0 },
    } as const;
    const records = [serialize("p1", snapshot)];
    const result = savedFollows(found(projectRecords(BINDING, records)));
    expect(result.position?.resume).toEqual({ stream_id: "stream-1", seq: 10 });
    expect(result.position?.gap_floor).toBe(200);
    expect(result.position?.gap_pending).toBe(true);
    expect(result.position?.follows).toEqual({ topic: T0 });
  });

  test("a cleared snapshot written through relayPosition drops gap_pending", () => {
    const full = {
      resume: { stream_id: "stream-1", seq: 10 },
      gap_floor: 200,
      gap_pending: true,
      follows: { topic: T0 },
    } as const;
    const cleared = {
      resume: { stream_id: "stream-1", seq: 11 },
      gap_floor: 200,
      follows: { topic: T0 },
    } as const;
    const records = [serialize("p1", full), serialize("p2", cleared)];
    const result = savedFollows(found(projectRecords(BINDING, records)));
    expect(result.position?.gap_floor).toBe(200);
    expect(result.position?.gap_pending).toBeUndefined();
  });

  test("a compressed cursor-only record after a full write preserves gap state on same stream", () => {
    const full = {
      resume: { stream_id: "stream-1", seq: 10 },
      gap_floor: 150,
      gap_pending: true,
      follows: { topic: T0 },
    } as const;
    const { consumer, sequence } = relayPosition({
      resume: { stream_id: "stream-1", seq: 11 },
      follows: { topic: T0 },
    });
    const records = [
      serialize("p1", full),
      JSON.stringify({
        format: 1,
        required: true,
        ...BINDING,
        recordedAt: T0,
        id: "p2",
        kind: "relay-position",
        payload: { consumer, sequence },
      }),
    ];
    const result = savedFollows(found(projectRecords(BINDING, records)));
    expect(result.position?.resume).toEqual({ stream_id: "stream-1", seq: 11 });
    expect(result.position?.gap_floor).toBe(150);
    expect(result.position?.gap_pending).toBe(true);
  });

  test("a compressed cursor on a new stream does not carry gap state from the previous stream", () => {
    const full = {
      resume: { stream_id: "stream-1", seq: 10 },
      gap_floor: 150,
      gap_pending: true,
      follows: { topic: T0 },
    } as const;
    const { consumer, sequence } = relayPosition({
      resume: { stream_id: "stream-2", seq: 1 },
      follows: { topic: T0 },
    });
    const records = [
      serialize("p1", full),
      JSON.stringify({
        format: 1,
        required: true,
        ...BINDING,
        recordedAt: T0,
        id: "p2",
        kind: "relay-position",
        payload: { consumer, sequence },
      }),
    ];
    const result = savedFollows(found(projectRecords(BINDING, records)));
    expect(result.position?.resume).toEqual({ stream_id: "stream-2", seq: 1 });
    expect(result.position?.follows).toEqual({ topic: T0 });
    expect(result.position?.gap_floor).toBeUndefined();
    expect(result.position?.gap_pending).toBeUndefined();
  });
});
