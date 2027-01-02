import type { DisplayTree } from "@legion/contracts";
import { goTrimSpace } from "@legion/contracts/go-blank";
import type { DecisionEntry } from "../../api/node-list";
import { leadingMarkLength, type TextExtent } from "../refs/code-ranges";
import { readTextReferences } from "../refs/text-references";
import { ownWords } from "./decision-words";

export function wordsOf(node: DisplayTree): string {
  let words = "";
  let apart = false;
  const read = (current: DisplayTree): void => {
    if (typeof current.text === "string") {
      words += apart && words !== "" ? ` ${current.text}` : current.text;
      apart = false;
      return;
    }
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

export function decisionBlockOf(tree: DisplayTree | undefined): DisplayTree | undefined {
  const content = tree?.content;
  if (!Array.isArray(content) || content.length !== 1) return undefined;
  const only = (content as DisplayTree[])[0];
  return only?.type === "decision" && Array.isArray(only.content) ? only : undefined;
}

export function ownTree(tree: DisplayTree | undefined): DisplayTree | undefined {
  const block = decisionBlockOf(tree);
  return tree === undefined || block === undefined ? tree : { ...tree, content: block.content };
}

function nameBlock(content: readonly DisplayTree[]): DisplayTree | undefined {
  return content.find((node) => wordsOf(node).trim() !== "");
}

function isPlainTitleBlock(node: DisplayTree): boolean {
  if (node.type !== "paragraph") return false;
  if (Array.isArray(node.marks) && node.marks.length > 0) return false;
  if (!Array.isArray(node.content) || node.content.length === 0) return false;
  if (isUnsureBlock(node)) return false;
  for (const child of node.content as DisplayTree[]) {
    if (child.type !== "text" || typeof child.text !== "string") return false;
    if (Array.isArray(child.marks) && child.marks.length > 0) return false;
  }
  return holdsNoReference(wordsOf(node));
}

const PLAIN_TITLE_MARKDOWN = /^(?![-*+>][ \t]|\d+[.)][ \t]|-{3,}$)[^\n`*_~[\]<>\\]+$/;
const AUTOLINK_ADDRESS = /https?:\/\/|mailto:|www\./i;

function isPlainTitleMarkdown(markdown: string): boolean {
  if (markdown === "" || markdown.startsWith(UNSURE_PREFIX)) return false;
  if (!PLAIN_TITLE_MARKDOWN.test(markdown) || AUTOLINK_ADDRESS.test(markdown)) return false;
  return holdsNoReference(markdown);
}

function holdsNoReference(text: string): boolean {
  return readTextReferences(text).references.length === 0;
}

const BLANK_LINE = /\n[ \t\r]*\n/;

function markdownPieces(markdown: string, { wholeText = false }: TextExtent): string[] {
  return markdown
    .slice(wholeText ? leadingMarkLength(markdown) : 0)
    .split(BLANK_LINE)
    .map((block) => goTrimSpace(block))
    .filter((block) => block !== "");
}

export function pieceMarkdown(piece: string): string {
  return leadingMarkLength(piece) === 0 ? piece : `\n${piece}`;
}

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

export function decisionName(tree: DisplayTree | undefined, text: string): string {
  const content = ownTree(tree)?.content;
  if (tree !== undefined && Array.isArray(content)) {
    const block = nameBlock(content as DisplayTree[]);
    return block === undefined ? "" : goTrimSpace(wordsOf(block));
  }
  const line = ownWords(text)
    .split("\n")
    .map((written) => goTrimSpace(written))
    .find((written) => written !== "" && !written.startsWith(":::"));
  return line === undefined ? "" : line.replace(/^#+[ \t]*/, "");
}

export const UNSURE_PREFIX = "Unsure:";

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

export function holdsUnsureParagraph(
  tree: DisplayTree | undefined,
  text: string,
  extent: TextExtent
): boolean {
  const content = ownTree(tree)?.content;
  if (tree !== undefined && Array.isArray(content)) {
    return (content as DisplayTree[]).some(isUnsureBlock);
  }
  return markdownPieces(ownWords(text), extent).some((block) => block.startsWith(UNSURE_PREFIX));
}

export function unsureWords(
  decision: Pick<DecisionEntry, "uncertainty" | "uncertainty_reason">
): string | undefined {
  if (decision.uncertainty !== "high") return undefined;
  const reason = decision.uncertainty_reason?.trim() ?? "";
  return reason === "" ? UNSURE_PREFIX : `${UNSURE_PREFIX} ${reason}`;
}

export function plainParagraph(words: string): DisplayTree {
  return { content: [{ text: words, type: "text" }], type: "paragraph" };
}
