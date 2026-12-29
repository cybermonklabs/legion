import { expect, test } from "bun:test";
import { envelopeText } from "../../test/native/envelope-text";
import { copy, page, Rig } from "./native-session.test";
import { ack, currentReceipt, messages, reconnect } from "./native-session-cases.test";

for (const source of ["page", "live"] as const) {
  test(`NF1: ${source} unreadable words precede refusals and a lost refusal answer never retells them`, () => {
    const newer = copy(5, {
      body: JSON.stringify({ ...JSON.parse(envelopeText("new")), format: 3 }),
    });
    const unreadable = copy(6, { body: "{" });
    const good = copy(7);
    const rig = new Rig().start();
    if (source === "page") rig.answer("mail", page([newer, unreadable, good]));
    else {
      rig.answer("mail", page([], 4n));
      ack(rig);
      for (const mail of [newer, unreadable, good])
        rig.event({ kind: "live", own: true, live: { mailbox_id: "m1", copy: mail } }).run();
    }
    expect(rig.given().map((act) => (act.kind === "give" ? act.item.kind : ""))).toEqual([
      "unreadable",
      "unreadable",
      "message",
    ]);
    expect(rig.calls("refuse")).toHaveLength(0);
    const words = rig
      .given()
      .filter((act) => act.kind === "give" && act.item.kind === "unreadable");
    expect(words[0]).toMatchObject({
      item: { messageId: "m5", reason: { kind: "newer_format", format: 3 } },
    });
    for (const act of words)
      if (act.kind === "give") rig.event({ kind: "word", call: act.call, word: "handled" }).run();
    expect(
      rig
        .calls("refuse")
        .map((act) =>
          act.kind === "call" && act.request.verb === "refuse" ? act.request.request.reason : null
        )
    ).toEqual([{ kind: "newer_format", format: 3 }, { kind: "unreadable" }]);
    expect(messages(rig)).toEqual(["m7"]);
    reconnect(rig).answer("mail", page([newer, unreadable, good]));
    expect(
      rig.given().filter((act) => act.kind === "give" && act.item.kind === "unreadable")
    ).toHaveLength(2);
    expect(rig.calls("refuse")).toHaveLength(4);
  });
  test(`NF2: ${source} a crash before saving a newer-format word leaves its copy unread`, () => {
    const mail = copy(1, { kind: "newer_format", word: "future" });
    const rig = new Rig().start();
    if (source === "page") rig.answer("mail", page([mail]));
    else
      rig
        .answer("mail", page())
        .event({ kind: "live", own: true, live: { mailbox_id: "m1", copy: mail } })
        .run();
    expect(rig.given()).toHaveLength(1);
    expect(rig.given()[0]).toMatchObject({
      item: { kind: "unreadable", messageId: "m1", reason: { kind: "newer_format" } },
    });
    expect(rig.calls("refuse")).toHaveLength(0);
    const restart = new Rig().start().answer("mail", page([mail]));
    expect(restart.given()[0]).toMatchObject({ item: { kind: "unreadable", messageId: "m1" } });
  });
  test(`NF5: ${source} too_large is a normal host message and is receipted`, () => {
    const mail = copy(1, { kind: "too_large" });
    const rig = new Rig().start();
    if (source === "page") rig.answer("mail", page([mail, copy(2)]));
    else {
      rig.answer("mail", page());
      ack(rig);
      for (const value of [mail, copy(2)])
        rig.event({ kind: "live", own: true, live: { mailbox_id: "m1", copy: value } }).run();
    }
    expect(messages(rig)).toEqual(["m1", "m2"]);
    rig.word("m1", "handled");
    expect(currentReceipt(rig).handled?.message_id).toBe("m1");
    expect(rig.calls("refuse")).toHaveLength(0);
  });
  test(`NF6: ${source} unsupported delivery modes are refused without occupying host calls`, () => {
    const body = JSON.parse(envelopeText("mode"));
    const copies = [
      copy(1, {
        body: JSON.stringify({ ...body, payload: JSON.stringify({ delivery: { mode: "btw" } }) }),
      }),
      copy(2, {
        body: JSON.stringify({ ...body, payload: JSON.stringify({ delivery: { mode: 42 } }) }),
      }),
      copy(3),
    ];
    const rig = new Rig().start();
    if (source === "page") rig.answer("mail", page(copies));
    else {
      rig.answer("mail", page());
      ack(rig);
      for (const mail of copies)
        rig.event({ kind: "live", own: true, live: { mailbox_id: "m1", copy: mail } }).run();
    }
    expect(messages(rig)).toEqual(["m3"]);
    expect(rig.calls("refuse")).toHaveLength(2);
    for (const act of rig.calls("refuse"))
      expect(act).toMatchObject({ request: { request: { reason: { kind: "host_refused" } } } });
  });
}

test("RC12: a refused unreadable copy never replaces the host's actual handled id", () => {
  const rig = new Rig()
    .start()
    .answer("mail", page([copy(5), copy(6, { kind: "newer_format", word: "future" })]));
  rig.word("m5", "handled");
  const act = rig.given().find((act) => act.kind === "give" && act.item.kind === "unreadable");
  if (act?.kind !== "give") throw new Error("word missing");
  rig
    .event({ kind: "word", call: act.call, word: "handled" })
    .run()
    .answer("refuse", { status: "refused" });
  ack(rig);
  expect(currentReceipt(rig).handled?.message_id ?? rig.state.handledAnswered?.message_id).toBe(
    "m5"
  );
});
