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
import { borderDefault, linkText, pageInkText, pageMutedText } from "../../theme/shell-classes";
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
      {option.exact_edit === undefined ? null : (
        <span className={`mt-2 block space-y-2 text-sm ${tones.description}`}>
          {(
            [
              [ASK_RECORD_WORDS.exact_edit.approved_base, option.exact_edit.base],
              [ASK_RECORD_WORDS.exact_edit.result, option.exact_edit.result],
            ] as const
          ).map(([label, documents]) =>
            documents && documents.length > 0 ? (
              <span className="block break-all" key={label}>
                {label}{" "}
                {documents
                  .map(({ artifact_id, version }) => `${artifact_id}@v${version}`)
                  .join(", ")}
              </span>
            ) : null
          )}
          {(option.exact_edit.replacements ?? []).map(({ block_id, before, after }) => (
            <span className="block" key={`${block_id}:${before}`}>
              <span className="block font-medium">{block_id}</span>
              <span className="block">{ASK_RECORD_WORDS.exact_edit.before}</span>
              <span className="block whitespace-pre-wrap break-words">{before}</span>
              <span className="block">{ASK_RECORD_WORDS.exact_edit.after}</span>
              <span className="block whitespace-pre-wrap break-words">{after}</span>
            </span>
          ))}
          {(option.exact_edit.affected_requirements ?? []).map(
            ({ artifact_id, block_id, text }) => (
              <span
                className="block whitespace-pre-wrap break-words"
                key={`${artifact_id}:${block_id}`}
              >
                <span className="block font-medium">
                  {ASK_RECORD_WORDS.exact_edit.requirement} {artifact_id}#{block_id}
                </span>
                {text}
              </span>
            )
          )}
          {(option.exact_edit.affected_checks ?? []).map(({ artifact_id, block_id, text }) => (
            <span
              className="block whitespace-pre-wrap break-words"
              key={`${artifact_id}:${block_id}`}
            >
              <span className="block font-medium">
                {ASK_RECORD_WORDS.exact_edit.check} {artifact_id}#{block_id}
              </span>
              {text}
            </span>
          ))}
        </span>
      )}
    </span>
  );
}

export function AskChoiceRow({
  checked,
  className = "",
  held = false,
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
  held?: boolean;
  hotkey?: boolean;
  multiple: boolean;
  name: string;
  onChange: () => void;
  option: AskOptionWithTrees;
  palette?: AskPalette;
  renderText: AskTextRenderer;
  source?: TextSource;
}): ReactNode {
  const tones = TONES[palette];
  return (
    <label className={`${ROW_SHAPE} ${checked ? tones.chosen : tones.choice} ${className}`}>
      <input
        {...heldChoice(held, onChange)}
        className="mt-0.5 size-4 shrink-0"
        checked={checked}
        data-ask-option={hotkey ? "" : undefined}
        name={name}
        type={multiple ? "checkbox" : "radio"}
      />
      <OptionText option={option} palette={palette} renderText={renderText} source={source} />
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
