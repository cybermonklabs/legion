import { useQuery, useQueryClient } from "@tanstack/react-query";
import { useEffect } from "react";
import { checkinSchema } from "../../../../server/surfaces/overview/checkin/contract";
import { overviewSchema } from "../../../../server/surfaces/overview/contract";
import { readActivity } from "../../api";
import { CoverageNotice, LoadError } from "../../receipt";
import type { SurfaceDescriptor, SurfaceProps } from "../../surface";
import { CheckinCard } from "./checkin";
import { DiscoveryCard } from "./discovery";
import { formatCount, Kpi, Timestamp } from "./layout";
import { readOverviewPage } from "./pages";
import { listsThrough } from "./present";
import { forecastSummary, WorkCards } from "./work";
import "./overview.css";

function Overview({ selection, queryParameters, setQueryParameters, onWindowRead }: SurfaceProps) {
  const since = queryParameters.get("since");
  const observedAt = queryParameters.get("observedAt");
  const client = useQueryClient();
  const query = useQuery({
    queryKey: ["overview", selection, observedAt],
    queryFn: ({ signal }) =>
      readActivity(
        "/api/overview",
        overviewSchema,
        selection,
        signal,
        observedAt === null ? {} : { observedAt }
      ),
    retry: false,
  });
  const receipt = query.data?.receipt;
  const windowRead = receipt?.window;
  useEffect(() => {
    if (windowRead) onWindowRead({ selection, window: windowRead });
  }, [windowRead, onWindowRead, selection]);
  const checkin = useQuery({
    queryKey: [
      "overview-checkin-first",
      receipt?.generation,
      receipt?.scope,
      receipt?.window,
      since,
      observedAt,
    ],
    queryFn: ({ signal }) => {
      if (!receipt) throw new Error("The Overview has not loaded.");
      return readOverviewPage(
        "/api/overview/checkin",
        checkinSchema,
        receipt,
        {
          generation: receipt.generation,
          ...(since === null ? {} : { since }),
          ...(observedAt === null ? {} : { observedAt }),
        },
        signal
      );
    },
    enabled: receipt !== undefined,
    retry: false,
  });
  function setCheckpoint(value: string | null) {
    const next = new URLSearchParams(queryParameters);
    if (value === null) next.delete("since");
    else next.set("since", value);
    setQueryParameters(next);
  }
  function reload() {
    client.removeQueries({ queryKey: ["overview-work"], type: "inactive" });
    client.removeQueries({ queryKey: ["overview-checkin"], type: "inactive" });
    client.removeQueries({ queryKey: ["overview-checkin-first"], type: "inactive" });
    if (receipt) void checkin.refetch();
    return query.refetch();
  }
  const data = query.data;
  if (!data) {
    return (
      <main className="overview">
        <h1>Overview</h1>
        {query.error ? (
          <LoadError error={query.error} reload={reload} />
        ) : (
          <p role="status" className="loading">
            Loading Overview…
          </p>
        )}
      </main>
    );
  }
  const { activity, work, discovery } = data;
  const scope = data.receipt.scope;
  const title = scope.kind === "project" ? `${scope.project} project` : data.receipt.label;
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
            {scope.kind === "experiments"
              ? `${activity.linkedSessions === null ? "Unknown number of" : formatCount(activity.linkedSessions)} sessions in the selected experiments. Experiments have no issue records.`
              : `${formatCount(activity.issues)} issues in the selected scope`}
          </p>
        </div>
        <div>
          <CoverageNotice receipt={data.receipt} />
          {observedAt && (
            <p className="overview-muted">
              Receipts through <Timestamp at={data.observedAt} />
            </p>
          )}
        </div>
      </div>
      {query.error && <LoadError error={query.error} reload={reload} />}
      <dl className="overview-kpis">
        <Kpi
          label="Since check-in"
          href="#check-in"
          value={
            scope.kind === "experiments"
              ? "No issue records"
              : checkin.data
                ? checkin.data.pullCounts
                  ? `${formatCount(checkin.data.pullCounts.merged)} merged`
                  : "Unknown"
                : checkin.isPending
                  ? "Loading…"
                  : "Unknown"
          }
          detail={
            scope.kind === "experiments"
              ? "Experiments have sessions, not issues or pull requests"
              : checkin.data && (
                  <>
                    {checkin.data.pullCounts
                      ? `${formatCount(checkin.data.pullCounts.open)} open`
                      : "Pull request data not ready"}{" "}
                    · since <Timestamp at={checkin.data.checkpoint.at} /> · through{" "}
                    <Timestamp at={listsThrough(checkin.data, data.receipt).at} />
                  </>
                )
          }
        />
        <Kpi label="Forecast" href="#open-work" {...forecastSummary(work.forecast, work.counts)} />
        <Kpi
          label="Agent activity"
          value={
            activity.linkedSessions === null
              ? "Unknown"
              : `${formatCount(activity.linkedSessions)} sessions`
          }
          detail={
            activity.linkedSessions === null
              ? "The read model has no session periods for this generation"
              : "Sessions that belong to the selection in the window, one per host and session"
          }
        />
        <Kpi
          label="Needs attention"
          href="#needs-attention"
          value={discovery.pending === null ? "Unknown" : `${formatCount(discovery.pending)} leads`}
          detail={
            discovery.scan ? (
              <>
                Last scan <Timestamp at={discovery.scan.finishedAt} />
                {discovery.detail && ` · ${discovery.detail}`}
              </>
            ) : (
              "No completed scan"
            )
          }
          attention={discovery.leads.some(
            (lead) => lead.decision === null && lead.controllerResponse === null
          )}
        />
      </dl>
      <div className="overview-columns">
        <div className="overview-stack">
          <CheckinCard
            checkin={checkin.data}
            error={checkin.error}
            receipt={data.receipt}
            selection={selection}
            since={since}
            observedAt={observedAt}
            apply={setCheckpoint}
            reload={reload}
          />
          <DiscoveryCard
            discovery={discovery}
            receipt={data.receipt}
            observedAt={data.observedAt}
            reload={reload}
          />
        </div>
        <WorkCards work={work} receipt={data.receipt} observedAt={observedAt} reload={reload} />
      </div>
    </main>
  );
}

const surface: SurfaceDescriptor = {
  path: "/",
  label: "Overview",
  order: 0,
  Component: Overview,
  queryParameters: [
    { name: "since", resetOnScopeChange: true },
    { name: "observedAt", resetOnScopeChange: true },
  ],
};
export default surface;
