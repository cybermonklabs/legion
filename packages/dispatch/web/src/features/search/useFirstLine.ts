import { useQuery } from "@tanstack/react-query";

import { api } from "../../api/client";
import { type RunContext, wireContext } from "../going/plan-card/run-api";
import type { NextStep } from "./next-step";

export type FirstLine = NextStep | "file";

export const LINE_DEADLINE_MS = 2_000;

type LineAnswer = {
  readonly line: FirstLine;
  readonly decided: boolean;
  readonly fileSecond: boolean;
};

export type ReadLine = { readonly line: FirstLine; readonly fileSecond: boolean };

function askedLine(words: string, context: RunContext): Promise<LineAnswer | null> {
  return api
    .nameGoingLine({ context: wireContext(context), words }, { deadlineMs: LINE_DEADLINE_MS })
    .then(
      (answer) => ({
        decided: answer.decided,
        fileSecond: answer.file_second === true,
        line: answer.line,
      }),
      () => null
    );
}

export function useFirstLine({
  asks,
  context,
  paused,
  words,
}: {
  readonly asks: boolean;
  readonly context: RunContext;
  readonly paused: boolean;
  readonly words: string;
}): ReadLine | undefined {
  const answer = useQuery({
    enabled: asks && paused,
    gcTime: Number.POSITIVE_INFINITY,
    queryFn: () => askedLine(words, context),
    queryKey: [
      "going-line",
      words,
      context.path,
      context.project,
      context.issue,
      context.blocks.join(" "),
      context.selection,
    ],
    refetchOnReconnect: false,
    refetchOnWindowFocus: false,
    retry: false,
    staleTime: (query) => (query.state.data?.decided === false ? 0 : Number.POSITIVE_INFINITY),
  }).data;
  return asks && answer != null ? { fileSecond: answer.fileSecond, line: answer.line } : undefined;
}
