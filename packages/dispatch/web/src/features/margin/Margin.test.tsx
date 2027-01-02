import { beforeAll, expect, jest, spyOn, test } from "bun:test";
import type { Ask, AskRead, Comment, IssueAskRow, IssueDetails } from "@legion/contracts";
import { onlineManager, QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, render, screen, waitFor, within } from "@testing-library/react";
import userEvent, { type UserEvent } from "@testing-library/user-event";
import { http } from "msw";
import { type ReactNode, useEffect, useState } from "react";
import { Link, MemoryRouter, useLocation, useNavigate } from "react-router-dom";
import { commentDeliveryFields, commentThreadPage } from "../../__tests__/comment-fixture";
import { type FakeDocumentRuntime, fakeDocumentRuntime } from "../../__tests__/document-runtime";
import {
  marginClient,
  marginPage,
  noteIn,
  REFUSAL,
  RegisterDocument,
  RegisterRouteDocument,
} from "../../__tests__/draft-matrix-fixture";
import { realClock } from "../../__tests__/fake-clock";
import { afterFrameAndTasks, nextFrame } from "../../__tests__/frames";
import { heldNotDisabled } from "../../__tests__/held-press";
import { keyedAttempt } from "../../__tests__/keyed-attempt";
import { lateEndings } from "../../__tests__/late-endings";
import { answerRequests } from "../../__tests__/network";
import { pressEachControlAtItsOwnPlace } from "../../__tests__/press-places";
import { documentSurfaceHandlers } from "../../__tests__/proof-document";
import { answerAskAnswers, answerCommentBodies, answerRoute } from "../../__tests__/send-answers";
import { specFormRefusal, specFormRefusalBody } from "../../__tests__/spec-form-fixture";
import { sentRequest, stopSend } from "../../__tests__/stop-late-write";
import { ApiError, api, commentBodyRequest } from "../../api/client";
import { issueAsksQuery, issueDocumentAsksQuery, whoAmIQuery } from "../../api/queries";
import { DispatchQueryClient } from "../../api/query-client";
import { heldSends } from "../conversation/held-sends";
import { SendMovedError } from "../conversation/send-request";
import type { RetypeOutcome } from "../doc/editor";
import { ProofDocument } from "../doc/ProofDocument";
import { DocumentRuntime } from "../doc/runtime";
import { issueAsk } from "../inbox/inbox-fixture";
import { pinnedItemMarker } from "../issue/pins";
import { emulateChromiumFocusFixup } from "../issue-page/chromium-focus-fixup";
import { DetailsDrawerShell, detailsDrawerClient } from "../issue-page/details-drawer-fixture";
import { type MarginFill, useFillMarginSlot } from "../issue-page/margin-slot";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { buildIssuePath, buildProjectPath } from "../refs/page-routes";
import { KeymapProvider } from "../shell/KeymapProvider";
import { COMPACT_VIEWPORT_QUERY } from "../shell/useDialog";
import { stoppedWriteNote } from "../writes/keyed-write";
import { Margin } from "./Margin";
import {
  type DocumentBridge,
  MarginProvider,
  marginComposeSendKey,
  useMargin,
} from "./margin-context";
import {
  anchoredAsk,
  comment,
  DESKTOP_WIDTH,
  issue,
  PHONE_WIDTH,
  SelectedItemLabel,
  specArtifact,
  stubDocumentBridge,
  stubViewport,
} from "./margin-fixture";
import { issueMarginCommentsKey } from "./useMarginItems";

pressEachControlAtItsOwnPlace();

beforeAll(async () => {
  await warmMarkdownRenderer();
});

const secondIssue: IssueDetails = {
  ...issue,
  artifacts: [
    {
      ...specArtifact,
      id: "artifact-2",
      issue_key: "CORE-2",
    },
  ],
  key: "CORE-2",
  number: 2,
  primary_artifact_id: "artifact-2",
  title: "Second issue",
};

const unanchoredRootComment: Comment = {
  ...comment,
  anchor: null,
  body: "Issue-level comment.",
  id: "comment-unanchored-root",
};

const unanchoredAsk: Ask = {
  ...anchoredAsk,
  anchor: null,
  id: "ask-unanchored",
  question: "Approve the release?",
};

function askRow(ask: Ask): IssueAskRow {
  return {
    ...ask,
    last_reply: null,
  };
}

type IssueAskCall = Parameters<typeof api.listIssueAsks>;

function seedMarginAsks(client: QueryClient, asks: Ask[]) {
  client.setQueryData(issueDocumentAsksQuery(issue.key, specArtifact.id).queryKey, asks);
}

const emptyAskThread = {
  answers: [],
  claimant: null,
  edits: [],
  followers: [],
  replies: [],
  route: null,
  route_holder: null,
  route_status: null,
  route_status_reason: null,
} satisfies Omit<AskRead, "ask">;

function answerAskThreads(...asks: Ask[]) {
  return spyOn(api, "getAsk").mockImplementation(async (id) => {
    const ask = asks.find((candidate) => candidate.id === id);
    if (ask === undefined) throw new Error(`no fixture ask ${id}`);
    return { ...emptyAskThread, ask };
  });
}

const markComposerAnchor = { artifact: "artifact-1", mark_id: "m-1", quote: "selected" };

function marginAskCard(id: string, section: "needs-you" | "decided"): Promise<HTMLElement> {
  return waitFor(() => {
    const card = document.querySelector<HTMLElement>(
      `[data-margin-item="${id}"][data-margin-section="${section}"]`
    );
    if (card === null) throw new Error(`no ${section} card for ${id}`);
    return card;
  });
}

function MarkComposerProbe(): ReactNode {
  const { composeForMark } = useMargin();
  const [firstOutcome, setFirstOutcome] = useState("idle");
  const [secondOutcome, setSecondOutcome] = useState("idle");

  const compose = (anchor: typeof markComposerAnchor, setOutcome: (outcome: string) => void) => {
    void composeForMark({ anchor, kind: "comment" }).then(
      () => setOutcome("saved"),
      (error: unknown) => setOutcome(error instanceof Error ? error.message : String(error))
    );
  };

  return (
    <>
      <button onClick={() => compose(markComposerAnchor, setFirstOutcome)} type="button">
        Compose first
      </button>
      <button
        onClick={() =>
          compose({ artifact: "artifact-1", mark_id: "m-2", quote: "second" }, setSecondOutcome)
        }
        type="button"
      >
        Compose second
      </button>
      <output aria-label="First composer outcome">{firstOutcome}</output>
      <output aria-label="Second composer outcome">{secondOutcome}</output>
    </>
  );
}

function OpenAskComposerButton(): ReactNode {
  const { composeForMark } = useMargin();

  return (
    <button
      onClick={() => {
        void composeForMark({ anchor: markComposerAnchor, kind: "ask" }).catch(() => {});
      }}
      type="button"
    >
      Open ask composer
    </button>
  );
}

function NavigateToSecondIssue(): ReactNode {
  const navigate = useNavigate();

  return (
    <button
      onClick={() => navigate(buildIssuePath({ key: "CORE-2", kind: "issue" }))}
      type="button"
    >
      Open second issue
    </button>
  );
}

function FocusMarkButton(): ReactNode {
  const { focusItemForMark } = useMargin();

  return (
    <button onClick={() => focusItemForMark("m-1")} type="button">
      Focus mark
    </button>
  );
}

function FilterBlockButton(): ReactNode {
  const { filterToBlock } = useMargin();

  return (
    <button onClick={() => filterToBlock("block-1")} type="button">
      Filter to block
    </button>
  );
}

function LocationLabel(): ReactNode {
  const { pathname } = useLocation();

  return <output aria-label="Current path">{pathname}</output>;
}

test("the margin's tabs are one Tab stop: an arrow key moves between them, and Enter opens the one it reached", async () => {
  const user = userEvent.setup();
  const queryClient = new QueryClient({
    defaultOptions: {
      mutations: { retry: false },
      queries: { retry: false, staleTime: Number.POSITIVE_INFINITY },
    },
  });
  queryClient.setQueryData(["issue", issue.key], issue);
  seedMarginAsks(queryClient, []);
  queryClient.setQueryData(issueAsksQuery(issue.key).queryKey, []);
  queryClient.setQueryData(["user-state"], {});
  queryClient.setQueryData(issueMarginCommentsKey(issue.key, issue.primary_artifact_id), [comment]);
  const restoreMatchMedia = stubViewport(DESKTOP_WIDTH);
  const view = render(
    <MemoryRouter initialEntries={[buildIssuePath({ key: issue.key, kind: "spec" })]}>
      <QueryClientProvider client={queryClient}>
        <MarginProvider>
          <Margin />
        </MarginProvider>
      </QueryClientProvider>
    </MemoryRouter>
  );

  try {
    const card = await screen.findByTestId(`margin-comment-${comment.id}`);
    const comments = screen.getByRole("tab", { name: "Comments" });
    const pinned = screen.getByRole("tab", { name: "Pinned" });
    act(() => comments.focus());

    await user.keyboard("{ArrowRight}");
    expect(pinned).toHaveFocus();
    expect(comments).toHaveAttribute("aria-selected", "true");
    expect(card).toBeInTheDocument();

    await user.keyboard("{Enter}");
    expect(pinned).toHaveAttribute("aria-selected", "true");
    expect(card).not.toBeInTheDocument();
    expect(screen.getByText("No pinned items.")).toBeVisible();

    await user.keyboard("{Home}");
    expect(comments).toHaveFocus();
    await user.keyboard(" ");
    expect(comments).toHaveAttribute("aria-selected", "true");
    await user.tab();
    expect([comments, pinned]).not.toContain(document.activeElement);
  } finally {
    view.unmount();
    restoreMatchMedia();
  }
});

test("Clear filter takes the block filter off and hands the focus on", async () => {
  const user = userEvent.setup();
  const queryClient = new QueryClient({
    defaultOptions: {
      mutations: { retry: false },
      queries: { retry: false, staleTime: Number.POSITIVE_INFINITY },
    },
  });
  queryClient.setQueryData(["issue", issue.key], issue);
  seedMarginAsks(queryClient, []);
  queryClient.setQueryData(["user-state"], {});
  queryClient.setQueryData(issueMarginCommentsKey(issue.key, issue.primary_artifact_id), [comment]);
  const restoreMatchMedia = stubViewport(DESKTOP_WIDTH);
  const stopFocusFixup = emulateChromiumFocusFixup();
  const view = render(
    <MemoryRouter initialEntries={[buildIssuePath({ key: issue.key, kind: "spec" })]}>
      <QueryClientProvider client={queryClient}>
        <MarginProvider>
          <FilterBlockButton />
          <Margin />
        </MarginProvider>
      </QueryClientProvider>
    </MemoryRouter>
  );

  try {
    await screen.findByRole("tab", { name: "Comments" });
    await user.click(screen.getByRole("button", { name: "Filter to block" }));
    const clear = await screen.findByRole("button", { name: "Clear filter" });
    act(() => clear.focus());
    await user.keyboard("{Enter}");
    expect(clear).not.toBeInTheDocument();
    await afterFrameAndTasks();
    expect(screen.getByTestId("margin-sheet")).toContainElement(
      document.activeElement as HTMLElement
    );
  } finally {
    view.unmount();
    stopFocusFixup();
    restoreMatchMedia();
  }
});

test("clicking a document mark opens its thread in the margin and stays on the document", async () => {
  const user = userEvent.setup();
  const queryClient = new QueryClient({
    defaultOptions: {
      mutations: { retry: false },
      queries: { retry: false, staleTime: Number.POSITIVE_INFINITY },
    },
  });
  queryClient.setQueryData(["issue", issue.key], issue);
  seedMarginAsks(queryClient, []);
  queryClient.setQueryData(issueAsksQuery(issue.key).queryKey, []);
  queryClient.setQueryData(["user-state"], {});
  queryClient.setQueryData(issueMarginCommentsKey(issue.key, issue.primary_artifact_id), [comment]);
  const restoreMatchMedia = stubViewport(DESKTOP_WIDTH);
  const specPath = buildIssuePath({ key: issue.key, kind: "spec" });
  const view = render(
    <MemoryRouter initialEntries={[specPath]}>
      <QueryClientProvider client={queryClient}>
        <MarginProvider>
          <FocusMarkButton />
          <SelectedItemLabel />
          <LocationLabel />
          <Margin />
        </MarginProvider>
      </QueryClientProvider>
    </MemoryRouter>
  );

  try {
    await screen.findByTestId(`margin-comment-${comment.id}`);
    await user.click(screen.getByRole("tab", { name: "Pinned" }));
    await user.click(screen.getByRole("button", { name: "Focus mark" }));
    await waitFor(() => {
      expect(screen.getByRole("tab", { name: "Comments" })).toHaveAttribute(
        "aria-selected",
        "true"
      );
      expect(screen.getByTestId(`margin-comment-${comment.id}`)).toHaveAttribute(
        "aria-current",
        "true"
      );
    });
    expect(screen.getByLabelText("Selected margin item").textContent).toBe(comment.id);
    expect(screen.getByLabelText("Current path").textContent).toBe(specPath);
  } finally {
    view.unmount();
    restoreMatchMedia();
  }
});

test("the margin of a document opened at its current name, not its slug, lists that document's comments", async () => {
  const notes = {
    ...specArtifact,
    id: "artifact-notes",
    name: "launch-notes",
    primary: false,
    ref_key: "CORE-1/notes-md",
    slug: "notes-md",
  };
  const notesComment: Comment = {
    ...comment,
    anchor: comment.anchor === null ? null : { ...comment.anchor, artifact_id: notes.id },
    body: "A note on the notes.",
    id: "comment-notes",
  };
  const queryClient = new QueryClient({
    defaultOptions: {
      mutations: { retry: false },
      queries: { retry: false, staleTime: Number.POSITIVE_INFINITY },
    },
  });
  queryClient.setQueryData(["issue", issue.key], {
    ...issue,
    artifacts: [...(issue.artifacts ?? []), notes],
  });
  seedMarginAsks(queryClient, []);
  queryClient.setQueryData(issueDocumentAsksQuery(issue.key, notes.id).queryKey, []);
  queryClient.setQueryData(["user-state"], {});
  queryClient.setQueryData(issueMarginCommentsKey(issue.key, notes.id), [notesComment]);
  const restoreMatchMedia = stubViewport(DESKTOP_WIDTH);
  const view = render(
    <MemoryRouter
      initialEntries={[buildIssuePath({ key: issue.key, kind: "artifact", slug: "launch-notes" })]}
    >
      <QueryClientProvider client={queryClient}>
        <MarginProvider>
          <Margin />
        </MarginProvider>
      </QueryClientProvider>
    </MemoryRouter>
  );

  try {
    await screen.findByTestId(`margin-comment-${notesComment.id}`);
    expect(screen.queryByTestId(`margin-comment-${comment.id}`)).toBeNull();
  } finally {
    view.unmount();
    restoreMatchMedia();
  }
});

test("focusItemForMark opens the matching thread in the compact sheet", async () => {
  const user = userEvent.setup();
  const queryClient = new QueryClient({
    defaultOptions: {
      mutations: { retry: false },
      queries: { retry: false, staleTime: Number.POSITIVE_INFINITY },
    },
  });
  queryClient.setQueryData(["issue", issue.key], issue);
  seedMarginAsks(queryClient, []);
  queryClient.setQueryData(["user-state"], {});
  queryClient.setQueryData(issueMarginCommentsKey(issue.key, issue.primary_artifact_id), [comment]);
  const restoreMatchMedia = stubViewport(PHONE_WIDTH);
  const view = render(
    <MemoryRouter initialEntries={[buildIssuePath({ key: issue.key, kind: "issue" })]}>
      <QueryClientProvider client={queryClient}>
        <MarginProvider>
          <FocusMarkButton />
          <Margin />
        </MarginProvider>
      </QueryClientProvider>
    </MemoryRouter>
  );

  try {
    const card = await screen.findByTestId(`margin-comment-${comment.id}`);
    await user.click(screen.getByRole("button", { name: "Focus mark" }));
    await waitFor(() => {
      const phoneThread = screen.queryByRole("dialog", { name: "Thread" });
      const focusedCard =
        phoneThread === null
          ? card
          : within(phoneThread).getByTestId(`margin-comment-${comment.id}`);
      expect(focusedCard).toHaveAttribute("aria-current", "true");
      expect(screen.getByTestId("margin-sheet")).toHaveAttribute("data-expanded", "true");
    });
  } finally {
    view.unmount();
    restoreMatchMedia();
  }
});

test("the phone's Review button counts each open suggestion beside the open asks, and its name says so", async () => {
  const queryClient = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
  });
  const suggested: Comment = {
    ...comment,
    anchor: { ...comment.anchor, mark_id: "m-3" } as Comment["anchor"],
    body: "Suggested replacement.",
    id: "comment-suggested",
    suggestion: { accepted: null, replace_with: "red" },
  };
  const rejected: Comment = {
    ...suggested,
    id: "comment-rejected",
    resolved: true,
    resolved_at: "2026-09-09T00:01:00Z",
    resolved_by: { id: "alice", kind: "user" },
    suggestion: { accepted: false, replace_with: "blue" },
  };
  queryClient.setQueryData(["issue", issue.key], issue);
  seedMarginAsks(queryClient, [anchoredAsk]);
  queryClient.setQueryData(["user-state"], {});
  queryClient.setQueryData(issueMarginCommentsKey(issue.key, issue.primary_artifact_id), [
    comment,
    suggested,
    rejected,
  ]);
  const getAsk = answerAskThreads(anchoredAsk);
  const restoreMatchMedia = stubViewport(PHONE_WIDTH);
  const view = render(
    <MemoryRouter initialEntries={[buildIssuePath({ key: issue.key, kind: "issue" })]}>
      <QueryClientProvider client={queryClient}>
        <MarginProvider>
          <Margin />
        </MarginProvider>
      </QueryClientProvider>
    </MemoryRouter>
  );

  try {
    const toggle = await screen.findByRole("button", { name: /review panel/ });
    await waitFor(() =>
      expect(toggle).toHaveAccessibleName("Open review panel (1 open ask, 1 open suggestion)")
    );
    expect(toggle).toHaveTextContent("Review (2)");
  } finally {
    view.unmount();
    restoreMatchMedia();
    getAsk.mockRestore();
  }
});

test("Margin hides an open ask composer when its issue closes", async () => {
  const user = userEvent.setup();
  const queryClient = new QueryClient({
    defaultOptions: {
      mutations: { retry: false },
      queries: { retry: false, staleTime: Number.POSITIVE_INFINITY },
    },
  });
  queryClient.setQueryData(["issue", issue.key], issue);
  seedMarginAsks(queryClient, []);
  queryClient.setQueryData(["user-state"], {});
  queryClient.setQueryData(issueMarginCommentsKey(issue.key, issue.primary_artifact_id), []);

  const view = render(
    <MemoryRouter initialEntries={[buildIssuePath({ key: "CORE-1", kind: "issue" })]}>
      <QueryClientProvider client={queryClient}>
        <MarginProvider>
          <OpenAskComposerButton />
          <Margin />
        </MarginProvider>
      </QueryClientProvider>
    </MemoryRouter>
  );

  try {
    await screen.findByText("No comments, asks, or suggestions on this document.");
    await user.click(screen.getByRole("button", { name: "Open ask composer" }));
    await screen.findByRole("form", { name: "Comment composer" });

    act(() => {
      queryClient.setQueryData(["issue", issue.key], {
        ...issue,
        closed_at: "2026-09-09T01:00:00Z",
      });
    });

    await waitFor(() =>
      expect(screen.queryByRole("form", { name: "Comment composer" })).not.toBeInTheDocument()
    );
  } finally {
    view.unmount();
  }
});

