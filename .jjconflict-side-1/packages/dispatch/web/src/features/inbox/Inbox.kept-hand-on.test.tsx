import { beforeAll, expect, spyOn, test } from "bun:test";
import type { InboxRow } from "@legion/contracts";
import { act, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { refusedNamingNoKey } from "../../__tests__/refused-before-key";
import { keptBeforeReload, reloadWith } from "../../__tests__/reloaded-write";
import { answerAskHandOns } from "../../__tests__/send-answers";
import { api, askHandOnRequest } from "../../api/client";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { PendingWritesIndicator } from "../writes/PendingWritesIndicator";
import { installInboxApiMocks, mockAskReads } from "./inbox-fixture";
import {
  alertsSaying,
  inboxIssue,
  mockIssueReads,
  renderInbox,
  selectedIds,
  shortRow,
  widenToReadingPane,
} from "./inbox-page-fixture";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

installInboxApiMocks();

test("refused own Retry in the Inbox: a kept hand-on whose card settles while its Retry is out is said by the ask's row as its one alert, then as text on the row's later displays, and Pending changes has no alert", async () => {
  const user = userEvent.setup();
  const narrow = widenToReadingPane();
  const a = inboxIssue("ask-a", "CORE-1", "Which approach?", {
    options: [{ label: "Ship" }, { label: "Hold" }],
  });
  const b = inboxIssue("ask-b", "CORE-2", "Which format?");
  const answered: InboxRow = {
    ...a,
    answer: { at: "2026-10-08T02:00:00Z", selected: ["Ship"], text: null, user: "bob" },
    state: "answered",
  };
  const threads: InboxRow[] = [a, b];
  const reads = [
    spyOn(api, "getInbox").mockResolvedValue([a, b]),
    mockAskReads(threads),
    mockIssueReads(),
  ];
  const sent = answerAskHandOns().mockImplementation(() => new Promise<never>(() => {}));
  const { key, kept } = await keptBeforeReload({
    label: "Ask handed to bob",
    request: askHandOnRequest(a.id, "bob"),
    subject: `hand-on:${a.id}`,
  });
  const { client, writes } = reloadWith(key, kept);
  const { unmount } = renderInbox(`/?item=${a.id}`, {
    beside: <PendingWritesIndicator />,
    client,
  });
  try {
    await waitFor(() => expect(selectedIds()).toEqual([a.id]));
    const pane = screen.getByTestId("inbox-pane");
    const discard = await within(pane).findByRole("button", { name: "Discard" });
    const note = discard.parentElement as HTMLElement;
    expect(screen.queryByRole("alert")).toBeNull();
    const refused = Promise.withResolvers<never>();
    sent.mockImplementation(() => refused.promise);
    await user.click(within(note).getByRole("button", { name: "Retry" }));
    await waitFor(() => expect(sent.mock.calls).toHaveLength(2));

    threads[0] = answered;
    await act(async () => {
      await client.invalidateQueries({ queryKey: ["ask-thread", a.id] });
    });
    await waitFor(() => expect(within(pane).queryByRole("radio", { name: "Ship" })).toBeNull());
    expect(within(pane).queryByRole("button", { name: "Discard" })).toBeNull();

    const words =
      'Dispatch has not confirmed the hand-on of this question: it may have been made. Dispatch\'s last answer: "this ask is no longer open".';
    await act(async () => {
      refused.reject(refusedNamingNoKey(409, "ASK_NOT_OPEN", "this ask is no longer open"));
      await refused.promise.catch(() => undefined);
    });
    const corner = await screen.findByTestId("pending-writes");
    expect(within(corner).queryByRole("alert")).toBeNull();

    await user.click(shortRow(b.id));
    await waitFor(() => expect(selectedIds()).toEqual([b.id]));
    const [alert] = await waitFor(() => {
      const alerts = alertsSaying(words);
      expect(alerts).toHaveLength(1);
      return alerts;
    });
    expect(shortRow(a.id)).toContainElement(alert ?? null);
    expect(within(screen.getByTestId("pending-writes")).queryByRole("alert")).toBeNull();

    await user.click(shortRow(a.id));
    await waitFor(() => expect(selectedIds()).toEqual([a.id]));
    await user.click(shortRow(b.id));
    await waitFor(() => expect(selectedIds()).toEqual([b.id]));
    expect(await within(shortRow(a.id)).findByText(words)).toBeInTheDocument();
    expect(alertsSaying(words)).toHaveLength(0);
    expect(within(screen.getByTestId("pending-writes")).queryByRole("alert")).toBeNull();
  } finally {
    unmount();
    narrow();
    writes.clear();
    sent.mockRestore();
    for (const read of reads) read.mockRestore();
  }
});
