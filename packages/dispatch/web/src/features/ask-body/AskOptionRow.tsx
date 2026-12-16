import { type ReactNode, useCallback, useLayoutEffect, useRef, useState } from "react";
import { flushSync } from "react-dom";

import type { AskOptionWithTrees } from "../../api/types";
import { INBOX_OPEN_TEXT_BOX_ATTRIBUTE } from "../../lib/inbox-open-end";
import { useInboxOpenElementTiming } from "../../lib/inbox-open-paint";
import { INBOX_OPEN_BODY_ATTRIBUTE } from "../../lib/timing-contract";
import {
  cardHoverBorder,
  pageHairBorder,
  pageInkBorder,
  pageMarkBg,
  pageRowHoverBg,
  selectedCardBg,
  textOptionDescription,
  textPrimaryOnSurface,
} from "../../theme/classes";
import { borderDefault, linkText, pageInkText, pageMutedText } from "../../theme/shell-classes";
import type { TextSource } from "../refs/text-references";
import { ASK_RECORD_WORDS } from "./ask-body-words";
import type { AskPalette, AskTextRenderer } from "./ask-text";

/** The shape of an option's row, whichever palette draws it. One line of `text-sm` (20 px) and
 *  12 px above and below it is the 44 px tap target, so a one-line option sits centred in its
 *  row; the mark beside it is centred on that first line. */
const ROW_SHAPE = "flex min-h-11 items-start gap-3 rounded-lg border px-3 py-3 text-sm leading-5";

/**
 * The colours of an option's row by the palette its host hands (`AskPalette`), as
 * `issue-page/DecisionActions.tsx` keeps its own: `main`'s are the classes every surface of
 * today's pages draws, and the new issue page's take the role `main`'s colour has - a row's rule
 * is the hairline, a row under the pointer is on the mark grey (`pageRowHoverBg`), a chosen or a
 * recorded choice is the ink's rule on the mark grey where `main` draws its selected card, the
 * label and the recorded choice's tick are the ink and the description the muted grey. Each pair
 * is one `theme/classes.ts` registers for the page (the ink and the muted grey on the paper and
 * on the mark grey).
 */
const TONES = {
  main: {
    choice: `${borderDefault} cursor-pointer ${cardHoverBorder}`,
    chosen: `${borderDefault} cursor-pointer ${selectedCardBg}`,
    description: textOptionDescription,
    label: textPrimaryOnSurface,
    record: borderDefault,
    recorded: `${borderDefault} ${selectedCardBg}`,
    tick: linkText,
  },
  page: {
    choice: `${pageHairBorder} cursor-pointer ${pageRowHoverBg}`,
    chosen: `${pageInkBorder} cursor-pointer ${pageMarkBg}`,
    description: pageMutedText,
    label: pageInkText,
    record: pageHairBorder,
    recorded: `${pageInkBorder} ${pageMarkBg}`,
    tick: pageInkText,
  },
} as const;

/** Whether the words in `box` stand as they will be shown: some are drawn, none is still
 *  formatting, and none is the literal text a body shows while it parses (`data-markdown-source`),
 *  whose formatting replaces it before the body says it is no longer pending. */
function wordsComplete(box: HTMLElement): boolean {
  return (
    box.textContent !== "" &&
    box.querySelector("[data-markdown-pending], [data-markdown-source]") === null
  );
}

/** An option's text box inside an Inbox result, one element for the words it was built with. Its
 *  words can come after it was drawn: a stored text's engine still loading draws nothing, and a
 *  long one shows its literal text while it parses. Once they stand complete, `onComplete` asks
 *  for a box of its own around them, so Chromium times the paint of the words as they stand. It
 *  is asked in a commit of its own in the mutation's microtask, so the new box stands before the
 *  browser paints, and no frame shows the complete words in the box drawn without them. */
function OptionTextBox({
  children,
  identifier,
  onComplete,
}: {
  children: ReactNode;
  identifier: string;
  onComplete: () => void;
}): ReactNode {
  const box = useRef<HTMLSpanElement>(null);
  useLayoutEffect(() => {
    const element = box.current;
    if (element === null || wordsComplete(element)) return;
    const watch = new MutationObserver(() => {
      if (!wordsComplete(element)) return;
      watch.disconnect();
      flushSync(onComplete);
    });
    watch.observe(element, {
      attributeFilter: ["data-markdown-pending"],
      characterData: true,
      childList: true,
      subtree: true,
    });
    return () => watch.disconnect();
  }, [onComplete]);
  return (
    <span
      className="min-w-0"
      ref={box}
      {...{ [INBOX_OPEN_TEXT_BOX_ATTRIBUTE]: "", elementtiming: identifier }}
    >
      {children}
    </span>
  );
}

