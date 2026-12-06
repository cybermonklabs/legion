import { useQueries, useQuery } from "@tanstack/react-query";
import { type ReactNode, useMemo, useState } from "react";

import { legionIssueQuery } from "../../api/legion-issue";
import {
  handoffsQuery,
  issueAsksQuery,
  issueCoverageQuery,
  issueQuery,
  issueResultsQuery,
  whoAmIQuery,
} from "../../api/queries";
import type { IssueAskRow } from "../../api/types";
import { pagePaperBg } from "../../theme/classes";
import { pageInkText } from "../../theme/shell-classes";
import { decisionsDocumentId } from "../decision-card/change-anchor";
import { issueDecisionsQuery } from "../doc/spec-marks";
import { NoTooltips } from "../issue-page/NoTooltips";
import { useWaitingWalk } from "../issue-page/waiting";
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
  readonly issueKey: string;
  /** The page Dashboard is drawn on: today's issue page, as its first tab, or the new page, as
   *  its opening view. */
  readonly page: DashboardPage;
}

/** What the reads of the threads drawn answer, which Dashboard waits on before it asks for the
 *  names they cite: whether any is still out, and the texts each holds (`threadQuery`). One
 *  function for every render, so `useQueries` combines the answers again only when they change. */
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

/** The issue's open asks, of the asks the page reads whole (`issueAsksQuery`): Dashboard's tiles
 *  and its references name the open asks alone. The tab, its count of what waits
 *  (`useWaitingItems`) and the page share that one read, so a mount sends no read of the open
 *  asks of its own (the architect's ruling of 2026-12-04,
 *  dispatch://INFRA-6758/comment/b80ff95e-b8cb-40db-a07c-5b8c98966c66). One function for every
 *  render, so the rows it selects are kept while the read's answer stands. */
function openAsks(rows: readonly IssueAskRow[]): IssueAskRow[] {
  return rows.filter((ask) => ask.state === "open");
}

/**
 * Dashboard: one screen of where the
 * issue stands for the reader, drawn from the top as R3, R4, R6 and R7 say - the phase track,
 * what waits on the reader, the four tiles and the agents at work - inside `NoTooltips`, so its
 * words and colours are the issue page's; on today's page it carries no `data-issue-page`, and on
 * the new page it is that page's opening view (`issue-page/slots/view-dashboard.tsx`). Its text
 * is drawn with `RowText`, and the names of what that text cites come from its own batched read,
 * which it publishes into the provider the app mounts (`useDashboardNames`). It is the default
 * export a `lazy` import loads, a chunk of its own that the browser fetches only when the reader
 * opens it.
 */
export default function DashboardTab({ issueKey, page }: DashboardTabProps): ReactNode {
  const issue = useQuery({ ...issueQuery(issueKey), ...EVENT_FRESH });
  const legion = useQuery(legionIssueQuery(issueKey)).data;
  const handoffs = useQuery({ ...handoffsQuery(issueKey), ...EVENT_FRESH }).data;
  const viewer = useQuery({ ...whoAmIQuery(), ...EVENT_FRESH });
  const asks = useQuery({ ...issueAsksQuery(issueKey), ...EVENT_FRESH, select: openAsks });
  const decisions = useQuery({ ...issueDecisionsQuery(issueKey, true), ...EVENT_FRESH });
  const results = useQuery({ ...issueResultsQuery(issueKey), ...EVENT_FRESH });
  const coverage = useQuery({ ...issueCoverageQuery(issueKey), ...EVENT_FRESH });
  // The list counts and draws once each read its items come from has answered (`loaded`), so no
  // item is drawn that leaves, and no count stands, as a read lands.
  const { items, loaded } = useWaitingItems(issueKey);
  const [drawn, setDrawn] = useState(WAITING_STEP);
  // The header's count walks this list, one press after the other: it
  // is told how many items are drawn, to draw the next five when a press goes past the fifth, and
  // hands back the element that holds the list, whose items take the focus.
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
            return [item.decision.heading, item.decision.text];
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
          ? (item.decision.links ?? []).flatMap((link) =>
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
    <NoTooltips>
      <PublishedReferenceNames published={names.published}>
        {/* Dashboard draws no frame of its own: its parts stand on the page's own column, so
            the one frame a reader sees between that column and a card's words is the card's
            (step 9's review, visual issue a #8; the design's 21.2 rules 1 and 8). A panel of
            its own, 16 px and a border inside the page, nested that column a second time and,
            with the list item's frame under it, stood the words 67 px inside a 390 px window. */}
        <div className={`space-y-6 ${pagePaperBg} ${pageInkText}`} ref={walkRoot}>
          <PhaseTrack handoffs={handoffs ?? undefined} issueKey={issueKey} legion={legion} />
          <WaitingList
            decisionsDocument={decisionsDocumentId(issue.data?.artifacts, decisions.data)}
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
  );
}
