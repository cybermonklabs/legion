import { afterEach, beforeAll, expect, spyOn, test } from "bun:test";
import type {
  Artifact,
  CheckBasis,
  CheckBlock,
  CheckResult,
  IssueCheckResults,
  IssueDetails,
  ResultCommitStands,
} from "@legion/contracts";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { MemoryRouter } from "react-router-dom";
import { inABrowser } from "../../__tests__/app-query-client";
import { disarm } from "../../__tests__/armed-press";
import { issueSummary, pictureDocument } from "../../__tests__/document-rows";
import { onFakeClock, onRealTurns, tick } from "../../__tests__/fake-clock";
import { afterFrameAndTasks } from "../../__tests__/frames";
import { userOnFakeClock } from "../../__tests__/user";
import { ApiError, api } from "../../api/client";
import { issueQuery } from "../../api/queries";
import { NEW_FRAME } from "../issue-page/NewIssueFrame";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { VerificationTab } from "./VerificationTab";

const ONE_PAGE = NEW_FRAME.Verification ?? VerificationTab;

beforeAll(async () => {
  await warmMarkdownRenderer();
});

const commit = "0123456789abcdef0123456789abcdef01234567";
const otherCommit = "89abcdef0123456789abcdef0123456789abcdef";

const head: CheckBasis = { commit, kind: "pull_request", pull_request: 7 };

function result(overrides: Partial<CheckResult> = {}): CheckResult {
  return {
    actor: { id: "alice", kind: "user" },
    check_artifact_id: "artifact-1",
    check_block_id: "c1",
    check_issue_key: "CORE-1",
    check_sha256: "sha256",
    check_version: 2,
    check_words_moved: false,
    commit_sha: commit,
    commit_stands: { answer: "at_basis", basis: head },
    created_at: "2026-10-20T10:00:00Z",
    excluded: 0,
    failed: 0,
    id: "result-1",
    issue_key: "CORE-1",
    negative_control: "Removed the panel and the check failed.",
    observed: "41 passed, 0 failed",
    role: "tester",
    run: "bun test web/src",
    screenshots: [],
    session: "session-1",
    skipped: 0,
    surface: "cli",
    verdict: "pass",
    ...overrides,
  };
}

function check(blockId: string, results: CheckResult[], overrides: Partial<CheckBlock> = {}) {
  return {
    artifact_id: "artifact-1",
    block_id: blockId,
    compared_with: [head],
    issue_key: "CORE-1",
    negative_control: "Delete the tab and the check fails.",
    pass_stands: { answer: "yes", roles: ["tester"] },
    ref: `dispatch://CORE-1/artifact/verification-md#b-${blockId}`,
    results,
    run: "bun test web/src",
    sha256: "sha256",
    surface: "cli",
    text: `Check ${blockId}`,
    version: 2,
    when: "before_merge",
    ...overrides,
  } satisfies CheckBlock;
}

function ciCheck(blockId: string, ci: NonNullable<CheckBlock["ci"]>, results: CheckResult[]) {
  return check(blockId, results, {
    ci,
    ci_check: ci.run,
    pass_stands: results.length === 0 ? { answer: "no" } : { answer: "yes", roles: ["ci"] },
    run: "",
  });
}

function ciResult(): CheckResult {
  return result({
    actor: { id: "github-actions", kind: "github_app" },
    id: "ci-run:9001",
    observed: "conclusion: success\ncontracts passed\nhttps://github.com/acme/widgets/runs/9001",
    role: "ci",
    run: "contracts",
    session: "",
  });
}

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

function renderTab(
  artifact: Artifact | undefined,
  checks: CheckBlock[],
  history: CheckBlock[] = [],
  firstRefusal?: ApiError,
  Tab: typeof VerificationTab = VerificationTab,
  settled = true
) {
  const getIssueResults = spyOn(api, "getIssueResults").mockImplementation(
    async (_issue, query) => ({
      checks: query?.check === undefined ? checks : history,
      issue: "CORE-1",
      verification_artifact_id: artifact?.id ?? "",
    })
  );
  if (firstRefusal !== undefined) getIssueResults.mockRejectedValueOnce(firstRefusal);
  const getIssueCoverage = spyOn(api, "getIssueCoverage").mockImplementation(async () => ({
    gaps: null,
    has_plan: false,
    issue: "CORE-1",
    requirements: [],
    spec_artifact_id: "",
  }));
  coverageReads.push(getIssueCoverage);
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  let documentSettled = settled;
  const tab = (active: boolean) => (
    <MemoryRouter>
      <QueryClientProvider client={client}>
        <Tab
          active={active}
          artifact={artifact}
          documentSettled={documentSettled}
          issueKey="CORE-1"
        />
      </QueryClientProvider>
    </MemoryRouter>
  );
  const view = render(tab(true));
  return {
    client,
    getIssueResults,
    settle: () => {
      documentSettled = true;
      view.rerender(tab(true));
    },
    show: (active: boolean) => view.rerender(tab(active)),
    view,
  };
}

const coverageReads: { mockRestore: () => void }[] = [];
let restore: (() => void) | undefined;
afterEach(() => {
  restore?.();
  restore = undefined;
  for (const read of coverageReads.splice(0)) read.mockRestore();
});

test("the checks wait below a document that has not settled, and show read when it does", async () => {
  const { client, getIssueResults, settle, view } = renderTab(
    verification,
    [check("c1", [result({ observed: "Evidence read early" })])],
    [],
    undefined,
    VerificationTab,
    false
  );
  restore = () => {
    getIssueResults.mockRestore();
    view.unmount();
  };

  await waitFor(() => expect(getIssueResults).toHaveBeenCalledTimes(1));
  await waitFor(() => expect(client.isFetching()).toBe(0));
  expect(screen.queryByTestId("verification-loading")).toBeNull();
  expect(screen.queryByTestId("verification-checks")).toBeNull();
  expect(screen.queryByText("Evidence read early")).toBeNull();

  act(() => settle());
  expect(screen.queryByTestId("verification-loading")).toBeNull();
  expect(screen.getByTestId("verification-checks")).toBeTruthy();
  expect(screen.getByText("Evidence read early")).toBeTruthy();
});

