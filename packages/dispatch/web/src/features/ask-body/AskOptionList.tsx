import type { ReactNode } from "react";

import type { AskOptionWithTrees } from "../../api/types";
import type { TextSource } from "../refs/text-references";
import { AskRecordRow } from "./AskOptionRow";
import { ASK_RECORD_WORDS } from "./ask-body-words";
import { type AskPalette, type AskTextRenderer, markdownText } from "./ask-text";

export function AskOptionList({
  bare = false,
  children,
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
  children?: ((at: number, label: ReactNode) => ReactNode) | undefined;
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
      {options.map((option, at) => (
        <AskRecordRow
          bare={bare}
          className={rowClassName}
          // biome-ignore lint/suspicious/noArrayIndexKey: a list written in is known by the place of each option, whose words change with each key
          key={children === undefined ? option.label : at}
          option={option}
          palette={palette}
          quiet={quiet}
          renderText={renderText}
          selected={selected.includes(option.label)}
          source={source}
        >
          {children === undefined ? undefined : (label) => children(at, label)}
        </AskRecordRow>
      ))}
    </ul>
  );
}
