import { beforeAll, expect, jest, spyOn, test } from "bun:test";
import type { Artifact, ArtifactApproval, ArtifactReview, Ask, AskAnswer } from "@legion/contracts";
import { QueryClient, QueryClientProvider, useQuery } from "@tanstack/react-query";
import { act, render, renderHook, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { type ReactNode, useState } from "react";
import { MemoryRouter, useLocation, useNavigate } from "react-router-dom";
import { backdropOf } from "../../__tests__/dialog-backdrop";
import { realClock, tick } from "../../__tests__/fake-clock";
import { afterFrameAndTasks } from "../../__tests__/frames";
import { heldNotDisabled, pressHeld } from "../../__tests__/held-press";
import { keyedAttempt } from "../../__tests__/keyed-attempt";
import { lateEndings } from "../../__tests__/late-endings";
import { pauseRead, resumeReads } from "../../__tests__/paused-read";
import { pressEachControlAtItsOwnPlace } from "../../__tests__/press-places";
import {
  keptBeforeReload,
  keptWriteOf,
  reloadWith,
  signedInClient,
} from "../../__tests__/reloaded-write";
import { answerArtifactReviews, answerAskStates } from "../../__tests__/send-answers";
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
import type { Result } from "../../api/paths";
import { DispatchQueryClient } from "../../api/query-client";
import { ArtifactHeader } from "../artifacts/ArtifactHeader";
import { answerDraft } from "../inbox/answer-drafts";
import { answeredAsk, thread } from "../inbox/ask-card-fixture";
import { ApprovalSteps } from "../issue/ApprovalSteps";
import { emulateChromiumFocusFixup } from "../issue-page/chromium-focus-fixup";
import { NoTooltips } from "../issue-page/NoTooltips";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { buildIssuePath, parseIssuePath } from "../refs/page-routes";
import { SEND_DEADLINE_MS, SendStoppedError, stoppedWriteNote } from "../writes/keyed-write";
import { PendingWritesIndicator } from "../writes/PendingWritesIndicator";
import { writesOf } from "../writes/useWrites";
import { ApprovalChip, type ApprovalChipProps } from "./ApprovalChip";
import {
  type FormRefusalPress,
  pressOfKeptRetry,
  pressOn,
  setFormRefusal,
  takeFormRefusalFocus,
  useRefusalSurface,
} from "./form-refusals";

pressEachControlAtItsOwnPlace();

beforeAll(async () => {
  await warmMarkdownRenderer();
});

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

test("Reviews and Request changes take the page's colours on the issue page, and the app's elsewhere", async () => {
  const user = userEvent.setup();
  const listArtifactReviews = spyOn(api, "listArtifactReviews").mockResolvedValue([]);
  try {
    for (const page of [true, false]) {
      const view = renderChip(artifact({ latest_version: 3, state: "awaiting" }), "header", {
        page,
      });
      try {
        for (const [opener, name] of [
          ["Awaiting approval", "Reviews"],
          ["Request changes", "Request changes"],
        ] as const) {
          await user.click(screen.getByRole("button", { name: opener }));
          const dialog = await screen.findByRole("dialog", { name });
          for (const part of [dialog, backdropOf(dialog)]) {
            expect(part.getAttribute("data-palette")).toBe(page ? "page" : null);
          }
          await user.click(backdropOf(dialog));
          await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
        }
      } finally {
        view.unmount();
      }
    }
  } finally {
    listArtifactReviews.mockRestore();
  }
});

test("an approval stays the same chip in every state, so that the focus on it holds, and has the page's colours on the issue page", () => {
  const client = new QueryClient();
  const states: UncarriedApproval[] = [
    { latest_version: 3, state: "awaiting" },
    { latest_version: 3, state: "approved", version: 3 },
    { latest_version: 4, state: "stale", version: 3 },
    { latest_version: 4, state: "changes_requested", version: 4 },
  ];
  const drawn = (approval: UncarriedApproval) => (
    <QueryClientProvider client={client}>
      <NoTooltips>
        <ApprovalChip artifact={artifact(approval)} variant="list" />
      </NoTooltips>
    </QueryClientProvider>
  );
  const [first, ...rest] = states;
  if (first === undefined) throw new Error("no state");
  const view = render(drawn(first));
  try {
    const chip = screen.getByRole("button");
    expect(chip).toHaveAttribute("data-design-focus");
    expect(chip).toHaveAttribute("data-palette", "page");
    act(() => chip.focus());
    const looks = new Set([chip.className]);
    for (const state of rest) {
      view.rerender(drawn(state));
      expect(screen.getByRole("button")).toBe(chip);
      expect(chip).toHaveFocus();
      looks.add(chip.className);
    }
    expect(looks.size).toBe(3);
  } finally {
    view.unmount();
  }
});

test("Approve and Request changes are the package's buttons, in the page's colours on the issue page", () => {
  const awaiting = artifact({ latest_version: 3, state: "awaiting" });
  for (const page of [false, true]) {
    const view = renderChip(awaiting, "header", { page });
    try {
      for (const name of ["Approve", "Request changes"]) {
        const button = screen.getByRole("button", { name });
        expect(button).toHaveAttribute("data-design-focus");
        expect(button.getAttribute("data-palette")).toBe(page ? "page" : null);
      }
    } finally {
      view.unmount();
    }
  }
});

test("a stale approval's label and title carry both the approved and latest version", () => {
  const view = renderChip(artifact({ latest_version: 5, state: "stale", version: 2 }), "list");
  try {
    const chip = screen.getByRole("button", { name: "Approved v2 · changed since" });
    const versions = "Approved at version 2; the latest version is 5";
    expect(chip).toHaveAccessibleDescription(versions);
    expect(within(chip).getByTitle(versions)).toHaveTextContent("Approved v2 · changed since");
  } finally {
    view.unmount();
  }
});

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
    expect(chip.querySelector("[title]")).toBeNull();
    expect(chip).toHaveAccessibleDescription("");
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
    expect(chip.querySelector("[title]")).toBeNull();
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
  const read = spyOn(api, "getArtifactWithVersions")
    .mockResolvedValueOnce(awaiting)
    .mockReturnValue(reread.promise);
  const review = answerArtifactReviews().mockImplementation(async () => {
    await save.promise;
    return {} as ArtifactReview;
  });
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  function HeaderChip(): ReactNode {
    const { data } = useQuery({
      queryFn: () => api.getArtifactWithVersions(awaiting.id),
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

test.each(lateEndings)(
  "a change request %s says in its dialog that it may have been made, not that it failed",
  async (_ending, { end, stopped }) => {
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
      await end(queryClient, createArtifactReview);
      expect(within(dialog).getByRole("alert").textContent).toBe(
        stoppedWriteNote("your review", "made", {
          anew: "Request changes sends a new review.",
          stopped,
        })
      );
    } finally {
      createArtifactReview.mockRestore();
      view.unmount();
      queryClient.clear();
      realClock();
    }
  }
);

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
  await user.click(backdropOf(dialog));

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
      await user.click(backdropOf(dialog));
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
    await user.click(backdropOf(dialog));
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
    const backdrop = backdropOf(dialog);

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

const NEW_PAGE_APPROVES = ["the header's chip", "Details' approval steps"] as const;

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

async function reviewLandingLate(action: "Approve" | "Request changes") {
  jest.useFakeTimers();
  const awaiting = artifact({ latest_version: 3, state: "awaiting" });
  const approved = artifact({ latest_version: 3, state: "approved", version: 3 });
  const save = Promise.withResolvers<ArtifactReview>();
  const review = answerArtifactReviews().mockReturnValue(save.promise);
  const read = spyOn(api, "getArtifactWithVersions")
    .mockResolvedValueOnce(awaiting)
    .mockResolvedValue(approved);
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  function Host(): ReactNode {
    const [reviewed, setReviewed] = useState(false);
    const { data } = useQuery({
      queryFn: () => api.getArtifactWithVersions(awaiting.id),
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

test("Approve that lands past the write deadline hands the focus on once its write lands", () =>
  reviewLandingLate("Approve"));

test("a late read after Approve leaves the Request changes that the reader has opened since, and its words", async () => {
  jest.useFakeTimers();
  const client = new DispatchQueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
  });
  client.setQueryData(["whoami"], { event_head: "0", kind: "user", login: "alice" });
  const awaiting = artifact({ latest_version: 3, state: "awaiting" });
  const key = ["artifact", awaiting.id];
  client.setQueryData(key, awaiting);
  const read = spyOn(api, "getArtifactWithVersions").mockRejectedValue(
    new ApiError(503, { error: "down" })
  );
  const review = answerArtifactReviews().mockResolvedValue({} as ArtifactReview);
  function HeaderChip(): ReactNode {
    const { data } = useQuery({
      queryFn: () => api.getArtifactWithVersions(awaiting.id),
      queryKey: key,
    });
    return data === undefined ? null : <ApprovalChip artifact={data} variant="header" />;
  }
  const user = userOnFakeClock();
  const view = render(
    <QueryClientProvider client={client}>
      <NoTooltips>
        <HeaderChip />
      </NoTooltips>
    </QueryClientProvider>
  );
  try {
    await user.click(screen.getByRole("button", { name: "Approve" }));
    await tick(1_000, 100);
    expect(review).toHaveBeenCalledTimes(1);
    await user.click(screen.getByRole("button", { name: "Request changes" }));
    const words = within(screen.getByRole("dialog")).getByRole("textbox");
    await user.type(words, "One more point");

    read.mockResolvedValue(awaiting);
    await act(() => client.invalidateQueries({ queryKey: key }));
    await tick(1_000, 100);
    expect(words).toBeInTheDocument();
    expect(words).toHaveValue("One more point");
  } finally {
    view.unmount();
    client.clear();
    review.mockRestore();
    read.mockRestore();
    realClock();
  }
});

test.each([
  ["on an issue page", "an earlier read of the document was paused at its landing"],
  ["off an issue page", "an earlier read of the document was paused at its landing"],
  ["on an issue page", "its own read of the document got no answer"],
  ["off an issue page", "its own read of the document got no answer"],
] as const)("Approve %s hands the focus on when %s", async (where, reads) => {
  const onPage = where === "on an issue page";
  const next = onPage ? "Approved v3" : "Request changes";
  const paused = reads.startsWith("an earlier");
  const user = userEvent.setup();
  const awaiting = artifact({ latest_version: 3, state: "awaiting" });
  const approved = artifact({ latest_version: 3, state: "approved", version: 3 });
  const read = spyOn(api, "getArtifactWithVersions").mockResolvedValue(awaiting);
  const review = answerArtifactReviews().mockResolvedValue({} as ArtifactReview);
  const client = new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } });
  const key = ["artifact", awaiting.id];
  function HeaderChip(): ReactNode {
    const { data } = useQuery({
      queryFn: () => api.getArtifactWithVersions(awaiting.id),
      queryKey: key,
    });
    return data === undefined ? null : <ApprovalChip artifact={data} variant="header" />;
  }
  const stopFixup = emulateChromiumFocusFixup();
  const view = render(
    <QueryClientProvider client={client}>
      <main>
        {onPage ? (
          <NoTooltips>
            <HeaderChip />
          </NoTooltips>
        ) : (
          <HeaderChip />
        )}
      </main>
    </QueryClientProvider>
  );
  try {
    const button = await screen.findByRole("button", { name: "Approve" });
    act(() => button.focus());
    if (paused) {
      read.mockResolvedValue(approved);
      await pauseRead(client, key);
    } else read.mockRejectedValue(new ApiError(503, { error: "down" }));
    await user.keyboard("{Enter}");
    await waitFor(() => expect(review).toHaveBeenCalledTimes(1));
    await afterFrameAndTasks();
    await afterFrameAndTasks();
    expect(button).toHaveFocus();

    expect(button).not.toHaveAttribute("aria-disabled");

    if (paused) resumeReads();
    else {
      read.mockResolvedValue(approved);
      await act(async () => client.invalidateQueries({ queryKey: key }));
    }
    await waitFor(() => expect(button).not.toBeInTheDocument());
    await afterFrameAndTasks();
    expect(document.activeElement).toBe(screen.queryByRole("button", { name: next }));
  } finally {
    resumeReads();
    view.unmount();
    client.clear();
    stopFixup();
    review.mockRestore();
    read.mockRestore();
  }
});

test("guard: Request changes that lands past the write deadline hands the focus on once its write lands", () =>
  reviewLandingLate("Request changes"));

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

function pathOf(target: Artifact): string {
  return buildIssuePath({ key: "CORE-1", kind: "artifact", slug: target.slug });
}

function GoBack(): ReactNode {
  const navigate = useNavigate();
  return (
    <button onClick={() => navigate(-1)} type="button">
      Go back
    </button>
  );
}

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

    await user.click(screen.getByRole("button", { hidden: true, name: "Go back" }));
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

    await tick(SEND_DEADLINE_MS - 1_000);
    expect(screen.queryByText(S2_REVIEW)).not.toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "Stop trying" })).not.toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "Retry" })).not.toBeInTheDocument();

    await tick(1_000);
    expect(screen.getByRole("status").textContent).toBe(S2_REVIEW);
    expect(screen.getByRole("button", { name: "Stop trying" })).toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "Retry" })).not.toBeInTheDocument();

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

