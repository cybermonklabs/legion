import { afterEach, beforeAll, describe, expect, type Mock, spyOn, test } from "bun:test";
import type { QueryClient } from "@tanstack/react-query";
// biome-ignore lint/style/noRestrictedImports: this file keeps the motion hold's bare pointermove over the hidden list and its pointerleave, which user-event has no form for: its hover sends a fixed mouse sequence to a row, which the list's hand would hold.
import { act, fireEvent, screen, waitFor, within } from "@testing-library/react";
import userEvent, { type UserEvent } from "@testing-library/user-event";

import { disarm } from "../../__tests__/armed-press";
import { backdropOf } from "../../__tests__/dialog-backdrop";
import { jump, onFakeClock } from "../../__tests__/fake-clock";
import { elementPaint, elementTimingObserver, spyOnRum } from "../../__tests__/first-screen-timing";
import { afterFrameAndTasks } from "../../__tests__/frames";
import { pickIn } from "../../__tests__/issue-picks";
import { keyedAttempt } from "../../__tests__/keyed-attempt";
import { type FocusMove, watchMoves } from "../../__tests__/laid-out-rows";
import { type WatchedScroll, watchScrolls } from "../../__tests__/scroll-box";
import {
  answerAskAnswers,
  answerAskDeclines,
  answerAskSnoozes,
  answerInboxDismisses,
  answerIssueComments,
  answerIssuePatches,
} from "../../__tests__/send-answers";
import { ApiError, api } from "../../api/client";
import { inboxQuery, myRepliesKey } from "../../api/queries";
import type { InboxRow, Issue, MyRepliesResponse, MyReplyRow } from "../../api/types";
import { armHandOff, holdHandOff, pressArmed, pressMadeIn } from "../../components/focus-place";
import { PRIORITY_TRIGGER_SELECTOR } from "../../components/list/priority";
import { firstVisibleTarget } from "../../lib/browser-timing-draws";
import type * as BrowserTimings from "../../lib/browser-timings";
import * as browserTimings from "../../lib/browser-timings";
import { FIRST_SCREEN_TARGETS } from "../../lib/browser-timings";
import type { rumMark } from "../../lib/rum";
import { PRESS_LIMIT_MS, TIMING_MARK } from "../../lib/timing-contract";
import { focusVisibleRing } from "../../theme/shell-classes";
import { emulateChromiumFocusFixup } from "../issue-page/chromium-focus-fixup";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { formTree, withoutFormComments } from "../refs/task-form-drawing-fixture";
import { appKeymap } from "../shell/keymap";
import { plannerAgentRow, replyRow } from "../threads/replies-fixture";
import { setAnswerDraft, setAnswerPick } from "./answer-drafts";
import {
  installInboxApiMocks,
  issueAsk,
  mockAskReads,
  mockCommentThreadReads,
  secretRequest,
  selectWords,
} from "./inbox-fixture";
import {
  address,
  headings,
  holdThreadsRead,
  inboxIssue,
  inPhoneLayoutByDefault,
  markOf,
  mockIssueReads,
  movableReadingPaneWidth,
  narrowIssueOf,
  openSelectionActions,
  PHONE_LAYOUT_WIDTH,
  renderInbox,
  rowIds,
  selectedIds,
  selectionActions,
  setInboxViewport,
  shortRow,
  soon,
} from "./inbox-page-fixture";
import * as controlNames from "./useControlName";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

const mocks = installInboxApiMocks();
inPhoneLayoutByDefault();

test.each(["page", "drawer"])(
  "the Inbox %s batches a changed row's issue summaries",
  async (layout) => {
    const ask = inboxIssue("ask-a", "CORE-1", "Original question");
    const keys = Array.from({ length: 16 }, (_, index) => `CORE-${index + 2}`);
    const changed = { ...ask, question: `Read ${keys.join(" ")}` };
    const getInbox = spyOn(api, "getInbox")
      .mockResolvedValueOnce([ask])
      .mockResolvedValue([changed]);
    const getAsk = mockAskReads([ask]);
    const getIssue = mockIssueReads();
    const getSummary = spyOn(api, "getIssueSummary").mockImplementation(async (key) => ({
      documents: [],
      key,
      project: "CORE",
      status: "in_progress",
      title: `Issue ${key}`,
    }));
    const getBatches = spyOn(api, "getReferenceReads");
    const { queryClient, unmount } = renderInbox("/", { pane: layout === "page" });
    try {
      await waitFor(() => expect(shortRow(ask.id)).toHaveTextContent("Original question"));
      await act(async () =>
        queryClient.refetchQueries({ exact: true, queryKey: inboxQuery().queryKey })
      );
      const read = keys.map((key) => `/api/v1/issues/${key}/summary`);
      await waitFor(() =>
        expect(
          keys.every(
            (key) => queryClient.getQueryState(["issue-summary", key])?.status === "success"
          )
        ).toBe(true)
      );
      const batches = getBatches.mock.calls
        .map(([paths]) => paths.filter((path) => read.includes(path)))
        .filter((paths) => paths.length > 0);
      expect(batches).toEqual([read]);
      expect(
        shortRow(ask.id).querySelector('[data-dispatch-ref="dispatch://CORE-2"]')
      ).not.toBeNull();
    } finally {
      unmount();
      getBatches.mockRestore();
      getSummary.mockRestore();
      getIssue.mockRestore();
      getAsk.mockRestore();
      getInbox.mockRestore();
    }
  }
);

test("a short Inbox row shares one plain projection between its control and preview title", async () => {
  const ask = inboxIssue("ask-a", "CORE-1", "Compare with CORE-2");
  const getInbox = spyOn(api, "getInbox").mockResolvedValue([ask]);
  const getAsk = mockAskReads([ask]);
  const getIssue = mockIssueReads();
  const getSummary = spyOn(api, "getIssueSummary").mockResolvedValue({
    documents: [],
    key: "CORE-2",
    project: "CORE",
    status: "in_progress",
    title: "The other issue",
  });
  const { queryClient, unmount } = renderInbox();
  try {
    const preview = await waitFor(() => {
      const value = shortRow(ask.id).querySelector("[data-markdown-preview]");
      expect(value).toHaveAttribute("title", "Compare with CORE-2");
      expect(markOf(ask.id).getAttribute("aria-label")).toContain("Compare with CORE-2");
      return value;
    });
    await waitFor(() =>
      expect(preview?.querySelector('[data-dispatch-ref="dispatch://CORE-2"]')).not.toBeNull()
    );
    const summary = queryClient.getQueryCache().find({ queryKey: ["issue-summary", "CORE-2"] });
    expect(getSummary).toHaveBeenCalledWith("CORE-2");
    expect(summary?.getObserversCount()).toBe(3);
  } finally {
    unmount();
    getSummary.mockRestore();
    getIssue.mockRestore();
    getAsk.mockRestore();
    getInbox.mockRestore();
  }
});

test.each(["page", "drawer"])(
  "the Inbox %s only renders the ask a refetch changes and reorders",
  async (layout) => {
    const [first, second, moved] = [
      inboxIssue("first", "CORE-1", "First question", { created_at: soon(-1) }),
      inboxIssue("second", "CORE-2", "Second question", { created_at: soon(-2) }),
      inboxIssue("moved", "CORE-3", "Original question", { created_at: soon(-3) }),
    ] as const;
    const initial = [first, second, moved];
    const changed = { ...moved, question: "Updated question", created_at: soon(-0.5) };
    const getInbox = spyOn(api, "getInbox")
      .mockResolvedValueOnce(initial)
      .mockResolvedValue(structuredClone([changed, first, second]));
    const getAsk = mockAskReads(initial);
    const getIssue = mockIssueReads();
    const presentation = spyOn(controlNames, "useControlName");
    const { queryClient, unmount } = renderInbox("/?group=none", { pane: layout === "page" });
    try {
      await waitFor(() => expect(rowIds()).toEqual(["first", "second", "moved"]));
      await afterFrameAndTasks();
      expect(new Set(presentation.mock.calls.map(([ask]) => ask?.id))).toEqual(
        new Set(["first", "second", "moved"])
      );
      presentation.mockClear();
      await act(async () =>
        queryClient.refetchQueries({ exact: true, queryKey: inboxQuery().queryKey })
      );
      await waitFor(() => expect(rowIds()).toEqual(["moved", "first", "second"]));
      await afterFrameAndTasks();
      expect(shortRow("moved")).toHaveTextContent("Updated question");
      expect(new Set(presentation.mock.calls.map(([ask]) => ask?.id))).toEqual(new Set(["moved"]));
    } finally {
      unmount();
      presentation.mockRestore();
      getInbox.mockRestore();
      getAsk.mockRestore();
      getIssue.mockRestore();
    }
  }
);

test("a drawer card held through a newer Inbox read seeds its thread at the older snapshot time", async () => {
  const user = userEvent.setup();
  const old = inboxIssue("held", "CORE-1", "Older question");
  const getInbox = spyOn(api, "getInbox")
    .mockResolvedValueOnce([old])
    .mockResolvedValue([{ ...old, question: "Newer question" }]);
  const getAsk = mockAskReads([old]);
  const getIssue = mockIssueReads();
  const { queryClient, unmount } = renderInbox("/", { pane: false });
  const thread = ["ask-thread", old.id];
  try {
    await waitFor(() => expect(rowIds()).toEqual([old.id]));
    const inbox = inboxQuery().queryKey;
    const oldTime = queryClient.getQueryState(thread)?.dataUpdatedAt;
    expect(oldTime).toBeGreaterThan(0);
    await afterFrameAndTasks();
    await user.hover(shortRow(old.id));
    await act(async () => {
      await queryClient.refetchQueries({ exact: true, queryKey: inbox });
    });
    expect(queryClient.getQueryState(inbox)?.dataUpdatedAt).toBeGreaterThan(oldTime ?? 0);
    expect(queryClient.getQueryData<InboxRow[]>(inbox)?.[0]?.question).toBe("Newer question");
    expect(shortRow(old.id)).toHaveTextContent("Older question");

    act(() => queryClient.removeQueries({ exact: true, queryKey: thread }));
    await user.click(within(shortRow(old.id)).getByRole("checkbox"));
    await waitFor(() => expect(queryClient.getQueryState(thread)?.data).toBeDefined());
    expect(queryClient.getQueryState(thread)?.dataUpdatedAt).toBe(oldTime);
  } finally {
    unmount();
    getInbox.mockRestore();
    getAsk.mockRestore();
    getIssue.mockRestore();
  }
});

function orphanAsk(id: string, key: string, question: string): InboxRow {
  return issueAsk(
    { id, issue: { assignee: null, key, title: "Nobody's issue" }, issue_key: key, question },
    null
  );
}

for (const name of ["task-form-checked-heading", "task-form-unchecked-quote"]) {
  test(`below the split width a short row of a question of ${name} draws its task with the comment hidden`, async () => {
    const tree = formTree(name);
    const before = structuredClone(tree);
    const question = "Which way?";
    const reference = withoutFormComments(formTree(name));
    const rows = [
      inboxIssue("ask-a", "CORE-1", question, { question_tree: tree }),
      inboxIssue("ask-b", "CORE-2", question, { question_tree: reference }),
    ];
    const getInbox = spyOn(api, "getInbox").mockResolvedValue(rows);
    const getAsk = mockAskReads(rows);
    const getIssue = mockIssueReads();
    const { unmount } = renderInbox();

    try {
      await waitFor(() => expect(rowIds()).toEqual(["ask-a", "ask-b"]));
      const preview = (id: string): HTMLElement => {
        const found = shortRow(id).querySelector<HTMLElement>("[data-markdown-preview]");
        if (found === null) throw new Error(`${id} draws no preview`);
        return found;
      };
      await waitFor(() => expect(preview("ask-a")).toHaveAttribute("title"));
      await waitFor(() => expect(preview("ask-b")).toHaveAttribute("title"));
      expect(preview("ask-a").innerHTML).toBe(preview("ask-b").innerHTML);
      expect(preview("ask-a").getAttribute("title")).toBe(preview("ask-b").getAttribute("title"));
      expect(preview("ask-a").textContent).toContain("CHARLIE");
      expect(preview("ask-a").textContent).not.toContain("<!--");
      const box = within(shortRow("ask-a")).getByRole("checkbox");
      await waitFor(() => expect(box.getAttribute("aria-label")).toContain("CHARLIE"));
      expect(box.getAttribute("aria-label")).not.toContain("<!--");
      expect(tree, "the question's tree reads as it did before").toEqual(before);
    } finally {
      unmount();
      getAsk.mockRestore();
      getInbox.mockRestore();
      getIssue.mockRestore();
    }
  });
}

test("below the split width the page lists short rows, and a row the reader opens is read in place of the list until Back takes them back to it", async () => {
  const user = userEvent.setup();
  const rows = [
    inboxIssue("ask-a", "CORE-1", "Which approach?"),
    inboxIssue("ask-b", "CORE-2", "Which format?"),
  ];
  const getInbox = spyOn(api, "getInbox").mockResolvedValue(rows);
  const getAsk = mockAskReads(rows);
  const getIssue = mockIssueReads();
  const { unmount } = renderInbox(["/agents", "/"]);

  try {
    const list = await screen.findByTestId("inbox-list");
    await waitFor(() => expect(rowIds()).toEqual(["ask-a", "ask-b"]));
    expect(screen.queryByTestId("ask-ask-a")).not.toBeInTheDocument();
    expect(screen.queryByTestId("inbox-pane")).not.toBeInTheDocument();
    expect(selectedIds()).toEqual([]);
    expect(address()).toBe("/");

    await user.click(within(shortRow("ask-b")).getByText("Which format?"));
    const view = await screen.findByTestId("inbox-reading-view");
    expect(address()).toBe("/?item=ask-b");
    expect(within(view).getByTestId("ask-ask-b")).toBeTruthy();
    expect(list.closest("[hidden]")).not.toBeNull();
    expect(document.querySelector("[data-inbox-phone-bar]")?.closest("[hidden]")).not.toBeNull();
    expect(view.querySelector("[data-inbox-reading-bar]")).not.toBeNull();
    expect(screen.getByTestId("inbox-pane-scroller")).toHaveFocus();

    await user.click(within(view).getByRole("button", { name: "Back to the Inbox list" }));
    await waitFor(() => expect(screen.queryByTestId("inbox-reading-view")).not.toBeInTheDocument());
    expect(address()).toBe("/");
    expect(list.closest("[hidden]")).toBeNull();
    expect(shortRow("ask-b")).toHaveFocus();
    await user.click(screen.getByRole("button", { name: "History back" }));
    expect(address()).toBe("/agents");
  } finally {
    unmount();
    getAsk.mockRestore();
    getInbox.mockRestore();
    getIssue.mockRestore();
  }
});

test("below the split width the browser's Back and Escape leave the reading view for the row it showed, and Enter opens the focused row", async () => {
  const user = userEvent.setup();
  const rows = [
    inboxIssue("ask-a", "CORE-1", "Which approach?"),
    inboxIssue("ask-b", "CORE-2", "Which format?"),
  ];
  const getInbox = spyOn(api, "getInbox").mockResolvedValue(rows);
  const getAsk = mockAskReads(rows);
  const getIssue = mockIssueReads();
  const { unmount } = renderInbox();

  try {
    await waitFor(() => expect(rowIds()).toEqual(["ask-a", "ask-b"]));
    await user.click(shortRow("ask-a"));
    await screen.findByTestId("inbox-reading-view");
    expect(address()).toBe("/?item=ask-a");

    await user.click(screen.getByRole("button", { name: "History back" }));
    await waitFor(() => expect(screen.queryByTestId("inbox-reading-view")).not.toBeInTheDocument());
    expect(address()).toBe("/");
    expect(shortRow("ask-a")).toHaveFocus();

    shortRow("ask-b").focus();
    await user.keyboard("{Enter}");
    const view = await screen.findByTestId("inbox-reading-view");
    expect(address()).toBe("/?item=ask-b");
    expect(within(view).getByTestId("ask-ask-b")).toBeTruthy();
    act(() => screen.getByTestId("inbox-pane-scroller").focus());
    await user.keyboard("{Escape}");
    await waitFor(() => expect(screen.queryByTestId("inbox-reading-view")).not.toBeInTheDocument());
    expect(address()).toBe("/");
    expect(shortRow("ask-b")).toHaveFocus();
  } finally {
    unmount();
    getAsk.mockRestore();
    getInbox.mockRestore();
    getIssue.mockRestore();
  }
});

test("below the split width an answer given in the reading view reads the next row, and the last one goes back to the list", async () => {
  const user = userEvent.setup();
  const first = inboxIssue("ask-a", "CORE-1", "Which approach?", {
    options: [{ label: "Ship" }, { label: "Hold" }],
  });
  const second = inboxIssue("ask-b", "CORE-2", "Which format?", {
    options: [{ label: "Markdown" }, { label: "PDF" }],
  });
  let served = [first, second];
  const getInbox = spyOn(api, "getInbox").mockImplementation(async () => served);
  const getAsk = mockAskReads([first, second]);
  const getIssue = mockIssueReads();
  const answerAsk = answerAskAnswers().mockImplementation(async (id, input) => {
    const asked = id === first.id ? first : second;
    served = served.filter((row) => row.id !== id);
    return {
      ...asked,
      answer: {
        at: "2026-09-11T03:00:00Z",
        selected: input.selected ?? [],
        text: "",
        user: "alice",
      },
      state: "answered",
    };
  });
  const { unmount } = renderInbox();

  try {
    await waitFor(() => expect(rowIds()).toEqual(["ask-a", "ask-b"]));
    await user.click(shortRow("ask-a"));
    const view = await screen.findByTestId("inbox-reading-view");
    await user.click(await within(view).findByRole("radio", { name: "Ship" }));
    await user.type(within(view).getByLabelText("Reply or answer"), "Ship on Friday.");
    await user.keyboard("{Control>}{Shift>}{Enter}{/Shift}{/Control}");

    await waitFor(() => expect(address()).toBe("/?item=ask-b"));
    expect(rowIds()).toEqual(["ask-b"]);
    const next = screen.getByTestId("inbox-reading-view");
    expect(within(next).getByTestId("ask-ask-b")).toBeTruthy();
    await waitFor(() => expect(within(next).getByTestId("inbox-pane-scroller")).toHaveFocus());

    await user.click(await within(next).findByRole("radio", { name: "PDF" }));
    await user.click(within(next).getByRole("button", { name: "Answer" }));

    await waitFor(() => expect(address()).toBe("/"));
    await waitFor(() => expect(screen.queryByTestId("inbox-reading-view")).not.toBeInTheDocument());
    expect(await screen.findByText("Nothing needs you")).toBeTruthy();
    expect(answerAsk).toHaveBeenCalledTimes(2);
  } finally {
    unmount();
    answerAsk.mockRestore();
    getAsk.mockRestore();
    getInbox.mockRestore();
    getIssue.mockRestore();
  }
});

test("below the split width Answer to the last ask, pressed from the keyboard, keeps the focus off the page body once it lands", async () => {
  const user = userEvent.setup();
  const only = inboxIssue("ask-a", "CORE-1", "Which approach?", {
    options: [{ label: "Ship" }, { label: "Hold" }],
  });
  let served = [only];
  const getInbox = spyOn(api, "getInbox").mockImplementation(async () => served);
  const getAsk = mockAskReads([only]);
  const getIssue = mockIssueReads();
  const answerAsk = answerAskAnswers().mockImplementation(async (_id, input) => {
    served = [];
    return {
      ...only,
      answer: {
        at: "2026-09-11T03:00:00Z",
        selected: input.selected ?? [],
        text: "",
        user: "alice",
      },
      state: "answered",
    };
  });
  const { unmount } = renderInbox();
  const stopFocusFixup = emulateChromiumFocusFixup();

  try {
    await waitFor(() => expect(rowIds()).toEqual(["ask-a"]));
    await user.click(shortRow("ask-a"));
    const view = await screen.findByTestId("inbox-reading-view");
    await user.click(await within(view).findByRole("radio", { name: "Ship" }));
    act(() => within(view).getByRole("button", { name: "Answer" }).focus());
    await user.keyboard("{Enter}");

    await waitFor(() => expect(screen.queryByTestId("inbox-reading-view")).not.toBeInTheDocument());
    expect(await screen.findByText("Nothing needs you")).toBeTruthy();
    expect(answerAsk).toHaveBeenCalledTimes(1);
    expect(document.activeElement).toBe(screen.getByRole("region", { name: "Inbox list" }));
  } finally {
    stopFocusFixup();
    unmount();
    answerAsk.mockRestore();
    getAsk.mockRestore();
    getInbox.mockRestore();
    getIssue.mockRestore();
  }
});

