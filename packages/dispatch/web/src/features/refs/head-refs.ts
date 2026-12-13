import { referenceSpans } from "@legion/contracts/reference-spans";
import type { ProseMirrorNode } from "@legion/proof-editor/display";

import { dispatchOrigins } from "../../api/origins";
import { loadedEngine } from "./engine-state";
import type { MarkdownEngine } from "./markdown-engine";
import { type InlineLink, inlineLinks } from "./party-references";
import { buildDispatchReference, referenceRouteFromHref } from "./routes";
import { leadingMarkLength, textSyntax, walkSyntax } from "./syntax-tree";
import { readTextReferences } from "./text-references";

/** One reference a text writes, as a cut reads it (the server's `cutReference`): where a reader
 *  sees it, `[start, end)` in UTF-16 offsets - the whole inline link around it, where one is -
 *  and what it names, as the server's `text.Ref` does: an address's reference, a bare key's issue
 *  (which an address of the same issue names too) and a `#id` as written, which no address names.
 *  Two references at one place are the same where they name the same thing, whichever way each
 *  is written. */
interface Extent {
  readonly start: number;
  readonly end: number;
  readonly names: string;
}

/** One code span of a text as the one parser read it (`SyntaxFacts.codeSpan`): `[start, end)`
 *  with its backticks, and where its opening run of them ends. */
interface CodeSpan {
  readonly start: number;
  readonly end: number;
  readonly openerEnd: number;
  readonly source: string;
}

/** The whitespace a cut that moved back drops from the end of its head, line breaks included. */
const TRAILING_SPACE = /[ \t\r\n]+$/u;

/** The most characters past the bound a cut reads to keep a reference whole: the server's
 *  `longestWholeReferenceRunes` (`packages/envoy/internal/dispatch/text/mentions/runes.go`), so the two
 *  copies read the same window of a text and agree on a reference that runs past it. */
const LONGEST_WHOLE_REFERENCE = 1024;

