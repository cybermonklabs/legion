import { goTrimSpace } from "@legion/contracts/go-blank";

import type { DecisionEntry, DisplayTree } from "../../api/types";
import { leadingMarkLength, type TextExtent } from "../refs/code-ranges";
import { EMPTY_READING, storedTextChoice } from "../refs/display-reading";
import { readTextReferences } from "../refs/text-references";
import { ownWords } from "./decision-words";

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

/** A decision's own content as the reading module chooses between its reading and its markdown
 *  (`features/refs/display-reading.ts`'s `storedTextChoice`): the top-level blocks of the
 *  server's reading of it (`ownTree`) where the answer carried one whose `content` is an array,
 *  its own markdown (`ownWords`) where the text is read from its Markdown, and no blocks for an
 *  empty text. */
function ownContent(
  tree: DisplayTree | undefined,
  text: string
): { readonly blocks: readonly DisplayTree[] } | { readonly markdown: string } {
  const choice = storedTextChoice(text, tree);
  if ("markdown" in choice) return { markdown: ownWords(choice.markdown) };
  if ("none" in choice || choice.tree === EMPTY_READING) return { blocks: [] };
  return { blocks: ownTree(choice.tree)?.content as DisplayTree[] };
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

/** Characters or block openers that draw more than plain text in markdown: a list, quote,
 *  thematic break, link, image, code span, emphasis, strikethrough, HTML, or escape. A list
 *  marker opens a list only before a space or a tab, as Markdown reads one, never before U+00A0,
 *  U+FEFF or another character JavaScript's `\s` also holds. */
const PLAIN_TITLE_MARKDOWN = /^(?![-*+>][ \t]|\d+[.)][ \t]|-{3,}$)[^\n`*_~[\]<>\\]+$/;
/** A bare address that GFM turns into a link when the browser parses markdown. */
const AUTOLINK_ADDRESS = /https?:\/\/|mailto:|www\./i;

/** Whether a markdown block holds only plain text that a card's title shows in full. Used only
 *  where a decision's text is read from its Markdown (`ownContent`), so a formatted or
 *  reference-bearing first line stays in the body there too. */
function isPlainTitleMarkdown(markdown: string): boolean {
  if (markdown === "" || markdown.startsWith(UNSURE_PREFIX)) return false;
  if (!PLAIN_TITLE_MARKDOWN.test(markdown) || AUTOLINK_ADDRESS.test(markdown)) return false;
  return holdsNoReference(markdown);
}

/** Whether `text` holds no reference that a body links (`readTextReferences`). */
function holdsNoReference(text: string): boolean {
  return readTextReferences(text).references.length === 0;
}

/** A blank line between two blocks of a decision's markdown, as the server's Markdown parser
 *  reads one: a line of nothing but spaces and tabs, with the carriage return of a CR LF ending.
 *  JavaScript's `\s` is not that set: it also holds U+FEFF, U+00A0 and the other Unicode spaces,
 *  and a line of only those is a line of the paragraph around it, so splitting there would cut
 *  one paragraph the server reads into two blocks. */
const BLANK_LINE = /\n[ \t\r]*\n/;

/** The blocks of a decision's markdown as the server's Markdown parser divides them, for an
 *  answer that carried no reading of it. A whole stored text (`extent.wholeText`) is read past
 *  the one byte order mark it may start with (`leadingMarkLength`), as the server reads it; the
 *  rest is split at its blank lines (`BLANK_LINE`), each block is trimmed as Go's
 *  `strings.TrimSpace` trims it (`goTrimSpace`), and an empty block is left out. So every block
 *  is a piece of the text: a U+FEFF a block starts with is its first character, never a byte
 *  order mark, and a read of the block as a piece judges it as the server judges that character
 *  in its place. `trim` would cut every leading U+FEFF, so a block would lose that character. A
 *  view that hands a block to the browser's Markdown parse spells it first (`pieceMarkdown`). */
function markdownPieces(markdown: string, { wholeText = false }: TextExtent): string[] {
  return markdown
    .slice(wholeText ? leadingMarkLength(markdown) : 0)
    .split(BLANK_LINE)
    .map((block) => goTrimSpace(block))
    .filter((block) => block !== "");
}

/** `piece`, a text cut from inside a whole text, spelled so that a reader of a whole text reads
 *  it as the piece, as the server's `pmdoc.PieceMarkdown` spells one: where it starts with U+FEFF,
 *  with one line feed before it. The browser's Markdown parse reads every text it is handed as a
 *  whole text and drops a U+FEFF at its first byte as a byte order mark, so a piece handed to it
 *  as it stands would lose a character the server reads as content: `\uFEFF# Why` would draw a
 *  heading where the server reads a paragraph, and a key right after the character would be
 *  drawn bare and linked where another block cites it. Behind the line feed the character stands
 *  at no text's first byte, so the parse keeps it, the piece's first line still starts with it,
 *  and the blank line before it draws nothing. A read of the spelling's references, as a whole
 *  text or a piece, finds what a read of the piece as a piece finds. */
export function pieceMarkdown(piece: string): string {
  return leadingMarkLength(piece) === 0 ? piece : `\n${piece}`;
}

/** The top-level blocks of a decision's text that a view draws below the card's heading (R21):
 *  the Decisions tab, the margin and the Dashboard each draw these, so a decision's name is drawn
 *  once, in the card's own heading. A heading is left out: the decision's own, which the card
 *  draws above its text, or one written inside it. Where the card is named by the decision's own
 *  words (`name`, undefined for an ask's question), the block that names it is left out too, if
 *  the plain heading shows all of that block. In the server's reading of the text, its top-level
 *  blocks (`text` as nodes), that is the naming block (`nameBlock`) where `isPlainTitleBlock`
 *  holds, as a converted section's plain first paragraph is. Where the text is read from its
 *  Markdown (`storedTextChoice`, for an answer that carried no reading), `text` is the
 *  markdown, with the extent the decision's text has (`extent`): it is divided into blocks by
 *  `markdownPieces`, which drops a whole text's one leading byte order mark before it splits, so
 *  every block is a piece of the text and a view reads each as a piece. A block that opens with
 *  `#` is a heading, and the first block names the decision where it equals `name` and holds
 *  plain text alone (`isPlainTitleMarkdown`), since the name there is the first line of the
 *  markdown (`decisionName`). A multi-line paragraph, a directive fence, or a block with a link,
 *  mark, image or reference stays in the body. */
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
    const blocks = markdownPieces(text, extent);
    const named = name !== undefined && blocks[0] === name && isPlainTitleMarkdown(name);
    return blocks.filter((block, index) => !block.startsWith("#") && !(named && index === 0));
  }
  const naming = name === undefined ? undefined : nameBlock(text);
  const hidden = naming !== undefined && isPlainTitleBlock(naming) ? naming : undefined;
  return text.filter((node) => node.type !== "heading" && node !== hidden);
}

