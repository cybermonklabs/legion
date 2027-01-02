import { beforeAll, expect, jest, spyOn, test } from "bun:test";
import type { Artifact, ArtifactApproval, ArtifactReview } from "@legion/contracts";
import { QueryClient, QueryClientProvider, type QueryKey, useQuery } from "@tanstack/react-query";
import { act, render, renderHook, screen, waitFor, within } from "@testing-library/react";
import type { UserEvent } from "@testing-library/user-event";
import userEvent from "@testing-library/user-event";
import { type ReactNode, useState } from "react";
import { MemoryRouter, useLocation, useNavigate } from "react-router-dom";
import { backdropOf } from "../../__tests__/dialog-backdrop";
import { realClock, tick } from "../../__tests__/fake-clock";
import { afterFrameAndTasks } from "../../__tests__/frames";
import { expectWords, heldNotDisabled, pressHeld } from "../../__tests__/held-press";
import { expectKept, expectReplaced, noAnswer, refusal } from "../../__tests__/kept-page";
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
import { savePriority } from "../../__tests__/save-priority";
import { answerArtifactReviews, answerRoute } from "../../__tests__/send-answers";
import { specFormRefusal, specFormRefusalBody } from "../../__tests__/spec-form-fixture";
import { stopTheLateWrite } from "../../__tests__/stop-late-write";
import { userOnFakeClock } from "../../__tests__/user";
import { currentTextKey } from "../../api/artifact-version";
import {
  ApiError,
  api,
  createArtifactReviewRequest,
  NetworkError,
  REQUEST_DEADLINE_MS,
  type WriteBounds,
  type WriteRequest,
} from "../../api/client";
import { usePageRead } from "../../api/page-error";
import { issueQuery } from "../../api/queries";
import { DispatchQueryClient } from "../../api/query-client";
import { PageError } from "../../components/PageError";
import { RefreshFailed } from "../../components/RefreshFailed";
import { ArtifactHeader } from "../artifacts/ArtifactHeader";
import { heldLanding } from "../inbox/held-landing-fixture";
import { ApprovalSteps } from "../issue/ApprovalSteps";
import { emulateChromiumFocusFixup } from "../issue-page/chromium-focus-fixup";
import { NoTooltips } from "../issue-page/NoTooltips";
import { issue, specArtifact } from "../margin/margin-fixture";
import {
  expectFocusAtError,
  openWholePage,
  pressFromKeys,
  projectDocument,
} from "../margin/whole-page-fixture";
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
  const look =
    variant === "header" ? { read: ["artifact", target.id], variant } : ({ variant } as const);
  const chip = <ApprovalChip artifact={target} {...look} {...options} />;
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
    return data === undefined ? null : (
      <ApprovalChip read={["artifact", data.id]} artifact={data} variant="header" />
    );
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

test.each([
  ["today's issue page", false],
  ["the new issue page", true],
] as const)(
  "while its review is out on %s, Approve, Request changes and the change request dialog's controls are held, never disabled, and only the button of that review says so",
  async (_where, page) => {
    const user = userEvent.setup();
    const written = Promise.withResolvers<ArtifactReview>();
    const createArtifactReview = answerArtifactReviews().mockImplementation(() => written.promise);
    const named = page ? { actionsDocument: "spec.md" } : {};
    const approveWords = page
      ? { name: "Approve v3 of spec.md", words: "Approve v3" }
      : { words: "Approve v3" };
    const changesWords = page
      ? { name: "Request changes to spec.md", words: "Request changes" }
      : { words: "Request changes" };
    const stale = artifact({ latest_version: 3, state: "stale", version: 2 });
    const approving = renderChip(stale, "header", { ...named, page });
    try {
      const approve = screen.getByRole("button", { name: /^Approve v3/ }) as HTMLButtonElement;
      const requestChanges = screen.getByRole("button", { name: /^Request changes/ });
      expectWords(approve, approveWords);
      await pressHeld(user, approve, {
        busy: { words: "Approving…" },
        name: "Approve",
        sent: () => createArtifactReview.mock.calls.length,
      });
      expect(heldNotDisabled(requestChanges as HTMLButtonElement, "Request changes")).toBe(true);
      expectWords(requestChanges, changesWords);
    } finally {
      approving.unmount();
    }
    const changing = renderChip(stale, "header", { ...named, page });
    try {
      const approve = screen.getByRole("button", { name: /^Approve v3/ });
      const opener = screen.getByRole("button", { name: /^Request changes/ });
      await user.click(opener);
      const shown = screen.getByRole("dialog", { name: "Request changes" });
      const dialog = within(shown);
      const box = dialog.getByLabelText("Reason") as HTMLTextAreaElement;
      await user.click(box);
      await user.paste("Needs another pass");
      await pressHeld(user, dialog.getByRole("button", { name: "Request changes" }), {
        busy: { words: "Submitting…" },
        name: "the dialog's Request changes",
        sent: () => createArtifactReview.mock.calls.length - 1,
      });
      expect(heldNotDisabled(box, "the reason box")).toBe(true);
      if (!page) {
        const cancel = dialog.getByRole("button", { name: "Cancel" }) as HTMLButtonElement;
        expect(heldNotDisabled(cancel, "Cancel")).toBe(true);
      }
      await user.click(backdropOf(shown));
      await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
      expectWords(opener, { words: "Submitting…" });
      expect(opener).toHaveAttribute("aria-disabled", "true");
      expectWords(approve, approveWords);
      await act(async () => written.reject(new ApiError(403, { error: "no" })));
      await waitFor(() => expectWords(opener, changesWords));
    } finally {
      written.reject(new Error("the connection dropped"));
      createArtifactReview.mockRestore();
      changing.unmount();
    }
  }
);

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
        read={["artifact", "artifact-1"]}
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
          read={["artifact", "artifact-1"]}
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
          read={["artifact", "artifact-1"]}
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
          <ApprovalChip
            read={["artifact", before.id]}
            artifact={before}
            onReviewed={() => setReviewed(true)}
            variant="header"
          />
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