test("below the split width Decline to answer of the last ask keeps the focus off the page body once it lands", async () => {
  const user = userEvent.setup();
  const only = inboxIssue("ask-a", "CORE-1", "Which approach?");
  let served = [only];
  const getInbox = spyOn(api, "getInbox").mockImplementation(async () => served);
  const getAsk = mockAskReads([only]);
  const getIssue = mockIssueReads();
  const declineAsk = answerAskDeclines().mockImplementation(async (_id, input) => {
    served = [];
    return {
      ...only,
      resolution: {
        actor: { id: "alice", kind: "user" },
        at: "2026-09-11T03:00:00Z",
        kind: "declined",
        reason: input.note ?? "",
      },
      state: "resolved",
    };
  });
  const { unmount } = renderInbox();
  const stopFocusFixup = emulateChromiumFocusFixup();

  try {
    await waitFor(() => expect(rowIds()).toEqual(["ask-a"]));
    await user.click(shortRow("ask-a"));
    const view = await screen.findByTestId("inbox-reading-view");
    act(() => within(view).getByRole("button", { name: "More actions" }).focus());
    await user.keyboard("{Enter}");
    await user.click(await screen.findByRole("menuitem", { name: "Decline to answer" }));
    const dialog = within(screen.getByRole("dialog", { name: "Decline to answer" }));
    act(() => dialog.getByRole("button", { name: "Decline to answer" }).focus());
    await user.keyboard("{Enter}");

    await waitFor(() => expect(declineAsk).toHaveBeenCalledTimes(1));
    await waitFor(() => expect(screen.queryByTestId("inbox-reading-view")).not.toBeInTheDocument());
    expect(await screen.findByText("Nothing needs you")).toBeTruthy();
    expect(document.activeElement).toBe(screen.getByRole("region", { name: "Inbox list" }));
  } finally {
    stopFocusFixup();
    unmount();
    declineAsk.mockRestore();
    getAsk.mockRestore();
    getInbox.mockRestore();
    getIssue.mockRestore();
  }
});

test("Decline to answer returns focus to its opener after a backdrop click in the Inbox reading view", async () => {
  const user = userEvent.setup();
  const only = inboxIssue("ask-a", "CORE-1", "Which approach?");
  const getInbox = spyOn(api, "getInbox").mockResolvedValue([only]);
  const getAsk = mockAskReads([only]);
  const getIssue = mockIssueReads();
  const { unmount } = renderInbox();

  try {
    await waitFor(() => expect(rowIds()).toEqual([only.id]));
    await user.click(shortRow(only.id));
    const view = await screen.findByTestId("inbox-reading-view");
    const opener = within(view).getByRole("button", { name: "More actions" });
    act(() => opener.focus());
    await user.keyboard("{Enter}");
    await user.click(await screen.findByRole("menuitem", { name: "Decline to answer" }));
    const dialog = screen.getByRole("dialog", { name: "Decline to answer" });
    await user.click(backdropOf(dialog));

    expect(dialog).not.toBeInTheDocument();
    expect(opener).toHaveFocus();
  } finally {
    unmount();
    getAsk.mockRestore();
    getInbox.mockRestore();
    getIssue.mockRestore();
  }
});

function answerVersionReads() {
  return spyOn(api, "getArtifactVersion").mockImplementation(async (_id, version) => ({
    authors: [],
    created_at: "2026-09-11T00:00:00Z",
    markdown: "The spec.\n",
    named: false,
    number: version,
    summary: null,
  }));
}

test.each([PHONE_LAYOUT_WIDTH, 1280])(
  "at %i px Request changes on the last approval keeps focus through the empty reread",
  async (width) => {
    const user = userEvent.setup();
    const viewport = movableReadingPaneWidth(width);
    const only = inboxIssue("ask-a", "CORE-1", "Approve spec.md at version 4?", {
      approval: {
        artifact_id: "artifact-1",
        documents: null,
        name: "spec.md",
        requested_version: 4,
        version: 4,
      },
      approval_artifact: { name: "spec.md", primary: true, project: "CORE", slug: "spec" },
      kind: "approval",
      options: [{ label: "Approve" }, { label: "Request changes" }],
    });
    const reread = Promise.withResolvers<InboxRow[]>();
    const getInbox = spyOn(api, "getInbox").mockResolvedValue([only]);
    const getAsk = mockAskReads([only]);
    const getIssue = mockIssueReads();
    const getArtifactWithVersions = spyOn(api, "getArtifactWithVersions").mockResolvedValue({
      approval: { carries_version: null, latest_version: 4, state: "awaiting" },
      created_at: only.created_at,
      created_by: { id: "alice", kind: "user" },
      id: "artifact-1",
      issue_key: "CORE-1",
      kind: "doc",
      name: "spec.md",
      primary: true,
      project: "CORE",
      ref_key: "CORE-1/spec",
      session_id: null,
      slug: "spec",
      versions: [],
    });
    const getVersion = answerVersionReads();
    const written = Promise.withResolvers<InboxRow>();
    const answerAsk = answerAskAnswers().mockReturnValue(written.promise);
    const reason = "Name the rollback step.";
    const changesRequested: InboxRow = {
      ...only,
      answer: {
        at: "2026-09-11T03:00:00Z",
        selected: ["Request changes"],
        text: reason,
        user: "alice",
      },
      state: "answered",
    };
    const { unmount } = renderInbox();
    try {
      const split = width === 1280;
      const landingName = split ? "Inbox list" : "Inbox";
      await waitFor(() => expect(rowIds()).toEqual([only.id]));
      const inbox = screen.getByRole("region", { name: landingName });
      await user.click(shortRow(only.id));
      const view = await screen.findByTestId(split ? "inbox-pane" : "inbox-reading-view");
      const opener = await within(view).findByRole("button", { name: "Request changes" });
      act(() => opener.focus());
      await user.keyboard("{Enter}");
      const box = await within(view).findByRole("textbox", { name: "Reason (required)" });
      await user.type(box, reason);
      const submit = within(view).getByRole("button", { name: "Send request for changes" });
      act(() => submit.focus());
      await user.keyboard("{Enter}");
      await waitFor(() => expect(answerAsk).toHaveBeenCalledTimes(1));
      expect(answerAsk.mock.calls[0]?.[1]).toMatchObject({
        selected: ["Request changes"],
        text: reason,
      });
      await afterFrameAndTasks();
      expect(submit).toHaveFocus();

      getInbox.mockReturnValue(reread.promise);
      await act(async () => written.resolve(changesRequested));
      await waitFor(() => expect(view).not.toBeInTheDocument());
      expect(rowIds()).toEqual([only.id]);
      expect(inbox).toHaveFocus();

      await act(async () => reread.resolve([]));
      await waitFor(() => expect(rowIds()).toEqual([]));
      await afterFrameAndTasks();
      expect(submit).not.toBeInTheDocument();
      expect(screen.getByRole("region", { name: landingName })).toBe(inbox);
      expect(inbox).toHaveFocus();
    } finally {
      await act(async () => {
        written.resolve(changesRequested);
        reread.resolve([]);
      });
      unmount();
      viewport.restore();
      answerAsk.mockRestore();
      getArtifactWithVersions.mockRestore();
      getVersion.mockRestore();
      getAsk.mockRestore();
      getInbox.mockRestore();
      getIssue.mockRestore();
    }
  }
);

test("below the split width a snooze from the reading view's head reads the next row, and the last one goes back to the list", async () => {
  const user = userEvent.setup();
  const rows = [
    inboxIssue("ask-a", "CORE-1", "Which approach?"),
    inboxIssue("ask-b", "CORE-2", "Which format?"),
  ];
  let served: InboxRow[] = rows;
  const getInbox = spyOn(api, "getInbox").mockImplementation(async () => served);
  const snoozeAsk = answerAskSnoozes().mockImplementation(async (id, { snoozed_until: until }) => {
    served = served.map((row) => (row.id === id ? { ...row, snoozed_until: until } : row));
    return { snoozed_until: until };
  });
  const getAsk = mockAskReads(rows);
  const getIssue = mockIssueReads();
  const { unmount } = renderInbox();

  try {
    await waitFor(() => expect(rowIds()).toEqual(["ask-a", "ask-b"]));
    await user.click(shortRow("ask-a"));
    const view = await screen.findByTestId("inbox-reading-view");
    await pickIn(
      user,
      () => within(view).getByLabelText("Snooze CORE-1: Which approach?"),
      "Tomorrow"
    );

    await waitFor(() => expect(address()).toBe("/?item=ask-b"));
    await pickIn(
      user,
      () =>
        within(screen.getByTestId("inbox-reading-view")).getByLabelText(
          "Snooze CORE-2: Which format?"
        ),
      "Tomorrow"
    );

    await waitFor(() => expect(address()).toBe("/"));
    await waitFor(() => expect(screen.queryByTestId("inbox-reading-view")).not.toBeInTheDocument());
    expect(headings()).toEqual(["Snoozed (2)"]);
    expect(snoozeAsk).toHaveBeenCalledTimes(2);
  } finally {
    unmount();
    getAsk.mockRestore();
    getInbox.mockRestore();
    getIssue.mockRestore();
    snoozeAsk.mockRestore();
  }
});

test("below the split width a short row's checkbox marks the row without opening it, and x marks the row the reading view shows", async () => {
  const user = userEvent.setup();
  const rows = [
    inboxIssue("ask-a", "CORE-1", "Which approach?"),
    inboxIssue("ask-b", "CORE-2", "Which format?"),
  ];
  const getInbox = spyOn(api, "getInbox").mockResolvedValue(rows);
  const getAsk = mockAskReads(rows);
  const getIssue = mockIssueReads();
  const { unmount } = renderInbox();

  try {
    await waitFor(() => expect(rowIds()).toEqual(["ask-a", "ask-b"]));
    await user.click(within(shortRow("ask-b")).getByRole("checkbox"));
    await screen.findByText("1 selected");
    expect(screen.queryByTestId("inbox-reading-view")).not.toBeInTheDocument();
    expect(address()).toBe("/");

    await user.click(shortRow("ask-a"));
    await screen.findByTestId("inbox-reading-view");
    await user.keyboard("x");
    await user.keyboard("{Escape}");
    await screen.findByText("2 selected");
    for (const id of ["ask-a", "ask-b"]) {
      expect(within(shortRow(id)).getByRole("checkbox")).toBeChecked();
    }
  } finally {
    unmount();
    getAsk.mockRestore();
    getInbox.mockRestore();
    getIssue.mockRestore();
  }
});

test("below the split width with a row open and a row marked, Clear selection on the bar lands the focus on the reading view's scroller", async () => {
  const user = userEvent.setup();
  const rows = [
    inboxIssue("ask-a", "CORE-1", "Which approach?"),
    inboxIssue("ask-b", "CORE-2", "Which format?"),
  ];
  const getInbox = spyOn(api, "getInbox").mockResolvedValue(rows);
  const getAsk = mockAskReads(rows);
  const getIssue = mockIssueReads();
  const { unmount } = renderInbox();

  try {
    await waitFor(() => expect(rowIds()).toEqual(["ask-a", "ask-b"]));
    for (const marked of ["ask-b", "ask-a"]) {
      await user.click(within(shortRow(marked)).getByRole("checkbox"));
      await screen.findByText("1 selected");
      await user.click(shortRow("ask-b"));
      const view = await screen.findByTestId("inbox-reading-view");
      expect(view.getAttribute("data-inbox-reading-row")).toBe("ask-b");
      const mark = within(view).getByTestId("inbox-pane-scroller");
      expect(markOf("ask-b").getAttribute("aria-checked")).toBe(String(marked === "ask-b"));

      await user.click(screen.getByRole("button", { name: "Clear selection" }));
      await waitFor(() =>
        expect(screen.queryByRole("toolbar", { name: "Selected rows" })).toBeNull()
      );
      await waitFor(() => expect(mark).toHaveFocus());
      expect(markOf("ask-b")).not.toBeChecked();
      expect(view.isConnected).toBe(true);

      await user.click(within(view).getByRole("button", { name: "Back to the Inbox list" }));
      await waitFor(() =>
        expect(screen.queryByTestId("inbox-reading-view")).not.toBeInTheDocument()
      );
    }
  } finally {
    unmount();
    getAsk.mockRestore();
    getInbox.mockRestore();
    getIssue.mockRestore();
  }
});

function placeOf(element: Element | null): string {
  if (element === null || element === document.body) return "the body";
  const view = element.closest<HTMLElement>('[data-testid="inbox-reading-view"]');
  const part =
    view !== null
      ? `the view of ${view.dataset.inboxReadingRow}`
      : element.closest('[data-testid="inbox-list"]') !== null
        ? "the list"
        : "the page";
  return `${part}: ${element.getAttribute("aria-label") ?? element.tagName.toLowerCase()}`;
}

function recordFocus(): { landed: string[]; stop: () => void } {
  const landed: string[] = [];
  const onFocus = (event: FocusEvent) => {
    if (event.target instanceof Element) landed.push(placeOf(event.target));
  };
  document.addEventListener("focusin", onFocus, true);
  return { landed, stop: () => document.removeEventListener("focusin", onFocus, true) };
}

function viewRow(): string | undefined {
  return screen.getByTestId("inbox-reading-view").dataset.inboxReadingRow;
}

function viewMark(): HTMLElement {
  return within(screen.getByTestId("inbox-reading-view")).getByTestId("inbox-pane-scroller");
}

function serveHeldSnoozes(rows: readonly InboxRow[]) {
  let served = [...rows];
  const landed = Promise.withResolvers<void>();
  const getInbox = spyOn(api, "getInbox").mockImplementation(async () => served);
  const getAsk = mockAskReads(rows);
  const getIssue = mockIssueReads();
  const snoozeAsk = answerAskSnoozes().mockImplementation(async (id, { snoozed_until: until }) => {
    await landed.promise;
    served = served.map((row) => (row.id === id ? { ...row, snoozed_until: until } : row));
    return { snoozed_until: until };
  });
  return {
    land: () =>
      act(async () => {
        landed.resolve();
        await landed.promise;
      }),
    restore: () => {
      getAsk.mockRestore();
      getInbox.mockRestore();
      getIssue.mockRestore();
      snoozeAsk.mockRestore();
    },
    snoozeAsk,
  };
}

const SNOOZED_ROWS = [
  inboxIssue("ask-a", "CORE-1", "Which approach?"),
  inboxIssue("ask-b", "CORE-2", "Which format?"),
  inboxIssue("ask-c", "CORE-3", "Which name?"),
];

function phoneViewport(): () => void {
  const { happyDOM, innerWidth } = window as unknown as {
    happyDOM: { setViewport: (size: { width: number }) => void };
    innerWidth: number;
  };
  happyDOM.setViewport({ width: 390 });
  return () => happyDOM.setViewport({ width: innerWidth });
}

async function snoozeOpenRow(user: UserEvent): Promise<HTMLElement> {
  await waitFor(() => expect(rowIds()).toEqual(["ask-a", "ask-b", "ask-c"]));
  await user.click(shortRow("ask-b"));
  await screen.findByTestId("inbox-reading-view");
  const mark = viewMark();
  await user.click(mark);
  await user.keyboard("x");
  await screen.findByText("1 selected");
  const actions = await selectionActions(user, "Snooze selected asks");
  await pickIn(user, () => actions.getByLabelText("Snooze selected asks"), "Tomorrow");
  await screen.findByText("Snoozing 1…");
  expect(viewRow()).toBe("ask-b");
  return mark;
}

function serveThreads(): { restore: () => Promise<void> } {
  const threads = ["c1", "c2", "c3"].map((id) => replyRow(id));
  const getInbox = spyOn(api, "getInbox").mockResolvedValue([]);
  const listMyReplies = spyOn(api, "listMyReplies").mockResolvedValue({
    as_of: "2026-10-12T00:00:00Z",
    limit: 200,
    offset: 0,
    rows: threads,
    total: threads.length,
  });
  const getIssue = mockIssueReads();
  const getComment = mockCommentThreadReads([]);
  const settle = Promise.withResolvers<{ dismissed: number }>();
  answerInboxDismisses().mockReturnValue(settle.promise);
  return {
    restore: async () => {
      await act(async () => {
        settle.resolve({ dismissed: 1 });
      });
      getComment.mockRestore();
      getIssue.mockRestore();
      listMyReplies.mockRestore();
      getInbox.mockRestore();
    },
  };
}

async function markOpenThread(user: UserEvent): Promise<HTMLElement> {
  await waitFor(() => expect(rowIds()).toEqual(["reply:c1", "reply:c2", "reply:c3"]));
  await user.click(shortRow("reply:c2"));
  await screen.findByTestId("inbox-reading-view");
  expect(viewRow()).toBe("reply:c2");
  const mark = viewMark();
  await user.click(mark);
  await user.keyboard("x");
  await screen.findByText("1 selected");
  return mark;
}

test("at 390 px the bar's Dismiss of the open row lands on the next row's view's scroller, never in the hidden list", async () => {
  const user = userEvent.setup();
  const restoreViewport = phoneViewport();
  const threads = serveThreads();
  const { unmount } = renderInbox("/?group=none");
  const focus = recordFocus();
  try {
    await markOpenThread(user);
    expect(
      screen.getByTestId("inbox-reading-view").querySelector("[data-inbox-reading-bar]")
    ).toBeNull();
    const from = focus.landed.length;

    const panel = await openSelectionActions(user);
    await user.click(panel.getByRole("button", { name: "Dismiss selected threads" }));
    await waitFor(() => expect(viewRow()).toBe("reply:c3"));
    await waitFor(() => expect(placeOf(document.activeElement)).toBe(placeOf(viewMark())));
    expect(
      screen.getByTestId("inbox-reading-view").querySelector("[data-inbox-reading-bar]")
    ).not.toBeNull();
    await afterFrameAndTasks();
    expect(placeOf(document.activeElement)).toBe(placeOf(viewMark()));
    expect(focus.landed.slice(from).filter((place) => place.startsWith("the list"))).toEqual([]);
  } finally {
    focus.stop();
    await threads.restore();
    unmount();
    restoreViewport();
  }
});

test.each([false, true])(
  "the bar's Snooze of the open row lands on the next row's view's scroller once the write lands, never in the hidden list (phone: %j)",
  async (phone) => {
    const user = userEvent.setup();
    const restoreViewport = phone
      ? phoneViewport()
      : movableReadingPaneWidth(PHONE_LAYOUT_WIDTH).restore;
    const snoozes = serveHeldSnoozes(SNOOZED_ROWS);
    const { unmount } = renderInbox();
    const focus = recordFocus();
    try {
      await snoozeOpenRow(user);
      const from = focus.landed.length;

      await snoozes.land();
      await waitFor(() => expect(viewRow()).toBe("ask-c"));
      await waitFor(() => expect(placeOf(document.activeElement)).toBe(placeOf(viewMark())));
      await afterFrameAndTasks();
      expect(placeOf(document.activeElement)).toBe(placeOf(viewMark()));
      expect(focus.landed.slice(from).filter((place) => place.startsWith("the list"))).toEqual([]);
    } finally {
      focus.stop();
      unmount();
      restoreViewport();
      snoozes.restore();
    }
  }
);

