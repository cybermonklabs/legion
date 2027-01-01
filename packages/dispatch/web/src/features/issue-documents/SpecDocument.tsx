import { useQuery } from "@tanstack/react-query";
import { type ComponentProps, type ReactNode, useState } from "react";

import { issueCoverageQuery } from "../../api/queries";
import { EmptyState } from "../../components/EmptyState";
import { dangerText } from "../../theme/shell-classes";
import { ArtifactDocument } from "../artifacts/ArtifactDocument";
import { PANEL_CONTENT } from "./panel-content";

export function SpecDocument({
  besideTree,
  issueKey,
  ...documentProps
}: Omit<ComponentProps<typeof ArtifactDocument>, "requirementCoverage"> & {
  besideTree: boolean;
  issueKey: string;
}): ReactNode {
  const coverage = useQuery(issueCoverageQuery(issueKey, false));
  const requirements =
    coverage.isError || coverage.data === undefined
      ? undefined
      : (coverage.data.requirements ?? []);
  const live = documentProps.version === undefined;
  const [documentHasWords, setDocumentHasWords] = useState<boolean | undefined>(undefined);
  return (
    <div className="space-y-4">
      <ArtifactDocument
        {...documentProps}
        firstTextTiming={PANEL_CONTENT}
        onFirstText={setDocumentHasWords}
        requirementCoverage={{ requirements }}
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