const UNREAD_DOCUMENTS = [
  [
    "may be old",
    noAnswer,
    "Could not refresh this document, so it may have a newer version. You can review it once it refreshes.",
  ],
  [
    "can no longer be read",
    refusal,
    "This document can no longer be read. You can review it once it can be read again.",
  ],
] as const;

const REVIEW_PAGES = [
  ["a page with tooltips", false],
  ["the new issue page", true],
] as const;

test.each(
  UNREAD_DOCUMENTS.flatMap(([state, error, why]) =>
    REVIEW_PAGES.map(([where, page]) => [state, where, page, error, why] as const)
  )
)(
  "while the document %s, Approve and Request changes on %s send nothing by pointer or key, and say why in sight",
  async (_state, _where, page, error, why) => {
    const user = userEvent.setup();
    const target = artifact({ latest_version: 1, state: "awaiting" });
    const queryKey = ["artifact", target.id];
    const queryClient = new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } });
    queryClient.setQueryData(queryKey, target);
    const review = answerArtifactReviews();
    const chip = <ApprovalChip artifact={target} read={queryKey} variant="header" />;
    const view = render(
      <QueryClientProvider client={queryClient}>
        {page ? <NoTooltips>{chip}</NoTooltips> : chip}
      </QueryClientProvider>
    );
    const read = (queryFn: () => Promise<Artifact>) =>
      act(() => queryClient.fetchQuery({ queryFn, queryKey }).catch(() => undefined));
    try {
      await read(() => Promise.reject(error()));
      expect(screen.getByText(why).closest(".sr-only")).toBeNull();
      for (const name of ["Approve", "Request changes"]) {
        const button = screen.getByRole("button", { name });
        expect(button).toHaveAccessibleDescription(why);
        await user.click(button);
        act(() => button.focus());
        await user.keyboard("{Enter}");
        expect(button).toHaveFocus();
      }
      expect(review).not.toHaveBeenCalled();
      expect(screen.queryByRole("dialog")).toBeNull();

      await read(async () => target);
      expect(screen.queryByText(why)).toBeNull();
      await user.click(screen.getByRole("button", { name: "Approve" }));
      expect(review).toHaveBeenCalledTimes(1);
    } finally {
      view.unmount();
      queryClient.clear();
      review.mockRestore();
    }
  }
);

test.each(UNREAD_DOCUMENTS)(
  "while the document %s, the Retry beside a refused Approve and the open Request changes dialog send nothing, and say why",
  async (_state, error, why) => {
    const user = userEvent.setup();
    const target = artifact({ latest_version: 3, state: "awaiting" });
    const queryKey = ["artifact", target.id];
    const queryClient = new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } });
    queryClient.setQueryData(queryKey, target);
    const review = answerArtifactReviews().mockRejectedValue(new SendStoppedError());
    const view = render(
      <QueryClientProvider client={queryClient}>
        <ApprovalChip artifact={target} read={queryKey} variant="header" />
      </QueryClientProvider>
    );
    const read = (queryFn: () => Promise<Artifact>) =>
      act(() => queryClient.fetchQuery({ queryFn, queryKey }).catch(() => undefined));
    try {
      await user.click(screen.getByRole("button", { name: "Approve" }));
      const retry = await screen.findByRole("button", { name: "Retry" });
      await read(() => Promise.reject(error()));
      expect(retry).toHaveAccessibleDescription(why);
      act(() => retry.focus());
      await user.keyboard("{Enter}");
      expect(retry).toHaveFocus();
      expect(review).toHaveBeenCalledTimes(1);

      await read(async () => target);
      await user.click(screen.getByRole("button", { name: "Request changes" }));
      const dialog = within(screen.getByRole("dialog", { name: "Request changes" }));
      await user.type(dialog.getByLabelText("Reason"), "Name the tests.");
      await read(() => Promise.reject(error()));
      const send = dialog.getByRole("button", { name: "Request changes" });
      expect(send).toHaveAccessibleDescription(why);
      await user.click(send);
      expect(review).toHaveBeenCalledTimes(1);
    } finally {
      view.unmount();
      queryClient.clear();
      review.mockRestore();
    }
  }
);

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
        read={["artifact", "artifact-1"]}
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
        read={["artifact", "artifact-1"]}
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
        read={["artifact", "artifact-1"]}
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
        read={["artifact", "artifact-1"]}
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
        <ApprovalChip
          read={["artifact", "artifact-1"]}
          artifact={artifact(approval)}
          variant="header"
        />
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
        <ApprovalChip
          read={["artifact", "artifact-1"]}
          artifact={artifact(approval)}
          variant="header"
        />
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
            <ApprovalChip read={["artifact", target.id]} artifact={target} variant="header" />
          ) : (
            <ApprovalSteps
              read={["artifact", target.id]}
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
            read={["artifact", data.id]}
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
  const first = Promise.withResolvers<Artifact>();
  const read = spyOn(api, "getArtifactWithVersions").mockReturnValue(first.promise);
  const review = answerArtifactReviews().mockResolvedValue({} as ArtifactReview);
  function HeaderChip(): ReactNode {
    const { data } = useQuery({
      queryFn: () => api.getArtifactWithVersions(awaiting.id),
      queryKey: key,
    });
    return data === undefined ? null : (
      <ApprovalChip read={["artifact", data.id]} artifact={data} variant="header" />
    );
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
    await act(async () => first.reject(new ApiError(503, { error: "down" })));
    const readAgain = async () => {
      await act(() => client.invalidateQueries({ queryKey: key }));
      await tick(1_000, 100);
    };
    read.mockResolvedValue(awaiting);
    await readAgain();
    await user.click(screen.getByRole("button", { name: "Request changes" }));
    const words = within(screen.getByRole("dialog")).getByRole("textbox");
    await user.type(words, "One more point");

    await readAgain();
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
    return data === undefined ? null : (
      <ApprovalChip read={["artifact", data.id]} artifact={data} variant="header" />
    );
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

    if (paused) expect(button).not.toHaveAttribute("aria-disabled");
    else expect(button).toHaveAttribute("aria-disabled", "true");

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
      <ApprovalChip read={["artifact", target.id]} artifact={target} variant="header" />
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
      read={["artifact", shown.id]}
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
        read={["artifact", "artifact-1"]}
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
        read={["artifact", "artifact-1"]}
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
    act(() => writesOf(queryClient).clear());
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
        read={["artifact", "artifact-1"]}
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
        read={["artifact", "artifact-1"]}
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
    act(() => writesOf(queryClient).clear());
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
      <ApprovalChip read={["artifact", doc.id]} artifact={doc} variant="header" />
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
          read={["artifact", doc.id]}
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
      <ApprovalChip read={["artifact", doc.id]} artifact={doc} variant="header" />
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
        read={["artifact", doc.id]}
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
          <ApprovalChip read={["artifact", doc.id]} artifact={doc} variant="header" />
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
      <ApprovalChip read={["artifact", doc.id]} artifact={doc} variant="header" />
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
      <ApprovalChip read={["artifact", doc.id]} artifact={doc} variant="header" />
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

    const approve = screen.getByRole("button", { name: "Approving…" });
    expect(approve).toHaveAttribute("aria-disabled", "true");
    expectWords(screen.getByRole("button", { name: "Request changes" }), {
      words: "Request changes",
    });
    await user.click(approve);
    expect(createArtifactReview).toHaveBeenCalledTimes(2);

    await act(async () => {
      retried.reject(new ApiError(403, { code: "FORBIDDEN", error: "only a reviewer approves" }));
    });
    await waitFor(() =>
      expect(screen.getByRole("alert").textContent).toBe("only a reviewer approvesRetry")
    );
    expect(screen.getAllByRole("alert")).toHaveLength(1);
    expectWords(approve, { words: "Approve" });
    expect(screen.getByTestId("pending-writes").textContent).toContain("only a reviewer approves");
    expect(afterWrites.rows()).toHaveLength(1);
  } finally {
    page.unmount();
    afterWrites.clear();
  }
});

