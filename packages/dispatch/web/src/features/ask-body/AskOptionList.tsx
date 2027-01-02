import type { AskOptionWithTrees } from "@legion/contracts";
import { type ReactNode, useId } from "react";
import type { TextSource } from "../refs/text-references";
import { AskRecordRow, settledInk } from "./AskOptionRow";
import { ASK_RECORD_WORDS } from "./ask-body-words";
import { type AskPalette, type AskTextRenderer, markdownText } from "./ask-text";

export function AskOptionList({
  bare = false,
  heading,
  label = ASK_RECORD_WORDS.options,
  options,
  palette = "main",
  quiet = false,
  renderText = markdownText,
  rowClassName,
  selected,
  show,
  source,
  spaced = true,
  tableKeyPrefix,
}: {
  bare?: boolean;
  heading?: string;
  label?: string;
  options: AskOptionWithTrees[];
  palette?: AskPalette;
  quiet?: boolean;
  renderText?: AskTextRenderer;
  rowClassName?: string;
  selected: readonly string[];
  show?: "selected" | "unselected";
  source?: TextSource;
  spaced?: boolean;
  tableKeyPrefix?: string | undefined;
}): ReactNode {
  const headingId = useId();
  const shown = options
    .map((option, index) => ({ option, index, chosen: selected.includes(option.label) }))
    .filter(({ chosen }) => show === undefined || chosen === (show === "selected"));
  if (shown.length === 0) {
    return null;
  }
  const list = (
    <ul
      aria-label={heading === undefined ? label : undefined}
      aria-labelledby={heading === undefined ? undefined : headingId}
      className={
        bare
          ? "grid grid-cols-[minmax(0,1fr)] gap-x-3 gap-y-2 @min-[30rem]/ask-options:grid-cols-[fit-content(40%)_minmax(0,1fr)]"
          : quiet
            ? "mt-1"
            : "mt-2 space-y-1"
      }
    >
      {shown.map(({ option, index, chosen }) => (
        <AskRecordRow
          bare={bare}
          className={rowClassName}
          key={option.label}
          option={option}
          optionIndex={index}
          palette={palette}
          quiet={quiet}
          renderText={renderText}
          selected={chosen}
          source={source}
          tableKeyPrefix={tableKeyPrefix}
        />
      ))}
    </ul>
  );
  if (!bare) return list;
  return (
    <div className={spaced ? "@container/ask-options mt-3" : "@container/ask-options"}>
      {heading === undefined ? null : (
        <p className={`mb-1 text-xs ${settledInk[palette]}`} id={headingId}>
          {heading}
        </p>
      )}
      {list}
    </div>
  );
}
