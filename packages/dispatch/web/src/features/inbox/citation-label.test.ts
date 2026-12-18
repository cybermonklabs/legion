import { describe, expect, test } from "bun:test";
import { mathCreatable } from "@legion/proof-editor/creatable";

import type { BlockSchema } from "../../api/types";
import { compiledBlockSchema } from "../doc/schema";
import { type CitedBlock, citationLabel } from "./citation-label";

/** A document of a heading, a paragraph, a requirement with its label and a check without one. */
const markdown = [
  "## Requirements",
  "",
  "Each lease is held once.",
  "",
  ":::requirement{#r3}",
  "**R3. Flip audit.** Before the lease handler ships, the team audits.",
  ":::",
  "",
  ":::check{#c1}",
  "The audit runs on a week of refused leases.",
  ":::",
  "",
].join("\n");

/** The blocks of `markdown`, each where its text runs. */
function blocksOf(): CitedBlock[] {
  const at = (text: string) => markdown.indexOf(text);
  const span = (id: string, type: string, first: string, last: string): CitedBlock => ({
    from: at(first),
    id,
    to: at(last) + last.length,
    type,
  });
  return [
    span("h", "heading", "## Requirements", "## Requirements"),
    span("p", "paragraph", "Each lease", "held once."),
    span("r3", "requirement", ":::requirement", "audits.\n:::"),
    span("c1", "check", ":::check", "leases.\n:::"),
  ];
}

/** The manifest of a build that creates math, as a staged build makes it (`compiledBlockSchema`). */
const creatingSchema: BlockSchema = {
  ...compiledBlockSchema,
  nodes: compiledBlockSchema.nodes?.map((node) =>
    node.name === "math_inline" || node.name === "math_block"
      ? { ...node, creatable_since: compiledBlockSchema.version }
      : node
  ),
};

describe("citationLabel", () => {
  test("names a typed block by its own label, up to the label's full stop", () => {
    expect(citationLabel(markdown, blocksOf(), "r3", mathCreatable(compiledBlockSchema))).toBe(
      "R3"
    );
  });

  test("names a block with no label of its own by the heading it stands under", () => {
    expect(citationLabel(markdown, blocksOf(), "p", mathCreatable(compiledBlockSchema))).toBe(
      "Requirements"
    );
    expect(citationLabel(markdown, blocksOf(), "c1", mathCreatable(compiledBlockSchema))).toBe(
      "Requirements"
    );
  });

  test("says block where the block has neither, or the document holds no such block", () => {
    const withoutHeading = blocksOf().filter((block) => block.type !== "heading");
    expect(citationLabel(markdown, withoutHeading, "p", mathCreatable(compiledBlockSchema))).toBe(
      "block"
    );
    expect(citationLabel(markdown, blocksOf(), "gone", mathCreatable(compiledBlockSchema))).toBe(
      "block"
    );
  });

  test("where the build creates math, reads each block's range as UTF-8 bytes, so a prefix outside ASCII moves no label", () => {
    expect(mathCreatable(creatingSchema)).toBe(true);
    const prefix = "Größe 😀 ".repeat(8);
    const shift = new TextEncoder().encode(`${prefix}\n\n`).length;
    const shifted = blocksOf().map((block) => ({
      ...block,
      from: block.from + shift,
      to: block.to + shift,
    }));
    const prefixed = `${prefix}\n\n${markdown}`;
    expect(citationLabel(prefixed, shifted, "r3", mathCreatable(creatingSchema))).toBe("R3");
    expect(citationLabel(prefixed, shifted, "c1", mathCreatable(creatingSchema))).toBe(
      "Requirements"
    );
  });

  test("where the build creates no math, cuts each block's range as string indexes, so a prefix outside ASCII moves the label", () => {
    expect(mathCreatable(compiledBlockSchema)).toBe(false);
    // Each "ö" is two bytes and one string index, so every range is cut 21 characters late: the
    // requirement's from the second asterisk of its bold label on, and the heading's out of the
    // paragraph after it.
    const prefix = "ö".repeat(21);
    const shift = new TextEncoder().encode(`${prefix}\n\n`).length;
    const shifted = blocksOf().map((block) => ({
      ...block,
      from: block.from + shift,
      to: block.to + shift,
    }));
    const prefixed = `${prefix}\n\n${markdown}`;
    expect(citationLabel(prefixed, shifted, "r3", mathCreatable(compiledBlockSchema))).toBe(
      "lease is held"
    );
    expect(citationLabel(prefixed, shifted, "c1", mathCreatable(compiledBlockSchema))).toBe(
      "lease is held"
    );
  });
});
