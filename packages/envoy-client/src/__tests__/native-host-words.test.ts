import { expect, test } from "bun:test";
import {
  eventPlays,
  type Play,
  playWords,
  STARTS,
  titleOf,
  wordPlays,
} from "../../test/native/host-words";

const isFull = process.env.LEGION_TEST_EVERY_CALL === "1";

async function broken(plays: Iterable<Play>): Promise<string[]> {
  const found: string[] = [];
  let count = 0;
  for (const play of plays) {
    count += 1;
    for (const what of await playWords(play)) found.push(`${titleOf(play)}: ${what}`);
  }
  expect(count).toBeGreaterThan(0);
  return found;
}

for (const start of STARTS) {
  test(`the last word of the host decides, while ${start}`, async () => {
    expect(await broken(wordPlays(start, isFull))).toEqual([]);
  });

  test(`also with a lost connection or new rights among its words, while ${start}`, async () => {
    expect(await broken(eventPlays(start, isFull))).toEqual([]);
  });
}
