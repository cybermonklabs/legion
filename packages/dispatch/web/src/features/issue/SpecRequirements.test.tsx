import { afterEach, beforeAll, expect, spyOn, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, render, screen, within } from "@testing-library/react";
import { Profiler } from "react";
import { MemoryRouter } from "react-router-dom";

import { frameAndTasks } from "../../__tests__/frames";
import { api } from "../../api/client";
import { issueCoverageQuery } from "../../api/queries";
import type { IssueCoverage } from "../../api/types";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { SpecRequirements } from "./SpecRequirements";

// The rows draw through the shared renderer, whose Markdown engine loads lazily, and they run in
// random order, so the file loads the engine before its first row, whichever row that is.
beforeAll(async () => {
  await warmMarkdownRenderer();
});

function requirement(
  blockId: string,
  text: string,
  checks: number,
  planTasks: number,
  gaps: string[] = []
) {
  return {
    block_id: blockId,
    checks,
    gaps,
    plan_tasks: planTasks,
    ref: `dispatch://CORE-1/spec#b-${blockId}`,
    text,
  };
}

function renderRequirements(coverage: IssueCoverage) {
  const getIssueCoverage = spyOn(api, "getIssueCoverage").mockResolvedValue(coverage);
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const view = render(
    <MemoryRouter>
      <QueryClientProvider client={client}>
        <SpecRequirements issueKey="CORE-1" />
      </QueryClientProvider>
    </MemoryRouter>
  );
  return { getIssueCoverage, view };
}

let restore: (() => void) | undefined;
afterEach(() => {
  restore?.();
  restore = undefined;
});

test("an uncovered requirement is flagged with what it lacks and a covered one is not", async () => {
  const { getIssueCoverage, view } = renderRequirements({
    gaps: ["r2 has no check", "r2 has no plan task"],
    has_plan: true,
    issue: "CORE-1",
    requirements: [
      requirement("r1", "Every issue page shows a Plan tab.", 1, 1),
      requirement("r2", "The Plan tab shows the plan review's approval.", 0, 0, [
        "has no check",
        "has no plan task",
      ]),
    ],
    spec_artifact_id: "artifact-1",
  });
  restore = () => {
    getIssueCoverage.mockRestore();
    view.unmount();
  };

  await screen.findByTestId("spec-requirements");
  const [covered, uncovered] = screen.getAllByTestId("spec-requirement") as [
    HTMLElement,
    HTMLElement,
  ];
  expect(covered.getAttribute("data-covered")).toBe("true");
  expect(within(covered).queryByTestId("spec-requirement-gap")).toBeNull();
  expect(uncovered.getAttribute("data-covered")).toBe("false");
  // The server's own words for the gap, with the block id it names stripped.
  expect(
    within(uncovered)
      .getAllByTestId("spec-requirement-gap")
      .map((flag) => flag.textContent)
  ).toEqual(["has no check", "has no plan task"]);
});

// A requirement with a check but no plan task is no gap until the issue has a plan document.
// The server decides that; the tab draws its answer rather than judging again.
test("a requirement with a check and no plan task carries no flag before the issue has a plan", async () => {
  const { getIssueCoverage, view } = renderRequirements({
    gaps: [],
    has_plan: false,
    issue: "CORE-1",
    requirements: [requirement("r1", "Every issue page shows a Plan tab.", 1, 0)],
    spec_artifact_id: "artifact-1",
  });
  restore = () => {
    getIssueCoverage.mockRestore();
    view.unmount();
  };

  await screen.findByTestId("spec-requirements");
  expect(screen.queryByTestId("spec-requirement-gap")).toBeNull();
});

test("a spec that marks no requirements says so", async () => {
  const { getIssueCoverage, view } = renderRequirements({
    gaps: ["the spec marks no requirements"],
    has_plan: false,
    issue: "CORE-1",
    requirements: [],
    spec_artifact_id: "artifact-1",
  });
  restore = () => {
    getIssueCoverage.mockRestore();
    view.unmount();
  };

  expect((await screen.findByTestId("spec-no-requirements")).textContent).toContain(
    "This spec marks no requirements."
  );
});

test("coverage metadata does not commit requirements whose rows are unchanged", async () => {
  const client = new QueryClient({ defaultOptions: { queries: { staleTime: Infinity } } });
  const { queryKey } = issueCoverageQuery("CORE-1");
  const coverage: IssueCoverage = {
    gaps: [],
    has_plan: false,
    issue: "CORE-1",
    requirements: [],
    spec_artifact_id: "artifact-1",
  };
  client.setQueryData(queryKey, coverage);
  let commits = 0;
  const view = render(
    <MemoryRouter>
      <QueryClientProvider client={client}>
        <Profiler id="requirements" onRender={() => commits++}>
          <SpecRequirements issueKey="CORE-1" />
        </Profiler>
      </QueryClientProvider>
    </MemoryRouter>
  );
  try {
    expect(screen.getByTestId("spec-no-requirements")).toBeDefined();
    const mounted = commits;
    for (let i = 0; i < 20; i++) {
      await act(async () => {
        client.setQueryData(queryKey, { ...coverage, gaps: [`global gap ${i}`] });
        await frameAndTasks();
      });
    }
    expect(commits - mounted).toBe(0);
  } finally {
    view.unmount();
  }
});
