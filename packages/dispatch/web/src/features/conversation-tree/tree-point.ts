import { useMemo } from "react";

import { type AssembledTree, hereOf, NONE_ASKED_BACK } from "./assemble";

export type PointMark = "here" | "path";

const LOOKS = {
  here: {
    bullet: { "data-tree-here-mark": "" },
    ring: "shadow-[0_0_0_2px_var(--color-page-quiet)]",
    row: { "aria-current": "location", "data-tree-here": "" },
  },
  none: { bullet: {}, ring: "", row: {} },
  path: {
    bullet: { "data-tree-here-mark": "path" },
    ring: "shadow-[0_0_0_1px_var(--color-page-quiet)]",
    row: {},
  },
} as const;

export function pointLook(mark: PointMark | undefined): (typeof LOOKS)[keyof typeof LOOKS] {
  return LOOKS[mark ?? "none"];
}

export function pointMarks(
  tree: AssembledTree,
  drawn: { has(id: string): boolean },
  here: string | undefined
): ReadonlyMap<string, PointMark> {
  const marks = new Map<string, PointMark>();
  if (here === undefined) return marks;
  if (drawn.has(here)) return marks.set(here, "here");
  for (let up = tree.rows.get(here)?.parent; up != null; up = tree.rows.get(up)?.parent) {
    if (drawn.has(up)) marks.set(up, "path");
  }
  return marks;
}

export function useTreePoint(
  tree: AssembledTree,
  items: ReadonlyMap<string, { readonly id: string; readonly parent: string | null }>,
  live: string | null,
  reader: string,
  askedBack: ReadonlySet<string> = NONE_ASKED_BACK,
  askedBackAtOpening: ReadonlySet<string> = askedBack
): { readonly here: string | undefined; readonly marks: ReadonlyMap<string, PointMark> } {
  const line = live === null ? undefined : items.get(live);
  const passed = useMemo(
    () => new Set([...askedBack].filter((id) => askedBackAtOpening.has(id))),
    [askedBack, askedBackAtOpening]
  );
  const here = line === undefined ? hereOf(tree, reader, passed) : (line.parent ?? line.id);
  const marks = useMemo(() => pointMarks(tree, items, here), [here, items, tree]);
  return { here, marks };
}
