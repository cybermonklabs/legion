export const goBlankPattern =
  /^[\t\n\v\f\r \u0085\u00A0\u1680\u2000-\u200A\u2028\u2029\u202F\u205F\u3000]*$/u;

export const GO_TRIM_SPLIT = ["\u0085", "\uFEFF"] as const;

export function goTrimSpace(text: string): string {
  let start = 0;
  let end = text.length;
  while (start < end && goBlankPattern.test(text.charAt(start))) start += 1;
  while (end > start && goBlankPattern.test(text.charAt(end - 1))) end -= 1;
  return text.slice(start, end);
}
