import { Button, Field, Input } from "@legion/design/ui";
import {
  type ChangeEvent,
  type KeyboardEvent,
  type ReactNode,
  useCallback,
  useEffect,
  useId,
  useLayoutEffect,
  useRef,
  useState,
} from "react";
import { createPortal } from "react-dom";
import { armAcceptedPress } from "../../components/focus-place";
import { armHeldClick } from "../../components/held-press";
import { inputMethodKey } from "../../hooks/inputMethodKey";
import {
  bgTransparent,
  borderStrongHover,
  focusBorder,
  surfaceMutedStrongBg,
  textPrimaryOnSurface,
  textSecondaryHoverToPrimary,
} from "../../theme/classes";
import {
  borderTransparent,
  calloutWarningBg,
  calloutWarningBorder,
  calloutWarningText,
  focusVisibleRing,
  textSecondaryOnSurface,
} from "../../theme/shell-classes";
import { useTextareaHistory } from "../conversation/textarea-history";
import {
  answered,
  arrival,
  NOTHING_KEPT,
  type SentText,
  usedOn,
  type WriteAnswer,
} from "./field-arrival";

export const SAVE_AFTER_MS = 500;

export function ChangedMeanwhile({
  id,
  label,
  mine,
  onKeepTheirs,
  onUse,
}: {
  id?: string;
  label: string;
  mine: readonly string[];
  onKeepTheirs: () => void;
  onUse: (text: string) => void;
}): ReactNode {
  return (
    <span
      aria-label={`${label}, changed by another person`}
      className={`mt-1 block space-y-1 rounded-lg border p-2 text-sm font-normal ${calloutWarningBorder} ${calloutWarningBg} ${calloutWarningText}`}
      id={id}
      role="alert"
    >
      {mine.length === 1 ? (
        <>
          <span className="block">Another person changed this while you wrote. Your text:</span>
          <span className="block whitespace-pre-wrap border-l-2 pl-2">{mine[0]}</span>
          <span className="flex flex-wrap items-center gap-3 xl:any-pointer-coarse:gap-y-6">
            <Button
              data-acts-at-once=""
              onClick={(event) => {
                armHeldClick(event);
                onUse(mine[0]);
              }}
            >
              Use my text
            </Button>
            <Button
              data-acts-at-once=""
              onClick={(event) => {
                armHeldClick(event);
                onKeepTheirs();
              }}
              variant="link"
            >
              Keep their text
            </Button>
          </span>
        </>
      ) : (
        <>
          <span className="block">
            Another person changed this while you wrote. Your texts, newest first:
          </span>
          {mine.map((text) => (
            <span className="block space-y-1" key={text}>
              <span className="block whitespace-pre-wrap border-l-2 pl-2">{text}</span>
              <span className="flex items-center xl:any-pointer-coarse:min-h-11">
                <Button
                  data-acts-at-once=""
                  onClick={(event) => {
                    armHeldClick(event);
                    onUse(text);
                  }}
                >
                  Use this text
                </Button>
              </span>
            </span>
          ))}
          <span className="flex items-center xl:any-pointer-coarse:min-h-11">
            <Button
              data-acts-at-once=""
              onClick={(event) => {
                armHeldClick(event);
                onKeepTheirs();
              }}
              variant="link"
            >
              Keep their text
            </Button>
          </span>
        </>
      )}
    </span>
  );
}

function stopTimer(timer: { current: number | undefined }): void {
  window.clearTimeout(timer.current);
  timer.current = undefined;
}

function heldText(draft: string, base: string, required: boolean): string {
  const typed = draft.trim();
  return required && typed === "" ? base : typed;
}

function oneLine(text: string): string {
  return text.replace(/[\r\n]/g, "");
}

const TITLE_TYPE = "text-[22px] leading-7 font-semibold tracking-tight";

export const HEADING_BOX = `-mx-2 min-w-0 break-words rounded-lg border px-2 py-1 md:py-0 ${TITLE_TYPE} ${borderTransparent} ${textPrimaryOnSurface}`;

export const FIELD_CHIP = `inline-flex min-h-11 max-w-full items-center gap-1 rounded-full px-3 py-1 text-left text-xs font-medium [overflow-wrap:anywhere] sm:min-h-7 sm:px-2 ${surfaceMutedStrongBg} ${textSecondaryOnSurface}`;