test.each([
  ["today's issue page", false],
  ["the new issue page", true],
] as const)(
  "on %s, a kept change request that goes out again after a reload says so on Request changes alone",
  async (_where, page) => {
    const user = userEvent.setup();
    const createArtifactReview = answerArtifactReviews().mockImplementation(
      () => new Promise<never>(() => {})
    );
    const doc = artifact({ latest_version: 3, state: "awaiting" });
    const named = page ? { actionsDocument: "spec.md" } : {};
    const chip = (
      <ApprovalChip {...named} artifact={doc} read={["artifact", doc.id]} variant="header" />
    );
    const drawn = page ? <NoTooltips>{chip}</NoTooltips> : chip;
    const beforeClient = signedInClient();
    const before = render(<QueryClientProvider client={beforeClient}>{drawn}</QueryClientProvider>);
    let key = "";
    let kept: Record<string, unknown> = {};
    try {
      await user.click(screen.getByRole("button", { name: /^Request changes/ }));
      const dialog = within(screen.getByRole("dialog", { name: "Request changes" }));
      await user.click(dialog.getByLabelText("Reason"));
      await user.paste("Needs another pass");
      await user.click(dialog.getByRole("button", { name: "Request changes" }));
      await waitFor(() => expect(createArtifactReview).toHaveBeenCalledTimes(1));
      key = createArtifactReview.mock.calls[0]?.[2].key ?? "";
      kept = keptWriteOf(key);
    } finally {
      writesOf(beforeClient).clear();
      before.unmount();
    }

    const { client, writes } = reloadWith(key, kept);
    const after = render(
      <QueryClientProvider client={client}>
        <PendingWritesIndicator />
        {drawn}
      </QueryClientProvider>
    );
    try {
      const pending = within(await screen.findByTestId("pending-writes"));
      await user.click(pending.getByRole("button", { name: "Retry" }));
      await waitFor(() => expect(createArtifactReview).toHaveBeenCalledTimes(2));
      const opener = screen.getByRole("button", { name: "Submitting…" });
      expectWords(opener, { words: "Submitting…" });
      expect(opener).toHaveAttribute("aria-disabled", "true");
      const approve = screen.getByRole("button", { name: /^Approve/ });
      expect(approve.textContent).toBe("Approve");
      expect(approve).toHaveAttribute("aria-disabled", "true");
    } finally {
      after.unmount();
      writes.clear();
    }
  }
);

test("a kept Approve's refused own Retry is the chip's one alert, in Dispatch's words, and no alert of Pending changes", async () => {
  const user = userEvent.setup();
  const createArtifactReview = answerArtifactReviews().mockImplementation(
    () => new Promise<never>(() => {})
  );
  const doc = artifact({ latest_version: 3, state: "awaiting" });

  const beforeClient = signedInClient();
  const before = render(
    <QueryClientProvider client={beforeClient}>
      <ApprovalChip read={["artifact", doc.id]} artifact={doc} variant="header" />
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
        <ApprovalChip read={["artifact", doc.id]} artifact={doc} variant="header" />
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
            read={["artifact", doc.id]}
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

    const approve = within(screen.getByTestId("chip")).getByRole("button", {
      name: "Approving…",
    });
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
        <ApprovalChip read={["artifact", doc.id]} artifact={doc} variant="header" />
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

async function approveOnIssuePage(user: ReturnType<typeof userEvent.setup>) {
  const awaiting = artifact({ latest_version: 3, state: "awaiting" });
  const approved = artifact({ latest_version: 3, state: "approved", version: 3 });
  const read = spyOn(api, "getArtifactWithVersions").mockResolvedValue(awaiting);
  const review = answerArtifactReviews().mockResolvedValue({} as ArtifactReview);
  const issueRead = Promise.withResolvers<string>();
  const readIssue = jest.fn(() => issueRead.promise).mockResolvedValueOnce("CORE-1");
  const client = new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } });
  const issueKey = ["issue", "CORE-1"];
  function IssuePage(): ReactNode {
    const issue = usePageRead(issueKey, useQuery({ queryFn: readIssue, queryKey: issueKey }));
    const document = useQuery({
      queryFn: () => api.getArtifactWithVersions(awaiting.id),
      queryKey: ["artifact", awaiting.id],
    });
    if (issue.replaced) return <PageError message="Could not load this issue." reads={[issue]} />;
    if (document.data === undefined) return null;
    return (
      <>
        <RefreshFailed reads={[issue]} what="this issue" />
        <ApprovalChip artifact={document.data} read={["artifact", awaiting.id]} variant="header" />
      </>
    );
  }
  const stopFixup = emulateChromiumFocusFixup();
  const view = render(
    <MemoryRouter>
      <QueryClientProvider client={client}>
        <main>
          <NoTooltips>
            <IssuePage />
          </NoTooltips>
        </main>
      </QueryClientProvider>
    </MemoryRouter>
  );
  const restore = () => {
    view.unmount();
    client.clear();
    stopFixup();
    review.mockRestore();
    read.mockRestore();
  };
  const approve = await screen.findByRole("button", { name: "Approve" });
  act(() => approve.focus());
  read.mockResolvedValue(approved);
  await user.keyboard("{Enter}");
  await waitFor(() => expect(approve).not.toBeInTheDocument());
  await afterFrameAndTasks();
  expect(readIssue).toHaveBeenCalledTimes(2);
  return { issueRead, restore };
}

