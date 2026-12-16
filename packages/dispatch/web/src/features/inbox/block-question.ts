import { mathCreatable } from "@legion/proof-editor/display";
import { useQuery } from "@tanstack/react-query";
import { useMemo } from "react";

import { api } from "../../api/client";
import type { BlockSchema, DisplayTree } from "../../api/types";
import { compiledBlockSchema } from "../doc/schema";
import { blockCutter, type CitedBlock } from "./citation-label";

/** The question of the decision block `blockId` of `markdown` as the document holds it: the
 *  block's paragraphs before its options, with the marks its writer gave them, which the ask's
 *  own question - the block's plain text - leaves out. Undefined where the document holds no such
 *  block. Its range is cut as a build of `schema` cuts it (`blockCutter`), and only where `schema`
 *  creates math does each line leave out the prefix of the container the block stands in
 *  (`withoutContainerPrefix`): a build that creates no math keeps the lines as they are cut, so
 *  that what it draws does not depend on math. */
export function blockQuestionMarkdown(
  markdown: string,
  blocks: readonly CitedBlock[],
  blockId: string,
  schema: BlockSchema = compiledBlockSchema
): string | undefined {
  const block = blocks.find((candidate) => candidate.id === blockId && candidate.type === "ask");
  if (block === undefined) return undefined;
  const createsMath = mathCreatable(schema);
  const lines = blockCutter(markdown, createsMath)(block).split("\n");
  const body = createsMath ? withoutContainerPrefix(lines) : lines.slice(1);
  const end = body.findIndex((line) => line.startsWith("- ") || line.startsWith(":::"));
  const question = (end < 0 ? body : body.slice(0, end)).join("\n").trim();
  return question === "" ? undefined : question;
}

/** The lines of a block's markdown after its opening line, each without the prefix of the
 *  container the block stands in (a quote, a list item). A block in a container is cut from after
 *  its first line's prefix, and each later line still carries that prefix, as its closing fence
 *  shows (`> :::`, or more colons where the block's content holds a fence of its own). */
function withoutContainerPrefix(lines: readonly string[]): string[] {
  const closing = lines.at(-1) ?? "";
  const prefix = /^(.*?):{3,}[ \t]*$/.exec(closing)?.[1] ?? "";
  return lines
    .slice(1)
    .map((line) =>
      line.startsWith(prefix) ? line.slice(prefix.length) : line === prefix.trimEnd() ? "" : line
    );
}

/** The typed blocks an ask closes with after its own content, such as its readings: the types
 *  whose schema `parents` name `ask`, as `askBlockFacts` tells them. */
const ASK_CLOSING_TYPES: ReadonlySet<string> = new Set(
  compiledBlockSchema.types
    .filter((type) => type.parents?.includes("ask") === true)
    .map((type) => type.name)
);

/** The question of the ask block `blockId` of `tree`, at any depth, as a document of its own:
 *  every child of the block but its options list and the blocks it closes with, as the server's
 *  question of an ask block is. Undefined where `tree` holds no such block. */
export function blockQuestionTree(
  tree: DisplayTree | undefined,
  blockId: string
): DisplayTree | undefined {
  if (tree === undefined || !Array.isArray(tree.content)) return undefined;
  const children = tree.content as DisplayTree[];
  const attrs = tree.attrs as { readonly blockId?: unknown } | undefined;
  if (tree.type === "ask" && attrs?.blockId === blockId) {
    let end = children.length;
    while (end > 0 && ASK_CLOSING_TYPES.has(children[end - 1].type)) end -= 1;
    const content = children.slice(0, end).filter((child) => child.type !== "bullet_list");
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