test("Margin keeps an open comment composer when its issue closes, and it sends", async () => {
  const user = userEvent.setup();
  const queryClient = new QueryClient({
    defaultOptions: {
      mutations: { retry: false },
      queries: { retry: false, staleTime: Number.POSITIVE_INFINITY },
    },
  });
  queryClient.setQueryData(["issue", issue.key], issue);
  seedMarginAsks(queryClient, []);
  queryClient.setQueryData(["user-state"], {});
  queryClient.setQueryData(issueMarginCommentsKey(issue.key, issue.primary_artifact_id), []);
  const createComment = spyOn(api, "createComment").mockResolvedValue(undefined as never);
  const getIssue = spyOn(api, "getIssue").mockResolvedValue({
    ...issue,
    closed_at: "2026-09-09T01:00:00Z",
  });
  const listComments = spyOn(api, "listCommentThreads").mockResolvedValue(commentThreadPage([]));
  const view = render(
    <MemoryRouter initialEntries={[buildIssuePath({ key: issue.key, kind: "issue" })]}>
      <QueryClientProvider client={queryClient}>
        <MarginProvider>
          <MarkComposerProbe />
          <Margin />
        </MarginProvider>
      </QueryClientProvider>
    </MemoryRouter>
  );

  try {
    await user.click(screen.getByRole("button", { name: "Compose first" }));
    const open = await screen.findByRole("form", { name: "Comment composer" });
    expect(within(open).getByRole("button", { name: "Suggest" })).toBeTruthy();
    act(() => {
      queryClient.setQueryData(["issue", issue.key], {
        ...issue,
        closed_at: "2026-09-09T01:00:00Z",
      });
    });
    await waitFor(() => expect(screen.queryByRole("button", { name: "Suggest" })).toBeNull());
    const composer = screen.getByRole("form", { name: "Comment composer" });
    expect(within(composer).queryByRole("button", { name: "Ask" })).toBeNull();
    await user.click(within(composer).getByLabelText("Comment"));
    await user.paste("closed");
    await user.click(within(composer).getByRole("button", { name: "Send" }));

    await waitFor(() => {
      expect(screen.getByLabelText("First composer outcome").textContent).toBe("saved");
      expect(createComment).toHaveBeenCalledTimes(1);
    });
  } finally {
    view.unmount();
    createComment.mockRestore();
    getIssue.mockRestore();
    listComments.mockRestore();
  }
});

test("Margin hides an open composer when navigating to a different artifact", async () => {
  const user = userEvent.setup();
  const queryClient = new QueryClient({
    defaultOptions: { mutations: { retry: false }, queries: { retry: false } },
  });
  queryClient.setQueryData(["issue", issue.key], issue);
  queryClient.setQueryData(["issue", secondIssue.key], secondIssue);
  const getIssue = spyOn(api, "getIssue").mockImplementation(async (key) =>
    key === "CORE-2" ? secondIssue : issue
  );
  const listIssueAsks = spyOn(api, "listIssueAsks").mockResolvedValue([]);
  const getMyState = spyOn(api, "getMyState").mockResolvedValue({});
  const listComments = spyOn(api, "listCommentThreads").mockResolvedValue(commentThreadPage([]));

  const view = render(
    <MemoryRouter initialEntries={[buildIssuePath({ key: "CORE-1", kind: "issue" })]}>
      <QueryClientProvider client={queryClient}>
        <MarginProvider>
          <OpenAskComposerButton />
          <NavigateToSecondIssue />
          <Margin />
        </MarginProvider>
      </QueryClientProvider>
    </MemoryRouter>
  );

  try {
    await screen.findByText("No comments, asks, or suggestions on this document.");
    await user.click(screen.getByRole("button", { name: "Open ask composer" }));
    await screen.findByRole("form", { name: "Comment composer" });
    await user.click(screen.getByText("Open second issue"));

    await waitFor(() =>
      expect(screen.queryByRole("form", { name: "Comment composer" })).not.toBeInTheDocument()
    );
  } finally {
    view.unmount();
    getIssue.mockRestore();
    listIssueAsks.mockRestore();
    getMyState.mockRestore();
    listComments.mockRestore();
  }
});

test("Margin surfaces and retries a failed read of the document's asks", async () => {
  const user = userEvent.setup();
  const queryClient = new DispatchQueryClient({
    defaultOptions: {
      mutations: { retry: false },
      queries: { retry: false, staleTime: Number.POSITIVE_INFINITY },
    },
  });
  queryClient.setQueryData(["issue", issue.key], issue);
  queryClient.setQueryData(["user-state"], {});
  queryClient.setQueryData(issueMarginCommentsKey(issue.key, issue.primary_artifact_id), [comment]);
  const getAsk = answerAskThreads(anchoredAsk);
  const listIssueAsks = spyOn(api, "listIssueAsks")
    .mockRejectedValueOnce(new Error("offline"))
    .mockResolvedValue([askRow(anchoredAsk)]);
  const view = render(
    <MemoryRouter initialEntries={[buildIssuePath({ key: "CORE-1", kind: "issue" })]}>
      <QueryClientProvider client={queryClient}>
        <MarginProvider>
          <Margin />
        </MarginProvider>
      </QueryClientProvider>
    </MemoryRouter>
  );

  try {
    const alert = await screen.findByRole("alert");
    expect(alert).toHaveTextContent("Could not load this document's asks.");
    await user.click(screen.getByRole("button", { name: "Retry" }));
    expect(await marginAskCard(anchoredAsk.id, "needs-you")).toBeVisible();
    expect(alert).not.toBeInTheDocument();
    expect(listIssueAsks.mock.calls).toEqual([
      [issue.key, "all", specArtifact.id, true],
      [issue.key, "all", specArtifact.id, true],
    ]);
  } finally {
    view.unmount();
    listIssueAsks.mockRestore();
    getAsk.mockRestore();
  }
});

test("Margin puts an unanchored open ask under Needs you and sends its answer", async () => {
  const user = userEvent.setup();
  const queryClient = new QueryClient({
    defaultOptions: {
      mutations: { retry: false },
      queries: { retry: false, staleTime: Number.POSITIVE_INFINITY },
    },
  });
  const answeredAsk: Ask = {
    ...unanchoredAsk,
    answer: {
      at: "2026-09-10T00:01:00Z",
      selected: ["Ship"],
      text: null,
      user: "alice",
    },
    state: "answered",
  };
  queryClient.setQueryData(["issue", issue.key], issue);
  seedMarginAsks(queryClient, [askRow(unanchoredAsk)]);
  queryClient.setQueryData(["user-state"], {});
  queryClient.setQueryData(issueMarginCommentsKey(issue.key, issue.primary_artifact_id), []);
  const getAsk = answerAskThreads(unanchoredAsk);
  const getIssue = spyOn(api, "getIssue").mockResolvedValue(issue);
  const listIssueAsks = spyOn(api, "listIssueAsks").mockResolvedValue([askRow(answeredAsk)]);
  const answerAsk = answerAskAnswers().mockResolvedValue(answeredAsk);
  const view = render(
    <MemoryRouter initialEntries={[buildIssuePath({ key: issue.key, kind: "issue" })]}>
      <QueryClientProvider client={queryClient}>
        <MarginProvider>
          <Margin />
        </MarginProvider>
      </QueryClientProvider>
    </MemoryRouter>
  );

  try {
    expect(await screen.findByRole("heading", { name: "Needs you" })).toBeTruthy();
    const needsYou = await marginAskCard(unanchoredAsk.id, "needs-you");
    expect(await within(needsYou).findByText(unanchoredAsk.question)).toBeTruthy();
    expect(within(needsYou).getAllByRole("time")).toHaveLength(1);
    expect(within(needsYou).getByLabelText("Ask a question back")).toBeInTheDocument();
    expect(
      within(needsYou).queryByText("Add a note or answer in your own words", { exact: true })
    ).not.toBeInTheDocument();
    const shipOption = await within(needsYou).findByRole("radio", { name: "Ship" });
    await user.click(shipOption);
    expect((shipOption as HTMLInputElement).checked).toBe(true);
    await user.click(within(needsYou).getByRole("button", { name: "Answer" }));
    await waitFor(() =>
      expect(answerAsk).toHaveBeenCalledWith(
        unanchoredAsk.id,
        {
          selected: ["Ship"],
          expected_edited_at: null,
        },
        keyedAttempt
      )
    );
  } finally {
    view.unmount();
    answerAsk.mockRestore();
    getAsk.mockRestore();
    getIssue.mockRestore();
    listIssueAsks.mockRestore();
  }
});

test("Margin shows a visible High urgency cue only on the high-urgency ask under Needs you", async () => {
  const highAsk: Ask = {
    ...unanchoredAsk,
    id: "ask-high-urgency",
    question: "Can we stop the rollout?",
    urgency: "high",
  };
  const mediumAsk: Ask = { ...unanchoredAsk, urgency: "med" };
  const queryClient = marginQueryClient();
  queryClient.setQueryData(["issue", issue.key], issue);
  queryClient.setQueryData(["user-state"], {});
  queryClient.setQueryData(issueMarginCommentsKey(issue.key, issue.primary_artifact_id), []);
  const getAsk = answerAskThreads(highAsk, mediumAsk);
  const listIssueAsks = spyOn(api, "listIssueAsks").mockResolvedValue([
    askRow(highAsk),
    askRow(mediumAsk),
  ]);
  const view = render(
    <MemoryRouter initialEntries={[buildIssuePath({ key: issue.key, kind: "issue" })]}>
      <QueryClientProvider client={queryClient}>
        <MarginProvider>
          <Margin />
        </MarginProvider>
      </QueryClientProvider>
    </MemoryRouter>
  );

  try {
    expect(await screen.findByRole("heading", { name: "Needs you" })).toBeVisible();
    const mediumCard = within(await marginAskCard(mediumAsk.id, "needs-you")).getByRole("article");
    const highCard = within(await marginAskCard(highAsk.id, "needs-you")).getByRole("article");
    expect(mediumCard).toBeVisible();
    expect(within(mediumCard).queryByText("High", { exact: true })).not.toBeInTheDocument();
    expect(within(highCard).getByText("High", { exact: true })).toBeVisible();
  } finally {
    view.unmount();
    listIssueAsks.mockRestore();
    getAsk.mockRestore();
  }
});

function OpenConversationTab(): ReactNode {
  const navigate = useNavigate();
  return (
    <button
      onClick={() => navigate(buildIssuePath({ key: issue.key, kind: "conversation" }))}
      type="button"
    >
      Open the Conversation tab
    </button>
  );
}

test("a change of an issue's tab keeps the shown document's ask read and its Needs you card", async () => {
  const user = userEvent.setup();
  const queryClient = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
  });
  queryClient.setQueryData(["issue", issue.key], issue);
  queryClient.setQueryData(["user-state"], {});
  queryClient.setQueryData(whoAmIQuery().queryKey, {
    event_head: "0",
    kind: "user",
    login: "alice",
  });
  queryClient.setQueryData(issueMarginCommentsKey(issue.key, issue.primary_artifact_id), []);
  const getAsk = answerAskThreads(unanchoredAsk);
  const getIssue = spyOn(api, "getIssue").mockResolvedValue(issue);
  const listIssueAsks = spyOn(api, "listIssueAsks").mockResolvedValue([askRow(unanchoredAsk)]);
  const specRead: IssueAskCall = [issue.key, "all", specArtifact.id, true];
  const view = render(
    <MemoryRouter initialEntries={[buildIssuePath({ key: issue.key, kind: "issue" })]}>
      <QueryClientProvider client={queryClient}>
        <MarginProvider>
          <OpenConversationTab />
          <LocationLabel />
          <Margin />
        </MarginProvider>
      </QueryClientProvider>
    </MemoryRouter>
  );
  try {
    const card = await marginAskCard(unanchoredAsk.id, "needs-you");
    expect(card).toBeVisible();
    expect(listIssueAsks.mock.calls).toEqual([specRead]);
    await user.click(screen.getByRole("button", { name: "Open the Conversation tab" }));
    expect(screen.getByLabelText("Current path").textContent).toBe(
      buildIssuePath({ key: issue.key, kind: "conversation" })
    );
    await act(async () => {});
    expect(await marginAskCard(unanchoredAsk.id, "needs-you")).toBe(card);
    expect(card).toBeVisible();
    expect(listIssueAsks.mock.calls).toEqual([specRead]);
  } finally {
    view.unmount();
    getAsk.mockRestore();
    getIssue.mockRestore();
    listIssueAsks.mockRestore();
  }
});

test("an open question stays in Needs you while the asks of another document of the issue are read", async () => {
  const user = userEvent.setup();
  const notes = {
    ...specArtifact,
    id: "artifact-notes",
    name: "launch-notes.md",
    primary: false,
    ref_key: "CORE-1/launch-notes",
    slug: "launch-notes",
  };
  const queryClient = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
  });
  queryClient.setQueryData(["issue", issue.key], { ...issue, artifacts: [specArtifact, notes] });
  seedMarginAsks(queryClient, [askRow(unanchoredAsk)]);
  const notesKey = issueDocumentAsksQuery(issue.key, notes.id).queryKey;
  queryClient.setQueryData(notesKey, [askRow(unanchoredAsk)]);
  await queryClient.invalidateQueries({ exact: true, queryKey: notesKey, refetchType: "none" });
  queryClient.setQueryData(["user-state"], {});
  for (const document of [specArtifact, notes]) {
    queryClient.setQueryData(issueMarginCommentsKey(issue.key, document.id), []);
  }
  const getAsk = answerAskThreads(unanchoredAsk);
  const notesAsks = Promise.withResolvers<IssueAskRow[]>();
  const listIssueAsks = spyOn(api, "listIssueAsks").mockReturnValue(notesAsks.promise);
  const view = render(
    <MemoryRouter initialEntries={[buildIssuePath({ key: issue.key, kind: "issue" })]}>
      <QueryClientProvider client={queryClient}>
        <MarginProvider>
          <Link to={buildIssuePath({ key: issue.key, kind: "artifact", slug: notes.slug })}>
            Open the notes
          </Link>
          <Margin />
        </MarginProvider>
      </QueryClientProvider>
    </MemoryRouter>
  );
  try {
    const card = await marginAskCard(unanchoredAsk.id, "needs-you");
    expect(card).toBeVisible();
    await user.click(screen.getByRole("link", { name: "Open the notes" }));
    await waitFor(() =>
      expect(listIssueAsks.mock.calls).toEqual([[issue.key, "all", notes.id, true]])
    );
    expect(await marginAskCard(unanchoredAsk.id, "needs-you")).toBe(card);
    expect(card).toBeVisible();
  } finally {
    notesAsks.resolve([askRow(unanchoredAsk)]);
    view.unmount();
    getAsk.mockRestore();
    listIssueAsks.mockRestore();
  }
});

test("Margin's Needs you card keeps Dispatch's form refusal of Approve through its redraw, with Request changes picked and the reason filled", async () => {
  const user = userEvent.setup();
  const queryClient = new QueryClient({
    defaultOptions: {
      mutations: { retry: false },
      queries: { retry: false, staleTime: Number.POSITIVE_INFINITY },
    },
  });
  const approval = issueAsk({
    ...unanchoredAsk,
    id: "ask-approval",
    kind: "approval",
    options: [{ label: "Approve" }, { label: "Request changes" }],
    question: "Approve spec.md (version 12)?",
  });
  queryClient.setQueryData(["issue", issue.key], issue);
  seedMarginAsks(queryClient, [askRow(approval)]);
  queryClient.setQueryData(["user-state"], {});
  queryClient.setQueryData(issueMarginCommentsKey(issue.key, issue.primary_artifact_id), []);
  const getAsk = answerAskThreads(approval);
  const getIssue = spyOn(api, "getIssue").mockResolvedValue(issue);
  const listIssueAsks = spyOn(api, "listIssueAsks").mockResolvedValue([askRow(approval)]);
  const answerAsk = answerAskAnswers().mockRejectedValue(specFormRefusal());
  const view = render(
    <MemoryRouter initialEntries={[buildIssuePath({ key: issue.key, kind: "issue" })]}>
      <QueryClientProvider client={queryClient}>
        <MarginProvider>
          <Margin />
        </MarginProvider>
      </QueryClientProvider>
    </MemoryRouter>
  );

  try {
    const before = await marginAskCard(approval.id, "needs-you");
    await user.click(await within(before).findByRole("radio", { name: "Approve" }));
    await user.click(within(before).getByRole("button", { name: "Answer" }));
    await waitFor(() => expect(answerAsk).toHaveBeenCalledTimes(1));

    const card = await marginAskCard(approval.id, "needs-you");
    const alert = await within(card).findByRole("alert");
    expect(alert.textContent).toBe(
      specFormRefusalBody.error.replace(
        "To send these findings to the author, choose Request changes.",
        "To send these findings to the author, choose Answer."
      )
    );
    expect(
      (within(card).getByRole("radio", { name: "Request changes" }) as HTMLInputElement).checked
    ).toBe(true);
    expect((within(card).getByLabelText("Reason (required)") as HTMLTextAreaElement).value).toBe(
      specFormRefusalBody.changes_reason
    );
    await waitFor(() => expect(within(card).getByRole("button", { name: "Answer" })).toHaveFocus());
  } finally {
    view.unmount();
    answerAsk.mockRestore();
    getAsk.mockRestore();
    getIssue.mockRestore();
    listIssueAsks.mockRestore();
  }
});

test("Margin moves an answered anchored ask out of Needs you in place, without the live event feed", async () => {
  const user = userEvent.setup();
  const queryClient = new DispatchQueryClient({
    defaultOptions: {
      mutations: { retry: false },
      queries: { retry: false, staleTime: Number.POSITIVE_INFINITY },
    },
  });
  const answeredAsk: Ask = {
    ...anchoredAsk,
    answer: {
      at: "2026-09-10T00:01:00Z",
      selected: ["Ship"],
      text: null,
      user: "alice",
    },
    state: "answered",
  };
  queryClient.setQueryData(["issue", issue.key], issue);
  const specAsks = issueDocumentAsksQuery(issue.key, specArtifact.id).queryKey;
  queryClient.setQueryData(specAsks, [askRow(anchoredAsk)]);
  queryClient.setQueryData(["user-state"], {});
  queryClient.setQueryData(issueMarginCommentsKey(issue.key, issue.primary_artifact_id), []);
  const answerAsk = answerAskAnswers().mockResolvedValue(answeredAsk);
  const refetched = Promise.withResolvers<IssueAskRow[]>();
  const getAsk = answerAskThreads(anchoredAsk);
  const getIssue = spyOn(api, "getIssue").mockResolvedValue(issue);
  const listIssueAsks = spyOn(api, "listIssueAsks").mockReturnValue(refetched.promise);
  const view = render(
    <MemoryRouter initialEntries={[buildIssuePath({ key: issue.key, kind: "issue" })]}>
      <QueryClientProvider client={queryClient}>
        <MarginProvider>
          <Margin />
        </MarginProvider>
      </QueryClientProvider>
    </MemoryRouter>
  );

  try {
    const needsYou = await marginAskCard(anchoredAsk.id, "needs-you");
    expect(needsYou).toBeVisible();
    await user.click(await within(needsYou).findByRole("radio", { name: "Ship" }));
    await user.click(within(needsYou).getByRole("button", { name: "Answer" }));
    await waitFor(() =>
      expect(answerAsk).toHaveBeenCalledWith(
        anchoredAsk.id,
        {
          selected: ["Ship"],
          expected_edited_at: null,
        },
        keyedAttempt
      )
    );
    await waitFor(() =>
      expect(listIssueAsks.mock.calls).toEqual([[issue.key, "all", specArtifact.id, true]])
    );
    const answered = await within(needsYou).findByTestId(`ask-${anchoredAsk.id}`);
    await waitFor(() => expect(answered).toHaveTextContent("Answered by alice"));

    await act(async () => refetched.resolve([askRow(answeredAsk)]));
    await waitFor(() =>
      expect(screen.queryByRole("heading", { name: "Needs you" })).not.toBeInTheDocument()
    );
    expect(screen.getByRole("button", { name: "Open review panel (0 open asks)" })).toBeTruthy();
    const decided = await marginAskCard(anchoredAsk.id, "decided");
    expect(decided).toBe(needsYou);
    expect(decided).toBeVisible();
    expect(within(decided).getByTestId(`ask-${anchoredAsk.id}`)).toBe(answered);
  } finally {
    refetched.resolve([askRow(answeredAsk)]);
    view.unmount();
    answerAsk.mockRestore();
    listIssueAsks.mockRestore();
    getAsk.mockRestore();
    getIssue.mockRestore();
  }
});

function BackToPreviousDocument() {
  const navigate = useNavigate();
  return (
    <button onClick={() => navigate(-1)} type="button">
      Back
    </button>
  );
}

