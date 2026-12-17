/**
 * The undo history of a Dispatch writing box, a native `textarea`, kept by the page rather than
 * the browser (`@legion/proof-editor/textarea-history`'s `TextHistory`), so that one Undo takes
 * back a typed run the same way in Chromium, Firefox and WebKit whatever the page writes into the
 * box, and every edit the box makes itself is one undo step of its own.
 *
 * The box stays a native textarea that draws and edits its own text. The binding listens on the
 * element itself, in the capture phase, ahead of every other listener of the box: a host's own
 * (`MentionField`'s picker keys and its record of each edit) and the stop a host's write puts on
 * the box's `input` while it makes it (`replaceInTextareaByOwner`).
 *
 * - Undo is Ctrl+Z and Redo is Ctrl+Shift+Z and Ctrl+Y, with Cmd for Ctrl on a Mac, by the
 *   editor's own key rule (`undoKeyOf`): each such key is prevented, always, and answered from
 *   the history. A `beforeinput` of type `historyUndo` or `historyRedo` - the browser's own Undo
 *   and Redo, from a menu or a gesture - is cancelled and answered the same way where the browser
 *   lets the page cancel it; elsewhere its `input` is recorded as an edit of its own, so the
 *   history keeps the box's text.
 * - Each `input` is one transaction of the history, from the selection its `beforeinput` found to
 *   the text and selection it left, joined to a typed run while it comes within the history's
 *   500 ms of the input before it, and inside one input method's composition however long that
 *   pauses. A key-driven input takes its keydown's `timeStamp`, not its handling time, so a busy
 *   page neither splits keys typed close together nor joins keys typed apart (`typedTime`).
 *   The first input after a keydown can use that key only until keyup or a real focus move, and
 *   only for matching text, a native editing action, or an input method's key. A cancelled key
 *   times no input. Other inputs take their own event time.
 *   The text is taken as the host's change handler rewrites it (`normalize`), so the history
 *   already holds what the host draws next, and a paste whose line breaks the host rewrites stays
 *   one step.
 * - The run ends at an arrow key, Home, End, Page Up or Page Down that is no input method's key
 *   (`inputMethodKey`) and whose default no listener prevents, as an open picker prevents its
 *   arrows' (`caretKey`), at a pointer press, at a change of focus - another element taking the
 *   focus, though the box takes it back in the same task - and before an input whose selection
 *   differs from where the box's last change left it, as after Select All, except while an input
 *   method composes.
 * - A programmatic edit is a step of its own, closed before and after: every edit the app makes
 *   through `insertTextCommand` (a pick, a list key, a Quote reply, an attachment's reference),
 *   and a paste, a cut, a drag's deletion of text that leaves the box and a spelling replacement.
 *   Its undo puts back the selection the edit found: for an edit through `insertTextCommand`, the
 *   one its helper read before it moved the focus or the selection (`nativeEditOf`), a selection
 *   a script set among them; for any other, the one its `beforeinput` found. Its redo puts back
 *   the selection the edit settled at: for an edit through `insertTextCommand` whose helper names
 *   the selection it sets once the edit is made - a list key's selection carried through the
 *   edit, the live composer's caret at the end of the box - that one, in its direction; for any
 *   other, the one its `input` left. An edit of the app's own that finishes a drop or an input
 *   method's composition (`replaceNatively`'s `finishes`), as list typing's rewrite of the words
 *   either put in, is no step of its own: it joins that input's one step. Where it leaves the text
 *   as the drop or the composition found it, as list typing's taking back words past the box's
 *   `maxLength` does, with a move's words put back where the drag took them from, that input
 *   leaves no step at all.
 * - A drop is one undo step, whose undo puts back the selection the box held when the `drop`
 *   came, read in the capture phase before the browser moves the selection to the drop point.
 *   Text moved inside the box is two changes, a drag's deletion and the drop's insertion, which
 *   the drop's own undo group (`InputOptions.composition`) joins however far apart they lie, in
 *   whichever order the engine sends them, and also where it sends both `input`s after both
 *   changes. An edit that finishes the drop joins the same step, before or after the drag's
 *   deletion. Text dropped from another box is a step of this box alone: that box keeps the step
 *   of its own deletion. The drop's step ends at the next key, pointer press, composition or
 *   input that is none of its own, never at a change of focus between its two changes or from a
 *   task or a microtask, and ends at the selection the drop settled at, which its redo puts
 *   back. A drop the page cancels, as it cancels a file's, makes no step.
 * - A host replacing the whole draft signals `resetTextareaHistory`, including when its write
 *   leaves the text unchanged: the shared model starts afresh, with nothing to undo or redo.
 *   Earlier host-edit notes are superseded, and later notes still become steps. A box whose
 *   text differs from the history's when the binding next looks - before a key or an input,
 *   on focus, and after each commit that draws a new text (`useTextareaHistory`) - was written
 *   by its host with no `input`. Where the host noted that write as edits of the box's own
 *   (`markHostEdit`) and the box holds what those edits make, each is one undo step, in the order
 *   the hosts noted them, in whichever box of a shared draft; any other such write starts the
 *   history afresh as a fallback for a whole-draft write.
 * - An undo or a redo is written back as an edit of the browser's own over the shortest stretch
 *   that differs (`replaceInTextarea`), so React and assistant-ui take it as they take typing,
 *   then the selection the history restored is set, in its direction, and its caret kept in view.
 *   Where the browser makes no such edit (no `execCommand`, as in a unit test), the box's value is
 *   written and the host's own write takes the text. The write-back is no input of the history's.
 * - Boxes that show one shared draft keep one history for it, made by the first of them to mount
 *   and dropped with the last: an Undo in either takes back the draft's newest step, with the
 *   caret in the box that holds the focus, and the other box takes the text as its host writes
 *   it.
 */