test("Approve gives the focus to the approval while the issue's own read is out, and to the error's place when Dispatch refuses it", async () => {
  const { issueRead, restore } = await approveOnIssuePage(userEvent.setup());
  try {
    expect(screen.getByRole("button", { name: "Approved v3" })).toHaveFocus();
    await act(async () => issueRead.reject(refusal()));
    await afterFrameAndTasks();
    expectReplaced("Could not load this issue.");
  } finally {
    restore();
  }
});

test("Approve keeps the focus on the approval, and the page, when the issue's own read gets no answer", async () => {
  const { issueRead, restore } = await approveOnIssuePage(userEvent.setup());
  try {
    await act(async () => issueRead.reject(noAnswer()));
    await afterFrameAndTasks();
    expectKept("this issue", screen.getByRole("button", { name: "Approved v3" }), "Approved v3");
  } finally {
    restore();
  }
});

test("a reader who tabs on from the approval while the issue's own read is out stays where they went", async () => {
  const user = userEvent.setup();
  const { issueRead, restore } = await approveOnIssuePage(user);
  try {
    await user.tab();
    const next = screen.getByRole("button", { name: "Request changes" });
    expect(next).toHaveFocus();
    await act(async () => issueRead.resolve("CORE-1"));
    await afterFrameAndTasks();
    expect(next).toHaveFocus();
  } finally {
    restore();
  }
});

const AWAITING: ArtifactApproval = {
  ask_id: "ask-1",
  carries_version: null,
  latest_version: 3,
  state: "awaiting",
};

const REVIEW_PRESSES = {
  Approve: async (user) => {
    await pressFromKeys(user, await screen.findByRole("button", { name: /^Approve\b/ }));
  },
  "Request changes": async (user) => {
    const dialog = await openChangeRequest(user);
    await user.type(dialog.getByLabelText("Reason"), "Name the tests.");
    await pressFromKeys(user, dialog.getByRole("button", { name: "Request changes" }));
  },
  "Request changes, sent from its box": async (user) => {
    const dialog = await openChangeRequest(user);
    await user.type(dialog.getByLabelText("Reason"), "Name the tests.");
    await user.keyboard("{Control>}{Enter}{/Control}");
  },
} satisfies Record<string, (user: UserEvent) => Promise<void>>;

async function openChangeRequest(user: UserEvent) {
  await pressFromKeys(user, await screen.findByRole("button", { name: /^Request changes\b/ }));
  return within(await screen.findByRole("dialog", { name: "Request changes" }));
}

test.each(
  (Object.keys(REVIEW_PRESSES) as (keyof typeof REVIEW_PRESSES)[]).flatMap((control) =>
    (
      [
        ["the old issue page", 404],
        ["the new issue page", 404],
        ["a project document", 403],
        ["a project document", 404],
      ] as const
    ).map(([page, status]) => [control, page, status] as const)
  )
)(
  "%s on %s hands the focus to the error's control when Dispatch answers the page's read after it with %i",
  async (control, page, status) => {
    const user = userEvent.setup();
    const reviewed = { ...specArtifact, approval: AWAITING };
    const whole = openWholePage(page, {
      document: { ...projectDocument, approval: AWAITING },
      of: { ...issue, artifacts: [reviewed] },
    });
    const landing = heldLanding(() => whole.holdRereads("page"));
    const review = answerArtifactReviews().mockImplementation(() =>
      landing.answer({} as ArtifactReview)
    );
    const stopFocusFixup = emulateChromiumFocusFixup();
    try {
      await REVIEW_PRESSES[control](user);
      await landing.land();
      await whole.refuseRereads(status);
      await expectFocusAtError(page, "page", status);
    } finally {
      whole.restore();
      stopFocusFixup();
      review.mockRestore();
    }
  }
);

test("the Reviews dialog hands the focus of a link in it to its error's place when Dispatch refuses the reviews after a save", async () => {
  const user = userEvent.setup();
  const reviews = spyOn(api, "listArtifactReviews").mockResolvedValue([
    { ...approvedReview, reason: "See [the example](https://example.com/a)." },
  ]);
  const client = new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } });
  const stopFixup = emulateChromiumFocusFixup();
  const doc = artifact({ latest_version: 3, state: "changes_requested", version: 3 });
  const view = render(
    <MemoryRouter>
      <QueryClientProvider client={client}>
        <ApprovalChip artifact={doc} read={["artifact", doc.id]} variant="header" />
      </QueryClientProvider>
    </MemoryRouter>
  );
  try {
    await user.click(screen.getByRole("button", { name: /^Changes requested/ }));
    const dialog = await screen.findByRole("dialog", { name: "Reviews" });
    const link = await within(dialog).findByRole("link", { name: "the example" });
    act(() => link.focus());
    await savePriority(client);
    reviews.mockRejectedValue(refusal());
    await act(() => client.invalidateQueries({ queryKey: ["artifact-reviews"] }));
    await within(dialog).findByText("Could not load reviews.");
    await waitFor(() => expectReplaced("Could not load reviews."));
  } finally {
    view.unmount();
    client.clear();
    stopFixup();
    reviews.mockRestore();
  }
});

