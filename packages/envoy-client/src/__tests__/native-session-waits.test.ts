import { expect, test } from "bun:test";
import {
  answered,
  blocked,
  canGo,
  idle,
  isClosed,
  named,
  opened,
  overtaken,
  type Pace,
  reconnect,
  refusedAgain,
  regular,
  sent,
  unmoved,
  wanted,
} from "../native/session-waits";

const none = () => 0;

test("HB4: answer and reconnect restart shared waits without losing the original standstill", () => {
  let pace = sent({}, 1, 0, () => 0);
  for (let call = 2; call <= 5; call++) pace = sent(pace, call, pace.wait?.until ?? 0, () => 0);
  expect(pace.wait?.until).toBe(95_000);
  pace = reconnect(pace, 96_000);
  expect(canGo(pace, 96_000)).toBe(true);
  expect(pace.wait?.since).toBe(0);
  pace = sent(pace, 6, 96_000, () => 0);
  expect(pace.wait?.until).toBe(101_000);
  pace = sent({}, 7, 200_000, () => 0);
  expect(pace.wait?.until).toBe(205_000);
});

test("HB5: named pauses clamp at one second and one day and survive a break", () => {
  const long = named({}, 30 * 86_400_000, 0, () => 0);
  expect(long.wait?.until).toBe(86_400_000);
  expect(reconnect(long, 10)).toEqual(long);
  expect(named({}, 10, 0, () => 0).wait?.until).toBe(1000);
});

test("RD8: bad_request rests until the next regular heartbeat", () => {
  const pace = blocked(sent({}, 1, 0, () => 0));
  expect(canGo(pace, 100_000)).toBe(false);
  expect(canGo(regular(pace, 100_000), 100_000)).toBe(true);
});

test("rule 11: neither an answer nor a regular heartbeat shortens a named wait of a call that rests after bad_request", () => {
  const pace = blocked(named({}, 60_000, 0, () => 0));
  for (const open of [regular(opened(pace, 20), 30_000), regular(idle(pace, 20), 30_000)]) {
    expect(canGo(open, 59_999)).toBe(false);
    expect(canGo(open, 60_000)).toBe(true);
  }
});

test("RD3: an unreadable answer keeps its growing pause, and a break ends it", () => {
  const bad = sent({}, 1, 0, () => 0);
  expect(canGo(bad, 4999)).toBe(false);
  expect(canGo(reconnect(bad, 10), 10)).toBe(true);
  expect(sent(bad, 2, 5000, () => 0).wait?.until).toBe(15_000);
});

test("FO24 v34: the shared growing retry preserves its quarter jitter", () => {
  let pace = {};
  let now = 0;
  for (const [call, pause] of [
    [1, 5_000],
    [2, 10_000],
    [3, 20_000],
    [4, 30_000],
    [5, 30_000],
  ]) {
    pace = sent(pace, call, now, () => 0.999);
    expect(canGo(pace, now + pause * 1.24 - 1)).toBe(false);
    expect(canGo(pace, now + pause * 1.25)).toBe(true);
    now += pause * 1.25;
  }
});

test("rule 11: a shorter wait that is named later shortens no longer one, and the silence begins behind both", () => {
  expect(named(named({}, 60_000, 0, none), 1_000, 10_000, none)).toEqual({
    wait: { since: 0, missingSince: 60_000, tries: 0, until: 60_000 },
    closedUntil: 60_000,
  });
});

test("rule 11: a wait that is named is over at its very end", () => {
  const { closedUntil, ...rest } = named({}, 60_000, 0, none);
  expect(isClosed({ ...rest, closedUntil }, 59_999)).toBe(true);
  expect(isClosed({ ...rest, closedUntil }, 60_000)).toBe(false);
  expect(opened({ ...rest, closedUntil }, 60_000)).toEqual({});
});

test("rule 11: the regular beat hurries no call that does not rest", () => {
  const pace = sent({}, 1, 0, none);
  expect(regular(pace, 1_000)).toEqual(pace);
});

