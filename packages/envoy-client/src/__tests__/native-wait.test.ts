import { describe, expect, test } from "bun:test";
import { ask, claimPause, isDue, pause, recall, type Wait } from "../native/wait";

const SECOND = 1_000;
const MINUTE = 60 * SECOND;
const least = () => 0;
const most = () => 1;

function silence(count: number, random: () => number): number[] {
  const waits: number[] = [];
  let now = 0;
  let wait: Wait | undefined;
  for (let id = 1; id <= count; id += 1) {
    wait = ask(id, now, random, wait);
    waits.push((wait.until - now) / SECOND);
    now = wait.until;
  }
  return waits;
}

describe("a call without an answer", () => {
  test("P5: goes again after 5, 10 and 20 seconds, and then after 24", () => {
    expect(silence(7, least)).toEqual([5, 10, 20, 24, 24, 24, 24]);
  });

  test("P5: each wait is longer by up to a quarter", () => {
    expect(silence(6, most)).toEqual([6.25, 12.5, 25, 30, 30, 30]);
  });

  test("P5: stays open until its repeat goes, and says since when", () => {
    const first = ask(1, 0, least);
    expect(isDue(first, 4_999)).toBe(false);
    expect(isDue(first, 5_000)).toBe(true);
    expect(ask(2, 5_000, least, first)).toEqual({
      call: 2,
      since: 0,
      missingSince: 0,
      tries: 2,
      until: 15_000,
    });
  });

  test("P3: goes again at once on a new connection, one time, and its waits begin anew", () => {
    const long = ask(4, 0, least, ask(3, 0, least, ask(2, 0, least, ask(1, 0, least))));
    const back = recall(long, 7 * SECOND);
    expect(isDue(back, 7 * SECOND)).toBe(true);
    expect(ask(5, 7 * SECOND, least, back).until).toBe(12 * SECOND);
  });
});

describe("a pause that the service named", () => {
  test("lasts as long as it said and up to a quarter more, and nothing is open in it", () => {
    const asked = ask(1, 0, least);
    expect(pause(60 * SECOND, SECOND, least, asked)).toEqual({
      since: 0,
      missingSince: 61 * SECOND,
      tries: 0,
      until: 61 * SECOND,
    });
    expect(pause(60 * SECOND, SECOND, most, asked).until).toBe(76 * SECOND);
  });

  test("rule 13: is no missing answer, which counts from its end on", () => {
    const next = ask(2, 60 * SECOND, least, pause(60 * SECOND, 0, least, ask(1, 0, least)));
    const later = ask(3, 65 * SECOND, least, next);
    expect([later.since, later.missingSince]).toEqual([0, 60 * SECOND]);
  });

  test("is a second at least and a day at most", () => {
    const DAY = 24 * 60 * MINUTE;
    expect(pause(1, 0, least, ask(1, 0, least)).until).toBe(SECOND);
    for (const random of [least, most]) expect(pause(30 * DAY, 0, random).until).toBe(DAY);
  });

  test("P4: is not shortened by a new connection", () => {
    const named = pause(60 * SECOND, 0, least, ask(1, 0, least));
    expect(recall(named, 10 * SECOND)).toEqual(named);
  });

  test("P5: is an answer, so a silence after it starts from 5 seconds again", () => {
    const long = ask(3, 0, least, ask(2, 0, least, ask(1, 0, least)));
    const named = pause(60 * SECOND, 0, least, long);
    expect(ask(4, 60 * SECOND, least, named).until).toBe(65 * SECOND);
  });
});

test("K10: a claim waits 5, 10, 20, 40 and 60 seconds, each longer by up to a quarter", () => {
  expect([1, 2, 3, 4, 5, 6].map((nth) => claimPause(nth, least) / SECOND)).toEqual([
    5, 10, 20, 40, 60, 60,
  ]);
  expect([1, 5].map((nth) => claimPause(nth, most) / SECOND)).toEqual([6.25, 75]);
});
