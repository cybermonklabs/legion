import type { IssueCoverageWordsOmitted, NarrowedCheckResults } from "@legion/contracts";
import { type QueryKey, queryOptions, useQueries, useQuery } from "@tanstack/react-query";
import { type ReactNode, useMemo, useState } from "react";

import { api } from "../../api/client";
import { legionIssueQuery } from "../../api/legion-issue";
import {
  handoffsQuery,
  issueBriefQuery,
  issueQuery,
  issueResultsQuery,
  whoAmIQuery,
} from "../../api/queries";
import type { IssueCheckResults, IssueCoverage } from "../../api/types";
import { pageHairBorder, pageInkText, pagePaperBg } from "../../theme/classes";
import { decisionsDocumentId } from "../decision-card/change-anchor";
import { issueDecisionsQuery } from "../doc/spec-marks";
import { NoTooltips } from "../issue-page/NoTooltips";
import type { PageIssue } from "../issue-page/slot-props";
import type { ViewRead } from "../issue-page/view-reads";
import { useWaitingWalk } from "../issue-page/waiting";
import { PublishedReferenceNames } from "../refs/reference-names";
import { EVENT_FRESH } from "../refs/reference-target";
import { buildDispatchReference } from "../refs/routes";
import { Agents } from "./Agents";
import { PhaseTrack } from "./PhaseTrack";
import { Tiles } from "./ProgressTiles";
import { threadQuery } from "./ThreadItem";
import { useDashboardNames } from "./useDashboardNames";
import { openAsksQuery, useWaitingItems, wholeCoverageRead } from "./useWaitingItems";
import { type DashboardPage, WAITING_STEP, WaitingList } from "./WaitingList";

export interface DashboardTabProps {
  readonly issueKey: string;
  /** The page Dashboard is drawn on: today's issue page, as its first tab, or the new page, as
   *  its opening view. */
  readonly page: DashboardPage;
  /** The reads of the results and the coverage the tiles and the list count: on the new page the
   *  view's own (`features/issue-page/view-reads.ts`, dispatch://INFRA-6679 K1, K8), which on
   *  Dashboard's address are the results with their standing fields alone and no check's words,
   *  and the coverage without the requirements' words, so Dashboard sends no read its view does
   *  not. With none, the whole results and the whole coverage, as on `main`. */
  readonly reads?: DashboardReads;
}

/** The results and the coverage as a view reads them, whole or narrowed (`DashboardTabProps`). */
export interface DashboardReads {
  readonly coverage: ViewRead<IssueCoverage | IssueCoverageWordsOmitted>;
  readonly results: ViewRead<IssueCheckResults | NarrowedCheckResults>;
}

/** The whole results (`issueResultsQuery`, under its key) as a read of `DashboardReads`' shape:
 *  what Dashboard reads where its page names no read of its own. */
