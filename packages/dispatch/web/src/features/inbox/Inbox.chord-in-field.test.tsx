import { beforeAll, expect, spyOn, test } from "bun:test";
import { act, screen, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";

import { api } from "../../api/client";
import { appKeymap, NO_KEYMAP_PERSON } from "../../hooks/keymap";
import type { PersonKeys } from "../../hooks/keymap-catalogue";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { installInboxApiMocks, mockAskReads } from "./inbox-fixture";
import {
  inboxIssue,
  mockIssueReads,
  mockPeople,
  movableReadingPaneWidth,
  renderInbox,
  shortRow,
} from "./inbox-page-fixture";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

installInboxApiMocks();

const ROWS = [
  inboxIssue("ask-a", "CORE-1", "Which approach?"),
  inboxIssue("ask-b", "CORE-2", "Which format?"),
];

function openInboxWith(personKeys: PersonKeys) {
  const reads = [
    spyOn(api, "getInbox").mockResolvedValue(ROWS),
    mockAskReads(ROWS),
    mockIssueReads(),
    mockPeople(),
  ];
  const { restore } = movableReadingPaneWidth(1440);
  const { unmount } = renderInbox("/", {
    person: { ...NO_KEYMAP_PERSON, login: "alice", personKeys },
  });
  return {
    leave: () => {
      unmount();
      restore();
      for (const read of reads) read.mockRestore();
    },
    user: userEvent.setup(),
  };
}

const handOnPicker = () => screen.queryByRole("dialog", { name: "Hand this question to" });

test("with Snooze on u h, typing uh in the reading pane's answer box keeps the u, as Snooze in the selection actions does not apply there", async () => {
  const { leave, user } = openInboxWith({ "inbox.snooze": ["u h"] });
  try {
    const pane = await screen.findByTestId("inbox-pane");
    const inSelectionActions = appKeymap
      .describe()
      .filter(({ id }) => id === "snooze-in-selection-actions")
      .map(({ keys, scope }) => ({ keys, scope }));
    expect(inSelectionActions).toEqual([{ keys: ["u h"], scope: "inbox" }]);
    const box = await within(pane).findByRole<HTMLTextAreaElement>("textbox", {
      name: "Your answer",
    });
    await user.click(box);
    await user.keyboard("uh");
    expect(box.value).toBe("uh");
  } finally {
    leave();
  }
});

test("with Reply on u Shift+A, on a question's row u then Shift+A still waits for the chord and hands nothing on, while Shift+A alone opens Hand this question to", async () => {
  const { leave, user } = openInboxWith({ "inbox.reply": ["u Shift+A"] });
  try {
    await screen.findByTestId("inbox-pane");
    const row = shortRow("ask-a");
    act(() => row.focus());
    const reply = appKeymap
      .describe()
      .filter(({ id, scope }) => id === "reply" && scope === "inbox")
      .map(({ enabled, keys }) => ({ enabled, keys }));
    expect(reply).toEqual([{ enabled: false, keys: ["u Shift+A"] }]);
    await user.keyboard("u{Shift>}A{/Shift}");
    expect(handOnPicker()).toBeNull();
    expect(row).toHaveFocus();

    await user.keyboard("{Shift>}A{/Shift}");
    expect(handOnPicker()).toBeInTheDocument();
  } finally {
    leave();
  }
});
