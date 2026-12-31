import type { Checkin } from "../../../../server/surfaces/overview/checkin/contract";
import type { Overview } from "../../../../server/surfaces/overview/contract";
import { type Coverage, type Selection, withheldSessionsText } from "../../../../shared/contract";
import { CoverageNotice, LoadError } from "../../receipt";
import {
  CheckinColumns,
  DoneFigure,
  IssueRows,
  NotMergedFigure,
  ProductionFigure,
  RecordsCard,
} from "./checkin";
import { Claimed, claimShown, formatCount, Gaps, Period, Timestamp } from "./layout";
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
 * Open work and the changes. Every figure shows its claim.
 */
export function OverviewPage({
  overview,
  checkin,
  checkinError,
  checkinPending = false,
  error = null,
  selection,
  since,
  observedAt,
  apply,
  reload,
}: {
  overview: Overview;
  checkin: Checkin | undefined;
  checkinError: Error | null;
  checkinPending?: boolean;
  error?: Error | null;
  selection: Selection;
  since: string | null;
  observedAt: string | null;
  apply: (since: string | null) => void;
  reload: () => void;
}) {
  const { activity, work, claims, receipt } = overview;
  const scope = receipt.scope;
  const lists = { checkin, receipt, selection, since, observedAt, reload };
  // The one line of gaps, and with it the sentences the production card must not repeat.
  const shown = shownClaims(overview, checkin);
  const said = pageGaps(shown);
  return (
    <main
      className="overview"
      data-overview-ready=""
      data-issue-count={activity.issues}
      data-session-count={activity.linkedSessions ?? "unknown"}
    >
      <div className="overview-intro">
        <div>
          <p className="overview-muted">
            {scope.kind === "experiments" ? (
              <>
                <Claimed figure="sessions" claim={claims.sessions} value={activity.linkedSessions}>
                  {(sessions) => (
                    <>
                      {formatCount(sessions)} {sessions === 1 ? "session" : "sessions"} in the
                      selected experiments,{" "}
                      <Period from={receipt.window.from} to={receipt.window.to} />.
                      {activity.withheldSessions && (
                        <>
                          {" "}
                          <span data-withheld-sessions>
                            {withheldSessionsText(activity.withheldSessions.count)}
                          </span>
                        </>
                      )}
                    </>
                  )}
                </Claimed>
                {claimShown(claims.sessions, activity.linkedSessions) ? (
                  " "
                ) : (
                  <span className="overview-line-break" data-figure-break="" />
                )}
                Experiments have no issue records.
              </>
            ) : (
              <Claimed figure="issues" claim={claims.issues} value={activity.issues}>
                {(issues) => (
                  <>
                    {formatCount(issues)} {issues === 1 ? "issue" : "issues"} at{" "}
                    <Timestamp at={work.asOf} />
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
      {/* Section 1, the state cards: what needs the reader, in one screen. */}
      <dl className="overview-kpis">
        <DoneFigure checkin={checkin} pending={checkinPending} />
        <ProductionFigure checkin={checkin} pending={checkinPending} said={said} />
        <NotMergedFigure checkin={checkin} pending={checkinPending} />
        <OpenWorkFigure work={work} />
        <ShouldMoveFigure work={work} />
      </dl>
      <Gaps claims={shown} />
      {/* Section 2, the issue rows: where the time went, one row for each tree that moved. */}
      <IssueRows {...lists} />
      <CheckinColumns {...lists} error={checkinError} apply={apply} />
      <WorkCards
        work={work}
        receipt={receipt}
        reader={checkin?.reader ?? null}
        observedAt={observedAt}
        reload={reload}
      />
      <RecordsCard {...lists} />
    </main>
  );
}
