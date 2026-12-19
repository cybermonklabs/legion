import type { KeyboardEvent } from "react";

/** The Contents list (`ContentsList`) as its keys read it: its drawn rows in order, each an entry
 *  at its depth, their entries' ids, and the entries the reader folded. */
export interface ContentsKeyList {
  readonly folded: ReadonlySet<string>;
  readonly ids: readonly string[];
  readonly rows: readonly {
    readonly depth: number;
    readonly entry: {
      readonly children: readonly unknown[];
      readonly node: { readonly id: string };
    };
  }[];
}

/** What the list's keys do to it: fold or open an entry, go to one in the outline, or move the
 *  focus and the list's tab stop to one, where there is one to move to. */
export interface ContentsKeyActs {
  readonly fold: (id: string, shut: boolean) => void;
  readonly go: (id: string) => void;
  readonly moveTo: (id: string | undefined) => void;
}

/**
 * A key pressed on the row drawn at `at` (R9, the tree pattern): Down and Up move to the next and
 * the previous row, Home and End to the first and the last; Left folds an open entry, else moves
 * to the entry it is under; Right opens a folded entry, else moves to the first entry under it;
 * Enter goes to the entry in the outline. A key the list takes is its own: its default is
 * prevented and it goes no further, before it acts and even where it has nowhere to go. Any
 * other key is left as it is, to reach the list's parent.
 */
export function pressContentsKey(
  event: KeyboardEvent<HTMLElement>,
  at: number,
  { folded, ids, rows }: ContentsKeyList,
  { fold, go, moveTo }: ContentsKeyActs
): void {
  const row = rows[at];
  if (row === undefined) return;
  const id = row.entry.node.id;
  const holds = row.entry.children.length > 0;
  let run: () => void;
  switch (event.key) {
    case "ArrowDown":
      run = () => moveTo(ids[at + 1]);
      break;
    case "ArrowLeft":
      run = () => {
        if (holds && !folded.has(id)) fold(id, true);
        else
          moveTo(
            rows
              .slice(0, at)
              .filter((above) => above.depth < row.depth)
              .at(-1)?.entry.node.id
          );
      };
      break;
    case "ArrowRight":
      run = () => {
        if (holds && folded.has(id)) fold(id, false);
        else if (holds) moveTo(ids[at + 1]);
      };
      break;
    case "ArrowUp":
      run = () => moveTo(ids[at - 1]);
      break;
    case "End":
      run = () => moveTo(ids.at(-1));
      break;
    case "Enter":
      run = () => go(id);
      break;
    case "Home":
      run = () => moveTo(ids[0]);
      break;
    default:
      return;
  }
  event.preventDefault();
  event.stopPropagation();
  run();
}
