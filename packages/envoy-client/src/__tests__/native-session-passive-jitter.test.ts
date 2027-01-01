import { expect, test } from "bun:test";
import { saveAll } from "../../test/native/session-bench";
import {
  changed,
  contended,
  hear,
  signedIn,
  signIns,
  stored,
} from "../../test/native/session-rights-bench";

const MINUTE = 60_000;

test("FO24.8: passive changed retries use quarter jitter and one token until stored resets them", () => {
  const rig = signedIn(contended().advance(10 * MINUTE));
  rig.random = () => 0.999;
  const signs = signIns(rig);
  let lists = rig.calls("list").length;
  let seq = 5n;
  for (const pause of [5_000, 10_000, 20_000, 30_000, 30_000]) {
    rig.answer("list", changed(seq));
    saveAll(rig);
    const { now } = rig;
    rig.advance(now + pause * 1.24 - 1);
    expect(rig.calls("list")).toHaveLength(lists);
    rig.advance(now + pause * 1.25);
    lists += 1;
    expect(rig.calls("list")).toHaveLength(lists);
    expect(rig.last("list").request).toMatchObject({
      request: { start: false, whole: false, base: { list_seq: seq }, add: [], remove: [] },
    });
    expect(signIns(rig)).toBe(signs);
    seq += 1n;
  }
  rig.answer("list", stored(seq));
  saveAll(rig);
  const storedAt = rig.now;
  hear(rig.advance(storedAt + MINUTE), seq + 1n).answer("list", changed(seq + 1n));
  saveAll(rig);
  rig.advance(storedAt + 10 * MINUTE - 1);
  expect(signIns(rig)).toBe(signs);
  signedIn(rig.advance(storedAt + 10 * MINUTE));
  expect(signIns(rig)).toBe(signs + 1);
  rig.answer("list", changed(seq + 2n));
  saveAll(rig);
  const count = rig.calls("list").length;
  const { now } = rig;
  rig.advance(now + 6_199);
  expect(rig.calls("list")).toHaveLength(count);
  rig.advance(now + 6_250);
  expect(rig.calls("list")).toHaveLength(count + 1);
});
