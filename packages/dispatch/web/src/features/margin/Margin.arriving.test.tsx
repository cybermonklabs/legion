import { expect, spyOn, test } from "bun:test";
import { hashKey, type QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, render, screen, waitFor, within } from "@testing-library/react";
import userEvent, { type UserEvent } from "@testing-library/user-event";
import { type ReactNode, useState } from "react";
import { MemoryRouter, useLocation, useNavigate } from "react-router-dom";

import { commentThreadPage } from "../../__tests__/comment-fixture";
import {
  BODY,
  heldIn,
  marginCard,
  marginClient,
  noteIn,
  openMarginThread,
  replyField,
  threadA,
  threadB,
} from "../../__tests__/draft-matrix-fixture";
import { pressHeld } from "../../__tests__/held-press";
import { sentRequest, stopSend } from "../../__tests__/stop-late-write";
import { ApiError, api } from "../../api/client";
import type { Comment, IssueDetails } from "../../api/types";
import { heldSends } from "../conversation/held-sends";
import { buildIssuePath } from "../refs/page-routes";
import { ErrorBoundary } from "../shell/ErrorBoundary";
import { Margin } from "./Margin";
import { MarginProvider, marginComposeKeptKey, marginReplySendKey } from "./margin-context";
import { DESKTOP_WIDTH, issue, specArtifact, stubViewport } from "./margin-fixture";

const secondIssue: IssueDetails = {
  ...issue,
  artifacts: [{ ...specArtifact, id: "artifact-2", issue_key: "CORE-2" }],
  key: "CORE-2",
  number: 2,
  primary_artifact_id: "artifact-2",
  title: "Second issue",
};

function MarginAsTheAppDrawsIt(): ReactNode {
  const { pathname } = useLocation();
  return (
    <ErrorBoundary region="the margin" resetKey={pathname}>
      <Margin />
    </ErrorBoundary>
  );
}

function Page(): ReactNode {
  const navigate = useNavigate();
  const [shown, setShown] = useState(true);
  return (
    <>
      <button
        onClick={() => navigate(buildIssuePath({ key: secondIssue.key, kind: "issue" }))}
        type="button"
      >
        Open second issue
      </button>
      <button onClick={() => setShown((current) => !current)} type="button">
        {shown ? "Take the margin away" : "Draw the margin again"}
      </button>
      {shown ? <MarginAsTheAppDrawsIt /> : null}
    </>
  );
}

interface Drawn {
  readonly answer: (key: string, comments: readonly Comment[]) => Promise<void>;
  readonly issueReads: () => number;
  readonly refuse: (key: string, error: unknown) => Promise<void>;
  readonly restore: () => void;
  readonly user: UserEvent;
}

interface HeldRead {
  readonly promise: Promise<Comment[]>;
  readonly reject: (error: unknown) => void;
  readonly resolve: (comments: Comment[]) => void;
}

function drawPage(
  queryClient: QueryClient,
  issueRead?: unknown,
  issueAnswers: readonly (() => Promise<IssueDetails>)[] = []
): Drawn {
  const reads = new Map<string, HeldRead>();
  const read = (key: string) => {
    const known = reads.get(key);
    if (known !== undefined) return known;
    const made = Promise.withResolvers<Comment[]>();
    reads.set(key, made);
    return made;
  };
  const listComments = spyOn(api, "listCommentThreads").mockImplementation(async (key) =>
    commentThreadPage(await read(key).promise)
  );
  const answers = [...issueAnswers];
  const getIssue = spyOn(api, "getIssue").mockImplementation(async (key: string) => {
    const next = answers.shift();
    if (next !== undefined) return next();
    if (issueRead !== undefined) throw issueRead;
    return key === secondIssue.key ? secondIssue : issue;
  });
  const restoreViewport = stubViewport(DESKTOP_WIDTH);
  const view = render(
    <MemoryRouter initialEntries={[buildIssuePath({ key: issue.key, kind: "issue" })]}>
      <QueryClientProvider client={queryClient}>
        <MarginProvider>
          <Page />
        </MarginProvider>
      </QueryClientProvider>
    </MemoryRouter>
  );
  return {
    answer: async (key, comments) => {
      await act(async () => read(key).resolve([...comments]));
    },
    issueReads: () => getIssue.mock.calls.length,
    refuse: async (key, error) => {
      await act(async () => read(key).reject(error));
    },
    restore: () => {
      view.unmount();
      restoreViewport();
      listComments.mockRestore();
      getIssue.mockRestore();
    },
    user: userEvent.setup(),
  };
}

