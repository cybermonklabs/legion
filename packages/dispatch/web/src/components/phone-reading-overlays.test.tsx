import { expect, test } from "bun:test";
import { Dialog, DialogPopup } from "@legion/design/components/Dialog";
import { KeymapProvider } from "@legion/design/shell/KeymapProvider";
import { MOD_KEY_LABEL, useKeymap } from "@legion/design/shell/keymap";
import { pressAsInputMethod } from "@legion/design/testing/input-method-keys";
import { QueryClientProvider } from "@tanstack/react-query";
// biome-ignore lint/style/noRestrictedImports: the outside pointerdown and IME events have no complete user-event press.
import { act, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { useRef, useState } from "react";
import { MemoryRouter } from "react-router-dom";
import { signedInClient } from "../__tests__/reloaded-write";
import { answerAskSnoozes } from "../__tests__/send-answers";
import { ApiError } from "../api/client";
import { inboxQuery } from "../api/queries";
import type { AskSnooze } from "../api/types";
import { SnoozeWrites } from "../features/inbox/ask-snooze-fixture";
import { issueAsk } from "../features/inbox/inbox-fixture";
import { type PhoneMore, PhoneReadingView } from "../features/inbox/PhoneReadingView";
import { PaneHead } from "../features/inbox/reading-view-slots";
import { SnoozeControl } from "../features/inbox/SnoozeControl";
import { writesOf } from "../features/writes/write-store";

function MoreOnAPage() {
  const [asking, setAsking] = useState(false);
  const [searching, setSearching] = useState(false);
  const more = useRef<PhoneMore | null>(null);
  const row = issueAsk();
  useKeymap("global", [
    {
      effect: "moves the reader",
      id: "search",
      inEditable: true,
      keys: "$mod+k",
      label: "Search",
      run: () => setSearching(true),
    },
  ]);
  return (
    <>
      <button type="button">Outside</button>
      <PhoneReadingView
        itemControlsHost={null}
        more={more}
        onBack={() => {}}
        row={{ kind: "ask", ask: row }}
        selectionShown={false}
        steps={{ next: undefined, previous: undefined }}
        viewRef={() => {}}
      >
        <PaneHead>
          <input aria-label="More words" />
          <SnoozeControl askId={row.id} label="CORE-1" snoozedUntil={null} />
          <button type="button" onClick={() => setAsking(true)}>
            Request changes
          </button>
          <Dialog open={asking} onOpenChange={setAsking}>
            <DialogPopup aria-label="Request changes">
              <input aria-label="Request changes words" />
            </DialogPopup>
          </Dialog>
        </PaneHead>
        <div data-testid="inbox-pane-scroller">
          <p>Reading body</p>
        </div>
      </PhoneReadingView>
      <Dialog open={searching} onOpenChange={setSearching}>
        <DialogPopup aria-label="Search">
          <input aria-label="Search words" />
        </DialogPopup>
      </Dialog>
    </>
  );
}

function drawMore() {
  const client = signedInClient();
  client.setQueryData(inboxQuery().queryKey, [issueAsk()]);
  const view = render(
    <MemoryRouter>
      <QueryClientProvider client={client}>
        <KeymapProvider>
          <SnoozeWrites>
            <MoreOnAPage />
          </SnoozeWrites>
        </KeymapProvider>
      </QueryClientProvider>
    </MemoryRouter>
  );
  return {
    view,
    client,
    close: () => {
      view.unmount();
      writesOf(client).clear();
      client.clear();
    },
  };
}

test("an Escape that ends an IME composition, marked or sent with keyCode 229, leaves PhoneReadingView More open", async () => {
  const user = userEvent.setup();
  const view = drawMore();
  const behind: KeyboardEvent[] = [];
  const hearBehind = (event: KeyboardEvent) => behind.push(event);
  window.addEventListener("keydown", hearBehind);
  try {
    const trigger = screen.getByRole("button", { name: "More" });
    await user.click(trigger);
    const field = screen.getByRole("textbox", { name: "More words" });
    await user.click(field);
    pressAsInputMethod(field, "Escape", {
      beforePlain: () => {
        expect(screen.getByRole("dialog", { name: "More" })).toBeVisible();
        expect(field).toHaveFocus();
        expect(behind).toHaveLength(2);
      },
    });
    expect(screen.queryByRole("dialog", { name: "More" })).toBeNull();
    expect(trigger).toHaveFocus();
    expect(behind).toHaveLength(2);
  } finally {
    window.removeEventListener("keydown", hearBehind);
    view.close();
  }
});

test("a press in More's real portalled Snooze list keeps More open and an outside press after list closure closes More", async () => {
  const user = userEvent.setup();
  const view = drawMore();
  try {
    await user.click(screen.getByRole("button", { name: "More" }));
    const more = screen.getByRole("dialog", { name: "More" });
    await user.click(screen.getByRole("button", { name: "Snooze CORE-1" }));
    const search = screen.getByRole("combobox", { name: "Search snooze times" });
    expect(more.contains(search)).toBe(false);
    await user.click(search);
    expect(more).toBeVisible();
    await user.keyboard("{Escape}");
    expect(screen.queryByRole("combobox", { name: "Search snooze times" })).toBeNull();
    expect(screen.getByRole("button", { name: "Snooze CORE-1" })).toHaveFocus();
    expect(more).toBeVisible();
    fireEvent.pointerDown(screen.getByRole("button", { name: "Outside" }));
    expect(screen.queryByRole("dialog", { name: "More" })).toBeNull();
  } finally {
    view.close();
  }
});

test("an unrelated modal closes More and its Snooze list before Escape closes only that modal and returns to More's trigger", async () => {
  const user = userEvent.setup();
  const view = drawMore();
  const mod = MOD_KEY_LABEL === "⌘" ? "Meta" : "Control";
  try {
    const trigger = screen.getByRole("button", { name: "More" });
    for (const fromList of [false, true]) {
      await user.click(trigger);
      if (fromList) {
        await user.click(screen.getByRole("button", { name: "Snooze CORE-1" }));
        expect(screen.getByRole("combobox", { name: "Search snooze times" })).toHaveFocus();
      } else {
        await user.click(screen.getByRole("textbox", { name: "More words" }));
      }
      const snoozeBox = screen.queryByRole("combobox", { name: "Search snooze times" });
      await user.keyboard(`{${mod}>}k{/${mod}}`);
      expect(trigger).toHaveAttribute("aria-expanded", "false");
      expect(snoozeBox?.isConnected ?? false).toBe(false);
      expect(screen.queryByRole("dialog", { name: "More" })).toBeNull();
      expect(screen.queryByRole("combobox", { name: "Search snooze times" })).toBeNull();
      const search = screen.getByRole("dialog", { name: "Search" });
      await waitFor(() => expect(within(search).getByRole("textbox")).toHaveFocus());
      await user.keyboard("{Escape}");
      expect(screen.queryByRole("dialog", { name: "Search" })).toBeNull();
      expect(trigger).toHaveFocus();
    }
  } finally {
    view.close();
  }
});

test("a modal opened from More keeps More open and Escape returns only from the modal to its own control", async () => {
  const user = userEvent.setup();
  const view = drawMore();
  try {
    const trigger = screen.getByRole("button", { name: "More" });
    await user.click(trigger);
    const more = screen.getByRole("dialog", { name: "More" });
    const request = screen.getByRole("button", { name: "Request changes" });
    await user.click(request);
    const dialog = screen.getByRole("dialog", { name: "Request changes" });
    expect(more).toBeVisible();
    expect(trigger).toHaveAttribute("aria-expanded", "true");
    await waitFor(() => expect(within(dialog).getByRole("textbox")).toHaveFocus());
    await user.keyboard("{Escape}");
    expect(screen.queryByRole("dialog", { name: "Request changes" })).toBeNull();
    expect(screen.getByRole("dialog", { name: "More" })).toBe(more);
    expect(request).toHaveFocus();
  } finally {
    view.close();
  }
});

test("a refused Snooze pick keeps More and its real Retry visible and Retry repeats the same write", async () => {
  const user = userEvent.setup();
  const first = Promise.withResolvers<AskSnooze>();
  const second = Promise.withResolvers<AskSnooze>();
  const snoozed = answerAskSnoozes()
    .mockReturnValueOnce(first.promise)
    .mockReturnValueOnce(second.promise);
  const view = drawMore();
  try {
    await user.click(screen.getByRole("button", { name: "More" }));
    const more = screen.getByRole("dialog", { name: "More" });
    await user.click(screen.getByRole("button", { name: "Snooze CORE-1" }));
    await user.click(screen.getByRole("option", { name: "Tomorrow" }));
    await waitFor(() => expect(snoozed).toHaveBeenCalledTimes(1));
    expect(snoozed.mock.calls[0]?.[1]).toEqual({ snoozed_until: expect.any(String) });
    expect(screen.queryByRole("combobox", { name: "Search snooze times" })).toBeNull();
    expect(more).toBeVisible();
    await act(async () => {
      first.reject(
        new ApiError(400, { code: "SNOOZE_INPUT", error: "this ask cannot be snoozed" })
      );
    });
    await waitFor(() =>
      expect(within(more).getByRole("alert")).toHaveTextContent("this ask cannot be snoozed")
    );
    await user.click(within(more).getByRole("button", { name: "Retry" }));
    await waitFor(() => expect(snoozed).toHaveBeenCalledTimes(2));
    expect(snoozed.mock.calls.map(([id, body]) => [id, body])).toEqual([
      ["ask-a", snoozed.mock.calls[0]?.[1]],
      ["ask-a", snoozed.mock.calls[0]?.[1]],
    ]);
    const until = snoozed.mock.calls[0]?.[1].snoozed_until;
    if (until === undefined) throw new Error("The Snooze pick sent no return time");
    await act(async () => {
      second.resolve({ snoozed_until: until });
    });
    await waitFor(() => expect(within(more).queryByRole("alert")).toBeNull());
    expect(more).toBeVisible();
  } finally {
    view.close();
    snoozed.mockRestore();
  }
});
