import { expect, test } from "bun:test";
import {
  ack,
  copy,
  currentReceipt,
  idle,
  known,
  list,
  messages,
  page,
  Rig,
  reconnect,
  STORED,
  saveAll,
  session,
} from "../../test/native/session-bench";
import { heartbeatFence } from "../native/session";
import type { SessionEvent } from "../native/session-state";

const MINUTE = 60_000;

function times(rig: Rig, verb: "list" | "mail" | "receipt" | "refuse", until: number): number[] {
  const at: number[] = [];
  while (rig.now < until) {
    const before = rig.calls(verb).length;
    rig.advance(rig.now + 250);
    if (rig.calls(verb).length > before) at.push(rig.now);
  }
  return at;
}

const gaps = (at: readonly number[]) => at.map((now, n) => now - (at[n - 1] ?? 0));

for (const random of [0, 0.999]) {
  test(`HB4: each call without an answer pauses 5, 10, 20 and then 30 seconds, a list 10, 20 and then 30${random > 0 ? ", and a quarter longer at most" : ""}`, () => {
    for (const verb of ["list", "mail", "receipt", "refuse"] as const) {
      const rig = idle();
      saveAll(rig);
      rig.random = () => random;
      if (verb === "list")
        rig.event({ kind: "changes", changes: [{ id: "t", topic: "T", kind: "follow" }] }).run();
      else if (verb === "mail")
        rig
          .event({ kind: "heartbeat", fence: heartbeatFence(rig.state, rig.now), mail: known(1n) })
          .run();
      else
        rig
          .event({ kind: "live", own: true, live: { mailbox_id: "m1", copy: copy(1) } })
          .run()
          .word("m1", verb === "receipt" ? "handled" : "never");
      const pauses = gaps(times(rig, verb, 3 * MINUTE));
      const growing = [5_000, 10_000, 20_000].slice(verb === "list" ? 1 : 0);
      for (const [n, pause] of pauses.entries()) {
        const named = growing[n] ?? 30_000;
        expect(pause).toBeGreaterThanOrEqual(named * (random > 0 ? 1.24 : 1));
        expect(pause).toBeLessThanOrEqual(named * (random > 0 ? 1.25 : 1) + 250);
      }
      expect(pauses.length).toBeGreaterThanOrEqual(growing.length + 3);
    }
  });
}

test("HB4: half an hour without an answer, one break in it, an hour of answers, and an outage that begins anew", () => {
  const rig = idle();
  saveAll(rig);
  rig.event({ kind: "changes", changes: [{ id: "t", topic: "T", kind: "follow" }] }).run();
  rig.event({ kind: "live", own: true, live: { mailbox_id: "m1", copy: copy(1) } }).run();
  rig.word("m1", "handled");
  times(rig, "list", 15 * MINUTE);
  const before = { list: rig.calls("list").length, receipt: rig.calls("receipt").length };
  reconnect(rig);
  expect(rig.calls("list")).toHaveLength(before.list + 1);
  expect(rig.calls("mail")).toHaveLength(2);
  expect(rig.calls("receipt")).toHaveLength(before.receipt);
  expect(times(rig, "list", 30 * MINUTE).slice(0, 2)).toEqual([
    15 * MINUTE + 10_000,
    15 * MINUTE + 30_000,
  ]);
  expect(rig.calls("receipt")).toHaveLength(before.receipt);
  rig.answer("list", { ...STORED, list: { ...list, topics: ["T"] } });
  saveAll(rig);
  rig.answer("mail", page([copy(1)]));
  expect(rig.calls("receipt")).toHaveLength(before.receipt + 1);
  ack(rig);
  for (let seq = 2; seq <= 41; seq++) {
    rig.advance(rig.now + 1.5 * MINUTE);
    rig.event({ kind: "live", own: true, live: { mailbox_id: "m1", copy: copy(seq) } }).run();
    ack(rig.word(`m${seq}`, "handled"));
  }
  const start = rig.now;
  expect(start).toBe(90 * MINUTE);
  rig.event({ kind: "live", own: true, live: { mailbox_id: "m1", copy: copy(42) } }).run();
  rig.word("m42", "handled");
  expect(times(rig, "receipt", start + MINUTE)).toEqual([
    start + 5_000,
    start + 15_000,
    start + 35_000,
  ]);
});

test("HB3: after ten minutes without the service the receipt and the follow go once each", () => {
  const rig = idle();
  saveAll(rig);
  rig.event({ kind: "changes", changes: [{ id: "t", topic: "T", kind: "follow" }] }).run();
  rig.event({ kind: "live", own: true, live: { mailbox_id: "m1", copy: copy(1) } }).run();
  rig.word("m1", "handled").advance(5 * MINUTE);
  rig.event({ kind: "live", own: true, live: { mailbox_id: "m1", copy: copy(2) } }).run();
  rig.word("m2", "handled").advance(10 * MINUTE);
  expect(messages(rig)).toEqual(["m1", "m2"]);
  expect(currentReceipt(rig).places.get(session)?.seq).toBe(2n);
  expect(rig.last("list").request).toMatchObject({ request: { start: false, add: ["T"] } });
  const calls = { list: rig.calls("list").length, receipt: rig.calls("receipt").length };
  ack(rig);
  rig.answer("list", { ...STORED, list: { ...list, topics: ["T"] } });
  saveAll(rig);
  rig.advance(20 * MINUTE);
  expect(rig.calls("list")).toHaveLength(calls.list);
  expect(rig.calls("receipt")).toHaveLength(calls.receipt);
  expect(rig.state.follows.changes.size).toBe(0);
  const told = rig.acts.flatMap((act) => (act.kind === "tell" ? [act.notice.kind] : []));
  expect(told.filter((kind) => kind === "receipts-silent")).toHaveLength(1);
  expect(told).not.toContain("mail-silent");
  expect(told.filter((kind) => kind === "changes-silent")).toHaveLength(1);
});

