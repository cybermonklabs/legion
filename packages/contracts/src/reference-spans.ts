export interface ReferenceSpan {
  start: number;
  end: number;
  value: string;
}

const referencePattern =
  /(?:dispatch:\/\/|https?:\/\/(?:\[[0-9A-Fa-f:.]+\])?)[^\t\n\f\r \p{Z}<>"'`[\]|]+/gu;

export function referenceSpans(text: string, prefix = ""): ReferenceSpan[] {
  const spans: ReferenceSpan[] = [];
  for (const match of text.matchAll(referencePattern)) {
    if (match[0].startsWith(prefix)) {
      spans.push({
        end: match.index + match[0].length,
        start: match.index,
        value: spanReference(text, match.index, match.index + match[0].length),
      });
    }
  }
  return spans;
}

function spanReference(text: string, start: number, end: number): string {
  const value = text.slice(start, end);
  return trimReference(start >= 2 && text.startsWith("](", start - 2) ? linkAddress(value) : value);
}

function linkAddress(value: string): string {
  let depth = 0;
  for (let index = 0; index < value.length; index += 1) {
    const char = value.charAt(index);
    if (char === "(") depth += 1;
    else if (char === ")") {
      if (depth === 0) return value.slice(0, index);
      depth -= 1;
    }
  }
  return value;
}

export function trimReference(value: string): string {
  let opened = 0;
  let closed = 0;
  for (let index = 0; index < value.length; index += 1) {
    const char = value.charAt(index);
    if (char === "(") opened += 1;
    else if (char === ")") closed += 1;
  }
  let end = value.length;
  for (; end > 0; end -= 1) {
    const char = value.charAt(end - 1);
    if (char === ")") {
      if (opened >= closed) break;
      closed -= 1;
    } else if (!".,;:!?*_~".includes(char)) {
      break;
    }
  }
  return value.slice(0, end);
}
