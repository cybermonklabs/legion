// Define on a document's selected words, in the editor's bar or the app's bar for a document
// drawn without an editor. `d` and the editor's own chord open the same definition beside those
// words (`DefinePopover`), without changing the document.
import { type ReactNode, type RefObject, useCallback, useEffect, useRef, useState } from "react";

import type { Artifact, Ask } from "../../api/types";
import type { DefinitionPlace } from "../inbox/ask-rewrite";
import { DefinePopover, type SelectedWords, selectedWordsIn } from "../inbox/DefinePopover";
import type { KeyBinding } from "../shell/keymap";
import { useQuoteTarget } from "../threads/quote-reply";
import { stepAsideFromSelection } from "../threads/SelectedWordsBar";
import { BLOCK_ID_ATTRIBUTE, BLOCK_ID_SELECTOR } from "./block-id";

/** Where words of `artifact` stand: the document itself, by its id, which Dispatch reads at its
 *  latest version. Only a document has words to define: a file, an image and an agent
 *  conversation's upload offer no Define, as `POST /api/v1/definitions` refuses them. */
export function documentPlace(
  artifact: Pick<Artifact, "id" | "kind" | "session_id"> | undefined
): DefinitionPlace | undefined {
  if (artifact === undefined || artifact.kind !== "doc" || artifact.session_id !== null) {
    return undefined;
  }
  return { document: artifact.id };
}

/** The decision block enclosing `node` inside `root`, if any. */
function enclosingAskFrame(node: Node, root: HTMLElement): HTMLElement | undefined {
  const element = node instanceof Element ? node : node.parentElement;
  const frame = element?.closest<HTMLElement>(`[data-proof-block-type="ask"]${BLOCK_ID_SELECTOR}`);
  return frame != null && root.contains(frame) ? frame : undefined;
}

/** The decision block the whole selection lies inside, by its block id, or undefined when the
 *  selection starts outside a block or runs past it into the document. */
function selectedBlock(root: HTMLElement | null): string | undefined {
  const selection = window.getSelection();
  if (root === null || selection === null || selection.rangeCount === 0) return undefined;
  const range = selection.getRangeAt(0);
  const start = enclosingAskFrame(range.startContainer, root);
  if (start === undefined) return undefined;
  if (enclosingAskFrame(range.endContainer, root) !== start) return undefined;
  return start.getAttribute(BLOCK_ID_ATTRIBUTE) ?? undefined;
}

/**
 * The Define action for the document drawn under `root`, and the answer it opens. Words in
 * one of the document's decision blocks are words of its ask (`asks`, by `block_id`), which get
 * an ask's definition, the asking agent's answer with it; every other word is the document's.
 * Both name the version `place` names, the saved version the page draws, so Dispatch reads the
 * document and a block's question and options as the reader reads them. `retryKey` is the key
 * that defines here, which a failed definition names. `define` is one function for the view's
 * life, since the editor is built with it: it reads `place` and `asks` as they stand when it is
 * pressed.
 */
export function useDocumentDefine(
  root: RefObject<HTMLElement | null>,
  place: DefinitionPlace | undefined,
  asks: readonly Pick<Ask, "block_id" | "id">[],
  retryKey: string
): { define: () => void; popover: ReactNode } {
  const [shown, setShown] = useState<
    { readonly place: DefinitionPlace; readonly words: SelectedWords } | undefined
  >(undefined);
  const latest = useRef({ asks, place });
  latest.current = { asks, place };
  const define = useCallback(() => {
    const selected = selectedWordsIn(root.current);
    const { asks: current, place: where } = latest.current;
    if (selected === null || where === undefined) return;
    const block = selectedBlock(root.current);
    const ask = block === undefined ? undefined : current.find((one) => one.block_id === block);
    const { version } = where;
    setShown({
      place:
        ask === undefined
          ? where
          : version === undefined
            ? { ask_id: ask.id }
            : { ask_id: ask.id, version },
      words: selected,
    });
  }, [root]);
  return {
    define,
    popover:
      shown === undefined ? null : (
        <DefinePopover
          column={shown.words.column}
          onClose={() => setShown(undefined)}
          place={shown.place}
          range={shown.words.range}
          rect={shown.words.rect}
          retryKey={retryKey}
          words={shown.words.words}
        />
      ),
  };
}

/** Define for a document drawn without an editor (`useDocumentDefine`), offered through the
 *  app's selected-words bar, and the definition it opens. A document with no Define (`place`
 *  undefined) records `null`, so an enclosing text cannot offer its actions on the document's
 *  words. Define leaves the words it defined selected, and while they stay the page's selection a
 *  press inside them is a press on words not selected (`pressOnDefinedWords`). */