import {
  type HistoryMark,
  TextHistory,
  type TextRange,
  type TextSnapshot,
  type UndoAction,
  undoKeyOf,
} from "@legion/proof-editor/textarea-history";
import { type RefObject, useCallback, useLayoutEffect, useRef } from "react";

import { inputMethodKey } from "../../hooks/inputMethodKey";
import {
  forgetHostEdits,
  nativeEditOf,
  refusesTyping,
  replaceInTextarea,
  selectionOf,
  takeHostEdits,
} from "./textarea-edit";

/** The keys that move the caret: each ends the typed run before it, unless an input method's or
 *  one a listener takes (`caretKey`). */
const CARET_KEYS: Record<string, true> = {
  ArrowDown: true,
  ArrowLeft: true,
  ArrowRight: true,
  ArrowUp: true,
  End: true,
  Home: true,
  PageDown: true,
  PageUp: true,
};

/** The inputs the browser makes at once rather than as typing: each is an undo step of its own.
 *  The browser's own Undo and Redo are among them, where the page could not cancel them, and a
 *  drag's two changes outside a drop the box heard, such as the deletion of text that leaves it. */
const OWN_STEP_INPUTS: Record<string, true> = {
  deleteByCut: true,
  deleteByDrag: true,
  historyRedo: true,
  historyUndo: true,
  insertFromDrop: true,
  insertFromPaste: true,
  insertFromPasteAsQuotation: true,
  insertFromYank: true,
  insertReplacementText: true,
};

/** The two changes of a drop the box heard, which make one undo step (`Drop`). */
const DROP_INPUTS: Record<string, true> = { deleteByDrag: true, insertFromDrop: true };

/** The text layout a mirror of a box copies to find where the box draws its caret. */
const TEXT_LAYOUT = [
  "fontFamily",
  "fontSize",
  "fontStyle",
  "fontWeight",
  "letterSpacing",
  "lineHeight",
  "overflowWrap",
  "paddingTop",
  "tabSize",
  "textIndent",
  "textTransform",
  "whiteSpace",
  "wordBreak",
  "wordSpacing",
] as const;

/** One undo history and the boxes that show its text: one box's own, or every mounted box of one
 *  shared draft. */
interface Model {
  readonly boxes: Set<BoxHistory>;
  readonly history: TextHistory;
}

/** The history of each shared draft, by its key, while a box that shows it is mounted. */
const sharedModels = new Map<string, Model>();

/** The binding of each mounted box, reached by a host replacing its whole draft. */
const bindings = new WeakMap<HTMLTextAreaElement, BoxHistory>();

/** Starts a mounted box's draft afresh at the text its host is writing, even where that text
 *  is unchanged. A shared draft can be named by its key when the write outlives its host's box.
 *  The model is reset synchronously, so a box unmounting in that write does not keep an old redo
 *  for another box. This neither writes to a host nor moves the focus. */
export function resetTextareaHistory(
  field: HTMLTextAreaElement | string | null,
  text: string
): void {
  const box =
    typeof field === "string"
      ? sharedModels.get(field)?.boxes.values().next().value
      : field === null
        ? undefined
        : bindings.get(field);
  box?.reset(text);
}