/**
 * `text` cut to at most `limit` characters, `ellipsis` included, at a place no reference crosses:
 * the twin of the server's `mentions.HeadRefs` (`packages/envoy/internal/dispatch/text/mentions/runes.go`),
 * held to the same rows (`packages/envoy/internal/dispatch/text/testdata/head-refs.json`), for a head the dashboard cuts itself
 * and shows as its characters - a picker row's words, which the list draws as written until the
 * reader's engine answers and wherever the server sent no tree of them (`useRefPicker.ts`). A
 * cut by length alone would leave half of a reference there: `CORE-12` of `CORE-1234`, or
 * `[@Planner](dispatch://agent/` drawn raw. A text at or under the limit is returned unchanged;
 * one over it is cut to its first `limit` characters less the ellipsis's, and the ellipsis is
 * appended. A character is a code point, as the server counts runes.
 *
 * A reference is what the server's cut reads as one: a `dispatch://` address and a page of the
 * dashboard at one of `origins` as the shared span reader finds them, a URL elsewhere left out,
 * and a bare issue key and a `#id` as the shared reader finds them (`readTextReferences`), each
 * widened over the inline link that holds it, a picture's `!` included (`inlineLinks`, from the
 * one parser's syntax tree). A span
 * that is a link's address is read as that reader reads any span, not as the link's own address
 * as written: it ends at the link's `)`, so `[CORE-1](dispatch://CORE-1)s` names CORE-1, and drops
 * the punctuation a sentence leaves on it, so `[w](dispatch://CORE-1.)` names CORE-1 too, as the
 * server's `text.Extract` reads both. Where one starts before the cut and ends after it, the cut
 * moves back to its start: the link's `[` where a link wraps it. A code span the cut opens and
 * does not close moves it back to its opening backticks the same way, since the head would leave
 * them as text and read what the span holds - an address included - as prose; where a code span
 * stands is the one parser's answer for the whole text (`codeSpans`). The cut moves back
 * to a reference's start too where the head, with the ellipsis after it, does not read the
 * references of the text it holds as the text does: one it reads that the text does not write
 * (`CORE-12` of `CORE-12x4`, which is no
 * key), or one the text writes whole that the ellipsis joins (`dispatch://agent/s1` and `…` read
 * as the session `s1…`). A cut that moved drops the whitespace before it, save where the head
 * then ends after a reference: there it keeps the first whitespace character the text has after
 * that reference, so the ellipsis joins nothing and the walk stops - a line of short addresses
 * separated by spaces is cut after its last whole address and a space, not back past every one
 * of them. A cut never empties the head: where moving back would leave nothing before the
 * ellipsis - a text that opens with a reference, a link or a code span longer than the bound - the
 * cut by length stands, since a head of nothing tells a reader less than half a reference does,
 * and it closes what it leaves open (`closeCut`). Inside an inline link or picture around a
 * reference, the head is the one serializer's writing of that link's parsed tree, its words (a
 * picture's caption) shortened until it fits the bound, its target and title kept. Inside a code
 * span, the head is the one serializer's writing of that span's parsed tree, its content shortened
 * to fit the bound, so what the span holds reads as code; where no character of the content fits,
 * the head is the source's opening backticks alone. Where the rest of a link does not fit the
 * bound, or the closed link would not read as that link, the cut by length stands as it is. A
 * bare reference has nothing to close, so the cut
 * by length can leave half of one: an excerpt's head of an address whose slug runs past the bound
 * names an artifact of a shorter slug.
 *
 * It reads the text's first `limit` and `LONGEST_WHOLE_REFERENCE` characters for references, no
 * more, as the server does: a reference or a link that runs to the edge of that window, where the
 * text runs on past it, may run further, so it is none the cut keeps whole, and is cut by length.
 * A code span is the parser's reading of the whole text, so one that closes past that window
 * crosses every cut after its start.
 *
 * `text` is a whole text read from its start, as the server's cut reads it: a byte order mark it
 * starts with is dropped before its links, its code and its bare candidates are read
 * (`inlineLinks`, `codeSpans`, and `readTextReferences` with `TextExtent.wholeText`), as the
 * browser's reader drops it, so the cut keeps whole what that reader draws. Each text those read
 * here is a window of `text` from its start, so it is read as a whole text too. The head is still
 * a cut of `text`, the mark included, and a head of the mark alone is a head of nothing, which the
 * cut by length stands in for as it does at the start of a text without the mark.
 *
 * Every link and code span is the engine's answer, so the engine is loaded where a head is cut
 * (`useRefPicker`'s composer warms it at focus); until it has loaded, a head reads no link and
 * no span, and moves back over the references alone.
 */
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
  const windowed = text.slice(0, windowEnd);
  const floor = leadingMarkLength(text);
  const spans = codeSpans(text);
  return `${headOf(windowed, windowEnd < text.length, cut, floor, ellipsis, origins, spans)}${ellipsis}`;
}

/** Every code span of `text`, from the loaded engine's syntax tree, with each offset into `text`
 *  as given past the byte order mark a whole text may start with: none where no engine has loaded
 *  or the parser refuses the text. */
function codeSpans(text: string): CodeSpan[] {
  const engine = loadedEngine();
  const syntax = engine === undefined ? undefined : textSyntax(engine, text, { wholeText: true });
  if (syntax === undefined) return [];
  const { root, shift } = syntax;
  const spans: CodeSpan[] = [];
  walkSyntax(root, (node) => {
    const start = node.position?.start.offset;
    const end = node.position?.end.offset;
    const facts = node.data?.codeSpan;
    if (node.type === "inlineCode" && start !== undefined && end !== undefined && facts) {
      const shiftedStart = start + shift;
      const shiftedEnd = end + shift;
      spans.push({
        end: shiftedEnd,
        openerEnd: facts.openerEnd + shift,
        source: text.slice(shiftedStart, shiftedEnd),
        start: shiftedStart,
      });
    }
    return node.type !== "code" && node.type !== "inlineCode";
  });
  return spans;
}

/** The head of `windowed`, the text's first characters, cut at `cut` (`headRefs`), without its
 *  ellipsis: `windowed` up to where the walk back ends (`headEnd`), or, where that leaves nothing
 *  past `floor`, the cut by length with what it leaves open closed (`closeCut`). `floor` is where
 *  the head's text starts, past the byte order mark `text` may start with. `textSpans` are the
 *  code spans of the whole text. */
function headOf(
  windowed: string,
  truncated: boolean,
  cut: number,
  floor: number,
  ellipsis: string,
  origins: readonly string[],
  textSpans: readonly CodeSpan[]
): string {
  const written = referenceExtents(windowed, origins).filter(
    (reference) => !truncated || reference.end < windowed.length
  );
  const spans = textSpans.filter((span) => span.start < windowed.length);
  const end = headEnd(windowed, written, spans, cut, ellipsis, origins);
  return end > floor ? windowed.slice(0, end) : closeCut(windowed, written, spans, cut);
}

