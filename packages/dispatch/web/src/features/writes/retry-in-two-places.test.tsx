import { expect, jest, test } from "bun:test";
import type { Artifact, ArtifactReview } from "@legion/contracts";
import { QueryClientProvider } from "@tanstack/react-query";
import { act, render, screen, within } from "@testing-library/react";
import { realClock, tick } from "../../__tests__/fake-clock";
import { refusedBeforeKey } from "../../__tests__/refused-before-key";
import { signedInClient } from "../../__tests__/reloaded-write";
import { answerArtifactReviews } from "../../__tests__/send-answers";
import { userOnFakeClock } from "../../__tests__/user";
import { NetworkError } from "../../api/client";
import { ApprovalChip } from "../doc/ApprovalChip";
import { SEND_DEADLINE_MS } from "./keyed-write";
import { PendingWritesIndicator } from "./PendingWritesIndicator";
import { writesOf } from "./useWrites";

const awaiting: Artifact = {
  approval: { carries_version: null, latest_version: 3, state: "awaiting" },
  created_at: "2026-09-09T00:00:00Z",
  created_by: { id: "alice", kind: "user" },
  id: "artifact-1",
  issue_key: "CORE-1",
  kind: "doc",
  name: "Design notes",
  primary: false,
  project: "CORE",
  ref_key: "CORE-1/design-notes",
  session_id: null,
  slug: "design-notes",
  versions: [],
};

const droppedReview = () =>
  new NetworkError("/api/v1/artifacts/artifact-1/reviews", new TypeError("Failed to fetch"));

const approvedReview: ArtifactReview = {
  actor: { id: "alice", kind: "user" },
  artifact_id: "artifact-1",
  ask_id: null,
  carries_version: null,
  content_sha256: null,
  content_sha256_source: null,
  created_at: "2026-09-11T00:00:00Z",
  id: "review-1",
  kind: "person",
  reason: null,
  state: "approved",
  version: 3,
};

test("an approval that Pending changes sent again and the reader stopped is recorded once by the chip's Retry", async () => {
  jest.useFakeTimers();
  const user = userOnFakeClock();
  const landed = Promise.withResolvers<ArtifactReview>();
  const recorded = new Set<string>();
  const record = (key: string) => {
    recorded.add(key);
    return approvedReview;
  };
  const createArtifactReview = answerArtifactReviews()
    .mockRejectedValueOnce(droppedReview())
    .mockRejectedValueOnce(refusedBeforeKey())
    .mockImplementationOnce((_id, _input, { key }) => {
      record(key);
      return landed.promise;
    })
    .mockImplementation(async (_id, _input, { key }) => record(key));
  const queryClient = signedInClient();
  const page = render(
    <QueryClientProvider client={queryClient}>
      <PendingWritesIndicator />
      <div data-testid="chip">
        <ApprovalChip artifact={awaiting} read={["artifact", awaiting.id]} variant="header" />
      </div>
    </QueryClientProvider>
  );

  try {
    const chip = within(screen.getByTestId("chip"));
    await user.click(chip.getByRole("button", { name: "Approve" }));
    await tick(2_000);
    expect(createArtifactReview).toHaveBeenCalledTimes(2);

    const corner = within(screen.getByTestId("pending-writes"));
    await user.click(corner.getByRole("button", { name: "Retry" }));
    await tick(SEND_DEADLINE_MS + 1_000);
    expect(createArtifactReview).toHaveBeenCalledTimes(3);
    await user.click(screen.getAllByRole("button", { name: "Stop trying" })[0] as HTMLElement);
    await act(async () => landed.reject(droppedReview()));
    await tick(0);
    expect(recorded.size).toBe(1);

    await user.click(chip.getByRole("button", { name: "Retry" }));
    await tick(0);
    expect(createArtifactReview).toHaveBeenCalledTimes(4);
    expect(recorded.size).toBe(1);
    expect(chip.queryByRole("alert")).toBeNull();
    expect(screen.queryByTestId("pending-writes")).toBeNull();
  } finally {
    page.unmount();
    writesOf(queryClient).clear();
    realClock();
  }
});
