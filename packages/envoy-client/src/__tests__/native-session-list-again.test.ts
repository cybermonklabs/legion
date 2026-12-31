import { expect, test } from "bun:test";
import {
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

test.each([5n, 9n])(
  "FO4: after not-known the host hears of each topic, also where the list is of stay %p",
  (stay) => {
    const at = { logId: "l1", listSeq: 10n, write: list.write, cameBy: 5n };
    const host = new SessionRecord({
      changes: [],
      isNew: false,
      savedList: { at, topics: ["T"] },
    });
    const rig = host.start();
    rig.answer("list", { status: "no_list", last_write: null, came_by: 7n });
    host.untilAsked(rig);
    rig.event({ kind: "whole", words: "not-known" }).run();
    host.saveAll(rig);
    const other = { ...list, list_seq: 20n, topics: ["T"], came_by: stay };
    rig.answer("list", { status: "changed", context_id: "c", list: other });
    if (stay === 9n) {
      host.untilAsked(rig);
      rig.event({ kind: "whole", words: "not-known" }).run();
    }
    host.saveAll(rig);
    expect(host.told()).toEqual({ on: ["T"], off: [] });
  }
);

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