export function InPlaceField({
  closed,
  kept: keptByPage,
  keptMadeOn,
  label,
  maxLength,
  noticeAt,
  onKeptChange,
  onSave,
  options,
  placeholder,
  required = false,
  value,
}: {
  closed?: "chip" | "heading";
  kept?: readonly string[];
  keptMadeOn?: (text: string) => string | undefined;
  label: string;
  maxLength?: number;
  noticeAt?: HTMLElement | null;
  onKeptChange?: (kept: readonly string[]) => void;
  // biome-ignore lint/suspicious/noConfusingVoidType: a page that does not say whether its write landed - the owner's - hands a callback that returns nothing, which no answer is (`WriteAnswer`), so the field never reads it as one
  onSave: (next: string, from: string, on: string) => Promise<WriteAnswer> | void;
  options?: readonly string[];
  placeholder?: string;
  required?: boolean;
  value: string;
}): ReactNode {
  const [draft, setDraft] = useState(value);
  const currentDraft = useRef(value);
  const changeDraft = useCallback((text: string) => {
    currentDraft.current = text;
    setDraft(text);
  }, []);
  const [ownKept, setOwnKept] = useState(NOTHING_KEPT);
  const kept = keptByPage ?? ownKept;
  const setKept = onKeptChange ?? setOwnKept;
  const timer = useRef<number | undefined>(undefined);
  const noticeId = useId();
  const [opened, setOpened] = useState(false);
  const returningFocus = useRef(false);
  const box = useRef<HTMLInputElement | HTMLTextAreaElement | null>(null);
  const base = useRef(value);
  const sent = useRef<readonly SentText[]>([]);
  const made = useRef(value);
  const [madeOn] = useState(() => new Map<string, string>());
  const seen = useRef(value);
  const latest = useRef({ kept, onSave, required, setKept });
  latest.current = { kept, onSave, required, setKept };

  const write = (text: string, on = made.current) => {
    base.current = text;
    made.current = text;
    madeOn.set(text, on);
    const entry: SentText = { state: "out", text };
    sent.current = [...sent.current, entry];
    void latest.current.onSave(text, seen.current, on)?.then((answer) => {
      sent.current = answered(sent.current, entry, answer);
    });
  };
  const typed = () => heldText(currentDraft.current, base.current, latest.current.required);
  const save = () => {
    stopTimer(timer);
    const text = typed();
    if (text !== base.current) write(text);
  };
  const saveNow = useRef(save);
  saveNow.current = save;

  useEffect(() => {
    if (value === seen.current) return;
    seen.current = value;
    const { kept: mine, required: needed, setKept: keep } = latest.current;
    const next = arrival(value, heldText(currentDraft.current, base.current, needed), {
      base: base.current,
      kept: mine,
      made: made.current,
      sent: sent.current,
    });
    base.current = next.base;
    made.current = next.made;
    sent.current = next.sent;
    if (next.kept !== mine) keep(next.kept);
    if (!next.take) return;
    stopTimer(timer);
    changeDraft(value);
  }, [changeDraft, value]);

  useEffect(() => {
    const leave = () => saveNow.current();
    window.addEventListener("pagehide", leave);
    return () => {
      window.removeEventListener("pagehide", leave);
      leave();
    };
  }, []);

  useEffect(() => {
    const node = box.current;
    if (!opened || node === null) return;
    node.focus();
    node.setSelectionRange(node.value.length, node.value.length);
  }, [opened]);

  // biome-ignore lint/correctness/useExhaustiveDependencies: `draft` and `opened` are the triggers: each commit of another draft, and the box's opening, fit the heading's box to its text, which the effect reads from the box itself
  useLayoutEffect(() => {
    const node = box.current;
    if (closed !== "heading" || node === null) return;
    node.style.height = "auto";
    node.style.height = `${node.scrollHeight + node.offsetHeight - node.clientHeight}px`;
  }, [closed, draft, opened]);

  const putBack = (text: string) => {
    stopTimer(timer);
    setKept(NOTHING_KEPT);
    changeDraft(text);
    const newest = sent.current.at(-1);
    if (newest?.text === text && newest.state === "out") return;
    const on = usedOn(text, kept, (one) => madeOn.get(one) ?? keptMadeOn?.(one)) ?? made.current;
    write(text, on);
  };
  const notice =
    kept.length === 0 || noticeAt === null ? null : (
      <ChangedMeanwhile
        id={noticeId}
        label={label}
        mine={kept}
        onKeepTheirs={() => setKept(NOTHING_KEPT)}
        onUse={putBack}
      />
    );
  const describedBy = notice === null ? undefined : noticeId;
  const placed = noticeAt ? createPortal(notice, noticeAt) : notice;
  const saveAndClose = () => {
    save();
    changeDraft(heldText(currentDraft.current, base.current, required));
    setOpened(false);
  };
  const focusClosed = (node: HTMLElement | null) => {
    if (node === null || !returningFocus.current) return;
    node.focus();
    returningFocus.current = false;
  };
  const took = (text: string) => {
    changeDraft(oneLine(text));
    stopTimer(timer);
    timer.current = window.setTimeout(() => {
      const typing = box.current;
      if (typing !== null && typing === document.activeElement && typed() !== base.current) {
        armAcceptedPress(typing);
      }
      save();
    }, SAVE_AFTER_MS);
  };
  const headingBox = useTextareaHistory({
    hostRef: box,
    normalize: oneLine,
    value: draft,
    write: took,
  });
  const typing = {
    maxLength,
    onBlur: saveAndClose,
    onChange: (event: ChangeEvent<HTMLInputElement | HTMLTextAreaElement>) =>
      took(event.target.value),
    onKeyDown: (event: KeyboardEvent<HTMLInputElement | HTMLTextAreaElement>) => {
      if (event.key !== "Enter" || inputMethodKey(event)) return;
      event.preventDefault();
      if (closed === undefined) {
        event.currentTarget.blur();
      } else {
        armAcceptedPress(event.currentTarget);
        returningFocus.current = true;
        saveAndClose();
      }
    },
    placeholder,
    ref: (node: HTMLInputElement | HTMLTextAreaElement | null) => {
      box.current = node;
    },
    value: draft,
  };

  if (closed === "heading") {
    return (
      <>
        {opened ? (
          <h1 className={`-mx-2 min-w-0 ${TITLE_TYPE} ${textPrimaryOnSurface}`}>
            <textarea
              {...typing}
              aria-describedby={describedBy}
              aria-label={label}
              className={`block w-full resize-none overflow-hidden rounded-lg border px-2 py-1 outline-none md:py-0 ${TITLE_TYPE} ${borderTransparent} ${bgTransparent} ${textPrimaryOnSurface} ${borderStrongHover} ${focusBorder}`}
              ref={headingBox}
              rows={1}
            />
          </h1>
        ) : (
          <h1
            aria-describedby={describedBy}
            className={`cursor-text ${HEADING_BOX} ${borderStrongHover}`}
            onClick={() => setOpened(true)}
            onFocus={() => {
              if (!returningFocus.current) setOpened(true);
            }}
            onKeyDown={(event) => {
              if (event.key !== "Enter" && event.key !== " ") return;
              event.preventDefault();
              setOpened(true);
            }}
            ref={focusClosed}
            // biome-ignore lint/a11y/noNoninteractiveTabindex: the heading is the title's edit control, as the issue title's heading is, and a keyboard reaches it by Tab.
            tabIndex={0}
          >
            {draft}
          </h1>
        )}
        {placed}
      </>
    );
  }

  const listId = options === undefined ? undefined : `${label.replace(/\W+/g, "-")}-options`;
  const field = (
    <Field describedBy={describedBy} label={label} labelHidden>
      <Input {...typing} list={listId} title={draft === "" ? undefined : draft} />
    </Field>
  );
  return (
    <>
      {closed === undefined ? (
        field
      ) : opened ? (
        <div className="inline-flex min-h-11 max-w-full items-center gap-2 text-sm sm:min-h-7">
          <span aria-hidden="true">{label}</span>
          <div className="w-48 max-w-full">{field}</div>
        </div>
      ) : (
        <button
          aria-describedby={describedBy}
          className={`${FIELD_CHIP} ${textSecondaryHoverToPrimary} outline-none focus-visible:ring-2 ${focusVisibleRing}`}
          onClick={() => setOpened(true)}
          ref={focusClosed}
          type="button"
        >
          <span className="shrink-0 font-normal">{label}</span>
          <span>{draft === "" ? placeholder : draft}</span>
        </button>
      )}
      {listId === undefined || (closed !== undefined && !opened) ? null : (
        <datalist id={listId}>
          {(options ?? []).map((option) => (
            <option key={option} value={option} />
          ))}
        </datalist>
      )}
      {placed}
    </>
  );
}
