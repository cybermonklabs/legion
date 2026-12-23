import type { Actor } from "../web/src/api/types";
import { checkStanding } from "../web/src/features/issue-page/statement-rules";
import { setInterests, setLiveSessions } from "./agents";
import {
  answerAsk,
  claimIssue,
  createAsk,
  createComment,
  createHandoff,
  createIssue,
  createIssueArtifact,
  createProject,
  editArtifact,
  getIssue,
  getIssueResults,
  patchIssue,
  putArchitectureSource,
  recordCheckResult,
  replyToCommentBlock,
  syncArchitectureSource,
} from "./api";
import { seedFakeGithub } from "./fake-github-helpers";
import {
  checkBlockId,
  checkStateOf,
  checkText,
  decisionBlockId,
  decisionsPart,
  OPEN_QUESTION_BLOCK_ID,
  planDocument,
  rewordedCheckText,
  type SeededCheckState,
  specDocument,
  verificationDocument,
} from "./issue-layout-seed-text";

export const PROJECT = "LAY";
const ARCHITECTURE_REPO = "legion/issue-layout-arch";
export const WHOLE_REPO = "acme/issue-layout";
export const BASELINE_REPO = "acme/issue-baseline";
export const HEAD_SHA = "a".repeat(40);
export const STRAY_SHA = "b".repeat(40);
const PULL_NUMBER = 11;

export const PLANNER = "issue-layout-planner";
export const REVIEWER = "issue-layout-reviewer";
export const TESTER = "issue-layout-tester";
export const PLANNER_TITLE = "Planner (issue layout)";
export const plannerActor: Actor = {
  id: PLANNER,
  kind: "session",
  origin: { session_title: PLANNER_TITLE },
};
export const asPlanner = { actor: plannerActor, as: "agent" as const };
export const recorderActor: Actor = {
  id: "019a1c0a-6d4b-7e8a-bf39-4a1b5c8d9e07",
  kind: "session",
  origin: { session_title: "Recorder (issue layout)" },
};

const ARCHITECTURE_MODEL = {
  "panel.md": "---\ntitle: Issue panel\n---\nThe one right-hand panel.\n",
  "tree.md": "---\ntitle: Issue tree\n---\nThe ordered body of the page.\n",
};
const COMPONENT_IDS = ["panel", "tree"];

export async function pause(milliseconds: number): Promise<void> {
  const tick = Promise.withResolvers<void>();
  setTimeout(tick.resolve, milliseconds);
  await tick.promise;
}

function wantedState(state: SeededCheckState, repositoryInstalled: boolean): string {
  if (state === "no-control") return "passed";
  return state === "unmarked" && repositoryInstalled ? "older" : state;
}

export async function awaitSeededCheckStates(
  issueKey: string,
  checks: number,
  repositoryInstalled: boolean,
  only?: SeededCheckState
): Promise<void> {
  const wanted = new Map<string, string>();
  for (let index = 1; index <= checks; index += 1) {
    const state = checkStateOf(index);
    if (only !== undefined && state !== only) continue;
    wanted.set(checkBlockId(index), wantedState(state, repositoryInstalled));
  }
  const deadline = Date.now() + 20_000;
  for (;;) {
    const read = await getIssueResults(issueKey);
    const seen = new Map(
      (read.checks ?? []).map((check) => [check.block_id, checkStanding(check).state])
    );
    if ([...wanted].every(([block, state]) => seen.get(block) === state)) return;
    if (Date.now() > deadline) {
      throw new Error(
        `${issueKey}'s checks read ${JSON.stringify([...seen])}, want ${JSON.stringify([...wanted])}`
      );
    }
    await pause(100);
  }
}

export async function awaitBlockAsk(issueKey: string, block: string): Promise<string> {
  const deadline = Date.now() + 20_000;
  for (;;) {
    const ask = ((await getIssue(issueKey)).open_asks ?? []).find((row) => row.block_id === block);
    if (ask !== undefined) return ask.id;
    if (Date.now() > deadline) {
      throw new Error(`${issueKey}'s ${block} ask was not indexed within 20 s`);
    }
    await pause(100);
  }
}