test("the Reviews dialog says that its reviews are old after a read with no answer, Retry brings the reader's own, and a refusal takes them away", async () => {
  const user = userEvent.setup();
  const reviews = spyOn(api, "listArtifactReviews").mockResolvedValue([
    { ...approvedReview, reason: "First reason." },
  ]);
  const client = new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } });
  const doc = artifact({ latest_version: 3, state: "changes_requested", version: 3 });
  const view = render(
    <MemoryRouter>
      <QueryClientProvider client={client}>
        <ApprovalChip artifact={doc} read={["artifact", doc.id]} variant="header" />
      </QueryClientProvider>
    </MemoryRouter>
  );
  const readAgain = (error: Error) => {
    reviews.mockRejectedValue(error);
    return act(() => client.invalidateQueries({ queryKey: ["artifact-reviews"] }));
  };
  try {
    await user.click(screen.getByRole("button", { name: /^Changes requested/ }));
    const dialog = within(await screen.findByRole("dialog", { name: "Reviews" }));
    const first = await dialog.findByText("First reason.");
    await readAgain(noAnswer());
    expect(dialog.getByText("First reason.")).toBe(first);
    expect(
      dialog.getByText("Could not refresh the reviews. Showing what was last loaded.")
    ).toBeVisible();
    reviews.mockResolvedValue([
      { ...approvedReview, reason: "First reason." },
      { ...approvedReview, id: "own", reason: "My own reason." },
    ]);
    await user.click(dialog.getByRole("button", { name: /Retry/ }));
    expect(await dialog.findByText("My own reason.")).toBeVisible();
    expect(dialog.queryByText(/Could not refresh/)).toBeNull();
    expect(document.activeElement).not.toBe(document.body);

    await readAgain(refusal());
    expect(dialog.queryByText("First reason.")).toBeNull();
    expect(dialog.getByText("Could not load reviews.")).toBeVisible();
  } finally {
    view.unmount();
    client.clear();
    reviews.mockRestore();
  }
});

test("Retry of reviews that never loaded stays in the Reviews dialog, held and with the focus, while its read is out", async () => {
  const user = userEvent.setup();
  const reviews = spyOn(api, "listArtifactReviews").mockRejectedValue(noAnswer());
  const client = new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } });
  const doc = artifact({ latest_version: 3, state: "changes_requested", version: 3 });
  const view = render(
    <MemoryRouter>
      <QueryClientProvider client={client}>
        <ApprovalChip artifact={doc} read={["artifact", doc.id]} variant="header" />
      </QueryClientProvider>
    </MemoryRouter>
  );
  try {
    await user.click(screen.getByRole("button", { name: /^Changes requested/ }));
    const dialog = await screen.findByRole("dialog", { name: "Reviews" });
    const retry = await within(dialog).findByRole("button", { name: "Retry" });
    reviews.mockImplementation(() => new Promise<never>(() => {}));
    act(() => retry.focus());
    await user.keyboard("{Enter}");
    await afterFrameAndTasks();
    expect(retry).toHaveFocus();
    expect(retry).toHaveAttribute("aria-disabled", "true");
  } finally {
    view.unmount();
    client.clear();
    reviews.mockRestore();
  }
});

const readAs = (client: QueryClient, queryKey: QueryKey, queryFn: () => Promise<unknown>) =>
  act(() => client.fetchQuery({ queryFn, queryKey, retry: false, staleTime: 0 }).catch(() => {}));

function storedForm({
  detail,
  key,
  kind,
  reviewScope,
  subject,
}: Record<string, unknown>): Record<string, unknown> {
  return { detail, key, kind, reviewScope, subject };
}

function inCorner(name: "Discard" | "Retry"): HTMLElement {
  return within(screen.getByTestId("pending-writes")).getByRole("button", { name });
}

async function expectCornerHeld(
  user: UserEvent,
  sends: { readonly mock: { readonly calls: readonly unknown[] } },
  why: string
): Promise<void> {
  const retry = inCorner("Retry");
  const sent = sends.mock.calls.length;
  await user.click(retry);
  act(() => retry.focus());
  await user.keyboard("{Enter}");
  expect(sends.mock.calls.length).toBe(sent);
  expect(document.activeElement === retry).toBe(true);
  const reason = document.getElementById(retry.getAttribute("aria-describedby") ?? "");
  expect(reason?.textContent).toBe(why);
  expect(reason?.closest(".sr-only") === null).toBe(true);
}