test("an answered question anchored to the previous document stays out when Back shows cached notes", async () => {
  const user = userEvent.setup();
  const notes = {
    ...specArtifact,
    id: "artifact-notes",
    name: "notes.md",
    primary: false,
    ref_key: "CORE-1/notes-md",
    slug: "notes-md",
  };
  if (anchoredAsk.anchor === null) throw new Error("The question needs a document anchor.");
  const question = { ...anchoredAsk, anchor: { ...anchoredAsk.anchor, artifact_id: notes.id } };
  const answered: Ask = {
    ...question,
    answer: { at: "2026-09-10T00:01:00Z", selected: ["Ship"], text: null, user: "alice" },
    state: "answered",
  };
  const issueWithNotes = { ...issue, artifacts: [specArtifact, notes] };
  const notesPath = buildIssuePath({ key: issue.key, kind: "artifact", slug: notes.slug });
  const notesAsks = issueDocumentAsksQuery(issue.key, notes.id).queryKey;
  const queryClient = new DispatchQueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
  });
  queryClient.setQueryData(["issue", issue.key], issueWithNotes);
  const cachedRows = [askRow(question), askRow(unanchoredAsk)];
  seedMarginAsks(queryClient, cachedRows);
  queryClient.setQueryData(notesAsks, cachedRows);
  queryClient.setQueryData(["user-state"], {});
  for (const { id } of issueWithNotes.artifacts) {
    queryClient.setQueryData(issueMarginCommentsKey(issue.key, id), []);
  }
  const getAsk = answerAskThreads(question, unanchoredAsk);
  const getIssue = spyOn(api, "getIssue").mockResolvedValue(issueWithNotes);
  const answerAsk = answerAskAnswers().mockResolvedValue(answered);
  const notesRead = Promise.withResolvers<IssueAskRow[]>();
  const specRead = Promise.withResolvers<IssueAskRow[]>();
  const listIssueAsks = spyOn(api, "listIssueAsks").mockImplementation((_key, _state, document) =>
    document === notes.id ? notesRead.promise : specRead.promise
  );
  const view = render(
    <MemoryRouter
      initialEntries={[notesPath, buildIssuePath({ key: issue.key, kind: "issue" })]}
      initialIndex={1}
    >
      <QueryClientProvider client={queryClient}>
        <MarginProvider>
          <BackToPreviousDocument />
          <LocationLabel />
          <Margin />
        </MarginProvider>
      </QueryClientProvider>
    </MemoryRouter>
  );
  const needsYou = () =>
    document.querySelector(`[data-margin-item="${question.id}"][data-margin-section="needs-you"]`);
  try {
    const card = await marginAskCard(question.id, "needs-you");
    await user.click(await within(card).findByRole("radio", { name: "Ship" }));
    expect(listIssueAsks).not.toHaveBeenCalled();
    await user.click(within(card).getByRole("button", { name: /^Answer$/ }));
    await waitFor(() => expect(answerAsk).toHaveBeenCalled());
    await waitFor(() => expect(queryClient.isMutating()).toBe(0));
    expect(listIssueAsks.mock.calls).toEqual([[issue.key, "all", specArtifact.id, true]]);
    await waitFor(() => expect(needsYou()).toBeNull());
    await user.click(screen.getByRole("button", { name: "Back" }));
    expect(screen.getByLabelText("Current path").textContent).toBe(notesPath);
    await waitFor(() =>
      expect(listIssueAsks.mock.calls).toEqual([
        [issue.key, "all", specArtifact.id, true],
        [issue.key, "all", notes.id, true],
      ])
    );
    expect(queryClient.getQueryData<IssueAskRow[]>(notesAsks)).toEqual(cachedRows);
    expect(await marginAskCard(unanchoredAsk.id, "needs-you")).toBeVisible();
    expect(needsYou()).toBeNull();
    await act(async () => notesRead.reject(new Error("Cannot read notes asks")));
    expect(await screen.findByRole("alert")).toHaveTextContent(
      "Could not load this document's asks."
    );
    expect(queryClient.getQueryState(notesAsks)?.status).toBe("error");
    expect(needsYou()).toBeNull();
    expect(await marginAskCard(unanchoredAsk.id, "needs-you")).toBeVisible();
  } finally {
    notesRead.resolve([askRow(answered), askRow(unanchoredAsk)]);
    specRead.resolve([askRow(unanchoredAsk)]);
    view.unmount();
    for (const spy of [getAsk, getIssue, answerAsk, listIssueAsks]) spy.mockRestore();
  }
});

test("Pinned counts a newly open ask through an overlapping read and drops it after a later read omits it", async () => {
  const user = userEvent.setup();
  const client = new DispatchQueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
  });
  const pending = {
    ...unanchoredAsk,
    id: "ask-opened-later",
    question: "Who publishes the notes?",
  };
  const specAsks = issueDocumentAsksQuery(issue.key, specArtifact.id).queryKey;
  const wholeAsks = issueAsksQuery(issue.key).queryKey;
  const initialRows = [askRow(unanchoredAsk)];
  const wholeRows = [...initialRows, askRow(pending)];
  client.setQueryData(["issue", issue.key], issue);
  client.setQueryData(specAsks, initialRows);
  client.setQueryData(["user-state"], {});
  client.setQueryData(issueMarginCommentsKey(issue.key, specArtifact.id), []);
  const getAsk = answerAskThreads(unanchoredAsk, pending);
  const wholeRead = Promise.withResolvers<IssueAskRow[]>();
  const overlappingRead = Promise.withResolvers<IssueAskRow[]>();
  const laterRead = Promise.withResolvers<IssueAskRow[]>();
  const lists = spyOn(api, "listIssueAsks")
    .mockReturnValueOnce(wholeRead.promise)
    .mockReturnValueOnce(overlappingRead.promise)
    .mockReturnValueOnce(laterRead.promise);
  const restoreViewport = stubViewport(COMPACT_WIDTH);
  const view = render(
    <MemoryRouter initialEntries={[buildIssuePath({ key: issue.key, kind: "issue" })]}>
      <QueryClientProvider client={client}>
        <MarginProvider>
          <Margin />
        </MarginProvider>
      </QueryClientProvider>
    </MemoryRouter>
  );
  const fullCall: IssueAskCall = [issue.key, "all"];
  const scopedCall: IssueAskCall = [issue.key, "all", specArtifact.id, true];
  try {
    await user.click(await screen.findByRole("button", { name: "Open review panel (1 open ask)" }));
    expect(await marginAskCard(unanchoredAsk.id, "needs-you")).toBeVisible();
    await user.click(screen.getByRole("tab", { name: "Pinned" }));
    await waitFor(() => expect(lists.mock.calls).toEqual([fullCall]));

    act(() => void client.refetchQueries({ exact: true, queryKey: specAsks }));
    await waitFor(() => expect(lists.mock.calls).toEqual([fullCall, scopedCall]));
    await act(async () => wholeRead.resolve(wholeRows));
    const twoOpen = await screen.findByRole("button", { name: "Close review panel (2 open asks)" });
    expect(twoOpen).toBeVisible();

    await act(async () => {
      overlappingRead.resolve(initialRows);
      await overlappingRead.promise;
      await nextFrame();
    });
    const wholeTiming = client.askListReadTime(wholeAsks);
    const overlappingTiming = client.askListReadTime(specAsks);
    if (wholeTiming === undefined || overlappingTiming === undefined) {
      throw new Error("The overlapping reads have not landed");
    }
    expect(overlappingTiming.startedOrder).toBeGreaterThan(wholeTiming.startedOrder);
    expect(overlappingTiming.startedOrder).toBeLessThan(wholeTiming.landedOrder);
    expect(twoOpen).toHaveAccessibleName("Close review panel (2 open asks)");

    const wholeLandedAt = wholeTiming.landedAt;
    await act(async () => {
      const now = spyOn(Date, "now").mockReturnValue(wholeLandedAt);
      let read: Promise<void>;
      try {
        read = client.refetchQueries({ exact: true, queryKey: specAsks });
      } finally {
        now.mockRestore();
      }
      laterRead.resolve(initialRows);
      await read;
    });
    expect(lists.mock.calls).toEqual([fullCall, scopedCall, scopedCall]);
    expect(client.askListReadTime(specAsks)?.startedAt).toBe(wholeLandedAt);
    expect(
      await screen.findByRole("button", { name: "Close review panel (1 open ask)" })
    ).toBeVisible();

    await user.click(screen.getByRole("tab", { name: "Comments" }));
    expect(await marginAskCard(unanchoredAsk.id, "needs-you")).toBeVisible();
    expect(screen.queryByTestId(`ask-${pending.id}`)).not.toBeInTheDocument();
  } finally {
    wholeRead.resolve(wholeRows);
    overlappingRead.resolve(initialRows);
    laterRead.resolve(initialRows);
    view.unmount();
    client.clear();
    lists.mockRestore();
    getAsk.mockRestore();
    restoreViewport();
  }
});

test("Pinned keeps an externally answered ask out of the count when an overlapping whole issue read lists it open", async () => {
  const user = userEvent.setup();
  const client = new DispatchQueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
  });
  const answered: Ask = {
    ...anchoredAsk,
    answer: { at: "2026-09-10T00:01:00Z", selected: ["Ship"], text: null, user: "bob" },
    state: "answered",
  };
  const pending = { ...unanchoredAsk, id: "unrelated-pending" };
  const specAsks = issueDocumentAsksQuery(issue.key, specArtifact.id).queryKey;
  const wholeAsks = issueAsksQuery(issue.key).queryKey;
  const staleRows = [askRow(anchoredAsk), askRow(pending)];
  const freshRows = [askRow(answered), askRow(pending)];
  client.setQueryData(["issue", issue.key], issue);
  client.setQueryData(specAsks, staleRows);
  client.setQueryData(["user-state"], {});
  client.setQueryData(issueMarginCommentsKey(issue.key, specArtifact.id), []);
  const restoreViewport = stubViewport(COMPACT_WIDTH);
  const getAsk = answerAskThreads(anchoredAsk, pending);
  const spec = Promise.withResolvers<IssueAskRow[]>();
  const whole = Promise.withResolvers<IssueAskRow[]>();
  const lists = spyOn(api, "listIssueAsks")
    .mockReturnValueOnce(spec.promise)
    .mockReturnValueOnce(whole.promise);
  const view = render(
    <MemoryRouter initialEntries={[buildIssuePath({ key: issue.key, kind: "issue" })]}>
      <QueryClientProvider client={client}>
        <MarginProvider>
          <Margin />
        </MarginProvider>
      </QueryClientProvider>
    </MemoryRouter>
  );
  try {
    await user.click(
      await screen.findByRole("button", { name: "Open review panel (2 open asks)" })
    );
    expect(await marginAskCard(anchoredAsk.id, "needs-you")).toBeVisible();
    const pendingCard = await marginAskCard(pending.id, "needs-you");
    await user.click(await within(pendingCard).findByRole("radio", { name: "Ship" }));
    act(() => void client.refetchQueries({ exact: true, queryKey: specAsks }));
    const scopedCall: IssueAskCall = [issue.key, "all", specArtifact.id, true];
    await waitFor(() => expect(lists.mock.calls).toEqual([scopedCall]));
    await user.click(screen.getByRole("tab", { name: "Pinned" }));
    await waitFor(() => expect(lists.mock.calls).toEqual([scopedCall, [issue.key, "all"]]));

    await act(async () => spec.resolve(freshRows));
    const oneOpen = await screen.findByRole("button", { name: "Close review panel (1 open ask)" });
    expect(oneOpen).toBeVisible();

    await act(async () => whole.resolve(staleRows));
    await waitFor(() => {
      expect(client.getQueryData<IssueAskRow[]>(specAsks)).toEqual(freshRows);
      expect(client.getQueryData<IssueAskRow[]>(wholeAsks)).toEqual(staleRows);
    });
    await act(nextFrame);
    expect(oneOpen).toHaveAccessibleName("Close review panel (1 open ask)");

    await user.click(screen.getByRole("tab", { name: "Comments" }));
    const decided = await marginAskCard(anchoredAsk.id, "decided");
    expect(decided).toBeVisible();
    await waitFor(() => expect(decided).toHaveTextContent("Answered by bob"));
    const restored = await marginAskCard(pending.id, "needs-you");
    expect(restored).toBeVisible();
    expect(await within(restored).findByRole("radio", { name: "Ship" })).toBeChecked();
  } finally {
    spec.resolve(freshRows);
    whole.resolve(staleRows);
    view.unmount();
    client.clear();
    lists.mockRestore();
    getAsk.mockRestore();
    restoreViewport();
  }
});

test("returning to Pinned before its old read lands keeps the answer made in Comments", async () => {
  const user = userEvent.setup();
  const client = new DispatchQueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
  });
  const answered: Ask = {
    ...unanchoredAsk,
    answer: { at: "2026-09-10T00:01:00Z", selected: ["Ship"], text: null, user: "alice" },
    state: "answered",
  };
  const scopedKey = issueDocumentAsksQuery(issue.key, specArtifact.id).queryKey;
  const pinnedKey = issueAsksQuery(issue.key).queryKey;
  const freshRows = [askRow(anchoredAsk)];
  const staleRows = [askRow(unanchoredAsk), ...freshRows];
  const stale = Promise.withResolvers<IssueAskRow[]>();
  client.setQueryData(["issue", issue.key], issue);
  client.setQueryData(scopedKey, staleRows);
  client.setQueryData(["user-state"], {});
  client.setQueryData(issueMarginCommentsKey(issue.key, specArtifact.id), []);
  const getAsk = answerAskThreads(unanchoredAsk, anchoredAsk);
  const getIssue = spyOn(api, "getIssue").mockResolvedValue(issue);
  const answer = answerAskAnswers().mockResolvedValue(answered);
  const lists = spyOn(api, "listIssueAsks")
    .mockReturnValueOnce(stale.promise)
    .mockResolvedValueOnce(freshRows);
  const restoreViewport = stubViewport(COMPACT_WIDTH);
  const view = render(
    <MemoryRouter initialEntries={[buildIssuePath({ key: issue.key, kind: "issue" })]}>
      <QueryClientProvider client={client}>
        <MarginProvider>
          <Margin />
        </MarginProvider>
      </QueryClientProvider>
    </MemoryRouter>
  );
  try {
    await user.click(
      await screen.findByRole("button", { name: "Open review panel (2 open asks)" })
    );
    const pinned = screen.getByRole("tab", { name: "Pinned" });
    const comments = screen.getByRole("tab", { name: "Comments" });
    const fullCall: IssueAskCall = [issue.key, "all"];
    await user.click(pinned);
    await waitFor(() => expect(lists.mock.calls).toEqual([fullCall]));
    await user.click(comments);
    const card = await marginAskCard(unanchoredAsk.id, "needs-you");
    await user.click(within(card).getByRole("radio", { name: "Ship" }));
    await user.click(within(card).getByRole("button", { name: "Answer" }));
    await waitFor(() => expect(client.getQueryData<IssueAskRow[]>(scopedKey)).toEqual(freshRows));
    expect(answer).toHaveBeenCalledTimes(1);
    expect(client.getQueryState(pinnedKey)?.fetchStatus).toBe("fetching");
    await user.click(pinned);
    await act(async () => stale.resolve(staleRows));
    await waitFor(() => expect(client.getQueryData<IssueAskRow[]>(pinnedKey)).toEqual(staleRows));
    await act(nextFrame);
    expect(pinned).toHaveAttribute("aria-selected", "true");
    expect(screen.getByRole("button", { name: "Close review panel (1 open ask)" })).toBeVisible();
    expect(lists.mock.calls).toEqual([fullCall, [issue.key, "all", specArtifact.id, true]]);

    await user.click(comments);
    expect(await marginAskCard(anchoredAsk.id, "needs-you")).toBeVisible();
    expect(screen.queryByTestId(`ask-${unanchoredAsk.id}`)).not.toBeInTheDocument();
  } finally {
    stale.resolve(staleRows);
    view.unmount();
    client.clear();
    for (const spy of [getAsk, getIssue, answer, lists]) spy.mockRestore();
    restoreViewport();
  }
});

test("a reply typed into an answered ask's thread survives leaving the Comments tab and back", async () => {
  const user = userEvent.setup();
  const queryClient = new QueryClient({
    defaultOptions: {
      mutations: { retry: false },
      queries: { retry: false, staleTime: Number.POSITIVE_INFINITY },
    },
  });
  const answeredAsk: Ask = {
    ...anchoredAsk,
    answer: { at: "2026-09-10T00:01:00Z", selected: ["Ship"], text: null, user: "alice" },
    state: "answered",
  };
  queryClient.setQueryData(["issue", issue.key], issue);
  seedMarginAsks(queryClient, [anchoredAsk]);
  queryClient.setQueryData(["user-state"], {});
  queryClient.setQueryData(issueMarginCommentsKey(issue.key, issue.primary_artifact_id), []);
  const answerAsk = answerAskAnswers().mockResolvedValue(answeredAsk);
  const getAsk = spyOn(api, "getAsk").mockResolvedValue({
    ask: anchoredAsk,
    answers: [],
    edits: [],
    claimant: null,
    followers: [],
    route: null,
    route_status: null,
    route_holder: null,
    route_status_reason: null,
    replies: [],
  });
  const getIssue = spyOn(api, "getIssue").mockResolvedValue(issue);
  const listIssueAsks = spyOn(api, "listIssueAsks").mockResolvedValue([askRow(answeredAsk)]);
  const view = render(
    <MemoryRouter initialEntries={[buildIssuePath({ key: issue.key, kind: "issue" })]}>
      <QueryClientProvider client={queryClient}>
        <MarginProvider>
          <Margin />
        </MarginProvider>
      </QueryClientProvider>
    </MemoryRouter>
  );

  try {
    await screen.findByRole("heading", { name: "Needs you" });
    await user.click(await screen.findByRole("radio", { name: "Ship" }));
    await user.click(screen.getByRole("button", { name: "Answer" }));
    const field = await screen.findByRole("textbox", { name: "Reply" });
    await user.click(field);
    await user.paste("Draft survives");

    await user.click(screen.getByRole("tab", { name: "Pinned" }));
    await waitFor(() =>
      expect(screen.getByRole("tab", { name: "Pinned" })).toHaveAttribute("aria-selected", "true")
    );
    await user.click(screen.getByRole("tab", { name: "Comments" }));
    await waitFor(() =>
      expect(screen.getByRole("tab", { name: "Comments" })).toHaveAttribute("aria-selected", "true")
    );
    const moved = screen.getByRole("textbox", { name: "Reply" }) as HTMLTextAreaElement;
    expect(moved).not.toBe(field);
    expect(moved.value).toBe("Draft survives");
  } finally {
    view.unmount();
    answerAsk.mockRestore();
    getAsk.mockRestore();
    listIssueAsks.mockRestore();
    getIssue.mockRestore();
  }
});

test("Margin leaves an unanchored root out of document review", async () => {
  const queryClient = new QueryClient({
    defaultOptions: {
      mutations: { retry: false },
      queries: { retry: false, staleTime: Number.POSITIVE_INFINITY },
    },
  });
  queryClient.setQueryData(["issue", issue.key], issue);
  seedMarginAsks(queryClient, []);
  queryClient.setQueryData(["user-state"], {});
  queryClient.setQueryData(issueMarginCommentsKey(issue.key, issue.primary_artifact_id), [
    unanchoredRootComment,
  ]);
  const view = render(
    <MemoryRouter initialEntries={[buildIssuePath({ key: issue.key, kind: "issue" })]}>
      <QueryClientProvider client={queryClient}>
        <MarginProvider>
          <Margin />
        </MarginProvider>
      </QueryClientProvider>
    </MemoryRouter>
  );

  try {
    await waitFor(() =>
      expect(
        screen.queryByTestId(`margin-comment-${unanchoredRootComment.id}`)
      ).not.toBeInTheDocument()
    );
  } finally {
    view.unmount();
  }
});

