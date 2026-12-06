import { expect, test } from "bun:test";

import { evalsLayoutLiveView, evalsLiveView } from "../../api/live-views";
import type { EvalKind, EvalsViewParams } from "../../api/queries";
import { LAYOUT_KINDS, LEGION_CARD_SLUGS } from "./layoutViews";
import { TARGET_CARDS } from "./TargetCards";

// The layout views the Evals tab opens with its first views (dispatch://INFRA-2918): the kinds they
// cover, and the slugs the Legion one carries whole. `layoutViews.ts` holds both apart from the
// cards' code, which the page's head cannot import, so these rows hold it to what the cards draw.

function params(kind: EvalKind, offset = 0): EvalsViewParams {
  return {
    compare: { from: "2026-09-03T00:00:00Z", to: "2026-10-01T00:00:00Z" },
    kind,
    offset,
    project: "ACME",
    repos: ["acme/widgets", "acme/gadgets"],
    window: { preset: 84 },
  };
}

test("the Legion layout view carries the slugs of the Legion target cards, in their order", () => {
  expect([...LEGION_CARD_SLUGS]).toEqual(
    TARGET_CARDS.filter((card) => card.kind === "legion").map((card) => card.slug)
  );
});

test("the slugs the Legion layout view names are within what Dispatch takes of `card`", () => {
  // At most 10 of them, each at most 512 bytes (`evalLayoutCardMax`, `evalLayoutCardBytes`).
  expect(LEGION_CARD_SLUGS.length).toBeLessThanOrEqual(10);
  for (const slug of LEGION_CARD_SLUGS) {
    expect(slug).not.toBe("");
    expect(new TextEncoder().encode(slug).length).toBeLessThanOrEqual(512);
  }
});

test("the layout views cover the Legion and the experiment kinds", () => {
  expect([...LAYOUT_KINDS]).toEqual(["legion", "experiment"]);
});

test("a layout view is its evals view's project, window and query, the Legion one with a card for each card's slug", () => {
  for (const kind of LAYOUT_KINDS) {
    for (const offset of [0, 200]) {
      const evals = evalsLiveView(params(kind, offset));
      const layout = evalsLayoutLiveView(params(kind, offset));
      expect(layout.kind).toBe("evals-layout");
      expect(layout.project).toBe(evals.project);
      expect(layout.window).toEqual(evals.window);
      const query = new URLSearchParams(layout.query);
      expect(query.getAll("card")).toEqual(kind === "legion" ? [...LEGION_CARD_SLUGS] : []);
      // What is left of it is the evals view's own query, key by key and value by value, which is
      // how Dispatch finds the evals view the layout follows.
      query.delete("card");
      expect(query.toString()).toBe(evals.query);
    }
  }
});
