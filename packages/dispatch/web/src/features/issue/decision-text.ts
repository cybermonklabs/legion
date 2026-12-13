import { goTrimSpace } from "@legion/contracts/go-blank";

import type { DecisionEntry, DisplayTree } from "../../api/types";
import { storedReading } from "../decision-card/stored-reading";
import { loadedEngine } from "../refs/engine-state";
import type { MarkdownEngine } from "../refs/markdown-engine";
import { leadingMarkLength, pieceMarkdown, type TextExtent, textSyntax } from "../refs/syntax-tree";
import { readTextReferences } from "../refs/text-references";

/** The words a node holds, its children's included: what `pmdoc.FindQuote` matches a quote
 *  against, since a quote names the document's text and never its markdown. The server writes
 *  one space wherever two text runs are not adjacent in the document's own positions
 *  (`pmdoc.buildFlattenedText`), which is wherever anything was entered, left or passed between
 *  them: the break inside a wrapped line, or the end of one list item and the start of the
 *  next. Two runs are adjacent only as consecutive children of one parent, so everything else
 *  this walk crosses opens the space the server wrote. */
export function wordsOf(node: DisplayTree): string {
  let words = "";
  let apart = false;
  const read = (current: DisplayTree): void => {
    if (typeof current.text === "string") {
      // A tree's words joined to match a quote against, drawn nowhere.
      words += apart && words !== "" ? ` ${current.text}` : current.text;
      apart = false;
      return;
    }
    // The node's own open position, and its close once its children are read; a leaf that is no
    // text, a hard break among them, takes the one position it is.
    apart = true;
    const content = current.content;
    if (Array.isArray(content)) {
      for (const child of content as DisplayTree[]) {
        read(child);
      }
      apart = true;
    }
  };
  read(node);
  return words;
}

/** The one `decision` block a decision's reading is, at its top level, as the decisions read
 *  answers a decision's text; undefined for a reading that is no such block, such as the blocks
 *  of a section. */
export function decisionBlockOf(tree: DisplayTree | undefined): DisplayTree | undefined {
  const content = tree?.content;
  if (!Array.isArray(content) || content.length !== 1) return undefined;
  const only = (content as DisplayTree[])[0];
  return only?.type === "decision" && Array.isArray(only.content) ? only : undefined;
}

/** The tree of a decision's own content: the content of the one `decision` block its text reads
 *  as (`decisionBlockOf`), at the top level, where a section's blocks stood. */
export function ownTree(tree: DisplayTree | undefined): DisplayTree | undefined {
  const block = decisionBlockOf(tree);
  return tree === undefined || block === undefined ? tree : { ...tree, content: block.content };
}

/** The block of a decision's own content that names it: the first that holds any words. */
function nameBlock(content: readonly DisplayTree[]): DisplayTree | undefined {
  return content.find((node) => wordsOf(node).trim() !== "");
}

/** Whether a card's plain title shows all of `node`. Only a plain paragraph qualifies: unmarked
 *  text runs alone, no `Unsure:` doubt, and no reference a body links (`readTextReferences`).
 *  Any other block - a list, code block, quote, or paragraph with a link, code, mark, image,
 *  or hard break - stays in the body. */
function isPlainTitleBlock(node: DisplayTree): boolean {
  if (node.type !== "paragraph") return false;
  if (Array.isArray(node.marks) && node.marks.length > 0) return false;
  if (!Array.isArray(node.content) || node.content.length === 0) return false;
  if (isUnsureBlock(node)) return false;
  for (const child of node.content as DisplayTree[]) {
    if (child.type !== "text" || typeof child.text !== "string") return false;
    if (Array.isArray(child.marks) && child.marks.length > 0) return false;
  }
  // Every child is a text run, so the node's words are its runs joined.
  return holdsNoReference(wordsOf(node));
}