function threadsUnread(): QueryClient {
  const queryClient = marginClient([]);
  queryClient.removeQueries({ queryKey: ["comments", issue.key] });
  queryClient.setQueryData(["issue", secondIssue.key], secondIssue);
  queryClient.setQueryData(["asks", secondIssue.key], []);
  queryClient.setQueryData(
    ["asks", secondIssue.key, "document", secondIssue.primary_artifact_id, "include-open"],
    []
  );
  return queryClient;
}

function busy(): string | null {
  const sheet = screen.queryByTestId("margin-sheet");
  if (sheet === null) return "no margin";
  const cards = within(sheet).queryByLabelText("Margin review items");
  return cards === null ? "no card list" : cards.getAttribute("aria-busy");
}

async function marginArrives(): Promise<void> {
  await waitFor(() => {
    const sheet = screen.queryByTestId("margin-sheet");
    if (sheet === null) {
      const alert = screen.queryByRole("alert")?.textContent ?? "nothing in its place";
      throw new Error(`waited for the margin to arrive, and no margin is on screen: ${alert}`);
    }
    expect(
      within(sheet).getByLabelText("Margin review items").getAttribute("aria-busy"),
      "the card list's aria-busy, which the margin's arrival on the document clears"
    ).toBeNull();
  });
}

test("the margin is aria-busy until its arrival has run, and the thread it opens is open as it clears", async () => {
  const queryClient = threadsUnread();
  const createComment = spyOn(api, "createComment");
  await stopSend(
    queryClient,
    marginReplySendKey(threadA.id),
    sentRequest(BODY, {
      actor: threadA.author,
      excerpt: "",
      id: threadA.id,
      parentKind: "comment",
    }),
    [createComment]
  );
  const page = drawPage(queryClient);
  try {
    expect(busy()).toBe("true");
    await page.answer(issue.key, [threadA, threadB]);
    await marginArrives();
    expect({
      expanded: marginCard(threadA.id).getAttribute("aria-expanded"),
      note: noteIn(marginCard(threadA.id)),
    }).toEqual({ expanded: "true", note: "stopped" });
  } finally {
    page.restore();
    createComment.mockRestore();
  }
});

test("an arrival after the reader acted elsewhere opens no held thread and moves no focus, and still clears", async () => {
  const queryClient = threadsUnread();
  const createComment = spyOn(api, "createComment");
  const replyKey = marginReplySendKey(threadA.id);
  await stopSend(
    queryClient,
    replyKey,
    sentRequest(BODY, {
      actor: threadA.author,
      excerpt: "",
      id: threadA.id,
      parentKind: "comment",
    }),
    [createComment]
  );
  const page = drawPage(queryClient);
  try {
    expect(busy()).toBe("true");
    await page.user.keyboard("{Shift}");
    await page.answer(issue.key, [threadA, threadB]);
    await marginArrives();
    expect(document.activeElement, "the arrival took the focus into the held thread").toBe(
      document.body
    );
    expect({
      expanded: marginCard(threadA.id).getAttribute("aria-expanded"),
      held: heldSends(queryClient).get(replyKey) !== undefined,
    }).toEqual({ expanded: "false", held: true });

    await openMarginThread(page.user, threadA.id);
    await waitFor(() =>
      expect(
        replyField(marginCard(threadA.id)),
        "the reader's own press put no focus in the reply"
      ).toHaveFocus()
    );
    expect(heldIn(marginCard(threadA.id))).toEqual({ note: "stopped", text: BODY });
  } finally {
    page.restore();
    createComment.mockRestore();
  }
});

