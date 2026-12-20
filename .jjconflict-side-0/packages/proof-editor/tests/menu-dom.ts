import type { EditorView } from "@milkdown/kit/prose/view";
import { placeCaret } from "./paste";
import { endOfParagraph } from "./two-editors";

export const HOST = { receiveFiles() {} };

/** The insert menu's items, in its order, where every one of them fits. */
export const INSERT_ITEMS = [
  "Table",
  "Image",
  "Bullet list",
  "Numbered list",
  "Task list",
  "Heading 1",
  "Heading 2",
  "Heading 3",
  "Quote",
  "Code block",
  "Divider",
  "Link",
];

/** The empty line is the second block: `emptyLine` takes "Blank" out of it. */
export const LINE = "Before\n\nBlank\n\nAfter";

/** Takes the five letters at `at`, "Blank" by default, out without an undo step, and puts the
 *  caret where they were. */
export function emptyLine(
  view: EditorView,
  at = endOfParagraph(view.state.doc, 1) - "Blank".length
): void {
  view.dispatch(view.state.tr.delete(at, at + "Blank".length).setMeta("addToHistory", false));
  placeCaret(view, at);
}

/** Offers a keydown of `key`, with Control held where `ctrlKey`, to the view and its plugins, and
 *  answers whether one took it. */
export function key(view: EditorView, key: string, ctrlKey = false): boolean {
  const event = new window.KeyboardEvent("keydown", {
    key,
    ctrlKey,
    bubbles: true,
    cancelable: true,
  });
  return view.someProp("handleKeyDown", (handle) => handle(view, event)) === true;
}

/** The shown gutter button named `name`. */
export function control(view: EditorView, name: string): HTMLButtonElement | null {
  return (
    view.dom.parentElement?.querySelector(`button[aria-label="${name}"]:not([hidden])`) ?? null
  );
}

export function menu(view: EditorView): HTMLElement | null {
  return view.dom.parentElement?.querySelector('[role="menu"]:not([hidden])') ?? null;
}

export function items(view: EditorView): HTMLButtonElement[] {
  return Array.from(menu(view)?.querySelectorAll<HTMLButtonElement>('[role="menuitem"]') ?? []);
}

export function labels(view: EditorView): (string | null)[] {
  return items(view).map((item) => item.textContent);
}
