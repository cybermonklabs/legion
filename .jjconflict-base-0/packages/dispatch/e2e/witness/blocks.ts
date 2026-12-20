/** What a witness record names beside its verdict, read from trees alone: each block of the case's
 *  fixture a surface no longer holds (`missingBlocks`), and where a word stands in a tree
 *  (`placeOf`).
 *
 *  A block is any node of a tree but the document itself and what a text block holds. A surface
 *  holds a fixture block where the walk finds its counterpart: the fixture's tree and the
 *  surface's are walked together from the document down, and the children of two nodes taken as
 *  counterparts are aligned in order (their longest common subsequence), two children being taken
 *  together where they are of one type and either the surface's holds a kept word of the fixture
 *  block (a fixture word no step deletes on purpose) or the fixture block holds no kept word and
 *  the surface's holds none either. A fixture block the alignment leaves out is still held where
 *  a block of its type anywhere in the surface holds every kept word it holds, as an item a Tab
 *  sank is; that block is then its counterpart. Otherwise it is missing, and so is each block
 *  inside it that no block of the surface holds in that way.
 *
 *  A missing block names its type, its place in the fixture, the words it held, whether a step
 *  deleted every one of those on purpose, and, where the surface still holds its kept words in a
 *  block of another type, the smallest such block, as a body row a repair promoted into the header
 *  is held in a header row. None of this is a loss: the judge (`judge.ts`) counts words, marks and
 *  box states, never blocks. Words are read as the judge reads them (`holdsWord`), so a word typed
 *  against another reads as both. Everything here is pure over its arguments, so
 *  `e2e/__tests__/witness-blocks.test.ts` reads it with no browser. */

import type { DocumentJSON } from "@legion/proof-editor/document-json";

import { holdsWord, type SurfaceRead } from "./judge";

/** A block of the fixture that a surface lacks. `at` is the block's place in the fixture: the
 *  index of each node on the way to it among its parent's children, from the document's, joined
 *  with dots. */
export interface MissingBlock {
  readonly block: string;
  readonly at: string;
  readonly words: readonly string[];
  /** Whether a step deleted the block on purpose: it held words, a step deleted every one of
   *  them, and every block inside it was deleted so too. */
  readonly deleted: boolean;
  /** The smallest block of the surface, of another type, that holds every kept word the missing
   *  block held, with its place in the surface. */
  readonly heldIn?: { readonly block: string; readonly at: string };
}

/** One surface's reading of the fixture's blocks: each one it lacks, or the refusal it answered
 *  in place of a tree. */
export interface SurfaceBlocks {
  readonly surface: string;
  readonly process?: string;
  readonly refused?: string;
  readonly missing: readonly MissingBlock[];
}

/** Where a word stands in a tree: the first text block that holds it, the place and type of each
 *  block above that one, outermost first, and the block before it among its parent's children. */
export interface WordPlace {
  readonly word: string;
  /** The text block that holds the word, with its place; null where no block holds it. */
  readonly block: string | null;
  readonly at: string | null;
  readonly within: readonly string[];
  readonly after: { readonly block: string; readonly at: string } | null;
}

/** The types whose children are a text block's inline content even where it holds no text. */
const TEXT_BLOCKS: Readonly<Partial<Record<string, true>>> = {
  code_block: true,
  heading: true,
  paragraph: true,
};

function isTextBlock(node: DocumentJSON): boolean {
  return (
    Object.hasOwn(TEXT_BLOCKS, node.type) ||
    (node.content ?? []).some((child) => child.type === "text")
  );
}

/** The blocks directly inside `node`: none inside a text block. */
function blocksIn(node: DocumentJSON): readonly DocumentJSON[] {
  return isTextBlock(node) ? [] : (node.content ?? []);
}

/** A block of a tree with its place. */
interface Placed {
  readonly node: DocumentJSON;
  readonly at: string;
}

function placeAt(at: string, index: number): string {
  return at === "" ? `${index}` : `${at}.${index}`;
}

/** Every block of `tree` under its document, in document order. */
function placedBlocks(tree: DocumentJSON): Placed[] {
  const out: Placed[] = [];
  const visit = (node: DocumentJSON, at: string) => {
    for (const [index, child] of blocksIn(node).entries()) {
      const place = placeAt(at, index);
      out.push({ at: place, node: child });
      visit(child, place);
    }
  };
  visit(tree, "");
  return out;
}

/** The words of `node`'s text, each text block's read apart, an inline node other than text read
 *  as a space, as the judge reads a tree. */
function wordsOf(
  node: DocumentJSON,
  cache: Map<DocumentJSON, readonly string[]>
): readonly string[] {
  const known = cache.get(node);
  if (known !== undefined) return known;
  let words: readonly string[];
  if (isTextBlock(node)) {
    const text = (node.content ?? [])
      .map((child) => (child.type === "text" ? (child.text ?? "") : " "))
      .join("");
    words = text.split(/\s+/u).filter((token) => token !== "");
  } else {
    words = (node.content ?? []).flatMap((child) => wordsOf(child, cache));
  }
  cache.set(node, words);
  return words;
}

/** The pairs of indices the longest common subsequence of `left` and `right` takes, where `same`
 *  decides which two items can be taken together; the earliest such pairs where several are as
 *  long. */
