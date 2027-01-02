import type { KeyboardEvent } from "react";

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

export interface ContentsKeyActs {
  readonly fold: (id: string, shut: boolean) => void;
  readonly go: (id: string) => void;
  readonly moveTo: (id: string | undefined) => void;
}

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
