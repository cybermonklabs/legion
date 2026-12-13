import { useQuery } from "@tanstack/react-query";
import { useEffect } from "react";

import { api } from "../../api/client";
import { useLoadedMarkdownEngine } from "../refs/engine-state";
import { type MarkdownEngine, warmMarkdownRenderer } from "../refs/markdown-engine";
import { syntaxRoot } from "../refs/syntax-tree";
import type { CitedBlock } from "./citation-label";

/** The question of the decision block `blockId` of `markdown` as the document holds it: the
 *  block's paragraphs before its options, with the marks its writer gave them, which the ask's
 *  own question - the block's plain text - leaves out. The block's text is where the document's
 *  blocks say it runs, and what in it is the question is read by the one parser (`engine`): the
 *  block's content up to its options' list or a block typed inside it. Undefined where the
 *  document holds no such block, or the block no question. */
export function blockQuestionMarkdown(
  engine: MarkdownEngine,
  markdown: string,
  blocks: readonly CitedBlock[],
  blockId: string
): string | undefined {
  const block = blocks.find((candidate) => candidate.id === blockId && candidate.type === "ask");
  if (block === undefined) return undefined;
  const text = markdown.slice(block.from, block.to);
  const tree = engine.syntax(text);
  const ask = tree === undefined ? undefined : syntaxRoot(tree).children?.[0];
  if (ask?.type !== "containerDirective") return undefined;
  const content = ask.children ?? [];
  const options = content.findIndex(
    (child) => child.type === "list" || child.type === "containerDirective"
  );
  const question = options < 0 ? content : content.slice(0, options);
  const start = question[0]?.position?.start.offset;
  const end = question.at(-1)?.position?.end.offset;
  if (start === undefined || end === undefined) return undefined;
  const words = text.slice(start, end).trim();
  return words === "" ? undefined : words;
}

/** The question of a decision block's ask with its writer's marks, for the Inbox's card and the
 *  margin's: read from the block's document, which the page reads once for every card of it, by
 *  the one parser, which the document's arrival warms. Undefined for an ask that is no decision
 *  block, and until the document is read and the parser has loaded, when the card shows the ask's
 *  own question. */
export function useBlockQuestion(ask: {
  readonly block_id?: string | null;
  readonly block_artifact?: { readonly id: string } | null;
}): string | undefined {
  const artifactId = ask.block_artifact?.id;
  const blockId = ask.block_id ?? undefined;
  const text = useQuery({
    enabled: artifactId !== undefined && blockId !== undefined,
    queryFn: () => api.getArtifactTextWithBlocks(artifactId ?? ""),
    queryKey: ["artifact", artifactId, "text-with-blocks"],
  }).data;
  const engine = useLoadedMarkdownEngine();
  const read = text !== undefined && blockId !== undefined;
  useEffect(() => {
    if (read && engine === undefined) void warmMarkdownRenderer().catch(() => undefined);
  }, [engine, read]);
  if (text === undefined || blockId === undefined || engine === undefined) return undefined;
  return blockQuestionMarkdown(engine, text.markdown, text.blocks ?? [], blockId);
}
