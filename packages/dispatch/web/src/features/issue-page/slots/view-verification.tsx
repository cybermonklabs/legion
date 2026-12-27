import { useQuery } from "@tanstack/react-query";
import { type ReactNode, useMemo } from "react";
import { useLocation } from "react-router-dom";

import { primarySpec } from "../../../api/issue-cache";
import { artifactBlocksQuery, issueCoverageQuery, issueResultsQuery } from "../../../api/queries";
import type { CheckBlock } from "../../../api/types";
import { EVENT_FRESH, standsFailed } from "../../refs/reference-target";
import { useAddressTarget } from "../address-target";
import { AuthoredChecks } from "../../verification/VerificationTab";
import { issueAddress } from "../issue-address";
import { NoTooltips } from "../NoTooltips";
import { useOutlineReads } from "../outline-reads";
import { presetView } from "../presets";
import { blocksKey } from "../tree-read-state";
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
  const { failed, names, published, readsSettled, root } = useOutlineReads(issue);
  const { checks, documentId, reads } = useVerificationReads(issue.key);
  const authored = useMemo(() => {
    const needle = address.filter.trim().toLocaleLowerCase();
    return checks.filter((check) => {
      if (!check.ref.startsWith("dispatch://check/")) return false;
      if (needle === "") return true;
      const words = [check.text, check.negative_control, check.ref];
      for (const requirement of check.requirements ?? []) {
        words.push(requirement.text ?? requirement.ref);
      }
      return words.some((value) => value.toLocaleLowerCase().includes(needle));
    });
  }, [checks, address.filter]);
  const legacy = useMemo(() => checks.filter((check) => !check.ref.startsWith("dispatch://check/")), [checks]);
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
  const tells = useTellsAddressDrawn(
    failed,
    readsSettled,
    ["coverage", "results", ...(documentId === undefined ? [] : [blocksKey(documentId)])],
    onAddressDrawn
  );
  const addressed = useMemo(() => ({ named, tell: onAddressDrawn }), [named, onAddressDrawn]);
  return (
    <NoTooltips>
      <div className="flex w-full min-w-0 flex-col">
        <AuthoredChecks checks={authored} issue={issue.key} />
        <VerificationFilterBody
          {...(acts === undefined ? {} : { addressActs: acts })}
          {...(tells ? { addressed } : {})}
          checks={legacy}
          context={view.context}
          hasAuthoredContent={authored.length > 0}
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
  const coverage = useQuery({ ...issueCoverageQuery(issueKey), ...EVENT_FRESH });
  const results = useQuery({ ...issueResultsQuery(issueKey), ...EVENT_FRESH });
  const checks = useMemo(() => results.data?.checks ?? [], [results.data]);
  const documentId = checks.length === 0 ? undefined : results.data?.verification_artifact_id || undefined;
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
