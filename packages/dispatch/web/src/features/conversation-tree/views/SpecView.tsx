import type { ReactNode } from "react";

import { firstLineIn, type TreeRow } from "../assemble";
import { furtherSources, specGroups, stands } from "./tree-views";
import {
  Byline,
  Empty,
  INLINE_LINK,
  Item,
  OpenLink,
  PAIR_WIDE_FIRST,
  SaidWords,
  STRUCK,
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

/** The words that caused requirements, quiet: what they answer, struck through where that no longer stands, the choice, the words whole, and who and when as the link to their place. Small under the requirements in one column, body size beside them. */
function Source({ row }: { readonly row: TreeRow }): ReactNode {
  const { tree } = useView();
  const asked = askedOf(row, tree.rows);
  return (
    <Item
      data-view-source={row.id}
      row={row.kind === "answer" && asked !== undefined ? asked : row}
    >
      {asked === undefined ? null : (
        <div
          className={`mb-1 text-xs ${stands(tree, asked) ? "text-page-quiet" : STRUCK}`}
          data-view-asked={asked.id}
        >
          {firstLineIn(tree, asked.text, 200)}
        </div>
      )}
      <SaidWords quiet row={row} size="source" />
      <Byline row={row} />
    </Item>
  );
}

/** A further source of a requirement, one line under it: the chosen words, or the first words, as the link to its place. Its words whole stand where it is a parent, and in Decisions. */
function Informed({ id }: { readonly id: string }): ReactNode {
  const { tree } = useView();
  const row = tree.rows.get(id);
  if (row === undefined) return null;
  const words = row.chosen.length > 0 ? row.chosen.join(", ") : firstLineIn(tree, row.text, 120);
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

/** Requirements first, in full type; the words that caused them after the last of them: beside them at a wide view, one step in under them else. */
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
        <div className="flex min-w-0 flex-col gap-3">
          {group.requirements.map((id) => (
            <Requirement id={id} key={id} />
          ))}
        </div>
        {source === undefined ? null : (
          <div className="min-w-0 pl-6 @min-[960px]/view:pl-0">
            <Source row={source} />
          </div>
        )}
      </div>
    );
  });
}
