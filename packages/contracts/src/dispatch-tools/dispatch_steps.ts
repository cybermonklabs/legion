import { type DispatchToolSpec, ISSUE_REFERENCE } from "./shared";

export const dispatch_steps = {
  name: "dispatch_steps",
  order: 6200,
  example: { issue: "DSP-1" },
  description:
    "Print each task of an issue's plan and each step that ran on the issue, as the Legion " +
    "daemon recorded it at the step's start and at its end, and the experiment and the " +
    "variant the issue was drawn into, where its records name one. The first line is " +
    "`<KEY>: <n> steps in <m> tasks`, where m counts each task listed, a task of the plan " +
    "with no run included. Where the records of the issue's newest run name an experiment, " +
    "the next line is `Experiment <experiment>: variant <variant>.`, and an issue whose " +
    "newest run's records name none prints no such line. The tasks of the issue's newest " +
    "plan come first, in the plan's order, then each other task with a run, in the order " +
    "each first ran. A task of the plan prints `task <task> needs <needs>: <place> <step> " +
    "<state>, ...`: needs is the tasks it needs as a list, [a,b], [] where it needs none, " +
    "and - where its plan node recorded none, then each step the plan gives it, where state " +
    "is where Dispatch says it stands among the records of the plan's own run: not started, " +
    "running, or the result of its newest run there. Then each run of a step of the task " +
    "prints one line: `<task> " +
    "<step> <kind> <role> <type> attempt <attempt> <agent> <model> <started_at> <ended_at> " +
    "<result>`. kind is step, retro or merge. step is the step's place in its task, from 1, " +
    "and 0 for a retro or a merge. attempt counts the runs of the same task, step and kind, " +
    "from 1. agent is the claim of the role that ran the step, and model is the model that " +
    "answered last, as provider/model. result is passed, failed or stopped. After the result " +
    "each line prints set and the model the role was set to, or - for none. Then it prints " +
    "answered and each model with its calls and its share of the step's calls in whole " +
    "percent, as anthropic/claude-opus-5-5=41(93%). It prints running for a run not yet " +
    "ended, unknown where Legion does not know the counts, and none for a step with no call. " +
    "A run whose record names the role profile its agent's launch ran then prints " +
    "`profile <profile>`, and one whose record names the pull request the run worked on then " +
    "prints `pr <owner>/<name>#<number>`. " +
    "A run whose record holds a commit then prints `at <start>..<end>`: the commits its " +
    "task's head was at when it started and when it ended, each its first 10 characters, or - " +
    "for one not recorded yet. A fix of a failed CI check then prints `fix of <check>`, the " +
    "check's id, which is the rest of the line: as it stands where it is a plain word, and " +
    "otherwise as one JSON string, so that an id holding a space or a line break neither " +
    "hides where it begins nor prints a line of a run nobody ran. " +
    "A field with no value prints -, and a run that has not ended prints running for its end " +
    "and its result. A closed issue's steps read too. An issue that no step ran on and that " +
    "has no plan prints 0 steps in 0 tasks, and a key Dispatch does not hold fails as dispatch " +
    `read fails for it, NOT_FOUND: not found. ${ISSUE_REFERENCE}`,
  arguments: (z) => ({
    issue: z.string().describe(ISSUE_REFERENCE),
  }),
  strict: true,
} as const satisfies DispatchToolSpec;
