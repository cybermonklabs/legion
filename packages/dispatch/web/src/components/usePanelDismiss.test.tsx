import { expect, test } from "bun:test";
import { Popover, PopoverPopup } from "@legion/design/components/Popover";
import { EnclosingPanel } from "@legion/design/components/panel-nesting";
import { KeymapProvider } from "@legion/design/shell/KeymapProvider";
import { MOD_KEY_LABEL, useKeymap } from "@legion/design/shell/keymap";
import { useDialog } from "@legion/design/shell/useDialog";
import { pressAsInputMethod } from "@legion/design/testing/input-method-keys";
import { render, renderHook, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { useCallback, useRef, useState } from "react";
import { usePanelDismiss } from "./usePanelDismiss";

// The Escape that ends an IME composition is the composition's, marked `isComposing`, or sent
// unmarked with keyCode 229 after the composition's end, as Safari sends it (WebKit bug 165004):
// the open panel stays open, the focus stays where it is, and the key goes on to the view behind.
// A plain Escape after the composition closes the panel and puts the focus back on its trigger.
test("an Escape that ends an IME composition, marked or sent with keyCode 229, leaves the open panel open", () => {
  const trigger = document.createElement("button");
  const panel = document.createElement("div");
  const field = document.createElement("input");
  panel.append(field);
  document.body.append(trigger, panel);
  const changes: boolean[] = [];
  const behind: KeyboardEvent[] = [];
  const hearBehind = (event: KeyboardEvent) => behind.push(event);
  window.addEventListener("keydown", hearBehind);
  const view = renderHook(() =>
    usePanelDismiss({
      onOpenChange: (open) => changes.push(open),
      open: true,
      panelRef: { current: panel },
      triggerRef: { current: trigger },
    })
  );
  try {
    field.focus();
    pressAsInputMethod(field, "Escape", {
      beforePlain: () => {
        expect(changes, "an Escape that ended a composition closed the panel").toEqual([]);
        expect(document.activeElement, "that Escape moved the focus").toBe(field);
        expect(behind.length, "that Escape stopped short of the view behind").toBe(2);
      },
    });
    expect(changes).toEqual([false]);
    expect(document.activeElement).toBe(trigger);
    expect(behind.length, "the panel's Escape reached the view behind").toBe(2);
  } finally {
    view.unmount();
    window.removeEventListener("keydown", hearBehind);
    trigger.remove();
    panel.remove();
  }
});

// A panel opened from a control inside the popover - a Snooze's shared list among a phone reading
// view's More controls - is portalled to the body, outside the popover's element. While the hook
// counts it, a press in it is no press outside the popover, which stays open; once it has gone, a
// press where it stood closes the popover as any press outside does.
test("a press in a panel opened from inside the popover leaves it open, and once that panel has gone a press there closes it", () => {
  const trigger = document.createElement("button");
  const panel = document.createElement("div");
  const list = document.createElement("div");
  const option = document.createElement("button");
  list.append(option);
  document.body.append(trigger, panel, list);
  const changes: boolean[] = [];
  const view = renderHook(() =>
    usePanelDismiss({
      onOpenChange: (open) => changes.push(open),
      open: true,
      panelRef: { current: panel },
      triggerRef: { current: trigger },
    })
  );
  try {
    const release = view.result.current(list);
    option.dispatchEvent(new PointerEvent("pointerdown", { bubbles: true }));
    expect(changes, "a press in the panel opened from inside closed the popover").toEqual([]);
    release();
    option.dispatchEvent(new PointerEvent("pointerdown", { bubbles: true }));
    expect(changes).toEqual([false]);
  } finally {
    view.unmount();
    trigger.remove();
    panel.remove();
    list.remove();
  }
});

/** A dialog named `label` with an element of its own and a text box first, open while its host
 *  draws it, as the search bar and Request changes are. */
function Dialog({ label, onClose }: { label: string; onClose: () => void }) {
  const dialog = useDialog<HTMLDivElement>({ onClose, open: true });
  return (
    <div aria-label={label} ref={dialog.containerRef} role="dialog">
      <input aria-label={`${label} words`} />
    </div>
  );
}

/** A popover on the hook, as a phone reading view's More is: its element stays drawn and hides
 *  while it is closed; it holds a Snooze, whose list is a shared panel portalled to the body, and
 *  a Request changes, whose dialog is drawn inside the popover's element. The page's search bar
 *  opens on `$mod+k`, a key that fires in a text field and in a panel, as the app's does
 *  (`app.tsx`). Each open and close of the popover is noted in `changes`. */
function MoreOnAPage({ changes }: { changes: boolean[] }) {
  const [open, setOpen] = useState(false);
  const [listing, setListing] = useState(false);
  const [asking, setAsking] = useState(false);
  const [searching, setSearching] = useState(false);
  const panelRef = useRef<HTMLDivElement>(null);
  const triggerRef = useRef<HTMLButtonElement>(null);
  const snooze = useRef<HTMLButtonElement>(null);
  const onOpenChange = useCallback(
    (next: boolean) => {
      changes.push(next);
      setOpen(next);
    },
    [changes]
  );
  const hold = usePanelDismiss({ onOpenChange, open, panelRef, triggerRef });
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
      <button onClick={() => onOpenChange(true)} ref={triggerRef} type="button">
        More
      </button>
      <div data-testid="more" hidden={!open} ref={panelRef}>
        <EnclosingPanel.Provider value={hold}>
          <button onClick={() => setListing(true)} ref={snooze} type="button">
            Snooze
          </button>
          <Popover
            onOpenChange={(next) => {
              if (!next) setListing(false);
            }}
            open={listing}
          >
            <PopoverPopup anchor={snooze} aria-label="Snooze until" className="">
              <button type="button">Tomorrow</button>
            </PopoverPopup>
          </Popover>
          <button onClick={() => setAsking(true)} type="button">
            Request changes
          </button>
          {asking ? <Dialog label="Request changes" onClose={() => setAsking(false)} /> : null}
        </EnclosingPanel.Provider>
      </div>
      {searching ? <Dialog label="Search" onClose={() => setSearching(false)} /> : null}
    </>
  );
}