/** Where the head of `windowed` cut at `cut` ends (`headRefs`): `cut` moved back past every
 *  reference `written` and every code span of `spans` that crosses it, and every reference the
 *  head reads otherwise than the text does, less the whitespace before it but the one a reference
 *  ends at. Each move is back, so it ends; at 0 it leaves nothing. */
function headEnd(
  windowed: string,
  written: readonly Extent[],
  spans: readonly CodeSpan[],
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
    // A head that now ends after a reference the text follows with whitespace keeps the first of
    // it, so the ellipsis after the head joins nothing: without it the ellipsis would join that
    // reference and the walk step back past it, and on a line of short addresses back past every
    // one of them.
    if (at < back && written.some((reference) => reference.end === at)) at += 1;
  }
  return at;
}

/** The cut by length of `windowed` at `cut`, which a head falls back to where moving the cut back
 *  leaves nothing (`headRefs`), with what it leaves open closed so the head reads what it holds as
 *  the text does: the inline link or picture around a reference the cut is in (`closeLink`), or
 *  else the code span it is in (`closeSpan`). Where it is in neither, or in a link it cannot
 *  close and in no span, it is `windowed` up to `cut`. */
function closeCut(
  windowed: string,
  written: readonly Extent[],
  spans: readonly CodeSpan[],
  cut: number
): string {
  const link = closeLink(windowed, written, cut);
  if (link !== undefined) return link;
  const span = spans.find((one) => one.start < cut && cut < one.end);
  return span === undefined ? windowed.slice(0, cut) : closeSpan(windowed, span, cut);
}

/** The head of `windowed` cut at `cut` inside the inline link or picture around a reference
 *  `written` there, closed: `windowed` up to the link, then the link the one serializer writes for
 *  the longest start of its parsed words (a picture: of its caption) that fits within the
 *  characters of `windowed` up to `cut`, its target and title kept. Nothing where no such link
 *  holds the cut, where no word of it fits, or where the head would not read as that link. */
function closeLink(windowed: string, written: readonly Extent[], cut: number): string | undefined {
  const link = [...inlineLinks(windowed)]
    .sort((one, other) => linkStart(one) - linkStart(other))
    .find((one) => linkStart(one) < cut && cut < one.close);
  if (link === undefined) return undefined;
  const start = linkStart(link);
  if (!written.some((reference) => reference.start === start && reference.end === link.close)) {
    return undefined;
  }
  const closed = serializedHead(windowed, start, link.close, cut);
  if (closed === undefined) return undefined;
  const head = `${windowed.slice(0, start)}${closed}`;
  return inlineLinks(head).some((one) => linkStart(one) === start && one.close === head.length)
    ? head
    : undefined;
}

/** The head of `windowed` cut at `cut` inside `span`, closed: the code span the one serializer
 *  writes for the longest start of the span's content that fits within the characters of
 *  `windowed` up to `cut`. Where no character of the content fits, the head is the span's opening
 *  backticks alone (`CodeSpan.openerEnd`), so what the span holds reads nowhere: cut by length,
 *  even a `#q` of `#q12` would read as a live reference. */
function closeSpan(windowed: string, span: CodeSpan, cut: number): string {
  const written = serializedHead(span.source, 0, span.source.length, cut - span.start);
  return written === undefined
    ? windowed.slice(0, Math.min(cut, span.openerEnd))
    : `${windowed.slice(0, span.start)}${written}`;
}

/**
 * The one serializer's writing of the longest start of the inline content `source` writes from
 * `start` to `end` - a link, a picture or a code span - whose writing holds no more characters
 * than `source` does from `start` to `cut`: the content parsed, cut at a place between two
 * characters (a picture's caption cut as its text), and written, its marks and its target kept.
 * Undefined where nothing of it fits, or where no engine has loaded.
 */
