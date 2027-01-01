import { useQuery } from "@tanstack/react-query";
import { type ComponentProps, type ReactNode, useMemo, useState } from "react";

import { issueCoverageQuery, standingResultsQuery } from "../../api/queries";
import type { CheckBlock } from "../../api/types";
import { EmptyState } from "../../components/EmptyState";
import { successText } from "../../theme/classes";
import { dangerText, textMutedOnSurfaceMuted } from "../../theme/shell-classes";
import { ArtifactDocument } from "../artifacts/ArtifactDocument";
import type { RequirementStanding } from "../doc/requirement-marks";
import { type StatementState, VERIFICATION_WORDS } from "../issue-page/page-words";
import { PANEL_CONTENT } from "./panel-content";

const STANDING_TONES: Readonly<Record<StatementState, string>> = {
  met: successText,
  not_met: dangerText,
  unknown: textMutedOnSurfaceMuted,
};

function standingOf(checks: readonly CheckBlock[]): StatementState {
  if (checks.every((check) => check.pass_stands.answer === "yes")) return "met";
  if (checks.some((check) => check.pass_stands.answer === "no")) return "not_met";
  return "unknown";
}

export function requirementStandings(
  checks: readonly CheckBlock[]
): ReadonlyMap<string, RequirementStanding> {
  const served = new Map<string, CheckBlock[]>();
  for (const check of checks) {
    for (const requirement of check.serves ?? []) {
      served.set(requirement, [...(served.get(requirement) ?? []), check]);
    }
  }
  return new Map(
    [...served].map(([requirement, serving]) => {
      const state = standingOf(serving);
      return [
        requirement,
        { state, tone: STANDING_TONES[state], words: VERIFICATION_WORDS.states[state] },
      ];
    })
  );
}

export function SpecDocument({
  active = true,
  besideTree,
  issueKey,
  ...documentProps
}: Omit<ComponentProps<typeof ArtifactDocument>, "requirementCoverage"> & {
  active?: boolean;
  besideTree: boolean;
  issueKey: string;
}): ReactNode {
  const coverage = useQuery(issueCoverageQuery(issueKey, false));
  const live = documentProps.version === undefined;
  const results = useQuery({
    ...standingResultsQuery(issueKey, true),
    enabled: active && live,
    staleTime: 0,
  });
  const requirements =
    coverage.isError || coverage.data === undefined
      ? undefined
      : (coverage.data.requirements ?? []);
  const checks = results.data?.checks;
  const standings = useMemo(
    () => (checks === undefined || checks === null ? undefined : requirementStandings(checks)),
    [checks]
  );
  const [documentHasWords, setDocumentHasWords] = useState<boolean | undefined>(undefined);
  return (
    <div className="space-y-4">
      <ArtifactDocument
        {...documentProps}
        firstTextTiming={PANEL_CONTENT}
        onFirstText={setDocumentHasWords}
        requirementCoverage={{ requirements, standings }}
      />
      {live && coverage.isError ? (
        <p className={dangerText}>Could not load the requirement coverage.</p>
      ) : null}
      {live && !besideTree && requirements?.length === 0 ? (
        <EmptyState
          elementTiming={documentHasWords === false ? "issue-panel-empty" : undefined}
          key={documentHasWords === false ? "marked" : "unmarked"}
          label="Requirements empty state"
          message="This spec marks no requirements."
        />
      ) : null}
    </div>
  );
}
