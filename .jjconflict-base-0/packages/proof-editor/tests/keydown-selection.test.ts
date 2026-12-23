import { expect, test } from "bun:test";
import { Plugin, TextSelection } from "@milkdown/kit/prose/state";
import type { EditorView } from "@milkdown/kit/prose/view";
import { typeText, withMarksEditor } from "./marks-editor";
import { withDomGlobals } from "./paste";

/** Moves the DOM selection without happy-dom's synchronous selectionchange report: a browser
 *  reports a native selection key's move in a later task, after the next key may have arrived. */
function selectInDOM(view: EditorView, anchor: number, head: number): Selection {
  const doc = view.dom.ownerDocument;
  const selection = doc.getSelection();
  if (selection === null) throw new Error("the editor's document has no selection");
  const from = view.domAtPos(anchor);
  const to = view.domAtPos(head);
  const drop = (event: Event) => event.stopImmediatePropagation();
  doc.addEventListener("selectionchange", drop, true);
  try {
    selection.setBaseAndExtent(from.node, from.offset, to.node, to.offset);
  } finally {
    doc.removeEventListener("selectionchange", drop, true);
  }
  return selection;
}

function ownSelection(view: EditorView): number[] {
  const { $anchor, $head } = view.state.selection;
  return [$anchor.parentOffset, $head.parentOffset];
}

/**
 * Dispatches a keydown of `key`, with the modifiers and key code `held` gives, on the editable, as
 * the browser does, and answers whether a handler took it. prosemirror-view's own keydown listener
 * (`editHandlers.keydown`) reads the page's selection (`DOMObserver.forceFlush(true)`,
 * `patches/prosemirror-view@1.42.3.patch`) before the direct key handler and Milkdown's keymap take
 * the key. The task checkboxes' and the link card's keydown handlers ask whether the event is a
 * `KeyboardEvent`, a global a browser has and Bun does not, so for the dispatch that global is the
 * window's.
 */
function keyDown(view: EditorView, key: string, held: KeyboardEventInit): boolean {
  const event = new window.KeyboardEvent("keydown", {
    bubbles: true,
    cancelable: true,
    key,
    ...held,
  });
  withDomGlobals(["KeyboardEvent"], () => view.dom.dispatchEvent(event));
  return event.defaultPrevented;
}

function bold(view: EditorView): void {
  const mod = /Mac|iP(hone|[oa]d)/.test(navigator.platform) ? "metaKey" : "ctrlKey";
  expect(
    keyDown(view, "b", { keyCode: 66, [mod]: true }),
    "Milkdown's Mod-b keymap did not take the chord"
  ).toBe(true);
}

test("Mod+B immediately after typing and Shift+Home bolds the DOM range, not stored marks", async () => {
  await withMarksEditor(
    "Hidden one",
    ({ handle, view }) => {
      view.dispatch(
        view.state.tr.setSelection(TextSelection.create(view.state.doc, "Hidden one".length + 1))
      );
      view.focus();
      typeText(view, " typed");
      const text = "Hidden one typed";
      const before = handle.getMarkdown();
      expect(before).toContain(text);
      expect(ownSelection(view)).toEqual([text.length, text.length]);

      expect(keyDown(view, "Home", { keyCode: 36, shiftKey: true })).toBe(false);
      const selection = selectInDOM(view, text.length + 1, 1);
      expect(selection.toString()).toBe(text);
      expect(ownSelection(view), "the browser has not reported Shift+Home yet").toEqual([
        text.length,
        text.length,
      ]);
      expect(view.state.storedMarks).toBeNull();

      bold(view);

      expect(handle.getMarkdown()).toBe(before.replace(text, `**${text}**`));
      expect(ownSelection(view)).toEqual([text.length, 0]);
      expect(view.state.storedMarks).toBeNull();
      expect(view.dom.ownerDocument.getSelection()?.toString()).toBe(text);
    },
    { proofMarks: false }
  );
});

test("Mod+B after successive Shift+ArrowRight keys includes the last unreported letter", async () => {
  await withMarksEditor(
    "Bold the first two letters.",
    ({ handle, view }) => {
      view.dispatch(view.state.tr.setSelection(TextSelection.create(view.state.doc, 1)));
      view.focus();
      const before = handle.getMarkdown();
      for (const end of [1, 2]) {
        expect(keyDown(view, "ArrowRight", { keyCode: 39, shiftKey: true })).toBe(false);
        selectInDOM(view, 1, end + 1);
      }
      expect(ownSelection(view), "only the preceding arrow's move has been read").toEqual([0, 1]);
      expect(view.dom.ownerDocument.getSelection()?.toString()).toBe("Bo");

      bold(view);

      expect(handle.getMarkdown()).toBe(before.replace("Bold the", "**Bo**ld the"));
      expect(ownSelection(view)).toEqual([0, 2]);
      expect(view.state.storedMarks).toBeNull();
    },
    { proofMarks: false }
  );
});

