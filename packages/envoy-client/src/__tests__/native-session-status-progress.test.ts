import { expect, test } from "bun:test";
import {
  ack,
  answerTo,
  beat,
  comes,
  copy,
  idle,
  known,
  list,
  messages,
  moves,
  page,
  Rig,
  STORED,
  saveAll,
  session,
  textOf,
} from "../../test/native/session-bench";
import { heartbeatFence, heartbeatMail, status } from "../native/session";

test("HB6: fifty page copies report only the sixteenth sequence actually at the host", () => {
  const rig = new Rig()
    .start()
    .answer("mail", page(Array.from({ length: 50 }, (_, at) => copy(at + 1))));
  expect(messages(rig)).toHaveLength(16);
  expect(heartbeatMail(rig.state)).toEqual({
    mailbox_id: "m1",
    at_host: new Map([[session, 16n]]),
  });
  rig.word("m1", "handled");
  expect(heartbeatMail(rig.state)).toEqual({
    mailbox_id: "m1",
    at_host: new Map([[session, 17n]]),
  });
});

test("HB8: each read counts under the reason for which it goes", () => {
  const rig = beat(idle(), known(0n));
  const counted = () => status(rig.state).reads;
  expect(counted()).toEqual({ "from-place": 1 });
  beat(rig, known(1n)).answer("mail", page([copy(1)], 1n, { more: true }));
  expect(counted()).toEqual({ "from-place": 1, reach: 1, page: 1 });
  rig.answer("mail", page([copy(2)]));
  beat(rig, { ...known(2n), gaps: true }).answer("mail", page([], 2n));
  expect(counted()).toEqual({ "from-place": 1, reach: 1, page: 1, gaps: 1 });
  answerTo(moves(rig, page([], 0n, { mailbox_id: "m2" })), rig.last("mail"), { result: page() });
  const moved = counted();
  comes(rig, copy(3), "m1");
  expect(counted()).toEqual({ ...moved, mailbox: 1 });
});

test("HB8: ten minutes of missed live copies retain each read's reason and last receipt movement", () => {
  const rig = idle();
  saveAll(rig);
  for (let n = 1; n <= 5; n++) {
    const at = n * 120_000;
    rig
      .advance(at)
      .event({
        kind: "heartbeat",
        fence: heartbeatFence(rig.state, rig.now),
        mail: known(BigInt(n)),
      })
      .run();
    expect(status(rig.state).reads).toEqual({ "from-place": 1, reach: n });
    rig.answer("mail", page([copy(n)]));
    rig.word(`m${n}`, "handled");
    ack(rig);
    expect(status(rig.state)).toMatchObject({
      page: n,
      live: 0,
      movedAt: at,
      answered: { seq: BigInt(n) },
    });
  }
  for (let n = 6; n <= 8; n++)
    rig.event({ kind: "live", own: true, live: { mailbox_id: "m1", copy: copy(n) } }).run();
  expect(status(rig.state)).toMatchObject({
    page: 5,
    live: 3,
    reads: { "from-place": 1, reach: 5 },
    movedAt: 600_000,
  });
});

test("LO10: a late answer from the old log cannot raise the new log's lower first-list threshold", () => {
  const rig = idle();
  saveAll(rig);
  rig.event({ kind: "changes", changes: [{ id: "t", topic: "T", kind: "follow" }] }).run();
  const old = rig.last("list");
  rig
    .event({
      kind: "heartbeat",
      fence: heartbeatFence(rig.state, rig.now),
      mail: { ...known(), log_id: "l2", list_seq: 3n },
    })
    .run();
  rig.advance(10_000);
  rig.answer("list", { ...STORED, list: { ...list, log_id: "l2", list_seq: 3n } });
  saveAll(rig);
  expect(rig.state.follows.firstList).toEqual({ log_id: "l2", list_seq: 3n, write: list.write });
  const state = textOf(rig.state);
  rig
    .event({
      kind: "answer",
      call: old.call,
      answer: {
        request_id: "old",
        result: { ...STORED, status: "stored", list: { ...list, log_id: "l1", list_seq: 90211n } },
      },
    })
    .run();
  expect(textOf(rig.state)).toBe(state);
  rig
    .event({
      kind: "live",
      own: true,
      live: { mailbox_id: "m1", copy: copy(1, { log_id: "l2", list_seq: 3n }) },
    })
    .run();
  expect(messages(rig)).toEqual(["m1"]);
  expect(rig.calls("mail")).toHaveLength(1);
});

test("LO13: two passive programs adopt a newer list once and do not alternate writes", () => {
  const programs = [idle(), idle()];
  const newer = { ...list, list_seq: 20n, topics: ["T"] };
  for (const rig of programs) {
    saveAll(rig);
    const mail = { ...known(), list_seq: 20n };
    rig.event({ kind: "heartbeat", fence: heartbeatFence(rig.state, rig.now), mail }).run();
    const call = rig.last("list");
    rig.answer("list", { status: "changed", context_id: "c", list: newer });
    saveAll(rig);
    const count = rig.calls("list").length;
    rig
      .event({
        kind: "answer",
        call: call.call,
        answer: {
          request_id: "repeat",
          result: { status: "changed", context_id: "c", list: newer },
        },
      })
      .run();
    for (let now = 90_000; now <= 900_000; now += 90_000)
      rig
        .advance(now)
        .event({ kind: "heartbeat", fence: heartbeatFence(rig.state, rig.now), mail })
        .run();
    expect(rig.calls("list")).toHaveLength(count);
    expect(rig.acts.flatMap((act) => (act.kind === "save" ? act.news.takenOn : []))).toEqual([
      { topic: "T", reason: "changed_elsewhere" },
    ]);
    expect(rig.state.follows.savedList?.at?.listSeq).toBe(20n);
  }
});
