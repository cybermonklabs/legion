/**
 * A decline Dispatch refuses after another write took its ask's row out of the Inbox while the
 * decline was out - a snooze in another tab, say. The row goes with the refusal, as a row a
 * refused write of the reader's leaves goes (`leftByReader` in `Inbox.tsx`), and the app's write
 * store keeps the decline with its note (`useHeldDecline`), so the note outlives the Inbox that
 * pressed it: the ask's card in a new Inbox shows the refusal and reopens Decline to answer on the
 * note, and Pending changes lists the decline, until the reader makes it again or gives it up.
 */
import { beforeAll, expect, spyOn, test } from "bun:test";
import type { QueryClient } from "@tanstack/react-query";
import { act, screen, waitFor, within } from "@testing-library/react";
import userEvent, { type UserEvent } from "@testing-library/user-event";

import { afterFrameAndTasks } from "../../__tests__/frames";
import { answerAskDeclines } from "../../__tests__/send-answers";
import { ApiError, api } from "../../api/client";
import type { Ask, AskRead, InboxRow } from "../../api/types";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { PendingWritesIndicator } from "../writes/PendingWritesIndicator";
import { AskCard } from "./AskCard";
import { installInboxApiMocks, mockAskReads } from "./inbox-fixture";
import {
  inboxIssue,
  mockIssueReads,
  renderInbox,
  rowIds,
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

const NOTE = "Not mine to say.";
const REFUSAL = "The note could not be saved.";
const DECLINE_LINE = "Decline of “Which approach?”";

/**
 * Dispatch lists the open question `ask-a` above `ask-b`, and holds each decline of `ask-a` until
 * the test refuses or lands it. `drop` has every read from then on leave `ask-a` out, as another
 * write's removal does, and `back` lists it again; a landed decline leaves it out for good.
 */
function declines() {
  const first = inboxIssue("ask-a", "CORE-1", "Which approach?");
  const second = inboxIssue("ask-b", "CORE-2", "Which format?");
  let served: InboxRow[] = [first, second];
  const attempts: ReturnType<typeof Promise.withResolvers<Ask>>[] = [];
  const declineAsk = answerAskDeclines().mockImplementation(() => {
    const attempt = Promise.withResolvers<Ask>();
    attempts.push(attempt);
    return attempt.promise;
  });
  const mocks = [
    spyOn(api, "getInbox").mockImplementation(async () => served),
    mockAskReads([first, second]),
    mockIssueReads(),
    declineAsk,
  ];
  const attempt = (index: number) => {
    const made = attempts[index];
    if (made === undefined) throw new Error(`no decline ${index} was made`);
    return made;
  };
  return {
    back: () => {
      served = [first, second];
    },
    declineAsk,
    first,
    drop: () => {
      served = [second];
    },
    land: async (index: number) => {
      served = [second];
      await act(async () => {
        // As the server hands a declined ask back: resolved, with its resolution.
        attempt(index).resolve({
          ...first,
          resolution: {
            actor: { id: "alice", kind: "user" },
            at: "2026-09-11T03:00:00Z",
            dispatch_words: "The person chose not to answer this question.",
            kind: "declined",
            reason: NOTE,
          },
          state: "resolved",
        });
        await attempt(index).promise;
      });
    },
    refuse: async (index: number) => {
      await act(async () => {
        attempt(index).reject(new ApiError(422, { code: "INVALID_NOTE", error: REFUSAL }));
        await attempt(index).promise.catch(() => undefined);
      });
    },
    restore: () => {
      for (const mock of mocks) mock.mockRestore();
    },
  };
}

async function settle(client: QueryClient) {
  await act(async () => {
    await client.invalidateQueries();
  });
  await waitFor(() => expect(client.isFetching()).toBe(0));
}

/** Opens Decline to answer from the actions of the card in `scope`, by default the reading
 *  column. */
async function openDecline(user: UserEvent, scope?: HTMLElement): Promise<HTMLElement> {
  const card = scope ?? (await screen.findByTestId("inbox-pane"));
  await user.click(await within(card).findByRole("button", { name: "More actions" }));
  await user.click(await screen.findByRole("menuitem", { name: "Decline to answer" }));
  return screen.getByRole("dialog", { name: "Decline to answer" });
}

/** The ask's read, as `GET /api/v1/asks/{id}` answers it before anyone answers. */
function askRead(ask: Ask): AskRead {
  return {
    answers: [],
    ask,
    claimant: null,
    edits: [],
    followers: [],
    replies: [],
    route: null,
    route_holder: null,
    route_status: null,
    route_status_reason: null,
  };
}

/**
 * Presses the open dialog's own decline button, whatever it reads, lets every frame and task run,
 * and answers what the button read at the press and how many declines were sent by then.
 */
async function pressDialogDecline(
  user: UserEvent,
  dialog: HTMLElement,
  list: ReturnType<typeof declines>
): Promise<{ readonly calls: number; readonly read: string | null }> {
  const press = within(dialog).getByRole("button", { name: /^Declin/ });
  const read = press.textContent;
  await user.click(press);
  await act(async () => {
    await afterFrameAndTasks();
  });
  return { calls: list.declineAsk.mock.calls.length, read };
}

/**
 * The reader declines `ask-a`, open in the reading column, with a note; another write takes the
 * row out of the Inbox while the decline is out, and Dispatch then refuses it. The row goes with
 * the refusal, and the column and the dialog with it.
 */
async function refusedAfterRowLeft(
  user: UserEvent,
  list: ReturnType<typeof declines>,
  client: QueryClient
) {
  await waitFor(() => expect(selectedIds()).toEqual(["ask-a"]));
  const dialog = await openDecline(user);
  await user.type(within(dialog).getByLabelText("Note (optional)"), NOTE);
  await user.click(within(dialog).getByRole("button", { name: "Decline to answer" }));
  await waitFor(() => expect(list.declineAsk).toHaveBeenCalledTimes(1));
  list.drop();
  await settle(client);
  await list.refuse(0);
  await waitFor(() => expect(client.isFetching()).toBe(0));
  await waitFor(() => expect(rowIds()).toEqual(["ask-b"]));
  expect(screen.queryByRole("dialog", { name: "Decline to answer" })).toBeNull();
}

/** Lists `ask-a` again and opens it in the reading column, which it answers. */
async function openAgain(
  user: UserEvent,
  list: ReturnType<typeof declines>,
  client: QueryClient
): Promise<HTMLElement> {
  list.back();
  await settle(client);
  await waitFor(() => expect(rowIds()).toEqual(["ask-a", "ask-b"]));
  await user.click(shortRow("ask-a"));
  await waitFor(() => expect(selectedIds()).toEqual(["ask-a"]));
  return screen.getByTestId("inbox-pane");
}

/** The line Pending changes draws for the refused decline. */
function pendingDecline(): HTMLElement {
  const line = within(screen.getByTestId("pending-writes"))
    .getByText(DECLINE_LINE, { exact: false })
    .closest<HTMLElement>("li");
  if (line === null) throw new Error("the decline has no line of its own in Pending changes");
  return line;
}

test("a decline refused after its row left keeps its refusal and note for the ask's card in a new Inbox", async () => {
  const user = userEvent.setup();
  const width = widenToReadingPane();
  const list = declines();
  let shown = renderInbox("/?item=ask-a");
  const client = shown.queryClient;
  try {
    await refusedAfterRowLeft(user, list, client);
    shown.unmount();
    shown = renderInbox("/", { client });
    list.back();
    await settle(client);
    await waitFor(() => expect(rowIds()).toEqual(["ask-a", "ask-b"]));
    expect(within(shortRow("ask-a")).getByText(REFUSAL)).toBeTruthy();
    await user.click(shortRow("ask-a"));
    await waitFor(() => expect(selectedIds()).toEqual(["ask-a"]));
    expect(within(screen.getByTestId("inbox-pane")).getByText(REFUSAL)).toBeTruthy();
    const dialog = await openDecline(user);
    expect(within(dialog).getByLabelText<HTMLTextAreaElement>("Note (optional)").value).toBe(NOTE);
    expect(within(dialog).getByRole("alert").textContent).toBe(REFUSAL);
  } finally {
    shown.unmount();
    width();
    list.restore();
  }
});

test("Pending changes lists a decline refused after its row left, with its Retry and Discard", async () => {
  const user = userEvent.setup();
  const width = widenToReadingPane();
  const list = declines();
  const { queryClient, unmount } = renderInbox("/?item=ask-a", {
    beside: <PendingWritesIndicator />,
  });
  try {
    await refusedAfterRowLeft(user, list, queryClient);
    const line = pendingDecline();
    expect(line.textContent).toContain(REFUSAL);
    expect(within(line).getByRole("button", { name: "Retry" })).toBeTruthy();
    expect(within(line).getByRole("button", { name: "Discard" })).toBeTruthy();
  } finally {
    unmount();
    width();
    list.restore();
  }
});

test.each([
  "Retry in Pending changes",
  "Discard in Pending changes",
  "Cancel in the card's dialog",
  "Decline to answer again in the card's dialog",
] as const)("%s ends a decline refused after its row left", async (ending) => {
  const user = userEvent.setup();
  const width = widenToReadingPane();
  const list = declines();
  const { queryClient, unmount } = renderInbox("/?item=ask-a", {
    beside: <PendingWritesIndicator />,
  });
  try {
    await refusedAfterRowLeft(user, list, queryClient);
    const line = pendingDecline();
    if (ending === "Retry in Pending changes" || ending === "Discard in Pending changes") {
      const retry = ending === "Retry in Pending changes";
      await user.click(within(line).getByRole("button", { name: retry ? "Retry" : "Discard" }));
      if (retry) {
        await waitFor(() => expect(list.declineAsk).toHaveBeenCalledTimes(2));
        expect(list.declineAsk.mock.calls[1]?.[1]).toEqual({ note: NOTE });
        await list.land(1);
      }
      await waitFor(() => expect(screen.queryByTestId("pending-writes")).toBeNull());
      if (retry) return;
      const pane = await openAgain(user, list, queryClient);
      expect(within(pane).queryByText(REFUSAL)).toBeNull();
      const dialog = await openDecline(user);
      expect(within(dialog).getByLabelText<HTMLTextAreaElement>("Note (optional)").value).toBe("");
      expect(within(dialog).queryByRole("alert")).toBeNull();
      return;
    }
    const pane = await openAgain(user, list, queryClient);
    const dialog = await openDecline(user);
    expect(within(dialog).getByLabelText<HTMLTextAreaElement>("Note (optional)").value).toBe(NOTE);
    if (ending === "Cancel in the card's dialog") {
      await user.click(within(dialog).getByRole("button", { name: "Cancel" }));
      await waitFor(() => expect(screen.queryByTestId("pending-writes")).toBeNull());
      expect(within(pane).queryByText(REFUSAL)).toBeNull();
      return;
    }
    await user.click(within(dialog).getByRole("button", { name: "Decline to answer" }));
    await waitFor(() => expect(list.declineAsk).toHaveBeenCalledTimes(2));
    expect(list.declineAsk.mock.calls[1]?.[1]).toEqual({ note: NOTE });
    await waitFor(() =>
      expect(screen.getByTestId("pending-writes").textContent).not.toContain(REFUSAL)
    );
    await list.land(1);
    await waitFor(() => expect(screen.queryByTestId("pending-writes")).toBeNull());
  } finally {
    unmount();
    width();
    list.restore();
  }
});

// Retry in Pending changes sends the kept decline from the store, which no card's write pressed:
// every card for the ask holds Decline to answer while it is out, as for the card's own press,
// since a second decline would reach Dispatch after the first closed the question.
test("Retry in Pending changes holds the dialog left open at the refusal, which sends no second decline", async () => {
  const user = userEvent.setup();
  const width = widenToReadingPane();
  const list = declines();
  const { queryClient, unmount } = renderInbox("/?item=ask-a", {
    beside: <PendingWritesIndicator />,
  });
  try {
    await waitFor(() => expect(selectedIds()).toEqual(["ask-a"]));
    const dialog = await openDecline(user);
    await user.type(within(dialog).getByLabelText("Note (optional)"), NOTE);
    await user.click(within(dialog).getByRole("button", { name: "Decline to answer" }));
    await waitFor(() => expect(list.declineAsk).toHaveBeenCalledTimes(1));
    await list.refuse(0);
    await settle(queryClient);
    expect(within(dialog).getByRole("alert").textContent).toBe(REFUSAL);
    await user.click(within(pendingDecline()).getByRole("button", { name: "Retry" }));
    await waitFor(() => expect(list.declineAsk).toHaveBeenCalledTimes(2));
    const pressed = await pressDialogDecline(user, dialog, list);
    expect(pressed.calls).toBe(2);
    expect(pressed.read).toBe("Declining…");
    expect(within(dialog).queryByRole("alert")).toBeNull();
    await list.land(1);
    await waitFor(() => expect(screen.queryByTestId("pending-writes")).toBeNull());
    expect(list.declineAsk).toHaveBeenCalledTimes(2);
  } finally {
    unmount();
    width();
    list.restore();
  }
});

test("while Retry in Pending changes is out, the ask's row says Declining… and a dialog opened then shows its note and holds its press", async () => {
  const user = userEvent.setup();
  const width = widenToReadingPane();
  const list = declines();
  const { queryClient, unmount } = renderInbox("/?item=ask-a", {
    beside: <PendingWritesIndicator />,
  });
  try {
    await refusedAfterRowLeft(user, list, queryClient);
    await user.click(within(pendingDecline()).getByRole("button", { name: "Retry" }));
    await waitFor(() => expect(list.declineAsk).toHaveBeenCalledTimes(2));
    list.back();
    await settle(queryClient);
    await waitFor(() => expect(rowIds()).toEqual(["ask-a", "ask-b"]));
    expect(within(shortRow("ask-a")).getByText("Declining…")).toBeTruthy();
    await user.click(shortRow("ask-a"));
    await waitFor(() => expect(selectedIds()).toEqual(["ask-a"]));
    const dialog = await openDecline(user);
    expect(within(dialog).getByLabelText<HTMLTextAreaElement>("Note (optional)").value).toBe(NOTE);
    const pressed = await pressDialogDecline(user, dialog, list);
    expect(pressed.calls).toBe(2);
    expect(pressed.read).toBe("Declining…");
    await list.land(1);
    await waitFor(() => expect(screen.queryByTestId("pending-writes")).toBeNull());
    expect(list.declineAsk).toHaveBeenCalledTimes(2);
  } finally {
    unmount();
    width();
    list.restore();
  }
});

test("on a card outside any Inbox, as the issue page draws it, Retry in Pending changes opens the dialog on the note and holds its press", async () => {
  const user = userEvent.setup();
  const width = widenToReadingPane();
  const list = declines();
  let shown = renderInbox("/?item=ask-a", { beside: <PendingWritesIndicator /> });
  const client = shown.queryClient;
  try {
    await refusedAfterRowLeft(user, list, client);
    shown.unmount();
    shown = renderInbox("/", {
      beside: (
        <>
          <PendingWritesIndicator />
          <section data-testid="issue-page-card">
            <AskCard
              ask={list.first}
              getAskThread={async () => askRead(list.first)}
              initialThread={askRead(list.first)}
            />
          </section>
        </>
      ),
      client,
    });
    const card = await screen.findByTestId("issue-page-card");
    await waitFor(() => expect(within(card).queryByText(REFUSAL)).not.toBeNull());
    await user.click(within(pendingDecline()).getByRole("button", { name: "Retry" }));
    await waitFor(() => expect(list.declineAsk).toHaveBeenCalledTimes(2));
    await waitFor(() => expect(within(card).queryByText(REFUSAL)).toBeNull());
    const dialog = await openDecline(user, card);
    expect(within(dialog).getByLabelText<HTMLTextAreaElement>("Note (optional)").value).toBe(NOTE);
    const pressed = await pressDialogDecline(user, dialog, list);
    expect(pressed.calls).toBe(2);
    expect(pressed.read).toBe("Declining…");
    await list.land(1);
    await waitFor(() => expect(screen.queryByTestId("pending-writes")).toBeNull());
    expect(list.declineAsk).toHaveBeenCalledTimes(2);
  } finally {
    shown.unmount();
    width();
    list.restore();
  }
});
