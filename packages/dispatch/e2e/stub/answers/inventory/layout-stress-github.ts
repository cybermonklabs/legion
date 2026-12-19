/** Inventory entries of the layout families' state (`states/layout-stress.ts`) for the reads of
 *  Dispatch's GitHub proxy: each pull request the stress issue and its children link, and the
 *  check runs and workflow runs of its head commit, which a pull request link reads in turn
 *  (`web/src/features/issue/GitHubLink.tsx`).
 *
 *  Each answer is what the stress layer's one fake GitHub seed holds for the pull request
 *  (`e2e/layout-seed-texts.ts#stressGithub`), as Dispatch's proxy passes it on. A link draws the
 *  title, the state and the checks' verdict, so those are compared. */
import {
  CHILD_PULLS,
  CHILDREN,
  headOf,
  PULLS,
  PULLS_REPO,
  stressGithub,
} from "../../../layout-seed-texts";
import { githubCheckRuns, githubPull, githubWorkflowRuns } from "../builders/github";
import { defineGetEntry } from "../get-entry";
import { layoutStressState } from "../states/layout-stress";
import type { AnswerComparison, IdMap, InventoryEntry } from "../types";

/** Every pull request the stress layer links: the issue's, then each child's. */
export const LAYOUT_STRESS_PULLS = Array.from(
  { length: PULLS + CHILDREN * CHILD_PULLS },
  (_, index) => index + 1
);

/** The app the fake GitHub names on a check run it holds none for (`e2e/fake-github.ts`). */
const CHECK_RUN_APP = 15368;

const REPO = `/api/github/rest/repos/${PULLS_REPO}`;
const PAGE = { page: "1", per_page: "100" };

function seeded(ids: IdMap) {
  const repo = stressGithub(ids.issue)[PULLS_REPO];
  if (repo === undefined) throw new Error(`layout-stress: the fake GitHub holds no ${PULLS_REPO}`);
  return repo;
}

function pullEntry(pull: number) {
  return defineGetEntry(layoutStressState, {
    id: `layout-stress-pull-${pull}`,
    answer: (ids) => {
      const seed = seeded(ids).pulls[String(pull)];
      if (seed === undefined)
        throw new Error(`layout-stress: the fake GitHub holds no pull ${pull}`);
      return githubPull({
        head: { sha: seed.head_sha },
        merged: false,
        state: seed.state,
        title: seed.title,
      });
    },
    compare: [
      { kind: "value", pointer: "/title" },
      { kind: "value", pointer: "/state" },
      { kind: "value", pointer: "/merged" },
      { kind: "value", pointer: "/head/sha" },
    ],
    path: `${REPO}/pulls/${pull}`,
  });
}

function checkRunsEntry(pull: number) {
  const runs = (ids: IdMap) => seeded(ids).check_runs[headOf(pull)] ?? [];
  return defineGetEntry(layoutStressState, {
    id: `layout-stress-pull-${pull}-check-runs`,
    answer: (ids) =>
      githubCheckRuns({
        check_runs: runs(ids).map((run) => ({
          id: run.id,
          name: run.name,
          status: run.status,
          conclusion: run.conclusion,
          app: { id: CHECK_RUN_APP },
          check_suite: { id: run.check_suite_id },
        })),
      }),
    compare: [
      { kind: "length", pointer: "/check_runs" },
      ...runs(layoutStressState.fixed).flatMap((_, index): AnswerComparison[] =>
        ["id", "name", "status", "conclusion", "app/id", "check_suite/id"].map((field) => ({
          kind: "value",
          pointer: `/check_runs/${index}/${field}`,
        }))
      ),
    ],
    path: `${REPO}/commits/${headOf(pull)}/check-runs`,
    query: PAGE,
  });
}

function workflowRunsEntry(pull: number) {
  return defineGetEntry(layoutStressState, {
    id: `layout-stress-pull-${pull}-workflow-runs`,
    answer: () => githubWorkflowRuns(),
    compare: [
      { kind: "value", pointer: "/total_count" },
      { kind: "length", pointer: "/workflow_runs" },
    ],
    path: `${REPO}/actions/runs`,
    query: { head_sha: headOf(pull), ...PAGE },
  });
}

/** The ids of every entry a pull request link reads, for a row's list. */
export const layoutStressPullEntryIds: readonly string[] = LAYOUT_STRESS_PULLS.flatMap((pull) => [
  `layout-stress-pull-${pull}`,
  `layout-stress-pull-${pull}-check-runs`,
  `layout-stress-pull-${pull}-workflow-runs`,
]);

export const layoutStressGithubInventory: readonly InventoryEntry[] = LAYOUT_STRESS_PULLS.flatMap(
  (pull) => [pullEntry(pull), checkRunsEntry(pull), workflowRunsEntry(pull)]
);
