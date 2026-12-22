import { beforeAll, expect, jest, spyOn, test } from "bun:test";
import { QueryClient, QueryClientProvider, useQuery } from "@tanstack/react-query";
import { act, render, renderHook, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { type ReactNode, useState } from "react";
import { MemoryRouter, useLocation, useNavigate } from "react-router-dom";
import { realClock, tick } from "../../__tests__/fake-clock";
import { afterFrameAndTasks } from "../../__tests__/frames";
import { heldNotDisabled, pressHeld } from "../../__tests__/held-press";
import { keyedAttempt } from "../../__tests__/keyed-attempt";
import {
  keptBeforeReload,
  keptWriteOf,
  reloadWith,
  signedInClient,
} from "../../__tests__/reloaded-write";
import { answerArtifactReviews } from "../../__tests__/send-answers";
import { specFormRefusal, specFormRefusalBody } from "../../__tests__/spec-form-fixture";
import { stopTheLateWrite } from "../../__tests__/stop-late-write";
import { userOnFakeClock } from "../../__tests__/user";
import {
  ApiError,
  api,
  createArtifactReviewRequest,
  NetworkError,
  REQUEST_DEADLINE_MS,
} from "../../api/client";
import type { Artifact, ArtifactApproval, ArtifactReview } from "../../api/types";
import { ArtifactHeader } from "../artifacts/ArtifactHeader";
import { ApprovalSteps } from "../issue/ApprovalSteps";
import { emulateChromiumFocusFixup } from "../issue-page/chromium-focus-fixup";
import { NoTooltips } from "../issue-page/NoTooltips";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { buildIssuePath, parseIssuePath } from "../refs/page-routes";
import { SEND_DEADLINE_MS, SendStoppedError, stoppedWriteNote } from "../writes/keyed-write";
import { PendingWritesIndicator } from "../writes/PendingWritesIndicator";
import { writesOf } from "../writes/write-store";
import { ApprovalChip, type ApprovalChipProps } from "./ApprovalChip";
import {
  type FormRefusalPress,
  pressOfKeptRetry,
  pressOn,
  setFormRefusal,
  takeFormRefusalFocus,
  useRefusalSurface,
} from "./form-refusals";

// The rows draw through the shared renderer, whose Markdown engine loads lazily, and they run in
// random order, so the file loads the engine before its first row, whichever row that is.
beforeAll(async () => {
  await warmMarkdownRenderer();
});

/** An approval as a case writes it for `artifact`, which gives it `carries_version` null: the
 *  latest review of no document these cases draw is a carry. */
type UncarriedApproval = Omit<ArtifactApproval, "carries_version">;

function artifact(approval: UncarriedApproval | undefined): Artifact {
  return {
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
    ...(approval === undefined ? {} : { approval: { ...approval, carries_version: null } }),
  };
}

function renderChip(
  target: Artifact,
  variant?: "header" | "list",
  {
    page = false,
    ...options
  }: Pick<ApprovalChipProps, "onReviewed"> & {
    page?: boolean;
  } = {}
) {
  const queryClient = new QueryClient({
    defaultOptions: { mutations: { retry: false }, queries: { retry: false } },
  });
  const chip = <ApprovalChip artifact={target} variant={variant} {...options} />;
  return render(
    <QueryClientProvider client={queryClient}>
      {page ? <NoTooltips>{chip}</NoTooltips> : chip}
    </QueryClientProvider>
  );
}

test("renders nothing when the artifact carries no approval", () => {
  const view = renderChip(artifact(undefined), "header");
  try {
    expect(view.container.firstChild).toBeNull();
  } finally {
    view.unmount();
  }
});

test("renders nothing for a draft document in every variant", () => {
  for (const variant of ["list", "header"] as const) {
    const view = renderChip(artifact({ latest_version: 1, state: "draft" }), variant);
    try {
      expect(view.container.firstChild).toBeNull();
    } finally {
      view.unmount();
    }
  }
});

test("renders each approval state's label", () => {
  const cases: Array<[UncarriedApproval, string]> = [
    [{ latest_version: 3, state: "awaiting" }, "Awaiting approval"],
    [{ latest_version: 3, state: "approved", version: 3 }, "Approved v3"],
    [{ latest_version: 3, state: "changes_requested", version: 2 }, "Changes requested"],
    [
      // One request covering a spec and its issue's Verification document names both.
      {
        documents: [
          { artifact_id: "artifact-1", name: "spec.md", requested_version: 3, version: 3 },
          { artifact_id: "artifact-2", name: "verification.md", requested_version: 2, version: 2 },
        ],
        latest_version: 3,
        state: "awaiting",
      },
      "Awaiting approval of spec.md v3 and verification.md v2",
    ],
    // A plan is approved by its plan review, never by a person.
    [
      { kind: "plan_review", latest_version: 3, state: "approved", version: 3 },
      "Approved by plan review v3",
    ],
    [
      { kind: "plan_review", latest_version: 4, state: "stale", version: 3 },
      "Approved by plan review v3 · changed since",
    ],
  ];
  for (const [approval, label] of cases) {
    const view = renderChip(artifact(approval), "list");
    try {
      expect(screen.getByRole("button", { name: label })).not.toBeNull();
    } finally {
      view.unmount();
    }
  }
});

test("a stale approval's label and title carry both the approved and latest version", () => {
  const view = renderChip(artifact({ latest_version: 5, state: "stale", version: 2 }), "list");
  try {
    const chip = screen.getByRole("button", { name: "Approved v2 · changed since" });
    expect(chip.title).toContain("version 2");
    expect(chip.title).toContain("is 5");
  } finally {
    view.unmount();
  }
});

// The longest label the chip draws is wider than a phone, and the pill answers that by wrapping
// rather than by hiding any of it: the button carries the whole label as its own text, and no
// `title` stands in for words a reader would otherwise not see (a tooltip is no reading on a
// phone, as the step reason line below the list says too).
test("the longest awaiting label is the chip's whole text, with no title standing in for it", () => {
  const view = renderChip(
    artifact({
      documents: [
        { artifact_id: "artifact-1", name: "spec.md", requested_version: 1, version: 1 },
        { artifact_id: "artifact-2", name: "verification.md", requested_version: 1, version: 1 },
      ],
      latest_version: 1,
      state: "awaiting",
    }),
    "header"
  );
  try {
    const label = "Awaiting approval of spec.md v1 and verification.md v1";
    const chip = screen.getByRole("button", { name: label });
    expect(chip.textContent).toBe(label);
    expect(chip.title).toBe("");
  } finally {
    view.unmount();
  }
});

test("the issue page names the latest version in a stale chip's label without a title", () => {
  const view = renderChip(artifact({ latest_version: 4, state: "stale", version: 3 }), "list", {
    page: true,
  });
  try {
    const label = "Approved v3 · latest v4";
    const chip = screen.getByRole("button", { name: label });
    expect(chip.textContent).toBe(label);
    expect(chip).not.toHaveAttribute("title");
  } finally {
    view.unmount();
  }
});

test("the header hides Approve for a current approval but offers Request changes", () => {
  const view = renderChip(artifact({ latest_version: 3, state: "approved", version: 3 }), "header");
  try {
    expect(screen.queryByRole("button", { name: /^Approve( v\d+)?$/ })).not.toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Request changes" })).not.toBeNull();
  } finally {
    view.unmount();
  }
});

test("the header's Approve reads the latest version for a stale approval", () => {
  const view = renderChip(artifact({ latest_version: 4, state: "stale", version: 2 }), "header");
  try {
    expect(screen.getByRole("button", { name: "Approve v4" })).not.toBeNull();
  } finally {
    view.unmount();
  }
});

test("clicking Approve posts an approved review and refreshes the issue and inbox", async () => {
  const user = userEvent.setup();
  const createArtifactReview = answerArtifactReviews().mockResolvedValue({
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
  });
  const view = renderChip(artifact({ latest_version: 3, state: "awaiting" }), "header");
  try {
    await user.click(screen.getByRole("button", { name: "Approve" }));
    await waitFor(() => expect(createArtifactReview).toHaveBeenCalledTimes(1));
    expect(createArtifactReview).toHaveBeenCalledWith(
      "artifact-1",
      { state: "approved" },
      keyedAttempt
    );
  } finally {
    createArtifactReview.mockRestore();
    view.unmount();
  }
});

test("Approve hands the focus on once its write lands", async () => {
  const user = userEvent.setup();
  const awaiting = artifact({ latest_version: 3, state: "awaiting" });
  const approved = artifact({ latest_version: 3, state: "approved", version: 3 });
  const save = Promise.withResolvers<void>();
  const reread = Promise.withResolvers<Artifact>();
  const read = spyOn(api, "getArtifact")
    .mockResolvedValueOnce(awaiting)
    .mockReturnValue(reread.promise);
  const review = answerArtifactReviews().mockImplementation(async () => {
    await save.promise;
    return {} as ArtifactReview;
  });
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  function HeaderChip(): ReactNode {
    const { data } = useQuery({
      queryFn: () => api.getArtifact(awaiting.id),
      queryKey: ["artifact", awaiting.id],
    });
    return data === undefined ? null : <ApprovalChip artifact={data} variant="header" />;
  }
  const stopFixup = emulateChromiumFocusFixup();
  const view = render(
    <QueryClientProvider client={client}>
      <main>
        <HeaderChip />
      </main>
    </QueryClientProvider>
  );
  try {
    const button = await screen.findByRole("button", { name: "Approve" });
    act(() => button.focus());
    await user.keyboard("{Enter}");
    await waitFor(() => expect(review).toHaveBeenCalledTimes(1));
    await afterFrameAndTasks();
    await act(async () => save.resolve());
    await waitFor(() => expect(read).toHaveBeenCalledTimes(2));
    await afterFrameAndTasks();
    expect(button).toHaveFocus();
    await act(async () => reread.resolve(approved));
    await afterFrameAndTasks();
    expect(button).not.toBeInTheDocument();
    expect(document.activeElement).toBe(screen.getByRole("button", { name: "Request changes" }));
  } finally {
    await act(async () => {
      save.resolve();
      reread.resolve(approved);
    });
    view.unmount();
    stopFixup();
    review.mockRestore();
    read.mockRestore();
  }
});

// While a review the reader sent is out, the controls that would send another are held
// (`held-press.ts`), never `disabled`, on every surface: a `disabled` control drops the focus the
// reader's press left on it to the page's body, and the Inbox's reading column then loses the
// place it hands that focus on from. Approve keeps the focus and sends nothing more, and Request
// changes is held beside it. In the Request changes dialog, the reason box, Cancel and the
// dialog's own Request changes are held while the change request is out.
test("while its review is out, Approve, Request changes and the change request dialog's controls are held, never disabled", async () => {
  const user = userEvent.setup();
  const written = Promise.withResolvers<ArtifactReview>();
  const createArtifactReview = answerArtifactReviews().mockImplementation(() => written.promise);
  const approving = renderChip(artifact({ latest_version: 3, state: "awaiting" }), "header");
  try {
    const approve = screen.getByRole("button", { name: "Approve" }) as HTMLButtonElement;
    await pressHeld(user, approve, {
      name: "Approve",
      sent: () => createArtifactReview.mock.calls.length,
    });
    const requestChanges = screen.getByRole("button", { name: "Request changes" });
    expect(heldNotDisabled(requestChanges as HTMLButtonElement, "Request changes")).toBe(true);
  } finally {
    approving.unmount();
  }
  const changing = renderChip(artifact({ latest_version: 3, state: "awaiting" }), "header");
  try {
    await user.click(screen.getByRole("button", { name: "Request changes" }));
    const dialog = within(screen.getByRole("dialog", { name: "Request changes" }));
    const box = dialog.getByLabelText("Reason") as HTMLTextAreaElement;
    await user.click(box);
    await user.paste("Needs another pass");
    await pressHeld(user, dialog.getByRole("button", { name: "Request changes" }), {
      name: "the dialog's Request changes",
      sent: () => createArtifactReview.mock.calls.length - 1,
    });
    expect(heldNotDisabled(box, "the reason box")).toBe(true);
    const cancel = dialog.getByRole("button", { name: "Cancel" }) as HTMLButtonElement;
    expect(heldNotDisabled(cancel, "Cancel")).toBe(true);
  } finally {
    written.reject(new Error("the connection dropped"));
    createArtifactReview.mockRestore();
    changing.unmount();
  }
});

// The reviewer's case, and why a press made anew never reaches a stopped press: Approve goes late
// and the reader stops it, a change request lands, and the reader approves again. The second
// Approve is a second action, not the first one made again - a press sent under the stopped
// press's key would be answered by Dispatch with what that press did, and the approval the person
// meant now would be recorded nowhere, with the chip saying it was made. So it goes out under a
// key of its own, though it carries what the stopped press carried.
test("approving again after a stopped approval and a change request goes under its own key", async () => {
  jest.useFakeTimers();
  const user = userOnFakeClock();
  const createArtifactReview = answerArtifactReviews().mockRejectedValue(
    new NetworkError("/api/v1/artifacts/artifact-1/reviews", new TypeError("Failed to fetch"))
  );
  const queryClient = new QueryClient({
    defaultOptions: { mutations: { retry: false }, queries: { retry: false } },
  });
  queryClient.setQueryData(["whoami"], { event_head: "0", kind: "user", login: "alice" });
  const view = render(
    <QueryClientProvider client={queryClient}>
      <ApprovalChip
        artifact={artifact({ latest_version: 3, state: "awaiting" })}
        variant="header"
      />
    </QueryClientProvider>
  );

  try {
    await user.click(screen.getByRole("button", { name: "Approve" }));
    await stopTheLateWrite(queryClient);
    const stoppedKey = createArtifactReview.mock.calls[0]?.[2]?.key;
    const stopped = createArtifactReview.mock.calls.length;

    // The change request lands. Its answer is held, as the next Approve's is, and given inside
    // `act` after its press, as docs/testing/the-act-rule-of-a-dispatch-unit-test.md ("The act rule of a Dispatch unit test") says.
    const review: ArtifactReview = {
      actor: { id: "alice", kind: "user" },
      artifact_id: "artifact-1",
      ask_id: null,
      carries_version: null,
      content_sha256: null,
      content_sha256_source: null,
      created_at: "2026-09-11T00:00:00Z",
      id: "review-2",
      kind: "person",
      reason: "Needs another pass",
      state: "changes_requested",
      version: 3,
    };
    const changesAnswer = Promise.withResolvers<ArtifactReview>();
    createArtifactReview.mockReturnValue(changesAnswer.promise);
    await user.click(screen.getByRole("button", { name: "Request changes" }));
    const dialog = screen.getByRole("dialog", { name: "Request changes" });
    await user.click(within(dialog).getByLabelText("Reason"));
    await user.paste("Needs another pass");
    await user.click(within(dialog).getByRole("button", { name: "Request changes" }));
    await act(async () => {
      changesAnswer.resolve(review);
    });
    await tick(1_000);
    expect(createArtifactReview).toHaveBeenCalledTimes(stopped + 1);

    // Approve again: the same values the stopped press carried, and a press of its own.
    const approvalAnswer = Promise.withResolvers<ArtifactReview>();
    createArtifactReview.mockReturnValue(approvalAnswer.promise);
    await user.click(screen.getByRole("button", { name: "Approve" }));
    await act(async () => {
      approvalAnswer.resolve(review);
    });
    await tick(1_000);

    expect(createArtifactReview).toHaveBeenCalledTimes(stopped + 2);
    const again = createArtifactReview.mock.calls.at(-1);
    expect(again?.[1]).toEqual({ state: "approved" });
    expect(again?.[2].key).not.toBe(stoppedKey);
  } finally {
    createArtifactReview.mockRestore();
    view.unmount();
    realClock();
  }
});

// A change request the reader stopped may have been made: the dialog says so, and that Request
// changes is a press of its own, rather than a failure it cannot know of.
test("a change request the reader stopped says it may have been made, not that it failed", async () => {
  jest.useFakeTimers();
  const user = userOnFakeClock();
  const createArtifactReview = answerArtifactReviews().mockRejectedValue(
    new NetworkError("/api/v1/artifacts/artifact-1/reviews", new TypeError("Failed to fetch"))
  );
  const queryClient = new QueryClient({
    defaultOptions: { mutations: { retry: false }, queries: { retry: false } },
  });
  const view = render(
    <QueryClientProvider client={queryClient}>
      <ApprovalChip
        artifact={artifact({ latest_version: 3, state: "awaiting" })}
        variant="header"
      />
    </QueryClientProvider>
  );
  try {
    await user.click(screen.getByRole("button", { name: "Request changes" }));
    const dialog = screen.getByRole("dialog", { name: "Request changes" });
    await user.click(within(dialog).getByLabelText("Reason"));
    await user.paste("Needs another pass");
    await user.click(within(dialog).getByRole("button", { name: "Request changes" }));
    await stopTheLateWrite(queryClient);
    expect(within(dialog).getByRole("alert").textContent).toBe(
      stoppedWriteNote("your review", "made", { anew: "Request changes sends a new review." })
    );
  } finally {
    createArtifactReview.mockRestore();
    view.unmount();
    queryClient.clear();
    realClock();
  }
});

test("Request changes requires a reason before it can submit, then posts it", async () => {
  const user = userEvent.setup();
  const createArtifactReview = answerArtifactReviews().mockResolvedValue({
    actor: { id: "alice", kind: "user" },
    artifact_id: "artifact-1",
    ask_id: null,
    carries_version: null,
    content_sha256: null,
    content_sha256_source: null,
    created_at: "2026-09-11T00:00:00Z",
    id: "review-1",
    kind: "person",
    reason: "Needs another pass",
    state: "changes_requested",
    version: 3,
  });
  const view = renderChip(artifact({ latest_version: 3, state: "awaiting" }), "header");
  try {
    await user.click(screen.getByRole("button", { name: "Request changes" }));
    const dialog = screen.getByRole("dialog", { name: "Request changes" });
    const submit = within(dialog).getByRole("button", { name: "Request changes" });
    expect(submit.getAttribute("aria-disabled")).toBe("true");

    await user.click(within(dialog).getByLabelText("Reason"));
    await user.paste("Needs another pass");
    expect(submit).not.toHaveAttribute("aria-disabled");

    await user.click(submit);
    await waitFor(() => expect(createArtifactReview).toHaveBeenCalledTimes(1));
    expect(createArtifactReview).toHaveBeenCalledWith(
      "artifact-1",
      {
        reason: "Needs another pass",
        state: "changes_requested",
      },
      keyedAttempt
    );
  } finally {
    createArtifactReview.mockRestore();
    view.unmount();
  }
});

test("Request changes returns focus to its opener after a backdrop click in main", async () => {
  const user = userEvent.setup();
  const queryClient = new QueryClient();
  render(
    <QueryClientProvider client={queryClient}>
      <main tabIndex={-1}>
        <ApprovalChip
          artifact={artifact({ latest_version: 3, state: "awaiting" })}
          variant="header"
        />
      </main>
    </QueryClientProvider>
  );

  const opener = screen.getByRole("button", { name: "Request changes" });
  act(() => opener.focus());
  await user.keyboard("{Enter}");
  const dialog = screen.getByRole("dialog", { name: "Request changes" });
  const backdrop = dialog.parentElement?.previousElementSibling;
  if (!(backdrop instanceof HTMLElement)) throw new Error("no dialog backdrop");
  await user.click(backdrop);

  expect(dialog).not.toBeInTheDocument();
  expect(opener).toHaveFocus();
});

async function heldChangeRequest(control: "reason" | "opener") {
  const user = userEvent.setup();
  const answer = Promise.withResolvers<ArtifactReview>();
  const createArtifactReview = answerArtifactReviews().mockReturnValue(answer.promise);
  const view = renderChip(artifact({ latest_version: 3, state: "awaiting" }), "header");
  const stopFocusFixup = control === "opener" ? emulateChromiumFocusFixup() : undefined;
  try {
    const opener = screen.getByRole("button", { name: "Request changes" });
    act(() => opener.focus());
    await user.keyboard("{Enter}");
    const dialog = screen.getByRole("dialog", { name: "Request changes" });
    const reason = within(dialog).getByLabelText("Reason");
    await user.type(reason, "Needs another pass");
    const submit = within(dialog).getByRole("button", { name: "Request changes" });
    const sent = () => createArtifactReview.mock.calls.length;
    if (control === "opener") {
      act(() => submit.focus());
      await user.keyboard("{Enter}");
      await waitFor(() => expect(sent()).toBe(1));
      // Cancel is disabled while the review is out; the backdrop still closes the dialog.
      const backdrop = dialog.parentElement?.previousElementSibling;
      if (!(backdrop instanceof HTMLElement)) throw new Error("no dialog backdrop");
      await user.click(backdrop);
      expect(screen.queryByRole("dialog")).toBeNull();
      expect(opener).toHaveFocus();
      expect(opener).toHaveAttribute("aria-disabled", "true");
      await user.keyboard("{Enter}");
      expect(sent()).toBe(1);
      expect(screen.queryByRole("dialog")).toBeNull();
      expect(document.activeElement).toBe(opener);
    } else {
      await pressHeld(user, reason, { name: "Reason", press: "{Control>}{Enter}{/Control}", sent });
      expect(reason).toHaveAttribute("readonly");
    }
  } finally {
    stopFocusFixup?.();
    await act(async () => {
      answer.resolve({
        actor: { id: "alice", kind: "user" },
        artifact_id: "artifact-1",
        ask_id: null,
        carries_version: null,
        content_sha256: null,
        content_sha256_source: null,
        created_at: "2026-09-11T00:00:00Z",
        id: "review-1",
        kind: "person",
        reason: "Needs another pass",
        state: "changes_requested",
        version: 3,
      });
    });
    createArtifactReview.mockRestore();
    view.unmount();
  }
}

test("outside NoTooltips, a modified Enter in the Reason box keeps the focus in the box while the review is sent", () =>
  heldChangeRequest("reason"));

test("outside NoTooltips, Request changes on the chip keeps the focus once its dialog closes while the review is sent", () =>
  heldChangeRequest("opener"));

test("Request changes hands the focus on once its write lands", async () => {
  const user = userEvent.setup();
  const written = Promise.withResolvers<ArtifactReview>();
  const createReview = answerArtifactReviews().mockReturnValue(written.promise);
  const before = artifact({ latest_version: 3, state: "awaiting" });
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  // Like the Inbox reading pane, this host moves to the next item as the review is saved.
  function Host() {
    const [reviewed, setReviewed] = useState(false);
    return (
      <main>
        <button type="button">Back to documents</button>
        {!reviewed && (
          <ApprovalChip artifact={before} onReviewed={() => setReviewed(true)} variant="header" />
        )}
      </main>
    );
  }
  const view = render(
    <QueryClientProvider client={client}>
      <Host />
    </QueryClientProvider>
  );
  const stopFixup = emulateChromiumFocusFixup();
  const review: ArtifactReview = {
    actor: { id: "alice", kind: "user" },
    artifact_id: before.id,
    ask_id: null,
    carries_version: null,
    content_sha256: null,
    content_sha256_source: null,
    created_at: "2026-09-11T00:00:00Z",
    id: "review-1",
    kind: "person",
    reason: "Needs another pass",
    state: "changes_requested",
    version: 3,
  };
  try {
    const opener = screen.getByRole("button", { name: "Request changes" });
    act(() => opener.focus());
    await user.keyboard("{Enter}");
    const dialog = within(screen.getByRole("dialog", { name: "Request changes" }));
    await user.type(dialog.getByLabelText("Reason"), review.reason ?? "");
    act(() => dialog.getByRole("button", { name: "Request changes" }).focus());
    await user.keyboard("{Enter}");
    await waitFor(() => expect(createReview).toHaveBeenCalledTimes(1));
    await act(async () => written.resolve(review));
    await afterFrameAndTasks();
    expect(screen.queryByRole("dialog")).not.toBeInTheDocument();
    expect(opener).not.toBeInTheDocument();
    expect(document.activeElement).toBe(screen.getByRole("button", { name: "Back to documents" }));
  } finally {
    await act(async () => written.resolve(review));
    view.unmount();
    stopFixup();
    createReview.mockRestore();
  }
});

test("outside NoTooltips, Request changes on the chip says it is busy once its dialog closes while the review is sent", async () => {
  const user = userEvent.setup();
  const answer = Promise.withResolvers<ArtifactReview>();
  const createArtifactReview = answerArtifactReviews().mockReturnValue(answer.promise);
  const view = renderChip(artifact({ latest_version: 3, state: "awaiting" }), "header");
  try {
    const opener = screen.getByRole("button", { name: "Request changes" });
    act(() => opener.focus());
    await user.keyboard("{Enter}");
    const dialog = screen.getByRole("dialog", { name: "Request changes" });
    await user.type(within(dialog).getByLabelText("Reason"), "Needs another pass");
    act(() => within(dialog).getByRole("button", { name: "Request changes" }).focus());
    await user.keyboard("{Enter}");
    await waitFor(() => expect(createArtifactReview).toHaveBeenCalledTimes(1));
    // The backdrop closes the dialog while the review is out, as the row above closes it.
    const backdrop = dialog.parentElement?.previousElementSibling;
    if (!(backdrop instanceof HTMLElement)) throw new Error("no dialog backdrop");
    await user.click(backdrop);
    expect(screen.queryByRole("dialog")).toBeNull();
    expect(opener).toHaveAttribute("aria-disabled", "true");
    const said = [
      opener.textContent,
      opener.getAttribute("aria-label"),
      opener.getAttribute("aria-description"),
    ].join(" ");
    expect(said).toContain("…");
  } finally {
    await act(async () => {
      answer.resolve({
        actor: { id: "alice", kind: "user" },
        artifact_id: "artifact-1",
        ask_id: null,
        carries_version: null,
        content_sha256: null,
        content_sha256_source: null,
        created_at: "2026-09-11T00:00:00Z",
        id: "review-1",
        kind: "person",
        reason: "Needs another pass",
        state: "changes_requested",
        version: 3,
      });
    });
    createArtifactReview.mockRestore();
    view.unmount();
  }
});

test("outside NoTooltips, closing the dialog in the same moment as Request changes keeps the chip's Request changes held while the review is sent", async () => {
  const user = userEvent.setup();
  const reason = "Needs another pass";
  const answer = Promise.withResolvers<ArtifactReview>();
  const createArtifactReview = answerArtifactReviews().mockReturnValue(answer.promise);
  const view = renderChip(artifact({ latest_version: 3, state: "awaiting" }), "header");
  const stopFocusFixup = emulateChromiumFocusFixup();
  try {
    const opener = screen.getByRole("button", { name: "Request changes" });
    act(() => opener.focus());
    await user.keyboard("{Enter}");
    const dialog = screen.getByRole("dialog", { name: "Request changes" });
    await user.type(within(dialog).getByLabelText("Reason"), reason);
    const submit = within(dialog).getByRole("button", { name: "Request changes" });
    const backdrop = dialog.parentElement?.previousElementSibling;
    if (!(backdrop instanceof HTMLElement)) throw new Error("no dialog backdrop");

    // Closing via the backdrop reaches the handler before React draws the pending review.
    act(() => {
      submit.click();
      backdrop.click();
    });

    await waitFor(() => expect(createArtifactReview).toHaveBeenCalledTimes(1));
    expect(dialog).not.toBeInTheDocument();
    expect(opener.getAttribute("aria-disabled")).toBe("true");
    expect(opener).toHaveAccessibleName("Submitting…");
    expect(opener).toHaveFocus();
    await user.keyboard("{Enter}");
    expect(screen.queryByRole("dialog")).not.toBeInTheDocument();
    expect(createArtifactReview).toHaveBeenCalledTimes(1);
  } finally {
    stopFocusFixup();
    await act(async () => {
      answer.resolve({
        actor: { id: "alice", kind: "user" },
        artifact_id: "artifact-1",
        ask_id: null,
        carries_version: null,
        content_sha256: null,
        content_sha256_source: null,
        created_at: "2026-09-11T00:00:00Z",
        id: "review-1",
        kind: "person",
        reason,
        state: "changes_requested",
        version: 3,
      });
    });
    view.unmount();
    createArtifactReview.mockRestore();
  }
});

// An empty reason refuses the submit rather than greying it out: it stays in the tab order,
// sends nothing, and the line under it - which is also its description - says what is missing.
test("Request changes refused by an empty reason keeps focus, sends nothing and says why", async () => {
  const user = userEvent.setup();
  const createArtifactReview = answerArtifactReviews().mockResolvedValue({
    actor: { id: "alice", kind: "user" },
    artifact_id: "artifact-1",
    ask_id: null,
    carries_version: null,
    content_sha256: null,
    content_sha256_source: null,
    created_at: "2026-09-11T00:00:00Z",
    id: "review-1",
    kind: "person",
    reason: "Needs another pass",
    state: "changes_requested",
    version: 3,
  });
  const view = renderChip(artifact({ latest_version: 3, state: "awaiting" }), "header");
  try {
    await user.click(screen.getByRole("button", { name: "Request changes" }));
    const dialog = screen.getByRole("dialog", { name: "Request changes" });
    const submit = within(dialog).getByRole("button", { name: "Request changes" });
    act(() => submit.focus());
    await user.click(submit);

    expect(createArtifactReview).not.toHaveBeenCalled();
    expect(document.activeElement).toBe(submit);
    const describedBy = submit.getAttribute("aria-describedby") ?? "";
    expect(document.getElementById(describedBy)?.textContent).toBe("Say what needs to change.");
  } finally {
    createArtifactReview.mockRestore();
    view.unmount();
  }
});

// A reason Dispatch refuses for its length is refused the same way every time, and the server's
// words name the block and the bound: the dialog shows them in place of wording of its own.
test("a refused reason shows the server's message", async () => {
  const user = userEvent.setup();
  const refusal =
    "reason block 1 (paragraph) is 1 characters over the 32000-character block limit (32001/32000)";
  const createArtifactReview = answerArtifactReviews().mockRejectedValue(
    new ApiError(400, { code: "CAP_EXCEEDED", error: refusal })
  );
  const view = renderChip(artifact({ latest_version: 3, state: "awaiting" }), "header");
  try {
    await user.click(screen.getByRole("button", { name: "Request changes" }));
    const dialog = screen.getByRole("dialog", { name: "Request changes" });
    await user.click(within(dialog).getByLabelText("Reason"));
    await user.paste("x".repeat(32_001));
    await user.click(within(dialog).getByRole("button", { name: "Request changes" }));

    await waitFor(() => expect(screen.getByRole("alert").textContent).toBe(refusal));
  } finally {
    createArtifactReview.mockRestore();
    view.unmount();
  }
});

// Dispatch made the review and lost its answer (`409 KEY_COMMITTED`): a landing, not a refusal.
// The dialog closes with no refusal, the reviews are read again, and a second press is a fresh
// open of the dialog rather than a second review of the reason already sent.
test("a change request made with its answer lost closes the dialog, refuses nothing and reads again", async () => {
  const user = userEvent.setup();
  const createArtifactReview = answerArtifactReviews().mockRejectedValue(
    new ApiError(409, { code: "KEY_COMMITTED", error: "made; the answer was lost" })
  );
  const queryClient = new QueryClient({
    defaultOptions: { mutations: { retry: false }, queries: { retry: false } },
  });
  queryClient.setQueryData(["whoami"], { event_head: "0", kind: "user", login: "alice" });
  queryClient.setQueryData(["artifact-reviews", "artifact-1"], []);
  const view = render(
    <QueryClientProvider client={queryClient}>
      <ApprovalChip
        artifact={artifact({ latest_version: 3, state: "awaiting" })}
        variant="header"
      />
    </QueryClientProvider>
  );
  try {
    await user.click(screen.getByRole("button", { name: "Request changes" }));
    const dialog = screen.getByRole("dialog", { name: "Request changes" });
    await user.click(within(dialog).getByLabelText("Reason"));
    await user.paste("Needs another pass");
    await user.click(within(dialog).getByRole("button", { name: "Request changes" }));
    await waitFor(() =>
      expect(screen.queryByRole("dialog", { name: "Request changes" })).not.toBeInTheDocument()
    );
    expect(screen.queryByRole("alert")).not.toBeInTheDocument();
    expect(queryClient.getQueryState(["artifact-reviews", "artifact-1"])?.isInvalidated).toBe(true);
    expect(createArtifactReview).toHaveBeenCalledTimes(1);
  } finally {
    createArtifactReview.mockRestore();
    view.unmount();
  }
});

test("an approval refused for the form of The Spec shows the refusal under the actions", async () => {
  const user = userEvent.setup();
  const createArtifactReview = answerArtifactReviews().mockRejectedValue(specFormRefusal());
  const view = renderChip(artifact({ latest_version: 12, state: "awaiting" }), "header");
  try {
    await user.click(screen.getByRole("button", { name: "Approve" }));
    const refusal = await screen.findByRole("alert");
    expect(refusal.textContent).toBe(specFormRefusalBody.error);
    expect(refusal.closest('[role="dialog"]')).toBeNull();
    const requestChanges = screen.getByRole("button", { name: "Request changes" });
    expect(
      requestChanges.compareDocumentPosition(refusal) & Node.DOCUMENT_POSITION_FOLLOWING
    ).toBeTruthy();
    expect(createArtifactReview).toHaveBeenCalledTimes(1);
  } finally {
    createArtifactReview.mockRestore();
    view.unmount();
  }
});

// The refused approval is no failed request for changes: the dialog opens with the reason
// Dispatch wrote for the author, and with no alert of its own before the person submits.
test("Request changes after a form refusal opens with Dispatch's reason and no alert", async () => {
  const user = userEvent.setup();
  const createArtifactReview = answerArtifactReviews().mockRejectedValue(specFormRefusal());
  const view = renderChip(artifact({ latest_version: 12, state: "awaiting" }), "header");
  try {
    await user.click(screen.getByRole("button", { name: "Approve" }));
    await waitFor(() => expect(createArtifactReview).toHaveBeenCalledTimes(1));
    await waitFor(() =>
      expect(screen.getByRole("button", { name: "Approve" })).not.toHaveAttribute("disabled")
    );
    await user.click(screen.getByRole("button", { name: "Request changes" }));
    const dialog = screen.getByRole("dialog", { name: "Request changes" });
    expect(within(dialog).queryByRole("alert")).toBeNull();
    const reason = within(dialog).getByLabelText("Reason") as HTMLTextAreaElement;
    expect(reason.value).toBe(specFormRefusalBody.changes_reason);
  } finally {
    createArtifactReview.mockRestore();
    view.unmount();
  }
});

// The refusal belongs to the approval, not to the header that shows it: a host that draws the
// header again shows it again, with the focus on Approve and the reason in Request changes. The
// control: a header drawn for a later version of the document shows no refusal, because the
// findings are of the version that Dispatch read.
test("a form refusal of Approve survives a redraw of the header, for the version it judged", async () => {
  const user = userEvent.setup();
  const createArtifactReview = answerArtifactReviews().mockRejectedValue(specFormRefusal());
  const queryClient = new QueryClient({
    defaultOptions: { mutations: { retry: false }, queries: { retry: false } },
  });
  const header = (drawing: number, latest: number) => (
    <QueryClientProvider client={queryClient}>
      <ApprovalChip
        artifact={artifact({ latest_version: latest, state: "awaiting" })}
        key={drawing}
        variant="header"
      />
    </QueryClientProvider>
  );
  const view = render(header(1, 12));
  try {
    await user.click(screen.getByRole("button", { name: "Approve" }));
    await screen.findByRole("alert");
    await waitFor(() => expect(screen.getByRole("button", { name: "Approve" })).toHaveFocus());
    (document.activeElement as HTMLElement | null)?.blur();

    view.rerender(header(2, 12));
    expect((await screen.findByRole("alert")).textContent).toBe(specFormRefusalBody.error);
    await user.click(screen.getByRole("button", { name: "Request changes" }));
    const dialog = screen.getByRole("dialog", { name: "Request changes" });
    expect((within(dialog).getByLabelText("Reason") as HTMLTextAreaElement).value).toBe(
      specFormRefusalBody.changes_reason
    );
    await user.click(within(dialog).getByRole("button", { name: "Cancel" }));

    view.rerender(header(3, 13));
    expect(screen.queryByRole("alert")).not.toBeInTheDocument();
    expect(createArtifactReview).toHaveBeenCalledTimes(1);
  } finally {
    createArtifactReview.mockRestore();
    view.unmount();
  }
});

// A press whose header the host draws again before Dispatch answers: the header drawn again takes
// the focus the press owes, on Approve, the press of the refusal.
test("a header drawn again while its Approve is out takes the focus when Dispatch refuses it", async () => {
  const user = userEvent.setup();
  const refused = Promise.withResolvers<ArtifactReview>();
  const createArtifactReview = answerArtifactReviews().mockReturnValue(refused.promise);
  const queryClient = new QueryClient({
    defaultOptions: { mutations: { retry: false }, queries: { retry: false } },
  });
  const header = (drawing: number) => (
    <QueryClientProvider client={queryClient}>
      <ApprovalChip
        artifact={artifact({ latest_version: 12, state: "awaiting" })}
        key={drawing}
        variant="header"
      />
    </QueryClientProvider>
  );
  const view = render(header(1));
  try {
    await user.click(screen.getByRole("button", { name: "Approve" }));
    await waitFor(() => expect(createArtifactReview).toHaveBeenCalledTimes(1));
    view.rerender(header(2));
    expect(document.activeElement).toBe(document.body);
    refused.reject(specFormRefusal());
    expect((await screen.findByRole("alert")).textContent).toBe(specFormRefusalBody.error);
    await waitFor(() => expect(screen.getByRole("button", { name: "Approve" })).toHaveFocus());
  } finally {
    createArtifactReview.mockRestore();
    view.unmount();
  }
});

// A press whose refusal comes after the reader moved the focus out of the header, to a control a
// live update then takes away: the focus fell to the body for no act of the press's, and the
// refusal leaves it there rather than move it to Approve.
test("a form refusal that comes after a live update took away the control the reader moved to leaves the focus on the body", async () => {
  const user = userEvent.setup();
  const refused = Promise.withResolvers<ArtifactReview>();
  const createArtifactReview = answerArtifactReviews().mockReturnValue(refused.promise);
  const queryClient = new QueryClient({
    defaultOptions: { mutations: { retry: false }, queries: { retry: false } },
  });
  const page = (elsewhere: boolean) => (
    <QueryClientProvider client={queryClient}>
      <ApprovalChip
        artifact={artifact({ latest_version: 12, state: "awaiting" })}
        variant="header"
      />
      {elsewhere ? <button type="button">Elsewhere</button> : null}
    </QueryClientProvider>
  );
  const view = render(page(true));
  try {
    await user.click(screen.getByRole("button", { name: "Approve" }));
    await waitFor(() => expect(createArtifactReview).toHaveBeenCalledTimes(1));
    await user.click(screen.getByRole("button", { name: "Elsewhere" }));
    view.rerender(page(false));
    expect(document.activeElement).toBe(document.body);

    refused.reject(specFormRefusal());
    expect((await screen.findByRole("alert")).textContent).toBe(specFormRefusalBody.error);
    await act(async () => {});
    expect(document.activeElement).toBe(document.body);
  } finally {
    createArtifactReview.mockRestore();
    view.unmount();
  }
});

// Inside `NoTooltips` the chip takes a focus that fell to the body once the approval's read takes
// Approve away, only while the reader has not moved the focus out of the chip since the press.
// Here they move to another control while the approval is out, and a live update takes it away:
// the focus on the body is no doing of the approval's, and the chip leaves it there. The approval
// is drawn while the write is out, as the read the write waits on draws it before it ends.
test("inside NoTooltips an approval that lands after a live update took away the control the reader moved to leaves the focus on the body", async () => {
  const user = userEvent.setup();
  const written = Promise.withResolvers<ArtifactReview>();
  const createArtifactReview = answerArtifactReviews().mockReturnValue(written.promise);
  const queryClient = new QueryClient({
    defaultOptions: { mutations: { retry: false }, queries: { retry: false } },
  });
  const page = (approval: UncarriedApproval, elsewhere: boolean) => (
    <QueryClientProvider client={queryClient}>
      <NoTooltips>
        <ApprovalChip artifact={artifact(approval)} variant="header" />
        {elsewhere ? <button type="button">Elsewhere</button> : null}
      </NoTooltips>
    </QueryClientProvider>
  );
  const awaiting: UncarriedApproval = { latest_version: 3, state: "awaiting" };
  const view = render(page(awaiting, true));
  try {
    const approve = screen.getByRole("button", { name: "Approve" });
    approve.focus();
    await user.keyboard("{Enter}");
    await waitFor(() => expect(createArtifactReview).toHaveBeenCalledTimes(1));
    expect(approve).toHaveAttribute("aria-disabled", "true");

    screen.getByRole("button", { name: "Elsewhere" }).focus();
    view.rerender(page(awaiting, false));
    expect(document.activeElement).toBe(document.body);
    view.rerender(page({ latest_version: 3, state: "approved", version: 3 }, false));
    expect(approve.isConnected).toBe(false);

    await act(async () =>
      written.resolve({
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
      })
    );
    // The write stops pending once its reads are done, and Request changes takes a press again.
    await waitFor(() =>
      expect(screen.getByRole("button", { name: "Request changes" })).not.toHaveAttribute(
        "aria-disabled"
      )
    );
    expect(document.activeElement).toBe(document.body);
  } finally {
    createArtifactReview.mockRestore();
    view.unmount();
  }
});

// The page's own give-back of the focus to the body keeps the approval's watch, and the reader's
// press there does not: a pointer press on the body itself is the reader moving on, as a press on
// a control outside the chip is. So the approval that lands with Approve gone leaves the focus on
// the body rather than give it to the chip.
test("inside NoTooltips an approval that lands after the reader pressed the page's body leaves the focus on the body", async () => {
  const user = userEvent.setup();
  const written = Promise.withResolvers<ArtifactReview>();
  const createArtifactReview = answerArtifactReviews().mockReturnValue(written.promise);
  const queryClient = new QueryClient({
    defaultOptions: { mutations: { retry: false }, queries: { retry: false } },
  });
  const page = (approval: UncarriedApproval) => (
    <QueryClientProvider client={queryClient}>
      <NoTooltips>
        <ApprovalChip artifact={artifact(approval)} variant="header" />
      </NoTooltips>
    </QueryClientProvider>
  );
  const view = render(page({ latest_version: 3, state: "awaiting" }));
  try {
    const approve = screen.getByRole("button", { name: "Approve" });
    approve.focus();
    await user.keyboard("{Enter}");
    await waitFor(() => expect(createArtifactReview).toHaveBeenCalledTimes(1));

    await user.pointer({ keys: "[MouseLeft]", target: document.body });
    expect(document.activeElement).toBe(document.body);
    view.rerender(page({ latest_version: 3, state: "approved", version: 3 }));
    expect(approve.isConnected).toBe(false);

    await act(async () =>
      written.resolve({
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
      })
    );
    // The write stops pending once its reads are done, and Request changes takes a press again.
    await waitFor(() =>
      expect(screen.getByRole("button", { name: "Request changes" })).not.toHaveAttribute(
        "aria-disabled"
      )
    );
    expect(document.activeElement).toBe(document.body);
  } finally {
    createArtifactReview.mockRestore();
    view.unmount();
  }
});

/** The new issue page's two places for one document's Approve: the header's chip, and Details'
 *  approval steps, which draw the chip of the document's step with its actions. */
const NEW_PAGE_APPROVES = ["the header's chip", "Details' approval steps"] as const;

/** `target` inside `NoTooltips`, in main, drawn as `host` draws it: the steps link each document
 *  at the version its approval speaks for, so they are drawn under a router. */
function onNewPage(target: Artifact, host: (typeof NEW_PAGE_APPROVES)[number]): ReactNode {
  return (
    <MemoryRouter>
      <NoTooltips>
        <main>
          {host === "the header's chip" ? (
            <ApprovalChip artifact={target} variant="header" />
          ) : (
            <ApprovalSteps
              actions
              entries={[{ document: target, label: "Spec", step: "spec" }]}
              primaryArtifactId={target.id}
              reasons
              size="compact"
              testId="issue-details-approval-steps"
              versions={{ asks: [], issueKey: "CORE-1" }}
            />
          )}
        </main>
      </NoTooltips>
    </MemoryRouter>
  );
}

// An Approve that may have been made - stopped, with no verdict of Dispatch's - is the reader's as
// one that landed is, while its press is: the chip keeps its watch, and the later read that draws
// the approval, taking Approve away, gives the focus to the chip, as after a landing.
test.each([...NEW_PAGE_APPROVES])(
  "inside NoTooltips an Approve on %s that may have been made gives the focus to the chip once a later read draws it approved",
  async (host) => {
    const user = userEvent.setup();
    const createArtifactReview = answerArtifactReviews().mockRejectedValue(new SendStoppedError());
    const queryClient = new QueryClient({
      defaultOptions: { mutations: { retry: false }, queries: { retry: false } },
    });
    const page = (approval: UncarriedApproval) => (
      <QueryClientProvider client={queryClient}>
        {onNewPage(artifact(approval), host)}
      </QueryClientProvider>
    );
    const view = render(page({ latest_version: 3, state: "awaiting" }));
    try {
      const approve = screen.getByRole("button", { name: "Approve" });
      act(() => approve.focus());
      await user.keyboard("{Enter}");
      await waitFor(() => expect(createArtifactReview).toHaveBeenCalledTimes(1));
      await waitFor(() => expect(approve).not.toHaveAttribute("aria-disabled"));
      expect(approve).toHaveFocus();
      view.rerender(page({ latest_version: 3, state: "approved", version: 3 }));
      await afterFrameAndTasks();
      expect(approve).not.toBeInTheDocument();
      expect(document.activeElement).toBe(screen.queryByRole("button", { name: "Approved v3" }));
    } finally {
      createArtifactReview.mockRestore();
      view.unmount();
    }
  }
);

// The press of an Approve that may have been made is the reader's only up to its bound from the
// write's end: a read that draws the approval after that bound takes Approve away as another
// writer's update would. The chip's watch still holds, but no live press asks it for the loss.
test("guard: inside NoTooltips an Approve that may have been made leaves the focus on the body when a read past its press's bound draws it approved", async () => {
  jest.useFakeTimers();
  const createArtifactReview = answerArtifactReviews().mockRejectedValue(new SendStoppedError());
  const queryClient = new QueryClient({
    defaultOptions: { mutations: { retry: false }, queries: { retry: false } },
  });
  const page = (approval: UncarriedApproval) => (
    <QueryClientProvider client={queryClient}>
      {onNewPage(artifact(approval), "the header's chip")}
    </QueryClientProvider>
  );
  const view = render(page({ latest_version: 3, state: "awaiting" }));
  try {
    const user = userOnFakeClock();
    const approve = screen.getByRole("button", { name: "Approve" });
    act(() => approve.focus());
    await user.keyboard("{Enter}");
    await tick(100);
    expect(createArtifactReview).toHaveBeenCalledTimes(1);
    expect(approve).not.toHaveAttribute("aria-disabled");
    expect(approve).toHaveFocus();
    await tick(SEND_DEADLINE_MS + REQUEST_DEADLINE_MS + 5_000, 5_000);
    view.rerender(page({ latest_version: 3, state: "approved", version: 3 }));
    await tick(100);
    expect(approve).not.toBeInTheDocument();
    expect(document.activeElement).toBe(document.body);
  } finally {
    createArtifactReview.mockRestore();
    view.unmount();
    realClock();
  }
});

const changesRequested: ArtifactReview = {
  actor: { id: "alice", kind: "user" },
  artifact_id: "artifact-1",
  ask_id: null,
  carries_version: null,
  content_sha256: null,
  content_sha256_source: null,
  created_at: "2026-09-11T00:00:00Z",
  id: "review-1",
  kind: "person",
  reason: "Needs another pass",
  state: "changes_requested",
  version: 3,
};

/** Presses `action` on today's header from the keyboard - a change request with its reason, from
 *  its dialog - and lets its review land past the write deadline, where its control's own hold
 *  keeps the press live no longer. Approve's landing reads the document again, which takes Approve
 *  away; a change request's closes its dialog and its host moves on, which takes the chip away. */
async function reviewLandingLate(action: "Approve" | "Request changes") {
  jest.useFakeTimers();
  const awaiting = artifact({ latest_version: 3, state: "awaiting" });
  const approved = artifact({ latest_version: 3, state: "approved", version: 3 });
  const save = Promise.withResolvers<ArtifactReview>();
  const review = answerArtifactReviews().mockReturnValue(save.promise);
  const read = spyOn(api, "getArtifact")
    .mockResolvedValueOnce(awaiting)
    .mockResolvedValue(approved);
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  function Host(): ReactNode {
    const [reviewed, setReviewed] = useState(false);
    const { data } = useQuery({
      queryFn: () => api.getArtifact(awaiting.id),
      queryKey: ["artifact", awaiting.id],
    });
    return (
      <main>
        <button type="button">Back to documents</button>
        {data === undefined || reviewed ? null : (
          <ApprovalChip
            artifact={data}
            onReviewed={action === "Request changes" ? () => setReviewed(true) : undefined}
            variant="header"
          />
        )}
      </main>
    );
  }
  const stopFixup = emulateChromiumFocusFixup();
  const view = render(
    <QueryClientProvider client={client}>
      <Host />
    </QueryClientProvider>
  );
  try {
    const user = userOnFakeClock();
    await tick(100);
    const pressed = screen.getByRole("button", { name: action });
    act(() => pressed.focus());
    await user.keyboard("{Enter}");
    if (action === "Request changes") {
      const dialog = within(screen.getByRole("dialog", { name: "Request changes" }));
      await user.type(dialog.getByLabelText("Reason"), "Needs another pass");
      act(() => dialog.getByRole("button", { name: "Request changes" }).focus());
      await user.keyboard("{Enter}");
    }
    await tick(100);
    expect(review).toHaveBeenCalledTimes(1);
    await tick(SEND_DEADLINE_MS + 40_000, 5_000);
    await act(async () => save.resolve(action === "Approve" ? approvedReview : changesRequested));
    await tick(100);
    expect(pressed).not.toBeInTheDocument();
    expect(document.activeElement).toBe(
      screen.queryByRole("button", {
        name: action === "Approve" ? "Request changes" : "Back to documents",
      })
    );
  } finally {
    save.resolve(changesRequested);
    view.unmount();
    stopFixup();
    review.mockRestore();
    read.mockRestore();
    realClock();
  }
}

// A review still out past the write deadline keeps its press the reader's while it is out: the
// read Approve's late landing starts takes it away, and the focus goes to Request changes beside
// it.
test("Approve that lands past the write deadline hands the focus on once its write lands", () =>
  reviewLandingLate("Approve"));

// The change request's dialog, closing as its late review lands, gives the focus back by its own
// return, with or without a live press: the host's control at the chip's place takes it.
test("guard: Request changes that lands past the write deadline hands the focus on once its write lands", () =>
  reviewLandingLate("Request changes"));

// The control: after a form refusal the dialog still says so when its own request for changes is
// refused. It sends a reason of its own, so it passes with the reason field empty or filled. A
// 403, since a 5xx is tried again under its key and never reaches the dialog.
test("a request for changes refused after a form refusal shows the dialog's own alert", async () => {
  const user = userEvent.setup();
  const createArtifactReview = answerArtifactReviews()
    .mockRejectedValueOnce(specFormRefusal())
    .mockRejectedValueOnce(new ApiError(403, { code: "FORBIDDEN", error: "not a reviewer" }));
  const view = renderChip(artifact({ latest_version: 12, state: "awaiting" }), "header");
  try {
    await user.click(screen.getByRole("button", { name: "Approve" }));
    await waitFor(() => expect(createArtifactReview).toHaveBeenCalledTimes(1));
    await waitFor(() =>
      expect(screen.getByRole("button", { name: "Approve" })).not.toHaveAttribute("disabled")
    );
    await user.click(screen.getByRole("button", { name: "Request changes" }));
    const dialog = screen.getByRole("dialog", { name: "Request changes" });
    const reason = within(dialog).getByLabelText("Reason");
    await user.clear(reason);
    await user.click(reason);
    await user.paste("Needs another pass");
    await user.click(within(dialog).getByRole("button", { name: "Request changes" }));
    await waitFor(() => expect(createArtifactReview).toHaveBeenCalledTimes(2));
    expect(createArtifactReview).toHaveBeenLastCalledWith(
      "artifact-1",
      { reason: "Needs another pass", state: "changes_requested" },
      keyedAttempt
    );
    await waitFor(() =>
      expect(within(dialog).getByRole("alert").textContent).toBe(
        "Could not request changes. Try again."
      )
    );
  } finally {
    createArtifactReview.mockRestore();
    view.unmount();
  }
});

test("a request for changes the server records takes the form refusal away", async () => {
  const user = userEvent.setup();
  const createArtifactReview = answerArtifactReviews()
    .mockRejectedValueOnce(specFormRefusal())
    .mockResolvedValueOnce({
      actor: { id: "alice", kind: "user" },
      artifact_id: "artifact-1",
      ask_id: null,
      carries_version: null,
      content_sha256: null,
      content_sha256_source: null,
      created_at: "2026-09-11T00:00:00Z",
      id: "review-1",
      kind: "person",
      reason: specFormRefusalBody.changes_reason,
      state: "changes_requested",
      version: 12,
    });
  const view = renderChip(artifact({ latest_version: 12, state: "awaiting" }), "header");
  try {
    await user.click(screen.getByRole("button", { name: "Approve" }));
    expect((await screen.findByRole("alert")).textContent).toBe(specFormRefusalBody.error);
    await user.click(screen.getByRole("button", { name: "Request changes" }));
    const dialog = screen.getByRole("dialog", { name: "Request changes" });
    await user.click(within(dialog).getByRole("button", { name: "Request changes" }));
    await waitFor(() =>
      expect(screen.queryByRole("dialog", { name: "Request changes" })).not.toBeInTheDocument()
    );
    expect(createArtifactReview).toHaveBeenLastCalledWith(
      "artifact-1",
      { reason: specFormRefusalBody.changes_reason, state: "changes_requested" },
      keyedAttempt
    );
    expect(screen.queryByRole("alert")).not.toBeInTheDocument();
  } finally {
    createArtifactReview.mockRestore();
    view.unmount();
  }
});

// Each press of Approve is answered on its own: a second press that Dispatch refuses for another
// reason leaves no refusal of the first press under the actions.
test("a second approval takes the earlier form refusal away", async () => {
  const user = userEvent.setup();
  const createArtifactReview = answerArtifactReviews()
    .mockRejectedValueOnce(specFormRefusal())
    .mockRejectedValueOnce(new ApiError(403, { code: "FORBIDDEN", error: "not a reviewer" }));
  const view = renderChip(artifact({ latest_version: 12, state: "awaiting" }), "header");
  try {
    await user.click(screen.getByRole("button", { name: "Approve" }));
    expect((await screen.findByRole("alert")).textContent).toBe(specFormRefusalBody.error);
    await user.click(screen.getByRole("button", { name: "Approve" }));
    await waitFor(() => expect(createArtifactReview).toHaveBeenCalledTimes(2));
    await waitFor(() =>
      expect(screen.getByRole("button", { name: "Approve" })).not.toHaveAttribute("disabled")
    );
    expect(screen.queryByRole("alert")).not.toBeInTheDocument();
  } finally {
    createArtifactReview.mockRestore();
    view.unmount();
  }
});

/** The header's chip beside the shell's pending-writes corner, over one app's write queue, as a
 *  page draws them. */
function renderChipInShell(target: Artifact) {
  const queryClient = new QueryClient({
    defaultOptions: { mutations: { retry: false }, queries: { retry: false } },
  });
  return render(
    <QueryClientProvider client={queryClient}>
      <ApprovalChip artifact={target} variant="header" />
      <PendingWritesIndicator />
    </QueryClientProvider>
  );
}

// The header shows a form refusal of Approve under the actions, and Dispatch refuses the same
// document again until its text changes: the shell's corner lists no second copy of it with a
// Retry that can only be refused. The control: Approve refused for another reason is the
// corner's, with Retry, as before.
test("a form refusal of Approve is the header's alone, and any other refusal stays in the corner", async () => {
  const user = userEvent.setup();
  const createArtifactReview = answerArtifactReviews()
    .mockRejectedValueOnce(specFormRefusal())
    .mockRejectedValueOnce(new ApiError(403, { code: "FORBIDDEN", error: "not a reviewer" }));
  const view = renderChipInShell(artifact({ latest_version: 12, state: "awaiting" }));
  try {
    await user.click(screen.getByRole("button", { name: "Approve" }));
    expect((await screen.findByRole("alert")).textContent).toBe(specFormRefusalBody.error);
    await waitFor(() => {
      const approve = screen.getByRole("button", { name: "Approve" });
      expect(approve).not.toHaveAttribute("disabled");
      expect(approve).not.toHaveAttribute("aria-disabled");
    });
    expect(screen.queryByTestId("pending-writes")).not.toBeInTheDocument();

    await user.click(screen.getByRole("button", { name: "Approve" }));
    const corner = await screen.findByTestId("pending-writes");
    expect(
      within(corner).getByText("Not saved: Approval on Design notes — not a reviewer")
    ).toBeTruthy();
    expect(within(corner).getByRole("button", { name: "Retry" })).toBeTruthy();
    expect(createArtifactReview).toHaveBeenCalledTimes(2);
  } finally {
    createArtifactReview.mockRestore();
    view.unmount();
  }
});

// A browser takes the focus off a button that becomes `disabled` under it, which left a reader
// who pressed Approve on the page itself when the refusal came. The press in flight holds the
// button with `aria-disabled`, so the focus stays on it and the next Tab reaches Request
// changes, the step the refusal names.
test("Approve keeps the focus while its write is out", async () => {
  const user = userEvent.setup();
  const answer = Promise.withResolvers<never>();
  const createArtifactReview = answerArtifactReviews().mockReturnValue(answer.promise);
  const view = renderChip(artifact({ latest_version: 12, state: "awaiting" }), "header");
  try {
    const approve = screen.getByRole("button", { name: "Approve" });
    await user.click(approve);
    await waitFor(() => expect(createArtifactReview).toHaveBeenCalledTimes(1));
    await waitFor(() => expect(approve).toHaveAttribute("aria-disabled", "true"));
    expect(approve).not.toHaveAttribute("disabled");
    expect(document.activeElement).toBe(approve);
    await user.click(approve);
    expect(createArtifactReview).toHaveBeenCalledTimes(1);
  } finally {
    answer.reject(specFormRefusal());
    createArtifactReview.mockRestore();
    view.unmount();
  }
});

test("clicking the chip opens a popover listing every review", async () => {
  const reviews: ArtifactReview[] = [
    {
      actor: { id: "alice", kind: "user" },
      artifact_id: "artifact-1",
      ask_id: null,
      carries_version: null,
      content_sha256: null,
      content_sha256_source: null,
      created_at: "2026-09-10T00:00:00Z",
      id: "review-1",
      kind: "person",
      reason: null,
      state: "approved",
      version: 2,
    },
    {
      actor: { id: "bob", kind: "user" },
      artifact_id: "artifact-1",
      ask_id: null,
      carries_version: null,
      content_sha256: null,
      content_sha256_source: null,
      created_at: "2026-09-11T00:00:00Z",
      id: "review-2",
      kind: "person",
      reason: "Please tighten the intro.",
      state: "changes_requested",
      version: 3,
    },
  ];
  const user = userEvent.setup();
  const listArtifactReviews = spyOn(api, "listArtifactReviews").mockResolvedValue(reviews);
  const view = renderChip(
    artifact({ latest_version: 3, state: "changes_requested", version: 3 }),
    "list"
  );
  try {
    await user.click(screen.getByRole("button", { name: "Changes requested" }));
    // The dialog is drawn at once, saying `Loading reviews…`, so its rows are waited for.
    const dialog = await screen.findByRole("dialog", { name: "Reviews" });
    expect(await within(dialog).findByText(/alice approved v2/)).not.toBeNull();
    expect(within(dialog).getByText(/bob requested changes on v3/)).not.toBeNull();
    expect(
      await within(dialog).findByText((text) => text.includes("Please tighten the intro."))
    ).not.toBeNull();
  } finally {
    listArtifactReviews.mockRestore();
    view.unmount();
  }
});

// A host that selected this approval request - the Inbox's reading pane - learns from the chip
// that the reader reviewed it here, so it can move on to the next item.
test("a review the server records tells the host, once, that the document was reviewed", async () => {
  const user = userEvent.setup();
  const createArtifactReview = answerArtifactReviews().mockResolvedValue({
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
  });
  let reviewed = 0;
  const view = renderChip(artifact({ latest_version: 3, state: "awaiting" }), "header", {
    onReviewed: () => {
      reviewed += 1;
    },
  });
  try {
    expect(reviewed).toBe(0);
    await user.click(screen.getByRole("button", { name: "Approve" }));
    await waitFor(() => expect(reviewed).toBe(1));
    expect(createArtifactReview).toHaveBeenCalledTimes(1);
  } finally {
    createArtifactReview.mockRestore();
    view.unmount();
  }
});

/** The address of `target`'s own page on its issue. */
function pathOf(target: Artifact): string {
  return buildIssuePath({ key: "CORE-1", kind: "artifact", slug: target.slug });
}

/** The reader going back: the browser's Back button, or anything that calls `navigate(-1)`. */
function GoBack(): ReactNode {
  const navigate = useNavigate();
  return (
    <button onClick={() => navigate(-1)} type="button">
      Go back
    </button>
  );
}

/** The header of whichever of `documents` the route names: as on an issue's page, one header is
 *  drawn for one document after another as the route moves. */
function HeaderOfRoute({ documents }: { readonly documents: readonly Artifact[] }): ReactNode {
  const route = parseIssuePath(useLocation().pathname);
  const shown =
    route?.kind === "artifact" ? documents.find(({ slug }) => slug === route.slug) : undefined;
  return shown === undefined ? null : (
    <ArtifactHeader
      artifact={shown}
      highlight={false}
      showVersionPicker={false}
      version={undefined}
    >
      {null}
    </ArtifactHeader>
  );
}

// A change request belongs to the document it was made on: the dialog holds the reason typed for
// that document and what became of its request. Here Dispatch refused the request, the dialog
// said to try again, and the reader went back to another document of the issue with it open. The
// header there has no dialog open, and a change request there carries the reason typed for that
// document: the dialog left open would post the first document's reason on this one.
test("a change request refused on one document posts none of its reason on the document the reader goes back to", async () => {
  const user = userEvent.setup();
  const designNotes = artifact({ latest_version: 3, state: "awaiting" });
  const releaseNotes: Artifact = {
    ...designNotes,
    id: "artifact-2",
    name: "Release notes",
    ref_key: "CORE-1/release-notes",
    slug: "release-notes",
  };
  const createArtifactReview = answerArtifactReviews().mockRejectedValue(
    new ApiError(403, { code: "FORBIDDEN", error: "not a reviewer of CORE-1" })
  );
  const queryClient = new QueryClient({
    defaultOptions: { mutations: { retry: false }, queries: { retry: false } },
  });
  const view = render(
    <MemoryRouter initialEntries={[pathOf(releaseNotes), pathOf(designNotes)]} initialIndex={1}>
      <QueryClientProvider client={queryClient}>
        <HeaderOfRoute documents={[designNotes, releaseNotes]} />
        <GoBack />
      </QueryClientProvider>
    </MemoryRouter>
  );

  try {
    await screen.findByRole("heading", { name: "Design notes" });
    await user.click(screen.getByRole("button", { name: "Request changes" }));
    const refused = screen.getByRole("dialog", { name: "Request changes" });
    await user.click(within(refused).getByLabelText("Reason"));
    await user.paste("The intro names the wrong service");
    await user.click(within(refused).getByRole("button", { name: "Request changes" }));
    expect(await within(refused).findByRole("alert")).toHaveTextContent(
      "Could not request changes. Try again."
    );

    await user.click(screen.getByRole("button", { name: "Go back" }));
    await screen.findByRole("heading", { name: "Release notes" });
    expect(screen.queryByRole("dialog", { name: "Request changes" })).toBeNull();

    createArtifactReview.mockResolvedValue({
      actor: { id: "alice", kind: "user" },
      artifact_id: "artifact-2",
      ask_id: null,
      carries_version: null,
      content_sha256: null,
      content_sha256_source: null,
      created_at: "2026-09-11T00:00:00Z",
      id: "review-1",
      kind: "person",
      reason: "The dates are missing",
      state: "changes_requested",
      version: 3,
    });
    await user.click(screen.getByRole("button", { name: "Request changes" }));
    const dialog = screen.getByRole("dialog", { name: "Request changes" });
    expect(within(dialog).getByLabelText("Reason")).toHaveValue("");
    await user.click(within(dialog).getByLabelText("Reason"));
    await user.paste("The dates are missing");
    await user.click(within(dialog).getByRole("button", { name: "Request changes" }));

    await waitFor(() => expect(createArtifactReview).toHaveBeenCalledTimes(2));
    expect(createArtifactReview).toHaveBeenLastCalledWith(
      "artifact-2",
      { reason: "The dates are missing", state: "changes_requested" },
      keyedAttempt
    );
  } finally {
    createArtifactReview.mockRestore();
    view.unmount();
  }
});

const S2_REVIEW =
  "Still sending — Dispatch has not confirmed it yet. It keeps trying, and the review is made once.";
const S3_REVIEW =
  "Dispatch has not confirmed your review: it may have been made. Retry sends it again. If you retry within 24 hours of the first try, Dispatch keeps it only once. After 24 hours, a Retry is a new write, and it can be made twice.";
const S4_REVIEW =
  "Not sent: this page was closed before your review went out. Retry sends it again. If you retry within 24 hours of the first try, Dispatch keeps it only once. After 24 hours, a Retry is a new write, and it can be made twice.";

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

// Past SEND_DEADLINE_MS, the chip shows S2 with Stop trying and no Retry, leaving that state once
// the review lands. The Request changes dialog's own S2 is the next row's.
test("unknown outcome: past SEND_DEADLINE_MS the review chip shows Still sending with Stop trying and no Retry, and leaves it when the review lands", async () => {
  jest.useFakeTimers();
  const user = userOnFakeClock();
  let landing:
    | { promise: Promise<ArtifactReview>; resolve: (value: ArtifactReview) => void }
    | undefined;
  const createArtifactReview = answerArtifactReviews().mockImplementation(() => {
    if (landing === undefined) return Promise.reject(droppedReview());
    return landing.promise;
  });
  const queryClient = signedInClient();
  let reviewed = 0;
  const view = render(
    <QueryClientProvider client={queryClient}>
      <ApprovalChip
        artifact={artifact({ latest_version: 3, state: "awaiting" })}
        onReviewed={() => {
          reviewed += 1;
        }}
        variant="header"
      />
    </QueryClientProvider>
  );

  try {
    await user.click(screen.getByRole("button", { name: "Approve" }));
    await waitFor(() => expect(createArtifactReview).toHaveBeenCalledTimes(1));

    // Before SEND_DEADLINE_MS the chip shows neither S2 nor Stop trying nor Retry.
    await tick(SEND_DEADLINE_MS - 1_000);
    expect(screen.queryByText(S2_REVIEW)).not.toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "Stop trying" })).not.toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "Retry" })).not.toBeInTheDocument();

    // Past SEND_DEADLINE_MS: S2 in a status region with Stop trying and no Retry.
    await tick(1_000);
    expect(screen.getByRole("status").textContent).toBe(S2_REVIEW);
    expect(screen.getByRole("button", { name: "Stop trying" })).toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "Retry" })).not.toBeInTheDocument();

    // Once the review lands, the chip leaves S2 and notifies its host.
    landing = Promise.withResolvers<ArtifactReview>();
    await tick(30_000);
    await act(async () => {
      landing?.resolve(approvedReview);
    });
    await waitFor(() => expect(reviewed).toBe(1));
    expect(screen.queryByText(S2_REVIEW)).not.toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "Stop trying" })).not.toBeInTheDocument();
  } finally {
    writesOf(queryClient).clear();
    view.unmount();
    realClock();
  }
});

