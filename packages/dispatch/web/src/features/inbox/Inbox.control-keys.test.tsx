import { beforeAll, expect, spyOn, test } from "bun:test";
import { act, screen, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";

import { api } from "../../api/client";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { appKeymap } from "../shell/keymap";
import { installInboxApiMocks, mockAskReads } from "./inbox-fixture";
import {
  inboxIssue,
  mockIssueReads,
  movableReadingPaneWidth,
  renderInbox,
  shortRow,
} from "./inbox-page-fixture";

const FILTER_KEY = "{Shift>}F{/Shift}";
const VIEW_KEY = "{Shift>}V{/Shift}";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

installInboxApiMocks();

const ROWS = [
  inboxIssue("ask-a", "CORE-1", "Which approach?"),
  inboxIssue("ask-b", "CORE-2", "Which format?"),
];

function openInboxAt(width: number) {
  const reads = [
    spyOn(api, "getInbox").mockResolvedValue(ROWS),
    mockAskReads(ROWS),
    mockIssueReads(),
  ];
  const { restore, setWidth } = movableReadingPaneWidth(width);
  const { unmount } = renderInbox();
  return {
    leave: () => {
      unmount();
      restore();
      for (const read of reads) read.mockRestore();
    },
    setWidth: (next: number) => act(async () => setWidth(next)),
    user: userEvent.setup(),
  };
}

function firstSort(): HTMLElement {
  const menu = screen.getByRole("dialog", { name: "View" });
  return within(menu).getByRole("button", { name: "Sort by" });
}

test("beside the reading pane Shift+F opens the Filter panel and Shift+V the View menu on their first control, and Escape hands the focus back to where it was", async () => {
  const { leave, user } = openInboxAt(1440);
  try {
    await screen.findByTestId("inbox-pane");
    act(() => (document.activeElement as HTMLElement | null)?.blur());
    await user.keyboard(FILTER_KEY);
    const panel = screen.getByRole("dialog", { name: "Filter" });
    expect(within(panel).getByRole("button", { name: "Filter by priority" })).toHaveFocus();
    await user.keyboard("{Escape}");
    expect(screen.queryByRole("dialog", { name: "Filter" })).toBeNull();
    expect(document.body).toHaveFocus();

    act(() => shortRow("ask-a").focus());
    await user.keyboard(VIEW_KEY);
    expect(firstSort()).toHaveFocus();
    await user.keyboard("{Escape}");
    expect(screen.queryByRole("dialog", { name: "View" })).toBeNull();
    expect(shortRow("ask-a")).toHaveFocus();
  } finally {
    leave();
  }
});

test("Shift+F opens the Filter panel from the reading pane, and types an F in the answer box there", async () => {
  const { leave, user } = openInboxAt(1440);
  try {
    const pane = await screen.findByTestId("inbox-pane");
    const box = await within(pane).findByRole<HTMLTextAreaElement>("textbox", {
      name: "Your answer",
    });
    await user.click(box);
    await user.keyboard(FILTER_KEY);
    expect(box).toHaveValue("F");
    expect(screen.queryByRole("dialog", { name: "Filter" })).toBeNull();

    const inPane = within(pane).getByRole("link", { name: "CORE-1 CORE-1 title" });
    act(() => inPane.focus());
    await user.keyboard(FILTER_KEY);
    expect(screen.getByRole("dialog", { name: "Filter" })).toBeInTheDocument();
    await user.keyboard("{Escape}");
    expect(inPane).toHaveFocus();
  } finally {
    leave();
  }
});

test("a window that goes below the split width closes the panel a key opened and hands the focus back to the row the key was pressed on", async () => {
  const { leave, setWidth, user } = openInboxAt(1440);
  try {
    await screen.findByTestId("inbox-pane");
    for (const key of [FILTER_KEY, VIEW_KEY]) {
      const row = shortRow("ask-b");
      act(() => row.focus());
      await user.keyboard(key);
      expect(screen.getByRole("dialog")).toContainElement(document.activeElement as HTMLElement);
      await setWidth(900);
      expect(screen.queryByRole("dialog")).toBeNull();
      expect(row).toHaveFocus();
      await setWidth(1440);
    }
  } finally {
    leave();
  }
});

test("below the split width neither key applies while the bar keeps Filter and View in Inbox options", async () => {
  const { leave } = openInboxAt(390);
  try {
    await screen.findByText("Which approach?");
    expect(screen.getByRole("button", { name: "Inbox options" })).toBeInTheDocument();
    expect(
      appKeymap
        .describe()
        .filter(({ id }) => id === "inbox.filter" || id === "inbox.display")
        .map(({ enabled, id, scope }) => [scope, id, enabled])
    ).toEqual([
      ["inbox", "inbox.filter", false],
      ["inbox", "inbox.display", false],
    ]);
  } finally {
    leave();
  }
});

test("j on the focused priority button of the card's head shows the next card and leaves the priority list closed", async () => {
  const { leave, user } = openInboxAt(1440);
  try {
    const pane = await screen.findByTestId("inbox-pane");
    await within(pane).findByRole("link", { name: "CORE-1 CORE-1 title" });
    const priority = within(pane).getByRole("button", { name: /^Priority/ });
    act(() => priority.focus());
    expect(priority).toHaveFocus();
    await user.keyboard("j");
    expect(screen.queryByRole("listbox")).toBeNull();
    expect(
      await within(pane).findByRole("link", { name: "CORE-2 CORE-2 title" })
    ).toBeInTheDocument();
  } finally {
    leave();
  }
});
