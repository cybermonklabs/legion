import { type ReactNode, useContext } from "react";

import type { Artifact, InboxRow } from "../../api/types";
import { EarlierApproval } from "../ask-body/EarlierApproval";
import { ApprovalChip } from "../doc/ApprovalChip";
import {
  ApprovalRequestReview,
  requestDocumentsApproved,
  useRequestDocuments,
} from "./ApprovalRequestReview";
import { rowApprovalGate } from "./list-row";
import { ApprovalLines, HeadReviewsContext } from "./ReadingPaneHead";

/** The request's own review controls, kept in the card body rather than a second head. */
export function ApprovalPaneControls({
  artifact,
  ask,
  onAnswered,
}: {
  artifact: Artifact | undefined;
  ask: InboxRow;
  onAnswered: (askId: string) => void;
}): ReactNode {
  const reviews = useContext(HeadReviewsContext);
  const approval = ask.kind === "approval" ? ask.approval : undefined;
  const documents = useRequestDocuments(approval, artifact !== undefined);
  const gate = rowApprovalGate({ ask, kind: "ask" });
  const lead = approval === undefined ? undefined : artifact;
  const review =
    lead === undefined ? undefined : (
      <ApprovalChip
        approve={false}
        artifact={lead}
        onReviewFailed={() => reviews?.failed(ask.id)}
        onReviewSent={() => reviews?.sent(ask.id)}
        onReviewed={() => onAnswered(ask.id)}
        variant="header"
      />
    );
  const reviewDocument =
    lead?.approval !== undefined &&
    lead.approval.state !== "draft" &&
    gate?.some((line) => line.artifact_id === lead.id)
      ? lead.id
      : undefined;

  return (
    <div className="flex flex-wrap items-center gap-x-2 gap-y-1" data-inbox-approval-controls="">
      {lead === undefined ? null : (
        <ApprovalRequestReview
          artifact={lead}
          ask={ask}
          documents={documents}
          onAnswered={onAnswered}
        />
      )}
      {reviewDocument === undefined ? review : null}
      <ApprovalLines gate={gate} review={review} reviewDocument={reviewDocument} />
      {lead !== undefined && ask.approval !== undefined && requestDocumentsApproved(documents) ? (
        <EarlierApproval approval={ask.approval} />
      ) : null}
    </div>
  );
}