async function seedLandedRepository(issueKey: string, repository: string): Promise<void> {
  await seedFakeGithub({
    [ARCHITECTURE_REPO]: { contents: "read", files: ARCHITECTURE_MODEL, installation_id: 311 },
    [repository]: {
      branch_commits: { main: [HEAD_SHA] },
      commit_pulls: { [HEAD_SHA]: [PULL_NUMBER] },
      commits: [STRAY_SHA],
      contents: "read",
      installation_id: 312,
      pull_requests: "read",
      pulls: {
        [PULL_NUMBER]: {
          head_sha: HEAD_SHA,
          state: "closed",
          merged: true,
          merge_commit_sha: HEAD_SHA,
          merged_at: new Date().toISOString(),
          title: `${issueKey} the redesign`,
        },
      },
    },
  });
}

async function seedProjectSurroundings(issueKey: string, repository: string): Promise<void> {
  await seedLandedRepository(issueKey, repository);
  await putArchitectureSource(PROJECT, { branch: "main", repo: ARCHITECTURE_REPO });
  const source = await syncArchitectureSource(PROJECT, ARCHITECTURE_REPO);
  if (source.last_error !== null) {
    throw new Error(`the component model did not import: ${source.last_error}`);
  }
}

function pullRequestUrl(repository: string): string {
  return `https://github.com/${repository}/pull/${PULL_NUMBER}`;
}

function freshRepository(name: string): string {
  return `${name}-${crypto.randomUUID().slice(0, 8)}`;
}

export async function seedLandedMerge(issueKey: string): Promise<string> {
  const repository = freshRepository(WHOLE_REPO);
  await seedLandedRepository(issueKey, repository);
  await patchIssue(issueKey, {
    external_links: [{ kind: "github_pr", url: pullRequestUrl(repository) }],
    repo: repository,
  });
  return repository;
}

export async function seedSessions(
  issueKey: string,
  subscribers: readonly string[]
): Promise<void> {
  await setLiveSessions([
    { session_id: PLANNER, title: PLANNER_TITLE },
    { session_id: REVIEWER, title: "Reviewer (issue layout)" },
    { session_id: TESTER, title: "Tester (issue layout)" },
  ]);
  await setInterests(
    subscribers.map((session) => ({
      session_id: session,
      topics: [`notifications.dispatch.issue.${issueKey}.>`],
    }))
  );
}

async function recordSeededResults(
  issueKey: string,
  checks: number,
  verificationArtifactId: string
): Promise<void> {
  const record = async (index: number, state: SeededCheckState): Promise<void> => {
    await recordCheckResult(
      issueKey,
      {
        check: checkBlockId(index),
        commit: state === "unmarked" ? STRAY_SHA : HEAD_SHA,
        failed: state === "failed" ? 2 : 0,
        negative_control:
          state === "no-control" ? "" : "Removed the row's state and the run failed.",
        observed: state === "failed" ? "2 failed" : "1 passed",
        role: "tester",
        run: "bun run e2e -- e2e/issue-layout.e2e.ts",
        surface: "browser",
        verdict: state === "failed" ? "fail" : "pass",
      },
      { actor: recorderActor, as: "agent" }
    );
    if (state === "older") {
      await editArtifact(verificationArtifactId, {
        ops: [{ find: checkText(index), op: "replace", with: rewordedCheckText(index) }],
      });
    }
  };
  const unmarked: number[] = [];
  for (let index = 1; index <= checks; index += 1) {
    const state = checkStateOf(index);
    if (state === "no-result") continue;
    if (state === "unmarked") unmarked.push(index);
    else await record(index, state);
  }
  await awaitSeededCheckStates(issueKey, checks, true, "no-control");
  for (const index of unmarked) await record(index, "unmarked");
}

export interface IssueShape {
  readonly checks: number;
  readonly children: number;
  readonly commentReplies: number;
  readonly commentThreads: number;
  readonly decisions: number;
  readonly planTasks: number;
  readonly repository: string;
  readonly requirements: number;
  readonly title: string;
}

export interface SeededSkeleton {
  readonly answeredAskId: string;
  readonly checks: readonly string[];
  readonly children: { readonly blocked: string; readonly done: string; readonly keys: string[] };
  readonly commentReplies: string[];
  readonly commentThreads: string[];
  readonly decisions: readonly string[];
  readonly key: string;
  readonly openQuestionAskId: string;
  readonly parentKey: string;
  readonly planArtifactId: string;
  readonly specArtifactId: string;
  readonly verificationArtifactId: string;
}