export function useDisplayDocumentDefine(
  root: RefObject<HTMLElement | null>,
  place: DefinitionPlace | undefined,
  asks: readonly Pick<Ask, "block_id" | "id">[],
  retryKey: string
): ReactNode {
  const { define, popover } = useDocumentDefine(root, place, asks, retryKey);
  // The words the last Define opened on, until a press finds the page's selection elsewhere.
  const defined = useRef<Range | null>(null);
  useQuoteTarget(
    root,
    place === undefined
      ? null
      : {
          define: () =>
            selectedWordsIn(root.current) === null
              ? undefined
              : () => {
                  const words = selectedWordsIn(root.current);
                  stepAsideFromSelection();
                  define();
                  defined.current = words?.range ?? null;
                },
        }
  );
  useEffect(() => {
    // The pointer of the press a `mousedown` follows: a touch's is left to the browser, as the
    // editor's bar leaves it.
    let pointerType = "";
    const pointed = (event: PointerEvent) => {
      pointerType = event.pointerType;
    };
    const pressed = (event: MouseEvent) => {
      const words = defined.current;
      if (words === null || pointerType === "touch") return;
      if (!isSelection(words)) {
        defined.current = null;
        return;
      }
      if (event.target instanceof Node && root.current?.contains(event.target) === true) {
        pressOnDefinedWords(words, event);
      }
    };
    document.addEventListener("pointerdown", pointed, true);
    document.addEventListener("mousedown", pressed);
    return () => {
      document.removeEventListener("pointerdown", pointed, true);
      document.removeEventListener("mousedown", pressed);
    };
  }, [root]);
  return popover;
}

/** Whether the page's selection is `range`, boundary point for boundary point. */
function isSelection(range: Range): boolean {
  const selection = window.getSelection();
  if (selection === null || selection.rangeCount === 0) return false;
  const current = selection.getRangeAt(0);
  return (
    current.startContainer === range.startContainer &&
    current.startOffset === range.startOffset &&
    current.endContainer === range.endContainer &&
    current.endOffset === range.endOffset
  );
}

/**
 * Has a press on the words Define stands over (`defined`, still the page's selection) act as a
 * press on words that are not selected: the browser places a caret at the press, and a drag from
 * it selects. The editor does the same on a view only read (`pressOnDefinedWords` in
 * `@legion/proof-editor`'s `src/define-press.ts`).
 *
 * Why. Define leaves the words it defines selected, and in text that is only read the browser
 * does not handle a press inside a selection as it handles one on unselected words: a click
 * clears the selection and places no caret, so a Shift-click after it has no anchor and places a
 * caret alone, and a drag from inside the selection drags the selected text instead of selecting.
 * So this clears the page's selection before the browser's own default action of the press runs,
 * and that action finds no selection to clear or drag.
 *
 * Which press. One no handler has prevented (`defaultPrevented`), whose default action still
 * runs; of the primary button; the first of its clicks, since a double or triple click selects a
 * word or a paragraph and is left to do so; with no Shift, which extends the selection from its
 * anchor, nor Alt, Control or Meta, which give a press meanings of their own; and at a caret
 * position from the start to the end of `defined`, both ends included, as the browser places a
 * caret at the press (`caretAt`). Clearing the selection for a press the browser would not have
 * taken as inside it changes nothing, since such a press replaces the selection with a caret at
 * the press anyway.
 */
function pressOnDefinedWords(defined: Range, event: MouseEvent): void {
  if (event.defaultPrevented || event.button !== 0 || event.detail > 1) return;
  if (event.shiftKey || event.altKey || event.ctrlKey || event.metaKey) return;
  const pressed = caretAt(event.clientX, event.clientY);
  if (pressed === null || !defined.isPointInRange(pressed.node, pressed.offset)) return;
  window.getSelection()?.removeAllRanges();
}

/** The caret position a press at (`x`, `y`) of the viewport gets: the standard
 *  `caretPositionFromPoint`, else WebKit's `caretRangeFromPoint`; null where neither finds one. */
function caretAt(x: number, y: number): { node: Node; offset: number } | null {
  if (typeof document.caretPositionFromPoint === "function") {
    const position = document.caretPositionFromPoint(x, y);
    return position === null ? null : { node: position.offsetNode, offset: position.offset };
  }
  const range = document.caretRangeFromPoint?.(x, y) ?? null;
  return range === null ? null : { node: range.startContainer, offset: range.startOffset };
}

/** `d`, on the editor host's Define path, while words of the document drawn under `root` are
 *  selected and no text field has the focus. */
export function defineKey(root: RefObject<HTMLElement | null>, define: () => void): KeyBinding {
  return {
    effect: "moves nothing",
    id: "define-selection",
    keys: "d",
    label: "Define selected words",
    // The palette's own field takes the selection, so a row of it would define nothing.
    palette: false,
    run: define,
    when: () => selectedWordsIn(root.current) !== null,
  };
}
