import { afterEach, beforeEach, expect, spyOn, test } from "bun:test";
import { screen, waitFor, within } from "@testing-library/react";
import { type UserEvent, userEvent } from "@testing-library/user-event";

import { disarm } from "../../__tests__/armed-press";
import { afterFrameAndTasks } from "../../__tests__/frames";
import { pickIn } from "../../__tests__/issue-picks";
import { answerAskSnoozes, answerInboxDismisses } from "../../__tests__/send-answers";
import { api } from "../../api/client";
import type { InboxRow, IssueDetails } from "../../api/types";
import { replyRow } from "../threads/replies-fixture";
import { installInboxApiMocks, mockAskReads, mockCommentThreadReads } from "./inbox-fixture";
import {
  inboxIssue,
  mockIssueReads,
  renderInbox,
  selectedIds,
  setInboxViewport,
} from "./inbox-page-fixture";

installInboxApiMocks();

const UNDRAWN = '.hidden[data-inbox-list-bar], .hidden:has(> [data-testid="inbox-list"])';

let restores: (() => void)[] = [];

beforeEach(() => {
  const focus = HTMLElement.prototype.focus;
  const undrawn = spyOn(HTMLElement.prototype, "focus");
  undrawn.mockImplementation(function (this: HTMLElement, options?: FocusOptions) {
    if (this.closest(UNDRAWN) === null) focus.call(this, options);
  });
  restores = [() => undrawn.mockRestore(), setInboxViewport({ width: 1280 })];
});

afterEach(() => {
  disarm();
  for (const restore of restores) restore();
});

function listItems(threads: readonly string[], asks: readonly InboxRow[] = []): void {
  const rows = threads.map((id) => replyRow(id));
  let served = [...asks];
  const reads = [
    answerInboxDismisses(),
    answerAskSnoozes().mockImplementation(async (id, { snoozed_until: until }) => {
      served = served.map((row) => (row.id === id ? { ...row, snoozed_until: until } : row));
      return { snoozed_until: until };
    }),
    spyOn(api, "getInbox").mockImplementation(async () => served),
    mockAskReads(asks),
    mockIssueReads(),
    spyOn(api, "listMyReplies").mockResolvedValue({
      as_of: "2026-10-12T00:00:00Z",
      limit: 200,
      offset: 0,
      rows,
      total: rows.length,
    }),
    spyOn(api, "getIssue").mockResolvedValue({ closed_at: null } as unknown as IssueDetails),
    mockCommentThreadReads([]),
  ];
  restores.push(...reads.map((read) => () => read.mockRestore()));
}

async function openWithListHidden(user: UserEvent, item: string): Promise<HTMLElement> {
  const { unmount } = renderInbox(`/?group=none&item=${encodeURIComponent(item)}`);
  restores.unshift(unmount);
  const pane = await screen.findByTestId("inbox-pane");
  await user.click(await within(pane).findByRole("button", { name: "Hide the list" }));
  expectListHidden(true);
  return pane;
}

function expectListHidden(hidden: boolean): void {
  expect(screen.getByTestId("inbox-list").closest(".hidden") !== null, "the list is hidden").toBe(
    hidden
  );
}

function selectionBar(): ReturnType<typeof within> {
  return within(screen.getByRole("toolbar", { name: "Selected rows" }));
}

async function expectNextItem(id: string): Promise<void> {
  await waitFor(() => expect(selectedIds()).toEqual([id]));
  await afterFrameAndTasks();
  expectListHidden(true);
  expect(document.activeElement?.closest('[data-testid="inbox-pane"]')).not.toBeNull();
}

test("with the list hidden Enter on the item's Dismiss puts the focus in the next item's pane", async () => {
  const user = userEvent.setup();
  listItems(["c1", "c2", "c3"]);
  const pane = await openWithListHidden(user, "reply:c1");
  within(pane)
    .getByRole("button", { name: /^Dismiss:/ })
    .focus();
  await user.keyboard("{Enter}");
  await expectNextItem("reply:c2");
});

test("with the list hidden the bar's Dismiss puts the focus in the next item's pane", async () => {
  const user = userEvent.setup();
  listItems(["c1", "c2", "c3"]);
  await openWithListHidden(user, "reply:c1");
  await user.keyboard("x");
  selectionBar().getByRole("button", { name: "Dismiss selected threads" }).focus();
  await user.keyboard("{Enter}");
  await expectNextItem("reply:c2");
});

test("with the list hidden the bar's Snooze puts the focus in the next item's pane", async () => {
  const user = userEvent.setup();
  listItems(
    [],
    [
      inboxIssue("ask-a", "CORE-1", "Which approach?"),
      inboxIssue("ask-b", "CORE-2", "Which format?"),
      inboxIssue("ask-c", "CORE-3", "Which window?"),
    ]
  );
  await openWithListHidden(user, "ask-a");
  await user.keyboard("lxh");
  await pickIn(user, () => selectionBar().getByLabelText("Snooze selected asks"), "Tomorrow");
  await expectNextItem("ask-b");
});

test("with the list hidden Clear selection and Escape from the bar's Snooze put the focus in the open item's pane", async () => {
  const user = userEvent.setup();
  listItems([], [inboxIssue("ask-a", "CORE-1", "Which approach?")]);
  await openWithListHidden(user, "ask-a");
  await user.keyboard("lxh");
  expect(document.activeElement).toBe(selectionBar().getByLabelText("Snooze selected asks"));
  await user.keyboard("{Escape}");
  await expectNextItem("ask-a");

  selectionBar().getByRole("button", { name: "Clear selection" }).focus();
  await user.keyboard("{Enter}");
  expect(screen.queryByRole("toolbar", { name: "Selected rows" })).toBeNull();
  await expectNextItem("ask-a");
});
