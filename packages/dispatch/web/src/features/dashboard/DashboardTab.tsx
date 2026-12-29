import { useQueries, useQuery } from "@tanstack/react-query";
import { type ReactNode, useMemo, useState } from "react";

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
import { NoTooltips } from "../issue-page/NoTooltips";
import { useWaitingWalk } from "../issue-page/waiting";
import { CachedNaming } from "../refs/agent-registry";
import { PublishedReferenceNames } from "../refs/reference-names";
import { EVENT_FRESH } from "../refs/reference-target";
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

export default function DashboardTab({
  active = true,
  issueKey,
  page,
}: DashboardTabProps): ReactNode {
<<<<<<< b328596e8dd0cb850378dd4755f77488d6282131^1
  const fullIssue = page === "new";
  const issue = useQuery({ ...issueQuery(issueKey, fullIssue), ...EVENT_FRESH });
=======
  const trees = page === "new";
  const issue = useQuery({ ...issueQuery(issueKey, trees), ...EVENT_FRESH });
>>>>>>> b328596e8dd0cb850378dd4755f77488d6282131^2
  const legion = useQuery(legionIssueQuery(issueKey)).data;
  const handoffs = useQuery({ ...handoffsQuery(issueKey), ...EVENT_FRESH }).data;
  const viewer = useQuery({ ...whoAmIQuery(), ...EVENT_FRESH });
  const asks = useQuery({ ...issueOpenAsksQuery(issueKey), ...EVENT_FRESH });
  const results = useQuery({
    ...standingResultsQuery(issueKey, false),
    ...EVENT_FRESH,
    enabled: active,
    staleTime: 0,
  });
  const coverage = useQuery({ ...issueCoverageQuery(issueKey, trees), ...EVENT_FRESH });
<<<<<<< b328596e8dd0cb850378dd4755f77488d6282131^1
  const { items, loaded } = useWaitingItems(issueKey, { fullIssue, trees });
=======
  const { items, loaded } = useWaitingItems(issueKey, { fullIssue: trees, trees });
>>>>>>> b328596e8dd0cb850378dd4755f77488d6282131^2
  const [drawn, setDrawn] = useState(WAITING_STEP);
  const walkRoot = useWaitingWalk({
    active: page === "new",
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
    queries: shownThreads.map((row) => threadQuery(issueKey, row)),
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
      ...(issue.data?.children ?? []).map((child) =>
        buildDispatchReference({ key: child.key, kind: "issue" })
      ),
      ...(asks.data ?? []).map((ask) =>
        buildDispatchReference({ id: ask.id, key: issueKey, kind: "ask" })
      ),
    ],
    [asks.data, coverage.data, issue.data, issueKey, items, results.data]
  );
  const names = useDashboardNames(issue.data, {
    references,
    settled: loaded && results.data !== undefined && !threads.pending,
    texts,
  });
  return (
    <CachedNaming.Provider value={true}>
      <NoTooltips>
        <PublishedReferenceNames published={names.published}>
          <div
            className={`space-y-6 rounded-xl border p-4 md:p-5 ${pageHairBorder} ${pagePaperBg} ${pageInkText}`}
            ref={walkRoot}
          >
            <PhaseTrack handoffs={handoffs ?? undefined} issueKey={issueKey} legion={legion} />
            <WaitingList
              drawn={drawn}
              issue={issue.data}
              items={loaded ? items : undefined}
              names={names}
              onMore={() => setDrawn((count) => count + WAITING_STEP)}
              page={page}
              viewer={viewer.data?.login}
            />
            {issue.data === undefined ? null : (
              <Tiles
                asks={asks.data}
                coverage={coverage.data}
                issue={issue.data}
                results={results.data}
                viewer={viewer.data?.login}
              />
            )}
            <Agents legion={legion} />
          </div>
        </PublishedReferenceNames>
      </NoTooltips>
    </CachedNaming.Provider>
  );
}