export async function seedIssueWithDocuments(shape: IssueShape): Promise<SeededSkeleton> {
  await createProject({ key: PROJECT, name: "Issue layout" });
  const parent = await createIssue({
    force: true,
    project: PROJECT,
    title: "The issue page is redesigned",
  });
  const issue = await createIssue({
    force: true,
    parent: parent.key,
    project: PROJECT,
    spec: specDocument({ openQuestion: true, requirements: shape.requirements, summary: true }),
    title: shape.title,
  });
  const specArtifactId = issue.primary_artifact_id ?? "";
  const repository = freshRepository(shape.repository);
  await seedProjectSurroundings(issue.key, repository);
  await seedSessions(issue.key, [PLANNER, REVIEWER, TESTER]);
  await patchIssue(issue.key, {
    assignee: "alice",
    components: { ids: COMPONENT_IDS, mode: "explicit" },
    external_links: [{ kind: "github_pr", url: pullRequestUrl(repository) }],
    labels: ["dispatch", "layout", "redesign"],
    priority: 1,
    repo: repository,
    route: `session:${PLANNER}`,
    status: "in_progress",
  });
  await claimIssue(issue.key, asPlanner);

  const children: string[] = [];
  for (let index = 1; index <= shape.children; index += 1) {
    const child = await createIssue({
      force: true,
      parent: issue.key,
      project: PROJECT,
      title: `Child ${index} of the redesign`,
    });
    children.push(child.key);
  }
  const blocked = children[1] ?? "";
  const done = children[children.length - 1] ?? "";
  await patchIssue(blocked, { blocked_by: [children[0] ?? ""] });
  await patchIssue(done, { status: "done" });

  const verification = await createIssueArtifact(issue.key, {
    content: verificationDocument({
      checks: shape.checks,
      issueKey: issue.key,
      requirements: shape.requirements,
    }),
    name: "verification.md",
  });
  const plan = await createIssueArtifact(issue.key, {
    content: planDocument({
      issueKey: issue.key,
      planTasks: shape.planTasks,
      requirements: shape.requirements,
    }),
    name: "plan.md",
  });
  const answered = await createAsk(
    issue.key,
    { question: "Which addresses must the new page still answer?", urgency: "high" },
    asPlanner
  );
  await answerAsk(answered.id, { expected_edited_at: null, selected: [], text: "All of them." });
  await editArtifact(
    specArtifactId,
    {
      ops: [
        {
          after: "end",
          markdown: decisionsPart({
            askRef: `dispatch://${issue.key}/ask/${answered.id}`,
            count: shape.decisions,
            issueKey: issue.key,
          }),
          op: "insert",
        },
      ],
    },
    asPlanner
  );
  await recordSeededResults(issue.key, shape.checks, verification.artifact.id);

  const commentThreads: string[] = [];
  for (let index = 1; index <= shape.commentThreads; index += 1) {
    const thread = await createComment(issue.key, {
      body: `Thread ${index} opens here.\n\nIts second paragraph is a block of its own.`,
    });
    commentThreads.push(thread.id);
  }
  const commentReplies: string[] = [];
  for (let index = 0; index < shape.commentReplies; index += 1) {
    const thread = commentThreads[index % commentThreads.length] ?? "";
    const reply = await replyToCommentBlock(issue.key, thread, "b2", {
      body: `Reply ${index + 1} answers the second paragraph of its thread.`,
    });
    commentReplies.push(reply.id);
  }

  await createHandoff(issue.key, "plan", { phase: "plan", schemaVersion: 1 }, plannerActor);
  await createHandoff(
    issue.key,
    "implement",
    { phase: "implement", schemaVersion: 1, summary: "The page on today's data." },
    plannerActor
  );

  return {
    answeredAskId: answered.id,
    checks: Array.from({ length: shape.checks }, (_, index) => checkBlockId(index + 1)),
    children: { blocked, done, keys: children },
    commentReplies,
    commentThreads,
    decisions: Array.from({ length: shape.decisions }, (_, index) => decisionBlockId(index + 1)),
    key: issue.key,
    openQuestionAskId: await awaitBlockAsk(issue.key, OPEN_QUESTION_BLOCK_ID),
    parentKey: parent.key,
    planArtifactId: plan.artifact.id,
    specArtifactId,
    verificationArtifactId: verification.artifact.id,
  };
}