test("a viewer who mounts after the answer sees the answered anchored ask", async () => {
  const queryClient = new QueryClient({
    defaultOptions: {
      mutations: { retry: false },
      queries: { retry: false, staleTime: Number.POSITIVE_INFINITY },
    },
  });
  const answeredAsk: Ask = {
    anchor: {
      artifact_id: "artifact-1",
      block_id: null,
      mark_id: "m-3",
      orphaned: false,
      quote: "brown",
      version: 1,
    },
    answer: {
      at: "2026-09-10T00:01:00Z",
      selected: [],
      text: "Because it is precise.",
      user: "alice",
    },
    artifact_id: null,
    asked_of: null,
    asked_of_at: null,
    asked_of_by: null,
    author: { id: "session-1", kind: "session" },
    block_id: null,
    created_at: "2026-09-10T00:00:00Z",
    edited_at: null,
    id: "ask-answered",
    issue_key: issue.key,
    kind: "question",
    opened_event_id: 2,
    multiple: false,
    options: [],
    question: "Why brown?",
    state: "answered",
    urgency: "med",
  };
  const openAsk: Ask = {
    anchor: {
      artifact_id: "artifact-1",
      block_id: null,
      mark_id: "m-4",
      orphaned: false,
      quote: "The",
      version: 1,
    },
    answer: null,
    artifact_id: null,
    asked_of: null,
    asked_of_at: null,
    asked_of_by: null,
    author: { id: "session-1", kind: "session" },
    block_id: null,
    created_at: "2026-09-10T00:02:00Z",
    edited_at: null,
    id: "ask-open",
    issue_key: issue.key,
    opened_event_id: 3,
    multiple: false,
    options: [],
    question: "Why the?",
    state: "open",
    kind: "question",
    urgency: "med",
  };
  queryClient.setQueryData(["issue", issue.key], issue);
  queryClient.setQueryData(["user-state"], {});
  queryClient.setQueryData(issueMarginCommentsKey(issue.key, issue.primary_artifact_id), []);
  const getAsk = answerAskThreads(answeredAsk, openAsk);
  const listIssueAsks = spyOn(api, "listIssueAsks").mockResolvedValue([
    askRow(answeredAsk),
    askRow(openAsk),
  ]);
  const view = render(
    <MemoryRouter initialEntries={[buildIssuePath({ key: issue.key, kind: "issue" })]}>
      <QueryClientProvider client={queryClient}>
        <MarginProvider>
          <Margin />
        </MarginProvider>
      </QueryClientProvider>
    </MemoryRouter>
  );

  try {
    const card = await screen.findByTestId(`ask-${answeredAsk.id}`);
    expect(listIssueAsks).toHaveBeenCalledWith(issue.key, "all", specArtifact.id, true);
    expect(card).toHaveTextContent("Answered by alice");
    await waitFor(() => expect(card).toHaveTextContent("Because it is precise."));
    expect(
      Array.from(
        screen
          .getByLabelText("Margin review items")
          .querySelectorAll<HTMLElement>("[data-margin-item]")
      ).map((item) => item.dataset.marginItem)
    ).toEqual([openAsk.id, answeredAsk.id]);
  } finally {
    view.unmount();
    listIssueAsks.mockRestore();
    getAsk.mockRestore();
  }
});

test("a reply to an ask renders exactly once in the margin, not also as a standalone comment", async () => {
  const queryClient = new QueryClient({
    defaultOptions: {
      mutations: { retry: false },
      queries: { retry: false, staleTime: Number.POSITIVE_INFINITY },
    },
  });
  const askReply: Comment = {
    anchor: null,
    ask_id: anchoredAsk.id,
    turn: "agent",
    author: { id: "alice", kind: "user" },
    body: "Any blockers first?",
    created_at: "2026-09-09T00:01:00Z",
    id: "ask-reply-1",
    issue_key: "CORE-1",
    reply_to: null,
    resolved: false,
    resolved_by: null,
    resolved_at: null,
    edited_at: null,
    suggestion: null,
    ...commentDeliveryFields(),
  };
  queryClient.setQueryData(["issue", issue.key], issue);
  seedMarginAsks(queryClient, [anchoredAsk]);
  queryClient.setQueryData(["user-state"], {});
  queryClient.setQueryData(issueMarginCommentsKey(issue.key, issue.primary_artifact_id), [
    askReply,
  ]);
  const getAsk = spyOn(api, "getAsk").mockResolvedValue({
    ask: anchoredAsk,
    answers: [],
    edits: [],
    claimant: null,
    followers: [],
    route: null,
    route_status: null,
    route_holder: null,
    route_status_reason: null,
    replies: [askReply],
  });
  const view = render(
    <MemoryRouter initialEntries={[buildIssuePath({ key: "CORE-1", kind: "issue" })]}>
      <QueryClientProvider client={queryClient}>
        <MarginProvider>
          <Margin />
        </MarginProvider>
      </QueryClientProvider>
    </MemoryRouter>
  );

  try {
    await screen.findByTestId("ask-ask-1");
    await screen.findByTestId(`thread-${anchoredAsk.id}`);
    await waitFor(() => expect(screen.getAllByText("Any blockers first?")).toHaveLength(1));
    expect(screen.queryByTestId(`margin-comment-${askReply.id}`)).not.toBeInTheDocument();
  } finally {
    view.unmount();
    getAsk.mockRestore();
  }
});

test("composeForMark opens the composer with the mark anchor and resolves when it saves", async () => {
  const user = userEvent.setup();
  const queryClient = new QueryClient({
    defaultOptions: {
      mutations: { retry: false },
      queries: { retry: false, staleTime: Number.POSITIVE_INFINITY },
    },
  });
  queryClient.setQueryData(["issue", issue.key], issue);
  seedMarginAsks(queryClient, []);
  queryClient.setQueryData(["user-state"], {});
  queryClient.setQueryData(issueMarginCommentsKey(issue.key, issue.primary_artifact_id), []);
  const createComment = spyOn(api, "createComment").mockResolvedValue(undefined as never);
  const getIssue = spyOn(api, "getIssue").mockResolvedValue(issue);
  const listComments = spyOn(api, "listCommentThreads").mockResolvedValue(commentThreadPage([]));
  const view = render(
    <MemoryRouter initialEntries={[buildIssuePath({ key: issue.key, kind: "issue" })]}>
      <QueryClientProvider client={queryClient}>
        <MarginProvider>
          <MarkComposerProbe />
          <Margin />
        </MarginProvider>
      </QueryClientProvider>
    </MemoryRouter>
  );

  try {
    await user.click(screen.getByRole("button", { name: "Compose first" }));
    const composer = await screen.findByRole("form", { name: "Comment composer" });
    expect(within(composer).getByText("selected")).toBeTruthy();
    await user.click(within(composer).getByLabelText("Comment"));
    await user.paste("why?");
    await user.click(within(composer).getByRole("button", { name: "Send" }));

    await waitFor(() => {
      expect(screen.getByLabelText("First composer outcome").textContent).toBe("saved");
      expect(screen.queryByRole("form", { name: "Comment composer" })).not.toBeInTheDocument();
    });
  } finally {
    view.unmount();
    createComment.mockRestore();
    getIssue.mockRestore();
    listComments.mockRestore();
  }
});

test("composeForMark rejects when the composer is dismissed unsaved", async () => {
  const user = userEvent.setup();
  const queryClient = new QueryClient({
    defaultOptions: {
      mutations: { retry: false },
      queries: { retry: false, staleTime: Number.POSITIVE_INFINITY },
    },
  });
  queryClient.setQueryData(["issue", issue.key], issue);
  seedMarginAsks(queryClient, []);
  queryClient.setQueryData(["user-state"], {});
  queryClient.setQueryData(issueMarginCommentsKey(issue.key, issue.primary_artifact_id), []);
  const view = render(
    <MemoryRouter initialEntries={[buildIssuePath({ key: issue.key, kind: "issue" })]}>
      <QueryClientProvider client={queryClient}>
        <MarginProvider>
          <MarkComposerProbe />
          <Margin />
        </MarginProvider>
      </QueryClientProvider>
    </MemoryRouter>
  );

  try {
    await user.click(screen.getByRole("button", { name: "Compose first" }));
    await screen.findByRole("form", { name: "Comment composer" });
    await user.click(screen.getByText("Compose second"));
    await waitFor(() =>
      expect(screen.getByLabelText("First composer outcome").textContent).toBe(
        "replaced by a newer composer"
      )
    );
    const composer = screen.getByRole("form", { name: "Comment composer" });
    expect(within(composer).getByText("second")).toBeTruthy();
    await user.click(within(composer).getByLabelText("Comment"));
    await user.keyboard("{Escape}");
    await waitFor(() => {
      expect(screen.getByLabelText("Second composer outcome").textContent).toBe("composer closed");
      expect(screen.queryByRole("form", { name: "Comment composer" })).not.toBeInTheDocument();
    });
  } finally {
    view.unmount();
  }
});

const SELECTION_ANCHOR = {
  artifact: specArtifact.id,
  mark_id: "m-9",
  placement: { blockId: "b-1", prefix: "The quick brown fox ", readings: 1, suffix: "." },
  quote: "jumps over the lazy dog",
};

function specCommentingOnSelection(): FakeDocumentRuntime {
  const fake = fakeDocumentRuntime({ text: "The quick brown fox jumps over the lazy dog." });
  const createEditor = fake.runtime.createEditor;
  fake.runtime.createEditor = async (root, options) => {
    const handle = await createEditor(root, options);
    handle.commentOnSelection = () => {
      const { mark_id: markId, placement, quote } = SELECTION_ANCHOR;
      const action = { from: 21, kind: "comment", markId, placement, quote, to: 44 } as const;
      void Promise.resolve(options.onMarkAction?.(action)).catch(() => {});
      return true;
    };
    return handle;
  };
  return fake;
}

test.each([
  "Close",
  "Escape in the field",
  "Close, then the prompt's Discard",
  "Discard draft after a stopped Send",
] as const)(
  "the margin's compose closed by %s from the keyboard hands the focus to the document editor it was opened from, else to the Comments tab",
  async (close) => {
    const user = userEvent.setup();
    const queryClient = marginClient([]);
    answerRequests(...documentSurfaceHandlers());
    const reads = [
      spyOn(api, "getIssue").mockResolvedValue(issue),
      spyOn(api, "listCommentThreads").mockResolvedValue(commentThreadPage([])),
      spyOn(api, "getArtifactText").mockResolvedValue({
        delete_count: 0,
        markdown: "The quick brown fox jumps over the lazy dog.",
        token: "sha256:spec-text",
        unsettled: true,
        version: null,
      }),
    ];
    const createComment = spyOn(api, "createComment");
    const stopped = close === "Discard draft after a stopped Send";
    if (stopped) {
      await stopSend(
        queryClient,
        marginComposeSendKey(specArtifact.id),
        sentRequest("A compose the reader stopped", null, { anchor: SELECTION_ANCHOR }),
        [createComment]
      );
    }
    createComment.mockRejectedValue(REFUSAL);
    const fake = specCommentingOnSelection();
    const restoreViewport = stubViewport(DESKTOP_WIDTH);
    const view = render(
      marginPage(
        queryClient,
        <DocumentRuntime.Provider value={fake.runtime}>
          <KeymapProvider>
            <ProofDocument
              artifact={specArtifact}
              highlight={undefined}
              isClosed={false}
              onVersionChange={() => {}}
              owner={{ key: issue.key, kind: "issue" }}
              showDiff={false}
              user={{ kind: "user", login: "alice" }}
            />
          </KeymapProvider>
        </DocumentRuntime.Provider>
      )
    );
    try {
      await screen.findByRole("tab", { name: "Comments" });
      await waitFor(() => expect(fake.connections).toHaveLength(1));
      await act(async () => fake.sync());
      const documentEditor = await waitFor(() => {
        const editor = fake.editors[0];
        if (editor === undefined) throw new Error("the document drew no editor");
        return editor;
      });
      if (!stopped) {
        documentEditor.root.contentEditable = "true";
        act(() => documentEditor.root.focus());
        documentEditor.selectionEmpty = false;
        await user.keyboard("{Control>}{Alt>}m{/Alt}{/Control}");
      }
      const field = await screen.findByRole<HTMLTextAreaElement>("textbox", { name: "Comment" });
      const form = field.closest("form") as HTMLElement;
      if (close === "Close, then the prompt's Discard") {
        await user.click(field);
        await user.paste("Words the reader drops");
      }
      const control =
        close === "Escape in the field"
          ? field
          : within(form).getByRole("button", { name: stopped ? "Discard draft" : "Close" });
      act(() => control.focus());

      await user.keyboard(close === "Escape in the field" ? "{Escape}" : "{Enter}");
      if (close === "Close, then the prompt's Discard") {
        const question = screen.getByText("Discard draft?").parentElement as HTMLElement;
        const discard = within(question).getByRole("button", { name: "Discard" });
        act(() => discard.focus());
        await user.keyboard("{Enter}");
      }
      await waitFor(() => expect(field.isConnected).toBe(false));
      await afterFrameAndTasks();
      const target = stopped ? screen.getByRole("tab", { name: "Comments" }) : documentEditor.root;
      expect({
        composer: field.isConnected,
        onBody: document.activeElement === document.body,
        onTarget: document.activeElement === target,
      }).toEqual({ composer: false, onBody: false, onTarget: true });
    } finally {
      view.unmount();
      restoreViewport();
      createComment.mockRestore();
      for (const read of reads) read.mockRestore();
    }
  }
);

function fakeBridge(
  retype: (markId: string, kind: string) => RetypeOutcome,
  artifactId = specArtifact.id
): {
  bridge: DocumentBridge;
  removed: string[];
  retyped: [string, string][];
} {
  const removed: string[] = [];
  const retyped: [string, string][] = [];
  return {
    bridge: stubDocumentBridge(artifactId, {
      removeMark(markId) {
        removed.push(markId);
      },
      retypeMark(markId, kind) {
        retyped.push([markId, kind]);
        return retype(markId, kind);
      },
    }),
    removed,
    retyped,
  };
}

function RegisterBridge({ bridge }: { bridge: DocumentBridge }): ReactNode {
  const { registerDocument } = useMargin();
  useEffect(() => {
    registerDocument(bridge);
    return () => registerDocument(undefined);
  }, [bridge, registerDocument]);
  return null;
}

function ReopenDocument({ bridge }: { bridge: DocumentBridge }): ReactNode {
  const { registerDocument } = useMargin();
  return (
    <>
      <button
        onClick={() => {
          registerDocument(undefined);
          registerDocument(bridge);
        }}
        type="button"
      >
        Reopen the document
      </button>
      <button onClick={() => registerDocument(undefined)} type="button">
        Close the document's editor
      </button>
      <button onClick={() => registerDocument(bridge)} type="button">
        Bind the reopened editor
      </button>
    </>
  );
}

function marginQueryClient(): QueryClient {
  return new QueryClient({
    defaultOptions: {
      mutations: { retry: false },
      queries: { retry: false, staleTime: Number.POSITIVE_INFINITY },
    },
  });
}

function renderMarginWithBridge(
  bridge: DocumentBridge,
  reopened?: DocumentBridge,
  queryClient = marginQueryClient()
) {
  queryClient.setQueryData(["issue", issue.key], issue);
  seedMarginAsks(queryClient, []);
  queryClient.setQueryData(["user-state"], {});
  queryClient.setQueryData(issueMarginCommentsKey(issue.key, issue.primary_artifact_id), []);
  const reads = [
    spyOn(api, "getIssue").mockResolvedValue(issue),
    spyOn(api, "listCommentThreads").mockResolvedValue(commentThreadPage([])),
  ];
  const view = render(
    <MemoryRouter initialEntries={[buildIssuePath({ key: issue.key, kind: "issue" })]}>
      <QueryClientProvider client={queryClient}>
        <MarginProvider>
          <RegisterBridge bridge={bridge} />
          {reopened === undefined ? null : <ReopenDocument bridge={reopened} />}
          <MarkComposerProbe />
          <Margin />
        </MarginProvider>
      </QueryClientProvider>
    </MemoryRouter>
  );
  return {
    ...view,
    unmount: () => {
      view.unmount();
      for (const read of reads) read.mockRestore();
    },
  };
}

test("the composer's kind switch retypes its mark through the document and sends under the new mark", async () => {
  const user = userEvent.setup();
  const fake = fakeBridge((markId, kind) =>
    kind === "suggestion"
      ? { refused: "unmarkable" }
      : { markId: `${markId}-${kind}`, placement: null, quote: "selected" }
  );
  const createAsk = spyOn(api, "createAsk").mockResolvedValue(undefined as never);
  const view = renderMarginWithBridge(fake.bridge);

  try {
    await user.click(screen.getByRole("button", { name: "Compose first" }));
    const composer = await screen.findByRole("form", { name: "Comment composer" });
    const kinds = within(composer).getByRole("group", { name: "Kind" });

    await user.click(within(kinds).getByRole("button", { name: "Suggest" }));
    expect(fake.retyped).toEqual([["m-1", "suggestion"]]);
    expect(within(composer).getByRole("status").textContent).toBe(
      "A suggestion needs whole words inside one table cell. Comment or ask about this selection instead, or close this composer and select again."
    );
    expect(within(kinds).getByRole("button", { name: "Comment" })).toHaveAttribute(
      "aria-pressed",
      "true"
    );

    await user.click(within(kinds).getByRole("button", { name: "Ask" }));
    expect(fake.retyped).toEqual([
      ["m-1", "suggestion"],
      ["m-1", "ask"],
    ]);
    await waitFor(() =>
      expect(within(kinds).getByRole("button", { name: "Ask" })).toHaveAttribute(
        "aria-pressed",
        "true"
      )
    );
    expect(within(composer).queryByRole("status")).not.toBeInTheDocument();

    await user.click(within(composer).getByLabelText("Question"));
    await user.paste("Why?");
    await user.click(
      within(composer).getAllByRole("button", { name: "Ask" }).at(-1) as HTMLElement
    );
    await waitFor(() => expect(createAsk).toHaveBeenCalledTimes(1));
    expect(createAsk.mock.calls[0]?.[1]).toMatchObject({
      anchor: { artifact: "artifact-1", mark_id: "m-1-ask" },
      question: "Why?",
    });
    expect(fake.removed).toEqual([]);
  } finally {
    view.unmount();
    createAsk.mockRestore();
  }
});

test("the margin removes the composer's mark when the composer is cancelled or replaced, in the document open then", async () => {
  const user = userEvent.setup();
  const fake = fakeBridge((markId, kind) => ({
    markId: `${markId}-${kind}`,
    placement: null,
    quote: "selected",
  }));
  const reopened = fakeBridge((markId, kind) => ({
    markId: `${markId}-${kind}`,
    placement: null,
    quote: "selected",
  }));
  const view = renderMarginWithBridge(fake.bridge, reopened.bridge);

  try {
    await user.click(screen.getByRole("button", { name: "Compose first" }));
    const composer = await screen.findByRole("form", { name: "Comment composer" });
    await user.click(
      within(within(composer).getByRole("group", { name: "Kind" })).getByRole("button", {
        name: "Ask",
      })
    );
    await screen.findByLabelText("Question");

    await user.click(screen.getByText("Compose second"));
    await waitFor(() => expect(fake.removed).toEqual(["m-1-ask"]));

    await user.click(screen.getByText("Reopen the document"));

    await user.click(
      within(screen.getByRole("form", { name: "Comment composer" })).getByLabelText("Comment")
    );
    await user.keyboard("{Escape}");
    await waitFor(() => expect(reopened.removed).toEqual(["m-2"]));
    expect(screen.queryByRole("form", { name: "Comment composer" })).not.toBeInTheDocument();
    expect(fake.removed).toEqual(["m-1-ask"]);
  } finally {
    view.unmount();
  }
});

test("a compose closed while its document's editor is still binding takes its mark out once the editor binds", async () => {
  const user = userEvent.setup();
  const retype = (markId: string, kind: string) => ({
    markId: `${markId}-${kind}`,
    placement: null,
    quote: "selected",
  });
  const fake = fakeBridge(retype);
  const reopened = fakeBridge(retype);
  const view = renderMarginWithBridge(fake.bridge, reopened.bridge);
  const removed = () => ({ first: [...fake.removed], reopened: [...reopened.removed] });

  try {
    await user.click(screen.getByRole("button", { name: "Compose first" }));
    const composer = await screen.findByRole("form", { name: "Comment composer" });
    await user.click(screen.getByText("Close the document's editor"));
    await user.click(within(composer).getByRole("button", { name: "Close" }));
    await waitFor(() =>
      expect(screen.getByLabelText("First composer outcome").textContent).toBe("composer closed")
    );
    const whileBinding = removed();
    await user.click(screen.getByText("Bind the reopened editor"));
    expect({ bound: removed(), whileBinding }).toEqual({
      bound: { first: [], reopened: ["m-1"] },
      whileBinding: { first: [], reopened: [] },
    });
  } finally {
    view.unmount();
  }
});

test("a refused compose's Retry keeps its mark and sends to it", async () => {
  const user = userEvent.setup();
  const fake = fakeBridge((markId, kind) => ({
    markId: `${markId}-${kind}`,
    placement: null,
    quote: "selected",
  }));
  const createComment = spyOn(api, "createComment")
    .mockRejectedValueOnce(new ApiError(400, { code: "INPUT_REFUSED", error: "refused" }))
    .mockResolvedValue({ body: "Kept", id: "comment-1" } as unknown as Comment);
  const view = renderMarginWithBridge(fake.bridge);

  try {
    await user.click(screen.getByRole("button", { name: "Compose first" }));
    const composer = await screen.findByRole("form", { name: "Comment composer" });
    await user.click(within(composer).getByLabelText("Comment"));
    await user.paste("Kept");
    await user.click(within(composer).getByRole("button", { name: "Send" }));
    const retry = await within(composer).findByRole("button", { name: "Retry" });
    await user.click(retry);
    await waitFor(() => expect(createComment).toHaveBeenCalledTimes(2));
    expect(createComment.mock.calls[1]?.[1]).toMatchObject({
      anchor: { artifact: "artifact-1", mark_id: "m-1" },
    });
    expect(fake.removed).toEqual([]);
  } finally {
    view.unmount();
    createComment.mockRestore();
  }
});

