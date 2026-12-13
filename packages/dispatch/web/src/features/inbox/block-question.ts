import { useQuery } from "@tanstack/react-query";
import { useMemo } from "react";

import { api } from "../../api/client";
import type { DisplayTree } from "../../api/types";
import { blockMarkdown, type CitedBlock } from "./citation-label";

/** The question of the decision block `blockId` of `markdown` as the document holds it: the
 *  block's paragraphs before its options, with the marks its writer gave them, which the ask's
 *  own question - the block's plain text - leaves out. Undefined where the document holds no such
 *  block. */
export function blockQuestionMarkdown(
  markdown: string,
  blocks: readonly CitedBlock[],
  blockId: string
): string | undefined {
  const block = blocks.find((candidate) => candidate.id === blockId && candidate.type === "ask");
  if (block === undefined) return undefined;
  const lines = blockMarkdown(new TextEncoder().encode(markdown), block).split("\n");
  // A block in a container (a quote, a list item) is cut from after its first line's prefix, and
  // each later line still carries that prefix, as its closing fence shows (`> :::`, or more colons
  // where the block's content holds a fence of its own).
  const closing = lines.at(-1) ?? "";
  const prefix = /^(.*?):{3,}[ \t]*$/.exec(closing)?.[1] ?? "";
  const body = lines
    .slice(1)
    .map((line) =>
      line.startsWith(prefix) ? line.slice(prefix.length) : line === prefix.trimEnd() ? "" : line
    );
  const end = body.findIndex((line) => line.startsWith("- ") || line.startsWith(":::"));
  const question = (end < 0 ? body : body.slice(0, end)).join("\n").trim();
  return question === "" ? undefined : question;
}

export function blockQuestionTree(
  tree: DisplayTree | undefined,
  blockId: string
): DisplayTree | undefined {
  if (tree === undefined || !Array.isArray(tree.content)) return undefined;
  const children = tree.content as DisplayTree[];
  const attrs = tree.attrs as { readonly blockId?: unknown } | undefined;
  if (tree.type === "ask" && attrs?.blockId === blockId) {
    const end = children.findIndex((child) => child.type !== "paragraph");
    const content = end < 0 ? children : children.slice(0, end);
    return content.length === 0 ? undefined : { content, type: "doc" };
  }
  for (const child of children) {
    const question = blockQuestionTree(child, blockId);
    if (question !== undefined) return question;
  }
  return undefined;
}

/** The ask's plain question leaves out its writer's marks. Use its document's wording only
 *  with the stored reading, so the page's input grammar cannot change how it draws. Until that
 *  reading is available, the card keeps the ask's own question and reading. */
export function useBlockQuestion(ask: {
  readonly block_id?: string | null;
  readonly block_artifact?: { readonly id: string } | null;
}): { readonly markdown: string; readonly tree: DisplayTree } | undefined {
  const artifactId = ask.block_artifact?.id;
  const blockId = ask.block_id ?? undefined;
  const text = useQuery({
    enabled: artifactId !== undefined && blockId !== undefined,
    queryFn: () => api.getArtifactTextWithBlocks(artifactId ?? ""),
    queryKey: ["artifact", artifactId, "text-with-blocks"],
  }).data;
  return useMemo(() => {
    if (text === undefined || blockId === undefined) return undefined;
    const tree = blockQuestionTree(text.markdown_tree, blockId);
    if (tree === undefined) return undefined;
    const markdown = blockQuestionMarkdown(text.markdown, text.blocks ?? [], blockId);
    return markdown === undefined ? undefined : { markdown, tree };
  }, [text, blockId]);
}
