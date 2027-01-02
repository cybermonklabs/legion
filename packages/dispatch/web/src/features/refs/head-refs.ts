import { referenceSpans } from "@legion/contracts/reference-spans";
import { stepCharacters } from "@legion/contracts/text-cut";

import { dispatchOrigins } from "../../api/origins";
import { type CodeRange, codeRanges, leadingMarkLength } from "./code-ranges";
import { type InlineLink, inlineLinks } from "./party-references";
import { buildDispatchReference, referenceRouteFromHref } from "./routes";
import { readTextReferences } from "./text-references";

interface Extent {
  readonly start: number;
  readonly end: number;
  readonly names: string;
}

const TRAILING_SPACE = /[ \t\r\n]+$/u;

const CLOSING_TRIM = /[` \t\r\n]+$/u;

const BACKTICK_RUN = /`+/gu;

const LONGEST_WHOLE_REFERENCE = 1024;

const BLOCK_EXCERPT_CHARACTERS = 480;

export function blockExcerpt(text: string): string {
  return headRefs(text, BLOCK_EXCERPT_CHARACTERS, "");
}

export function headRefs(
  text: string,
  limit: number,
  ellipsis: string,
  origins: readonly string[] = dispatchOrigins()
): string {
  const keep = Math.max(limit - Array.from(ellipsis).length, 0);
  let cut = 0;
  let windowEnd = text.length;
  let over = false;
  let count = 0;
  let at = 0;
  for (const character of text) {
    if (count === keep) cut = at;
    if (count === limit) over = true;
    if (count === limit + LONGEST_WHOLE_REFERENCE) {
      windowEnd = at;
      break;
    }
    count += 1;
    at += character.length;
  }
  if (!over) return text;
  const floor = leadingMarkLength(text);
  return `${headOf(text.slice(0, windowEnd), windowEnd < text.length, cut, floor, ellipsis, origins)}${ellipsis}`;
}

function headOf(
  windowed: string,
  truncated: boolean,
  cut: number,
  floor: number,
  ellipsis: string,
  origins: readonly string[]
): string {
  const written = referenceExtents(windowed, origins).filter(
    (reference) => !truncated || reference.end < windowed.length
  );
  const spans = windowSpans(windowed, truncated);
  const end = headEnd(windowed, written, spans, cut, ellipsis, origins);
  return end > floor
    ? windowed.slice(0, end)
    : closeCut(windowed, written, spans, cut, floor, origins);
}

function headEnd(
  windowed: string,
  written: readonly Extent[],
  spans: readonly CodeRange[],
  cut: number,
  ellipsis: string,
  origins: readonly string[]
): number {
  let at = cut;
  while (at > 0) {
    let back = at;
    for (const crossing of [...written, ...spans]) {
      if (crossing.start < at && at < crossing.end) back = Math.min(back, crossing.start);
    }
    const read = referenceExtents(`${windowed.slice(0, at)}${ellipsis}`, origins);
    for (const reference of read) {
      if (reference.start < at && !holds(written, reference)) {
        back = Math.min(back, reference.start);
      }
    }
    for (const reference of written) {
      if (reference.end <= at && !holds(read, reference)) back = Math.min(back, reference.start);
    }
    if (back === at) break;
    at = windowed.slice(0, back).replace(TRAILING_SPACE, "").length;
    if (at < back && written.some((reference) => reference.end === at)) at += 1;
  }
  return at;
}

function closeCut(
  windowed: string,
  written: readonly Extent[],
  spans: readonly CodeRange[],
  cut: number,
  floor: number,
  origins: readonly string[]
): string {
  const link = closeLink(windowed, written, cut, floor, origins);
  if (link !== undefined) return link;
  const span = spans.find((one) => floor <= one.start && one.start < cut && cut < one.end);
  return span === undefined ? windowed.slice(0, cut) : closeSpan(windowed, span, cut);
}

function closeLink(
  windowed: string,
  written: readonly Extent[],
  cut: number,
  floor: number,
  origins: readonly string[]
): string | undefined {
  const link = [...inlineLinks(windowed)]
    .sort((one, other) => linkStart(one) - linkStart(other))
    .find((one) => floor <= linkStart(one) && linkStart(one) < cut && cut < one.close);
  if (link === undefined) return undefined;
  const start = linkStart(link);
  if (!written.some((reference) => reference.start === start && reference.end === link.close)) {
    return undefined;
  }
  const words = link.open + 1;
  const rest = windowed.slice(link.wordsEnd, link.close);
  const room =
    Array.from(windowed.slice(0, cut)).length -
    Array.from(windowed.slice(0, words)).length -
    Array.from(rest).length;
  if (room <= 0) return undefined;
  const wordsCut = stepCharacters(windowed, words, room);
  const head = `${headOf(windowed.slice(0, link.wordsEnd), false, wordsCut, words, "", origins)}${rest}`;
  return inlineLinks(head).some((one) => linkStart(one) === start && one.close === head.length)
    ? head
    : undefined;
}

function closeSpan(windowed: string, span: CodeRange, cut: number): string {
  let content = span.start;
  while (windowed[content] === "`") content += 1;
  const opener = windowed.slice(span.start, content);
  const end = stepCharacters(windowed, cut, -opener.length);
  const held = end > content ? windowed.slice(content, end).replace(CLOSING_TRIM, "") : "";
  return held === ""
    ? windowed.slice(0, Math.min(cut, content))
    : `${windowed.slice(0, content + held.length)}${opener}`;
}

function windowSpans(windowed: string, truncated: boolean): CodeRange[] {
  if (!windowed.includes("`")) return [];
  const read = truncated ? `${windowed}${closingLine(windowed)}` : windowed;
  return codeRanges(read, { wholeText: true }).filter(
    (range) => !range.block && range.start < windowed.length
  );
}

function closingLine(windowed: string): string {
  const widths = new Set<number>();
  for (const run of windowed.matchAll(BACKTICK_RUN)) {
    widths.add(run[0].length);
    widths.add(run[0].length - 1);
  }
  const runs = [...widths]
    .filter((width) => width > 0)
    .sort((one, other) => one - other)
    .map((width) => ` ${"`".repeat(width)}`);
  return `${windowed.endsWith("\n") ? "" : "\n"}x${runs.join("")}`;
}

function holds(extents: readonly Extent[], reference: Extent): boolean {
  return extents.some(
    (one) =>
      one.start === reference.start && one.end === reference.end && one.names === reference.names
  );
}

function linkStart(link: InlineLink): number {
  return link.picture ? link.open - 1 : link.open;
}

function referenceExtents(text: string, origins: readonly string[]): Extent[] {
  const links = [...inlineLinks(text)].sort((one, other) => linkStart(one) - linkStart(other));
  const extents: Extent[] = [];
  const add = (start: number, end: number, names: string) => {
    const link = links.find((one) => linkStart(one) <= start && start < one.close);
    extents.push(
      link === undefined
        ? { end, names, start }
        : { end: link.close, names, start: linkStart(link) }
    );
  };
  for (const span of referenceSpans(text)) {
    const route = span.value === "" ? undefined : referenceRouteFromHref(span.value, origins);
    if (route !== undefined) {
      add(span.start, span.start + span.value.length, buildDispatchReference(route));
    }
  }
  for (const reference of readTextReferences(text, { origins }, { wholeText: true }).references) {
    if (reference.form === "key") {
      add(reference.start, reference.end, `dispatch://${reference.text}`);
    }
    if (reference.form === "question") add(reference.start, reference.end, reference.text);
    if (reference.form === "address" && reference.route === undefined) {
      add(reference.start, reference.end, reference.text);
    }
  }
  return extents;
}