test("at 390 px h focuses Snooze selected asks with More selection actions already open", async () => {
  const user = userEvent.setup();
  const restoreViewport = phoneViewport();
  const snoozes = serveHeldSnoozes(SNOOZED_ROWS);
  const { unmount } = renderInbox();
  try {
    await waitFor(() => expect(rowIds()).toEqual(["ask-a", "ask-b", "ask-c"]));
    await user.click(shortRow("ask-b"));
    await screen.findByTestId("inbox-reading-view");
    viewMark().focus();
    await user.keyboard("x");
    await user.keyboard("h");
    const panel = within(screen.getByRole("dialog", { name: "More selection actions" }));
    const snooze = panel.getByLabelText("Snooze selected asks");
    expect(snooze).toHaveFocus();
    await user.tab();
    expect(panel.getByRole("button", { name: "Select all" })).toHaveFocus();
    await user.keyboard("h");
    expect(snooze).toHaveFocus();
  } finally {
    unmount();
    restoreViewport();
    snoozes.restore();
  }
});

test("at 390 px x on a control of the reading strip moves the focus to the same control in the selection bar, and x there moves it back to the strip", async () => {
  const user = userEvent.setup();
  const restoreViewport = phoneViewport();
  const getInbox = spyOn(api, "getInbox").mockResolvedValue(SNOOZED_ROWS);
  const getAsk = mockAskReads(SNOOZED_ROWS);
  const getIssue = mockIssueReads();
  const { unmount } = renderInbox();
  const bar = () => screen.queryByRole("toolbar", { name: "Selected rows" });
  const strip = () => {
    const drawn = screen
      .getByTestId("inbox-reading-view")
      .querySelector<HTMLElement>("[data-inbox-reading-bar]");
    if (drawn === null) throw new Error("the reading view draws no strip");
    return drawn;
  };
  try {
    await waitFor(() => expect(rowIds()).toEqual(["ask-a", "ask-b", "ask-c"]));
    await user.click(shortRow("ask-b"));
    await screen.findByTestId("inbox-reading-view");
    for (const name of ["Next item", "Previous item", "Back to the Inbox list"]) {
      const inStrip = within(strip()).getByRole("button", { name });
      act(() => inStrip.focus());
      await user.keyboard("x");
      await screen.findByText("1 selected");
      const inBar = bar();
      if (inBar === null) throw new Error("x drew no selection bar");
      await waitFor(() => expect(within(inBar).getByRole("button", { name })).toHaveFocus());

      await user.keyboard("x");
      await waitFor(() => expect(bar()).toBeNull());
      await waitFor(() => expect(within(strip()).getByRole("button", { name })).toHaveFocus());
    }

    const title = within(strip()).getByRole("link", { name: /CORE-2/ });
    act(() => title.focus());
    await user.keyboard("x");
    await screen.findByText("1 selected");
    await waitFor(() => expect(placeOf(document.activeElement)).toBe(placeOf(viewMark())));
  } finally {
    unmount();
    disarm();
    restoreViewport();
    getAsk.mockRestore();
    getInbox.mockRestore();
    getIssue.mockRestore();
  }
});

test("at 390 px a click on a row's mark that leaves the focus on Inbox options hands it to the selection bar's first control", async () => {
  const restoreViewport = phoneViewport();
  const getInbox = spyOn(api, "getInbox").mockResolvedValue(SNOOZED_ROWS);
  const getAsk = mockAskReads(SNOOZED_ROWS);
  const getIssue = mockIssueReads();
  const { unmount } = renderInbox("/?group=none");
  try {
    await waitFor(() => expect(rowIds()).toEqual(["ask-a", "ask-b", "ask-c"]));
    const options = await screen.findByRole("button", { name: "Inbox options" });
    act(() => options.focus());
    const mark = within(shortRow("ask-b")).getByRole("checkbox");
    act(() => mark.click());
    await screen.findByText("1 selected");
    const bar = screen.getByRole("toolbar", { name: "Selected rows" });
    await waitFor(() => expect(within(bar).getByLabelText("Snooze selected asks")).toHaveFocus());
  } finally {
    unmount();
    disarm();
    restoreViewport();
    getAsk.mockRestore();
    getInbox.mockRestore();
    getIssue.mockRestore();
  }
});

test.each([
  ["no press of the reader's", false],
  ["a press of the reader's still live in the open item", true],
] as const)(
  "at 390 px a refetch that takes the marked row off the list takes the bar from the focus on its Next item with %s: the focus stays on the body and nothing scrolls",
  async (_press, live) => {
    const user = userEvent.setup();
    const restoreViewport = phoneViewport();
    let served: readonly InboxRow[] = SNOOZED_ROWS;
    const getInbox = spyOn(api, "getInbox").mockImplementation(async () => [...served]);
    const getAsk = mockAskReads(SNOOZED_ROWS);
    const getIssue = mockIssueReads();
    const scrolls: WatchedScroll[] = [];
    const stopWatching = watchScrolls((scroll) => scrolls.push(scroll));
    const { queryClient, unmount } = renderInbox();
    let release = () => {};
    try {
      await waitFor(() => expect(rowIds()).toEqual(["ask-a", "ask-b", "ask-c"]));
      await user.click(within(shortRow("ask-a")).getByRole("checkbox"));
      await screen.findByText("1 selected");
      await user.click(shortRow("ask-b"));
      await screen.findByTestId("inbox-reading-view");
      const bar = screen.getByRole("toolbar", { name: "Selected rows" });
      const next = await within(bar).findByRole("button", { name: "Next item" });
      act(() => next.focus());
      const view = screen.getByTestId("inbox-reading-view");
      if (live) {
        armHandOff(view);
        release = holdHandOff();
      }
      await afterFrameAndTasks();
      expect(next).toHaveFocus();
      scrolls.length = 0;

      served = SNOOZED_ROWS.filter((row) => row.id !== "ask-a");
      await act(async () => {
        expect(pressMadeIn(view)).toBe(live);
        await queryClient.refetchQueries({ queryKey: ["inbox"] });
      });
      await waitFor(() =>
        expect(screen.queryByRole("toolbar", { name: "Selected rows" })).toBeNull()
      );
      expect(rowIds()).toEqual(["ask-b", "ask-c"]);
      expect(viewRow()).toBe("ask-b");
      const strip = screen
        .getByTestId("inbox-reading-view")
        .querySelector<HTMLElement>("[data-inbox-reading-bar]");
      if (strip === null) throw new Error("the bar's going drew no strip");
      expect(within(strip).getByRole("button", { name: "Next item" })).not.toHaveAttribute(
        "aria-disabled"
      );
      await afterFrameAndTasks();

      expect(placeOf(document.activeElement)).toBe("the body");
      expect(scrolls).toEqual([]);
    } finally {
      release();
      unmount();
      disarm();
      stopWatching();
      restoreViewport();
      getAsk.mockRestore();
      getInbox.mockRestore();
      getIssue.mockRestore();
    }
  }
);

test.each(["a wheel", "a key"] as const)(
  "at 390 px, with the landing of the bar's Dismiss of the open row owed, %s in the row's reading view owes it again, made on the next row's view's scroller once the row goes",
  async (reader) => {
    const user = userEvent.setup();
    const width = movableReadingPaneWidth(390);
    const threads = serveThreads();
    const { queryClient, unmount } = renderInbox("/?group=none");
    try {
      const mark = await markOpenThread(user);
      const apply = Promise.withResolvers<void>();
      const cancel = spyOn(queryClient, "cancelQueries").mockReturnValue(apply.promise);
      try {
        await user.click(
          (await selectionActions(user, "Dismiss selected threads")).getByRole("button", {
            name: "Dismiss selected threads",
          })
        );
        expect(screen.queryByRole("toolbar", { name: "Selected rows" })).toBeNull();
        await waitFor(() => expect(placeOf(document.activeElement)).toBe(placeOf(mark)));
        if (reader === "a wheel") {
          mark.dispatchEvent(new WheelEvent("wheel", { bubbles: true }));
        } else {
          await user.keyboard("{ArrowDown}");
        }
        await afterFrameAndTasks();
        expect(placeOf(document.activeElement)).toBe(placeOf(mark));
        expect(viewRow()).toBe("reply:c2");
      } finally {
        cancel.mockRestore();
      }

      await act(async () => {
        apply.resolve();
        await apply.promise;
      });
      await waitFor(() => expect(viewRow()).toBe("reply:c3"));
      await waitFor(() => expect(placeOf(document.activeElement)).toBe(placeOf(viewMark())));
    } finally {
      await threads.restore();
      unmount();
      width.restore();
    }
  }
);

test("at 390 px, with the bar's Snooze of the open row out, an x on the view's scroller that unticks the open row owes the landing, made on the next row's view's scroller once the row goes", async () => {
  const user = userEvent.setup();
  const width = movableReadingPaneWidth(390);
  const snoozes = serveHeldSnoozes(SNOOZED_ROWS);
  const { unmount } = renderInbox();
  try {
    const mark = await snoozeOpenRow(user);
    await user.click(mark);
    await user.keyboard("x");
    expect(markOf("ask-b")).not.toBeChecked();
    await afterFrameAndTasks();
    expect(placeOf(document.activeElement)).toBe(placeOf(mark));
    expect(screen.getByRole("toolbar", { name: "Selected rows" })).toBeInTheDocument();

    await snoozes.land();
    await waitFor(() => expect(viewRow()).toBe("ask-c"));
    await waitFor(() => expect(placeOf(document.activeElement)).toBe(placeOf(viewMark())));
  } finally {
    unmount();
    width.restore();
    snoozes.restore();
  }
});

function serveHeldDismiss() {
  let inbox: MyReplyRow[] = ["c1", "c2", "c3"].map((id) => replyRow(id));
  const read = (rows: readonly MyReplyRow[]): MyRepliesResponse => ({
    as_of: "2026-10-12T00:00:00Z",
    limit: 200,
    offset: 0,
    rows: [...rows],
    total: rows.length,
  });
  const getInbox = spyOn(api, "getInbox").mockResolvedValue([]);
  const listMyReplies = spyOn(api, "listMyReplies").mockImplementation(async (page) =>
    read(page.state === "inbox" ? inbox : [])
  );
  const getIssue = mockIssueReads();
  const getComment = mockCommentThreadReads([]);
  const answer = Promise.withResolvers<{ dismissed: number }>();
  answerInboxDismisses().mockImplementation(async (body) => {
    const taken = await answer.promise;
    const named = new Set(body.threads);
    inbox = inbox.filter((row) => !named.has(`reply:${row.thread_id}`));
    return taken;
  });
  return {
    land: () =>
      act(async () => {
        answer.resolve({ dismissed: 2 });
        await answer.promise;
      }),
    refuse: () =>
      act(async () => {
        answer.reject(new ApiError(409, { error: "conflict" }));
        await answer.promise.catch(() => undefined);
      }),
    restore: () => {
      getComment.mockRestore();
      getIssue.mockRestore();
      listMyReplies.mockRestore();
      getInbox.mockRestore();
    },
    takeAway: (threadId: string) => {
      inbox = inbox.filter((row) => row.thread_id !== threadId);
    },
  };
}

async function markTwoThreads(user: UserEvent): Promise<HTMLElement> {
  await waitFor(() => expect(rowIds()).toEqual(["reply:c1", "reply:c2", "reply:c3"]));
  await user.click(within(shortRow("reply:c1")).getByRole("checkbox"));
  await screen.findByText("1 selected");
  await user.click(shortRow("reply:c2"));
  await screen.findByTestId("inbox-reading-view");
  expect(viewRow()).toBe("reply:c2");
  const mark = viewMark();
  await user.click(mark);
  await user.keyboard("x");
  await screen.findByText("2 selected");
  return mark;
}

/** The pointer travelling on over the list the reading view hides, as its motion hold hears it
 *  (`useMotionHold`): a move over the list of its rows, on no row. */
function travel(): void {
  const items = screen.getByTestId("inbox-list").querySelector("ul");
  if (items === null) throw new Error("the list draws no rows");
  fireEvent.pointerMove(items);
}

/** The pointer leaving that list, so its motion hold adopts the read it was holding back. */
function rest(): void {
  const root = screen.getByTestId("inbox-list").firstElementChild;
  if (root === null) throw new Error("the list has no rows' root");
  fireEvent.pointerLeave(root);
}

test.each(["no act", "a wheel", "a key"] as const)(
  "at 390 px, with the bar's Dismiss of the open row and another row out while the pointer travels, %s, the write landing and the rows going lands the focus on the next row's view's scroller, never on the body",
  async (reader) => {
    const user = userEvent.setup();
    const width = movableReadingPaneWidth(390);
    const threads = serveHeldDismiss();
    const { unmount } = renderInbox("/?group=none");
    const focus = recordFocus();
    let moving: number | undefined;
    try {
      const mark = await markTwoThreads(user);
      travel();
      moving = window.setInterval(travel, 100);
      await user.click(
        (await selectionActions(user, "Dismiss selected threads")).getByRole("button", {
          name: "Dismiss selected threads",
        })
      );
      travel();
      expect(screen.queryByRole("toolbar", { name: "Selected rows" })).toBeNull();
      await waitFor(() => expect(placeOf(document.activeElement)).toBe(placeOf(mark)));
      travel();
      if (reader === "a wheel") {
        mark.dispatchEvent(new WheelEvent("wheel", { bubbles: true }));
      } else if (reader === "a key") {
        await user.keyboard("{ArrowDown}");
      }
      travel();
      await afterFrameAndTasks();
      travel();
      expect(placeOf(document.activeElement)).toBe(placeOf(mark));
      expect(viewRow()).toBe("reply:c2");

      await threads.land();
      travel();
      await afterFrameAndTasks();
      travel();
      expect(rowIds()).toEqual(["reply:c1", "reply:c2", "reply:c3"]);
      expect(viewRow()).toBe("reply:c2");
      const from = focus.landed.length;

      window.clearInterval(moving);
      rest();
      await waitFor(() => expect(viewRow()).toBe("reply:c3"));
      await waitFor(() => expect(placeOf(document.activeElement)).toBe(placeOf(viewMark())));
      await afterFrameAndTasks();
      expect(placeOf(document.activeElement)).toBe(placeOf(viewMark()));
      expect(rowIds()).toEqual(["reply:c3"]);
      expect(focus.landed.slice(from).filter((place) => place.startsWith("the list"))).toEqual([]);
    } finally {
      window.clearInterval(moving);
      focus.stop();
      await threads.land();
      unmount();
      width.restore();
      threads.restore();
    }
  }
);

test("at 390 px the open row another device dismissed is named leaving by nothing: the view gives way to the list at its place, and the bar's hand-off lands nothing", async () => {
  const user = userEvent.setup();
  const width = movableReadingPaneWidth(390);
  const threads = serveHeldDismiss();
  const { queryClient, unmount } = renderInbox("/?group=none");
  const focus = recordFocus();
  try {
    await markTwoThreads(user);
    const from = focus.landed.length;

    threads.takeAway("c2");
    await act(async () => {
      await queryClient.refetchQueries({ queryKey: myRepliesKey });
    });
    await waitFor(() => expect(screen.queryByTestId("inbox-reading-view")).not.toBeInTheDocument());
    expect(screen.getByText("This item left your Inbox.").getAttribute("role")).toBe("status");
    await afterFrameAndTasks();
    expect(placeOf(document.activeElement)).toBe("the body");
    expect(rowIds()).toEqual(["reply:c1", "reply:c3"]);
    expect(screen.getByText("1 selected")).toBeInTheDocument();
    expect(focus.landed.slice(from)).toEqual([]);
  } finally {
    focus.stop();
    unmount();
    width.restore();
    threads.restore();
  }
});

test("at 390 px a refused Dismiss of the open row ends its name at the refusal: the landing is made on the scroller of the row's reading view, and nothing is owed after it", async () => {
  const user = userEvent.setup();
  const width = movableReadingPaneWidth(390);
  const threads = serveHeldDismiss();
  const { unmount } = renderInbox("/?group=none");
  let moving: number | undefined;
  try {
    const mark = await markTwoThreads(user);
    travel();
    moving = window.setInterval(travel, 100);
    await user.click(
      (await selectionActions(user, "Dismiss selected threads")).getByRole("button", {
        name: "Dismiss selected threads",
      })
    );
    await waitFor(() => expect(placeOf(document.activeElement)).toBe(placeOf(mark)));

    await threads.refuse();
    await screen.findByText(/^Could not dismiss 2 threads: /);
    await afterFrameAndTasks();
    expect(viewRow()).toBe("reply:c2");
    expect(placeOf(document.activeElement)).toBe(placeOf(mark));
    window.clearInterval(moving);
    rest();
    await waitFor(() => expect(rowIds()).toEqual(["reply:c1", "reply:c2", "reply:c3"]));
    expect(viewRow()).toBe("reply:c2");

    act(() => mark.blur());
    expect(document.activeElement).toBe(document.body);
    travel();
    rest();
    await afterFrameAndTasks();
    expect(placeOf(document.activeElement)).toBe("the body");
    expect(viewRow()).toBe("reply:c2");
  } finally {
    window.clearInterval(moving);
    unmount();
    width.restore();
    threads.restore();
  }
});

test("below the split width Escape in the reading view's answer box is the box's, and leaves the view only from outside a text field", async () => {
  const user = userEvent.setup();
  const rows = [
    inboxIssue("ask-a", "CORE-1", "Which approach?"),
    inboxIssue("ask-b", "CORE-2", "Which format?"),
  ];
  const getInbox = spyOn(api, "getInbox").mockResolvedValue(rows);
  const getAsk = mockAskReads(rows);
  const getIssue = mockIssueReads();
  const { unmount } = renderInbox();

  try {
    await waitFor(() => expect(rowIds()).toEqual(["ask-a", "ask-b"]));
    await user.click(shortRow("ask-a"));
    const view = await screen.findByTestId("inbox-reading-view");
    const box = view.querySelector<HTMLElement>("[data-ask-answer]");
    if (box === null) throw new Error("the reading view drew no answer box");
    await user.click(box);
    await user.keyboard("Ship it");

    await user.keyboard("{Escape}");
    expect(address()).toBe("/?item=ask-a");
    expect(screen.getByTestId("inbox-reading-view")).toBe(view);
    expect(within(view).getByTestId("ask-ask-a")).toBeTruthy();
    expect(box).toHaveValue("Ship it");
    expect(box).toHaveFocus();

    act(() => {
      screen.getByTestId("inbox-pane-scroller").focus();
    });
    await user.keyboard("{Escape}");
    await waitFor(() => expect(screen.queryByTestId("inbox-reading-view")).not.toBeInTheDocument());
    expect(address()).toBe("/");
    expect(shortRow("ask-a")).toHaveFocus();
  } finally {
    unmount();
    getAsk.mockRestore();
    getInbox.mockRestore();
    getIssue.mockRestore();
  }
});

test("below the split width Assign to me in the reading view's head PATCHes the viewer's login", async () => {
  const user = userEvent.setup();
  const orphan = issueAsk(
    {
      id: "ask-orphan",
      issue: { assignee: null, key: "CORE-3", title: "Nobody's issue" },
      issue_key: "CORE-3",
      question: "Orphan question?",
    },
    null
  );
  const rows = [orphan];
  const getInbox = spyOn(api, "getInbox").mockResolvedValue(rows);
  const getAsk = mockAskReads(rows);
  const getIssue = mockIssueReads();
  const save = Promise.withResolvers<Issue>();
  const patchIssue = answerIssuePatches().mockImplementation(() => save.promise);
  const { unmount } = renderInbox("/?assignee=unassigned");

  try {
    await waitFor(() => expect(rowIds()).toEqual(["ask-orphan"]));
    expect(
      within(shortRow("ask-orphan")).queryByRole("button", { name: "Assign CORE-3 to me" })
    ).toBeNull();
    await user.click(shortRow("ask-orphan"));
    const view = await screen.findByTestId("inbox-reading-view");
    await user.click(within(view).getByRole("button", { name: "Assign CORE-3 to me" }));
    await waitFor(() =>
      expect(patchIssue).toHaveBeenCalledWith("CORE-3", { assignee: "alice" }, keyedAttempt)
    );
    await act(async () => {
      save.resolve(narrowIssueOf(orphan, "alice"));
      await save.promise;
    });
  } finally {
    unmount();
    patchIssue.mockRestore();
    getAsk.mockRestore();
    getInbox.mockRestore();
    getIssue.mockRestore();
  }
});

