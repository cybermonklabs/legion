import { useQuery, useQueryClient } from "@tanstack/react-query";
import { useEffect } from "react";
import {
  buildObservationHeader,
  checkinSchema,
} from "../../../../server/surfaces/overview/checkin/contract";
import { overviewSchema } from "../../../../server/surfaces/overview/contract";
import { readActivity } from "../../api";
import { LoadError } from "../../receipt";
import type { SurfaceDescriptor, SurfaceProps } from "../../surface";
import { OverviewPage } from "./page";
import { readOverviewPage } from "./pages";
import { StuckWork } from "./stuck";
import "./overview.css";

function ExperimentOverview({
  selection,
  queryParameters,
  setQueryParameters,
  onWindowRead,
}: SurfaceProps) {
  const since = queryParameters.get("since");
  const observedAt = queryParameters.get("observedAt");
  const client = useQueryClient();
  const query = useQuery({
    // The should-move card reads staleness from the checkpoint, so the read sends it, and the
    // key holds it: without it a moved checkpoint would be answered from the cache.
    queryKey: ["overview", selection, observedAt, since],
    queryFn: ({ signal }) =>
      readActivity("/api/overview", overviewSchema, selection, signal, {
        ...(since === null ? {} : { since }),
        ...(observedAt === null ? {} : { observedAt }),
      }),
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
        signal,
        { [buildObservationHeader]: "1" }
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
  if (!query.data) {
    return (
      <main className="overview">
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
  return (
    <OverviewPage
      overview={query.data}
      checkin={checkin.data}
      checkinError={checkin.error}
      checkinPending={checkin.isPending}
      error={query.error}
      selection={selection}
      since={since}
      observedAt={observedAt}
      apply={setCheckpoint}
      reload={reload}
    />
  );
}

function Overview(props: SurfaceProps) {
  return props.selection.scope.kind === "experiments" ? (
    <ExperimentOverview {...props} />
  ) : (
    <StuckWork
      selection={props.selection}
      observedAt={props.queryParameters.get("observedAt")}
      onWindowRead={props.onWindowRead}
    />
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
