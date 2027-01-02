import { beforeAll, expect, spyOn, test } from "bun:test";
import { act, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";

import { frameAndTasks } from "../../__tests__/frames";
import { ApiError, api } from "../../api/client";
import { keepItemRefusals } from "../../api/item-refusals";
import { removeReaderReads } from "../../api/query-client";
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
      const draft = within(card).getByLabelText("Reply or answer");
      await user.click(draft);
      await user.paste("Ship it on Friday");

      const read = Promise.withResolvers<never>();
      getAsk.mockImplementation(() => read.promise);
      getInbox.mockResolvedValue([askB]);
      await act(async () => {
        await queryClient.refetchQueries({ queryKey: ["inbox"] });
      });
      expect(rowIds(), "while the ask read is out").toContain("ask-a");
      expect(within(screen.getByTestId("ask-ask-a")).getByLabelText("Reply or answer")).toHaveValue(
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
    const draft = within(card).getByLabelText("Reply or answer");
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
    const kept = within(screen.getByTestId("ask-ask-a")).getByLabelText("Reply or answer");
    expect(kept).toHaveValue("Ship it on Friday");
    expect(kept).toHaveFocus();
  } finally {
    unmount();
    getIssue.mockRestore();
    getAsk.mockRestore();
    getInbox.mockRestore();
  }
});

test("a row whose ask read was refused goes, and a list answer from before the refusal brings it back neither in this mount nor after the Inbox mounts again on the same client", async () => {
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
    await user.click(within(card).getByLabelText("Reply or answer"));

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
    const listsBefore = getInbox.mock.calls.length;
    getInbox.mockImplementation(async () =>
      getInbox.mock.calls.length === listsBefore + 1 ? earlier.promise : [askB]
    );
    let older: Promise<void> = Promise.resolve();
    act(() => {
      older = queryClient.refetchQueries({ queryKey: ["inbox"] });
    });
    await act(async () => {
      refusal.reject(new ApiError(403, { code: "FORBIDDEN", error: "forbidden" }));
      await frameAndTasks();
    });
    expect(rowIds(), "after the refusal").not.toContain("ask-a");
    await waitFor(() =>
      expect(getInbox.mock.calls.length, "the list is read again").toBe(listsBefore + 2)
    );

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

test("a held row whose ask read is refused after the Inbox went away stays away when the Inbox mounts again, and the list read that was out at the leave lands nothing", async () => {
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
    await user.click(within(card).getByLabelText("Reply or answer"));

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
    const listsBefore = getInbox.mock.calls.length;
    getInbox.mockImplementation(async () =>
      getInbox.mock.calls.length === listsBefore + 1 ? earlier.promise : [askB]
    );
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
    await waitFor(() =>
      expect(getInbox.mock.calls.length, "the new mount reads the list").toBe(listsBefore + 2)
    );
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

async function refuseHeldAsk(user: ReturnType<typeof userEvent.setup>) {
  const askA = inboxIssue("ask-a", "CORE-1", "Ship it?");
  const askB = inboxIssue("ask-b", "CORE-2", "Ship the docs?");
  const getInbox = spyOn(api, "getInbox").mockResolvedValue([askA, askB]);
  const getAsk = mockAskReads([askA, askB]);
  const readAsk = getAsk.getMockImplementation();
  const getIssue = mockIssueReads();
  const first = renderInbox("/", { pane: false });
  const card = await screen.findByTestId("ask-ask-a");
  await user.click(within(card).getByLabelText("Reply or answer"));
  const refusal = Promise.withResolvers<never>();
  refusal.promise.catch(() => undefined);
  getAsk.mockImplementation((id: string) =>
    id === "ask-a" || readAsk === undefined ? refusal.promise : readAsk(id)
  );
  getInbox.mockResolvedValue([askB]);
  await act(async () => {
    await first.queryClient.refetchQueries({ queryKey: ["inbox"] });
  });
  expect(rowIds(), "while the ask read is out").toContain("ask-a");
  await act(async () => {
    refusal.reject(new ApiError(403, { code: "FORBIDDEN", error: "forbidden" }));
    await frameAndTasks();
  });
  expect(rowIds(), "after the refusal").not.toContain("ask-a");
  return {
    askA,
    askB,
    first,
    getAsk,
    getInbox,
    readAsk,
    restore: () => {
      getIssue.mockRestore();
      getAsk.mockRestore();
      getInbox.mockRestore();
    },
  };
}

test("a row withdrawn by a refusal is drawn again from a fresh list read alone when access comes back, in this mount and after the Inbox mounts again", async () => {
  const user = userEvent.setup();
  const refused = await refuseHeldAsk(user);
  const { askA, askB, first, getAsk, getInbox } = refused;
  let unmount = first.unmount;
  try {
    getAsk.mockImplementation((id: string) =>
      id === "ask-a"
        ? new Promise<never>(() => undefined)
        : (refused.readAsk?.(id) ?? Promise.reject(new Error("no read")))
    );
    getInbox.mockResolvedValue([askA, askB]);
    await act(async () => {
      await first.queryClient.refetchQueries({ queryKey: ["inbox"] });
      await frameAndTasks();
    });
    expect(rowIds(), "a fresh list read in this mount").toContain("ask-a");
    first.unmount();
    unmount = renderInbox("/", { client: first.queryClient, pane: false }).unmount;
    await screen.findByTestId("ask-ask-a");
    expect(rowIds(), "after the Inbox mounts again").toContain("ask-a");
  } finally {
    unmount();
    refused.restore();
  }
});

test("after another person signs in on the same tab, the register and the Inbox's lists hold nothing of the one before, and the new reader sees the row", async () => {
  const user = userEvent.setup();
  const refused = await refuseHeldAsk(user);
  const { askA, askB, first, getAsk, getInbox } = refused;
  let unmount = first.unmount;
  try {
    first.unmount();
    unmount = () => undefined;
    act(() => removeReaderReads(first.queryClient));
    expect(keepItemRefusals(first.queryClient).refused("ask:ask-a"), "the register").toBe(false);
    expect(first.queryClient.getQueryData(["inbox"]), "the list").toBeUndefined();
    getAsk.mockImplementation((id: string) =>
      refused.readAsk === undefined ? Promise.reject(new Error("no read")) : refused.readAsk(id)
    );
    getInbox.mockResolvedValue([askA, askB]);
    unmount = renderInbox("/", { client: first.queryClient, pane: false }).unmount;
    await screen.findByTestId("ask-ask-a");
    expect(rowIds()).toContain("ask-b");
  } finally {
    unmount();
    refused.restore();
  }
});
