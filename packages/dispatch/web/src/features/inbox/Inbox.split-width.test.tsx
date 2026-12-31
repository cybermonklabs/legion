import { expect, spyOn, test } from "bun:test";
import { act, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";

import { afterFrameAndTasks } from "../../__tests__/frames";
import { api } from "../../api/client";
import type { InboxRow } from "../../api/types";
import { emulateChromiumFocusFixup } from "../issue-page/chromium-focus-fixup";
import { installInboxApiMocks, mockAskReads } from "./inbox-fixture";
import {
  inboxIssue,
  mockIssueReads,
  renderInbox,
  rowIds,
  setInboxViewport,
} from "./inbox-page-fixture";

installInboxApiMocks();

test.each([
  { hiddenList: true, width: 1023 },
  { hiddenList: false, width: 1024 },
])(
  "at $width px the opened item and list occupy the expected layout",
  async ({ hiddenList, width }) => {
    const restoreWidth = setInboxViewport({ width });
    const rows = [inboxIssue("ask-a", "CORE-1", "Which approach?")];
    const reads = [
      spyOn(api, "getInbox").mockResolvedValue(rows),
      mockAskReads(rows),
      mockIssueReads(),
      spyOn(api, "listComments").mockResolvedValue([]),
      spyOn(api, "listMyReplies").mockResolvedValue({
        as_of: "2026-10-12T00:00:00Z",
        limit: 0,
        offset: 0,
        rows: [],
        total: 0,
      }),
    ];
    const { unmount } = renderInbox("/?item=ask-a");
    try {
      await waitFor(() => expect(rowIds()).toEqual(["ask-a"]));
      expect(screen.getByTestId("inbox-list").closest("[hidden]") !== null).toBe(hiddenList);
      const pane = await screen.findByTestId("inbox-pane");
      expect(pane.closest('[data-testid="inbox-reading-view"]') !== null).toBe(hiddenList);
      expect(within(pane).getByTestId("ask-ask-a")).toBeTruthy();
    } finally {
      unmount();
      restoreWidth();
      for (const read of reads) read.mockRestore();
    }
  }
);

test.each([
  { drawn: 0, width: 1024 },
  { drawn: 1, width: 1280 },
])(
  "at $width px the head draws Done in the same place before and after the list is read",
  async ({ drawn, width }) => {
    const restoreWidth = setInboxViewport({ width });
    const rows = [inboxIssue("ask-a", "CORE-1", "Which approach?")];
    const answer = Promise.withResolvers<InboxRow[]>();
    const reads = [
      spyOn(api, "getInbox").mockReturnValue(answer.promise),
      mockAskReads(rows),
      mockIssueReads(),
      spyOn(api, "listComments").mockResolvedValue([]),
      spyOn(api, "listMyReplies").mockResolvedValue({
        as_of: "2026-10-12T00:00:00Z",
        limit: 0,
        offset: 0,
        rows: [],
        total: 0,
      }),
    ];
    const { unmount } = renderInbox("/?item=ask-a");
    const inHead = () => document.querySelectorAll("[data-inbox-head] [data-done-control]").length;
    try {
      await screen.findByRole("searchbox", { name: "Search asks" });
      expect(inHead(), "while the list is read").toBe(drawn);
      answer.resolve(rows);
      await waitFor(() => expect(rowIds()).toEqual(["ask-a"]));
      expect(inHead(), "once the list is drawn").toBe(drawn);
    } finally {
      unmount();
      restoreWidth();
      for (const read of reads) read.mockRestore();
    }
  }
);

test.each([
  { focus: "the search box", key: "f" },
  { focus: "the open item's row", key: "{Escape}" },
])(
  "$key in the pane with the list hidden shows the list and puts the focus on $focus",
  async ({ key }) => {
    const user = userEvent.setup();
    const restoreWidth = setInboxViewport({ width: 1280 });
    const rows = [
      inboxIssue("ask-a", "CORE-1", "Which approach?"),
      inboxIssue("ask-b", "CORE-2", "Which format?"),
    ];
    const reads = [
      spyOn(api, "getInbox").mockResolvedValue(rows),
      mockAskReads(rows),
      mockIssueReads(),
      spyOn(api, "listComments").mockResolvedValue([]),
      spyOn(api, "listMyReplies").mockResolvedValue({
        as_of: "2026-10-12T00:00:00Z",
        limit: 0,
        offset: 0,
        rows: [],
        total: 0,
      }),
    ];
    const { unmount } = renderInbox("/?item=ask-b");
    try {
      await waitFor(() => expect(rowIds()).toEqual(["ask-a", "ask-b"]));
      const pane = await screen.findByTestId("inbox-pane");
      await user.click(await within(pane).findByRole("button", { name: "Hide the list" }));
      expect(within(pane).getByRole("button", { name: "Show the list" })).toHaveFocus();
      const list = screen.getByTestId("inbox-list");
      expect(list.closest(".hidden"), "the list is hidden").not.toBeNull();

      await user.keyboard(key);

      expect(list.closest(".hidden"), "the list is shown").toBeNull();
      expect(within(pane).getByRole("button", { name: "Hide the list" })).toBeTruthy();
      const search = screen.getByRole("searchbox", { name: "Search asks" });
      expect(search.closest(".hidden"), "the bar is shown").toBeNull();
      const target = key === "f" ? search : document.querySelector('[data-inbox-row="ask-b"]');
      expect(document.activeElement).toBe(target);
    } finally {
      unmount();
      restoreWidth();
      for (const read of reads) read.mockRestore();
    }
  }
);

test.each([{ width: 1024 }, { width: 1279 }])(
  "at $width px Previous item and Next item stand in the list's bar beside the opened item and in its head with the list hidden, and step through the list",
  async ({ width }) => {
    const user = userEvent.setup();
    const restoreWidth = setInboxViewport({ width });
    const rows = [
      inboxIssue("ask-a", "CORE-1", "Which approach?"),
      inboxIssue("ask-b", "CORE-2", "Which order?"),
    ];
    const reads = [
      spyOn(api, "getInbox").mockResolvedValue(rows),
      mockAskReads(rows),
      mockIssueReads(),
      spyOn(api, "listComments").mockResolvedValue([]),
      spyOn(api, "listMyReplies").mockResolvedValue({
        as_of: "2026-10-12T00:00:00Z",
        limit: 0,
        offset: 0,
        rows: [],
        total: 0,
      }),
    ];
    const { unmount } = renderInbox("/?item=ask-a");
    const opened = async (id: string) =>
      expect(within(await screen.findByTestId("inbox-pane")).getByTestId(`ask-${id}`)).toBeTruthy();
    const pane = () => within(screen.getByTestId("inbox-pane"));
    try {
      await waitFor(() => expect(rowIds()).toEqual(["ask-a", "ask-b"]));
      await opened("ask-a");
      expect(screen.getAllByRole("button", { name: "Next item" })).toHaveLength(1);
      expect(pane().queryByRole("button", { name: "Next item" }), "none in the head").toBeNull();
      expect(screen.getByRole("button", { name: "Previous item" })).toHaveAttribute(
        "aria-disabled",
        "true"
      );
      await user.click(screen.getByRole("button", { name: "Next item" }));
      await waitFor(() => opened("ask-b"));
      expect(screen.getByRole("button", { name: "Next item" })).toHaveAttribute(
        "aria-disabled",
        "true"
      );
      await user.click(pane().getByRole("button", { name: "Hide the list" }));
      expect(screen.getAllByRole("button", { name: "Next item" })).toEqual([
        pane().getByRole("button", { name: "Next item" }),
      ]);
      expect(pane().getByRole("button", { name: "Next item" })).toHaveAttribute(
        "aria-disabled",
        "true"
      );
      await user.click(pane().getByRole("button", { name: "Previous item" }));
      await waitFor(() => opened("ask-a"));
    } finally {
      unmount();
      restoreWidth();
      for (const read of reads) read.mockRestore();
    }
  }
);

test.each(
  [390, 900, 1146].flatMap((width) => [
    { back: "j", ends: "ask-a", name: "Previous item", opens: "ask-b", width },
    { back: "k", ends: "ask-b", name: "Next item", opens: "ask-a", width },
  ])
)(
  "at $width px Enter on $name that opens the row at the list's end keeps the focus on the held button, a press of it does nothing, and $back steps back from it",
  async ({ back, ends, name, opens, width }) => {
    const user = userEvent.setup();
    const restoreWidth = setInboxViewport({ width });
    const rows = [
      inboxIssue("ask-a", "CORE-1", "Which approach?"),
      inboxIssue("ask-b", "CORE-2", "Which order?"),
    ];
    const reads = [
      spyOn(api, "getInbox").mockResolvedValue(rows),
      mockAskReads(rows),
      mockIssueReads(),
      spyOn(api, "listComments").mockResolvedValue([]),
      spyOn(api, "listMyReplies").mockResolvedValue({
        as_of: "2026-10-12T00:00:00Z",
        limit: 0,
        offset: 0,
        rows: [],
        total: 0,
      }),
    ];
    const stopFixup = emulateChromiumFocusFixup();
    const { unmount } = renderInbox(`/?item=${opens}`);
    const opened = async (id: string) =>
      expect(within(await screen.findByTestId("inbox-pane")).getByTestId(`ask-${id}`)).toBeTruthy();
    try {
      await waitFor(() => expect(rowIds()).toEqual(["ask-a", "ask-b"]));
      await opened(opens);
      const step = screen.getByRole("button", { name });
      act(() => step.focus());
      await user.keyboard("{Enter}");
      await waitFor(() => opened(ends));
      await afterFrameAndTasks();
      expect(document.activeElement).toBe(step);
      expect(step).toHaveAttribute("aria-disabled", "true");
      expect(step).toBeEnabled();

      await user.keyboard("{Enter}");
      await user.click(step);
      await afterFrameAndTasks();
      await opened(ends);
      expect(document.activeElement).toBe(step);

      await user.keyboard(back);
      await waitFor(() => opened(opens));
    } finally {
      unmount();
      stopFixup();
      restoreWidth();
      for (const read of reads) read.mockRestore();
    }
  }
);
