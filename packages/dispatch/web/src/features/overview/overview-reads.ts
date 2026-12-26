import { useQuery } from "@tanstack/react-query";

import { useAddressParams } from "../../lib/page-address";
import type { OverviewRead } from "./overview-shape";

/**
 * The Overview's read.
 *
 * The scope, the window and the checkpoint travel in the address, under Dispatch's one
 * parameter rule: `?project=INFRA&hours=168&since=...`. The query key carries them, so moving
 * the checkpoint reads again rather than serving the cached answer.
 *
 * The request itself cannot go through `api` yet. Dispatch's client reads a route through its
 * generated types, and its `json` helper is private, so a page cannot read a path the generated
 * document does not hold. The Go reads of this route are being written under
 * `internal/dispatch/activityoverview/`; when they land, `api` gains the method and this module
 * calls it. Until then the route refuses the read in words a reader can act on, rather than
 * carrying a private copy of the transport.
 */
export const OVERVIEW_READ_PENDING =
  "The Overview's read is not served yet: the route's reads are still being written.";

export type OverviewReader = (
  params: URLSearchParams,
  signal: AbortSignal
) => Promise<OverviewRead>;

const refuse: OverviewReader = () => Promise.reject(new Error(OVERVIEW_READ_PENDING));

let reader: OverviewReader = refuse;

/** Points the route at a reader. The tests give it one; the service will give it `api`'s. */
export function setOverviewReader(next: OverviewReader | null): void {
  reader = next ?? refuse;
}

export function overviewQuery(params: URLSearchParams) {
  const address = params.toString();
  return {
    queryFn: ({ signal }: { signal: AbortSignal }) => reader(new URLSearchParams(address), signal),
    queryKey: ["activity-overview", address] as const,
    retry: false,
  };
}

export function useOverviewRead() {
  return useQuery(overviewQuery(useAddressParams()));
}
