import type { DispatchWritingBoxRow } from "@legion/contracts";
import { GrowingTextarea, PaletteScope } from "@legion/design/ui";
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

import { heldField } from "../../components/held-press";
import { abortOnReaderAct, claimUnacted } from "../../components/reader-acts";
import { useTooltips } from "../../components/tooltips";
import { inputMethodKey } from "../../hooks/inputMethodKey";
import { pageHairBorder, textPrimaryOnSurface } from "../../theme/classes";
import { pageInkText, pageMutedText, textSecondaryOnSurface } from "../../theme/shell-classes";
import { draftParties } from "../refs/party-references";
import { RefPickerList } from "../refs/RefPickerList";
import {
  applyInsertion,
  pickerWordsFor,
  REF_PICKER_DEFAULT_WORDS,
  type RefPickerDoor,
  type RefPickerInsertion,
  type RefPickerWords,
} from "../refs/ref-picker";
import { useRefPicker } from "../refs/useRefPicker";
import type { TextEditRange } from "./block-spans";
import { replaceInTextareaOrNote } from "./textarea-edit";
import { useTextareaHistory } from "./textarea-history";
import { type NewlineKey, textareaListNewline } from "./textarea-list-keys";
import { textareaListKey } from "./textarea-list-tab";

const ON_PAGE = {
  label: pageMutedText,
  mentions: `${pageHairBorder} ${pageInkText}`,
} as const;

const STARTS_BY_TOUCH = {
  1: "touch-floor:[--growing-start:2.75rem]",
  2: "touch-floor:[--growing-start:calc(2lh+1rem+2px)]",
  3: "touch-floor:[--growing-start:calc(3lh+1rem+2px)]",
} as const;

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

function sizeOf(field: HTMLTextAreaElement): string {
  return `${field.offsetWidth}x${field.offsetHeight}`;
}

export function MentionField({
  askAnswer = false,
  body,
  className,
  describedBy,
  doors,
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
  readonly askAnswer?: boolean;
  readonly body: string;
  readonly className?: string;
  readonly describedBy?: readonly string[];
  readonly doors?: readonly RefPickerDoor[];
  readonly fieldRef?: Ref<MentionFieldHandle | null>;
  readonly held?: boolean;
  readonly inline?: boolean;
  readonly issueKey?: string;
  readonly label: string;
  readonly labelClassName?: string;
  readonly labelHidden?: boolean;
  readonly look?: string;
  readonly maxLength?: number;
  readonly newlineKey?: NewlineKey;
  readonly onBlur?: () => void;
  readonly onChange: (change: MentionFieldChange) => void;
  readonly onDrop?: (event: DragEvent<HTMLTextAreaElement>) => void;
  readonly onFocus?: () => void;
  readonly onKeyDown?: (event: KeyboardEvent<HTMLTextAreaElement>) => void;
  readonly onPaste?: (event: ClipboardEvent<HTMLTextAreaElement>) => void;
  readonly onPickerOpenChange?: (open: boolean) => void;
  readonly pickerWords?: RefPickerWords;
  readonly placeholder?: string;
  readonly project?: string;
  readonly readOnly?: boolean;
  readonly rows?: keyof typeof STARTS_BY_TOUCH;
  readonly sharedDraft?: SharedDraft;
  readonly targets?: {
    readonly label: string;
    readonly nameOf: (target: string) => string;
  };
  readonly writing: DispatchWritingBoxRow;
}): ReactNode {
  const tooltips = useTooltips();
  const labelLook = tooltips ? textSecondaryOnSurface : ON_PAGE.label;
  const element = useRef<HTMLTextAreaElement | null>(null);
  const [caret, setCaret] = useState(0);
  const [focused, setFocused] = useState(false);
  const pendingTextEdit = useRef<{ inputType: string; range: TextEditRange } | undefined>(
    undefined
  );
  const fieldId = useId();
  const listboxId = useId();
  const delivered = writing.delivers;
  const words = pickerWordsFor(pickerWords ?? REF_PICKER_DEFAULT_WORDS, writing);
  const picker = useRefPicker({
    caret,
    delivers: delivered,
    doors,
    enabled: !readOnly && !held && focused,
    issueKey,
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
      if (node !== null) textareaListKey(event, node);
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

  const [size, setSize] = useState("");
  useLayoutEffect(() => {
    if (open && element.current?.value === body) setSize(sizeOf(element.current));
  }, [body, open]);
  useEffect(() => {
    const node = element.current;
    if (!open || node === null) return;
    const observer = new ResizeObserver(() => setSize(sizeOf(node)));
    observer.observe(node);
    return () => observer.disconnect();
  }, [open]);

  const layoutAbove = `${size} ${parties.join(" ")}`;

  return (
    <>
      <div
        className={
          labelClassName ??
          (look === undefined ? `block text-sm font-medium ${labelLook}` : "contents")
        }
      >
        {labelHidden ? null : <label htmlFor={fieldId}>{label}</label>}
        <div
          className={`${look ?? `mt-1 ${inline ? "" : `[--growing-start:6rem] ${STARTS_BY_TOUCH[rows]}`}`} ${className ?? ""}`}
        >
          <PaletteScope name={tooltips ? null : "page"}>
            <GrowingTextarea
              id={fieldId}
              label={label}
              aria-activedescendant={picker.activeId}
              aria-controls={open ? listboxId : undefined}
              aria-describedby={describedBy?.join(" ") || undefined}
              {...heldField(held)}
              focusShownBy={look === undefined ? "outline" : "container"}
              maxLength={maxLength}
              onChange={(event) => changed(event.target.value, event.target.selectionStart)}
              onDrop={onDrop}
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
                textareaListNewline(event, event.currentTarget, newlineKey);
              }}
              onPaste={onPaste}
              onSelect={(event: SyntheticEvent<HTMLTextAreaElement>) =>
                setCaret(event.currentTarget.selectionStart)
              }
              placeholder={placeholder}
              readOnly={readOnly || held}
              ref={bodyFieldRef}
              value={body}
              {...(askAnswer ? { "data-ask-answer": "" } : {})}
            />
          </PaletteScope>
        </div>
      </div>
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
          layoutAbove={layoutAbove}
          onTake={takePick}
          picker={picker}
          words={words}
        />
      ) : open ? (
        <div className="order-last min-w-0 basis-full">
          <RefPickerList
            id={listboxId}
            layoutAbove={layoutAbove}
            onTake={takePick}
            picker={picker}
            words={words}
          />
        </div>
      ) : null}
    </>
  );
}