// With More open, `$mod+k` opened the search bar under it, and the first Escape closed More, which
// takes Escape wherever the focus is, and left the bar open. A dialog that opens from outside the
// popover closes it first, as it closes every shared panel, with the focus that the popover, or a
// list it holds, had handed to its trigger: Escape then closes the bar alone, and the focus goes
// back to the trigger, not to the body.
test("a dialog a key opens outside an open popover closes it first, a list it holds with it, and Escape then closes the dialog alone with the focus on the popover's trigger", async () => {
  const user = userEvent.setup();
  const changes: boolean[] = [];
  const view = render(
    <KeymapProvider>
      <MoreOnAPage changes={changes} />
    </KeymapProvider>
  );
  const mod = MOD_KEY_LABEL === "⌘" ? "Meta" : "Control";
  try {
    const trigger = screen.getByRole("button", { name: "More" });
    for (const from of ["the popover", "the list it holds"] as const) {
      changes.length = 0;
      await user.click(trigger);
      if (from === "the popover") {
        screen.getByRole("button", { name: "Request changes" }).focus();
      } else {
        await user.click(screen.getByRole("button", { name: "Snooze" }));
        expect(screen.getByRole("button", { name: "Tomorrow" })).toHaveFocus();
      }
      await user.keyboard(`{${mod}>}k{/${mod}}`);
      expect(changes, `from ${from}: the popover stayed open under the bar`).toEqual([true, false]);
      expect(screen.queryByRole("dialog", { name: "Snooze until" })).toBeNull();
      const search = screen.getByRole("dialog", { name: "Search" });
      await waitFor(() => expect(within(search).getByRole("textbox")).toHaveFocus());

      await user.keyboard("{Escape}");
      expect(
        screen.queryByRole("dialog", { name: "Search" }),
        `from ${from}: Escape left the bar open`
      ).toBeNull();
      expect(
        trigger,
        `from ${from}: the bar gave the focus to ${document.activeElement?.tagName}`
      ).toHaveFocus();
    }
  } finally {
    view.unmount();
  }
});

// Request changes, among More's controls, is drawn inside the popover's element, and Escape in it
// reached the popover first, which hid with the dialog in it and left the dialog open. A dialog
// drawn inside the popover was opened from it and keeps it open as it opens, and while it stands
// open Escape is the dialog's: it closes the dialog alone, and the focus goes back to the control
// that opened it, in the popover still open.
test("a dialog drawn inside an open popover keeps it open, and Escape in the dialog closes the dialog alone with the focus back on its control", async () => {
  const user = userEvent.setup();
  const changes: boolean[] = [];
  const view = render(
    <KeymapProvider>
      <MoreOnAPage changes={changes} />
    </KeymapProvider>
  );
  try {
    await user.click(screen.getByRole("button", { name: "More" }));
    const request = screen.getByRole("button", { name: "Request changes" });
    await user.click(request);
    const dialog = screen.getByRole("dialog", { name: "Request changes" });
    expect(changes, "the dialog drawn inside the popover closed it").toEqual([true]);
    await waitFor(() => expect(within(dialog).getByRole("textbox")).toHaveFocus());

    await user.keyboard("{Escape}");
    expect(
      screen.queryByRole("dialog", { name: "Request changes" }),
      "Escape in the dialog left it open"
    ).toBeNull();
    expect(changes, "Escape in the dialog closed the popover").toEqual([true]);
    expect(screen.getByTestId("more")).toBeVisible();
    expect(
      request,
      `the dialog gave the focus to ${document.activeElement?.tagName}`
    ).toHaveFocus();
  } finally {
    view.unmount();
  }
});
