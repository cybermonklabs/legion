import { useQueries, useQuery } from "@tanstack/react-query";
import { type ReactNode, useEffect, useMemo, useRef, useState } from "react";
import { useLocation } from "react-router-dom";

import { legionIssueQuery } from "../../api/legion-issue";
import {
  handoffsQuery,
  issueCoverageQuery,
  issueQuery,
  issueResultsQuery,
  whoAmIQuery,
} from "../../api/queries";
import { pageHairBorder, pagePaperBg } from "../../theme/classes";
import { pageInkText } from "../../theme/shell-classes";
import { placeInView } from "../doc/readers-place";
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
import { openAsksQuery, useWaitingItems } from "./useWaitingItems";
import { type DashboardPage, WAITING_STEP, WaitingList } from "./WaitingList";
import { asksWaitingInView } from "./waiting-in-view";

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
  const asks = useQuery({ ...openAsksQuery(issueKey), ...EVENT_FRESH });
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
  // The header's press of "Waiting on you · N" opens this tab with its list in view: once the list
  // has drawn, it is scrolled to the top of the window, where the page's column scrolls (at 390 px
  // the list stands below the phase track), once for each such navigation (plan PR 5 row 12).
  const location = useLocation();
  const waitingList = useRef<HTMLElement>(null);
  const scrolledFor = useRef<string | null>(null);
  useEffect(() => {
    if (!loaded || !asksWaitingInView(location.state) || scrolledFor.current === location.key) {
      return;
    }
    scrolledFor.current = location.key;
    if (waitingList.current !== null) placeInView(waitingList.current, { block: "start" });
  }, [loaded, location.key, location.state]);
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
              ref={waitingList}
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