for (const what of ["host", "answer"] as const) {
  test(`HB7: over four minutes of connections of fifty seconds the log and the host hear once that the ${what} is waited for`, () => {
    const rig = new Rig().start();
    if (what === "host") rig.answer("mail", page([copy(1)])).word("m1", "not-now");
    for (let now = 50_000; now <= 4 * MINUTE; now += 50_000) {
      rig.advance(now);
      reconnect(rig);
      if (what === "host") rig.answer("mail", page([copy(1)])).word("m1", "not-now");
    }
    rig.advance(4 * MINUTE);
    const heard = rig.acts.filter(({ kind }) => kind === "tell" || kind === "line");
    expect(heard).toEqual([
      { kind: "tell", notice: { kind: "mail-silent", since: 0 } },
      { kind: "line", what, since: 0, moves: false },
    ]);
  });
}

function unanswered(verb: "list" | "mail" | "receipt"): Rig {
  const rig = idle();
  if (verb === "list")
    rig.event({ kind: "changes", changes: [{ id: "t", topic: "T", kind: "follow" }] });
  else if (verb === "mail")
    rig.event({ kind: "heartbeat", fence: heartbeatFence(rig.state, rig.now), mail: known(9n) });
  else rig.event({ kind: "live", own: true, live: { mailbox_id: "m1", copy: copy(1) } });
  rig.run();
  return verb === "receipt" ? rig.word("m1", "handled") : rig;
}

for (const verb of ["list", "mail", "receipt"] as const) {
  for (const code of ["unavailable", "bad_request"] as const) {
    test(`rule 11: after ${code} a late answer to an older ${verb} brings no earlier call`, () => {
      const rig = unanswered(verb);
      const older = rig.last(verb);
      const answered = verb === "receipt" ? currentReceipt(rig).places : undefined;
      if (verb === "receipt") {
        const live = { mailbox_id: "m1", copy: copy(2) };
        rig.event({ kind: "live", own: true, live }).run().word("m2", "handled");
      }
      rig.advance(rig.now + (verb === "list" ? 10_000 : 5_000));
      const newer = rig.last(verb);
      expect(newer.call).toBeGreaterThan(older.call);
      const refusal = code === "unavailable" ? { code, retry_after_ms: MINUTE } : { code };
      const at = rig.now;
      rig.event({ kind: "answer", call: newer.call, answer: { request_id: "n", refusal } }).run();
      const result =
        verb === "list"
          ? { status: "changed", context_id: "c", list: { ...list, list_seq: 2n } }
          : verb === "mail"
            ? page([copy(1)], 1n, { more: true })
            : { mailbox_id: "m1", log_id: "l1", places: answered };
      const late = { kind: "answer", call: older.call, answer: { request_id: "o", result } };
      rig.event(late as SessionEvent).run();
      saveAll(rig);
      const calls = rig.calls(verb).length;
      rig.advance(at + MINUTE - 1);
      expect(rig.calls(verb)).toHaveLength(calls);
      expect(rig.last(verb).call).toBe(newer.call);
      if (code === "unavailable") rig.advance(at + MINUTE);
      else {
        const mail = { ...known(9n), list_seq: verb === "list" ? 2n : 1n };
        rig.event({ kind: "heartbeat", fence: heartbeatFence(rig.state, rig.now), mail });
        rig.event({ kind: "beat" }).run();
      }
      expect(rig.calls(verb).length).toBeGreaterThan(calls);
    });
  }
}

for (const isWhole of [false, true])
  test(`rule 11: a list that is too large and cannot be split goes again with growing pauses, ${isWhole ? "as the whole list" : "with ends alone"}`, () => {
    const rig = idle();
    rig.event({ kind: "changes", changes: [{ id: "t", topic: "T", kind: "unfollow" }] }).run();
    if (isWhole) {
      rig.answer("list", { status: "no_list", last_write: null });
      saveAll(rig);
    }
    const { request } = rig.last("list");
    expect(request).toMatchObject({ request: { whole: isWhole } });
    for (const pause of [10_000, 20_000, 30_000]) {
      const [count, now] = [rig.calls("list").length, rig.now];
      rig
        .event({
          kind: "answer",
          call: rig.last("list").call,
          answer: { request_id: "x", refusal: { code: "list_too_large" } },
        })
        .run();
      rig.advance(now + pause - 1);
      expect(rig.calls("list")).toHaveLength(count);
      rig.advance(now + pause);
      expect(rig.calls("list")).toHaveLength(count + 1);
      expect(rig.last("list").request).toEqual(request);
    }
  });
