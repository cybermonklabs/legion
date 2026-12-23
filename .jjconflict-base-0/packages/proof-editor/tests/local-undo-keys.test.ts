import { expect, test } from "bun:test";
import { TextSelection } from "@milkdown/kit/prose/state";
import type { EditorView } from "@milkdown/kit/prose/view";
import { CollabKeymapPluginKey } from "@milkdown/plugin-collab";
import { yUndoPluginKey } from "y-prosemirror";
import { press, withMarksEditor } from "./marks-editor";

const SENTENCE = "The quick brown fox";

// With local undo, Undo and Redo are ProseMirror history's alone. Each Redo key redoes, and,
// pressed again with nothing left to redo, changes nothing: prosemirror-keymap reads a declined
// Mod-Shift-z whose key is "z", as Caps Lock makes it, again as Mod-z, which would take the edit
// back, and the next press would redo it again.
test("with local undo, each Redo key redoes the edit Mod-z took back, and pressed again leaves it in", async () => {
  await withMarksEditor(
    SENTENCE,
    ({ press, view }) => {
      view.dispatch(view.state.tr.insertText("!", 20, 20));
      for (const chord of ["Mod-Shift-z with Caps Lock", "Mod-Shift-z", "Mod-y"] as const) {
        press("Mod-z");
        expect(view.state.doc.textContent, `Mod-z before ${chord}`).toBe(SENTENCE);
        press(chord);
        expect(view.state.doc.textContent, `${chord} did not redo`).toBe(`${SENTENCE}!`);
        press(chord);
        expect(view.state.doc.textContent, `${chord} with nothing to redo`).toBe(`${SENTENCE}!`);
      }
    },
    { undo: "local" }
  );
});

// On a Cyrillic layout a browser reports Ctrl+Z as key "я" with Z's key code, 90, Ctrl+Shift+Z as
// key "Я" with the same key code, and Ctrl+Y as key "н" with Y's, 89. prosemirror-keymap reads
// such a key again by its key code, as Mod-z, Mod-Shift-z or Mod-y, and so do the editor's own
// Undo and Redo keys, which take it before any keymap.
const UNDO_KEY = ["я", { ctrlKey: true, keyCode: 90 }] as const;
const REDO_KEYS = [
  ["Ctrl+Shift+Z read as Я", "Я", { ctrlKey: true, keyCode: 90, shiftKey: true }],
  ["Ctrl+Y read as н", "н", { ctrlKey: true, keyCode: 89 }],
] as const;

/** Offers `key` to `view`'s `handleDOMEvents` keydown handlers alone, to which ProseMirror offers
 *  a key before any keymap: true where one of them took the key and prevented it. */
function takenBeforeTheKeymaps(view: EditorView, key: string, held: KeyboardEventInit): boolean {
  const event = new window.KeyboardEvent("keydown", {
    bubbles: true,
    cancelable: true,
    key,
    ...held,
  });
  const taken = view.someProp("handleDOMEvents", (handlers) => handlers.keydown?.(view, event));
  return taken === true && event.defaultPrevented;
}

for (const undo of ["shared", "local"] as const) {
  test(`with ${undo} undo, the editor's own key handler takes Ctrl+Z, Ctrl+Shift+Z and Ctrl+Y read on a Cyrillic layout before any keymap`, async () => {
    await withMarksEditor(
      SENTENCE,
      ({ depths, view }) => {
        view.dispatch(view.state.tr.insertText("!", 20, 20));
        // The history the editor's Undo and Redo are: Yjs's with shared undo, ProseMirror's with
        // local undo.
        const steps = () => (undo === "shared" ? depths().yjs : depths().history);
        expect(steps()).toBe(1);
        for (const [name, key, held] of REDO_KEYS) {
          const undone = `Ctrl+Z read as я before ${name}`;
          expect(takenBeforeTheKeymaps(view, ...UNDO_KEY), undone).toBe(true);
          expect(view.state.doc.textContent, undone).toBe(SENTENCE);
          expect(steps(), undone).toBe(0);
          expect(takenBeforeTheKeymaps(view, key, held), name).toBe(true);
          expect(view.state.doc.textContent, `${name} did not redo`).toBe(`${SENTENCE}!`);
          expect(steps(), `${name} did not redo`).toBe(1);
        }
      },
      { undo }
    );
  });
}

