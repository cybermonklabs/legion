import { expect, test } from "bun:test";
import { answered, blocked, canGo, named, reconnect, regular, sent, unanswered } from "../native/session-waits";

test("HB4: answer and reconnect restart shared waits without losing the original standstill", () => {
  let pace = sent({}, 1, 0, () => 0);
  for (let call = 2; call <= 5; call++) pace = sent(pace, call, pace.wait!.until, () => 0);
  expect(pace.wait!.until).toBe(95_000);
  pace = reconnect(pace, 96_000);
  expect(canGo(pace, 96_000)).toBe(true);
  expect(pace.wait!.since).toBe(0);
  pace = sent(pace, 6, 96_000, () => 0);
  expect(pace.wait!.until).toBe(101_000);
  pace = sent(answered(), 7, 200_000, () => 0);
  expect(pace.wait!.until).toBe(205_000);
});

test("HB5: named pauses clamp at one second and one day and survive a break", () => {
  const long = named({}, 30 * 86_400_000, 0, () => 0);
  expect(long.wait!.until).toBe(86_400_000);
  expect(reconnect(long, 10)).toEqual(long);
  expect(named({}, 10, 0, () => 0).wait!.until).toBe(1000);
});

test("RD8: bad_request rests until the next regular heartbeat", () => {
  const pace = blocked(sent({}, 1, 0, () => 0), 10);
  expect(canGo(pace, 100_000)).toBe(false);
  expect(canGo(regular(pace, 100_000), 100_000)).toBe(true);
});

test("RD3: an unreadable answer retires the request but keeps its growing pause", () => {
  const first = sent({}, 1, 0, () => 0);
  const bad = unanswered(first);
  expect(bad.wait?.call).toBeUndefined();
  expect(canGo(bad, 4999)).toBe(false);
  expect(sent(bad, 2, 5000, () => 0).wait?.until).toBe(15_000);
});