/** A decision's name as the server's read of a decision names it (`decisionread`'s Heading): the
 *  words of the first block of its own content that holds any (`nameBlock`), so a heading is
 *  named by its words and never by the `#` that marks it one. Read from the tree the server read
 *  the text into; for an answer that carried no reading, from the first line of its own markdown
 *  that holds anything but a directive's fence, its heading marker taken off with the spaces and
 *  tabs after it, the only characters Markdown reads as the marker's: a U+FEFF or U+00A0 after
 *  it stays a character of the name. The name is trimmed as Go trims it (`goTrimSpace`), as
 *  `markdownPieces` trims the block the first line must equal to name the decision: a heading
 *  reads the name's references, and a leading U+FEFF stays for that read to judge.
 *  An ask is named by its question instead (`decisionHeading`), so the words named here are a
 *  decision block's own content, a piece of its document, of which no byte order mark is dropped. */
export function decisionName(tree: DisplayTree | undefined, text: string): string {
  const own = ownContent(tree, text);
  if ("blocks" in own) {
    const block = nameBlock(own.blocks);
    return block === undefined ? "" : goTrimSpace(wordsOf(block));
  }
  const line = own.markdown
    .split("\n")
    .map((written) => goTrimSpace(written))
    .find((written) => written !== "" && !written.startsWith(":::"));
  return line === undefined ? "" : line.replace(/^#+[ \t]*/, "");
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
 *  reading that is one, or, for an answer that carried no reading, a block of their markdown that
 *  starts with the word, over the blocks `blocksBelowHeading` gives the views (`markdownPieces`,
 *  with the extent the words have, `extent`), so this agrees with the block the Decisions tab
 *  marks unsure. */
export function holdsUnsureParagraph(
  tree: DisplayTree | undefined,
  text: string,
  extent: TextExtent
): boolean {
  const own = ownContent(tree, text);
  return "blocks" in own
    ? own.blocks.some(isUnsureBlock)
    : markdownPieces(own.markdown, extent).some((block) => block.startsWith(UNSURE_PREFIX));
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
