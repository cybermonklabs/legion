import type { DispatchWritingBoxRow } from "@legion/contracts";
import { cancelListTabExit } from "@legion/proof-editor/list-tab-exit";
import {
  type ClipboardEvent,
  type ComponentPropsWithRef,
  type ComponentType,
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
import { createPortal } from "react-dom";

import { heldField } from "../../components/held-press";
import { abortOnReaderAct, claimUnacted } from "../../components/reader-acts";
import { useTooltips } from "../../components/tooltips";
import { inputMethodKey } from "../../hooks/inputMethodKey";
import { type PopSide, popPlace } from "../../lib/pop-place";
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
import { dateInsertion } from "../refs/date-mention";
import { LazyDateMentionPicker, type OpenDateMention } from "../refs/LazyDateMentionPicker";
import { draftParties } from "../refs/party-references";
import { RefPickerList } from "../refs/RefPickerList";
import {
  applyInsertion,
  pickerWordsFor,
  REF_PICKER_DEFAULT_WORDS,
  type RefPickerDoor,
  type RefPickerInsertion,
  type RefPickerRow,
  type RefPickerWords,
} from "../refs/ref-picker";
import { useRefPicker } from "../refs/useRefPicker";
import type { TextEditRange } from "./block-spans";
import { refusesTyping, replaceInTextareaOrNote } from "./textarea-edit";
import { useTextareaHistory } from "./textarea-history";
import { type NewlineKey, textareaListNewline } from "./textarea-list-keys";
import { textareaListKey } from "./textarea-list-tab";

const ON_PAGE = {
  field: `${pageHairBorder} ${pagePaperBg} ${pageInkText} placeholder:text-page-quiet ${focusBorder}`,
  label: pageMutedText,
  mentions: `${pageHairBorder} ${pageInkText}`,
} as const;

const LOOK_LINE_MAX = 150;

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
  setOverflowY(node, "hidden");
  node.style.height = "auto";
  const minimum = node.clientHeight;
  holdInnerHeight(node, node.scrollHeight, maximumHeight);
  return minimum;
}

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

function setOverflowY(node: HTMLTextAreaElement, value: "" | "hidden"): void {
  if (node.style.overflowY !== value) node.style.overflowY = value;
}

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

interface FittedBox {
  width: number;
  readonly fit: () => void;
}
const fittedBoxes = new Map<HTMLTextAreaElement, FittedBox>();
let watchedFonts: FontFaceSet | undefined;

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

function fitInNewFace(): void {
  for (const box of fittedBoxes.values()) box.fit();
}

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

function FloatingList({
  anchor,
  children,
}: {
  readonly anchor: HTMLElement | null;
  readonly children: ReactNode;
}): ReactNode {
  const [box, setBox] = useState<HTMLDivElement | null>(null);
  const side = useRef<PopSide | undefined>(undefined);
  useLayoutEffect(() => {
    if (box === null || anchor === null) return;
    const place = () => {
      const placed = popPlace(anchor.getBoundingClientRect(), box, side.current);
      side.current = placed.side;
      box.style.left = `${placed.left}px`;
      box.style.top = `${placed.top}px`;
    };
    place();
    const sizes = typeof ResizeObserver === "undefined" ? undefined : new ResizeObserver(place);
    sizes?.observe(box);
    sizes?.observe(anchor);
    window.addEventListener("scroll", place, { capture: true, passive: true });
    window.addEventListener("resize", place);
    return () => {
      sizes?.disconnect();
      window.removeEventListener("scroll", place, { capture: true });
      window.removeEventListener("resize", place);
    };
  }, [anchor, box]);
  return createPortal(
    <div
      className="absolute top-0 left-2 z-(--layer-popup) w-80 max-w-[calc(100vw-1rem)] rounded-lg shadow-[0_12px_30px_var(--color-menu-shadow)]"
      data-ref-picker-float=""
      ref={setBox}
    >
      {children}
    </div>,
    document.body
  );
}

export interface SharedDraft {
  readonly askId: string;
  readonly store: "answer" | "reply";
}

export function sharedDraftKey(draft: SharedDraft): string {
  return `${draft.store}:${draft.askId}`;
}

export interface MentionFieldChange {
  readonly body: string;
  readonly inputType?: string;
  readonly range?: TextEditRange;
}

export interface MentionFieldHandle {
  readonly closePicker: () => void;
  readonly textarea: () => HTMLTextAreaElement | null;
}

