import { useQueries, useQuery } from "@tanstack/react-query";
import { type ReactNode, useMemo, useState } from "react";

import { isReadRefusal } from "../../api/client";
import { legionIssueQuery } from "../../api/legion-issue";
import {
  handoffsQuery,
  issueCoverageQuery,
  issueOpenAsksQuery,
  issueQuery,
  standingResultsQuery,
  whoAmIQuery,
} from "../../api/queries";
import { pageHairBorder, pagePaperBg } from "../../theme/classes";
import { pageInkText } from "../../theme/shell-classes";
import { decisionHeading } from "../issue/decision-heading";
import type { TreeViewsDrawn } from "../issue/tree-counts";
import { NoTooltips } from "../issue-page/NoTooltips";
import { useWaitingWalk } from "../issue-page/waiting";
import { CachedNaming } from "../refs/agent-registry";
import { PublishedReferenceNames } from "../refs/reference-names";
import { EVENT_FRESH } from "../refs/reference-queries";
import { buildDispatchReference } from "../refs/routes";
import { Agents } from "./Agents";
import { PhaseTrack } from "./PhaseTrack";
import { Tiles } from "./ProgressTiles";
import { threadQuery } from "./ThreadItem";
import { useDashboardNames } from "./useDashboardNames";
import { useWaitingItems } from "./useWaitingItems";
import { type DashboardPage, WAITING_STEP, WaitingList } from "./WaitingList";

export interface DashboardTabProps {
  readonly active?: boolean;
  readonly issueKey: string;
  readonly page: DashboardPage;
  readonly views?: TreeViewsDrawn;
}

function threadReads(
  answers: readonly {
    readonly data: readonly string[] | undefined;
    readonly isPending: boolean;
  }[]
) {
  return {
    pending: answers.some((answer) => answer.isPending),
    texts: answers.flatMap((answer) => answer.data ?? []),
  };
}

const RESULTS_JUST_READ_MS = 10_000;

export default function DashboardTab({
  active = true,
  issueKey,
  page,
  views = "today",
}: DashboardTabProps): ReactNode {
  const trees = page === "new";
  const issue = useQuery({ ...issueQuery(issueKey, trees), ...EVENT_FRESH });
  const readableIssue = isReadRefusal(issue.error) ? undefined : issue.data;
  const legion = useQuery(legionIssueQuery(issueKey)).data;
  const handoffs = useQuery({ ...handoffsQuery(issueKey), ...EVENT_FRESH }).data;
  const viewer = useQuery({ ...whoAmIQuery(), ...EVENT_FRESH });
  const asks = useQuery({ ...issueOpenAsksQuery(issueKey), ...EVENT_FRESH });
  const results = useQuery({
    ...standingResultsQuery(issueKey, false),
    ...EVENT_FRESH,
    enabled: active,
    refetchOnMount: ({ state }) => Date.now() - state.dataUpdatedAt > RESULTS_JUST_READ_MS,
    staleTime: 0,
  });
  const coverage = useQuery({ ...issueCoverageQuery(issueKey, trees), ...EVENT_FRESH });
  const { items, loaded } = useWaitingItems(issueKey, { trees });
  const [drawn, setDrawn] = useState(WAITING_STEP);
  const walkRoot = useWaitingWalk({
    active: active && page === "new",
    drawn,
    items,
    loaded,
    setDrawn,
    step: WAITING_STEP,
  });
  const shownThreads = items
    .slice(0, drawn)
    .flatMap((item) => (item.kind === "thread" ? [item.row] : []));
  const threads = useQueries({
    queries: shownThreads.map((row) => threadQuery(row)),
    combine: threadReads,
  });
  const texts = useMemo(
    () => [
      ...items.flatMap((item) => {
        switch (item.kind) {
          case "question":
          case "approval":
            return [
              item.ask.question,
              ...(item.ask.options ?? []).flatMap((option) => [
                option.label,
                option.description ?? "",
              ]),
            ];
          case "decision":
            return [decisionHeading(item.decision), item.decision.text];
          default:
            return [];
        }
      }),
      ...threads.texts,
    ],
    [items, threads.texts]
  );
  const references = useMemo(
    () => [
      ...items.flatMap((item) =>
        item.kind === "decision"
          ? (item.decision.shaped ?? []).flatMap((link) =>
              link.to.ref === undefined ? [] : [link.to.ref]
            )
          : []
      ),
      ...(coverage.data?.requirements ?? []).map((statement) => statement.ref),
      ...(results.data?.checks ?? []).map((check) => check.ref),
      ...(readableIssue?.children ?? []).map((child) =>
        buildDispatchReference({ key: child.key, kind: "issue" })
      ),
      ...(asks.data ?? []).map((ask) =>
        buildDispatchReference({ id: ask.id, key: issueKey, kind: "ask" })
      ),
    ],
    [asks.data, coverage.data, issueKey, items, readableIssue, results.data]
  );
  const names = useDashboardNames(readableIssue, {
    references,
    settled: loaded && results.data !== undefined && !threads.pending,
    texts,
  });
  return (
    <CachedNaming.Provider value={true}>
      <NoTooltips>
        <PublishedReferenceNames published={names.published}>
          <div
            className={`space-y-6 rounded-lg border p-4 ${pageHairBorder} ${pagePaperBg} ${pageInkText}`}
            data-dashboard={trees ? "" : undefined}
            ref={walkRoot}
          >
            <PhaseTrack handoffs={handoffs ?? undefined} issueKey={issueKey} legion={legion} />
            <WaitingList
              active={active}
              drawn={drawn}
              issue={readableIssue}
              items={loaded ? items : undefined}
              names={names}
              onMore={() => setDrawn((count) => count + WAITING_STEP)}
              page={page}
              viewer={viewer.data?.login}
            />
            {readableIssue === undefined || !loaded ? null : (
              <Tiles
                asks={asks.data}
                coverage={coverage.data}
                issue={readableIssue}
                results={results.data}
                viewer={viewer.data?.login}
                views={views}
              />
            )}
            {loaded ? <Agents legion={legion} /> : null}
          </div>
        </PublishedReferenceNames>
      </NoTooltips>
    </CachedNaming.Provider>
  );
}
