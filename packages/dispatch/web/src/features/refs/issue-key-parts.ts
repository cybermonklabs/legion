import { issueKeyPattern } from "./page-routes";

export interface IssueKeyPart {
  readonly at: number;
  readonly issue: boolean;
  readonly text: string;
}

const KEY_IN_TEXT = new RegExp(`(?<![\\w-])${issueKeyPattern}(?![\\w-])`, "gu");

export function issueKeyParts(text: string): IssueKeyPart[] {
  const parts: IssueKeyPart[] = [];
  let at = 0;
  for (const found of text.matchAll(KEY_IN_TEXT)) {
    const start = found.index;
    if (start > at) parts.push({ at, issue: false, text: text.slice(at, start) });
    parts.push({ at: start, issue: true, text: found[0] });
    at = start + found[0].length;
  }
  if (at < text.length) parts.push({ at, issue: false, text: text.slice(at) });
  return parts;
}
