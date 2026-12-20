/**
 * Cuts and steps in a JavaScript string, whose length counts UTF-16 units, that never fall
 * between the two halves of a surrogate pair. A cut at a number of units goes through `cutText`,
 * so two views that cut one text at one length cut it alike, a lone surrogate included.
 * It also gives a text's first grapheme, keeping a flag, a skin-tone emoji or an accented
 * letter whole.
 *
 * Imported as `@legion/contracts/text-cut`, never from the package's root: the root brings its
 * schemas and zod with it.
 */

function isHighSurrogate(unit: number): boolean {
  return unit >= 0xd800 && unit <= 0xdbff;
}

function isLowSurrogate(unit: number): boolean {
  return unit >= 0xdc00 && unit <= 0xdfff;
}

/**
 * Cuts `text` to at most `max` UTF-16 units. The result never ends in an unmatched surrogate,
 * no matter how many trail the cut. A browser's `maxlength` can hand over text already cut
 * inside a pair, and `URLSearchParams` writes an unmatched surrogate as U+FFFD.
 */
export function cutText(text: string, max: number): string {
  if (max <= 0) return "";
  let end = Math.min(text.length, Math.trunc(max));
  for (; end > 0; end -= 1) {
    const last = text.charCodeAt(end - 1);
    const unmatched =
      isHighSurrogate(last) || (isLowSurrogate(last) && !isHighSurrogate(text.charCodeAt(end - 2)));
    if (!unmatched) break;
  }
  return end === text.length ? text : text.slice(0, end);
}

/** `at` moved back to the start of the character it falls inside: one unit back where it stands
 *  between the high and the low surrogate of a pair, else `at` itself. */
export function characterStart(text: string, at: number): number {
  if (
    at > 0 &&
    at < text.length &&
    isHighSurrogate(text.charCodeAt(at - 1)) &&
    isLowSurrogate(text.charCodeAt(at))
  ) {
    return at - 1;
  }
  return at;
}

/** The index `count` characters after `from` (`count > 0`) or before it (`count < 0`), a
 *  surrogate pair counting as one character and a lone surrogate as one, kept within
 *  `[0, text.length]`. */
export function stepCharacters(text: string, from: number, count: number): number {
  let at = Math.min(text.length, Math.max(0, Math.trunc(from)));
  if (count > 0) {
    for (; count > 0 && at < text.length; count -= 1) {
      at += (text.codePointAt(at) ?? 0) > 0xffff ? 2 : 1;
    }
  } else {
    for (; count < 0 && at > 0; count += 1) {
      at = characterStart(text, at - 1);
    }
  }
  return at;
}

const graphemes = new Intl.Segmenter();

/** A text's first grapheme, whole, or `""` when the text is empty. */
export function firstGrapheme(text: string): string {
  return graphemes.segment(text).containing(0)?.segment ?? "";
}
