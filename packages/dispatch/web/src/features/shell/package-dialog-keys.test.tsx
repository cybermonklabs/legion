import { afterEach, expect, test } from "bun:test";
import { Dialog, DialogPopup } from "@legion/design/ui";
import { act, cleanup, render, screen } from "@testing-library/react";
import type { ReactNode } from "react";

import { KeymapProvider } from "./KeymapProvider";
import { appKeymap, DIALOG_SCOPE, useKeymap } from "./keymap";
import { useDialog } from "./useDialog";

afterEach(cleanup);

const ran: string[] = [];

function Bound(): ReactNode {
  useKeymap("global", [
    {
      effect: "moves the reader",
      id: "go-inbox",
      keys: "g i",
      label: "Go to Inbox",
      run: () => ran.push("go-inbox"),
    },
  ]);
  useKeymap(DIALOG_SCOPE, [
    {
      effect: "moves nothing",
      id: "quote-in-the-dialog",
      keys: "q",
      label: "Quote the selected words",
      palette: false,
      run: () => ran.push("quote"),
    },
  ]);
  return null;
}

function press(on: Element, key: string, code: string): void {
  act(() => {
    on.dispatchEvent(new KeyboardEvent("keydown", { bubbles: true, cancelable: true, code, key }));
  });
}

function openTheDialog(): HTMLElement {
  render(
    <KeymapProvider>
      <Bound />
      <Dialog open>
        <DialogPopup aria-label="Rename">
          <button type="button">Save</button>
        </DialogPopup>
      </Dialog>
    </KeymapProvider>
  );
  return screen.getByRole("button", { name: "Save" });
}

test("the page's keys do nothing while a dialog of the design package is open", () => {
  ran.length = 0;
  openTheDialog();
  press(document.body, "g", "KeyG");
  press(document.body, "i", "KeyI");
  expect(ran).toEqual([]);
});

test("a key pressed in a dialog of the design package reaches the keymap", () => {
  ran.length = 0;
  const save = openTheDialog();
  press(save, "q", "KeyQ");
  expect(ran).toEqual(["quote"]);
});

test("the keys of the selection bar belong to an open dialog of the design package", () => {
  openTheDialog();
  const inTheDialog = appKeymap
    .describe()
    .filter((binding) => binding.scope === DIALOG_SCOPE)
    .map((binding) => binding.id);
  expect(inTheDialog).toContain("quote-reply");
  expect(inTheDialog).toContain("define-selected-ask-words");
});

function HandDrawnDialog(): ReactNode {
  const dialog = useDialog<HTMLDivElement>({ onClose: () => undefined, open: true });
  return (
    <div aria-label="Move the issue" aria-modal="true" ref={dialog.containerRef} role="dialog">
      <button type="button">Move</button>
    </div>
  );
}

test("a dialog the app draws by hand keeps the keys of the selection bar it registers itself", () => {
  render(
    <KeymapProvider>
      <Bound />
      <HandDrawnDialog />
    </KeymapProvider>
  );
  const quoting = appKeymap
    .describe()
    .filter((binding) => binding.scope === DIALOG_SCOPE && binding.id === "quote-reply");
  expect(quoting.length, "the keys of the selection bar were registered twice").toBe(1);
});
