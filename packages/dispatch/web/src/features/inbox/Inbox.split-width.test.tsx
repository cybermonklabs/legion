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
