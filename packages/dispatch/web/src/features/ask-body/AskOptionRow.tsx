import { Icon } from "@legion/design/ui";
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
  textOptionDescription,
  textPrimaryOnSurface,
} from "../../theme/classes";
import {
  borderDefault,
  kbdHint,
  linkText,
  pageInkText,
  pageMutedText,
} from "../../theme/shell-classes";
import type { AskOptionDigit } from "../inbox/option-digits";
import type { TextSource } from "../refs/text-references";
import { ASK_RECORD_WORDS } from "./ask-body-words";
import type { AskPalette, AskTextRenderer } from "./ask-text";

const ROW_SHAPE = "flex min-h-11 items-start gap-3 rounded-lg border px-3 py-3 text-sm leading-5";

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

const QUIET_SHAPE = "flex items-start gap-2 text-sm leading-prose";

function QuietOptionText({
  chosen,
  option,
  renderText,
  source,
}: {
  chosen: boolean;
  option: AskOptionWithTrees;
  renderText: AskTextRenderer;
  source?: TextSource;
}): ReactNode {
  const label = renderText({
    markdown: option.label,
    source,
    surface: "ask-option-text",
    tree: option.label_tree,
    variant: "inline",
  });
  return (
    <span className="min-w-0">
      <span className="inline-grid" data-ask-option-label="">
        <span aria-hidden className="invisible col-start-1 row-start-1 font-semibold">
          {label}
        </span>
        <span
          className={`col-start-1 row-start-1 ${chosen ? "font-semibold text-page-decision" : "text-page-ink"}`}
        >
          {label}
        </span>
      </span>
      {option.description === undefined || option.description === "" ? null : (
        <span className="text-page-muted" data-ask-option-description="">
          {" "}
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
  approvalAction,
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
  quiet = false,
  renderText,
  showHotkey = false,
  showHotkeyOnFocus = false,
  source,
}: {
  approvalAction?: "approve" | "request-changes";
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
  quiet?: boolean;
  renderText: AskTextRenderer;
  showHotkey?: boolean;
  showHotkeyOnFocus?: boolean;
  source?: TextSource;
}): ReactNode {
  const tones = TONES[palette];
  return (
    <label
      className={
        quiet
          ? `${QUIET_SHAPE} cursor-pointer ${className}`
          : `${ROW_SHAPE} ${checked ? tones.chosen : tones.choice} ${className}`
      }
    >
      <input
        {...heldChoice(held, onChange)}
        // biome-ignore lint/plugin/literal-style: main's mt-0.5 centres the card's 16 px mark on its first line; the quiet 12 px mark takes mt-1
        className={quiet ? "mt-1 size-3 shrink-0" : "mt-0.5 size-4 shrink-0"}
        checked={checked}
        data-ask-approval={approvalAction}
        data-ask-option={other ? undefined : ""}
        data-ask-option-key={hotkey}
        form={form}
        name={name}
        onClick={held || multiple || !checked ? undefined : onReselect}
        type={multiple ? "checkbox" : "radio"}
      />
      {quiet ? (
        <QuietOptionText chosen={checked} option={option} renderText={renderText} source={source} />
      ) : (
        <OptionText option={option} palette={palette} renderText={renderText} source={source} />
      )}
      {showHotkey && hotkey !== undefined ? (
        <span
          aria-hidden="true"
          className={`ml-auto shrink-0 rounded-md px-1 text-xs ${kbdHint} ${showHotkeyOnFocus ? "invisible group-focus:visible [.group:has([data-ask-option-key]:focus)_&]:visible" : ""}`}
        >
          <kbd>{hotkey}</kbd>
        </span>
      ) : null}
    </label>
  );
}

export function AskRecordRow({
  className = "",
  option,
  palette = "main",
  quiet = false,
  renderText,
  selected,
  source,
}: {
  className?: string;
  option: AskOptionWithTrees;
  palette?: AskPalette;
  quiet?: boolean;
  renderText: AskTextRenderer;
  selected: boolean;
  source?: TextSource;
}): ReactNode {
  const tones = TONES[palette];
  if (quiet) {
    return (
      <li className={QUIET_SHAPE} data-selected={selected}>
        <span
          className="w-3 shrink-0 text-page-quiet"
          {...(selected
            ? { "aria-label": ASK_RECORD_WORDS.option_selected, role: "img" }
            : { "aria-hidden": true })}
        >
          {selected ? "●" : "○"}
        </span>
        <QuietOptionText
          chosen={selected}
          option={option}
          renderText={renderText}
          source={source}
        />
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
          className={`flex h-5 w-3 shrink-0 items-center justify-center ${tones.tick}`}
          role="img"
        >
          <Icon name="check" />
        </span>
      ) : (
        <span aria-hidden className="w-3" />
      )}
      <OptionText option={option} palette={palette} renderText={renderText} source={source} />
    </li>
  );
}