/** The label/description column is a flex item; `min-w-0` overrides its `min-width: auto` so it
 *  shrinks to the row and `MarkdownBody`'s own `break-words` folds a long word. The row's parent
 *  `<fieldset>` needs `min-w-0` too: its UA default `min-inline-size: min-content` would let the
 *  longest unbroken word widen the fieldset past a narrow card before anything here applies. The
 *  label and the description are drawn inline through the caller's renderer (R17). Inside an Inbox
 *  result the column is the box that holds the row's words (`OptionTextBox`), built again for each
 *  generation, each text, and once more where its words come after it was drawn; the row and its
 *  input keep their elements. */
function OptionText({
  option,
  palette,
  renderText,
  source,
}: {
  option: AskOptionWithTrees;
  palette: AskPalette;
  renderText: AskTextRenderer;
  source?: TextSource;
}): ReactNode {
  const tones = TONES[palette];
  const identifier = useInboxOpenElementTiming();
  const [completed, setCompleted] = useState(0);
  const complete = useCallback(() => setCompleted((count) => count + 1), []);
  const words = (
    <>
      <span className={`font-medium ${tones.label}`}>
        {renderText({
          markdown: option.label,
          source,
          surface: "ask-option-text",
          tree: option.label_tree,
          variant: "inline",
        })}
      </span>
      {option.description === undefined ? null : (
        <span className={`mt-0.5 block text-sm ${tones.description}`}>
          {renderText({
            markdown: option.description,
            source,
            surface: "ask-option-text",
            tree: option.description_tree,
            variant: "inline",
          })}
        </span>
      )}
    </>
  );
  return identifier === undefined ? (
    <span className="min-w-0">{words}</span>
  ) : (
    <OptionTextBox
      identifier={identifier}
      key={`${identifier}\0${option.label}\0${option.description ?? ""}\0${completed}`}
      onComplete={complete}
    >
      {words}
    </OptionTextBox>
  );
}

/** A choosable option: a radio or checkbox row. The `name` groups radios per ask. `hotkey` marks
 * the input `data-ask-option` so the Inbox's number keys 1–9 pick it (the real options of the
 * focused ask, not Other). */
export function AskChoiceRow({
  checked,
  className = "",
  hotkey = false,
  multiple,
  name,
  onChange,
  option,
  palette = "main",
  renderText,
  source,
}: {
  checked: boolean;
  className?: string;
  hotkey?: boolean;
  multiple: boolean;
  name: string;
  onChange: () => void;
  option: AskOptionWithTrees;
  /** The palette the row draws in (`TONES`): `main`'s, unless the ask body's host hands the
   *  page's. */
  palette?: AskPalette;
  renderText: AskTextRenderer;
  /** The ask whose option this is (`TextSource`), so a `#id` in its label resolves against the
   *  document that ask is scoped to; none where the option is a document block's own
   *  attribute, which no ask row stands behind. */
  source?: TextSource;
}): ReactNode {
  const tones = TONES[palette];
  const identifier = useInboxOpenElementTiming();
  // A chosen option takes the same border and fill the recorded answer shows afterwards, so
  // choosing and having chosen read alike.
  return (
    <label
      className={`${ROW_SHAPE} ${checked ? tones.chosen : tones.choice} ${className}`}
      {...{ [INBOX_OPEN_BODY_ATTRIBUTE]: identifier === undefined ? undefined : "" }}
    >
      <input
        className="mt-0.5 size-4 shrink-0"
        checked={checked}
        data-ask-option={hotkey ? "" : undefined}
        name={name}
        onChange={onChange}
        type={multiple ? "checkbox" : "radio"}
      />
      <OptionText option={option} palette={palette} renderText={renderText} source={source} />
    </label>
  );
}

/** A recorded option: ticked and tinted when it was chosen. */
export function AskRecordRow({
  className = "",
  option,
  palette = "main",
  renderText,
  selected,
  source,
}: {
  className?: string;
  option: AskOptionWithTrees;
  /** The palette the row draws in (`TONES`), as `AskChoiceRow`'s. */
  palette?: AskPalette;
  renderText: AskTextRenderer;
  selected: boolean;
  /** The ask whose option this is (`TextSource`); see `AskChoiceRow`. */
  source?: TextSource;
}): ReactNode {
  const tones = TONES[palette];
  const identifier = useInboxOpenElementTiming();
  return (
    <li
      className={`${ROW_SHAPE} ${selected ? tones.recorded : `${tones.record} ${className}`}`}
      data-selected={selected}
      {...{ [INBOX_OPEN_BODY_ATTRIBUTE]: identifier === undefined ? undefined : "" }}
    >
      {selected ? (
        <span
          aria-label={ASK_RECORD_WORDS.option_selected}
          className={`font-semibold ${tones.tick}`}
          role="img"
        >
          ✓
        </span>
      ) : (
        <span aria-hidden className="w-3" />
      )}
      <OptionText option={option} palette={palette} renderText={renderText} source={source} />
    </li>
  );
}
