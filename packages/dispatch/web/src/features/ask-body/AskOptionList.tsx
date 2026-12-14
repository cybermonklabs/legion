import type { ReactNode } from "react";

import type { AskAnswerWithTrees, AskOptionWithTrees } from "../../api/types";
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

/** The rows of options as they stand, each selected where `selected` names its label. */
export function recordOptionRows(
  options: readonly AskOptionWithTrees[],
  selected: readonly string[] = []
): AskOptionListRow[] {
  return options.map((option) => ({
    key: option.label,
    option,
    selected: selected.includes(option.label),
  }));
}

/** The rows of an answered ask. Each chosen label stands at the first current option that carries
 *  it and keeps that option's description, but draws the label the answer stored; a chosen label
 *  no option carries any longer follows the options. */
export function answeredOptionRows(
  options: readonly AskOptionWithTrees[],
  answer: AskAnswerWithTrees | null | undefined
): AskOptionListRow[] {
  const chosen = answer?.selected ?? [];
  const trees = answer?.selected_trees;
  const placed = new Set<number>();
  const rows = options.map((option, index): AskOptionListRow => {
    const slot = chosen.findIndex((label, at) => !placed.has(at) && label === option.label);
    if (slot < 0) {
      return { key: `option:${index}`, option, selected: false };
    }
    placed.add(slot);
    return {
      key: `answer:${slot}`,
      option: { ...option, label_tree: trees?.[slot] },
      selected: true,
    };
  });
  return [
    ...rows,
    ...chosen.flatMap((label, slot) =>
      placed.has(slot)
        ? []
        : [{ key: `answer:${slot}`, option: { label, label_tree: trees?.[slot] }, selected: true }]
    ),
  ];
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
