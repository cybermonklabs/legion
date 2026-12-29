import { useQuery } from "@tanstack/react-query";

import { api } from "../../api/client";
import type { RunContext } from "../going/plan-card/run-api";
import type { NextStep } from "./next-step";

export type FirstLine = NextStep | "file";

export const LINE_DEADLINE_MS = 2_000;

function askedLine(words: string, context: RunContext): Promise<FirstLine | null> {
  return api.nameGoingLine({ context, words }, { deadlineMs: LINE_DEADLINE_MS }).then(
    (answer) => answer.line,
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
}): FirstLine | undefined {
  const answer = useQuery({
    enabled: asks && paused,
    gcTime: Number.POSITIVE_INFINITY,
    queryFn: () => askedLine(words, context),
    queryKey: ["going-line", words, context.path, context.project, context.issue, context.block],
    refetchOnReconnect: false,
    refetchOnWindowFocus: false,
    retry: false,
    staleTime: Number.POSITIVE_INFINITY,
  }).data;
  return asks && answer !== null ? answer : undefined;
}
