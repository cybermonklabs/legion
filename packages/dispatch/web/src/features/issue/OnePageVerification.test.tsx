import { afterEach, beforeAll, expect, spyOn, test } from "bun:test";
import type {
  Artifact,
  CheckBlock,
  CheckResult,
  IssueCheckResults,
  IssueCoverage,
  IssueDetails,
  RequirementCoverage,
} from "@legion/contracts";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, render, screen, waitFor, within } from "@testing-library/react";
import { MemoryRouter } from "react-router-dom";
import { issueSummary, pictureDocument } from "../../__tests__/document-rows";
import { ApiError, api } from "../../api/client";
import { issueQuery } from "../../api/queries";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { OnePageVerification } from "./OnePageVerification";
import type { ServingCheck } from "./served-checks";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

const verification: Artifact = {
  created_at: "2026-10-01T00:00:00Z",
  created_by: { id: "alice", kind: "user" },
  id: "artifact-1",
  issue_key: "CORE-1",
  kind: "doc",
  name: "verification.md",
  primary: false,
  project: "CORE",
  role: "verification",
  ref_key: "CORE-1/verification-md",
  session_id: null,
  slug: "verification-md",
  versions: [],
};

function check(issue: string, blockId: string, serves: string[] = []): CheckBlock {
  return {
    artifact_id: `artifact-${issue}`,
    block_id: blockId,
    compared_with: null,
    issue_key: issue,
    negative_control: "Delete the list and the check fails.",
    pass_stands: { answer: "no" },
    ref: `dispatch://${issue}/artifact/verification-md#b-${blockId}`,
    results: [],
    run: "bun test web/src",
    serves,
    sha256: "sha256",
    surface: "cli",
    text: `Check ${blockId} of ${issue}`,
    version: 1,
    when: "before_merge",
  };
}

const FIRST = "dispatch://CORE-1/spec#b-first";
const SECOND = "dispatch://CORE-1/spec#b-second";

function servedBy(below: CheckBlock): ServingCheck {
  return {
    address: below.ref,
    author: [{ id: "alice", kind: "user" }],
    issue: below.issue_key,
    made_at: "2026-10-02T00:00:00Z",
    parent: `dispatch://${below.issue_key}`,
    revision: "",
    serves: below.serves ?? [],
    state: "live",
    text: below.text,
  };
}

function statement(
  blockId: string,
  words: string,
  checks: number,
  served?: ServingCheck[]
): RequirementCoverage & { served_by_descendants?: ServingCheck[] } {
  return {
    block_id: blockId,
    checks,
    gaps: null,
    plan_tasks: 0,
    ref: `dispatch://CORE-1/spec#b-${blockId}`,
    text: words,
    ...(served === undefined ? {} : { served_by_descendants: served }),
  };
}

function coverageOf(requirements: RequirementCoverage[]): IssueCoverage {
  return { gaps: null, has_plan: false, issue: "CORE-1", requirements, spec_artifact_id: "spec-1" };
}

function parentOf(children: readonly string[]): IssueDetails {
  return { children: children.map((key) => ({ key })), key: "CORE-1" } as unknown as IssueDetails;
}

let restore: (() => void) | undefined;
afterEach(() => {
  restore?.();
  restore = undefined;
});

function renderPage(
  coverage: IssueCoverage,
  standing: Readonly<Record<string, CheckBlock[] | ApiError>>,
  children: readonly string[]
) {
  const getIssueResults = spyOn(api, "getIssueResults").mockImplementation(
    async (issue): Promise<IssueCheckResults> => {
      const checks = standing[issue] ?? [];
      if (checks instanceof ApiError) throw checks;
      return { checks, issue, verification_artifact_id: checks.length === 0 ? "" : "artifact-1" };
    }
  );
  const getIssueCoverage = spyOn(api, "getIssueCoverage").mockImplementation(async () => coverage);
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  client.setQueryData(issueQuery("CORE-1").queryKey, parentOf(children));
  const view = render(
    <MemoryRouter>
      <QueryClientProvider client={client}>
        <OnePageVerification active artifact={verification} documentSettled issueKey="CORE-1" />
      </QueryClientProvider>
    </MemoryRouter>
  );
  restore = () => {
    view.unmount();
    client.clear();
    getIssueResults.mockRestore();
    getIssueCoverage.mockRestore();
  };
  return { client, getIssueResults };
}

const wordsOf = (place: HTMLElement) =>
  within(place)
    .queryAllByTestId("verification-check")
    .map((row) => row.querySelector("span.min-w-0")?.textContent);

