/** Cutting a name to the room a chip gives it. Its own module so that a reader of one line does
 *  not load the words of the whole issue page. */
import { cutText } from "@legion/contracts/text-cut";

export const CHIP_LIMIT = 32;

const LONGEST_WORD = 20;

const TRAILING_MARKS = /[\s,;:.!?…·–—-]+$/u;

const PLAIN_WORD =
  /^["\u0027\p{Pi}\p{Ps}¿¡]*(?:\p{L}[\p{Ll}\p{Lo}\p{Lm}\p{M}\u0027\u2019]*|\p{Lu}+)["\u0027\p{Pf}\p{Pe}.,;:!?…]*$/u;

const WRITTEN_WITHOUT_SPACES =
  /[\p{Script=Han}\p{Script=Hiragana}\p{Script=Katakana}\p{Script=Thai}\p{Script=Lao}\p{Script=Khmer}\p{Script=Myanmar}]/u;

function isPlainWord(run: string): boolean {
  return run.length <= LONGEST_WORD && PLAIN_WORD.test(run) && !WRITTEN_WITHOUT_SPACES.test(run);
}

export function chipWords(name: string, limit: number = CHIP_LIMIT): string {
  const whole = name.replace(/\s+/gu, " ").trim();
  if (whole.length <= limit) return whole;
  const room = limit - 1;
  const space = whole.slice(0, room + 1).lastIndexOf(" ");
  const next = whole.indexOf(" ", space + 1);
  const run = whole.slice(space + 1, next === -1 ? whole.length : next);
  const kept = isPlainWord(run) ? whole.slice(0, Math.max(space, 0)) : cutText(whole, room);
  const words = kept.replace(TRAILING_MARKS, "");
  return `${words === "" ? cutText(whole, room) : words}…`;
}
