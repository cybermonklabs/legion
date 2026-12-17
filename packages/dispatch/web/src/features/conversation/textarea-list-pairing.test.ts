/**
 * micromark's pairing as arithmetic (`pairCells`) against micromark itself, on a fixed generated
 * set of paragraphs: random words of delimiters, and nests of emphasis, strong and strikethrough
 * to depth 12 with their delimiters glued or apart and literal runs in each gap.
 */

import { expect, test } from "bun:test";

import { firstKind, pairCells, paragraphRuns } from "./textarea-list-pairing";
import { type Inline, markdownBlocks } from "./textarea-list-reading";

/** A generator of the same numbers on every run, from `seed`. */
function numbers(seed: number) {
  let state = seed >>> 0;
  return (below: number) => {
    state = (Math.imul(state, 1664525) + 1013904223) >>> 0;
    return state % below;
  };
}

/** The pairs micromark reads in `nodes` of `text`: each mark's opening and closing delimiters. */
function readPairs(text: string, nodes: readonly Inline[]): string[] {
  const pairs: string[] = [];
  const visit = (level: readonly Inline[]) => {
    for (const node of level) {
      if (!("children" in node)) continue;
      if (node.type === "emphasis" || node.type === "strong" || node.type === "delete") {
        const start = node.position?.start.offset ?? 0;
        const end = node.position?.end.offset ?? 0;
        const inner = node.children[0]?.position?.start.offset;
        const width = inner === undefined ? (end - start) / 2 : inner - start;
        pairs.push(`${start}-${start + width}:${end - width}-${end}`);
        if (text[start] === undefined) throw new Error("a mark outside the text");
      }
      visit(node.children);
    }
  };
  visit(nodes);
  return pairs.sort();
}

/** The pairs `pairCells` reads in the paragraph `text`. */
function arithmeticPairs(text: string): string[] {
  const cells = [...text];
  const { pairs } = pairCells(cells, firstKind(cells) ?? "attention");
  return pairs
    .map((pair) => `${pair.open[0]}-${pair.open[1]}:${pair.close[0]}-${pair.close[1]}`)
    .sort();
}

const DELIMITERS = ["*", "_", "**", "__", "~", "~~"];
const GAPS = ["", "", "a", "a ", " a", ".", "*", "_", "~", "a*", "_a", "a~", "**", " _ "];

/** A random paragraph of delimiters and words, up to 14 characters. */
function randomWords(next: (below: number) => number): string {
  const alphabet = ["*", "_", "~", "a", " ", ".", "\\"];
  const weights = [5, 5, 3, 4, 3, 1, 1];
  const total = weights.reduce((sum, each) => sum + each, 0);
  let words = "";
  const length = 3 + next(12);
  for (let at = 0; at < length; at++) {
    let pick = next(total);
    let index = 0;
    while (pick >= weights[index]) pick -= weights[index++];
    words += alphabet[index];
  }
  return words;
}

/** A random nest of up to 12 marks around `z`, delimiters glued or apart, words in each gap. */
function randomNest(next: (below: number) => number): string {
  const depth = 1 + next(12);
  const marks = Array.from({ length: depth }, () => DELIMITERS[next(DELIMITERS.length)]);
  const glued = next(2) === 0;
  const gap = () => (glued && next(3) > 0 ? "" : GAPS[next(GAPS.length)]);
  const openers = marks.map((mark) => `${gap()}${mark}`).join("");
  const closers = [...marks]
    .reverse()
    .map((mark) => `${mark}${gap()}`)
    .join("");
  return `${openers}z${closers}`;
}

test("micromark's pairing arithmetic pairs as micromark does", () => {
  const next = numbers(2760);
  let choices = 0;
  const differences: string[] = [];
  for (let index = 0; index < 4000; index++) {
    const words = index % 2 === 0 ? randomWords(next) : randomNest(next);
    const text = `x ${words}`;
    const block = markdownBlocks(text)[0];
    if (block?.type !== "paragraph" || block.position?.end.offset !== text.length) continue;
    choices++;
    const read = readPairs(text, block.children);
    const arithmetic = arithmeticPairs(text);
    if (JSON.stringify(read) !== JSON.stringify(arithmetic)) differences.push(JSON.stringify(text));
  }
  expect(choices).toBeGreaterThan(3000);
  expect(differences.slice(0, 10)).toEqual([]);
});

const CONSTRUCTS = [
  "*",
  "_",
  "~",
  "**",
  "a",
  " ",
  ".",
  "\\*",
  "`a*`",
  "``_ a``",
  "[a *b*](u)",
  "[*a* b](u)",
  "[x][r]",
  "[r]",
  "[^1]",
  "<b>",
  "https://x.y",
];

/** A random paragraph of delimiters, words, code spans, links, references, footnote calls and
 *  HTML, which the definitions after it name. */
function randomConstructs(next: (below: number) => number): string {
  const count = 3 + next(8);
  let words = "";
  for (let at = 0; at < count; at++) words += CONSTRUCTS[next(CONSTRUCTS.length)];
  return words;
}

test("the run table's cells pair as micromark pairs the paragraph's marks", () => {
  const next = numbers(8311);
  let choices = 0;
  const differences: string[] = [];
  for (let index = 0; index < 3000; index++) {
    const words = [randomConstructs, randomNest, randomWords][index % 3](next);
    const text = `x ${words}\n\n[r]: /u\n[^1]: n`;
    const block = markdownBlocks(text)[0];
    if (block?.type !== "paragraph") continue;
    choices++;
    const runs = paragraphRuns(text, block.children);
    const arithmetic = runs.scopes.flatMap((scope, at) => {
      const first = at === 0 ? (firstKind(scope.chars) ?? "attention") : "strike";
      const offset = (cell: number) => scope.offsets[cell];
      return pairCells(scope.chars, first).pairs.map(
        ({ close, open }) =>
          `${offset(open[0])}-${offset(open[1] - 1) + 1}:${offset(close[0])}-${offset(close[1] - 1) + 1}`
      );
    });
    const read = readPairs(text, block.children);
    const marks = [...runs.marks.values()]
      .map(
        (mark) => `${mark.start}-${mark.start + mark.width}:${mark.end - mark.width}-${mark.end}`
      )
      .sort();
    if (
      JSON.stringify(arithmetic.sort()) !== JSON.stringify(read) ||
      JSON.stringify(marks) !== JSON.stringify(read)
    ) {
      differences.push(JSON.stringify(text));
    }
  }
  expect(choices).toBeGreaterThan(2500);
  expect(differences.slice(0, 10)).toEqual([]);
});
