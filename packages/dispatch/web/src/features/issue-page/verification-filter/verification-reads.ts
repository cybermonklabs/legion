import { useQuery } from "@tanstack/react-query";
import { useMemo } from "react";

import { artifactBlocksQuery, issueCoverageQuery, issueResultsQuery } from "../../../api/queries";
import type { CheckBlock } from "../../../api/types";
import { EVENT_FRESH, standsFailed } from "../../refs/reference-target";
import type { FailedRead, VerificationRead, VerificationReads } from "./VerificationFilterBody";

export function useVerificationReads(issueKey: string): {
  checks: readonly CheckBlock[];
  documentId: string | undefined;
  reads: VerificationReads;
} {
  const coverage = useQuery({ ...issueCoverageQuery(issueKey), ...EVENT_FRESH });
  const results = useQuery({
    ...issueResultsQuery(issueKey),
    ...EVENT_FRESH,
    refetchOnMount: "always",
  });
  const checks = useMemo(() => results.data?.checks ?? [], [results.data]);
  const documentId = checks.length === 0 ? undefined : results.data?.verification_artifact_id;
  const blocks = useQuery({ ...artifactBlocksQuery(documentId ?? ""), enabled: false });
  const answered =
    coverage.data !== undefined &&
    results.data !== undefined &&
    (documentId === undefined || blocks.data !== undefined);
  const failed: Partial<Record<VerificationRead, FailedRead>> = {};
  if (standsFailed(coverage)) failed.coverage = failedRead(coverage);
  if (standsFailed(results)) failed.results = failedRead(results);
  if (documentId !== undefined && standsFailed(blocks)) failed.blocks = failedRead(blocks);
  const reads: VerificationReads =
    Object.keys(failed).length > 0
      ? { failed, state: "failed" }
      : answered
        ? { state: "answered" }
        : { state: "waiting" };
  return { checks, documentId, reads };
}

function failedRead(read: {
  readonly errorUpdateCount: number;
  readonly isFetching: boolean;
  readonly refetch: () => Promise<unknown>;
}): FailedRead {
  return {
    failure: read.errorUpdateCount,
    retry: () => void read.refetch(),
    retrying: read.isFetching,
  };
}
