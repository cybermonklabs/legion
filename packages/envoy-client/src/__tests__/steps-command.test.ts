import { afterEach, beforeEach, describe, expect, test } from "bun:test";
import { readFileSync } from "node:fs";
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

// `dispatch steps --issue <KEY>`: the tasks of an issue and the steps that ran on it, as Dispatch's
// `GET /api/v1/issues/{key}/steps` answers them: one header line; where the records of the
// issue's newest run name an experiment, the line `Experiment <experiment>: variant <variant>.`;
// then each task in turn. A task of the plan prints one line of its needs and its planned steps
// before its runs, and each run prints one line. The format cases drive `executeDispatchTool` over
// the shared fake Dispatch (`test/fake-dispatch.ts`) as a fetch, so each reads the text and the
// details a host is handed; the command-line cases drive the real CLI against that fake on a
// loopback port, and read its exit code and output.

/** The implementer's run of LEG-1's step 2: ended, with its model and its report. */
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

/** The tester's run of step 3, still running: no end, no result, and no session or model, which
 *  only the end writes, as one read of its agent. */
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

/**
 * A merge GitHub had already made, which started under the release before this one: that release
 * counted no start, so the end names no agent, no model and no start.
 */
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

/** The docs task's first run, which started before any run of task default. */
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

/** A second run of a review of another task, sent back to step 1 of that task. */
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

/** The implementer's retro of LEG-1, which rated the plan: a retro is the one kind of run that
 *  holds a rating and its reason. */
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

/** A merger's run that failed and sent its task back to place 0, the retro: a destination of 0
 *  is a place, not the absence of one. Merging ends with no handoff record, so it names no report. */
