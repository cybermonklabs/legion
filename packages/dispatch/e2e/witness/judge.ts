import type { DocumentJSON } from "@legion/proof-editor/document-json";

export interface MarkExpectation {
  readonly word: string;
  readonly mark: string;
}

export interface BoxExpectation {
  readonly words: readonly string[];
  readonly checked: boolean;
}

export interface FixtureExpectation {
  readonly words: readonly string[];
  readonly marks: readonly MarkExpectation[];
  readonly boxes: readonly BoxExpectation[];
}

export type Deletion = FixtureExpectation;

interface TextBlock {
  readonly text: string;
  readonly marks: readonly (readonly string[])[];
}

interface ItemRead {
  readonly checked: boolean | null;
  readonly words: readonly string[];
}

interface TreeRead {
  readonly blocks: readonly TextBlock[];
  readonly items: readonly ItemRead[];
}

const WHITESPACE = /\s+/u;

function tokens(text: string): string[] {
  return text.split(WHITESPACE).filter((token) => token !== "");
}

function readTree(tree: DocumentJSON): TreeRead {
  const blocks: TextBlock[] = [];
  const items: ItemRead[] = [];
  const visit = (node: DocumentJSON): TextBlock[] => {
    const children = node.content ?? [];
    if (children.some((child) => child.type === "text")) {
      let text = "";
      const marks: string[][] = [];
      for (const child of children) {
        const piece = child.type === "text" ? (child.text ?? "") : " ";
        const names = (child.marks ?? []).map((mark) => mark.type);
        text += piece;
        for (let index = 0; index < piece.length; index += 1) marks.push(names);
      }
      const block = { marks, text };
      blocks.push(block);
      return [block];
    }
    const at = items.length;
    if (node.type === "list_item") items.push({ checked: null, words: [] });
    const inside = children.flatMap(visit);
    if (node.type === "list_item") {
      const checked = node.attrs?.checked;
      items[at] = {
        checked: typeof checked === "boolean" ? checked : null,
        words: inside.flatMap((block) => tokens(block.text)),
      };
    }
    return inside;
  };
  visit(tree);
  return { blocks, items };
}

function covered(block: TextBlock, from: number, length: number, mark: string): boolean {
  for (let index = from; index < from + length; index += 1) {
    if (!(block.marks[index] ?? []).includes(mark)) return false;
  }
  return length > 0;
}

export function expectationOf(tree: DocumentJSON): FixtureExpectation {
  const read = readTree(tree);
  const words: string[] = [];
  const marks: MarkExpectation[] = [];
  for (const block of read.blocks) {
    let from = 0;
    for (const word of tokens(block.text)) {
      const at = block.text.indexOf(word, from);
      from = at + word.length;
      words.push(word);
      const names = new Set(block.marks[at] ?? []);
      for (const mark of names) {
        if (covered(block, at, word.length, mark)) marks.push({ mark, word });
      }
    }
  }
  const boxes = read.items.flatMap((item) =>
    item.checked === null ? [] : [{ checked: item.checked, words: item.words }]
  );
  return { boxes, marks, words };
}

export function holdsWord(words: readonly string[], word: string): boolean {
  return words.some((token) => token.includes(word));
}
