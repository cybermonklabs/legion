import { Chip, GrowingTextarea, MD_CLEARANCE_FOR_28 } from "@legion/design/ui";
import {
  createContext,
  type KeyboardEvent,
  type ReactNode,
  useEffect,
  useId,
  useRef,
  useState,
} from "react";

import { CONTROL } from "../../components/control-names";
import { PagePalette, useTooltips } from "../../components/tooltips";
import { inputMethodKey } from "../../hooks/inputMethodKey";
import { pageFailedText, pageHairBorder } from "../../theme/classes";
import {
  borderDefault,
  dangerText,
  pageMutedText,
  surfaceMutedBg,
  textMutedOnSurface,
} from "../../theme/shell-classes";
import { held } from "../shell/typing-hold";
import { ReadWaitLine, useCardReadHold, useReadWaitShown } from "../writes/read-hold";
import { ASK_MENU_WORDS, REWRITE_INSTRUCTIONS_WORDS } from "./ask-body-words";

export const INSTRUCTIONS_MAX = 2_000;
const COUNT_SHOWN_FROM = 1_800;

export const BlockInstructionsSlot = createContext<HTMLElement | null>(null);

const ON_PAGE = {
  failed: pageFailedText,
  frame: `${pageHairBorder} bg-page-question-tint`,
  muted: pageMutedText,
} as const;

export function RewriteInstructionsBox({
  onClose,
  onSend,
  onTextChange,
  returnFocus,
  running,
  selectAll,
  text,
}: {
  onClose: () => void;
  onSend: (instructions: string) => void;
  onTextChange: (text: string) => void;
  returnFocus: () => void;
  running: boolean;
  selectAll: boolean;
  text: string;
}): ReactNode {
  const tooltips = useTooltips();
  const field = useRef<HTMLTextAreaElement>(null);
  const box = useRef<HTMLDivElement>(null);
  const id = useId();
  const [refusal, setRefusal] = useState<string | null>(null);
  const readHeld = useCardReadHold();
  const waitShown = useReadWaitShown();
  const openedSelected = useRef(selectAll);
  useEffect(() => {
    const node = field.current;
    if (node === null || held()) return;
    node.focus();
    if (openedSelected.current) node.select();
    else node.setSelectionRange(node.value.length, node.value.length);
  }, []);
  const length = [...text.trim()].length;
  const send = (instructions: string) => {
    if (running) return;
    const words = instructions.trim();
    if (words === "") setRefusal(REWRITE_INSTRUCTIONS_WORDS.empty);
    else if ([...words].length > INSTRUCTIONS_MAX) setRefusal(REWRITE_INSTRUCTIONS_WORDS.too_long);
    else if (!readHeld()) {
      returnFocus();
      onSend(words);
    }
  };
  const notice = running ? ASK_MENU_WORDS.rewrite_refused : refusal;
  const keyDown = (event: KeyboardEvent<HTMLTextAreaElement>) => {
    if (inputMethodKey(event)) return;
    if (event.key === "Escape") {
      event.preventDefault();
      event.stopPropagation();
      returnFocus();
      onClose();
    } else if (event.key === "Enter" && !event.shiftKey && !event.metaKey && !event.ctrlKey) {
      event.preventDefault();
      event.stopPropagation();
      send(text);
    }
  };
  const muted = tooltips ? textMutedOnSurface : ON_PAGE.muted;
  return (
    // biome-ignore lint/a11y/noStaticElementInteractions: the focus leaving the box closes it, and a press inside it keeps the focus in its field; its controls are its field and its choices
    <div
      className={`mb-2 min-w-0 basis-full space-y-2 rounded-lg border p-2 ${tooltips ? `${borderDefault} ${surfaceMutedBg}` : ON_PAGE.frame}`}
      data-rewrite-instructions=""
      onBlur={(event) => {
        if (!box.current?.contains(event.relatedTarget as Node | null)) onClose();
      }}
      onMouseDown={(event) => {
        if (event.target !== field.current) event.preventDefault();
      }}
      ref={box}
    >
      <label className={`block text-xs font-medium ${muted}`} htmlFor={`${id}-field`}>
        {REWRITE_INSTRUCTIONS_WORDS.label}
      </label>
      {}
      <PagePalette>
        <GrowingTextarea
          aria-describedby={
            [notice === null ? "" : `${id}-refusal`, waitShown ? `${id}-wait` : ""]
              .join(" ")
              .trim() || undefined
          }
          aria-invalid={(!running && refusal !== null) || undefined}
          data-rewrite-instructions-field=""
          id={`${id}-field`}
          onChange={(event) => {
            setRefusal(null);
            onTextChange(event.target.value);
          }}
          onKeyDown={keyDown}
          placeholder={REWRITE_INSTRUCTIONS_WORDS.placeholder}
          ref={field}
          value={text}
        />
        <div className={`flex flex-wrap items-center gap-2 ${MD_CLEARANCE_FOR_28}`}>
          {REWRITE_INSTRUCTIONS_WORDS.choices.map((choice) => (
            <Chip
              data-acts-at-once=""
              data-control={CONTROL.chip}
              data-rewrite-instructions-choice={choice.id}
              key={choice.id}
              label={choice.label}
              onClick={() => send(choice.instructions)}
              size="page"
            />
          ))}
          {length > COUNT_SHOWN_FROM ? (
            <span className={`ml-auto text-xs ${muted}`} data-rewrite-instructions-count="">
              {`${length.toLocaleString("en-US")} / ${INSTRUCTIONS_MAX.toLocaleString("en-US")}`}
            </span>
          ) : null}
        </div>
      </PagePalette>
      <ReadWaitLine id={`${id}-wait`} />
      {notice === null ? null : (
        <p
          className={`text-xs ${running ? muted : tooltips ? dangerText : ON_PAGE.failed}`}
          data-rewrite-instructions-refusal={running ? undefined : ""}
          data-rewrite-instructions-running={running ? "" : undefined}
          id={`${id}-refusal`}
          role="status"
        >
          {notice}
        </p>
      )}
    </div>
  );
}