test("a check that serves two statements stands under each, counted once in each, and the checks that serve none stay in the flat lists", async () => {
  const shared = check("CORE-1", "c1", [FIRST, SECOND]);
  const loose = check("CORE-1", "c2");
  const childServing = check("CORE-2", "k1", [FIRST]);
  const childLoose = check("CORE-2", "k2");
  renderPage(
    coverageOf([
      statement("first", "The page draws the first statement.", 2, [servedBy(childServing)]),
      statement("second", "The page draws the second statement.", 1),
    ]),
    { "CORE-1": [shared, loose], "CORE-2": [childServing, childLoose] },
    ["CORE-2"]
  );

  await waitFor(() => expect(screen.getAllByTestId("verification-statement")).toHaveLength(2));
  const [first, second] = screen.getAllByTestId("verification-statement") as HTMLElement[];
  const firstLink = within(first as HTMLElement).getByTestId("verification-statement-words");
  expect(firstLink.textContent).toBe("The page draws the first statement.");
  expect(firstLink.getAttribute("href")).toBe("/issues/CORE-1/spec#b-first");
  expect(wordsOf(first as HTMLElement)).toEqual(["Check c1 of CORE-1", "Check k1 of CORE-2"]);
  expect(within(first as HTMLElement).getByTestId("verification-statement-count").textContent).toBe(
    "2 checks"
  );
  const marked = within(first as HTMLElement).getByTestId("verification-child-key");
  expect([marked.textContent, marked.getAttribute("href")]).toEqual([
    "CORE-2",
    "/issues/CORE-2/verification",
  ]);
  expect(wordsOf(second as HTMLElement)).toEqual(["Check c1 of CORE-1"]);
  expect(
    within(second as HTMLElement).getByTestId("verification-statement-count").textContent
  ).toBe("1 check");
  expect(wordsOf(screen.getByTestId("verification-checks"))).toEqual(["Check c2 of CORE-1"]);
  const flat = screen
    .getAllByTestId("verification-child")
    .filter((group) => group.closest("[data-testid='verification-statement']") === null);
  expect(flat.map((group) => wordsOf(group as HTMLElement))).toEqual([["Check k2 of CORE-2"]]);
});

test("a grandchild's check stands under the statement it serves, marked with its issue's key, from its own issue's standing", async () => {
  const deeper = check("CORE-5", "g1", [FIRST]);
  const { getIssueResults } = renderPage(
    coverageOf([statement("first", "The page draws the first statement.", 1, [servedBy(deeper)])]),
    { "CORE-1": [], "CORE-2": [], "CORE-5": [deeper] },
    ["CORE-2"]
  );

  await waitFor(() => expect(screen.getAllByTestId("verification-statement")).toHaveLength(1));
  const place = screen.getByTestId("verification-statement");
  await waitFor(() => expect(wordsOf(place)).toEqual(["Check g1 of CORE-5"]));
  const marked = within(place).getByTestId("verification-child-key");
  expect([marked.textContent, marked.getAttribute("href")]).toEqual([
    "CORE-5",
    "/issues/CORE-5/verification",
  ]);
  expect(getIssueResults.mock.calls.map(([issue]) => issue)).toContain("CORE-5");
});

test("a reader who lost the issue below sees nothing of it and no error", async () => {
  const deeper = check("CORE-5", "g1", [FIRST]);
  const own = check("CORE-1", "c1", [FIRST]);
  renderPage(
    coverageOf([statement("first", "The page draws the first statement.", 2, [servedBy(deeper)])]),
    { "CORE-1": [own], "CORE-5": new ApiError(404, { code: "NOT_FOUND", error: "no issue" }) },
    []
  );

  await waitFor(() => expect(screen.getAllByTestId("verification-statement")).toHaveLength(1));
  const place = screen.getByTestId("verification-statement");
  await waitFor(() => expect(wordsOf(place)).toEqual(["Check c1 of CORE-1"]));
  expect(within(place).getByTestId("verification-statement-count").textContent).toBe("1 check");
  expect(document.body.textContent).not.toContain("CORE-5");
  expect(document.body.textContent).not.toContain("Could not load");
});

test("an issue with no check serving its statements draws as today and reads no other issue", async () => {
  const own = check("CORE-1", "c1");
  const child = check("CORE-2", "k1");
  const { client, getIssueResults } = renderPage(
    coverageOf([statement("first", "The page draws the first statement.", 0)]),
    { "CORE-1": [own], "CORE-2": [child] },
    ["CORE-2"]
  );

  await waitFor(() => expect(screen.getAllByTestId("verification-child")).toHaveLength(1));
  await waitFor(() => expect(client.isFetching()).toBe(0));
  expect(screen.queryByTestId("verification-statement")).toBeNull();
  expect(wordsOf(screen.getByTestId("verification-checks"))).toEqual(["Check c1 of CORE-1"]);
  expect(wordsOf(screen.getByTestId("verification-child"))).toEqual(["Check k1 of CORE-2"]);
  expect([...new Set(getIssueResults.mock.calls.map(([issue]) => issue))].sort()).toEqual([
    "CORE-1",
    "CORE-2",
  ]);
});

