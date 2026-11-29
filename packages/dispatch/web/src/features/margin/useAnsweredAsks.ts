import { useQuery } from "@tanstack/react-query";
import { useMemo } from "react";

import { type ListOwner, ownerAsksQuery } from "../../api/queries";
import { useNewIssuePageFreshness } from "../refs/reference-target";

/**
 * Every anchored ask on the visible artifact. Document-owned asks arrive from the artifact
 * endpoint; issue-owned asks retain the single per-issue history query. `owner` is the margin's
 * own list owner (`useMarginItems`, `listOwnerOf`), undefined while the margin has none.
 */
export function useAnsweredAsks(owner: ListOwner | undefined, artifactID: string | undefined) {
  const freshness = useNewIssuePageFreshness();
  const query = useQuery({
    ...ownerAsksQuery(owner),
    enabled: owner !== undefined,
    ...freshness,
  });
  const ofDocument = owner !== undefined && "artifact" in owner;
  const asks = useMemo(
    () =>
      ofDocument
        ? (query.data ?? [])
        : (query.data ?? []).filter((ask) => ask.anchor?.artifact_id === artifactID),
    [artifactID, ofDocument, query.data]
  );

  return {
    /** Every ask of the owner, unfiltered: what the Pinned tab resolves a pinned ask from. */
    all: query.data ?? [],
    asks,
    error: query.isError ? query : undefined,
    pending: query.isPending,
  };
}
