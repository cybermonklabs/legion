import type { Artifact, IssueDetails } from "@legion/contracts";
import { Property, PropertyGroup, type PropertyGroupFold } from "@legion/design/compositions";
import { type ReactNode, useRef } from "react";
import { useKeymap } from "../../../hooks/keymap";
import { requestedDocument, useWaitingItems } from "../../dashboard/useWaitingItems";
import { ApprovalChip, ApprovalText, approvalRequested } from "../../doc/ApprovalChip";
import { ApprovalSteps, StepReason } from "../../issue/ApprovalSteps";
import { gatedStepEntries, primaryStepEntry } from "../../issue/gated-steps";
import { chipOfLostAction, focusedApprovalAction } from "../approval-chip-box";
import { useFocusKeeper } from "../focus-keeper";
import { PROPERTY_LABELS } from "../property-labels";
import { GROUP_TITLES, groupId, rowMarks } from "./group-parts";

const REVIEW_FOCUS_FALLBACKS = [chipOfLostAction];

export function ReviewGroup({
  documentArtifact,
  fold,
  issue,
  reading,
  specVersion,
}: {
  documentArtifact: Artifact | undefined;
  fold: PropertyGroupFold;
  issue: IssueDetails;
  reading: boolean;
  specVersion?: number | undefined;
}): ReactNode {
  const review = useRef<HTMLDivElement>(null);
  useFocusKeeper(review, REVIEW_FOCUS_FALLBACKS);
  useKeymap("issue", [
    {
      effect: "moves nothing",
      id: "approve",
      keys: "a",
      label: "Approve the focused approval request",
      run: () => focusedApprovalAction("approve", review.current)?.click(),
      when: () => focusedApprovalAction("approve", review.current) !== null,
    },
    {
      effect: "moves the reader",
      id: "request-changes",
      keys: "Shift+R",
      label: "Request changes on the focused approval request",
      run: () => focusedApprovalAction("request-changes", review.current)?.click(),
      when: () => focusedApprovalAction("request-changes", review.current) !== null,
    },
  ]);
  return (
    <PropertyGroup fold={fold} id={groupId("review")} title={GROUP_TITLES.review}>
      <Property
        label={PROPERTY_LABELS.approval}
        labelShown={false}
        marks={rowMarks(PROPERTY_LABELS.approval)}
      >
        <div className="contents" ref={review}>
          {reading ? (
            <ReviewRows
              documentArtifact={documentArtifact}
              issue={issue}
              specVersion={specVersion}
            />
          ) : null}
        </div>
      </Property>
    </PropertyGroup>
  );
}

function ReviewRows({
  documentArtifact,
  issue,
  specVersion,
}: {
  documentArtifact: Artifact | undefined;
  issue: IssueDetails;
  specVersion: number | undefined;
}): ReactNode {
  const waiting = useWaitingItems(issue.key, { trees: true }).items;
  const requested = waiting.flatMap((item) =>
    item.kind === "approval" ? [requestedDocument(item.ask, issue)] : []
  );
  const entries = gatedStepEntries(issue);
  const stepHoldsPrimaryDocument = entries.some(
    (entry) => entry.document?.id === issue.primary_artifact_id
  );
  return (
    <div
      className="flex min-w-0 flex-wrap items-center gap-x-2 gap-y-1 xl:any-pointer-coarse:gap-y-6"
      data-node-words=""
      data-testid="issue-review"
    >
      {documentArtifact === undefined || stepHoldsPrimaryDocument ? null : approvalRequested(
          documentArtifact.approval
        ) ? (
        <>
          <ApprovalChip
            artifact={documentArtifact}
            keepActionsTogether
            layout="contents"
            pageVersion={specVersion}
            quietActions
            showActions={requested.includes(documentArtifact.id)}
            size="compact"
            variant="header"
          />
          <StepReason entry={primaryStepEntry(documentArtifact)} />
        </>
      ) : (
        <ApprovalText size="page" wrap />
      )}
      {entries.length === 0 ? null : (
        <ApprovalSteps
          actionsOn={requested}
          entries={entries}
          layout="contents"
          primaryArtifactId={issue.primary_artifact_id}
          primaryPageVersion={specVersion}
          quietActions
          reasons
          size="compact"
          testId="issue-details-approval-steps"
          versions={{ asks: issue.open_asks ?? [], issueKey: issue.key }}
        />
      )}
    </div>
  );
}