test("below the split width a row the column chose by itself is no row the reader opened: narrowing shows the list", async () => {
  const user = userEvent.setup();
  const width = movableReadingPaneWidth(1440);
  const rows = [
    inboxIssue("ask-a", "CORE-1", "Which approach?"),
    inboxIssue("ask-b", "CORE-2", "Which format?"),
  ];
  const getInbox = spyOn(api, "getInbox").mockResolvedValue(rows);
  const getAsk = mockAskReads(rows);
  const getIssue = mockIssueReads();
  const { unmount } = renderInbox();

  try {
    await screen.findByTestId("inbox-pane");
    await waitFor(() => expect(address()).toBe("/?item=ask-a"));

    act(() => width.setWidth(PHONE_LAYOUT_WIDTH));
    await waitFor(() => expect(address()).toBe("/"));
    expect(screen.queryByTestId("inbox-reading-view")).not.toBeInTheDocument();
    expect(screen.getByTestId("inbox-list").closest("[hidden]")).toBeNull();

    act(() => width.setWidth(1440));
    await waitFor(() => expect(address()).toBe("/?item=ask-a"));
    await user.click(shortRow("ask-b"));
    await waitFor(() => expect(address()).toBe("/?item=ask-b"));
    act(() => width.setWidth(PHONE_LAYOUT_WIDTH));
    const view = await screen.findByTestId("inbox-reading-view");
    expect(within(view).getByTestId("ask-ask-b")).toBeTruthy();
  } finally {
    unmount();
    width.restore();
    getAsk.mockRestore();
    getInbox.mockRestore();
    getIssue.mockRestore();
  }
});

test("below the split width the way back from an opened row stays on the Inbox after a Back and a width change", async () => {
  const user = userEvent.setup();
  const width = movableReadingPaneWidth(PHONE_LAYOUT_WIDTH);
  const rows = [
    inboxIssue("ask-a", "CORE-1", "Which approach?"),
    inboxIssue("ask-b", "CORE-2", "Which format?"),
  ];
  const getInbox = spyOn(api, "getInbox").mockResolvedValue(rows);
  const getAsk = mockAskReads(rows);
  const getIssue = mockIssueReads();
  const { unmount } = renderInbox(["/agents", "/"]);

  try {
    await waitFor(() => expect(rowIds()).toEqual(["ask-a", "ask-b"]));
    await user.click(shortRow("ask-a"));
    await screen.findByTestId("inbox-reading-view");
    await user.click(screen.getByRole("button", { name: "History back" }));
    await waitFor(() => expect(address()).toBe("/"));

    act(() => width.setWidth(1440));
    await waitFor(() => expect(address()).toBe("/?item=ask-a"));
    act(() => width.setWidth(PHONE_LAYOUT_WIDTH));
    await waitFor(() => expect(address()).toBe("/"));
    expect(screen.queryByTestId("inbox-reading-view")).not.toBeInTheDocument();

    await user.click(shortRow("ask-b"));
    const view = await screen.findByTestId("inbox-reading-view");
    await user.click(within(view).getByRole("button", { name: "Back to the Inbox list" }));
    await waitFor(() => expect(address()).toBe("/"));
    await user.click(screen.getByRole("button", { name: "History back" }));
    expect(address()).toBe("/agents");
  } finally {
    unmount();
    width.restore();
    getAsk.mockRestore();
    getInbox.mockRestore();
    getIssue.mockRestore();
  }
});

test("below the split width a reload onto an opened row keeps its way back: the strip's Back goes back through the entry the open pushed", async () => {
  const user = userEvent.setup();
  const rows = [
    inboxIssue("ask-a", "CORE-1", "Which approach?"),
    inboxIssue("ask-b", "CORE-2", "Which format?"),
  ];
  const getInbox = spyOn(api, "getInbox").mockResolvedValue(rows);
  const getAsk = mockAskReads(rows);
  const getIssue = mockIssueReads();
  const { unmount } = renderInbox([
    "/agents",
    "/",
    { pathname: "/", search: "?item=ask-a", state: { inboxOverList: true } },
  ]);

  try {
    const view = await screen.findByTestId("inbox-reading-view");
    await user.click(within(view).getByRole("button", { name: "Back to the Inbox list" }));
    await waitFor(() => expect(address()).toBe("/"));
    await user.click(screen.getByRole("button", { name: "History back" }));
    expect(address()).toBe("/agents");
  } finally {
    unmount();
    getAsk.mockRestore();
    getInbox.mockRestore();
    getIssue.mockRestore();
  }
});

test("below the split width Escape on an answer option steps out to the view and keeps the pick; the next Escape is the list", async () => {
  const user = userEvent.setup();
  const rows = [
    inboxIssue("ask-a", "CORE-1", "Which approach?", {
      options: [{ label: "Ship" }, { label: "Hold" }],
    }),
  ];
  const getInbox = spyOn(api, "getInbox").mockResolvedValue(rows);
  const getAsk = mockAskReads(rows);
  const getIssue = mockIssueReads();
  const { unmount } = renderInbox();

  try {
    await waitFor(() => expect(rowIds()).toEqual(["ask-a"]));
    await user.click(shortRow("ask-a"));
    const view = await screen.findByTestId("inbox-reading-view");
    const ship = await within(view).findByRole("radio", { name: "Ship" });
    await user.click(ship);
    expect(ship).toHaveFocus();

    await user.keyboard("{Escape}");
    expect(screen.getByTestId("inbox-reading-view")).toBe(view);
    expect(screen.getByTestId("inbox-pane-scroller")).toHaveFocus();
    expect(ship).toBeChecked();
    expect(appKeymap.actions().map((action) => action.id)).not.toContain("leave-reading");

    await user.keyboard("{Escape}");
    await waitFor(() => expect(screen.queryByTestId("inbox-reading-view")).not.toBeInTheDocument());
    expect(address()).toBe("/");
  } finally {
    unmount();
    getAsk.mockRestore();
    getInbox.mockRestore();
    getIssue.mockRestore();
  }
});

test("below the split width picking an option after j does not hand off the previous item's lost focus", async () => {
  disarm();
  const user = userEvent.setup();
  const first = inboxIssue("ask-a", "CORE-1", "Which approach?");
  const second = inboxIssue("ask-b", "CORE-2", "Which format?", {
    options: [{ label: "JSON" }, { label: "YAML" }],
  });
  const rows = [first, second];
  const getInbox = spyOn(api, "getInbox").mockResolvedValue(rows);
  const getAsk = mockAskReads(rows);
  const getIssue = mockIssueReads();
  const { queryClient, unmount } = renderInbox("/?item=ask-a");

  try {
    const view = await screen.findByTestId("inbox-reading-view");
    const oldControl = within(view).getByRole("button", { name: "More actions" });
    act(() => oldControl.focus());
    expect(oldControl).toHaveFocus();
    expect(pressArmed()).toBe(false);

    await user.keyboard("j");
    const option = await within(view).findByRole("radio", { name: "JSON" });
    const scroller = within(view).getByTestId("inbox-pane-scroller");
    expect(address()).toBe("/?item=ask-b");
    expect(oldControl).not.toBeInTheDocument();
    expect(scroller).toHaveFocus();
    act(() => scroller.blur());
    expect(document.body).toHaveFocus();
    expect(pressArmed()).toBe(false);

    act(() => {
      document.body.dispatchEvent(new KeyboardEvent("keydown", { bubbles: true, key: "1" }));
      expect(pressArmed()).toBe(true);
      queryClient.setQueryData(["inbox"], [second]);
    });
    expect(option).toBeChecked();
    expect(rowIds()).toEqual(["ask-b"]);
    expect(scroller).not.toHaveFocus();
    expect(document.body).toHaveFocus();
  } finally {
    unmount();
    getAsk.mockRestore();
    getInbox.mockRestore();
    getIssue.mockRestore();
  }
});

test("below the split width Enter opens the focused row with the caret in its answer box", async () => {
  const user = userEvent.setup();
  const rows = [
    inboxIssue("ask-a", "CORE-1", "Which approach?"),
    inboxIssue("ask-b", "CORE-2", "Which format?"),
  ];
  const getInbox = spyOn(api, "getInbox").mockResolvedValue(rows);
  const getAsk = mockAskReads(rows);
  const getIssue = mockIssueReads();
  const { unmount } = renderInbox();

  try {
    await waitFor(() => expect(rowIds()).toEqual(["ask-a", "ask-b"]));
    shortRow("ask-b").focus();
    await user.keyboard("{Enter}");
    const view = await screen.findByTestId("inbox-reading-view");
    await waitFor(() => expect(view.querySelector("[data-ask-answer]")).toHaveFocus());
  } finally {
    unmount();
    getAsk.mockRestore();
    getInbox.mockRestore();
    getIssue.mockRestore();
  }
});

test("below the split width the reading view's scroller answers x, j, k and Enter, and draws the focus ring", async () => {
  const user = userEvent.setup();
  const rows = [
    inboxIssue("ask-a", "CORE-1", "Which approach?"),
    inboxIssue("ask-b", "CORE-2", "Which format?"),
    inboxIssue("ask-c", "CORE-3", "Which name?"),
  ];
  const getInbox = spyOn(api, "getInbox").mockResolvedValue(rows);
  const getAsk = mockAskReads(rows);
  const getIssue = mockIssueReads();
  const { unmount } = renderInbox();
  const fromScroller = (): HTMLElement => {
    const scroller = within(screen.getByTestId("inbox-reading-view")).getByTestId(
      "inbox-pane-scroller"
    );
    act(() => scroller.focus());
    return scroller;
  };

  try {
    await waitFor(() => expect(rowIds()).toEqual(["ask-a", "ask-b", "ask-c"]));
    shortRow("ask-b").focus();
    await user.keyboard("{Enter}");
    const scroller = await screen.findByTestId("inbox-pane-scroller");
    act(() => scroller.focus());
    expect(scroller).toHaveFocus();
    expect(scroller.matches(":focus-visible")).toBe(true);
    expect([...scroller.classList]).toEqual(
      expect.arrayContaining(["focus-visible:ring-2", ...focusVisibleRing.split(" ")])
    );

    fromScroller();
    await user.keyboard("x");
    expect(screen.getByRole("toolbar", { name: "Selected rows" })).toHaveTextContent("1 selected");
    expect(markOf("ask-b")).toBeChecked();
    fromScroller();
    await user.keyboard("x");
    await waitFor(() =>
      expect(screen.queryByRole("toolbar", { name: "Selected rows" })).toBeNull()
    );
    expect(markOf("ask-b")).not.toBeChecked();

    fromScroller();
    await user.keyboard("j");
    await waitFor(() => expect(viewRow()).toBe("ask-c"));
    fromScroller();
    await user.keyboard("k");
    await waitFor(() => expect(viewRow()).toBe("ask-b"));

    fromScroller();
    await user.keyboard("{Enter}");
    expect(
      screen.getByTestId("inbox-reading-view").querySelector("[data-ask-answer]")
    ).toHaveFocus();
  } finally {
    unmount();
    getAsk.mockRestore();
    getInbox.mockRestore();
    getIssue.mockRestore();
  }
});

test("below the split width `h` on a focused ask row opens its view at the head's Snooze, and with rows marked reaches the bar the view shows", async () => {
  const user = userEvent.setup();
  const rows = [
    inboxIssue("ask-a", "CORE-1", "Which approach?"),
    inboxIssue("ask-b", "CORE-2", "Which format?"),
  ];
  const getInbox = spyOn(api, "getInbox").mockResolvedValue(rows);
  const getAsk = mockAskReads(rows);
  const getIssue = mockIssueReads();
  const { unmount } = renderInbox();

  try {
    await waitFor(() => expect(rowIds()).toEqual(["ask-a", "ask-b"]));
    shortRow("ask-b").focus();
    await user.keyboard("h");
    const view = await screen.findByTestId("inbox-reading-view");
    expect(address()).toBe("/?item=ask-b");
    await waitFor(() => expect(document.activeElement?.matches("[data-inbox-snooze]")).toBe(true));
    expect(view.contains(document.activeElement)).toBe(true);

    screen.getByTestId("inbox-pane-scroller").focus();
    await user.keyboard("x");
    expect(within(view).queryByRole("checkbox", { name: /^Select / })).toBeNull();
    expect(screen.getByRole("toolbar", { name: "Selected rows" })).toHaveTextContent("1 selected");
    await user.keyboard("h");
    expect(screen.getByLabelText("Snooze selected asks")).toHaveFocus();
  } finally {
    unmount();
    getAsk.mockRestore();
    getInbox.mockRestore();
    getIssue.mockRestore();
  }
});

test("below the split width a row the column handed its own pick on to is no row the reader opened either", async () => {
  const width = movableReadingPaneWidth(1440);
  const rows = [
    inboxIssue("ask-a", "CORE-1", "Which approach?"),
    inboxIssue("ask-b", "CORE-2", "Which format?"),
  ];
  let served: InboxRow[] = rows;
  const getInbox = spyOn(api, "getInbox").mockImplementation(async () => served);
  const getAsk = mockAskReads(rows);
  const getIssue = mockIssueReads();
  const { queryClient, unmount } = renderInbox();

  try {
    await screen.findByTestId("inbox-pane");
    await waitFor(() => expect(address()).toBe("/?item=ask-a"));
    served = [rows[1] as InboxRow];
    await act(async () => {
      await queryClient.refetchQueries({ queryKey: ["inbox"] });
    });
    await waitFor(() => expect(address()).toBe("/?item=ask-b"));

    act(() => width.setWidth(PHONE_LAYOUT_WIDTH));
    await waitFor(() => expect(address()).toBe("/"));
    expect(screen.queryByTestId("inbox-reading-view")).not.toBeInTheDocument();
    expect(screen.getByTestId("inbox-list").closest("[hidden]")).toBeNull();
  } finally {
    unmount();
    width.restore();
    getAsk.mockRestore();
    getInbox.mockRestore();
    getIssue.mockRestore();
  }
});

test("below the split width when the open row leaves an empty list, the list is back and its keys work", async () => {
  const user = userEvent.setup();
  const rows = [inboxIssue("ask-a", "CORE-1", "Which approach?")];
  let served: InboxRow[] = rows;
  const getInbox = spyOn(api, "getInbox").mockImplementation(async () => served);
  const getAsk = mockAskReads(rows);
  const getIssue = mockIssueReads();
  const { queryClient, unmount } = renderInbox(["/agents", "/"]);

  try {
    await waitFor(() => expect(rowIds()).toEqual(["ask-a"]));
    await user.click(shortRow("ask-a"));
    await screen.findByTestId("inbox-reading-view");
    expect(address()).toBe("/?item=ask-a");

    served = [];
    await act(async () => {
      await queryClient.refetchQueries({ queryKey: ["inbox"] });
    });
    await waitFor(() => expect(address()).toBe("/"));
    expect(screen.queryByTestId("inbox-reading-view")).not.toBeInTheDocument();
    document.body.focus();
    await user.keyboard("f");
    expect(screen.getByRole("searchbox", { name: "Search asks" })).toHaveFocus();
    await user.click(screen.getByRole("button", { name: "History back" }));
    expect(address()).toBe("/agents");
  } finally {
    unmount();
    getAsk.mockRestore();
    getInbox.mockRestore();
    getIssue.mockRestore();
  }
});

test("below the split width the list drawn again while the first thread read is out keeps a dropped row under the focus", async () => {
  const user = userEvent.setup();
  const rows = [
    inboxIssue("ask-a", "CORE-1", "Which approach?"),
    inboxIssue("ask-b", "CORE-2", "Which format?"),
    inboxIssue("ask-c", "CORE-3", "Which owner?"),
  ];
  let served: InboxRow[] = rows;
  const getInbox = spyOn(api, "getInbox").mockImplementation(async () => served);
  const getAsk = mockAskReads(rows);
  const getIssue = mockIssueReads();
  const threads = holdThreadsRead();
  const { queryClient, unmount } = renderInbox("/", { asksReadBefore: rows });
  const readAsksAgain = async () => {
    const read = threads.nextRead();
    let refetched = Promise.resolve();
    await act(async () => {
      refetched = queryClient.refetchQueries({ queryKey: ["inbox"] });
      await read.requested;
    });
    await read.land([]);
    await act(() => refetched);
  };

  try {
    await waitFor(() => expect(rowIds()).toEqual(["ask-a", "ask-b", "ask-c"]));
    await user.click(shortRow("ask-a"));
    await screen.findByTestId("inbox-reading-view");
    await user.unhover(shortRow("ask-a"));

    served = rows.slice(1);
    await readAsksAgain();
    await waitFor(() => expect(screen.queryByTestId("inbox-reading-view")).not.toBeInTheDocument());
    expect(address()).toBe("/?item=ask-a");
    expect(screen.getByTestId("inbox-list").closest("[hidden]")).toBeNull();
    expect(rowIds()).toEqual(["ask-b", "ask-c"]);

    act(() => shortRow("ask-b").focus());
    served = [];
    await readAsksAgain();
    await waitFor(() => expect(rowIds()).toEqual(["ask-b"]));
    expect(shortRow("ask-b")).toHaveFocus();

    act(() => document.body.focus());
    await waitFor(() => expect(rowIds()).toEqual([]));
  } finally {
    unmount();
    threads.restore();
    getAsk.mockRestore();
    getInbox.mockRestore();
    getIssue.mockRestore();
  }
});

test("below the split width `1`-`9` and `y` on a focused ask row open it and act in its view", async () => {
  const user = userEvent.setup();
  const rows = [
    inboxIssue("ask-a", "CORE-1", "Which approach?", {
      options: [{ label: "Ship" }, { label: "Hold" }],
    }),
    inboxIssue("ask-b", "CORE-2", "Which format?"),
  ];
  const getInbox = spyOn(api, "getInbox").mockResolvedValue(rows);
  const getAsk = mockAskReads(rows);
  const getIssue = mockIssueReads();
  const { unmount } = renderInbox();

  try {
    await waitFor(() => expect(rowIds()).toEqual(["ask-a", "ask-b"]));
    shortRow("ask-a").focus();
    await user.keyboard("2");
    const view = await screen.findByTestId("inbox-reading-view");
    expect(address()).toBe("/?item=ask-a");
    await waitFor(() =>
      expect((within(view).getByRole("radio", { name: "Hold" }) as HTMLInputElement).checked).toBe(
        true
      )
    );

    await user.click(within(view).getByRole("button", { name: "Back to the Inbox list" }));
    await waitFor(() => expect(screen.queryByTestId("inbox-reading-view")).not.toBeInTheDocument());
    shortRow("ask-b").focus();
    await user.keyboard("y");
    const next = await screen.findByTestId("inbox-reading-view");
    expect(address()).toBe("/?item=ask-b");
    expect(await within(next).findByText(/^(Copied|Copy failed - select the text)$/)).toBeTruthy();
  } finally {
    unmount();
    getAsk.mockRestore();
    getInbox.mockRestore();
    getIssue.mockRestore();
  }
});

