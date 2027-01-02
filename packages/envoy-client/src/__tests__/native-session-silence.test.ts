import { expect, test } from "bun:test";
import {
  answerTo,
  beat,
  copy,
  idle,
  known,
  list,
  page,
  Rig,
  reconnect,
  STORED,
  saveAll,
  session,
} from "../../test/native/session-bench";
import type { SessionEvent } from "../native/session";
import { named, idle as rest, sent } from "../native/session-waits";

const silences = (rig: Rig, silent: "mail-silent" | "receipts-silent" = "mail-silent") =>
  rig.acts.filter((act) => act.kind === "tell" && act.notice.kind === silent);

function answerFirst(
  rig: Rig,
  verb: "list" | "mail" | "receipt",
  result: unknown,
  after = 5_000
): void {
  const { call } = rig.last(verb);
  rig.advance(rig.now + after);
  expect(rig.last(verb).call).toBeGreaterThan(call);
  rig
    .event({ kind: "answer", call, answer: { request_id: `${call}`, result } } as SessionEvent)
    .run();
}

const acknowledged = (seq: bigint) => ({
  mailbox_id: "m1",
  log_id: "l1",
  places: new Map([[session, { seq, log_seq: seq * 10n, log_id: "l1" }]]),
});

test("rule 12: a repeat whose answer is lost is no standstill while nothing is left to read", () => {
  const rig = new Rig().start();
  answerFirst(rig, "mail", page([copy(1)]));
  rig.word("m1", "handled").answer("receipt", acknowledged(1n));
  rig.advance(rig.now + 600_000);
  expect(silences(rig)).toEqual([]);
});

test("rule 12: a repeat whose answer is lost is no standstill while nothing is left to confirm", () => {
  const rig = new Rig().start().answer("mail", page([copy(1)]));
  rig.word("m1", "handled");
  answerFirst(rig, "receipt", acknowledged(1n));
  rig.advance(rig.now + 600_000);
  expect(silences(rig, "receipts-silent")).toEqual([]);
});

test("rule 12: the silence of a new sign-in does not begin with a pause that an answered list left behind", () => {
  const rig = idle();
  rig.event({ kind: "changes", changes: [{ id: "f", topic: "T", kind: "follow" }] }).run();
  const older = rig.last("list").call;
  rig.advance(rig.now + 10_000);
  const newer = rig.last("list").call;
  expect(newer).toBeGreaterThan(older);
  const refusal = { code: "unavailable", retry_after_ms: 60_000 } as const;
  rig.event({ kind: "answer", call: newer, answer: { request_id: "x", refusal } }).run();
  const result = { ...STORED, list: { ...list, list_seq: 2n, topics: ["T"] } };
  rig.event({ kind: "answer", call: older, answer: { request_id: "y", result } }).run();
  saveAll(rig);
  expect(rig.state.follows.changes.size).toBe(0);
  rig.advance(rig.now + 600_000);
  rig.event({ kind: "rights" }).event({ kind: "up" }).run();
  expect(rig.last("list").request).toMatchObject({ request: { base: { list_seq: 2n }, add: [] } });
  expect(silences(rig)).toEqual([]);
  rig.advance(rig.now + 119_000);
  expect(silences(rig)).toEqual([]);
  rig.advance(rig.now + 1_000);
  expect(silences(rig)).toHaveLength(1);
});

test("rule 12: after an answer to the first try the silence of a read that is still wanted begins anew", () => {
  const rig = new Rig().start();
  const { call } = rig.last("mail");
  rig.advance(119_000);
  expect(rig.last("mail").call).toBeGreaterThan(call);
  const first = page([copy(1)], 1n, { more: true });
  rig
    .event({ kind: "answer", call, answer: { request_id: "r", result: first } } as SessionEvent)
    .run();
  rig.word("m1", "handled").answer("receipt", acknowledged(1n));
  const answeredAt = rig.now;
  rig.advance(answeredAt + 119_000);
  expect(silences(rig)).toEqual([]);
  rig.advance(answeredAt + 120_000);
  expect(silences(rig)).toHaveLength(1);
});

test("rule 11: a call that nothing asks for any more shortens no running wait, and its silence begins there", () => {
  const running = named({}, 30_000, 0, () => 0);
  const resting = rest(running, 1_000);
  expect(resting.wait).toMatchObject({ until: 30_000, since: 30_000, missingSince: 30_000 });
  expect(rest(resting, 2_000)).toBe(resting);
  expect(rest(resting, 30_000)).toEqual({});
  expect(sent(rest(resting, 30_000), 2, 90_000, () => 0).wait).toMatchObject({ since: 90_000 });
});

