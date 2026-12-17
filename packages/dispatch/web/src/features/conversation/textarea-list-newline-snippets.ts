import {
  type ContainerPrefix,
  containerPrefix,
  micromarkBlocks,
} from "./textarea-list-box-reading";
import { lineColumn } from "./textarea-list-marker";
import { type Block, lineEndAt, lineStart, markdownBlocks } from "./textarea-list-reading";
import { holdsBlocks, inParagraph } from "./textarea-list-tree";

/**
 * Reads of snippets of a form's lines, all in one document, that the check of the newline key's
 * changes (`changesNeeded`) judges its changes in, each snippet after a comment that closes the
 * one before.
 */

/** The comment that parts the snippets of one read of them all: after a blank line at a line's
 *  start it closes every list and quote and opens nothing. */
export const BLOCK_BREAK = "\n\n<!--x-->\n\n";

/** The kinds of `blocks` in document order, through each block that holds blocks
 *  (`holdsBlocks`). */
export function blockKinds(blocks: readonly Block[]): string {
  return blocks
    .map((block) =>
      holdsBlocks(block) ? `${block.type}(${blockKinds(block.children)})` : block.type
    )
    .join(" ");
}

/** A line past its containers (`containerPrefix`): where its words start, the columns of blanks
 *  before them past the containers, written as spaces in `words` with the rest of the line. */
interface PlainLine {
  readonly first: number;
  readonly indent: number;
  readonly prefix: ContainerPrefix;
  readonly words: string;
}

/** A group of backslashes a form puts in (`EscapeGroup`), as far as `groupsOpeningBlocks` reads
 *  it. */
interface Slashes {
  readonly slashes: readonly number[];
  readonly whole: boolean;
  readonly atLineStart: boolean;
}

/** The groups of `escaped`, backslashes `written` holds in the paragraph at `at`, that
 *  `changesNeeded` finds needed wherever their line opens other blocks without them, that one GFM
 *  read of a snippet of each group's line confirms does: a whole run's one backslash, whose line,
 *  a later line of that paragraph, cuts its words where it opens a block, and part of a run at a
 *  line's start, whose line opening a block is all that makes it needed. A line's blocks follow
 *  from the lines above it and the one below it alone, so a snippet holds the line without its
 *  containers under the line above it, a line of the same paragraph, and over the line below it
 *  in the same containers, once as written and once without the group's backslashes. A line whose
 *  containers are not those of the paragraph's first line, which may be lazy, is left to
 *  `changesNeeded`'s own reads, and so is every group where fewer than two can be judged so. */
export function groupsOpeningBlocks<Group extends Slashes>(
  written: string,
  at: number,
  escaped: readonly Group[]
): ReadonlySet<Group> {
  const judged = escaped.filter(
    ({ atLineStart, slashes, whole }) => (whole && slashes.length === 1) || (atLineStart && !whole)
  );
  if (judged.length < 2) return new Set();
  const read = micromarkBlocks(written);
  const bare = (start: number): PlainLine | undefined => {
    const prefix = containerPrefix(written, start);
    if (prefix === undefined) return undefined;
    const line = written.slice(start, lineEndAt(written, start));
    const past = prefix.end - start;
    const first = start + past + (line.slice(past).length - line.slice(past).trimStart().length);
    const indent = Math.max(0, lineColumn(written, first) - prefix.column);
    return { first, indent, prefix, words: `${" ".repeat(indent)}${line.slice(first - start)}` };
  };
  const opening = bare(lineStart(written, at));
  if (opening === undefined) return new Set();
  const contained = (line: PlainLine | undefined): line is PlainLine =>
    line !== undefined &&
    line.prefix.column === opening.prefix.column &&
    line.prefix.quotes === opening.prefix.quotes;
  let source = "";
  const snippets: { readonly group: Group; readonly kept: number; readonly bare: number }[] = [];
  for (const group of judged) {
    const start = lineStart(written, group.slashes[0]);
    const own = bare(start);
    if (!contained(own) || start === lineStart(written, at)) continue;
    const upper = bare(lineStart(written, start - 1));
    if (!contained(upper) || !inParagraph(read, upper.first)) continue;
    const below = written.indexOf("\n", start) + 1;
    const lower = below === 0 || below >= written.length ? undefined : bare(below);
    const tail = contained(lower) ? `\n${lower.words}` : "";
    const columns = group.slashes.map((slash) => own.indent + slash - own.first);
    const without = columns
      .slice()
      .reverse()
      .reduce((words, column) => `${words.slice(0, column)}${words.slice(column + 1)}`, own.words);
    const [kept, bared] = [own.words, without].map((words) => {
      const from = source.length;
      source += `${upper.words}\n${words}${tail}${BLOCK_BREAK}`;
      return from;
    });
    snippets.push({ bare: bared, group, kept });
  }
  if (snippets.length < 2) return new Set();
  const blocks = markdownBlocks(source);
  const within = (from: number) => {
    const to = source.indexOf(BLOCK_BREAK, from);
    return blocks.filter(
      (block) =>
        (block.position?.start.offset ?? -1) >= from && (block.position?.end.offset ?? -1) <= to
    );
  };
  return new Set(
    snippets
      .filter(({ bare: bared, kept }) => blockKinds(within(bared)) !== blockKinds(within(kept)))
      .map(({ group }) => group)
  );
}