test("the check reads only its own history when an older server returns all checks", async () => {
  const newest = result({ observed: "Newest evidence" });
  const older = result({
    created_at: "2026-10-19T10:00:00Z",
    id: "second-result",
    observed: "Second evidence",
  });
  const oldest = result({
    created_at: "2026-10-18T10:00:00Z",
    id: "third-result",
    observed: "Third evidence",
  });
  const kept = { ...check("c1", [newest]), result_count: 3 };
  const { getIssueResults, view } = renderTab(
    verification,
    [kept],
    [
      check("c0", [
        result({ id: "other-check-result", observed: "Evidence for a different check" }),
      ]),
      check("c1", [newest, older, oldest]),
    ]
  );
  restore = () => {
    getIssueResults.mockRestore();
    view.unmount();
  };

  await screen.findByText("Newest evidence");
  expect(screen.queryByText("Second evidence")).toBeNull();
  expect(getIssueResults).toHaveBeenCalledTimes(1);
  expect(getIssueResults).toHaveBeenLastCalledWith("CORE-1", { results: "standing" }, true);
  const disclosure = screen.getByRole("button", { name: "Show 2 earlier results" });
  await userEvent.setup().click(disclosure);
  await screen.findByText("Third evidence");
  expect(screen.queryByText("Evidence for a different check")).toBeNull();
  const rows = within(screen.getByRole("list", { name: "Results of c1" })).getAllByRole("listitem");
  expect(
    rows.map((row) => row.textContent?.match(/(?:Newest|Second|Third) evidence/u)?.[0])
  ).toEqual(["Newest evidence", "Second evidence", "Third evidence"]);
  expect(getIssueResults).toHaveBeenCalledTimes(2);
  expect(getIssueResults).toHaveBeenLastCalledWith("CORE-1", { check: "c1" });
});

test.each([
  { offers: false, status: 403 },
  { offers: true, status: 503 },
])(
  "earlier results that Dispatch answers with $status offer Retry: $offers",
  async ({ offers, status }) => {
    const newest = result({ observed: "Newest evidence" });
    const older = result({ id: "older-result", observed: "Older evidence" });
    const { getIssueResults, view } = renderTab(
      verification,
      [{ ...check("c1", [newest]), result_count: 2 }],
      [check("c1", [newest, older])]
    );
    restore = () => {
      getIssueResults.mockRestore();
      view.unmount();
    };
    const user = userEvent.setup();
    const disclosure = await screen.findByRole("button", { name: "Show 1 earlier result" });
    getIssueResults.mockRejectedValueOnce(new ApiError(status, { code: "TEST", error: "no" }));
    await user.click(disclosure);
    expect(await screen.findByRole("alert")).toHaveTextContent(
      "Could not load the earlier results."
    );
    const retry = screen.queryByRole("button", { name: "Retry earlier results" });
    expect(retry === null).toBe(!offers);
    if (retry === null) return;
    await user.click(retry);
    expect(await screen.findByText("Older evidence")).toBeInTheDocument();
    expect(screen.queryByRole("alert")).toBeNull();
  }
);

test("an opened list of earlier results shows that CI can be read again, without an event", () =>
  inABrowser(() =>
    onFakeClock(async () => {
      const newest = result();
      const older = result({ created_at: "2026-10-19T10:00:00Z", id: "older-result" });
      const reason = "Dispatch could not read the CI record.";
      const notCounted = `It counts for nothing: ${reason}`;
      const unread = { ci_unread: true };
      const { getIssueResults, view } = renderTab(
        verification,
        [{ ...check("c1", [newest], unread), result_count: 2 }],
        [check("c1", [newest, { ...older, not_counted: reason }], unread)]
      );
      restore = () => {
        getIssueResults.mockRestore();
        view.unmount();
      };
      const shown = () => view.container.textContent ?? "";
      await onRealTurns(() => shown().includes("Show 1 earlier result"), "the kept result");
      await userOnFakeClock().click(screen.getByRole("button", { name: "Show 1 earlier result" }));
      await onRealTurns(() => shown().includes(notCounted), "the opened list");

      getIssueResults.mockResolvedValue({
        checks: [check("c1", [newest, older])],
        issue: "CORE-1",
        verification_artifact_id: "artifact-1",
      });
      await tick(28_000);
      expect(shown()).toContain(notCounted);
      await tick(3_000);
      expect(shown()).not.toContain(notCounted);
      expect(screen.getAllByTestId("verification-result")).toHaveLength(2);
    })
  ));

test("an opened list of earlier results sends no read while another tab is shown", () =>
  inABrowser(() =>
    onFakeClock(async () => {
      const newest = result();
      const older = result({ created_at: "2026-10-19T10:00:00Z", id: "older-result" });
      const unread = { ci_unread: true };
      const { getIssueResults, show, view } = renderTab(
        verification,
        [{ ...check("c1", [newest], unread), result_count: 2 }],
        [check("c1", [newest, older], unread)]
      );
      restore = () => {
        getIssueResults.mockRestore();
        view.unmount();
      };
      const shown = () => view.container.textContent ?? "";
      await onRealTurns(() => shown().includes("Show 1 earlier result"), "the kept result");
      await userOnFakeClock().click(screen.getByRole("button", { name: "Show 1 earlier result" }));
      await onRealTurns(
        () => screen.queryAllByTestId("verification-result").length === 2,
        "the opened list"
      );

      const read = getIssueResults.mock.calls.length;
      show(false);
      await tick(10 * 60_000);
      expect(getIssueResults).toHaveBeenCalledTimes(read);

      show(true);
      await onRealTurns(
        () => getIssueResults.mock.calls.slice(read).some(([, query]) => query?.check === "c1"),
        "a read of the list once the tab is shown again"
      );
    })
  ));

test("each check reads the server's answer over every result of it", async () => {
  const { getIssueResults, view } = renderTab(verification, [
    check("c-yes", [result()]),
    check("c-no", [result({ failed: 1, id: "result-2", verdict: "fail" })], {
      pass_stands: { answer: "no" },
    }),
    check("c-unknown", [result({ id: "result-3" })], {
      compared_nothing: "repository_unreadable",
      compared_with: [],
      pass_stands: { answer: "unknown" },
    }),
    check("c-none", [], { pass_stands: { answer: "no" } }),
  ]);
  restore = () => {
    getIssueResults.mockRestore();
    view.unmount();
  };

  await screen.findByTestId("verification-checks");
  expect(
    screen.getAllByTestId("verification-check").map((row) => row.getAttribute("data-pass-stands"))
  ).toEqual(["yes", "no", "unknown", "no"]);
  expect(
    screen.getAllByTestId("verification-check-pass-stands").map((pill) => pill.textContent)
  ).toEqual([
    "A pass stands",
    "No pass stands",
    "Dispatch cannot say whether a pass stands",
    "No pass stands",
  ]);
  expect(screen.getAllByTestId("verification-check-roles").map((row) => row.textContent)).toEqual([
    "from tester",
  ]);
  expect(screen.getByTestId("verification-check-no-results").textContent).toBe(
    "No result recorded against this check."
  );
});

