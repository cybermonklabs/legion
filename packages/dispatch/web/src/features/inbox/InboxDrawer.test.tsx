import { beforeAll, expect, spyOn, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { useState } from "react";
import { MemoryRouter, useLocation } from "react-router-dom";

import { pickIn } from "../../__tests__/issue-picks";
import { answerAskAnswers, answerAskSnoozes } from "../../__tests__/send-answers";
import { api } from "../../api/client";
import type { InboxRow } from "../../api/types";
import { focusOwnStop } from "../../components/focus-place";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { KeymapProvider } from "../shell/KeymapProvider";
import { appKeymap, DIALOG_SCOPE, useKeymap, useKeymapScope } from "../shell/keymap";
import { dialogOpen } from "../shell/useDialog";
import { InboxDrawer } from "./InboxDrawer";
import { installInboxApiMocks, issueAsk, mockAskReads } from "./inbox-fixture";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

installInboxApiMocks();

function Harness() {
  const [open, setOpen] = useState(false);
  return (
    <>
      <button onClick={() => setOpen(true)} type="button">
        Open inbox
      </button>
      <InboxDrawer onClose={() => setOpen(false)} open={open} />
    </>
  );
}

function LocationProbe() {
  return <output data-testid="location">{useLocation().search}</output>;
}

function renderDrawer() {
  const queryClient = new QueryClient({
    defaultOptions: { mutations: { retry: false }, queries: { retry: false } },
  });
  return render(
    <MemoryRouter>
      <QueryClientProvider client={queryClient}>
        <KeymapProvider>
          <LocationProbe />
          <Harness />
        </KeymapProvider>
      </QueryClientProvider>
    </MemoryRouter>
  );
}

test("opens over the triggering control, moves initial focus to Close, and returns it on close", async () => {
  const user = userEvent.setup();
  const getInbox = spyOn(api, "getInbox").mockResolvedValue([issueAsk()]);
  const getAsk = mockAskReads([issueAsk()]);
  const view = renderDrawer();
  try {
    const opener = screen.getByRole("button", { name: "Open inbox" });
    opener.focus();
    await user.click(opener);

    const dialog = await screen.findByRole("dialog", { name: "Inbox" });
    const closeButton = within(dialog).getByRole("button", { name: "Close" });
    await waitFor(() => expect(closeButton).toHaveFocus());

    await user.click(closeButton);
    await waitFor(() =>
      expect(screen.queryByRole("dialog", { name: "Inbox" })).not.toBeInTheDocument()
    );
    expect(opener).toHaveFocus();
  } finally {
    view.unmount();
    getAsk.mockRestore();
    getInbox.mockRestore();
  }
});

test("picking an assignee inside the drawer lists that person there, writes nothing to the address, and leaves the drawer open", async () => {
  const user = userEvent.setup();
  const mine = issueAsk();
  const bobs = issueAsk({
    id: "ask-bob",
    issue: { assignee: "bob", key: "CORE-2", title: "Bob's issue" },
    issue_key: "CORE-2",
    question: "Bob's question?",
  });
  const rows = [mine, bobs];
  const getInbox = spyOn(api, "getInbox").mockResolvedValue(rows);
  const getAsk = mockAskReads(rows);
  const listUsers = spyOn(api, "listUsers").mockResolvedValue([
    { login: "alice" },
    { login: "bob" },
  ]);
  const view = renderDrawer();
  try {
    await user.click(screen.getByRole("button", { name: "Open inbox" }));
    const dialog = await screen.findByRole("dialog", { name: "Inbox" });
    await within(dialog).findByText("Which approach?");
    expect(within(dialog).queryByText("Bob's question?")).not.toBeInTheDocument();

    await user.click(within(dialog).getByRole("button", { name: "Filter" }));
    await user.click(
      within(await screen.findByRole("dialog", { name: "Filter" })).getByRole("button", {
        name: "Filter by assignee",
      })
    );
    const listbox = await screen.findByRole("listbox", { name: "Assignee options" });
    await user.click(await within(listbox).findByRole("option", { name: /bob/ }));

    await within(dialog).findByText("Bob's question?");
    expect(screen.getByTestId("location").textContent).toBe("");
    expect(screen.getByRole("dialog", { name: "Inbox" })).toBe(dialog);
  } finally {
    view.unmount();
    getAsk.mockRestore();
    getInbox.mockRestore();
    listUsers.mockRestore();
  }
});

test("Snooze inside the drawer folds the row into Snoozed, same as the Inbox page", async () => {
  const user = userEvent.setup();
  let served: InboxRow[] = [issueAsk()];
  const getInbox = spyOn(api, "getInbox").mockImplementation(async () => served);
  const snoozeAsk = answerAskSnoozes().mockImplementation(async (id, { snoozed_until: until }) => {
    served = served.map((row) => (row.id === id ? { ...row, snoozed_until: until } : row));
    return { snoozed_until: until };
  });
  const getAsk = mockAskReads([issueAsk()]);
  const view = renderDrawer();
  try {
    await user.click(screen.getByRole("button", { name: "Open inbox" }));
    const dialog = await screen.findByRole("dialog", { name: "Inbox" });
    await within(dialog).findByText("Which approach?");

    const row = within(dialog).getByTestId("ask-ask-a").closest<HTMLElement>("[data-inbox-row]");
    if (row === null) throw new Error("ask-a row missing");
    await pickIn(
      user,
      () => within(row).getByLabelText("Snooze CORE-1: Which approach?"),
      "Tomorrow"
    );

    await waitFor(() =>
      expect(within(dialog).queryByText("Which approach?")).not.toBeInTheDocument()
    );
    expect(snoozeAsk).toHaveBeenCalledTimes(1);
  } finally {
    view.unmount();
    getAsk.mockRestore();
    getInbox.mockRestore();
    snoozeAsk.mockRestore();
  }
});

test("Answering an ask inside the drawer submits and removes it from the list, same as the Inbox page", async () => {
  const user = userEvent.setup();
  const withOptions = issueAsk({ options: [{ label: "Ship" }, { label: "Hold" }] });
  let served = [withOptions];
  const getInbox = spyOn(api, "getInbox").mockImplementation(async () => served);
  const getAsk = mockAskReads([withOptions]);
  const answerAsk = answerAskAnswers().mockImplementation(async () => {
    served = [];
    return {
      ...withOptions,
      answer: { at: "2026-09-11T03:00:00Z", selected: ["Ship"], text: "", user: "alice" },
      state: "answered",
    };
  });
  const view = renderDrawer();
  try {
    await user.click(screen.getByRole("button", { name: "Open inbox" }));
    const dialog = await screen.findByRole("dialog", { name: "Inbox" });
    const card = await within(dialog).findByTestId("ask-ask-a");
    await user.click(await within(card).findByRole("radio", { name: "Ship" }));
    await user.click(within(card).getByRole("button", { name: "Answer" }));

    await waitFor(() => expect(within(dialog).queryByTestId("ask-ask-a")).not.toBeInTheDocument());
    expect(answerAsk).toHaveBeenCalledTimes(1);
  } finally {
    view.unmount();
    answerAsk.mockRestore();
    getAsk.mockRestore();
    getInbox.mockRestore();
  }
});

test("Escape with a row focused backs out of the row first; only a second Escape closes the drawer", async () => {
  const user = userEvent.setup();
  const getInbox = spyOn(api, "getInbox").mockResolvedValue([issueAsk()]);
  const getAsk = mockAskReads([issueAsk()]);
  const view = renderDrawer();
  try {
    await user.click(screen.getByRole("button", { name: "Open inbox" }));
    const dialog = await screen.findByRole("dialog", { name: "Inbox" });
    const row = (await within(dialog).findByTestId("ask-ask-a")).closest<HTMLElement>(
      "[data-inbox-row]"
    );
    if (row === null) throw new Error("ask-a row missing");
    row.focus();
    expect(row).toHaveFocus();

    await user.keyboard("{Escape}");
    expect(screen.queryByRole("dialog", { name: "Inbox" })).not.toBeNull();
    expect(document.activeElement).not.toBe(row);

    await user.keyboard("{Escape}");
    await waitFor(() =>
      expect(screen.queryByRole("dialog", { name: "Inbox" })).not.toBeInTheDocument()
    );
  } finally {
    view.unmount();
    getAsk.mockRestore();
    getInbox.mockRestore();
  }
});

test("at 1440 px the drawer is still today's Inbox: the card in the row, no reading pane", async () => {
  const user = userEvent.setup();
  const window_ = window as unknown as {
    happyDOM: { setViewport(size: { width: number }): void };
    innerWidth: number;
  };
  const was = window_.innerWidth;
  window_.happyDOM.setViewport({ width: 1440 });
  const getInbox = spyOn(api, "getInbox").mockResolvedValue([issueAsk()]);
  const getAsk = mockAskReads([issueAsk()]);
  const view = renderDrawer();
  try {
    await user.click(screen.getByRole("button", { name: "Open inbox" }));
    const dialog = await screen.findByRole("dialog", { name: "Inbox" });
    const card = await within(dialog).findByTestId("ask-ask-a");

    expect(card.closest("[data-inbox-row]")?.getAttribute("data-inbox-row")).toBe("ask-a");
    expect(screen.queryByTestId("inbox-pane")).not.toBeInTheDocument();
    expect(document.querySelector("[data-inbox-selected]")).toBeNull();
    expect(screen.getByTestId("location").textContent).toBe("");
  } finally {
    view.unmount();
    window_.happyDOM.setViewport({ width: was });
    getAsk.mockRestore();
    getInbox.mockRestore();
  }
});

function bindingApplies(scope: string, id: string): boolean {
  return appKeymap
    .describe()
    .some((entry) => entry.scope === scope && entry.id === id && entry.enabled);
}

test("on a phone, the drawer holds no two bindings of a key that act at once, and Escape goes back to the row", async () => {
  const user = userEvent.setup();
  const window_ = window as unknown as {
    happyDOM: { setViewport(size: { width: number }): void };
    innerWidth: number;
  };
  const was = window_.innerWidth;
  window_.happyDOM.setViewport({ width: 390 });
  const ask = issueAsk({ options: [{ label: "Ship" }, { label: "Hold" }] });
  const getInbox = spyOn(api, "getInbox").mockResolvedValue([ask]);
  const getAsk = mockAskReads([ask]);
  const view = renderDrawer();
  try {
    await user.click(screen.getByRole("button", { name: "Open inbox" }));
    const dialog = await screen.findByRole("dialog", { name: "Inbox" });
    const card = await within(dialog).findByTestId("ask-ask-a");
    const row = card.closest<HTMLElement>("[data-inbox-row]");
    if (row === null) throw new Error("the card is drawn in no row");
    const ship = await within(card).findByRole("radio", { name: "Ship" });

    act(() => row.focus());
    expect(appKeymap.conflicts()).toEqual([]);
    expect(bindingApplies(DIALOG_SCOPE, "rewrite")).toBe(true);

    act(() => ship.focus());
    expect(appKeymap.conflicts()).toEqual([]);
    expect(bindingApplies(DIALOG_SCOPE, "rewrite")).toBe(true);
    expect(bindingApplies(DIALOG_SCOPE, "back")).toBe(true);

    expect(within(card).getByRole("button", { name: "Ask back" })).toBeTruthy();
    await user.click(ship);
    expect(within(card).getByRole("button", { name: "Answer" })).toBeTruthy();

    act(() => ship.focus());
    await user.keyboard("b");
    expect(within(card).getByText("Write something first.")).toBeTruthy();
    expect(within(card).getByRole("button", { name: "Answer" })).toBeTruthy();
    expect(appKeymap.conflicts()).toEqual([]);
    expect(bindingApplies(DIALOG_SCOPE, "back")).toBe(true);

    await user.keyboard("{Escape}");
    expect(row).toHaveFocus();
    expect(screen.getByRole("dialog", { name: "Inbox" })).toBe(dialog);
  } finally {
    view.unmount();
    window_.happyDOM.setViewport({ width: was });
    getAsk.mockRestore();
    getInbox.mockRestore();
  }
});

test("in the drawer, a card's Decline dialog takes Escape before the list's way back to the row", async () => {
  const user = userEvent.setup();
  const window_ = window as unknown as {
    happyDOM: { setViewport(size: { width: number }): void };
    innerWidth: number;
  };
  const was = window_.innerWidth;
  window_.happyDOM.setViewport({ width: 390 });
  const ask = issueAsk({ options: [{ label: "Ship" }, { label: "Hold" }] });
  const getInbox = spyOn(api, "getInbox").mockResolvedValue([ask]);
  const getAsk = mockAskReads([ask]);
  const view = renderDrawer();
  try {
    await user.click(screen.getByRole("button", { name: "Open inbox" }));
    const drawer = await screen.findByRole("dialog", { name: "Inbox" });
    const card = await within(drawer).findByTestId("ask-ask-a");
    const ship = await within(card).findByRole("radio", { name: "Ship" });

    act(() => ship.focus());
    await user.keyboard("n");
    const decline = await screen.findByRole("dialog", { name: "Decline to answer" });
    const note = within(decline).getByLabelText("Note (optional)");
    await waitFor(() => expect(note).toHaveFocus());
    expect(appKeymap.conflicts()).toEqual([]);
    expect(bindingApplies(DIALOG_SCOPE, "back")).toBe(false);
    expect(bindingApplies(DIALOG_SCOPE, "rewrite")).toBe(false);

    act(() => within(decline).getByRole("button", { name: "Cancel" }).focus());
    expect(appKeymap.conflicts()).toEqual([]);
    expect(bindingApplies(DIALOG_SCOPE, "next")).toBe(false);

    await user.keyboard("{Escape}");
    await waitFor(() =>
      expect(screen.queryByRole("dialog", { name: "Decline to answer" })).not.toBeInTheDocument()
    );
    expect(screen.getByRole("dialog", { name: "Inbox" })).toBe(drawer);
    expect(within(drawer).getByTestId("ask-ask-a")).toBeTruthy();
  } finally {
    view.unmount();
    window_.happyDOM.setViewport({ width: was });
    getAsk.mockRestore();
    getInbox.mockRestore();
  }
});

test("in the drawer, n declines the question in hand, and with none in hand writes a new message", async () => {
  const user = userEvent.setup();
  const window_ = window as unknown as {
    happyDOM: { setViewport(size: { width: number }): void };
    innerWidth: number;
  };
  const was = window_.innerWidth;
  window_.happyDOM.setViewport({ width: 390 });
  const ask = issueAsk({ options: [{ label: "Ship" }, { label: "Hold" }] });
  const getInbox = spyOn(api, "getInbox").mockResolvedValue([ask]);
  const getAsk = mockAskReads([ask]);
  let view = renderDrawer();
  try {
    await user.click(screen.getByRole("button", { name: "Open inbox" }));
    const drawer = await screen.findByRole("dialog", { name: "Inbox" });
    const card = await within(drawer).findByTestId("ask-ask-a");
    const row = card.closest<HTMLElement>("[data-inbox-row]");
    if (row === null) throw new Error("the card is drawn in no row");

    act(() => row.focus());
    expect(appKeymap.conflicts()).toEqual([]);
    expect(bindingApplies(DIALOG_SCOPE, "decline")).toBe(true);
    expect(bindingApplies(DIALOG_SCOPE, "compose")).toBe(false);
    await user.keyboard("n");
    expect(await screen.findByRole("dialog", { name: "Decline to answer" })).toBeTruthy();
    expect(screen.queryByTestId("compose-dialog")).not.toBeInTheDocument();
    view.unmount();

    getInbox.mockResolvedValue([]);
    view = renderDrawer();
    await user.click(screen.getByRole("button", { name: "Open inbox" }));
    await screen.findByRole("dialog", { name: "Inbox" });
    await waitFor(() => expect(getInbox).toHaveBeenCalledTimes(2));
    expect(screen.queryByTestId("ask-ask-a")).not.toBeInTheDocument();
    expect(appKeymap.conflicts()).toEqual([]);
    expect(bindingApplies(DIALOG_SCOPE, "compose")).toBe(true);
    await user.keyboard("n");
    expect(await screen.findByTestId("compose-dialog")).toBeTruthy();
    expect(screen.queryByRole("dialog", { name: "Decline to answer" })).not.toBeInTheDocument();
  } finally {
    view.unmount();
    window_.happyDOM.setViewport({ width: was });
    getAsk.mockRestore();
    getInbox.mockRestore();
  }
});

function PageKeyHarness({ pressed }: { pressed: () => void }) {
  const [open, setOpen] = useState(false);
  useKeymapScope("issue");
  useKeymap("issue", [
    {
      effect: "moves nothing",
      id: "inbox.drawer.page-key",
      keys: "g",
      label: "A key of the page",
      palette: false,
      run: pressed,
    },
  ]);
  return (
    <>
      <button onClick={() => setOpen(true)} type="button">
        Open inbox
      </button>
      <InboxDrawer onClose={() => setOpen(false)} open={open} />
    </>
  );
}

test("while the drawer is open it stands in the register and the page keys are held", async () => {
  const user = userEvent.setup();
  const getInbox = spyOn(api, "getInbox").mockResolvedValue([issueAsk()]);
  const getAsk = mockAskReads([issueAsk()]);
  let pressed = 0;
  const queryClient = new QueryClient({
    defaultOptions: { mutations: { retry: false }, queries: { retry: false } },
  });
  const view = render(
    <MemoryRouter>
      <QueryClientProvider client={queryClient}>
        <KeymapProvider>
          <PageKeyHarness
            pressed={() => {
              pressed += 1;
            }}
          />
        </KeymapProvider>
      </QueryClientProvider>
    </MemoryRouter>
  );
  try {
    const opener = screen.getByRole("button", { name: "Open inbox" });
    expect(dialogOpen()).toBe(false);
    await user.keyboard("g");
    expect(pressed, "the key of the page does not run while the drawer is closed").toBe(1);

    await user.click(opener);
    await screen.findByRole("dialog", { name: "Inbox" });
    await waitFor(() => expect(dialogOpen()).toBe(true));

    await user.keyboard("g");
    expect(pressed, "the key of the page ran while the drawer was open").toBe(1);

    await user.keyboard("{Escape}");
    await waitFor(() =>
      expect(screen.queryByRole("dialog", { name: "Inbox" })).not.toBeInTheDocument()
    );
    await waitFor(() => expect(dialogOpen()).toBe(false));
    expect(opener).toHaveFocus();

    await user.keyboard("g");
    expect(pressed, "the key of the page stayed held after the drawer closed").toBe(2);
  } finally {
    view.unmount();
    getAsk.mockRestore();
    getInbox.mockRestore();
  }
});

test("the drawer still reads as a modal dialog to the rest of the page", async () => {
  const user = userEvent.setup();
  const getInbox = spyOn(api, "getInbox").mockResolvedValue([issueAsk()]);
  const getAsk = mockAskReads([issueAsk()]);
  const view = renderDrawer();
  try {
    await user.click(screen.getByRole("button", { name: "Open inbox" }));
    const dialog = await screen.findByRole("dialog", { name: "Inbox" });

    expect(dialog.getAttribute("aria-modal"), "the dismissed list looks for aria-modal").toBe(
      "true"
    );
    expect(dialog.closest('[role="dialog"][aria-modal="true"]')).toBe(dialog);
    expect(dialog.getAttribute("data-testid")).toBe("inbox-drawer");
    act(() => focusOwnStop(dialog));
    expect(dialog, "the dismissed list parks the focus on the drawer itself").toHaveFocus();
  } finally {
    view.unmount();
    getAsk.mockRestore();
    getInbox.mockRestore();
  }
});

test("the selection bar of the drawer stands between the edges of the drawer", async () => {
  const user = userEvent.setup();
  const getInbox = spyOn(api, "getInbox").mockResolvedValue([issueAsk()]);
  const getAsk = mockAskReads([issueAsk()]);
  const view = renderDrawer();
  try {
    await user.click(screen.getByRole("button", { name: "Open inbox" }));
    const dialog = await screen.findByRole("dialog", { name: "Inbox" });
    await user.click(await within(dialog).findByRole("checkbox", { name: /^Select / }));
    const bar = await within(dialog).findByRole("toolbar", { name: "Selected rows" });
    expect(bar.style.getPropertyValue("--column-start")).toMatch(/px$/);
    expect(bar.style.getPropertyValue("--column-end")).toMatch(/px$/);
  } finally {
    view.unmount();
    getAsk.mockRestore();
    getInbox.mockRestore();
  }
});
