import { type ReactNode, useMemo, useState } from "react";

import { DisclosureToggle } from "../../components/DisclosureToggle";
import { diffAddedBg, diffAddedText, diffRemovedBg, diffRemovedText } from "../../theme/classes";
import { card, textSecondaryOnSurface } from "../../theme/shell-classes";
import {
  type ChangeKind,
  type ChangePair,
  changedWords,
  pairBlocks,
  type WordPart,
} from "./change-set";
import { type DocumentBlock, splitBlocks } from "./document-blocks";

interface ChangeEntry {
  kind: ChangeKind;
  before: DocumentBlock | undefined;
  after: DocumentBlock | undefined;
  heading: string | undefined;
  words: KeyedWordPart[];
}

interface KeyedWordPart extends WordPart {
  key: string;
}

type ChangeRow =
  | { key: string; kind: "block"; change: ChangeKind; source: string; words: KeyedWordPart[] }
  | { key: string; kind: "fold"; run: number; count: number; open: boolean }
  | { key: string; kind: "heading"; source: string };

function sectionHeading(blocks: readonly DocumentBlock[], index: number): string | undefined {
  for (let i = Math.min(index, blocks.length) - 1; i >= 0; i -= 1) {
    if (blocks[i].kind === "heading") return blocks[i].source;
  }
  return undefined;
}

function entryHeading(
  pair: ChangePair,
  beforeBlocks: readonly DocumentBlock[],
  afterBlocks: readonly DocumentBlock[]
): string | undefined {
  if (pair.kind === "unchanged") return undefined;
  if (pair.after !== undefined) return sectionHeading(afterBlocks, pair.after);
  return pair.before === undefined ? undefined : sectionHeading(beforeBlocks, pair.before);
}

function blockKey(index: number): string {
  return `block:${index}`;
}

function keyedWords(before: string, after: string, key: string): KeyedWordPart[] {
  return changedWords(before, after).map((part, index) => ({
    ...part,
    key: `${key}:word:${index}`,
  }));
}

function changeEntries(
  beforeBlocks: readonly DocumentBlock[],
  afterBlocks: readonly DocumentBlock[]
): ChangeEntry[] {
  return pairBlocks(
    beforeBlocks.map((block) => block.source),
    afterBlocks.map((block) => block.source)
  ).map((pair, index) => {
    const before = pair.before === undefined ? undefined : beforeBlocks[pair.before];
    const after = pair.after === undefined ? undefined : afterBlocks[pair.after];
    return {
      kind: pair.kind,
      before,
      after,
      heading: entryHeading(pair, beforeBlocks, afterBlocks),
      words:
        pair.kind === "changed" && before !== undefined && after !== undefined
          ? keyedWords(before.source, after.source, blockKey(index))
          : [],
    };
  });
}

function foldedEntries(entries: readonly ChangeEntry[]): boolean[] {
  const folded = entries.map(() => false);
  if (entries.every((entry) => entry.kind === "unchanged")) return folded;
  let i = 0;
  while (i < entries.length) {
    if (entries[i].kind !== "unchanged") {
      i += 1;
      continue;
    }
    let end = i;
    while (end < entries.length && entries[end].kind === "unchanged") end += 1;
    const leading = i > 0 ? 1 : 0;
    const trailing = end < entries.length ? 1 : 0;
    if (end - i > 2) {
      for (let k = i + leading; k < end - trailing; k += 1) folded[k] = true;
    }
    i = end;
  }
  return folded;
}

function blockRow(entry: ChangeEntry, index: number): ChangeRow {
  const block = entry.after ?? entry.before;
  return {
    key: blockKey(index),
    kind: "block",
    change: entry.kind,
    source: block === undefined ? "" : block.source,
    words: entry.words,
  };
}

function buildRows(entries: readonly ChangeEntry[], opened: ReadonlySet<number>): ChangeRow[] {
  const folded = foldedEntries(entries);
  const rows: ChangeRow[] = [];
  let shownHeading: string | undefined;
  let run = 0;
  let i = 0;
  const show = (entry: ChangeEntry, index: number): void => {
    if (
      entry.kind !== "unchanged" &&
      entry.heading !== undefined &&
      entry.heading !== shownHeading
    ) {
      rows.push({ key: `heading:${index}`, kind: "heading", source: entry.heading });
      shownHeading = entry.heading;
    }
    rows.push(blockRow(entry, index));
    const block = entry.after ?? entry.before;
    if (block?.kind === "heading") shownHeading = block.source;
  };
  while (i < entries.length) {
    if (!folded[i]) {
      show(entries[i], i);
      i += 1;
      continue;
    }
    let end = i;
    while (end < entries.length && folded[end]) end += 1;
    const index = run;
    run += 1;
    const open = opened.has(index);
    rows.push({ key: `fold:${index}`, kind: "fold", run: index, count: end - i, open });
    if (open) {
      for (let k = i; k < end; k += 1) show(entries[k], k);
    }
    i = end;
  }
  return rows;
}

export interface ChangeViewProps {
  before: string;
  after: string;
}

const INSERTED = `no-underline ${diffAddedBg} ${diffAddedText}`;
const DELETED = `line-through ${diffRemovedBg} ${diffRemovedText}`;

export function ChangeView({ after, before }: ChangeViewProps): ReactNode {
  const [opened, setOpened] = useState<ReadonlySet<number>>(() => new Set<number>());
  const entries = useMemo(
    () => changeEntries(splitBlocks(before), splitBlocks(after)),
    [after, before]
  );
  const rows = useMemo(() => buildRows(entries, opened), [entries, opened]);
  const toggle = (run: number): void =>
    setOpened((current) => {
      const next = new Set(current);
      if (!next.delete(run)) next.add(run);
      return next;
    });
  return (
    <div
      className={`[overflow-wrap:anywhere] space-y-2 rounded-lg p-4 text-sm leading-prose ${card}`}
      data-testid="change-view"
    >
      {rows.map((row) => {
        if (row.kind === "fold") {
          return (
            <DisclosureToggle
              expanded={row.open}
              key={row.key}
              label={`${row.open ? "Hide" : "Show"} ${row.count} unchanged blocks`}
              onToggle={() => toggle(row.run)}
              textClassName={textSecondaryOnSurface}
            />
          );
        }
        if (row.kind === "heading") {
          return (
            <pre
              className={`whitespace-pre-wrap ${textSecondaryOnSurface}`}
              data-testid="change-section"
              key={row.key}
            >
              {row.source}
            </pre>
          );
        }
        if (row.change === "changed") {
          return (
            <pre className="whitespace-pre-wrap" data-change="changed" key={row.key}>
              {row.words.map((word) => {
                if (word.kind === "added") {
                  return (
                    <ins className={INSERTED} key={word.key}>
                      {word.value}
                    </ins>
                  );
                }
                if (word.kind === "removed") {
                  return (
                    <del className={DELETED} key={word.key}>
                      {word.value}
                    </del>
                  );
                }
                return <span key={word.key}>{word.value}</span>;
              })}
            </pre>
          );
        }
        if (row.change === "added") {
          return (
            <pre className="whitespace-pre-wrap" data-change="added" key={row.key}>
              <ins className={`block ${INSERTED}`}>{row.source}</ins>
            </pre>
          );
        }
        if (row.change === "removed") {
          return (
            <pre className="whitespace-pre-wrap" data-change="removed" key={row.key}>
              <del className={`block ${DELETED}`}>{row.source}</del>
            </pre>
          );
        }
        return (
          <pre className="whitespace-pre-wrap" data-change="unchanged" key={row.key}>
            {row.source}
          </pre>
        );
      })}
    </div>
  );
}