test("below the split width a pick whose option draws after a live update took away the control the reader moved to presses nothing and leaves the focus on the body", async () => {
  const user = userEvent.setup();
  const open = inboxIssue("ask-a", "CORE-1", "Which approach?");
  const decision = inboxIssue("ask-d", "CORE-3", "Ship behind a flag?", {
    block_artifact: { id: "artifact-1", primary: true, slug: "spec" },
    block_id: "ship_it",
    options: [{ label: "Ship" }, { label: "Hold" }],
    snoozed_until: soon(),
  });
  let served: InboxRow[] = [open, decision];
  const getInbox = spyOn(api, "getInbox").mockImplementation(async () => served);
  const getAsk = mockAskReads([open, decision]);
  const getIssue = mockIssueReads();
  const documentRead = Promise.withResolvers<never>();
  const getArtifact = spyOn(api, "getArtifact").mockImplementation(() => documentRead.promise);
  const getArtifactText = spyOn(api, "getArtifactText").mockResolvedValue({
    markdown: "",
    token: "",
    unsettled: true,
    version: null,
  });
  const getArtifactTextWithBlocks = spyOn(api, "getArtifactTextWithBlocks").mockRejectedValue(
    new Error("DOCUMENT_UNLOADABLE")
  );
  const { queryClient, unmount } = renderInbox();

  try {
    await waitFor(() => expect(rowIds()).toContain("ask-a"));
    await user.click(screen.getByRole("button", { name: /^Snoozed \(1\)/ }));
    await waitFor(() => expect(rowIds()).toEqual(["ask-a", "ask-d"]));
    shortRow("ask-d").focus();
    await user.keyboard("2");
    const view = await screen.findByTestId("inbox-reading-view");
    await waitFor(() => expect(getArtifact).toHaveBeenCalledWith("artifact-1"));
    expect(view.querySelector("[data-ask-option]")).toBeNull();

    const unsnooze = within(view).getByRole("button", { name: /^Un-snooze / });
    act(() => unsnooze.focus());
    served = [open, { ...decision, snoozed_until: null }];
    await act(async () => {
      await queryClient.refetchQueries({ queryKey: ["inbox"] });
    });
    expect(within(view).queryByRole("button", { name: /^Un-snooze / })).toBeNull();
    expect(document.activeElement).toBe(document.body);

    await act(async () => {
      documentRead.reject(new Error("DOCUMENT_UNLOADABLE"));
      await documentRead.promise.catch(() => undefined);
    });
    const hold = (await within(view).findByRole("radio", { name: "Hold" })) as HTMLInputElement;
    expect(hold.checked).toBe(false);
    expect(document.activeElement).toBe(document.body);
  } finally {
    unmount();
    getArtifactTextWithBlocks.mockRestore();
    getArtifactText.mockRestore();
    getArtifact.mockRestore();
    getAsk.mockRestore();
    getInbox.mockRestore();
    getIssue.mockRestore();
  }
});

test("below the split width the reader's own Assign to me under Unassigned moves the view to the next row, as the column does, and says nothing left", async () => {
  const user = userEvent.setup();
  const rows = [
    orphanAsk("ask-oa", "CORE-3", "First orphan?"),
    orphanAsk("ask-ob", "CORE-4", "Second orphan?"),
  ];
  const getInbox = spyOn(api, "getInbox").mockResolvedValue(rows);
  const getAsk = mockAskReads(rows);
  const getIssue = mockIssueReads();
  const save = Promise.withResolvers<Issue>();
  const patchIssue = answerIssuePatches().mockImplementation(() => save.promise);
  const { unmount } = renderInbox("/?assignee=unassigned");

  try {
    await waitFor(() => expect(rowIds()).toEqual(["ask-oa", "ask-ob"]));
    await user.click(shortRow("ask-oa"));
    const view = await screen.findByTestId("inbox-reading-view");
    await user.click(within(view).getByRole("button", { name: "Assign CORE-3 to me" }));
    await waitFor(() =>
      expect(patchIssue).toHaveBeenCalledWith("CORE-3", { assignee: "alice" }, keyedAttempt)
    );
    getInbox.mockResolvedValue([
      {
        ...(rows[0] as InboxRow),
        issue: { assignee: "alice", key: "CORE-3", title: "Nobody's issue" },
        waiting_on_person: "alice",
      },
      rows[1] as InboxRow,
    ]);
    await act(async () => {
      save.resolve(narrowIssueOf(rows[0] as InboxRow, "alice"));
      await save.promise;
    });

    await waitFor(() => expect(address()).toBe("/?item=ask-ob&assignee=unassigned"));
    expect(screen.getByTestId("inbox-reading-view").getAttribute("data-inbox-reading-row")).toBe(
      "ask-ob"
    );
    expect(screen.queryByText("This item left your Inbox.")).toBeNull();
  } finally {
    unmount();
    patchIssue.mockRestore();
    getAsk.mockRestore();
    getInbox.mockRestore();
    getIssue.mockRestore();
  }
});

test("below the split width an open row that only leaves the list's filter goes back to the list without saying it left the Inbox", async () => {
  const user = userEvent.setup();
  const rows = [
    inboxIssue("ask-a", "CORE-1", "Which approach?", { priority: 1 }),
    inboxIssue("ask-b", "CORE-2", "Which format?", { priority: 1 }),
  ];
  let served: InboxRow[] = rows;
  const getInbox = spyOn(api, "getInbox").mockImplementation(async () => served);
  const getAsk = mockAskReads(rows);
  const getIssue = mockIssueReads();
  const { queryClient, unmount } = renderInbox("/?priority=P1");

  try {
    await waitFor(() => expect(rowIds()).toEqual(["ask-a", "ask-b"]));
    await user.click(shortRow("ask-a"));
    await screen.findByTestId("inbox-reading-view");
    await user.unhover(shortRow("ask-a"));

    served = [{ ...(rows[0] as InboxRow), priority: 2 }, rows[1] as InboxRow];
    await act(async () => {
      await queryClient.refetchQueries({ queryKey: ["inbox"] });
    });
    await waitFor(() => expect(screen.queryByTestId("inbox-reading-view")).not.toBeInTheDocument());
    expect(address()).toBe("/?priority=P1");
    expect(screen.queryByText("This item left your Inbox.")).toBeNull();
  } finally {
    unmount();
    getAsk.mockRestore();
    getInbox.mockRestore();
    getIssue.mockRestore();
  }
});

test("a search typed beside the column keeps the column's own pick, so narrowing shows the list and leaves the focus in the search box", async () => {
  const user = userEvent.setup();
  const width = movableReadingPaneWidth(1440);
  const rows = [
    inboxIssue("ask-a", "CORE-1", "Which approach?"),
    inboxIssue("ask-b", "CORE-2", "Which format?"),
  ];
  const getInbox = spyOn(api, "getInbox").mockResolvedValue(rows);
  const getAsk = mockAskReads(rows);
  const getIssue = mockIssueReads();
  const { unmount } = renderInbox();

  try {
    await screen.findByTestId("inbox-pane");
    await waitFor(() => expect(address()).toBe("/?item=ask-a"));
    const search = screen.getByRole("searchbox", { name: "Search asks" });
    await user.type(search, "approach");
    await waitFor(() => expect(address()).toBe("/?item=ask-a&q=approach"));

    act(() => width.setWidth(PHONE_LAYOUT_WIDTH));
    await waitFor(() => expect(address()).toBe("/?q=approach"));
    expect(screen.queryByTestId("inbox-reading-view")).not.toBeInTheDocument();
    expect(screen.getByTestId("inbox-list").closest("[hidden]")).toBeNull();
    const box = screen.getByRole("searchbox", { name: "Search asks" });
    expect(box).toHaveFocus();
    expect(box).toHaveValue("approach");
  } finally {
    unmount();
    width.restore();
    getAsk.mockRestore();
    getInbox.mockRestore();
    getIssue.mockRestore();
  }
});

test("a search typed over a row opened below the split width keeps its way back: the strip's Back goes back through the open's entry", async () => {
  const user = userEvent.setup();
  const width = movableReadingPaneWidth(PHONE_LAYOUT_WIDTH);
  const rows = [
    inboxIssue("ask-a", "CORE-1", "Which approach?"),
    inboxIssue("ask-b", "CORE-2", "Which format?"),
  ];
  const getInbox = spyOn(api, "getInbox").mockResolvedValue(rows);
  const getAsk = mockAskReads(rows);
  const getIssue = mockIssueReads();
  const { unmount } = renderInbox(["/agents", "/"]);

  try {
    await waitFor(() => expect(rowIds()).toEqual(["ask-a", "ask-b"]));
    await user.click(shortRow("ask-a"));
    await screen.findByTestId("inbox-reading-view");
    act(() => width.setWidth(1440));
    await screen.findByTestId("inbox-pane");
    await user.type(screen.getByRole("searchbox", { name: "Search asks" }), "approach");
    await waitFor(() => expect(address()).toBe("/?item=ask-a&q=approach"));
    act(() => width.setWidth(PHONE_LAYOUT_WIDTH));
    const view = await screen.findByTestId("inbox-reading-view");
    expect(within(view).getByTestId("inbox-pane-scroller")).toHaveFocus();
    expect(address()).toBe("/?item=ask-a&q=approach");

    await user.click(within(view).getByRole("button", { name: "Back to the Inbox list" }));
    await waitFor(() => expect(address()).toBe("/"));
    await user.click(screen.getByRole("button", { name: "History back" }));
    expect(address()).toBe("/agents");
  } finally {
    unmount();
    width.restore();
    getAsk.mockRestore();
    getInbox.mockRestore();
    getIssue.mockRestore();
  }
});

test("below the split width Escape on the view head's Snooze goes back to the list, at the row", async () => {
  const user = userEvent.setup();
  const rows = [
    inboxIssue("ask-a", "CORE-1", "Which approach?"),
    inboxIssue("ask-b", "CORE-2", "Which format?"),
  ];
  const getInbox = spyOn(api, "getInbox").mockResolvedValue(rows);
  const getAsk = mockAskReads(rows);
  const getIssue = mockIssueReads();
  const { unmount } = renderInbox();

  try {
    await waitFor(() => expect(rowIds()).toEqual(["ask-a", "ask-b"]));
    shortRow("ask-b").focus();
    await user.keyboard("h");
    await screen.findByTestId("inbox-reading-view");
    await waitFor(() => expect(document.activeElement?.matches("[data-inbox-snooze]")).toBe(true));

    await user.keyboard("{Escape}");
    await waitFor(() => expect(screen.queryByTestId("inbox-reading-view")).not.toBeInTheDocument());
    expect(address()).toBe("/");
    expect(shortRow("ask-b")).toHaveFocus();
  } finally {
    unmount();
    getAsk.mockRestore();
    getInbox.mockRestore();
    getIssue.mockRestore();
  }
});

test("beside the list h on the card head's issue link or its closed More puts the focus on the head's Snooze, and an open More keeps its keys and its Escape", async () => {
  const width = setInboxViewport({ width: 1440 });
  const user = userEvent.setup();
  const rows = [inboxIssue("ask-a", "CORE-1", "Which approach?")];
  const getInbox = spyOn(api, "getInbox").mockResolvedValue(rows);
  const getAsk = mockAskReads(rows);
  const getIssue = mockIssueReads();
  const { unmount } = renderInbox("/?item=ask-a");
  const onSnooze = () => document.activeElement?.matches("[data-inbox-snooze]") === true;

  try {
    const pane = await screen.findByTestId("inbox-pane");
    const head = await waitFor(() => {
      const found = pane.querySelector<HTMLElement>("[data-ask-card] [data-ask-card-head]");
      if (found?.querySelector("[data-inbox-snooze]") == null) throw new Error("no Snooze yet");
      return found;
    });
    const link = head.querySelector<HTMLElement>("a[data-issue-unit]") as HTMLElement;
    const more = head.querySelector<HTMLElement>("[data-ask-more]") as HTMLElement;
    const snoozeFrom = async (from: HTMLElement) => {
      act(() => from.focus());
      expect(from).toHaveFocus();
      await user.keyboard("h");
      const landed = onSnooze();
      if (document.activeElement?.getAttribute("aria-expanded") === "true") {
        await user.keyboard("{Escape}");
      }
      return landed;
    };
    expect({ link: await snoozeFrom(link), more: await snoozeFrom(more) }).toEqual({
      link: true,
      more: true,
    });

    await user.click(more);
    const page = within(head).getByRole("menuitem", { name: "Open page" });
    act(() => page.focus());
    await user.keyboard("h");
    expect(page).toHaveFocus();
    expect(more).toHaveAttribute("aria-expanded", "true");
    await user.keyboard("{Escape}");
    expect(more).toHaveAttribute("aria-expanded", "false");
    expect(more).toHaveFocus();
  } finally {
    unmount();
    width();
    getAsk.mockRestore();
    getInbox.mockRestore();
    getIssue.mockRestore();
  }
});

test.each([
  ["Snooze", "[data-inbox-snooze]"],
  ["Priority", PRIORITY_TRIGGER_SELECTOR],
  ["More", "[data-ask-more]"],
])(
  "below the split width one Escape on the closed %s of the card's head goes back to the list, and an open one takes its own Escape first",
  async (_control, selector) => {
    const user = userEvent.setup();
    const rows = [
      inboxIssue("ask-a", "CORE-1", "Which approach?"),
      inboxIssue("ask-b", "CORE-2", "Which format?"),
    ];
    const getInbox = spyOn(api, "getInbox").mockResolvedValue(rows);
    const getAsk = mockAskReads(rows);
    const getIssue = mockIssueReads();
    const { unmount } = renderInbox();

    try {
      await waitFor(() => expect(rowIds()).toEqual(["ask-a", "ask-b"]));
      await user.click(shortRow("ask-b"));
      const view = await screen.findByTestId("inbox-reading-view");
      const control = () => {
        const found = view.querySelector<HTMLElement>(
          `[data-ask-card] [data-ask-card-head] ${selector}`
        );
        if (found === null) throw new Error(`no ${selector} in the card's head`);
        return found;
      };
      await user.click(await waitFor(control));
      await waitFor(() => expect(control()).toHaveAttribute("aria-expanded", "true"));
      await user.keyboard("{Escape}");
      await waitFor(() => expect(control()).toHaveAttribute("aria-expanded", "false"));
      expect(screen.getByTestId("inbox-reading-view")).toBe(view);
      expect(control()).toHaveFocus();

      await user.keyboard("{Escape}");
      await waitFor(() =>
        expect(screen.queryByTestId("inbox-reading-view")).not.toBeInTheDocument()
      );
      expect(shortRow("ask-b")).toHaveFocus();
    } finally {
      unmount();
      getAsk.mockRestore();
      getInbox.mockRestore();
      getIssue.mockRestore();
    }
  }
);

test("below the split width an open row that leaves on its own brings the list back at its place and says so, with the focus on the body and nothing scrolled", async () => {
  const user = userEvent.setup();
  const rows = [
    inboxIssue("ask-a", "CORE-1", "Which approach?"),
    inboxIssue("ask-b", "CORE-2", "Which format?"),
  ];
  let served: InboxRow[] = rows;
  const getInbox = spyOn(api, "getInbox").mockImplementation(async () => served);
  const getAsk = mockAskReads(rows);
  const getIssue = mockIssueReads();
  const scrolls: WatchedScroll[] = [];
  const stopWatching = watchScrolls((scroll) => scrolls.push(scroll));
  const { queryClient, unmount } = renderInbox(["/agents", "/"]);

  try {
    await waitFor(() => expect(rowIds()).toEqual(["ask-a", "ask-b"]));
    await user.click(shortRow("ask-a"));
    await screen.findByTestId("inbox-reading-view");
    await user.unhover(shortRow("ask-a"));
    scrolls.length = 0;

    served = [rows[1] as InboxRow];
    await act(async () => {
      await queryClient.refetchQueries({ queryKey: ["inbox"] });
    });
    await waitFor(() => expect(screen.queryByTestId("inbox-reading-view")).not.toBeInTheDocument());
    expect(address()).toBe("/");
    expect(screen.getByText("This item left your Inbox.").getAttribute("role")).toBe("status");
    await afterFrameAndTasks();
    expect(placeOf(document.activeElement)).toBe("the body");
    expect(scrolls).toEqual([]);
    await user.click(screen.getByRole("button", { name: "History back" }));
    expect(address()).toBe("/agents");
  } finally {
    unmount();
    stopWatching();
    getAsk.mockRestore();
    getInbox.mockRestore();
    getIssue.mockRestore();
  }
});

test.each(["another row stays", "no row stays"] as const)(
  "below the split width a remote withdrawal drops the reading view's stranded caret when %s, with the focus on the body",
  async (remaining) => {
    const user = userEvent.setup();
    const rows = [
      inboxIssue("ask-a", "CORE-1", "Which approach?"),
      inboxIssue("ask-b", "CORE-2", "Which format?"),
    ];
    let served: InboxRow[] = rows;
    const getInbox = spyOn(api, "getInbox").mockImplementation(async () => served);
    const getAsk = mockAskReads(rows);
    const getIssue = mockIssueReads();
    const { queryClient, unmount } = renderInbox();
    const selection = window.getSelection();

    try {
      await waitFor(() => expect(rowIds()).toEqual(["ask-a", "ask-b"]));
      await user.click(shortRow("ask-a"));
      const view = await screen.findByTestId("inbox-reading-view");
      await user.unhover(shortRow("ask-a"));
      const box = view.querySelector<HTMLElement>("[data-ask-answer]");
      const region = view.parentElement;
      if (box === null || region === null) throw new Error("the reading view drew no answer box");
      act(() => box.focus());
      expect(box).toHaveFocus();

      const range = document.createRange();
      range.setStart(region, [...region.childNodes].indexOf(view));
      range.collapse(true);
      act(() => {
        selection?.removeAllRanges();
        selection?.addRange(range);
      });
      expect(selection?.rangeCount, "SETUP: the view leaves a selection range to drop").toBe(1);
      expect(selection?.isCollapsed, "SETUP: the stranded range is a caret, not a highlight").toBe(
        true
      );

      served = remaining === "another row stays" ? [rows[1] as InboxRow] : [];
      await act(async () => {
        await queryClient.refetchQueries({ queryKey: ["inbox"] });
      });
      await waitFor(() =>
        expect(screen.queryByTestId("inbox-reading-view")).not.toBeInTheDocument()
      );
      await afterFrameAndTasks();
      expect(document.activeElement).toBe(document.body);
      expect(selection?.rangeCount, "the withdrawn reading view leaves no stranded caret").toBe(0);
    } finally {
      unmount();
      selection?.removeAllRanges();
      getAsk.mockRestore();
      getInbox.mockRestore();
      getIssue.mockRestore();
    }
  }
);

test("below the split width a remote withdrawal keeps the reader's highlight in the list", async () => {
  const user = userEvent.setup();
  const rows = [
    inboxIssue("ask-a", "CORE-1", "Which approach?"),
    inboxIssue("ask-b", "CORE-2", "Which format?"),
  ];
  let served: InboxRow[] = rows;
  const getInbox = spyOn(api, "getInbox").mockImplementation(async () => served);
  const getAsk = mockAskReads(rows);
  const getIssue = mockIssueReads();
  const { queryClient, unmount } = renderInbox();
  const selection = window.getSelection();

  try {
    await waitFor(() => expect(rowIds()).toEqual(["ask-a", "ask-b"]));
    await user.click(shortRow("ask-a"));
    const view = await screen.findByTestId("inbox-reading-view");
    await user.unhover(shortRow("ask-a"));
    const box = view.querySelector<HTMLElement>("[data-ask-answer]");
    if (box === null) throw new Error("the reading view drew no answer box");
    act(() => box.focus());
    act(() => selectWords(document.body, '[data-inbox-row="ask-b"]'));
    expect(selection?.isCollapsed, "SETUP: the reader highlighted words in the list").toBe(false);
    const range = selection?.getRangeAt(0);
    const words = selection?.toString();
    expect(words).toContain("Which format?");

    served = [rows[1] as InboxRow];
    await act(async () => {
      await queryClient.refetchQueries({ queryKey: ["inbox"] });
    });
    await waitFor(() => expect(screen.queryByTestId("inbox-reading-view")).not.toBeInTheDocument());
    await afterFrameAndTasks();
    expect(document.activeElement).toBe(document.body);
    expect(selection?.rangeCount, "the withdrawal keeps the reader's highlighted range").toBe(1);
    expect(selection?.getRangeAt(0)).toBe(range);
    expect(selection?.toString()).toBe(words);
  } finally {
    unmount();
    selection?.removeAllRanges();
    getAsk.mockRestore();
    getInbox.mockRestore();
    getIssue.mockRestore();
  }
});