export function MentionField({
  askAnswer = false,
  body,
  className,
  describedBy,
  doors,
  extraRows,
  fieldClassName,
  fieldRef,
  held = false,
  inline = false,
  issueKey,
  label,
  labelClassName,
  labelHidden = false,
  listKeys = true,
  look,
  maxLength,
  newlineKey = "Enter",
  onBlur,
  onChange,
  onDatePickerOpenChange,
  onDrop,
  onFocus,
  onKeyDown,
  onPaste,
  onPickerOpenChange,
  pickerWords,
  pickerFloats = false,
  placeholder,
  project,
  readOnly = false,
  rows = 1,
  sharedDraft,
  targets,
  textarea: Textarea = "textarea",
  textareaDataAttributes,
  writing,
}: {
  readonly askAnswer?: boolean;
  readonly body: string;
  readonly className?: string;
  readonly describedBy?: readonly string[];
  readonly doors?: readonly RefPickerDoor[];
  readonly extraRows?: readonly RefPickerRow[];
  readonly fieldClassName?: string;
  readonly fieldRef?: Ref<MentionFieldHandle | null>;
  readonly held?: boolean;
  readonly inline?: boolean;
  readonly issueKey?: string;
  readonly label: string;
  readonly labelClassName?: string;
  readonly labelHidden?: boolean;
  readonly listKeys?: boolean;
  readonly look?: string;
  readonly maxLength?: number;
  readonly newlineKey?: NewlineKey;
  readonly onBlur?: () => void;
  readonly onChange: (change: MentionFieldChange) => void;
  readonly onDatePickerOpenChange?: (open: boolean) => void;
  readonly onDrop?: (event: DragEvent<HTMLTextAreaElement>) => void;
  readonly onFocus?: () => void;
  readonly onKeyDown?: (event: KeyboardEvent<HTMLTextAreaElement>) => void;
  readonly onPaste?: (event: ClipboardEvent<HTMLTextAreaElement>) => void;
  readonly onPickerOpenChange?: (open: boolean) => void;
  readonly pickerWords?: RefPickerWords;
  readonly pickerFloats?: boolean;
  readonly placeholder?: string;
  readonly project?: string;
  readonly readOnly?: boolean;
  readonly rows?: number;
  readonly sharedDraft?: SharedDraft;
  readonly targets?: {
    readonly label: string;
    readonly nameOf: (target: string) => string;
  };
  readonly textarea?: "textarea" | ComponentType<ComponentPropsWithRef<"textarea">>;
  readonly textareaDataAttributes?: Readonly<Record<`data-${string}`, string>>;
  readonly writing: DispatchWritingBoxRow;
}): ReactNode {
  const autoFit = Textarea === "textarea";
  const tooltips = useTooltips();
  const fieldLook =
    fieldClassName ?? (tooltips ? `${inputClasses(true)} ${textPrimaryOnSurface}` : ON_PAGE.field);
  const labelLook = tooltips ? textSecondaryOnSurface : ON_PAGE.label;
  const element = useRef<HTMLTextAreaElement | null>(null);
  const [caret, setCaret] = useState(0);
  const [focused, setFocused] = useState(false);
  const [dateRequest, setDateRequest] = useState<OpenDateMention>();
  const datePopup = useRef<HTMLDivElement>(null);
  const [inlineHeight, setInlineHeight] = useState(0);
  const inlineFit = useRef({ minimum: 0, text: "", width: 0 });
  const fitInline = useCallback((node: HTMLTextAreaElement) => {
    const last = inlineFit.current;
    const width = node.offsetWidth;
    const grown = width === last.width && onlyAdded(last.text, node.value);
    last.minimum = fitToText(node, last.minimum, Number.POSITIVE_INFINITY, grown);
    last.text = node.value;
    last.width = width;
    setInlineHeight(Number.parseFloat(node.style.height));
  }, []);
  const pendingTextEdit = useRef<{ inputType: string; range: TextEditRange } | undefined>(
    undefined
  );
  const listboxId = useId();
  const fieldId = `${listboxId}-field`;
  const delivered = writing.delivers;
  const words = pickerWordsFor(pickerWords ?? REF_PICKER_DEFAULT_WORDS, writing);
  const closeDatePicker = () => {
    setDateRequest(undefined);
    onDatePickerOpenChange?.(false);
  };
  const picker = useRefPicker({
    caret,
    delivers: delivered,
    doors,
    extraRows,
    enabled: !readOnly && !held && (focused || dateRequest !== undefined),
    issueKey,
    onDatePick: (range) => {
      const field = element.current;
      if (field === null) return false;
      const before = field.value;
      setDateRequest({
        anchor: field,
        focus: field,
        popupRef: datePopup,
        onDismiss: (event) => {
          const next = event instanceof FocusEvent ? event.relatedTarget : event?.target;
          if (next !== field && field !== field.ownerDocument.activeElement) onBlur?.();
        },
        onPick: (date) => {
          if (!field.isConnected || field.value !== before || refusesTyping(field)) return false;
          takePick(dateInsertion(date, range));
          return true;
        },
      });
      onDatePickerOpenChange?.(true);
      return true;
    },
    project,
    text: body,
    words,
  });
  const parties = useMemo(() => (delivered ? draftParties(body).targets : []), [body, delivered]);
  const { open } = picker;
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
  const owedCaret = useRef<{ acted: AbortController; caret: number; text: string } | undefined>(
    undefined
  );
  const takePick = (insertion: RefPickerInsertion) => {
    const node = element.current;
    const { end, start, text } = insertion;
    if (replaceInTextareaOrNote(node, start, end, text) !== "unavailable") return;
    const after = applyInsertion(node?.value ?? body, insertion);
    setCaret(after.caret);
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
  const pickerKey = useRef<(event: globalThis.KeyboardEvent) => void>(() => {});
  pickerKey.current = (event) => {
    if (inputMethodKey(event)) return;
    if (!pickerNow.current.open) {
      const node = element.current;
      if (node !== null && listKeys) textareaListKey(event, node);
      return;
    }
    if (event.key === "Enter" && (event.ctrlKey || event.metaKey || event.altKey || event.shiftKey))
      return;
    const result = pickerNow.current.pressKey(event.key);
    if (result.action === "ignored") return;
    event.preventDefault();
    event.stopPropagation();
    if (result.action === "took") takePick(result.insertion);
  };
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

  const lookLineMinimum = useRef(0);
  const lookLineText = useRef("");
  useLayoutEffect(() => {
    lookLineMinimum.current = 0;
    const node = element.current;
    if (!autoFit || (look === undefined && !inline) || node === null) return;
    return watchFit(node, () => {
      if (look === undefined) fitInline(node);
      else lookLineMinimum.current = fitToText(node);
    });
  }, [autoFit, fitInline, inline, look]);

  // biome-ignore lint/correctness/useExhaustiveDependencies: `body` is the trigger: each commit of another text fits the look's line to the box, which the effect reads from the box itself, as the commit left it
  useLayoutEffect(() => {
    const node = element.current;
    if (!autoFit || look === undefined || node === null) return;
    const grown = onlyAdded(lookLineText.current, node.value);
    lookLineText.current = node.value;
    lookLineMinimum.current = fitToText(node, lookLineMinimum.current, LOOK_LINE_MAX, grown);
  }, [autoFit, body, look]);

  // biome-ignore lint/correctness/useExhaustiveDependencies: `body` is the trigger: each commit of another text fits the inline box again, and the effect reads the text from the box itself, as the commit left it
  useLayoutEffect(() => {
    const node = element.current;
    if (!autoFit || !inline || look !== undefined || node === null) return;
    if (inlineFit.current.minimum === 0 || node.value !== inlineFit.current.text) fitInline(node);
  }, [autoFit, body, fitInline, inline, look]);

  return (
    <>
      <label
        className={
          labelClassName ??
          (look === undefined ? `block text-sm font-medium ${labelLook}` : "contents")
        }
        htmlFor={fieldId}
      >
        {labelHidden ? null : label}
        <Textarea
          aria-activedescendant={picker.activeId}
          aria-controls={open ? listboxId : undefined}
          aria-describedby={describedBy?.join(" ") || undefined}
          {...heldField(held)}
          aria-label={label}
          className={
            look === undefined
              ? `mt-1 block w-full rounded-lg border px-3 py-2 font-normal outline-none ${inline ? "min-h-11 resize-none" : "min-h-24"} ${fieldLook} ${className ?? ""}`
              : `${look} ${className ?? ""}`
          }
          id={fieldId}
          maxLength={maxLength}
          onChange={(event) => changed(event.target.value, event.target.selectionStart)}
          onDrop={onDrop}
          onInput={
            autoFit && inline && look === undefined
              ? (event: SyntheticEvent<HTMLTextAreaElement>) => fitInline(event.currentTarget)
              : undefined
          }
          onBlur={(event) => {
            setFocused(false);
            if (datePopup.current?.contains(event.relatedTarget)) return;
            if (dateRequest !== undefined) closeDatePicker();
            onBlur?.();
          }}
          onFocus={(event: SyntheticEvent<HTMLTextAreaElement>) => {
            setCaret(event.currentTarget.selectionStart);
            setFocused(true);
            onFocus?.();
          }}
          onKeyDown={(event: KeyboardEvent<HTMLTextAreaElement>) => {
            onKeyDown?.(event);
            if (listKeys) textareaListNewline(event, event.currentTarget, newlineKey);
          }}
          onPaste={onPaste}
          onSelect={(event: SyntheticEvent<HTMLTextAreaElement>) =>
            setCaret(event.currentTarget.selectionStart)
          }
          placeholder={placeholder}
          readOnly={readOnly || held}
          ref={bodyFieldRef}
          rows={rows}
          value={body}
          {...textareaDataAttributes}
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
        <RefPickerList
          id={listboxId}
          layoutAbove={`${inlineHeight} ${parties.join(" ")}`}
          onTake={takePick}
          picker={picker}
          words={words}
        />
      ) : !open ? null : pickerFloats ? (
        <FloatingList anchor={element.current}>
          <RefPickerList id={listboxId} onTake={takePick} pageStill picker={picker} words={words} />
        </FloatingList>
      ) : (
        <div className="order-last min-w-0 basis-full">
          <RefPickerList id={listboxId} onTake={takePick} picker={picker} words={words} />
        </div>
      )}
      {dateRequest === undefined ? null : (
        <LazyDateMentionPicker request={dateRequest} onClose={closeDatePicker} />
      )}
    </>
  );
}
