import { useQueries, useQuery } from "@tanstack/react-query";
import { type ReactNode, useMemo } from "react";

import { issueCoverageQuery, issueQuery, whoAmIQuery } from "../../api/queries";
import type { Comment } from "../../api/types";
import { decisionChangesQuery } from "../dashboard/useWaitingItems";
import { issueDecisionsQuery } from "../doc/spec-marks";
import {
  DecisionsPanel,
  type DecisionsPanelProps,
  type DecisionsPartsWords,
} from "../issue/DecisionsPanel";
import type { DecisionPartRules } from "../issue/decision-parts";
import { EVENT_FRESH } from "../refs/reference-queries";
import { changeDocumentIds, decisionChanges, inReviewList } from "./decision-review";
import { DECISIONS_WORDS } from "./page-words";
import { coverageStatements } from "./statement-rules";

const PART_WORDS: DecisionsPartsWords = {
  agents: (count) =>
    `${count} ${count === 1 ? DECISIONS_WORDS.agents_one : DECISIONS_WORDS.agents_many}`,
  open_questions: DECISIONS_WORDS.parts.open_questions,
  others: DECISIONS_WORDS.parts.others,
  review: DECISIONS_WORDS.parts.review,
  yours: DECISIONS_WORDS.parts.yours,
};

interface ChangeComments {
  readonly comments: readonly Comment[] | undefined;
  readonly pending: boolean;
}

function changeComments(
  answers: readonly { readonly data: readonly Comment[] | undefined; readonly isPending: boolean }[]
): ChangeComments {
  return {
    comments: answers.some((answer) => answer.data === undefined)
      ? undefined
      : answers.flatMap((answer) => answer.data ?? []),
    pending: answers.some((answer) => answer.isPending),
  };
}

export function DecisionsPartsPanel(props: DecisionsPanelProps): ReactNode {
  const { issueKey } = props;
  const whoAmI = useQuery({ ...whoAmIQuery(), ...EVENT_FRESH });
  const issue = useQuery({ ...issueQuery(issueKey, true), ...EVENT_FRESH });
  const decisionsRead = useQuery({ ...issueDecisionsQuery(issueKey, true), ...EVENT_FRESH });
  const decisions = decisionsRead.data;
  const coverage = useQuery({ ...issueCoverageQuery(issueKey, true), ...EVENT_FRESH });
  const documents = useMemo(
    () => (issue.data === undefined ? [] : [...changeDocumentIds(issue.data, decisions)]),
    [decisions, issue.data]
  );
  const changes = useQueries({
    combine: changeComments,
    queries: documents.map((artifact) => ({
      ...decisionChangesQuery(issueKey, artifact),
      ...EVENT_FRESH,
    })),
  });
  const reader = whoAmI.data?.login;
  const rules = useMemo((): DecisionPartRules => {
    const read = issue.data;
    const changed =
      read === undefined
        ? new Map<string, Comment>()
        : decisionChanges(decisions, changes.comments, read, undefined);
    const isStatement = read === undefined ? () => false : coverageStatements(read, coverage.data);
    return {
      changeOf: (entry) => {
        const change = changed.get(entry.ref);
        return change === undefined ? undefined : { at: change.created_at, by: change.author.id };
      },
      inReview: (entry) => inReviewList(entry, isStatement, changed.has(entry.ref)),
      reader,
      restsOnStatement: (entry) =>
        (entry.shaped ?? []).some((link) => link.to.ref !== undefined && isStatement(link.to.ref)),
    };
  }, [changes.comments, coverage.data, decisions, issue.data, reader]);
  const ready =
    !whoAmI.isPending &&
    !issue.isPending &&
    !decisionsRead.isPending &&
    !coverage.isPending &&
    !changes.pending;
  return <DecisionsPanel {...props} parts={{ ready, rules, words: PART_WORDS }} />;
}
