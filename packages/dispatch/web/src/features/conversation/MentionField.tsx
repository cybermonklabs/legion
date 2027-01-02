import type { DispatchWritingBoxRow } from "@legion/contracts";
import { GrowingTextarea, type GrowingTextareaProps } from "@legion/design/ui";
import { cancelListTabExit } from "@legion/proof-editor/list-tab-exit";
import {
  type ClipboardEvent,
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
import { PagePalette, useTooltips } from "../../components/tooltips";
import { inputMethodKey } from "../../hooks/inputMethodKey";
import { useTextareaHistory } from "../../hooks/textarea-history";
import { type PopSide, popPlace } from "../../lib/pop-place";
import { skipEchoedDefault } from "../../lib/textarea-default";
import { refusesTyping, replaceInTextareaOrNote } from "../../lib/textarea-edit";
import { pageHairBorder, textPrimaryOnSurface } from "../../theme/classes";
import { pageInkText, pageMutedText, textSecondaryOnSurface } from "../../theme/shell-classes";
import { dateInsertion } from "../refs/date-mention";
import {
  NO_DRAFT_PARTIES,
  readDraftParties,
  useDraftPartyReader,
} from "../refs/draft-party-reader";
import { LazyDateMentionPicker, type OpenDateMention } from "../refs/LazyDateMentionPicker";
import { partyReferenceCandidates } from "../refs/party-references";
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
import { type NewlineKey, textareaListNewline } from "./textarea-list-keys";
import { textareaListKey } from "./textarea-list-tab";

const ON_PAGE = {
  label: pageMutedText,
  mentions: `${pageHairBorder} ${pageInkText}`,
} as const;

const NOTE = "[--growing-start:6rem] touch-floor:[--growing-start:initial]";
const STARTS = {
  line: "",
  twoLines: "[--growing-start-lines:2]",
  note: NOTE,
  noteTwoByTouch: `${NOTE} [--growing-start-lines:2]`,
  noteThreeByTouch: `${NOTE} [--growing-start-lines:3]`,
} as const;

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

function sizeOf(field: HTMLTextAreaElement): string {
  return `${field.offsetWidth}x${field.offsetHeight}`;
}

export function MentionField({
  askAnswer = false,
  body,
  className,
  describedBy,
  doors,
  draftTargets,
  extraRows,
  fieldRef,
  held = false,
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
  sharedDraft,
  start = "note",
  targets,
  textarea: Textarea = GrowingTextarea,
  textareaDataAttributes,
  writing,
}: {
  readonly askAnswer?: boolean;
  readonly body: string;
  readonly className?: string;
  readonly describedBy?: readonly string[];
  readonly doors?: readonly RefPickerDoor[];
  readonly draftTargets?: readonly string[];
  readonly extraRows?: readonly RefPickerRow[];
  readonly fieldRef?: Ref<MentionFieldHandle | null>;
  readonly held?: boolean;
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
  readonly sharedDraft?: SharedDraft;
  readonly start?: keyof typeof STARTS;
  readonly targets?: {
    readonly label: string;
    readonly nameOf: (target: string) => string;
  };
  readonly textarea?: ComponentType<GrowingTextareaProps>;
  readonly textareaDataAttributes?: Readonly<Record<`data-${string}`, string>>;
  readonly writing: DispatchWritingBoxRow;
}): ReactNode {
  const tooltips = useTooltips();
  const labelLook = tooltips ? textSecondaryOnSurface : ON_PAGE.label;
  const element = useRef<HTMLTextAreaElement | null>(null);
  const [caret, setCaret] = useState(0);
  const [focused, setFocused] = useState(false);
  const [dateRequest, setDateRequest] = useState<OpenDateMention>();
  const datePopup = useRef<HTMLDivElement>(null);
  const pendingTextEdit = useRef<{ inputType: string; range: TextEditRange } | undefined>(
    undefined
  );
  const fieldId = useId();
  const listboxId = useId();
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
  const candidates = useMemo(
    () => (delivered && draftTargets === undefined ? partyReferenceCandidates(body) : []),
    [body, delivered, draftTargets]
  );
  const reader = useDraftPartyReader(candidates.length > 0);
  const parties = useMemo(
    () =>
      delivered
        ? (draftTargets ??
          readDraftParties(body, reader, candidates)?.targets ??
          NO_DRAFT_PARTIES.targets)
        : NO_DRAFT_PARTIES.targets,
    [body, candidates, delivered, draftTargets, reader]
  );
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
      const releaseDefault = skipEchoedDefault(node);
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
        releaseDefault();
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

  const list = (
    <RefPickerList
      field={pickerFloats ? undefined : element}
      id={listboxId}
      layoutAbove={`${size} ${parties.join(" ")}`}
      onTake={takePick}
      picker={picker}
      words={words}
    />
  );

  return (
    <>
      <div
        className={
          labelClassName ??
          (look === undefined ? `block text-sm font-medium ${labelLook}` : "contents")
        }
      >
        {labelHidden ? null : <label htmlFor={fieldId}>{label}</label>}
        <div className={`${look ?? `mt-1 ${STARTS[start]}`} ${className ?? ""}`}>
          <PagePalette>
            <Textarea
              {...(labelHidden ? { label } : { id: fieldId })}
              aria-activedescendant={picker.activeId}
              aria-controls={open ? listboxId : undefined}
              aria-describedby={describedBy?.join(" ") || undefined}
              {...heldField(held)}
              focusShownBy={look === undefined ? "outline" : "container"}
              maxLength={maxLength}
              onChange={(event) => changed(event.target.value, event.target.selectionStart)}
              onDrop={onDrop}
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
              value={body}
              {...textareaDataAttributes}
              {...(askAnswer ? { "data-ask-answer": "" } : {})}
            />
          </PagePalette>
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
        list
      ) : !open ? null : pickerFloats ? (
        <FloatingList anchor={element.current}>{list}</FloatingList>
      ) : (
        <div className="order-last min-w-0 basis-full">{list}</div>
      )}
      {dateRequest === undefined ? null : (
        <LazyDateMentionPicker request={dateRequest} onClose={closeDatePicker} />
      )}
    </>
  );
}
