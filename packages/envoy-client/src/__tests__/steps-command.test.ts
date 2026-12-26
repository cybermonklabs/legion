import { afterEach, beforeEach, describe, expect, test } from "bun:test";
import { readFileSync, writeFileSync } from "node:fs";
import { join, resolve } from "node:path";
import type { IssueSteps, StepRecord } from "@legion/contracts";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import {
  type FakeDispatchFetch,
  type FakeDispatchOptions,
  type FakeDispatchServer,
  fakeDispatchFetch,
  startFakeDispatch,
} from "../../test/fake-dispatch";
import { bearerCredential } from "../bearer";
import { runDispatchCli } from "../dispatch-cli";
import { executeDispatchTool } from "../dispatch-execute";
import { DispatchNoRouteError } from "../dispatch-http";
import { asksWhoami, WHOAMI_NO_CUT } from "./whoami-stand-in";

const implementer: StepRecord = {
  id: "3f0c8a52-6d1e-5b7a-9c2d-4e8f1a6b7c90",
  issue: "LEG-1",
  task: "default",
  step: 2,
  kind: "step",
  role: "implementer",
  type: "implementation",
  agent: "legion-leg-leg-1-implementer",
  session: "ses-implementer",
  model: "anthropic/claude-opus-5",
  set_model: "",
  answers: null,
  profile: null,
  generation: 1,
  attempt: 1,
  started_at: "2026-11-16T09:00:00Z",
  ended_at: "2026-11-16T09:40:00Z",
  result: "passed",
  returned_to: null,
  report: "9b2e4d6f-8a1c-4e3b-a5d7-c9f1e3b5d7a9",
  rating: null,
  rating_reason: null,
  experiment: null,
  variant: null,
  start_commit: null,
  end_commit: null,
  fix_check: null,
  repo: null,
  pull_request: null,
  plan_document: null,
};

const tester: StepRecord = {
  id: "5a1d9c3e-7b2f-5d8a-8e4c-6f0a2b4c6d81",
  issue: "LEG-1",
  task: "default",
  step: 3,
  kind: "step",
  role: "tester",
  type: "testing",
  agent: "legion-leg-leg-1-tester",
  session: "",
  model: "",
  set_model: "",
  answers: null,
  profile: null,
  generation: 1,
  attempt: 1,
  started_at: "2026-11-16T10:00:00Z",
  ended_at: null,
  result: "",
  returned_to: null,
  report: null,
  rating: null,
  rating_reason: null,
  experiment: null,
  variant: null,
  start_commit: null,
  end_commit: null,
  fix_check: null,
  repo: null,
  pull_request: null,
  plan_document: null,
};

const mergedByGitHub: StepRecord = {
  id: "7c3e1a5b-9d4f-5a2c-b6e8-0a2c4e6f8a03",
  issue: "LEG-1",
  task: "default",
  step: 0,
  kind: "merge",
  role: "merger",
  type: "",
  agent: "",
  session: "",
  model: "",
  set_model: "",
  answers: null,
  profile: null,
  generation: 1,
  attempt: 1,
  started_at: null,
  ended_at: "2026-11-16T12:00:00Z",
  result: "passed",
  returned_to: null,
  report: null,
  rating: null,
  rating_reason: null,
  experiment: null,
  variant: null,
  start_commit: null,
  end_commit: null,
  fix_check: null,
  repo: null,
  pull_request: null,
  plan_document: null,
};

const docsDraft: StepRecord = {
  id: "4b6d8f0a-1c3e-5a7b-9d2f-6e8a0c2e4a63",
  issue: "LEG-1",
  task: "docs",
  step: 1,
  kind: "step",
  role: "implementer",
  type: "implementation",
  agent: "legion-leg-leg-1-implementer",
  session: "ses-docs-implementer",
  model: "anthropic/claude-opus-5",
  set_model: "",
  answers: null,
  profile: null,
  generation: 1,
  attempt: 1,
  started_at: "2026-11-16T08:00:00Z",
  ended_at: "2026-11-16T08:30:00Z",
  result: "passed",
  returned_to: null,
  report: null,
  rating: null,
  rating_reason: null,
  experiment: null,
  variant: null,
  start_commit: null,
  end_commit: null,
  fix_check: null,
  repo: null,
  pull_request: null,
  plan_document: null,
};

const docsReview: StepRecord = {
  id: "1e5a3c7d-2b6f-5e9a-8c1d-3f5a7b9c1d25",
  issue: "LEG-1",
  task: "docs",
  step: 2,
  kind: "step",
  role: "reviewer",
  type: "review",
  agent: "legion-leg-leg-1-reviewer",
  session: "ses-reviewer",
  model: "openai/gpt-6.1-sol",
  set_model: "",
  answers: null,
  profile: null,
  generation: 1,
  attempt: 2,
  started_at: "2026-11-16T11:00:00Z",
  ended_at: "2026-11-16T11:20:00Z",
  result: "failed",
  returned_to: 1,
  report: null,
  rating: null,
  rating_reason: null,
  experiment: null,
  variant: null,
  start_commit: null,
  end_commit: null,
  fix_check: null,
  repo: null,
  pull_request: null,
  plan_document: null,
};

const ratedRetro: StepRecord = {
  id: "2f6b4d8a-3c7e-5f1b-9d2a-4e6f8a0c2e47",
  issue: "LEG-1",
  task: "default",
  step: 0,
  kind: "retro",
  role: "implementer",
  type: "",
  agent: "legion-leg-leg-1-implementer",
  session: "ses-implementer",
  model: "anthropic/claude-opus-5",
  set_model: "",
  answers: null,
  profile: null,
  generation: 1,
  attempt: 1,
  started_at: "2026-11-16T11:30:00Z",
  ended_at: "2026-11-16T11:45:00Z",
  result: "passed",
  returned_to: null,
  report: null,
  rating: 4,
  rating_reason: "The plan fit the work; the review sent it back once.",
  experiment: null,
  variant: null,
  start_commit: null,
  end_commit: null,
  fix_check: null,
  repo: null,
  pull_request: null,
  plan_document: null,
};

const HEAD_X = "a1b2c3d4e5f60718293a4b5c6d7e8f9012345678";
const HEAD_Y = "b2c3d4e5f60718293a4b5c6d7e8f9012345678a1";

const fixRun: StepRecord = {
  ...implementer,
  id: "8e0a2c4e-5b7d-5f9a-8c1e-4a6c8e0b2d58",
  attempt: 2,
  started_at: "2026-11-16T10:30:00Z",
  ended_at: "2026-11-16T10:50:00Z",
  report: null,
  start_commit: HEAD_X,
  end_commit: HEAD_Y,
  fix_check: "k-ci",
};

const config = {
  enabled: true,
  url: "http://dispatch.test",
  credential: bearerCredential("secret"),
  error: null,
};

const STEPS_PATH = "/api/v1/issues/LEG-1/steps";
const CLOSE_PATH = "/api/v2/issues/LEG-1/close";
const refusedClose = {
  issue: "LEG-1",
  request_id: "820185a5-584d-46f0-844e-139e39416886",
  expected_revision: 10,
  actor: { kind: "session", id: "close-request-author" },
  outcome: "refused",
  code: "CLOSE_CHECK_FAILED",
  reason: "The earlier check failed.",
  revision: 11,
  answered_at: "2026-11-16T12:00:00Z",
};

function serveSteps(answer: IssueSteps, close?: Response): FakeDispatchOptions {
  return {
    handler: (call) => {
      if (call.method === "GET" && call.url.pathname === STEPS_PATH) {
        return Response.json(answer);
      }
      if (call.method === "GET" && call.url.pathname === CLOSE_PATH && close !== undefined) {
        return close.clone();
      }
      return Response.json(
        {
          code: "NO_ROUTE",
          error: `no route for ${call.method} ${call.url.pathname}`,
          hint: "GET /api/v2 lists every route",
        },
        { status: 404 }
      );
    },
  };
}

