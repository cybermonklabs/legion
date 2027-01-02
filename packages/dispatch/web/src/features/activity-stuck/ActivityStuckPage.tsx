import { useQuery } from "@tanstack/react-query";
import type { ReactNode } from "react";

import { LoadingLine } from "../../components/LoadingLine";
import { QueryError } from "../../components/QueryError";
import { textMutedOnCanvas } from "../../theme/classes";
import { borderDefault, textSecondaryOnCanvas } from "../../theme/shell-classes";
import { ActivityShell } from "../activity-shell/ActivityShell";
import { type ActivityScope, useActivityScope } from "../activity-shell/activity-address";
import { StuckList } from "./StuckList";
import type { ActivityStuckAnswer, StuckFacts } from "./stuck-answer";
import { groupWeight, stuckGroups } from "./stuck-groups";
import { stuckQuery } from "./stuck-read";
import {
  clockWords,
  countWords,
  hoursWords,
  NOTHING_STUCK,
  STUCK_LOADING,
  STUCK_READ_FAILED,
  WHAT_IS_MISSING,
} from "./stuck-words";

function missingOf(answer: ActivityStuckAnswer): string[] {
  return [...(answer.stuck?.notes ?? []), answer.total_unknown?.detail ?? ""].filter(
    (note) => note !== ""
  );
}

function CountLine({ answer }: { readonly answer: ActivityStuckAnswer }): ReactNode {
  const facts = answer.stuck ?? null;
  if (facts === null) return null;
  const { agents_at_work, finished, issues, merged, pulls } = facts.counts;
  const missing = missingOf(answer);
  return (
    <p
      className={`flex flex-wrap items-center gap-x-2 text-xs md:text-sm ${textSecondaryOnCanvas}`}
    >
      <span>
        {issues} issues, {finished} finished today
      </span>
      <span aria-hidden="true">·</span>
      <span>
        {pulls} open pull requests, {merged} merged today
      </span>
      <span aria-hidden="true">·</span>
      <span>{agents_at_work} agents at work</span>
      {missing.length === 0 ? null : (
        <details className="inline">
          <summary
            aria-label={WHAT_IS_MISSING}
            className={`inline cursor-pointer text-xs ${textMutedOnCanvas}`}
          >
            ?
          </summary>
          <span className={`ml-2 text-xs ${textMutedOnCanvas}`}>{missing.join(" · ")}</span>
        </details>
      )}
    </p>
  );
}

function StuckHead({
  answer,
  facts,
}: {
  readonly answer: ActivityStuckAnswer;
  readonly facts: StuckFacts;
}): ReactNode {
  return (
    <div className={`flex flex-wrap items-baseline gap-x-3 border-b pb-2 ${borderDefault}`}>
      <h1 className="text-xl font-semibold">
        {countWords(facts.lines, answer.total !== null)} stuck
      </h1>
      <span className={`text-sm ${textMutedOnCanvas}`}>
        nothing moved for {hoursWords(facts.inactivity_ms)}
      </span>
      <span className={`ml-auto text-sm ${textMutedOnCanvas}`}>
        Data from {clockWords(facts.as_of)}
      </span>
    </div>
  );
}

function StuckWork({ scope }: { readonly scope: ActivityScope }): ReactNode {
  const read = useQuery(stuckQuery(scope));
  if (read.isPending) return <LoadingLine>{STUCK_LOADING}</LoadingLine>;
  if (read.isError) {
    return (
      <QueryError
        error={read.error}
        message={`${STUCK_READ_FAILED} ${read.error.message}`}
        onRetry={() => read.refetch()}
        retrying={read.isFetching}
      />
    );
  }
  const answer = read.data;
  const facts = answer.stuck ?? null;
  const groups = stuckGroups(answer.items);
  const held = groups.reduce((count, group) => count + groupWeight(group), 0);
  return (
    <>
      {facts === null ? null : <StuckHead answer={answer} facts={facts} />}
      <div className="mt-2">
        <CountLine answer={answer} />
      </div>
      {held === 0 ? <p className="mt-6 text-sm">{NOTHING_STUCK}</p> : null}
      {facts === null ? null : <StuckList asOf={facts.as_of} groups={groups} />}
    </>
  );
}

export function ActivityStuckPage(): ReactNode {
  const [scope] = useActivityScope();
  return (
    <ActivityShell view="stuck">
      <StuckWork scope={scope} />
    </ActivityShell>
  );
}