/** Whether the markdown block `markdown`, a piece of the decision's text, names the decision
 *  `name` and holds only plain text that a card's title shows in full, as the one parser
 *  (`engine`) reads the piece (`pieceMarkdown`): one paragraph that is a plain title block
 *  (`isPlainTitleBlock`) whose words, trimmed as Go trims them (`goTrimSpace`), are `name`, as
 *  the server's reading of the same text hides it. Used only in the fallback with no server
 *  reading, so a formatted or reference-bearing first block stays in the body there too. */
function namesDecision(engine: MarkdownEngine, markdown: string, name: string): boolean {
  const reading = engine.read(pieceMarkdown(markdown))?.toJSON() as DisplayTree | undefined;
  const blocks = reading?.content;
  if (!Array.isArray(blocks) || blocks.length !== 1) return false;
  const block = (blocks as DisplayTree[])[0];
  return block !== undefined && isPlainTitleBlock(block) && goTrimSpace(wordsOf(block)) === name;
}

/** Whether `text` holds no reference that a body links (`readTextReferences`). */
function holdsNoReference(text: string): boolean {
  return readTextReferences(text).references.length === 0;
}

/** The top-level blocks of a decision's text that a view draws below the card's heading (R21):
 *  the Decisions tab, the margin and the Dashboard each draw these, so a decision's name is drawn
 *  once, in the card's own heading. A heading is left out: the decision's own, which the card
 *  draws above its text, or one written inside it. Where the card is named by the decision's own
 *  words (`name`, undefined for an ask's question), the block that names it is left out too, if
 *  the plain heading shows all of that block. In the server's reading of the text, its top-level
 *  blocks (`text` as nodes), that is the naming block (`nameBlock`) where `isPlainTitleBlock`
 *  holds, as a converted section's plain first paragraph is. Where the answer carried no reading,
 *  `text` is the markdown, with the extent the decision's text has (`extent`), and its blocks are
 *  the top-level blocks the one parser reads (`textSyntax`), each its own lines trimmed as Go's
 *  `strings.TrimSpace` trims them (`goTrimSpace`): a whole text is read past the one byte order
 *  mark it may start with, so every block is a piece of the text, whose leading U+FEFF is its
 *  first character, and a view reads each as a piece. A heading is left out, and the first block
 *  is left out where its reading is a plain title block whose words are `name` (`namesDecision`),
 *  as the server's reading hides it. A directive fence, or a block with a link, mark, image or
 *  reference stays in the body. Until the engine has loaded the markdown is one block, and its
 *  callers draw again once it loads. */
export function blocksBelowHeading(
  text: string,
  name: string | undefined,
  extent: TextExtent
): string[];
export function blocksBelowHeading(
  text: readonly DisplayTree[],
  name: string | undefined
): DisplayTree[];
export function blocksBelowHeading(
  text: string | readonly DisplayTree[],
  name: string | undefined,
  extent: TextExtent = {}
): string[] | DisplayTree[] {
  if (typeof text === "string") {
    const engine = loadedEngine();
    const syntax = engine === undefined ? undefined : textSyntax(engine, text, extent);
    if (engine === undefined || syntax === undefined) {
      const whole = goTrimSpace(
        text.slice(extent.wholeText === true ? leadingMarkLength(text) : 0)
      );
      return whole === "" ? [] : [whole];
    }
    const blocks = (syntax.root.children ?? []).flatMap((node) => {
      const start = node.position?.start.offset;
      const end = node.position?.end.offset;
      if (start === undefined || end === undefined) return [];
      return [
        { heading: node.type === "heading", source: goTrimSpace(syntax.source.slice(start, end)) },
      ];
    });
    const first = blocks[0];
    const named =
      name !== undefined &&
      first !== undefined &&
      !first.heading &&
      namesDecision(engine, first.source, name);
    return blocks
      .filter((block, index) => !block.heading && !(named && index === 0))
      .map((block) => block.source);
  }
  const naming = name === undefined ? undefined : nameBlock(text);
  const hidden = naming !== undefined && isPlainTitleBlock(naming) ? naming : undefined;
  return text.filter((node) => node.type !== "heading" && node !== hidden);
}

