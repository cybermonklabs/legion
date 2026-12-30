import type { ApprovalReviewCorrectionInput } from "@legion/contracts/dispatch-api-v2";
import { api } from "../../api/client";
import type { Ask } from "../../api/types";
import { ASK_FORM_WORDS } from "../ask-body/ask-body-words";

export function approvalCorrectionSession(ask: Ask): string | undefined {
  if (ask.kind !== "approval" || ask.answer?.act == null) return undefined;
  return (
    ask.answer.act.session ||
    (ask.author.kind === "session" ? ask.author.id : ask.author.act?.session) ||
    undefined
  );
}

export async function readApprovalCorrectionDocuments(
  ask: Ask
): Promise<ApprovalReviewCorrectionInput["documents"]> {
  const documents = ask.approval?.documents;
  if (!documents?.length) throw new Error(ASK_FORM_WORDS.approval_reviews_moved);
  return Promise.all(
    documents.map(async ({ artifact_id, version }) => {
      const reviews = await api.listArtifactReviews(artifact_id);
      const current = reviews?.find((review) => review.kind === "person");
      if (current?.ask_id !== ask.id || current.version !== version) {
        throw new Error(ASK_FORM_WORDS.approval_reviews_moved);
      }
      return { artifact_id, expected_review_id: current.id, version };
    })
  );
}
