import { expect, test } from "bun:test";
import { copy, list, page, Rig } from "./native-session.test";
import { ack, idle, messages, reconnect } from "./native-session-cases.test";

test("LV8: old-list live text after shrinking rights is dropped and judged by a page", () => {
  const rig = idle().event({ kind: "rights" }).event({ kind: "up" }).run();
  rig.answer("list", { status: "stored", list: { ...list, list_seq: 2n }, added: [], refused: [] });
  rig.answer("mail", page([], 40n));
  ack(rig);
  rig
    .event({
      kind: "live",
      own: true,
      live: { mailbox_id: "m1", copy: copy(41, { list_seq: 1n }) },
    })
    .run();
  expect(messages(rig)).toEqual([]);
  expect(rig.calls("mail")).toHaveLength(3);
  rig.answer("mail", page([], 41n));
  expect(messages(rig)).toEqual([]);
});

test("LV9: unknown live kind is a newer-format word before refusal and following mail goes on", () => {
  const rig = idle();
  rig
    .event({
      kind: "live",
      own: true,
      live: { mailbox_id: "m1", copy: copy(1, { kind: "newer_format", word: "future_kind" }) },
    })
    .run();
  rig.event({ kind: "live", own: true, live: { mailbox_id: "m1", copy: copy(2) } }).run();
  expect(rig.given()[0]).toMatchObject({
    item: { kind: "unreadable", messageId: "m1", reason: { kind: "newer_format" } },
  });
  expect(messages(rig)).toEqual(["m2"]);
  expect(rig.calls("refuse")).toHaveLength(0);
  const word = rig.given()[0];
  if (word?.kind !== "give") throw new Error("no word");
  rig.event({ kind: "word", call: word.call, word: "handled" }).run();
  expect(rig.last("refuse").request).toMatchObject({
    verb: "refuse",
    request: { seq: 1n, reason: { kind: "newer_format" } },
  });
});

test("LV10: the mailbox before header, not the NATS stream header, detects a lost copy after new rights", () => {
  const rig = idle().event({ kind: "rights" }).event({ kind: "up" }).run();
  rig
    .answer("list", { status: "stored", list, added: [], refused: [] })
    .answer("mail", page([], 42n));
  ack(rig);
  rig.event({ kind: "live", own: true, live: { mailbox_id: "m1", copy: copy(44) } }).run();
  expect(messages(rig)).toEqual([]);
  expect(rig.last("mail").request).toMatchObject({ request: { reach: 44n } });
  rig.answer("mail", page([copy(43), copy(44)]));
  expect(messages(rig)).toEqual(["m43", "m44"]);
});

for (const double of [false, true]) {
  test(`LV13: two hours of replacement connections ${double ? "with a duplicate old live copy" : "without an old live copy"} keep open host calls once`, () => {
    const rig = new Rig().start().answer("mail", page([copy(38), copy(39), copy(40)]));
    let highest = 40;
    for (let now = 9 * 60_000; now <= 2 * 3_600_000; now += 9 * 60_000) {
      highest += 1;
      rig.now = now;
      const connection = rig.state.version;
      if (double)
        rig
          .event({ kind: "live", own: true, live: { mailbox_id: "m1", copy: copy(highest) } })
          .run();
      const receipts = rig.calls("receipt").length;
      reconnect(rig);
      expect(rig.calls("receipt")).toHaveLength(receipts);
      rig.answer("mail", page([copy(38), copy(39), copy(40), copy(highest)]));
      if (double)
        rig
          .event({
            kind: "live",
            connection,
            own: true,
            live: { mailbox_id: "m1", copy: copy(highest) },
          })
          .run();
      rig.word(`m${highest}`, "handled");
      if (rig.calls("receipt").length > receipts) ack(rig);
    }
    expect(messages(rig).filter((id) => ["m38", "m39", "m40"].includes(id))).toEqual([
      "m38",
      "m39",
      "m40",
    ]);
    expect(new Set(messages(rig)).size).toBe(messages(rig).length);
    expect(rig.calls("mail")).toHaveLength(14);
  });
}

for (const header of ["Envoy-Mailbox-Before", "Envoy-List-Seq", "Envoy-Message-Id"]) {
  test(`LV14: unreadable ${header} raises reach without a refusal`, () => {
    const rig = idle();
    rig.event({ kind: "live-unreadable", own: true, mailbox: { id: "m1", seq: 1n } }).run();
    expect(rig.last("mail").request).toMatchObject({ request: { reach: 1n } });
    expect(rig.calls("refuse")).toHaveLength(0);
    rig.answer("mail", page([copy(1)]));
    expect(messages(rig)).toEqual(["m1"]);
  });
}