// While the Request changes dialog is open past SEND_DEADLINE_MS, S2 and Stop trying show inside
// the dialog (reachable inside its focus trap), and stopping shows S3 with "Request changes sends
// a new review." and no Retry.
test("unknown outcome: Request changes dialog shows Still sending with Stop trying inside the dialog and stops to S3 without Retry", async () => {
  jest.useFakeTimers();
  const user = userOnFakeClock();
  const firstAttempt = Promise.withResolvers<ArtifactReview>();
  const createArtifactReview = answerArtifactReviews().mockImplementation(
    () => firstAttempt.promise
  );
  const queryClient = signedInClient();
  const view = render(
    <QueryClientProvider client={queryClient}>
      <ApprovalChip
        artifact={artifact({ latest_version: 3, state: "awaiting" })}
        variant="header"
      />
    </QueryClientProvider>
  );

  try {
    await user.click(screen.getByRole("button", { name: "Request changes" }));
    const dialog = screen.getByRole("dialog", { name: "Request changes" });
    await user.click(within(dialog).getByLabelText("Reason"));
    await user.paste("Needs another pass");
    await user.click(within(dialog).getByRole("button", { name: "Request changes" }));
    await waitFor(() => expect(createArtifactReview).toHaveBeenCalledTimes(1));

    await tick(SEND_DEADLINE_MS);
    // Shown once, inside the dialog, with Stop trying and no Retry.
    expect(screen.getAllByRole("status")).toHaveLength(1);
    expect(within(dialog).getByRole("status").textContent).toBe(S2_REVIEW);
    const stop = within(dialog).getByRole("button", { name: "Stop trying" });
    expect(within(dialog).queryByRole("button", { name: "Retry" })).not.toBeInTheDocument();

    await user.click(stop);
    await act(async () => {
      firstAttempt.reject(droppedReview());
    });
    await tick(0);
    expect(within(dialog).getByRole("alert").textContent).toBe(
      "Dispatch has not confirmed your review: it may have been made. Request changes sends a new review."
    );
    expect(within(dialog).queryByRole("button", { name: "Retry" })).not.toBeInTheDocument();
  } finally {
    writesOf(queryClient).clear();
    view.unmount();
    realClock();
  }
});

