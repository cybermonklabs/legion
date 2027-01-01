import { beforeAll, expect, spyOn, test } from "bun:test";
import { act, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";

import { frameAndTasks } from "../../__tests__/frames";
import { ApiError, api } from "../../api/client";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { installInboxApiMocks, mockAskReads } from "./inbox-fixture";
import { inboxIssue, mockIssueReads, renderInbox, rowIds } from "./inbox-page-fixture";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

installInboxApiMocks();

test.each([
  { answer: "403", refusal: new ApiError(403, { code: "FORBIDDEN", error: "forbidden" }) },
  { answer: "404", refusal: new ApiError(404, { code: "NOT_FOUND", error: "not found" }) },
])(
  "a held row under the focus whose ask read answers $answer loses its words and goes",
  async ({ refusal }) => {
    const user = userEvent.setup();
    const askA = inboxIssue("ask-a", "CORE-1", "Ship it?");
    const askB = inboxIssue("ask-b", "CORE-2", "Ship the docs?");
    const getInbox = spyOn(api, "getInbox").mockResolvedValue([askA, askB]);
    const getAsk = mockAskReads([askA, askB]);
    const getIssue = mockIssueReads();
    const { queryClient, unmount } = renderInbox("/", { pane: false });
    try {
      const card = await screen.findByTestId("ask-ask-a");
      const draft = within(card).getByLabelText("Your answer");
      await user.click(draft);
      await user.paste("Ship it on Friday");

      const read = Promise.withResolvers<never>();
      getAsk.mockImplementation(() => read.promise);
      getInbox.mockResolvedValue([askB]);
      await act(async () => {
        await queryClient.refetchQueries({ queryKey: ["inbox"] });
      });
      expect(rowIds(), "while the ask read is out").toContain("ask-a");
      expect(within(screen.getByTestId("ask-ask-a")).getByLabelText("Your answer")).toHaveValue(
        "Ship it on Friday"
      );

      await act(async () => {
        read.reject(refusal);
        await frameAndTasks();
      });
      expect(rowIds(), "after the refusal").not.toContain("ask-a");
      expect(screen.queryByText("Ship it?")).toBeNull();
      expect(rowIds()).toContain("ask-b");
    } finally {
      unmount();
      getIssue.mockRestore();
      getAsk.mockRestore();
      getInbox.mockRestore();
    }
  }
);

test("a held row under the focus that the list only leaves out, and whose ask read still answers, stays with its words", async () => {
  const user = userEvent.setup();
  const askA = inboxIssue("ask-a", "CORE-1", "Ship it?");
  const askB = inboxIssue("ask-b", "CORE-2", "Ship the docs?");
  const getInbox = spyOn(api, "getInbox").mockResolvedValue([askA, askB]);
  const getAsk = mockAskReads([askA, askB]);
  const getIssue = mockIssueReads();
  const { queryClient, unmount } = renderInbox("/", { pane: false });
  try {
    const card = await screen.findByTestId("ask-ask-a");
    const draft = within(card).getByLabelText("Your answer");
    await user.click(draft);
    await user.paste("Ship it on Friday");
    const readsBefore = getAsk.mock.calls.length;

    getInbox.mockResolvedValue([askB]);
    await act(async () => {
      await queryClient.refetchQueries({ queryKey: ["inbox"] });
    });
    await waitFor(() => expect(getAsk.mock.calls.length).toBeGreaterThan(readsBefore));
    await act(async () => {
      await Promise.resolve();
    });
    expect(rowIds()).toContain("ask-a");
    const kept = within(screen.getByTestId("ask-ask-a")).getByLabelText("Your answer");
    expect(kept).toHaveValue("Ship it on Friday");
    expect(kept).toHaveFocus();
  } finally {
    unmount();
    getIssue.mockRestore();
    getAsk.mockRestore();
    getInbox.mockRestore();
  }
});

test("a row whose ask read was refused stays away when a list read from before the refusal lands after it, and after the Inbox mounts again on the same client", async () => {
  const user = userEvent.setup();
  const askA = inboxIssue("ask-a", "CORE-1", "Ship it?");
  const askB = inboxIssue("ask-b", "CORE-2", "Ship the docs?");
  const getInbox = spyOn(api, "getInbox").mockResolvedValue([askA, askB]);
  const getAsk = mockAskReads([askA, askB]);
  const readAsk = getAsk.getMockImplementation();
  const getIssue = mockIssueReads();
  const first = renderInbox("/", { pane: false });
  const { queryClient } = first;
  let unmount = first.unmount;
  try {
    const card = await screen.findByTestId("ask-ask-a");
    await user.click(within(card).getByLabelText("Your answer"));

    const refusal = Promise.withResolvers<never>();
    getAsk.mockImplementation((id: string) =>
      id === "ask-a" || readAsk === undefined ? refusal.promise : readAsk(id)
    );
    getInbox.mockResolvedValue([askB]);
    await act(async () => {
      await queryClient.refetchQueries({ queryKey: ["inbox"] });
    });
    expect(rowIds(), "while the ask read is out").toContain("ask-a");

    const earlier = Promise.withResolvers<Awaited<ReturnType<typeof api.getInbox>>>();
    getInbox.mockImplementation(() => earlier.promise);
    let older: Promise<void> = Promise.resolve();
    act(() => {
      older = queryClient.refetchQueries({ queryKey: ["inbox"] });
    });
    await act(async () => {
      refusal.reject(new ApiError(403, { code: "FORBIDDEN", error: "forbidden" }));
      await frameAndTasks();
    });
    expect(rowIds(), "after the refusal").not.toContain("ask-a");

    await act(async () => {
      earlier.resolve([askA, askB]);
      await older;
      await frameAndTasks();
    });
    expect(rowIds(), "a list read from before the refusal").not.toContain("ask-a");

    first.unmount();
    unmount = renderInbox("/", { client: queryClient, pane: false }).unmount;
    await screen.findByTestId("ask-ask-b");
    await act(async () => {
      await frameAndTasks();
    });
    expect(rowIds(), "the Inbox mounted again on the same client").not.toContain("ask-a");
    expect(rowIds()).toContain("ask-b");
  } finally {
    unmount();
    getIssue.mockRestore();
    getAsk.mockRestore();
    getInbox.mockRestore();
  }
});

test("a held row whose ask read is refused after the Inbox went away stays away when the Inbox mounts again and a list read from before the refusal lands", async () => {
  const user = userEvent.setup();
  const askA = inboxIssue("ask-a", "CORE-1", "Ship it?");
  const askB = inboxIssue("ask-b", "CORE-2", "Ship the docs?");
  const getInbox = spyOn(api, "getInbox").mockResolvedValue([askA, askB]);
  const getAsk = mockAskReads([askA, askB]);
  const readAsk = getAsk.getMockImplementation();
  const getIssue = mockIssueReads();
  const first = renderInbox("/", { pane: false });
  const { queryClient } = first;
  let unmount = first.unmount;
  try {
    const card = await screen.findByTestId("ask-ask-a");
    await user.click(within(card).getByLabelText("Your answer"));

    const refusal = Promise.withResolvers<never>();
    getAsk.mockImplementation((id: string) =>
      id === "ask-a" || readAsk === undefined ? refusal.promise : readAsk(id)
    );
    getInbox.mockResolvedValue([askB]);
    await act(async () => {
      await queryClient.refetchQueries({ queryKey: ["inbox"] });
    });
    expect(rowIds(), "while the ask read is out").toContain("ask-a");

    const earlier = Promise.withResolvers<Awaited<ReturnType<typeof api.getInbox>>>();
    getInbox.mockImplementation(() => earlier.promise);
    let older: Promise<void> = Promise.resolve();
    act(() => {
      older = queryClient.refetchQueries({ queryKey: ["inbox"] });
    });

    first.unmount();
    unmount = () => undefined;
    expect(rowIds(), "the Inbox is gone").toEqual([]);
    await act(async () => {
      refusal.reject(new ApiError(403, { code: "FORBIDDEN", error: "forbidden" }));
      await frameAndTasks();
    });

    unmount = renderInbox("/", { client: queryClient, pane: false }).unmount;
    await screen.findByTestId("ask-ask-b");
    await act(async () => {
      earlier.resolve([askA, askB]);
      await older;
      await frameAndTasks();
    });
    expect(rowIds(), "a list read from before the refusal, in the new mount").not.toContain(
      "ask-a"
    );
    expect(rowIds()).toContain("ask-b");
  } finally {
    unmount();
    getIssue.mockRestore();
    getAsk.mockRestore();
    getInbox.mockRestore();
  }
});
