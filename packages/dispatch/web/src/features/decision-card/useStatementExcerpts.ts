import { keepPreviousData, useQuery } from "@tanstack/react-query";
import { useMemo } from "react";

import { referenceTargetsQuery } from "../../api/queries";
import type { DecisionEntry } from "../../api/types";
import type { QueryErrorProps } from "../../components/QueryError";
import { blockExcerpt } from "../refs/block-reference";
import { EVENT_FRESH } from "../refs/reference-queries";
import type { StatementWords } from "./adapters";

const NO_WORDS: StatementWords = {};

export interface StatementExcerpts {
  readonly failure: Omit<QueryErrorProps, "message"> | undefined;
  readonly statementOf: (reference: string) => StatementWords;
}

export function useStatementExcerpts(
  decisions: readonly Pick<DecisionEntry, "shaped">[] | null | undefined
): StatementExcerpts {
  const references = useMemo(
    () =>
      (decisions ?? []).flatMap((decision) =>
        (decision.shaped ?? []).flatMap((link) =>
          link.to.block_id === undefined || link.to.text !== undefined || link.to.ref === undefined
            ? []
            : [link.to.ref]
        )
      ),
    [decisions]
  );
  const read = useQuery({
    ...referenceTargetsQuery(references),
    ...EVENT_FRESH,
    placeholderData: keepPreviousData,
  });
  const targets = read.data?.targets;
  const statementOf = useMemo(() => {
    const named = new Map((targets ?? []).map((target) => [target.ref, target]));
    return (reference: string): StatementWords => {
      const target = named.get(reference);
      if (target === undefined || target.gone) return NO_WORDS;
      const { tree, words } = blockExcerpt({ text: target.name, text_tree: target.text_tree });
      return { text: words, text_tree: tree };
    };
  }, [targets]);
  return {
    failure: read.isError
      ? { error: read.error, onRetry: () => read.refetch(), retrying: read.isFetching }
      : undefined,
    statementOf,
  };
}
