import { expect, test } from "bun:test";
import { blocked, canGo, named, opened, reconnect, regular, sent } from "../native/session-waits";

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
  const pace = blocked(
    sent({}, 1, 0, () => 0),
    10
  );
  expect(canGo(pace, 100_000)).toBe(false);
  expect(canGo(regular(pace, 100_000), 100_000)).toBe(true);
});

test("rule 11: neither an answer nor a regular heartbeat shortens a named wait of a call that rests after bad_request", () => {
  const pace = blocked(
    named({}, 60_000, 0, () => 0),
    10
  );
  const open = regular(opened(pace, 20), 30_000);
  expect(canGo(open, 59_999)).toBe(false);
  expect(canGo(open, 60_000)).toBe(true);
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
