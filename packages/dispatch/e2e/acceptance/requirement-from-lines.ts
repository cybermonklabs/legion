/** `bun requirement-from-lines.ts < BODY`: the From: line of each requirement of one document, as
 *  refs' requirementFromLine reads it (packages/envoy/internal/dispatch/refs/block_nodes.go), for
 *  issue-tree-graph.sh's census. BODY is the document's text read with its blocks (`GET
 *  /api/v1/artifacts/{id}/text?blocks=true`): its markdown and each block's type and byte range.
 *  It prints one JSON object, by requirement id, of `{text, from}`: `text` the requirement's own
 *  slice of the markdown, from its opening line, which the driver holds to start
 *  `:::requirement`, and `from` its From: line, null where it writes none.
 *
 *  The line is the product's: from the last `From:` in the requirement's range that no `_`,
 *  letter or digit stands before (Go's unicode.IsLetter and unicode.IsDigit: `\p{L}` and
 *  `\p{Nd}`) and that stands outside every code context of the whole markdown - a code span,
 *  which its paragraph ends, and a fenced or an indented code block, inside the containers that
 *  hold it - to the end of its line or of the range. The code contexts are the dashboard's
 *  codeRanges (web/src/features/refs/code-ranges.ts), the twin of text.CodeRanges that the
 *  shared DISPATCH_TEXT_REFERENCES fixture holds to the server's reader, so the driver and the
 *  product read one text one way. The ranges are bytes of the markdown, and the twin counts UTF-16
 *  units, so each range is turned into units before it is read. A body it cannot read exits 1. */
import { codeRanges, isInCode } from "../../web/src/features/refs/code-ranges";

interface TextRead {
  readonly markdown: string;
  readonly blocks: readonly {
    readonly id: string;
    readonly type: string;
    readonly from: number;
    readonly to: number;
  }[];
}

const label = "From:";
const wordBefore = /^[_\p{L}\p{Nd}]$/u;

const read = JSON.parse(await Bun.stdin.text()) as TextRead;
if (typeof read.markdown !== "string" || !Array.isArray(read.blocks)) {
  console.error("requirement-from-lines.ts: the body holds no markdown and blocks");
  process.exit(1);
}
const markdown = read.markdown;
const bytes = Buffer.from(markdown, "utf8");
const code = codeRanges(markdown);

/** The UTF-16 index of the byte offset `offset` of the markdown, a character's first byte. */
function unitAt(offset: number): number {
  return bytes.subarray(0, offset).toString("utf8").length;
}

/** requirementFromLine over the markdown's units [from, to): the From: line, or null. */
function fromLine(from: number, to: number): string | null {
  for (let at = to; ; ) {
    const found = markdown.slice(from, at).lastIndexOf(label);
    if (found < 0) return null;
    const start = from + found;
    at = start;
    const before = Array.from(markdown.slice(from, start)).at(-1) ?? "";
    if (isInCode(code, start) || wordBefore.test(before)) continue;
    const line = markdown.indexOf("\n", start);
    return markdown.slice(start, line >= 0 && line < to ? line : to);
  }
}

const lines: Record<string, { text: string; from: string | null }> = {};
for (const block of read.blocks) {
  if (block.type !== "requirement") continue;
  const from = unitAt(block.from);
  const to = unitAt(block.to);
  lines[block.id] = { text: markdown.slice(from, to), from: fromLine(from, to) };
}
console.log(JSON.stringify(lines));
