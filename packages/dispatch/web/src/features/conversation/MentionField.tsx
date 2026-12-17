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
import { nativeEditOf, replaceInTextareaOrNote } from "./textarea-edit";
import { useTextareaHistory } from "./textarea-history";
import {
  listenListTyping,
  type NewlineKey,
  textareaListKey,
  textareaListNewline,
} from "./textarea-list-keys";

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

/** Fits a box drawn in a host's look, returning its natural minimum height. Once it is back at
 *  that minimum, text that still fits needs no height write or second layout. A taller box must
 *  be reset before reading `scrollHeight`, since that reading is never less than its own height. */
function fitLookLine(node: HTMLTextAreaElement, minimumHeight = 0): number {
  if (
    minimumHeight > 0 &&
    Number.parseFloat(node.style.height) <= minimumHeight &&
    node.scrollHeight <= minimumHeight
  ) {
    return minimumHeight;
  }
  node.style.height = "auto";
  const minimum = node.clientHeight;
  node.style.height = `${Math.min(LOOK_LINE_MAX, node.scrollHeight)}px`;
  return minimum;
}

/** `pending`, the input type of the record of a paste's or a drop's `beforeinput`, where the
 *  native edit running in `node` is list typing's own in place of that paste or finishing that
 *  drop (`nativeEditOf`'s `finishes`), which reaches the host as that input; undefined for any
 *  other record or edit. */