/** A decision's reading: the tree the server read its text into, or, for an answer that carried
 *  none, the one engine's reading of its text (`storedReading`) with the text's extent: a whole
 *  text as it stands, past the byte order mark it may start with, and a piece spelled as one
 *  (`pieceMarkdown`), which keeps a U+FEFF it starts with as its first character. It reads as the
 *  text's own characters until the engine has loaded. */
function readingOf(
  tree: DisplayTree | undefined,
  text: string,
  { wholeText = false }: TextExtent
): DisplayTree {
  return tree ?? storedReading(wholeText ? text : pieceMarkdown(text));
}

/** A decision's name as the server's read of a decision names it (`decisionread`'s Heading): the
 *  words of the first block of its own content that holds any (`nameBlock`), so a heading is
 *  named by its words and never by the `#` that marks it one, trimmed as Go trims them
 *  (`goTrimSpace`), so a leading U+FEFF stays for a read of the name's references to judge. Read
 *  from the tree the server read the text into, or for an answer that carried no reading, from
 *  the one engine's (`readingOf`). An ask is named by its question instead (`decisionHeading`), so
 *  the words named here are a decision block's own content, a piece of its document, of which no
 *  byte order mark is dropped. */
export function decisionName(tree: DisplayTree | undefined, text: string): string {
  const content = ownTree(readingOf(tree, text, {}))?.content;
  if (!Array.isArray(content)) return "";
  const block = nameBlock(content as DisplayTree[]);
  return block === undefined ? "" : goTrimSpace(wordsOf(block));
}

/** The word that opens a paragraph a decision's words give as its doubt, which a view draws
 *  with the unsure accent. */
export const UNSURE_PREFIX = "Unsure:";

/** Whether a block is the decision's doubt: a paragraph whose markdown starts `Unsure:` and
 *  nothing else. In the reading of such a paragraph the word stands in a first child that is
 *  plain text, since a mark over it - strong, a code span, a link - would have written its own
 *  characters first. */
export function isUnsureBlock(node: DisplayTree): boolean {
  if (node.type !== "paragraph" || !Array.isArray(node.content)) {
    return false;
  }
  const first = (node.content as DisplayTree[])[0];
  const marks = first?.marks;
  return (
    typeof first?.text === "string" &&
    (!Array.isArray(marks) || marks.length === 0) &&
    first.text.startsWith(UNSURE_PREFIX)
  );
}

/** Whether a decision's own words hold their `Unsure:` paragraph: a top-level block of their
 *  reading that is one, the server's reading or for an answer that carried none the one engine's
 *  with the extent the words have (`readingOf`), so this agrees with the block the Decisions tab
 *  marks unsure. */
export function holdsUnsureParagraph(
  tree: DisplayTree | undefined,
  text: string,
  extent: TextExtent
): boolean {
  const content = ownTree(readingOf(tree, text, extent))?.content;
  return Array.isArray(content) && (content as DisplayTree[]).some(isUnsureBlock);
}

/** The words of the `Unsure:` paragraph a decision's node holds as values: converting a
 *  decisions document moves that paragraph into `uncertainty="high"` and the rest of it into
 *  `uncertainty_reason`. Undefined for a decision whose uncertainty is not high. A view draws
 *  them only where the decision's words hold no such paragraph (`holdsUnsureParagraph`), so a
 *  doubt is never drawn twice. */
export function unsureWords(
  decision: Pick<DecisionEntry, "uncertainty" | "uncertainty_reason">
): string | undefined {
  if (decision.uncertainty !== "high") return undefined;
  const reason = decision.uncertainty_reason?.trim() ?? "";
  return reason === "" ? UNSURE_PREFIX : `${UNSURE_PREFIX} ${reason}`;
}

/** A paragraph of plain words as a reading holds one: the words as one text run, so nothing in
 *  them is parsed, since a node's value is no markdown. */
export function plainParagraph(words: string): DisplayTree {
  return { content: [{ text: words, type: "text" }], type: "paragraph" };
}
