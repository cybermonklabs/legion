import type { DispatchWritingBoxRow } from "@legion/contracts";
import { cancelListTabExit } from "@legion/proof-editor/list-tab-exit";
import {
  type ClipboardEvent,
  type DragEvent,
  type KeyboardEvent,
  type ReactNode,
  type Ref,
  type SyntheticEvent,
  useCallback,
  useEffect,
  useId,
  useImperativeHandle,
  useLayoutEffect,
  useMemo,
  useRef,
  useState,
} from "react";

import { movePageFocus } from "../../components/focus-place";
import { abortOnReaderAct, claimUnacted } from "../../components/reader-acts";
import { useTooltips } from "../../components/tooltips";
import { inputMethodKey } from "../../hooks/inputMethodKey";
import {
  focusBorder,
  pageHairBorder,
  pagePaperBg,
  textPrimaryOnSurface,
} from "../../theme/classes";
import {
  inputClasses,
  pageInkText,
  pageMutedText,
  textSecondaryOnSurface,
} from "../../theme/shell-classes";
import { draftParties } from "../refs/party-references";
import { RefPickerList } from "../refs/RefPickerList";
import {
  applyInsertion,
  pickerWordsFor,
  REF_PICKER_DEFAULT_WORDS,
  type RefPickerInsertion,
  type RefPickerWords,
} from "../refs/ref-picker";
import { useRefPicker } from "../refs/useRefPicker";
import type { TextEditRange } from "./block-spans";
import { replaceInTextareaOrNote } from "./textarea-edit";
import { useTextareaHistory } from "./textarea-history";
import { type NewlineKey, textareaListNewline } from "./textarea-list-keys";
import { textareaListKey } from "./textarea-list-tab";

/** Default colours on the issue page inside `NoTooltips`. The picker keeps its own colours. */
const ON_PAGE = {
  field: `${pageHairBorder} ${pagePaperBg} ${pageInkText} placeholder:text-page-quiet ${focusBorder}`,
  label: pageMutedText,
  mentions: `${pageHairBorder} ${pageInkText}`,
} as const;

/** The parties a pick can name - the sessions the registry lists and the roles they hold - are
 *  `features/refs/party-options.ts`, not this file: the picker builds its agent and role rows
 *  from them, and this field hosts that picker, so holding them here would make the two modules
 *  import each other (`noImportCycles`). */

/** How tall a box drawn in a host's look grows before it scrolls inside itself: the issue page's
 *  line, as the prototype's `#ctext` does. */
const LOOK_LINE_MAX = 150;

/** Fits a box to what it holds, up to `maximumHeight`, returning its natural minimum height.
 *  `scrollHeight` is never less than the box's inner height, so a reading taken where the box
 *  stands is exact only when the text needs at least that height: at the box's natural minimum, or
 *  after text was only added (`grown`), which can take more lines but never fewer. There a reading
 *  at or under the inner height means the text still fits, and the box is written nothing. Any
 *  other change resets the box to `auto` before reading, which lays the page out once more. */
function fitToText(
  node: HTMLTextAreaElement,
  minimumHeight = 0,
  maximumHeight = LOOK_LINE_MAX,
  grown = false
): number {
  if (minimumHeight > 0 && Number.parseFloat(node.style.height) > 0) {
    const inner = node.clientHeight;
    if (grown || inner <= minimumHeight) {
      const needed = node.scrollHeight;
      if (needed <= Math.max(inner, minimumHeight)) return minimumHeight;
      if (grown) {
        holdInnerHeight(node, needed, maximumHeight);
        return minimumHeight;
      }
    }
  }
  // Below the cap the box will hold its whole text, so the reading at `auto` is taken with no
  // scrollbar in it, at the width the text will have.
  setOverflowY(node, "hidden");
  node.style.height = "auto";
  const minimum = node.clientHeight;
  holdInnerHeight(node, node.scrollHeight, maximumHeight);
  return minimum;
}

/** Sets the height that gives `node` an inner height of `inner`, the padding box that
 *  `scrollHeight` and `clientHeight` measure, up to `maximumHeight` in all. A border-box box's
 *  height holds its borders too, so a height of `inner` alone would leave the text that much
 *  taller than the box, and the box would scroll. Below the cap the box holds its whole text and
 *  hides its vertical overflow: a scrollbar there, shown while new text overflows before the fit,
 *  would narrow the text, and the reading taken with it would count lines the box does not need.
 *  At the cap the box scrolls. */
