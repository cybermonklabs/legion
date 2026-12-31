import { expect, test } from "bun:test";
import {
  answerTo,
  beat,
  gap,
  giveGap,
  idle,
  known,
  list,
  page,
  STORED,
  saveAll,
} from "../../test/native/session-bench";
import { SessionRecord } from "../../test/native/session-record";

test("FO4: after not-known the host hears of each topic of a list that is of the stay of its emptied list", () => {
  const at = { logId: "l1", listSeq: 10n, write: list.write, cameBy: 5n };
  const host = new SessionRecord({ changes: [], isNew: false, savedList: { at, topics: ["T"] } });
  const rig = host.start();
  rig.answer("list", { status: "no_list", last_write: null, came_by: 7n });
  host.untilAsked(rig);
  rig.event({ kind: "whole", words: "not-known" }).run();
  host.saveAll(rig);
  const other = { ...list, list_seq: 20n, topics: ["T"], came_by: 5n };
  rig.answer("list", { status: "changed", context_id: "c", list: other });
  host.saveAll(rig);
  expect(host.told()).toEqual({ on: ["T"], off: [] });
});

test("rule 11: list_too_large to an older try of a replaced list ends its newer try too, so the sign-in goes at once", () => {
  const rig = idle();
  saveAll(rig);
  rig.event({ kind: "changes", changes: [{ id: "a", topic: "A", kind: "follow" }] }).run();
  const older = rig.last("list");
  const newer = rig.advance(5_000).last("list");
  expect(newer.call).toBeGreaterThan(older.call);
  beat(rig, { ...known(), log_id: "l2", list_seq: null, list_write: null });
  expect(rig.last("list").call).toBe(newer.call);
  answerTo(rig, older, { refusal: { code: "list_too_large" } });
  expect(rig.now).toBe(5_000);
  expect(rig.last("list").request).toMatchObject({ request: { start: true } });
});

test("an open receipt keeps of the pages only the gaps that it names", () => {
  const rig = idle();
  saveAll(rig);
  beat(rig, { ...known(), gaps: true });
  rig.answer("mail", page([], 0n, { gaps: [gap(10)] }));
  giveGap(rig, "handled");
  const reads = rig.calls("mail").length;
  for (let n = 1; n <= 10; n += 1) {
    beat(rig, { ...known(BigInt(n)), gaps: true });
    rig.answer("mail", page([], BigInt(n), { gaps: [gap(10), gap(10 + n)] }));
  }
  expect(rig.calls("mail").length).toBeGreaterThanOrEqual(reads + 10);
  const open = rig.state.attempts.flatMap((one) => (one.kind === "receipt" ? [one.request] : []));
  expect(open.some(({ gaps, named = [] }) => gaps.length > 0 && named.length > 0)).toBe(true);
  for (const { gaps, named = [] } of open)
    expect(named.length).toBeLessThanOrEqual(gaps.length);
});