test.each(["a focused control", "an editable host"] as const)(
  "below the split width a remote withdrawal keeps a caret belonging to %s",
  async (place) => {
    const user = userEvent.setup();
    const rows = [
      inboxIssue("ask-a", "CORE-1", "Which approach?"),
      inboxIssue("ask-b", "CORE-2", "Which format?"),
    ];
    let served: InboxRow[] = rows;
    const getInbox = spyOn(api, "getInbox").mockImplementation(async () => served);
    const getAsk = mockAskReads(rows);
    const getIssue = mockIssueReads();
    const { queryClient, unmount } = renderInbox();
    const selection = window.getSelection();
    const editor = document.createElement("div");
    editor.contentEditable = "true";
    editor.textContent = "The reader's draft";
    document.body.append(editor);

    try {
      await waitFor(() => expect(rowIds()).toEqual(["ask-a", "ask-b"]));
      await user.click(shortRow("ask-a"));
      const view = await screen.findByTestId("inbox-reading-view");
      await user.unhover(shortRow("ask-a"));
      const focused = screen.getByRole("button", { name: "History back" });
      const box = view.querySelector<HTMLElement>("[data-ask-answer]");
      if (box === null) throw new Error("the reading view drew no answer box");
      act(() => (place === "a focused control" ? focused : box).focus());
      const range = document.createRange();
      range.selectNodeContents(place === "an editable host" ? editor : shortRow("ask-b"));
      range.collapse(true);
      act(() => {
        selection?.removeAllRanges();
        selection?.addRange(range);
      });
      expect(selection?.rangeCount).toBe(1);
      expect(selection?.isCollapsed).toBe(true);
      const caret = selection?.getRangeAt(0);

      served = [rows[1] as InboxRow];
      await act(async () => {
        await queryClient.refetchQueries({ queryKey: ["inbox"] });
      });
      await waitFor(() =>
        expect(screen.queryByTestId("inbox-reading-view")).not.toBeInTheDocument()
      );
      await afterFrameAndTasks();
      expect(document.activeElement).toBe(place === "a focused control" ? focused : document.body);
      expect(selection?.rangeCount, `the withdrawal keeps the caret in ${place}`).toBe(1);
      expect(selection?.getRangeAt(0)).toBe(caret);
    } finally {
      unmount();
      editor.remove();
      selection?.removeAllRanges();
      getAsk.mockRestore();
      getInbox.mockRestore();
      getIssue.mockRestore();
    }
  }
);

test.each(["Back", "Escape"] as const)(
  "below the split width the reader's own %s keeps the caret and returns the focus to the row",
  async (leave) => {
    const user = userEvent.setup();
    const rows = [
      inboxIssue("ask-a", "CORE-1", "Which approach?"),
      inboxIssue("ask-b", "CORE-2", "Which format?"),
    ];
    const getInbox = spyOn(api, "getInbox").mockResolvedValue(rows);
    const getAsk = mockAskReads(rows);
    const getIssue = mockIssueReads();
    const { unmount } = renderInbox();
    const selection = window.getSelection();

    try {
      await waitFor(() => expect(rowIds()).toEqual(["ask-a", "ask-b"]));
      await user.click(shortRow("ask-a"));
      await screen.findByTestId("inbox-reading-view");
      const range = document.createRange();
      range.selectNodeContents(shortRow("ask-b"));
      range.collapse(true);
      act(() => {
        selection?.removeAllRanges();
        selection?.addRange(range);
      });
      const caret = selection?.getRangeAt(0);
      expect(selection?.rangeCount, "SETUP: the reader leaves with a caret in the list").toBe(1);
      if (leave === "Back") {
        act(() => screen.getByRole("button", { name: "History back" }).click());
      } else {
        await user.keyboard("{Escape}");
      }
      await waitFor(() =>
        expect(screen.queryByTestId("inbox-reading-view")).not.toBeInTheDocument()
      );
      expect(address()).toBe("/");
      expect(shortRow("ask-a")).toHaveFocus();
      expect(selection?.rangeCount, "the reader's own leave keeps its selection behavior").toBe(1);
      expect(selection?.getRangeAt(0)).toBe(caret);
    } finally {
      unmount();
      selection?.removeAllRanges();
      getAsk.mockRestore();
      getInbox.mockRestore();
      getIssue.mockRestore();
    }
  }
);

test("below the split width an open row the reader's own Assign to me left in the list, withdrawn later, brings the list back and says it left", async () => {
  const user = userEvent.setup();
  const rows = [
    orphanAsk("ask-oa", "CORE-3", "First orphan?"),
    orphanAsk("ask-ob", "CORE-4", "Second orphan?"),
  ];
  let served: InboxRow[] = rows;
  const getInbox = spyOn(api, "getInbox").mockImplementation(async () => served);
  const getAsk = mockAskReads(rows);
  const getIssue = mockIssueReads();
  const save = Promise.withResolvers<Issue>();
  const patchIssue = answerIssuePatches().mockImplementation(() => save.promise);
  const { queryClient, unmount } = renderInbox("/?assignee=everyone");

  try {
    await waitFor(() => expect(rowIds()).toEqual(["ask-oa", "ask-ob"]));
    await user.click(shortRow("ask-oa"));
    const view = await screen.findByTestId("inbox-reading-view");
    await user.unhover(shortRow("ask-oa"));
    await user.click(within(view).getByRole("button", { name: "Assign CORE-3 to me" }));
    await waitFor(() =>
      expect(patchIssue).toHaveBeenCalledWith("CORE-3", { assignee: "alice" }, keyedAttempt)
    );
    served = [
      {
        ...(rows[0] as InboxRow),
        issue: { assignee: "alice", key: "CORE-3", title: "Nobody's issue" },
        waiting_on_person: "alice",
      },
      rows[1] as InboxRow,
    ];
    const readsBeforeLanding = getInbox.mock.calls.length;
    await act(async () => {
      save.resolve(narrowIssueOf(rows[0] as InboxRow, "alice"));
      await save.promise;
    });
    await waitFor(() => expect(getInbox.mock.calls.length).toBeGreaterThan(readsBeforeLanding));
    const landingRead = getInbox.mock.results[readsBeforeLanding]?.value as
      | Promise<InboxRow[]>
      | undefined;
    await act(async () => {
      await landingRead;
    });
    const drawnAfterLanding = await landingRead;
    expect(drawnAfterLanding?.find((row) => row.id === "ask-oa")?.waiting_on_person).toBe("alice");
    await afterFrameAndTasks();
    await waitFor(() =>
      expect(within(view).queryByRole("button", { name: /Assign CORE-3 to me/ })).toBeNull()
    );
    expect(address()).toBe("/?item=ask-oa&assignee=everyone");

    served = [rows[1] as InboxRow];
    await act(async () => {
      await queryClient.refetchQueries({ queryKey: ["inbox"] });
    });
    await waitFor(() => expect(screen.queryByTestId("inbox-reading-view")).not.toBeInTheDocument());
    expect(address()).toBe("/?assignee=everyone");
    expect(screen.getByText("This item left your Inbox.")).toBeTruthy();
  } finally {
    unmount();
    patchIssue.mockRestore();
    getAsk.mockRestore();
    getInbox.mockRestore();
    getIssue.mockRestore();
  }
});

test("below the split width an open row the list read after the reader's own Assign to me no longer holds moves the view to the next row and says nothing left", async () => {
  const user = userEvent.setup();
  const rows = [
    orphanAsk("ask-oa", "CORE-3", "First orphan?"),
    orphanAsk("ask-ob", "CORE-4", "Second orphan?"),
  ];
  let served: InboxRow[] = rows;
  const getInbox = spyOn(api, "getInbox").mockImplementation(async () => served);
  const getAsk = mockAskReads(rows);
  const getIssue = mockIssueReads();
  const save = Promise.withResolvers<Issue>();
  const patchIssue = answerIssuePatches().mockImplementation(() => save.promise);
  const { unmount } = renderInbox("/?assignee=everyone");

  try {
    await waitFor(() => expect(rowIds()).toEqual(["ask-oa", "ask-ob"]));
    await user.click(shortRow("ask-oa"));
    const view = await screen.findByTestId("inbox-reading-view");
    await user.unhover(shortRow("ask-oa"));
    await user.click(within(view).getByRole("button", { name: "Assign CORE-3 to me" }));
    await waitFor(() =>
      expect(patchIssue).toHaveBeenCalledWith("CORE-3", { assignee: "alice" }, keyedAttempt)
    );
    served = [rows[1] as InboxRow];
    await act(async () => {
      save.resolve(narrowIssueOf(rows[0] as InboxRow, "alice"));
      await save.promise;
    });

    await waitFor(() => expect(address()).toBe("/?item=ask-ob&assignee=everyone"));
    expect(screen.getByTestId("inbox-reading-view").getAttribute("data-inbox-reading-row")).toBe(
      "ask-ob"
    );
    expect(screen.queryByText("This item left your Inbox.")).toBeNull();
  } finally {
    unmount();
    patchIssue.mockRestore();
    getAsk.mockRestore();
    getInbox.mockRestore();
    getIssue.mockRestore();
  }
});

test("below the split width an open row whose own Assign to me was refused, withdrawn later, moves the view to the next row and says nothing left", async () => {
  const user = userEvent.setup();
  const rows = [
    orphanAsk("ask-oa", "CORE-3", "First orphan?"),
    orphanAsk("ask-ob", "CORE-4", "Second orphan?"),
  ];
  let served: InboxRow[] = rows;
  const getInbox = spyOn(api, "getInbox").mockImplementation(async () => served);
  const getAsk = mockAskReads(rows);
  const getIssue = mockIssueReads();
  const save = Promise.withResolvers<Issue>();
  const patchIssue = answerIssuePatches().mockImplementation(() => save.promise);
  const { queryClient, unmount } = renderInbox("/?assignee=everyone");

  try {
    await waitFor(() => expect(rowIds()).toEqual(["ask-oa", "ask-ob"]));
    await user.click(shortRow("ask-oa"));
    const view = await screen.findByTestId("inbox-reading-view");
    await user.unhover(shortRow("ask-oa"));
    await user.click(within(view).getByRole("button", { name: "Assign CORE-3 to me" }));
    await waitFor(() =>
      expect(patchIssue).toHaveBeenCalledWith("CORE-3", { assignee: "alice" }, keyedAttempt)
    );
    await act(async () => {
      save.reject(
        new ApiError(409, { code: "ISSUE_CLOSED", error: "CORE-3 is closed; reopen it first" })
      );
      await save.promise.catch(() => undefined);
    });
    expect(await within(view).findByRole("alert")).toHaveTextContent(
      "CORE-3 is closed; reopen it first"
    );
    expect(address()).toBe("/?item=ask-oa&assignee=everyone");

    served = [rows[1] as InboxRow];
    await act(async () => {
      await queryClient.refetchQueries({ queryKey: ["inbox"] });
    });
    await waitFor(() => expect(address()).toBe("/?item=ask-ob&assignee=everyone"));
    expect(screen.getByTestId("inbox-reading-view").getAttribute("data-inbox-reading-row")).toBe(
      "ask-ob"
    );
    expect(screen.queryByText("This item left your Inbox.")).toBeNull();
  } finally {
    unmount();
    patchIssue.mockRestore();
    getAsk.mockRestore();
    getInbox.mockRestore();
    getIssue.mockRestore();
  }
});

test("below the split width the line saying the open row left is a live region that is always there, and the reader's next key or a wider window ends it", async () => {
  const user = userEvent.setup();
  const width = movableReadingPaneWidth(PHONE_LAYOUT_WIDTH);
  const rows = [
    inboxIssue("ask-a", "CORE-1", "Which approach?"),
    inboxIssue("ask-b", "CORE-2", "Which format?"),
    inboxIssue("ask-c", "CORE-3", "Which owner?"),
  ];
  let served: InboxRow[] = rows;
  const getInbox = spyOn(api, "getInbox").mockImplementation(async () => served);
  const getAsk = mockAskReads(rows);
  const getIssue = mockIssueReads();
  const { queryClient, unmount } = renderInbox();
  const line = () => document.querySelector("[data-inbox-row-left]");
  const withdraw = async (id: string) => {
    await user.click(shortRow(id));
    await screen.findByTestId("inbox-reading-view");
    await user.unhover(shortRow(id));
    served = served.filter((row) => row.id !== id);
    await act(async () => {
      await queryClient.refetchQueries({ queryKey: ["inbox"] });
    });
    await waitFor(() => expect(line()?.textContent).toBe("This item left your Inbox."));
  };

  try {
    await waitFor(() => expect(rowIds()).toEqual(["ask-a", "ask-b", "ask-c"]));
    expect(line()?.getAttribute("role")).toBe("status");
    expect(line()?.textContent).toBe("");

    await withdraw("ask-a");
    await user.keyboard("j");
    expect(line()?.textContent).toBe("");
    expect(line()?.getAttribute("role")).toBe("status");

    await withdraw("ask-b");
    act(() => width.setWidth(1440));
    await screen.findByTestId("inbox-pane");
    await waitFor(() => expect(line()?.textContent).toBe(""));
  } finally {
    unmount();
    width.restore();
    getAsk.mockRestore();
    getInbox.mockRestore();
    getIssue.mockRestore();
  }
});

test("below the split width `h` on a snoozed row opens nothing, and leaves no Snooze for a later row to take the focus to", async () => {
  const user = userEvent.setup();
  const open = inboxIssue("ask-a", "CORE-1", "Which approach?");
  const later = inboxIssue("ask-later", "CORE-2", "Which format?", { snoozed_until: soon() });
  const rows = [open, later];
  const getInbox = spyOn(api, "getInbox").mockResolvedValue(rows);
  const getAsk = mockAskReads(rows);
  const getIssue = mockIssueReads();
  const { unmount } = renderInbox();

  try {
    await waitFor(() => expect(rowIds()).toContain("ask-a"));
    await user.click(screen.getByRole("button", { name: /^Snoozed \(1\)/ }));
    await waitFor(() => expect(rowIds()).toEqual(["ask-a", "ask-later"]));
    shortRow("ask-later").focus();
    await user.keyboard("h");
    expect(screen.queryByTestId("inbox-reading-view")).not.toBeInTheDocument();
    expect(address()).toBe("/");

    await user.keyboard("k");
    await user.keyboard("{Enter}");
    const opened = await screen.findByTestId("inbox-reading-view");
    await waitFor(() => expect(opened.querySelector("[data-ask-answer]")).toHaveFocus());
    expect(document.activeElement?.matches("[data-inbox-snooze]")).toBe(false);
  } finally {
    unmount();
    getAsk.mockRestore();
    getInbox.mockRestore();
    getIssue.mockRestore();
  }
});

test("beside the column, Back over a row opened below the split width goes back past it", async () => {
  const user = userEvent.setup();
  const width = movableReadingPaneWidth(PHONE_LAYOUT_WIDTH);
  const rows = [
    inboxIssue("ask-a", "CORE-1", "Which approach?"),
    inboxIssue("ask-b", "CORE-2", "Which format?"),
  ];
  const getInbox = spyOn(api, "getInbox").mockResolvedValue(rows);
  const getAsk = mockAskReads(rows);
  const getIssue = mockIssueReads();
  const { unmount } = renderInbox(["/agents", "/"]);

  try {
    await waitFor(() => expect(rowIds()).toEqual(["ask-a", "ask-b"]));
    await user.click(shortRow("ask-b"));
    await screen.findByTestId("inbox-reading-view");
    expect(address()).toBe("/?item=ask-b");
    act(() => width.setWidth(1440));
    await screen.findByTestId("inbox-pane");

    await user.click(screen.getByRole("button", { name: "History back" }));
    await waitFor(() => expect(address()).toBe("/?item=ask-a"));
    act(() => width.setWidth(PHONE_LAYOUT_WIDTH));
    await waitFor(() => expect(address()).toBe("/"));
    expect(screen.queryByTestId("inbox-reading-view")).not.toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: "History back" }));
    expect(address()).toBe("/agents");
  } finally {
    unmount();
    width.restore();
    getAsk.mockRestore();
    getInbox.mockRestore();
    getIssue.mockRestore();
  }
});

test("below the split width a return onto a thread row whose read lands after the asks' opens that row, with its way back", async () => {
  const user = userEvent.setup();
  const rows = [inboxIssue("ask-a", "CORE-1", "Which approach?")];
  const getInbox = spyOn(api, "getInbox").mockResolvedValue(rows);
  const getAsk = mockAskReads(rows);
  const getIssue = mockIssueReads();
  const getComment = mockCommentThreadReads([]);
  const threads = holdThreadsRead();
  const { unmount } = renderInbox(
    ["/agents", "/", { pathname: "/", search: "?item=reply:c1", state: { inboxOverList: true } }],
    { asksReadBefore: rows }
  );

  try {
    await waitFor(() => expect(rowIds()).toEqual(["ask-a"]));
    expect(address()).toBe("/?item=reply:c1");

    await threads.land([replyRow("c1")]);
    const view = await screen.findByTestId("inbox-reading-view");
    expect(view.getAttribute("data-inbox-reading-row")).toBe("reply:c1");
    expect(address()).toBe("/?item=reply:c1");

    await user.click(within(view).getByRole("button", { name: "Back to the Inbox list" }));
    await waitFor(() => expect(address()).toBe("/"));
    await user.click(screen.getByRole("button", { name: "History back" }));
    expect(address()).toBe("/agents");
  } finally {
    unmount();
    threads.restore();
    getComment.mockRestore();
    getAsk.mockRestore();
    getInbox.mockRestore();
    getIssue.mockRestore();
  }
});

test("below the split width clearing the agent filter beside the column keeps a row's way back to one step", async () => {
  const user = userEvent.setup();
  const width = movableReadingPaneWidth(PHONE_LAYOUT_WIDTH);
  const rows = [
    inboxIssue("ask-a", "CORE-1", "Which approach?"),
    inboxIssue("ask-b", "CORE-2", "Which format?"),
  ];
  const getInbox = spyOn(api, "getInbox").mockResolvedValue(rows);
  const getAsk = mockAskReads(rows);
  const getIssue = mockIssueReads();
  const { unmount } = renderInbox(["/agents", "/?agent=session-1"]);
  const params = () => new URLSearchParams(address().split("?")[1] ?? "");

  try {
    await waitFor(() => expect(rowIds()).toEqual(["ask-a", "ask-b"]));
    await user.click(shortRow("ask-a"));
    await screen.findByTestId("inbox-reading-view");

    act(() => width.setWidth(1440));
    await screen.findByTestId("inbox-pane");
    await user.click(screen.getByRole("button", { name: /^Filter · \d+$/ }));
    await user.click(
      within(screen.getByRole("dialog", { name: "Filter" })).getByRole("button", {
        name: /^Remove Asks from .+ filter$/,
      })
    );
    await waitFor(() => expect(params().get("agent")).toBeNull());
    expect(params().get("item")).toBe("ask-a");

    act(() => width.setWidth(PHONE_LAYOUT_WIDTH));
    const view = await screen.findByTestId("inbox-reading-view");
    await user.click(within(view).getByRole("button", { name: "Back to the Inbox list" }));
    await waitFor(() => expect(screen.queryByTestId("inbox-reading-view")).not.toBeInTheDocument());
    expect(params().get("item")).toBeNull();
    await user.click(screen.getByRole("button", { name: "History back" }));
    await waitFor(() => expect(params().get("agent")).toBe("session-1"));
    expect(params().get("item")).toBe("ask-a");
    const reopened = await screen.findByTestId("inbox-reading-view");
    await user.click(within(reopened).getByRole("button", { name: "Back to the Inbox list" }));
    await waitFor(() => expect(address()).toBe("/?agent=session-1"));
    await user.click(screen.getByRole("button", { name: "History back" }));
    expect(address()).toBe("/agents");
  } finally {
    unmount();
    width.restore();
    getAsk.mockRestore();
    getInbox.mockRestore();
    getIssue.mockRestore();
  }
});

