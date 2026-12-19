/** States of `e2e/keyboard-issue.stub.e2e.ts`, each the file's own seed through the API, one write
 *  after another so every key is the one its place gives it: `keyboard-issue-list` three Todo
 *  issues the List roves over; `keyboard-issue-bands` one issue in each of Backlog, Todo, In
 *  progress and Done; `keyboard-issue-closed` one closed issue; `keyboard-issue-collapsed` one in
 *  Backlog and one in Todo; `keyboard-issue-board` one Todo issue. */
import { defineState, type StateHarness } from "../types";

type Status = "backlog" | "todo" | "in_progress" | "done";

/** Makes the project the rows read, `CORE`. */
async function core(api: StateHarness["api"]): Promise<void> {
  await api.createProject({ key: "CORE", name: "Core" });
}

/** Makes one issue of `CORE` and moves it to `status`. */
async function issueIn(api: StateHarness["api"], title: string, status: Status) {
  const issue = await api.createIssue({ project: "CORE", title });
  await api.patchIssue(issue.key, { status });
  return issue;
}

export interface KeyboardIssueListScene {
  readonly alpha: string;
  readonly bravo: string;
  readonly project: string;
}

export const keyboardIssueListState = defineState({
  id: "keyboard-issue-list",
  fixed: {
    alpha: "CORE-1",
    alphaSpecId: "f2fd7201-60a2-4900-816b-7f635a77f129",
    bravo: "CORE-2",
    bravoSpecId: "3c0a80bb-f601-4222-87ef-98e852725dff",
    charlie: "CORE-3",
    charlieSpecId: "3dcfcaf9-1d67-4cf1-8163-cf8dbece242a",
  },
  scene: (ids): KeyboardIssueListScene => ({
    alpha: ids.alpha,
    bravo: ids.bravo,
    project: "CORE",
  }),
  make: async ({ api }) => {
    await core(api);
    const alpha = await issueIn(api, "Alpha", "todo");
    const bravo = await issueIn(api, "Bravo", "todo");
    const charlie = await issueIn(api, "Charlie", "todo");
    return {
      alpha: alpha.key,
      alphaSpecId: alpha.primary_artifact_id,
      bravo: bravo.key,
      bravoSpecId: bravo.primary_artifact_id,
      charlie: charlie.key,
      charlieSpecId: charlie.primary_artifact_id,
    };
  },
});

export interface KeyboardIssueBandsScene {
  readonly alpha: string;
  readonly bravo: string;
  readonly mike: string;
  readonly project: string;
  readonly zulu: string;
}

export const keyboardIssueBandsState = defineState({
  id: "keyboard-issue-bands",
  fixed: {
    alpha: "CORE-1",
    alphaSpecId: "337f5801-3dc5-4a6a-9806-38eeb4d1f293",
    bravo: "CORE-2",
    bravoSpecId: "c6e550b1-13c6-4bb2-860e-09a837fdf347",
    mike: "CORE-3",
    mikeSpecId: "8f94a380-24cc-4f8d-ac64-7daf2809f7c4",
    zulu: "CORE-4",
    zuluSpecId: "4b19f281-d710-41d3-bbe0-8bc8467ab170",
  },
  scene: (ids): KeyboardIssueBandsScene => ({
    alpha: ids.alpha,
    bravo: ids.bravo,
    mike: ids.mike,
    project: "CORE",
    zulu: ids.zulu,
  }),
  make: async ({ api }) => {
    await core(api);
    const alpha = await issueIn(api, "Alpha", "backlog");
    const bravo = await issueIn(api, "Bravo", "todo");
    const mike = await issueIn(api, "Mike", "in_progress");
    const zulu = await issueIn(api, "Zulu", "done");
    return {
      alpha: alpha.key,
      alphaSpecId: alpha.primary_artifact_id,
      bravo: bravo.key,
      bravoSpecId: bravo.primary_artifact_id,
      mike: mike.key,
      mikeSpecId: mike.primary_artifact_id,
      zulu: zulu.key,
      zuluSpecId: zulu.primary_artifact_id,
    };
  },
});

export interface KeyboardIssueClosedScene {
  readonly issue: string;
}

export const keyboardIssueClosedState = defineState({
  id: "keyboard-issue-closed",
  fixed: {
    issue: "CORE-1",
    specId: "84f85bb6-29b1-4b3e-aadb-31ddfc10e3e9",
  },
  scene: (ids): KeyboardIssueClosedScene => ({ issue: ids.issue }),
  make: async ({ api }) => {
    await core(api);
    const issue = await issueIn(api, "Closed issue", "done");
    return { issue: issue.key, specId: issue.primary_artifact_id };
  },
});

export interface KeyboardIssueCollapsedScene {
  readonly bravo: string;
  readonly project: string;
}

export const keyboardIssueCollapsedState = defineState({
  id: "keyboard-issue-collapsed",
  fixed: {
    alpha: "CORE-1",
    alphaSpecId: "c42780ca-2221-406a-973d-85bd3a151150",
    bravo: "CORE-2",
    bravoSpecId: "8ce93f70-d756-4f9c-a4bc-18e70baf333d",
  },
  scene: (ids): KeyboardIssueCollapsedScene => ({ bravo: ids.bravo, project: "CORE" }),
  make: async ({ api }) => {
    await core(api);
    const alpha = await issueIn(api, "Alpha", "backlog");
    const bravo = await issueIn(api, "Bravo", "todo");
    return {
      alpha: alpha.key,
      alphaSpecId: alpha.primary_artifact_id,
      bravo: bravo.key,
      bravoSpecId: bravo.primary_artifact_id,
    };
  },
});

export interface KeyboardIssueBoardScene {
  readonly project: string;
}

export const keyboardIssueBoardState = defineState({
  id: "keyboard-issue-board",
  fixed: {
    alpha: "CORE-1",
    alphaSpecId: "08abacba-6484-4c23-a5e1-50687c122fa9",
  },
  scene: (): KeyboardIssueBoardScene => ({ project: "CORE" }),
  make: async ({ api }) => {
    await core(api);
    const alpha = await issueIn(api, "Alpha", "todo");
    return { alpha: alpha.key, alphaSpecId: alpha.primary_artifact_id };
  },
});