function taskSteps(open = true): IssueSteps {
  return {
    issue: "LEG-1",
    tasks: [],
    task_workflow: {
      issue: "LEG-1",
      project: "LEG",
      revision: 12,
      open,
      plan: {
        id: "task-plan",
        issue: "LEG-1",
        source: "default",
        generation: 1,
        artifact_id: null,
        version: null,
        tasks: [],
      },
      tasks: [],
      attempts: [],
      grants: [],
      checks: [],
      pull_requests: [],
      failure_rounds: [],
      defects: [],
      ci_failures: [],
    },
  };
}

test("dispatch steps shows a failed verification beside the tester's original pass", async () => {
  const answer = taskSteps();
  const workflow = answer.task_workflow;
  if (workflow === undefined) throw new Error("the test needs a task workflow");
  const task = "verify";
  const attempt = "tester-attempt";
  const definition = {
    id: task,
    role: "tester",
    type: "testing",
    needs: [],
    attesters: [],
    guidance: { skills: "", docs: "" },
    role_prompt: null,
  };
  const report = {
    id: "tester-report",
    issue: answer.issue,
    run: attempt,
    launch: 1,
    session: "tester-session",
    status: "accepted" as const,
    summary: "The parser passed the manual test",
    body: "",
    verdict: "pass",
  };
  const { result } = await readSteps({
    ...answer,
    task_workflow: {
      ...workflow,
      plan: { ...workflow.plan, tasks: [definition] },
      tasks: [
        {
          id: task,
          key: task,
          attempt,
          readiness_revision: 1,
          role: definition.role,
          cancelled: false,
          ready: false,
          launch_ready: false,
          requires_delivery: false,
          produces_work: false,
        },
      ],
      attempts: [
        {
          id: attempt,
          issue: answer.issue,
          task,
          task_key: task,
          definition,
          decision: "fail",
          current: true,
          pass_stands: false,
          delivered: false,
          inputs: [],
          launches: [],
          reports: [report],
          independent_for: [],
          findings: [],
        },
      ],
    },
  });
  expect(result.text).toMatch(/Current attempt tester-attempt on LEG-1[\s\S]*^    Failed$/mu);
  expect(result.text).toContain("accepted report tester-report by tester-session");
  expect(result.text).toContain("Verdict pass");
  expect(result.text).not.toContain("Pass stands");
});

test("verified close in dispatch steps reports blockers and the earlier refusal separately", async () => {
  const answer = taskSteps();
  const dispatch = fakeDispatchFetch(
    serveSteps(
      answer,
      Response.json({
        issue: "LEG-1",
        revision: 12,
        state: "open",
        disposition: null,
        blockers: [
          { rule: "CLOSE_CHILD_OPEN", keys: ["LEG-7"], count: 2, private_key: "HIDDEN-9" },
          { rule: "CLOSE_CHECK_PENDING", keys: [], count: 1 },
        ],
        request: { ...refusedClose, private_reason: "Private explanation" },
      })
    )
  );
  const result = await runSteps(dispatch);
  expect(result.text).toMatch(/CLOSE_CHILD_OPEN.*2.*LEG-7/u);
  expect(result.text).toMatch(/CLOSE_CHECK_PENDING.*1/u);
  const request = result.text.split("\n").find((line) => line.includes("CLOSE_CHECK_FAILED"));
  expect(request).toContain("Refused");
  expect(request).toContain("close-request-author");
  expect(request).toContain(refusedClose.request_id);
  expect(request).toContain("revision 11");
  expect(request).toContain(refusedClose.answered_at);
  expect(request).toContain("The earlier check failed.");
  expect(result.text).not.toMatch(/Private explanation|HIDDEN-9/u);
  expect(result.details).toEqual({
    ...answer,
    verified_close: {
      issue: "LEG-1",
      revision: 12,
      state: "open",
      disposition: null,
      blockers: [
        { rule: "CLOSE_CHILD_OPEN", keys: ["LEG-7"], count: 2 },
        { rule: "CLOSE_CHECK_PENDING", keys: [], count: 1 },
      ],
      request: refusedClose,
    },
  });
  expect(dispatch.paths).toEqual([STEPS_PATH, CLOSE_PATH]);
});

test("verified close in dispatch steps keeps old-server text and structured output", async () => {
  const dispatch = fakeDispatchFetch(serveSteps({ issue: "LEG-1", tasks: [] }));
  const result = await runSteps(dispatch);
  expect(result.text).toBe("LEG-1: 0 steps in 0 tasks");
  expect(result.details).toEqual({ issue: "LEG-1", tasks: [] });
  expect(dispatch.paths).toEqual([STEPS_PATH, CLOSE_PATH]);
});

test("verified close in dispatch steps reports an unavailable read alongside the original steps", async () => {
  const tasks = [{ task: "default", needs: null, document: null, steps: [implementer] }];
  const answer = { ...taskSteps(), tasks };
  const dispatch = fakeDispatchFetch(
    serveSteps(
      answer,
      Response.json({ code: "UNAVAILABLE", error: "Close state unavailable" }, { status: 503 })
    )
  );
  const result = await runSteps(dispatch);
  expect(result.text).toContain("Verified close is unavailable.");
  expect(result.text).toContain("LEG-1: 1 steps in 1 tasks");
  expect(result.text).toContain("implementer implementation attempt 1");
  expect(result.text).not.toMatch(/Closed (with|without) verification/u);
  expect(result.details).toEqual(answer);
  expect(dispatch.paths).toEqual([STEPS_PATH, CLOSE_PATH]);
});

function runSteps(dispatch: FakeDispatchFetch) {
  return executeDispatchTool({
    tool: "dispatch_steps",
    args: { issue: "LEG-1" },
    cwd: "/workspace",
    host: "omp",
    sessionId: "session-1",
    config,
    env: {},
    exec: async (file, args) => {
      throw new Error(`unexpected command: ${file} ${args.join(" ")}`);
    },
    fetchImpl: dispatch.fetchImpl,
    sleep: async () => {},
  });
}

async function readSteps(answer: IssueSteps) {
  const dispatch = fakeDispatchFetch(serveSteps(answer));
  const result = await runSteps(dispatch);
  return {
    result,
    requests: dispatch.calls.map((call) => `${call.method} ${call.url.pathname}`),
  };
}