/** The member of prosemirror-view's `DOMObserver` that `readTheDOMChange` wraps. */
interface DOMObserver {
  /** Reads the DOM changes and the selection the page holds unread, and dispatches what it finds. */
  flush(): void;
}

/**
 * Makes a DOM change with `change` and has `view`'s DOM observer read it now
 * (`DOMObserver.flush`), as the observer's `MutationObserver` callback would a microtask later.
 * Answers each key a `handleKeyDown` prop was offered while a flush ran, as `[key, keyCode]`, and
 * how many times a flush began while another was running.
 *
 * Where a DOM change splits or joins blocks, as Enter or Backspace on an on-screen keyboard makes
 * one, prosemirror-view's `readDOMChange` offers the `handleKeyDown` props the key the change looks
 * like, an event it makes itself (`keyEvent(13, "Enter")`, `keyEvent(8, "Backspace")`), from inside
 * that flush: after the flush has emptied its queue and before it records the page's selection as
 * read. The first read of a view's DOM change calls `getComputedStyle` bare (`checkCSS`), so for the
 * read that global is the window's.
 */
function readTheDOMChange(
  view: EditorView,
  change: () => void
): { offered: (readonly [string, number])[]; nested: number } {
  // `EditorView` keeps its DOM observer in a field its declarations leave out.
  const internals = view as unknown as { domObserver: DOMObserver };
  const observer = internals.domObserver;
  const flush = observer.flush;
  const offered: (readonly [string, number])[] = [];
  let running = 0;
  let nested = 0;
  // First of the plugins, so it hears each key before a keymap takes it.
  const offers = new Plugin({
    props: {
      handleKeyDown(_view, event) {
        if (running > 0) offered.push([event.key, event.keyCode]);
        return false;
      },
    },
  });
  view.updateState(view.state.reconfigure({ plugins: [offers, ...view.state.plugins] }));
  observer.flush = () => {
    if (running > 0) nested += 1;
    running += 1;
    try {
      flush.call(observer);
    } finally {
      running -= 1;
    }
  };
  try {
    change();
    withDomGlobals(["getComputedStyle"], () => observer.flush());
  } finally {
    observer.flush = flush;
  }
  return { offered, nested };
}

for (const { key, seed, caret, change, markdown, after } of [
  {
    key: ["Backspace", 8],
    seed: "First\n\nSecond",
    // The start of "Second".
    caret: 8,
    // A browser's Backspace there moves the second paragraph's text into the first and removes
    // the second.
    change: (view: EditorView) => {
      const [first, second] = Array.from(view.dom.children);
      first.append(...Array.from(second.childNodes));
      second.remove();
    },
    markdown: "FirstSecond\n",
    after: ["FirstSecond", 5],
  },
  {
    key: ["Enter", 13],
    seed: "FirstSecond",
    // Right after "First".
    caret: 6,
    // A browser's Enter there moves the paragraph's text after the caret into a copy of the
    // paragraph after it.
    change: (view: EditorView) => {
      const first = view.dom.children[0];
      const text = first.firstChild as Text;
      const next = first.cloneNode(false);
      next.appendChild(text.splitText("First".length));
      first.after(next);
    },
    markdown: "First\n\nSecond\n",
    after: ["Second", 0],
  },
] as const) {
  test(`the ${key[0]} ProseMirror reads off a DOM change is offered inside the DOM observer's flush, and no key handler flushes the observer again`, async () => {
    await withMarksEditor(
      seed,
      ({ handle, view }) => {
        view.focus();
        view.dispatch(view.state.tr.setSelection(TextSelection.create(view.state.doc, caret)));

        const read = readTheDOMChange(view, () => change(view));

        expect(read.offered, "readDOMChange offered the key it read the change as").toEqual([key]);
        expect(read.nested, "a key handler flushed the DOM observer inside its flush").toBe(0);
        expect(handle.getMarkdown()).toBe(markdown);
        const { $head, empty } = view.state.selection;
        expect([empty, $head.parent.textContent, $head.parentOffset]).toEqual([true, ...after]);
      },
      { proofMarks: false }
    );
  });
}
