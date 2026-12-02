import { useQueries, useQuery } from "@tanstack/react-query";
import { type ReactNode, useMemo, useState } from "react";

import { roleDocument } from "../../api/issue-cache";
import { legionIssueQuery } from "../../api/legion-issue";
import {
  artifactBlocksQuery,
  handoffsQuery,
  issueCoverageQuery,
  issueDecisionsQuery,
  issueMessagesQuery,
  issueQuery,
  issueResultsQuery,
  openAsksQuery,
  ownerAsksQuery,
  ownerCommentsQuery,
  whoAmIQuery,
} from "../../api/queries";
import { pageHairBorder, pagePaperBg } from "../../theme/classes";
import { pageInkText } from "../../theme/shell-classes";
import { decisionsDocumentId } from "../decision-card/change-anchor";
import { NoTooltips } from "../issue-page/NoTooltips";
import { useWaitingWalk } from "../issue-page/waiting";
import { PublishedReferenceNames } from "../refs/reference-names";
import { EVENT_FRESH } from "../refs/reference-target";
import { buildDispatchReference } from "../refs/routes";
import { Agents } from "./Agents";
import { PhaseTrack } from "./PhaseTrack";
import { Tiles } from "./ProgressTiles";
import { heldThreadTexts, threadQuery } from "./ThreadItem";
import { useDashboardNames } from "./useDashboardNames";
import { useWaitingItems } from "./useWaitingItems";
import { type DashboardPage, WAITING_STEP, WaitingList } from "./WaitingList";

export interface DashboardTabProps {
  readonly issueKey: string;
  /** The page Dashboard is drawn on: today's issue page, as its first tab, or the new page, as
   *  its opening view. */
  readonly page: DashboardPage;
}

/** What the reads of the threads drawn answer, in the threads' order: the texts each holds
 *  (`threadQuery`), undefined for one that has not answered, and whether it is still out, which
 *  a read that failed with nothing in hand is not. One function for every render, so
 *  `useQueries` combines the answers again only when they change. */
function threadReads(
  answers: readonly { readonly data: readonly string[] | undefined; readonly isPending: boolean }[]
): readonly { readonly pending: boolean; readonly texts: readonly string[] | undefined }[] {
  return answers.map((answer) => ({ pending: answer.isPending, texts: answer.data }));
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
export default function DashboardTab({ issueKey, page }: DashboardTabProps): ReactNode {
  const issue = useQuery({ ...issueQuery(issueKey), ...EVENT_FRESH });
  const legion = useQuery(legionIssueQuery(issueKey)).data;
  const handoffs = useQuery({ ...handoffsQuery(issueKey), ...EVENT_FRESH }).data;
  const viewer = useQuery({ ...whoAmIQuery(), ...EVENT_FRESH });
  const asks = useQuery({ ...openAsksQuery(issueKey), ...EVENT_FRESH });
  const decisions = useQuery({ ...issueDecisionsQuery(issueKey), ...EVENT_FRESH });
  const results = useQuery({ ...issueResultsQuery(issueKey), ...EVENT_FRESH });
  const coverage = useQuery({ ...issueCoverageQuery(issueKey), ...EVENT_FRESH });
  // The list counts and draws once each read its items come from has answered (`loaded`), so no
  // item is drawn that leaves, and no count stands, as a read lands.
  const { items, loaded } = useWaitingItems(issueKey);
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
  const shownThreads = useMemo(
    () => items.slice(0, drawn).flatMap((item) => (item.kind === "thread" ? [item.row] : [])),
    [drawn, items]
  );
  const threads = useQueries({
    queries: shownThreads.map((row) => threadQuery(issueKey, row)),
    combine: threadReads,
  });
  // The issue's lists a thread's own read answers the texts of too (`heldThreadTexts`), as the
  // cache holds them: the landing seeds all three, and the new page's outline reads them. They
  // are read from the cache alone and never fetched here, so a page that holds none of them
  // waits on the threads' own reads and sends nothing more.
  const heldAsks = useQuery({ ...ownerAsksQuery({ issue: issueKey }), enabled: false }).data;
  const heldComments = useQuery({
    ...ownerCommentsQuery({ issue: issueKey }),
    enabled: false,
  }).data;
  const heldMessages = useQuery({ ...issueMessagesQuery(issueKey), enabled: false }).data;
  // Each drawn thread's texts: what its own read answered and what the held lists answer of it,
  // both, so the set of what they cite only grows as its own read lands, and the names read is
  // asked again only where that read holds a text the lists did not; undefined while its own
  // read is out and no list holds the thread. A thread whose read failed with no list holding it
  // adds no text, so the names read goes out for the rest of the tab rather than wait for good
  // on a read that may fail on every try; once that read answers, what its texts cite joins the
  // set the names read is asked for.
  const threadTexts = useMemo(
    () =>
      shownThreads.map((row, index) => {
        const read = threads[index];
        const held = heldThreadTexts(row, {
          asks: heldAsks,
          comments: heldComments,
          messages: heldMessages,
        });
        return held === undefined && read?.pending !== false
          ? undefined
          : [...(held ?? []), ...(read?.texts ?? [])];
      }),
    [heldAsks, heldComments, heldMessages, shownThreads, threads]
  );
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
      ...threadTexts.flatMap((one) => one ?? []),
    ],
    [items, threadTexts]
  );
  // The checks the passed tile draws are the `check` blocks of the issue's Verification
  // document, each by the address the results read names it by (`addressChecks` in
  // `packages/envoy/internal/dispatch/api/results.go`, which builds it from the document's slug
  // and the block's id), so they are named from that document's blocks, which the landing seeds,
  // and the names read waits on no read of GitHub.
  const verification = roleDocument(issue.data, "verification");
  const verificationBlocks = useQuery({
    ...artifactBlocksQuery(verification?.id ?? ""),
    ...EVENT_FRESH,
    enabled: verification !== undefined,
  });
  const checks = useMemo(
    () =>
      verification === undefined
        ? []
        : (verificationBlocks.data ?? [])
            .filter((block) => block.type === "check")
            .map((block) =>
              buildDispatchReference({
                block: { id: block.id },
                key: issueKey,
                kind: "artifact",
                slug: verification.slug,
              })
            ),
    [issueKey, verification, verificationBlocks.data]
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
      ...checks,
      ...(issue.data?.children ?? []).map((child) =>
        buildDispatchReference({ key: child.key, kind: "issue" })
      ),
      ...(asks.data ?? []).map((ask) =>
        buildDispatchReference({ id: ask.id, key: issueKey, kind: "ask" })
      ),
    ],
    [asks.data, checks, coverage.data, issue.data, issueKey, items]
  );
  const names = useDashboardNames(issue.data, {
    references,
    settled:
      loaded &&
      (verification === undefined || !verificationBlocks.isPending) &&
      threadTexts.every((one) => one !== undefined),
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