test("unknown outcome: after a reload interrupted a sent review, the chip shows S3 beside one Pending changes row with no alert, and Retry keeps the original key", async () => {
  jest.useFakeTimers();
  const user = userOnFakeClock();
  const pending = Promise.withResolvers<ArtifactReview>();
  const createArtifactReview = answerArtifactReviews().mockImplementation(() => pending.promise);
  const doc = artifact({ latest_version: 3, state: "awaiting" });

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
    expect(screen.getAllByRole("button", { name: "Discard" })).toHaveLength(2);

    page.rerender(renderPage(false));
    expect(within(screen.getByTestId("pending-writes")).getAllByRole("listitem")).toHaveLength(1);
    expect(screen.queryByRole("alert")).toBeNull();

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

test("nothing went out: a kept review interrupted before any request went out says Not sent and its Retry sends it", async () => {
  jest.useFakeTimers();
  const user = userOnFakeClock();
  const createArtifactReview = answerArtifactReviews().mockResolvedValue(approvedReview);
  const doc = artifact({ latest_version: 3, state: "awaiting" });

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

    const alert = await screen.findByRole("alert");
    expect(alert.querySelector("p")?.textContent).toBe(S3_REVIEW);
    expect(within(alert).getByRole("button", { name: "Retry" })).toBeInTheDocument();
    const corner = screen.getByTestId("pending-writes");
    expect(within(corner).getAllByRole("listitem")).toHaveLength(1);
    expect(
      within(corner).getByText(/^Not confirmed: Approval on Design notes — it may have been made\./)
    ).toBeInTheDocument();
    expect(within(corner).queryByRole("alert")).toBeNull();

    const keptRaw = window.sessionStorage.getItem(`dispatch.write:${originalKey}`);
    expect(keptRaw).not.toBeNull();
    expect(JSON.parse(keptRaw ?? "{}")).toMatchObject({
      carried: "POST",
      key: originalKey,
      subject: `review:${doc.id}`,
    });

    const retried = Promise.withResolvers<ArtifactReview>();
    createArtifactReview.mockImplementation(() => retried.promise);
    await user.click(within(alert).getByRole("button", { name: "Retry" }));
    await waitFor(() => expect(createArtifactReview).toHaveBeenCalledTimes(2));
    expect(createArtifactReview.mock.calls[1]?.[2].key).toBe(originalKey);
    expect(writesOf(queryClient).rows()).toHaveLength(1);
    expect(within(screen.getByTestId("pending-writes")).queryAllByRole("listitem")).toEqual([]);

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

test("a kept Approve's Retry holds Approve while it is out, and Dispatch's refusal of it is said once, by the chip", async () => {
  const user = userEvent.setup();
  const createArtifactReview = answerArtifactReviews().mockImplementation(
    () => new Promise<never>(() => {})
  );
  const doc = artifact({ latest_version: 3, state: "awaiting" });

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
      expect(screen.getByRole("alert").textContent).toBe("only a reviewer approvesRetry")
    );
    expect(screen.getAllByRole("alert")).toHaveLength(1);
    expect(screen.getByTestId("pending-writes").textContent).toContain("only a reviewer approves");
    expect(afterWrites.rows()).toHaveLength(1);
  } finally {
    page.unmount();
    afterWrites.clear();
  }
});

test("a kept Approve's refused own Retry is the chip's one alert, in Dispatch's words, and no alert of Pending changes", async () => {
  const user = userEvent.setup();
  const createArtifactReview = answerArtifactReviews().mockImplementation(
    () => new Promise<never>(() => {})
  );
  const doc = artifact({ latest_version: 3, state: "awaiting" });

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
    expect(screen.getByTestId("pending-writes").textContent).toContain(words);
  } finally {
    page.unmount();
    afterWrites.clear();
  }
});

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

    const alert = await screen.findByRole("alert");
    expect(alert.querySelector("p")?.textContent).toBe(S3_REVIEW);
    expect(within(screen.getByTestId("pending-writes")).queryByRole("alert")).toBeNull();

    page.rerender(renderPage(false));
    page.rerender(renderPage(true));
    expect(await screen.findByText(S3_REVIEW)).toBeInTheDocument();
    expect(screen.queryByRole("alert")).toBeNull();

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
      about: `${doc.id}@3`,
      label: "Approval on Design notes",
      request: createArtifactReviewRequest(doc.id, { state: "approved", version: 3 }),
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
      view.unmount();
      writes.clear();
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

for (const moved of [false, true]) {
  const outcome = moved
    ? "no form after the reader moved outside it"
    : "the form that held it, and not to the form beside it";
  test(`a refused press whose surface has gone gives the focus to ${outcome}`, async () => {
    const key = "ask:ask-1";
    const user = userEvent.setup();
    const draw = (approve: boolean) => (
      <>
        <form aria-label="Holder">
          {approve ? <button type="button">Approve</button> : null}
          {approve ? null : <button type="submit">Send</button>}
        </form>
        <form aria-label="Beside">
          <button type="submit">Answer</button>
        </form>
        <button type="button">Elsewhere</button>
      </>
    );
    const holder = renderHook(useRefusalSurface);
    const beside = renderHook(useRefusalSurface);
    const pressed = renderHook(useRefusalSurface);
    const view = render(draw(true));
    const forms = {
      beside: view.getByRole("form", { name: "Beside" }),
      holder: view.getByRole("form", { name: "Holder" }),
    };
    const takes = (surface: number, root: Element) =>
      takeFormRefusalFocus(key, surface, root, { kind: "answerForm", restoreDisabled: false });
    try {
      const approve = view.getByRole("button", { name: "Approve" });
      await user.click(approve);
      const press = pressOn(
        pressed.result.current,
        undefined,
        (node) => approve.contains(node),
        undefined,
        forms.holder
      );
      if (moved) await user.click(view.getByRole("button", { name: "Elsewhere" }));
      setFormRefusal(key, { error: specFormRefusal(), press });
      expect(takes(holder.result.current, forms.holder)).toBe(false);

      pressed.unmount();
      view.rerender(draw(false));
      if (!moved) expect(document.activeElement).toBe(document.body);
      expect(takes(beside.result.current, forms.beside)).toBe(false);
      expect(takes(holder.result.current, forms.holder)).toBe(!moved);
      expect(takes(holder.result.current, forms.holder)).toBe(false);
    } finally {
      pressed.unmount();
      view.unmount();
      beside.unmount();
      holder.unmount();
    }
  });
}

const REQUEST_ANSWERED_AT = "2026-09-12T00:00:00Z";

function requestAnswer(selected: "Approve" | "Request changes", user = "alice"): AskAnswer {
  return {
    at: REQUEST_ANSWERED_AT,
    selected: [selected],
    text: selected === "Approve" ? "Reads well." : "Name the rollback step.",
    user,
  };
}

function approvalRequest(id: string, answer: AskAnswer | null): Ask {
  return answeredAsk({
    answer,
    approval: {
      artifact_id: "artifact-1",
      documents: null,
      name: "Design notes",
      requested_version: 3,
      version: 3,
    },
    approval_artifact: {
      name: "Design notes",
      primary: false,
      project: "CORE",
      slug: "design-notes",
    },
    id,
    kind: "approval",
    options: [{ label: "Approve" }, { label: "Request changes" }],
    question: "Approve Design notes (version 3)?",
    state: answer === null ? "open" : "answered",
  });
}

function reviewedBy(
  state: "approved" | "changes_requested",
  by: string,
  askId: string | undefined
): Artifact {
  return artifact({
    ...(askId === undefined ? {} : { ask_id: askId }),
    at: "2026-09-12T00:00:04Z",
    by: { id: by, kind: "user" },
    latest_version: 3,
    state,
    version: 3,
  });
}

function stateWritten(ask: Ask): Result<"/api/v2/asks/{id}/state", "put"> {
  return {
    ...ask,
    document: null,
    issue: { assignee: "alice", key: "CORE-1", title: "Release planning" },
    kind: "approval",
    last_reply: null,
    opened_event_id: 1,
    priority: null,
    ref: `dispatch://CORE-1/ask/${ask.id}`,
    state: "open",
    urgency: "med",
    waiting_on: "human",
  };
}

function HostedChip({ id }: { readonly id: string }): ReactNode {
  const { data } = useQuery({
    queryFn: () => api.getArtifactWithVersions(id),
    queryKey: ["artifact", id],
  });
  return data === undefined ? null : <ApprovalChip artifact={data} variant="header" />;
}

for (const [state, selected, label] of [
  ["approved", "Approve", "Take back approval"],
  ["changes_requested", "Request changes", "Take back change request"],
] as const) {
  test(`the viewer's own review made by answering the approval request offers ${label}, which sends the take-back with that answer's time, draws the request awaiting again, and puts the note back in the Request changes reason`, async () => {
    const user = userEvent.setup();
    const given = requestAnswer(selected);
    const whoAmI = spyOn(api, "whoAmI").mockResolvedValue({
      event_head: "0",
      kind: "user",
      login: "alice",
    });
    const getAsk = spyOn(api, "getAsk")
      .mockResolvedValueOnce(thread(approvalRequest("ask-9", given)))
      .mockResolvedValue(
        thread(approvalRequest("ask-9", null), [{ ...given, withdrawn_at: "2026-09-12T01:00:00Z" }])
      );
    const reads = spyOn(api, "getArtifactWithVersions")
      .mockResolvedValueOnce(reviewedBy(state, "alice", "ask-9"))
      .mockResolvedValue(artifact({ ask_id: "ask-9", latest_version: 3, state: "awaiting" }));
    const sent: { body: unknown; id: string }[] = [];
    answerAskStates().mockImplementation(async (id, body) => {
      sent.push({ body, id });
      return stateWritten(approvalRequest("ask-9", null));
    });
    const reviewed = answerArtifactReviews().mockResolvedValue({} as ArtifactReview);
    const client = new QueryClient({
      defaultOptions: { mutations: { retry: false }, queries: { retry: false } },
    });
    const view = render(
      <QueryClientProvider client={client}>
        <HostedChip id="artifact-1" />
      </QueryClientProvider>
    );
    try {
      await user.click(await screen.findByRole("button", { name: label }));
      await waitFor(() =>
        expect(sent).toEqual([
          { body: { expected_answer_at: REQUEST_ANSWERED_AT, state: "open" }, id: "ask-9" },
        ])
      );
      expect(await screen.findByRole("button", { name: "Awaiting approval" })).toBeInTheDocument();
      expect(screen.queryByRole("button", { name: label })).not.toBeInTheDocument();
      expect(answerDraft("ask-9")).toBe(given.text ?? "");

      await user.click(screen.getByRole("button", { name: "Request changes" }));
      const dialog = within(screen.getByRole("dialog", { name: "Request changes" }));
      expect(dialog.getByLabelText("Reason")).toHaveValue(given.text ?? "");
      await user.click(dialog.getByRole("button", { name: "Request changes" }));
      await waitFor(() => expect(reviewed).toHaveBeenCalledTimes(1));
      expect(reviewed.mock.calls[0]?.[1]).toEqual({
        reason: given.text,
        state: "changes_requested",
      });
      await waitFor(() => expect(answerDraft("ask-9")).toBe(""));
    } finally {
      view.unmount();
      reviewed.mockRestore();
      reads.mockRestore();
      getAsk.mockRestore();
      whoAmI.mockRestore();
    }
  });
}

test("a stale review that is still the viewer's answer to the approval request offers its take-back", async () => {
  const whoAmI = spyOn(api, "whoAmI").mockResolvedValue({
    event_head: "0",
    kind: "user",
    login: "alice",
  });
  const getAsk = spyOn(api, "getAsk").mockImplementation(async (id) =>
    thread(approvalRequest(id, requestAnswer("Approve")))
  );
  const client = new QueryClient({
    defaultOptions: { mutations: { retry: false }, queries: { retry: false } },
  });
  const view = render(
    <QueryClientProvider client={client}>
      <ApprovalChip
        artifact={artifact({
          ask_id: "ask-9",
          at: "2026-09-12T00:00:04Z",
          by: { id: "alice", kind: "user" },
          latest_version: 3,
          state: "stale",
          version: 2,
        })}
        variant="header"
      />
    </QueryClientProvider>
  );
  try {
    expect(await screen.findByRole("button", { name: "Take back approval" })).toBeInTheDocument();
  } finally {
    view.unmount();
    client.clear();
    getAsk.mockRestore();
    whoAmI.mockRestore();
  }
});

test("the chip offers no take-back for another person's request review or for a header review with no request", async () => {
  const whoAmI = spyOn(api, "whoAmI").mockResolvedValue({
    event_head: "0",
    kind: "user",
    login: "alice",
  });
  const getAsk = spyOn(api, "getAsk").mockImplementation(async (id) =>
    thread(approvalRequest(id, requestAnswer("Approve", id === "ask-8" ? "bob" : "alice")))
  );
  const client = new QueryClient({
    defaultOptions: { mutations: { retry: false }, queries: { retry: false } },
  });
  const chips: readonly (readonly [string, Artifact])[] = [
    ["Own", reviewedBy("approved", "alice", "ask-9")],
    ["Bob's", { ...reviewedBy("approved", "bob", "ask-8"), id: "artifact-2" }],
    ["Header", { ...reviewedBy("approved", "alice", undefined), id: "artifact-3" }],
  ];
  const view = render(
    <QueryClientProvider client={client}>
      {chips.map(([name, target]) => (
        <section aria-label={name} key={name}>
          <ApprovalChip artifact={target} variant="header" />
        </section>
      ))}
    </QueryClientProvider>
  );
  try {
    const own = within(screen.getByRole("region", { name: "Own" }));
    expect(await own.findByRole("button", { name: "Take back approval" })).toBeInTheDocument();
    await afterFrameAndTasks();
    for (const name of ["Bob's", "Header"]) {
      expect(
        within(screen.getByRole("region", { name })).queryByRole("button", { name: /^Take back/ }),
        `${name} chip offers a take-back`
      ).not.toBeInTheDocument();
    }
  } finally {
    view.unmount();
    getAsk.mockRestore();
    whoAmI.mockRestore();
  }
});
