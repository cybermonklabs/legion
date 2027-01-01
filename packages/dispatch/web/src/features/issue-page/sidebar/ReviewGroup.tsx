import { Property, PropertyGroup, type PropertyGroupFold } from "@legion/design/compositions";
import type { ReactNode } from "react";

import type { Artifact, IssueDetails } from "../../../api/types";
import { approvalPillClassName } from "../../../components/Pill";
import { requestedDocument, useWaitingItems } from "../../dashboard/useWaitingItems";
import { ApprovalChip } from "../../doc/ApprovalChip";
import { ApprovalSteps } from "../../issue/ApprovalSteps";
import { gatedStepEntries } from "../../issue/gated-steps";
import { pageChrome } from "../page-structure";
import { CONTROL_LABELS } from "../page-words";
import { PROPERTY_LABELS } from "../property-labels";
import { GROUP_TITLES, groupId, rowMarks } from "./group-parts";

export function ReviewGroup({
  documentArtifact,
  fold,
  issue,
}: {
  documentArtifact: Artifact | undefined;
  fold: PropertyGroupFold;
  issue: IssueDetails;
}): ReactNode {
  const waiting = useWaitingItems(issue.key, { trees: true }).items;
  const requested = waiting.flatMap((item) =>
    item.kind === "approval" ? [requestedDocument(item.ask, issue)] : []
  );
  const entries = gatedStepEntries(issue);
  const stepHoldsPrimaryDocument = entries.some(
    (entry) => entry.document?.id === issue.primary_artifact_id
  );
  const approval = documentArtifact?.approval;
  return (
    <PropertyGroup fold={fold} id={groupId("review")} title={GROUP_TITLES.review}>
      <Property
        label={PROPERTY_LABELS.approval}
        labelShown={false}
        marks={rowMarks(PROPERTY_LABELS.approval)}
      >
        <div
          className="flex min-w-0 flex-wrap items-center gap-x-2 gap-y-1"
          data-node-words=""
          data-testid="issue-review"
        >
          {documentArtifact === undefined || stepHoldsPrimaryDocument ? null : approval ===
              undefined || approval.state === "draft" ? (
            <span className={approvalPillClassName("draft", "compact")} {...pageChrome}>
              {CONTROL_LABELS.not_requested}
            </span>
          ) : (
            <ApprovalChip
              artifact={documentArtifact}
              keepActionsTogether
              layout="contents"
              quietActions
              showActions={approval?.state === "awaiting" || approval?.state === "stale"}
              size="compact"
              variant="header"
            />
          )}
          {entries.length === 0 ? null : (
            <ApprovalSteps
              actionsOn={requested}
              entries={entries}
              layout="contents"
              primaryArtifactId={issue.primary_artifact_id}
              quietActions
              reasons
              size="compact"
              testId="issue-details-approval-steps"
              versions={{ asks: issue.open_asks ?? [], issueKey: issue.key }}
            />
          )}
        </div>
      </Property>
    </PropertyGroup>
  );
}
