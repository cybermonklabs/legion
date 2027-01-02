import type { Actor } from "@legion/contracts";
import {
  FIXTURE_AGENTS,
  FIXTURE_ISSUE,
  FIXTURE_PROJECT,
  FIXTURE_PULL,
  FIXTURE_TITLE,
} from "../../../web/src/features/activity-detail/activity-fixture";
import { activityEndpoints } from "../endpoints/activity";
import { agentEndpoints, agentStates } from "../endpoints/agents";
import { issueEndpoints, patchAnswer } from "../endpoints/issues";
import { shellEndpoints } from "../endpoints/shell";
import { issueAskRow, threadEndpoints } from "../endpoints/threads";
import { appendIssueEvent, type IssueEvent, stateOf } from "../issue-state";
import {
  type AskThread,
  agentSession,
  askThread,
  type Issue,
  person,
  project,
  type World,
  world,
} from "../world";
import type { Scenario } from "./scenario";

const MINUTE = 60_000;

const ISSUE: Issue = {
  key: FIXTURE_ISSUE,
  project: FIXTURE_PROJECT,
  status: "needs_review",
  title: FIXTURE_TITLE,
};

const [ARCHITECT, IMPLEMENTER, TESTER, REVIEWER, PLANNER] = FIXTURE_AGENTS.map(
  (agent): Actor => ({ id: agent.id, kind: "session" })
);

const ALICE: Actor = { id: "alice", kind: "user", proven: true };

const DEVON: Actor = { id: "devon", kind: "user", proven: true };

type EventInput = Pick<IssueEvent, "payload" | "type">;

function comment(id: string, author: Actor, at: string, body: string) {
  return {
    payload: {
      anchor: null,
      answers: null,
      artifact_id: null,
      artifact_name: "",
      ask_id: null,
      author,
      body,
      created_at: at,
      edited_at: null,
      id,
      issue_key: FIXTURE_ISSUE,
      reply_to: null,
      resolved: false,
      resolved_at: null,
      resolved_by: null,
      turn: null,
    },
    type: "comment.created",
  } satisfies EventInput;
}

function result(id: string, role: string, verdict: "fail" | "pass") {
  return {
    payload: {
      check_artifact_id: "verification-9412",
      check_block_id: "grading-suite",
      check_issue: FIXTURE_ISSUE,
      check_version: 3,
      issue: FIXTURE_ISSUE,
      result_id: `result-${id}`,
      role,
      verdict,
      when: "before_merge",
    },
    type: "result.recorded",
  } satisfies EventInput;
}

