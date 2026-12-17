import { type KeyboardEvent, type ReactNode, useEffect, useId, useRef, useState } from "react";

import { Chip } from "../../components/Chip";
import { useTooltips } from "../../components/tooltips";
import {
  focusBorder,
  pageFailedText,
  pageHairBorder,
  pagePaperBg,
  textPrimaryOnSurface,
} from "../../theme/classes";
import {
  borderDefault,
  dangerText,
  inputClasses,
  pageInkText,
  pageMutedText,
  surfaceMutedBg,
  textMutedOnSurface,
} from "../../theme/shell-classes";
import { REWRITE_INSTRUCTIONS_WORDS } from "./ask-body-words";

/** The most characters instructions hold, which the route refuses past. */
export const INSTRUCTIONS_MAX = 2_000;
/** Past this many characters the box shows its count. */
const COUNT_SHOWN_FROM = 1_800;

const ON_PAGE = {
  field: `${pageHairBorder} ${pagePaperBg} ${pageInkText} placeholder:text-page-quiet ${focusBorder}`,
  frame: `${pageHairBorder} bg-page-question-tint`,
  muted: pageMutedText,
} as const;

/**
 * The box a person types a Rewrite's instructions in, above the question it changes: a field,
 * whose Enter sends what it holds and whose Shift+Enter adds a line, and the ready choices, each
 * of which sends its own instructions at once. Escape, or the focus leaving the box, closes it,
 * and the host keeps what the field holds for the next opening. `selectAll` selects the text the
 * box opens with, as a failed run's instructions are offered back to change.
 */
export function RewriteInstructionsBox({
  onClose,
  onSend,
  onTextChange,
  selectAll,
  text,
}: {
  onClose: () => void;
  onSend: (instructions: string) => void;
  onTextChange: (text: string) => void;
  selectAll: boolean;
  text: string;
}): ReactNode {
  const tooltips = useTooltips();
  const field = useRef<HTMLTextAreaElement>(null);
  const box = useRef<HTMLDivElement>(null);
  const reasonId = useId();
  const [refusal, setRefusal] = useState<string | null>(null);
  useEffect(() => {
    const node = field.current;
    if (node === null) return;
    node.focus();
    if (selectAll) node.select();
    else node.setSelectionRange(node.value.length, node.value.length);
  }, [selectAll]);
  const length = [...text.trim()].length;
  const send = (instructions: string) => {
    const words = instructions.trim();
    if (words === "") {
      setRefusal(REWRITE_INSTRUCTIONS_WORDS.empty);
      return;
    }
    if ([...words].length > INSTRUCTIONS_MAX) {
      setRefusal(REWRITE_INSTRUCTIONS_WORDS.too_long);
      return;
    }
    onSend(words);
  };
  const keyDown = (event: KeyboardEvent<HTMLTextAreaElement>) => {
    if (event.nativeEvent.isComposing) return;
    if (event.key === "Escape") {
      event.preventDefault();
      event.stopPropagation();
      onClose();
      return;
    }
    if (event.key === "Enter" && !event.shiftKey && !event.metaKey && !event.ctrlKey) {
      event.preventDefault();
      event.stopPropagation();
      send(text);
    }
  };
  const fieldLook = tooltips ? `${inputClasses(true)} ${textPrimaryOnSurface}` : ON_PAGE.field;
  const muted = tooltips ? textMutedOnSurface : ON_PAGE.muted;
  return (
    <div
      className={`mb-2 min-w-0 basis-full space-y-2 rounded-lg border p-2.5 ${tooltips ? `${borderDefault} ${surfaceMutedBg}` : ON_PAGE.frame}`}
      data-rewrite-instructions=""
      onBlur={(event) => {
        if (!box.current?.contains(event.relatedTarget as Node | null)) onClose();
      }}
      ref={box}
    >
      <label className={`block text-xs font-medium ${muted}`} htmlFor={`${reasonId}-field`}>
        {REWRITE_INSTRUCTIONS_WORDS.label}
      </label>
      <textarea
        aria-describedby={refusal === null ? undefined : reasonId}
        className={`block w-full resize-none rounded-lg border px-3 py-2 text-sm font-normal outline-none field-sizing-content max-h-[40vh] min-h-11 ${fieldLook}`}
        data-rewrite-instructions-field=""
        id={`${reasonId}-field`}
        onChange={(event) => {
          setRefusal(null);
          onTextChange(event.target.value);
        }}
        onKeyDown={keyDown}
        placeholder={REWRITE_INSTRUCTIONS_WORDS.placeholder}
        ref={field}
        rows={1}
        value={text}
      />
      <div className="flex flex-wrap items-center gap-2">
        {REWRITE_INSTRUCTIONS_WORDS.choices.map((choice) => (
          <Chip
            hooks={{ "data-rewrite-instructions-choice": choice.id }}
            key={choice.id}
            onClick={() => send(choice.instructions)}
            size="compact"
          >
            {choice.label}
          </Chip>
        ))}
        <span className={`ml-auto text-xs ${muted}`}>
          {length > COUNT_SHOWN_FROM
            ? `${length.toLocaleString("en-US")} / ${INSTRUCTIONS_MAX.toLocaleString("en-US")}`
            : REWRITE_INSTRUCTIONS_WORDS.keys}
        </span>
      </div>
      {refusal === null ? null : (
        <p
          className={`text-xs ${tooltips ? dangerText : pageFailedText}`}
          data-rewrite-instructions-refusal=""
          id={reasonId}
          role="status"
        >
          {refusal}
        </p>
      )}
    </div>
  );
}