function serializedHead(
  source: string,
  start: number,
  end: number,
  cut: number
): string | undefined {
  const engine = loadedEngine();
  const paragraph = engine?.read(source.slice(start, end))?.firstChild;
  if (engine === undefined || paragraph === null || paragraph === undefined) return undefined;
  if (!paragraph.isTextblock) return undefined;
  const room = Array.from(source.slice(start, cut)).length;
  const picture =
    paragraph.childCount === 1 && paragraph.firstChild?.type.name === "image"
      ? paragraph.firstChild
      : undefined;
  if (picture !== undefined) {
    const caption = Array.from(String(picture.attrs.alt ?? ""));
    for (let size = Math.min(caption.length - 1, room); size > 0; size -= 1) {
      const alt = caption.slice(0, size).join("");
      const shortened = paragraph.type.create(
        paragraph.attrs,
        picture.type.create({ ...picture.attrs, alt }, null, picture.marks),
        paragraph.marks
      );
      const written = writtenParagraph(engine, shortened);
      if (Array.from(written).length <= room) return written;
    }
    return undefined;
  }
  const linked = paragraph.firstChild?.marks.some((mark) => mark.type.name === "link") === true;
  // The paragraph's words are text the engine already read, not Markdown: they hold no link
  // destination.
  const references = linked
    ? readTextReferences(paragraph.textContent, { destinations: [] }).references
    : [];
  // A size counts UTF-16 units and the room characters, so no size past twice the room fits.
  for (let size = Math.min(paragraph.content.size - 1, 2 * room); size > 0; size -= 1) {
    const shortened = paragraph.cut(0, size);
    const text = shortened.textContent;
    const last = text.charCodeAt(text.length - 1);
    // A cut between the two halves of a character outside the Basic Multilingual Plane.
    if (last >= 0xd800 && last <= 0xdbff) continue;
    if (text.trimEnd() !== text) continue;
    const at = text.length;
    if (references.some((reference) => reference.start < at && at < reference.end)) continue;
    const written = writtenParagraph(engine, shortened);
    if (Array.from(written).length <= room) return written;
  }
  return undefined;
}

/** What the one serializer writes for a document of `paragraph` alone, less the line ending it
 *  ends with. */
function writtenParagraph(engine: MarkdownEngine, paragraph: ProseMirrorNode): string {
  return engine.serialize(engine.schema.topNodeType.create(null, paragraph)).replace(/\n+$/u, "");
}

/** Whether `extents` holds `reference`: a reference at the same place naming the same thing. */
function holds(extents: readonly Extent[], reference: Extent): boolean {
  return extents.some(
    (one) =>
      one.start === reference.start && one.end === reference.end && one.names === reference.names
  );
}

/** Where `link` starts as a reader sees it: at its `[`, or at the `!` of a picture. */
function linkStart(link: InlineLink): number {
  return link.picture ? link.open - 1 : link.open;
}

/** Every reference of `text` as a cut reads it (`headRefs`), none of them resolved against what
 *  Dispatch holds, since a cut that splits a reference changes what the text says whether or not
 *  its target exists: each span the shared span reader finds that is an address of Dispatch or of
 *  the dashboard at one of `origins`, read as that reader reads it - a link's address ended where
 *  the one parser read its destination to end (`inlineLinks`) and trimmed as any span is - and
 *  each bare key and `#id` the shared reader finds, each widened over the inline link that holds
 *  it and named as `Extent` says. The link that holds one is the first to open, as the server's
 *  link reader lists them. */
function referenceExtents(text: string, origins: readonly string[]): Extent[] {
  const links = [...inlineLinks(text)].sort((one, other) => linkStart(one) - linkStart(other));
  const destinations = links.map((link) => ({ end: link.addressEnd, start: link.addressStart }));
  const extents: Extent[] = [];
  const add = (start: number, end: number, names: string) => {
    const link = links.find((one) => linkStart(one) <= start && start < one.close);
    extents.push(
      link === undefined
        ? { end, names, start }
        : { end: link.close, names, start: linkStart(link) }
    );
  };
  for (const span of referenceSpans(text, "", destinations)) {
    const route = span.value === "" ? undefined : referenceRouteFromHref(span.value, origins);
    if (route !== undefined) {
      add(span.start, span.start + span.value.length, buildDispatchReference(route));
    }
  }
  for (const reference of readTextReferences(text, { destinations, origins }, { wholeText: true })
    .references) {
    if (reference.form === "key") {
      add(reference.start, reference.end, `dispatch://${reference.text}`);
    }
    if (reference.form === "question") add(reference.start, reference.end, reference.text);
  }
  return extents;
}
