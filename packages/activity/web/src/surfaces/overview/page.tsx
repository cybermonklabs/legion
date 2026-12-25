import type { Checkin } from "../../../../server/surfaces/overview/checkin/contract";
import type { Overview } from "../../../../server/surfaces/overview/contract";
import type { Selection } from "../../../../shared/contract";
import { CoverageNotice, LoadError } from "../../receipt";
import { CheckinCard } from "./checkin";
import { Claimed, formatCount, Kpi, Timestamp } from "./layout";
import { forecastSummary, WorkCards } from "./work";

/** The Overview page for one read of `/api/overview` and its check-in. Every figure shows its claim. */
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
  const title = scope.kind === "project" ? `${scope.project} project` : receipt.label;
  const planned = work.forecast && work.counts && { forecast: work.forecast, counts: work.counts };
  return (
    <main
      className="overview"
      data-overview-ready=""
      data-issue-count={activity.issues}
      data-session-count={activity.linkedSessions ?? "unknown"}
    >
      <div className="overview-intro">
        <div>
          <h1>{title}</h1>
          <p className="overview-muted">
            Overview ·{" "}
            {scope.kind === "experiments" ? (
              <>
                <Claimed figure="sessions" claim={claims.sessions} value={activity.linkedSessions}>
                  {(sessions) => `${formatCount(sessions)} sessions in the selected experiments.`}
                </Claimed>{" "}
                Experiments have no issue records.
              </>
            ) : (
              <Claimed figure="issues" claim={claims.issues} value={activity.issues}>
                {(issues) => `${formatCount(issues)} issues in the selected scope`}
              </Claimed>
            )}
          </p>
        </div>
        <div>
          <CoverageNotice receipt={receipt} />
          {observedAt && (
            <p className="overview-muted">
              Receipts through <Timestamp at={overview.observedAt} />
            </p>
          )}
        </div>
      </div>
      {error && <LoadError error={error} reload={reload} />}
      <dl className="overview-kpis">
        <Kpi
          label="Since check-in"
          href="#check-in"
          value={
            checkin ? (
              <Claimed figure="merged" claim={checkin.claims.merged} value={checkin.pullCounts}>
                {({ merged }) => `${formatCount(merged)} merged`}
              </Claimed>
            ) : checkinPending ? (
              "Loading…"
            ) : (
              "Unknown"
            )
          }
          detail={
            checkin && (
              <Claimed
                quiet
                figure="checkpoint"
                claim={checkin.claims.checkpoint}
                value={checkin.checkpoint.at}
              >
                {(at) => (
                  <>
                    since <Timestamp at={at} />
                  </>
                )}
              </Claimed>
            )
          }
        />
        <Kpi
          label="Forecast"
          href="#open-work"
          value={
            <Claimed figure="forecast" claim={work.claims.forecast} value={planned}>
              {({ forecast, counts }) => forecastSummary(forecast, counts).value}
            </Claimed>
          }
          detail={
            <Claimed quiet figure="counts" claim={work.claims.counts} value={planned}>
              {({ forecast, counts }) => forecastSummary(forecast, counts).detail}
            </Claimed>
          }
        />
        <Kpi
          label="Agent activity"
          value={
            <Claimed figure="sessions" claim={claims.sessions} value={activity.linkedSessions}>
              {(sessions) => `${formatCount(sessions)} sessions`}
            </Claimed>
          }
          detail="Sessions that belong to the selection in the window, one per host and session"
        />
      </dl>
      <div className="overview-columns">
        <CheckinCard
          checkin={checkin}
          error={checkinError}
          receipt={receipt}
          selection={selection}
          since={since}
          observedAt={observedAt}
          apply={apply}
          reload={reload}
        />
        <WorkCards work={work} receipt={receipt} observedAt={observedAt} reload={reload} />
      </div>
    </main>
  );
}