test("a check whose newest result failed still reads the pass that stands", async () => {
  const { getIssueResults, view } = renderTab(verification, [
    check("c1", [
      result({
        commit_sha: otherCommit,
        commit_stands: { answer: "other_commit" },
        failed: 2,
        id: "result-new",
        role: "reviewer",
        verdict: "fail",
      }),
      result({ id: "result-old" }),
    ]),
  ]);
  restore = () => {
    getIssueResults.mockRestore();
    view.unmount();
  };

  await screen.findByTestId("verification-checks");
  expect(screen.getByTestId("verification-check-pass-stands").textContent).toBe("A pass stands");
  expect(screen.getByTestId("verification-check-roles").textContent).toBe("from tester");
  const rows = screen.getAllByTestId("verification-result");
  expect(
    rows.map((row) => within(row).getByTestId("verification-result-role").textContent)
  ).toEqual(["reviewer", "tester"]);
  expect(
    rows.map((row) => within(row).getByTestId("verification-result-verdict").textContent)
  ).toEqual(["Fail", "Pass"]);
});

test("each open head has a row in the words of the command, and the merged ones one count", async () => {
  const second: CheckBasis = { commit: otherCommit, kind: "pull_request", pull_request: 8 };
  const third: CheckBasis = { commit: "c".repeat(40), kind: "pull_request", pull_request: 9 };
  const merged: CheckBasis = {
    commit: "f".repeat(40),
    kind: "pull_request",
    merged: true,
    pull_request: 5,
  };
  const { getIssueResults, view } = renderTab(verification, [
    check(
      "c1",
      [result({ id: "result-pass" }), result({ id: "result-none", role: "", session: "ses-none" })],
      {
        compared_with: [head, second, third, merged],
        pass_stands: {
          answer: "no",
          subjects: [
            { answer: "yes", basis: head, results: ["result-pass"], roles: ["tester"] },
            { answer: "no", basis: second, reason: "no_result" },
            { answer: "yes", basis: third, no_role: true, results: ["result-none"] },
          ],
        },
      }
    ),
  ]);
  restore = () => {
    getIssueResults.mockRestore();
    view.unmount();
  };

  await screen.findByTestId("verification-checks");
  expect(screen.getByTestId("verification-check-pass-stands").textContent).toBe("No pass stands");
  expect(screen.getAllByTestId("verification-check-head").map((row) => row.textContent)).toEqual([
    `#7 at ${commit}: yes, from tester. Pass result-pass decides it.`,
    `#8 at ${otherCommit}: no, as it holds no result.`,
    `#9 at ${"c".repeat(40)}: yes, from a session with no role of the issue. Pass result-none decides it.`,
  ]);
  expect(screen.getByTestId("verification-check-merged").textContent).toBe(
    "The 1 merged pull request decides nothing while one is open."
  );
});

test("a pass of a session with no role reads as such, beside the roles and alone", async () => {
  const { getIssueResults, view } = renderTab(verification, [
    check(
      "c-both",
      [result({ id: "result-1", role: "", session: "ses-none" }), result({ id: "result-2" })],
      {
        pass_stands: { answer: "yes", no_role: true, roles: ["tester"] },
      }
    ),
    check(
      "c-alone",
      [result({ id: "result-3", issue_key: "CORE-9", role: "", session: "ses-none" })],
      { pass_stands: { answer: "yes", no_role: true } }
    ),
  ]);
  restore = () => {
    getIssueResults.mockRestore();
    view.unmount();
  };

  await screen.findByTestId("verification-checks");
  expect(screen.getAllByTestId("verification-check-roles").map((row) => row.textContent)).toEqual([
    "from tester and from a session with no role of the issue",
    "from a session with no role of the issue",
  ]);
  expect(screen.getAllByTestId("verification-result-role").map((cell) => cell.textContent)).toEqual(
    ["no role of this issue", "tester", "no role of CORE-9"]
  );
});

test("a result says where its commit stands and which words it was recorded against", async () => {
  const { getIssueResults, view } = renderTab(verification, [
    check("c1", [
      result(),
      result({
        check_version: 1,
        check_words_moved: true,
        commit_sha: otherCommit,
        commit_stands: { answer: "other_commit" },
        id: "result-2",
      }),
      result({
        commit_stands: { answer: "unknown", reason: "read_failed" },
        id: "result-3",
      }),
    ]),
  ]);
  restore = () => {
    getIssueResults.mockRestore();
    view.unmount();
  };

  await screen.findByTestId("verification-checks");
  const rows = screen.getAllByTestId("verification-result");
  expect(
    rows.map((row) => within(row).getByTestId("verification-result-commit-stands").textContent)
  ).toEqual([
    `At the head of pull request 7 ${commit}`,
    "At another commit",
    "Not known. A read Dispatch made did not answer.",
  ]);
  expect(
    rows.map((row) => within(row).getByTestId("verification-result-check-words").textContent)
  ).toEqual([
    "This check's words (version 2)",
    "An older wording of this check (version 1, the check is at 2)",
    "This check's words (version 2)",
  ]);
  expect(
    rows.map((row) => within(row).getByTestId("verification-result-commit").textContent)
  ).toEqual([commit, otherCommit, commit]);
});

test("a retracted result shows as retracted with its reason", async () => {
  const { getIssueResults, view } = renderTab(verification, [
    check(
      "c1",
      [
        result({
          retracted: {
            actor: { id: "alice", kind: "user" },
            created_at: "2026-10-21T10:00:00Z",
            reason: "The run was against the wrong branch.",
          },
        }),
      ],
      { pass_stands: { answer: "no" } }
    ),
  ]);
  restore = () => {
    getIssueResults.mockRestore();
    view.unmount();
  };

  const row = await screen.findByTestId("verification-result");
  expect(within(row).getByTestId("verification-result-retracted").textContent).toBe("Retracted");
  expect(within(row).getByTestId("verification-result-retraction").textContent).toContain(
    "Retracted: The run was against the wrong branch."
  );
  expect(within(row).getByTestId("verification-result-verdict").textContent).toBe("Pass");
  expect(screen.getByTestId("verification-check-pass-stands").textContent).toBe("No pass stands");
});

