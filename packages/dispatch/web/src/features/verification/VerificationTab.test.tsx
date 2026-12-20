import { afterEach, beforeAll, expect, spyOn, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, screen, within } from "@testing-library/react";
import { MemoryRouter } from "react-router-dom";

import { api } from "../../api/client";
import type {
  Artifact,
  CheckBasis,
  CheckBlock,
  CheckResult,
  ResultCommitStands,
} from "../../api/types";
import { successText } from "../../theme/classes";
import { dangerText, textMutedOnSurfaceMuted } from "../../theme/shell-classes";
import { NO_PULL_REQUEST_ON_BRANCHES_REASON, NOT_YET_DUE_REASON } from "../issue-page/check-facts";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { VerificationTab } from "./VerificationTab";

// The rows draw through the shared renderer, whose Markdown engine loads lazily, and they run in
// random order, so the file loads the engine before its first row, whichever row that is.
beforeAll(async () => {
  await warmMarkdownRenderer();
});

const commit = "0123456789abcdef0123456789abcdef01234567";
const otherCommit = "89abcdef0123456789abcdef0123456789abcdef";

/** The head of the pull request the server compared the results with, which is the commit the
 *  results below were recorded at. */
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

/** A check CI proves, as the server answers one: `ci_check` names the CI run, it carries no `run`
 *  of its own, and `ci` is what the server read of that run at the issue's pull request head.
 *  The server gives `ci` only to such a check, and its one result, where it has one, is the one
 *  derived from that run (`ciResult`). */
function ciCheck(blockId: string, ci: NonNullable<CheckBlock["ci"]>, results: CheckResult[]) {
  return check(blockId, results, {
    ci,
    ci_check: ci.run,
    pass_stands: results.length === 0 ? { answer: "no" } : { answer: "yes", roles: ["ci"] },
    run: "",
  });
}

/** The result the server derives from a CI run that concluded success: its role is `ci`, its run
 *  the CI run's name, and what it observed the run's conclusion, output and address. */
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

function renderTab(artifact: Artifact | undefined, checks: CheckBlock[]) {
  const getIssueResults = spyOn(api, "getIssueResults").mockResolvedValue({
    checks,
    issue: "CORE-1",
    verification_artifact_id: artifact?.id ?? "",
  });
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const view = render(
    <MemoryRouter>
      <QueryClientProvider client={client}>
        <VerificationTab artifact={artifact} issueKey="CORE-1" />
      </QueryClientProvider>
    </MemoryRouter>
  );
  return { getIssueResults, view };
}

let restore: (() => void) | undefined;
afterEach(() => {
  restore?.();
  restore = undefined;
});

// The gate's question for each check, which the server answers over every result of it: a
// pass stands, no pass stands, or Dispatch could not read the repository to say.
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
  // Only a check whose pass stands names the roles it stands from.
  expect(screen.getAllByTestId("verification-check-roles").map((row) => row.textContent)).toEqual([
    "from tester",
  ]);
  // The check with no result says so where its results would be.
  expect(screen.getByTestId("verification-check-no-results").textContent).toBe(
    "No result recorded against this check."
  );
});

// No state of a check is read from its newest result alone. The newest result of this check is a
// fail at a commit the head has moved past, and the pass at the head stands, so the check reads
// that a pass stands and names the role whose pass it is.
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
  // Both results are drawn, in the order the server served them, each with its own role.
  const rows = screen.getAllByTestId("verification-result");
  expect(
    rows.map((row) => within(row).getByTestId("verification-result-role").textContent)
  ).toEqual(["reviewer", "tester"]);
  expect(
    rows.map((row) => within(row).getByTestId("verification-result-verdict").textContent)
  ).toEqual(["Fail", "Pass"]);
});

// One row for each head a pass of the check must stand at, under the pill, in the words
// `dispatch results` prints on the line of that head; then the one line that counts the merged
// pull requests, which decide nothing while one is open. The pill keeps the whole check's answer.
// One of the heads stands on a pass of a session that held no role of the issue: the row names
// that session in the words `A pass stands: yes` names it in, since both come from one list
// (`passFromWords`), and never as a blank role.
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

// A session that holds no role of the issue it recorded on records its result with no role, and
// the server names its pass in no_role, never as a role named "": the check line adds a session
// with no role to the roles the pass stands from, in the words the head rows and `dispatch
// results` use (passFromWords), and the result's role cell says it holds none, naming the issue
// it recorded on where that is not this one.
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

