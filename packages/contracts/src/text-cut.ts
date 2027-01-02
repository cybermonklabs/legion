function isHighSurrogate(unit: number): boolean {
  return unit >= 0xd800 && unit <= 0xdbff;
}

function isLowSurrogate(unit: number): boolean {
  return unit >= 0xdc00 && unit <= 0xdfff;
}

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

export function tailStart(text: string, at: number): number {
  if (
    at > 0 &&
    at < text.length &&
    isHighSurrogate(text.charCodeAt(at - 1)) &&
    isLowSurrogate(text.charCodeAt(at))
  ) {
    return at + 1;
  }
  return at;
}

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

export function firstGrapheme(text: string): string {
  return graphemes.segment(text).containing(0)?.segment ?? "";
}
