import type { ApprovalReviewCorrectionInput } from "@legion/contracts/dispatch-api-v2";
import type { QueryClient } from "@tanstack/react-query";
import { api, type WriteRequest } from "../../api/client";
import type { Ask } from "../../api/types";
import { compareTimestamps } from "../../lib/timestamps";
import { ASK_FORM_WORDS } from "../ask-body/ask-body-words";
import { isApprovalReviewMoved } from "../writes/conflicts";
import { pageStorage, readEntry, shape } from "../writes/tab-storage";

export const approvalCorrectionReviewsKey = (askId: string) => [
  "approval-correction-reviews",
  askId,
];
const rejectedApprovalReviewsKey = (askId: string) => [
  "rejected-approval-correction-reviews",
  askId,
];
const refusalStorageKey = (askId: string) => `dispatch.approval-refusal:${askId}`;
const reviewReceiptSet = (ids: readonly string[]) => JSON.stringify([...ids].sort());
const storedReceiptSets = shape.array(shape.string);

function rejectedReceiptSets(client: QueryClient, askId: string): string[] {
  const cached = client.getQueryData<string[]>(rejectedApprovalReviewsKey(askId));
  if (cached !== undefined) return cached;
  const storage = pageStorage();
  const stored = storage === undefined ? undefined : readEntry(storage, refusalStorageKey(askId));
  return storedReceiptSets(stored) ? stored : [];
}

export function approvalReviewsWereRejected(
  client: QueryClient,
  askId: string,
  reviewIDs: readonly string[]
): boolean {
  return rejectedReceiptSets(client, askId).includes(reviewReceiptSet(reviewIDs));
}

function approvalReviewReceipts(request: WriteRequest | null | undefined) {
  if (request?.method !== "POST") return;
  const askId = /^\/api\/v2\/asks\/([\w-]+)\/approval-review-corrections$/u.exec(request.path)?.[1];
  const { body } = request;
  if (
    askId === undefined ||
    body === null ||
    typeof body !== "object" ||
    !("documents" in body) ||
    !Array.isArray(body.documents)
  ) {
    return;
  }
  const reviewIDs: string[] = [];
  for (const document of body.documents as unknown[]) {
    if (
      typeof document !== "object" ||
      document === null ||
      !("expected_review_id" in document) ||
      typeof document.expected_review_id !== "string"
    ) {
      return;
    }
    reviewIDs.push(document.expected_review_id);
  }
  if (reviewIDs.length === 0) return;
  return { askId, reviewIDs };
}

export function needsFreshApprovalReviews(
  client: QueryClient,
  request: WriteRequest | null | undefined
): boolean {
  const receipts = approvalReviewReceipts(request);
  return (
    receipts !== undefined &&
    approvalReviewsWereRejected(client, receipts.askId, receipts.reviewIDs)
  );
}

export function recordMovedApprovalReviews(
  client: QueryClient,
  request: WriteRequest | null,
  refusal: Error
): void {
  if (!isApprovalReviewMoved(refusal)) return;
  const receipts = approvalReviewReceipts(request);
  if (receipts === undefined) return;
  const { askId, reviewIDs } = receipts;
  const rejected = rejectedReceiptSets(client, askId);
  const receipt = reviewReceiptSet(reviewIDs);
  if (!rejected.includes(receipt)) {
    const updated = [...rejected, receipt];
    client.setQueryData(rejectedApprovalReviewsKey(askId), updated);
    try {
      pageStorage()?.setItem(refusalStorageKey(askId), JSON.stringify(updated));
    } catch {}
  }
  void client.invalidateQueries({ queryKey: approvalCorrectionReviewsKey(askId) });
}

export async function readApprovalCorrectionDocuments(
  ask: Ask
): Promise<ApprovalReviewCorrectionInput["documents"]> {
  const documents = ask.approval?.documents;
  if (!documents?.length) throw new Error(ASK_FORM_WORDS.approval_reviews_moved);
  return Promise.all(
    documents.map(async ({ artifact_id, version }) => {
      const [artifact, reviews] = await Promise.all([
        api.getArtifact(artifact_id),
        api.listArtifactReviews(artifact_id),
      ]);
      const approval = artifact?.approval;
      const current = reviews?.find((review) => review.kind === "person");
      if (
        approval?.kind !== "person" ||
        approval.at === undefined ||
        approval.version !== version ||
        approval.latest_version !== version ||
        current?.ask_id !== ask.id ||
        current.version !== version ||
        compareTimestamps(current.created_at, approval.at) !== 0
      ) {
        throw new Error(ASK_FORM_WORDS.approval_reviews_moved);
      }
      return { artifact_id, expected_review_id: current.id, version };
    })
  );
}