test("a newer compose while the open compose's send is out brings that compose back, saying why", async () => {
  const user = userEvent.setup();
  const fake = fakeBridge((markId, kind) => ({
    markId: `${markId}-${kind}`,
    placement: null,
    quote: "selected",
  }));
  const sent = Promise.withResolvers<Comment>();
  const createComment = spyOn(api, "createComment").mockImplementation(() => sent.promise);
  const queryClient = marginQueryClient();
  queryClient.setQueryData(issueAsksQuery(issue.key).queryKey, []);
  const view = renderMarginWithBridge(fake.bridge, undefined, queryClient);

  try {
    await user.click(screen.getByRole("button", { name: "Compose first" }));
    const composer = await screen.findByRole("form", { name: "Comment composer" });
    await user.click(within(composer).getByLabelText("Comment"));
    await user.paste("why?");
    await user.click(within(composer).getByRole("button", { name: "Send" }));
    await waitFor(() => expect(createComment).toHaveBeenCalledTimes(1));
    const pinned = screen.getByRole("tab", { name: "Pinned" });
    await user.click(pinned);
    await waitFor(() => expect(pinned).toHaveAttribute("aria-selected", "true"));

    await user.click(screen.getByText("Compose second"));
    await waitFor(() =>
      expect(screen.getByLabelText("Second composer outcome").textContent).toBe(
        "the open composer's send is out"
      )
    );
    expect(fake.removed).toEqual(["m-2"]);
    await waitFor(() =>
      expect(screen.getByRole("tab", { name: "Comments" })).toHaveAttribute("aria-selected", "true")
    );
    const shown = screen.getByRole("form", { name: "Comment composer" });
    expect(within(shown).getByText("selected")).toBeTruthy();
    expect(within(shown).getByLabelText<HTMLTextAreaElement>("Comment").value).toBe("why?");
    expect(
      screen.getByText("Still sending this one. Select the text again once it's sent.")
    ).toBeTruthy();

    await act(async () => {
      sent.resolve({ ...comment, body: "why?" });
      await sent.promise;
    });
    await waitFor(() => {
      expect(screen.getByLabelText("First composer outcome").textContent).toBe("saved");
      expect(screen.queryByRole("form", { name: "Comment composer" })).toBeNull();
    });
  } finally {
    view.unmount();
    createComment.mockRestore();
  }
});

function SecondDocumentCompose(): ReactNode {
  const { composeForMark } = useMargin();
  const [outcome, setOutcome] = useState("idle");
  return (
    <>
      <button
        onClick={() => {
          void composeForMark({
            anchor: { artifact: "artifact-2", mark_id: "m-3", quote: "elsewhere" },
            kind: "comment",
          }).then(
            () => setOutcome("saved"),
            (error: unknown) => setOutcome(error instanceof Error ? error.message : String(error))
          );
        }}
        type="button"
      >
        Compose on the second document
      </button>
      <output aria-label="Second document composer outcome">{outcome}</output>
    </>
  );
}

test("a compose after leaving a document mid-send opens, and that send's landing leaves it open", async () => {
  const user = userEvent.setup();
  const queryClient = new QueryClient({
    defaultOptions: { mutations: { retry: false }, queries: { retry: false } },
  });
  queryClient.setQueryData(["issue", issue.key], issue);
  queryClient.setQueryData(["issue", secondIssue.key], secondIssue);
  const getIssue = spyOn(api, "getIssue").mockImplementation(async (key) =>
    key === "CORE-2" ? secondIssue : issue
  );
  const listIssueAsks = spyOn(api, "listIssueAsks").mockResolvedValue([]);
  const getMyState = spyOn(api, "getMyState").mockResolvedValue({});
  const listComments = spyOn(api, "listCommentThreads").mockResolvedValue(commentThreadPage([]));
  const sent = Promise.withResolvers<Comment>();
  const createComment = spyOn(api, "createComment").mockImplementation(() => sent.promise);

  const view = render(
    <MemoryRouter initialEntries={[buildIssuePath({ key: "CORE-1", kind: "issue" })]}>
      <QueryClientProvider client={queryClient}>
        <MarginProvider>
          <MarkComposerProbe />
          <SecondDocumentCompose />
          <NavigateToSecondIssue />
          <Margin />
        </MarginProvider>
      </QueryClientProvider>
    </MemoryRouter>
  );

  try {
    await user.click(screen.getByRole("button", { name: "Compose first" }));
    const first = await screen.findByRole("form", { name: "Comment composer" });
    await user.click(within(first).getByLabelText("Comment"));
    await user.paste("why?");
    await user.click(within(first).getByRole("button", { name: "Send" }));
    await waitFor(() => expect(createComment).toHaveBeenCalledTimes(1));
    await user.click(screen.getByText("Open second issue"));
    await waitFor(() =>
      expect(screen.getByLabelText("First composer outcome").textContent).toBe("saved")
    );

    await user.click(screen.getByRole("button", { name: "Compose on the second document" }));
    const second = await screen.findByRole("form", { name: "Comment composer" });
    expect(within(second).getByText("elsewhere")).toBeTruthy();
    await user.click(within(second).getByLabelText("Comment"));
    await user.paste("Second draft");

    await act(async () => {
      sent.resolve({ ...comment, body: "why?" });
      await sent.promise;
    });
    await waitFor(() => expect(queryClient.isMutating()).toBe(0));
    const still = screen.getByRole("form", { name: "Comment composer" });
    expect(within(still).getByText("elsewhere")).toBeTruthy();
    expect(within(still).getByLabelText<HTMLTextAreaElement>("Comment").value).toBe("Second draft");
    expect(screen.getByLabelText("Second document composer outcome").textContent).toBe("idle");
  } finally {
    view.unmount();
    getIssue.mockRestore();
    listIssueAsks.mockRestore();
    getMyState.mockRestore();
    listComments.mockRestore();
    createComment.mockRestore();
  }
});

function NavigateToFirstIssue(): ReactNode {
  const navigate = useNavigate();
  return (
    <button
      onClick={() => navigate(buildIssuePath({ key: "CORE-1", kind: "issue" }))}
      type="button"
    >
      Back to the first issue
    </button>
  );
}

test("a compose left mid-send keeps its draft, its refusal and its mark for the reader's return", async () => {
  const user = userEvent.setup();
  const fake = fakeBridge((markId, kind) => ({
    markId: `${markId}-${kind}`,
    placement: null,
    quote: "selected",
  }));
  const queryClient = new QueryClient({
    defaultOptions: { mutations: { retry: false }, queries: { retry: false } },
  });
  queryClient.setQueryData(["issue", issue.key], issue);
  queryClient.setQueryData(["issue", secondIssue.key], secondIssue);
  const getIssue = spyOn(api, "getIssue").mockImplementation(async (key) =>
    key === "CORE-2" ? secondIssue : issue
  );
  const listIssueAsks = spyOn(api, "listIssueAsks").mockResolvedValue([]);
  const getMyState = spyOn(api, "getMyState").mockResolvedValue({});
  const listComments = spyOn(api, "listCommentThreads").mockResolvedValue(commentThreadPage([]));
  const sent = Promise.withResolvers<Comment>();
  const createComment = spyOn(api, "createComment").mockImplementation(() => sent.promise);

  const view = render(
    <MemoryRouter initialEntries={[buildIssuePath({ key: "CORE-1", kind: "issue" })]}>
      <QueryClientProvider client={queryClient}>
        <MarginProvider>
          <RegisterBridge bridge={fake.bridge} />
          <MarkComposerProbe />
          <NavigateToSecondIssue />
          <NavigateToFirstIssue />
          <Margin />
        </MarginProvider>
      </QueryClientProvider>
    </MemoryRouter>
  );

  try {
    await user.click(screen.getByRole("button", { name: "Compose first" }));
    const first = await screen.findByRole("form", { name: "Comment composer" });
    await user.click(within(first).getByLabelText("Comment"));
    await user.paste("why?");
    await user.click(within(first).getByRole("button", { name: "Send" }));
    await waitFor(() => expect(createComment).toHaveBeenCalledTimes(1));

    await user.click(screen.getByText("Open second issue"));
    await waitFor(() =>
      expect(screen.queryByRole("form", { name: "Comment composer" })).not.toBeInTheDocument()
    );
    await act(async () => {
      sent.reject(new ApiError(409, { code: "UNAVAILABLE", error: "the server is down" }));
      await sent.promise.catch(() => {});
    });
    await waitFor(() => expect(queryClient.isMutating()).toBe(0));

    await user.click(screen.getByRole("button", { name: "Back to the first issue" }));
    const back = await screen.findByRole("form", { name: "Comment composer" });
    expect(within(back).getByText("selected")).toBeTruthy();
    expect(within(back).getByLabelText<HTMLTextAreaElement>("Comment").value).toBe("why?");
    expect(within(back).getByText("Couldn't send — the server is down")).toBeTruthy();
    expect(fake.removed).toEqual([]);
    expect(screen.getByLabelText("First composer outcome").textContent).toBe("saved");
  } finally {
    view.unmount();
    getIssue.mockRestore();
    listIssueAsks.mockRestore();
    getMyState.mockRestore();
    listComments.mockRestore();
    createComment.mockRestore();
  }
});

test("a newer compose on a document whose send is out waits on it, after visits to another document with a send out", async () => {
  const user = userEvent.setup();
  const fake = fakeBridge((markId, kind) => ({
    markId: `${markId}-${kind}`,
    placement: null,
    quote: "selected",
  }));
  const queryClient = new QueryClient({
    defaultOptions: { mutations: { retry: false }, queries: { retry: false } },
  });
  queryClient.setQueryData(["issue", issue.key], issue);
  queryClient.setQueryData(["issue", secondIssue.key], secondIssue);
  const getIssue = spyOn(api, "getIssue").mockImplementation(async (key) =>
    key === "CORE-2" ? secondIssue : issue
  );
  const listIssueAsks = spyOn(api, "listIssueAsks").mockResolvedValue([]);
  const getMyState = spyOn(api, "getMyState").mockResolvedValue({});
  const listComments = spyOn(api, "listCommentThreads").mockResolvedValue(commentThreadPage([]));
  const firstSend = Promise.withResolvers<Comment>();
  const secondSend = Promise.withResolvers<Comment>();
  const sends = [firstSend.promise, secondSend.promise];
  const createComment = spyOn(api, "createComment").mockImplementation(() => {
    const next = sends.shift();
    if (next === undefined) throw new Error("no send left to answer");
    return next;
  });

  const view = render(
    <MemoryRouter initialEntries={[buildIssuePath({ key: "CORE-1", kind: "issue" })]}>
      <QueryClientProvider client={queryClient}>
        <MarginProvider>
          <RegisterBridge bridge={fake.bridge} />
          <MarkComposerProbe />
          <SecondDocumentCompose />
          <NavigateToSecondIssue />
          <NavigateToFirstIssue />
          <Margin />
        </MarginProvider>
      </QueryClientProvider>
    </MemoryRouter>
  );
  const goTo = async (document: "first" | "second", quote: string) => {
    await user.click(
      screen.getByText(document === "first" ? "Back to the first issue" : "Open second issue")
    );
    const shown = await screen.findByRole("form", { name: "Comment composer" });
    await waitFor(() => expect(within(shown).getByText(quote)).toBeTruthy());
  };

  try {
    await user.click(screen.getByRole("button", { name: "Compose first" }));
    const first = await screen.findByRole("form", { name: "Comment composer" });
    await user.click(within(first).getByLabelText("Comment"));
    await user.paste("On the first");
    await user.click(within(first).getByRole("button", { name: "Send" }));
    await waitFor(() => expect(createComment).toHaveBeenCalledTimes(1));

    await user.click(screen.getByText("Open second issue"));
    await waitFor(() =>
      expect(screen.queryByRole("form", { name: "Comment composer" })).not.toBeInTheDocument()
    );
    await user.click(screen.getByRole("button", { name: "Compose on the second document" }));
    const second = await screen.findByRole("form", { name: "Comment composer" });
    await user.click(within(second).getByLabelText("Comment"));
    await user.paste("On the second");
    await user.click(within(second).getByRole("button", { name: "Send" }));
    await waitFor(() => expect(createComment).toHaveBeenCalledTimes(2));

    await goTo("first", "selected");
    await goTo("second", "elsewhere");
    await goTo("first", "selected");

    await user.click(screen.getByText("Compose second"));
    await waitFor(() =>
      expect(screen.getByLabelText("Second composer outcome").textContent).toBe(
        "the open composer's send is out"
      )
    );
    expect(fake.removed).toEqual(["m-2"]);
    const shown = screen.getByRole("form", { name: "Comment composer" });
    expect(within(shown).getByText("selected")).toBeTruthy();
    expect(within(shown).getByLabelText<HTMLTextAreaElement>("Comment").value).toBe("On the first");
    expect(
      screen.getByText("Still sending this one. Select the text again once it's sent.")
    ).toBeTruthy();

    await act(async () => {
      firstSend.reject(new ApiError(409, { code: "UNAVAILABLE", error: "the server is down" }));
      await firstSend.promise.catch(() => {});
    });
    const refused = await screen.findByText("Couldn't send — the server is down");
    const back = screen.getByRole("form", { name: "Comment composer" });
    expect(back.contains(refused)).toBe(true);
    expect(within(back).getByText("selected")).toBeTruthy();
    expect(within(back).getByLabelText<HTMLTextAreaElement>("Comment").value).toBe("On the first");
  } finally {
    view.unmount();
    getIssue.mockRestore();
    listIssueAsks.mockRestore();
    getMyState.mockRestore();
    listComments.mockRestore();
    createComment.mockRestore();
  }
});

test("a compose on another document leaves the first open with its mark, and each newer compose takes out its own document's mark", async () => {
  const user = userEvent.setup();
  const retype = (markId: string, kind: string) => ({
    markId: `${markId}-${kind}`,
    placement: null,
    quote: "selected",
  });
  const first = fakeBridge(retype);
  const second = fakeBridge(retype, "artifact-2");
  const queryClient = new QueryClient({
    defaultOptions: { mutations: { retry: false }, queries: { retry: false } },
  });
  queryClient.setQueryData(["issue", issue.key], issue);
  queryClient.setQueryData(["issue", secondIssue.key], secondIssue);
  const getIssue = spyOn(api, "getIssue").mockImplementation(async (key) =>
    key === "CORE-2" ? secondIssue : issue
  );
  const listIssueAsks = spyOn(api, "listIssueAsks").mockResolvedValue([]);
  const getMyState = spyOn(api, "getMyState").mockResolvedValue({});
  const listComments = spyOn(api, "listCommentThreads").mockResolvedValue(commentThreadPage([]));

  const view = render(
    <MemoryRouter initialEntries={[buildIssuePath({ key: "CORE-1", kind: "issue" })]}>
      <QueryClientProvider client={queryClient}>
        <MarginProvider>
          <RegisterRouteDocument first={first.bridge} second={second.bridge} />
          <MarkComposerProbe />
          <SecondDocumentCompose />
          <NavigateToSecondIssue />
          <NavigateToFirstIssue />
          <Margin />
        </MarginProvider>
      </QueryClientProvider>
    </MemoryRouter>
  );
  const removed = () => ({ first: [...first.removed], second: [...second.removed] });

  try {
    await user.click(screen.getByRole("button", { name: "Compose first" }));
    const opened = await screen.findByRole("form", { name: "Comment composer" });
    await user.click(within(opened).getByLabelText("Comment"));
    await user.paste("On the first");

    await user.click(screen.getByText("Open second issue"));
    await waitFor(() =>
      expect(screen.queryByRole("form", { name: "Comment composer" })).not.toBeInTheDocument()
    );
    await user.click(screen.getByRole("button", { name: "Compose on the second document" }));
    const onSecond = await screen.findByRole("form", { name: "Comment composer" });
    expect(within(onSecond).getByText("elsewhere")).toBeTruthy();
    expect({
      outcome: screen.getByLabelText("First composer outcome").textContent,
      removed: removed(),
    }).toEqual({ outcome: "idle", removed: { first: [], second: [] } });

    await user.click(screen.getByText("Back to the first issue"));
    const back = await screen.findByRole("form", { name: "Comment composer" });
    await waitFor(() => expect(within(back).getByText("selected")).toBeTruthy());
    expect(within(back).getByLabelText<HTMLTextAreaElement>("Comment").value).toBe("On the first");

    await user.click(screen.getByText("Compose second"));
    await waitFor(() =>
      expect(screen.getByLabelText("First composer outcome").textContent).toBe(
        "replaced by a newer composer"
      )
    );
    expect({
      outcome: screen.getByLabelText("Second document composer outcome").textContent,
      removed: removed(),
    }).toEqual({ outcome: "idle", removed: { first: ["m-1"], second: [] } });

    await user.click(screen.getByText("Open second issue"));
    const stillOpen = await screen.findByRole("form", { name: "Comment composer" });
    await waitFor(() => expect(within(stillOpen).getByText("elsewhere")).toBeTruthy());
    await user.click(within(stillOpen).getByRole("button", { name: "Close" }));
    await waitFor(() =>
      expect(screen.getByLabelText("Second document composer outcome").textContent).toBe(
        "composer closed"
      )
    );
    expect(removed()).toEqual({ first: ["m-1"], second: ["m-3"] });
  } finally {
    view.unmount();
    getIssue.mockRestore();
    listIssueAsks.mockRestore();
    getMyState.mockRestore();
    listComments.mockRestore();
  }
});

const offerLine = (quote: string) =>
  `You wrote this draft for other words: “${quote}”. It is kept here:`;

test("a newer compose on the document offers the open compose's draft beside it, and only the reader's press takes it", async () => {
  const user = userEvent.setup();
  const fake = fakeBridge((markId, kind) => ({
    markId: `${markId}-${kind}`,
    placement: null,
    quote: "selected",
  }));
  const view = renderMarginWithBridge(fake.bridge);
  const shown = () => {
    const composer = screen.getByRole("form", { name: "Comment composer" });
    const field = within(composer).getByLabelText<HTMLTextAreaElement>("Comment");
    return {
      field: field.value,
      offered: within(composer).queryByText(offerLine("selected")) !== null,
      readOnly: field.readOnly,
      sendRefused:
        within(composer).queryByText("Use your draft or discard it before you send.") !== null,
    };
  };

  try {
    await user.click(screen.getByRole("button", { name: "Compose first" }));
    const first = await screen.findByRole("form", { name: "Comment composer" });
    await user.click(within(first).getByLabelText("Comment"));
    await user.paste("why?");

    await user.click(screen.getByText("Compose second"));
    await waitFor(() =>
      expect(
        within(screen.getByRole("form", { name: "Comment composer" })).getByText("second")
      ).toBeTruthy()
    );
    await screen.findByText(offerLine("selected"));
    expect(shown()).toEqual({ field: "", offered: true, readOnly: true, sendRefused: true });

    await user.click(screen.getByRole("button", { name: "Use my draft" }));
    expect(shown()).toEqual({ field: "why?", offered: false, readOnly: false, sendRefused: false });

    await user.click(screen.getByText("Compose first"));
    await screen.findByText(offerLine("second"));
    await user.click(screen.getByRole("button", { name: "Discard my draft" }));
    await waitFor(() => expect(screen.queryByText(offerLine("second"))).toBeNull());
    const composer = screen.getByRole("form", { name: "Comment composer" });
    const field = within(composer).getByLabelText<HTMLTextAreaElement>("Comment");
    expect({
      field: field.value,
      quote: within(composer).queryByText("selected") !== null,
    }).toEqual({ field: "", quote: true });
  } finally {
    view.unmount();
  }
});

