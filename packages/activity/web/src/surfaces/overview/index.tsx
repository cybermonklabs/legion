import {
  hashKey,
  QueryObserver,
  queryOptions,
  useQuery,
  useQueryClient,
} from "@tanstack/react-query";
import { useEffect, useState } from "react";
import { checkinSchema } from "../../../../server/surfaces/overview/checkin/contract";
import {
  type Overview as OverviewAnswer,
  overviewSchema,
} from "../../../../server/surfaces/overview/contract";
import type { Selection } from "../../../../shared/contract";
import { loadingClass, type ReadRole, windowKey } from "../../../../shared/page-markers";
import { type ActivityAnswer, readActivity } from "../../api";
import { readTag, usePageReadRole } from "../../query-client";
import { LoadError } from "../../receipt";
import type { SurfaceDescriptor, SurfaceProps } from "../../surface";
import { previousWindow, useReadAhead } from "../../window-change";
import { overviewFirstRead } from "./first-read";
import { OverviewPage } from "./page";
import { readOverviewPage } from "./pages";
import "./overview.css";

/** The check-in read that follows the Overview answer. */
export const overviewCheckinPath = "/api/overview/checkin";

/** The Overview of a selection: the page's query and its read ahead both take these options. */
function overviewQuery(selection: Selection, queryParameters: URLSearchParams, readRole: ReadRole) {
  return queryOptions({
    // The should-move card reads staleness from the checkpoint, so the read sends it, and the
    // key holds it: without it a moved checkpoint would be answered from the cache.
    queryKey: [
      "overview",
      selection,
      queryParameters.get("observedAt"),
      queryParameters.get("since"),
    ],
    meta: { readRole },
    queryFn: (context) => {
      const read = overviewFirstRead.read(selection, queryParameters);
      return readActivity(
        read.path,
        overviewSchema,
        read.selection,
        context.signal,
        read.query,
        readTag(context, read.selection)
      );
    },
    retry: false,
  });
}

/**
 * The check-in of an Overview answer, read for the answer's own scope, window and generation:
 * the page's query and its read ahead both take these options.
 */
function checkinQuery(
  answer: ActivityAnswer<OverviewAnswer> | undefined,
  queryParameters: URLSearchParams,
  readRole: ReadRole
) {
  const receipt = answer?.receipt;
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
    meta: { readRole },
    queryFn: (context) => {
      if (!answer) throw new Error("The Overview has not loaded.");
      return readOverviewPage(
        overviewCheckinPath,
        checkinSchema,
        answer.receipt,
        {
          generation: answer.receipt.generation,
          ...(since === null ? {} : { since }),
          ...(observedAt === null ? {} : { observedAt }),
        },
        context.signal,
        { ...readTag(context, answer.receipt), window: answer.readFor }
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
  const [pageRole, markDrawn] = usePageReadRole(selection);
  const checkpointKey = hashKey([selection, observedAt]);
  const [checkpointPress, setCheckpointPress] = useState<{ key: string; since: string | null }>();
  const pressed = checkpointPress?.key === checkpointKey && checkpointPress.since === since;
  const role = pressed ? "press" : pageRole;
  const overview = overviewQuery(selection, queryParameters, role);
  const query = useQuery({ ...overview, placeholderData: previousWindow(overview.queryKey) });
  const receipt = query.data?.receipt;
  // While the old window's answer stands in, the window read is not this selection's.
  const windowRead = query.isPlaceholderData ? undefined : receipt?.window;
  useEffect(() => {
    if (windowRead) onWindowRead({ selection, window: windowRead });
  }, [windowRead, onWindowRead, selection]);
  const first = checkinQuery(query.data, queryParameters, role);
  const checkin = useQuery({ ...first, placeholderData: previousWindow(first.queryKey) });
  if (
    checkpointPress &&
    (!pressed ||
      query.isError ||
      checkin.isError ||
      (checkin.isSuccess && !checkin.isPlaceholderData))
  ) {
    setCheckpointPress(undefined);
  }
  const scope = hashKey([selection.scope]);
  const [lastDrawn, setLastDrawn] = useState<{ scope: string; readFor: string }>();
  const windowChanged =
    lastDrawn?.scope === scope && lastDrawn.readFor !== windowKey(selection.window);
  const pending =
    query.isPlaceholderData || checkin.isPlaceholderData || (windowChanged && checkin.isPending);
  if (
    !pending &&
    query.data &&
    (lastDrawn?.scope !== scope || lastDrawn.readFor !== query.data.readFor)
  ) {
    setLastDrawn({ scope, readFor: query.data.readFor });
  }
  markDrawn(query.isSuccess && !pending && !checkin.isPending);
  // Each window read ahead is its Overview, then the check-in of that answer, which the page shows
  // with it: the check-in's observer takes the answer's receipt when it comes. The Overview's
  // observer goes first, so a check-in of a scope the page left never starts.
  useReadAhead(
    selection,
    overview.queryKey,
    query.isSuccess && !pending && !checkin.isPending,
    (client, other) => {
      const checkinAhead = new QueryObserver(
        client,
        checkinQuery(undefined, queryParameters, "ahead")
      );
      const overviewAhead = new QueryObserver(
        client,
        overviewQuery(other, queryParameters, "ahead")
      );
      function follow(answered: ActivityAnswer<OverviewAnswer> | undefined) {
        if (answered) checkinAhead.setOptions(checkinQuery(answered, queryParameters, "ahead"));
      }
      const stopCheckin = checkinAhead.subscribe(() => undefined);
      const stopOverview = overviewAhead.subscribe(({ data }) => follow(data));
      // An answer already in the cache calls no listener.
      follow(overviewAhead.getCurrentResult().data);
      return () => {
        stopOverview();
        stopCheckin();
      };
    }
  );
  function setCheckpoint(value: string | null) {
    if (value === since) return;
    setCheckpointPress({ key: checkpointKey, since: value });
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
          <p role="status" className={loadingClass}>
            Loading Overview…
          </p>
        )}
      </main>
    );
  }
  return (
    <OverviewPage
      overview={query.data}
      readFor={pending && lastDrawn?.scope === scope ? lastDrawn.readFor : query.data.readFor}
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
