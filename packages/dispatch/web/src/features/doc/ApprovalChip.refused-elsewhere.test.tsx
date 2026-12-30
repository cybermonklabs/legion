import { expect, jest, test } from "bun:test";
import { QueryClientProvider } from "@tanstack/react-query";
import { render, screen, within } from "@testing-library/react";
import type { UserEvent } from "@testing-library/user-event";

import { realClock, tick } from "../../__tests__/fake-clock";
import { refusedBeforeKey } from "../../__tests__/refused-before-key";
import { keptBeforeReload, reloadWith, signedInClient } from "../../__tests__/reloaded-write";
import { answerArtifactReviews } from "../../__tests__/send-answers";
import { specFormRefusal, specFormRefusalBody } from "../../__tests__/spec-form-fixture";
import { stopTheLateWrite } from "../../__tests__/stop-late-write";
import { userOnFakeClock } from "../../__tests__/user";
import { ApiError, createArtifactReviewRequest, NetworkError } from "../../api/client";
import type { Artifact } from "../../api/types";
import { PendingWritesIndicator } from "../writes/PendingWritesIndicator";
import { writesOf } from "../writes/write-store";
import { ApprovalChip } from "./ApprovalChip";

const awaiting: Artifact = {
  approval: { carries_version: null, latest_version: 3, state: "awaiting" },
  created_at: "2026-09-09T00:00:00Z",
  created_by: { id: "alice", kind: "user" },
  id: "artifact-1",
  issue_key: "CORE-1",
  kind: "doc",
  name: "spec.md",
  primary: false,
  project: "CORE",
  ref_key: "CORE-1/spec",
  session_id: null,
  slug: "spec",
  versions: [],
};

const UNSURE = "Dispatch has not confirmed your review: it may have been made.";

const lost = () =>
  new NetworkError("/api/v1/artifacts/artifact-1/reviews", new TypeError("Failed to fetch"));

async function onChip(
  client: ReturnType<typeof signedInClient>,
  body: (chip: HTMLElement, user: UserEvent) => Promise<void>
): Promise<void> {
  jest.useFakeTimers();
  const page = render(
    <QueryClientProvider client={client}>
      <PendingWritesIndicator />
      <div data-testid="chip">
        <ApprovalChip artifact={awaiting} variant="header" />
      </div>
    </QueryClientProvider>
  );
  try {
    await body(screen.getByTestId("chip"), userOnFakeClock());
  } finally {
    page.unmount();
    writesOf(client).clear();
    realClock();
  }
}

const retryIn = (part: HTMLElement) => within(part).queryByRole("button", { name: "Retry" });

test("a stopped approval that Pending changes sends again and Dispatch refuses for the form of The Spec gives the chip the findings, with no Retry and no row", async () => {
  const reviews = answerArtifactReviews().mockImplementation(() => Promise.reject(lost()));
  const client = signedInClient();
  await onChip(client, async (chip, user) => {
    await user.click(within(chip).getByRole("button", { name: "Approve" }));
    await stopTheLateWrite(client);
    expect(within(chip).getByRole("alert").textContent).toStartWith(UNSURE);
    expect(retryIn(chip)).toBeInTheDocument();

    reviews.mockImplementation(() => Promise.reject(specFormRefusal()));
    const sent = reviews.mock.calls.length;
    await user.click(retryIn(screen.getByTestId("pending-writes")) as HTMLElement);
    await tick(0);
    expect(reviews).toHaveBeenCalledTimes(sent + 1);
    expect(writesOf(client).rows()).toEqual([]);
    expect(within(chip).getByRole("alert").textContent).toBe(specFormRefusalBody.error);
    expect(retryIn(chip)).toBeNull();
    expect(chip).not.toContainElement(document.activeElement as HTMLElement);
  });
});

test.each([
  {
    refused: new ApiError(409, { code: "VERSION_MOVED", error: "a newer version waits" }),
    said: `${UNSURE} Dispatch's last answer: "a newer version waits".`,
    why: "good",
  },
  {
    refused: specFormRefusal(),
    said: `${UNSURE} ${specFormRefusalBody.error}`,
    why: "the form of The Spec",
  },
])(
  "an approval that Dispatch refuses for $why after a doubt says both on the chip, with no Retry",
  async ({ refused, said }) => {
    const reviews = answerArtifactReviews()
      .mockRejectedValueOnce(lost())
      .mockRejectedValueOnce(refusedBeforeKey());
    await onChip(signedInClient(), async (chip, user) => {
      await user.click(within(chip).getByRole("button", { name: "Approve" }));
      await tick(2_000);
      expect(reviews).toHaveBeenCalledTimes(2);

      reviews.mockRejectedValueOnce(refused);
      await user.click(retryIn(chip) as HTMLElement);
      await tick(0);
      expect(reviews).toHaveBeenCalledTimes(3);
      expect(within(chip).getByRole("alert").textContent).toBe(said);
      expect(retryIn(chip)).toBeNull();
    });
  }
);

test("a kept approval whose Retry was refused before its key was read still says that it may have been made", async () => {
  const reviews = answerArtifactReviews().mockImplementation(() => new Promise<never>(() => {}));
  const { key, kept } = await keptBeforeReload({
    label: "Approval on spec.md",
    request: createArtifactReviewRequest(awaiting.id, { state: "approved" }),
    subject: `review:${awaiting.id}`,
  });
  reviews.mockImplementation(() => Promise.reject(refusedBeforeKey()));
  await onChip(reloadWith(key, kept).client, async (chip, user) => {
    expect(chip.textContent).toContain(UNSURE);
    await user.click(retryIn(chip) as HTMLElement);
    await tick(0);
    expect(reviews).toHaveBeenCalledTimes(2);
    expect(within(chip).getByRole("alert").textContent).toBe(
      `${UNSURE} Dispatch's last answer: "This attempt was forbidden".`
    );
  });
});
