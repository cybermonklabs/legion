/**
 * A refused own Retry of a kept hand-on in the Inbox (b-c-inbox-refused-retry), where the ask the
 * card shows settles while that Retry is out. The card then draws the ask's settled record, which
 * says no hand-on, so it is drawn for no hand-on of the ask, and the ask's row says Dispatch's
 * refusal while another row is selected. The store keeps the refused write, so Pending changes
 * lists it and its row is the refusal's one alert: the ask's row says the refusal as text on
 * every display. The rows of the surfaces the card keeps drawing are `Inbox.test.tsx`'s.
 */
import { beforeAll, expect, spyOn, test } from "bun:test";
import { act, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";

import { keptBeforeReload, reloadWith } from "../../__tests__/reloaded-write";
import { answerAskHandOns } from "../../__tests__/send-answers";
import { ApiError, api, askHandOnRequest } from "../../api/client";
import type { InboxRow } from "../../api/types";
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

// The rows draw through the shared renderer, whose Markdown engine loads lazily, so the file
// loads the engine before its first row.
beforeAll(async () => {
  await warmMarkdownRenderer();
});

installInboxApiMocks();

test("refused own Retry in the Inbox: a kept hand-on whose card settles while its Retry is out is said once, as Pending changes' alert, and by the ask's row as text on each display", async () => {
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
  // The thread read answers A open until somebody else answers it.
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

    // Somebody else answers A while the Retry is out: the card draws A's settled record, with no
    // form and no hand-on.
    threads[0] = answered;
    await act(async () => {
      await client.invalidateQueries({ queryKey: ["ask-thread", a.id] });
    });
    await waitFor(() => expect(within(pane).queryByRole("radio", { name: "Ship" })).toBeNull());
    expect(within(pane).queryByRole("button", { name: "Discard" })).toBeNull();

    const words = "this ask is no longer open";
    await act(async () => {
      refused.reject(new ApiError(409, { code: "ASK_NOT_OPEN", error: words }));
      await refused.promise.catch(() => undefined);
    });
    // Pending changes' row of the write is the refusal's one alert.
    const corner = await screen.findByTestId("pending-writes");
    const pendingRow = await within(corner).findByText(`Not saved: Ask handed to bob — ${words}`);
    expect(alertsSaying(words)).toEqual([pendingRow]);
    expect(pendingRow).toHaveAttribute("data-sr", "sr-shell-pending-refused");

    // While B is selected, A's row says Dispatch's words as plain text.
    await user.click(shortRow(b.id));
    await waitFor(() => expect(selectedIds()).toEqual([b.id]));
    expect(await within(shortRow(a.id)).findByText(words)).toBeInTheDocument();
    expect(alertsSaying(words)).toEqual([pendingRow]);

    // A selected again, and then B: A's row says the words again, as plain text.
    await user.click(shortRow(a.id));
    await waitFor(() => expect(selectedIds()).toEqual([a.id]));
    await user.click(shortRow(b.id));
    await waitFor(() => expect(selectedIds()).toEqual([b.id]));
    expect(await within(shortRow(a.id)).findByText(words)).toBeInTheDocument();
    expect(alertsSaying(words)).toEqual([pendingRow]);
  } finally {
    unmount();
    narrow();
    writes.clear();
    sent.mockRestore();
    for (const read of reads) read.mockRestore();
  }
});
