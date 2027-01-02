import { expect, spyOn, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { createElement } from "react";
import type { Selection } from "../../../../shared/contract";
import { experimentItemSchema } from "../../../../shared/experiment-api";
import { registerDom } from "../../../test/dom";

const { render, waitFor, within } = await registerDom("http://activity.test/");
// React DOM checks for a document when it loads, so the cards load after the DOM.
const { ExperimentProofFacts } = await import("./proof-facts");
const { experimentProofCounts } = await import("./proof-counts");
const { fixture, label, project, proofsUnknown } = await import("./page.fixture");

const window = { from: "2026-12-20T00:00:00.000Z", to: "2026-12-27T00:00:00.000Z" };
const labelScope = { scope: { kind: "label", project, label }, window } satisfies Selection;
const run = {
  repository_id: 731104,
  repo: "fixture-org/linux-exp-wren-one",
  branch: "main",
  commit: "f0e1d2c3b4",
  release_slug: null,
  release_commit: null,
  run_id: 41,
  run_attempt: 2,
  pushed_at: "2026-12-22T10:00:00.000Z",
  graded_at: "2026-12-22T11:00:00.000Z",
  loaded_at: "2026-12-22T11:30:00.000Z",
  state: "graded",
  reason: null,
  decision_url: null,
  build_functions: 13,
  build_proofs: 5,
  build_links: 9,
  points: 3,
  totals: { points: 41, functions: 83, proofs: 59, links: 97 },
};
const added = {
  build_functions: 7,
  points: 4,
  from: "2026-12-21T00:00:00.000Z",
  through: "2026-12-26T00:00:00.000Z",
  covers_window: true,
};
const before = {
  ...run,
  run_id: 40,
  pushed_at: "2026-12-19T10:00:00.000Z",
  graded_at: "2026-12-19T11:00:00.000Z",
};
const measure = (name: string, values: object = {}) => ({
  measure: name,
  coverage: [],
  before,
  runs: [run],
  added,
  reason: null,
  ...values,
});

const counts = (item: object) => experimentProofCounts(experimentItemSchema.parse(item));

function graded(item: object) {
  const read = counts(item);
  if (read.state !== "ready") throw new Error(`The counts are ${read.state}.`);
  return read.graded.map(({ id, label: text, value, reason }) => ({ id, text, value, reason }));
}

function showFacts(selection: Selection, answer: () => Response) {
  const asked: URL[] = [];
  const spy = spyOn(globalThis, "fetch").mockImplementation(
    Object.assign(
      async (input: string | URL | Request) => {
        asked.push(new URL(String(input), location.href));
        return answer();
      },
      { preconnect: globalThis.fetch.preconnect }
    )
  );
  const view = render(
    createElement(
      QueryClientProvider,
      { client: new QueryClient({ defaultOptions: { queries: { retry: false } } }) },
      createElement(ExperimentProofFacts, { selection })
    )
  );
  return { asked, view, [Symbol.dispose]: () => spy.mockRestore() };
}

const delivered = (item: object) => {
  const read = counts(item);
  if (read.state !== "ready") throw new Error(`The counts are ${read.state}.`);
  return read.delivered;
};

test("the delivered counts are the grader's point theorems and proved functions added, and a merged pull request counts in neither", () => {
  const known = [
    {
      id: "delivered-proofs:points",
      label: "Point theorems added",
      value: 9,
      reason: null,
      detail: "From 3 to 12 of 41",
    },
    {
      id: "delivered-proofs:functions",
      label: "Proved functions added",
      value: 45,
      reason: null,
      detail: "From 100 to 145 of 480; 5 of them linked, 20 not judged",
    },
  ];
  expect(delivered(fixture())).toEqual(known);
  expect(delivered(fixture({ mergesUnknown: true }))).toEqual(known);
});

test("a grader count the record does not hold stays unknown with the server's reason, never zero", () => {
  expect(delivered(fixture({ proofs: "unknown" }))).toEqual(
    ["points", "functions"].map((kind) =>
      expect.objectContaining({
        id: `delivered-proofs:${kind}`,
        value: null,
        reason: proofsUnknown,
        detail: "No graded reading in the window",
      })
    )
  );
});

test("a grader count that added none counts 0 and one that fell counts below 0, neither of them unknown", () => {
  expect(
    delivered(fixture({ proofs: "none" })).map(({ value, reason }) => [value, reason])
  ).toEqual([
    [0, null],
    [0, null],
  ]);
  expect(delivered(fixture({ proofs: "fell" }))[0]).toMatchObject({ value: -2, reason: null });
});

test("the graded count is the grader's own added built functions, one count for each measure and never a sum", () => {
  const item = fixture();
  item.grades = {
    reason: null,
    measures: [
      measure("boot"),
      measure("safety", {
        before: null,
        runs: [run, { ...run, run_attempt: 3, build_functions: 18 }],
        added: { ...added, build_functions: 11, covers_window: false },
        reason: "fixture cause: no push in the seven days before the window has a graded run",
      }),
    ],
  };
  expect(graded(item)).toEqual([
    {
      id: "graded-proofs:boot",
      text: "Built functions the grader adds (boot)",
      value: 7,
      reason: null,
    },
    {
      id: "graded-proofs:safety",
      text: "Built functions the grader adds (safety)",
      value: 11,
      reason: null,
    },
  ]);
});

test("a measure with no graded run, and a grade read that did not finish, each leave their count unknown with their own reason", () => {
  const unread = "fixture cause: the listing of the window was refused";
  const item = fixture();
  item.grades = {
    reason: null,
    measures: [
      measure("boot", { before: null, runs: null, added: null, reason: unread }),
      measure("safety", {
        before: null,
        runs: [],
        added: null,
        reason: "fixture cause: no graded run in the window",
      }),
    ],
  };
  expect(graded(item)).toEqual([
    {
      id: "graded-proofs:boot",
      text: "Built functions the grader adds (boot)",
      value: null,
      reason: unread,
    },
    {
      id: "graded-proofs:safety",
      text: "Built functions the grader adds (safety)",
      value: null,
      reason: "fixture cause: no graded run in the window",
    },
  ]);
  const none = fixture();
  expect(graded(none)).toEqual([
    {
      id: "graded-proofs",
      text: "Built functions the grader adds",
      value: null,
      reason: "the scoped grade read is not available to this fixture",
    },
  ]);
});

test("the row reads the item route once, heads the counts with its window, and shows each count and an unknown with its reason", async () => {
  const item = fixture({ proofs: "unknown" });
  item.grades = { reason: null, measures: [measure("boot")] };
  using served = showFacts(labelScope, () => Response.json(item));
  const page = within(served.view.container);
  await waitFor(() => expect(page.queryByRole("region", { name: /^Counts for/ })).not.toBeNull());
  const cards = [...served.view.container.querySelectorAll("[data-fact]")].map((card) => [
    card.getAttribute("data-fact"),
    ...[...card.children].map((line) => line.textContent),
  ]);
  const heading = page.getByRole("heading", { level: 3 }).textContent;
  served.view.unmount();
  expect(served.asked.map(({ pathname }) => pathname)).toEqual([
    "/api/v2/projects/WREN/activity/experiments/experiment%3Awren-one",
  ]);
  expect(cards).toEqual([
    ...(
      [
        ["delivered-proofs:points", "Point theorems added"],
        ["delivered-proofs:functions", "Proved functions added"],
      ] as const
    ).map(([id, text]) => [
      id,
      text,
      "Unknown",
      `${proofsUnknown}.`,
      "No graded reading in the window",
    ]),
    [
      "graded-proofs:boot",
      "Built functions the grader adds (boot)",
      "7",
      "Built functions +7 and points +4 from 21 Dec, 00:00 to 26 Dec, 00:00 UTC.",
    ],
  ]);
  expect(heading).toBe("Counts for 20 Dec, 00:00 to 27 Dec, 00:00 UTC");
});

test("a scope that names more than one experiment reads nothing and says how to reach the counts", async () => {
  using served = showFacts(
    { scope: { kind: "experiments", ids: ["wren-one", "wren-two"] }, window },
    () => Response.json(fixture())
  );
  const text = served.view.container.textContent;
  served.view.unmount();
  expect(served.asked).toEqual([]);
  expect(text).toBe("The counts are read for one experiment at a time: choose one of the 2.");
});