test("a check names what the server compared its results with", async () => {
  const { getIssueResults, view } = renderTab(verification, [
    check("c-branch", [result()], {
      compared_with: [
        { branch: "main", kind: "branch" },
        {
          commit,
          kind: "pull_request",
          learned_at: { at: "2026-10-20T09:00:00Z", kind: "read_at" },
          pull_request: 7,
        },
      ],
    }),
    check("c-nothing", [result({ id: "result-2" })], {
      compared_nothing: "no_pull_request_or_branch",
      compared_with: [],
      pass_stands: { answer: "no" },
    }),
  ]);
  restore = () => {
    getIssueResults.mockRestore();
    view.unmount();
  };

  await screen.findByTestId("verification-checks");
  const compared = screen
    .getAllByTestId("verification-check-compared-with")
    .map((row) => row.textContent);
  expect(compared[0]).toContain(`branch main, the head of pull request 7 ${commit}`);
  expect(compared[0]).toContain("Dispatch read it");
  expect(compared[1]).toBe("This issue holds no pull request and no branch.");
});

test("a check no pull request applies to says why, and a scoped check names its branches", async () => {
  const branches = ["legion/ACME-1-p1", "legion/ACME-1-p2"];
  const { getIssueResults, view } = renderTab(verification, [
    check("c-unscoped", [], {
      compared_nothing: "no_pull_request_on_branches",
      compared_with: [],
      pass_stands: { answer: "no", reason: "no_pull_request_on_branches" },
    }),
    check("c-missing-head", [], {
      branches,
      compared_nothing: "no_pull_request_on_branches",
      compared_with: [],
      pass_stands: { answer: "no", reason: "no_pull_request_on_branches" },
    }),
  ]);
  restore = () => {
    getIssueResults.mockRestore();
    view.unmount();
  };
  await screen.findByTestId("verification-checks");
  const [unscoped, scoped] = screen
    .getAllByTestId("verification-check")
    .map((card) => within(card));
  if (unscoped === undefined || scoped === undefined) {
    throw new Error("Expected both verification checks to render");
  }
  expect(unscoped.getByTestId("verification-check-compared-with").textContent).toBe(
    "No pull request of the issue is on a branch the check applies to."
  );
  expect(unscoped.queryByTestId("verification-check-branches")).toBeNull();
  const branchesFact = scoped.getByTestId("verification-check-branches").textContent;
  for (const branch of branches) {
    expect(branchesFact).toContain(branch);
  }
});

test("an after-merge check with no default-branch merge says so", async () => {
  const { getIssueResults, view } = renderTab(verification, [
    check("c-unmerged", [], {
      when: "after_merge",
      compared_nothing: "not_merged",
      compared_with: [],
      pass_stands: { answer: "no", reason: "no_result" },
    }),
  ]);
  restore = () => {
    getIssueResults.mockRestore();
    view.unmount();
  };
  await screen.findByTestId("verification-checks");
  expect(screen.getByTestId("verification-check-compared-with").textContent).toBe(
    "Dispatch knows of no merge into a default branch."
  );
});

test("a check Dispatch read no repository for, holding no GitHub reader, says so", async () => {
  const { getIssueResults, view } = renderTab(verification, [
    check(
      "c-no-reader",
      [
        result({
          commit_stands: { answer: "unknown", reason: "no_github_reader" },
          id: "result-1",
        }),
      ],
      {
        compared_nothing: "no_github_reader",
        compared_with: [],
        pass_stands: { answer: "unknown" },
      }
    ),
    check(
      "c-stored-head",
      [
        result({
          check_block_id: "c-stored-head",
          commit_sha: otherCommit,
          commit_stands: { answer: "unknown", reason: "no_github_reader", repo: "acme/tools" },
          id: "result-2",
        }),
      ],
      { pass_stands: { answer: "unknown" } }
    ),
  ]);
  restore = () => {
    getIssueResults.mockRestore();
    view.unmount();
  };
  await screen.findByTestId("verification-checks");
  expect(screen.getAllByTestId("verification-check-compared-with")[0].textContent).toBe(
    "Dispatch has no GitHub reader configured, so it read no repository."
  );
  expect(
    screen.getAllByTestId("verification-result-commit-stands").map((field) => field.textContent)
  ).toEqual([
    "Not known. Dispatch has no GitHub reader configured, so it read no repository.",
    "Not known. Dispatch has no GitHub reader configured, so it could not read acme/tools.",
  ]);
});

test("a basis in a linked repository names that repository", async () => {
  const linkedHead: CheckBasis = {
    commit,
    kind: "pull_request",
    pull_request: 7,
    repo: "acme/tools",
  };
  const { getIssueResults, view } = renderTab(verification, [
    check("c-linked", [result({ commit_stands: { answer: "at_basis", basis: linkedHead } })], {
      compared_with: [{ commit: otherCommit, kind: "pull_request", pull_request: 7 }, linkedHead],
    }),
    check(
      "c-branch",
      [
        result({
          commit_stands: {
            answer: "at_basis",
            basis: { branch: "main", kind: "branch", repo: "acme/tools" },
          },
          id: "result-2",
        }),
      ],
      { compared_with: [{ branch: "main", kind: "branch" }], when: "after_merge" }
    ),
  ]);
  restore = () => {
    getIssueResults.mockRestore();
    view.unmount();
  };

  await screen.findByTestId("verification-checks");
  const compared = screen
    .getAllByTestId("verification-check-compared-with")
    .map((row) => row.textContent);
  expect(compared[0]).toContain(
    `the head of pull request 7 ${otherCommit}, the head of acme/tools#7 ${commit}`
  );
  expect(compared[1]).toBe("branch main");
  const stands = screen
    .getAllByTestId("verification-result-commit-stands")
    .map((field) => field.textContent);
  expect(stands).toEqual([`At the head of acme/tools#7 ${commit}`, "At branch main of acme/tools"]);
});