test.each(lateEndings)(
  "a compose %s that gives way to a newer one is offered saying it may have been posted, and says so until discarded",
  async (_ending, { end, stopped }) => {
    const user = userEvent.setup();
    const fake = fakeBridge((markId, kind) => ({
      markId: `${markId}-${kind}`,
      placement: null,
      quote: "selected",
    }));
    const queryClient = marginQueryClient();
    const owner = { issueKey: issue.key, kind: "issue" } as const;
    const createComment = spyOn(api, "createComment").mockRejectedValue(
      new ApiError(503, { code: "UNAVAILABLE", error: "the server is down" })
    );
    jest.useFakeTimers();
    try {
      act(() => {
        heldSends(queryClient).send(marginComposeSendKey(specArtifact.id), {
          anchor: markComposerAnchor,
          ask: { multiple: false, options: [], urgency: "med" },
          draft: { body: "Stopped words", replacement: "" },
          edit: undefined,
          kind: "comment",
          owner,
          plainDelivery: "steer",
          replyTo: null,
          sendKey: "stopped-send",
        });
      });
      await end(queryClient, createComment);
    } finally {
      realClock();
    }
    const view = renderMarginWithBridge(fake.bridge, undefined, queryClient);
    const stoppedNote = stoppedWriteNote("your comment", "posted", { method: "POST", stopped });
    const movedWords = new SendMovedError({ owner, replyTo: null }).message;

    try {
      await screen.findByText(stoppedNote);
      await user.click(screen.getByText("Compose second"));
      const offer = (await screen.findByText(offerLine("selected"))).closest('[role="status"]');
      expect({
        draft: offer?.textContent?.includes("Stopped words") ?? false,
        stoppedNoteLeft: screen.queryByText(stoppedNote) !== null,
        stoppedWords: offer?.textContent?.includes(movedWords) ?? false,
      }).toEqual({ draft: true, stoppedNoteLeft: false, stoppedWords: true });

      await user.click(screen.getByRole("button", { name: "Use my draft" }));
      const taken = screen.getByRole("form", { name: "Comment composer" });
      expect({
        field: within(taken).getByLabelText<HTMLTextAreaElement>("Comment").value,
        offered: screen.queryByText(offerLine("selected")) !== null,
        stoppedWords: within(taken).queryByText(movedWords) !== null,
      }).toEqual({ field: "Stopped words", offered: false, stoppedWords: true });
      await user.click(within(taken).getByRole("button", { name: "Discard draft" }));
      expect({
        compose: screen.queryAllByRole("textbox", { name: "Comment" }).length,
        stoppedWords: screen.queryByText(movedWords) !== null,
      }).toEqual({ compose: 0, stoppedWords: false });
    } finally {
      view.unmount();
      createComment.mockRestore();
    }
  }
);

test("Use my draft puts back an ask's options and settings with its question, offered as an ask", async () => {
  const user = userEvent.setup();
  const fake = fakeBridge((markId, kind) => ({
    markId: `${markId}-${kind}`,
    placement: null,
    quote: markId.startsWith("m-1") ? "selected" : "second",
  }));
  const view = renderMarginWithBridge(fake.bridge);
  const composer = () => screen.getByRole("form", { name: "Comment composer" });
  const switchToAsk = async () => {
    const kinds = within(composer()).getByRole("group", { name: "Kind" });
    await user.click(within(kinds).getByRole("button", { name: "Ask" }));
    await within(composer()).findByLabelText("Question");
  };
  const askFields = () => {
    const shown = within(composer());
    return {
      description: shown.getByLabelText<HTMLInputElement>("Option 1 description").value,
      disabled: shown.getByLabelText("Option 1 label").closest("fieldset[disabled]") !== null,
      first: shown.getByLabelText<HTMLInputElement>("Option 1 label").value,
      high: shown.getByRole("button", { name: "High" }).getAttribute("aria-pressed"),
      multiple: shown.queryByRole("checkbox", { name: "Allow multiple", checked: true }) !== null,
      question: shown.getByLabelText<HTMLTextAreaElement>("Question").value,
      second: shown.queryByLabelText<HTMLInputElement>("Option 2 label")?.value ?? "(none)",
    };
  };

  try {
    await user.click(screen.getByRole("button", { name: "Compose first" }));
    await screen.findByRole("form", { name: "Comment composer" });
    await switchToAsk();
    const first = within(composer());
    await user.click(first.getByLabelText("Question"));
    await user.paste("Which one?");
    await user.click(first.getByRole("button", { name: "High" }));
    await user.click(first.getByRole("checkbox", { name: "Allow multiple" }));
    await user.click(first.getByLabelText("Option 1 label"));
    await user.paste("Ship");
    await user.click(first.getByLabelText("Option 1 description"));
    await user.paste("Proceed now");
    await user.click(first.getByRole("button", { name: "Add option" }));
    await user.click(first.getByLabelText("Option 2 label"));
    await user.paste("Hold");

    await user.click(screen.getByText("Compose second"));
    await screen.findByText(
      "You wrote this draft as an ask, for other words: “selected”. It is kept here:"
    );
    const asComment = screen.queryByText(offerLine("selected")) !== null;
    await switchToAsk();
    const asAsk = screen.queryByText(offerLine("selected")) !== null;
    const refused = [
      within(composer()).getByRole<HTMLButtonElement>("checkbox", { name: "Allow multiple" }),
      ...["Add option", "Remove option 1"].map((name) =>
        within(composer()).getByRole<HTMLButtonElement>("button", { name })
      ),
    ];
    for (const control of refused) {
      expect(heldNotDisabled(control, control.textContent ?? "")).toBe(true);
      expect(control).toHaveAccessibleDescription("Use your draft or discard it before you send.");
      expect(control.tabIndex).toBe(-1);
      await user.click(control);
    }
    const waiting = askFields();
    await user.click(screen.getByRole("button", { name: "Use my draft" }));
    expect({ asAsk, asComment, taken: askFields(), waiting }).toEqual({
      asAsk: true,
      asComment: false,
      taken: {
        description: "Proceed now",
        disabled: false,
        first: "Ship",
        high: "true",
        multiple: true,
        question: "Which one?",
        second: "Hold",
      },
      waiting: {
        description: "",
        disabled: true,
        first: "",
        high: "false",
        multiple: false,
        question: "",
        second: "(none)",
      },
    });
  } finally {
    view.unmount();
  }
});

test("a suggestion compose that offers a draft when its issue closes stays with it, offers only Discard my draft, and ends once it is dropped", async () => {
  const user = userEvent.setup();
  const fake = fakeBridge((markId, kind) => ({
    markId: `${markId}-${kind}`,
    placement: null,
    quote: markId.startsWith("m-1") ? "selected" : "second",
  }));
  const queryClient = marginQueryClient();
  const view = renderMarginWithBridge(fake.bridge, undefined, queryClient);
  try {
    await user.click(screen.getByRole("button", { name: "Compose first" }));
    const first = await screen.findByRole("form", { name: "Comment composer" });
    await user.click(within(first).getByLabelText("Comment"));
    await user.paste("why?");
    await user.click(screen.getByText("Compose second"));
    await screen.findByText(offerLine("selected"));
    const second = screen.getByRole("form", { name: "Comment composer" });
    const kinds = within(second).getByRole("group", { name: "Kind" });
    await user.click(within(kinds).getByRole("button", { name: "Suggest" }));
    await within(second).findByLabelText("Reason");
    act(() => {
      queryClient.setQueryData(["issue", issue.key], {
        ...issue,
        closed_at: "2026-09-09T01:00:00Z",
      });
    });
    await waitFor(() => expect(screen.queryByRole("group", { name: "Kind" })).toBeNull());
    const closed = screen.getByRole("form", { name: "Comment composer" });
    const offer = within(closed)
      .getByText(/for other words: “selected”/)
      .closest('[role="status"]');
    expect({
      draft: offer?.textContent?.includes("why?") ?? false,
      drop: within(closed).queryByRole("button", { name: "Discard my draft" }) !== null,
      sendRefused:
        within(closed).queryAllByText("This issue is closed. Reopen it to send.").length > 0,
      take: within(closed).queryByRole("button", { name: "Use my draft" }) !== null,
    }).toEqual({ draft: true, drop: true, sendRefused: true, take: false });

    await user.click(within(closed).getByRole("button", { name: "Discard my draft" }));
    await waitFor(() =>
      expect(screen.queryByRole("form", { name: "Comment composer" })).toBeNull()
    );
  } finally {
    view.unmount();
  }
});

async function orphanedAskHref(id: string): Promise<string> {
  const queryClient = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
  });
  const orphanedAsk: Ask = {
    ...anchoredAsk,
    anchor: {
      artifact_id: "artifact-1",
      block_id: null,
      mark_id: "m-2",
      orphaned: true,
      quote: "Review",
      version: 1,
    },
    id,
  };
  queryClient.setQueryData(["issue", issue.key], issue);
  seedMarginAsks(queryClient, [orphanedAsk]);
  queryClient.setQueryData(["user-state"], {});
  queryClient.setQueryData(issueMarginCommentsKey(issue.key, issue.primary_artifact_id), []);
  const getAsk = answerAskThreads(orphanedAsk);
  const view = render(
    <MemoryRouter initialEntries={[buildIssuePath({ key: issue.key, kind: "issue" })]}>
      <QueryClientProvider client={queryClient}>
        <MarginProvider>
          <Margin />
        </MarginProvider>
      </QueryClientProvider>
    </MemoryRouter>
  );

  try {
    const link = await screen.findByRole<HTMLAnchorElement>("link", { name: "View original text" });
    return link.href;
  } finally {
    view.unmount();
    getAsk.mockRestore();
  }
}

test("Margin links an orphaned ask to its original document version", async () => {
  const url = new URL(await orphanedAskHref("ask-1"));
  expect(`${url.pathname}${url.search}${url.hash}`).toBe(
    "/issues/CORE-1/artifacts/spec?v=1&ask=ask-1"
  );
});

test("View original keeps an ask id that holds an ampersand or a number sign whole", async () => {
  const id = "a&b#c?d e";
  const { searchParams } = new URL(await orphanedAskHref(id));
  expect(searchParams.get("v")).toBe("1");
  expect(searchParams.get("ask")).toBe(id);
});

test("the desktop margin takes no width on a route that has no margin", async () => {
  const queryClient = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
  });
  queryClient.setQueryData(["user-state"], {});
  const getIssue = spyOn(api, "getIssue").mockResolvedValue(issue);
  const listIssueAsks = spyOn(api, "listIssueAsks").mockResolvedValue([]);
  const listComments = spyOn(api, "listCommentThreads").mockResolvedValue(commentThreadPage([]));
  const originalMatchMedia = window.matchMedia;
  const originalInnerWidth = window.innerWidth;
  const innerWidthDescriptor = Object.getOwnPropertyDescriptor(window, "innerWidth");
  Object.defineProperty(window, "innerWidth", { configurable: true, value: 1280 });
  window.matchMedia = (() =>
    ({
      addEventListener: () => {},
      addListener: () => {},
      dispatchEvent: () => true,
      matches: false,
      media: "",
      onchange: null,
      removeEventListener: () => {},
      removeListener: () => {},
    }) as MediaQueryList) as typeof window.matchMedia;
  const inbox = render(
    <MemoryRouter initialEntries={["/"]}>
      <QueryClientProvider client={queryClient}>
        <MarginProvider>
          <Margin />
        </MarginProvider>
      </QueryClientProvider>
    </MemoryRouter>
  );

  try {
    expect(screen.queryByTestId("desktop-margin-shell")).not.toBeInTheDocument();
    expect(screen.queryByRole("separator", { name: "Resize margin" })).not.toBeInTheDocument();
    expect(
      screen.queryByText("Open an issue or document to review its margin.")
    ).not.toBeInTheDocument();
  } finally {
    inbox.unmount();
  }

  const onIssue = render(
    <MemoryRouter initialEntries={[buildIssuePath({ key: issue.key, kind: "issue" })]}>
      <QueryClientProvider client={queryClient}>
        <MarginProvider>
          <Margin />
        </MarginProvider>
      </QueryClientProvider>
    </MemoryRouter>
  );

  try {
    expect(await screen.findByTestId("desktop-margin-shell")).toBeTruthy();
  } finally {
    onIssue.unmount();
    getIssue.mockRestore();
    listIssueAsks.mockRestore();
    listComments.mockRestore();
    window.matchMedia = originalMatchMedia;
    if (innerWidthDescriptor === undefined) {
      Object.defineProperty(window, "innerWidth", {
        configurable: true,
        value: originalInnerWidth,
      });
    } else {
      Object.defineProperty(window, "innerWidth", innerWidthDescriptor);
    }
  }
});

test("desktop margin resize handle supports keyboard adjustments and reset", async () => {
  const user = userEvent.setup();
  const queryClient = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
  });
  queryClient.setQueryData(["issue", issue.key], issue);
  seedMarginAsks(queryClient, []);
  queryClient.setQueryData(["user-state"], {});
  queryClient.setQueryData(issueMarginCommentsKey(issue.key, issue.primary_artifact_id), []);
  const originalMatchMedia = window.matchMedia;
  const originalInnerWidth = window.innerWidth;
  const innerWidthDescriptor = Object.getOwnPropertyDescriptor(window, "innerWidth");
  Object.defineProperty(window, "innerWidth", { configurable: true, value: 1280 });
  window.matchMedia = (() =>
    ({
      addEventListener: () => {},
      addListener: () => {},
      dispatchEvent: () => true,
      matches: false,
      media: "",
      onchange: null,
      removeEventListener: () => {},
      removeListener: () => {},
    }) as MediaQueryList) as typeof window.matchMedia;
  function ResizableMargin(): ReactNode {
    const [width, setWidth] = useState(384);
    return <Margin onWidthChange={setWidth} width={width} />;
  }
  const view = render(
    <MemoryRouter initialEntries={[buildIssuePath({ key: issue.key, kind: "issue" })]}>
      <QueryClientProvider client={queryClient}>
        <MarginProvider>
          <ResizableMargin />
        </MarginProvider>
      </QueryClientProvider>
    </MemoryRouter>
  );

  try {
    const handle = await screen.findByRole("separator", { name: "Resize margin" });
    expect(screen.getByTestId("desktop-margin-shell").getAttribute("style")).toContain(
      "width: 384px"
    );

    handle.focus();
    await user.keyboard("{ArrowLeft}");
    await waitFor(() =>
      expect(screen.getByTestId("desktop-margin-shell").getAttribute("style")).toContain(
        "width: 408px"
      )
    );

    await user.dblClick(handle);
    await waitFor(() =>
      expect(screen.getByTestId("desktop-margin-shell").getAttribute("style")).toContain(
        "width: 384px"
      )
    );
  } finally {
    view.unmount();
    window.matchMedia = originalMatchMedia;
    if (innerWidthDescriptor === undefined) {
      Object.defineProperty(window, "innerWidth", {
        configurable: true,
        value: originalInnerWidth,
      });
    } else {
      Object.defineProperty(window, "innerWidth", innerWidthDescriptor);
    }
  }
});

test("margin keeps an ask draft through parent, width, and viewport layout updates", async () => {
  const user = userEvent.setup();
  const queryClient = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
  });
  queryClient.setQueryData(["issue", issue.key], issue);
  seedMarginAsks(queryClient, []);
  queryClient.setQueryData(["user-state"], {});
  queryClient.setQueryData(issueMarginCommentsKey(issue.key, issue.primary_artifact_id), []);
  const originalMatchMedia = window.matchMedia;
  const originalInnerWidth = window.innerWidth;
  const innerWidthDescriptor = Object.getOwnPropertyDescriptor(window, "innerWidth");
  Object.defineProperty(window, "innerWidth", { configurable: true, value: 1280 });
  const changeListeners: Array<(event: Event) => void> = [];
  let compact = false;
  window.matchMedia = ((query: string) =>
    ({
      addEventListener: (type: string, listener: EventListenerOrEventListenerObject | null) => {
        if (type === "change" && typeof listener === "function") {
          changeListeners.push(listener);
        }
      },
      addListener: () => {},
      dispatchEvent: () => true,
      get matches() {
        return query === COMPACT_VIEWPORT_QUERY && compact;
      },
      media: query,
      onchange: null,
      removeEventListener: () => {},
      removeListener: () => {},
    }) as MediaQueryList) as typeof window.matchMedia;
  function MarginHarness(): ReactNode {
    const [parentRender, setParentRender] = useState(0);
    const [width, setWidth] = useState(384);
    return (
      <>
        <button onClick={() => setParentRender((current) => current + 1)} type="button">
          Rerender parent
        </button>
        <output aria-label="Parent render">{parentRender}</output>
        <Margin onWidthChange={setWidth} width={width} />
      </>
    );
  }
  const view = render(
    <MemoryRouter initialEntries={[buildIssuePath({ key: issue.key, kind: "issue" })]}>
      <QueryClientProvider client={queryClient}>
        <MarginProvider>
          <OpenAskComposerButton />
          <MarginHarness />
        </MarginProvider>
      </QueryClientProvider>
    </MemoryRouter>
  );

  try {
    await screen.findByText("No comments, asks, or suggestions on this document.");
    await user.click(screen.getByRole("button", { name: "Open ask composer" }));
    const question = await screen.findByLabelText("Question");
    await user.click(question);
    await user.paste("Keep this draft");

    await user.click(screen.getByRole("button", { name: "Rerender parent" }));
    expect(screen.getByLabelText("Parent render").textContent).toBe("1");
    expect((screen.getByLabelText("Question") as HTMLTextAreaElement).value).toBe(
      "Keep this draft"
    );

    screen.getByRole("separator", { name: "Resize margin" }).focus();
    await user.keyboard("{ArrowLeft}");
    await waitFor(() =>
      expect(screen.getByTestId("desktop-margin-shell").getAttribute("style")).toContain(
        "width: 408px"
      )
    );
    expect((screen.getByLabelText("Question") as HTMLTextAreaElement).value).toBe(
      "Keep this draft"
    );

    act(() => {
      compact = true;
      for (const listener of changeListeners) {
        listener(new Event("change"));
      }
    });
    await waitFor(() =>
      expect(screen.queryByTestId("desktop-margin-shell")).not.toBeInTheDocument()
    );

    act(() => {
      compact = false;
      for (const listener of changeListeners) {
        listener(new Event("change"));
      }
    });
    await waitFor(() =>
      expect((screen.getByLabelText("Question") as HTMLTextAreaElement).value).toBe(
        "Keep this draft"
      )
    );
  } finally {
    view.unmount();
    window.matchMedia = originalMatchMedia;
    if (innerWidthDescriptor === undefined) {
      Object.defineProperty(window, "innerWidth", {
        configurable: true,
        value: originalInnerWidth,
      });
    } else {
      Object.defineProperty(window, "innerWidth", innerWidthDescriptor);
    }
  }
});

const documentArtifact = {
  ...specArtifact,
  issue_key: null,
  primary: false,
};

test("Back to a document margin cannot restore an answered ask from a read that was already out", async () => {
  const user = userEvent.setup();
  const other = { ...documentArtifact, id: "other-project-document", slug: "other-notes-md" };
  const path = buildProjectPath({
    kind: "document",
    project: documentArtifact.project,
    slug: documentArtifact.slug,
  });
  const otherPath = buildProjectPath({
    kind: "document",
    project: other.project,
    slug: other.slug,
  });
  const question = { ...anchoredAsk, artifact_id: documentArtifact.id, issue_key: null };
  const pending = { ...unanchoredAsk, artifact_id: documentArtifact.id, issue_key: null };
  const answered: Ask = {
    ...question,
    answer: { at: "2026-09-10T00:01:00Z", selected: ["Ship"], text: null, user: "alice" },
    state: "answered",
  };
  const key = ["artifact", documentArtifact.id, "asks"];
  const client = new DispatchQueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
  });
  client.setQueryData(["whoami"], { kind: "user", login: "alice" });
  for (const artifact of [documentArtifact, other]) {
    client.setQueryData(["artifact-ref", `${artifact.project}/${artifact.slug}`], artifact);
    client.setQueryData(["artifact", artifact.id, "comments"], []);
  }
  client.setQueryData(["artifact", other.id, "asks"], []);
  client.setQueryData(key, [question, pending]);
  const stale = Promise.withResolvers<Ask[]>();
  const fresh = Promise.withResolvers<Ask[]>();
  let reads = 0;
  const lists = spyOn(api, "listArtifactAsks").mockImplementation((id) => {
    if (id !== documentArtifact.id) return Promise.resolve([]);
    return reads++ === 0 ? stale.promise : fresh.promise;
  });
  const comments = spyOn(api, "listArtifactComments").mockResolvedValue([]);
  const getAsk = answerAskThreads(question, pending);
  const write = answerAskAnswers().mockResolvedValue(answered);
  const view = render(
    <MemoryRouter initialEntries={[path]}>
      <QueryClientProvider client={client}>
        <MarginProvider>
          <Link to={otherPath}>Read the other document</Link>
          <BackToPreviousDocument />
          <LocationLabel />
          <Margin />
        </MarginProvider>
      </QueryClientProvider>
    </MemoryRouter>
  );
  try {
    const card = await marginAskCard(question.id, "needs-you");
    await user.click(within(card).getByRole("radio", { name: "Ship" }));
    await act(async () => {
      void client.refetchQueries({ exact: true, queryKey: key });
    });
    await waitFor(() => expect(lists).toHaveBeenCalledWith(documentArtifact.id, "all"));
    const updates = client.getQueryState(key)?.dataUpdateCount ?? 0;
    await user.click(within(card).getByRole("button", { name: /^Answer$/ }));
    await waitFor(() => expect(write).toHaveBeenCalled());
    await waitFor(() => expect(client.isMutating()).toBe(0));
    await user.click(screen.getByRole("link", { name: "Read the other document" }));
    expect(screen.getByLabelText("Current path").textContent).toBe(otherPath);
    await act(async () => stale.resolve([question, pending]));
    await waitFor(() =>
      expect(client.getQueryState(key)?.dataUpdateCount).toBeGreaterThan(updates)
    );
    await user.click(screen.getByRole("button", { name: "Back" }));
    expect(screen.getByLabelText("Current path").textContent).toBe(path);
    expect(await marginAskCard(pending.id, "needs-you")).toBeVisible();
    expect(
      document.querySelector(`[data-margin-item="${question.id}"][data-margin-section="needs-you"]`)
    ).toBeNull();
  } finally {
    stale.resolve([answered, pending]);
    fresh.resolve([answered, pending]);
    view.unmount();
    client.clear();
    for (const spy of [write, getAsk, comments, lists]) spy.mockRestore();
  }
});

