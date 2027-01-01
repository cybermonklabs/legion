import type { ProseMirrorNode } from "@legion/proof-editor/display";

import type { MarkedSentence } from "../margin/open-sentences";

interface Stretch {
  readonly kind: MarkedSentence["kind"];
  readonly cell: number;
  readonly from: number;
  to: number;
  passed: number;
  torn: boolean;
}

const sentences = new Intl.Segmenter("en", { granularity: "sentence" });

export function suggestionSentences(doc: ProseMirrorNode): ReadonlyMap<string, MarkedSentence> {
  const stretches = new Map<string, Stretch>();
  let text = "";
  let codeMasked = "";
  const add = (part: string, code = false) => {
    text += part;
    codeMasked += code ? part.replace(/[^\w\n]/g, "x") : part;
  };
  let passed = 0;
  let cell = { end: 0, pos: -1 };
  doc.descendants((node, pos, parent) => {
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
            cell: inCell,
            from,
            to: text.length,
            passed: passed + node.nodeSize,
            torn: false,
          });
          continue;
        }
        stretch.torn ||= stretch.passed !== passed || stretch.cell !== inCell;
        stretch.to = text.length;
        stretch.passed = passed + node.nodeSize;
      }
      passed += node.nodeSize;
    } else if (node.isLeaf && !node.isTextblock) {
      passed += 1;
    }
    return true;
  });
  const found = new Map<string, MarkedSentence>();
  for (const [id, { kind, from, to, torn }] of stretches) {
    if (torn) continue;
    const around = sentencesAround(codeMasked, from, to);
    found.set(id, {
      kind,
      before: text.slice(around.from, from).trimStart(),
      marked: text.slice(from, to),
      after: text.slice(to, around.to).trimEnd(),
    });
  }
  return found;
}

function sentencesAround(text: string, from: number, to: number): { from: number; to: number } {
  const marked = text.slice(from, to);
  const blank = marked.trim() === "";
  const first = sentenceAt(text, blank ? from - 1 : from + marked.search(/\S/));
  const last = sentenceAt(text, blank ? to : from + marked.trimEnd().length - 1);
  return { from: first?.from ?? from, to: last?.to ?? to };
}

function sentenceAt(text: string, at: number): { from: number; to: number } | undefined {
  const line = text.lastIndexOf("\n", at) + 1;
  const end = text.indexOf("\n", at);
  const found = sentences
    .segment(text.slice(line, end < 0 ? undefined : end))
    .containing(at - line);
  if (found === undefined) return undefined;
  const from = line + found.index;
  return { from, to: from + found.segment.length };
}
