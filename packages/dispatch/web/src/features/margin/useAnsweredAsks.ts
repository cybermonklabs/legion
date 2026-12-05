import { useQuery } from "@tanstack/react-query";
import { useMemo } from "react";

import { readerOf } from "../../api/read-purpose";
import { useNewIssuePageFreshness } from "../refs/reference-target";
import type { MarginOwner } from "./useMarginItems";

/**
 * Every anchored ask on the visible artifact. Document-owned asks arrive from the artifact
 * endpoint; issue-owned asks retain the single per-issue history query.
 */
export function useAnsweredAsks(owner: MarginOwner | undefined, artifactID: string | undefined) {
  const freshness = useNewIssuePageFreshness();
  const query = useQuery({
    enabled: owner !== undefined,
    queryFn: (context) => {
      if (owner === undefined) {
        throw new Error("Answered asks require a margin owner.");
      }
      return owner.kind === "document"
        ? readerOf(context).listArtifactAsks(owner.artifactId, "all")
        : readerOf(context).listIssueAsks(owner.key, "all");
    },
    queryKey:
      owner?.kind === "document"
        ? ["artifact", owner.artifactId, "asks"]
        : ["asks", owner?.kind === "issue" ? owner.key : undefined],
    ...freshness,
  });
  const asks = useMemo(
    () =>
      owner?.kind === "document"
        ? (query.data ?? [])
        : (query.data ?? []).filter((ask) => ask.anchor?.artifact_id === artifactID),
    [artifactID, owner?.kind, query.data]
  );

  return {
    /** Every ask of the owner, unfiltered: what the Pinned tab resolves a pinned ask from. */
    all: query.data ?? [],
    asks,
    error: query.isError ? query : undefined,
    pending: query.isPending,
  };
}