describe("dispatch steps", () => {
  // If this test fails because it is brittle, delete it.
  test("an issue with no plan prints a header, then one line per run, a running step running", async () => {
    const answer: IssueSteps = {
      issue: "LEG-1",
      tasks: [{ task: "default", needs: null, document: null, steps: [implementer, tester] }],
    };

    const { result, requests } = await readSteps(answer);

    expect(requests).toEqual([`GET ${STEPS_PATH}`, `GET ${CLOSE_PATH}`]);
    expect(result.text).toBe(
      [
        "LEG-1: 2 steps in 1 tasks",
        "default 2 step implementer implementation attempt 1 legion-leg-leg-1-implementer anthropic/claude-opus-5 2026-11-16T09:00:00Z 2026-11-16T09:40:00Z passed set - answered unknown",
        "default 3 step tester testing attempt 1 legion-leg-leg-1-tester - 2026-11-16T10:00:00Z running running set - answered running",
      ].join("\n")
    );
    expect(result.details).toEqual({ issue: "LEG-1", tasks: answer.tasks });
  });

  test("a field with no value prints -, the start of a run with none among them", async () => {
    const answer: IssueSteps = {
      issue: "LEG-1",
      tasks: [
        { task: "default", needs: null, document: null, steps: [implementer, mergedByGitHub] },
      ],
    };

    const { result } = await readSteps(answer);

    expect(result.text.split("\n")[2]).toBe(
      "default 0 merge merger - attempt 1 - - - 2026-11-16T12:00:00Z passed set - answered unknown"
    );
  });

  // If this test fails because it is brittle, delete it.
  test("a run names the profile of its agent's launch where its record names one, and none otherwise", async () => {
    const { profile: _held, ...older } = implementer;
    const answer: IssueSteps = {
      issue: "LEG-1",
      tasks: [
        {
          task: "default",
          needs: null,
          document: null,
          steps: [
            {
              ...implementer,
              profile: "rebuilt",
              start_commit: "a1b2c3d4e5f6",
              end_commit: "b2c3d4e5f6a7",
              fix_check: "ci / go test",
            },
            {
              ...implementer,
              id: "6a2c4e8f-1b3d-5f7a-9c2e-4d6f8a0b2c49",
              attempt: 2,
              profile: "legacy",
            },
            implementer,
            older as StepRecord,
          ],
        },
      ],
    };

    const { result } = await readSteps(answer);

    const line = "default 2 step implementer implementation attempt";
    const run =
      "legion-leg-leg-1-implementer anthropic/claude-opus-5 2026-11-16T09:00:00Z 2026-11-16T09:40:00Z passed set - answered unknown";
    expect(result.text.split("\n").slice(1)).toEqual([
      `${line} 1 ${run} profile rebuilt at a1b2c3d4e5..b2c3d4e5f6 fix of "ci / go test"`,
      `${line} 2 ${run} profile legacy`,
      `${line} 1 ${run}`,
      `${line} 1 ${run}`,
    ]);
  });

  // If this test fails because it is brittle, delete it.
  test("a run names the pull request it worked on where its record names one, and none otherwise", async () => {
    const { repo: _repo, pull_request: _number, ...older } = implementer;
    const answer: IssueSteps = {
      issue: "LEG-1",
      tasks: [
        {
          task: "default",
          needs: null,
          document: null,
          steps: [
            { ...fixRun, attempt: 1, profile: "rebuilt", repo: "acme/widgets", pull_request: 12 },
            { ...implementer, attempt: 2, repo: "acme/widgets", pull_request: 13 },
            implementer,
            older as StepRecord,
          ],
        },
      ],
    };

    const { result } = await readSteps(answer);

    const line = "default 2 step implementer implementation attempt";
    const run =
      "legion-leg-leg-1-implementer anthropic/claude-opus-5 2026-11-16T09:00:00Z 2026-11-16T09:40:00Z passed set - answered unknown";
    expect(result.text.split("\n").slice(1)).toEqual([
      `${line} 1 legion-leg-leg-1-implementer anthropic/claude-opus-5 2026-11-16T10:30:00Z 2026-11-16T10:50:00Z passed set - answered unknown profile rebuilt pr acme/widgets#12 at a1b2c3d4e5..b2c3d4e5f6 fix of k-ci`,
      `${line} 2 ${run} pr acme/widgets#13`,
      `${line} 1 ${run}`,
      `${line} 1 ${run}`,
    ]);
  });

  // If this test fails because it is brittle, delete it.
  test("the five records end in their set model and their answers", async () => {
    const records: readonly StepRecord[] = [
      { ...implementer, id: "0a1b2c3d-4e5f-5a6b-8c7d-9e0f1a2b3c4d", model: "X" },
      { ...tester, id: "1b2c3d4e-5f6a-5b7c-9d8e-0f1a2b3c4d5e" },
      {
        ...implementer,
        id: "2c3d4e5f-6a7b-5c8d-8e9f-1a2b3c4d5e6f",
        attempt: 2,
        model: "A",
        set_model: "A",
      },
      {
        ...implementer,
        id: "3d4e5f6a-7b8c-5d9e-9f0a-2b3c4d5e6f7a",
        attempt: 3,
        model: "A",
        set_model: "A",
        answers: [
          { model: "A", calls: 41 },
          { model: "B", calls: 3 },
        ],
      },
      {
        ...implementer,
        id: "4e5f6a7b-8c9d-5e0f-8a1b-3c4d5e6f7a8b",
        attempt: 4,
        model: "",
        set_model: "A",
        answers: [],
      },
    ];
    const firstWords = [
      "default 2 step implementer implementation attempt 1 legion-leg-leg-1-implementer X 2026-11-16T09:00:00Z 2026-11-16T09:40:00Z passed",
      "default 3 step tester testing attempt 1 legion-leg-leg-1-tester - 2026-11-16T10:00:00Z running running",
      "default 2 step implementer implementation attempt 2 legion-leg-leg-1-implementer A 2026-11-16T09:00:00Z 2026-11-16T09:40:00Z passed",
      "default 2 step implementer implementation attempt 3 legion-leg-leg-1-implementer A 2026-11-16T09:00:00Z 2026-11-16T09:40:00Z passed",
      "default 2 step implementer implementation attempt 4 legion-leg-leg-1-implementer - 2026-11-16T09:00:00Z 2026-11-16T09:40:00Z passed",
    ];
    const ends = [
      "set - answered unknown",
      "set - answered running",
      "set A answered unknown",
      "set A answered A=41(93%),B=3(7%)",
      "set A answered none",
    ];
    const answer: IssueSteps = {
      issue: "LEG-1",
      tasks: [{ task: "default", needs: null, document: null, steps: [...records] }],
    };

    const { result } = await readSteps(answer);

    const lines = result.text.split("\n").slice(1);
    expect(lines).toHaveLength(records.length);
    for (const [index, line] of lines.entries()) {
      const words = line.split(" ");
      expect(words, line).toHaveLength(16);
      expect(words.slice(0, 12).join(" "), line).toBe(firstWords[index]);
      expect(words.slice(12).join(" "), line).toBe(ends[index]);
    }
    expect(result.details).toEqual({ issue: "LEG-1", tasks: answer.tasks });
  });

  test("a record that holds neither key ends set - answered unknown", async () => {
    const { set_model: _setModel, answers: _answers, ...older } = implementer;

    const { result } = await readSteps({
      issue: "LEG-1",
      tasks: [{ task: "default", needs: null, document: null, steps: [older as StepRecord] }],
    });

    expect(result.text.split("\n")[1]).toBe(
      "default 2 step implementer implementation attempt 1 legion-leg-leg-1-implementer anthropic/claude-opus-5 2026-11-16T09:00:00Z 2026-11-16T09:40:00Z passed set - answered unknown"
    );
  });

  test("a task or a role that is empty prints -", async () => {
    const { result } = await readSteps({
      issue: "LEG-1",
      tasks: [
        {
          task: "default",
          needs: null,
          document: null,
          steps: [{ ...implementer, task: "", role: "" }],
        },
      ],
    });

    expect(result.text.split("\n")[1]).toBe(
      "- 2 step - implementation attempt 1 legion-leg-leg-1-implementer anthropic/claude-opus-5 2026-11-16T09:00:00Z 2026-11-16T09:40:00Z passed set - answered unknown"
    );
  });

  test("an issue in an experiment prints its variant once, above its steps", async () => {
    const drawn = { experiment: "planning", variant: "b" };
    const answer: IssueSteps = {
      issue: "LEG-1",
      tasks: [
        {
          task: "default",
          needs: null,
          document: null,
          steps: [
            { ...implementer, ...drawn },
            { ...tester, ...drawn },
          ],
        },
      ],
    };

    const { result } = await readSteps(answer);

    expect(result.text).toBe(
      [
        "LEG-1: 2 steps in 1 tasks",
        "Experiment planning: variant b.",
        "default 2 step implementer implementation attempt 1 legion-leg-leg-1-implementer anthropic/claude-opus-5 2026-11-16T09:00:00Z 2026-11-16T09:40:00Z passed set - answered unknown",
        "default 3 step tester testing attempt 1 legion-leg-leg-1-tester - 2026-11-16T10:00:00Z running running set - answered running",
      ].join("\n")
    );
  });

  test("the variant printed is the one the newest run's records name", async () => {
    const answer: IssueSteps = {
      issue: "LEG-1",
      tasks: [
        {
          task: "default",
          needs: null,
          document: null,
          steps: [
            { ...implementer, experiment: "planning", variant: "a" },
            { ...tester, generation: 2 },
            {
              ...implementer,
              id: "8e2c4a6b-1d3f-5b7a-9c0e-2f4a6c8e0b13",
              generation: 2,
              experiment: "planning",
              variant: "b",
            },
          ],
        },
      ],
    };

    const { result } = await readSteps(answer);

    expect(result.text.split("\n")[1]).toBe("Experiment planning: variant b.");
  });

  test("a retro's rating and its reason reach the details, and its line keeps the columns", async () => {
    const answer: IssueSteps = {
      issue: "LEG-1",
      tasks: [{ task: "default", needs: null, document: null, steps: [implementer, ratedRetro] }],
    };

    const { result } = await readSteps(answer);

    expect(result.text.split("\n")[2]).toBe(
      "default 0 retro implementer - attempt 1 legion-leg-leg-1-implementer anthropic/claude-opus-5 2026-11-16T11:30:00Z 2026-11-16T11:45:00Z passed set - answered unknown"
    );
    expect(result.details).toEqual({
      issue: "LEG-1",
      tasks: [{ task: "default", needs: null, document: null, steps: [implementer, ratedRetro] }],
    });
  });

  test("a fix's line ends with its commits and the check it fixes", async () => {
    const answer: IssueSteps = {
      issue: "LEG-1",
      tasks: [{ task: "default", needs: null, document: null, steps: [implementer, fixRun] }],
    };

    const { result } = await readSteps(answer);

    expect(result.text.split("\n")[2]).toBe(
      "default 2 step implementer implementation attempt 2 legion-leg-leg-1-implementer anthropic/claude-opus-5 2026-11-16T10:30:00Z 2026-11-16T10:50:00Z passed set - answered unknown at a1b2c3d4e5..b2c3d4e5f6 fix of k-ci"
    );
    expect(result.details).toEqual({ issue: "LEG-1", tasks: answer.tasks });
  });

  test("a run with no check prints no fix of, and a run with no commit prints no at", async () => {
    const answer: IssueSteps = {
      issue: "LEG-1",
      tasks: [
        {
          task: "default",
          needs: null,
          document: null,
          steps: [implementer, { ...fixRun, fix_check: null }, { ...tester, start_commit: HEAD_Y }],
        },
      ],
    };

    const { result } = await readSteps(answer);
    const [, uncommitted, unchecked, running] = result.text.split("\n");

    expect(uncommitted).toBe(
      "default 2 step implementer implementation attempt 1 legion-leg-leg-1-implementer anthropic/claude-opus-5 2026-11-16T09:00:00Z 2026-11-16T09:40:00Z passed set - answered unknown"
    );
    expect(unchecked).toBe(
      "default 2 step implementer implementation attempt 2 legion-leg-leg-1-implementer anthropic/claude-opus-5 2026-11-16T10:30:00Z 2026-11-16T10:50:00Z passed set - answered unknown at a1b2c3d4e5..b2c3d4e5f6"
    );
    expect(running).toBe(
      "default 3 step tester testing attempt 1 legion-leg-leg-1-tester - 2026-11-16T10:00:00Z running running set - answered running at b2c3d4e5f6..-"
    );
  });

  test("a check id that is no plain word prints as one JSON string, and the line keeps its lines", async () => {
    const forged = "default 9 step reviewer review attempt 1 - - - - failed";
    for (const [check, printed] of [
      ["k-ci", "k-ci"],
      ["ci / go test (1.27)", '"ci / go test (1.27)"'],
      ['the check "k-ci"', '"the check \\"k-ci\\""'],
      [`k-ci\n${forged}`, `"k-ci\\n${forged}"`],
      [`k-ci\u0085${forged}`, `"k-ci\\u0085${forged}"`],
      [`k-ci\u2028${forged}`, `"k-ci\\u2028${forged}"`],
      [`k-ci\u2029${forged}`, `"k-ci\\u2029${forged}"`],
      [`k-ci\u202e${forged}`, `"k-ci\\u202e${forged}"`],
      ["k-ci\u2066x\u2069", '"k-ci\\u2066x\\u2069"'],
      ["k\u200d-ci", '"k\\u200d-ci"'],
      ["k-ci\ufe0f", '"k-ci\\ufe0f"'],
      ["k-ci\u034f", '"k-ci\\u034f"'],
      ["k-ci\u3164", '"k-ci\\u3164"'],
      ["k-ci\u115f", '"k-ci\\u115f"'],
      ["k-ci\u1160", '"k-ci\\u1160"'],
      ["k-ci\uffa0", '"k-ci\\uffa0"'],
      ["k-ci\u2800", '"k-ci\\u2800"'],
      ["k-ci##[set-output]", '"k-ci##\\u005bset-output]"'],
    ] as const) {
      const { result } = await readSteps({
        issue: "LEG-1",
        tasks: [
          {
            task: "default",
            needs: null,
            document: null,
            steps: [{ ...fixRun, fix_check: check }],
          },
        ],
      });

      const lines = result.text.split("\n");
      expect(lines, JSON.stringify(check)).toHaveLength(2);
      expect(lines[1], JSON.stringify(check)).toBe(
        "default 2 step implementer implementation attempt 2 legion-leg-leg-1-implementer " +
          `anthropic/claude-opus-5 2026-11-16T10:30:00Z 2026-11-16T10:50:00Z passed set - answered unknown at a1b2c3d4e5..b2c3d4e5f6 fix of ${printed}`
      );
      expect(result.details, JSON.stringify(check)).toEqual({
        issue: "LEG-1",
        tasks: [
          {
            task: "default",
            needs: null,
            document: null,
            steps: [{ ...fixRun, fix_check: check }],
          },
        ],
      });
    }
  });

  test("an ended run prints the result Dispatch stored, a word the read's type holds", async () => {
    // @ts-expect-error - a word Dispatch never stores is no result.
    const notStored: StepRecord["result"] = "skipped";
    void notStored;

    const ended: readonly StepRecord[] = [
      implementer,
      { ...implementer, result: "failed", returned_to: 1, report: null },
      { ...implementer, result: "stopped", report: null },
    ];
    for (const run of ended) {
      const { result } = await readSteps({
        issue: "LEG-1",
        tasks: [{ task: "default", needs: null, document: null, steps: [run] }],
      });

      expect(result.text.split("\n")[1], run.result).toEndWith(
        ` 2026-11-16T09:40:00Z ${run.result} set - answered unknown`
      );
    }
  });

  test("a retro's run prints its kind at place 0, a kind the read's type holds", async () => {
    // @ts-expect-error - a kind Dispatch never stores is no kind.
    const notStored: StepRecord["kind"] = "pause";
    void notStored;
    const retro: StepRecord = {
      ...implementer,
      id: "6e8a0c2e-4b6d-5f8a-9c1e-3a5c7e9b1d47",
      step: 0,
      kind: "retro",
      type: "",
      started_at: "2026-11-16T11:30:00Z",
      ended_at: "2026-11-16T11:45:00Z",
      report: null,
    };

    const { result } = await readSteps({
      issue: "LEG-1",
      tasks: [{ task: "default", needs: null, document: null, steps: [implementer, retro] }],
    });

    expect(result.text.split("\n")[2]).toBe(
      "default 0 retro implementer - attempt 1 legion-leg-leg-1-implementer anthropic/claude-opus-5 2026-11-16T11:30:00Z 2026-11-16T11:45:00Z passed set - answered unknown"
    );
  });

  // If this test fails because it is brittle, delete it.
  test("each task's runs print together, in the order the read lists the tasks", async () => {
    const answer: IssueSteps = {
      issue: "LEG-1",
      tasks: [
        { task: "docs", needs: null, document: null, steps: [docsDraft, docsReview] },
        { task: "default", needs: null, document: null, steps: [implementer] },
      ],
    };

    const { result } = await readSteps(answer);

    expect(result.text).toBe(
      [
        "LEG-1: 3 steps in 2 tasks",
        "docs 1 step implementer implementation attempt 1 legion-leg-leg-1-implementer anthropic/claude-opus-5 2026-11-16T08:00:00Z 2026-11-16T08:30:00Z passed set - answered unknown",
        "docs 2 step reviewer review attempt 2 legion-leg-leg-1-reviewer openai/gpt-6.1-sol 2026-11-16T11:00:00Z 2026-11-16T11:20:00Z failed set - answered unknown",
        "default 2 step implementer implementation attempt 1 legion-leg-leg-1-implementer anthropic/claude-opus-5 2026-11-16T09:00:00Z 2026-11-16T09:40:00Z passed set - answered unknown",
      ].join("\n")
    );
    expect(result.details).toEqual({ issue: "LEG-1", tasks: answer.tasks });
  });

  // If this test fails because it is brittle, delete it.
  test("each task of the plan prints its needs and the state of each planned step", async () => {
    const implementing: StepRecord = {
      ...implementer,
      step: 1,
      task: "a",
      ended_at: null,
      result: "",
      model: "",
    };
    const answer: IssueSteps = {
      issue: "LEG-1",
      tasks: [
        {
          task: "a",
          needs: [],
          document: null,
          planned: [
            { step: 1, name: "implementer", state: "running" },
            { step: 2, name: "reviewer", state: "not started" },
          ],
          steps: [implementing],
        },
        {
          task: "b",
          needs: ["a"],
          document: null,
          planned: [{ step: 1, name: "tester", state: "not started" }],
          steps: [],
        },
      ],
    };

    const { result } = await readSteps(answer);

    expect(result.text).toBe(
      [
        "LEG-1: 1 steps in 2 tasks",
        "task a needs []: 1 implementer running, 2 reviewer not started",
        "a 1 step implementer implementation attempt 1 legion-leg-leg-1-implementer - 2026-11-16T09:00:00Z running running set - answered running",
        "task b needs [a]: 1 tester not started",
      ].join("\n")
    );
    expect(result.details).toEqual({ issue: "LEG-1", tasks: answer.tasks });
  });

  test("a task whose needs are not recorded says so", async () => {
    const answer: IssueSteps = {
      issue: "LEG-1",
      tasks: [
        {
          task: "default",
          needs: null,
          document: null,
          planned: [{ step: 1, name: "implementer", state: "passed" }],
          steps: [{ ...implementer, step: 1 }],
        },
      ],
    };

    const { result } = await readSteps(answer);

    expect(result.text.split("\n")[1]).toBe("task default needs -: 1 implementer passed");
  });

  test("an issue in an experiment prints its variant above the first task's needs", async () => {
    const answer: IssueSteps = {
      issue: "LEG-1",
      tasks: [
        {
          task: "default",
          needs: [],
          document: null,
          planned: [{ step: 1, name: "implementer", state: "passed" }],
          steps: [{ ...implementer, step: 1, experiment: "planning", variant: "b" }],
        },
      ],
    };

    const { result } = await readSteps(answer);

    expect(result.text.split("\n").slice(0, 3)).toEqual([
      "LEG-1: 1 steps in 1 tasks",
      "Experiment planning: variant b.",
      "task default needs []: 1 implementer passed",
    ]);
  });

  test("a planned step prints the state Dispatch answers", async () => {
    const reviewed: StepRecord = {
      ...docsReview,
      task: "default",
      attempt: 1,
      result: "passed",
      returned_to: null,
    };
    const answer: IssueSteps = {
      issue: "LEG-1",
      tasks: [
        {
          task: "default",
          needs: [],
          document: null,
          planned: [
            { step: 1, name: "implementer", state: "passed" },
            { step: 2, name: "reviewer", state: "not started" },
          ],
          steps: [reviewed, { ...implementer, step: 1, generation: 2 }],
        },
      ],
    };

    const { result } = await readSteps(answer);

    expect(result.text.split("\n")[1]).toBe(
      "task default needs []: 1 implementer passed, 2 reviewer not started"
    );
  });

  test("a task named nothing is told apart from a task that needs none", async () => {
    const answer: IssueSteps = {
      issue: "LEG-1",
      tasks: [
        {
          task: "nothing",
          needs: [],
          document: null,
          planned: [{ step: 1, name: "implementer", state: "not started" }],
          steps: [],
        },
        {
          task: "a",
          needs: ["nothing"],
          document: null,
          planned: [{ step: 1, name: "tester", state: "not started" }],
          steps: [],
        },
        {
          task: "c",
          needs: ["a", "nothing"],
          document: null,
          planned: [{ step: 1, name: "reviewer", state: "not started" }],
          steps: [],
        },
      ],
    };

    const { result } = await readSteps(answer);

    expect(result.text).toBe(
      [
        "LEG-1: 0 steps in 3 tasks",
        "task nothing needs []: 1 implementer not started",
        "task a needs [nothing]: 1 tester not started",
        "task c needs [a,nothing]: 1 reviewer not started",
      ].join("\n")
    );
  });

  function planningEvidence(issue: string) {
    const id = `${issue}-planner-attempt`;
    const session = `${issue}-planner-session`;
    return {
      slot: {
        id: "@plan",
        key: "@plan",
        attempt: id,
        readiness_revision: 2,
        cancelled: false,
        ready: false,
        launch_ready: false,
        requires_delivery: false,
        produces_work: false,
      },
      attempts: [
        {
          id,
          issue,
          task: "@plan",
          task_key: "@plan",
          definition: {
            id: "@plan",
            role: "planner",
            guidance: { skills: "", docs: "" },
            role_prompt: null,
          },
          inputs: [],
          launches: [
            {
              number: 1,
              session,
              retired: false,
              placement: {
                workspace: "worktree" as const,
                place_key: "planner-worktree",
                repository: "acme/widgets",
                revision: HEAD_X,
              },
            },
          ],
          reports: [
            {
              id: `${issue}-planner-report`,
              issue,
              run: id,
              launch: 1,
              session,
              summary: `Plan notes for ${issue}`,
              status: "accepted" as const,
              commit: HEAD_Y,
              body: "{}",
            },
          ],
          current: true,
          pass_stands: false,
          delivered: false,
          independent_for: [],
          findings: [],
        },
      ],
    };
  }

  function expectPlannerEvidence(text: string, issue: string) {
    expect(text).toContain(`Current attempt ${issue}-planner-attempt on ${issue}`);
    expect(text).toContain("Role planner");
    expect(text).toContain(`session ${issue}-planner-session at acme/widgets ${HEAD_X}`);
    expect(text).toContain(`accepted report ${issue}-planner-report by ${issue}-planner-session`);
    expect(text).toContain(`Revision ${HEAD_Y}`);
  }

  test("planner-only Steps renders planner attempt evidence", async () => {
    const planning = planningEvidence("LEG-1");
    const plannerOnly = { issue: "LEG-1", tasks: [], planning };
    const { result: planner } = await readSteps(plannerOnly);
    expect(planner.text).toContain("Planning @plan · Held");
    expectPlannerEvidence(planner.text, "LEG-1");
    expect(planner.details).toEqual({ issue: "LEG-1", tasks: [], planning });
  });

  test("the legacy Steps formatter with planner history remains positional", async () => {
    const planning = planningEvidence("LEG-1");

    const legacy = {
      issue: "LEG-1",
      tasks: [{ task: "default", needs: null, document: null, steps: [implementer] }],
    };
    const { result: before } = await readSteps(legacy);
    const legacyWithPlanner = { ...legacy, planning };
    const { result: withPlanner } = await readSteps(legacyWithPlanner);
    expect(withPlanner.text).toBe(before.text);
    expect(withPlanner.details).toEqual({ issue: "LEG-1", tasks: legacy.tasks, planning });
  });

  test("dispatch steps shows planner attempt evidence for a bound child without a work plan", async () => {
    const definition = {
      id: "outside",
      role: "implementer",
      guidance: { skills: "", docs: "" },
      role_prompt: null,
      needs: null,
      attesters: null,
      child_issue: "LEG-7",
    };
    const child = {
      issue: "LEG-7",
      status: "in_progress",
      open: true,
      labeled: false,
      task_key: "outside",
      workflow: null,
      planning: planningEvidence("LEG-7"),
    };
    const answer = taskSteps();
    const workflow = answer.task_workflow;
    if (workflow === undefined) throw new Error("the delegated task needs a workflow");
    const { result, requests } = await readSteps({
      ...answer,
      task_workflow: {
        ...workflow,
        plan: { ...workflow.plan, tasks: [definition] },
        tasks: [
          {
            id: "outside",
            key: "outside",
            readiness_revision: 1,
            cancelled: false,
            ready: false,
            launch_ready: false,
            requires_delivery: false,
            produces_work: true,
          },
        ],
        children: [child],
      },
    });
    expect(result.text).toContain("Child LEG-7");
    expectPlannerEvidence(result.text, "LEG-7");
    expect(requests).toEqual([`GET ${STEPS_PATH}`, `GET ${CLOSE_PATH}`]);
  });

  test("an issue with no plan and no step prints 0 steps in 0 tasks", async () => {
    for (const answer of [
      { issue: "LEG-1", tasks: [] },
      { issue: "LEG-1", tasks: null },
    ]) {
      const { result } = await readSteps(answer);

      expect(result.text, JSON.stringify(answer)).toBe("LEG-1: 0 steps in 0 tasks");
      expect(result.details, JSON.stringify(answer)).toEqual({ issue: "LEG-1", tasks: [] });
    }
  });

  test("a Dispatch with no steps route fails the read, and answers no steps", async () => {
    const dispatch = fakeDispatchFetch({
      handler: (call) =>
        Response.json(
          {
            code: "NOT_FOUND",
            error: `no route for ${call.method} ${call.url.pathname}`,
            hint: "GET /api/v1 lists every route",
          },
          { status: 404 }
        ),
    });

    await expect(runSteps(dispatch)).rejects.toBeInstanceOf(DispatchNoRouteError);
    expect(new Set(dispatch.calls.map((call) => `${call.method} ${call.url.pathname}`))).toEqual(
      new Set([`GET ${STEPS_PATH}`])
    );
  });

  test("a task whose list of runs is null holds no run, beside a task that holds one", async () => {
    const answer: IssueSteps = {
      issue: "LEG-1",
      tasks: [
        { task: "docs", needs: null, document: null, steps: null },
        { task: "default", needs: null, document: null, steps: [implementer] },
      ],
    };

    const { result } = await readSteps(answer);

    expect(result.text).toBe(
      [
        "LEG-1: 1 steps in 2 tasks",
        "default 2 step implementer implementation attempt 1 legion-leg-leg-1-implementer anthropic/claude-opus-5 2026-11-16T09:00:00Z 2026-11-16T09:40:00Z passed set - answered unknown",
      ].join("\n")
    );
    expect(result.details).toEqual({
      issue: "LEG-1",
      tasks: [
        { task: "docs", needs: null, document: null, steps: [] },
        { task: "default", needs: null, document: null, steps: [implementer] },
      ],
    });
  });
});

