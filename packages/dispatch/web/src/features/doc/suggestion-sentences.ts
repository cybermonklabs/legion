import type { ProseMirrorNode } from "@legion/proof-editor/display";

import { type MarkedSentence, unseenAsSpaces } from "../margin/open-sentences";

interface Stretch {
  readonly block: ProseMirrorNode | null;
  readonly kind: MarkedSentence["kind"];
  readonly cell: number;
  readonly from: number;
  readonly starts: boolean;
  ends: boolean;
  to: number;
  quoted: string;
  passed: number;
  torn: boolean;
}

interface Line {
  readonly from: number;
  readonly seen: string;
  readonly ends: readonly number[];
}

const sentences = new Intl.Segmenter("en", { granularity: "sentence" });
const isCodeBlock = (node: ProseMirrorNode | null) => node?.type.name === "code_block";
const INSIDE_A_LINE = /[\r\u0085\u2028\u2029]/g;
const ENDS_A_WORD = /\p{White_Space}$|[。．！？｡](?:(?![。．！？｡])\p{P})*$/u;

export function suggestionSentences(doc: ProseMirrorNode): ReadonlyMap<string, MarkedSentence> {
  const stretches = new Map<string, Stretch>();
  let text = "";
  let codeMasked = "";
  const add = (part: string, code = false) => {
    text += part;
    codeMasked += code ? part.replace(/[^\w\n]/g, "x") : part;
  };
  let passed = 0;
  let textEnd = -1;
  let cell = { end: 0, pos: -1 };
  doc.descendants((node, pos, parent, index) => {
    if (/cell$/.test(node.type.spec.tableRole ?? "")) cell = { end: pos + node.nodeSize, pos };
    if (node.isTextblock && text !== "") add("\n\n");
    if (node.type.name === "hardbreak") {
      add(node.attrs.isInline === true ? " " : "\n");
    } else if (node.isText) {
      const from = text.length;
      add(node.text ?? "", parent?.type.spec.code || node.marks.some(({ type }) => type.spec.code));
      const inCell = pos < cell.end ? cell.pos : -1;
      for (const { attrs, type } of node.marks) {
        if (type.name !== "proofSuggestion" || typeof attrs.id !== "string") continue;
        const stretch = stretches.get(attrs.id);
        if (stretch === undefined) {
          stretches.set(attrs.id, {
            kind: attrs.kind,
            block: parent,
            cell: inCell,
            from,
            starts: index === 0,
            ends: endsBlock(parent, index, isCodeBlock(parent)),
            to: text.length,
            quoted: node.text ?? "",
            passed: passed + node.nodeSize,
            torn: false,
          });
          continue;
        }
        stretch.torn ||= stretch.passed !== passed || stretch.cell !== inCell;
        stretch.ends = endsBlock(parent, index, parent === stretch.block && isCodeBlock(parent));
        stretch.to = text.length;
        stretch.quoted += `${textEnd === pos ? "" : " "}${node.text}`;
        stretch.passed = passed + node.nodeSize;
      }
      passed += node.nodeSize;
      textEnd = pos + node.nodeSize;
    } else if (node.isLeaf && !node.isTextblock) {
      passed += 1;
      if (node.type.name === "html") add(String(node.attrs.value).replace(/\s+/g, " "), true);
    }
    return true;
  });
  const found = new Map<string, MarkedSentence>();
  const lineAt = lineFinder(text, codeMasked);
  for (const [id, { block, ends, from, kind, quoted, starts, to, torn }] of stretches) {
    if (torn) continue;
    const start = sentenceStart(lineAt(from), from);
    const end = sentenceEnd(lineAt(to), to);
    const before = codeMasked.slice(start, from).trimStart().length;
    const after = codeMasked.slice(to, end).trimEnd().length;
    const inCodeBlock = isCodeBlock(block);
    found.set(id, {
      kind,
      before: text.slice(from - before, from),
      marked: text.slice(from, to),
      quoted: quoted.replace(/\r\n?/g, "\n"),
      after: text.slice(to, to + after),
      ...(ends || (starts && !inCodeBlock) ? { atBlockEdge: true } : undefined),
      ...(inCodeBlock ? { inCodeBlock } : undefined),
    });
  }
  return found;
}

function endsBlock(
  block: ProseMirrorNode | null,
  index: number,
  orBeforeLineBreaks: boolean
): boolean {
  for (let next = index + 1; next < (block?.childCount ?? 0); next += 1) {
    if (!orBeforeLineBreaks || /[^\n]/.test(block?.child(next).text ?? "")) return false;
  }
  return true;
}

function sentenceStart({ ends, from, seen }: Line, at: number): number {
  const edge = at - from;
  const first = /\S/.test(seen.charAt(edge)) ? edge : seen.slice(0, edge).trimEnd().length - 1;
  return from + (ends.filter((end) => end <= first).at(-1) ?? 0);
}

function sentenceEnd({ ends, from, seen }: Line, at: number): number {
  const edge = at - from;
  const last = /\S/.test(seen.charAt(edge - 1))
    ? edge - 1
    : seen.length - seen.slice(edge).trimStart().length;
  return from + (ends.find((end) => end > last) ?? seen.length);
}

function lineFinder(text: string, codeMasked: string): (at: number) => Line {
  const lines = new Map<number, Line>();
  return (at) => {
    const from = at === 0 ? 0 : text.lastIndexOf("\n", at - 1) + 1;
    const held = lines.get(from);
    if (held !== undefined) return held;
    const next = text.indexOf("\n", from);
    const to = next < 0 ? text.length : next;
    const ends = [...sentences.segment(codeMasked.slice(from, to).replace(INSIDE_A_LINE, " "))]
      .filter(({ segment }) => ENDS_A_WORD.test(segment))
      .map(({ index, segment }) => index + segment.length);
    const line = { ends, from, seen: unseenAsSpaces(text.slice(from, to)) };
    lines.set(from, line);
    return line;
  };
}
