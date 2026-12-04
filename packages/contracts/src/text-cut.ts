/**
 * Cuts and steps in a JavaScript string, whose length counts UTF-16 units, that never fall
 * between the two halves of a surrogate pair. A cut at a number of units goes through `cutText`,
 * so two views that cut one text at one length cut it alike, a lone surrogate included.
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
 * `text` cut to at most `max` UTF-16 units, ending on a whole character: where the kept text
 * ends in a high surrogate, or in a low surrogate with no high surrogate before it, that unit is
 * dropped too. This holds at every length, because a browser's `maxlength` can hand over a text
 * already cut inside a pair, and `URLSearchParams` writes an unmatched surrogate as U+FFFD.
 */
export function cutText(text: string, max: number): string {
  if (max <= 0) return "";
  const head = text.length <= max ? text : text.slice(0, Math.trunc(max));
  const last = head.charCodeAt(head.length - 1);
  if (
    isHighSurrogate(last) ||
    (isLowSurrogate(last) && !isHighSurrogate(head.charCodeAt(head.length - 2)))
  ) {
    return head.slice(0, -1);
  }
  return head;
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