function seedEvents(seeded: World, now: number, asks: readonly AskThread[]): void {
  const at = (minAgo: number) => new Date(now - minAgo * MINUTE).toISOString();
  const issue = patchAnswer(seeded, ISSUE, stateOf(seeded, ISSUE));
  const claim = (minAgo: number) => ({ actor: ARCHITECT ?? ALICE, at: at(minAgo) });
  const [question, quota] = asks;
  const lines: [number, Actor | undefined, EventInput][] = [
    [4310, ALICE, { payload: { ...issue, status: "todo" }, type: "issue.created" }],
    [
      4290,
      ARCHITECT,
      {
        payload: {
          ancestors: [],
          claim: claim(4290),
          key: FIXTURE_ISSUE,
          reason: "claimed",
          repo: FIXTURE_PULL.repo,
          resolved_repo: FIXTURE_PULL.repo,
          status: "todo",
        },
        type: "issue.claimed",
      },
    ],
    [
      4100,
      ARCHITECT,
      comment(
        "c-4100",
        ARCHITECT ?? ALICE,
        at(4100),
        "Plan: move the grading Jobs in three steps and keep the old queue until the suite passes twice."
      ),
    ],
    [
      2900,
      ALICE,
      comment(
        "c-2900",
        ALICE,
        at(2900),
        "Keep the priority classes as they are. No team may lose its place in line."
      ),
    ],
    ...(question === undefined
      ? []
      : ([
          [2850, ARCHITECT, { payload: issueAskRow(question, seeded), type: "ask.opened" }],
          [2700, ALICE, { payload: issueAskRow(question, seeded), type: "ask.answered" }],
        ] satisfies [number, Actor | undefined, EventInput][])),
    [
      1385,
      PLANNER,
      comment("c-1385", PLANNER ?? ALICE, at(1385), "Plan written: four tasks, tester last."),
    ],
    [
      1160,
      ARCHITECT,
      {
        payload: { ...issue, changed: ["status"], status: "in_progress" },
        type: "issue.updated",
      },
    ],
    [
      700,
      IMPLEMENTER,
      {
        payload: {
          from: null,
          number: FIXTURE_PULL.number,
          reason: "the branch names the issue",
          repo: FIXTURE_PULL.repo,
          source: "branch",
          to: FIXTURE_ISSUE,
          url: `https://github.com/${FIXTURE_PULL.repo}/pull/${FIXTURE_PULL.number}`,
        },
        type: "issue.pull_request_attribution_changed",
      },
    ],
    [
      610,
      DEVON,
      comment(
        "c-610",
        DEVON,
        at(610),
        "Please keep the old queue for one day after the switch, so we can go back."
      ),
    ],
    [
      300,
      IMPLEMENTER,
      comment(
        "c-300",
        IMPLEMENTER ?? ALICE,
        at(300),
        "kubectl apply failed: the ClusterQueue name was wrong. Fixed in 4f2c1a9."
      ),
    ],
    [440, TESTER, result("440", "tester", "pass")],
    [395, TESTER, result("395", "tester", "fail")],
    [
      150,
      IMPLEMENTER,
      {
        payload: { ...issue, changed: ["status"], status: "needs_review" },
        type: "issue.updated",
      },
    ],
    ...(quota === undefined
      ? []
      : ([
          [60, REVIEWER, { payload: issueAskRow(quota, seeded), type: "ask.opened" }],
          [40, ALICE, { payload: issueAskRow(quota, seeded), type: "ask.answered" }],
        ] satisfies [number, Actor | undefined, EventInput][])),
    [
      24,
      ARCHITECT,
      comment("c-24", ARCHITECT ?? ALICE, at(24), "The reviewer is on it. Merge after CI."),
    ],
  ];
  lines.forEach(([minAgo, actor, event], index) => {
    appendIssueEvent(seeded, {
      ...event,
      actor: actor ?? ALICE,
      artifact_id: null,
      created_at: at(minAgo),
      issue_key: FIXTURE_ISSUE,
      notify: false,
      project: FIXTURE_PROJECT,
      seq: index + 1,
    });
  });
}

export function activityScenario(agentData = true): Scenario {
  const now = Date.now();
  const at = (minAgo: number) => new Date(now - minAgo * MINUTE).toISOString();
  const asks = [
    askThread({
      answer: { by: "alice", selected: ["Move new jobs now"] },
      at: at(2850),
      author: ARCHITECT ?? ALICE,
      id: "019a2c01-0000-7000-8000-000000009412",
      issue: ISSUE,
      options: ["Move new jobs now", "Wait for the old queue to drain"],
      question: "Can grading jobs move before the old queue drains?",
      readThrough: 0,
      replies: [],
    }),
    askThread({
      answer: { by: "alice", selected: ["Per team"] },
      at: at(60),
      author: REVIEWER ?? ALICE,
      id: "019a2c01-0000-7000-8000-000000009413",
      issue: ISSUE,
      options: ["Per team", "Per project"],
      question: "Is the grading quota per team or per project?",
      readThrough: 0,
      replies: [],
    }),
  ];
  const seeded = world({
    agentSessions: FIXTURE_AGENTS.map((agent) =>
      agentSession({
        dir: "/work/src/legion",
        host: "pod-legion",
        roles: [agent.role],
        session_id: agent.id,
        title: agent.title,
      })
    ),
    at: new Date(now).toISOString(),
    issues: [ISSUE],
    projects: [project({ key: FIXTURE_PROJECT, name: "Infra" })],
    signedInAs: person("alice"),
    threads: asks,
  });
  seedEvents(seeded, now, asks);
  return {
    description: agentData
      ? "the Activity detail pages of one issue with five agents and three days of events"
      : "the Activity detail pages of one issue whose agents the store gives no figure for",
    endpoints: [
      ...shellEndpoints,
      ...threadEndpoints,
      ...issueEndpoints,
      ...agentEndpoints,
      agentStates,
      ...activityEndpoints(agentData),
    ],
    start: `/activity/issues/${FIXTURE_ISSUE}`,
    world: seeded,
  };
}