// A shared editor puts the collaboration's keymap before Milkdown's history keymap
// (`connectWithSharedUndo`), so even a key that reached the keymaps would undo the move through
// Yjs while Yjs has a step to undo. With Milkdown's history keymap first, such a key would reach
// ProseMirror's history, which holds the typing and no move, and take the typing back in the
// move's place. The editor's own key handler takes the key before either keymap, in either order.
for (const [order, historyFirst] of [
  ["as the editor orders its keymaps", false],
  ["with Milkdown's history keymap before the collaboration's", true],
] as const) {
  test(`in a shared editor ${order}, Ctrl+Z read as я undoes a move, then the typing, through the shared manager, and Ctrl+Shift+Z read as Я redoes both`, async () => {
    await withMarksEditor(
      "First\n\nMove me\n\nLast\n",
      ({ view }) => {
        if (historyFirst) {
          const collabKeymap = CollabKeymapPluginKey.get(view.state);
          if (!collabKeymap) throw new Error("Missing the collaboration's keymap");
          const plugins = view.state.plugins.filter((plugin) => plugin !== collabKeymap);
          view.updateState(view.state.reconfigure({ plugins: [...plugins, collabKeymap] }));
        }
        const texts = () => view.state.doc.children.map((block) => block.textContent);
        view.dispatch(view.state.tr.insertText("typed ", 1));
        const moved = view.state.doc.child(0).nodeSize + 2;
        view.dispatch(view.state.tr.setSelection(TextSelection.create(view.state.doc, moved)));
        view.focus();
        expect(press(view, "ArrowDown", { altKey: true, shiftKey: true })).toBe(true);
        expect(texts()).toEqual(["typed First", "Last", "Move me"]);
        const manager = yUndoPluginKey.getState(view.state)?.undoManager;
        expect(manager?.undoStack).toHaveLength(2);

        expect(press(view, ...UNDO_KEY)).toBe(true);
        expect(texts(), "the first Ctrl+Z read as я did not take back the move alone").toEqual([
          "typed First",
          "Move me",
          "Last",
        ]);
        expect(manager?.undoStack).toHaveLength(1);
        expect(manager?.redoStack).toHaveLength(1);
        expect(press(view, ...UNDO_KEY)).toBe(true);
        expect(texts(), "the second Ctrl+Z read as я did not take back the typing").toEqual([
          "First",
          "Move me",
          "Last",
        ]);
        expect(manager?.undoStack).toHaveLength(0);
        expect(press(view, ...UNDO_KEY)).toBe(true);
        expect(texts(), "Ctrl+Z read as я with nothing left to undo changed the document").toEqual([
          "First",
          "Move me",
          "Last",
        ]);
        expect(manager?.redoStack).toHaveLength(2);

        const [, redoKey, redoHeld] = REDO_KEYS[0];
        expect(press(view, redoKey, redoHeld)).toBe(true);
        expect(texts(), "the first Ctrl+Shift+Z read as Я did not redo the typing").toEqual([
          "typed First",
          "Move me",
          "Last",
        ]);
        expect(press(view, redoKey, redoHeld)).toBe(true);
        expect(texts(), "the second Ctrl+Shift+Z read as Я did not redo the move").toEqual([
          "typed First",
          "Last",
          "Move me",
        ]);
        expect(manager?.undoStack).toHaveLength(2);
        expect(manager?.redoStack).toHaveLength(0);
      },
      { undo: "shared" }
    );
  });
}