function aligned<T, U>(
  left: readonly T[],
  right: readonly U[],
  same: (a: T, b: U) => boolean
): Map<number, number> {
  const lengths = Array.from({ length: left.length + 1 }, () =>
    new Array<number>(right.length + 1).fill(0)
  );
  for (let i = left.length - 1; i >= 0; i -= 1) {
    for (let j = right.length - 1; j >= 0; j -= 1) {
      lengths[i][j] = same(left[i], right[j])
        ? lengths[i + 1][j + 1] + 1
        : Math.max(lengths[i + 1][j], lengths[i][j + 1]);
    }
  }
  const pairs = new Map<number, number>();
  let i = 0;
  let j = 0;
  while (i < left.length && j < right.length) {
    if (same(left[i], right[j]) && lengths[i][j] === lengths[i + 1][j + 1] + 1) {
      pairs.set(i, j);
      i += 1;
      j += 1;
    } else if (lengths[i + 1][j] >= lengths[i][j + 1]) {
      i += 1;
    } else {
      j += 1;
    }
  }
  return pairs;
}

/** Each block of `fixture` that `surface` lacks, as the module's header says. `deleted` holds the
 *  words the steps delete on purpose. */
export function missingBlocks(
  fixture: DocumentJSON,
  surface: DocumentJSON,
  deleted: readonly string[]
): MissingBlock[] {
  const cache = new Map<DocumentJSON, readonly string[]>();
  const gone = new Set(deleted);
  const kept = (node: DocumentJSON) => wordsOf(node, cache).filter((word) => !gone.has(word));
  const everyKept = kept(fixture);
  const holds = (node: DocumentJSON, word: string) => holdsWord(wordsOf(node, cache), word);
  const surfaceBlocks = placedBlocks(surface);
  const smallest = (candidates: readonly Placed[]) =>
    candidates.reduce<Placed | undefined>(
      (best, next) =>
        best === undefined || wordsOf(next.node, cache).length < wordsOf(best.node, cache).length
          ? next
          : best,
      undefined
    );
  const counterpart = (block: DocumentJSON, other: DocumentJSON) => {
    if (block.type !== other.type) return false;
    const own = kept(block);
    if (own.length > 0) return own.some((word) => holds(other, word));
    return !everyKept.some((word) => holds(other, word));
  };
  const moved = (block: DocumentJSON) => {
    const own = kept(block);
    if (own.length === 0) return undefined;
    return smallest(
      surfaceBlocks.filter(
        ({ node }) => node.type === block.type && own.every((word) => holds(node, word))
      )
    )?.node;
  };
  // A step deleted a block only where it deleted every word the block held and every block inside
  // it: an item whose paragraphs went on purpose but which held a rule too is no step's deletion.
  const deletedOnPurpose = (block: DocumentJSON): boolean =>
    wordsOf(block, cache).length > 0 &&
    kept(block).length === 0 &&
    blocksIn(block).every(deletedOnPurpose);
  const missing: MissingBlock[] = [];
  const lost = (block: DocumentJSON, at: string) => {
    const own = kept(block);
    const holder =
      own.length === 0
        ? undefined
        : smallest(surfaceBlocks.filter(({ node }) => own.every((word) => holds(node, word))));
    missing.push({
      at,
      block: block.type,
      deleted: deletedOnPurpose(block),
      words: wordsOf(block, cache),
      ...(holder === undefined ? {} : { heldIn: { at: holder.at, block: holder.node.type } }),
    });
    for (const [index, child] of blocksIn(block).entries()) {
      const place = placeAt(at, index);
      const partner = moved(child);
      if (partner === undefined) lost(child, place);
      else walk(child, partner, place);
    }
  };
  const walk = (block: DocumentJSON, other: DocumentJSON, at: string) => {
    const children = blocksIn(block);
    const pairs = aligned(children, blocksIn(other), counterpart);
    for (const [index, child] of children.entries()) {
      const place = placeAt(at, index);
      const pair = pairs.get(index);
      const partner = pair === undefined ? moved(child) : blocksIn(other)[pair];
      if (partner === undefined) lost(child, place);
      else walk(child, partner, place);
    }
  };
  walk(fixture, surface, "");
  return missing;
}

/** `surface`'s reading of `fixture`'s blocks: each block it lacks, or the refusal it answered in
 *  place of a tree. */
export function surfaceBlocks(
  surface: SurfaceRead,
  fixture: DocumentJSON,
  deleted: readonly string[]
): SurfaceBlocks {
  const named = {
    surface: surface.name,
    ...(surface.process === undefined ? {} : { process: surface.process }),
  };
  if (surface.tree === undefined) {
    return { ...named, missing: [], refused: surface.refused ?? "the surface answered no tree" };
  }
  return { ...named, missing: missingBlocks(fixture, surface.tree, deleted) };
}

/** Where `word` stands in `tree` (`WordPlace`). */
export function placeOf(tree: DocumentJSON, word: string): WordPlace {
  const cache = new Map<DocumentJSON, readonly string[]>();
  const find = (
    node: DocumentJSON,
    at: string,
    within: readonly string[]
  ): WordPlace | undefined => {
    const children = blocksIn(node);
    for (const [index, child] of children.entries()) {
      const place = placeAt(at, index);
      if (isTextBlock(child)) {
        if (!holdsWord(wordsOf(child, cache), word)) continue;
        const before = children[index - 1];
        return {
          after: before === undefined ? null : { at: placeAt(at, index - 1), block: before.type },
          at: place,
          block: child.type,
          within,
          word,
        };
      }
      const found = find(child, place, [...within, child.type]);
      if (found !== undefined) return found;
    }
    return undefined;
  };
  return find(tree, "", []) ?? { after: null, at: null, block: null, within: [], word };
}