// After Stop trying on Approve, the chip shows S3, and Retry sends under the original
// Idempotency-Key and lands the review.
test("unknown outcome: after Stop trying on Approve the chip shows S3 and Retry keeps the original Idempotency-Key", async () => {
  jest.useFakeTimers();
  const user = userOnFakeClock();
  const firstAttempt = Promise.withResolvers<ArtifactReview>();
  const createArtifactReview = answerArtifactReviews().mockImplementation(
    () => firstAttempt.promise
  );
  const queryClient = signedInClient();
  let reviewed = 0;
  const view = render(
    <QueryClientProvider client={queryClient}>
      <ApprovalChip
        artifact={artifact({ latest_version: 3, state: "awaiting" })}
        onReviewed={() => {
          reviewed += 1;
        }}
        variant="header"
      />
    </QueryClientProvider>
  );

  try {
    await user.click(screen.getByRole("button", { name: "Approve" }));
    await waitFor(() => expect(createArtifactReview).toHaveBeenCalledTimes(1));
    const originalKey = createArtifactReview.mock.calls[0]?.[2].key;
    expect(originalKey).toBeTruthy();

    await tick(SEND_DEADLINE_MS);
    await user.click(screen.getByRole("button", { name: "Stop trying" }));
    expect(screen.getByRole("button", { name: "Stopping…" })).toBeInTheDocument();
    await act(async () => {
      firstAttempt.reject(droppedReview());
    });
    await tick(0);

    const alert = await screen.findByRole("alert");
    expect(alert.querySelector("p")?.textContent).toBe(S3_REVIEW);
    expect(screen.queryByText(S2_REVIEW)).not.toBeInTheDocument();

    const callsBeforeRetry = createArtifactReview.mock.calls.length;
    const retried = Promise.withResolvers<ArtifactReview>();
    createArtifactReview.mockImplementation(() => retried.promise);
    await user.click(within(alert).getByRole("button", { name: "Retry" }));
    await waitFor(() => expect(createArtifactReview.mock.calls.length).toBe(callsBeforeRetry + 1));
    expect(createArtifactReview.mock.calls.at(-1)?.[2].key).toBe(originalKey);
    await act(async () => {
      retried.resolve(approvedReview);
    });
    await waitFor(() => expect(reviewed).toBe(1));
    expect(screen.queryByRole("alert")).not.toBeInTheDocument();
    expect(writesOf(queryClient).rows()).toEqual([]);
  } finally {
    writesOf(queryClient).clear();
    view.unmount();
    realClock();
  }
});

