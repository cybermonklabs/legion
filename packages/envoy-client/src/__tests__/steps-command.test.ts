import { afterEach, beforeEach, describe, expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import type { StepRecord } from "@legion/contracts";
import type { IssueRuns } from "@legion/contracts/dispatch-api-v2";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import {
  type FakeDispatchCall,
  type FakeDispatchFetch,
  type FakeDispatchOptions,
  type FakeDispatchServer,
  fakeDispatchFetch,
  startFakeDispatch,
} from "../../test/fake-dispatch";
import { pageOf } from "../../test/page-answer";
import { bearerCredential } from "../bearer";
import { runDispatchCli } from "../dispatch-cli";
import type { TaskRuns } from "../dispatch-commands/steps";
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

const RUNS_PATH = "/api/v2/issues/LEG-1/runs";

interface IssueSteps {
  readonly issue: string;
  readonly tasks: readonly TaskRuns[];
}

function runsOf({ issue, tasks }: IssueSteps): IssueRuns {
  return {
    issue,
    tasks: tasks.flatMap(({ task, document, needs, planned }) =>
      planned === undefined ? [] : [{ task, document, needs, planned }]
    ),
    runs: tasks.flatMap(({ steps }) => steps),
    attestations: [],
    holders: [],
    holders_revision: 3,
    next: null,
  };
}

function serving(answer: IssueRuns) {
  return ({ url: { pathname } }: FakeDispatchCall): Response =>
    pathname === RUNS_PATH
      ? Response.json(answer)
      : Response.json({ code: "NOT_FOUND", error: pathname }, { status: 404 });
}

function runSteps(dispatch: FakeDispatchFetch, issue = "LEG-1") {
  return executeDispatchTool({
    tool: "dispatch_steps",
    args: { issue },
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

function readSteps(answer: IssueSteps) {
  return readRuns(runsOf(answer));
}

async function readRuns(answer: IssueRuns) {
  const dispatch = fakeDispatchFetch({ handler: serving(answer) });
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

    expect(requests).toEqual([`GET ${RUNS_PATH}`]);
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
        { task: "default", needs: null, document: null, steps: [mergedByGitHub, implementer] },
      ],
    };

    const { result } = await readSteps(answer);

    expect(result.text.split("\n")[1]).toBe(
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
            { ...implementer, id: "7a2c4e8f-1b3d-5f7a-9c2e-4d6f8a0b2c49" },
            { ...older, id: "8a2c4e8f-1b3d-5f7a-9c2e-4d6f8a0b2c49" } as StepRecord,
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
            { ...implementer, attempt: 2, repo: "acme/widgets", pull_request: 13 },
            { ...implementer, id: "6a2c4e8f-1b3d-5f7a-9c2e-4d6f8a0b2c49" },
            { ...older, id: "7a2c4e8f-1b3d-5f7a-9c2e-4d6f8a0b2c49" } as StepRecord,
            { ...fixRun, attempt: 1, profile: "rebuilt", repo: "acme/widgets", pull_request: 12 },
          ],
        },
      ],
    };

    const { result } = await readSteps(answer);

    const line = "default 2 step implementer implementation attempt";
    const run =
      "legion-leg-leg-1-implementer anthropic/claude-opus-5 2026-11-16T09:00:00Z 2026-11-16T09:40:00Z passed set - answered unknown";
    expect(result.text.split("\n").slice(1)).toEqual([
      `${line} 2 ${run} pr acme/widgets#13`,
      `${line} 1 ${run}`,
      `${line} 1 ${run}`,
      `${line} 1 legion-leg-leg-1-implementer anthropic/claude-opus-5 2026-11-16T10:30:00Z 2026-11-16T10:50:00Z passed set - answered unknown profile rebuilt pr acme/widgets#12 at a1b2c3d4e5..b2c3d4e5f6 fix of k-ci`,
    ]);
  });

  // If this test fails because it is brittle, delete it.
  test("the five records end in their set model and their answers", async () => {
    const records: readonly StepRecord[] = [
      { ...implementer, id: "0a1b2c3d-4e5f-5a6b-8c7d-9e0f1a2b3c4d", model: "X" },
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
      { ...tester, id: "1b2c3d4e-5f6a-5b7c-9d8e-0f1a2b3c4d5e" },
    ];
    const firstWords = [
      "default 2 step implementer implementation attempt 1 legion-leg-leg-1-implementer X 2026-11-16T09:00:00Z 2026-11-16T09:40:00Z passed",
      "default 2 step implementer implementation attempt 2 legion-leg-leg-1-implementer A 2026-11-16T09:00:00Z 2026-11-16T09:40:00Z passed",
      "default 2 step implementer implementation attempt 3 legion-leg-leg-1-implementer A 2026-11-16T09:00:00Z 2026-11-16T09:40:00Z passed",
      "default 2 step implementer implementation attempt 4 legion-leg-leg-1-implementer - 2026-11-16T09:00:00Z 2026-11-16T09:40:00Z passed",
      "default 3 step tester testing attempt 1 legion-leg-leg-1-tester - 2026-11-16T10:00:00Z running running",
    ];
    const ends = [
      "set - answered unknown",
      "set A answered unknown",
      "set A answered A=41(93%),B=3(7%)",
      "set A answered none",
      "set - answered running",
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
          steps: [implementer, { ...tester, start_commit: HEAD_Y }, { ...fixRun, fix_check: null }],
        },
      ],
    };

    const { result } = await readSteps(answer);
    const [, uncommitted, running, unchecked] = result.text.split("\n");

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

  test("an issue with no plan and no step prints 0 steps in 0 tasks", async () => {
    const { result } = await readSteps({ issue: "LEG-1", tasks: [] });

    expect(result.text).toBe("LEG-1: 0 steps in 0 tasks");
    expect(result.details).toEqual({ issue: "LEG-1", tasks: [] });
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
      new Set([`GET ${RUNS_PATH}`])
    );
  });

  test("one request reads every task, however many the issue has", async () => {
    const tasks = Array.from({ length: 450 }, (_, index) => {
      const task = `t${index + 1}`;
      const id = `run-${String(index + 1).padStart(3, "0")}`;
      return { task, needs: null, document: null, steps: [{ ...implementer, id, task }] };
    });
    const dispatch = fakeDispatchFetch({ handler: serving(runsOf({ issue: "LEG-1", tasks })) });

    const result = await runSteps(dispatch);

    expect(dispatch.paths).toEqual([RUNS_PATH]);
    expect(result.text.split("\n")[0]).toBe("LEG-1: 450 steps in 450 tasks");
    expect(result.details).toEqual({ issue: "LEG-1", tasks });
  });

  test("prints a claim outline and earlier runs that use the same task ID", async () => {
    const planned: NonNullable<IssueRuns["claim_tasks"]>[number] = {
      task: "work",
      claim_plan: { id: "1e5372ba-90c3-4ab1-8190-ffb1ecbcb584", version: 1 },
      document: null,
      needs: [],
      planned: [{ step: 1, name: "tester", state: "not started" }],
      steps: [],
    };
    const history = {
      task: "work",
      document: null,
      needs: null,
      steps: [{ ...implementer, task: "work" }],
    };
    const answer = {
      ...runsOf({ issue: "LEG-1", tasks: [history] }),
      claim_tasks: [planned],
    };
    const { result, requests } = await readRuns(answer);
    expect(requests).toEqual([`GET ${RUNS_PATH}`]);
    expect(result.details).toEqual({ issue: "LEG-1", tasks: [planned, history] });
    expect(
      result.text
        .split("\n")
        .slice(1)
        .map((line) => line.split(" ", 3))
    ).toEqual([
      ["Claim", "plan", "v1"],
      ["task", "work", "needs"],
      ["Earlier", "runs"],
      ["work", "2", "step"],
    ]);
  });

  test("a GitHub reference prints the key Dispatch resolved it to", async () => {
    const answer: IssueSteps = {
      issue: "LEG-1",
      tasks: [{ task: "default", needs: null, document: null, steps: [implementer] }],
    };
    const dispatch = fakeDispatchFetch({
      handler: (call) =>
        call.url.pathname === "/api/v2/issues"
          ? Response.json(pageOf([{ key: "LEG-1" }], call.url))
          : serving(runsOf(answer))(call),
    });

    const result = await runSteps(dispatch, "acme/widgets#7");

    expect(result.text.split("\n")[0]).toBe("LEG-1: 1 steps in 1 tasks");
    expect(result.details).toEqual({ issue: "LEG-1", tasks: answer.tasks });
  });

  describe("the runs of an answer in the order in which they were made", () => {
    const planDocument = { artifact_id: "0c2e4a6b-8d1f-4a3c-9e5b-7d9f1b3c5e60", version: 2 };
    const older = { artifact_id: planDocument.artifact_id, version: 1 };
    const build = { ...implementer, task: "build", step: 1, plan_document: older };
    const notStarted: StepRecord = {
      ...build,
      id: "f0000000-0000-5000-8000-000000000001",
      kind: "merge",
      step: 0,
      role: "merger",
      type: "",
      agent: "",
      model: "",
      started_at: null,
    };
    const first = { ...build, id: "e0000000-0000-5000-8000-000000000002" };
    const second: StepRecord = {
      ...build,
      id: "d0000000-0000-5000-8000-000000000003",
      attempt: 2,
      started_at: "2026-11-16T09:00:00.5Z",
      result: "failed",
    };
    const third: StepRecord = {
      ...build,
      id: "c0000000-0000-5000-8000-000000000004",
      attempt: 3,
      started_at: "2026-11-16T09:00:00.500000001Z",
    };
    const tied: StepRecord = { ...third, id: "c0000000-0000-5000-8000-000000000006", attempt: 4 };
    const again: StepRecord = {
      ...build,
      id: "b0000000-0000-5000-8000-000000000005",
      generation: 2,
      plan_document: planDocument,
      started_at: "2026-11-16T07:00:00Z",
      ended_at: null,
      result: "",
    };
    const docs = { ...docsDraft, plan_document: older };
    const check: StepRecord = { ...docsReview, task: "check", plan_document: older };

    const plan: IssueRuns["tasks"] = [
      {
        task: "review",
        document: planDocument,
        needs: ["build"],
        planned: [{ step: 1, name: "reviewer", state: "not started" }],
      },
      {
        task: "build",
        document: planDocument,
        needs: [],
        planned: [{ step: 1, name: "implementer", state: "running" }],
      },
    ];
    const answer: IssueRuns = {
      issue: "LEG-1",
      tasks: plan,
      runs: [check, tied, third, second, again, first, docs, notStarted],
      next: null,
    };

    test("print under their tasks: the plan's tasks in its order, then each other task by its first run, and a task's runs by generation, start and id", async () => {
      const { result, requests } = await readRuns(answer);

      expect(requests).toEqual([`GET ${RUNS_PATH}`]);
      const line = "build 1 step implementer implementation attempt";
      const agent = "legion-leg-leg-1-implementer anthropic/claude-opus-5";
      const end = "2026-11-16T09:40:00Z";
      expect(result.text).toBe(
        [
          "LEG-1: 8 steps in 4 tasks",
          "task review needs [build]: 1 reviewer not started",
          "task build needs []: 1 implementer running",
          `build 0 merge merger - attempt 1 - - - ${end} passed set - answered unknown`,
          `${line} 1 ${agent} 2026-11-16T09:00:00Z ${end} passed set - answered unknown`,
          `${line} 2 ${agent} 2026-11-16T09:00:00.5Z ${end} failed set - answered unknown`,
          `${line} 3 ${agent} 2026-11-16T09:00:00.500000001Z ${end} passed set - answered unknown`,
          `${line} 4 ${agent} 2026-11-16T09:00:00.500000001Z ${end} passed set - answered unknown`,
          `${line} 1 ${agent} 2026-11-16T07:00:00Z running running set - answered running`,
          `docs 1 step implementer implementation attempt 1 ${agent} 2026-11-16T08:00:00Z 2026-11-16T08:30:00Z passed set - answered unknown`,
          "check 2 step reviewer review attempt 2 legion-leg-leg-1-reviewer openai/gpt-6.1-sol 2026-11-16T11:00:00Z 2026-11-16T11:20:00Z failed set - answered unknown",
        ].join("\n")
      );
      expect(result.details).toEqual({
        issue: "LEG-1",
        tasks: [
          { ...plan[0], steps: [] },
          { ...plan[1], steps: [notStarted, first, second, third, tied, again] },
          { task: "docs", document: null, needs: null, steps: [docs] },
          { task: "check", document: null, needs: null, steps: [check] },
        ],
      });
    });

    test("read the same with and without the members that a limited member's answer leaves out", async () => {
      const limited = await readRuns(answer);
      const full = await readRuns({
        ...answer,
        attestations: [
          {
            issue: "LEG-1",
            generation: 1,
            task: "default",
            attester: "tester",
            place: 3,
            repo: "acme/app",
            pull_request: 7,
            step: tester.id,
            entry: 1,
            attempt: 1,
            source_head: HEAD_X,
            read_head: HEAD_X,
            verdict: "pass",
            report: null,
            writer: { kind: "session", id: "ses-daemon" },
            written_at: "2026-11-16T11:10:00Z",
          },
        ],
        holders: [
          {
            role: "tester",
            session: "ses-tester",
            claim: "running",
            works_step: true,
            recorded_at: "2026-11-16T10:00:00Z",
          },
        ],
        holders_revision: 3,
      });

      expect(limited.result).toEqual(full.result);
    });
  });

  test("a task that the plan gives no step prints its runs alone, and its details name no planned step", async () => {
    const { result } = await readRuns({
      ...runsOf({ issue: "LEG-1", tasks: [] }),
      tasks: [{ task: "default", document: null, needs: [], planned: [] }],
      runs: [implementer],
    });

    expect(result.text.split("\n")).toHaveLength(2);
    expect(result.text.split("\n")[1]).toStartWith("default 2 step implementer");
    expect(result.details).toStrictEqual({
      issue: "LEG-1",
      tasks: [{ task: "default", document: null, needs: [], steps: [implementer] }],
    });
  });

  const taken: StepRecord = {
    ...implementer,
    id: "9a1c3e5b-7d2f-4b6a-8c0e-1f3a5c7e9b24",
    step: 1,
    agent: "",
    session: "",
    model: "",
    ended_at: null,
    result: "",
    report: null,
  };

  test("a taken run that no session has yet prints as running, with no agent", async () => {
    const { result } = await readSteps({
      issue: "LEG-1",
      tasks: [{ task: "default", needs: null, document: null, steps: [taken] }],
    });

    expect(result.text).toBe(
      [
        "LEG-1: 1 steps in 1 tasks",
        "default 1 step implementer implementation attempt 1 - - 2026-11-16T09:00:00Z running running set - answered running",
      ].join("\n")
    );
  });

  test("a run with a result and no end prints - for its end, then its result", async () => {
    const { result } = await readSteps({
      issue: "LEG-1",
      tasks: [
        { task: "default", needs: null, document: null, steps: [{ ...taken, result: "stopped" }] },
      ],
    });

    expect(result.text.split("\n")[1]).toBe(
      "default 1 step implementer implementation attempt 1 - - 2026-11-16T09:00:00Z - stopped set - answered unknown"
    );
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
      const server = dispatchServing({ handler: serving(runsOf(answer)) });

      const { code, stdout } = await run(server, argv);

      expect(code, label).toBe(0);
      expect(
        server.reads.map((url) => url.pathname),
        label
      ).toEqual([RUNS_PATH]);
      expect(stdout, label).toContain(
        [
          "LEG-1: 2 steps in 1 tasks",
          "default 2 step implementer implementation attempt 1 legion-leg-leg-1-implementer anthropic/claude-opus-5 2026-11-16T09:00:00Z 2026-11-16T09:40:00Z passed set - answered unknown",
          "default 3 step tester testing attempt 1 legion-leg-leg-1-tester - 2026-11-16T10:00:00Z running running set - answered running",
        ].join("\n")
      );
    }
  });

  test("an issue with no plan and no step exits 0 and prints 0 steps in 0 tasks", async () => {
    const server = dispatchServing({ handler: serving(runsOf({ issue: "LEG-1", tasks: [] })) });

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
      ).toEqual([RUNS_PATH]);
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
      `HTTP_502: GET ${page.url}${RUNS_PATH} answered 502 Bad Gateway with a body that is not ` +
        `Dispatch's error JSON ("502 Bad Gateway"), which looks like a proxy or gateway page ` +
        "rather than Dispatch's own answer, so a retry may succeed."
    );
  });

  test("a key Dispatch does not hold fails as dispatch read fails for it, and prints no steps", async () => {
    async function runUnknown(argv: readonly string[]) {
      const server = dispatchServing({
        handler: ({ url: { pathname } }) =>
          asksWhoami(pathname)
            ? Response.json(WHOAMI_NO_CUT)
            : Response.json(
                { code: "ISSUE_NOT_FOUND", error: "no issue LEG-999" },
                { status: 404, headers: { "Content-Type": "application/problem+json" } }
              ),
      });
      const { code, stdout } = await run(server, argv);
      return { code, stdout, reads: server.reads.map((url) => url.pathname) };
    }

    const steps = await runUnknown(["steps", "--issue", "LEG-999"]);
    const read = await runUnknown(["read", "--issue", "LEG-999"]);

    expect(steps.reads).toEqual(["/api/v2/issues/LEG-999/runs"]);
    expect(read.reads).toContain("/api/v2/issues/LEG-999");
    expect(read.code).toBe(1);
    expect(read.stdout).toContain("ISSUE_NOT_FOUND: no issue LEG-999");
    expect(steps.code).toBe(1);
    expect(steps.stdout).toBe(read.stdout);
    expect(steps.stdout).not.toContain("steps in");
  });
});
