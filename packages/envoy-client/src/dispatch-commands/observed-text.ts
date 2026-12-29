import {
  SPEC_CHECK_OBSERVED_CUT_NOTE,
  SPEC_CHECK_OBSERVED_END,
  SPEC_CHECK_OBSERVED_MAX,
  SPEC_CHECK_OBSERVED_START,
} from "@legion/contracts";

export function lengthOfFirst(text: string, count: number): number | undefined {
  let at = 0;
  for (let seen = 0; seen < count && at < text.length; seen += 1) {
    at += (text.codePointAt(at) ?? 0) > 0xffff ? 2 : 1;
  }
  return at < text.length ? at : undefined;
}

function startOfLast(text: string, count: number): number {
  let at = text.length;
  for (let seen = 0; seen < count && at > 0; seen += 1) {
    const low = text.charCodeAt(at - 1);
    const high = at > 1 ? text.charCodeAt(at - 2) : 0;
    at -= low >= 0xdc00 && low <= 0xdfff && high >= 0xd800 && high <= 0xdbff ? 2 : 1;
  }
  return at;
}

export function observedAsKept(observed: string): string {
  return cutObserved(observed.replaceAll("\u0000", "\uFFFD"));
}

export function cutObserved(text: string): string {
  if (lengthOfFirst(text, SPEC_CHECK_OBSERVED_MAX) === undefined) return text;
  const start = text.slice(0, lengthOfFirst(text, SPEC_CHECK_OBSERVED_START));
  return `${start}${SPEC_CHECK_OBSERVED_CUT_NOTE}${text.slice(startOfLast(text, SPEC_CHECK_OBSERVED_END))}`;
}