test.each(
  UNREAD_DOCUMENTS.flatMap(([state, error, why]) =>
    (["Approve", "Request changes"] as const).map((action) => ({ action, error, state, why }))
  )
)(
  "Pending changes holds a stopped $action while its document $state, with its chip gone and after a reload, then sends it under the same key",
  async ({ action, error, why }) => {
    const user = userEvent.setup();
    const target = artifact({ latest_version: 3, state: "awaiting" });
    const queryKey: QueryKey = issueQuery("CORE-1", true).queryKey;
    const client = new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } });
    client.setQueryData(["whoami"], { event_head: "0", kind: "user", login: "alice" });
    client.setQueryData(queryKey, { title: "Ship it" });
    const review = answerArtifactReviews().mockRejectedValue(new SendStoppedError());
    const tree = (chip: boolean) => (
      <QueryClientProvider client={client}>
        <PendingWritesIndicator />
        {chip ? <ApprovalChip artifact={target} read={queryKey} variant="header" /> : null}
      </QueryClientProvider>
    );
    const before = render(tree(true));
    let key = "";
    let kept: Record<string, unknown> = {};
    try {
      await user.click(screen.getByRole("button", { name: action }));
      if (action === "Request changes") {
        const dialog = within(screen.getByRole("dialog", { name: action }));
        await user.type(dialog.getByRole("textbox"), "Name the rollback step.");
        await user.click(dialog.getByRole("button", { name: action }));
      }
      await waitFor(() => expect(writesOf(client).rows()[0]?.status).toBe("refused"));
      key = review.mock.calls[0]?.[2].key ?? "";
      before.rerender(tree(false));
      await readAs(client, queryKey, () => Promise.reject(error()));
      await expectCornerHeld(user, review, why);
      kept = keptWriteOf(key);
      expect(storedForm(kept)).toEqual({
        detail: action === "Approve" ? {} : { reason: "Name the rollback step." },
        key,
        kind: "review",
        reviewScope: { others: [], read: queryKey, requested: null },
        subject: `review:${target.id}`,
      });
      expect(kept.request).toMatchObject({
        body:
          action === "Approve"
            ? { state: "approved" }
            : { reason: "Name the rollback step.", state: "changes_requested" },
        method: "POST",
      });
    } finally {
      act(() => writesOf(client).clear());
      before.unmount();
      client.clear();
    }

    const { client: reloaded, writes } = reloadWith(key, kept);
    const after = render(
      <QueryClientProvider client={reloaded}>
        <PendingWritesIndicator />
      </QueryClientProvider>
    );
    try {
      expect(inCorner("Retry")).not.toHaveAttribute("aria-disabled");
      await readAs(reloaded, queryKey, () => Promise.reject(error()));
      await expectCornerHeld(user, review, why);

      await readAs(reloaded, queryKey, async () => ({ title: "Ship it" }));
      const landing = Promise.withResolvers<ArtifactReview>();
      review.mockReturnValue(landing.promise);
      await user.click(inCorner("Retry"));
      await waitFor(() => expect(review.mock.calls.length).toBe(2));
      expect(review.mock.calls[1]?.[2].key).toBe(key);
      expect(review.mock.calls[1]?.slice(0, 2)).toEqual([
        target.id,
        action === "Approve"
          ? { state: "approved" }
          : { reason: "Name the rollback step.", state: "changes_requested" },
      ]);
      await act(async () => landing.resolve(approvedReview));
      await waitFor(() => expect(writes.rows().length).toBe(0));
    } finally {
      act(() => writes.clear());
      after.unmount();
      reloaded.clear();
      review.mockRestore();
    }
  }
);

const OLDER_REASON = "Name the rollback step.";

const olderReview = (artifactId: string, body: Record<string, string>): WriteRequest => ({
  body,
  method: "POST",
  path: `/api/v1/artifacts/${artifactId}/reviews`,
});

const answerOlderReviews = () =>
  answerRoute<(id: string, body: unknown, bounds: WriteBounds) => Promise<ArtifactReview>>(
    "POST",
    "/api/v1/artifacts/*/reviews"
  ).mockImplementation(() => new Promise<never>(() => {}));

test.each([
  { input: { state: "approved" }, name: "an Approve that names its version", version: 3 },
  {
    input: { reason: OLDER_REASON, state: "changes_requested" },
    name: "a request for changes that names its version",
    version: 3,
  },
  {
    input: { reason: OLDER_REASON, state: "changes_requested" },
    name: "a request for changes that names no version",
    version: undefined,
  },
] as const)(
  "after a reload, Retry in Pending changes sends $name before anything it covers has loaded, under its key",
  async ({ input, version }) => {
    const user = userEvent.setup();
    const target = artifact({ latest_version: 3, state: "awaiting" });
    const review = (
      version === undefined ? answerOlderReviews() : answerArtifactReviews()
    ).mockImplementation(() => new Promise<never>(() => {}));
    const { key, kept } = await keptBeforeReload({
      label: "Review on Design notes",
      request:
        version === undefined
          ? olderReview(target.id, input)
          : createArtifactReviewRequest(target.id, { ...input, version }),
      subject: `review:${target.id}`,
    });
    const read = ["artifact", target.id];
    const named = {
      detail: "reason" in input ? { reason: input.reason } : {},
      kind: "review",
      reviewScope: { others: [[...read, "version", version]], read, requested: null },
    };
    const { client, writes } = reloadWith(
      key,
      version === undefined ? kept : { ...kept, ...named }
    );
    const view = render(
      <QueryClientProvider client={client}>
        <PendingWritesIndicator />
      </QueryClientProvider>
    );
    try {
      expect(writes.rows()[0]?.kind).toBe("review");
      await user.click(inCorner("Retry"));
      await waitFor(() => expect(review.mock.calls.length).toBe(2));
      expect(review.mock.calls[1]?.[1]).toEqual(input);
      expect(review.mock.calls[1]?.[2].key).toBe(key);
    } finally {
      act(() => writes.clear());
      view.unmount();
      client.clear();
      review.mockRestore();
    }
  }
);

test.each(
  UNREAD_DOCUMENTS.flatMap(([state, error, why]) =>
    (["as a plain write", "with its reason and no reads"] as const).map((form) => ({
      error,
      form,
      state,
      why,
    }))
  )
)(
  "Pending changes holds a change request that an older build kept $form while its document $state, then sends it under the same key, its reason kept",
  async ({ error, form, why }) => {
    const user = userEvent.setup();
    const target = artifact({ latest_version: 3, state: "awaiting" });
    const queryKey = ["artifact", target.id];
    const input = { reason: OLDER_REASON, state: "changes_requested" as const };
    const plain = form === "as a plain write";
    const review = plain ? answerOlderReviews() : answerArtifactReviews();
    review.mockImplementation(() => new Promise<never>(() => {}));
    const { key, kept: plainlyKept } = await keptBeforeReload({
      label: "Change request on Design notes",
      request: plain
        ? olderReview(target.id, input)
        : createArtifactReviewRequest(target.id, { ...input, version: 3 }),
      subject: `review:${target.id}`,
    });
    expect([plainlyKept.kind, plainlyKept.detail]).toEqual(["write", null]);
    const { client, writes } = reloadWith(
      key,
      plain ? plainlyKept : { ...plainlyKept, detail: { reason: OLDER_REASON }, kind: "review" }
    );
    const view = render(
      <QueryClientProvider client={client}>
        <PendingWritesIndicator />
      </QueryClientProvider>
    );
    try {
      expect(inCorner("Retry")).not.toHaveAttribute("aria-disabled");
      await readAs(client, queryKey, () => Promise.reject(error()));
      await expectCornerHeld(user, review, why);
      expect(storedForm(keptWriteOf(key))).toEqual({
        detail: { reason: OLDER_REASON },
        key,
        kind: "review",
        reviewScope: { others: [], read: queryKey, requested: null },
        subject: `review:${target.id}`,
      });

      await readAs(client, queryKey, async () => target);
      await user.click(inCorner("Retry"));
      await waitFor(() => expect(review.mock.calls.length).toBe(2));
      expect(review.mock.calls[1]?.[1]).toEqual(input);
      expect(review.mock.calls[1]?.[2].key).toBe(key);
    } finally {
      act(() => writes.clear());
      view.unmount();
      client.clear();
      review.mockRestore();
    }
  }
);

