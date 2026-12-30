import { afterEach, expect, test } from "bun:test";
import { Dialog, DialogPopup } from "@legion/design/ui";
import { act, cleanup, render, screen } from "@testing-library/react";
import { type ReactNode, useRef } from "react";

import { useQuoteTarget } from "../threads/quote-reply";
import { KeymapProvider } from "./KeymapProvider";
import { appKeymap, DIALOG_SCOPE, useKeymap } from "./keymap";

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
    {
      effect: "moves the reader",
      id: "search",
      inEditable: true,
      keys: "$mod+k",
      label: "Search and actions",
      run: () => ran.push("search"),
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

function press(on: Element, key: string, code: string, ctrlKey = false): void {
  act(() => {
    on.dispatchEvent(
      new KeyboardEvent("keydown", { bubbles: true, cancelable: true, code, ctrlKey, key })
    );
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
  press(document.body, "k", "KeyK", true);
  expect(ran).toEqual([]);
});

test("a key pressed in a dialog of the design package reaches the keymap", () => {
  ran.length = 0;
  const save = openTheDialog();
  press(save, "q", "KeyQ");
  expect(ran).toEqual(["quote"]);
});

function Quotable({ words }: { words: string }): ReactNode {
  const ref = useRef<HTMLParagraphElement>(null);
  useQuoteTarget(ref, {
    define: () => () => ran.push(`define ${words}`),
    quote: () => ran.push(`quote ${words}`),
  });
  return <p ref={ref}>{words}</p>;
}

function select(words: string): void {
  const text = screen.getByText(words).firstChild;
  if (text === null) throw new Error(`no text in ${words}`);
  const range = document.createRange();
  range.selectNodeContents(text);
  const selection = window.getSelection();
  selection?.removeAllRanges();
  selection?.addRange(range);
}

for (const [where, words, runs] of [
  ["inside", "Words in the dialog", true],
  ["outside", "Words on the page", false],
] as const) {
  test(`q and d act on words selected ${where} an open dialog of the design package`, () => {
    ran.length = 0;
    render(
      <KeymapProvider>
        <Quotable words="Words on the page" />
        <Dialog open>
          <DialogPopup aria-label="Rename">
            <Quotable words="Words in the dialog" />
            <button type="button">Save</button>
          </DialogPopup>
        </Dialog>
      </KeymapProvider>
    );
    const save = screen.getByRole("button", { name: "Save" });
    act(() => save.focus());
    select(words);
    press(save, "q", "KeyQ");
    press(save, "d", "KeyD");
    expect(ran).toEqual(runs ? [`quote ${words}`, `define ${words}`] : []);
  });
}

test("the keys of the selection bar belong to an open dialog of the design package", () => {
  openTheDialog();
  const inTheDialog = appKeymap
    .describe()
    .filter((binding) => binding.scope === DIALOG_SCOPE)
    .map((binding) => binding.id);
  expect(inTheDialog).toContain("quote-reply");
  expect(inTheDialog).toContain("define-selected-ask-words");
});