test("the margin clears its aria-busy on a document that holds no drafts", async () => {
  const page = drawPage(threadsUnread());
  try {
    expect(busy()).toBe("true");
    await page.answer(issue.key, []);
    await marginArrives();
    expect({
      composes: screen.queryAllByRole("textbox", { name: "Comment" }).length,
      empty: screen.queryByText("No comments, asks, or suggestions on this document.") !== null,
    }).toEqual({ composes: 0, empty: true });
  } finally {
    page.restore();
  }
});

test("the margin clears its aria-busy when the document's threads read fails", async () => {
  const page = drawPage(threadsUnread());
  try {
    expect(busy()).toBe("true");
    await page.refuse(issue.key, new ApiError(503, { code: "UNAVAILABLE", error: "down" }));
    await marginArrives();
    expect(screen.queryByText("Could not load this document's comments.")).not.toBeNull();
  } finally {
    page.restore();
  }
});

test("the margin is never aria-busy when the issue read fails, since it has no document to arrive on", async () => {
  const queryClient = threadsUnread();
  queryClient.removeQueries({ queryKey: ["issue", issue.key] });
  const page = drawPage(queryClient, new ApiError(503, { code: "UNAVAILABLE", error: "down" }));
  try {
    await screen.findByText("Could not load this issue's margin.");
    expect({
      busy: screen.getByTestId("margin-sheet").querySelectorAll("[aria-busy]").length,
      cards: busy(),
    }).toEqual({ busy: 0, cards: "no card list" });
  } finally {
    page.restore();
  }
});

test("the margin's error for its issue stays while its Retry reads, and refuses a second press", async () => {
  const queryClient = threadsUnread();
  queryClient.removeQueries({ queryKey: ["issue", issue.key] });
  const second = Promise.withResolvers<IssueDetails>();
  const page = drawPage(queryClient, undefined, [
    () => Promise.reject(new ApiError(503, { code: "UNAVAILABLE", error: "down" })),
    () => second.promise,
  ]);
  try {
    await screen.findByText("Could not load this issue's margin.");
    const retry = screen.getByRole("button", { name: "Retry" });
    await pressHeld(page.user, retry, { name: "Retrying…", sent: () => page.issueReads() - 1 });
    expect(screen.getByText("Could not load this issue's margin.")).toBeInTheDocument();
    await act(async () => second.resolve(issue));
    await waitFor(() => expect(screen.queryByText("Could not load this issue's margin.")).toBeNull());
  } finally {
    page.restore();
  }
});

test("a document left before its arrival leaves no aria-busy on the next, once that one arrives", async () => {
  const page = drawPage(threadsUnread());
  try {
    expect(busy()).toBe("true");
    await page.user.click(screen.getByRole("button", { name: "Open second issue" }));
    expect(busy()).toBe("true");
    await page.answer(secondIssue.key, []);
    await marginArrives();
    await page.answer(issue.key, [threadA]);
    expect(busy()).toBe(null);
  } finally {
    page.restore();
  }
});

test("an arrival on one document does not clear the aria-busy of the next", async () => {
  const page = drawPage(threadsUnread());
  try {
    await page.answer(issue.key, [threadA]);
    await marginArrives();
    await page.user.click(screen.getByRole("button", { name: "Open second issue" }));
    expect(busy()).toBe("true");
    await page.answer(secondIssue.key, []);
    await marginArrives();
  } finally {
    page.restore();
  }
});