// Request changes pressed after an Approve stopped is a new review under a new Idempotency-Key,
// never a Retry of the older Approve's key.
test("unknown outcome: Request changes pressed after an Approve stopped goes out under a new Idempotency-Key", async () => {
  jest.useFakeTimers();
  const user = userOnFakeClock();
  const firstAttempt = Promise.withResolvers<ArtifactReview>();
  const createArtifactReview = answerArtifactReviews().mockImplementation(
    () => firstAttempt.promise
  );
  const queryClient = signedInClient();
  const view = render(
    <QueryClientProvider client={queryClient}>
      <ApprovalChip
        artifact={artifact({ latest_version: 3, state: "awaiting" })}
        variant="header"
      />
    </QueryClientProvider>
  );

  try {
    await user.click(screen.getByRole("button", { name: "Approve" }));
    await waitFor(() => expect(createArtifactReview).toHaveBeenCalledTimes(1));
    const approveKey = createArtifactReview.mock.calls[0]?.[2].key;
    expect(approveKey).toBeTruthy();

    await tick(SEND_DEADLINE_MS);
    await user.click(screen.getByRole("button", { name: "Stop trying" }));
    await act(async () => {
      firstAttempt.reject(droppedReview());
    });
    await tick(0);
    expect((await screen.findByRole("alert")).querySelector("p")?.textContent).toBe(S3_REVIEW);

    const callsBeforeChanges = createArtifactReview.mock.calls.length;
    const changesAnswer = Promise.withResolvers<ArtifactReview>();
    createArtifactReview.mockImplementation(() => changesAnswer.promise);
    await user.click(screen.getByRole("button", { name: "Request changes" }));
    const dialog = screen.getByRole("dialog", { name: "Request changes" });
    await user.click(within(dialog).getByLabelText("Reason"));
    await user.paste("Needs another pass");
    await user.click(within(dialog).getByRole("button", { name: "Request changes" }));
    await waitFor(() =>
      expect(createArtifactReview.mock.calls.length).toBe(callsBeforeChanges + 1)
    );
    const changesCall = createArtifactReview.mock.calls.at(-1);
    expect(changesCall?.[1]).toEqual({
      reason: "Needs another pass",
      state: "changes_requested",
    });
    expect(changesCall?.[2].key).not.toBe(approveKey);
    await act(async () => {
      changesAnswer.resolve({
        ...approvedReview,
        id: "review-2",
        reason: "Needs another pass",
        state: "changes_requested",
      });
    });
    await waitFor(() =>
      expect(screen.queryByRole("dialog", { name: "Request changes" })).not.toBeInTheDocument()
    );
  } finally {
    writesOf(queryClient).clear();
    view.unmount();
    realClock();
  }
});