function holdInnerHeight(node: HTMLTextAreaElement, inner: number, maximumHeight: number): void {
  const style = getComputedStyle(node);
  const px = (value: string) => Number.parseFloat(value) || 0;
  const frame =
    style.boxSizing === "border-box"
      ? px(style.borderTopWidth) + px(style.borderBottomWidth)
      : -(px(style.paddingTop) + px(style.paddingBottom));
  const height = inner + frame;
  node.style.height = `${Math.min(maximumHeight, height)}px`;
  setOverflowY(node, height > maximumHeight ? "" : "hidden");
}

/** Writes `overflow-y` only when it changes, so a fit that keeps it adds no style change. */
function setOverflowY(node: HTMLTextAreaElement, value: "" | "hidden"): void {
  if (node.style.overflowY !== value) node.style.overflowY = value;
}

/** The fits due in the next frame, by box: boxes whose own width a size observer saw change. A
 *  fit inside the observer's callback changes the size of the box, and of the boxes that hold it,
 *  while the browser delivers size changes; the page watches some of those, so the browser would
 *  report an observer loop on the window. One frame fits every box due. */
const fitsDue = new Map<HTMLTextAreaElement, () => void>();
let fitFrame = 0;
function fitNextFrame(node: HTMLTextAreaElement, fit: () => void): void {
  fitsDue.set(node, fit);
  if (fitFrame !== 0) return;
  fitFrame = requestAnimationFrame(() => {
    fitFrame = 0;
    const due = [...fitsDue.values()];
    fitsDue.clear();
    for (const each of due) each();
  });
}

/** A fitted box on the page: the width of its last fit, and its fit. */
interface FittedBox {
  width: number;
  readonly fit: () => void;
}
/** Every fitted box on the page, which one window `resize` listener and one `loadingdone`
 *  listener fit for all of them. */
const fittedBoxes = new Map<HTMLTextAreaElement, FittedBox>();
/** The font set the `loadingdone` listener was added to, which it is taken off again. */
let watchedFonts: FontFaceSet | undefined;

/** A window resize runs before the frame lays out and paints, so each box it changed the width of
 *  is fitted in that frame. Every width is read before the first fit writes a height, so the page
 *  is laid out once for the reading, not once per box. */
function fitResized(): void {
  const resized: FittedBox[] = [];
  for (const [node, box] of fittedBoxes) {
    const width = node.offsetWidth;
    if (width === box.width) continue;
    box.width = width;
    resized.push(box);
  }
  for (const box of resized) box.fit();
}

/** The page's typeface arrived: every box is fitted again, its text drawn in another face. */
function fitInNewFace(): void {
  for (const box of fittedBoxes.values()) box.fit();
}

/** Fits `node` with `fit` again whenever its own width changes or the page's typeface arrives,
 *  until the returned function is called. A width change a window resize makes is fitted as the
 *  resize runs; any other is seen by a size observer after the frame's layout and fitted in the
 *  next frame (`fitNextFrame`). The fit's own change of height, and a scrollbar's room inside the
 *  box, leave its width as it is, so it does not loop. */
function watchFit(node: HTMLTextAreaElement, fit: () => void): () => void {
  const box: FittedBox = { fit, width: node.offsetWidth };
  if (fittedBoxes.size === 0) {
    window.addEventListener("resize", fitResized);
    watchedFonts = document.fonts;
    watchedFonts?.addEventListener("loadingdone", fitInNewFace);
  }
  fittedBoxes.set(node, box);
  const sizes =
    typeof ResizeObserver === "undefined"
      ? undefined
      : new ResizeObserver(() => {
          const width = node.offsetWidth;
          if (width === box.width) return;
          box.width = width;
          fitNextFrame(node, fit);
        });
  sizes?.observe(node, { box: "border-box" });
  return () => {
    sizes?.disconnect();
    fitsDue.delete(node);
    fittedBoxes.delete(node);
    if (fittedBoxes.size > 0) return;
    window.removeEventListener("resize", fitResized);
    watchedFonts?.removeEventListener("loadingdone", fitInNewFace);
    watchedFonts = undefined;
  };
}

