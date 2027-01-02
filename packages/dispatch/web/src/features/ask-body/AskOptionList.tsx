import type { AskOptionWithTrees } from "@legion/contracts";
import type { ReactNode } from "react";
import type { TextSource } from "../refs/text-references";
import { AskRecordRow } from "./AskOptionRow";
import { ASK_RECORD_WORDS } from "./ask-body-words";
import { type AskPalette, type AskTextRenderer, markdownText } from "./ask-text";

export function AskOptionList({
  bare = false,
  options,
  palette = "main",
  quiet = false,
  renderText = markdownText,
  rowClassName,
  selected,
  source,
  spaced = true,
}: {
  bare?: boolean;
  options: AskOptionWithTrees[];
  palette?: AskPalette;
  quiet?: boolean;
  renderText?: AskTextRenderer;
  rowClassName?: string;
  selected: readonly string[];
  source?: TextSource;
  spaced?: boolean;
}): ReactNode {
  if (options.length === 0) {
    return null;
  }
  return (
    <ul
      aria-label={ASK_RECORD_WORDS.options}
      className={quiet ? "mt-1" : spaced ? "mt-2 space-y-1" : "space-y-1"}
    >
      {options.map((option) => (
        <AskRecordRow
          bare={bare}
          className={rowClassName}
          key={option.label}
          option={option}
          palette={palette}
          quiet={quiet}
          renderText={renderText}
          selected={selected.includes(option.label)}
          source={source}
        />
      ))}
    </ul>
  );
}
