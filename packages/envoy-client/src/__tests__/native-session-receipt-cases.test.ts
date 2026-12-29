import { expect, test } from "bun:test";
import { heartbeatFence } from "../native/session";
import { copy, list, page, Rig, session } from "./native-session.test";
import { ack, currentReceipt, messages, reconnect } from "./native-session-cases.test";
import { known } from "./native-session-step.test";

test("RC2: forty copies behind a never-ending first call are given once with sixteen slots", () => {
  const all = Array.from({ length: 41 }, (_, n) => copy(n + 1));
  const rig = new Rig().start().answer("mail", page(all));
  for (let seq = 2; seq <= 41; seq++) {
    expect(
      rig.state.row.entries.filter(({ place }) => place.kind === "open").length
    ).toBeLessThanOrEqual(16);
    rig.word(`m${seq}`, seq <= 31 ? "handled-before" : "handled");
    if (
      rig.calls("receipt").length > 0 &&
      rig.state.attempts.some(({ kind }) => kind === "receipt")
    ) {
      expect(currentReceipt(rig).places.get(session)?.seq ?? 0n).toBe(0n);
      ack(rig);
    }
  }
  expect(messages(rig)).toHaveLength(41);
  reconnect(rig).answer("mail", page(all));
  expect(messages(rig)).toHaveLength(41);
  expect(rig.acts.filter((act) => act.kind === "line" && act.what === "unsafe-receipt")).toEqual(
    []
  );
});

for (const limited of [false, true]) {
  test(`RC6: new rights expose the hidden copy ${limited ? "after a short first page with a wait" : "in the first page"} before an old receipt can pass it`, () => {
    const rig = new Rig().start().answer("mail", page([copy(5), copy(7)], 7n));
    rig.word("m5", "handled").word("m7", "handled");
    rig.event({ kind: "rights" }).event({ kind: "up" }).run();
    const before = rig.calls("receipt").length;
    rig.answer("list", { status: "stored", list, added: [], refused: [] });
    expect(rig.calls("receipt")).toHaveLength(before);
    rig.answer(
      "mail",
      limited
        ? page([copy(5)], 5n, { retry_after_ms: 1000 })
        : page([copy(5), copy(6), copy(7)], 7n)
    );
    expect(currentReceipt(rig).places.get(session)?.seq).toBe(5n);
    if (limited) rig.advance(1000).answer("mail", page([copy(6), copy(7)], 7n));
    expect(messages(rig)).toEqual(["m5", "m7", "m6"]);
    ack(rig);
    rig.word("m6", "handled");
    ack(rig);
    expect(currentReceipt(rig).places.get(session)?.seq).toBe(7n);
  });
}

for (const status of ["refused", "not_here", "future_status"]) {
  test(`RC7: ${status} alone settles a host refusal and never enters handled`, () => {
    const rig = new Rig().start().answer("mail", page([copy(1)]));
    rig.word("m1", "never");
    expect(rig.calls("receipt")).toHaveLength(0);
    rig.answer("refuse", { status });
    expect(rig.calls("receipt")).toHaveLength(1);
    expect(currentReceipt(rig).places.get(session)?.seq).toBe(1n);
    expect(currentReceipt(rig).handled).toBeNull();
    expect(rig.state.refusals.pending.size).toBe(0);
  });
}

for (const knows of [true, false]) {
  test(`${knows ? "RC8" : "RC9"}: startup highest handled id reaches the host ${knows ? "already known" : "absent from its restored record"}`, () => {
    const rig = new Rig().start().answer(
      "mail",
      page([copy(1)], 1n, {
        host_handled: { message_id: "highest", log_id: "l1", log_seq: 900n },
      })
    );
    const notices = rig.acts.flatMap((act) =>
      act.kind === "tell" && act.notice.kind === "last-handled" ? [act.notice.messageId] : []
    );
    expect(notices).toEqual(["highest"]);
    const record = new Set(knows ? ["highest"] : []);
    expect(notices.filter((id) => !record.has(id))).toEqual(knows ? [] : ["highest"]);
  });
}

for (const hiddenTail of [false, true]) {
  test(`RC13: ${hiddenTail ? "hidden-only tail carries page through log position" : "unfinished copy keeps prefix log position separate from highest handled"}`, () => {
    const rig = new Rig().start().answer(
      "mail",
      hiddenTail
        ? page([copy(5, { log_seq: 900n })], 7n, {
            through: new Map([[session, { seq: 7n, log_seq: 912n, log_id: "l1" }]]),
          })
        : page([copy(5, { log_seq: 900n }), copy(6, { log_seq: 905n }), copy(7, { log_seq: 910n })])
    );
    if (!hiddenTail) rig.word("m7", "handled");
    if (!hiddenTail) ack(rig);
    rig.word("m5", "handled");
    expect(currentReceipt(rig).places.get(session)).toEqual({
      seq: hiddenTail ? 7n : 5n,
      log_seq: hiddenTail ? 912n : 900n,
      log_id: "l1",
    });
    if (!hiddenTail) expect(rig.state.handledAnswered?.log_seq).toBe(910n);
  });
}

for (const hole of [false, true]) {
  test(`RC15: a known duplicate ${hole ? "cannot cross a missing live predecessor" : "keeps its highest new number until the answered place covers it"}`, () => {
    const rig = new Rig().start().answer("mail", page([copy(40, { message_id: "X" }), copy(41)]));
    if (hole) {
      rig
        .event({
          kind: "live",
          own: true,
          live: { mailbox_id: "m1", copy: copy(43, { message_id: "X" }) },
        })
        .run();
      expect(rig.last("mail").request).toMatchObject({ request: { reach: 43n } });
      expect(messages(rig)).toEqual(["X", "m41"]);
      rig.answer("mail", page([copy(42), copy(43, { message_id: "X" })], 43n));
      expect(messages(rig)).toEqual(["X", "m41", "m42"]);
    } else {
      rig.event({ kind: "heartbeat", fence: heartbeatFence(rig.state), mail: known(45n) }).run();
      rig.answer("mail", page([copy(42), copy(43), copy(44), copy(45, { message_id: "X" })], 45n));
      rig.word("X", "handled");
      ack(rig);
      for (const seq of [41, 42, 43, 44]) rig.word(`m${seq}`, "handled");
      ack(rig);
      expect(currentReceipt(rig).places.get(session)?.seq).toBe(45n);
      expect(messages(rig).filter((id) => id === "X")).toHaveLength(1);
    }
  });
}