function documentComment(id: string, body: string, replyTo: string | null = null): Comment {
  return {
    ...comment,
    anchor: {
      artifact_id: documentArtifact.id,
      block_id: null,
      mark_id: `${id}-mark`,
      orphaned: false,
      quote: body,
      version: 1,
    },
    body,
    id,
    issue_key: null,
    reply_to: replyTo,
  };
}

function renderDocumentMargin(comments: Comment[]) {
  const queryClient = new QueryClient({
    defaultOptions: {
      mutations: { retry: false },
      queries: { retry: false, staleTime: Number.POSITIVE_INFINITY },
    },
  });
  queryClient.setQueryData(["whoami"], { kind: "user", login: "alice" });
  queryClient.setQueryData(
    ["artifact-ref", `${documentArtifact.project}/${documentArtifact.slug}`],
    documentArtifact
  );
  queryClient.setQueryData(["artifact", documentArtifact.id, "asks"], []);
  queryClient.setQueryData(["artifact", documentArtifact.id, "comments"], comments);
  const listArtifactComments = spyOn(api, "listArtifactComments").mockResolvedValue(comments);
  const getCommentBody = spyOn(api, "getCommentBody").mockImplementation(async (id) => ({
    answer: {
      blocks: [],
      body: comments.find((comment) => comment.id === id)?.body ?? "",
      id,
      indexed: false,
    },
    etag: '"0"',
  }));
  const listArtifactAsks = spyOn(api, "listArtifactAsks").mockResolvedValue([]);
  const view = render(
    <MemoryRouter
      initialEntries={[
        buildProjectPath({
          kind: "document",
          project: documentArtifact.project,
          slug: documentArtifact.slug,
        }),
      ]}
    >
      <QueryClientProvider client={queryClient}>
        <MarginProvider>
          <Margin />
        </MarginProvider>
      </QueryClientProvider>
    </MemoryRouter>
  );
  return {
    getCommentBody,
    listArtifactAsks,
    listArtifactComments,
    queryClient,
    view,
    restore: () => {
      view.unmount();
      getCommentBody.mockRestore();
      listArtifactAsks.mockRestore();
      listArtifactComments.mockRestore();
    },
  };
}

async function expandThreadCard(user: UserEvent, card: HTMLElement): Promise<void> {
  const collapsed = card.querySelector<HTMLButtonElement>('button[aria-expanded="false"]');
  if (collapsed === null) {
    throw new Error("Expected a collapsed thread card.");
  }
  await user.click(collapsed);
}

async function saveMarginEdit(user: UserEvent, card: HTMLElement, body: string): Promise<void> {
  await expandThreadCard(user, card);
  await waitFor(() =>
    expect(within(card).getAllByRole("button", { name: "Edit" })).toHaveLength(1)
  );
  await user.click(within(card).getByRole("button", { name: "Edit" }));
  const field = screen.getByLabelText("Edit comment");
  await user.click(field);
  await user.keyboard("{Control>}a{/Control}");
  await user.paste(body);
  await user.click(screen.getByRole("button", { name: "Save" }));
}

test("Margin keeps sibling edit controls hidden while an owner save is pending", async () => {
  const user = userEvent.setup();
  const saving = documentComment("saving-comment", "Saving comment");
  const sibling = documentComment("sibling-comment", "Sibling comment");
  const save = Promise.withResolvers<Comment>();
  const editComment = spyOn(api, "saveCommentBody").mockImplementation(() => save.promise);
  const { getCommentBody, listArtifactAsks, listArtifactComments, view } = renderDocumentMargin([
    saving,
    sibling,
  ]);

  try {
    const savingCard = await screen.findByTestId(`margin-comment-${saving.id}`);
    await saveMarginEdit(user, savingCard, "Updated saving comment");
    await waitFor(() =>
      expect(editComment).toHaveBeenCalledWith(
        commentBodyRequest(saving.id, { body: "Updated saving comment" }, '"0"'),
        keyedAttempt
      )
    );

    const siblingCard = screen.getByTestId(`margin-comment-${sibling.id}`);
    await expandThreadCard(user, siblingCard);
    await waitFor(() =>
      expect(within(siblingCard).queryAllByRole("button", { name: "Edit" })).toHaveLength(0)
    );
    expect((within(siblingCard).getByLabelText("Reply") as HTMLTextAreaElement).disabled).toBe(
      false
    );

    await act(async () => {
      save.resolve(saving);
      await save.promise;
    });
    await waitFor(() =>
      expect(within(siblingCard).getAllByRole("button", { name: "Edit" })).toHaveLength(1)
    );
  } finally {
    save.resolve(saving);
    view.unmount();
    editComment.mockRestore();
    listArtifactComments.mockRestore();
    getCommentBody.mockRestore();
    listArtifactAsks.mockRestore();
  }
});

test("Margin restores edit controls and the draft when an owner save rejects", async () => {
  const user = userEvent.setup();
  const root = documentComment("root-comment", "Root comment");
  const reply = documentComment("reply-comment", "Reply comment", root.id);
  const save = Promise.withResolvers<Comment>();
  const editComment = spyOn(api, "saveCommentBody").mockImplementation(() => save.promise);
  const { getCommentBody, listArtifactAsks, listArtifactComments, view } = renderDocumentMargin([
    root,
    reply,
  ]);

  try {
    const card = await screen.findByTestId(`margin-comment-${root.id}`);
    await expandThreadCard(user, card);
    await waitFor(() =>
      expect(within(card).getAllByRole("button", { name: "Edit" })).toHaveLength(2)
    );
    await user.click(within(card).getAllByRole("button", { name: "Edit" })[0] as HTMLElement);
    const field = screen.getByLabelText("Edit comment");
    await user.click(field);
    await user.keyboard("{Control>}a{/Control}");
    await user.paste("Draft survives");
    await user.click(screen.getByRole("button", { name: "Save" }));
    await waitFor(() =>
      expect(editComment).toHaveBeenCalledWith(
        commentBodyRequest(root.id, { body: "Draft survives" }, '"0"'),
        keyedAttempt
      )
    );
    expect(within(card).queryAllByRole("button", { name: "Edit" })).toHaveLength(0);
    expect((screen.getByLabelText("Reply") as HTMLTextAreaElement).disabled).toBe(false);

    await act(async () => {
      save.reject(new Error("offline"));
      await Promise.resolve();
    });
    await screen.findByRole("alert");
    await waitFor(() =>
      expect(within(card).getAllByRole("button", { name: "Edit" })).toHaveLength(2)
    );
    expect((screen.getByLabelText("Edit comment") as HTMLTextAreaElement).value).toBe(
      "Draft survives"
    );
  } finally {
    save.resolve(root);
    view.unmount();
    editComment.mockRestore();
    listArtifactComments.mockRestore();
    getCommentBody.mockRestore();
    listArtifactAsks.mockRestore();
  }
});

for (const timing of ["before", "after"] as const) {
  test(`Send, its thread resolved ${timing} the answer, hands the focus on once its write lands`, async () => {
    const user = userEvent.setup();
    const restoreViewport = stubViewport(1280);
    const restoreFocus = emulateChromiumFocusFixup();
    const root = documentComment(`root-${timing}`, "An open thread");
    const resolved = { ...root, resolved: true };
    const reply = documentComment(`reply-${timing}`, "A reply", root.id);
    const sent = Promise.withResolvers<Comment>();
    const read = Promise.withResolvers<Comment[]>();
    const create = spyOn(api, "createArtifactComment").mockReturnValue(sent.promise);
    const { getCommentBody, listArtifactAsks, listArtifactComments, queryClient, view } =
      renderDocumentMargin([root]);
    listArtifactComments.mockReturnValue(read.promise);

    try {
      const card = await screen.findByTestId(`margin-comment-${root.id}`);
      await expandThreadCard(user, card);
      await user.type(within(card).getByRole("textbox", { name: "Reply" }), reply.body);
      const send = within(card).getByRole("button", { name: "Send" });
      act(() => send.focus());
      await user.keyboard("{Enter}");
      expect(create).toHaveBeenCalledTimes(1);

      if (timing === "before") {
        act(() =>
          queryClient.setQueryData(["artifact", documentArtifact.id, "comments"], [resolved])
        );
        expect(send).toBeInTheDocument();
      }
      await act(async () => sent.resolve(reply));
      if (timing === "after") {
        await afterFrameAndTasks();
        expect(send).toBeInTheDocument();
      }
      await act(async () => read.resolve([resolved, reply]));
      const folded = await screen.findByRole("button", { name: "Resolved (1)" });
      expect(send).not.toBeInTheDocument();
      await afterFrameAndTasks();
      expect(document.activeElement).toBe(folded);
    } finally {
      sent.resolve(reply);
      read.resolve([resolved, reply]);
      view.unmount();
      create.mockRestore();
      getCommentBody.mockRestore();
      listArtifactAsks.mockRestore();
      listArtifactComments.mockRestore();
      restoreFocus();
      restoreViewport();
    }
  });
}

for (const press of ["Send", "Retry"] as const) {
  test(
    press === "Send"
      ? "Send on a decided suggestion hands the focus on once its write lands"
      : "Retry hands the focus on at its press",
    async () => {
      const user = userEvent.setup();
      const restoreViewport = stubViewport(1280);
      const restoreFocus = emulateChromiumFocusFixup();
      const root = {
        ...documentComment(`suggestion-${press}`, "Suggested wording"),
        suggestion: { accepted: null, replace_with: "New words" },
      };
      const decided = {
        ...root,
        resolved: true,
        resolved_at: "2026-09-10T00:02:00Z",
        resolved_by: { id: "alice", kind: "user" } as const,
        suggestion: { ...root.suggestion, accepted: true },
      };
      answerRequests(
        http.get(`/api/v2/comments/${root.id}`, () =>
          Response.json({
            ...decided,
            replies: [],
            suggestion_decision: { actor: decided.resolved_by, at: decided.resolved_at },
          })
        )
      );
      const reply = documentComment(`reply-${press}`, "A reply", root.id);
      const refused = Promise.withResolvers<Comment>();
      const sent = Promise.withResolvers<Comment>();
      const create = spyOn(api, "createArtifactComment")
        .mockReturnValueOnce(refused.promise)
        .mockReturnValueOnce(sent.promise);
      const { getCommentBody, listArtifactAsks, listArtifactComments, queryClient, view } =
        renderDocumentMargin([root]);
      listArtifactComments.mockResolvedValue([decided, reply]);

      try {
        const card = await screen.findByTestId(`margin-comment-${root.id}`);
        await expandThreadCard(user, card);
        await user.type(within(card).getByRole("textbox", { name: "Reply" }), reply.body);
        const send = within(card).getByRole("button", { name: "Send" });
        act(() => send.focus());
        await user.keyboard("{Enter}");
        expect(create).toHaveBeenCalledTimes(1);
        act(() =>
          queryClient.setQueryData(["artifact", documentArtifact.id, "comments"], [decided])
        );
        const offline = new ApiError(409, { code: "UNAVAILABLE", error: "Try again" });
        await act(async () => refused.reject(offline));
        await within(card).findByRole("alert");
        const pressed = within(card).getByRole("button", { name: press });
        act(() => pressed.focus());
        await user.keyboard("{Enter}");
        expect(create).toHaveBeenCalledTimes(2);
        await afterFrameAndTasks();
        if (press === "Retry") {
          expect(pressed).not.toBeInTheDocument();
          expect(document.activeElement).toBe(send);
        }

        await act(async () => sent.resolve(reply));
        const folded = await screen.findByRole("button", { name: "Resolved (1)" });
        expect(send).not.toBeInTheDocument();
        await afterFrameAndTasks();
        expect(document.activeElement).toBe(folded);
      } finally {
        refused.resolve(reply);
        sent.resolve(reply);
        view.unmount();
        create.mockRestore();
        getCommentBody.mockRestore();
        listArtifactAsks.mockRestore();
        listArtifactComments.mockRestore();
        restoreFocus();
        restoreViewport();
      }
    }
  );
}

test("Save hands the focus on once its write lands", async () => {
  const user = userEvent.setup();
  const restoreWidth = stubViewport(1280);
  const stopFocusFixup = emulateChromiumFocusFixup();
  const root = documentComment("edit-focus", "Before");
  const changed = { ...root, body: "After" };
  const answer = Promise.withResolvers<Comment>();
  const edit = answerCommentBodies().mockImplementation(() =>
    answer.promise.then(({ body, id }) => ({ blocks: null, body, id, indexed: false }))
  );
  const margin = renderDocumentMargin([root]);
  margin.listArtifactComments.mockResolvedValue([changed]);
  try {
    const card = await screen.findByTestId(`margin-comment-${root.id}`);
    await expandThreadCard(user, card);
    await user.click(within(card).getByRole("button", { name: "Edit" }));
    const field = within(card).getByRole("textbox", { name: "Edit comment" });
    await user.clear(field);
    await user.type(field, changed.body);
    const save = within(card).getByRole("button", { name: "Save" });
    act(() => save.focus());
    await user.keyboard("{Enter}");
    expect(edit).toHaveBeenCalledTimes(1);
    await act(async () => answer.resolve(changed));
    expect(save).not.toBeInTheDocument();
    await afterFrameAndTasks();
    expect<(Element | null)[]>(within(card).getAllByRole("button")).toContain(
      document.activeElement
    );
  } finally {
    answer.resolve(changed);
    margin.restore();
    edit.mockRestore();
    stopFocusFixup();
    restoreWidth();
  }
});

for (const action of ["Accept", "Reject", "Resolve"] as const) {
  test(`${action} hands the focus on at its press`, async () => {
    const user = userEvent.setup();
    const restoreWidth = stubViewport(1280);
    const stopFocusFixup = emulateChromiumFocusFixup();
    const isSuggestion = action === "Accept" || action === "Reject";
    const root = {
      ...documentComment(`root-${action}`, "A comment to review"),
      suggestion: isSuggestion ? { accepted: null, replace_with: "New words" } : null,
    };
    const changed = {
      ...root,
      resolved: true,
      suggestion:
        root.suggestion === null ? null : { ...root.suggestion, accepted: action === "Accept" },
    };
    const sibling = documentComment(`other-${action}`, "Another comment");
    const answer = Promise.withResolvers<Comment>();
    const write = spyOn(
      api,
      action === "Accept"
        ? "acceptComment"
        : action === "Reject"
          ? "rejectComment"
          : "resolveComment"
    ).mockReturnValue(answer.promise);
    const margin = renderDocumentMargin([root, sibling]);
    margin.listArtifactComments.mockResolvedValue([changed, sibling]);
    try {
      const card = await screen.findByTestId(`margin-comment-${root.id}`);
      if (!isSuggestion) await expandThreadCard(user, card);
      const control = within(card).getByRole("button", {
        name: isSuggestion ? `${action} suggestion` : action,
      });
      act(() => control.focus());
      await user.keyboard("{Enter}");
      expect(write).toHaveBeenCalledTimes(1);
      expect(control).not.toBeInTheDocument();
      await afterFrameAndTasks();
      const aside = within(screen.getByRole("complementary", { name: "Review margin" }));
      expect<(Element | null)[]>([
        ...aside.getAllByRole("button"),
        aside.getByRole("tab", { name: "Comments" }),
      ]).toContain(document.activeElement);
      await act(async () => answer.resolve(changed));
    } finally {
      answer.resolve(changed);
      margin.restore();
      write.mockRestore();
      stopFocusFixup();
      restoreWidth();
    }
  });
}

for (const name of ["Send", "Ask"] as const) {
  test(`${name} in the composer hands the focus on once its write lands`, async () => {
    const user = userEvent.setup();
    const restoreWidth = stubViewport(1280);
    const stopFocusFixup = emulateChromiumFocusFixup();
    const fake = fakeBridge((markId) => ({
      markId: `${markId}-ask`,
      placement: null,
      quote: "selected",
    }));
    const sent = Promise.withResolvers<Comment>();
    const asked = Promise.withResolvers<Ask>();
    const createComment = spyOn(api, "createComment").mockReturnValue(sent.promise);
    const createAsk = answerRoute<(...args: unknown[]) => Promise<Ask>>(
      "POST",
      "/api/v2/issues/*/asks"
    ).mockReturnValue(asked.promise);
    const view = renderMarginWithBridge(fake.bridge);
    try {
      await user.click(screen.getByRole("button", { name: "Compose first" }));
      const form = await screen.findByRole("form", { name: "Comment composer" });
      if (name === "Ask") {
        await user.click(
          within(within(form).getByRole("group", { name: "Kind" })).getByRole("button", { name })
        );
      }
      await user.type(within(form).getByLabelText(name === "Ask" ? "Question" : "Comment"), "Why?");
      const send = within(form).getAllByRole("button", { name }).at(-1) as HTMLElement;
      act(() => send.focus());
      await user.keyboard("{Enter}");
      if (name === "Ask") expect(createAsk).toHaveBeenCalledTimes(1);
      else expect(createComment).toHaveBeenCalledTimes(1);
      await act(async () => {
        sent.resolve(comment);
        asked.resolve(anchoredAsk);
      });
      expect(send).not.toBeInTheDocument();
      await afterFrameAndTasks();
      const comments = screen.getByRole("tab", { name: "Comments" });
      expect(document.activeElement).toBe(comments);
      expect(comments).toHaveAttribute("aria-selected", "true");
    } finally {
      sent.resolve(comment);
      asked.resolve(anchoredAsk);
      view.unmount();
      createComment.mockRestore();
      createAsk.mockRestore();
      stopFocusFixup();
      restoreWidth();
    }
  });
}

for (const [key, press] of [
  ["Ctrl+Enter", "{Control>}{Enter}{/Control}"],
  ["Enter", "{Enter}"],
] as const) {
  test(`${key} on Allow multiple hands the focus on once the ask it sent lands`, async () => {
    const user = userEvent.setup();
    const restoreWidth = stubViewport(1280);
    const stopFocusFixup = emulateChromiumFocusFixup();
    const fake = fakeBridge((markId) => ({
      markId: `${markId}-ask`,
      placement: null,
      quote: "selected",
    }));
    const asked = Promise.withResolvers<Ask>();
    const createAsk = answerRoute<(...args: unknown[]) => Promise<Ask>>(
      "POST",
      "/api/v2/issues/*/asks"
    ).mockReturnValue(asked.promise);
    const view = renderMarginWithBridge(fake.bridge);
    try {
      await user.click(screen.getByRole("button", { name: "Compose first" }));
      const form = within(await screen.findByRole("form", { name: "Comment composer" }));
      await user.click(
        within(form.getByRole("group", { name: "Kind" })).getByRole("button", { name: "Ask" })
      );
      await user.type(form.getByLabelText("Question"), "Why?");
      const box = form.getByRole("checkbox", { name: "Allow multiple" });
      act(() => box.focus());
      await user.keyboard(press);
      await waitFor(() => expect(createAsk).toHaveBeenCalledTimes(1));
      expect(box).toHaveFocus();
      await act(async () => asked.resolve(anchoredAsk));
      expect(box).not.toBeInTheDocument();
      await afterFrameAndTasks();
      const comments = screen.getByRole("tab", { name: "Comments" });
      expect(document.activeElement).toBe(comments);
      expect(comments).toHaveAttribute("aria-selected", "true");
    } finally {
      asked.resolve(anchoredAsk);
      view.unmount();
      createAsk.mockRestore();
      stopFocusFixup();
      restoreWidth();
    }
  });
}