function blurOnRemoval(): () => void {
  const remove = Node.prototype.removeChild;
  const removal = spyOn(Node.prototype, "removeChild").mockImplementation(function <T extends Node>(
    this: Node,
    child: T
  ): T {
    const focused = document.activeElement;
    if (focused instanceof HTMLElement && child.contains(focused)) focused.blur();
    return remove.call(this, child) as T;
  });
  return () => removal.mockRestore();
}

function metaKeyDown(target: Element, key: string, code: string): void {
  act(() => {
    target.dispatchEvent(
      new KeyboardEvent("keydown", { bubbles: true, code: "MetaLeft", key: "Meta", metaKey: true })
    );
    target.dispatchEvent(new KeyboardEvent("keydown", { bubbles: true, code, key, metaKey: true }));
  });
}

async function pressFor100ms(
  target: Element,
  focus: HTMLElement | null,
  end: "pointercancel" | "pointerup"
): Promise<void> {
  act(() => {
    target.dispatchEvent(new PointerEvent("pointerdown", { bubbles: true }));
    const focused = document.activeElement;
    if (focus !== null) focus.focus();
    else if (focused instanceof HTMLElement) focused.blur();
  });
  await act(() => Bun.sleep(100));
  act(() => {
    target.dispatchEvent(new PointerEvent(end, { bubbles: true }));
    if (end === "pointerup" && target instanceof HTMLElement) target.click();
  });
}

function afterTask(): Promise<void> {
  const { promise, resolve } = Promise.withResolvers<void>();
  setTimeout(resolve, 0);
  return promise;
}

interface HeldOpenRow {
  readonly letGo: () => Promise<void>;
  readonly mark: HTMLElement;
  readonly next: string;
}

interface OwedOpenRow extends HeldOpenRow {
  readonly focused: readonly FocusMove[];
  readonly scrolled: () => readonly string[];
}

type ViewReader = (user: UserEvent, held: HeldOpenRow) => Promise<void>;

describe("the selection bar's hand-off over the Inbox reading view at 390 px, by each rule and each kind of the reader's act", () => {
  const restores: (() => unknown)[] = [];
  afterEach(async () => {
    for (const restore of restores.splice(0).reverse()) await restore();
    disarm();
  });

  async function owedOpenRow(user: UserEvent): Promise<OwedOpenRow> {
    restores.push(movableReadingPaneWidth(390).restore);
    restores.push(serveThreads().restore);
    const moves = watchMoves();
    restores.push(moves.restore);
    const { queryClient, unmount } = renderInbox("/?group=none");
    restores.push(unmount);
    const mark = await markOpenThread(user);
    const apply = Promise.withResolvers<void>();
    const cancel = spyOn(queryClient, "cancelQueries").mockReturnValue(apply.promise);
    restores.push(() => cancel.mockRestore());
    const scrolledBefore = moves.scrolled.length;
    await user.click(
      (await selectionActions(user, "Dismiss selected threads")).getByRole("button", {
        name: "Dismiss selected threads",
      })
    );
    expect(screen.queryByRole("toolbar", { name: "Selected rows" })).toBeNull();
    await waitFor(() => expect(placeOf(document.activeElement)).toBe(placeOf(mark)));
    let released = false;
    const letGo = async () => {
      if (released) return;
      released = true;
      cancel.mockRestore();
      await act(async () => {
        apply.resolve();
        await apply.promise;
      });
      await waitFor(() => expect(viewRow()).toBe("reply:c3"));
    };
    const scrolled = () => moves.scrolled.slice(scrolledBefore).map(placeOf);
    return { focused: moves.focused, letGo, mark, next: "reply:c3", scrolled };
  }

  async function snoozedOpenRow(user: UserEvent): Promise<HeldOpenRow> {
    restores.push(movableReadingPaneWidth(390).restore);
    const snoozes = serveHeldSnoozes(SNOOZED_ROWS);
    restores.push(snoozes.restore);
    const { unmount } = renderInbox();
    restores.push(unmount);
    const mark = await snoozeOpenRow(user);
    let released = false;
    const letGo = async () => {
      if (released) return;
      released = true;
      await snoozes.land();
      await waitFor(() => expect(viewRow()).toBe("ask-c"));
    };
    return { letGo, mark, next: "ask-c" };
  }

  async function landsInView(next: string): Promise<void> {
    await waitFor(() => expect(viewRow()).toBe(next));
    await waitFor(() => expect(placeOf(document.activeElement)).toBe(placeOf(viewMark())));
    await afterFrameAndTasks();
    expect(placeOf(document.activeElement)).toBe(placeOf(viewMark()));
  }

  test("Owed: the bar gone while the open row is drawn parks the focus on the scroller of that row's view, with no scroll", async () => {
    const user = userEvent.setup();
    const held = await owedOpenRow(user);
    const parkedOn = held.focused.at(-1);
    expect(parkedOn && `${placeOf(parkedOn.target)} ${JSON.stringify(parkedOn.options)}`).toBe(
      `${placeOf(held.mark)} {"preventScroll":true}`
    );
    expect(parkedOn?.target === held.mark).toBe(true);
    const from = held.focused.length;
    await afterFrameAndTasks();
    expect(placeOf(document.activeElement)).toBe(placeOf(held.mark));
    expect(held.focused.length).toBe(from);
    expect(held.scrolled()).toEqual([]);
  });

  test("Landed: once the open row has gone, the focus lands on the next row's view's scroller, never in the hidden list", async () => {
    const user = userEvent.setup();
    const held = await owedOpenRow(user);
    const focus = recordFocus();
    restores.push(focus.stop);
    await held.letGo();
    await landsInView(held.next);
    expect(focus.landed.filter((place) => place.startsWith("the list"))).toEqual([]);
    expect(held.scrolled()).toEqual([]);
  });

  test("Handed on: the page's own move of the focus to a control that stays, while the landing is owed, ends it unmade", async () => {
    const user = userEvent.setup();
    const held = await owedOpenRow(user);
    const stays = screen.getByRole("button", { name: "History back" });
    act(() => stays.focus());
    await held.letGo();
    await afterFrameAndTasks();
    expect(stays).toHaveFocus();
  });

  test("the open row is a row: Tab from the view's scroller onto the card head's Dismiss leaves the focus in the open row, and the landing is made in the next row's view", async () => {
    const user = userEvent.setup();
    const held = await owedOpenRow(user);
    const view = screen.getByTestId("inbox-reading-view");
    const dismiss = view.querySelector<HTMLElement>('[data-inbox-dismiss="reply:c2"]');
    expect(dismiss).not.toBeNull();
    expect(document.activeElement).toBe(held.mark);
    const passed: string[] = [];
    while (document.activeElement !== dismiss && passed.length < 8) {
      await user.tab();
      passed.push(placeOf(document.activeElement));
    }
    await act(afterTask);
    expect(document.activeElement, passed.join(" > ")).toBe(dismiss);
    expect(held.mark.contains(dismiss)).toBe(true);
    const focus = recordFocus();
    restores.push(focus.stop);
    await held.letGo();
    await landsInView(held.next);
    expect(focus.landed.filter((place) => place.startsWith("the list"))).toEqual([]);
  });

  test("a press on the view head's Snooze, which the bar's Snooze holds, counts as the bar's: the focus lands on the next row's view's scroller once the write lands", async () => {
    const user = userEvent.setup();
    const held = await snoozedOpenRow(user);
    const snooze = within(screen.getByTestId("inbox-reading-view")).getByLabelText(
      "Snooze CORE-2: Which format?"
    );
    expect(snooze.getAttribute("aria-disabled")).toBe("true");
    await pressFor100ms(snooze, null, "pointerup");
    expect(document.activeElement).toBe(document.body);
    await held.letGo();
    await landsInView(held.next);
  });

  const remembered: readonly (readonly [string, ViewReader])[] = [
    [
      "x on the view's scroller, which unticks the open row",
      async (user, held) => {
        act(() => held.mark.focus());
        await user.keyboard("x");
        expect(markOf("ask-b")).not.toBeChecked();
      },
    ],
    [
      "⌘C on the view's scroller, whose keyup never comes",
      async (_user, held) => {
        act(() => held.mark.focus());
        metaKeyDown(held.mark, "c", "KeyC");
        await act(afterTask);
      },
    ],
    [
      "a press on the view's scroller that the engine cancels",
      async (_user, held) => {
        await pressFor100ms(held.mark, held.mark, "pointercancel");
      },
    ],
    [
      "a wheel over the view's scroller while it holds the focus",
      async (_user, held) => {
        act(() => held.mark.focus());
        act(() => {
          held.mark.dispatchEvent(new WheelEvent("wheel", { bubbles: true }));
        });
        await act(afterTask);
      },
    ],
    [
      "the view's scroller, holding the focus, taken out of the page with the engine's focusout (Chromium, WebKit)",
      async (_user, held) => {
        act(() => held.mark.focus());
        restores.push(blurOnRemoval());
      },
    ],
    [
      "the view's scroller, holding the focus, taken out of the page with no focusout (Firefox)",
      async (_user, held) => {
        act(() => held.mark.focus());
      },
    ],
    [
      "a window blur with the focus on the view's scroller",
      async (_user, held) => {
        act(() => held.mark.focus());
        act(() => {
          window.dispatchEvent(new Event("blur"));
        });
      },
    ],
  ];
  for (const [what, reader] of remembered) {
    test(`Remembered: ${what} while the bar is up is remembered, and the bar's going with the row owes the landing in the next row's view`, async () => {
      const user = userEvent.setup();
      const held = await snoozedOpenRow(user);
      await reader(user, held);
      expect(screen.getByRole("toolbar", { name: "Selected rows" })).toBeInTheDocument();
      await held.letGo();
      expect(screen.queryByRole("toolbar", { name: "Selected rows" })).toBeNull();
      await landsInView(held.next);
    });
  }

  async function snoozedSelectedRow(user: UserEvent): Promise<HeldOpenRow> {
    restores.push(movableReadingPaneWidth(1440).restore);
    const snoozes = serveHeldSnoozes(SNOOZED_ROWS);
    restores.push(snoozes.restore);
    const { unmount } = renderInbox();
    restores.push(unmount);
    await waitFor(() => expect(rowIds()).toEqual(["ask-a", "ask-b", "ask-c"]));
    await user.click(shortRow("ask-b"));
    await waitFor(() => expect(selectedIds()).toEqual(["ask-b"]));
    const mark = within(shortRow("ask-b")).getByRole("checkbox");
    await user.click(mark);
    await screen.findByText("1 selected");
    await pickIn(user, () => screen.getByLabelText("Snooze selected asks"), "Tomorrow");
    await screen.findByText("Snoozing 1…");
    expect(selectedIds()).toEqual(["ask-b"]);
    let released = false;
    const letGo = async () => {
      if (released) return;
      released = true;
      await snoozes.land();
      await waitFor(() => expect(selectedIds()).toEqual(["ask-c"]));
    };
    return { letGo, mark, next: "ask-c" };
  }

  async function landsOnRow(next: string): Promise<void> {
    await waitFor(() => expect(selectedIds()).toEqual([next]));
    await waitFor(() => expect(shortRow(next)).toHaveFocus());
    await afterFrameAndTasks();
    expect(shortRow(next)).toHaveFocus();
    expect(shortRow(next)).toHaveAttribute("aria-current", "true");
  }

  const rememberedOnTheRow: readonly (readonly [string, ViewReader])[] = [
    [
      "Space on the row's own mark in the list beside the column, a key with its own keyup, which unticks it",
      async (user, held) => {
        act(() => held.mark.focus());
        await user.keyboard(" ");
        expect(held.mark).not.toBeChecked();
      },
    ],
    [
      "a press held 100 ms on the row's own mark in the list beside the column, whose click unticks it",
      async (_user, held) => {
        await pressFor100ms(held.mark, held.mark, "pointerup");
        expect(held.mark).not.toBeChecked();
      },
    ],
  ];
  for (const [what, reader] of rememberedOnTheRow) {
    test(`Remembered at 1440 px: ${what} while the bar is up is remembered, and the bar's going with the row owes the landing on the next row itself`, async () => {
      const user = userEvent.setup();
      const held = await snoozedSelectedRow(user);
      await reader(user, held);
      expect(screen.getByRole("toolbar", { name: "Selected rows" })).toBeInTheDocument();
      await held.letGo();
      expect(screen.queryByRole("toolbar", { name: "Selected rows" })).toBeNull();
      await landsOnRow(held.next);
    });
  }
});

const OPENED = {
  "a Reply thread": { item: "reply:c1", owner: "CORE-1" },
  "a document's ask": { item: "ask-d", owner: "CORE · Design notes" },
  "an Agent row": { item: "agent:message-1", owner: "Planner" },
  "an issue's ask": { item: "ask-a", owner: "CORE-1" },
} as const;

function serveOpenedRows(): () => void {
  const asks = [
    inboxIssue("ask-a", "CORE-1", "Which approach?"),
    issueAsk(
      {
        document: { name: "Design notes", project: "CORE", slug: "design-notes" },
        id: "ask-d",
        issue: undefined,
        issue_key: null,
        question: "Does this design need review?",
      },
      "alice"
    ),
  ];
  const spies: { mockRestore: () => void }[] = [
    spyOn(api, "getInbox").mockResolvedValue(asks),
    mockAskReads(asks),
    mockIssueReads(),
    spyOn(api, "listMyReplies").mockResolvedValue({
      as_of: "2026-10-12T00:00:00Z",
      limit: 200,
      offset: 0,
      rows: [replyRow("c1"), plannerAgentRow()],
      total: 2,
    }),
    mockCommentThreadReads([]),
    spyOn(api, "listAgentMessages").mockResolvedValue([]),
    spyOn(api, "listAgents").mockResolvedValue([]),
  ];
  return () => {
    for (const spy of spies) spy.mockRestore();
  };
}

function watchedTarget(): Element | undefined {
  const box = spyOn(Element.prototype, "getBoundingClientRect").mockReturnValue(
    new DOMRect(0, 0, 100, 20)
  );
  try {
    return firstVisibleTarget(document, FIRST_SCREEN_TARGETS.inbox);
  } finally {
    box.mockRestore();
  }
}

interface FirstScreenLoad {
  mark: Mock<typeof rumMark>;
  paint: (element: Element, renderTime: number) => void;
  queryClient: QueryClient;
}

async function onFirstScreenOfLoad<T>(
  key: string,
  route: string,
  ready: (queryClient: QueryClient) => Promise<T>,
  timed: (loaded: T, load: FirstScreenLoad) => Promise<void>,
  { asksReadBefore }: { readonly asksReadBefore?: readonly InboxRow[] } = {}
): Promise<void> {
  const timings: typeof BrowserTimings = await import(`../../lib/browser-timings.ts?${key}`);
  const hold = spyOn(browserTimings, "holdFirstScreenWithoutContent").mockImplementation(
    timings.holdFirstScreenWithoutContent
  );
  const rum = spyOnRum("navigation");
  const elementTiming = elementTimingObserver();
  const originalURL = location.href;
  const { queryClient, unmount } = renderInbox(route, { asksReadBefore, main: true });
  try {
    const loaded = await ready(queryClient);
    await onFakeClock(async () => {
      try {
        elementTiming.observe("/", timings.observeBrowserTimings);
        timings.startBrowserVisit("/", "/", "inbox", undefined);

        await timed(loaded, {
          mark: rum.mark,
          paint: (element, renderTime) => {
            elementTiming.emit([elementPaint(element, renderTime)]);
          },
          queryClient,
        });
      } finally {
        timings.identifyBrowserUser(undefined);
      }
    });
  } finally {
    unmount();
    hold.mockRestore();
    elementTiming.restore();
    history.replaceState(null, "", originalURL);
    rum.mockRestore();
  }
}

async function timesFirstScreenOfLoad(
  key: string,
  route: string,
  drawn: () => Promise<{ painted: Element; target: Element }>,
  options: { readonly asksReadBefore?: readonly InboxRow[] } = {}
): Promise<void> {
  await onFirstScreenOfLoad(
    key,
    route,
    drawn,
    async ({ painted, target }, { mark, paint }) => {
      expect(watchedTarget()).toBe(target);
      await jump(310);
      paint(painted, 300);
      expect(mark.mock.calls).toEqual([
        [TIMING_MARK.firstScreen, { duration_ms: 300, render_source: "element" }],
      ]);
      await jump(PRESS_LIMIT_MS);
      expect(mark).toHaveBeenCalledTimes(1);
    },
    options
  );
}

test.each([
  { pointer: "fine", row: "an issue's ask", width: PHONE_LAYOUT_WIDTH },
  { pointer: "fine", row: "a document's ask", width: PHONE_LAYOUT_WIDTH },
  { pointer: "coarse", row: "a document's ask", width: PHONE_LAYOUT_WIDTH },
  { pointer: "fine", row: "a Reply thread", width: PHONE_LAYOUT_WIDTH },
  { pointer: "fine", row: "an Agent row", width: PHONE_LAYOUT_WIDTH },
  { pointer: "coarse", row: "an issue's ask", width: 390 },
  { pointer: "coarse", row: "a document's ask", width: 390 },
  { pointer: "coarse", row: "a Reply thread", width: 390 },
  { pointer: "coarse", row: "an Agent row", width: 390 },
] as const)(
  "a load at $width px of $row's reading view times its first screen from the paint of the owner the view draws ($pointer pointer)",
  async ({ pointer, row, width }) => {
    const restoreViewport = width === 390 ? phoneViewport() : () => {};
    const restoreReads = serveOpenedRows();
    try {
      await timesFirstScreenOfLoad(
        `reading-view-${width}-${row}-${pointer}`,
        `/?item=${OPENED[row].item}`,
        async () => {
          const view = await screen.findByTestId("inbox-reading-view");
          const text = await waitFor(() => {
            const owner = view.querySelector<HTMLElement>("[data-inbox-reading-title]");
            if (owner === null) throw new Error("the view has drawn no owner");
            return within(owner).getByText(OPENED[row].owner);
          });
          const target = row === "a document's ask" ? text.closest("a") : text;
          const painted = pointer === "coarse" ? text : target;
          if (target === null || painted === null) throw new Error("the owner has no link");
          return { painted, target };
        }
      );
    } finally {
      restoreReads();
      restoreViewport();
    }
  }
);

