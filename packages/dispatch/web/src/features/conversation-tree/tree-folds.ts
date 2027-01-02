import { useCallback, useMemo, useRef, useState } from "react";

import { keepFolds, keptFolds, trimKeptFolds, useTrimKeptFolds } from "../writes/kept-folds";
import { type AssembledTree, hereOf, type TreeRow, waitsOnReader } from "./assemble";
import type { BulletItem } from "./TreeBulletMenu";
import { TREE_WORDS } from "./tree-words";
import { keptLinesEntry } from "./unsaved-line";
import type { ConversationTreeRead } from "./useConversationTree";

export interface TreeFolds {
  readonly folded: ReadonlySet<string>;
  readonly toggle: (id: string, open?: boolean) => void;
  readonly foldUnder: (id: string) => void;
  readonly unfoldUnder: (id: string) => void;
  readonly unfoldAll: () => void;
  readonly show: (ids: readonly string[]) => void;
}

interface Held {
  readonly place: string;
  readonly folded: ReadonlySet<string>;
  readonly opened: boolean;
}

export function keptFoldsEntry(login: string, issueKey: string): string {
  return `${keptLinesEntry(login, issueKey)}:folds`;
}

export function pathTo(tree: AssembledTree, id: string): string[] {
  const path: string[] = [];
  for (let up = tree.rows.get(id)?.parent; up != null; up = tree.rows.get(up)?.parent) {
    path.push(up);
  }
  return path;
}

export function shownAt(tree: AssembledTree, folded: ReadonlySet<string>, id: string): string {
  let shown = id;
  for (const up of pathTo(tree, id)) if (folded.has(up)) shown = up;
  return shown;
}

function rowsUnder(tree: AssembledTree, id: string): string[] {
  const under: string[] = [];
  const left = [...(tree.rows.get(id)?.children ?? [])];
  for (let next = left.pop(); next !== undefined; next = left.pop()) {
    under.push(next);
    left.push(...(tree.rows.get(next)?.children ?? []));
  }
  return under;
}

function foldsUnder(tree: AssembledTree, id: string): string[] {
  return (tree.rows.get(id)?.children ?? []).filter(
    (child) => (tree.rows.get(child)?.children.length ?? 0) > 0
  );
}

export function opensFirst(
  tree: AssembledTree,
  {
    maySettle,
    reader,
    target,
    writing,
  }: {
    readonly maySettle: boolean;
    readonly reader: string;
    readonly target: string | null;
    readonly writing: readonly (string | null)[];
  }
): string[] {
  const here = hereOf(tree, reader, maySettle);
  const row = here === undefined ? undefined : tree.rows.get(here);
  const waiting = row !== undefined && waitsOnReader(row, maySettle, reader) ? [row.id] : [];
  const shown = [...(target === null ? [] : [target]), ...waiting];
  const under = writing.filter((id): id is string => id !== null && tree.rows.has(id));
  return [
    ...shown.flatMap((id) => pathTo(tree, id)),
    ...under.flatMap((id) => [id, ...pathTo(tree, id)]),
  ];
}

export function foldItems(
  row: TreeRow,
  tree: AssembledTree,
  folded: ReadonlySet<string>
): BulletItem[] {
  if (row.children.length === 0) return [];
  const isFolded = folded.has(row.id);
  const items: BulletItem[] = [
    {
      act: "fold",
      keys: isFolded ? "→" : "←",
      words: isFolded ? TREE_WORDS.menu.unfold : TREE_WORDS.menu.fold,
    },
  ];
  if (foldsUnder(tree, row.id).some((child) => !folded.has(child))) {
    items.push({ act: "foldUnder", keys: "Shift+←", words: TREE_WORDS.menu.foldUnder });
  }
  if (rowsUnder(tree, row.id).some((id) => folded.has(id))) {
    items.push({ act: "unfoldUnder", keys: "Shift+→", words: TREE_WORDS.menu.unfoldUnder });
  }
  return items;
}

function withRows(
  folded: ReadonlySet<string>,
  fold: readonly string[],
  open: readonly string[]
): ReadonlySet<string> {
  const changes = fold.some((id) => !folded.has(id)) || open.some((id) => folded.has(id));
  if (!changes) return folded;
  const after = new Set(folded);
  for (const id of fold) after.add(id);
  for (const id of open) after.delete(id);
  return after;
}

export function useTreeFolds({
  issueKey,
  opens,
  read,
  reader,
  shown,
  tree,
}: {
  readonly issueKey: string;
  readonly opens: () => readonly string[];
  readonly read: Pick<ConversationTreeRead, "first" | "loading" | "readAt" | "retrying">;
  readonly reader: string;
  readonly shown: boolean;
  readonly tree: AssembledTree;
}): TreeFolds {
  const place = keptFoldsEntry(reader, issueKey);
  const [held, setHeld] = useState<Held>(() => ({
    folded: keptFolds(place),
    opened: false,
    place,
  }));
  let now = held.place === place ? held : { folded: keptFolds(place), opened: false, place };
  if (!read.loading && read.first !== undefined && !now.opened) {
    now = { ...now, folded: withRows(now.folded, [], opens()), opened: true };
  }
  if (now !== held) setHeld(now);
  const { folded } = now;

  useTrimKeptFolds(place, (id) => tree.rows.has(id), {
    readAt: read.readAt,
    reading: read.retrying,
    shown,
  });

  const latest = useRef({ folded, tree });
  latest.current = { folded, tree };

  const showFolds = useCallback((fold: readonly string[], open: readonly string[]) => {
    setHeld((before) => {
      const after = withRows(before.folded, fold, open);
      return after === before.folded ? before : { ...before, folded: after };
    });
  }, []);

  const change = useCallback(
    (fold: readonly string[], open: readonly string[]) => {
      if (fold.length === 0 && open.length === 0) return;
      keepFolds(place, fold, open);
      showFolds(fold, open);
    },
    [place, showFolds]
  );

  const toggle = useCallback(
    (id: string, open?: boolean) => {
      const isFolded = latest.current.folded.has(id);
      const fold = open === undefined ? !isFolded : !open;
      if (fold !== isFolded) change(fold ? [id] : [], fold ? [] : [id]);
    },
    [change]
  );

  const foldUnder = useCallback(
    (id: string) => change(foldsUnder(latest.current.tree, id), []),
    [change]
  );

  const unfoldUnder = useCallback(
    (id: string) => change([], [id, ...rowsUnder(latest.current.tree, id)]),
    [change]
  );

  const unfoldAll = useCallback(() => {
    trimKeptFolds(place, () => false);
    showFolds([], [...latest.current.folded]);
  }, [place, showFolds]);

  const show = useCallback((ids: readonly string[]) => showFolds([], ids), [showFolds]);

  return useMemo(
    () => ({ foldUnder, folded, show, toggle, unfoldAll, unfoldUnder }),
    [foldUnder, folded, show, toggle, unfoldAll, unfoldUnder]
  );
}
