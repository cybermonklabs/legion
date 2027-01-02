import type { ProseMirrorNode } from "@legion/proof-editor/display";

import type { MarkedSentence } from "../margin/open-sentences";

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

const sentences = new Intl.Segmenter("en", { granularity: "sentence" });
const isCodeBlock = (node: ProseMirrorNode | null) => node?.type.name === "code_block";
const ENDS_A_WORD = /\s$|[。．！？｡]\p{P}*$/u;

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
  for (const [id, { block, ends, from, kind, quoted, starts, to, torn }] of stretches) {
    if (torn) continue;
    const around = sentencesAround(codeMasked, from, to);
    const inCodeBlock = isCodeBlock(block);
    found.set(id, {
      kind,
      before: text.slice(around.from, from).trimStart(),
      marked: text.slice(from, to),
      quoted: quoted.replace(/\r\n?/g, "\n"),
      after: text.slice(to, around.to).trimEnd(),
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

function sentencesAround(text: string, from: number, to: number): { from: number; to: number } {
  const marked = text.slice(from, to);
  const first = sentenceAt(
    text,
    /^(?:\n|\s*$)/.test(marked) ? from - 1 : from + marked.search(/\S/)
  );
  const last = sentenceAt(
    text,
    /(?:\n|^\s*)$/.test(marked) ? to : from + marked.trimEnd().length - 1
  );
  return { from: first?.from ?? from, to: last?.to ?? to };
}

function sentenceAt(text: string, at: number): { from: number; to: number } | undefined {
  const line = text.lastIndexOf("\n", at) + 1;
  const next = text.indexOf("\n", at);
  const end = next < 0 ? text.length : next;
  if (at < line || at >= end) return undefined;
  let from = line;
  for (const { index, segment } of sentences.segment(text.slice(line, end))) {
    if (!ENDS_A_WORD.test(segment)) continue;
    const to = line + index + segment.length;
    if (at < to) return { from, to };
    from = to;
  }
  return { from, to: end };
}
