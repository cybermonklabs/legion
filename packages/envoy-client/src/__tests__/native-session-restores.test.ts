import { expect, test } from "bun:test";
import { heartbeatFence } from "../native/session";
import { copy, list, page, Rig, session } from "./native-session.test";
import { ack, currentReceipt, idle, messages } from "./native-session-cases.test";
import { known } from "./native-session-step.test";
import { withOptions } from "./native-session-topics.test";

test("RI2: rights reveal a lower hidden id without redelivering open or handled ids", () => {
  const rig = new Rig().start().answer("mail", page([copy(5), copy(7), copy(8)]));
  rig.word("m7", "handled").word("m8", "handled");
  rig.event({ kind: "rights" }).event({ kind: "up" }).run();
  rig
    .answer("list", { status: "stored", list, added: [], refused: [] })
    .answer("mail", page([copy(5), copy(6), copy(7), copy(8)]));
  expect(messages(rig)).toEqual(["m5", "m7", "m8", "m6"]);
});

test("LO1: five open and two handled copies take restored numbers without duplicate host calls", () => {
  const rig = new Rig()
    .start()
    .answer("mail", page(Array.from({ length: 7 }, (_, n) => copy(n + 1))));
  rig.word("m6", "handled").word("m7", "handled");
  rig
    .event({
      kind: "heartbeat",
      fence: heartbeatFence(rig.state),
      mail: { ...known(), mailbox_id: "m2" },
    })
    .run();
  rig.answer(
    "mail",
    page(
      Array.from({ length: 7 }, (_, n) => copy(11 + n, { message_id: `m${n + 1}` })),
      17n,
      { mailbox_id: "m2" }
    )
  );
  expect(messages(rig)).toHaveLength(7);
  for (let n = 1; n <= 5; n++) rig.word(`m${n}`, "handled");
  ack(rig);
  expect(currentReceipt(rig).places.get(session)?.seq).toBe(17n);
});

for (const noList of [false, true]) {
  test(`LO2: restored log ${noList ? "without a service list asks for a whole list" : "adopts the service list and sends only its unanswered change"}`, () => {
    const rig = withOptions({
      isNew: false,
      changes: [{ id: "u", topic: "U", kind: "follow" }],
      savedList: { at: { logId: "l1", listSeq: 1n }, topics: ["T"] },
    })
      .start()
      .answer("mail", page());
    rig
      .event({
        kind: "heartbeat",
        fence: heartbeatFence(rig.state),
        mail: { ...known(), log_id: "l2", list_seq: noList ? null : 3n },
      })
      .run();
    rig.advance(5000);
    expect(rig.last("list").request).toMatchObject({
      request: { start: true, base: null, whole: false, add: [] },
    });
    if (noList) {
      rig.answer("list", { status: "no_list" });
      expect(rig.acts.filter((act) => act.kind === "whole")).toHaveLength(1);
      rig.event({ kind: "whole", words: [{ id: "all", topic: "U", kind: "follow" }] }).run();
      expect(rig.last("list").request).toMatchObject({
        request: { start: true, whole: true, add: ["U"] },
      });
    } else {
      rig.answer("list", {
        status: "changed",
        list: { ...list, log_id: "l2", list_seq: 3n, topics: [] },
      });
      rig.answer("list", {
        status: "stored",
        list: { ...list, log_id: "l2", list_seq: 4n, topics: [] },
        added: [],
        refused: [],
      });
      expect(rig.last("list").request).toMatchObject({
        request: { start: false, add: ["U"], whole: false },
      });
    }
  });
}

test("LO3: foreign-log live copy causes a null-base sign-in before one read", () => {
  const rig = idle();
  rig
    .event({ kind: "live", own: true, live: { mailbox_id: "m1", copy: copy(1, { log_id: "l2" }) } })
    .run();
  expect(messages(rig)).toEqual([]);
  expect(rig.last("list").request).toMatchObject({
    request: { start: true, base: null, whole: false },
  });
  expect(rig.calls("mail")).toHaveLength(1);
  rig.answer("list", {
    status: "stored",
    list: { ...list, log_id: "l2", list_seq: 1n },
    added: [],
    refused: [],
  });
  expect(rig.calls("mail")).toHaveLength(2);
});

test("LO7: a lower first list in a restored log admits otherwise-next live mail", () => {
  const rig = idle();
  rig
    .event({
      kind: "heartbeat",
      fence: heartbeatFence(rig.state),
      mail: { ...known(), log_id: "l2", list_seq: 3n },
    })
    .run();
  rig.answer("list", {
    status: "stored",
    list: { ...list, log_id: "l2", list_seq: 3n },
    added: [],
    refused: [],
  });
  rig
    .event({
      kind: "live",
      own: true,
      live: { mailbox_id: "m1", copy: copy(1, { log_id: "l2", list_seq: 3n }) },
    })
    .run();
  expect(messages(rig)).toEqual(["m1"]);
});

test("LO9: replaces_wanted signs in once without a host change or predecessor name", () => {
  const rig = idle();
  rig
    .event({
      kind: "heartbeat",
      fence: heartbeatFence(rig.state),
      mail: { ...known(), replaces_wanted: true },
    })
    .run();
  expect(rig.last("list").request).toMatchObject({ request: { start: true, add: [] } });
  rig.answer("list", { status: "stored", list, added: [], refused: [] });
  const count = rig.calls("list").length;
  rig.event({ kind: "heartbeat", fence: heartbeatFence(rig.state), mail: known() }).run();
  expect(rig.calls("list")).toHaveLength(count);
});

for (const heartbeat of [false, true]) {
  test(`LO10: ${heartbeat ? "heartbeat begun before a list answer cannot lower the accepted list" : "late older list answer cannot raise the lowered first threshold"}`, () => {
    const rig = idle();
    rig.event({ kind: "changes", changes: [{ id: "x", topic: "X", kind: "follow" }] }).run();
    const old = rig.last("list");
    const fence = heartbeatFence(rig.state);
    if (!heartbeat) rig.advance(5000);
    rig.answer("list", {
      status: "stored",
      list: { ...list, list_seq: heartbeat ? 9n : 0n },
      added: [],
      refused: [],
    });
    if (heartbeat)
      rig.event({ kind: "heartbeat", fence, mail: { ...known(), list_seq: 0n } }).run();
    else
      rig
        .event({
          kind: "answer",
          call: old.call,
          answer: {
            request_id: "old",
            result: { status: "stored", list: { ...list, list_seq: 9n }, added: [], refused: [] },
          },
        })
        .run();
    expect(rig.state.follows.firstList?.list_seq).toBe(heartbeat ? 1n : 0n);
  });
}
