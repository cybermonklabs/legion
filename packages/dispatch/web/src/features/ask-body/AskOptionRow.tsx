import { Checkbox, Radio } from "@legion/design";
import { inputMethodKey } from "@legion/design/hooks/inputMethodKey";
import {
  cardHoverBorder,
  selectedCardBg,
  textOptionDescription,
  textPrimaryOnSurface,
} from "@legion/design/theme/classes";
import { borderDefault, linkText } from "@legion/design/theme/shell-classes";
import type { ReactNode } from "react";
import type { AskOptionWithTrees } from "../../api/types";
import { pageHairBorder, pageInkBorder, pageMarkBg, pageRowHoverBg } from "../../theme/classes";
import { pageInkText, pageMutedText } from "../../theme/shell-classes";
import type { TextSource } from "../refs/text-references";
import { ASK_RECORD_WORDS } from "./ask-body-words";
import { type AskPalette, AskText, type TextReading } from "./ask-text";

/** Each choice keeps its mark beside the complete label and description in one tap target. */
const ROW_SHAPE = "flex min-h-11 items-start gap-3 rounded-control border px-3 py-3 type-body";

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

/** The label/description column is a flex item; `min-w-0` overrides its `min-width: auto` so it
 *  shrinks to the row and `MarkdownBody`'s own `break-words` folds a long word. The row's parent
 *  `<fieldset>` needs `min-w-0` too: its UA default `min-inline-size: min-content` would let the
 *  longest unbroken word widen the fieldset past a narrow card before anything here applies. The
 *  label and the description are drawn inline in the host's reading (R17). */
function OptionText({
  option,
  palette,
  textReading,
  source,
}: {
  option: AskOptionWithTrees;
  palette: AskPalette;
  textReading: TextReading;
  source?: TextSource;
}): ReactNode {
  const tones = TONES[palette];
  return (
    <span className="min-w-0">
      <span className={`font-medium ${tones.label}`}>
        <AskText
          textReading={textReading}
          text={{
            markdown: option.label,
            source,
            surface: "ask-option-text",
            tree: option.label_tree,
            variant: "inline",
          }}
        />
      </span>
      {option.description === undefined ? null : (
        <span className={`mt-1 block type-body ${tones.description}`}>
          <AskText
            textReading={textReading}
            text={{
              markdown: option.description,
              source,
              surface: "ask-option-text",
              tree: option.description_tree,
              variant: "inline",
            }}
          />
        </span>
      )}
    </span>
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
  textReading,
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
  textReading: TextReading;
  /** The ask whose option this is (`TextSource`), so a `#id` in its label resolves against the
   *  document that ask is scoped to; none where the option is a document block's own
   *  attribute, which no ask row stands behind. */
  source?: TextSource;
}): ReactNode {
  const tones = TONES[palette];
  // A chosen option takes the same border and fill the recorded answer shows afterwards, so
  // choosing and having chosen read alike.
  return (
    <div
      className={`${ROW_SHAPE} [&>span]:w-full [&_label]:min-w-0 [&_label]:flex-1 ${checked ? tones.chosen : tones.choice} ${className}`}
    >
      {multiple ? (
        <Checkbox
          checked={checked}
          data-ask-option={hotkey ? "" : undefined}
          label={
            <OptionText
              option={option}
              palette={palette}
              textReading={textReading}
              source={source}
            />
          }
          name={name}
          onCheckedChange={onChange}
        />
      ) : (
        <Radio
          data-ask-option={hotkey ? "" : undefined}
          label={
            <OptionText
              option={option}
              palette={palette}
              textReading={textReading}
              source={source}
            />
          }
          onKeyDown={(event) => {
            if (
              event.key !== "Enter" ||
              event.altKey ||
              event.ctrlKey ||
              event.metaKey ||
              event.shiftKey ||
              inputMethodKey(event)
            ) {
              return;
            }
            // Foundation radios leave Enter inert. Ask options keep the form's implicit
            // submit, including its refusal and duplicate-submit guard.
            const form = event.currentTarget.closest("form");
            if (form === null) return;
            event.preventDefault();
            form.requestSubmit();
          }}
          value={option.label}
        />
      )}
    </div>
  );
}

/** A recorded option: ticked and tinted when it was chosen. */
export function AskRecordRow({
  className = "",
  option,
  palette = "main",
  textReading,
  selected,
  source,
}: {
  className?: string;
  option: AskOptionWithTrees;
  /** The palette the row draws in (`TONES`), as `AskChoiceRow`'s. */
  palette?: AskPalette;
  textReading: TextReading;
  selected: boolean;
  /** The ask whose option this is (`TextSource`); see `AskChoiceRow`. */
  source?: TextSource;
}): ReactNode {
  const tones = TONES[palette];
  return (
    <li
      className={`${ROW_SHAPE} ${selected ? tones.recorded : `${tones.record} ${className}`}`}
      data-selected={selected}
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
      <OptionText option={option} palette={palette} textReading={textReading} source={source} />
    </li>
  );
}
