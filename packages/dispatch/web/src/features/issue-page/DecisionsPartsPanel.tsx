import type { CommentWithTrees } from "@legion/contracts";
import { useQueries, useQuery } from "@tanstack/react-query";
import { createContext, type ReactNode, useContext, useMemo } from "react";
import { issueCoverageQuery, issueQuery, whoAmIQuery } from "../../api/queries";
import { decisionChangesQuery } from "../dashboard/useWaitingItems";
import { issueDecisionsQuery } from "../doc/spec-marks";
import type {
  DecisionBesideProps,
  DecisionPartRules,
  DecisionsPartsSourceProps,
  DecisionsPartsWords,
} from "../issue/issue-frame";
import { commentThreads, type Thread } from "../margin/useMarginItems";
import { EVENT_FRESH } from "../refs/reference-queries";
import { DecisionChangeThread } from "./DecisionChangeThread";
import { DecisionReadings } from "./DecisionReadings";
import { changeDocumentIds, decisionChanges, inReviewList } from "./decision-review";
import { DECISIONS_WORDS } from "./page-words";
import { coverageStatements } from "./statement-rules";

const BESIDE_DECISION =
  "grid min-w-0 gap-y-2 @min-[960px]/view:grid-cols-[minmax(0,3fr)_minmax(0,2fr)] @min-[960px]/view:gap-x-8";

const PART_WORDS: DecisionsPartsWords = {
  agents: (count) =>
    `${count} ${count === 1 ? DECISIONS_WORDS.agents_one : DECISIONS_WORDS.agents_many}`,
  open_questions: DECISIONS_WORDS.parts.open_questions,
  others: DECISIONS_WORDS.parts.others,
  review: DECISIONS_WORDS.parts.review,
  yours: DECISIONS_WORDS.parts.yours,
};

interface ChangeComments {
  readonly comments: readonly CommentWithTrees[] | undefined;
  readonly pending: boolean;
}

function changeComments(
  answers: readonly {
    readonly data: readonly CommentWithTrees[] | undefined;
    readonly isPending: boolean;
  }[]
): ChangeComments {
  return {
    comments: answers.some((answer) => answer.data === undefined)
      ? undefined
      : answers.flatMap((answer) => answer.data ?? []),
    pending: answers.some((answer) => answer.isPending),
  };
}

interface BesideRead {
  readonly artifacts: readonly { readonly id: string; readonly slug: string }[] | undefined;
  readonly changed: ReadonlyMap<string, CommentWithTrees>;
  readonly isClosed: boolean;
  readonly issueKey: string;
  readonly threads: readonly Thread[];
}

const BesideReads = createContext<BesideRead | undefined>(undefined);

function DecisionBeside({ children, entry }: DecisionBesideProps): ReactNode {
  const read = useContext(BesideReads);
  const change = entry.replaced ? undefined : read?.changed.get(entry.ref);
  const thread = read?.threads.find((one) => one.key === change?.id);
  const card = <DecisionReadings entry={entry}>{children}</DecisionReadings>;
  if (read === undefined || thread === undefined) return card;
  const slug = read.artifacts?.find((one) => one.id === thread.anchor?.artifact_id)?.slug;
  return (
    <div className="@container/view">
      <div className={BESIDE_DECISION}>
        {card}
        <div className="min-w-0" data-decision-change-thread={thread.key}>
          <DecisionChangeThread
            artifactSlug={slug}
            isClosed={read.isClosed}
            issueKey={read.issueKey}
            thread={thread}
          />
        </div>
      </div>
    </div>
  );
}

export function DecisionsPartsPanel({ children, issueKey }: DecisionsPartsSourceProps): ReactNode {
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
  const changed = useMemo(
    () =>
      issue.data === undefined
        ? new Map<string, CommentWithTrees>()
        : decisionChanges(decisions, changes.comments, issue.data),
    [changes.comments, decisions, issue.data]
  );
  const threads = useMemo(() => commentThreads(changes.comments ?? []), [changes.comments]);
  const rules = useMemo((): DecisionPartRules => {
    const read = issue.data;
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
  }, [changed, coverage.data, issue.data, reader]);
  const isClosed = (issue.data?.closed_at ?? null) !== null;
  const artifacts = issue.data?.artifacts ?? undefined;
  const beside = useMemo(
    (): BesideRead => ({ artifacts, changed, isClosed, issueKey, threads }),
    [artifacts, changed, isClosed, issueKey, threads]
  );
  const ready =
    !whoAmI.isPending &&
    !issue.isPending &&
    !decisionsRead.isPending &&
    !coverage.isPending &&
    !changes.pending;
  return (
    <BesideReads.Provider value={beside}>
      {children({ Beside: DecisionBeside, ready, rules, words: PART_WORDS })}
    </BesideReads.Provider>
  );
}