test.each([
  {
    body: { state: "approved" as const },
    name: "a review kept for another document",
    subject: "review:artifact-2",
  },
  {
    body: { state: "changes_requested" as const },
    name: "a change request kept with no reason",
    subject: "review:artifact-1",
  },
])(
  "guard: Pending changes takes $name for a plain write, and its Retry sends it",
  async ({ body, subject }) => {
    const user = userEvent.setup();
    const review = answerOlderReviews();
    const { key, kept } = await keptBeforeReload({
      label: "Approval on Design notes",
      request: olderReview("artifact-1", body),
      subject,
    });
    const { client, writes } = reloadWith(key, kept);
    const view = render(
      <QueryClientProvider client={client}>
        <PendingWritesIndicator />
      </QueryClientProvider>
    );
    try {
      await user.click(inCorner("Retry"));
      await waitFor(() => expect(review.mock.calls.length).toBe(2));
      expect(review.mock.calls[1]?.[2].key).toBe(key);
    } finally {
      act(() => writes.clear());
      view.unmount();
      client.clear();
      review.mockRestore();
    }
  }
);

test("Pending changes holds a stopped review by the read of the page that shows its document now, and still discards it", async () => {
  const user = userEvent.setup();
  const target = artifact({ latest_version: 3, state: "awaiting" });
  const issueKey: QueryKey = issueQuery("CORE-1", true).queryKey;
  const documentKey = ["artifact", target.id];
  const client = signedInClient();
  client.setQueryData(issueKey, { title: "Ship it" });
  client.setQueryData(documentKey, target);
  const review = answerArtifactReviews().mockRejectedValue(new SendStoppedError());
  const page = (read: QueryKey) => (
    <QueryClientProvider client={client}>
      <PendingWritesIndicator />
      <ApprovalChip artifact={target} key={read.join()} read={read} variant="header" />
    </QueryClientProvider>
  );
  const view = render(page(issueKey));
  try {
    await user.click(screen.getByRole("button", { name: "Approve" }));
    await waitFor(() => expect(writesOf(client).rows()[0]?.status).toBe("refused"));
    view.rerender(page(documentKey));
    const [[, error, why]] = UNREAD_DOCUMENTS;
    await readAs(client, documentKey, () => Promise.reject(error()));
    await expectCornerHeld(user, review, why);

    await user.click(inCorner("Discard"));
    expect(writesOf(client).rows().length).toBe(0);
    expect(review.mock.calls.length).toBe(1);
  } finally {
    act(() => writesOf(client).clear());
    view.unmount();
    client.clear();
    review.mockRestore();
  }
});

test("a review still trying on its own stops once its document may be old, and its Retry sends it under the same key after the document refreshes", async () => {
  jest.useFakeTimers();
  const user = userOnFakeClock();
  const target = artifact({ latest_version: 3, state: "awaiting" });
  const queryKey = ["artifact", target.id];
  const dropped = Promise.withResolvers<ArtifactReview>();
  const review = answerArtifactReviews().mockImplementation(() => dropped.promise);
  const client = signedInClient();
  client.setQueryData(queryKey, target);
  const view = render(
    <QueryClientProvider client={client}>
      <ApprovalChip artifact={target} read={queryKey} variant="header" />
    </QueryClientProvider>
  );
  try {
    await user.click(screen.getByRole("button", { name: "Approve" }));
    await act(async () => dropped.reject(droppedReview()));
    await readAs(client, queryKey, () => Promise.reject(noAnswer()));
    await tick(30_000);
    expect(review.mock.calls.length).toBe(1);
    const alert = screen.getByRole("alert");
    expect(alert.querySelector("p")?.textContent).toBe(S3_REVIEW);
    const retry = within(alert).getByRole("button", { name: "Retry" });
    expect(retry.getAttribute("aria-disabled")).toBe("true");

    await readAs(client, queryKey, async () => target);
    await tick(0);
    const landing = Promise.withResolvers<ArtifactReview>();
    review.mockImplementation(() => landing.promise);
    await user.click(retry);
    await tick(0);
    expect(review.mock.calls.length).toBe(2);
    expect(review.mock.calls[1]?.[2].key).toBe(review.mock.calls[0]?.[2].key);
    await act(async () => landing.resolve(approvedReview));
    await tick(0);
    expect(writesOf(client).rows().length).toBe(0);
  } finally {
    act(() => writesOf(client).clear());
    view.unmount();
    client.clear();
    review.mockRestore();
    realClock();
  }
});

