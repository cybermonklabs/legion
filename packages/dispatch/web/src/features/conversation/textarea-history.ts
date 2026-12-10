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
 *   500 ms and inside one input method's composition however long that pauses. The text is taken
 *   as the host's change handler rewrites it (`normalize`), so the history already holds what the
 *   host draws next, and a paste whose line breaks the host rewrites stays one step.
 * - The run ends at an arrow key, Home, End, Page Up or Page Down that is no input method's key
 *   (`inputMethodKey`), at a pointer press, at a change of focus, and before an input whose
 *   selection differs from where the box's last change left it, as after Select All, except
 *   while an input method composes.
 * - A programmatic edit is a step of its own, closed before and after: every edit the app makes
 *   through `insertTextCommand` (a pick, a list key, a Quote reply, an attachment's reference),
 *   and a paste, a cut, a drop, a drag's deletion and a spelling replacement. Its undo puts the
 *   caret back where the reader left it before the edit moved it (`rest`).
 * - A box whose text differs from the history's when the binding next looks - before a key or an
 *   input, on focus, and after each commit that draws a new text (`useTextareaHistory`) - was
 *   written by its host with no `input`. Where the host noted that write as an edit of the box's
 *   own (`markHostEdit`) and the box holds what that edit makes, it is one undo step; any other
 *   such write replaced the whole draft - a draft restored, a prefill, a reset after a send or a
 *   discard, a dialog's opening text - and starts the history afresh, so no Undo brings back text
 *   that was sent, discarded or replaced.
 * - An undo or a redo is written back as an edit of the browser's own over the shortest stretch
 *   that differs (`replaceInTextarea`), so React and assistant-ui take it as they take typing,
 *   then the selection the history restored is set and its caret kept in view. Where the browser
 *   makes no such edit (no `execCommand`, as in a unit test), the box's value is written and the
 *   host's own write takes the text. The write-back is no input of the history's.
 * - Boxes that show one shared draft keep one history for it, made by the first of them to mount
 *   and dropped with the last: an Undo in either takes back the draft's newest step, with the
 *   caret in the box that holds the focus, and the other box takes the text as its host writes
 *   it.
 */

import {
  TextHistory,
  type TextRange,
  type TextSnapshot,
  type UndoAction,
  undoKeyOf,
} from "@legion/proof-editor/textarea-history";
import { useCallback, useLayoutEffect, useRef } from "react";

import { inputMethodKey } from "../../hooks/inputMethodKey";
import {
  nativeEditInProgress,
  refusesTyping,
  replaceInTextarea,
  takeHostEdits,
} from "./textarea-edit";

/** The keys that move the caret: each ends the typed run before it, unless an input method's. */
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
 *  The browser's own Undo and Redo are among them, where the page could not cancel them. */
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

/** The last composition id handed out: one per composition, in whichever box it runs. */
let compositions = 0;

/** `range` held inside a text of `length`. */
function within(range: TextRange, length: number): TextRange {
  return { end: Math.min(range.end, length), start: Math.min(range.start, length) };
}

/** The box's selection, held inside its text: a value written with CR LF reads with LF alone, and
 *  a DOM that counts the CRs in the selection (happy-dom) would put it past the text's end. */
function selectionOf(node: HTMLTextAreaElement): TextRange {
  return within({ end: node.selectionEnd, start: node.selectionStart }, node.value.length);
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
  if (top < node.scrollTop) node.scrollTop = top;
  else if (bottom > node.scrollTop + node.clientHeight) node.scrollTop = bottom - node.clientHeight;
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
  /** The selection the browser's `beforeinput` found, for the `input` it announces. */
  private before: TextRange | undefined;
  /** Where the box's last change left its selection. */
  private changed: TextRange;
  /** An input method is composing in the box, from its `compositionstart` to its
   *  `compositionend`. */
  private composing = false;
  /** The id of the box's newest composition, kept for the input that ends it, which WebKit sends
   *  after `compositionend`, until an input of no composition comes. */
  private composition: number | undefined;
  /** Where the reader last left the selection, read at each key, pointer release and focus and
   *  after each change: what a programmatic edit's undo puts back, since the edit moves the
   *  selection to the stretch it writes before its `input` comes. */
  private rest: TextRange;
  /** The binding's own write-back of an undo or a redo is running. */
  private writing = false;

  constructor(node: HTMLTextAreaElement, draft: string | undefined, host: BoxHost) {
    this.draft = draft;
    this.host = host;
    this.node = node;
    const at = selectionOf(node);
    this.changed = at;
    this.rest = at;
    const shared = draft === undefined ? undefined : sharedModels.get(draft);
    this.model = shared ?? { boxes: new Set(), history: new TextHistory(node.value, at) };
    if (draft !== undefined && shared === undefined) sharedModels.set(draft, this.model);
    this.model.boxes.add(this);
    for (const [type, listener] of this.listeners) node.addEventListener(type, listener, true);
  }

  unbind(): void {
    for (const [type, listener] of this.listeners) {
      this.node.removeEventListener(type, listener, true);
    }
    this.model.boxes.delete(this);
    if (
      this.draft !== undefined &&
      this.model.boxes.size === 0 &&
      sharedModels.get(this.draft) === this.model
    ) {
      sharedModels.delete(this.draft);
    }
  }

  /** Takes in a write of the box's host that came with no `input`: one undo step where the host
   *  noted it as an edit of the box's own and the box holds what that edit makes, else a fresh
   *  history at the box's text. The binding's own write-back is no such write, though the box can
   *  take the focus in it (`replaceInTextarea`). */
  look(): void {
    const { history } = this.model;
    const text = this.node.value;
    if (this.writing || text === history.text) return;
    const edited = this.takeEdits(history.text);
    const at = selectionOf(this.node);
    if (edited === text) {
      history.close();
      history.input(within(this.rest, history.text.length), { ...at, text });
      history.close();
    } else {
      history.reset(text, at);
    }
    this.changed = at;
    this.rest = at;
  }

  /** The text the edits noted for the draft's boxes make of `text`, and the notes go. */
  private takeEdits(text: string): string | undefined {
    let edited: string | undefined;
    for (const box of this.model.boxes) {
      const next = takeHostEdits(box.node, edited ?? text);
      if (next !== undefined) edited = next;
    }
    return edited;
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
   *  in. A box that takes no typing takes no undo either. */
  private answer(action: UndoAction): void {
    const active = this.node.ownerDocument.activeElement;
    let target: BoxHistory = this;
    for (const box of this.model.boxes) if (box.node === active) target = box;
    if (refusesTyping(target.node)) return;
    const { history } = this.model;
    const restored = action === "undo" ? history.undo() : history.redo();
    if (restored !== null) target.writeBack(restored);
  }

  private writeBack({ end, start, text }: TextSnapshot): void {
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
    node.setSelectionRange(start, end);
    revealCaret(node);
    const at = selectionOf(node);
    this.changed = at;
    this.rest = at;
  }

  private readonly keyDown = (event: Event) => {
    const key = event as KeyboardEvent;
    this.look();
    this.rest = selectionOf(this.node);
    const action = undoKeyOf(key);
    if (action !== null) {
      key.preventDefault();
      this.answer(action);
      return;
    }
    if (CARET_KEYS[key.key] === true && !inputMethodKey(key)) this.model.history.close();
  };

  private readonly beforeInput = (event: Event) => {
    if (this.writing) return;
    const type = event instanceof InputEvent ? event.inputType : "";
    this.look();
    const action = type === "historyUndo" ? "undo" : type === "historyRedo" ? "redo" : null;
    if (action !== null && event.cancelable) {
      event.preventDefault();
      this.answer(action);
      return;
    }
    const at = selectionOf(this.node);
    this.before = at;
    const moved = at.start !== this.changed.start || at.end !== this.changed.end;
    if (nativeEditInProgress() || OWN_STEP_INPUTS[type] === true) {
      this.model.history.close();
    } else if (moved && !this.composes(event)) {
      this.model.history.close();
    }
  };

  private readonly input = (event: Event) => {
    if (this.writing) return;
    const type = event instanceof InputEvent ? event.inputType : "";
    const { history } = this.model;
    const native = nativeEditInProgress();
    // An edit of the app's own selected the stretch it writes before writing it, and Chromium and
    // Firefox send it no `beforeinput`: its undo puts back where the reader left the caret.
    const before = native ? this.rest : (this.before ?? this.rest);
    this.before = undefined;
    const composes = this.composes(event);
    // Deleting a selection outside a composition ends the step, so subsequent typing undoes to
    // the text the deletion left. An input method can delete its selected provisional word
    // during a composition; that deletion must stay in the composition's one step.
    const ownStep =
      native ||
      OWN_STEP_INPUTS[type] === true ||
      (!composes && type.startsWith("delete") && before.start !== before.end);
    if (composes) this.composition ??= ++compositions;
    else this.composition = undefined;
    if (ownStep) history.close();
    const text = this.host.normalize(this.node.value);
    const after = within(selectionOf(this.node), text.length);
    history.input(
      within(before, history.text.length),
      { ...after, text },
      { composition: this.composition }
    );
    if (ownStep) history.close();
    this.changed = after;
    this.rest = after;
  };

  private readonly compositionStart = () => {
    this.composing = true;
    this.composition = ++compositions;
  };

  private readonly compositionEnd = () => {
    this.composing = false;
  };

  private readonly focus = () => {
    this.look();
    this.model.history.close();
    this.rest = selectionOf(this.node);
  };

  private readonly close = () => {
    this.model.history.close();
  };

  private readonly settle = () => {
    this.rest = selectionOf(this.node);
  };

  private readonly listeners: readonly (readonly [string, (event: Event) => void])[] = [
    ["beforeinput", this.beforeInput],
    ["blur", this.close],
    ["compositionend", this.compositionEnd],
    ["compositionstart", this.compositionStart],
    ["focus", this.focus],
    ["input", this.input],
    ["keydown", this.keyDown],
    ["keyup", this.settle],
    ["pointerdown", this.close],
    ["pointerup", this.settle],
  ];
}

export interface TextareaHistoryOptions {
  /** The shared draft the box shows, by a key of the host's, where other mounted boxes may show
   *  it too: every box under one key keeps one history (`MentionField`'s `sharedDraft`). None for
   *  a box whose text is its own. */
  readonly draft?: string;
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
 * the life of the component, so the box is bound once per element; a box whose host composes it
 * with refs of its own calls it from a stable callback of its own too.
 */
export function useTextareaHistory({
  draft,
  normalize,
  value,
  write,
}: TextareaHistoryOptions): (node: HTMLTextAreaElement | null) => void {
  const host = useRef({ draft, normalize, write });
  host.current = { draft, normalize, write };
  const bound = useRef<BoxHistory | null>(null);
  const attach = useCallback((node: HTMLTextAreaElement | null) => {
    bound.current?.unbind();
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
