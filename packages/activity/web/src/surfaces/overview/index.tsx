import {
  hashKey,
  QueryObserver,
  queryOptions,
  useQuery,
  useQueryClient,
} from "@tanstack/react-query";
import { useEffect, useState } from "react";
import { checkinSchema } from "../../../../server/surfaces/overview/checkin/contract";
import { overviewSchema } from "../../../../server/surfaces/overview/contract";
import type { Receipt, Selection } from "../../../../shared/contract";
import { readActivity } from "../../api";
import { LoadError } from "../../receipt";
import type { SurfaceDescriptor, SurfaceProps } from "../../surface";
import { previousWindow, useReadAhead } from "../../window-change";
import { overviewFirstRead } from "./first-read";
import { OverviewPage } from "./page";
import { readOverviewPage } from "./pages";
import "./overview.css";

/** The Overview of a selection: the page's query and its read ahead both take these options. */
function overviewQuery(selection: Selection, queryParameters: URLSearchParams) {
  return queryOptions({
    // The should-move card reads staleness from the checkpoint, so the read sends it, and the
    // key holds it: without it a moved checkpoint would be answered from the cache.
    queryKey: [
      "overview",
      selection,
      queryParameters.get("observedAt"),
      queryParameters.get("since"),
    ],
    queryFn: ({ signal }) => {
      const read = overviewFirstRead.read(selection, queryParameters);
      return readActivity(read.path, overviewSchema, read.selection, signal, read.query);
    },
    retry: false,
  });
}

/**
 * The check-in of an Overview answer, read for the answer's own scope, window and generation:
 * the page's query and its read ahead both take these options.
 */
function checkinQuery(receipt: Receipt | undefined, queryParameters: URLSearchParams) {
  const since = queryParameters.get("since");
  const observedAt = queryParameters.get("observedAt");
  return queryOptions({
    queryKey: [
      "overview-checkin-first",
      receipt && { scope: receipt.scope, window: receipt.window },
      receipt?.generation,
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
}

function Overview({ selection, queryParameters, setQueryParameters, onWindowRead }: SurfaceProps) {
  const since = queryParameters.get("since");
  const observedAt = queryParameters.get("observedAt");
  const client = useQueryClient();
  const overview = overviewQuery(selection, queryParameters);
  const query = useQuery({ ...overview, placeholderData: previousWindow(overview.queryKey) });
  const receipt = query.data?.receipt;
  // While the old window's answer stands in, the window read is not this selection's.
  const windowRead = query.isPlaceholderData ? undefined : receipt?.window;
  useEffect(() => {
    if (windowRead) onWindowRead({ selection, window: windowRead });
  }, [windowRead, onWindowRead, selection]);
  const first = checkinQuery(receipt, queryParameters);
  const checkin = useQuery({ ...first, placeholderData: previousWindow(first.queryKey) });
  // The selection whose Overview and check-in were last both on the page, neither of them old.
  const [settled, setSettled] = useState<Selection>();
  const complete =
    query.isSuccess && !query.isPlaceholderData && !checkin.isPlaceholderData && !checkin.isPending;
  // Set while drawing, so React draws again before it commits, not in a second draw.
  if (complete && settled !== selection) setSettled(selection);
  const windowChanged =
    settled !== undefined &&
    hashKey([settled.scope]) === hashKey([selection.scope]) &&
    hashKey([settled.window]) !== hashKey([selection.window]);
  // The window's data are the Overview and its check-in: the change ends when both are here. A
  // new window's Overview of another generation than the old one's has a check-in with no
  // placeholder, so the change waits for that check-in while it loads.
  const pending =
    query.isPlaceholderData || checkin.isPlaceholderData || (windowChanged && checkin.isPending);
  // Each window read ahead is its Overview, then the check-in of that answer, which the page shows
  // with it: the check-in's observer takes the answer's receipt when it comes. The Overview's
  // observer goes first, so a check-in of a scope the page left never starts.
  useReadAhead(
    selection,
    overview.queryKey,
    query.isSuccess && !pending && !checkin.isPending,
    (client, other) => {
      const checkinAhead = new QueryObserver(client, checkinQuery(undefined, queryParameters));
      const overviewAhead = new QueryObserver(client, overviewQuery(other, queryParameters));
      function follow(answered: Receipt | undefined) {
        if (answered) checkinAhead.setOptions(checkinQuery(answered, queryParameters));
      }
      const stopCheckin = checkinAhead.subscribe(() => undefined);
      const stopOverview = overviewAhead.subscribe(({ data }) => follow(data?.receipt));
      // An answer already in the cache calls no listener.
      follow(overviewAhead.getCurrentResult().data?.receipt);
      return () => {
        stopOverview();
        stopCheckin();
      };
    }
  );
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
      pendingWindow={pending ? selection.window : undefined}
    />
  );
}

const surface: SurfaceDescriptor = {
  path: overviewFirstRead.path,
  label: "Overview",
  order: 0,
  Component: Overview,
  queryParameters: overviewFirstRead.queryParameters,
};
export default surface;
