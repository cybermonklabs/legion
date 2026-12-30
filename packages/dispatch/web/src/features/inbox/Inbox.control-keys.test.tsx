import { beforeAll, expect, spyOn, test } from "bun:test";
import { act, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";

import { layOutBar } from "../../__tests__/chips-line";
import { api } from "../../api/client";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { appKeymap } from "../shell/keymap";
import { installInboxApiMocks, mockAskReads } from "./inbox-fixture";
import {
  inboxIssue,
  mockIssueReads,
  renderInbox,
  setInboxViewport,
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

function openInboxAt(width: number, options?: Parameters<typeof renderInbox>[1]) {
  const reads = [
    spyOn(api, "getInbox").mockResolvedValue(ROWS),
    mockAskReads(ROWS),
    mockIssueReads(),
  ];
  const restore = setInboxViewport({ width });
  const { unmount } = renderInbox("/", options);
  return {
    leave: () => {
      unmount();
      restore();
      for (const read of reads) read.mockRestore();
    },
    user: userEvent.setup(),
  };
}

function firstSort(): HTMLElement | undefined {
  const menu = screen.getByRole("dialog", { name: "View" });
  return within(menu).getAllByRole("radio", { name: "Newest first" })[0];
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

    const inPane = within(pane).getByRole("link", { name: "Open page" });
    act(() => inPane.focus());
    await user.keyboard(FILTER_KEY);
    expect(screen.getByRole("dialog", { name: "Filter" })).toBeInTheDocument();
    await user.keyboard("{Escape}");
    expect(inPane).toHaveFocus();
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

test("in the drawer Shift+F and Shift+V open the narrow bar's Filter panel and View menu, and neither acts under the New message dialog", async () => {
  const restoreBar = layOutBar({ width: 415 });
  const { leave, user } = openInboxAt(1440, { pane: false });
  try {
    await screen.findByText("Which approach?");
    const row = shortRow("ask-a");
    act(() => row.focus());
    await user.keyboard(FILTER_KEY);
    expect(screen.getByRole("button", { name: "Filter by priority" })).toHaveFocus();
    await user.keyboard("{Escape}");
    expect(row).toHaveFocus();
    await user.keyboard(VIEW_KEY);
    await waitFor(() => expect(firstSort()).toHaveFocus());
    await user.keyboard("{Escape}");
    expect(screen.queryByRole("dialog", { name: "View" })).toBeNull();
    expect(row).toHaveFocus();

    await user.click(screen.getByRole("button", { name: "New message" }));
    const compose = await screen.findByRole("dialog", { name: "New message" });
    act(() => (document.activeElement as HTMLElement | null)?.blur());
    await user.keyboard(`${FILTER_KEY}${VIEW_KEY}`);
    expect(screen.getAllByRole("dialog")).toEqual([compose]);
  } finally {
    leave();
    restoreBar();
  }
});
