import { Property, PropertyGroup, type PropertyGroupFold } from "@legion/design/compositions";
import { type ReactNode, useRef } from "react";

import type { Artifact, IssueDetails } from "../../../api/types";
import { approvalPillClassName } from "../../../components/Pill";
import { pressClearance, pressClearanceAround } from "../../../theme/shell-classes";
import { requestedDocument, useWaitingItems } from "../../dashboard/useWaitingItems";
import { ApprovalChip } from "../../doc/ApprovalChip";
import { ApprovalSteps, StepReason } from "../../issue/ApprovalSteps";
import { gatedStepEntries, STEP_LABELS } from "../../issue/gated-steps";
import { useKeymap } from "../../shell/keymap";
import { chipOfLostAction, focusedApprovalAction } from "../approval-chip-box";
import { useFocusKeeper } from "../focus-keeper";
import { pageChrome } from "../page-structure";
import { CONTROL_LABELS } from "../page-words";
import { PROPERTY_LABELS } from "../property-labels";
import { GROUP_TITLES, groupId, rowMarks } from "./group-parts";

const REVIEW_FOCUS_FALLBACKS = [chipOfLostAction];

export function ReviewGroup({
  documentArtifact,
  fold,
  issue,
  reading,
  waiting = false,
}: {
  documentArtifact: Artifact | undefined;
  fold: PropertyGroupFold;
  issue: IssueDetails;
  reading: boolean;
  waiting?: boolean;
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
        <div
          className={`flex min-w-0 flex-wrap items-center gap-x-2 gap-y-1 ${pressClearance} ${pressClearanceAround}`}
          data-node-words=""
          data-testid="issue-review"
          ref={review}
        >
          {reading ? (
            <div
              className="contents"
              data-probe-review-waiting={String(waiting)}
              inert={waiting}
              style={waiting ? { visibility: "hidden" } : undefined}
            >
              <ReviewRows documentArtifact={documentArtifact} issue={issue} />
            </div>
          ) : null}
        </div>
      </Property>
    </PropertyGroup>
  );
}

function ReviewRows({
  documentArtifact,
  issue,
}: {
  documentArtifact: Artifact | undefined;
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
    <>
      {documentArtifact === undefined || stepHoldsPrimaryDocument ? null : approval === undefined ||
        approval.state === "draft" ? (
        <span className={approvalPillClassName("draft", "compact")} {...pageChrome}>
          {CONTROL_LABELS.not_requested}
        </span>
      ) : (
        <ApprovalChip
          artifact={documentArtifact}
          layout="contents"
          showActions
          size="compact"
          variant="header"
        />
      )}
      {documentArtifact === undefined || stepHoldsPrimaryDocument ? null : (
        <div className="min-w-0 basis-full">
          <StepReason
            entry={{ document: documentArtifact, label: STEP_LABELS.spec, step: "spec" }}
          />
        </div>
      )}
      {entries.length === 0 ? null : (
        <ApprovalSteps
          actionsTogether={false}
          actionsOn={[...new Set([...requested, issue.primary_artifact_id])]}
          entries={entries}
          layout="contents"
          primaryArtifactId={issue.primary_artifact_id}
          reasons
          size="compact"
          testId="issue-details-approval-steps"
          versions={{ asks: issue.open_asks ?? [], issueKey: issue.key }}
        />
      )}
    </>
  );
}