function finishedInputType(
  node: HTMLTextAreaElement,
  pending: string | undefined
): "insertFromPaste" | "insertFromDrop" | undefined {
  const finishes = nativeEditOf(node)?.finishes;
  if (finishes === "paste" && pending === "insertFromPaste") return pending;
  if (finishes === "drop" && pending === "insertFromDrop") return pending;
  return undefined;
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
 * with no row under it, to the box. Words typed, pasted, dropped or written with an input method
 * before the inner marker of a line of two markers go on the outer item's own line, as in the
 * document editor (`listenListTyping`).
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
  /** The edit the browser named, read from its own `beforeinput`: its type and the range it
   *  replaces, which a host following block spans maps them through (`followEdit`), or no range
   *  where the edit's own range is not one of the text the host holds. */
  const pendingTextEdit = useRef<
    { inputType: string; range: TextEditRange | undefined } | undefined
  >(undefined);
  /** The text React drew into the box last. React reports an input, through `onChange`, only
   *  where it leaves the box holding other text. */
  const drawnBody = useRef(body);
  drawnBody.current = body;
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
    element.current?.focus();
    element.current?.setSelectionRange(owed.caret, owed.caret);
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
    // Chromium and Firefox send no `beforeinput` for an edit of the app's own, so a paste's or a
    // drop's record that no `input` of its own took is still pending here: it is the edit's only
    // where the edit finishes that paste or drop.
    const node = element.current;
    const pasteOrDrop =
      pending?.inputType === "insertFromPaste" || pending?.inputType === "insertFromDrop";
    const stale =
      pasteOrDrop &&
      node !== null &&
      nativeEditOf(node) !== undefined &&
      finishedInputType(node, pending?.inputType) === undefined;
    const record = stale ? undefined : pending;
    onChange({ body: value, inputType: record?.inputType, range: record?.range });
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
  // Record the native `beforeinput` type and selection so `mapSpans` can follow cuts, drags,
  // pastes and drops. React's `onBeforeInput` uses `textInput`, which has no input type and does
  // not fire for deletions. List typing reads the event after this listener, and may write a
  // paste's or a drop's words with its own native edit, which finishes that input (`finishes`).
  // Chromium and Firefox fire only `input` for that edit, so the paste's or the drop's record stays
  // pending until `changed` consumes it, and `editRange` keeps its range only where the text
  // outside it is unchanged, else reads the range from the texts before and after. WebKit also
  // fires `beforeinput` for the edit, and the record keeps the paste's or the drop's input type
  // for it. No other edit of the app's own takes that record, in either engine
  // (`finishedInputType`): a paste the browser makes no change for, as into a full box, fires no
  // `input` and leaves its record pending, and the next edit of the app's own, an undo's
  // write-back among them, is no paste.
  // A paste's own `beforeinput` was cancelled, so the edit's range is one of the text the host
  // holds, and the record takes it. A drop's words are already in the box, so the edit's range
  // is one of the dropped text, which the host has not read: the record takes no range, and
  // `editRange` reads it from the texts before and after. An input that makes no edit reaches no
  // `changed`: a `beforeinput` list typing cancelled fires no `input`, as for blanks pasted before
  // an inner marker, and an `input` that leaves the box holding the text React drew fires no
  // `onChange`, as when list typing takes a drop's blanks out again. Listeners after list
  // typing's drop the record of either, so the next edit carries its own input type.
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
        // A pending paste's or drop's type is kept only for list typing's own edit in its place,
        // and a drop's record then takes no range.
        const kept = finishedInputType(node, pendingTextEdit.current?.inputType);
        pendingTextEdit.current = {
          inputType: kept ?? input.inputType,
          range: kept === "insertFromDrop" ? undefined : { end, start },
        };
      };
      // The box's history listens in the capture phase, ahead of these. Listeners of one node in
      // one phase run in the order they were added, so these read what list typing did with the
      // event, and React's, at the root, run after them. Where list typing made its own edit in
      // place of the input, that edit's `input` has already run `changed`, which took the record.
      const forgetCancelledEdit = (input: InputEvent) => {
        if (input.defaultPrevented) pendingTextEdit.current = undefined;
      };
      const forgetUnreportedEdit = () => {
        if (node.value === drawnBody.current) pendingTextEdit.current = undefined;
      };
      const pickerKeyDown = (event: globalThis.KeyboardEvent) => pickerKey.current(event);
      node.addEventListener("beforeinput", recordEdit);
      const stopListTyping = listenListTyping(node);
      node.addEventListener("beforeinput", forgetCancelledEdit);
      node.addEventListener("input", forgetUnreportedEdit);
      node.addEventListener("keydown", pickerKeyDown);
      return () => {
        cancelListTabExit(node);
        node.removeEventListener("beforeinput", recordEdit);
        stopListTyping();
        node.removeEventListener("beforeinput", forgetCancelledEdit);
        node.removeEventListener("input", forgetUnreportedEdit);
        node.removeEventListener("keydown", pickerKeyDown);
        attachHistory(null);
        element.current = null;
      };
    },
    [attachHistory]
  );

  // A fit holds for the width it was measured at: on a phone the issue page's line gives the box
  // its whole width while it holds the focus and shares it with Send once the focus leaves, so a
  // draft fitted while focused takes more lines after. The box is fitted again whenever its width
  // changes; the fit's own change of height leaves the width as it is, so it does not loop.
  const lookLineMinimum = useRef(0);
  useLayoutEffect(() => {
    lookLineMinimum.current = 0;
    const node = element.current;
    if (look === undefined || node === null || typeof ResizeObserver === "undefined") return;
    let width = node.clientWidth;
    const widths = new ResizeObserver(() => {
      if (node.clientWidth === width) return;
      width = node.clientWidth;
      lookLineMinimum.current = fitLookLine(node);
    });
    widths.observe(node);
    return () => widths.disconnect();
  }, [look]);

  // A box in a host's look grows with what is typed and shrinks on deletion or a send, including
  // the host's own writes. A width or look change discards the previous minimum above.
  // The body is the trigger; the box is read as it stands.
  useLayoutEffect(() => {
    const node = element.current;
    if (look === undefined || node === null) return;
    lookLineMinimum.current = fitLookLine(node, lookLineMinimum.current);
  }, [body, look]);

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
              ? (event: SyntheticEvent<HTMLTextAreaElement>) => {
                  const node = event.currentTarget;
                  node.style.height = "auto";
                  const height = node.scrollHeight;
                  node.style.height = `${height}px`;
                  setInlineHeight(height);
                }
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