/** The last undo group id handed out (`InputOptions.composition`): one for each input method's
 *  composition, in whichever box it runs, and one for each drop. */
let groups = 0;

/** `range` held inside a text of `length`, in its direction. */
function within(range: TextRange, length: number): TextRange {
  const start = Math.min(range.start, length);
  const end = Math.min(range.end, length);
  const { direction } = range;
  return direction !== undefined && start < end ? { direction, end, start } : { end, start };
}

/** Times an input in epoch milliseconds, as `InputOptions.time` expects. A matching key supplies
 *  when it was typed; a held non-editing or cancelled key must not time an unrelated input.
 *  A fixed performance time origin preserves the gaps between event stamps, without sampling
 *  the wall clock afresh for each input. */
function typedTime(input: Event, key: KeyboardEvent | undefined): number {
  let stamp = input.timeStamp;
  if (key !== undefined && !key.defaultPrevented && input instanceof InputEvent) {
    const character = input.inputType === "insertText" && input.data === key.key;
    const editingKey =
      key.key.length === 1 ||
      key.key === "Enter" ||
      key.key === "Backspace" ||
      key.key === "Delete";
    const nativeEdit =
      editingKey &&
      input.inputType !== "insertText" &&
      !input.isComposing &&
      !input.inputType.includes("Composition");
    if (character || nativeEdit || inputMethodKey(key)) stamp = key.timeStamp;
  }
  return performance.timeOrigin + stamp;
}

/** A drop into a box, from its `drop` event to the next event that is none of its own: the
 *  insertion of the text it brings and, for text moved inside the box, the deletion of that text
 *  where it was, in whichever order the engine makes the two. */
interface Drop {
  /** The box's selection when the `drop` came, before the browser moved it to the drop point:
   *  what the drop's undo puts back. */
  readonly found: TextRange;
  /** The drop's undo group, which joins its two changes however far apart they lie. */
  readonly group: number;
  /** Whether the history holds a change of the drop's yet. */
  recorded: boolean;
  /** The history as it stood before the drop's first change: where the drop's changes leave the
   *  text as they found it, as list typing's taking back words past the box's `maxLength` does,
   *  the box goes back there, and the drop leaves no step. */
  mark?: HistoryMark;
}

/** Puts `history` back as it stood at `mark` where it holds the text it held then: the changes of
 *  a drop or a composition since, with an edit of the app's own that finishes either, left the
 *  text as they found it, and leave no step. Whether it went back. */
function restoreUnchanged(history: TextHistory, mark: HistoryMark | undefined): boolean {
  if (mark === undefined || history.text !== mark.text) return false;
  mark.restore();
  return true;
}

/** Scrolls `node` inside itself so its caret - the end its selection moves from - is in view. A
 *  box that does not scroll has nothing to move. Its text is laid out up to the caret in a mirror
 *  in its own text layout and at its own width, which `setSelectionRange` does not do in every
 *  engine. */
function revealCaret(node: HTMLTextAreaElement): void {
  if (node.scrollHeight <= node.clientHeight) return;
  const page = node.ownerDocument;
  const layout = page.defaultView?.getComputedStyle(node);
  if (layout === undefined) return;
  const caret = node.selectionDirection === "backward" ? node.selectionStart : node.selectionEnd;
  const mirror = page.createElement("div");
  for (const property of TEXT_LAYOUT) mirror.style[property] = layout[property];
  const sides = Number.parseFloat(layout.paddingLeft) + Number.parseFloat(layout.paddingRight);
  mirror.style.boxSizing = "content-box";
  mirror.style.left = "-10000px";
  mirror.style.position = "absolute";
  mirror.style.top = "0";
  mirror.style.visibility = "hidden";
  mirror.style.width = `${Math.max(0, node.clientWidth - sides)}px`;
  mirror.textContent = node.value.slice(0, caret);
  const mark = page.createElement("span");
  mark.textContent = "\u200b";
  mirror.append(mark);
  page.body.append(mirror);
  const top = mark.offsetTop;
  const bottom = top + mark.offsetHeight;
  mirror.remove();
  const scroll = top < node.scrollTop ? top : Math.max(node.scrollTop, bottom - node.clientHeight);
  // The box's own scroll inside itself, which keeps the caret an undo restored in view, as the
  // browser's own undo does; the document's scroll, and the reader's place in it, stay as they were.
  if (scroll !== node.scrollTop) node.scrollTop = scroll;
}