// After a reload that interrupted a sent review pressed more than KEPT_SEND_RESUME_MS before,
// the chip shows S3 as plain text, and Pending changes shows the same write as one row with no
// alert of its own, whether the chip is drawn or not. The chip's Retry sends under the original
// key, and once the review lands both the note and the row go.
test("unknown outcome: after a reload interrupted a sent review, the chip shows S3 beside one Pending changes row with no alert, and Retry keeps the original key", async () => {
  jest.useFakeTimers();
  const user = userOnFakeClock();
  const pending = Promise.withResolvers<ArtifactReview>();
  const createArtifactReview = answerArtifactReviews().mockImplementation(() => pending.promise);
  const doc = artifact({ latest_version: 3, state: "awaiting" });

  // Page 1: press Approve so the real request goes out and is kept in sessionStorage.
  const beforeClient = signedInClient();
  const before = render(
    <QueryClientProvider client={beforeClient}>
      <ApprovalChip artifact={doc} variant="header" />
    </QueryClientProvider>
  );
  let originalKey = "";
  let kept: Record<string, unknown> = {};
  try {
    await user.click(screen.getByRole("button", { name: "Approve" }));
    await waitFor(() => expect(createArtifactReview).toHaveBeenCalledTimes(1));
    originalKey = createArtifactReview.mock.calls[0]?.[2].key ?? "";
    expect(originalKey).toBeTruthy();

    kept = keptWriteOf(originalKey);
    expect(kept.subject).toBe(`review:${doc.id}`);
    expect(kept.carried).toBe("POST");
  } finally {
    writesOf(beforeClient).clear();
    before.unmount();
  }

  // Page 2 (after reload): restore the kept entry into sessionStorage and resume.
  const { client: afterClient, writes: afterWrites } = reloadWith(originalKey, kept);
  let reviewed = 0;

  const renderPage = (showChip: boolean) => (
    <QueryClientProvider client={afterClient}>
      <PendingWritesIndicator />
      {showChip ? (
        <ApprovalChip
          artifact={doc}
          onReviewed={() => {
            reviewed += 1;
          }}
          variant="header"
        />
      ) : null}
    </QueryClientProvider>
  );

  const page = render(renderPage(true));
  try {
    // The chip shows S3 as plain text (no alert or status role at load); Pending changes shows the
    // same write as one row with no alert.
    const note = await screen.findByText(S3_REVIEW);
    expect(note).toBeInTheDocument();
    expect(screen.queryByRole("alert")).toBeNull();
    expect(screen.queryByRole("status")).toBeNull();
    const corner = screen.getByTestId("pending-writes");
    expect(within(corner).getAllByRole("listitem")).toHaveLength(1);
    expect(
      within(corner).getByText(/^Not confirmed: Approval on Design notes/)
    ).toBeInTheDocument();
    expect(within(corner).queryByRole("alert")).toBeNull();
    // Discard on the chip's line and on the row: each drops the one write.
    expect(screen.getAllByRole("button", { name: "Discard" })).toHaveLength(2);

    // With the chip gone, Pending changes still names it, and nothing on the page is an alert.
    page.rerender(renderPage(false));
    expect(within(screen.getByTestId("pending-writes")).getAllByRole("listitem")).toHaveLength(1);
    expect(screen.queryByRole("alert")).toBeNull();

    // Drawn again, the chip takes it up again as plain text, and Retry sends one request under the
    // original key.
    page.rerender(renderPage(true));
    const again = await screen.findByText(S3_REVIEW);
    expect(screen.queryByRole("alert")).toBeNull();
    expect(within(screen.getByTestId("pending-writes")).getAllByRole("listitem")).toHaveLength(1);

    const retried = Promise.withResolvers<ArtifactReview>();
    createArtifactReview.mockImplementation(() => retried.promise);
    await user.click(
      within(again.parentElement as HTMLElement).getByRole("button", { name: "Retry" })
    );
    await waitFor(() => expect(createArtifactReview).toHaveBeenCalledTimes(2));
    expect(createArtifactReview.mock.calls[1]?.[2].key).toBe(originalKey);
    await act(async () => {
      retried.resolve(approvedReview);
    });
    await waitFor(() => expect(reviewed).toBe(1));
    expect(screen.queryByText(S3_REVIEW)).toBeNull();
    expect(screen.queryByRole("alert")).not.toBeInTheDocument();
    expect(screen.queryByTestId("pending-writes")).toBeNull();
    expect(afterWrites.rows()).toEqual([]);
  } finally {
    afterWrites.clear();
    page.unmount();
    realClock();
  }
});

