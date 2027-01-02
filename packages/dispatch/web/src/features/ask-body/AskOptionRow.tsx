import type { AskOptionWithTrees } from "@legion/contracts";
import { ChoiceMark, Icon, PaletteScope } from "@legion/design/ui";
import { type ReactNode, useId } from "react";
import { heldChoice } from "../../components/held-press";
import {
  askAnswerBand,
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
import {
  borderDefault,
  linkText,
  pageInkText,
  pageMutedText,
  pageQuietText,
  textMutedOnSurface,
} from "../../theme/shell-classes";
import type { AskOptionDigit } from "../inbox/option-digits";
import type { TextSource } from "../refs/text-references";
import { ASK_RECORD_WORDS } from "./ask-body-words";
import type { AskPalette, AskTextRenderer } from "./ask-text";

const ROW_SHAPE = "flex min-h-11 items-start gap-3 rounded-lg border px-3 py-3 text-sm leading-5";

const BARE_ROW_SHAPE = "flex min-h-11 items-start gap-3 rounded-lg py-3 text-sm leading-5";

const BARE_TONES = {
  main: {
    choice: `cursor-pointer ${surfaceMutedHoverBg}`,
    chosen: `cursor-pointer ${selectedCardBg}`,
  },
  page: {
    choice: `cursor-pointer ${pageRowHoverBg}`,
    chosen: `cursor-pointer ${pageMarkBg}`,
  },
} as const;

export const settledInk = { main: textMutedOnSurface, page: pageQuietText } as const;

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
  children,
  chosen,
  option,
  renderText,
  source,
}: {
  children?: ((label: ReactNode) => ReactNode) | undefined;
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
  const drawn = (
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
  );
  return (
    <span className="min-w-0">
      {children === undefined ? drawn : children(drawn)}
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
        <span className={`mt-1 block text-sm ${tones.description}`}>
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
  quiet = false,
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
  quiet?: boolean;
  renderText: AskTextRenderer;
  source?: TextSource;
}): ReactNode {
  const tones = bare ? BARE_TONES[palette] : TONES[palette];
  const markId = useId();
  return (
    <label
      className={
        quiet
          ? `${QUIET_SHAPE} cursor-pointer ${className}`
          : `${bare ? BARE_ROW_SHAPE : ROW_SHAPE} ${checked ? tones.chosen : tones.choice} ${className}`
      }
      htmlFor={markId}
    >
      <PaletteScope name={quiet || palette === "page" ? "page" : null}>
        <ChoiceMark
          {...heldChoice(held, onChange)}
          aria-keyshortcuts={hotkey}
          checked={checked}
          data-ask-option={other ? undefined : ""}
          data-ask-option-key={hotkey}
          form={form}
          id={markId}
          name={name}
          onClick={held || multiple || !checked ? undefined : onReselect}
          size={quiet ? "small" : "regular"}
          type={multiple ? "checkbox" : "radio"}
        />
      </PaletteScope>
      {quiet ? (
        <QuietOptionText chosen={checked} option={option} renderText={renderText} source={source} />
      ) : (
        <OptionText option={option} palette={palette} renderText={renderText} source={source} />
      )}
    </label>
  );
}

export function AskRecordRow({
  bare = false,
  children,
  className = "",
  option,
  palette = "main",
  quiet = false,
  renderText,
  selected,
  source,
}: {
  bare?: boolean;
  children?: ((label: ReactNode) => ReactNode) | undefined;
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
        <QuietOptionText chosen={selected} option={option} renderText={renderText} source={source}>
          {children}
        </QuietOptionText>
      </li>
    );
  }
  if (bare) {
    const quietInk = selected ? askAnswerBand[palette].quiet : settledInk[palette];
    const described = option.description !== undefined && option.description !== "";
    return (
      <li
        className="col-span-full grid grid-cols-subgrid items-start text-sm"
        data-selected={selected}
      >
        <span
          className={`col-start-1 row-start-1 min-w-0 font-medium wrap-break-word ${selected ? askAnswerBand[palette].ink : quietInk}${described ? "" : " -col-end-1"}`}
          data-ask-option-label=""
        >
          {renderText({
            markdown: option.label,
            source,
            surface: "ask-option-text",
            tree: option.label_tree,
            variant: "inline",
          })}
        </span>
        {described ? (
          <span
            className={`col-start-1 row-start-2 min-w-0 wrap-break-word ${quietInk} @min-[30rem]/ask-options:col-start-2 @min-[30rem]/ask-options:row-start-1`}
            data-ask-option-description=""
          >
            {renderText({
              markdown: option.description ?? "",
              source,
              surface: "ask-option-text",
              tree: option.description_tree,
              variant: "inline",
            })}
          </span>
        ) : null}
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
