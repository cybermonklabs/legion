import { beforeAll, expect, spyOn, test } from "bun:test";
import type { ArtifactReview } from "@legion/contracts";
import { within } from "@testing-library/react";
import { renderWithQueries } from "../../__tests__/query-provider";
import { api } from "../../api/client";
import { ReviewsDialog } from "../doc/ApprovalChip";
import { warmMarkdownRenderer } from "../refs/markdown-engine";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

test("Reviews labels a taken-back approval and change request while preserving standing reviews", async () => {
  const approval: ArtifactReview = {
    actor: { id: "alice", kind: "user" },
    artifact_id: "doc-1",
    ask_id: "ask-1",
    carries_version: null,
    content_sha256: null,
    content_sha256_source: null,
    created_at: "2026-11-11T00:00:00Z",
    id: "review-1",
    kind: "person",
    reason: null,
    state: "approved",
    version: 1,
  };
  const withdrawnAt = "2026-11-12T00:00:00Z";
  const takenApproval = { ...approval, withdrawn_at: withdrawnAt };
  const takenRequest = {
    ...approval,
    id: "review-2",
    reason: "Clarify the limit.",
    state: "changes_requested" as const,
    version: 2,
    withdrawn_at: withdrawnAt,
  };
  const standing = { ...approval, id: "review-3", version: 3 };
  const reads = spyOn(api, "listArtifactReviews").mockResolvedValue([
    takenApproval,
    takenRequest,
    standing,
  ]);
  const view = renderWithQueries(
    <ReviewsDialog artifactId="doc-1" issueKey="CORE-1" onClose={() => {}} />
  );
  try {
    const dialog = within(await view.findByRole("dialog", { name: "Reviews" }));
    const withdrawnApproval = await dialog.findByText(/alice took back approval of v1/);
    const withdrawnRequest = dialog.getByText(/alice took back the change request on v2/);
    const standingReview = dialog.getByText(/alice approved v3/);
    expect(within(withdrawnApproval).getByRole("time")).toHaveAttribute("datetime", withdrawnAt);
    expect(within(withdrawnRequest).getByRole("time")).toHaveAttribute("datetime", withdrawnAt);
    expect(within(standingReview).getByRole("time")).toHaveAttribute(
      "datetime",
      standing.created_at
    );
    expect(await dialog.findByText("Clarify the limit.")).toBeVisible();
  } finally {
    view.unmount();
    reads.mockRestore();
  }
});