test.each([
  { threads: "empty", width: 1440 },
  { threads: "empty", width: 390 },
  { threads: "refused", width: 1440 },
] as const)(
  "a load at $width px with only credential content and $threads threads times the heading's native paint",
  async ({ threads, width }) => {
    const restoreViewport =
      width === 390 ? phoneViewport() : movableReadingPaneWidth(width).restore;
    const getInbox = spyOn(api, "getInbox").mockResolvedValue([]);
    const listMyReplies = spyOn(api, "listMyReplies");
    if (threads === "refused") {
      listMyReplies.mockRejectedValue(new ApiError(503, { code: "TEST_REFUSED" }));
    } else {
      listMyReplies.mockResolvedValue({
        as_of: "2026-10-12T00:00:00Z",
        limit: 200,
        offset: 0,
        rows: [],
        total: 0,
      });
    }
    const getCredentialCapabilities = spyOn(api, "getCredentialCapabilities").mockResolvedValue({
      dispatch_sign_in: false,
      machine_code_page: false,
    });
    mocks.getCredentialPending.mockResolvedValue({ pending: [secretRequest()] });
    try {
      await timesFirstScreenOfLoad(
        `credential-requests-${width}-${threads}`,
        "/",
        async () => {
          if (threads === "refused") await screen.findByText("Could not load your replies.");
          await screen.findByRole("heading", { name: "Credential requests" });
          await waitFor(() =>
            expect(screen.queryByRole("status", { name: "Loading your inbox" })).toBeNull()
          );
          const heading = screen.getByRole("heading", { name: "Credential requests" });
          return { painted: heading, target: heading };
        },
        threads === "refused" ? { asksReadBefore: [] } : {}
      );
    } finally {
      getCredentialCapabilities.mockRestore();
      listMyReplies.mockRestore();
      getInbox.mockRestore();
      restoreViewport();
    }
  }
);

test.each([
  { failure: "asks", text: "Could not load your inbox." },
  { failure: "threads", text: "Could not load your replies." },
  { failure: "credentials", text: "Couldn't load credential requests." },
] as const)(
  "a settled failure-only load showing $text ends without a measured mark, a bound or a late mark",
  async ({ failure, text }) => {
    const row = inboxIssue("ask-a", "CORE-1", "Which approach?");
    const getInbox = spyOn(api, "getInbox");
    if (failure === "asks") {
      getInbox.mockRejectedValue(new ApiError(503, { code: "TEST_REFUSED" }));
    } else {
      getInbox.mockResolvedValue([]);
    }
    const heldThreads = failure === "credentials" ? holdThreadsRead() : undefined;
    const listMyReplies =
      failure === "threads"
        ? spyOn(api, "listMyReplies").mockRejectedValue(new ApiError(503, { code: "TEST_REFUSED" }))
        : undefined;
    if (failure === "credentials") {
      mocks.getCredentialPending.mockRejectedValue(
        new ApiError(503, { code: "AGENT_SECRETS_UNAVAILABLE" })
      );
    }
    try {
      await onFirstScreenOfLoad(
        `failure-only-${failure}`,
        "/",
        async () => {
          await screen.findByText(text);
          if (heldThreads !== undefined) {
            await screen.findByRole("status", { name: "Loading your inbox" });
          }
        },
        async (_loaded, { mark, paint, queryClient }) => {
          if (heldThreads !== undefined) {
            await heldThreads.land([]);
            await jump(10);
          }
          expect(screen.getByText(text)).toBeInTheDocument();
          expect(screen.queryByRole("status", { name: "Loading your inbox" })).toBeNull();
          expect(document.querySelector(FIRST_SCREEN_TARGETS.inbox)).toBeNull();
          expect(watchedTarget()).toBeUndefined();
          expect(mark).not.toHaveBeenCalled();
          await jump(PRESS_LIMIT_MS);
          expect(mark).not.toHaveBeenCalled();

          act(() => queryClient.setQueryData(inboxQuery().queryKey, [row]));
          await jump(310);
          const target = shortRow("ask-a").querySelector("time");
          if (target === null) throw new Error("the later row has no age");
          expect(watchedTarget()).toBe(target);
          paint(target, PRESS_LIMIT_MS + 300);
          expect(mark).not.toHaveBeenCalled();
        },
        failure === "asks" ? {} : { asksReadBefore: [] }
      );
    } finally {
      heldThreads?.restore();
      listMyReplies?.mockRestore();
      getInbox.mockRestore();
    }
  }
);

test.each(["a list row", "an empty state", "an open reading pane"] as const)(
  "credential content supplies no target beside %s",
  async (content) => {
    const row = inboxIssue("ask-a", "CORE-1", "Which approach?");
    const getInbox = spyOn(api, "getInbox").mockResolvedValue(
      content === "an empty state" ? [] : [row]
    );
    const getAsk = mockAskReads([row]);
    const getIssue = mockIssueReads();
    const listMyReplies = spyOn(api, "listMyReplies").mockResolvedValue({
      as_of: "2026-10-12T00:00:00Z",
      limit: 200,
      offset: 0,
      rows: [],
      total: 0,
    });
    const getCredentialCapabilities = spyOn(api, "getCredentialCapabilities").mockResolvedValue({
      dispatch_sign_in: false,
      machine_code_page: false,
    });
    mocks.getCredentialPending.mockResolvedValue({
      pending: [
        secretRequest(
          content === "an empty state"
            ? { expires_at: new Date(Date.now() - 60 * 60 * 1000).toISOString(), state: "expired" }
            : {}
        ),
      ],
    });
    try {
      await timesFirstScreenOfLoad(
        `credential-beside-${content}`,
        {
          "a list row": "/",
          "an empty state": "/",
          "an open reading pane": "/?item=ask-a",
        }[content],
        async () => {
          await screen.findByText("Credential requests");
          let target: Element | null;
          if (content === "an empty state") {
            target = await screen.findByText("Nothing needs you");
          } else if (content === "an open reading pane") {
            const view = await screen.findByTestId("inbox-reading-view");
            target = await waitFor(() => {
              const owner = view.querySelector<HTMLElement>("[data-inbox-reading-title]");
              if (owner === null) throw new Error("the view has drawn no owner");
              return within(owner).getByText("CORE-1");
            });
          } else {
            await waitFor(() => expect(rowIds()).toEqual(["ask-a"]));
            target = shortRow("ask-a").querySelector("time");
          }
          if (target === null) throw new Error("the Inbox content has no timing target");
          expect(screen.getByText("Credential requests")).not.toHaveAttribute("elementtiming");
          return { painted: target, target };
        }
      );
    } finally {
      getCredentialCapabilities.mockRestore();
      listMyReplies.mockRestore();
      getIssue.mockRestore();
      getAsk.mockRestore();
      getInbox.mockRestore();
    }
  }
);

test("credential content supplies no target beside a held row", async () => {
  const user = userEvent.setup();
  const row = orphanAsk("ask-a", "CORE-1", "Which approach?");
  const getInbox = spyOn(api, "getInbox").mockResolvedValue([row]);
  const getAsk = mockAskReads([row]);
  const getIssue = mockIssueReads();
  const listMyReplies = spyOn(api, "listMyReplies").mockResolvedValue({
    as_of: "2026-10-12T00:00:00Z",
    limit: 200,
    offset: 0,
    rows: [],
    total: 0,
  });
  const save = Promise.withResolvers<Issue>();
  const patchIssue = answerIssuePatches().mockImplementation(() => save.promise);
  const getCredentialCapabilities = spyOn(api, "getCredentialCapabilities").mockResolvedValue({
    dispatch_sign_in: false,
    machine_code_page: false,
  });
  mocks.getCredentialPending.mockResolvedValue({ pending: [secretRequest()] });
  try {
    await onFirstScreenOfLoad(
      "credential-beside-a held row",
      "/?assignee=everyone",
      async (queryClient) => {
        await screen.findByText("Credential requests");
        await waitFor(() => expect(rowIds()).toEqual(["ask-a"]));
        await user.click(shortRow("ask-a"));
        const view = await screen.findByTestId("inbox-reading-view");
        await user.unhover(shortRow("ask-a"));
        await user.click(within(view).getByRole("button", { name: "Assign CORE-1 to me" }));
        await waitFor(() =>
          expect(patchIssue).toHaveBeenCalledWith("CORE-1", { assignee: "alice" }, keyedAttempt)
        );
        await user.click(within(view).getByRole("button", { name: "Back to the Inbox list" }));
        await waitFor(() =>
          expect(screen.queryByTestId("inbox-reading-view")).not.toBeInTheDocument()
        );
        getInbox.mockResolvedValue([]);
        await act(async () => {
          await queryClient.refetchQueries({ queryKey: inboxQuery().queryKey });
        });
        await afterFrameAndTasks();
        expect(rowIds()).toEqual(["ask-a"]);
        const target = shortRow("ask-a").querySelector("time");
        if (target === null) throw new Error("the Inbox content has no timing target");
        return target;
      },
      async (target, { mark, paint }) => {
        expect(screen.getByText("Credential requests")).not.toHaveAttribute("elementtiming");
        expect(watchedTarget()).toBe(target);
        await jump(310);
        paint(target, 300);
        expect(mark.mock.calls).toEqual([
          [TIMING_MARK.firstScreen, { duration_ms: 300, render_source: "element" }],
        ]);
        await jump(PRESS_LIMIT_MS);
        expect(mark).toHaveBeenCalledTimes(1);
        await act(async () => {
          save.resolve(narrowIssueOf(row, "alice"));
          await save.promise;
        });
      }
    );
  } finally {
    getCredentialCapabilities.mockRestore();
    patchIssue.mockRestore();
    listMyReplies.mockRestore();
    getIssue.mockRestore();
    getAsk.mockRestore();
    getInbox.mockRestore();
  }
});

test("a second Ctrl+Shift+Enter pressed after the first answer landed and the reading view moved on answers nothing on the next row", async () => {
  const user = userEvent.setup();
  const first = inboxIssue("ask-twice-a", "CORE-1", "Which approach?", {
    options: [{ label: "Ship" }, { label: "Hold" }],
  });
  const second = inboxIssue("ask-twice-b", "CORE-2", "Which format?", {
    options: [{ label: "Markdown" }, { label: "PDF" }],
  });
  setAnswerPick(second.id, { held: false, other: false, selected: ["PDF"] });
  let served = [first, second];
  const getInbox = spyOn(api, "getInbox").mockImplementation(async () => served);
  const getAsk = mockAskReads([first, second]);
  const getIssue = mockIssueReads();
  const answerAsk = answerAskAnswers().mockImplementation(async (id, input) => {
    const asked = id === first.id ? first : second;
    served = served.filter((row) => row.id !== id);
    return {
      ...asked,
      answer: {
        at: "2026-09-11T03:00:00Z",
        selected: input.selected ?? [],
        text: "",
        user: "alice",
      },
      state: "answered",
    };
  });
  const { unmount } = renderInbox();
  try {
    await waitFor(() => expect(rowIds()).toEqual([first.id, second.id]));
    await user.click(shortRow(first.id));
    const view = await screen.findByTestId("inbox-reading-view");
    await user.click(await within(view).findByRole("radio", { name: "Ship" }));
    await user.keyboard("{Control>}{Shift>}{Enter}{/Shift}{/Control}");
    await waitFor(() => expect(address()).toBe(`/?item=${second.id}`));
    const next = screen.getByTestId("inbox-reading-view");
    await waitFor(() => expect(within(next).getByTestId("inbox-pane-scroller")).toHaveFocus());
    expect(within(next).getByRole("radio", { name: "PDF" })).toBeChecked();
    await user.keyboard("{Control>}{Shift>}{Enter}{/Shift}{/Control}");
    await afterFrameAndTasks();
    expect(answerAsk.mock.calls.map(([id]) => id)).toEqual([first.id]);
  } finally {
    unmount();
    answerAsk.mockRestore();
    getAsk.mockRestore();
    getInbox.mockRestore();
    getIssue.mockRestore();
  }
});

const NEXT_HOLDS = ["a picked option", "typed words kept from before"] as const;
const FIRST_SENDS = [
  "a question answered with words",
  "an approval sent as Request changes",
] as const;
const SECOND_PRESS = ["a new press", "a key repeat"] as const;

describe.each([...NEXT_HOLDS])("two columns, the next item holding %s", (holds) => {
  describe.each([...FIRST_SENDS])("the first item %s", (sends) => {
    test.each([...SECOND_PRESS])(
      "the send key again as %s on the next item's column sends nothing more",
      async (press) => {
        const user = userEvent.setup();
        const viewport = movableReadingPaneWidth(1280);
        const tag = `${NEXT_HOLDS.indexOf(holds)}${FIRST_SENDS.indexOf(sends)}${SECOND_PRESS.indexOf(press)}`;
        const approval = sends === "an approval sent as Request changes";
        const first = approval
          ? inboxIssue(`ask-col-a${tag}`, "CORE-1", "Approve spec.md at version 4?", {
              approval: {
                artifact_id: "artifact-1",
                documents: null,
                name: "spec.md",
                requested_version: 4,
                version: 4,
              },
              approval_artifact: { name: "spec.md", primary: true, project: "CORE", slug: "spec" },
              kind: "approval",
              options: [{ label: "Approve" }, { label: "Request changes" }],
            })
          : inboxIssue(`ask-col-a${tag}`, "CORE-1", "Which approach?", { options: [] });
        const picked = holds === "a picked option";
        const second = inboxIssue(
          `ask-col-b${tag}`,
          "CORE-2",
          "Which format?",
          picked ? { options: [{ label: "Markdown" }, { label: "PDF" }] } : { options: [] }
        );
        if (picked) setAnswerPick(second.id, { held: false, other: false, selected: ["PDF"] });
        else setAnswerDraft(second.id, "Use PDF for the export.");
        let served = [first, second];
        const getInbox = spyOn(api, "getInbox").mockImplementation(async () => served);
        const getAsk = mockAskReads([first, second]);
        const getIssue = mockIssueReads();
        const getArtifactWithVersions = spyOn(api, "getArtifactWithVersions").mockResolvedValue({
          approval: { carries_version: null, latest_version: 4, state: "awaiting" },
          created_at: first.created_at,
          created_by: { id: "alice", kind: "user" },
          id: "artifact-1",
          issue_key: "CORE-1",
          kind: "doc",
          name: "spec.md",
          primary: true,
          project: "CORE",
          ref_key: "CORE-1/spec",
          session_id: null,
          slug: "spec",
          versions: [],
        });
        const getVersion = answerVersionReads();
        const answerAsk = answerAskAnswers().mockImplementation(async (id, input) => {
          const asked = id === first.id ? first : second;
          served = served.filter((row) => row.id !== id);
          return {
            ...asked,
            answer: {
              at: "2026-09-11T03:00:00Z",
              selected: input.selected ?? [],
              text: input.text ?? "",
              user: "alice",
            },
            state: "answered",
          };
        });
        const { unmount } = renderInbox();
        try {
          await waitFor(() => expect(rowIds()).toEqual([first.id, second.id]));
          await user.click(shortRow(first.id));
          const pane = await screen.findByTestId("inbox-pane");
          if (approval) {
            const opener = await within(pane).findByRole("button", { name: "Request changes" });
            act(() => opener.focus());
            await user.keyboard("{Enter}");
            await user.type(
              await within(pane).findByRole("textbox", { name: "Reason (required)" }),
              "Name the rollback step."
            );
          } else {
            await user.type(
              await within(pane).findByRole("textbox", { name: "Reply or answer" }),
              "Ship on Friday."
            );
          }
          const held = press === "a key repeat";
          const shift = approval ? "" : "{Shift>}";
          const unshift = approval ? "" : "{/Shift}";
          await user.keyboard(
            held ? `{Control>}${shift}{Enter>}` : `{Control>}${shift}{Enter}${unshift}{/Control}`
          );
          await waitFor(() => expect(answerAsk).toHaveBeenCalledTimes(1));
          await waitFor(() =>
            expect(
              within(screen.getByTestId("inbox-pane")).getByTestId(`ask-${second.id}`)
            ).toBeTruthy()
          );
          await waitFor(() =>
            expect(
              within(screen.getByTestId("inbox-pane")).getByTestId("inbox-pane-scroller")
            ).toHaveFocus()
          );
          if (held) {
            fireEvent.keyDown(document.activeElement ?? document.body, {
              code: "Enter",
              ctrlKey: true,
              key: "Enter",
              repeat: true,
              shiftKey: !approval,
            });
            await user.keyboard(`{/Enter}${unshift}{/Control}`);
          } else await user.keyboard(`{Control>}${shift}{Enter}${unshift}{/Control}`);
          await afterFrameAndTasks();
          await act(async () => {
            await new Promise((settle) => setTimeout(settle, 50));
          });
          expect(answerAsk.mock.calls.map(([id]) => id)).toEqual([first.id]);
          await user.keyboard("{Enter}");
          expect(document.activeElement?.matches("[data-ask-answer]")).toBe(true);
          expect(
            within(screen.getByTestId(`ask-${second.id}`)).getByLabelText("Reply or answer")
          ).toHaveFocus();
          await user.keyboard("{Control>}{Shift>}{Enter}{/Shift}{/Control}");
          await waitFor(() =>
            expect(answerAsk.mock.calls.map(([id]) => id)).toEqual([first.id, second.id])
          );
        } finally {
          unmount();
          viewport.restore();
          setAnswerPick(second.id, { held: false, other: false, selected: [] });
          setAnswerDraft(second.id, "");
          answerAsk.mockRestore();
          getArtifactWithVersions.mockRestore();
          getVersion.mockRestore();
          getAsk.mockRestore();
          getInbox.mockRestore();
          getIssue.mockRestore();
        }
      }
    );
  });
});

test("two columns: Ctrl+Enter or Ctrl+Shift+Enter with the focus on the page body or on the column's own stop sends nothing, and Enter from the column takes it to the answer box, where Ctrl+Shift+Enter sends", async () => {
  const user = userEvent.setup();
  const viewport = movableReadingPaneWidth(1280);
  const only = inboxIssue("ask-col-body", "CORE-2", "Which format?", {
    options: [{ label: "Markdown" }, { label: "PDF" }],
  });
  setAnswerPick(only.id, { held: false, other: false, selected: ["PDF"] });
  setAnswerDraft(only.id, "PDF for the export.");
  const getInbox = spyOn(api, "getInbox").mockResolvedValue([only]);
  const getAsk = mockAskReads([only]);
  const getIssue = mockIssueReads();
  const answerAsk = answerAskAnswers().mockReturnValue(Promise.withResolvers<InboxRow>().promise);
  const comment = answerIssueComments().mockImplementation(() => new Promise<never>(() => {}));
  const { unmount } = renderInbox();
  try {
    await waitFor(() => expect(rowIds()).toEqual([only.id]));
    await user.click(shortRow(only.id));
    const pane = await screen.findByTestId("inbox-pane");
    expect(await within(pane).findByRole("radio", { name: "PDF" })).toBeChecked();
    act(() => (document.activeElement as HTMLElement | null)?.blur());
    expect(document.activeElement).toBe(document.body);
    await user.keyboard("{Control>}{Enter}{/Control}");
    await user.keyboard("{Control>}{Shift>}{Enter}{/Shift}{/Control}");
    await afterFrameAndTasks();
    expect(answerAsk).not.toHaveBeenCalled();
    expect(comment).not.toHaveBeenCalled();
    const column = within(pane).getByTestId("inbox-pane-scroller");
    act(() => column.focus());
    expect(column).toHaveFocus();
    await user.keyboard("{Control>}{Enter}{/Control}");
    await user.keyboard("{Control>}{Shift>}{Enter}{/Shift}{/Control}");
    await afterFrameAndTasks();
    expect(answerAsk).not.toHaveBeenCalled();
    expect(comment).not.toHaveBeenCalled();
    await user.keyboard("{Enter}");
    expect(within(pane).getByLabelText("Reply or answer")).toHaveFocus();
    await user.keyboard("{Control>}{Shift>}{Enter}{/Shift}{/Control}");
    await waitFor(() => expect(answerAsk.mock.calls.map(([id]) => id)).toEqual([only.id]));
    expect(comment).not.toHaveBeenCalled();
  } finally {
    unmount();
    viewport.restore();
    setAnswerPick(only.id, { held: false, other: false, selected: [] });
    setAnswerDraft(only.id, "");
    answerAsk.mockRestore();
    comment.mockRestore();
    getAsk.mockRestore();
    getInbox.mockRestore();
    getIssue.mockRestore();
  }
});