/** Whether `after` is `before` with text added at one place and nothing taken away, as typing or
 *  a paste with nothing selected leaves it. */
function onlyAdded(before: string, after: string): boolean {
  const added = after.length - before.length;
  if (added <= 0) return false;
  let start = 0;
  while (start < before.length && before.charCodeAt(start) === after.charCodeAt(start)) start += 1;
  for (let at = start; at < before.length; at += 1) {
    if (before.charCodeAt(at) !== after.charCodeAt(at + added)) return false;
  }
  return true;
}

/** An ask's unsent draft that other mounted boxes may show too: its answer
 *  (`inbox/answer-drafts.ts`) or its reply (`inbox/reply-drafts.ts`), by its store and its ask.
 *  Every box that shows one keeps one undo history (`MentionField`'s `sharedDraft`). */
export interface SharedDraft {
  readonly askId: string;
  readonly store: "answer" | "reply";
}

/** The key every box that shows `draft` keeps its one undo history under (`useTextareaHistory`'s
 *  `draft`), by which a host that empties the draft from outside its box starts that history
 *  afresh (`resetTextareaHistory`). */
export function sharedDraftKey(draft: SharedDraft): string {
  return `${draft.store}:${draft.askId}`;
}

/** One edit of the field: the text now, and the edit the browser named, which a host following
 *  block spans maps its spans through (`followEdit`). */
export interface MentionFieldChange {
  readonly body: string;
  readonly inputType?: string;
  readonly range?: TextEditRange;
}

/** What a host reaches the field it mounted by, through the `fieldRef` it passed. */
export interface MentionFieldHandle {
  /** Closes the picker, leaving the draft alone: a send does, since the words the picker stood
   *  over are on the wire. */
  readonly closePicker: () => void;
  /** The field's textarea as it stands, null while the field is unmounted. A host reads what the
   *  reader typed from here rather than from the value React last rendered - a keystroke can land
   *  between that render and a press of Send - and moves the focus into it. */
  readonly textarea: () => HTMLTextAreaElement | null;
}

/**
 * One textarea and the reference picker that `[[`, `@` and `#` open (`useRefPicker`).
 * The host owns the draft text and sends it. A pick writes a reference into that text,
 * which the field returns through `onChange`. The field holds only the caret and the picker.
 * Each host gets the same picker rules (`DISPATCH_WRITING_BOXES`). The box keeps its own undo
 * history (`useTextareaHistory`), one for every box of a shared draft (`sharedDraft`).
 *
 * While the picker is open it owns the arrow keys, Enter, Tab and Escape, on a listener of the
 * field's own, and none of them reaches anything around the field: the Inbox binds the arrows
 * and Enter as its own hotkeys (`features/inbox/Inbox.tsx`), an ask's option field adds an
 * option on Enter, and a card or a dialog closes on Escape. With the picker closed every key is
 * the host's, as it always was, but for Tab and Shift+Tab in a list item, which go ahead of the
 * host (`textareaListKey`). After the host, the box's newline key (`newlineKey`) continues a
 * list (`textareaListNewline`), picker or no picker: the picker leaves Shift+Enter, and an Enter
 * with no row under it, to the box.
 */