// The two facts of R4, kept apart: where the result's commit stands, and whether the check's
// words moved after it was recorded, with both versions as the reader's handles.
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
  // The commit itself is whole: 40 characters, never cut.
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
  // The result itself is unchanged: it still says it passed, at the commit it ran at.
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
  // A head carries when Dispatch learned it, so a comparison older than a push reads as one.
  expect(compared[0]).toContain("Dispatch read it");
  // A check that compared with nothing says why instead of showing a blank.
  expect(compared[1]).toBe("This issue holds no pull request and no branch.");
});

test("a deferred check reads as not yet due, and a scoped check names its branches", async () => {
  const branches = ["legion/ACME-1-p1", "legion/ACME-1-p2"];
  const { getIssueResults, view } = renderTab(verification, [
    check("c-deferred", [], {
      compared_nothing: "not_yet_due",
      compared_with: [],
      pass_stands: { answer: "no", reason: "not_yet_due" },
    }),
    check("c-missing-head", [], {
      branches,
      compared_nothing: "no_pull_request_on_branches",
      compared_with: [],
      pass_stands: { answer: "no", reason: "no_pull_request_on_branches" },
    }),
    check("c-no-result", [], { pass_stands: { answer: "no" } }),
  ]);
  restore = () => {
    getIssueResults.mockRestore();
    view.unmount();
  };
  await screen.findByTestId("verification-checks");
  const [deferred, missingHead, noResult] = screen
    .getAllByTestId("verification-check")
    .map((card) => within(card));
  if (deferred === undefined || missingHead === undefined || noResult === undefined) {
    throw new Error("Expected all three verification checks to render");
  }
  const deferredPill = deferred.getByTestId("verification-check-pass-stands");
  const controlPill = noResult.getByTestId("verification-check-pass-stands");
  expect(deferredPill.className).toContain(textMutedOnSurfaceMuted);
  expect(deferredPill.className).not.toContain(dangerText);
  expect(deferredPill.textContent).not.toBe(controlPill.textContent);
  expect(controlPill.className).toContain(dangerText);
  expect(deferred.getByTestId("verification-check-compared-with").textContent).toBe(
    NOT_YET_DUE_REASON
  );
  expect(deferred.queryByTestId("verification-check-branches")).toBeNull();
  const branchesFact = missingHead.getByTestId("verification-check-branches").textContent;
  for (const branch of branches) {
    expect(branchesFact).toContain(branch);
  }
  expect(missingHead.getByTestId("verification-check-compared-with").textContent).toBe(
    NO_PULL_REQUEST_ON_BRANCHES_REASON
  );
});

test("a check whose work has not merged says so", async () => {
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
    "The work has no merge that Dispatch knows."
  );
});

// A basis in a repository the issue links a pull request in and does not resolve to carries that
// repository, so the tab names it: the linked pull request as GitHub names it, owner/repo#7, and a
// branch of that repository as branch main of owner/repo, beside the issue's own repository's pull
// request and branch of the same number and name, which name none.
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

// A `pull_request` basis with `merged: true` names the commit as the final head of a merged pull
// request, of the issue's own repository or a linked one, both in the check's Compared with list
// and on a result that stands at it, while an open pull request's head beside it reads as the head
// of pull request 8.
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

// A result whose commit is taken to be of a linked repository is decided by that repository, and
// the server names it in commit_stands.repo, so the tab says which repository Dispatch could not
// read, or whose commit the result is at, rather than reading as the issue's own repository. An
// answer that names no repository reads as it always did.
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

// A reason is the server's to add, so a newer Dispatch can give one this build has no words for.
// The tab then shows that reason by its own code, for a result's commit and for a check that
// compared with nothing alike, rather than showing "undefined" or a blank, or failing to draw;
// and where the server names the repository the answer is about, the repository in parentheses
// beside it, as a reason the tab words names it.
//
// The negative control is the code alone, which shows "Not known. rate_limited" for the result
// whose answer names acme/tools.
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

// A reading recorded before the current deploy of the program its check reads counts for
// nothing, and the server says why in not_counted: the result's entry ends with that reason as
// served. A result that counts carries no not_counted and shows no such line (the control).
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

// The reading is the record this page exists for, so a result that carries none says so
// rather than drawing a blank.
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

// A check CI proves names the CI run that proves it, and the result the server derives from that
// run is drawn as a recorded one is: its role, its verdict, where its commit stands, the run, what
// it observed and its commit.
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

