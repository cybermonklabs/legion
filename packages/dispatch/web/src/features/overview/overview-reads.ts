import { useQuery } from "@tanstack/react-query";

import { api } from "../../api/client";
import { useAddressParams } from "../../lib/page-address";
import type { OverviewRead } from "./overview-shape";

/**
 * The Overview's read.
 *
 * The scope, the window and the checkpoint travel in the address, under Dispatch's one
 * parameter rule: `?project=INFRA&since=…&to=…`. The query key carries them, so moving the
 * checkpoint reads again rather than serving the cached answer.
 */
export function overviewQuery(params: URLSearchParams, project = params.get("project") ?? "") {
  const since = params.get("since") ?? undefined;
  const to = params.get("to") ?? undefined;
  return {
    // The route reads one project, so the page waits for one rather than asking for none.
    enabled: project !== "",
    // No cast: the method's answer is the document's own type, so a disagreement between the
    // page and the contract is a type error rather than a null the page meets at runtime.
    queryFn: ({ signal }: { signal: AbortSignal }): Promise<OverviewRead> =>
      api.getActivityOverview(
        { project, ...(since === undefined ? {} : { since }), ...(to === undefined ? {} : { to }) },
        signal
      ),
    queryKey: ["activity-overview", project, since ?? "", to ?? ""] as const,
    retry: false,
  };
}

export function useOverviewRead(projectKey?: string) {
  const params = useAddressParams();
  const project = projectKey ?? params.get("project") ?? "";
  return { ...useQuery(overviewQuery(params, project)), project };
}