describe("dispatch steps on the command line", () => {
  const makeDirectory = temporaryDirectories("dispatch-steps");
  const servers: FakeDispatchServer<unknown>[] = [];
  afterEach(() => {
    for (const server of servers.splice(0)) server.stop();
  });

  let stateDir = "";
  beforeEach(() => {
    stateDir = makeDirectory();
  });

  function dispatchServing(options: FakeDispatchOptions): FakeDispatchServer<unknown> {
    const server = startFakeDispatch(options);
    servers.push(server);
    return server;
  }

  async function run(
    server: FakeDispatchServer<unknown>,
    argv: readonly string[]
  ): Promise<{ code: number; stdout: string }> {
    let stdout = "";
    const code = await runDispatchCli(
      argv,
      {
        HOME: stateDir,
        DISPATCH_HOST: "omp",
        DISPATCH_SESSION_ID: "ses-1",
        DISPATCH_URL: server.url,
        DISPATCH_TOKEN: fixtureSecret("dsp"),
        DISPATCH_STATE_DIR: stateDir,
      },
      {
        stdout: (text) => {
          stdout += text;
        },
        stderr: () => {},
        readText: (path) => readFileSync(path, "utf-8"),
        cwd: stateDir,
      }
    );
    return { code, stdout };
  }

  test("--issue and a bare key read the same steps and print them, exit 0", async () => {
    const answer: IssueSteps = {
      issue: "LEG-1",
      tasks: [{ task: "default", needs: null, document: null, steps: [implementer, tester] }],
    };
    for (const argv of [
      ["steps", "--issue", "LEG-1"],
      ["steps", "LEG-1"],
    ]) {
      const label = argv.join(" ");
      const server = dispatchServing(serveSteps(answer));

      const { code, stdout } = await run(server, argv);

      expect(code, label).toBe(0);
      expect(
        server.reads.map((url) => url.pathname),
        label
      ).toEqual([STEPS_PATH, CLOSE_PATH]);
      expect(stdout, label).toContain(
        [
          "LEG-1: 2 steps in 1 tasks",
          "default 2 step implementer implementation attempt 1 legion-leg-leg-1-implementer anthropic/claude-opus-5 2026-11-16T09:00:00Z 2026-11-16T09:40:00Z passed set - answered unknown",
          "default 3 step tester testing attempt 1 legion-leg-leg-1-tester - 2026-11-16T10:00:00Z running running set - answered running",
        ].join("\n")
      );
    }
  });

  test("both positional readers accept legacy formatter output with a verified close", async () => {
    const model = "anthropic/claude-opus-5";
    const runRecord = {
      ...implementer,
      step: 1,
      model,
      set_model: model,
      answers: [{ model, calls: 1 }],
      experiment: "rollout",
      variant: "control",
    };
    const steps = {
      issue: "LEG-1",
      tasks: [
        {
          task: "default",
          document: null,
          needs: null,
          steps: [runRecord, ratedRetro, mergedByGitHub],
        },
      ],
    } satisfies IssueSteps;
    const close = {
      issue: "LEG-1",
      revision: 12,
      state: "closed",
      disposition: "verified",
      blockers: [],
      request: { ...refusedClose, outcome: "closed", code: null, reason: "", revision: 12 },
    };
    const routes = {
      [STEPS_PATH]: steps,
      [CLOSE_PATH]: close,
      "/api/v1/projects/LEG/plans": {
        project: "LEG",
        issues: [
          {
            issue: "LEG-1",
            closed_at: mergedByGitHub.ended_at,
            plan: {
              source: "default",
              tasks: [{ id: "default", steps: ["implementer"] }],
            },
            ratings: [],
            duration_seconds: 10_800,
            failed_steps: 0,
            set_model_steps: { on: 1, off: 0, unknown: 1 },
          },
        ],
      },
    };
    const server = dispatchServing({ routes });
    const formattedSteps = await run(server, ["steps", "--issue", "LEG-1"]);
    const formattedPlans = await run(server, [
      "plans",
      "--project",
      "LEG",
      "--since",
      "1970-01-01T00:00:00Z",
    ]);
    expect(formattedSteps.code).toBe(0);
    expect(formattedPlans.code).toBe(0);
    expect(server.reads.map((url) => url.pathname)).toContain(CLOSE_PATH);
    const structured = await runSteps(fakeDispatchFetch({ routes }));
    expect(structured.details).toEqual({ ...steps, verified_close: close });

    const stepsPath = join(stateDir, "steps.txt");
    const transcriptPath = join(stateDir, "transcript.jsonl");
    const agentsPath = join(stateDir, "agents.json");
    const logPath = join(stateDir, "daemon.jsonl");
    writeFileSync(stepsPath, formattedSteps.stdout);
    writeFileSync(join(stateDir, "plans.txt"), formattedPlans.stdout);
    writeFileSync(
      join(stateDir, "dispatch"),
      `#!/usr/bin/env bash
set -euo pipefail
case "$1" in
  steps|plans) cat -- "$STEPS_READER_FIXTURE/$1.txt" ;;
  *) exit 2 ;;
esac
`,
      { mode: 0o700 }
    );
    writeFileSync(
      transcriptPath,
      JSON.stringify({
        type: "message",
        timestamp: "2026-11-16T09:15:00Z",
        message: { role: "assistant", provider: "anthropic", model: "claude-opus-5" },
      })
    );
    writeFileSync(
      agentsPath,
      JSON.stringify({
        [runRecord.agent]: { harness: "omp", transcript: transcriptPath, setModel: model },
      })
    );
    const read = {
      msg: "workflow: a step used a read of its agent's calls",
      issue: "LEG-1",
      task: "default",
      kind: "step",
      place: 1,
      startedAt: runRecord.started_at,
      claim: runRecord.agent,
      generation: 1,
      final: false,
    };
    writeFileSync(
      logPath,
      [
        JSON.stringify({ ...read, side: "start", readAt: runRecord.started_at }),
        JSON.stringify({ ...read, side: "end", readAt: runRecord.ended_at, endedBy: "agent" }),
      ].join("\n")
    );
    const scripts = resolve(import.meta.dir, "../../../../scripts/e2e");
    const records = Bun.spawnSync(["bash", join(scripts, "step-records-read.sh"), "LEG-1"], {
      env: {
        ...process.env,
        PATH: `${stateDir}:${process.env.PATH ?? ""}`,
        STEPS_READER_FIXTURE: stateDir,
      },
    });
    const models = Bun.spawnSync([
      process.execPath,
      join(scripts, "lib/step-models-check.ts"),
      "--steps",
      "LEG-1",
      stepsPath,
      "--daemon-log",
      logPath,
      "--agents",
      agentsPath,
    ]);
    const recordText = new TextDecoder().decode(records.stdout);
    const modelText = new TextDecoder().decode(models.stdout);
    expect([records.exitCode, models.exitCode], `${recordText}\n${modelText}`).toEqual([0, 0]);
    expect(recordText).toContain("PASS: LEG-1: 3 records; steps 1 to 1");
    expect(modelText).toContain("c-real: PASS");
  });

  test.each([
    ["verified", "Closed with verification"],
    ["ordinary", "Closed without verification"],
  ] as const)(
    "verified close in dispatch steps distinguishes %s closure",
    async (disposition, label) => {
      const answer = taskSteps(false);
      const server = dispatchServing(
        serveSteps(
          answer,
          Response.json({
            issue: "LEG-1",
            revision: 12,
            state: "closed",
            disposition,
            blockers: [],
            request:
              disposition === "verified"
                ? { ...refusedClose, outcome: "closed", code: null, reason: "", revision: 12 }
                : null,
          })
        )
      );
      const { code, stdout } = await run(server, ["steps", "LEG-1"]);
      expect(code).toBe(0);
      expect(stdout).toContain(label);
      expect(stdout).not.toMatch(/CLOSE_CHECK_FAILED|The earlier check failed/u);
      if (disposition === "verified") expect(stdout).toContain("Accepted");
    }
  );

  test.each(["standing", "delivered", "older server"] as const)(
    "the command line shows canonical Steps references, recorded task readiness and launch observations (%s)",
    async (readiness) => {
      const delivered = readiness === "delivered";
      const readinessFields =
        readiness === "older server"
          ? {}
          : { work_ready: true, awaiting_delivery: readiness === "standing" };
      const planModel = "anthropic/planned-model";
      const executionModel = "openai/observed-model";
      const endedAt = "2026-11-16T09:30:00Z";
      const launchFacts =
        readiness === "older server" ? {} : { execution_model: executionModel, ended_at: endedAt };
      const unknownLaunch = { execution_model: null, ended_at: null };
      const definition = {
        id: "join",
        role: "joiner",
        type: "joining",
        model: planModel,
        needs: [],
        attesters: [],
        guidance: { skills: "", docs: "" },
        role_prompt: null,
      };
      const historical = {
        id: "receipt-older",
        issue: "LEG-1",
        run: "attempt-older",
        launch: 1,
        session: "session-old-author",
        summary: "Evidence from the original checkout",
        body: "",
        status: "historical" as const,
        verdict: "pass",
        recorded_at: "2026-11-16T09:31:00Z",
      };
      const fixLog = {
        source: "attempt-older",
        fix: "attempt-now",
        round: "round-now",
        repository: "acme/widgets",
        head: HEAD_X,
        check: "ci / test",
        job_name: null,
        serial: 2,
        log_url: "https://github.com/acme/widgets/actions/runs/20/job/42",
      };
      const earlierLog = {
        ...fixLog,
        source: "attempt-first",
        fix: "attempt-older",
        round: "round-old",
        head: HEAD_Y,
        serial: 1,
        log_url: "https://github.com/acme/widgets/actions/runs/10/job/21",
      };
      const unsafeHead = "e".repeat(40);
      const nullHead = "d".repeat(40);
      const unsafeLog = {
        ...fixLog,
        head: unsafeHead,
        check: "ci / lint",
        serial: 3,
        log_url: "javascript:alert(1)",
      };
      const noLog = { ...fixLog, head: nullHead, check: "ci / no log", serial: 4, log_url: null };
      const current = {
        id: "attempt-now",
        issue: "LEG-1",
        task: "join",
        task_key: "join",
        team_run: "team-now",
        team_project: "LEG",
        definition,
        inputs: [],
        launches: [
          {
            number: 1,
            session: "session-new-author",
            retired: false,
            ...unknownLaunch,
            placement: {
              workspace: "worktree" as const,
              place_key: "current-worktree",
              repository: "acme/widgets",
              revision: HEAD_Y,
            },
          },
        ],
        reports: [],
        current: true,
        pass_stands: !delivered,
        delivered,
        independent_for: [],
        findings: [],
      };
      const cancelledSlot = {
        id: "docs",
        key: "docs",
        attempt: "last-docs-attempt",
        team_project: "LEG",
        team_run: "team-before-stop",
        readiness_revision: 5,
        cancelled: true,
        cancel_reason: "Docs moved to the handbook.",
        ready: false,
        launch_ready: false,
        requires_delivery: false,
        produces_work: false,
      };
      const staleReasonSlot = {
        ...cancelledSlot,
        id: "tests",
        key: "tests",
        cancelled: false,
        closed_at: endedAt,
        cancel_reason: "An uncancelled slot must not publish this reason.",
      };
      const legacySlot = { ...cancelledSlot, id: "legacy", key: "legacy", cancel_reason: null };
      const answer = {
        issue: "LEG-1",
        tasks: [],
        task_workflow: {
          issue: "LEG-1",
          project: "LEG",
          revision: 12,
          open: true,
          plan: {
            id: "plan-current",
            issue: "LEG-1",
            generation: 1,
            source: "default",
            artifact_id: null,
            version: null,
            tasks: [definition],
          },
          tasks: [
            {
              id: "join",
              key: "join",
              attempt: current.id,
              team_run: current.team_run,
              team_project: current.team_project,
              readiness_revision: 4,
              cancelled: false,
              ready: false,
              launch_ready: true,
              requires_delivery: true,
              produces_work: true,
              ...readinessFields,
            },
            cancelledSlot,
            staleReasonSlot,
            legacySlot,
          ],
          attempts: [
            {
              ...current,
              id: "attempt-older",
              team_run: "team-old",
              current: false,
              pass_stands: false,
              delivered: false,
              launches: [
                { number: 1, session: historical.session, retired: true, ...launchFacts },
                {
                  number: 2,
                  session: "session-retired-without-end",
                  retired: true,
                  ...unknownLaunch,
                },
                { number: 3, retired: true, ...unknownLaunch },
              ],
              reports: [historical],
            },
            { ...current, previous_attempt: "attempt-older" },
          ],
          grants: [],
          checks: [],
          pull_requests: [],
          failure_rounds: [],
          defects: [],
          ci_failures: [earlierLog, fixLog, unsafeLog, noLog],
        },
      } satisfies IssueSteps;
      const workflow = answer.task_workflow;
      const relatedWorkflow = {
        ...workflow,
        parent: { issue: "LEG-9", task_key: "owner" },
        children: [
          {
            task_key: "docs",
            issue: "LEG-7",
            status: "todo",
            open: true,
            labeled: false,
            workflow: null,
          },
          {
            task_key: "legacy",
            workflow: {
              ...workflow,
              issue: "LEG-8",
              plan: { ...workflow.plan, id: "legacy-child-plan", issue: "LEG-8" },
              tasks: [],
              attempts: [],
              ci_failures: [],
            },
          },
        ],
      };
      const server = dispatchServing(serveSteps({ ...answer, task_workflow: relatedWorkflow }));
      const { code, stdout } = await run(server, ["steps", "LEG-1"]);
      expect(code).toBe(0);
      expect(stdout).toContain("Task join (join): Team LEG team-now");
      expect(stdout).toContain("attempt-now");
      expect(stdout).toContain("attempt-older");
      expect(stdout).toContain("session-old-author");
      expect(stdout).toContain("Historical");
      expect(stdout).toContain("Evidence from the original checkout");
      expect(stdout.includes("Work ready")).toBe(readiness !== "older server");
      expect(stdout.includes("Awaiting delivery")).toBe(readiness === "standing");
      expect(stdout).toMatch(/Child LEG-7\nTask tests/u);
      expect(stdout).toMatch(/Child LEG-8\n {4}Selected default plan legacy-child-plan/u);
      expect(stdout).toContain("Parent LEG-9");
      expect(server.reads.map((url) => url.pathname)).toEqual([STEPS_PATH, CLOSE_PATH]);
      const [earlier, selected] = stdout.split("Current attempt attempt-now");
      const originalLaunch = earlier
        ?.split("\n")
        .find((line) => line.includes("Launch 1 (retired)"));
      expect(originalLaunch).toBeDefined();
      if (readiness === "older server") {
        expect(originalLaunch).not.toMatch(/Execution model|Ended/u);
      } else {
        expect(originalLaunch).toContain(`Execution model ${executionModel}`);
        expect(originalLaunch).toContain(`Ended ${endedAt}`);
        expect(earlier).toContain(`Plan model ${planModel}`);
      }
      const retiredWithoutEnd = earlier
        ?.split("\n")
        .find((line) => line.includes("Launch 2 (retired)"));
      expect(retiredWithoutEnd).toContain(
        "session session-retired-without-end · End time unavailable"
      );
      expect(retiredWithoutEnd).not.toMatch(/\bEnded\b/u);
      const retiredWithoutSession = earlier
        ?.split("\n")
        .find((line) => line.includes("Launch 3 (retired)"));
      expect(retiredWithoutSession).toBeDefined();
      expect(retiredWithoutSession).not.toMatch(/Ended|End time unavailable/u);
      expect(selected).not.toMatch(/Execution model|Ended/u);
      expect(selected).toMatch(
        /Launch 1[^\n]+session session-new-author[^\n]+ · End time unavailable/u
      );
      if (readiness !== "older server") {
        expect(originalLaunch).not.toContain("End time unavailable");
      }
      expect(selected).toContain(
        `Check log "ci / test" at acme/widgets ${HEAD_X} · https://github.com/acme/widgets/actions/runs/20/job/42`
      );
      expect(selected).toContain(`session session-new-author at acme/widgets ${HEAD_Y}`);
      expect(selected).not.toContain("/actions/runs/10/job/21");
      expect(earlier).toContain(
        `Check log "ci / test" at acme/widgets ${HEAD_Y} · https://github.com/acme/widgets/actions/runs/10/job/21`
      );
      expect(selected).toContain(`Check "ci / lint" at acme/widgets ${unsafeHead}`);
      expect(selected).toContain(`Check "ci / no log" at acme/widgets ${nullHead}`);
      expect(earlier).not.toContain("ci / no log");
      expect(earlier).not.toContain("ci / lint");
      expect(stdout).not.toContain("javascript:alert(1)");
      expect(stdout).toMatch(/Task docs \(docs\): Unheld\n {2}Cancelled/u);
      expect(stdout).toContain(`Task tests (tests): Unheld\n  Release closed ${endedAt}`);
      expect(stdout).toContain("Docs moved to the handbook.");
      expect(stdout).not.toContain(staleReasonSlot.cancel_reason);
      expect(stdout).toMatch(/Task legacy \(legacy\): Unheld\n {2}Cancelled(?:\n|$)/u);
    }
  );

  test("an issue with no plan and no step exits 0 and prints 0 steps in 0 tasks", async () => {
    const server = dispatchServing(serveSteps({ issue: "LEG-1", tasks: [] }));

    const { code, stdout } = await run(server, ["steps", "--issue", "LEG-1"]);

    expect(code).toBe(0);
    expect(stdout).toContain("LEG-1: 0 steps in 0 tasks");
  });

  test("a refusal of the read exits 1 with the refusal, and prints no steps", async () => {
    async function refused(server: FakeDispatchServer<unknown>, label: string, refusal: string) {
      const { code, stdout } = await run(server, ["steps", "--issue", "LEG-1"]);

      expect(code, label).toBe(1);
      expect(
        server.reads.map((url) => url.pathname),
        label
      ).toEqual([STEPS_PATH]);
      expect(stdout, label).toContain(refusal);
      expect(stdout, label).not.toContain("steps in");
    }

    for (const [status, code, error] of [
      [401, "UNAUTHORIZED", "invalid bearer token"],
      [500, "INTERNAL", "internal server error"],
    ] as const) {
      const server = dispatchServing({ handler: () => Response.json({ code, error }, { status }) });
      await refused(server, String(status), `${code}: ${error}`);
    }

    const page = dispatchServing({
      handler: () =>
        new Response("<html><body><h1>502 Bad Gateway</h1></body></html>", {
          status: 502,
          statusText: "Bad Gateway",
          headers: { "Content-Type": "text/html" },
        }),
    });
    await refused(
      page,
      "502 page",
      `HTTP_502: GET ${page.url}${STEPS_PATH} answered 502 Bad Gateway with a body that is not ` +
        `Dispatch's error JSON ("502 Bad Gateway"), which looks like a proxy or gateway page ` +
        "rather than Dispatch's own answer, so a retry may succeed."
    );
  });

  test("a key Dispatch does not hold fails as dispatch read fails for it, and prints no steps", async () => {
    async function runUnknown(argv: readonly string[]) {
      const server = dispatchServing({
        handler: (call) =>
          asksWhoami(call.url.pathname)
            ? Response.json(WHOAMI_NO_CUT)
            : Response.json({ code: "NOT_FOUND", error: "not found" }, { status: 404 }),
      });
      const { code, stdout } = await run(server, argv);
      return { code, stdout, reads: server.reads.map((url) => url.pathname) };
    }

    const steps = await runUnknown(["steps", "--issue", "LEG-999"]);
    const read = await runUnknown(["read", "--issue", "LEG-999"]);

    expect(steps.reads).toEqual(["/api/v1/issues/LEG-999/steps"]);
    expect(read.reads).toContain("/api/v1/issues/LEG-999");
    expect(read.code).toBe(1);
    expect(read.stdout).toContain("NOT_FOUND: not found");
    expect(steps.code).toBe(1);
    expect(steps.stdout).toBe(read.stdout);
    expect(steps.stdout).not.toContain("steps in");
  });
});

