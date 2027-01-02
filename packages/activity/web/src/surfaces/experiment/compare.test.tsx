import { expect, spyOn, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { createElement } from "react";
import { comparisonPath as servedPath } from "../../../../server/surfaces/experiment/comparison-answers";
import { registerDom } from "../../../test/dom";

const { fireEvent, render, waitFor, within } = await registerDom(
  "http://activity.test/?experiment=WREN/experiment:wren-one"
);
// React DOM checks for a document when it loads, so the panel loads after the DOM.
const { ComparePanel, comparisonPath } = await import("./compare");
const { comparedExperiment, comparison, noGraderMinimum, unknownShareReason } = await import(
  "./compare.fixture"
);

const window = { from: "2026-12-20T00:00:00.000Z", to: "2026-12-21T00:00:00.000Z" };

function show(
  answer: () => Response,
  experiment = "wren-one",
  read: { from: string; to: string } = window
) {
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
      createElement(ComparePanel, { experiment, window: read, className: "panel" })
    )
  );
  return { asked, view, [Symbol.dispose]: () => spy.mockRestore() };
}

const compare = (view: { container: HTMLElement }) =>
  fireEvent.click(within(view.container).getByRole("button", { name: "Compare" }));
const query = (url: URL | undefined) => [...(url?.searchParams ?? [])];

test("the panel asks the comparison route of the server's own path", () => {
  expect(comparisonPath).toBe(servedPath);
});

test("the period of equal length before the window is compared without being asked, until a compared experiment and start are given", async () => {
  using served = show(() => Response.json(comparison()));
  await waitFor(() => expect(served.asked).toHaveLength(1));
  expect(served.asked[0]?.pathname).toBe(comparisonPath);
  expect(query(served.asked[0])).toEqual([
    ["experiment", "wren-one"],
    ["from", "2026-12-20T00:00:00.000Z"],
    ["to", "2026-12-21T00:00:00.000Z"],
    ["compare_from", "2026-12-19T00:00:00.000Z"],
    ["compare_to", "2026-12-20T00:00:00.000Z"],
  ]);
  const page = within(served.view.container);
  fireEvent.change(page.getByLabelText(/Compared experiment/), {
    target: { value: comparedExperiment },
  });
  fireEvent.change(page.getByLabelText("Compared start (UTC)"), {
    target: { value: "2026-12-10T06:00" },
  });
  compare(served.view);
  await waitFor(() => expect(served.asked).toHaveLength(2));
  served.view.unmount();
  expect(query(served.asked[1])).toEqual([
    ["experiment", "wren-one"],
    ["from", "2026-12-20T00:00:00.000Z"],
    ["to", "2026-12-21T00:00:00.000Z"],
    ["compare_experiment", comparedExperiment],
    ["compare_from", "2026-12-10T06:00:00.000Z"],
    ["compare_to", "2026-12-11T06:00:00.000Z"],
  ]);
});

test("a change asks for the equal periods before and after it, and the answer's window bounds are whole milliseconds", async () => {
  using served = show(
    () => Response.json(comparison({ changeAt: "2026-12-20T12:00:00.000Z" })),
    "wren-one",
    {
      from: "2026-12-20T00:00:00.000001Z",
      to: "2026-12-20T23:59:59.999999Z",
    }
  );
  const page = within(served.view.container);
  await waitFor(() => expect(served.asked).toHaveLength(1));
  fireEvent.click(page.getByLabelText("Before and after a change"));
  fireEvent.change(page.getByLabelText("Change time (UTC)"), {
    target: { value: "2026-12-20T12:00" },
  });
  compare(served.view);
  await waitFor(() => expect(served.asked).toHaveLength(2));
  served.view.unmount();
  expect(query(served.asked[1])).toEqual([
    ["experiment", "wren-one"],
    ["from", "2026-12-19T12:00:00.002Z"],
    ["to", "2026-12-20T12:00:00.000Z"],
    ["compare_from", "2026-12-20T12:00:00.000Z"],
    ["compare_to", "2026-12-21T11:59:59.998Z"],
    ["change_at", "2026-12-20T12:00:00.000Z"],
  ]);
});

test("each measure shows both values with its verdict, a rate every measure shares is said once, and an unmeasured value says unknown with its reason, never a zero", async () => {
  using served = show(() => Response.json(comparison()));
  compare(served.view);
  const page = within(served.view.container);
  await waitFor(() =>
    expect(page.queryByRole("table", { name: "Measures and verdicts" })).not.toBeNull()
  );
  const rows = [
    ...page.getByRole("table", { name: "Measures and verdicts" }).querySelectorAll("tbody tr"),
  ];
  const read = rows
    .filter((_, index) => [0, 1, 5, 6].includes(index))
    .map((row) => ({
      measure: row.querySelector("th")?.textContent,
      values: [...row.querySelectorAll("td")].map((cell) => cell.textContent),
      verdict: row.querySelector("[data-verdict]")?.getAttribute("data-verdict"),
    }));
  const shared = page.getByText(/False alarms/).textContent;
  const sharedReason = page.getByText(/measures: There is no measured minimum/).textContent;
  served.view.unmount();
  expect(shared).toBe("False alarms 4%; detection 80%.");
  expect(sharedReason).toBe(`4 of ${rows.length} measures: ${noGraderMinimum}`);
  expect(read).toEqual([
    {
      measure: "Merged pull requests per agent hour",
      values: ["1.5", "2.4", "Real difference"],
      verdict: "real",
    },
    {
      measure: "Point theorems added per agent hour",
      values: ["0.25", "0.27", "Not verifiable"],
      verdict: "not_verifiable",
    },
    {
      measure: "Share of open session time: work",
      values: [
        `Unknown${unknownShareReason}.`,
        "70%",
        "Not verifiableThe work share has no baseline, so no verdict is given.",
      ],
      verdict: "not_verifiable",
    },
    {
      measure: "Share of open session time: model work",
      values: ["50%", "70%", "Too small to tell"],
      verdict: "too_small_to_tell",
    },
  ]);
});

test("both selections are named with their window, grader counts, merges, work and cost", async () => {
  using served = show(() => Response.json(comparison()));
  compare(served.view);
  const page = within(served.view.container);
  await waitFor(() =>
    expect(page.queryByRole("table", { name: "Compared selections" })).not.toBeNull()
  );
  const rows = [
    ...page.getByRole("table", { name: "Compared selections" }).querySelectorAll("tbody tr"),
  ].map((row) => [
    row.querySelector("th")?.textContent,
    ...[...row.querySelectorAll("td")].map((cell) => cell.textContent),
  ]);
  served.view.unmount();
  expect(rows).toEqual([
    ["Baselinewren-one, 20 Dec, 00:00 to 20 Dec, 04:00 UTC", "+36", "+180", "20", "10 h", "$40"],
    [
      `Compared${comparedExperiment}, 20 Dec, 04:00 to 20 Dec, 08:00 UTC`,
      "+36",
      "+180",
      "20",
      "10 h",
      "$40",
    ],
  ]);
});

test("a refused comparison shows the server's words", async () => {
  const detail = "fixture cause: the two windows are not the same length";
  using served = show(() =>
    Response.json(
      {
        type: "about:blank",
        title: "Refused",
        status: 400,
        detail,
        code: "BAD_REQUEST",
        error: detail,
      },
      { status: 400, headers: { "Content-Type": "application/problem+json" } }
    )
  );
  compare(served.view);
  const page = within(served.view.container);
  await waitFor(() => expect(page.getByRole("alert").textContent).toContain(detail));
  served.view.unmount();
});