/** What the binding reaches of a box's host. */
interface BoxHost {
  /** The rewrite the host's change handler makes of what the box holds. */
  readonly normalize: (text: string) => string;
  /** The host's own write of the box's whole text. */
  readonly write: (text: string) => void;
}

/** One mounted box's part of its history: the listeners on its element, and what they read of
 *  the box between two events. */
class BoxHistory {
  readonly draft: string | undefined;
  readonly node: HTMLTextAreaElement;
  private readonly host: BoxHost;
  private readonly model: Model;
  /** The document the box is in, whose `focusin` the binding hears (`focusElsewhere`). */
  private readonly page: Document;
  /** The box's text, as its `value` read, and the history's text, as strings, when the binding
   *  last found the two the same (`holds`). */
  private agreed: { readonly box: string; readonly history: string } | undefined;
  /** The selection the browser's `beforeinput` found, for the `input` it announces. */
  private before: TextRange | undefined;
  /** Where the box's last change left its selection. */
  private changed: TextRange;
  /** A caret key pressed since the box's last key, input, drop or focus. Whether it moved the
   *  caret is known only once its dispatch is over: a listener that takes the key, such as an open
   *  picker's arrow, prevents its default, and the caret stays (`endCaretKey`). */
  private caretKey: KeyboardEvent | undefined;
  /** An input method is composing in the box, from its `compositionstart` to its
   *  `compositionend`. */
  private composing = false;
  /** The id of the box's newest composition, kept for the input that ends it, which WebKit sends
   *  after `compositionend`, until an input of no composition comes. */
  private composition: number | undefined;
  /** The history as it stood when the newest composition started: where an edit of the app's own
   *  that finishes the composition leaves the text as the composition found it, as list typing's
   *  taking back words past the box's `maxLength` does, the box goes back there, and the
   *  composition leaves no step. */
  private compositionMark: HistoryMark | undefined;
  /** The drop under way in the box, from its `drop` to the next event that is none of its own. */
  private drop: Drop | undefined;
  /** The box holds the reader's focus: it took the focus, no blur since has left the focus
   *  elsewhere, and no other element has taken it (`blurred`, `focus`, `focusElsewhere`). */
  private focused: boolean;
  /** Where the reader last left the selection, read at each key, pointer release and focus and
   *  after each change: what the undo of a host's write that came with no `input` puts back, and
   *  of an input whose `beforeinput` the browser did not send. */
  private rest: TextRange;
  /** The binding's own write-back of an undo or a redo is running. */
  private writing = false;
  /** The newest keydown, until its first input, keyup or a real focus move. A page reinsert that
   *  restores this box's focus in the same task keeps the key and its queued typing time. */
  private pressed: KeyboardEvent | undefined;

  constructor(node: HTMLTextAreaElement, draft: string | undefined, host: BoxHost) {
    this.draft = draft;
    this.host = host;
    this.node = node;
    this.page = node.ownerDocument;
    const at = selectionOf(node);
    this.changed = at;
    this.rest = at;
    this.focused = node.ownerDocument.activeElement === node;
    const shared = draft === undefined ? undefined : sharedModels.get(draft);
    this.model = shared ?? { boxes: new Set(), history: new TextHistory(node.value, at) };
    if (draft !== undefined && shared === undefined) sharedModels.set(draft, this.model);
    this.model.boxes.add(this);
    bindings.set(node, this);
    for (const [type, listener] of this.listeners) node.addEventListener(type, listener, true);
    this.page.addEventListener("focusin", this.focusElsewhere, true);
  }

  unbind(): void {
    for (const [type, listener] of this.listeners) {
      this.node.removeEventListener(type, listener, true);
    }
    bindings.delete(this.node);
    this.page.removeEventListener("focusin", this.focusElsewhere, true);
    this.model.boxes.delete(this);
    if (
      this.draft !== undefined &&
      this.model.boxes.size === 0 &&
      sharedModels.get(this.draft) === this.model
    ) {
      sharedModels.delete(this.draft);
    }
  }

  private endCaretKey(): void {
    const key = this.caretKey;
    this.caretKey = undefined;
    if (key !== undefined && !key.defaultPrevented) this.model.history.close();
  }

