import { expect } from "@playwright/test";
import type { Actor } from "../web/src/api/types";

import { type FakeSession, setInterests, setLiveSessions } from "./agents";
import {
  answerAsk,
  baseUrl,
  claimIssue,
  createAsk,
  createComment,
  createIssue,
  createIssueArtifact,
  createPriority,
  createProject,
  editArtifact,
  getIssue,
  listIssueArtifacts,
  listPriorities,
  patchIssue,
  patchPriority,
  publishAgentStreamFrame,
  putArchitectureSource,
  recordCheckResult,
  replyToCommentDelivery,
  requestApproval,
  syncArchitectureSource,
  uploadAgentPicture,
  userHeaders,
} from "./api";
import { seedFakeGithub } from "./fake-github-helpers";
import {
  AGENT_PICTURE,
  AGENT_REPLY_OPENING,
  ARCHITECTURE_REPO,
  type LayoutSeed,
  STRESS_LABELS,
} from "./layout-routes";
import { seedReviewRoutes } from "./review-seed";
import { dateIssueBack, setNextIssueNumber } from "./seed";
import { workspaceSessions } from "./workspace";

const PULLS_REPO = "acme/layout-stress";
const PULLS = 15;
const CHILDREN = 4;
const CHILD_PULLS = 4;
const PLAIN_LINKS = 12;
const FIRST_CHILD_PLAIN_LINKS = 8;
function plainLinks(owner: string, count: number): { kind: string; url: string }[] {
  return Array.from({ length: count }, (_, index) => ({
    kind: "url",
    url: `https://docs.example.com/dispatch/${owner}/the-layout-rule-and-its-browser-test-${index + 1}`,
  }));
}
const headOf = (pull: number): string => pull.toString(16).padStart(40, "a");

const STRESS_ISSUE_NUMBER = 6216;
const AGED_BY = "12 minutes";

const PULL_TABLE_QUESTION = [
  "Which pull request on acme/layout-stress do you review first as code owner?",
  "",
  "Five pull requests there change a page's layout, and each waits for your review on GitHub. Your rule is that one such pull request is open at a time.",
  "",
  "| PR | Change | Size | Opened | State |",
  "|---|---|---|---|---|",
  "| #301 | issue header: a claim chip that cannot fit moves to the next line whole, and its warning stays in the header | +27/−14, 10 files | 2026-11-19 | side reviewer approved 5c2e07d1 |",
  "| #263 | inbox: the reading pane keeps its width when an option is 160 characters | +1/−1, 1 file | 2026-11-09 | not reviewed |",
  "| #284 | settings: a project name of 80 characters wraps inside its picker | +6/−2, 3 files | 2026-11-17 | not reviewed |",
  "| #276 | agents: the roles list shows ten roles and then +N | +31/−8, 3 files | 2026-11-15 | not reviewed |",
  "| #298 | the layout test reads every page at five widths, a new browser layer | +139,412/−581, 417 files | 2026-11-19 | not reviewed |",
].join("\n");

const COMPONENTS = [
  "issue-header",
  "issue-tabs",
  "inbox-list",
  "inbox-reading-pane",
  "answers-page",
  "settings-forms",
  "agent-live-view",
  "machine-page",
  "agents-page",
  "project-issues-table",
  "priorities-table",
  "sidebar-navigation",
  "verification-tab",
  "children-tab",
  "artifacts-tab",
];
const ISSUE_COMPONENTS = COMPONENTS.slice(0, 13);

function prose(opening: string, length: number): string {
  const filler =
    " - measured on production at every width from 360 to 1920 pixels, where a row of " +
    "elements either scrolls sideways or wraps wherever the width happens to fall";
  let text = opening;
  while (text.length < length) text += filler;
  return text.slice(0, length).trimEnd();
}

function stressSessionId(index: number): string {
  return `019a5200-${index.toString(16).padStart(4, "0")}-7a00-8000-${index.toString(16).padStart(12, "0")}`;
}

const MACHINE = workspaceSessions[0]?.machine_id ?? "";

