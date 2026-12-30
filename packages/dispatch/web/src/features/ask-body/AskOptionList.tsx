import type { ReactNode } from "react";

import type { AskOptionWithTrees } from "../../api/types";
import type { TextSource } from "../refs/text-references";
import { AskRecordRow } from "./AskOptionRow";
import { ASK_RECORD_WORDS } from "./ask-body-words";
import { type AskPalette, type AskTextRenderer, markdownText } from "./ask-text";

export function AskOptionList({
  bare = false,
  options,
  palette = "main",
  renderText = markdownText,
  rowClassName,
  selected,
  source,
}: {
  bare?: boolean;
  options: AskOptionWithTrees[];
  palette?: AskPalette;
  renderText?: AskTextRenderer;
  rowClassName?: string;
  selected: readonly string[];
  source?: TextSource;
}): ReactNode {
  if (options.length === 0) {
    return null;
  }
  return (
    <ul aria-label={ASK_RECORD_WORDS.options} className="mt-2 space-y-1">
      {options.map((option) => (
        <AskRecordRow
          bare={bare}
          className={rowClassName}
          key={option.label}
          option={option}
          palette={palette}
          renderText={renderText}
          selected={selected.includes(option.label)}
          source={source}
        />
      ))}
    </ul>
  );
}