  /** A host's whole-draft write supersedes earlier noted edits; edits noted after it start from
   *  this text and still become steps when the host draws them. */
  reset(text: string): void {
    const at = within(selectionOf(this.node), text.length);
    forgetHostEdits(Array.from(this.model.boxes, (box) => box.node));
    this.model.history.reset(text, at);
    for (const box of this.model.boxes) {
      box.drop = undefined;
      box.before = undefined;
      box.changed = within(selectionOf(box.node), text.length);
      box.rest = box.changed;
    }
  }

  /** Takes in a change of the box that came with no `input`. A write of the box's host is one undo
   *  step for each edit the hosts of the draft's boxes noted of the box's own (`markHostEdit`), in
   *  the order they noted them, where the box holds what those edits make; any other is a fresh
   *  history at the box's text. A change the browser made for `drop` before it sent the change's
   *  `input` - an engine can make both changes of a move before it sends either `input` - joins
   *  the drop's step. The binding's own write-back is no such change, though the box can take the
   *  focus in it (`replaceInTextarea`). */
  look(drop?: Drop): void {
    const { history } = this.model;
    const text = this.node.value;
    if (this.writing || this.holds(text)) return;
    const taken = takeHostEdits(
      Array.from(this.model.boxes, (box) => box.node),
      history.text
    );
    const at = selectionOf(this.node);
    if (taken !== undefined && taken.texts.at(-1) === text) {
      // The first edit undoes to the selection its box held as the host noted it; each edit leaves
      // the selection where the box's write left it, as far as its text reaches.
      let before = within(taken.found, history.text.length);
      for (const edited of taken.texts) {
        const after = within(at, edited.length);
        history.close();
        history.input(before, { ...after, text: edited });
        before = after;
      }
      history.close();
    } else if (drop === undefined) {
      this.drop = undefined;
      history.reset(text, at);
    } else {
      const normalized = this.host.normalize(text);
      this.recordDrop(drop, this.changed, within(at, normalized.length), normalized);
      return;
    }
    this.changed = at;
    this.rest = at;
  }

  /** Whether the box's text, `text` as its `value` read, is the history's. The two are first held
   *  against the strings the binding last found the same (`agreed`): a string equals itself at
   *  once, and engines give back the same string while a text has not changed, where two strings
   *  that are not the same string are compared character by character. */
  private holds(text: string): boolean {
    const held = this.model.history.text;
    const agreed = this.agreed;
    if (agreed !== undefined && text === agreed.box && held === agreed.history) return true;
    if (text !== held) return false;
    this.agreed = { box: text, history: held };
    return true;
  }

  /** Records a change of `drop`'s, from `before` to `after` and `text`: the drop's first change
   *  starts a step from the selection the drop found, which the drop's undo puts back, and each
   *  later one joins that step by the drop's group, with no close between them. Changes that
   *  leave the text as the drop found it leave no step (`Drop.mark`). */
  private recordDrop(drop: Drop, before: TextRange, after: TextRange, text: string): void {
    const { history } = this.model;
    const old = history.text;
    if (!drop.recorded) {
      drop.mark = history.mark();
      history.close();
    }
    history.input(
      within(drop.recorded ? before : drop.found, old.length),
      { ...after, text },
      { composition: drop.group }
    );
    if (restoreUnchanged(history, drop.mark)) drop.recorded = false;
    else if (history.text !== old) drop.recorded = true;
    this.changed = after;
    this.rest = after;
  }

  /** Ends the drop under way, and its undo step with it, at the selection the drop settled at:
   *  the browser can move the selection after the drop's last `input`, with no event the box
   *  hears, and a redo of the drop puts that selection back (`TextHistory.select`). A key, a
   *  pointer press, a composition, a `beforeinput` or another drop ends the drop before it moves
   *  the selection. An `input` that came with no `beforeinput` ends it once it has changed the
   *  box, whose selection is then the input's: the box holds a text the history has not taken,
   *  and the drop's step keeps the selection its last input left. An edit of the app's own found
   *  the box holding the drop's text, before it selected the stretch it writes, whether or not the
   *  engine sends its `beforeinput`: the drop settled at the selection the edit found
   *  (`nativeEditOf`). */
  private endDrop(): void {
    if (this.drop?.recorded === true) {
      const { history } = this.model;
      const found = nativeEditOf(this.node)?.found;
      if (found !== undefined || this.holds(this.node.value)) {
        history.select(within(found ?? selectionOf(this.node), history.text.length));
      }
      history.close();
    }
    this.drop = undefined;
  }