const mergeSentBack: StepRecord = {
  id: "9d4b2f6a-3c8e-5f1b-a7d9-2e4c6a8b0d47",
  issue: "LEG-1",
  task: "default",
  step: 0,
  kind: "merge",
  role: "merger",
  type: "",
  agent: "legion-leg-leg-1-merger",
  session: "ses-merger",
  model: "anthropic/claude-opus-5",
  set_model: "",
  answers: null,
  profile: null,
  generation: 1,
  attempt: 1,
  started_at: "2026-11-16T12:00:00Z",
  ended_at: "2026-11-16T12:10:00Z",
  result: "failed",
  returned_to: 0,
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

/** Two commits of LEG-1's head, in the order the head moved; a line prints the first ten
 *  characters of each. */
const HEAD_X = "a1b2c3d4e5f60718293a4b5c6d7e8f9012345678";
const HEAD_Y = "b2c3d4e5f60718293a4b5c6d7e8f9012345678a1";

/** The implementer's second run of step 2, a fix of the CI check k-ci that failed at X: the head
 *  was at X when it started and at Y when it ended. */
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

/** The one route the command reads. */
const STEPS_PATH = "/api/v1/issues/LEG-1/steps";

/** `dispatch steps --issue LEG-1` over `dispatch`, a fake Dispatch as a fetch. The client waits
 *  no time before it asks again a request Dispatch answered with no route. */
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

/** `dispatch steps --issue LEG-1` over a fake Dispatch whose steps route answers `answer`: the
 *  result, and each request the fake saw as `<method> <pathname>`. */
async function readSteps(answer: IssueSteps) {
  const dispatch = fakeDispatchFetch({ routes: { [STEPS_PATH]: answer } });
  const result = await runSteps(dispatch);
  return {
    result,
    requests: dispatch.calls.map((call) => `${call.method} ${call.url.pathname}`),
  };
}

describe("dispatch steps", () => {
  test("an issue with no plan prints a header, then one line per run, a running step running", async () => {
    const answer: IssueSteps = {
      issue: "LEG-1",
      tasks: [{ task: "default", needs: null, document: null, steps: [implementer, tester] }],
    };

    const { result, requests } = await readSteps(answer);

    expect(requests).toEqual([`GET ${STEPS_PATH}`]);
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

  // The role profile the launch of a run's agent ran prints after its answers, as `profile
  // <profile>`, where the record names one. A record that names none — null, as a run of a Legion
  // daemon before the profile reads — prints nothing of it, and so does one an older Dispatch
  // answers without the key: no line guesses a profile.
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

  // The pull request a run worked on prints after its profile, as `pr <owner/name>#<number>`,
  // where the record names one. Two runs of one step that worked on two pull requests each print
  // their own. A record that names none — null, as a run of a Legion daemon before the field reads
  // — prints nothing of it, and so does one an older Dispatch answers without the keys.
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

  // The acceptance is inside the bound child's task list. A flat-only reader misses it;
  // the run without a pull request in the same list must not borrow the acceptance's number.
  test("steps prints the bound child's acceptance and its own pull request", async () => {
    const acceptance = {
      ...implementer,
      issue: "LEG-2",
      role: "acceptance",
      type: "review",
      repo: "acme/widgets",
      pull_request: 42,
    };
    const answer = {
      issue: "LEG-1",
      tasks: [
        {
          task: "reference",
          issue: "LEG-2",
          needs: [],
          document: null,
          steps: [],
          children: [
            {
              task: "default",
              needs: [],
              document: null,
              steps: [acceptance, { ...tester, issue: "LEG-2" }],
            },
          ],
        },
      ],
    };
    const { result } = await readSteps(answer);
    const lines = result.text.split("\n");
    expect(lines.find((line) => line.includes(" step acceptance "))).toEndWith(
      " pr acme/widgets#42"
    );
    expect(lines.find((line) => line.includes(" step tester "))).not.toContain(" pr ");
  });

  // The five records the route's test writes and reads back. Each line's first twelve words are
  // the run's fields, and its last four name the set model, `-` for none, and the models that
  // answered, by the record.
  test("the five records end in their set model and their answers", async () => {
    const records: readonly StepRecord[] = [
      // Only the fields a record held before the set model and the answers, and the model X.
      { ...implementer, id: "0a1b2c3d-4e5f-5a6b-8c7d-9e0f1a2b3c4d", model: "X" },
      // Still running: only the end writes the set model and the answers.
      { ...tester, id: "1b2c3d4e-5f6a-5b7c-9d8e-0f1a2b3c4d5e" },
      // Set to A, with no counts.
      {
        ...implementer,
        id: "2c3d4e5f-6a7b-5c8d-8e9f-1a2b3c4d5e6f",
        attempt: 2,
        model: "A",
        set_model: "A",
      },
      // Set to A, which answered 41 calls, and B 3.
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
      // Set to A, with no call, so no model answered last.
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

  // A Dispatch older than the set model and the answers sends neither key, and its record reads
  // as one that names no set model and does not know its counts, in the same sixteen words.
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

  // The task and the role print - when the record holds them empty, as every other field does, so
  // the line keeps its columns. The contract always sends both (StepRecord's task and role).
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

  // An issue a draw put in an experiment names the experiment and the variant drawn on each of its
  // records, and the read prints them once, above its steps; an issue whose records name none
  // prints no such line (the first row above).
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

  // The variant is the one the records of the issue's newest run name: a run of an older
  // generation that names another, and a record of the newest that names none yet, change nothing.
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

  // The line keeps its columns and prints no rating; the details a host is handed are the
  // records as Dispatch answered them, so a retro's rating and its reason reach it.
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

  // A run's line ends with the commits its task's head was at when it started and when it ended,
  // each cut to ten characters, and a fix's line then names the CI check it fixes.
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

  // The control of the line above: a run that names no check prints no `fix of`, a run whose
  // record holds no commit prints no `at`, and a commit the record does not hold yet prints `-`,
  // as a running run's end commit.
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

  // A check id is a Dispatch block id, which holds whatever the writer of the check wrote: a line
  // break in one would print a line of a run nobody ran, and a space in one would hide where the
  // id begins. So the column prints the id as it stands only where it is a plain word, as `k-ci`
  // is above, and otherwise as one JSON string, which reads back as the id. The line breaks below
  // are the ones a reader splitting lines the Unicode way breaks at: the line feed JSON escapes
  // itself, and U+0085, U+2028 and U+2029, which it leaves as they are. A format character prints
  // as an escape too, inside the quotes: a bidi override (U+202E) or isolate (U+2066 to U+2069)
  // would show the rest of the line in another order, and a zero-width joiner (U+200D) an id that
  // reads as `k-ci`. So does a character that shows nothing: an invisible mark (`\p{Mn}`: a
  // variation selector U+FE0F, or U+034F), a Hangul filler, which is a letter (U+3164, U+115F,
  // U+1160, U+FFA0), or the blank Braille pattern U+2800, each of which makes an id read as
  // another. An id holding `##[` is quoted as well, which writes that `[` as `\u005b`: a runner
  // reads a `##[` as the opening of a workflow command.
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
      // The details hold the id as Dispatch answered it, whatever the line prints.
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

  // Dispatch stores passed, failed or stopped as the result of a run that ended, and "" as that of
  // one still running (workflowstore's stepResults). The read's generated type admits those words
  // and no other: each run below is a StepRecord, so `bun run typecheck` holds its result to them,
  // and it fails at the directive below once model.StepRecord.Result loses its enum and the
  // contract is generated again.
  test("an ended run prints the result Dispatch stored, a word the read's type holds", async () => {
    // @ts-expect-error - a word Dispatch never stores is no result.
    const notStored: StepRecord["result"] = "skipped";
    void notStored;

    // The implementer's run as each end leaves it: passed, naming its report; failed, sent back to
    // step 1 by the architect's backward move, which names no report of the implementer's; and
    // stopped, ended under it, which returns nowhere and names none.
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

  // A run is of a step, a retro or a merge (model.StepRecord.Kind). The read's generated type
  // admits those kinds and no other, so `bun run typecheck` fails at the directive below once the
  // field loses its enum and the contract is generated again.
  test("a retro's run prints its kind at place 0, a kind the read's type holds", async () => {
    // @ts-expect-error - a kind Dispatch never stores is no kind.
    const notStored: StepRecord["kind"] = "pause";
    void notStored;
    // The implementer runs the retro, at place 0 and of no type, and names no report.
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

  // Dispatch lists the tasks in the order each first ran, which is not the order of all runs'
  // starts: docs first ran before default, and ran again after.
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

  // The text leaves out where a run sent its task back and the report it named; the details hold
  // every field of every record as Dispatch answered it.
  test("the details hold each record whole, a destination of 0 and a report, and neither", async () => {
    const answer: IssueSteps = {
      issue: "LEG-1",
      tasks: [
        {
          task: "default",
          needs: null,
          document: null,
          steps: [implementer, tester, mergeSentBack],
        },
        { task: "docs", needs: null, document: null, steps: [docsReview] },
      ],
    };

    const { result } = await readSteps(answer);

    expect(result.details).toEqual({ issue: "LEG-1", tasks: answer.tasks });
  });

  // The tasks of the plan come first, each on a line naming the tasks it needs and each step the
  // plan gives it at the state Dispatch answers for it, before its runs; a task with no planned
  // step prints its runs alone. The fault is a task or a step of the plan the reader cannot see;
  // the control is the command that prints the runs alone, under which no `task` line shows.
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

  // A plan node that recorded no needs (a daemon of the release before wrote it, or a Dispatch of
  // the release before took the write) answers them null: the line prints `-` for them, as a run's
  // line prints a field its record does not hold, never `[]`, the list of a task that needs none.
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

  // The variant is the issue's, so its line stands once, right after the header and above the
  // line of the plan's first task, where step-records-read.sh reads it. The fault is a variant
  // line printed inside a task, which that reader takes for no run.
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

  // Dispatch reads where a planned step stands from the runs of the plan's own run of the issue;
  // the line prints that state and works out none from the runs it lists, which hold every run of
  // the issue. The fault is a step of a new run that prints the result of an older one; the control
  // is the command that takes the newest run at the step's place, under which the reviewer reads
  // passed.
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

  // A task id is lowercase letters, digits and hyphens (STEP_TASK_PATTERN), so `nothing` is one,
  // and a word for "no need" that a task id can take reads two ways. So the needs print as a list
  // in brackets, `[]` for none, and `-` where they are not recorded: neither is a task id. The ids
  // are joined by commas with no space, so the list stays one field of a line split on spaces. The
  // fault is a word for none that a task id can take; the control is the command that prints
  // `nothing` for none, under which the task that needs none and the task that needs `nothing`
  // print the same words.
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

  // Dispatch answers an issue that has no plan and that no step ran on with no task (a key no
  // issue carries is its 404 NOT_FOUND, as the issue read answers it); the generated type also lets
  // the list be null, which reads as the empty list.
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

  // A Dispatch older than the steps route answers it with its router's no-route 404. The client
  // asks again after each wait and then throws, so the read fails: it never reads as an issue
  // with no step, which only that route's 200 says.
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

  // The generated type lets one task's own list be null too, which reads as a task with no run.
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
  // Each row starts the fake Dispatch it reads, and this hook stops it. A server started in this
  // body would start under a filter that selects no row here, and no hook would stop it.
  const servers: FakeDispatchServer<unknown>[] = [];
  afterEach(() => {
    for (const server of servers.splice(0)) server.stop();
  });

  let stateDir = "";
  beforeEach(() => {
    stateDir = makeDirectory();
  });

  /** A fake Dispatch on a loopback port of its own, answering as `options` say, which the hook
   *  above stops when the row ends. */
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
      const server = dispatchServing({ routes: { [STEPS_PATH]: answer } });

      const { code, stdout } = await run(server, argv);

      expect(code, label).toBe(0);
      // The run read the steps route once and asked Dispatch nothing else.
      expect(
        server.reads.map((url) => url.pathname),
        label
      ).toEqual([STEPS_PATH]);
      expect(stdout, label).toContain(
        [
          "LEG-1: 2 steps in 1 tasks",
          "default 2 step implementer implementation attempt 1 legion-leg-leg-1-implementer anthropic/claude-opus-5 2026-11-16T09:00:00Z 2026-11-16T09:40:00Z passed set - answered unknown",
          "default 3 step tester testing attempt 1 legion-leg-leg-1-tester - 2026-11-16T10:00:00Z running running set - answered running",
        ].join("\n")
      );
    }
  });

  // Only Dispatch's 200 reads as an issue with no step.
  test("an issue with no plan and no step exits 0 and prints 0 steps in 0 tasks", async () => {
    const server = dispatchServing({ routes: { [STEPS_PATH]: { issue: "LEG-1", tasks: [] } } });

    const { code, stdout } = await run(server, ["steps", "--issue", "LEG-1"]);

    expect(code).toBe(0);
    expect(stdout).toContain("LEG-1: 0 steps in 0 tasks");
  });

  // Dispatch's own refusal of the read, and a page something in its place answered, are the read's
  // failure: each exits 1 with the refusal. They are a credential Dispatch does not take (401), a
  // fault of its own (500), and a page something in its place answered (502). No GET is
  // project-scoped, so it answers no project's 403; a key Dispatch does not hold is the issue
  // read's 404, the next row.
  test("a refusal of the read exits 1 with the refusal, and prints no steps", async () => {
    /** The run against `server` exits 1, reads the steps route once, and prints `refusal` and no
     *  steps; `label` names the case in each assertion's message. */
    async function refused(server: FakeDispatchServer<unknown>, label: string, refusal: string) {
      const { code, stdout } = await run(server, ["steps", "--issue", "LEG-1"]);

      expect(code, label).toBe(1);
      // The one request was the steps read, and the refusal is its answer.
      expect(
        server.reads.map((url) => url.pathname),
        label
      ).toEqual([STEPS_PATH]);
      expect(stdout, label).toContain(refusal);
      expect(stdout, label).not.toContain("steps in");
    }

    // Dispatch's own refusals print as `messageFor` writes them: `<code>: <error>`.
    for (const [status, code, error] of [
      [401, "UNAUTHORIZED", "invalid bearer token"],
      [500, "INTERNAL", "internal server error"],
    ] as const) {
      const server = dispatchServing({ handler: () => Response.json({ code, error }, { status }) });
      await refused(server, String(status), `${code}: ${error}`);
    }

    // A page something in Dispatch's place answered, named as such with the URL it came from.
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

  // A key Dispatch does not hold is the issue read's 404 NOT_FOUND on the steps route as on the
  // issue's own, so `dispatch steps` fails for it as `dispatch read` does, and a mistyped key
  // never reads as an issue Legion never ran.
  test("a key Dispatch does not hold fails as dispatch read fails for it, and prints no steps", async () => {
    /** What each command prints and exits with against a Dispatch answering every request as it
     *  answers a read of an issue it does not hold, and the paths the command read. Whoami, which
     *  every read command reads first, answers as a token with no cut (`whoami-stand-in.ts`). */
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
