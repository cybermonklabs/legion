import type { Checkin } from "../../../../server/surfaces/overview/checkin/contract";
import type { Overview } from "../../../../server/surfaces/overview/contract";
import { type Coverage, type Selection, selectionParams } from "../../../../shared/contract";
import {
  answerWindowAttribute,
  answerWindowKey,
  contentWindowAttribute,
} from "../../../../shared/page-markers";
import { CoverageNotice, LoadError } from "../../receipt";
import { WindowPending } from "../../window-change";
import { experimentFirstRead } from "../experiment/first-read";
import {
  CheckinColumns,
  DoneFigure,
  IssueRows,
  NotMergedFigure,
  ProductionFigure,
  RecordsCard,
} from "./checkin";
import { Claimed, formatCount, Gaps, Period, Timestamp } from "./layout";
import { formatUtc, pageGaps } from "./present";
import { OpenWorkFigure, ShouldMoveFigure, WorkCards } from "./work";

/** The claims of the figures the page shows, in page order, so the page can state each gap once. */
function shownClaims({ claims, work, receipt }: Overview, checkin: Checkin | undefined) {
  const experiments = receipt.scope.kind === "experiments";
  const shown: Coverage[] = [experiments ? claims.sessions : claims.issues];
  if (checkin) {
    const { claims: done } = checkin;
    // The production card states its own not-known count and each reason, so the gap line
    // leaves its claim out: one figure, one place.
    shown.push(done.merged, done.finished, done.openPulls);
  }
  shown.push(work.claims.counts, work.claims.shouldMove);
  if (checkin) {
    const { claims: done } = checkin;
    shown.push(done.checkpoint, done.doneThrough, done.agentHours, done.hosts);
    shown.push(done.notMergedThrough);
  }
  shown.push(work.claims.workThrough, work.claims.forecast, work.claims.series);
  if (checkin) shown.push(checkin.claims.recordsThrough, checkin.claims.records);
  return shown;
}

/** The coverage panel's sentence about the pull requests whose state at the cutoff is not known. */
function unknownPulls(checkin: Checkin | undefined) {
  const unknown = checkin?.pullCounts?.unknown ?? 0;
  if (!checkin || unknown === 0 || checkin.claims.openPulls.state === "unknown") return [];
  const many = unknown !== 1;
  return [
    `The state of ${formatCount(unknown)} more pull request${many ? "s" : ""} linked to these issues is not known at ${formatUtc(checkin.pullsObservedAt)}, so neither Done nor Not merged counts ${many ? "them" : "it"}.`,
  ];
}

/**
 * The Overview page for one read of `/api/overview` and its check-in. Three figures come first:
 * what got done since the checkpoint, the open pull requests by why each is not merged, and open
 * work. One line under them states each gap once. Done and Not merged follow side by side, then
 * Open work and the changes. Every figure shows its claim. While a window change reads
 * `pendingWindow`, the page shows the old window's answer under its pending status.
 */
export function OverviewPage({
  overview,
  readFor,
  checkin,
  checkinError,
  checkinPending = false,
  error = null,
  selection,
  since,
  observedAt,
  apply,
  reload,
  pendingWindow,
}: {
  overview: Overview;
  readFor: string;
  checkin: Checkin | undefined;
  checkinError: Error | null;
  checkinPending?: boolean;
  error?: Error | null;
  selection: Selection;
  since: string | null;
  observedAt: string | null;
  apply: (since: string | null) => void;
  reload: () => void;
  pendingWindow?: Selection["window"];
}) {
  const { activity, work, claims, receipt } = overview;
  const scope = receipt.scope;
  const lists = { checkin, receipt, readFor, selection, since, observedAt, reload };
  // The one line of gaps, and with it the sentences the production card must not repeat.
  const shown = shownClaims(overview, checkin);
  const said = pageGaps(shown);
  const content = (
    <div className="overview-content" inert={pendingWindow !== undefined}>
      <div className="overview-intro">
        <div>
          <p className="overview-muted">
            {scope.kind === "experiments" ? (
              <>
                <Claimed figure="sessions" claim={claims.sessions} value={activity.linkedSessions}>
                  {(sessions) => (
                    <>
                      {formatCount(sessions)} sessions in the selected experiments,{" "}
                      <Period from={receipt.window.from} to={receipt.window.to} />.
                    </>
                  )}
                </Claimed>{" "}
                Experiments have no issue records, so the issue figures below are unknown.{" "}
                <a
                  className="text-link dispatch-inline-link"
                  href={`${experimentFirstRead.path}?${selectionParams(selection)}`}
                >
                  Experiment
                </a>{" "}
                shows the agent work, merges and grades of the selected experiments.
              </>
            ) : (
              <Claimed figure="issues" claim={claims.issues} value={activity.issues}>
                {(issues) => (
                  <>
                    {formatCount(issues)} issues at <Timestamp at={work.asOf} />
                  </>
                )}
              </Claimed>
            )}
          </p>
        </div>
        <div>
          <CoverageNotice receipt={receipt} notices={unknownPulls(checkin)} />
          {observedAt && (
            <p className="overview-muted">
              Receipts through <Timestamp at={overview.observedAt} />
            </p>
          )}
        </div>
      </div>
      {error && <LoadError error={error} reload={reload} />}
      <dl className="overview-kpis">
        <DoneFigure checkin={checkin} pending={checkinPending} />
        <ProductionFigure checkin={checkin} pending={checkinPending} said={said} />
        <NotMergedFigure checkin={checkin} pending={checkinPending} />
        <OpenWorkFigure work={work} />
        <ShouldMoveFigure work={work} />
      </dl>
      <Gaps claims={shown} />
      <IssueRows {...lists} />
      <CheckinColumns {...lists} error={checkinError} apply={apply} />
      <WorkCards
        work={work}
        receipt={receipt}
        readFor={readFor}
        reader={checkin?.reader ?? null}
        observedAt={observedAt}
        reload={reload}
      />
      <RecordsCard {...lists} />
    </div>
  );
  return (
    <main
      className="overview"
      aria-busy={pendingWindow ? true : undefined}
      data-overview-ready=""
      data-issue-count={activity.issues}
      data-session-count={activity.linkedSessions ?? "unknown"}
      {...{
        [contentWindowAttribute]: readFor,
        [answerWindowAttribute]: answerWindowKey(receipt.window),
      }}
    >
      {pendingWindow && <WindowPending window={pendingWindow} />}
      {content}
    </main>
  );
}
