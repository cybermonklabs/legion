import { afterEach, expect, spyOn, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { cleanup, render, waitFor } from "@testing-library/react";
import { MemoryRouter } from "react-router-dom";

import {
  answerView,
  evalItem,
  evalSeries,
  evalsView,
  installTextLayout,
  logged,
  openLiveSocket,
} from "../../__tests__/evals-fixture";
import { installFakeLiveSockets } from "../../__tests__/live-socket-harness";
import type { EvalKind } from "../../api/queries";
import type { EvalLayoutItem } from "../../api/types";
import { boxViewsOf } from "./boxViews";
import * as chartModel from "./chart-model";
import { EvalsSection } from "./EvalsSection";
import { JOB_LISTS } from "./jobLists";
import { SectionBox } from "./sectionBoxes";
import type { LaterSectionId } from "./sectionCharts";
import * as sectionCharts from "./sectionCharts";
import { SectionColumn } from "./sectionLayout";
import type { EvalsScope, EvalsViewState } from "./useEvalsViews";

// What the section boxes do to be sized (dispatch://INFRA-2918, the architect's (i),
// dispatch://INFRA-2918/comment/797ea6fe-22b8-4fa4-8614-7814688d2af0): each chart from a small
// model of its eval's series, with no chart model, and each eval once for the same inputs, so a
// view's arrival sizes none of the evals already in again.

const SCOPE: EvalsScope = { compare: null, project: "ACME", repos: [], window: { preset: 28 } };

const restores: (() => void)[] = [];
afterEach(() => {
  cleanup();
  for (const restore of restores.splice(0).reverse()) restore();
});

/** A series of the window stating `window`, its second day too. */
function stated(name: string, unit: string, window: Record<string, number>) {
  return evalSeries(name, unit, {
    days: [{ day: "2026-11-02", statistics: window }],
    is_primary: true,
    window,
  });
}

/** The four boxes below the target cards, each over its own views, in the tab's column. */
function page(client: QueryClient, views: Readonly<Record<LaterSectionId, EvalsViewState[]>>) {
  const ids: LaterSectionId[] = ["legion", "ci", "deploys", "logged"];
  return (
    <MemoryRouter>
      <QueryClientProvider client={client}>
        <SectionColumn className="flex flex-col">
          {ids.map((id) => (
            <section data-side={id} key={id}>
              <SectionBox id={id} scope={SCOPE} views={boxViewsOf(views[id], [])} />
            </section>
          ))}
        </SectionColumn>
      </QueryClientProvider>
    </MemoryRouter>
  );
}

/** The slug of the eval each call of a sizing sized. */
function slugs(spy: { mock: { calls: unknown[][] } }): (string | undefined)[] {
  return spy.mock.calls.map((call) => {
    const item = call.find(
      (one): one is EvalLayoutItem => typeof one === "object" && one !== null && "definition" in one
    );
    return item?.definition.slug;
  });
}

test("a box builds no chart model, and a view's arrival sizes none of the evals already in", async () => {
  const sockets = installFakeLiveSockets();
  restores.push(installTextLayout(1000), () => sockets.restore());
  const builders = [
    spyOn(chartModel, "everyEvalModel"),
    spyOn(sectionCharts, "legionChartModel"),
    spyOn(sectionCharts, "ciChartModel"),
    spyOn(sectionCharts, "deployChartModel"),
  ];
  const sizings = {
    ci: spyOn(sectionCharts, "ciChartSizing"),
    deploys: spyOn(sectionCharts, "deployChartSizing"),
    legion: spyOn(sectionCharts, "legionChartSizing"),
    logged: spyOn(chartModel, "everyEvalSizing"),
  };
  restores.push(() => {
    for (const spy of [...builders, ...Object.values(sizings)]) spy.mockRestore();
  });
  const legion = evalsView("legion", [
    evalItem("legion-work-time", "legion", [stated("hours", "hours", { median: 4, n: 3, p90: 9 })]),
  ]);
  const ci = evalsView("ci", [
    evalItem("pr-ci", "ci", [stated("minutes", "minutes", { median: 12, n: 20, p90: 30 })]),
  ]);
  const delivery = evalsView("delivery", [
    evalItem("deploy-frequency", "delivery", [
      stated("deploys", "deploys", { deploys: 6, per_day: 2, with_prs: 4 }),
    ]),
  ]);
  // The Logged section's views, as the tab keeps them: their logged evals alone.
  const loggedLegion = evalsView("legion", [
    logged(evalItem("agent-turns", "legion", [stated("turns", "count", { n: 9, value: 4 })])),
  ]);
  const experiment = evalsView("experiment", [
    logged(evalItem("widget-size", "experiment", [stated("size", "bytes", { value: 120 })])),
  ]);
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const { container, rerender } = render(
    page(client, { ci: [ci], deploys: [delivery], legion: [legion], logged: [loggedLegion] })
  );
  await waitFor(() => expect(container.querySelectorAll("[data-section-box]")).toHaveLength(4));
  expect(slugs(sizings.logged)).toEqual(["agent-turns"]);
  expect(slugs(sizings.legion)).toEqual(["legion-work-time"]);

  // The experiment view lands, and every box draws again over its views: the Logged box sizes the
  // new eval alone, and no other box sizes any eval again.
  for (const spy of Object.values(sizings)) spy.mockClear();
  rerender(
    page(client, {
      ci: [ci],
      deploys: [delivery],
      legion: [legion],
      logged: [loggedLegion, experiment],
    })
  );
  expect(slugs(sizings.logged)).toEqual(["widget-size"]);
  for (const id of ["ci", "deploys", "legion"] as const) {
    expect(sizings[id], id).not.toHaveBeenCalled();
  }
  for (const builder of builders) expect(builder).not.toHaveBeenCalled();
});

// The CI box renders again whenever its views do, its scope the same object (`EvalsTab`), as it
// does here, where each render hands it new views: its job lists' queries stand, so no observer is
// told its options anew (`useEvalsViews`' row).
test("a render with the same scope hands each job list's observer of the CI box the options it holds", () => {
  const sockets = installFakeLiveSockets();
  restores.push(installTextLayout(1000), () => sockets.restore());
  const ci = evalsView("ci", [evalItem("pr-ci", "ci", [])]);
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const views = { ci: [ci], deploys: [], legion: [], logged: [] };
  const { rerender } = render(page(client, views));
  expect(client.getQueryCache().getAll()).toHaveLength(JOB_LISTS.length);
  const told: string[] = [];
  restores.push(
    client.getQueryCache().subscribe((event) => {
      if (event.type === "observerOptionsUpdated") told.push(event.query.queryHash);
    })
  );
  // A new array of the same view, as a frame of another view hands the box: it renders again.
  rerender(page(client, { ...views, ci: [ci] }));
  expect(told).toEqual([]);
});

/** The kinds the section of the next row reads: one array, as the tab hands its sections'. */
const LEGION: readonly EvalKind[] = ["legion"];

// A section renders again at each render of the tab and at each frame of a view that moves
// something else, its views as they were. What its box reads of them (`boxViewsOf`) is then the
// same objects, so the box, memoized on them, runs none of its part functions again
// (dispatch://INFRA-2918's first paint: a section's box sized once, not once a render).
test("a render of a section whose views stand runs no box part function again", async () => {
  const sockets = installFakeLiveSockets();
  restores.push(installTextLayout(1000), () => sockets.restore());
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  // A new `children` function at each render, as the tab hands its sections its own.
  const tree = () => (
    <MemoryRouter>
      <QueryClientProvider client={client}>
        <SectionColumn className="flex flex-col">
          <EvalsSection id="legion" kinds={LEGION} scope={SCOPE} title="Legion">
            {(_, boxes) => <SectionBox id="legion" scope={SCOPE} views={boxes} />}
          </EvalsSection>
        </SectionColumn>
      </QueryClientProvider>
    </MemoryRouter>
  );
  const { container, rerender } = render(tree());
  await answerView(await openLiveSocket(sockets), "legion", [
    evalItem("legion-work-time", "legion", [stated("hours", "hours", { median: 4, n: 3, p90: 9 })]),
  ]);
  await waitFor(() => expect(container.querySelector("[data-section-box]")).not.toBeNull());
  const parts = spyOn(sectionCharts, "heldCharts");
  restores.push(() => parts.mockRestore());
  rerender(tree());
  rerender(tree());
  expect(parts).not.toHaveBeenCalled();
});
