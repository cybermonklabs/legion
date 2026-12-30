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
import { KEPT_ORDERS, walkKeptRefusals } from "../../__tests__/walk-kept-refusals";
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

async function onKeptChip(
  body: (
    chip: HTMLElement,
    client: ReturnType<typeof signedInClient>,
    reviews: ReturnType<typeof answerArtifactReviews>
  ) => Promise<void>
): Promise<void> {
  const reviews = answerArtifactReviews().mockImplementation(() => new Promise<never>(() => {}));
  const { key, kept } = await keptBeforeReload({
    label: "Approval on spec.md",
    request: createArtifactReviewRequest(awaiting.id, { state: "approved" }),
    subject: `review:${awaiting.id}`,
  });
  const { client } = reloadWith(key, kept);
  await onChip(client, async (chip) => {
    expect(chip.textContent).toContain(UNSURE);
    await body(chip, client, reviews);
  });
}

test.each([...KEPT_ORDERS])(
  "an approval kept over a reload says beside the title what its row in Pending changes says, sent again by $order",
  async ({ steps }) => {
    await onKeptChip(async (chip, client, sent) => {
      await walkKeptRefusals({ client, doubt: UNSURE, place: () => chip, sent, steps });
    });
  }
);

const REFUSED_NOW = "no review now";
const refusedNow = () => new ApiError(422, { code: "REVIEW_INVALID", error: REFUSED_NOW });

test("a new Approve takes the place of a kept approval that Dispatch refused, and keeps one in doubt in Pending changes", async () => {
  await onKeptChip(async (chip, client, reviews) => {
    const user = userOnFakeClock();
    reviews.mockImplementation(() => Promise.reject(refusedNow()));
    await user.click(retryIn(chip) as HTMLElement);
    await tick(0);
    expect(within(chip).getByRole("alert").textContent).toStartWith(REFUSED_NOW);
    expect(screen.getByTestId("pending-writes").textContent).toContain(REFUSED_NOW);

    reviews.mockImplementation(() => new Promise<never>(() => {}));
    await user.click(within(chip).getByRole("button", { name: "Approve" }));
    await tick(0);
    expect(within(chip).queryByRole("alert")).toBeNull();
    expect(chip.textContent).not.toContain(REFUSED_NOW);
    const rows = writesOf(client).rows();
    expect(rows.map(({ resumed, status }) => ({ resumed, status }))).toEqual([
      { resumed: false, status: "sending" },
    ]);
  });
  await onKeptChip(async (chip, client) => {
    await userOnFakeClock().click(within(chip).getByRole("button", { name: "Approve" }));
    await tick(0);
    expect(writesOf(client).rows()).toHaveLength(2);
  });
});

test("a kept approval that Dispatch refused does not come back when a refused Request changes is cancelled", async () => {
  await onKeptChip(async (chip, client, reviews) => {
    const user = userOnFakeClock();
    reviews.mockImplementation(() => Promise.reject(refusedNow()));
    await user.click(retryIn(chip) as HTMLElement);
    await tick(0);
    expect(within(chip).getByRole("alert").textContent).toStartWith(REFUSED_NOW);

    await user.click(within(chip).getByRole("button", { name: "Request changes" }));
    const dialog = screen.getByRole("dialog", { name: "Request changes" });
    await user.type(within(dialog).getByRole("textbox"), "Shorten it.");
    await user.click(within(dialog).getByRole("button", { name: "Request changes" }));
    await tick(0);
    expect(dialog.textContent).toContain("Could not request changes.");
    await user.click(within(dialog).getByRole("button", { name: "Cancel" }));
    await tick(0);
    expect(screen.queryByRole("dialog")).toBeNull();
    expect(within(chip).queryByRole("alert")).toBeNull();
    expect(chip.textContent).not.toContain(REFUSED_NOW);
    const rows = writesOf(client).rows();
    expect(rows.map(({ label }) => label)).toEqual(["Change request on spec.md"]);
  });
});