test("a merged pull request basis names its commit as the final head of a merged pull request", async () => {
  const linkedCommit = "fedcba9876543210fedcba9876543210fedcba98";
  const mergedHead: CheckBasis = {
    commit,
    kind: "pull_request",
    merged: true,
    pull_request: 7,
  };
  const linkedMergedHead: CheckBasis = {
    commit: linkedCommit,
    kind: "pull_request",
    merged: true,
    pull_request: 9,
    repo: "acme/tools",
  };
  const openHead: CheckBasis = {
    commit: otherCommit,
    kind: "pull_request",
    pull_request: 8,
  };
  const { getIssueResults, view } = renderTab(verification, [
    check(
      "c-merged",
      [
        result({ commit_stands: { answer: "at_basis", basis: mergedHead }, id: "result-merged" }),
        result({
          commit_sha: linkedCommit,
          commit_stands: { answer: "at_basis", basis: linkedMergedHead },
          id: "result-linked-merged",
        }),
        result({
          commit_sha: otherCommit,
          commit_stands: { answer: "at_basis", basis: openHead },
          id: "result-open",
        }),
      ],
      { compared_with: [openHead, mergedHead, linkedMergedHead] }
    ),
  ]);
  restore = () => {
    getIssueResults.mockRestore();
    view.unmount();
  };

  await screen.findByTestId("verification-checks");
  expect(screen.getByTestId("verification-check-compared-with").textContent).toBe(
    `the head of pull request 8 ${otherCommit}, the final head of merged pull request 7 ${commit}, the final head of merged acme/tools#9 ${linkedCommit}`
  );
  const stands = screen
    .getAllByTestId("verification-result-commit-stands")
    .map((field) => field.textContent);
  expect(stands).toEqual([
    `At the final head of merged pull request 7 ${commit}`,
    `At the final head of merged acme/tools#9 ${linkedCommit}`,
    `At the head of pull request 8 ${otherCommit}`,
  ]);
});

test("a linked result's other_commit and unknown answers name that repository", async () => {
  const { getIssueResults, view } = renderTab(verification, [
    check("c1", [
      result({ commit_stands: { answer: "other_commit", repo: "acme/tools" }, id: "result-1" }),
      result({
        commit_stands: { answer: "unknown", reason: "repository_unreadable", repo: "acme/tools" },
        id: "result-2",
      }),
      result({
        commit_stands: { answer: "unknown", reason: "read_failed", repo: "acme/tools" },
        id: "result-3",
      }),
      result({
        commit_stands: { answer: "unknown", reason: "repository_unreadable" },
        id: "result-4",
      }),
    ]),
  ]);
  restore = () => {
    getIssueResults.mockRestore();
    view.unmount();
  };

  await screen.findByTestId("verification-checks");
  expect(
    screen.getAllByTestId("verification-result-commit-stands").map((field) => field.textContent)
  ).toEqual([
    "At another commit of acme/tools",
    "Not known. Dispatch cannot read acme/tools.",
    "Not known. A read Dispatch made of acme/tools did not answer.",
    "Not known. Dispatch cannot read the repository.",
  ]);
});

test("a reason the tab has no words for shows as the reason's own code, with its repository", async () => {
  const later = "rate_limited" as NonNullable<ResultCommitStands["reason"]>;
  const { getIssueResults, view } = renderTab(verification, [
    check("c1", [
      result({
        commit_stands: { answer: "unknown", reason: later, repo: "acme/tools" },
        id: "result-1",
      }),
      result({ commit_stands: { answer: "unknown", reason: later }, id: "result-2" }),
    ]),
    check("c-nothing", [], {
      compared_nothing: later,
      compared_with: [],
      pass_stands: { answer: "unknown" },
    }),
  ]);
  restore = () => {
    getIssueResults.mockRestore();
    view.unmount();
  };

  await screen.findByTestId("verification-checks");
  expect(
    screen.getAllByTestId("verification-result-commit-stands").map((field) => field.textContent)
  ).toEqual(["Not known. rate_limited (acme/tools)", "Not known. rate_limited"]);
  expect(
    screen.getAllByTestId("verification-check-compared-with").map((row) => row.textContent)
  ).toEqual([`the head of pull request 7 ${commit}`, "rate_limited"]);
});

test("a result shows how it ran, what was seen, its counts, its role and its screenshots", async () => {
  const { getIssueResults, view } = renderTab(verification, [
    check("c1", [
      result({
        excluded: 2,
        failed: 3,
        screenshots: ["dispatch://CORE-1/artifact/shot-png"],
        skipped: 1,
        verdict: "fail",
      }),
    ]),
  ]);
  restore = () => {
    getIssueResults.mockRestore();
    view.unmount();
  };

  const row = await screen.findByTestId("verification-result");
  const field = (name: string) =>
    within(row).getByTestId(`verification-result-${name}`).textContent;
  expect(field("verdict")).toBe("Fail");
  expect(field("role")).toBe("tester");
  expect(field("surface")).toBe("cli");
  expect(field("run")).toBe("bun test web/src");
  expect(field("observed")).toBe("41 passed, 0 failed");
  expect(field("commit")).toBe(commit);
  expect(field("negative-control")).toBe("Removed the panel and the check failed.");
  expect([field("failed"), field("skipped"), field("excluded")]).toEqual(["3", "1", "2"]);
  expect(within(row).getByTestId("verification-result-screenshot").getAttribute("href")).toBe(
    "/issues/CORE-1/artifacts/shot-png"
  );
  expect(within(row).queryByTestId("verification-result-retracted")).toBeNull();
});

test("a result's screenshot on the one page is drawn as its picture, in a frame whose height does not wait for the picture", async () => {
  const shot = "dispatch://CORE-1/artifact/shot-png";
  const getIssueSummary = spyOn(api, "getIssueSummary").mockResolvedValue(
    issueSummary([pictureDocument("shot-png")])
  );
  const onePage = renderTab(
    verification,
    [check("c1", [result({ screenshots: [shot] })])],
    [],
    undefined,
    ONE_PAGE
  );
  restore = () => {
    getIssueSummary.mockRestore();
    onePage.getIssueResults.mockRestore();
    onePage.view.unmount();
    onePage.client.clear();
  };
  const drawn = await screen.findByTestId("verification-result-picture");
  await waitFor(() =>
    expect(
      drawn.querySelector("img"),
      "the one page draws no picture of the screenshot"
    ).not.toBeNull()
  );
  expect(drawn.querySelector("img")?.getAttribute("alt")).toStartWith("Screenshot ");
  expect(
    drawn.firstElementChild?.className.split(" "),
    "the picture's frame has no height of its own, so the page moves when the picture loads"
  ).toContain("h-48");
  expect(screen.queryByTestId("verification-result-screenshot")).toBeNull();
});

test("a result that counts for nothing says why, and a result that counts says nothing of it", async () => {
  const reason = "it was recorded before the current deploy of the program this check reads";
  const { getIssueResults, view } = renderTab(verification, [
    check("c1", [
      result({ id: "result-counts" }),
      result({ id: "result-stale", not_counted: reason }),
    ]),
  ]);
  restore = () => {
    getIssueResults.mockRestore();
    view.unmount();
  };

  const [counted, stale] = await screen.findAllByTestId("verification-result");
  expect(
    within(stale as HTMLElement).getByTestId("verification-result-not-counted").textContent
  ).toBe(`It counts for nothing: ${reason}`);
  expect(
    within(counted as HTMLElement).queryByTestId("verification-result-not-counted")
  ).toBeNull();
  expect(counted?.textContent).not.toContain("It counts for nothing");
});

