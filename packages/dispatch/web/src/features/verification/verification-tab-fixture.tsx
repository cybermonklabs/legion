import { type Mock, spyOn } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { type RenderResult, render } from "@testing-library/react";
import { MemoryRouter } from "react-router-dom";

import { api } from "../../api/client";
import type { Artifact, CheckBasis, CheckBlock, CheckResult } from "../../api/types";
import { VerificationTab } from "./VerificationTab";

// The checks, results and render `VerificationTab.test.tsx` and `VerificationTab.targets.test.tsx`
// both draw the tab from.

export const commit = "0123456789abcdef0123456789abcdef01234567";
export const otherCommit = "89abcdef0123456789abcdef0123456789abcdef";

/** The head of the pull request the server compared the results with, which is the commit the
 *  results below were recorded at. */
export const head: CheckBasis = { commit, kind: "pull_request", pull_request: 7 };

export function result(overrides: Partial<CheckResult> = {}): CheckResult {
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

export function check(
  blockId: string,
  results: CheckResult[],
  overrides: Partial<CheckBlock> = {}
) {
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
export function ciCheck(
  blockId: string,
  ci: NonNullable<CheckBlock["ci"]>,
  results: CheckResult[]
) {
  return check(blockId, results, {
    ci,
    ci_check: ci.run,
    pass_stands: results.length === 0 ? { answer: "no" } : { answer: "yes", roles: ["ci"] },
    run: "",
  });
}

/** The result the server derives from a CI run that concluded success: its role is `ci`, its run
 *  the CI run's name, and what it observed the run's conclusion, output and address. */
export function ciResult(): CheckResult {
  return result({
    actor: { id: "github-actions", kind: "github_app" },
    id: "ci-run:9001",
    observed: "conclusion: success\ncontracts passed\nhttps://github.com/acme/widgets/runs/9001",
    role: "ci",
    run: "contracts",
    session: "",
  });
}

export const verification: Artifact = {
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

export function renderTab(
  artifact: Artifact | undefined,
  checks: CheckBlock[]
): { getIssueResults: Mock<typeof api.getIssueResults>; view: RenderResult } {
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
