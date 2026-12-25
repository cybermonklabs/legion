/** The time the shown words take to reach a newer frame of a model's draft: about two periods of
 *  the server's draft stream (`draftStreamPoll`), so words keep coming between two frames that
 *  arrive late or close together. */
const REVEAL_HORIZON_MS = 400;
const FLOOR_CHARACTERS_PER_SECOND = 90;
const CEILING_CHARACTERS_PER_SECOND = 1500;

function sharedPrefixLength(a: string, b: string): number {
  const most = Math.min(a.length, b.length);
  let at = 0;
  while (at < most && a.charCodeAt(at) === b.charCodeAt(at)) at += 1;
  return at;
}

const SPACE = /\s/u;
/** The most characters a word is waited for: text without spaces, such as a link or a language
 *  that writes no spaces between words, still shows a few characters a frame. */
const LONGEST_WORD = 24;

function wordEnd(text: string, from: number, whole: boolean): number {
  const most = Math.min(text.length, from + LONGEST_WORD);
  let at = from;
  while (at < most && !SPACE.test(text.charAt(at))) at += 1;
  if (at < text.length || whole) return at;
  for (let back = from; back > 0; back -= 1) {
    if (SPACE.test(text.charAt(back - 1))) return back;
  }
  return 0;
}

/** Characters a second that bring shown words lagging their newest frame by lag characters level
 *  with it in REVEAL_HORIZON_MS, so words keep coming between two frames and a frame's words do
 *  not land at once. */
export function revealRate(lag: number): number {
  return Math.min(
    CEILING_CHARACTERS_PER_SECOND,
    Math.max(FLOOR_CHARACTERS_PER_SECOND, (Math.max(0, lag) * 1000) / REVEAL_HORIZON_MS)
  );
}

/** The words of target to show once characters more of it may show after shown: whole words
 *  only. While target may still grow (whole false), its last word waits for the space after it. */
export function revealStep(
  shown: string,
  target: string,
  characters: number,
  whole: boolean
): string {
  const from = sharedPrefixLength(shown, target);
  if (from >= target.length) return target;
  const reach = Math.min(target.length, from + Math.max(1, Math.round(characters)));
  return target.slice(0, Math.max(wordEnd(target, reach, whole), from));
}

function opensOrCloses(line: string, at: number, width: number): boolean {
  const before = at === 0 ? " " : line.charAt(at - 1);
  const after = at + width >= line.length ? " " : line.charAt(at + width);
  const opens = !SPACE.test(after) && (SPACE.test(before) || /\p{P}/u.test(before));
  const closes = !SPACE.test(before) && (SPACE.test(after) || /\p{P}/u.test(after));
  return opens || closes;
}

function openEmphasis(line: string): string {
  let marks = "";
  for (const mark of ["**", "__", "*", "_"]) {
    let count = 0;
    let at = line.indexOf(mark);
    while (at >= 0) {
      const doubled =
        mark.length === 1 && (line.charAt(at + 1) === mark || line.charAt(at - 1) === mark);
      if (!doubled && opensOrCloses(line, at, mark.length)) count += 1;
      at = line.indexOf(mark, at + mark.length);
    }
    if (count % 2 === 1) marks = mark + marks;
  }
  return marks;
}

/** A draft's Markdown cut where the model is still writing it, so no frame shows a mark that a
 *  later frame turns into formatting: an emphasis or code span left open on the last line is
 *  closed, a link whose address is not yet whole shows its words, and a last line that holds only
 *  a list, quote or heading mark waits for its words. A fence left open stays open, as the
 *  renderer draws an open fence as code. */
export function draftMarkdown(prefix: string): string {
  const lines = prefix.split("\n");
  const last = lines.at(-1) ?? "";
  if (/^\s*(?:[-*+]|\d+[.)]|#{1,6}|>)\s*$/u.test(last)) {
    lines.pop();
    return lines.join("\n");
  }
  const fences = prefix.match(/^\s*(?:```|~~~)/gmu)?.length ?? 0;
  if (fences % 2 === 1) return prefix;
  let line = last
    .replace(/\[([^\]]*)\]\([^)]*$/u, "$1")
    .replace(/\[([^\]]*)$/u, "$1")
    .replace(/(^|\s)[*_`~]+$/u, "$1")
    .trimEnd();
  if ((line.match(/`/gu)?.length ?? 0) % 2 === 1) {
    line = `${line}\``;
  } else {
    line = `${line}${openEmphasis(line.replace(/`[^`]*`/gu, ""))}`;
  }
  lines[lines.length - 1] = line;
  return lines.join("\n");
}
