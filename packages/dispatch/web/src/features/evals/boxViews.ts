// What a section's box and the target cards read of the tab's views (dispatch://INFRA-2918): one
// source of evals for each kind, so a box is sized from the same evals whichever view has answered
// first, and no box changes its size when the large evals view lands after the tab's first screen
// has painted. For a kind that has a layout view (`LAYOUT_KINDS`, `layoutViews.ts`) the source is,
// in this order:
//   1. the evals view, once it has painted or failed, each eval adapted to the layout's shape
//      (`layoutItemOf`);
//   2. else the layout view, once it has answered;
//   3. else the evals view's kept answer, as the boxes were sized before the layout view.
// So a layout view that is refused or never answers leaves every box sized as it was. Pure.
import type { EvalKind } from "../../api/queries";
import type { EvalLayoutItem, EvalListItem } from "../../api/types";
import type { EvalRanges, EvalSeriesValues } from "./chart-model";
import { layoutItemOf } from "./layout";
import type { EvalsViewFacets, EvalsViewState, EvalsViewStatus } from "./useEvalsViews";
import type { LayoutViewState } from "./useLayoutViews";

/** What a section's box reads of one kind's evals: the layout's shape of each eval, whichever view
 *  it came from (`source`), and where that view stands. A kind's box is as sized from the evals
 *  view's evals as from the layout's, which `sectionBoxes.test.tsx` holds. */
export interface BoxView {
  readonly kind: EvalKind;
  /** `painted` once the source answered, `failed` while the evals view is refused, else
   *  `subscribed`: the box waits, with the evals view's kept answer where it holds one. */
  readonly status: EvalsViewStatus;
  /** The window and the compare range of the answer the evals came in: the source's. */
  readonly answer: EvalRanges | undefined;
  readonly items: readonly EvalLayoutItem[];
  /** The evals view's: the layout is never narrowed, so only the kinds that have one are. */
  readonly facets?: EvalsViewFacets;
  /** The view the evals came from. */
  readonly source: "evals" | "layout";
}

/** The layout items of a view that holds none yet: one array, so its readers' comparisons hold. */
const NO_ITEMS: readonly EvalLayoutItem[] = [];

/** The layout items of each array of an evals view's items, the ranges they were read over kept
 *  with them: the same array for the same items, which an evals view hands on across a render
 *  that no delta moved (`useEvalsViews`), so a box reads it again only for another one. */
const adapted = new WeakMap<
  readonly EvalListItem[],
  { readonly ranges: EvalRanges; readonly items: readonly EvalLayoutItem[] }
>();

/** `items`, the evals of a view that answered `ranges`, as the layout states them. */
function layoutItemsOf(
  items: readonly EvalListItem[],
  ranges: EvalRanges | undefined
): readonly EvalLayoutItem[] {
  if (ranges === undefined || items.length === 0) return NO_ITEMS;
  const kept = adapted.get(items);
  if (
    kept !== undefined &&
    kept.ranges.window === ranges.window &&
    kept.ranges.compare === ranges.compare
  ) {
    return kept.items;
  }
  const layout = items.map((item) => layoutItemOf(item, ranges));
  adapted.set(items, { items: layout, ranges });
  return layout;
}

/** The box's view of `view`, the evals view of one kind, with `layout`, the layout view of the
 *  same kind where the kind has one and the tab has opened it (see the module's order). */
function boxViewOf(view: EvalsViewState, layout: LayoutViewState | undefined): BoxView {
  if (view.status === "subscribed" && layout?.answer !== undefined) {
    return {
      answer: layout.answer,
      facets: view.facets,
      items: layout.items,
      kind: view.kind,
      source: "layout",
      status: "painted",
    };
  }
  return {
    answer: view.answer,
    facets: view.facets,
    items: layoutItemsOf(view.items, view.answer),
    kind: view.kind,
    source: "evals",
    status: view.status,
  };
}