test("RD8: a call that rested goes with the regular beat, keeps its standstill and a named wait, and pauses five seconds again", () => {
  const twice = sent(sent({}, 1, 0, none), 2, 5_000, none);
  const open = regular(blocked({ ...twice, closedUntil: 60_000 }), 30_000);
  expect(open).toEqual({
    wait: { since: 0, missingSince: 0, tries: 0, until: 60_000 },
    closedUntil: 60_000,
  });
  expect(sent(open, 3, 60_000, none).wait?.until).toBe(65_000);
});

test("rule 13: an answer to an older try leaves the newer one its pause, and the next one is five seconds again", () => {
  const twice = sent(sent({}, 1, 0, none), 2, 5_000, none);
  const pace = answered(twice, 6_000);
  expect(pace).toEqual({
    wait: { call: 2, since: 6_000, missingSince: 6_000, tries: 0, until: 15_000 },
  });
  expect(sent(pace, 3, 15_000, none).wait?.until).toBe(20_000);
});

test("rule 12: an answer that brings nothing keeps the standstill and the wait that is named", () => {
  const before = named({}, 60_000, 0, none);
  expect(unmoved(before, opened(before, 10_000), 10_000)).toEqual(before);
});

test("rule 12: a call that nothing asks for has no silence before its wait ends, and none after bad_request until something asks for it again", () => {
  const twice = { ...sent(sent({}, 1, 0, none), 2, 5_000, none), closedUntil: 7_000 };
  expect(idle(twice, 6_000)).toEqual({
    wait: { call: 2, since: 15_000, missingSince: 15_000, tries: 0, until: 15_000 },
    closedUntil: 7_000,
  });
  const resting = blocked(twice);
  const { wait, ...silent } = resting;
  expect(idle(resting, 6_000)).toEqual(silent);
  const again = { since: 20_000, missingSince: 20_000, tries: 0, until: 20_000 };
  expect(wanted(silent, 20_000)).toEqual({ ...silent, wait: again });
  expect(wanted(resting, 20_000)).toBe(resting);
});

test("rule 7: the pause of an overtaken list goes on while the service refuses the list and nothing asks for it, and its silence begins with the next wish", () => {
  const pause = overtaken(blocked({}), 3, 0, none);
  const resting = idle(pause, 1_000);
  expect(resting).toMatchObject({ hold: "blocked", wait: { since: 10_000, until: 10_000 } });
  expect(idle(resting, 2_000)).toBe(resting);
  expect(regular(resting, 2_000).wait?.until).toBe(10_000);
  const again = wanted(resting, 2_000);
  expect(again.wait).toEqual({ since: 2_000, missingSince: 2_000, tries: 0, until: 10_000 });
  expect(wanted(again, 3_000)).toBe(again);
  expect(idle(resting, 10_000)).toEqual({ hold: "blocked" });
});

test("rule 12: a wait that a new connection or the regular beat cuts short takes the start of its silence along", () => {
  const resting = idle(named({}, 30_000, 0, none), 1_000);
  const { closedUntil, ...free } = { ...resting, wait: { ...resting.wait, call: 1 } } as Pace;
  const cut = { since: 2_000, missingSince: 2_000, until: 2_000 };
  expect(reconnect(free, 2_000).wait).toMatchObject(cut);
  expect(regular({ ...free, hold: "blocked" }, 2_000).wait).toMatchObject(cut);
  expect(reconnect(resting, 2_000)).toEqual(resting);
});

test("rule 11: what sets the tries of a read back sets back how often it has heard no_list", () => {
  const twice = refusedAgain(refusedAgain(sent({}, 1, 0, none), 1, 0, none), 1, 0, none);
  expect(twice).toMatchObject({ refused: 2, wait: { tries: 2, until: 5_000 } });
  expect(sent(twice, 2, 5_000, none)).toMatchObject({ refused: 2, wait: { until: 25_000 } });
  for (const pace of [
    reconnect(twice, 1_000),
    regular(blocked(twice), 1_000),
    named(twice, 1_000, 1_000, none),
    opened(twice, 1_000),
    answered(twice, 1_000),
  ])
    expect(pace.refused).toBeUndefined();
});
