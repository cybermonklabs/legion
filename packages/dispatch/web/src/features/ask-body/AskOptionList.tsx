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
  const list = (
    <ul
      aria-label={ASK_RECORD_WORDS.options}
      className={
        bare
          ? "grid grid-cols-[1rem_minmax(0,1fr)] gap-x-3 gap-y-2 @min-[30rem]/ask-options:grid-cols-[1rem_fit-content(40%)_minmax(0,1fr)]"
          : quiet
            ? "mt-1"
            : spaced
              ? "mt-2 space-y-1"
              : "space-y-1"
      }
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
  if (!bare) return list;
  return (
    <div className={spaced ? "@container/ask-options mt-3" : "@container/ask-options"}>{list}</div>
  );
}