// After a reload interrupted a review before any request went out (carried === null), the chip
// says S4 ("Not sent: this page was closed before your review went out.") with the same-key
// sentence, and Retry sends it.
test("nothing went out: a kept review interrupted before any request went out says Not sent and its Retry sends it", async () => {
  jest.useFakeTimers();
  const user = userOnFakeClock();
  const createArtifactReview = answerArtifactReviews().mockResolvedValue(approvedReview);
  const doc = artifact({ latest_version: 3, state: "awaiting" });

  // Page 1: another tab's sign-out holds alice's writes so pressing Approve keeps the request with
  // nothing sent (`carried: null`).
  const beforeClient = signedInClient();
  const beforeWrites = writesOf(beforeClient);
  beforeWrites.holdFor("alice");
  const before = render(
    <QueryClientProvider client={beforeClient}>
      <ApprovalChip artifact={doc} variant="header" />
    </QueryClientProvider>
  );
  let originalKey = "";
  let kept: Record<string, unknown> = {};
  try {
    await user.click(screen.getByRole("button", { name: "Approve" }));
    await waitFor(() => expect(beforeWrites.rows()).toHaveLength(1));
    expect(createArtifactReview).not.toHaveBeenCalled();

    originalKey = beforeWrites.rows()[0]?.key ?? "";
    kept = keptWriteOf(originalKey);
    expect(kept.carried).toBeNull();
    expect(kept.sent).toBe(false);
    expect(kept.subject).toBe(`review:${doc.id}`);
  } finally {
    beforeWrites.clear();
    before.unmount();
  }

  // Page 2 (after reload): resume the unsent kept write and draw the document's chip.
  const { client: afterClient, writes: afterWrites } = reloadWith(originalKey, kept);
  let reviewed = 0;
  const after = render(
    <QueryClientProvider client={afterClient}>
      <ApprovalChip
        artifact={doc}
        onReviewed={() => {
          reviewed += 1;
        }}
        variant="header"
      />
    </QueryClientProvider>
  );
  try {
    const note = await screen.findByText(S4_REVIEW);
    expect(screen.queryByRole("alert")).toBeNull();
    expect(screen.queryByRole("status")).toBeNull();
    expect(screen.getByRole("button", { name: "Discard" })).toBeInTheDocument();

    const retried = Promise.withResolvers<ArtifactReview>();
    createArtifactReview.mockImplementation(() => retried.promise);
    await user.click(
      within(note.parentElement as HTMLElement).getByRole("button", { name: "Retry" })
    );
    await waitFor(() => expect(createArtifactReview).toHaveBeenCalledTimes(1));
    expect(createArtifactReview.mock.calls[0]?.[0]).toBe(doc.id);
    expect(createArtifactReview.mock.calls[0]?.[1]).toEqual({ state: "approved" });
    expect(createArtifactReview.mock.calls[0]?.[2].key).toBe(originalKey);
    await act(async () => {
      retried.resolve(approvedReview);
    });
    await waitFor(() => expect(reviewed).toBe(1));
  } finally {
    afterWrites.clear();
    after.unmount();
    realClock();
  }
});