test("a result with no reading says it carries none", async () => {
  const { getIssueResults, view } = renderTab(verification, [
    check("c1", [result({ observed: "" })]),
  ]);
  restore = () => {
    getIssueResults.mockRestore();
    view.unmount();
  };

  const row = await screen.findByTestId("verification-result");
  expect(within(row).getByTestId("verification-result-observed").textContent).toBe(
    "This result carries no reading."
  );
});

test("a check CI proves names its run and draws the result derived from it", async () => {
  const { getIssueResults, view } = renderTab(verification, [
    ciCheck(
      "c-ci",
      {
        case: "success",
        detail: `CI run contracts concluded success at ${commit}, the head of acme/widgets#7.`,
        line: `- Check c-ci (before_merge): pass at ${commit}, from CI run contracts. Check c-ci`,
        run: "contracts",
        state: "pass",
      },
      [ciResult()]
    ),
  ]);
  restore = () => {
    getIssueResults.mockRestore();
    view.unmount();
  };

  const card = await screen.findByTestId("verification-check");
  expect(within(card).getByTestId("verification-check-ci").textContent).toBe("contracts");
  expect(within(card).getByTestId("verification-check-roles").textContent).toBe("from ci");
  const row = within(card).getByTestId("verification-result");
  const field = (name: string) =>
    within(row).getByTestId(`verification-result-${name}`).textContent;
  expect(field("role")).toBe("ci");
  expect(field("verdict")).toBe("Pass");
  expect(field("commit-stands")).toBe(`At the head of pull request 7 ${commit}`);
  expect(field("run")).toBe("contracts");
  expect(field("observed")).toBe(
    "conclusion: success\ncontracts passed\nhttps://github.com/acme/widgets/runs/9001"
  );
  expect(field("commit")).toBe(commit);
  expect(within(card).queryByTestId("verification-check-ci-unproved")).toBeNull();
});

test("a check CI proves with no derived result shows why its run proved nothing", async () => {
  const detail = `CI run contracts concluded skipped at ${commit}, the head of acme/widgets#7, which proves nothing.`;
  const { getIssueResults, view } = renderTab(verification, [
    ciCheck(
      "c-skipped",
      {
        case: "skipped",
        detail,
        line: "- Check c-skipped (before_merge): CI run contracts has no result (skipped)",
        run: "contracts",
        state: "no_result",
      },
      []
    ),
  ]);
  restore = () => {
    getIssueResults.mockRestore();
    view.unmount();
  };

  const card = await screen.findByTestId("verification-check");
  expect(within(card).getByTestId("verification-check-ci").textContent).toBe("contracts");
  expect(within(card).getByTestId("verification-check-ci-unproved").textContent).toBe(detail);
  expect(within(card).queryByTestId("verification-check-no-results")).toBeNull();
  expect(within(card).queryByTestId("verification-result")).toBeNull();
});

test("a check CI proves whose read derived nothing says why beside a result derived at another head", async () => {
  const eight: CheckBasis = { commit: otherCommit, kind: "pull_request", pull_request: 8 };
  const detail = `CI run contracts is in_progress at ${otherCommit}, the head of acme/widgets#8, and has not concluded.`;
  const { getIssueResults, view } = renderTab(verification, [
    check("c-first", [result({ ...ciResult(), id: "ci-run:701" })], {
      ci: {
        case: "not_completed",
        commit: otherCommit,
        detail,
        line: "- Check c-first (before_merge): CI run contracts has no result (not_completed)",
        repo: "acme/widgets",
        run: "contracts",
        state: "no_result",
      },
      ci_check: "contracts",
      compared_with: [head, eight],
      pass_stands: {
        answer: "no",
        subjects: [
          { answer: "yes", basis: head, results: ["ci-run:701"], roles: ["ci"] },
          { answer: "no", basis: eight, reason: "no_result" },
        ],
      },
      run: "",
    }),
    check(
      "c-second",
      [
        result({
          ...ciResult(),
          commit_sha: otherCommit,
          commit_stands: { answer: "at_basis", basis: eight },
          id: "ci-run:802",
        }),
      ],
      {
        ci: {
          case: "success",
          commit: otherCommit,
          detail: `CI run contracts concluded success at ${otherCommit}, the head of acme/widgets#8.`,
          line: `- Check c-second (before_merge): pass at ${otherCommit}, from CI run contracts. Check c-second`,
          repo: "acme/widgets",
          result: "ci-run:802",
          run: "contracts",
          state: "pass",
        },
        ci_check: "contracts",
        compared_with: [head, eight],
        pass_stands: {
          answer: "no",
          subjects: [
            { answer: "no", basis: head, reason: "no_result" },
            { answer: "yes", basis: eight, results: ["ci-run:802"], roles: ["ci"] },
          ],
        },
        run: "",
      }
    ),
  ]);
  restore = () => {
    getIssueResults.mockRestore();
    view.unmount();
  };

  const [first, second] = await screen.findAllByTestId("verification-check");
  const firstCard = within(first as HTMLElement);
  const secondCard = within(second as HTMLElement);
  expect(firstCard.getByTestId("verification-check-ci-unproved").textContent).toBe(detail);
  expect(firstCard.getByTestId("verification-result-commit").textContent).toBe(commit);
  expect(secondCard.queryByTestId("verification-check-ci-unproved")).toBeNull();
  expect(secondCard.getByTestId("verification-result-commit").textContent).toBe(otherCommit);
});

test("a check the server gives no ci reads as an ordinary check", async () => {
  const { getIssueResults, view } = renderTab(verification, [
    check("c-recorded", [result()], { ci_check: "contracts", run: "" }),
    check("c-none", [], { ci_check: "contracts", pass_stands: { answer: "no" }, run: "" }),
  ]);
  restore = () => {
    getIssueResults.mockRestore();
    view.unmount();
  };

  const cards = await screen.findAllByTestId("verification-check");
  expect(screen.queryByTestId("verification-check-ci")).toBeNull();
  expect(within(cards[0] as HTMLElement).getByTestId("verification-result-role").textContent).toBe(
    "tester"
  );
  expect(
    within(cards[1] as HTMLElement).getByTestId("verification-check-no-results").textContent
  ).toBe("No result recorded against this check.");
  expect(screen.queryByTestId("verification-check-ci-unproved")).toBeNull();
});