// A check CI proves whose run proved nothing holds no result at all, and in place of the sentence
// an ordinary check shows, it shows the server's own sentence saying why.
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

// Two open pull requests, #7 and #8. A check's `ci` is the read of #8, the open one of the highest
// number, and `ci.result` names the result that read derived, the only result of it. Catches: the
// tab reading any derived result as the read's own, so c-first, whose read of #8 derived nothing
// while the run at #7 derived a pass, hides why #8's run derived none, where `dispatch results
// --issue` heads the check with "no result: <detail>". The control, c-second: the read of #8 names
// the pass it derived, which the check holds, and the tab says nothing of why.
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

// A block that carries `ci_check` and also holds a recorded result is no check CI proves, so the
// server gives it no `ci`: it reads as the ordinary check it is, with no CI check fact.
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

/** The Bazel target the target checks below select. */
const target = "//example:checks_test";

/** The job that reported the deciding target report: GitHub's address of a job names its
 *  workflow run (9001) and its check run (77). */
const jobUrl = "https://github.com/acme/widgets/actions/runs/9001/job/77";

/** A check a Bazel target proves, as the server answers one: `ci_target` names the target, it
 *  carries no `run` of its own, and `ci` is the read of the target's reports at the head
 *  `commit`, a pass unless `ci` says otherwise. */
function targetCheck(
  blockId: string,
  ci: Partial<NonNullable<CheckBlock["ci"]>>,
  results: CheckResult[],
  overrides: Partial<CheckBlock> = {}
) {
  return check(blockId, results, {
    ci: {
      case: "target_pass",
      commit,
      detail: "The target passed from its Bazel records.",
      line: "",
      run: target,
      state: "pass",
      target,
      ...ci,
    },
    ci_target: target,
    pass_stands: { answer: "yes", roles: ["ci"] },
    run: "",
    ...overrides,
  });
}

/** The label a fact of a check draws beside its value. */
function factLabel(value: HTMLElement): string | null | undefined {
  return value.previousElementSibling?.textContent;
}

// A target check names its target under "Bazel target", in place of a CI job's name under "CI
// check": the case, the configuration the check names, how CI got the records, and the job that
// reported, whose address names its run and check run. The control: a job check keeps its label.
test("target checks name their Bazel target, its case, configuration, execution kinds and job", async () => {
  const executions = [
    ["executed"],
    ["reused-local"],
    ["reused-remote"],
    ["executed", "reused-remote"],
  ];
  const { getIssueResults, view } = renderTab(verification, [
    ...executions.map((execution, index) =>
      targetCheck(
        `target-${index}`,
        {
          check_run_id: 77,
          execution,
          job_name: "unit-tests / test",
          job_url: jobUrl,
          result: `ci-run:target:${index}`,
          run_id: 9001,
          test: "TestA/sub",
        },
        [result({ id: `ci-run:target:${index}`, role: "ci" })],
        { ci_config: "natslive race", ci_test: "TestA/sub" }
      )
    ),
    ciCheck("c-job", { case: "success", detail: "", line: "", run: "contracts", state: "pass" }, [
      ciResult(),
    ]),
  ]);
  restore = () => {
    getIssueResults.mockRestore();
    view.unmount();
  };

  const cards = await screen.findAllByTestId("verification-check");
  for (const [index, execution] of executions.entries()) {
    const card = within(cards[index] as HTMLElement);
    const fact = card.getByTestId("verification-check-ci");
    expect(factLabel(fact)).toBe("Bazel target");
    expect(fact.textContent).toBe(
      `${target} case "TestA/sub"; configuration natslive race; ${execution.join(", ")}; job unit-tests / test; ${jobUrl}`
    );
    expect(within(fact).getByRole("link", { name: jobUrl }).getAttribute("href")).toBe(jobUrl);
    expect(card.queryByTestId("verification-check-ci-unproved")).toBeNull();
  }
  const job = within(cards[executions.length] as HTMLElement).getByTestId("verification-check-ci");
  expect(factLabel(job)).toBe("CI check");
  expect(job.textContent).toBe("contracts");
});