export function MentionField({
  askAnswer = false,
  body,
  className,
  describedBy,
  disabled = false,
  fieldClassName,
  fieldRef,
  held = false,
  inline = false,
  issueKey,
  label,
  labelClassName,
  labelHidden = false,
  look,
  maxLength,
  newlineKey = "Enter",
  onBlur,
  onChange,
  onDrop,
  onFocus,
  onKeyDown,
  onPaste,
  onPickerOpenChange,
  pickerWords,
  placeholder,
  project,
  readOnly = false,
  rows = 1,
  sharedDraft,
  targets,
  writing,
}: {
  /** Whether this box is an ask's answer box, which writes `data-ask-answer` on the textarea:
   *  the one handle a host outside the draft reaches the box by, since the Inbox's answer keys
   *  find the selected ask's box by that attribute and move the focus into it
   *  (`features/inbox/Inbox.tsx`). */
  readonly askAnswer?: boolean;
  readonly body: string;
  /** What this host's layout asks of the box itself, after the field's own classes: a height
   *  the host holds it to, or the text size its surface writes in. */
  readonly className?: string;
  /** Ids of the host's own text about this box, read out as its description: the count of what
   *  may still be written, where the host draws one. */
  readonly describedBy?: readonly string[];
  /** Takes no typing: a draft whose own send is out, which the host shows the reader rather than
   *  letting them write over what is already on the wire. The picker is shut with it. */
  readonly disabled?: boolean;
  /** What this host's look asks of the box's colours, in place of the field's own: the new
   *  issue page draws its boxes in its own colours inside `NoTooltips`. */
  readonly fieldClassName?: string;
  /** How the host reaches this field (`MentionFieldHandle`): a ref it holds, or, for a host
   *  with a field per row, a callback that files the handle under its row. */
  readonly fieldRef?: Ref<MentionFieldHandle | null>;
  /** Held while a write that holds the form this box is part of is out: `aria-disabled` and
   *  read-only (`heldField`), never disabled, so the box the reader submitted from keeps the
   *  focus. The picker is shut with it. */
  readonly held?: boolean;
  /** A one-line field that grows with what is typed, as a reply's does. */
  readonly inline?: boolean;
  /** The issue provides collaborators and the project for bare issue numbers.
   *  Every box can find a person who has signed in. */
  readonly issueKey?: string;
  /** The field's accessible name, shown above it unless `labelHidden`. */
  readonly label: string;
  /** What this host's layout asks of the label, in place of the field's own classes: the label
   *  is the box's one element in the host's flow, so a host that lays its boxes out itself - a
   *  grid row, a flex form - dresses this rather than the textarea. */
  readonly labelClassName?: string;
  readonly labelHidden?: boolean;
  /** The class the box takes in place of the field's own, where a host draws it as one line of a
   *  look of its own: the issue page's box at the foot of its outline (`pageComposer.field`). The
   *  box then grows with what is typed, to `LOOK_LINE_MAX`, scrolls inside itself past that, and
   *  shrinks back as the draft empties; the label draws no box of its own (`contents`, unless the
   *  host dresses it), so the box is an item of the host's line; the list of mention targets is
   *  off screen, and still read out; and an open picker takes a row of its own at the end of the
   *  host's line, which wraps for it. */
  readonly look?: string;
  /** The most the box takes, in the UTF-16 units the server counts, where the write has a bound
   *  a host says so at the box rather than leaving it to a refusal (the decline note's). */
  readonly maxLength?: number;
  /** The key that adds a line in this box: Enter, or Shift+Enter where the host sends on Enter.
   *  That key continues a list when the host and the picker leave it (`textareaListNewline`). */
  readonly newlineKey?: NewlineKey;
  /** Told when the reader leaves the box: a host that saves what was written as it is left (a
   *  priority's description, `PriorityDescription`). A pick is no leaving, since a row of the list
   *  keeps the focus here while it is clicked. */
  readonly onBlur?: () => void;
  readonly onChange: (change: MentionFieldChange) => void;
  readonly onDrop?: (event: DragEvent<HTMLTextAreaElement>) => void;
  /** Told when the reader comes into the box: a host that holds its own draft against the
   *  server's text while the reader is writing it. */
  readonly onFocus?: () => void;
  /** The host's own keys - a submit on Ctrl/Cmd+Enter, an ask option on Enter - which the keys
   *  an open picker owns never reach. The list newline (`newlineKey`) runs after them, so a key
   *  the host took stays the host's. */
  readonly onKeyDown?: (event: KeyboardEvent<HTMLTextAreaElement>) => void;
  readonly onPaste?: (event: ClipboardEvent<HTMLTextAreaElement>) => void;
  /** Told whenever the picker opens or closes: a host lifts itself over whatever it floats
   *  above while the list is showing. */
  readonly onPickerOpenChange?: (open: boolean) => void;
  /** The words the picker draws in this box (`RefPickerWords`), where the host has its own: the
   *  issue page's box, and the ask card's answer box (`REF_PICKER_ASK_ANSWER_WORDS`). With
   *  none, the picker's own. What a stopped role's row says follows the box's write (`writing`,
   *  `pickerWordsFor`). */
  readonly pickerWords?: RefPickerWords;
  /** What the empty box says it takes, where the host has words for it (an ask's answer box
   *  names what the picked option asks of the reader). */
  readonly placeholder?: string;
  /** The project whose components the picker offers, where the box names one of its own; a box
   *  on an issue needs none, the issue's key holding it. */
  readonly project?: string;
  /** Keeps its focus and its text but takes no typing: inside `NoTooltips`, a box whose write is
   *  out, which `disabled` would drop the focus from in a browser. The picker is shut with it,
   *  so a pick writes nothing into the box either. */
  readonly readOnly?: boolean;
  /** How tall the box starts, in lines. */
  readonly rows?: number;
  /** The ask draft the box shows where other mounted boxes may show it too: the ask's unsent
   *  answer or reply, by its store and its ask. The box keeps one undo history with every other
   *  box that shows it (`useTextareaHistory`'s `draft`). None for a box whose text is its own, a
   *  recorded answer being changed included. */
  readonly sharedDraft?: SharedDraft;
  /** How the list of who this box's write is delivered to names itself and each of them, where
   *  the host has words of its own (the issue page's box): its accessible name, and each target
   *  by its name rather than its address. With none, the list is "Mention targets" and each
   *  target is its address. */
  readonly targets?: {
    readonly label: string;
    readonly nameOf: (target: string) => string;
  };
  /** This box's row of the writing list, for the write it is making now: whether a party picked
   *  in it is told (`delivers`), and what the picker says of a role nobody holds, which a comment
   *  of the issue keeps its mention for (`pickerWordsFor`). */
  readonly writing: DispatchWritingBoxRow;
}): ReactNode {
  const tooltips = useTooltips();
  const fieldLook =
    fieldClassName ?? (tooltips ? `${inputClasses(true)} ${textPrimaryOnSurface}` : ON_PAGE.field);
  const labelLook = tooltips ? textSecondaryOnSurface : ON_PAGE.label;
  const element = useRef<HTMLTextAreaElement | null>(null);
  /** Where the caret is, which is what the picker reads the open door from. It follows the
   *  box's own selection rather than the end of the text: a trigger typed in the middle of a
   *  sentence opens the picker there, and a pick replaces that stretch alone. It starts at the
   *  front because nothing has been typed yet: a draft the host seeded is not a trigger the
   *  reader is standing on. */
  const [caret, setCaret] = useState(0);
  /** The reader is in this box. A picker over a box nobody is writing in has nothing to pick
   *  for, and would read the seeded text of every other box on the page as a trigger. */
  const [focused, setFocused] = useState(false);
  // The inline fit already reads its height on input. Give that fit to the list below it so a
  // wrap re-places the active row, while typing at the same height does no placement work.
  const [inlineHeight, setInlineHeight] = useState(0);
  /** The inline box's last fit (`fitToText`): its natural minimum height, and the text and the
   *  width it was fitted at. */
  const inlineFit = useRef({ minimum: 0, text: "", width: 0 });
  /** Fits an inline box, which grows with its text without a cap. Text only added at the width of
   *  the last fit grows the box from where it stands. The width is the box's own, which a
   *  scrollbar taking room inside it leaves as it is. */
  const fitInline = useCallback((node: HTMLTextAreaElement) => {
    const last = inlineFit.current;
    const width = node.offsetWidth;
    const grown = width === last.width && onlyAdded(last.text, node.value);
    last.minimum = fitToText(node, last.minimum, Number.POSITIVE_INFINITY, grown);
    last.text = node.value;
    last.width = width;
    setInlineHeight(Number.parseFloat(node.style.height));
  }, []);
  /** The edit the browser named, read from its own `beforeinput`: its type and the range it
   *  replaces, which a host following block spans maps them through (`followEdit`). */
  const pendingTextEdit = useRef<{ inputType: string; range: TextEditRange } | undefined>(
    undefined
  );
  const listboxId = useId();
  const delivered = writing.delivers;
  // What a stopped role's row says is what this write does with its mention, read off the box's
  // own row of the writing list, so no host chooses it apart from the write it makes.
  const words = pickerWordsFor(pickerWords ?? REF_PICKER_DEFAULT_WORDS, writing);
  const picker = useRefPicker({
    caret,
    delivers: delivered,
    enabled: !disabled && !readOnly && !held && focused,
    issueKey,
    project,
    text: body,
    words,
  });
  /** Who this box's write is delivered to, read from the text the reader can see
   *  (`draftParties`): a box whose write delivers nothing names nobody, whatever it cites. */
  const parties = useMemo(() => (delivered ? draftParties(body).targets : []), [body, delivered]);
  const { open } = picker;
  // The key handler and the handle below read the picker as it stands rather than as the render
  // that bound them saw it, so neither is bound again on a keystroke.
  const pickerNow = useRef(picker);
  pickerNow.current = picker;
  const closePicker = useCallback(() => {
    pickerNow.current.pressKey("Escape");
  }, []);
  useImperativeHandle(fieldRef, () => ({ closePicker, textarea: () => element.current }), [
    closePicker,
  ]);
  useEffect(() => {
    onPickerOpenChange?.(open);
  }, [onPickerOpenChange, open]);
  /** The caret a pick owes the box, held from the pick to the commit that draws the pick's text
   *  into the box, with the watch that tells whether the reader acted in between. */
  const owedCaret = useRef<{ acted: AbortController; caret: number; text: string } | undefined>(
    undefined
  );
  /** A row taken: the picker says what to write and which stretch of the draft it replaces, and
   *  the field writes it as a native edit of the browser's (`replaceInTextarea`), which fires
   *  `input`, so the box's own undo history records it as one step, and which reaches the host as
   *  any edit does (`changed`). A party's pick writes the link that names it, which is what the
   *  body is read for; nothing is recorded beside the words. Where the browser makes no such edit,
   *  the field writes the same splice itself (`applyInsertion`), noted as an edit of the box's own
   *  (`replaceInTextareaOrNote`), which the history takes as one step too. */
  const takePick = (insertion: RefPickerInsertion) => {
    const node = element.current;
    const { end, start, text } = insertion;
    if (replaceInTextareaOrNote(node, start, end, text) !== "unavailable") return;
    const after = applyInsertion(node?.value ?? body, insertion);
    setCaret(after.caret);
    // The host's write of the pick's text into the box moves the box's caret to the end of that
    // text, so the caret this pick owes is set by the layout effect below, in the commit that
    // draws the text, before the browser handles another event: a key typed straight after the
    // pick lands right after it. A host that draws the text in a later commit leaves the reader
    // time to act first (`READER_ACTS`): a reader who pressed elsewhere, or typed, meanwhile has
    // put the focus and the caret where they want them, and keeps them there. A newer pick owes
    // its own caret in place of an older one's.
    owedCaret.current?.acted.abort();
    owedCaret.current = { acted: abortOnReaderAct(), caret: after.caret, text: after.text };
    onChange({ body: after.text });
  };
  useLayoutEffect(() => {
    const owed = owedCaret.current;
    if (owed === undefined || owed.text !== body) return;
    owedCaret.current = undefined;
    if (!claimUnacted(owed.acted)) return;
    const box = element.current;
    if (box === null) return;
    movePageFocus(box);
    box.setSelectionRange(owed.caret, owed.caret);
  }, [body]);
  // The box's undo history, which looks at the box after the caret a pick owes is put back.
  const attachHistory = useTextareaHistory({
    draft: sharedDraft === undefined ? undefined : sharedDraftKey(sharedDraft),
    value: body,
    write: (text) => onChange({ body: text }),
  });
  const changed = (value: string, selectionStart: number | null) => {
    owedCaret.current?.acted.abort();
    owedCaret.current = undefined;
    const pending = pendingTextEdit.current;
    pendingTextEdit.current = undefined;
    onChange({ body: value, inputType: pending?.inputType, range: pending?.range });
    setCaret(selectionStart ?? value.length);
  };
  /** The keys an open picker owns, and the list keys (`textareaListKey`) while the picker is
   *  closed, on a listener of the field's own. React's handlers run when the event reaches the
   *  root, by which time it has passed every host between - the Inbox's window-bound hotkeys, an
   *  ask option's Enter, a card's or a dialog's Escape - so stopping it there would stop nothing:
   *  only a listener on the field itself is in front of them. It is written on every render and
   *  read through a ref, so it sees the picker as it stands without being bound again. */
  const pickerKey = useRef<(event: globalThis.KeyboardEvent) => void>(() => {});
  pickerKey.current = (event) => {
    // A composition's keys are the input method's: it confirms, cancels or moves in its word.
    if (inputMethodKey(event)) return;
    if (!pickerNow.current.open) {
      const node = element.current;
      if (node !== null) textareaListKey(event, node);
      return;
    }
    // A modified Enter is not the picker's: Ctrl/Cmd+Enter is the host's submit and Shift+Enter
    // the reader's newline, picker or no picker.
    if (event.key === "Enter" && (event.ctrlKey || event.metaKey || event.altKey || event.shiftKey))
      return;
    const result = pickerNow.current.pressKey(event.key);
    // A key the picker ignores is the host's, as it always was: Enter with no row under it
    // types its newline or adds the ask option, and an arrow the list has no answer for moves
    // the caret.
    if (result.action === "ignored") return;
    event.preventDefault();
    event.stopPropagation();
    if (result.action === "took") takePick(result.insertion);
  };
  // The body field records each edit from the browser's own `beforeinput`: its type, which tells
  // `mapSpans` a cut or a paste, and the range it replaces. React's `onBeforeInput` is the
  // `textInput` event, which carries no type and which no deletion or cut fires.
  const bodyFieldRef = useCallback(
    (node: HTMLTextAreaElement | null) => {
      element.current = node;
      if (node === null) return;
      attachHistory(node);
      const recordEdit = (input: InputEvent) => {
        let start = node.selectionStart;
        let end = node.selectionEnd;
        if (start === end && input.inputType === "deleteContentBackward")
          start = Math.max(0, start - 1);
        if (start === end && input.inputType === "deleteContentForward")
          end = Math.min(node.value.length, end + 1);
        pendingTextEdit.current = { inputType: input.inputType, range: { end, start } };
      };
      const pickerKeyDown = (event: globalThis.KeyboardEvent) => pickerKey.current(event);
      node.addEventListener("beforeinput", recordEdit);
      node.addEventListener("keydown", pickerKeyDown);
      return () => {
        cancelListTabExit(node);
        node.removeEventListener("beforeinput", recordEdit);
        node.removeEventListener("keydown", pickerKeyDown);
        attachHistory(null);
        element.current = null;
      };
    },
    [attachHistory]
  );

  // A fit holds for the width and the typeface it was measured in: on a phone the issue page's
  // line gives the box its whole width while it holds the focus and shares it with Send once the
  // focus leaves, so a draft fitted while focused takes more lines after, and an inline box
  // narrowed with its page takes more lines too. The page's typeface arrives after the first
  // frame and can wrap the text again with no change of the box's width, and a box below its cap
  // hides its overflow, so a line it then needs would be cut off. So the box is fitted again on
  // both (`watchFit`).
  const lookLineMinimum = useRef(0);
  /** The text the look box held at its last fit. */
  const lookLineText = useRef("");
  useLayoutEffect(() => {
    lookLineMinimum.current = 0;
    const node = element.current;
    if ((look === undefined && !inline) || node === null) return;
    return watchFit(node, () => {
      if (look === undefined) fitInline(node);
      else lookLineMinimum.current = fitToText(node);
    });
  }, [fitInline, inline, look]);

  // A box in a host's look grows with what is typed and shrinks on deletion or a send, including
  // the host's own writes. A width or look change discards the previous minimum above. The body
  // is the trigger; the box is read as it stands.
  useLayoutEffect(() => {
    const node = element.current;
    if (look === undefined || node === null) return;
    const grown = onlyAdded(lookLineText.current, node.value);
    lookLineText.current = node.value;
    lookLineMinimum.current = fitToText(node, lookLineMinimum.current, LOOK_LINE_MAX, grown);
  }, [body, look]);

  // An inline box is fitted on input. Text it is handed otherwise - a draft restored as it
  // mounts, a host's write - is fitted here as it lands, so a restored draft's second line is not
  // cut off until the next key; typed text, which the input fitted, is not fitted again.
  // Fit an empty box on mount too, so its first key can grow it without resetting it to auto.
  useLayoutEffect(() => {
    const node = element.current;
    if (!inline || look !== undefined || node === null) return;
    if (inlineFit.current.minimum === 0 || node.value !== inlineFit.current.text) fitInline(node);
  }, [body, fitInline, inline, look]);

  return (
    <>
      <label
        className={
          labelClassName ??
          (look === undefined ? `block text-sm font-medium ${labelLook}` : "contents")
        }
      >
        {labelHidden ? null : label}
        <textarea
          aria-activedescendant={picker.activeId}
          aria-controls={open ? listboxId : undefined}
          aria-describedby={describedBy?.join(" ") || undefined}
          aria-disabled={held || undefined}
          aria-label={label}
          className={
            look === undefined
              ? `mt-1 block w-full rounded-lg border px-3 py-2 font-normal outline-none ${inline ? "min-h-11 resize-none" : "min-h-24"} ${fieldLook} ${className ?? ""}`
              : `${look} ${className ?? ""}`
          }
          disabled={disabled}
          maxLength={maxLength}
          onChange={(event) => changed(event.target.value, event.target.selectionStart)}
          onDrop={onDrop}
          onInput={
            inline && look === undefined
              ? (event: SyntheticEvent<HTMLTextAreaElement>) => fitInline(event.currentTarget)
              : undefined
          }
          // The list closes with the box the reader leaves. A row of it keeps the focus here
          // while it is clicked (`RefPickerList` stops the mouse down), so a pick is no blur.
          onBlur={() => {
            setFocused(false);
            onBlur?.();
          }}
          onFocus={(event: SyntheticEvent<HTMLTextAreaElement>) => {
            setCaret(event.currentTarget.selectionStart);
            setFocused(true);
            onFocus?.();
          }}
          onKeyDown={(event: KeyboardEvent<HTMLTextAreaElement>) => {
            onKeyDown?.(event);
            // An open picker stops the keys it takes on its own listener, so a newline key that
            // reaches here is the box's, picker or no picker.
            textareaListNewline(event, event.currentTarget, newlineKey);
          }}
          onPaste={onPaste}
          // Every caret move, not only an edit: the picker reads the door from the text around
          // the caret, so a reader who clicks or arrows back into a `[[` they typed earlier
          // opens it there, and one who moves into a written link's words opens nothing.
          onSelect={(event: SyntheticEvent<HTMLTextAreaElement>) =>
            setCaret(event.currentTarget.selectionStart)
          }
          placeholder={placeholder}
          readOnly={readOnly || held}
          ref={bodyFieldRef}
          rows={rows}
          value={body}
          {...(askAnswer ? { "data-ask-answer": "" } : {})}
        />
      </label>
      {parties.length === 0 ? null : (
        <ul
          aria-label={targets?.label ?? "Mention targets"}
          className={
            look === undefined
              ? `flex flex-wrap gap-2 text-xs ${tooltips ? textPrimaryOnSurface : ""}`
              : "sr-only"
          }
        >
          {parties.map((target) => (
            <li
              className={`rounded-full border px-2 py-1 ${tooltips ? "" : `max-w-full [overflow-wrap:anywhere] ${ON_PAGE.mentions}`}`}
              key={target}
            >
              {targets === undefined ? <code>{target}</code> : targets.nameOf(target)}
            </li>
          ))}
        </ul>
      )}
      {look === undefined ? (
        // The list follows the field and its target chips in the page's flow, so a change of the
        // fitted height or of the chips moves it. Targets are addresses, which hold no space.
        <RefPickerList
          id={listboxId}
          layoutAbove={`${inlineHeight} ${parties.join(" ")}`}
          onTake={takePick}
          picker={picker}
          words={words}
        />
      ) : open ? (
        // The host's line is one row of its own controls, so the open list takes a row of its own
        // at the line's end, which the host's line wraps to. A flex item is no narrower than its
        // content's min-content width (`min-width: auto`), so the wrapper takes `min-w-0`: a picker
        // row's long label, cut to one line, would otherwise widen the page past a phone's screen.
        <div className="order-last min-w-0 basis-full">
          <RefPickerList id={listboxId} onTake={takePick} picker={picker} words={words} />
        </div>
      ) : null}
    </>
  );
}
