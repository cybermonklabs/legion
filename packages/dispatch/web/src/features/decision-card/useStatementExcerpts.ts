import type { DecisionEntry } from "@legion/contracts";
import { useMemo } from "react";
import { useStateNow } from "../../api/page-error";
import { referenceTargetsQuery } from "../../api/queries";
import type { QueryErrorProps } from "../../components/QueryError";
import { blockStatement } from "../refs/block-reference";
import { useReferenceTargets } from "../refs/useReferenceTargets";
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
  const targetsQuery = referenceTargetsQuery(references);
  const stateNow = useStateNow(targetsQuery.queryKey);
  const { data, read, state } = useReferenceTargets(targetsQuery);
  const { error } = state;
  const targets = data?.targets;
  const statementOf = useMemo(() => {
    const named = new Map((targets ?? []).map((target) => [target.ref, target]));
    return (reference: string): StatementWords => {
      const target = named.get(reference);
      if (target === undefined || target.gone) return NO_WORDS;
      return blockStatement({ text: target.name, text_tree: target.text_tree });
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
