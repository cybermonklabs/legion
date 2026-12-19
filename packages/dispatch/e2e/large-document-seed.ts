import { readFileSync } from "node:fs";
import type Census from "./large-document-census.json";

export const census = JSON.parse(
  readFileSync(new URL("./large-document-census.json", import.meta.url), "utf8")
) as typeof Census;

const blockTypes = ["paragraph", "requirement", "heading", "blockquote", "ask"] as const;
type BlockType = (typeof blockTypes)[number];
type Block = { type: BlockType; text: string };

export type LargeDocumentSeed = {
  blocks: Block[];
  counts: Record<BlockType, number>;
  markdown: string;
  quotes: string[];
};

const blockElements: Record<BlockType, number> = {
  paragraph: 5,
  requirement: 8,
  heading: 5,
  blockquote: 8,
  ask: 25,
};
const commentStretch = 100;
const commentElements = 3;
// The stored span has a UUID and the fixture comment author's ID; the text is already counted.
const commentBytes =
  '<span data-proof="comment" data-id="00000000-0000-4000-8000-000000000000" data-by="user:alice"></span>'
    .length;

function seedBlock(type: BlockType, number: number): Block & { markdown: string } {
  const id = String(number).padStart(5, "0");
  switch (type) {
    case "paragraph": {
      const text = `Ledger entry ${id}.`;
      return { type, text, markdown: text };
    }
    case "requirement": {
      const text = `Requirement ${id}.`;
      return { type, text, markdown: `:::requirement{#req-${id}}\n${text}\n:::` };
    }
    case "heading": {
      const text = `Section ${id}`;
      return { type, text, markdown: `## ${text}` };
    }
    case "blockquote": {
      const text = `Note ${id} on the ledger.`;
      return { type, text, markdown: `> ${text}` };
    }
    case "ask": {
      const text = `How should we file entry ${id}?`;
      return {
        type,
        text,
        markdown: `:::ask{#ask-${id} urgency="med"}\n${text}\n\n- File${id}\n- Review${id}\n:::`,
      };
    }
  }
}

// Keep this in step with pmdoc/large_document_seed_test.go, which measures the result on the server.
export function buildLargeDocumentSeed(): LargeDocumentSeed {
  const { document, limits } = census;
  const mix = document.blocksByType;
  const counts = { paragraph: 0, requirement: 0, heading: 0, blockquote: 0, ask: 0 };
  const credits = { ...counts };
  const blocks: Block[] = [];
  const markdown: string[] = [];
  const quotes: string[] = [];
  let elementsWithMarks = 0;
  let bytesWithMarks = 0;

  for (let i = 0; i < document.topLevelBlocks * 10; i++) {
    // The most owed type goes next. Fixed tie order gives the same mix in every run and language.
    let type: BlockType = "paragraph";
    for (const candidate of blockTypes) {
      credits[candidate] += mix[candidate];
      if (credits[candidate] > credits[type]) type = candidate;
    }
    credits[type] -= document.topLevelBlocks;
    const block = seedBlock(type, i + 1);
    // Reserve a mark as soon as a stretch starts, and use its first paragraph for the quote.
    const startsStretch = i % commentStretch === 0;
    const elements = blockElements[type] + (startsStretch ? commentElements : 0);
    const bytes = block.markdown.length + (i === 0 ? 1 : 2) + (startsStretch ? commentBytes : 0);
    if (
      elementsWithMarks + elements > limits.maxDocumentElements ||
      bytesWithMarks + bytes > limits.maxDocumentBytes
    ) {
      break;
    }
    if (type === "paragraph" && quotes.length === Math.floor(i / commentStretch)) {
      quotes.push(block.text);
    }
    counts[type]++;
    elementsWithMarks += elements;
    bytesWithMarks += bytes;
    blocks.push({ type, text: block.text });
    markdown.push(block.markdown);
  }

  if (quotes.length !== Math.ceil(blocks.length / commentStretch)) {
    throw new Error("the seed must have an anchored paragraph in every hundred-block stretch");
  }
  return { blocks, counts, markdown: `${markdown.join("\n\n")}\n`, quotes };
}
