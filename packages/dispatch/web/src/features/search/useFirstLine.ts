import { useQuery } from "@tanstack/react-query";

import { api } from "../../api/client";
import { type RunContext, wireContext } from "../going/plan-card/run-api";
import type { NextStep } from "./next-step";

export type FirstLine = NextStep | "file";

export const LINE_DEADLINE_MS = 2_000;

type LineAnswer = { readonly line: FirstLine; readonly decided: boolean };

function askedLine(words: string, context: RunContext): Promise<LineAnswer | null> {
  return api
    .nameGoingLine({ context: wireContext(context), words }, { deadlineMs: LINE_DEADLINE_MS })
    .then(
      (answer) => ({ decided: answer.decided, line: answer.line }),
      () => null
    );
}

// The line of words that follow on in a conversation: the server's first line for them, as for
// first words. A question, or words that only name a thing, run as Ask, so that no change planner
// answers them. A change or new issues run as Do, and so do words whose line the server could not
// read in time.
export function followUpLine(words: string, context: RunContext): Promise<"ask" | "do"> {
  return askedLine(words, context).then((answer) =>
    answer?.decided === true && (answer.line === "ask" || answer.line === "search") ? "ask" : "do"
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
}): FirstLine | undefined {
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
  return asks && answer != null ? answer.line : undefined;
}