test("an issue with no Verification document shows the command that makes one", () => {
  const { getIssueResults, view } = renderTab(undefined, []);
  restore = () => {
    getIssueResults.mockRestore();
    view.unmount();
  };

  const empty = screen.getByTestId("verification-empty");
  expect(empty.textContent).toContain("CORE-1 has no Verification document.");
  expect(empty.textContent).toContain("dispatch artifact --issue CORE-1 --name verification.md");
  expect(within(empty).getByTestId("replacing-upload-note")).not.toBeNull();
  expect(getIssueResults).not.toHaveBeenCalled();
});

test("a read of the checks that fails after they were drawn keeps them drawn on the one page and says it could not refresh them, with Retry", async () => {
  const { client, getIssueResults, view } = renderTab(
    verification,
    [check("c1", [result()]), check("c2", [])],
    [],
    undefined,
    ONE_PAGE
  );
  restore = () => {
    getIssueResults.mockRestore();
    view.unmount();
    client.clear();
  };

  await screen.findByTestId("verification-checks");
  getIssueResults.mockRejectedValue(new ApiError(500, { code: "INTERNAL", error: "boom" }));
  await act(() => client.refetchQueries());

  const line = await screen.findByTestId("verification-error");
  expect(getIssueResults).toHaveBeenCalledTimes(2);
  expect(
    screen
      .queryAllByTestId("verification-check")
      .map((row) => row.textContent?.includes("Check c")),
    "the failed read took the drawn checks away"
  ).toEqual([true, true]);
  expect(within(line).getByText("Could not refresh the checks.")).toBeTruthy();
  expect(within(line).getByRole("button", { name: "Retry" })).toBeTruthy();
});

test("a first read of the checks that was refused offers Retry on the one page, which the keyboard presses to read again and land on the first check", async () => {
  const drawn = [check("c1", [result()]), check("c2", [])];
  const { client, getIssueResults, view } = renderTab(
    verification,
    drawn,
    [],
    new ApiError(503, { code: "UNAVAILABLE", error: "down" }),
    ONE_PAGE
  );
  restore = () => {
    disarm();
    getIssueResults.mockRestore();
    view.unmount();
    client.clear();
  };

  const line = await screen.findByTestId("verification-error");
  expect(within(line).getByText("Could not load the checks.")).toBeTruthy();
  expect(screen.queryByTestId("verification-checks")).toBeNull();
  const retry = within(line).getByRole("button", { name: "Retry" });
  const answer = Promise.withResolvers<IssueCheckResults>();
  getIssueResults.mockImplementationOnce(() => answer.promise);

  act(() => retry.focus());
  await userEvent.setup().keyboard("{Enter}");
  await afterFrameAndTasks();
  expect(getIssueResults).toHaveBeenCalledTimes(2);
  expect(retry, "the read Retry sent is not held on Retry").toHaveAttribute(
    "aria-disabled",
    "true"
  );
  expect(document.activeElement, "the read Retry sent took the focus off Retry").toBe(retry);

  await act(async () =>
    answer.resolve({ checks: drawn, issue: "CORE-1", verification_artifact_id: "artifact-1" })
  );
  await afterFrameAndTasks();
  expect(screen.queryByTestId("verification-error")).toBeNull();
  const rows = screen.getAllByTestId("verification-check");
  expect(rows).toHaveLength(2);
  expect(document.activeElement, "the answered read left the focus off the first check").toBe(
    rows[0]
  );
});

test("a check's command on the one page is drawn as code with a control that copies it whole, its when reads as words, and a check CI proves has no copy control", async () => {
  const user = userEvent.setup();
  const writeText = spyOn({ writeText: async (_text: string) => undefined }, "writeText");
  const clipboard = navigator.clipboard;
  Object.defineProperty(navigator, "clipboard", { configurable: true, value: { writeText } });
  const { client, getIssueResults, view } = renderTab(
    verification,
    [
      check("c1", [result()]),
      ciCheck(
        "c-ci",
        {
          case: "success",
          detail: `CI run contracts concluded success at ${commit}, the head of acme/widgets#7.`,
          line: `- Check c-ci (before_merge): pass at ${commit}, from CI run contracts. Check c-ci`,
          run: "contracts",
          state: "pass",
        },
        [ciResult()]
      ),
    ],
    [],
    undefined,
    ONE_PAGE
  );
  restore = () => {
    Object.defineProperty(navigator, "clipboard", { configurable: true, value: clipboard });
    getIssueResults.mockRestore();
    view.unmount();
    client.clear();
  };

  const [manual, ci] = await screen.findAllByTestId("verification-check");
  if (manual === undefined || ci === undefined) throw new Error("the two checks are not drawn");
  const run = within(manual).getByTestId("verification-check-run");
  expect(
    within(run).getByText("bun test web/src").tagName,
    "the one page draws the check's command as other than code"
  ).toBe("CODE");
  expect(
    within(manual).getByTestId("verification-check-when").textContent,
    "the one page draws the check's when as its schema token"
  ).toBe("before the merge");
  await user.click(within(run).getByRole("button", { name: "Copy the command" }));
  await waitFor(() => expect(writeText).toHaveBeenCalledWith("bun test web/src"));
  expect(writeText).toHaveBeenCalledTimes(1);
  expect(
    within(ci).queryByRole("button", { name: "Copy the command" }),
    "a check with no command draws a control that copies one"
  ).toBeNull();
  expect(within(ci).getByTestId("verification-check-run").textContent).toBe("—");
});

test("the one page's tab opened with the focus nowhere lands it on the first check once the checks are read, and a second showing moves nothing", async () => {
  const { client, getIssueResults, show, view } = renderTab(
    verification,
    [check("c1", [result()]), check("c2", [])],
    [],
    undefined,
    ONE_PAGE
  );
  restore = () => {
    getIssueResults.mockRestore();
    view.unmount();
    client.clear();
  };

  const rows = await screen.findAllByTestId("verification-check");
  await afterFrameAndTasks();
  expect(document.activeElement, "the opened tab left the focus off the first check").toBe(rows[0]);
  act(() => rows[0]?.blur());
  show(true);
  await afterFrameAndTasks();
  expect(document.activeElement, "a second showing of the open tab moved the focus").toBe(
    document.body
  );
});