function wholeResultsRead(key: string): DashboardReads["results"] {
  const queryKey: QueryKey = issueResultsQuery(key).queryKey;
  return queryOptions<IssueCheckResults | NarrowedCheckResults>({
    queryFn: () => api.getIssueResults(key),
    queryKey,
  });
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
 * Dashboard (dispatch://INFRA-5702/spec#b-r-today-tab, #b-r-new-page): one screen of where the
 * issue stands for the reader, drawn from the top as R3, R4, R6 and R7 say - the phase track,
 * what waits on the reader, the four tiles and the agents at work - inside `NoTooltips`, so its
 * words and colours are the issue page's; on today's page it carries no `data-issue-page`, and on
 * the new page it is that page's opening view (`issue-page/slots/view-dashboard.tsx`). Its text
 * is drawn with `RowText`, and the names of what that text cites come from its own batched read,
 * which it publishes into the provider the app mounts (`useDashboardNames`). It is the default
 * export a `lazy` import loads, a chunk of its own that the browser fetches only when the reader
 * opens it.
 */
export default function DashboardTab({ issueKey, page, reads }: DashboardTabProps): ReactNode {
  // The issue as the page it is drawn on reads it: the new page holds the brief read
  // (dispatch://INFRA-6679 K2), today's page the whole one, so each shares the read its page
  // already made and neither sends a second.
  const whole = useQuery({ ...issueQuery(issueKey), ...EVENT_FRESH, enabled: page !== "new" });
  const brief = useQuery({
    ...issueBriefQuery(issueKey),
    ...EVENT_FRESH,
    enabled: page === "new",
  });
  const issue: { data: PageIssue | undefined } = page === "new" ? brief : whole;
  const legion = useQuery(legionIssueQuery(issueKey)).data;
  const handoffs = useQuery({ ...handoffsQuery(issueKey), ...EVENT_FRESH }).data;
  const viewer = useQuery({ ...whoAmIQuery(), ...EVENT_FRESH });
  const asks = useQuery({ ...openAsksQuery(issueKey), ...EVENT_FRESH });
  const decisions = useQuery({ ...issueDecisionsQuery(issueKey, true), ...EVENT_FRESH });
  const results = useQuery({ ...(reads?.results ?? wholeResultsRead(issueKey)), ...EVENT_FRESH });
  const coverage = useQuery({
    ...(reads?.coverage ?? wholeCoverageRead(issueKey)),
    ...EVENT_FRESH,
  });
  // The list counts and draws once each read its items come from has answered (`loaded`), so no
  // item is drawn that leaves, and no count stands, as a read lands.
  const { items, loaded } = useWaitingItems(
    issueKey,
    page === "new" ? "brief" : "whole",
    reads?.coverage
  );
  const [drawn, setDrawn] = useState(WAITING_STEP);
  // The header's count walks this list, one press after the other (dispatch://INFRA-3940 R5): it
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
  // The items the list draws, one value for as long as it draws the same, so what the page
  // reads of them is asked for once and not again at every render.
  const shown = useMemo(() => items.slice(0, drawn), [drawn, items]);
  const shownThreads = shown.flatMap((item) => (item.kind === "thread" ? [item.row] : []));
  const threads = useQueries({
    queries: shownThreads.map((row) => threadQuery(issueKey, row)),
    combine: threadReads,
  });
  // What the page's one batched names read asks for (dispatch://INFRA-6679 K5). On the new page
  // it is what the list draws: the items drawn, whose next five are named at the press that
  // draws them, and the tiles name the entries they draw as each opens (`names="drawn"`).
  // Today's page asks for every item and for every entry of every tile at once, as `main` does.
  const named = page === "new" ? shown : items;
  const tileEntries = useMemo(
    () =>
      page === "new"
        ? []
        : [
            ...(coverage.data?.requirements ?? []).map((statement) => statement.ref),
            ...(results.data?.checks ?? []).map((check) => check.ref),
            ...(issue.data?.children ?? []).map((child) =>
              buildDispatchReference({ key: child.key, kind: "issue" })
            ),
            ...(asks.data ?? []).map((ask) =>
              buildDispatchReference({ id: ask.id, key: issueKey, kind: "ask" })
            ),
          ],
    [asks.data, coverage.data, issue.data, issueKey, page, results.data]
  );
  const texts = useMemo(
    () => [
      ...named.flatMap((item) => {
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
    [named, threads.texts]
  );
  const references = useMemo(
    () => [
      ...named.flatMap((item) =>
        item.kind === "decision"
          ? (item.decision.links ?? []).flatMap((link) =>
              link.to.ref === undefined ? [] : [link.to.ref]
            )
          : []
      ),
      ...tileEntries,
    ],
    [named, tileEntries]
  );
  const names = useDashboardNames(issue.data, {
    references,
    settled: loaded && results.data !== undefined && !threads.pending,
    texts,
  });
  return (
    <NoTooltips>
      <PublishedReferenceNames published={names.published}>
        <div
          className={`space-y-6 rounded-xl border p-4 md:p-5 ${pageHairBorder} ${pagePaperBg} ${pageInkText}`}
          ref={walkRoot}
        >
          <PhaseTrack handoffs={handoffs ?? undefined} legion={legion} />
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
              names={page === "new" ? "drawn" : "page"}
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
