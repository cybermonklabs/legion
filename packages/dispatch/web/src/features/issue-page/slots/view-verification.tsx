import type { CheckBlock } from "@legion/contracts";
import { type FetchStatus, hashKey, type QueryKey, useQuery } from "@tanstack/react-query";
import { type ReactNode, useMemo } from "react";
import { useLocation } from "react-router-dom";
import { primarySpec } from "../../../api/issue-cache";
import { useRowAnswer } from "../../../api/page-error";
import { artifactBlocksQuery, issueCoverageQuery, issueResultsQuery } from "../../../api/queries";
import { useRowReads } from "../../../hooks/row-reads";
import { EVENT_FRESH } from "../../refs/reference-queries";
import { standsFailed } from "../../refs/reference-target";
import { useAddressTarget } from "../address-target";
import { issueAddress } from "../issue-address";
import { NoTooltips } from "../NoTooltips";
import { useOutlineReads } from "../outline-reads";
import { presetView } from "../presets";
import { blocksKey, type ReadKey } from "../tree-read-state";
import { treeReadKeys } from "../useIssueTree";
import {
  type FailedRead,
  queryTyped,
  VerificationFilterBody,
  type VerificationRead,
  type VerificationReads,
} from "../verification-filter/VerificationFilterBody";
import { useTellsAddressDrawn } from "./refused-reads";
import type { ViewSlotProps } from "./stage";

export function ViewVerificationSlot({
  acts,
  issue,
  onAddressDrawn,
  route,
}: ViewSlotProps): ReactNode {
  const { hash, search } = useLocation();
  const address = issueAddress(route, search, hash, primarySpec(issue)?.slug);
  const { checks, documentId, reads } = useVerificationReads(issue.key);
  const own: readonly ReadKey[] = [
    "coverage",
    "results",
    ...(documentId === undefined ? [] : [blocksKey(documentId)]),
  ];
  const { failed, names, published, readsSettled, root } = useOutlineReads(issue, own);
  useRowReads(treeReadKeys(issue));
  const { named } = useAddressTarget(root, address);
  const revealed = [...named].at(0);
  const view = useMemo(
    () => presetView(root, "verification", address.filter, named),
    [address.filter, named, root]
  );
  const typed = queryTyped(address.filter);
  const whole = useMemo(
    () => (typed ? presetView(root, "verification", "", named).root : undefined),
    [named, root, typed]
  );
  const tells = useTellsAddressDrawn(failed, readsSettled, own, onAddressDrawn);
  const addressed = useMemo(() => ({ named, tell: onAddressDrawn }), [named, onAddressDrawn]);
  return (
    <NoTooltips>
      {}
      <div className="flex w-full min-w-0 flex-col">
        <VerificationFilterBody
          {...(acts === undefined ? {} : { addressActs: acts })}
          {...(tells ? { addressed } : {})}
          checks={checks}
          context={view.context}
          namesLine={names}
          published={published}
          reads={reads}
          readsSettled={readsSettled}
          {...(revealed === undefined ? {} : { reveal: revealed })}
          view={view.root}
          whole={whole}
        />
      </div>
    </NoTooltips>
  );
}

export function useVerificationReads(issueKey: string): {
  checks: readonly CheckBlock[];
  documentId: string | undefined;
  reads: VerificationReads;
} {
  const coverageQuery = issueCoverageQuery(issueKey);
  const coverage = useRowAnswer(
    coverageQuery.queryKey,
    useQuery({ ...coverageQuery, ...EVENT_FRESH })
  );
  const resultsQuery = issueResultsQuery(issueKey);
  const results = useRowAnswer(
    resultsQuery.queryKey,
    useQuery({ ...resultsQuery, ...EVENT_FRESH, refetchOnMount: "always" })
  );
  const checks = useMemo(() => results.data?.checks ?? [], [results.data]);
  const documentId = checks.length === 0 ? undefined : results.data?.verification_artifact_id;
  const blocksQuery = artifactBlocksQuery(documentId ?? "");
  const blocks = useRowAnswer(blocksQuery.queryKey, useQuery({ ...blocksQuery, enabled: false }));
  const answered =
    coverage.data !== undefined &&
    results.data !== undefined &&
    (documentId === undefined || blocks.data !== undefined);
  const failed: Partial<Record<VerificationRead, FailedRead>> = {};
  if (standsFailed(coverage)) failed.coverage = failedRead(coverage, coverageQuery);
  if (standsFailed(results)) failed.results = failedRead(results, resultsQuery);
  if (documentId !== undefined && standsFailed(blocks)) {
    failed.blocks = failedRead(blocks, blocksQuery);
  }
  const reads: VerificationReads =
    Object.keys(failed).length > 0
      ? { failed, state: "failed" }
      : answered
        ? { state: "answered" }
        : { state: "waiting" };
  return { checks, documentId, reads };
}

function failedRead(
  read: {
    readonly error: unknown;
    readonly errorUpdateCount: number;
    readonly fetchStatus: FetchStatus;
    readonly refetch: () => Promise<unknown>;
  },
  { queryKey }: { readonly queryKey: QueryKey }
): FailedRead {
  return {
    error: read.error,
    failure: read.errorUpdateCount,
    hashes: [hashKey(queryKey)],
    retry: () => void read.refetch(),
    retrying: read.fetchStatus !== "idle",
  };
}