test("an unproved target shows the current head's reason beside an older target pass", async () => {
  const detail = "selected target has no report at the current head";
  const older = result({
    commit_sha: otherCommit,
    id: "ci-run:target:older",
    observed: "The older head's target passed.",
    role: "ci",
  });
  const { getIssueResults, view } = renderTab(verification, [
    targetCheck(
      "target",
      { case: "target_no_result", detail, state: "no_result", test: "TestA/sub" },
      [older],
      { ci_test: "TestA/sub", pass_stands: { answer: "no" } }
    ),
  ]);
  restore = () => {
    getIssueResults.mockRestore();
    view.unmount();
  };

  const card = within(await screen.findByTestId("verification-check"));
  expect(card.getByTestId("verification-check-ci").textContent).toBe(`${target} case "TestA/sub"`);
  expect(card.getByTestId("verification-check-ci-unproved").textContent).toBe(detail);
  expect(card.getByTestId("verification-result-commit").textContent).toBe(otherCommit);
});

// A target the pull request's run did not select is not due at that head: the server answers yes
// there with no result, and the merge group's run decides it. Catches: the pill reading "A pass
// stands" in the pass colour, and the head's row reading "yes.", for a target no run tested. The
// control: a target that passed at the head reads "A pass stands" in that colour.
test("a target the pull request's run did not select reads Not due at this head, never a pass", async () => {
  const notSelected = {
    case: "target_not_selected",
    detail: `the run at ${commit} did not select ${target}; the merge group's run decides it.`,
    line: `- Check c-not-due (before_merge): not due at ${commit}: the pull request's run did not select Bazel target ${target}; the merge group's run decides it.`,
    state: "not_selected",
  } as const;
  const notDue = targetCheck("c-not-due", notSelected, []);
  notDue.pass_stands = {
    answer: "yes",
    subjects: [{ answer: "yes", basis: head, ci: notDue.ci }],
  };
  const { getIssueResults, view } = renderTab(verification, [
    notDue,
    targetCheck("c-passed", { result: "ci-run:target:77" }, [
      result({ id: "ci-run:target:77", role: "ci" }),
    ]),
  ]);
  restore = () => {
    getIssueResults.mockRestore();
    view.unmount();
  };

  const [notDueCard, passedCard] = (await screen.findAllByTestId("verification-check")).map(
    (card) => within(card)
  );
  if (notDueCard === undefined || passedCard === undefined) {
    throw new Error("Expected both target checks to render");
  }
  const pill = notDueCard.getByTestId("verification-check-pass-stands");
  expect(pill.textContent).toBe("Not due at this head");
  expect(pill.className).toContain(textMutedOnSurfaceMuted);
  expect(pill.className).not.toContain(successText);
  expect(notDueCard.getByTestId("verification-check-head").textContent).toBe(
    `#7 at ${commit}: not due: the pull request's run did not select Bazel target ${target}; the merge group's run decides it.`
  );
  const fact = notDueCard.getByTestId("verification-check-ci");
  expect(factLabel(fact)).toBe("Bazel target");
  expect(fact.textContent).toBe(target);
  expect(notDueCard.getByTestId("verification-check-ci-unproved").textContent).toBe(
    notSelected.detail
  );

  const passedPill = passedCard.getByTestId("verification-check-pass-stands");
  expect(passedPill.textContent).toBe("A pass stands");
  expect(passedPill.className).toContain(successText);
});

test("a not-due head does not hide another head without a result", async () => {
  const notDue = targetCheck(
    "c-multiple-heads",
    { case: "target_not_selected", state: "not_selected" },
    []
  );
  if (notDue.ci === undefined) throw new Error("Expected the first head's CI read");
  notDue.pass_stands = {
    answer: "no",
    subjects: [
      { answer: "yes", basis: head, ci: notDue.ci },
      {
        answer: "no",
        reason: "no_result",
        basis: { kind: "pull_request", pull_request: 8, commit: otherCommit },
        ci: { ...notDue.ci, case: "target_no_result", state: "no_result", commit: otherCommit },
      },
    ],
  };
  const { getIssueResults, view } = renderTab(verification, [notDue]);
  restore = () => {
    getIssueResults.mockRestore();
    view.unmount();
  };

  expect((await screen.findByTestId("verification-check-pass-stands")).textContent).toBe(
    "No pass stands"
  );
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
  // The note's words are asserted once, in `ArtifactUpload.test.tsx`, where they live: this
  // case asks only that the tab shows the note.
  expect(within(empty).getByTestId("replacing-upload-note")).not.toBeNull();
  // Nothing is read for an issue that has no such document.
  expect(getIssueResults).not.toHaveBeenCalled();
});