  /** Whether `event` is an input method's: one of its composition, as `isComposing` or its type
   *  marks it, or one WebKit sends for the composition after its `compositionend`. */
  private composes(event: Event): boolean {
    if (this.composing) return true;
    return (
      event instanceof InputEvent && (event.isComposing || event.inputType.includes("Composition"))
    );
  }

  /** Runs `action` and writes what it restores back into the box the reader is in: this box, or
   *  another box of the same draft where that one holds the focus, since WebKit sends its own
   *  Undo and Redo to the box of its last native edit, which need not be the box the reader is
   *  in. A box that takes no typing takes no undo either. As in a native box, an undo restores
   *  the selection its step started from and a redo the one the step ended at, so where the
   *  box's selection stands at the key changes neither. */
  private answer(action: UndoAction): void {
    const active = this.node.ownerDocument.activeElement;
    let target: BoxHistory = this;
    for (const box of this.model.boxes) if (box.node === active) target = box;
    if (refusesTyping(target.node)) return;
    const { history } = this.model;
    const restored = action === "undo" ? history.undo() : history.redo();
    if (restored !== null) target.writeBack(restored);
  }

  private writeBack({ direction, end, start, text }: TextSnapshot): void {
    const { node } = this;
    const current = node.value;
    const shorter = Math.min(current.length, text.length);
    let from = 0;
    while (from < shorter && current.charCodeAt(from) === text.charCodeAt(from)) from++;
    let back = 0;
    while (
      back < shorter - from &&
      current.charCodeAt(current.length - 1 - back) === text.charCodeAt(text.length - 1 - back)
    ) {
      back++;
    }
    this.writing = true;
    try {
      const edit = replaceInTextarea(
        node,
        from,
        current.length - back,
        text.slice(from, text.length - back)
      );
      if (edit !== "made" || node.value !== text) {
        // Written first, so the host's write draws what the box holds and moves no selection.
        node.value = text;
        this.host.write(text);
      }
    } finally {
      this.writing = false;
    }
    node.setSelectionRange(start, end, direction ?? "none");
    revealCaret(node);
    const at = selectionOf(node);
    this.changed = at;
    this.rest = at;
  }

  private readonly keyDown = (event: Event) => {
    const key = event as KeyboardEvent;
    this.endCaretKey();
    this.pressed = key;
    this.endDrop();
    this.look();
    this.rest = selectionOf(this.node);
    const action = undoKeyOf(key);
    if (action !== null) {
      key.preventDefault();
      this.answer(action);
      return;
    }
    if (CARET_KEYS[key.key] === true && !inputMethodKey(key)) this.caretKey = key;
  };

  /** A key's input comes right after its `keydown`, ahead of every key event after it, so no input
   *  after a `keyup` is the input of a key pressed before it. */
  private readonly keyUp = () => {
    this.pressed = undefined;
    this.settle();
  };

  private readonly beforeInput = (event: Event) => {
    if (this.writing) return;
    this.endCaretKey();
    const type = event instanceof InputEvent ? event.inputType : "";
    const drop = this.dropOf(type);
    if (drop === undefined) this.endDrop();
    this.look(drop);
    const action = type === "historyUndo" ? "undo" : type === "historyRedo" ? "redo" : null;
    if (action !== null && event.cancelable) {
      event.preventDefault();
      this.answer(action);
      return;
    }
    const at = selectionOf(this.node);
    this.before = at;
    // A change of the drop's joins the drop's one step, with no close before it (`recordDrop`),
    // and so does an edit of the app's own that finishes the composition (`finishesComposition`).
    if (drop !== undefined || this.finishesComposition()) return;
    const moved =
      at.start !== this.changed.start ||
      at.end !== this.changed.end ||
      at.direction !== this.changed.direction;
    if (
      nativeEditOf(this.node) !== undefined ||
      OWN_STEP_INPUTS[type] === true ||
      (moved && !this.composes(event))
    ) {
      this.model.history.close();
    }
  };

  /** Whether the input now is an edit of the app's own that finishes the box's newest composition
   *  (`nativeEditOf`'s `finishes`), as list typing's rewrite of composed words, which joins the
   *  composition's one step. */
  private finishesComposition(): boolean {
    return nativeEditOf(this.node)?.finishes === "composition" && this.composition !== undefined;
  }

