import { expect, spyOn, test } from "bun:test";
import { screen, waitFor, within } from "@testing-library/react";

import { api } from "../../api/client";
import { installInboxApiMocks, mockAskReads } from "./inbox-fixture";
import {
  inboxIssue,
  mockIssueReads,
  renderInbox,
  rowIds,
  setInboxViewport,
} from "./inbox-page-fixture";

installInboxApiMocks();

test("at 1024 px an opened item is shown in a column beside the Inbox list", async () => {
  const restoreWidth = setInboxViewport({ width: 1024 });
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
    expect(screen.getByTestId("inbox-list").closest("[hidden]")).toBeNull();
    const pane = await screen.findByTestId("inbox-pane");
    expect(within(pane).getByTestId("ask-ask-a")).toBeTruthy();
    expect(screen.queryByTestId("inbox-reading-view")).toBeNull();
  } finally {
    unmount();
    restoreWidth();
    for (const read of reads) read.mockRestore();
  }
});
