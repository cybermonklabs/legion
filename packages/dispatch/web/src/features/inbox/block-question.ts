import type { ArtifactText } from "@legion/contracts";
import { useQuery } from "@tanstack/react-query";
import { useCallback } from "react";
import { api } from "../../api/client";
import type { CitedBlock } from "./citation-label";

export function blockQuestionMarkdown(
  markdown: string,
  blocks: readonly CitedBlock[],
  blockId: string
): string | undefined {
  const block = blocks.find((candidate) => candidate.id === blockId && candidate.type === "ask");
  if (block === undefined) return undefined;
  const bytes = new TextEncoder().encode(markdown);
  const lines = new TextDecoder().decode(bytes.subarray(block.from, block.to)).split("\n");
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

interface BlockQuestionAsk {
  readonly block_id?: string | null;
  readonly block_artifact?: { readonly id: string } | null;
}

export function blockQuestionKey(
  artifactId: string | undefined
): readonly [string, string | undefined, string] {
  return ["artifact", artifactId, "text-with-blocks"];
}

interface BlockQuestionRead {
  enabled: boolean;
  queryFn: () => Promise<ArtifactText>;
  queryKey: ReturnType<typeof blockQuestionKey>;
}

function blockQuestionRead(ask: BlockQuestionAsk): BlockQuestionRead {
  const artifactId = ask.block_artifact?.id;
  return {
    enabled: artifactId !== undefined && ask.block_id != null,
    queryFn: () => api.getArtifactTextWithBlocks(artifactId ?? ""),
    queryKey: blockQuestionKey(artifactId),
  };
}

export function useBlockQuestion(ask: BlockQuestionAsk): string | undefined {
  const blockId = ask.block_id ?? undefined;
  const select = useCallback(
    (text: ArtifactText) =>
      blockId === undefined
        ? undefined
        : blockQuestionMarkdown(text.markdown, text.blocks ?? [], blockId),
    [blockId]
  );
  return useQuery({ ...blockQuestionRead(ask), select }).data;
}

export function useBlockQuestionHeld(ask: BlockQuestionAsk): boolean {
  const read = blockQuestionRead(ask);
  const { isFetched } = useQuery(read);
  return read.enabled && !isFetched;
}
