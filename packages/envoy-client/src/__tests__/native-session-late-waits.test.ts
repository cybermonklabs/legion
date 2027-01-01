import { describe, expect, test } from "bun:test";
import {
  ack,
  answerTo,
  beat,
  comes,
  copy,
  currentReceipt,
  gap,
  giveGap,
  idle,
  known,
  page,
  Rig,
  STORED,
  saveAll,
  session,
  zero,
} from "../../test/native/session-bench";

const WAIT_MS = 900_000;
const LONG_WAIT = { refusal: { code: "unavailable", retry_after_ms: WAIT_MS } } as const;

function twoReads() {
  const rig = new Rig().start();
  const older = rig.last("mail");
  rig.advance(5_000);
  const newer = rig.last("mail");
  expect(newer.call).toBeGreaterThan(older.call);
  return { rig, older, newer, result: { result: page([copy(1)]) } };
}

/** When the read for the next message goes, which a heartbeat shows after a minute. */
function nextReadAt(rig: Rig): number {
  const reads = rig.calls("mail").length;
  beat(rig.advance(60_000), known(2n));
  for (let now = rig.now; now <= 2 * WAIT_MS; now += 1_000)
    if (rig.advance(now).calls("mail").length > reads) return rig.now;
  return Infinity;
}

describe("rule 13: a wait that `unavailable` names late to one of two tries of a read", () => {
  test("holds nothing once the page of the other try has come", () => {
    for (const isNewer of [true, false]) {
      const { rig, older, newer, result } = twoReads();
      answerTo(rig, isNewer ? newer : older, result);
      answerTo(rig, isNewer ? older : newer, LONG_WAIT);
      expect(nextReadAt(rig)).toBe(60_000);
    }
  });

  test("stands where it has come before the page, whichever try has heard it", () => {
    for (const isNewer of [true, false]) {
      const { rig, older, newer, result } = twoReads();
      answerTo(rig, isNewer ? newer : older, LONG_WAIT);
      answerTo(rig, isNewer ? older : newer, result);
      expect(nextReadAt(rig)).toBeGreaterThanOrEqual(5_000 + WAIT_MS);
    }
  });

  test("holds the next try where no page comes", () => {
    const { rig, older } = twoReads();
    answerTo(rig, older, LONG_WAIT);
    const reads = rig.calls("mail").length;
    rig.advance(5_000 + WAIT_MS - 1);
    expect(rig.calls("mail")).toHaveLength(reads);
    rig.advance(5_000 + WAIT_MS);
    expect(rig.calls("mail")).toHaveLength(reads + 1);
  });
});

test("rule 13: a wait that an older try of a list hears after the answer holds no change back", () => {
  const rig = idle();
  rig.event({ kind: "changes", changes: [{ id: "x", topic: "T", kind: "follow" }] }).run();
  const older = rig.last("list");
  expect(rig.advance(10_000).last("list").call).toBeGreaterThan(older.call);
  rig.answer("list", STORED);
  answerTo(rig, older, LONG_WAIT);
  const lists = rig.calls("list").length;
  rig.event({ kind: "changes", changes: [{ id: "y", topic: "U", kind: "follow" }] }).run();
  expect(rig.calls("list")).toHaveLength(lists + 1);
});

test("rule 13: a wait that an older try of a receipt hears after the answer holds the next receipt", () => {
  const rig = comes(comes(idle(), copy(1)).word("m1", "handled"), copy(2));
  const older = rig.last("receipt");
  ack(rig.advance(5_000));
  answerTo(rig, older, LONG_WAIT);
  const receipts = rig.calls("receipt").length;
  rig.word("m2", "handled").advance(5_000 + WAIT_MS - 1);
  expect(rig.calls("receipt")).toHaveLength(receipts);
  rig.advance(5_000 + WAIT_MS);
  expect(rig.calls("receipt")).toHaveLength(receipts + 1);
});

test("rule 5: a message that the host still has holds no place back where the mailbox has another one at its number", () => {
  const twice = [copy(1), copy(2, { message_id: "m1" })];
  const rig = new Rig().start().answer("mail", page(twice));
  const shown = copy(1, { message_id: "n1", log_seq: 20n });
  comes(rig, shown).answer("mail", page([shown], 1n, { gaps: [gap()] }));
  giveGap(rig, "handled");
  saveAll(rig);
  const receipts = rig.calls("receipt").length;
  rig.word("n1", "handled");
  rig.answer("receipt", { mailbox_id: "m1", log_id: "l1", places: new Map([[session, zero]]) });
  expect(rig.calls("receipt")).toHaveLength(receipts + 1);
  expect(currentReceipt(rig).places.get(session)?.seq).toBe(1n);
});

describe("rule 12: a wait of 15 minutes that `unavailable` names to a read", () => {
  const heard = (rig: Rig) =>
    rig.acts.flatMap((act) =>
      act.kind === "tell" && ["mail-silent", "mail-answers"].includes(act.notice.kind)
        ? [{ at: rig.now, kind: act.notice.kind }]
        : []
    );
  function told(newestAt: number | undefined) {
    const { rig, older, newer, result } = twoReads();
    answerTo(rig, older, LONG_WAIT);
    answerTo(rig, newer, result);
    ack(rig.word("m1", "handled"));
    const words: { readonly at: number; readonly kind: string }[] = [];
    for (let now = 30_000; now <= 960_000; now += 30_000) {
      const before = heard(rig).length;
      beat(rig.advance(now), known(newestAt !== undefined && now >= newestAt ? 2n : 1n));
      if (now === 930_000 && newestAt !== undefined) rig.answer("mail", page([copy(2)]));
      words.push(...heard(rig).slice(before));
    }
    return words;
  }

  test("does not keep from the host that a known message has not come for two minutes", () => {
    expect(told(450_000)).toEqual([
      { at: 570_000, kind: "mail-silent" },
      { at: 930_000, kind: "mail-answers" },
    ]);
  });

  test("is no standstill while nothing more is known", () => {
    expect(told(undefined)).toEqual([]);
  });
});
