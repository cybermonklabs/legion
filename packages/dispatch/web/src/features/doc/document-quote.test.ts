import { expect, test } from "bun:test";
import { documentQuoteRange } from "@legion/proof-editor/display";
import { documentQuoteKey } from "./document-quote";
import type { EditorHandle } from "./editor";

test("document Quote leaves q to the focused editable editor and works on the reading surface", () => {
  const root = document.createElement("div");
  root.className = "ProseMirror";
  root.tabIndex = 0;
  root.contentEditable = "true";
  root.textContent = "replace these words";
  document.body.append(root);
  const range = document.createRange();
  range.selectNodeContents(root);
  const selection = document.getSelection();
  selection?.addRange(range);
  const view = { dom: root, editable: true, hasFocus: () => document.activeElement === root };
  const quotes: string[] = [];
  const binding = documentQuoteKey(
    () =>
      ({
        view,
        quoteSelection() {
          const range = documentQuoteRange(root);
          return range === undefined ? undefined : { range, table: undefined };
        },
      }) as unknown as EditorHandle,
    (_view, selected) => quotes.push(selected.range.toString())
  );
  const press = new KeyboardEvent("keydown", { key: "q" });
  try {
    root.focus();
    expect(binding.when?.()).toBe(false);
    binding.run(press);
    expect(quotes).toEqual([]);

    root.blur();
    expect(binding.when?.()).toBe(true);
    binding.run(press);

    root.contentEditable = "false";
    view.editable = false;
    root.focus();
    expect(binding.when?.()).toBe(true);
    binding.run(press);
    expect(quotes).toEqual(["replace these words", "replace these words"]);
  } finally {
    selection?.removeAllRanges();
    root.remove();
  }
});
