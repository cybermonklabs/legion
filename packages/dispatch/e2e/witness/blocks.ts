import type { DocumentJSON } from "@legion/proof-editor/document-json";

import { holdsWord, type SurfaceRead } from "./judge";

interface MissingBlock {
  readonly block: string;
  readonly at: string;
  readonly words: readonly string[];
  readonly deleted: boolean;
  readonly heldIn?: { readonly block: string; readonly at: string };
}

export interface SurfaceBlocks {
  readonly surface: string;
  readonly process?: string;
  readonly refused?: string;
  readonly missing: readonly MissingBlock[];
}

export interface WordPlace {
  readonly word: string;
  readonly block: string | null;
  readonly at: string | null;
  readonly within: readonly string[];
  readonly after: { readonly block: string; readonly at: string } | null;
}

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

function blocksIn(node: DocumentJSON): readonly DocumentJSON[] {
  return isTextBlock(node) ? [] : (node.content ?? []);
}

interface Placed {
  readonly node: DocumentJSON;
  readonly at: string;
}

function placeAt(at: string, index: number): string {
  return at === "" ? `${index}` : `${at}.${index}`;
}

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

function missingBlocks(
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
