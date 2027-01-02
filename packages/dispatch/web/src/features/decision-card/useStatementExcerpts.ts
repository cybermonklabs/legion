import type { DecisionEntry } from "@legion/contracts";
import { keepPreviousData, useQuery } from "@tanstack/react-query";
import { useMemo } from "react";
import { useReadState, useStateNow } from "../../api/page-error";
import { referenceTargetsQuery } from "../../api/queries";
import type { QueryErrorProps } from "../../components/QueryError";
import { EVENT_FRESH } from "../refs/reference-queries";
import type { StatementWords } from "./adapters";
import { blockWords } from "./block-words";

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
  const targetsQuery = referenceTargetsQuery(references);
  const { error } = useReadState(targetsQuery.queryKey);
  const stateNow = useStateNow(targetsQuery.queryKey);
  const read = useQuery({
    ...targetsQuery,
    ...EVENT_FRESH,
    placeholderData: keepPreviousData,
  });
  const targets = read.data?.targets;
  const statementOf = useMemo(() => {
    const named = new Map((targets ?? []).map((target) => [target.ref, target]));
    return (reference: string) => {
      const target = named.get(reference);
      return target === undefined || target.gone
        ? NO_WORDS
        : { text: blockWords(target.name), text_tree: target.text_tree };
    };
  }, [targets]);
  return {
    failure:
      error === undefined
        ? undefined
        : {
            error,
            onRetry: () => void read.refetch(),
            reads: [{ error: read.error, fetchStatus: read.fetchStatus, stateNow }],
          },
    statementOf,
  };
}
