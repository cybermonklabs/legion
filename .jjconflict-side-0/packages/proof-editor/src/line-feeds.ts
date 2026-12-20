/**
 * A document's text with its line endings as the server's write path reads them: pmdoc's
 * `LineFeeds` (packages/envoy/internal/dispatch/pmdoc/parse.go) writes each CRLF and each lone CR
 * as an LF before its parser reads a line. remark parses the text as given, so a tree's offsets
 * count into it; `at` converts such an offset into `text`, without changing or copying the tree.
 */

export interface LineFeedText {
  /** The source with each CRLF and each lone CR written as an LF. */
  readonly text: string;
  /** The offset in `text` of the source offset `offset`. */
  at(offset: number): number;
}

const identity = (offset: number): number => offset;

/** How many of the ascending `offsets` are less than `offset`. */
function countBelow(offsets: readonly number[], offset: number): number {
  let low = 0;
  let high = offsets.length;
  while (low < high) {
    const middle = (low + high) >>> 1;
    if (offsets[middle] < offset) low = middle + 1;
    else high = middle;
  }
  return low;
}

/** The LF view of `source`. A source without a CR is its own view, with no copy and no table. */
export function lineFeedText(source: string): LineFeedText {
  if (!source.includes("\r")) return { text: source, at: identity };
  // A CRLF keeps its CR, written as an LF, and drops its LF; a lone CR becomes an LF in place.
  // So an offset moves back by the CRLFs whose LF lies before it, and an offset at the dropped LF
  // itself lands just past the LF that ends its line: the next line's start. That is where the
  // task-list extension (mdast-util-gfm-task-list-item) leaves a task paragraph's start when a
  // CRLF follows the checkbox: it advances the start one source character, past the CR of the
  // CRLF, which leaves the raw offset on the LF.
  const dropped: number[] = [];
  for (let cr = source.indexOf("\r\n"); cr !== -1; cr = source.indexOf("\r\n", cr + 2)) {
    dropped.push(cr + 1);
  }
  return {
    text: source.replace(/\r\n?/g, "\n"),
    at: dropped.length === 0 ? identity : (offset) => offset - countBelow(dropped, offset),
  };
}

/**
 * The one-based number of the line of `text` that holds `offset`: one more than the LFs before
 * it. It scans `text` up to `offset`, so a caller counts only for a line it reports. The count
 * comes from the offset because a tree's line number can be stale there: the task-list extension
 * moves a task paragraph's start offset across a line ending without changing its line.
 */
export function lineNumber(text: string, offset: number): number {
  let line = 1;
  for (let index = 0; index < offset; index++) {
    if (text[index] === "\n") line++;
  }
  return line;
}