test("the one page's tab shown again lands the focus on the first check from a panel that hid, and leaves it on a control that stands", async () => {
  const stands = document.createElement("button");
  const panel = document.createElement("div");
  const inPanel = document.createElement("button");
  panel.append(inPanel);
  document.body.append(stands, panel);
  const { client, getIssueResults, show, view } = renderTab(
    verification,
    [check("c1", [result()]), check("c2", [])],
    [],
    undefined,
    ONE_PAGE
  );
  restore = () => {
    getIssueResults.mockRestore();
    view.unmount();
    client.clear();
    stands.remove();
    panel.remove();
  };

  await screen.findAllByTestId("verification-check");
  show(false);
  act(() => stands.focus());
  show(true);
  await afterFrameAndTasks();
  expect(document.activeElement, "the shown tab took the focus from a control that stands").toBe(
    stands
  );

  show(false);
  act(() => inPanel.focus());
  panel.hidden = true;
  show(true);
  await afterFrameAndTasks();
  expect(document.activeElement, "the shown tab left the focus in a panel that hid").toBe(
    screen.getAllByTestId("verification-check")[0]
  );
});

function parentOf(children: readonly string[]): IssueDetails {
  return { children: children.map((key) => ({ key })), key: "CORE-1" } as unknown as IssueDetails;
}

function childResults(byIssue: Readonly<Record<string, CheckBlock[] | ApiError>>) {
  return async (issue: string): Promise<IssueCheckResults> => {
    const checks = byIssue[issue] ?? [];
    if (checks instanceof ApiError) throw checks;
    return { checks, issue, verification_artifact_id: checks.length === 0 ? "" : "artifact-1" };
  };
}

function childCheck(issue: string, blockId: string, text: string): CheckBlock {
  return check(blockId, [], {
    issue_key: issue,
    ref: `dispatch://${issue}/artifact/verification-md#b-${blockId}`,
    text,
  });
}

test("a parent on the one page draws each child's checks after its own, under a line that links the child, in its children's order, and a child with no checks draws no line", async () => {
  const own = [check("c1", [result()])];
  const { client, getIssueResults, view } = renderTab(verification, own, [], undefined, ONE_PAGE);
  restore = () => {
    getIssueResults.mockRestore();
    view.unmount();
    client.clear();
  };

  await screen.findByTestId("verification-checks");
  getIssueResults.mockImplementation(
    childResults({
      "CORE-1": own,
      "CORE-2": [childCheck("CORE-2", "k1", "The check of CORE-2")],
      "CORE-3": [
        childCheck("CORE-3", "k1", "The first check of CORE-3"),
        childCheck("CORE-3", "k2", "The second check of CORE-3"),
      ],
      "CORE-4": [],
    })
  );
  act(() =>
    client.setQueryData(issueQuery("CORE-1").queryKey, parentOf(["CORE-3", "CORE-4", "CORE-2"]))
  );

  await waitFor(() => expect(screen.getAllByTestId("verification-child")).toHaveLength(2));
  expect(
    screen
      .getAllByTestId("verification-child-key")
      .map((link) => [link.textContent, link.getAttribute("href")]),
    "the lines do not link each child with checks, in the children's order"
  ).toEqual([
    ["CORE-3", "/issues/CORE-3/verification"],
    ["CORE-2", "/issues/CORE-2/verification"],
  ]);
  const words = [
    "Check c1",
    "The first check of CORE-3",
    "The second check of CORE-3",
    "The check of CORE-2",
  ];
  expect(
    screen
      .getAllByTestId("verification-check")
      .map((row) => words.find((one) => row.textContent?.includes(one))),
    "the checks are not drawn as the issue's own, then each child's under its line"
  ).toEqual(words);
  const [third, second] = screen.getAllByTestId("verification-child");
  expect(within(third as HTMLElement).getAllByTestId("verification-check")).toHaveLength(2);
  expect(within(second as HTMLElement).getAllByTestId("verification-check")).toHaveLength(1);
  expect(getIssueResults.mock.calls.map(([issue]) => issue)).toContain("CORE-4");
});

test("a parent on the one page draws its children's checks only once the document above them has settled", async () => {
  const own = [check("c1", [result()])];
  const { client, getIssueResults, settle, view } = renderTab(
    verification,
    own,
    [],
    undefined,
    ONE_PAGE,
    false
  );
  restore = () => {
    getIssueResults.mockRestore();
    view.unmount();
    client.clear();
  };

  getIssueResults.mockImplementation(
    childResults({ "CORE-1": own, "CORE-2": [childCheck("CORE-2", "k1", "The check of CORE-2")] })
  );
  act(() => client.setQueryData(issueQuery("CORE-1").queryKey, parentOf(["CORE-2"])));
  await waitFor(() =>
    expect(getIssueResults.mock.calls.map(([issue]) => issue)).toContain("CORE-2")
  );
  await waitFor(() => expect(client.isFetching()).toBe(0));
  expect(screen.queryByTestId("verification-checks")).toBeNull();
  expect(
    screen.queryByTestId("verification-child"),
    "drawn before the document settled"
  ).toBeNull();

  act(() => settle());
  expect(screen.getByTestId("verification-checks")).toBeTruthy();
  expect(screen.getByTestId("verification-child").textContent).toContain("The check of CORE-2");
});

test("a parent on the one page with no Verification document draws its children's checks under its empty state, and a child's failed read its line with Retry", async () => {
  const { client, getIssueResults, view } = renderTab(undefined, [], [], undefined, ONE_PAGE);
  restore = () => {
    getIssueResults.mockRestore();
    view.unmount();
    client.clear();
  };

  getIssueResults.mockImplementation(
    childResults({
      "CORE-2": new ApiError(503, { code: "UNAVAILABLE", error: "down" }),
      "CORE-3": [childCheck("CORE-3", "k1", "The check of CORE-3")],
    })
  );
  act(() => client.setQueryData(issueQuery("CORE-1").queryKey, parentOf(["CORE-2", "CORE-3"])));

  await waitFor(() => expect(screen.getAllByTestId("verification-child")).toHaveLength(2));
  expect(screen.getByTestId("verification-empty").textContent).toContain(
    "CORE-1 has no Verification document."
  );
  const [failed, drawn] = screen.getAllByTestId("verification-child");
  expect(within(failed as HTMLElement).getByTestId("verification-child-key").textContent).toBe(
    "CORE-2"
  );
  expect(
    within(failed as HTMLElement).getByText("Could not load the checks of CORE-2.")
  ).toBeTruthy();
  expect(within(failed as HTMLElement).getByRole("button", { name: "Retry" })).toBeTruthy();
  expect(within(drawn as HTMLElement).getByTestId("verification-check").textContent).toContain(
    "The check of CORE-3"
  );
});
