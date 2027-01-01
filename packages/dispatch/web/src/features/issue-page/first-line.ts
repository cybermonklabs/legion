import { cutText } from "@legion/contracts/text-cut";

import type { DispatchReferenceRoute } from "../refs/routes";
import { referenceTargetKind } from "../refs/target-id";
import { chipWords } from "./node-row-chip";

export const FIRST_LINE_LIMIT = 100;

export const LEADING_LABEL = /^(?=\S*\d)\S{0,4}\.(?=\s|$)/u;

const CLOSING_MARK = /[)\]"'\u201d\u2019]/u;

const NUMBERED_LABEL = /^\d+\.(?=\s|$)/u;

const NUMBER_ABBREVIATIONS: ReadonlySet<string> = new Set([
  "art",
  "cf",
  "ch",
  "eq",
  "eqs",
  "fig",
  "figs",
  "no",
  "nos",
  "p",
  "para",
  "pp",
  "sec",
  "v",
  "vol",
  "vs",
]);

const WORD_CHARACTER = /[\p{L}\p{Nd}]/u;

export function firstSentenceLength(text: string): number | undefined {
  const label = LEADING_LABEL.exec(text)?.[0] ?? "";
  for (let at = label.length; at < text.length; at += 1) {
    const mark = text.charAt(at);
    if (mark === ":") {
      let word = at + 1;
      while (/\s/u.test(text.charAt(word))) word += 1;
      const numbered = word === at + 1 ? null : NUMBERED_LABEL.exec(text.slice(word));
      if (numbered !== null) at = word + numbered[0].length - 1;
      continue;
    }
    if (mark !== "." && mark !== "?" && mark !== "!") continue;
    let end = at + 1;
    while (CLOSING_MARK.test(text.charAt(end))) end += 1;
    let word = end;
    while (/\s/u.test(text.charAt(word))) word += 1;
    if (word === text.length) return end;
    if (word === end) continue;
    if (mark !== ".") return end;
    const next = text.slice(word);
    if (/^\p{Ll}/u.test(next)) continue;
    if (/^\d/u.test(next) && abbreviationEndsAt(text, at)) continue;
    return end;
  }
  return undefined;
}

function abbreviationEndsAt(text: string, at: number): boolean {
  let start = at;
  while (start > 0 && WORD_CHARACTER.test(text.charAt(start - 1))) start -= 1;
  return NUMBER_ABBREVIATIONS.has(text.slice(start, at).toLowerCase());
}

export function firstSentenceOf(text: string): string {
  const whole = text.replace(/\s+/gu, " ").trim();
  const length = firstSentenceLength(whole);
  return length === undefined ? whole : whole.slice(0, length);
}

export function firstLineOf(
  text: string,
  lead = ""
): {
  readonly cut: boolean;
  readonly line: string;
  readonly sentence: boolean;
} {
  const own = text.replace(/\s+/gu, " ").trim();
  const opening = lead === "" ? "" : `${lead} `;
  const whole = `${opening}${own}`.trimEnd();
  const head = `${opening}${LEADING_LABEL.exec(own)?.[0] ?? ""}`;
  const sentenceLength = firstSentenceLength(own);
  const first =
    sentenceLength === undefined ? undefined : whole.slice(0, opening.length + sentenceLength);
  if (first !== undefined && first.length <= FIRST_LINE_LIMIT) {
    return { cut: first.length < whole.length, line: first, sentence: true };
  }
  if (whole.length <= FIRST_LINE_LIMIT) {
    return { cut: false, line: whole, sentence: false };
  }
  const window = whole.slice(0, FIRST_LINE_LIMIT + 1);
  const lastSpace = window.lastIndexOf(" ");
  if (lastSpace > head.length) {
    return { cut: true, line: window.slice(0, lastSpace), sentence: false };
  }
  return { cut: true, line: cutText(whole, FIRST_LINE_LIMIT), sentence: false };
}

export function drawnLine({
  cut,
  line,
  sentence,
}: {
  readonly cut: boolean;
  readonly line: string;
  readonly sentence: boolean;
}): string {
  return cut && !sentence && !line.endsWith("…") ? `${line}…` : line;
}

export function chipName(route: DispatchReferenceRoute | undefined, name: string): string {
  const block = route !== undefined && referenceTargetKind(route) === "block";
  return chipWords(block ? drawnLine(firstLineOf(name)) : name);
}