test("dispatch steps shows an authored retro rating on its own report only", async () => {
  const task = "retro";
  const attempt = "retro-attempt";
  const definition = {
    id: task,
    role: "implementer",
    type: "retro",
    needs: [],
    attesters: [],
    guidance: { skills: "", docs: "" },
    role_prompt: null,
  };
  const olderReport = {
    id: "retro-unrated",
    issue: "LEG-1",
    run: attempt,
    launch: 1,
    session: "retro-old-author",
    summary: "An earlier retrospective",
    status: "historical" as const,
    body: "",
  };
  const ratedReport = {
    ...olderReport,
    id: "retro-rated",
    launch: 2,
    session: "retro-author",
    summary: "Retrospective for the completed run",
    status: "accepted" as const,
    rating: 4,
    rating_reason: "The review found the missing rollback.",
  };
  const answer = taskSteps(false);
  const workflow = answer.task_workflow;
  if (workflow === undefined) throw new Error("the retro test needs a task workflow");
  const { result } = await readSteps({
    ...answer,
    task_workflow: {
      ...workflow,
      plan: { ...workflow.plan, tasks: [definition] },
      tasks: [
        {
          id: task,
          key: task,
          attempt,
          readiness_revision: 1,
          cancelled: false,
          ready: false,
          launch_ready: false,
          requires_delivery: false,
          produces_work: false,
        },
      ],
      attempts: [
        {
          id: attempt,
          issue: "LEG-1",
          task,
          task_key: task,
          team_run: "retro-team",
          definition,
          inputs: [],
          launches: [
            { number: 1, session: olderReport.session, retired: true },
            { number: 2, session: ratedReport.session, retired: true },
          ],
          reports: [olderReport, ratedReport],
          current: false,
          pass_stands: false,
          delivered: false,
          independent_for: [],
          findings: [],
        },
      ],
    },
  });
  const [older, authored] = result.text.split("accepted report retro-rated");
  expect(older).toContain(
    'Historical report retro-unrated by retro-old-author: "An earlier retrospective"'
  );
  expect(older).not.toMatch(/Rating|missing rollback/u);
  expect(authored).toContain('Rating 4/5 "The review found the missing rollback."');
});
