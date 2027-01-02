import type { CSSProperties, ReactNode } from "react";

import { occurrenceKeys } from "../../../lib/occurrence-keys";
import { chosenWords, firstLineIn, type TreeRow } from "../assemble";
import { TREE_WORDS } from "../tree-words";
import { furtherSources, specGroups, stands } from "./tree-views";
import {
  COLUMNS_WIDE_FIRST,
  Empty,
  INLINE_LINK,
  Item,
  OpenLink,
  SaidWords,
  STRUCK,
  useView,
  WaitLine,
  Words,
} from "./view-parts";
import { VIEW_WORDS } from "./view-words";

function askedOf(row: TreeRow, rows: ReadonlyMap<string, TreeRow>): TreeRow | undefined {
  if (row.parent === null || (row.kind !== "answer" && row.kind !== "post")) return undefined;
  return rows.get(row.parent);
}

function Source({ row }: { readonly row: TreeRow }): ReactNode {
  const { tree } = useView();
  const asked = askedOf(row, tree.rows);
  const said = <SaidWords quiet row={row} size="source" />;
  if (asked === undefined) {
    return (
      <Item data-view-source={row.id} row={row}>
        {said}
      </Item>
    );
  }
  return (
    <Item data-view-source={row.id} row={asked}>
      <div
        className={`mb-1 text-xs ${stands(tree, asked) ? "text-page-quiet" : STRUCK}`}
        data-view-asked={asked.id}
      >
        {firstLineIn(tree, asked, 200)}
      </div>
      <Item row={row}>{said}</Item>
    </Item>
  );
}

function Informed({ id }: { readonly id: string }): ReactNode {
  const { tree } = useView();
  const row = tree.rows.get(id);
  if (row === undefined) return null;
  const words = chosenWords(row) || firstLineIn(tree, row, 120);
  return (
    <div className="truncate text-xs text-page-quiet" data-view-informed={id}>
      <OpenLink className={INLINE_LINK} id={id} label={VIEW_WORDS.open(words)}>
        {words}
      </OpenLink>
    </div>
  );
}

function Requirement({ id }: { readonly id: string }): ReactNode {
  const { tree } = useView();
  const row = tree.rows.get(id);
  if (row === undefined) return null;
  const further = furtherSources(tree, row);
  return (
    <Item data-view-requirement={id} row={row}>
      {row.kind === "criterion" ? (
        <span className="text-xs text-page-quiet" data-view-criterion={id}>
          {TREE_WORDS.kinds.criterion}
        </span>
      ) : null}
      <Words row={row} tone="text-page-ink" />
      <WaitLine row={row} />
      {further.length === 0 ? null : (
        <div className="mt-1 flex flex-col gap-1">
          {further.map((source) => (
            <Informed id={source} key={source} />
          ))}
        </div>
      )}
    </Item>
  );
}

const BESIDE =
  "flex min-w-0 flex-col gap-3 pb-4 pl-6 @min-[960px]/view:col-start-2 @min-[960px]/view:row-start-[span_var(--source-lines)] @min-[960px]/view:pt-4 @min-[960px]/view:pl-0";

export function SpecView(): ReactNode {
  const { tree } = useView();
  const groups = specGroups(tree);
  if (groups.length === 0) return <Empty words={VIEW_WORDS.noRequirements} />;
  const sourceKeys = occurrenceKeys(groups, (group) => group.beside.join(" "));
  const parts: ReactNode[] = [];
  let rule = 1;
  for (const [index, { beside, requirements }] of groups.entries()) {
    const sources = beside.flatMap((id) => tree.rows.get(id) ?? []);
    const foot = rule + requirements.length + 1;
    if (index > 0) {
      parts.push(
        <div
          className="col-span-full border-t border-page-line"
          key={`above ${sourceKeys[index]}`}
          style={{ gridRow: rule }}
        />
      );
    }
    for (const [at, id] of requirements.entries()) {
      const above = at === 0 ? "pt-4" : "pt-3";
      const below = sources.length === 0 ? "pb-4" : "pb-2 @min-[960px]/view:pb-4";
      parts.push(
        <div
          className={`col-start-1 min-w-0 ${above} ${at === requirements.length - 1 ? below : ""}`}
          key={id}
          style={{ gridRow: rule + 1 + at }}
        >
          <Requirement id={id} />
        </div>
      );
    }
    if (sources.length > 0) {
      parts.push(
        <div
          className={BESIDE}
          key={sourceKeys[index]}
          style={
            {
              "--source-lines": requirements.length + 1,
              gridRowEnd: foot + 1,
            } as CSSProperties
          }
        >
          {sources.map((source) => (
            <Source key={source.id} row={source} />
          ))}
        </div>
      );
    }
    rule = foot + 1;
  }
  return <div className={`grid grid-cols-[minmax(0,1fr)] ${COLUMNS_WIDE_FIRST}`}>{parts}</div>;
}
