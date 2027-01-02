import type { Artifact, IssueDetails } from "@legion/contracts";
import { Property, PropertyGroup, type PropertyGroupFold } from "@legion/design/compositions";
import { type ReactNode, useRef, useState } from "react";

import { LoadingLine } from "../../../components/LoadingLine";
import { useKeymap } from "../../../hooks/keymap";
import { pressClearance, pressClearanceAround } from "../../../theme/shell-classes";
import { requestedDocument, useWaitingItems } from "../../dashboard/useWaitingItems";
import { ApprovalSteps } from "../../issue/ApprovalSteps";
import { gatedStepEntries, primaryStepEntry } from "../../issue/gated-steps";
import { chipOfLostAction, focusedApprovalAction } from "../approval-chip-box";
import { useFocusKeeper } from "../focus-keeper";
import { pageChrome } from "../page-structure";
import { ANSWER_LINES } from "../page-words";
import { PROPERTY_LABELS } from "../property-labels";
import { GROUP_TITLES, groupId, rowMarks } from "./group-parts";

const REVIEW_FOCUS_FALLBACKS = [chipOfLostAction];

export function hasReview(documentArtifact: Artifact | undefined, issue: IssueDetails): boolean {
  return documentArtifact !== undefined || gatedStepEntries(issue).length > 0;
}

export function ReviewGroup({
  documentArtifact,
  fold,
  issue,
  reading,
  settled,
  specVersion,
}: {
  documentArtifact: Artifact | undefined;
  fold: PropertyGroupFold;
  issue: IssueDetails;
  reading: boolean;
  settled: boolean;
  specVersion?: number | undefined;
}): ReactNode {
  const review = useRef<HTMLDivElement>(null);
  const [drawnFor, setDrawnFor] = useState<string | null>(null);
  const shown = settled || drawnFor === issue.key;
  if (reading && shown && drawnFor !== issue.key) setDrawnFor(issue.key);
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
          {!reading ? null : shown ? (
            <div className="w-full min-w-0">
              <ReviewRows
                documentArtifact={documentArtifact}
                issue={issue}
                specVersion={specVersion}
              />
            </div>
          ) : (
            <LoadingLine className="text-xs" tone="quiet" {...pageChrome}>
              {ANSWER_LINES.loading_review}
            </LoadingLine>
          )}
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
  const gated = gatedStepEntries(issue);
  const entries =
    documentArtifact === undefined ||
    gated.some((entry) => entry.step === "spec" || entry.document?.id === issue.primary_artifact_id)
      ? gated
      : [primaryStepEntry(documentArtifact), ...gated];
  const drawn = new Set(entries.flatMap((entry) => entry.document?.id ?? []));
  const actionsOn = [...new Set([...requested, issue.primary_artifact_id])].filter((id) =>
    drawn.has(id)
  );
  return entries.length === 0 ? null : (
    <ApprovalSteps
      actionsOn={actionsOn}
      entries={entries}
      primaryArtifactId={issue.primary_artifact_id}
      primaryPageVersion={specVersion}
      reasons
      size="compact"
      testId="issue-details-approval-steps"
      versions={{ asks: issue.open_asks ?? [], issueKey: issue.key }}
    />
  );
}
