/**
 * A refused own Retry of a kept hand-on in the Inbox (b-c-inbox-refused-retry), where the ask the
 * card shows settles while that Retry is out. The card then draws the ask's settled record, which
 * says no hand-on, so it is drawn for no hand-on of the ask: the Inbox's hold (`AskRetryRefusals`)
 * chooses no surface the reader cannot see to say Dispatch's refusal, and the ask's row says it
 * as its one alert. No head or card is drawn for the hand-on after that, so the row's own display
 * ends that alert, and the row says the refusal as text from then on. The rows of the surfaces the
 * card keeps drawing are `Inbox.test.tsx`'s.
 */
import { beforeAll, expect, spyOn, test } from "bun:test";
import { act, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";

import { keptBeforeReload, reloadWith } from "../../__tests__/reloaded-write";
import { answerAskHandOns } from "../../__tests__/send-answers";
import { api } from "../../__tests__/shared-api";
import { ApiError, askHandOnRequest } from "../../api/client";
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
    // Pending changes names the write with no alert of its own.
    const corner = await screen.findByTestId("pending-writes");
    expect(within(corner).queryByRole("alert")).toBeNull();

    // While B is selected, A's row says Dispatch's words as its one alert.
    await user.click(shortRow(b.id));
    await waitFor(() => expect(selectedIds()).toEqual([b.id]));
    const [alert] = await waitFor(() => {
      const alerts = alertsSaying(words);
      expect(alerts).toHaveLength(1);
      return alerts;
    });
    expect(shortRow(a.id)).toContainElement(alert ?? null);
    expect(within(screen.getByTestId("pending-writes")).queryByRole("alert")).toBeNull();

    // A selected again, and then B: A's row says the words again, as plain text, since its first
    // display was the refusal's one announcement.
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