test("a recent Approve in flight resumes after a reload before its document loads, once under the same key", async () => {
  const user = userEvent.setup();
  const target = artifact({ latest_version: 3, state: "awaiting" });
  const client = signedInClient();
  const first = Promise.withResolvers<ArtifactReview>();
  const landing = Promise.withResolvers<ArtifactReview>();
  const review = answerArtifactReviews().mockReturnValue(first.promise);
  const before = render(
    <QueryClientProvider client={client}>
      <ApprovalChip artifact={target} read={["artifact", target.id]} variant="header" />
    </QueryClientProvider>
  );
  let reloaded: QueryClient | undefined;
  try {
    await user.click(screen.getByRole("button", { name: "Approve" }));
    await waitFor(() => expect(review.mock.calls.length).toBe(1), {
      onTimeout: (error) => error,
    });
    const key = review.mock.calls[0]?.[2].key ?? "";
    const kept = keptWriteOf(key);
    act(() => writesOf(client).clear());
    before.unmount();
    client.clear();
    window.sessionStorage.setItem(`dispatch.write:${key}`, JSON.stringify(kept));
    review.mockReturnValue(landing.promise);
    reloaded = signedInClient();
    const writes = writesOf(reloaded);
    act(() => writes.resume("alice"));
    await afterFrameAndTasks();
    expect(review.mock.calls.length).toBe(2);
    expect(review.mock.calls[1]?.[2].key).toBe(key);
    expect(reloaded.getQueryData(["artifact", target.id])).toBeUndefined();
    await act(async () => landing.resolve(approvedReview));
    await waitFor(() => expect(writes.rows().length).toBe(0), {
      onTimeout: (error) => error,
    });
    expect(review.mock.calls.length).toBe(2);
  } finally {
    first.resolve(approvedReview);
    landing.resolve(approvedReview);
    act(() => {
      writesOf(client).clear();
      if (reloaded !== undefined) writesOf(reloaded).clear();
    });
    before.unmount();
    client.clear();
    reloaded?.clear();
    review.mockRestore();
  }
});

test.each([
  { ends: "is closed", hidden: "nowhere", where: "" },
  {
    ends: "is closed",
    hidden: "after",
    where: ", also beside a hidden chip of the document whose own read got no answer",
  },
  {
    ends: "leaves with its chip",
    hidden: "before",
    where: ", while such a hidden chip stays that was drawn before it",
  },
])(
  "a stopped Approve made beside a comparison waits for the current text while that comparison is open, and its Retry sends it once the comparison $ends$where",
  async ({ ends, hidden }) => {
    const user = userEvent.setup();
    const target = artifact({ latest_version: 3, state: "awaiting" });
    const read: QueryKey = ["artifact", target.id];
    const text = currentTextKey(target.id);
    const client = new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } });
    client.setQueryData(["whoami"], { event_head: "0", kind: "user", login: "alice" });
    client.setQueryData(read, target);
    const hiddenRead: QueryKey = ["issue", "CORE-1"];
    client.setQueryData(hiddenRead, target);
    await readAs(client, hiddenRead, () => Promise.reject(noAnswer()));
    const review = answerArtifactReviews().mockRejectedValue(new SendStoppedError());
    const hiddenChip = (
      <div hidden>
        <ApprovalChip artifact={target} read={hiddenRead} variant="header" />
      </div>
    );
    const page = (comparing: boolean) => (
      <QueryClientProvider client={client}>
        <PendingWritesIndicator />
        {hidden === "before" ? hiddenChip : null}
        {comparing || ends === "is closed" ? (
          <ApprovalChip
            alsoReads={comparing ? [text] : undefined}
            artifact={target}
            read={read}
            variant="header"
          />
        ) : null}
        {hidden === "after" ? hiddenChip : null}
      </QueryClientProvider>
    );
    const view = render(page(true));
    try {
      await user.click(screen.getByRole("button", { name: "Approve" }));
      await waitFor(() => expect(writesOf(client).rows()[0]?.status).toBe("refused"));
      expect(review).toHaveBeenCalledTimes(1);
      expect(inCorner("Retry").getAttribute("aria-disabled")).toBeNull();

      await readAs(client, text, () => Promise.reject(noAnswer()));
      await expectCornerHeld(
        user,
        review,
        "Could not refresh this document, so it may have a newer version. You can review it once it refreshes."
      );

      view.rerender(page(false));
      await waitFor(() => expect(inCorner("Retry").getAttribute("aria-disabled")).toBeNull());
      await user.click(inCorner("Retry"));
      await waitFor(() => expect(review).toHaveBeenCalledTimes(2));
    } finally {
      act(() => writesOf(client).clear());
      view.unmount();
      client.clear();
      review.mockRestore();
    }
  }
);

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

test("Stop trying pressed by key on an Approve that then lands keeps the focus on Approve while the document is read, and hands it on when Approve goes", async () => {
  jest.useFakeTimers();
  const user = userOnFakeClock();
  const firstAttempt = Promise.withResolvers<ArtifactReview>();
  answerArtifactReviews().mockImplementation(() => firstAttempt.promise);
  const readAgain = Promise.withResolvers<Artifact>();
  const queryClient = signedInClient();
  const awaiting = artifact({ latest_version: 3, state: "awaiting" });
  const read = ["artifact", awaiting.id];
  queryClient.setQueryData(read, awaiting);
  function Header() {
    const { data } = useQuery({
      queryFn: () => readAgain.promise,
      queryKey: read,
      staleTime: Number.POSITIVE_INFINITY,
    });
    return <ApprovalChip artifact={data ?? awaiting} read={read} variant="header" />;
  }
  const view = render(
    <QueryClientProvider client={queryClient}>
      <main id="main-content" tabIndex={-1}>
        <Header />
      </main>
      <PendingWritesIndicator />
    </QueryClientProvider>
  );
  try {
    act(() => screen.getByRole("button", { name: "Approve" }).focus());
    await user.keyboard("{Enter}");
    await tick(SEND_DEADLINE_MS);
    const pending = within(screen.getByTestId("pending-writes"));
    act(() => pending.getByRole("button", { name: "Stop trying" }).focus());
    await user.keyboard("{Enter}");
    await act(async () => firstAttempt.resolve(approvedReview));
    await tick(1_000);
    expect(screen.queryByTestId("pending-writes")).not.toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Approving…" })).toHaveFocus();

    await act(async () => readAgain.resolve(artifact({ latest_version: 3, state: "approved" })));
    await tick(1_000);
    expect(screen.queryByRole("button", { name: /^Approv(e|ing…)$/ })).not.toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Request changes" })).toHaveFocus();
  } finally {
    writesOf(queryClient).clear();
    view.unmount();
    realClock();
  }
});
