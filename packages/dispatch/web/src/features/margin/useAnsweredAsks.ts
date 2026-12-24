import { useQuery } from "@tanstack/react-query";
import { useMemo } from "react";

import { api } from "../../api/client";
import { issueDocumentAsksQuery, issueOpenAsksQuery } from "../../api/queries";
import type { AskWithTrees } from "../../api/types";
import { useNewIssuePageFreshness } from "../refs/reference-target";
import type { MarginOwner } from "./useMarginItems";

export function useAnsweredAsks(
  owner: MarginOwner | undefined,
  artifactID: string | undefined,
  scoped = false,
  everyAsk = true
) {
  const freshness = useNewIssuePageFreshness();
  const narrowed =
    owner?.kind !== "issue"
      ? undefined
      : scoped && artifactID !== undefined
        ? issueDocumentAsksQuery(owner.key, artifactID)
        : !scoped && !everyAsk
          ? issueOpenAsksQuery(owner.key)
          : undefined;
  const query = useQuery<AskWithTrees[]>({
    enabled: owner !== undefined && (!scoped || artifactID !== undefined),
    queryFn:
      narrowed?.queryFn ??
      (() => {
        if (owner === undefined) {
          throw new Error("Answered asks require a margin owner.");
        }
        return owner.kind === "document"
          ? api.listArtifactAsks(owner.artifactId, "all")
          : api.listIssueAsks(owner.key, "all");
      }),
    queryKey:
      narrowed?.queryKey ??
      (owner?.kind === "document"
        ? ["artifact", owner.artifactId, "asks"]
        : ["asks", owner?.kind === "issue" ? owner.key : undefined]),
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
    all: query.data ?? [],
    asks,
    error: query.isError ? query : undefined,
    pending: query.isPending,
    updatedAt: query.dataUpdatedAt,
  };
}