const stressSessions: FakeSession[] = Array.from({ length: 12 }, (_, index) => ({
  capabilities: ["aside", "btw", "steer"],
  dir: `/workspaces/legion/INFRA-5200-layout-rule-worktree-${index + 1}`,
  machine_id: MACHINE,
  roles: [
    `legion-architect-core-${index + 1}`,
    ...(index === 0
      ? Array.from({ length: 13 }, (_, role) => `legion-layout-stress-${role + 1}`)
      : []),
  ],
  session_id: stressSessionId(index + 1),
  title:
    index === 0
      ? "Legion implementer · INFRA-5200 · the layout rule's browser test"
      : `Legion architect · INFRA-${5200 + index} · Dispatch layout rule and its stress seed`,
  tmux_place: {
    layout: `b262,80x24,0,0,${index}`,
    pane_id: `%${index}`,
    pane_index: 0,
    server_pid: "5200",
    session_name: "legion",
    socket: "/tmp/tmux-1000/default",
    window_id: `@${index + 1}`,
    window_index: index + 1,
    window_name:
      index === 11
        ? "infra-5211-layout-rule-lane-with-a-window-name-wider-than-a-phone-strip-of-picks"
        : `infra-${5200 + index}-layout-rule-lane`,
    zoomed: false,
  },
}));

const excludedLongSession: FakeSession = {
  capabilities: ["steer"],
  dir: "/workspaces/legion/INFRA-5200-layout-rule-excluded",
  machine_id: "layout-stress-steer-host",
  roles: [],
  session_id: stressSessionId(13),
  title:
    "Legion reviewer · INFRA-5200 · a session whose title runs long enough to fill the broadcast composer's chip at a tablet width",
};

function sessionActor(session: FakeSession): { actor: Actor; as: "agent" } {
  return {
    actor: { id: session.session_id, kind: "session", origin: { session_title: session.title } },
    as: "agent",
  };
}

function stressSession(index: number): FakeSession {
  const session = stressSessions[index];
  if (session === undefined) throw new Error(`seedLayoutStress: no stress session ${index}`);
  return session;
}

async function seedSessionGroup(): Promise<void> {
  const response = await fetch(new URL("/api/v1/delivery/session-groups", baseUrl), {
    body: JSON.stringify({
      name: "Layout stress crew",
      sessions: stressSessions.slice(0, 11).map((session) => session.session_id),
    }),
    headers: {
      ...(await userHeaders("alice")),
      "Content-Type": "application/json",
      "Idempotency-Key": crypto.randomUUID(),
    },
    method: "POST",
  });
  if (!response.ok) {
    throw new Error(`session group: ${response.status} ${await response.text()}`);
  }
}
async function seedGithub(issue: string): Promise<void> {
  const pulls: Record<string, { head_sha: string; state: string; title: string }> = {};
  const checkRuns: Record<
    string,
    { check_suite_id: number; conclusion: string; id: number; name: string; status: string }[]
  > = {};
  for (let pull = 1; pull <= PULLS + CHILDREN * CHILD_PULLS; pull += 1) {
    pulls[String(pull)] = {
      head_sha: headOf(pull),
      state: pull % 5 === 0 ? "closed" : "open",
      title: prose(`${issue} part ${pull}: the layout rule on one more surface`, 90),
    };
    checkRuns[headOf(pull)] = [
      {
        check_suite_id: pull * 10,
        conclusion: "success",
        id: pull * 10,
        name: "lint",
        status: "completed",
      },
      {
        check_suite_id: pull * 10 + 1,
        conclusion: pull % 3 === 0 ? "failure" : "success",
        id: pull * 10 + 1,
        name: "dispatch-browser",
        status: "completed",
      },
    ];
  }
  const files = Object.fromEntries(
    COMPONENTS.map((id) => [
      `${id}.md`,
      `---\ntitle: ${prose(`The ${id.replaceAll("-", " ")}`, 48)}\n---\nOne part of the dashboard.\n`,
    ])
  );
  await seedFakeGithub({
    [ARCHITECTURE_REPO]: { contents: "read", files, installation_id: 5201 },
    [PULLS_REPO]: {
      check_runs: checkRuns,
      commit_pulls: { [headOf(1)]: [1] },
      contents: "read",
      installation_id: 5202,
      pull_requests: "read",
      pulls,
    },
  });
}

