import { useQuery } from "@tanstack/react-query";
import { useMemo } from "react";

import { readerOf } from "../../api/read-purpose";
import type { CitedBlock } from "./citation-label";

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
  // ArtifactBlock ranges index UTF-8 bytes, not JavaScript's UTF-16 string units.
  const bytes = new TextEncoder().encode(markdown);
  const lines = new TextDecoder().decode(bytes.subarray(block.from, block.to)).split("\n");
  // The opener's range starts after its container prefix; the closing line still carries it.
  const prefix = lines.at(-1)?.match(/^([ \t>]*):{3,}[ \t]*$/)?.[1];
  if (prefix === undefined) return undefined;
  const body = lines.slice(1, -1).map((line) => {
    if (line.startsWith(prefix)) return line.slice(prefix.length);
    return line === prefix.trimEnd() ? "" : line;
  });
  const end = body.findIndex((line) => /^(?:[-*+] |:{3,})/.test(line));
  const question = (end < 0 ? body : body.slice(0, end)).join("\n").trim();
  return question === "" ? undefined : question;
}

/** The question of a decision block's ask with its writer's marks, for the Inbox's card and the
 *  margin's: read from the block's document, which the
 *  page reads once for every card of it. Undefined for an ask that is no decision block, and
 *  until the document is read, when the card shows the ask's own question. */
export function useBlockQuestion(ask: {
  readonly block_id?: string | null;
  readonly block_artifact?: { readonly id: string } | null;
}): string | undefined {
  const artifactId = ask.block_artifact?.id;
  const blockId = ask.block_id ?? undefined;
  const text = useQuery({
    enabled: artifactId !== undefined && blockId !== undefined,
    queryFn: (context) => readerOf(context).getArtifactTextWithBlocks(artifactId ?? ""),
    queryKey: ["artifact", artifactId, "text-with-blocks"],
  }).data;
  return useMemo(() => {
    if (text === undefined || blockId === undefined) return undefined;
    return blockQuestionMarkdown(text.markdown, text.blocks ?? [], blockId);
  }, [text, blockId]);
}
