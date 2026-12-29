import type { ReactNode } from "react";

import { firstLine, type TreeRow } from "../assemble";
import { furtherSources, specGroups } from "./tree-views";
import {
  Byline,
  Empty,
  Item,
  PAIR_SECOND,
  PAIR_WIDE_FIRST,
  SaidWords,
  useView,
  WaitLine,
  Words,
} from "./view-parts";
import { VIEW_WORDS } from "./view-words";

/** What the source words answer: an answer's question, or the comment a reply stands under. */
function askedOf(row: TreeRow, rows: ReadonlyMap<string, TreeRow>): TreeRow | undefined {
  if (row.parent === null || (row.kind !== "answer" && row.kind !== "post")) return undefined;
  return rows.get(row.parent);
}

function AskedLine({ asked }: { readonly asked: TreeRow | undefined }): ReactNode {
  if (asked === undefined) return null;
  return <div className="mb-1 text-xs text-page-quiet">{firstLine(asked.text, 200)}</div>;
}

/** The words that caused requirements, quiet beside them: what they answer, the choice, the words whole, and who and when as the link to their place. */
function Source({ row }: { readonly row: TreeRow }): ReactNode {
  const { tree } = useView();
  const asked = askedOf(row, tree.rows);
  return (
    <Item
      data-view-source={row.id}
      row={row.kind === "answer" && asked !== undefined ? asked : row}
    >
      <AskedLine asked={asked} />
      <SaidWords quiet row={row} />
      <Byline row={row} />
    </Item>
  );
}

/** A further answer that informed a requirement, small under it: what it answers, the choice, the words whole and the link to its place. */
function Informed({ id }: { readonly id: string }): ReactNode {
  const { tree } = useView();
  const row = tree.rows.get(id);
  if (row === undefined) return null;
  return (
    <div className="min-w-0" data-view-informed={id}>
      <AskedLine asked={askedOf(row, tree.rows)} />
      <SaidWords quiet row={row} size="small" />
      <Byline row={row} />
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
      <Words row={row} tone="text-page-ink" />
      <WaitLine row={row} />
      {further.length === 0 ? null : (
        <div className="mt-2 flex flex-col gap-2">
          {further.map((source) => (
            <Informed id={source} key={source} />
          ))}
        </div>
      )}
    </Item>
  );
}

export function SpecView(): ReactNode {
  const { tree } = useView();
  const groups = specGroups(tree);
  if (groups.length === 0) return <Empty words={VIEW_WORDS.noRequirements} />;
  return groups.map((group) => {
    const source = group.source === null ? undefined : tree.rows.get(group.source);
    return (
      <div
        className={PAIR_WIDE_FIRST}
        data-view-group={group.source ?? ""}
        key={group.requirements[0]}
      >
        <div className="min-w-0 @min-[960px]/view:col-start-2 @min-[960px]/view:row-start-1">
          {source === undefined ? null : <Source row={source} />}
        </div>
        <div
          className={`${PAIR_SECOND} @min-[960px]/view:col-start-1 @min-[960px]/view:row-start-1`}
        >
          {group.requirements.map((id) => (
            <Requirement id={id} key={id} />
          ))}
        </div>
      </div>
    );
  });
}
