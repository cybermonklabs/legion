/**
 * A refused own Retry of a kept hand-on in the Inbox (b-c-inbox-refused-retry), where the ask the
 * card shows settles while that Retry is out. The card then draws the ask's settled record, which
 * says no hand-on, so it is drawn for no hand-on of the ask: the Inbox's hold (`AskRetryRefusals`)
 * chooses no surface the reader cannot see to say Dispatch's refusal, and the ask's row says it
 * as its one alert. The rows of the surfaces the card keeps drawing are `Inbox.test.tsx`'s.
 */
import { beforeAll, expect, spyOn, test } from "bun:test";
import { act, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";

import { keptBeforeReload, reloadWith } from "../../__tests__/reloaded-write";
import { answerAskHandOns } from "../../__tests__/send-answers";
import { ApiError, api, askHandOnRequest } from "../../api/client";
import type { AskRead, InboxRow } from "../../api/types";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { PendingWritesIndicator } from "../writes/PendingWritesIndicator";
import { installInboxApiMocks } from "./inbox-fixture";
import {
  inboxIssue,
  mockIssueReads,
  renderInbox,
  selectedIds,
  shortRow,
} from "./inbox-page-fixture";

// The rows draw through the shared renderer, whose Markdown engine loads lazily, so the file
// loads the engine before its first row.
beforeAll(async () => {
  await warmMarkdownRenderer();
});

installInboxApiMocks();

/** The reading column is drawn from 1280 px. */
function widenToReadingPane(): () => void {
  const window_ = window as unknown as {
    happyDOM: { setViewport(size: { width: number }): void };
    innerWidth: number;
  };
  const was = window_.innerWidth;
  window_.happyDOM.setViewport({ width: 1440 });
  return () => window_.happyDOM.setViewport({ width: was });
}

/** `ask` as the thread read answers it. */
function threadOf(ask: InboxRow): AskRead {
  return {
    answers: [],
    ask,
    claimant: null,
    edits: [],
    followers: [],
    replies: [],
    route: null,
    route_status: null,
    route_holder: null,
    route_status_reason: null,
  };
}

test("refused own Retry in the Inbox: a kept hand-on whose card settles while its Retry is out is said by the ask's row as its one alert, and Pending changes has no alert", async () => {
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
  let threadA = a;
  const reads = [
    spyOn(api, "getInbox").mockResolvedValue([a, b]),
    spyOn(api, "getAsk").mockImplementation(async (id: string) =>
      threadOf(id === a.id ? threadA : b)
    ),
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
    threadA = answered;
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
      const alerts = screen
        .queryAllByRole("alert")
        .filter((each) => each.textContent?.includes(words) === true);
      expect(alerts).toHaveLength(1);
      return alerts;
    });
    expect(shortRow(a.id)).toContainElement(alert ?? null);
    expect(within(screen.getByTestId("pending-writes")).queryByRole("alert")).toBeNull();
  } finally {
    unmount();
    narrow();
    writes.clear();
    sent.mockRestore();
    for (const read of reads) read.mockRestore();
  }
});
