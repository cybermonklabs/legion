import type { ReactNode } from "react";

import type { AskOptionWithTrees } from "../../api/types";
import { heldChoice } from "../../components/held-press";
import { InboxOpenWordsBox } from "../../components/InboxOpenWordsBox";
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
        // biome-ignore lint/plugin/literal-style: INFRA-8370 R4 legacy: main's class, kept as is so LINUX-3826 draws nothing differently outside the Inbox open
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
    <InboxOpenWordsBox
      className="min-w-0"
      identifier={identifier}
      shows={[option.label, option.description ?? ""]}
    >
      {words}
    </InboxOpenWordsBox>
  );
}

export function AskChoiceRow({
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
  showHotkey = false,
  showHotkeyOnFocus = false,
  source,
}: {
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
  showHotkey?: boolean;
  showHotkeyOnFocus?: boolean;
  source?: TextSource;
}): ReactNode {
  const tones = TONES[palette];
  const identifier = useInboxOpenElementTiming();
  return (
    <label
      className={`${ROW_SHAPE} ${checked ? tones.chosen : tones.choice} ${className}`}
      {...{ [INBOX_OPEN_BODY_ATTRIBUTE]: identifier === undefined ? undefined : "" }}
    >
      {/* biome-ignore lint/plugin/native-control: INFRA-8370 R4 legacy: main's native control; the design Button takes no className and only a string child, so it cannot draw this control unchanged */}
      <input
        {...heldChoice(held, onChange)}
        // biome-ignore lint/plugin/literal-style: INFRA-8370 R4 legacy: main's class, kept as is so LINUX-3826 draws nothing differently outside the Inbox open
        className="mt-0.5 size-4 shrink-0"
        checked={checked}
        data-ask-option={other ? undefined : ""}
        data-ask-option-key={hotkey}
        form={form}
        name={name}
        onClick={held || multiple || !checked ? undefined : onReselect}
        type={multiple ? "checkbox" : "radio"}
      />
      <OptionText option={option} palette={palette} renderText={renderText} source={source} />
      {showHotkey && hotkey !== undefined ? (
        <kbd
          aria-hidden="true"
          className={`ml-auto shrink-0 rounded-md px-1 text-xs ${kbdHint} ${showHotkeyOnFocus ? "invisible group-focus:visible [.group:has([data-ask-option-key]:focus)_&]:visible" : ""}`}
        >
          {hotkey}
        </kbd>
      ) : null}
    </label>
  );
}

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
  palette?: AskPalette;
  renderText: AskTextRenderer;
  selected: boolean;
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