test("the statements wait with the checks for the document above them", async () => {
  const own = check("CORE-1", "c1", [FIRST]);
  const getIssueResults = spyOn(api, "getIssueResults").mockImplementation(async (issue) => ({
    checks: issue === "CORE-1" ? [own] : [],
    issue,
    verification_artifact_id: "artifact-1",
  }));
  const getIssueCoverage = spyOn(api, "getIssueCoverage").mockImplementation(async () =>
    coverageOf([statement("first", "The page draws the first statement.", 1)])
  );
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const page = (settled: boolean) => (
    <MemoryRouter>
      <QueryClientProvider client={client}>
        <OnePageVerification
          active
          artifact={verification}
          documentSettled={settled}
          issueKey="CORE-1"
        />
      </QueryClientProvider>
    </MemoryRouter>
  );
  const view = render(page(false));
  restore = () => {
    view.unmount();
    client.clear();
    getIssueResults.mockRestore();
    getIssueCoverage.mockRestore();
  };

  await waitFor(() => expect(getIssueCoverage).toHaveBeenCalled());
  await waitFor(() => expect(client.isFetching()).toBe(0));
  expect(screen.queryByTestId("verification-statement")).toBeNull();
  act(() => view.rerender(page(true)));
  await waitFor(() => expect(screen.getAllByTestId("verification-statement")).toHaveLength(1));
});

test("an issue whose own checks all stand under its statements draws no list of its own and no empty state", async () => {
  renderPage(
    coverageOf([statement("first", "The page draws the first statement.", 1)]),
    { "CORE-1": [check("CORE-1", "c1", [FIRST])] },
    []
  );

  await waitFor(() => expect(screen.getAllByTestId("verification-statement")).toHaveLength(1));
  expect(screen.queryByTestId("verification-checks")).toBeNull();
  expect(screen.queryByRole("list", { name: "Checks" })).toBeNull();
  expect(screen.queryByTestId("verification-no-checks")).toBeNull();
  expect(wordsOf(screen.getByTestId("verification-statement"))).toEqual(["Check c1 of CORE-1"]);
});

function withScreenshot(block: CheckBlock): CheckBlock {
  const issue = block.issue_key;
  const shown: CheckResult = {
    actor: { id: "alice", kind: "user" },
    check_artifact_id: block.artifact_id,
    check_block_id: block.block_id,
    check_issue_key: issue,
    check_sha256: "sha256",
    check_version: 1,
    check_words_moved: false,
    commit_sha: "a1b2c3d4e5f60718293a4b5c6d7e8f9012345678",
    commit_stands: { answer: "at_basis" },
    created_at: "2026-10-20T10:00:00Z",
    excluded: 0,
    failed: 0,
    id: `result-${block.block_id}`,
    issue_key: issue,
    negative_control: "Delete the list and the check fails.",
    observed: "1 passed",
    role: "tester",
    run: "bun test web/src",
    screenshots: [`dispatch://${issue}/artifact/shot-png`],
    session: "session-1",
    skipped: 0,
    surface: "cli",
    verdict: "pass",
  };
  return { ...block, results: [shown] };
}

test("a child's check draws its result's screenshot as its picture in a kept frame, under the statement it serves and in its issue's own list", async () => {
  const summary = spyOn(api, "getIssueSummary").mockImplementation(async (key) => ({
    ...issueSummary([pictureDocument("shot-png")]),
    key,
  }));
  const serving = withScreenshot(check("CORE-2", "k1", [FIRST]));
  const loose = withScreenshot(check("CORE-2", "k2"));
  renderPage(
    coverageOf([statement("first", "The page draws the first statement.", 1, [servedBy(serving)])]),
    { "CORE-1": [], "CORE-2": [serving, loose] },
    ["CORE-2"]
  );
  const pictures = (place: HTMLElement | undefined) =>
    place?.querySelectorAll("[data-testid='verification-result-picture'] .h-48 img").length ?? 0;
  try {
    await waitFor(() => {
      expect(
        pictures(screen.getByTestId("verification-statement")),
        "a child's check under a statement draws no framed picture of its screenshot"
      ).toBe(1);
      expect(
        pictures(
          screen
            .getAllByTestId("verification-child")
            .find((group) => group.closest("[data-testid='verification-statement']") === null)
        ),
        "a child's check in its issue's own list draws no framed picture of its screenshot"
      ).toBe(1);
    });
  } finally {
    summary.mockRestore();
  }
});