// After Stop trying on the chip's Approve, the write stays in the store and in sessionStorage
// across navigation and reload. In this page, where the stop ended the chip's own press, the chip
// shows S3 as the one alert, and Pending changes shows the same write as one row with no alert of
// its own, since no row of Pending changes is an alert. The chip's Retry sends one request under
// the original key in that row's place, and once it is stopped again the row's Discard drops the
// one write, which takes the chip's note with it.
test("unknown outcome: a stopped Approve shows S3 on the chip beside one Pending changes row with no alert, its Retry keeps the key, and Discard there takes both away", async () => {
  jest.useFakeTimers();
  const user = userOnFakeClock();
  const firstAttempt = Promise.withResolvers<ArtifactReview>();
  const createArtifactReview = answerArtifactReviews().mockImplementation(
    () => firstAttempt.promise
  );
  const queryClient = signedInClient();
  const doc = artifact({ latest_version: 3, state: "awaiting" });
  const renderPage = (showChip: boolean) => (
    <QueryClientProvider client={queryClient}>
      <PendingWritesIndicator />
      {showChip ? (
        <div data-testid="chip">
          <ApprovalChip artifact={doc} variant="header" />
        </div>
      ) : null}
    </QueryClientProvider>
  );
  const page = render(renderPage(true));

  try {
    const chip = screen.getByTestId("chip");
    await user.click(within(chip).getByRole("button", { name: "Approve" }));
    await waitFor(() => expect(createArtifactReview).toHaveBeenCalledTimes(1));
    const originalKey = createArtifactReview.mock.calls[0]?.[2].key ?? "";
    expect(originalKey).toBeTruthy();

    await tick(SEND_DEADLINE_MS);
    await user.click(within(chip).getByRole("button", { name: "Stop trying" }));
    await act(async () => {
      firstAttempt.reject(droppedReview());
    });
    await tick(0);

    // The chip shows S3 with Retry, the one alert; Pending changes shows the same write as one row.
    const alert = await screen.findByRole("alert");
    expect(alert.querySelector("p")?.textContent).toBe(S3_REVIEW);
    expect(within(alert).getByRole("button", { name: "Retry" })).toBeInTheDocument();
    const corner = screen.getByTestId("pending-writes");
    expect(within(corner).getAllByRole("listitem")).toHaveLength(1);
    expect(
      within(corner).getByText(/^Not confirmed: Approval on Design notes — it may have been made\./)
    ).toBeInTheDocument();
    expect(within(corner).queryByRole("alert")).toBeNull();

    // The kept entry stays in sessionStorage after the stop so a reload keeps it too.
    const keptRaw = window.sessionStorage.getItem(`dispatch.write:${originalKey}`);
    expect(keptRaw).not.toBeNull();
    expect(JSON.parse(keptRaw ?? "{}")).toMatchObject({
      carried: "POST",
      key: originalKey,
      subject: `review:${doc.id}`,
    });

    // The chip's Retry goes out once, under the original key, in the stopped row's place.
    const retried = Promise.withResolvers<ArtifactReview>();
    createArtifactReview.mockImplementation(() => retried.promise);
    await user.click(within(alert).getByRole("button", { name: "Retry" }));
    await waitFor(() => expect(createArtifactReview).toHaveBeenCalledTimes(2));
    expect(createArtifactReview.mock.calls[1]?.[2].key).toBe(originalKey);
    expect(writesOf(queryClient).rows()).toHaveLength(1);
    expect(within(screen.getByTestId("pending-writes")).queryAllByRole("listitem")).toEqual([]);

    // Stopped again, the chip and the row say so again; the row's Discard takes both away.
    await tick(SEND_DEADLINE_MS);
    await user.click(within(chip).getByRole("button", { name: "Stop trying" }));
    await act(async () => {
      retried.reject(droppedReview());
    });
    await tick(0);
    expect((await screen.findByRole("alert")).querySelector("p")?.textContent).toBe(S3_REVIEW);
    const rowText = within(screen.getByTestId("pending-writes")).getByText(
      /^Not confirmed: Approval on Design notes — it may have been made\./
    );
    const row = within(rowText.closest("li") as HTMLElement);
    expect(row.getByRole("button", { name: "Retry" })).toBeInTheDocument();
    await user.click(row.getByRole("button", { name: "Discard" }));
    await waitFor(() => expect(screen.queryByRole("alert")).toBeNull());
    expect(screen.queryByTestId("pending-writes")).toBeNull();
    expect(window.sessionStorage.getItem(`dispatch.write:${originalKey}`)).toBeNull();
    expect(createArtifactReview).toHaveBeenCalledTimes(2);
  } finally {
    page.unmount();
    writesOf(queryClient).clear();
    realClock();
  }
});

