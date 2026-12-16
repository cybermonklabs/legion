import type { SourceEdit } from "./textarea-list-edits";
import { type CodeSpan, codePlace, codeSpanAt } from "./textarea-list-inline";
import type { Inline } from "./textarea-list-reading";

/** How the newline key rewrites a code span that the split cuts or moves to the start of the new
 *  item's words, so that GFM reads the same code there as the Proof editor holds. */

/** The fence a code span whose code, as written between its delimiters, is `code` takes where it
 *  opens a new item's words with a fence of three or more backticks and closes on a later line,
 *  where CommonMark reads that fence and the rest of its line as the opening of fenced code: the
 *  shorter of one and two backticks that no run of backticks in the code is as long as, so GFM
 *  reads the same span with the same code, and no fence opens there. It is the editor's own
 *  fence, one backtick longer than the code's longest run (`inlineCodeFence` in
 *  `packages/envoy/internal/dispatch/pmdoc/render_inline.go`), wherever that one is no longer
 *  than two. Undefined where the code holds runs of both one and two backticks, which no shorter
 *  fence passes over. */
function shortCodeFence(code: string): string | undefined {
  const runs = new Set(code.match(/`+/g)?.map((run) => run.length));
  return ["`", "``"].find((fence) => !runs.has(fence.length));
}

/** The edit that writes the code of the code span `span` from `from` on, the span's start or a
 *  place in its code, as GFM reads it (`codePlace`), on the line where that place stands, with the
 *  closing delimiter, the span's own fence: each line ending in it becomes the one space GFM reads
 *  it as, and each column of a later line past its containers' stays, so GFM reads the same code,
 *  which is the editor's, whatever content column the line's item then takes. A space goes at each
 *  end of the code where CommonMark strips one from each end of the span's own. */
export function codeOnOneLine(text: string, span: CodeSpan, from: number): SourceEdit {
  const { end, run, start } = span;
  const fence = text.slice(start, start + run);
  const { at, line, lines, pad } = codePlace(text, span, from);
  const code = [(lines[line] ?? "").slice(at), ...lines.slice(line + 1)].join(" ");
  const lead = from === start ? pad : "";
  return { end, start: Math.max(from, start + run), text: `${lead}${code}${pad}${fence}` };
}

/** The code spans among the words `nodes`, or inside their marks, that open at or after `from` in
 *  `text` and go on past the line they open on. */
export function codeSpansPastLine(
  text: string,
  nodes: readonly Inline[],
  from: number
): CodeSpan[] {
  const spans: CodeSpan[] = [];
  for (const node of nodes) {
    const at = node.position?.start.offset;
    if (node.type === "inlineCode") {
      const span = at === undefined || at < from ? undefined : codeSpanAt(text, [node], at);
      if (span !== undefined && text.slice(span.start, span.end).includes("\n")) spans.push(span);
    } else if ("children" in node) {
      spans.push(...codeSpansPastLine(text, node.children, from));
    }
  }
  return spans;
}

/** How the newline key writes the code span `span`, whose fence of three or more backticks would
 *  open fenced code at the start of the new item's words, as where the span closes on a later
 *  line, from `from` on: the span's start, where it opens those words, or a place in its code, on
 *  any of its lines, where the key splits it and it opens again there with `fence`. Where a
 *  shorter fence fits (`shortCodeFence`), both delimiters take it, the opening one in the source
 *  only where the span starts at `from`. Where none does, the span keeps its fence, and its code
 *  from `from` on goes on the new item's first line with the closing delimiter
 *  (`codeOnOneLine`): that line holds the closing fence, and a fence whose line holds another
 *  backtick opens no fenced code. `edits` are the edits of the source from `from` on, in order. */
export function newItemCodeSpan(
  text: string,
  span: CodeSpan,
  from: number
): { readonly fence: string; readonly edits: readonly SourceEdit[] } {
  const { end, run, start } = span;
  const closer = end - run;
  const short = shortCodeFence(text.slice(Math.max(from, start + run), closer));
  if (short !== undefined) {
    const closing = { end, start: closer, text: short };
    const edits = from === start ? [{ end: start + run, start, text: short }, closing] : [closing];
    return { edits, fence: short };
  }
  return { edits: [codeOnOneLine(text, span, from)], fence: text.slice(start, start + run) };
}
