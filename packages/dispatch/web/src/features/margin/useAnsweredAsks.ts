import { useQuery } from "@tanstack/react-query";
import { useMemo } from "react";

import { drawsFailure } from "../../api/read-failure";
import { readerOf } from "../../api/read-purpose";
import { useReadRetry } from "../../api/read-retry";
import type { AskWithTrees } from "../../api/types";
import { useNewIssuePageFreshness } from "../refs/reference-target";
import type { MarginOwner } from "./useMarginItems";

/**
 * Every anchored ask on the visible artifact. Document-owned asks arrive from the artifact
 * endpoint; issue-owned asks retain the single per-issue history query.
 */
export function useAnsweredAsks(owner: MarginOwner | undefined, artifactID: string | undefined) {
  const freshness = useNewIssuePageFreshness();
  const queryKey =
    owner?.kind === "document"
      ? ["artifact", owner.artifactId, "asks"]
      : ["asks", owner?.kind === "issue" ? owner.key : undefined];
  // The issue's rows carry more fields than the artifact's, and AskWithTrees declares the
  // optional write_recipients of a write's answer, so neither list type is the other's subtype
  // and the query's data type is named here as the type both lists are assignable to.
  const query = useQuery<AskWithTrees[]>({
    enabled: owner !== undefined,
    queryFn: (context) => {
      if (owner === undefined) {
        throw new Error("Answered asks require a margin owner.");
      }
      return owner.kind === "document"
        ? readerOf(context).listArtifactAsks(owner.artifactId, "all")
        : readerOf(context).listIssueAsks(owner.key, "all");
    },
    queryKey,
    ...freshness,
  });
  const retry = useReadRetry(query, queryKey);
  const asks = useMemo(
    () =>
      owner?.kind === "document"
        ? (query.data ?? [])
        : (query.data ?? []).filter((ask) => ask.anchor?.artifact_id === artifactID),
    [artifactID, owner?.kind, query.data]
  );
  const failed = drawsFailure(query);

  return {
    /** Every ask of the owner, unfiltered: what the Pinned tab resolves a pinned ask from. */
    all: query.data ?? [],
    asks,
    /** Whether the read is drawn as failed (`drawsFailure`). */
    failed,
    pending: query.isPending,
    /** The reader's read of the asks again, joining and promoting a read out (`useReadRetry`). */
    retry: retry.retry,
    /** Whether a read of the asks the reader waits on is out (`useReadRetry`), asked only while
     *  the read is drawn as failed, so no other render reads its `isFetching`. */
    retrying: failed && retry.retrying,
    /** When the list last answered, a client time (`dataUpdatedAt`), 0 before any answer. */
    updatedAt: query.dataUpdatedAt,
  };
}
