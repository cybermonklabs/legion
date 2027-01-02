import { useQuery } from "@tanstack/react-query";

import { api } from "../../api/client";
import { type RunContext, wireContext } from "../going/plan-card/run-api";
export type FirstLine = "ask" | "do" | "file" | "search";

export const LINE_DEADLINE_MS = 500;

type LineAnswer = {
  readonly line: FirstLine;
  readonly decided: boolean;
  readonly fileSecond: boolean;
};

export type ReadLine = {
  readonly deciding: boolean;
  readonly fileSecond: boolean;
  readonly line: FirstLine;
};

const UNDECIDED: ReadLine = { deciding: true, fileSecond: false, line: "ask" };

const NOT_ANSWERED: ReadLine = { deciding: false, fileSecond: false, line: "ask" };

function askedLine(words: string, context: RunContext): Promise<LineAnswer | null> {
  const answer = api.nameGoingLine({ context: wireContext(context), words }).then(
    (named) => ({
      decided: named.decided,
      fileSecond: named.file_second === true,
      line: named.line,
    }),
    () => null
  );
  const late = new Promise<null>((resolve) => {
    window.setTimeout(() => resolve(null), LINE_DEADLINE_MS);
  });
  return Promise.race([answer, late]);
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
  if (!asks) return undefined;
  if (answer === undefined) return UNDECIDED;
  if (answer === null) return NOT_ANSWERED;
  return { deciding: false, fileSecond: answer.fileSecond, line: answer.line };
}
