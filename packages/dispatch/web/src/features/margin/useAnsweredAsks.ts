import { queryOptions, useQuery } from "@tanstack/react-query";
import { useMemo } from "react";

import { api } from "../../api/client";
import type { AskWithTrees } from "../../api/types";
import { issueAsksQueryOnPage, useNewIssuePageFreshness } from "../refs/reference-target";
import type { MarginOwner } from "./useMarginItems";

/**
 * Every anchored ask on the visible artifact. A document-owned margin reads them from the
 * artifact endpoint; an issue-owned margin reads them through the one builder the page and a
 * document's ask blocks share, so every surface reads the same asks under the same key, fetch and
 * freshness on every page.
 */
export function useAnsweredAsks(owner: MarginOwner | undefined, artifactID: string | undefined) {
  const freshness = useNewIssuePageFreshness();
  // The issue's asks are the read the page takes them by, which a document's ask blocks take too;
  // a document's asks are the artifact endpoint's. Either read answers rows a reader reads as
  // plain asks, so the margin takes both as `AskWithTrees`.
  const read = queryOptions<AskWithTrees[], Error, AskWithTrees[], string[]>(
    owner?.kind === "issue"
      ? issueAsksQueryOnPage(owner.key, freshness)
      : {
          queryFn: () => {
            if (owner === undefined) {
              throw new Error("Answered asks require a margin owner.");
            }
            return api.listArtifactAsks(owner.artifactId, "all");
          },
          queryKey: ["artifact", owner?.artifactId ?? "", "asks"],
        }
  );
  const query = useQuery({ enabled: owner !== undefined, ...freshness, ...read });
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
