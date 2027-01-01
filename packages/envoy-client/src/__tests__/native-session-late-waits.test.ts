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

  test("ends with the page of the newer try, where the older one has heard it", () => {
    const { rig, older, newer, result } = twoReads();
    answerTo(rig, older, LONG_WAIT);
    answerTo(rig, newer, result);
    expect(nextReadAt(rig)).toBe(60_000);
  });

  test("stands after the page of the older try, where the newer one has heard it", () => {
    const { rig, older, newer, result } = twoReads();
    answerTo(rig, newer, LONG_WAIT);
    answerTo(rig, older, result);
    expect(nextReadAt(rig)).toBeGreaterThanOrEqual(5_000 + WAIT_MS);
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
  rig.advance(5_000).answer("list", STORED);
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