/** The boxes' views of `views`, each with the layout view of its kind among `layouts`. */
export function boxViewsOf(
  views: readonly EvalsViewState[],
  layouts: readonly LayoutViewState[]
): BoxView[] {
  return views.map((view) =>
    boxViewOf(
      view,
      layouts.find((layout) => layout.kind === view.kind)
    )
  );
}

/** Whether the evals of two reads are the same ones, in the same order. An evals view of several
 *  pages hands a new array of the same evals at each render. */
function sameItems(kept: readonly EvalLayoutItem[], next: readonly EvalLayoutItem[]): boolean {
  return (
    kept === next || (kept.length === next.length && kept.every((item, at) => item === next[at]))
  );
}

/** Whether two reads of a view stand alike: its kind, state, source, answer and evals the same
 *  objects, its facets the same words. */
function sameBoxView(kept: BoxView, next: BoxView): boolean {
  return (
    kept.kind === next.kind &&
    kept.status === next.status &&
    kept.source === next.source &&
    kept.answer === next.answer &&
    kept.facets?.set === next.facets?.set &&
    kept.facets?.loading === next.facets?.loading &&
    sameItems(kept.items, next.items)
  );
}

/**
 * The boxes' views of a render (`next`, `boxViewsOf`), each the object `kept`, those of the render
 * before, holds where it stands alike, and `kept` itself where every one does. A section renders
 * again at each render of the tab and at each frame of a view that moves something else, and
 * `useEvalsViews` hands it new arrays of new objects each time, so a box memoized on what it reads
 * (`SectionBox`) runs its part functions again only if what it reads is the objects it read
 * before: a render that moved none of it sizes nothing.
 */
export function keepBoxViews(kept: readonly BoxView[], next: BoxView[]): readonly BoxView[] {
  let stands = kept.length === next.length;
  const views = next.map((view, at) => {
    const before = kept[at];
    if (before !== undefined && sameBoxView(before, view)) return before;
    stands = false;
    return view;
  });
  return stands ? kept : views;
}

/** One eval as a target card reads it: its slug, its verdict and its series. */
interface CardItem {
  readonly definition: { readonly slug: string };
  readonly verdict: EvalListItem["verdict"];
  readonly series: readonly EvalSeriesValues[] | null;
}

/** What a target card reads of the view of its kind: the evals view's own state, or, while the
 *  Legion evals view is held, the layout's (`cardViewsOf`). */
export interface CardView {
  readonly kind: EvalKind;
  readonly status: EvalsViewStatus;
  readonly answer: EvalRanges | undefined;
  readonly items: readonly CardItem[];
  readonly facets?: EvalsViewFacets;
}

/** The card items of each array of layout items: the same array for the same items, which the
 *  layout view hands on across a render that no delta moved, so a card reads it again only for
 *  another one. */
const cardItems = new WeakMap<readonly EvalLayoutItem[], readonly CardItem[]>();

/** `items`, the evals of the layout view, as cards read them: each with its `card`, the primary
 *  series the layout carries whole, as its one series. */
function cardItemsOf(items: readonly EvalLayoutItem[]): readonly CardItem[] {
  let kept = cardItems.get(items);
  if (kept === undefined) {
    kept = items.map(({ card, definition, verdict }) => ({
      definition,
      series: card === null ? [] : [card],
      verdict,
    }));
    cardItems.set(items, kept);
  }
  return kept;
}

/** The target cards' views of `views`, the evals views: each as it stands, but for a kind whose
 *  box is read from the layout view (`boxes`, `boxViewsOf`), which the cards draw from too, so a
 *  card draws as soon as its box is sized, from the one series it draws. The evals view's own
 *  items take over once it has painted: a card drawn from the layout's is the card drawn from
 *  them (`TargetCards.test.tsx`). */
export function cardViewsOf(
  views: readonly EvalsViewState[],
  boxes: readonly BoxView[]
): CardView[] {
  return views.map((view) => {
    const box = boxes.find((candidate) => candidate.kind === view.kind);
    if (box === undefined || box.source !== "layout") return view;
    return {
      answer: box.answer,
      facets: box.facets,
      items: cardItemsOf(box.items),
      kind: box.kind,
      status: box.status,
    };
  });
}
