import { expect, test } from "bun:test";

import { evalItem, evalsView } from "../../__tests__/evals-fixture";
import { boxViewsOf, keepBoxViews } from "./boxViews";
import type { EvalsViewState } from "./useEvalsViews";

// What a section's box reads of the tab's views is kept across the renders that move none of it
// (dispatch://INFRA-2918's first paint): `useEvalsViews` hands a new array of new objects at each
// render, whose `retry` and `facets` are its own, so a box memoized on what it reads holds only
// if what it reads is the objects it read before.

/** The views of a section reading the Legion and CI kinds, each holding one eval. */
function views(): EvalsViewState[] {
  return [
    {
      ...evalsView("legion", [evalItem("legion-work-time", "legion", [])]),
      facets: { loading: false, set: false },
    },
    evalsView("ci", [evalItem("pr-ci", "ci", [])]),
  ];
}

/** `views` as a later render of the section hands them: new arrays and objects, the same evals. */
function again(held: readonly EvalsViewState[]): EvalsViewState[] {
  return held.map((view) => ({
    ...view,
    facets: view.facets === undefined ? undefined : { ...view.facets },
    retry: () => undefined,
  }));
}

test("views that stand are the boxes' views read before, whatever objects they come in", () => {
  const held = views();
  const kept = keepBoxViews([], boxViewsOf(held, []));
  expect(kept.map((box) => box.kind)).toEqual(["legion", "ci"]);
  expect(keepBoxViews(kept, boxViewsOf(again(held), []))).toBe(kept);
});

test("a view that moved is a new box view, and the views that did not are the ones read before", () => {
  const held = views();
  const kept = keepBoxViews([], boxViewsOf(held, []));
  const moved = again(held);
  moved[1] = evalsView("ci", [evalItem("pr-ci", "ci", []), evalItem("staging-e2e", "ci", [])]);
  const next = keepBoxViews(kept, boxViewsOf(moved, []));
  expect(next).not.toBe(kept);
  expect(next[0]).toBe(kept[0]);
  expect(next[1]).not.toBe(kept[1]);
  expect(next[1]?.items).toHaveLength(2);
});

test("facets that moved make a new box view", () => {
  const held = views();
  const kept = keepBoxViews([], boxViewsOf(held, []));
  for (const facets of [
    { loading: true, set: false },
    { loading: false, set: true },
  ]) {
    const moved = again(held);
    moved[0] = { ...(moved[0] as EvalsViewState), facets };
    const next = keepBoxViews(kept, boxViewsOf(moved, []));
    expect(next[0]).not.toBe(kept[0]);
    expect(next[0]?.facets).toEqual(facets);
    expect(next[1]).toBe(kept[1]);
  }
});

test("the evals of several pages, a new array of the same evals at each render, are the ones read before", () => {
  const held = views();
  const kept = keepBoxViews([], boxViewsOf(held, []));
  const paged = again(held).map((view) => ({ ...view, items: [...view.items] }));
  expect(keepBoxViews(kept, boxViewsOf(paged, []))).toBe(kept);
});
