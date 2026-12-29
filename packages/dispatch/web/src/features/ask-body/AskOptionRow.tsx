import type { ReactNode } from "react";

import type { AskOptionWithTrees } from "../../api/types";
import { heldChoice } from "../../components/held-press";
import {
  cardHoverBorder,
  pageHairBorder,
  pageInkBorder,
  pageMarkBg,
  pageRowHoverBg,
  selectedCardBg,
  surfaceMutedHoverBg,
  textOptionDescription,
  textPrimaryOnSurface,
} from "../../theme/classes";
import { borderDefault, linkText, pageInkText, pageMutedText } from "../../theme/shell-classes";
import type { AskOptionDigit } from "../inbox/option-digits";
import type { TextSource } from "../refs/text-references";
import { ASK_RECORD_WORDS } from "./ask-body-words";
import type { AskPalette, AskTextRenderer } from "./ask-text";

const ROW_SHAPE = "flex min-h-11 items-start gap-3 rounded-lg border px-3 py-3 text-sm leading-5";

const BARE_ROW_SHAPE = "flex min-h-11 items-start gap-3 rounded-lg py-3 text-sm leading-5";

const BARE_RECORD_SHAPE = "flex min-h-7 items-start gap-2 text-sm";

const BARE_TONES = {
  main: {
    choice: `cursor-pointer ${surfaceMutedHoverBg}`,
    chosen: `cursor-pointer ${selectedCardBg}`,
    ring: "border-ink-muted",
    tick: textPrimaryOnSurface,
  },
  page: {
    choice: `cursor-pointer ${pageRowHoverBg}`,
    chosen: `cursor-pointer ${pageMarkBg}`,
    ring: "border-page-quiet",
    tick: pageInkText,
  },
} as const;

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
  return (
    <span className="min-w-0">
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
    </span>
  );
}

export function AskChoiceRow({
  bare = false,
  checked,
  className = "",
  form,
  held = false,
  hotkey,
  multiple,
  name,
  onChange,
  onReselect,
  option,
  other = false,
  palette = "main",
  renderText,
  source,
}: {
  bare?: boolean;
  checked: boolean;
  className?: string;
  form?: string;
  held?: boolean;
  hotkey?: AskOptionDigit | undefined;
  multiple: boolean;
  name: string;
  onChange: () => void;
  onReselect?: () => void;
  option: AskOptionWithTrees;
  other?: boolean;
  palette?: AskPalette;
  renderText: AskTextRenderer;
  source?: TextSource;
}): ReactNode {
  const tones = bare ? BARE_TONES[palette] : TONES[palette];
  return (
    <label
      className={`${bare ? BARE_ROW_SHAPE : ROW_SHAPE} ${checked ? tones.chosen : tones.choice} ${className}`}
    >
      <input
        {...heldChoice(held, onChange)}
        aria-keyshortcuts={hotkey}
        // biome-ignore lint/plugin/literal-style: main's 2 px drop of the option mark, which keeps it on the first line of the option's text
        className={`mt-0.5 size-4 shrink-0 ${bare && !multiple ? `appearance-none rounded-full border-[1.5px] ${BARE_TONES[palette].ring} checked:appearance-auto checked:border-0` : ""}`}
        checked={checked}
        data-ask-option={other ? undefined : ""}
        data-ask-option-key={hotkey}
        form={form}
        name={name}
        onClick={held || multiple || !checked ? undefined : onReselect}
        type={multiple ? "checkbox" : "radio"}
      />
      <OptionText option={option} palette={palette} renderText={renderText} source={source} />
    </label>
  );
}

export function AskRecordRow({
  bare = false,
  className = "",
  option,
  palette = "main",
  renderText,
  selected,
  source,
}: {
  bare?: boolean;
  className?: string;
  option: AskOptionWithTrees;
  palette?: AskPalette;
  renderText: AskTextRenderer;
  selected: boolean;
  source?: TextSource;
}): ReactNode {
  const tones = TONES[palette];
  if (bare) {
    return (
      <li className={BARE_RECORD_SHAPE} data-selected={selected}>
        {selected ? (
          <span
            aria-label={ASK_RECORD_WORDS.option_selected}
            className={`w-5 shrink-0 text-center font-semibold ${BARE_TONES[palette].tick}`}
            role="img"
          >
            ✓
          </span>
        ) : (
          <span aria-hidden className="w-5 shrink-0" />
        )}
        <OptionText option={option} palette={palette} renderText={renderText} source={source} />
      </li>
    );
  }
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
      <OptionText option={option} palette={palette} renderText={renderText} source={source} />
    </li>
  );
}
