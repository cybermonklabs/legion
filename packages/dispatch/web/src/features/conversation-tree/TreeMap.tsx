import { memo, type ReactNode } from "react";

import type { MapEntry, RowKind } from "./assemble";
import { rowDomId } from "./TreeRow";
import { stateWord, TREE_WORDS } from "./tree-words";

function dotColour(kind: RowKind, person: boolean): string {
  switch (kind) {
    case "question":
      return "bg-page-question";
    case "requirement":
      return "bg-page-statement";
    case "check":
      return "bg-page-check";
    case "constraint":
      return "bg-page-step";
    default:
      return person ? "bg-page-person" : "bg-page-bullet";
  }
}

function stepsOf(entry: MapEntry): number {
  return Math.min(entry.depth, 4);
}

function TreeMapView({
  entries,
  current,
  onPick,
}: {
  readonly entries: readonly MapEntry[];
  readonly current: string | undefined;
  readonly onPick: (id: string) => void;
}): ReactNode {
  return (
    <nav aria-label={TREE_WORDS.contents}>
      <ul className="flex flex-col">
        {entries.map((entry) => (
          <li key={entry.id}>
            <a
              aria-current={entry.id === current ? "true" : undefined}
              className={`relative flex h-8 min-w-0 items-center gap-2 rounded-md px-2 text-sm hover:bg-page-mark ${entry.sub ? "text-page-muted" : "text-page-ink"} ${entry.id === current ? "bg-page-mark" : ""}`}
              data-tree-map={entry.id}
              href={`#${rowDomId(entry.id)}`}
              onClick={(event) => {
                event.preventDefault();
                onPick(entry.id);
              }}
              style={{ paddingLeft: 8 + 16 * stepsOf(entry) }}
            >
              {Array.from({ length: stepsOf(entry) }, (_, level) => (
                <span
                  aria-hidden
                  className="absolute inset-y-0 w-px bg-page-guide"
                  data-tree-map-guide=""
                  // biome-ignore lint/suspicious/noArrayIndexKey: a guide line is its level: the same level is always the same line
                  key={level}
                  style={{ left: 10 + 16 * level }}
                />
              ))}
              <span
                aria-hidden
                className={`size-1.5 shrink-0 rounded-full ${dotColour(entry.kind, entry.person)}`}
              />
              <span className="min-w-0 flex-1 truncate" data-tree-map-words="">
                {entry.words === "" ? stateWord(entry.kind, entry.state) : entry.words}
              </span>
              {entry.requirements === 0 ? null : (
                <span
                  aria-label={TREE_WORDS.requirements(entry.requirements)}
                  className="flex shrink-0 items-center gap-1 text-xs font-semibold text-page-statement"
                  role="img"
                >
                  <span aria-hidden className="size-1.5 rounded-xs bg-page-statement" />
                  {entry.requirements}
                </span>
              )}
              {entry.waiting ? (
                <span
                  className="size-2 shrink-0 rounded-full bg-page-waiting"
                  role="img"
                  aria-label={TREE_WORDS.waits}
                />
              ) : null}
            </a>
          </li>
        ))}
      </ul>
    </nav>
  );
}

export const TreeMap = memo(TreeMapView);
