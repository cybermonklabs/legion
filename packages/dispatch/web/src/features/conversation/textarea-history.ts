import {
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

const DROP_INPUTS: Record<string, true> = { deleteByDrag: true, insertFromDrop: true };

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

interface Model {
  readonly boxes: Set<BoxHistory>;
  readonly history: TextHistory;
}

const sharedModels = new Map<string, Model>();

const bindings = new WeakMap<HTMLTextAreaElement, BoxHistory>();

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

let groups = 0;

function within(range: TextRange, length: number): TextRange {
  const start = Math.min(range.start, length);
  const end = Math.min(range.end, length);
  const { direction } = range;
  return direction !== undefined && start < end ? { direction, end, start } : { end, start };
}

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

interface Drop {
  readonly found: TextRange;
  readonly group: number;
  recorded: boolean;
}

export function revealCaret(node: HTMLTextAreaElement): void {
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
  mark.style.display = "inline-block";
  mark.style.height = "1lh";
  mark.style.verticalAlign = "top";
  mark.style.width = "0";
  mirror.append(mark);
  page.body.append(mirror);
  const top = mark.offsetTop;
  const bottom = top + mark.offsetHeight;
  mirror.remove();
  const scroll = top < node.scrollTop ? top : Math.max(node.scrollTop, bottom - node.clientHeight);
  // browser's own undo does; the document's scroll, and the reader's place in it, stay as they were.
  if (scroll !== node.scrollTop) node.scrollTop = scroll;
}

interface BoxHost {
  readonly normalize: (text: string) => string;
  readonly write: (text: string) => void;
}

class BoxHistory {
  readonly draft: string | undefined;
  readonly node: HTMLTextAreaElement;
  private readonly host: BoxHost;
  private readonly model: Model;
  private readonly page: Document;
  private agreed: { readonly box: string; readonly history: string } | undefined;
  private before: TextRange | undefined;
  private changed: TextRange;
  private caretKey: KeyboardEvent | undefined;
  private composing = false;
  private composition: number | undefined;
  private drop: Drop | undefined;
  private focused: boolean;
  private rest: TextRange;
  private writing = false;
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

  private holds(text: string): boolean {
    const held = this.model.history.text;
    const agreed = this.agreed;
    if (agreed !== undefined && text === agreed.box && held === agreed.history) return true;
    if (text !== held) return false;
    this.agreed = { box: text, history: held };
    return true;
  }

  private recordDrop(drop: Drop, before: TextRange, after: TextRange, text: string): void {
    const { history } = this.model;
    const old = history.text;
    if (!drop.recorded) history.close();
    history.input(
      within(drop.recorded ? before : drop.found, old.length),
      { ...after, text },
      { composition: drop.group }
    );
    if (history.text !== old) drop.recorded = true;
    this.changed = after;
    this.rest = after;
  }

  private endDrop(): void {
    if (this.drop?.recorded === true) {
      const { history } = this.model;
      if (this.holds(this.node.value)) {
        history.select(within(selectionOf(this.node), history.text.length));
      }
      history.close();
    }
    this.drop = undefined;
  }

  private composes(event: Event): boolean {
    if (this.composing) return true;
    return (
      event instanceof InputEvent && (event.isComposing || event.inputType.includes("Composition"))
    );
  }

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

  private readonly keyUp = () => {
    this.pressed = undefined;
    this.settle();
  };

  private readonly beforeInput = (event: Event) => {
    if (this.writing) return;
    this.endCaretKey();
    const type = event instanceof InputEvent ? event.inputType : "";
    const drop = DROP_INPUTS[type] === true ? this.drop : undefined;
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
    if (drop !== undefined) return;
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

  private readonly input = (event: Event) => {
    if (this.writing) return;
    this.endCaretKey();
    const key = this.pressed;
    this.pressed = undefined;
    const type = event instanceof InputEvent ? event.inputType : "";
    const drop = DROP_INPUTS[type] === true ? this.drop : undefined;
    const announced = this.before;
    this.before = undefined;
    const value = this.node.value;
    const text = this.host.normalize(value);
    const native = nativeEditOf(this.node);
    const after = within(native?.settled ?? selectionOf(this.node), text.length);
    if (drop !== undefined) {
      this.composition = undefined;
      this.recordDrop(drop, announced ?? this.changed, after, text);
      return;
    }
    this.endDrop();
    const { history } = this.model;
    const found = native?.found;
    const before = found ?? announced ?? this.rest;
    const composes = this.composes(event);
    const ownStep =
      found !== undefined ||
      OWN_STEP_INPUTS[type] === true ||
      (!composes && type.startsWith("delete") && before.start !== before.end);
    if (composes) this.composition ??= ++groups;
    else this.composition = undefined;
    if (ownStep) history.close();
    history.input(
      within(before, history.text.length),
      { ...after, text },
      { composition: this.composition, time: typedTime(event, key) }
    );
    if (ownStep) history.close();
    if (text === value) this.agreed = { box: value, history: history.text };
    this.changed = after;
    this.rest = after;
  };

  private readonly compositionStart = () => {
    this.endDrop();
    this.composing = true;
    this.composition = ++groups;
  };

  private readonly compositionEnd = () => {
    this.composing = false;
  };

  private readonly dropped = () => {
    this.endCaretKey();
    this.endDrop();
    this.look();
    this.drop = { found: selectionOf(this.node), group: ++groups, recorded: false };
  };

  private readonly focusMoved = () => {
    this.pressed = undefined;
    if (this.drop?.recorded !== true) this.model.history.close();
  };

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

  private readonly focusElsewhere = (event: Event) => {
    if (event.target === this.node || !this.focused) return;
    this.focused = false;
    this.focusMoved();
  };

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
  readonly draft?: string;
  readonly hostRef?:
    | RefObject<HTMLTextAreaElement | null>
    | RefObject<HTMLInputElement | HTMLTextAreaElement | null>;
  readonly normalize?: (text: string) => string;
  readonly value: string;
  readonly write: (text: string) => void;
}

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
  useLayoutEffect(() => {
    const box = bound.current;
    if (box !== null && box.draft !== draft) attach(box.node);
  }, [attach, draft]);
  // biome-ignore lint/correctness/useExhaustiveDependencies: `value` is the trigger: each commit that draws another text is a moment to look at the box, which the binding reads itself, as the host's commit left it
  useLayoutEffect(() => {
    bound.current?.look();
  }, [value]);
  return attach;
}