export async function seedLayoutStress({
  boundMs,
}: {
  readonly boundMs: number;
}): Promise<LayoutSeed> {
  const review = await seedReviewRoutes({ boundMs });
  const issue = review.issue;
  await setLiveSessions([...workspaceSessions, ...stressSessions, excludedLongSession]);
  await seedSessionGroup();
  await seedGithub(issue);
  await putArchitectureSource("CORE", { branch: "main", repo: ARCHITECTURE_REPO });
  const source = await syncArchitectureSource("CORE", ARCHITECTURE_REPO);
  if (source.last_error !== null) {
    throw new Error(
      `seedLayoutStress: the architecture source did not import: ${source.last_error}`
    );
  }

  await setNextIssueNumber(review.project, STRESS_ISSUE_NUMBER);

  const parent = await createIssue({
    force: true,
    project: "CORE",
    title: "Dispatch's surfaces lay out by one rule, at every width a reader sets",
  });
  const secondPriority = await createPriority({
    owner: "alice",
    title: "Every surface of Dispatch reads at every width from a phone to a wide screen",
  });
  const pullUrl = (pull: number) => `https://github.com/${PULLS_REPO}/pull/${pull}`;
  await patchIssue(issue, {
    advances: [review.priority, secondPriority.id],
    components: { ids: ISSUE_COMPONENTS, mode: "explicit" },
    external_links: [
      ...Array.from({ length: PULLS }, (_, index) => ({
        kind: "github_pr",
        url: pullUrl(index + 1),
      })),
      ...plainLinks("stress-issue", PLAIN_LINKS),
    ],
    labels: [...STRESS_LABELS],
    parent: parent.key,
    repo: PULLS_REPO,
    route: "role:layout-stress-reviewer",
    title: prose(
      "Local testing workflow for Dispatch, with every header property production holds",
      170
    ),
  });
  await claimIssue(issue, sessionActor(stressSession(0)));
  await setInterests(
    stressSessions.slice(1, 6).map((session) => ({
      session_id: session.session_id,
      topics: [`notifications.dispatch.issue.${issue}.>`],
    }))
  );
  for (let child = 1; child <= CHILDREN; child += 1) {
    const created = await createIssue({
      force: true,
      parent: issue,
      project: "CORE",
      title: prose(`Child ${child}: one surface of the layout rule`, 110),
    });
    await patchIssue(created.key, {
      external_links: [
        ...Array.from({ length: CHILD_PULLS }, (_, index) => ({
          kind: "github_pr",
          url: pullUrl(PULLS + (child - 1) * CHILD_PULLS + index + 1),
        })),
        ...plainLinks(`child-${child}`, child === 1 ? FIRST_CHILD_PLAIN_LINKS : 0),
      ],
      status: child % 2 === 0 ? "in_progress" : "todo",
    });
  }
  await recordCheckResult(issue, {
    check: "c-routes",
    commit: headOf(1),
    negative_control: "Dropped a row of the route table and the test named the route it lost.",
    observed: "every route of the router reviewed or excluded",
    role: "tester",
    run: `packages/dispatch/e2e/__tests__/review-routes.test.ts::${"covers-every-route-of-the-router-reviewed-or-excluded-with-a-reason/".repeat(3)}`.slice(
      0,
      200
    ),
    surface: "cli",
    verdict: "pass",
  });

  const verification = (await listIssueArtifacts(issue)).find(
    (artifact) => artifact.name === "verification.md"
  );
  if (verification === undefined) {
    throw new Error(`seedLayoutStress: ${issue} has no verification.md to add a check to`);
  }
  await editArtifact(verification.id, {
    ops: [
      {
        after: "block:c-ready",
        markdown:
          `:::check{#c-long-path serves="dispatch://${issue}/artifact/${review.issueArtifactSlug}#b-r2" surface="cli" run="bash packages/dispatch/e2e/acceptance/converted-verification-check-with-a-long-path.sh" negative_control="Point it at a skeleton and it fails."}\n` +
          "Before READY, against production, bash packages/dispatch/e2e/acceptance/converted-verification-check-with-a-long-path.sh\n:::",
        op: "insert",
      },
    ],
  });

  const tableOptions = [
    "Review #301 first",
    "Review #263 and #284 first",
    "Fold #301, #284 and #276 into one pull request and review that one",
  ].map((label) => ({ label }));
  const tableAsk = await createAsk(
    issue,
    { options: tableOptions, question: PULL_TABLE_QUESTION, urgency: "low" },
    sessionActor(stressSession(2))
  );
  await answerAsk(
    tableAsk.id,
    { expected_edited_at: null, selected: [tableOptions[0]?.label ?? ""] },
    { login: "alice" }
  );

  const answersIssue = await createIssue({
    force: true,
    project: "CORE",
    title: prose("Which header groups a reader acts on stay on the first line", 120),
  });
  const options = ["first", "second", "third"].map((which) => ({
    label: prose(
      `Keep the ${which} group on the first line and move every other property into Details`,
      160
    ),
  }));
  const answered = await createAsk(
    answersIssue.key,
    {
      options,
      question: prose(
        "Which group of the issue header stays on its first line at a phone's width?",
        260
      ),
    },
    sessionActor(stressSession(1))
  );
  await answerAsk(
    answered.id,
    { expected_edited_at: null, selected: [options[1]?.label ?? ""] },
    { login: "alice" }
  );

  for (let ask = 1; ask <= 6; ask += 1) {
    const askIssue = await createIssue({
      force: true,
      project: "CORE",
      title: prose(`Inbox stress ${ask}: a question production holds`, 140),
    });
    const asked = await createAsk(
      askIssue.key,
      {
        options:
          ask % 3 === 0
            ? [
                {
                  label: prose(
                    "Move the claim chip into Details and keep its warning in the header",
                    150
                  ),
                },
                {
                  label: prose(
                    "Keep the claim chip in the header and fold the route beside it",
                    150
                  ),
                },
              ]
            : undefined,
        question: prose(
          `Question ${ask}: should the header fold its labels after ten entries`,
          420
        ),
        urgency: ask % 2 === 0 ? "med" : "low",
      },
      sessionActor(stressSession(ask))
    );
    if (ask <= 2) {
      await createComment(
        askIssue.key,
        {
          ask_id: asked.id,
          body: prose("The header still scrolls sideways at 400 pixels on production", 200),
          turn: "human",
        },
        sessionActor(stressSession(0))
      );
    }
  }
  const replier = stressSession(6);
  const mention = await createComment(answersIssue.key, {
    body: `@${replier.title} please re-run the layout test at 360 pixels`,
    delivery: "btw",
    mentions: [{ target: `session:${replier.session_id}` }],
  });
  await replyToCommentDelivery(
    mention.id,
    {
      attempt: 1,
      body: prose("Re-ran at 360 pixels: the header's rail still scrolls sideways", 300),
    },
    sessionActor(replier).actor
  );

  await createProject({
    key: "STRESS",
    name: prose(
      "Layout stress project whose name is as long as the longest name a deployment holds",
      80
    ),
  });

  const live = stressSession(7);
  await publishAgentStreamFrame(
    live.session_id,
    {
      frames: [
        {
          kind: "message",
          message: {
            at: 1_000,
            id: "u1000",
            parts: [
              { text: prose("Read the layout audit and fix the issue header", 300), type: "text" },
            ],
            role: "user",
            streaming: false,
          },
          seq: 1,
          v: 1,
        },
        {
          kind: "message",
          message: {
            at: 2_000,
            id: "a2000",
            parts: [
              {
                text: `${AGENT_REPLY_OPENING} The rail lives in packages/dispatch/web/src/features/issue/IssueHeader.tsx/and/its/rail/component/at/one/hundred/and/twenty/characters.tsx\n\n${prose("Next", 600)}`,
                type: "text",
              },
            ],
            role: "assistant",
            streaming: false,
          },
          seq: 2,
          v: 1,
        },
      ],
      session_id: live.session_id,
      v: 1,
    },
    "replay"
  );
  const agentArtifactSlug = await uploadAgentPicture(live.session_id, AGENT_PICTURE);

  const aged = await createPriority({
    owner: "alice",
    title: prose("Every check of the layout rule reads production's own data", 110),
  });
  const [firstPriority, nextPriority] = (await listPriorities()).priorities ?? [];
  if (firstPriority === undefined || nextPriority === undefined) {
    throw new Error("seedLayoutStress: the priorities read holds fewer than two priorities");
  }
  await patchPriority(aged.id, { rank: { after: firstPriority.id, before: nextPriority.id } });
  const agedIssue = await createIssue({
    force: true,
    project: review.project,
    title: prose("The layout test seeds what production holds and the review corpus lacks", 120),
  });
  await patchIssue(agedIssue.key, { advances: [aged.id], status: "in_progress" });
  await dateIssueBack(agedIssue.key, AGED_BY);

  const approvalIssue = await createIssue({
    force: true,
    project: review.project,
    spec: [
      prose("The layout rule holds on every page a reader opens at a phone's width", 600),
      prose("Every row either wraps its groups whole or shortens the one title it holds", 600),
      prose("Nothing moves for a state the reader cannot see or set", 600),
    ].join("\n\n"),
    title: prose("The layout rule's spec and its checks, for the reader's approval", 110),
  });
  await createIssueArtifact(approvalIssue.key, {
    content: "# Verification\n\nThe layout test reads every page at five widths.\n",
    name: "verification.md",
  });
  const approvalRequest = await requestApproval(
    approvalIssue.primary_artifact_id,
    { include_verification: true },
    sessionActor(stressSession(4))
  );
  if (approvalRequest.ask === null) {
    throw new Error(`seedLayoutStress: the approval request on ${approvalIssue.key} opened no ask`);
  }

  await expect
    .poll(async () => (await getIssue(issue)).route_status, {
      message: `${issue}'s route reads no_holder`,
      timeout: boundMs,
    })
    .toBe("no_holder");

  return {
    ...review,
    agentArtifactSlug,
    agentSession: live.session_id,
    doneAnswered: answered.id,
    inboxApproval: approvalRequest.ask.id,
    seededAt: new Date().toISOString(),
  };
}
