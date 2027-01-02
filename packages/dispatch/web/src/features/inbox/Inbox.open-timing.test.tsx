import { beforeAll, expect, spyOn, test } from "bun:test";
import { act, screen, waitFor } from "@testing-library/react";

import { jump, onFakeClock } from "../../__tests__/fake-clock";
import { spyOnRum } from "../../__tests__/first-screen-timing";
import { api } from "../../api/client";
import * as browserTimings from "../../lib/browser-timings";
import { PRESS_LIMIT_MS, TIMING_MARK } from "../../lib/timing-contract";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { installInboxApiMocks, mockAskReads } from "./inbox-fixture";
import {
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

test("a trusted click that opens a row beside the list keeps the open's timing past the commit that opens it, so the open is reported", async () => {
  const askA = inboxIssue("ask-a", "CORE-1", "Ship it?");
  const askB = inboxIssue("ask-b", "CORE-2", "Ship the docs?");
  const restoreViewport = widenToReadingPane();
  const getInbox = spyOn(api, "getInbox").mockResolvedValue([askA, askB]);
  const getAsk = mockAskReads([askA, askB]);
  const getIssue = mockIssueReads();
  const rum = spyOnRum("navigation");
  const originalURL = location.href;
  const hidden = Object.getOwnPropertyDescriptor(document, "hidden");
  Object.defineProperty(document, "hidden", { configurable: true, value: false });
  const { unmount } = renderInbox("/", { main: true });
  try {
    await screen.findByTestId("inbox-pane");
    await waitFor(() => expect(selectedIds()).toEqual(["ask-a"]));
    history.replaceState(null, "", "/");
    browserTimings.startBrowserVisit("/", "/", "inbox", undefined);
    await onFakeClock(async () => {
      const press = new MouseEvent("click", { bubbles: true, button: 0, cancelable: true });
      Object.defineProperty(press, "isTrusted", { value: true });
      act(() => {
        shortRow("ask-b").dispatchEvent(press);
      });
      await jump(0);
      expect(selectedIds()).toEqual(["ask-b"]);
      await jump(PRESS_LIMIT_MS);
    });
    expect(rum.mark.mock.calls.map(([name]) => name)).toContain(TIMING_MARK.inboxOpen);
  } finally {
    unmount();
    browserTimings.identifyBrowserUser(undefined);
    history.replaceState(null, "", originalURL);
    if (hidden === undefined) Reflect.deleteProperty(document, "hidden");
    else Object.defineProperty(document, "hidden", hidden);
    rum.mockRestore();
    getIssue.mockRestore();
    getAsk.mockRestore();
    getInbox.mockRestore();
    restoreViewport();
  }
});