test.each(["reader request", "stored arrival"] as const)(
  "after the reader closes Details, a compose's %s keeps its own opening behavior",
  async (source) => {
    const user = userEvent.setup();
    const client = detailsDrawerClient();
    const viewport = stubViewport(DESKTOP_WIDTH);
    const fill: MarginFill = (content) => content;
    const held: { cancel?: () => void; arrive?: () => void } = {};
    function Composes(): ReactNode {
      useFillMarginSlot(fill);
      const { cancelCompose, composes, revealCompose } = useMargin();
      held.arrive = () => revealCompose(markComposerAnchor.artifact);
      held.cancel = () => {
        const compose = composes.get(markComposerAnchor.artifact);
        if (compose?.open !== undefined) cancelCompose(markComposerAnchor.artifact, compose.seq);
      };
      return <MarkComposerProbe />;
    }
    const view = render(
      <MemoryRouter initialEntries={[buildIssuePath({ key: issue.key, kind: "issue" })]}>
        <QueryClientProvider client={client}>
          <DetailsDrawerShell>
            <Composes />
          </DetailsDrawerShell>
        </QueryClientProvider>
      </MemoryRouter>
    );
    try {
      await user.click(screen.getByRole("button", { name: "Compose first" }));
      const composer = await screen.findByRole("form", { name: "Comment composer" });
      const field = within(composer).getByRole("textbox", { name: "Comment" });
      await user.click(field);
      await user.paste("Still the reader's draft");
      const drawer = screen.getByTestId("desktop-margin-shell");
      expect(drawer).not.toHaveAttribute("hidden");
      await user.click(screen.getByTestId("details-close"));
      expect(drawer, "the setup did not close Details").toHaveAttribute("hidden");
      if (source === "reader request") {
        await user.click(screen.getByRole("button", { name: "Compose second" }));
        await act(nextFrame);
        expect(drawer, "a new reader compose did not reopen Details").not.toHaveAttribute("hidden");
        expect(
          within(screen.getByRole("form", { name: "Comment composer" })).getByText("second")
        ).toBeDefined();
      } else {
        act(() => held.arrive?.());
        await act(nextFrame);
        expect(drawer, "a stored compose arrival reopened reader-closed Details").toHaveAttribute(
          "hidden"
        );
        expect(composer.isConnected, "the stored arrival lost the held composer").toBe(true);
        expect(field).toHaveValue("Still the reader's draft");
      }
    } finally {
      await act(async () => {
        held.cancel?.();
        await Promise.resolve();
      });
      view.unmount();
      client.clear();
      viewport();
    }
  }
);

const COMPACT_WIDTH = 1100;

async function holdRefusedCompose(queryClient: QueryClient): Promise<() => void> {
  const createComment = spyOn(api, "createComment").mockRejectedValue(REFUSAL);
  const sendKey = marginComposeSendKey(specArtifact.id);
  act(() => {
    heldSends(queryClient).send(sendKey, {
      anchor: markComposerAnchor,
      ask: { multiple: false, options: [], urgency: "med" },
      draft: { body: "Kept words", replacement: "" },
      edit: undefined,
      kind: "comment",
      owner: { issueKey: issue.key, kind: "issue" },
      plainDelivery: "steer",
      replyTo: null,
      sendKey: "refused-send",
    });
  });
  await waitFor(() => expect(heldSends(queryClient).get(sendKey)?.status).toBe("refused"));
  return () => createComment.mockRestore();
}

test("a held compose whose threads come in after the reader acted elsewhere opens no review panel and moves no focus", async () => {
  const user = userEvent.setup();
  const queryClient = marginClient([]);
  queryClient.removeQueries({ queryKey: ["comments", issue.key] });
  const threads = Promise.withResolvers<Comment[]>();
  const reads = [
    spyOn(api, "getIssue").mockResolvedValue(issue),
    spyOn(api, "getInbox").mockResolvedValue([]),
    spyOn(api, "listCommentThreads").mockImplementation(async () =>
      commentThreadPage(await threads.promise)
    ),
  ];
  const restoreCompose = await holdRefusedCompose(queryClient);
  const restoreViewport = stubViewport(COMPACT_WIDTH);
  const view = render(
    marginPage(
      queryClient,
      <>
        <RegisterDocument />
        <button type="button">Reopen issue</button>
      </>
    )
  );
  try {
    await waitFor(() =>
      expect(screen.getByLabelText("Margin review items")).toHaveAttribute("aria-busy", "true")
    );
    const reader = screen.getByRole("button", { name: "Reopen issue" });
    await user.click(reader);
    expect(reader, "the reader's press left the focus off their control").toHaveFocus();

    await act(async () => threads.resolve([]));
    await waitFor(() =>
      expect(screen.getByLabelText("Margin review items")).not.toHaveAttribute("aria-busy")
    );
    await act(nextFrame);
    expect(document.activeElement, "the held compose's arrival took the reader's focus").toBe(
      reader
    );
    const sheet = screen.getByTestId("margin-sheet");
    const composer = within(sheet).getByRole("form", { name: "Comment composer" });
    expect({
      expanded: sheet.getAttribute("data-expanded"),
      note: noteIn(composer),
      text: within(composer).getByLabelText<HTMLTextAreaElement>("Comment").value,
    }).toEqual({ expanded: "false", note: "refused", text: "Kept words" });
  } finally {
    view.unmount();
    restoreViewport();
    restoreCompose();
    for (const read of reads) read.mockRestore();
  }
});

test("a held compose whose composer appears at the column's width after the reader acted takes no focus", async () => {
  const user = userEvent.setup();
  const queryClient = marginClient([]);
  queryClient.removeQueries({ queryKey: ["issue", issue.key] });
  const issueRead = Promise.withResolvers<IssueDetails>();
  const reads = [
    spyOn(api, "getIssue").mockImplementation(() => issueRead.promise),
    spyOn(api, "getInbox").mockResolvedValue([]),
    spyOn(api, "listCommentThreads").mockResolvedValue(commentThreadPage([])),
  ];
  const restoreCompose = await holdRefusedCompose(queryClient);
  const restoreViewport = stubViewport(DESKTOP_WIDTH);
  const view = render(
    marginPage(
      queryClient,
      <>
        <RegisterDocument />
        <button type="button">Reopen issue</button>
      </>
    )
  );
  try {
    const reader = screen.getByRole("button", { name: "Reopen issue" });
    await user.click(reader);
    expect(reader, "the reader's press left the focus off their control").toHaveFocus();

    await act(async () => issueRead.resolve(issue));
    const composer = await screen.findByRole("form", { name: "Comment composer" });
    await act(nextFrame);
    expect(reader, "the held compose's late composer took the reader's focus").toHaveFocus();
    expect({
      note: noteIn(composer),
      text: within(composer).getByLabelText<HTMLTextAreaElement>("Comment").value,
    }).toEqual({ note: "refused", text: "Kept words" });
  } finally {
    view.unmount();
    restoreViewport();
    restoreCompose();
    for (const read of reads) read.mockRestore();
  }
});

test.each(["a compact viewport", "the column's width"] as const)(
  "a compose the reader opens on %s takes the focus in its field",
  async (at) => {
    const user = userEvent.setup();
    const queryClient = marginClient([]);
    const reads = [
      spyOn(api, "getIssue").mockResolvedValue(issue),
      spyOn(api, "getInbox").mockResolvedValue([]),
      spyOn(api, "listCommentThreads").mockResolvedValue(commentThreadPage([])),
    ];
    const compact = at === "a compact viewport";
    const restoreViewport = stubViewport(compact ? COMPACT_WIDTH : DESKTOP_WIDTH);
    const view = render(
      marginPage(
        queryClient,
        <>
          <RegisterDocument />
          <MarkComposerProbe />
        </>
      )
    );

    try {
      await user.click(screen.getByRole("button", { name: "Compose first" }));
      const composer = await screen.findByRole("form", { name: "Comment composer" });
      await act(nextFrame);
      expect(
        within(composer).getByLabelText("Comment"),
        "the reader's compose put no focus in its field"
      ).toHaveFocus();
      if (compact) {
        expect(screen.getByTestId("margin-sheet")).toHaveAttribute("data-expanded", "true");
      }
    } finally {
      view.unmount();
      restoreViewport();
      for (const read of reads) read.mockRestore();
    }
  }
);

test.each(["compact panel", "column rail", "compact Comments tab", "column Comments tab"] as const)(
  "a kept compose first shown by the reader's %s focuses once",
  async (opening) => {
    const compact = opening.startsWith("compact");
    const user = userEvent.setup();
    const client = marginClient([]);
    client.removeQueries({ queryKey: ["issue", issue.key] });
    const read = Promise.withResolvers<IssueDetails>();
    const reads = [
      spyOn(api, "getIssue").mockImplementation(() => read.promise),
      spyOn(api, "getInbox").mockResolvedValue([]),
      spyOn(api, "listCommentThreads").mockResolvedValue(commentThreadPage([])),
    ];
    const restoreCompose = await holdRefusedCompose(client);
    const viewport = stubViewport(compact ? COMPACT_WIDTH : DESKTOP_WIDTH);
    function KeptMargin(): ReactNode {
      const [collapsed, setCollapsed] = useState(opening === "column rail");
      return (
        <>
          <RegisterDocument />
          <button type="button">Reader control</button>
          <Margin collapsed={collapsed} onCollapsedChange={setCollapsed} />
        </>
      );
    }
    const view = render(
      <MemoryRouter initialEntries={[buildIssuePath({ key: issue.key, kind: "spec" })]}>
        <QueryClientProvider client={client}>
          <MarginProvider>
            <KeptMargin />
          </MarginProvider>
        </QueryClientProvider>
      </MemoryRouter>
    );
    try {
      if (opening.includes("Comments tab")) {
        if (compact) {
          await user.click(screen.getByRole("button", { name: /^Open review panel/ }));
        }
        await user.click(screen.getByRole("tab", { name: "Pinned" }));
      } else {
        await user.click(screen.getByRole("button", { name: "Reader control" }));
      }
      await act(async () => read.resolve(issue));
      await waitFor(() =>
        expect(screen.getByTestId("margin-sheet").querySelector("[data-margin-composer]")).not.toBe(
          null
        )
      );
      const sheet = screen.getByTestId("margin-sheet");
      const field = within(sheet).getByLabelText<HTMLTextAreaElement>("Comment");
      expect(field.value).toBe("Kept words");
      expect(field, "the hidden kept compose took focus before opening").not.toHaveFocus();
      if (opening === "compact panel") {
        expect(sheet).toHaveAttribute("data-expanded", "false");
        await user.click(screen.getByRole("button", { name: /^Open review panel/ }));
      } else if (opening === "column rail") {
        expect(screen.getByTestId("margin-rail")).toBeDefined();
        await user.click(screen.getByRole("button", { name: "Show margin" }));
      } else {
        expect(screen.getByRole("tab", { name: "Pinned" })).toHaveAttribute(
          "aria-selected",
          "true"
        );
        await user.click(screen.getByRole("tab", { name: "Comments" }));
      }
      await waitFor(() =>
        expect(
          document.activeElement,
          "the reader's explicit kept-compose opening did not focus its field"
        ).toBe(field)
      );
      const composer = field.closest("form");
      if (composer === null) throw new Error("the kept field has no composer form");
      expect(noteIn(composer)).toBe("refused");

      await user.click(screen.getByRole("tab", { name: "Pinned" }));
      const comments = screen.getByRole("tab", { name: "Comments" });
      await user.click(comments);
      expect(
        document.activeElement,
        "a second Comments switch repeated the composer's autofocus"
      ).toBe(comments);
      await act(async () => {
        client.setQueryData(["issue", issue.key], { ...issue, title: "Updated" });
      });
      await act(nextFrame);
      expect(document.activeElement, "a passive read repeated the composer's autofocus").toBe(
        comments
      );
      expect(field.value).toBe("Kept words");
    } finally {
      view.unmount();
      viewport();
      restoreCompose();
      for (const request of reads) request.mockRestore();
    }
  }
);

test.each(["removed", "disabled", "hidden", "focus moved", "own compact dialog"] as const)(
  "a delayed compose handles %s before its first focus placement",
  async (loss) => {
    const user = userEvent.setup();
    const client = marginClient([]);
    client.removeQueries({ queryKey: ["issue", issue.key] });
    const read = Promise.withResolvers<IssueDetails>();
    const reads = [
      spyOn(api, "getIssue").mockImplementation(() => read.promise),
      spyOn(api, "getInbox").mockResolvedValue([]),
      spyOn(api, "listCommentThreads").mockResolvedValue(commentThreadPage([])),
    ];
    const compact = loss === "own compact dialog";
    const viewport = stubViewport(compact ? COMPACT_WIDTH : DESKTOP_WIDTH);
    const stopFixup = emulateChromiumFocusFixup();
    const view = render(
      marginPage(
        client,
        <>
          <RegisterDocument />
          <div>
            <MarkComposerProbe />
          </div>
          <button type="button">Elsewhere</button>
        </>
      )
    );
    try {
      const source = screen.getByRole("button", { name: "Compose first" });
      await user.click(source);
      if (!compact) expect(source).toHaveFocus();
      else {
        const dialog = screen.getByRole("dialog", { name: "Review panel" });
        expect(dialog.contains(document.activeElement), "the compose opened no dialog").toBe(true);
      }
      expect(screen.queryByRole("form", { name: "Comment composer" })).toBe(null);
      const elsewhere = screen.getByText("Elsewhere");
      await act(async () => {
        if (loss === "removed") source.remove();
        else if (loss === "disabled") source.setAttribute("disabled", "");
        else if (loss === "hidden") {
          source.hidden = true;
          source.blur();
        } else if (loss === "focus moved") elsewhere.focus();
      });
      const expected = compact
        ? document.activeElement
        : loss === "focus moved"
          ? elsewhere
          : document.body;
      expect(document.activeElement, "the setup did not lose or move the source focus").toBe(
        expected
      );
      await act(async () => read.resolve(issue));
      const composer = await screen.findByRole("form", { name: "Comment composer" });
      await act(nextFrame);
      if (compact) {
        await waitFor(() =>
          expect(
            document.activeElement,
            "the delayed compose lost its own compact-dialog landing"
          ).toBe(within(composer).getByLabelText("Comment"))
        );
      } else {
        expect(
          document.activeElement,
          "the delayed compose took focus after the source loss or move"
        ).toBe(expected);
      }
      expect(within(composer).getByText("selected")).toBeDefined();
    } finally {
      view.unmount();
      stopFixup();
      viewport();
      for (const request of reads) request.mockRestore();
    }
  }
);

test("Answer and Comments stay scoped through the answer's refresh, and Pinned reads the whole issue", async () => {
  const user = userEvent.setup();
  const queryClient = new DispatchQueryClient({
    defaultOptions: {
      mutations: { retry: false },
      queries: { retry: false, staleTime: Number.POSITIVE_INFINITY },
    },
  });
  queryClient.setQueryData(["issue", issue.key], issue);
  const scopedKey = issueDocumentAsksQuery(issue.key, specArtifact.id).queryKey;
  const pinnedKey = issueAsksQuery(issue.key).queryKey;
  const answered: Ask = {
    ...unanchoredAsk,
    answer: { at: "2026-09-10T00:01:00Z", selected: ["Ship"], text: null, user: "alice" },
    state: "answered",
  };
  const openRows = [askRow(anchoredAsk)];
  queryClient.setQueryData(scopedKey, [askRow(unanchoredAsk), ...openRows]);
  queryClient.setQueryData(["user-state"], {
    [issue.key]: {
      dismissed: [pinnedItemMarker(`ask:${answered.id}`)],
      last_read_seq: 0,
      pinned: false,
      seq: 0,
    },
  });
  queryClient.setQueryData(issueMarginCommentsKey(issue.key, specArtifact.id), []);
  const getAsk = answerAskThreads(unanchoredAsk, anchoredAsk);
  const getIssue = spyOn(api, "getIssue").mockResolvedValue(issue);
  const write = Promise.withResolvers<Ask>();
  const refresh = Promise.withResolvers<IssueAskRow[]>();
  const refusedPinned = Promise.withResolvers<IssueAskRow[]>();
  const pinnedRows = [askRow(answered), ...openRows];
  const listIssueAsks = spyOn(api, "listIssueAsks")
    .mockReturnValueOnce(refresh.promise)
    .mockReturnValueOnce(refusedPinned.promise)
    .mockResolvedValueOnce(pinnedRows);
  const answerAsk = answerAskAnswers().mockReturnValue(write.promise);
  const wasOnline = onlineManager.isOnline();
  const view = render(
    <MemoryRouter initialEntries={[buildIssuePath({ key: issue.key, kind: "issue" })]}>
      <QueryClientProvider client={queryClient}>
        <MarginProvider>
          <Margin />
        </MarginProvider>
      </QueryClientProvider>
    </MemoryRouter>
  );
  try {
    const card = await marginAskCard(unanchoredAsk.id, "needs-you");
    expect(card).toBeVisible();
    const margin = within(screen.getByTestId("margin-sheet"));
    const comments = margin.getByRole("tab", { name: "Comments" });
    expect(listIssueAsks).not.toHaveBeenCalled();
    await user.click(within(card).getByRole("radio", { name: "Ship" }));
    await user.click(within(card).getByRole("button", { name: "Answer" }));
    await waitFor(() => expect(answerAsk).toHaveBeenCalledTimes(1));
    expect(listIssueAsks).not.toHaveBeenCalled();

    await act(async () => write.resolve(answered));
    const scopedCall: IssueAskCall = [issue.key, "all", specArtifact.id, true];
    await waitFor(() => expect(listIssueAsks.mock.calls).toEqual([scopedCall]));
    await act(async () => refresh.resolve(openRows));
    await waitFor(() => {
      expect(queryClient.isMutating()).toBe(0);
      expect(queryClient.getQueryData<IssueAskRow[]>(scopedKey)).toEqual(openRows);
    });
    expect(card).not.toBeInTheDocument();

    await user.click(comments);
    await act(nextFrame);
    expect(comments).toHaveAttribute("aria-selected", "true");
    expect(await marginAskCard(anchoredAsk.id, "needs-you")).toBeVisible();
    expect(listIssueAsks.mock.calls).toEqual([scopedCall]);
    expect(queryClient.getQueryData(pinnedKey)).toBeUndefined();

    const pinned = margin.getByRole("tab", { name: "Pinned" });
    await user.click(pinned);
    expect(pinned).toHaveAttribute("aria-selected", "true");
    const wholeCall: IssueAskCall = [issue.key, "all"];
    await waitFor(() => expect(listIssueAsks.mock.calls).toEqual([scopedCall, wholeCall]));
    const emptyWhileLoading = margin.queryByText("No pinned items.");
    await act(async () => refusedPinned.reject(new Error("offline")));
    const problem = await margin.findByText("Could not load this issue's asks.");
    expect(problem).toBeVisible();
    expect(emptyWhileLoading).toBeNull();
    expect(margin.queryByText("No pinned items.")).not.toBeInTheDocument();
    const retry = within(margin.getByRole("alert")).getByRole("button", { name: "Retry" });
    act(() => {
      onlineManager.setOnline(false);
      retry.focus();
    });
    await user.keyboard("{Enter}");
    await waitFor(() => expect(queryClient.getQueryState(pinnedKey)?.fetchStatus).toBe("paused"));
    await act(nextFrame);
    expect(retry).toHaveAttribute("aria-disabled", "true");
    expect(retry).toHaveFocus();
    expect(listIssueAsks.mock.calls).toEqual([scopedCall, wholeCall]);
    act(() => onlineManager.setOnline(true));
    expect(await margin.findByText(answered.question)).toBeVisible();
    expect(margin.getByRole("button", { name: "Unpin" })).toBeVisible();
    expect(margin.queryByRole("heading", { name: "Needs you" })).not.toBeInTheDocument();
    expect(margin.queryByText("Could not load this issue's asks.")).not.toBeInTheDocument();
    expect(listIssueAsks.mock.calls).toEqual([scopedCall, wholeCall, wholeCall]);
    expect(queryClient.getQueryData<IssueAskRow[]>(pinnedKey)).toEqual(pinnedRows);
  } finally {
    write.resolve(answered);
    refresh.resolve(openRows);
    view.unmount();
    queryClient.clear();
    onlineManager.setOnline(wasOnline);
    answerAsk.mockRestore();
    getAsk.mockRestore();
    getIssue.mockRestore();
    listIssueAsks.mockRestore();
  }
});