test("a margin taken away while aria-busy leaves nothing busy, and drawn again it clears at its own arrival", async () => {
  const page = drawPage(threadsUnread());
  try {
    expect(busy()).toBe("true");
    await page.user.click(screen.getByRole("button", { name: "Take the margin away" }));
    expect(document.querySelectorAll("[aria-busy]").length).toBe(0);
    await page.answer(issue.key, [threadA]);
    expect({
      busy: document.querySelectorAll("[aria-busy]").length,
      margin: busy(),
    }).toEqual({ busy: 0, margin: "no margin" });
    await page.user.click(screen.getByRole("button", { name: "Draw the margin again" }));
    await marginArrives();
    expect(marginCard(threadA.id)).toBeInTheDocument();
  } finally {
    page.restore();
  }
});

test("an arrival that throws leaves nothing aria-busy: the margin's error boundary shows its alert in its place", async () => {
  const queryClient = threadsUnread();
  const store = heldSends(queryClient);
  const read = store.get.bind(store);
  const keptKey = hashKey(marginComposeKeptKey(specArtifact.id));
  const get = spyOn(store, "get").mockImplementation((key) => {
    if (hashKey(key) === keptKey) throw new Error("the held sends could not be read");
    return read(key);
  });
  const page = drawPage(queryClient);
  try {
    expect(busy()).toBe("true");
    await page.answer(issue.key, [threadA]);
    const alert = await screen.findByRole("alert");
    expect({
      alert: [
        alert.textContent?.includes("Something went wrong in the margin.") ?? false,
        alert.textContent?.includes("the held sends could not be read") ?? false,
      ],
      busy: document.querySelectorAll("[aria-busy]").length,
      margin: busy(),
    }).toEqual({ alert: [true, true], busy: 0, margin: "no margin" });
  } finally {
    page.restore();
    get.mockRestore();
  }
});

const UNAVAILABLE = new ApiError(503, { code: "UNAVAILABLE", error: "down" });

const noDocument: IssueDetails = { ...issue, artifacts: [], primary_artifact_id: "" };

test("the margin's Retry of its issue read keeps the focus, refuses a second press and says it is busy while the read runs", async () => {
  const queryClient = threadsUnread();
  queryClient.removeQueries({ queryKey: ["issue", issue.key] });
  const retried = Promise.withResolvers<IssueDetails>();
  const page = drawPage(queryClient, undefined, [
    async () => noDocument,
    async () => {
      throw UNAVAILABLE;
    },
    () => retried.promise,
  ]);
  try {
    await waitFor(() => expect(page.issueReads()).toBe(1));
    await act(async () => queryClient.invalidateQueries({ queryKey: ["issue", issue.key] }));
    const sheet = screen.getByTestId("margin-sheet");
    await within(sheet).findByText("Could not load this issue's margin.");
    expect(page.issueReads()).toBe(2);
    const retry = within(sheet).getByRole("button", { name: "Retry" });
    await pressHeld(page.user, retry, { name: "Retry", sent: () => page.issueReads() - 2 });
    expect(retry).toHaveAccessibleName("Retrying…");
  } finally {
    await act(async () => retried.resolve(noDocument));
    page.restore();
  }
});

test("the margin's Retry of a first issue read that failed hands the focus on when its press takes the error away", async () => {
  const queryClient = threadsUnread();
  queryClient.removeQueries({ queryKey: ["issue", issue.key] });
  const retried = Promise.withResolvers<IssueDetails>();
  const page = drawPage(queryClient, undefined, [
    async () => {
      throw UNAVAILABLE;
    },
    () => retried.promise,
  ]);
  try {
    const sheet = await screen.findByTestId("margin-sheet");
    await within(sheet).findByText("Could not load this issue's margin.");
    const retry = within(sheet).getByRole("button", { name: "Retry" });
    act(() => retry.focus());
    await page.user.keyboard("{Enter}");
    await waitFor(() => expect(retry).not.toBeInTheDocument());
    expect(page.issueReads()).toBe(2);
    expect(document.activeElement).not.toBe(document.body);
    expect(document.activeElement?.isConnected).toBe(true);
  } finally {
    await act(async () => retried.resolve(noDocument));
    page.restore();
  }
});