const lower = (rig: Rig, ms: number): void => {
  for (const until = rig.now + ms; rig.now < until; ) {
    const { call } = rig.last("receipt");
    rig.answer("receipt", acknowledged(0n));
    while (rig.last("receipt").call === call && rig.now < until) rig.advance(rig.now + 1_000);
  }
};

test("rule 12: a place that is answered lower again and again is no standstill", () => {
  const rig = new Rig()
    .start()
    .answer("mail", page([copy(1)]))
    .word("m1", "handled");
  lower(rig, 600_000);
  expect(rig.calls("receipt").length).toBeGreaterThan(15);
  expect(silences(rig, "receipts-silent")).toEqual([]);
});

test("rule 12: nor is it where each lower answer belongs to a try before the last", () => {
  const rig = new Rig()
    .start()
    .answer("mail", page([copy(1)]))
    .word("m1", "handled");
  for (let n = 0; n < 20; n++) answerFirst(rig, "receipt", acknowledged(0n), 30_000);
  expect(silences(rig, "receipts-silent")).toEqual([]);
});

test.each([
  { verb: "receipt", word: "handled" },
  { verb: "refuse", word: "never" },
] as const)(
  "RD10: a $verb without an answer for two minutes is a standstill, though the mail goes on",
  ({ verb, word }) => {
    const rig = new Rig().start().answer("mail", page([copy(1)]));
    rig.word("m1", word);
    const from = rig.now;
    beat(rig.advance(from + 60_000), known(2n));
    rig.answer("mail", page([copy(2)], 2n)).word("m2", "handled");
    while (rig.now < from + 119_000) rig.advance(rig.now + 1_000);
    rig.advance(from + 119_999);
    expect(rig.calls(verb).length).toBeGreaterThan(3);
    expect(silences(rig, "receipts-silent")).toEqual([]);
    rig.advance(from + 120_000);
    expect(silences(rig, "receipts-silent")).toEqual([
      { kind: "tell", notice: { kind: "receipts-silent", since: from } },
    ]);
    expect(silences(rig)).toEqual([]);
  }
);

test("RD10: such a receipt ends no standstill of the reads, which is told after two minutes", () => {
  const rig = new Rig().start().answer("mail", page([copy(1)], 1n, { more: true }));
  rig.word("m1", "handled");
  const refusal = { code: "unavailable", retry_after_ms: 20_000 } as const;
  const from = rig.now;
  for (const until = from + 3_600_000; rig.now < until; ) {
    const [read, receipt] = [rig.last("mail").call, rig.last("receipt").call];
    rig.event({ kind: "answer", call: read, answer: { request_id: "x", refusal } }).run();
    rig
      .event({
        kind: "answer",
        call: receipt,
        answer: { request_id: "y", result: acknowledged(0n) },
      } as SessionEvent)
      .run();
    for (const ms of [9_999, 1]) {
      rig.advance(rig.now + ms);
      expect(silences(rig)).toHaveLength(rig.now < from + 120_000 ? 0 : 1);
    }
  }
  expect(silences(rig)).toEqual([{ kind: "tell", notice: { kind: "mail-silent", since: from } }]);
  expect(
    rig.acts.filter((act) => act.kind === "tell" && act.notice.kind === "mail-answers")
  ).toEqual([]);
});

test("rule 12: the silence of a read that a new connection sends at once begins with that read, not where the pause before would have ended", () => {
  const rig = beat(idle(), known(1n));
  const first = rig.last("mail");
  rig.advance(5_000);
  expect(rig.last("mail").call).toBeGreaterThan(first.call);
  answerTo(rig, first, { result: page([copy(1)]) });
  rig.word("m1", "handled").answer("receipt", acknowledged(1n));
  expect(rig.advance(7_000).state.lanes.mail.wait).toMatchObject({ since: 15_000 });
  const sent = rig.calls("mail").length;
  expect(reconnect(rig).calls("mail")).toHaveLength(sent + 1);
  expect(silences(rig.advance(126_999))).toEqual([]);
  expect(silences(rig.advance(127_000))).toEqual([
    { kind: "tell", notice: { kind: "mail-silent", since: 7_000 } },
  ]);
});