  /** The drop under way where an input of `type` is a change of its: one of a drop's own two
   *  changes, or an edit of the app's own that finishes the drop (`nativeEditOf`'s `finishes`),
   *  as list typing's rewrite of dropped words, which joins the drop's one step in whichever order
   *  it comes among the drop's changes. */
  private dropOf(type: string): Drop | undefined {
    const ofDrop = DROP_INPUTS[type] === true || nativeEditOf(this.node)?.finishes === "drop";
    return ofDrop ? this.drop : undefined;
  }

  private readonly input = (event: Event) => {
    if (this.writing) return;
    this.endCaretKey();
    const key = this.pressed;
    this.pressed = undefined;
    const type = event instanceof InputEvent ? event.inputType : "";
    const drop = this.dropOf(type);
    const announced = this.before;
    this.before = undefined;
    const value = this.node.value;
    const text = this.host.normalize(value);
    // An edit of the app's own can name the selection its helper sets once the edit is made,
    // after this `input`: the step ends there, and its redo puts that selection back.
    const native = nativeEditOf(this.node);
    const after = within(native?.settled ?? selectionOf(this.node), text.length);
    if (drop !== undefined) {
      this.composition = undefined;
      this.recordDrop(drop, announced ?? this.changed, after, text);
      return;
    }
    this.endDrop();
    const { history } = this.model;
    // An edit of the app's own selected the stretch it writes before writing it, and Chromium and
    // Firefox send it no `beforeinput`: its undo puts back the selection its helper found.
    const found = native?.found;
    const before = found ?? announced ?? this.rest;
    const finishes = this.finishesComposition();
    const composes = finishes || this.composes(event);
    // Deleting a selection outside a composition ends the step, so subsequent typing undoes to
    // the text the deletion left. An input method can delete its selected provisional word
    // during a composition; that deletion must stay in the composition's one step.
    const ownStep =
      !finishes &&
      (found !== undefined ||
        OWN_STEP_INPUTS[type] === true ||
        (!composes && type.startsWith("delete") && before.start !== before.end));
    if (composes) this.composition ??= ++groups;
    else this.composition = undefined;
    if (ownStep) history.close();
    history.input(
      within(before, history.text.length),
      { ...after, text },
      { composition: this.composition, time: typedTime(event, key) }
    );
    if (ownStep) history.close();
    if (finishes) restoreUnchanged(history, this.compositionMark);
    // The box holds what the history now holds, unless the host rewrites it.
    if (text === value) this.agreed = { box: value, history: history.text };
    this.changed = after;
    this.rest = after;
  };

  private readonly compositionStart = () => {
    this.endDrop();
    this.composing = true;
    this.composition = ++groups;
    this.compositionMark = this.model.history.mark();
  };

  private readonly compositionEnd = () => {
    this.composing = false;
  };

  /** A drop, heard in the capture phase on the box, ahead of the box's other listeners and before
   *  the browser moves the selection to the drop point or changes the text. A drop the page
   *  cancels changes nothing, and its record makes no step. */
  private readonly dropped = () => {
    this.endCaretKey();
    this.endDrop();
    this.look();
    this.drop = { found: selectionOf(this.node), group: ++groups, recorded: false };
  };

  /** A change of focus ends the current undo step, but for a drop's that has a change in it: the
   *  drop's other change may still come, and only an event that is none of the drop's own ends
   *  its step (`endDrop`). */
  private readonly focusMoved = () => {
    this.pressed = undefined;
    if (this.drop?.recorded !== true) this.model.history.close();
  };

  /** A blur that names the element the focus goes to is a change of focus. One that names none is
   *  a change of focus once its task ends with the focus elsewhere: a commit that moves or
   *  re-inserts the box's node blurs it so, and React focuses it again before the commit ends
   *  (`restoreSelection`), so the reader's focus never left the box and the typed run goes on.
   *  The check runs before any later event the box hears. Another element's focus before the
   *  box takes the focus back is a change of focus at once (`focusElsewhere`). A same-task refocus
   *  keeps the pending key: its input can follow the page's reinsert in the key's own task. */
  private readonly blurred = (event: Event) => {
    if (event instanceof FocusEvent && event.relatedTarget !== null) {
      this.focused = false;
      this.focusMoved();
      return;
    }
    queueMicrotask(() => {
      if (this.node.ownerDocument.activeElement === this.node) return;
      this.focused = false;
      this.focusMoved();
    });
  };

