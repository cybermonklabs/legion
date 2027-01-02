import { afterEach, expect, test } from "bun:test";
import { Dialog, DialogPopup } from "@legion/design/ui";
import { act, cleanup, render, screen } from "@testing-library/react";
import { type ReactNode, useRef } from "react";

import { KeymapProvider } from "../../components/KeymapProvider";
import { useKeymap } from "../../hooks/keymap";
import { useQuoteTarget } from "./quote-reply";
import { SelectedWordsBar } from "./SelectedWordsBar";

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
  return null;
}

function press(on: Element, key: string, code: string, ctrlKey = false): void {
  act(() => {
    on.dispatchEvent(
      new KeyboardEvent("keydown", { bubbles: true, cancelable: true, code, ctrlKey, key })
    );
  });
}

function openTheDialog(): void {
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
}

test("the page's keys do nothing while a dialog of the design package is open", () => {
  ran.length = 0;
  openTheDialog();
  press(document.body, "g", "KeyG");
  press(document.body, "i", "KeyI");
  press(document.body, "k", "KeyK", true);
  expect(ran).toEqual([]);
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
        <SelectedWordsBar />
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

test("in an open dialog of the design package, Quote and Define answer to the person's own keys, not their defaults", () => {
  ran.length = 0;
  const words = "Words in the dialog";
  render(
    <KeymapProvider personKeys={{ "global.define": ["y"], "global.quote": ["x"] }}>
      <SelectedWordsBar />
      <Dialog open>
        <DialogPopup aria-label="Rename">
          <Quotable words={words} />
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
  expect(ran).toEqual([]);
  press(save, "x", "KeyX");
  press(save, "y", "KeyY");
  expect(ran).toEqual([`quote ${words}`, `define ${words}`]);
});