// A kept Approve the chip made again is the chip's own press in all but name while it is out:
// Approve is refused and sends no second review under a new key. Dispatch's refusal of it is
// said once, by the chip: Pending changes, drawn beside it, holds no row of the refused write.
test("a kept Approve's Retry holds Approve while it is out, and Dispatch's refusal of it is said once, by the chip", async () => {
  const user = userEvent.setup();
  const createArtifactReview = answerArtifactReviews().mockImplementation(
    () => new Promise<never>(() => {})
  );
  const doc = artifact({ latest_version: 3, state: "awaiting" });

  // Page 1: Approve goes out, and Dispatch never answers it.
  const beforeClient = signedInClient();
  const before = render(
    <QueryClientProvider client={beforeClient}>
      <ApprovalChip artifact={doc} variant="header" />
    </QueryClientProvider>
  );
  let originalKey = "";
  let kept: Record<string, unknown> = {};
  try {
    await user.click(screen.getByRole("button", { name: "Approve" }));
    await waitFor(() => expect(createArtifactReview).toHaveBeenCalledTimes(1));
    originalKey = createArtifactReview.mock.calls[0]?.[2].key ?? "";
    kept = keptWriteOf(originalKey);
  } finally {
    writesOf(beforeClient).clear();
    before.unmount();
  }

  // Page 2, after the reload: the chip beside Pending changes.
  const { client: afterClient, writes: afterWrites } = reloadWith(originalKey, kept);
  const page = render(
    <QueryClientProvider client={afterClient}>
      <PendingWritesIndicator />
      <ApprovalChip artifact={doc} variant="header" />
    </QueryClientProvider>
  );
  try {
    const note = await screen.findByText(S3_REVIEW);
    expect(screen.queryByRole("alert")).toBeNull();
    const retried = Promise.withResolvers<ArtifactReview>();
    createArtifactReview.mockImplementation(() => retried.promise);
    await user.click(
      within(note.parentElement as HTMLElement).getByRole("button", { name: "Retry" })
    );
    await waitFor(() => expect(createArtifactReview).toHaveBeenCalledTimes(2));
    expect(createArtifactReview.mock.calls[1]?.[2].key).toBe(originalKey);

    const approve = screen.getByRole("button", { name: "Approve" });
    expect(approve).toHaveAttribute("aria-disabled", "true");
    await user.click(approve);
    expect(createArtifactReview).toHaveBeenCalledTimes(2);

    await act(async () => {
      retried.reject(new ApiError(403, { code: "FORBIDDEN", error: "only a reviewer approves" }));
    });
    await waitFor(() =>
      expect(screen.getByRole("alert").textContent).toBe("only a reviewer approves")
    );
    expect(screen.getAllByRole("alert")).toHaveLength(1);
    expect(screen.queryByTestId("pending-writes")).toBeNull();
    expect(afterWrites.rows()).toEqual([]);
  } finally {
    afterWrites.clear();
    page.unmount();
  }
});

// A Retry pressed on the chip's own kept Approve is a press in the page: Dispatch's refusal of it
// is the chip's one alert, in Dispatch's words, inside the chip and not in Pending changes, which
// holds no row of the refused write (b-c-refused-retry).
test("a kept Approve's refused own Retry is the chip's one alert, in Dispatch's words, and no alert of Pending changes", async () => {
  const user = userEvent.setup();
  const createArtifactReview = answerArtifactReviews().mockImplementation(
    () => new Promise<never>(() => {})
  );
  const doc = artifact({ latest_version: 3, state: "awaiting" });

  // Page 1: Approve goes out, and Dispatch never answers it.
  const beforeClient = signedInClient();
  const before = render(
    <QueryClientProvider client={beforeClient}>
      <ApprovalChip artifact={doc} variant="header" />
    </QueryClientProvider>
  );
  let originalKey = "";
  let kept: Record<string, unknown> = {};
  try {
    await user.click(screen.getByRole("button", { name: "Approve" }));
    await waitFor(() => expect(createArtifactReview).toHaveBeenCalledTimes(1));
    originalKey = createArtifactReview.mock.calls[0]?.[2].key ?? "";
    kept = keptWriteOf(originalKey);
  } finally {
    writesOf(beforeClient).clear();
    before.unmount();
  }

  // Page 2, after the reload: the chip beside Pending changes.
  const { client: afterClient, writes: afterWrites } = reloadWith(originalKey, kept);
  const page = render(
    <QueryClientProvider client={afterClient}>
      <PendingWritesIndicator />
      <div data-testid="chip">
        <ApprovalChip artifact={doc} variant="header" />
      </div>
    </QueryClientProvider>
  );
  try {
    const chip = screen.getByTestId("chip");
    const note = await within(chip).findByText(S3_REVIEW);
    expect(screen.queryByRole("alert")).toBeNull();
    const retried = Promise.withResolvers<never>();
    createArtifactReview.mockImplementation(() => retried.promise);
    await user.click(
      within(note.parentElement as HTMLElement).getByRole("button", { name: "Retry" })
    );
    await waitFor(() => expect(createArtifactReview).toHaveBeenCalledTimes(2));
    const words = "this version cannot be approved";
    await act(async () => {
      retried.reject(new ApiError(422, { code: "REVIEW_INVALID", error: words }));
    });
    await waitFor(() => expect(screen.getAllByRole("alert")).toHaveLength(1));
    const alert = screen.getByRole("alert");
    expect(alert.textContent).toContain(words);
    expect(chip).toContainElement(alert);
    expect(screen.queryByTestId("pending-writes")).toBeNull();
  } finally {
    afterWrites.clear();
    page.unmount();
  }
});

// Stopping Approve in this page shows one alert on the chip (Pending changes has no alert). After
// unmounting and remounting the chip without a reload, pressing Retry in Pending changes holds the
// remounted chip's Approve busy (`aria-disabled`), and clicking Approve sends no second request.
test("unknown outcome: a remounted chip holds Approve busy while Pending changes retries a stopped Approve", async () => {
  jest.useFakeTimers();
  const user = userOnFakeClock();
  const firstAttempt = Promise.withResolvers<ArtifactReview>();
  const createArtifactReview = answerArtifactReviews().mockImplementation(
    () => firstAttempt.promise
  );
  const queryClient = signedInClient();
  const doc = artifact({ latest_version: 3, state: "awaiting" });
  let reviewed = 0;
  const renderPage = (showChip: boolean) => (
    <QueryClientProvider client={queryClient}>
      <PendingWritesIndicator />
      {showChip ? (
        <div data-testid="chip">
          <ApprovalChip
            artifact={doc}
            onReviewed={() => {
              reviewed += 1;
            }}
            variant="header"
          />
        </div>
      ) : null}
    </QueryClientProvider>
  );
  const page = render(renderPage(true));

  try {
    const chip = screen.getByTestId("chip");
    await user.click(within(chip).getByRole("button", { name: "Approve" }));
    await waitFor(() => expect(createArtifactReview).toHaveBeenCalledTimes(1));
    const originalKey = createArtifactReview.mock.calls[0]?.[2].key ?? "";

    await tick(SEND_DEADLINE_MS);
    await user.click(within(chip).getByRole("button", { name: "Stop trying" }));
    await act(async () => {
      firstAttempt.reject(droppedReview());
    });
    await tick(0);

    // Stop in this page: one alert on the chip, no alert in Pending changes.
    const alert = await screen.findByRole("alert");
    expect(alert.querySelector("p")?.textContent).toBe(S3_REVIEW);
    expect(within(screen.getByTestId("pending-writes")).queryByRole("alert")).toBeNull();

    // Unmount and remount the chip with no reload: kept note is plain text with no alert.
    page.rerender(renderPage(false));
    page.rerender(renderPage(true));
    expect(await screen.findByText(S3_REVIEW)).toBeInTheDocument();
    expect(screen.queryByRole("alert")).toBeNull();

    // Press Retry in Pending changes: Approve is held busy and clicking it sends nothing.
    const retried = Promise.withResolvers<ArtifactReview>();
    createArtifactReview.mockImplementation(() => retried.promise);
    const corner = screen.getByTestId("pending-writes");
    await user.click(within(corner).getByRole("button", { name: "Retry" }));
    await waitFor(() => expect(createArtifactReview).toHaveBeenCalledTimes(2));
    expect(createArtifactReview.mock.calls[1]?.[2].key).toBe(originalKey);

    const approve = within(screen.getByTestId("chip")).getByRole("button", { name: "Approve" });
    expect(approve).toHaveAttribute("aria-disabled", "true");
    await user.click(approve);
    expect(createArtifactReview).toHaveBeenCalledTimes(2);

    await act(async () => {
      retried.resolve(approvedReview);
    });
    await waitFor(() => expect(reviewed).toBe(1));
    expect(writesOf(queryClient).rows()).toEqual([]);
  } finally {
    page.unmount();
    writesOf(queryClient).clear();
    realClock();
  }
});

for (const moved of [false, true]) {
  test(`a kept review's form refusal ${moved ? "leaves focus on the body after the reader moved and lost their control" : "uses the still-live focus permission of its Retry"}`, async () => {
    const user = userEvent.setup();
    const createArtifactReview = answerArtifactReviews().mockImplementation(
      () => new Promise<never>(() => {})
    );
    const doc = artifact({ latest_version: 3, state: "awaiting" });
    const { key, kept } = await keptBeforeReload({
      label: "Approval on Design notes",
      request: createArtifactReviewRequest(doc.id, { state: "approved" }),
      subject: `review:${doc.id}`,
    });
    const retried = Promise.withResolvers<ArtifactReview>();
    createArtifactReview.mockReturnValue(retried.promise);
    const { client, writes } = reloadWith(key, kept);
    const draw = (elsewhere: boolean) => (
      <QueryClientProvider client={client}>
        <ApprovalChip artifact={doc} variant="header" />
        {elsewhere ? <button type="button">Elsewhere</button> : null}
      </QueryClientProvider>
    );
    const view = render(draw(true));
    try {
      const note = await screen.findByText(S3_REVIEW);
      await user.click(
        within(note.parentElement as HTMLElement).getByRole("button", { name: "Retry" })
      );
      await waitFor(() => expect(createArtifactReview).toHaveBeenCalledTimes(2));
      if (moved) {
        await user.click(screen.getByRole("button", { name: "Elsewhere" }));
        view.rerender(draw(false));
        expect(document.activeElement).toBe(document.body);
      }
      await act(async () => retried.reject(specFormRefusal()));
      expect((await screen.findByRole("alert")).textContent).toBe(specFormRefusalBody.error);
      if (moved) {
        await act(async () => {});
        expect(document.activeElement).toBe(document.body);
      } else {
        await waitFor(() => expect(screen.getByRole("button", { name: "Approve" })).toHaveFocus());
      }
    } finally {
      writes.clear();
      view.unmount();
    }
  });
}

for (const state of ["live", "moved", "superseded", "uncaptured", "sibling"] as const) {
  test(`a review's ${state} kept Retry uses only its captured focus permission across surfaces`, async () => {
    const client = signedInClient();
    const user = userEvent.setup();
    const view = render(
      <>
        <div data-testid="review">
          <button type="button">Retry review</button>
          <button type="button">Approve review</button>
        </div>
        <button type="button">Elsewhere</button>
      </>
    );
    const original = renderHook(useRefusalSurface);
    const root = view.getByTestId("review");
    const retry = view.getByRole("button", { name: "Retry review" });
    await user.click(retry);
    const captured =
      state === "uncaptured"
        ? undefined
        : pressOn(original.result.current, "artifact-1@3", (node) => root.contains(node), {
            id: 1,
            queryClient: client,
          });
    if (state !== "sibling") original.unmount();
    const replacement = renderHook(useRefusalSurface);
    try {
      if (state === "moved") {
        await user.click(view.getByRole("button", { name: "Elsewhere" }));
      } else if (state === "superseded") {
        const elsewhere = view.getByRole("button", { name: "Elsewhere" });
        pressOn(replacement.result.current, undefined, (node) => elsewhere.contains(node));
      }
      // The Retry itself then goes, or a live update removes the control the reader moved to.
      act(() => (document.activeElement as HTMLElement).blur());
      expect(document.activeElement).toBe(document.body);
      const at = pressOfKeptRetry(client, 1, replacement.result.current, "artifact-1@3");
      if (state === "live") expect<FormRefusalPress | undefined>(at).toEqual(captured);
      setFormRefusal("artifact:artifact-1", { error: specFormRefusal(), press: at });
      expect(
        takeFormRefusalFocus("artifact:artifact-1", replacement.result.current, root, {
          kind: "chip",
        })
      ).toBe(state === "live");
      if (state === "sibling") {
        expect<FormRefusalPress | undefined>(
          pressOfKeptRetry(client, 1, original.result.current, "artifact-1@3")
        ).toEqual(captured);
      }
    } finally {
      if (state === "sibling") original.unmount();
      replacement.unmount();
      view.unmount();
    }
  });
}