  /** Another element taking the focus while the box holds it is a change of focus, though the box
   *  takes the focus back in the same task, where the check at the end of the task of a blur that
   *  names no element finds the box focused again (`blurred`). The box's own focus is none, also
   *  one an engine gives it again with no blur before it when a commit moves it (`focus`). */
  private readonly focusElsewhere = (event: Event) => {
    if (event.target === this.node || !this.focused) return;
    this.focused = false;
    this.focusMoved();
  };

  /** The focus a drop gives a box can come after the browser changed its text and before the
   *  change's `input`, so a change seen here while a drop is under way joins the drop's step. A
   *  focus is a change of focus where the box had left the focus, or where it names the element
   *  the focus comes from. A focus that comes while the box still holds the focus and names no
   *  such element is none: the one React gives the box back in the task of its blur, with no
   *  other element's focus between (`blurred`, `focusElsewhere`), or one an engine gives a box a
   *  commit re-inserted with no blur before it. */
  private readonly focus = (event: Event) => {
    this.endCaretKey();
    this.look(this.drop);
    if (!this.focused || (event instanceof FocusEvent && event.relatedTarget !== null)) {
      this.focusMoved();
    }
    this.focused = true;
    this.rest = selectionOf(this.node);
  };

  private readonly press = () => {
    this.endDrop();
    this.model.history.close();
  };

  private readonly settle = () => {
    this.rest = selectionOf(this.node);
  };

  private readonly listeners: readonly (readonly [string, (event: Event) => void])[] = [
    ["beforeinput", this.beforeInput],
    ["blur", this.blurred],
    ["compositionend", this.compositionEnd],
    ["compositionstart", this.compositionStart],
    ["drop", this.dropped],
    ["focus", this.focus],
    ["input", this.input],
    ["keydown", this.keyDown],
    ["keyup", this.keyUp],
    ["pointerdown", this.press],
    ["pointerup", this.settle],
  ];
}

export interface TextareaHistoryOptions {
  /** The shared draft the box shows, by a key of the host's, where other mounted boxes may show
   *  it too: every box under one key keeps one history (`MentionField`'s `sharedDraft`). None for
   *  a box whose text is its own. */
  readonly draft?: string;
  /** The host's handle on its textarea, assigned on attach and cleared on detach. A host that
   *  shares its handle with an alternative input can keep that handle too. */
  readonly hostRef?:
    | RefObject<HTMLTextAreaElement | null>
    | RefObject<HTMLInputElement | HTMLTextAreaElement | null>;
  /** The rewrite the host's change handler makes of what the box holds - a title's line break
   *  read as a space, say - which the binding takes each input's text through, so the history
   *  holds what the host draws. None for a host that draws what the box holds. */
  readonly normalize?: (text: string) => string;
  /** The text the host draws in the box: each commit that draws another is a moment the binding
   *  looks at the box for a write of the host's that came with no `input`. */
  readonly value: string;
  /** The host's own write of the box's whole text, as its change handler makes it: where the
   *  browser makes no native edit, an undo or a redo reaches the host through it. */
  readonly write: (text: string) => void;
}

/**
 * Keeps the undo history of the textarea the returned callback ref is given, for as long as it
 * holds it (the head of this file says what the history does). The ref is the same function for
 * the life of the component, so the box is bound once per element; a host that keeps its own ref
 * to the box passes it as `hostRef`, and one that binds listeners of its own calls the returned
 * callback from a stable callback of its own.
 */
export function useTextareaHistory({
  draft,
  hostRef,
  normalize,
  value,
  write,
}: TextareaHistoryOptions): (node: HTMLTextAreaElement | null) => void {
  const host = useRef({ draft, hostRef, normalize, write });
  host.current = { draft, hostRef, normalize, write };
  const bound = useRef<BoxHistory | null>(null);
  const attach = useCallback((node: HTMLTextAreaElement | null) => {
    bound.current?.unbind();
    if (host.current.hostRef !== undefined) host.current.hostRef.current = node;
    bound.current =
      node === null
        ? null
        : new BoxHistory(node, host.current.draft, {
            normalize: (text) => host.current.normalize?.(text) ?? text,
            write: (text) => host.current.write(text),
          });
  }, []);
  // A box that comes to show another draft takes that draft's history.
  useLayoutEffect(() => {
    const box = bound.current;
    if (box !== null && box.draft !== draft) attach(box.node);
  }, [attach, draft]);
  // `value` is the trigger: each commit that draws another text is a moment to look at the box,
  // which the binding reads itself, as the host's commit left it.
  useLayoutEffect(() => {
    bound.current?.look();
  }, [value]);
  return attach;
}
