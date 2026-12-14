import type { ReactNode } from "react";

import type { AskOptionWithTrees } from "../../api/types";
import type { TextSource } from "../refs/text-references";
import { AskRecordRow } from "./AskOptionRow";
import { ASK_RECORD_WORDS } from "./ask-body-words";
import { type AskPalette, type AskTextRenderer, markdownText } from "./ask-text";

/** One drawn option: its row key, the option it draws and whether the answer chose it. */
export interface AskOptionListRow {
  key: string;
  option: AskOptionWithTrees;
  selected: boolean;
}

/** The rows of options as they stand, each selected where `selected` names its label. Two options
 *  can share a label, so a row is keyed by its place. */
export function recordOptionRows(
  options: readonly AskOptionWithTrees[],
  selected: readonly string[] = []
): AskOptionListRow[] {
  return options.map((option, index) => ({
    key: `option:${index}`,
    option,
    selected: selected.includes(option.label),
  }));
}

export function AskOptionList({
  palette = "main",
  renderText = markdownText,
  rowClassName,
  rows,
  source,
}: {
  /** The palette each row draws in (`AskRecordRow`): `main`'s, unless the ask body's host hands
   *  the page's. */
  palette?: AskPalette;
  /** The renderer of each option's label and description (`AskTextRenderer`): `MarkdownBody`,
   *  as every surface of today's pages draws them, unless the ask body it stands in hands
   *  another. */
  renderText?: AskTextRenderer;
  /** Extra classes for each unchosen row, e.g. a surface fill on a tinted host. */
  rowClassName?: string;
  rows: readonly AskOptionListRow[];
  /** The ask these options belong to (`TextSource`); none where they are a document block's
   *  own attributes, which no ask row stands behind. */
  source?: TextSource;
}): ReactNode {
  if (rows.length === 0) {
    return null;
  }
  return (
    <ul aria-label={ASK_RECORD_WORDS.options} className="mt-2 space-y-1">
      {rows.map((row) => (
        <AskRecordRow
          className={rowClassName}
          key={row.key}
          option={row.option}
          palette={palette}
          renderText={renderText}
          selected={row.selected}
          source={source}
        />
      ))}
    </ul>
  );
}
