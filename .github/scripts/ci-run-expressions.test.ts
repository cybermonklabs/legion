// .github/scripts/ci-run-expressions.test.ts
//
// The expressions of .github/workflows/ci.yaml that a check reads in a requested test run (plan
// Decision 43; checks c-one-job, c-replacement-accept, c-same-head and c-workflow-rules),
// evaluated as GitHub evaluates them: the workflow's concurrency group and run-name, pr-title's
// if:, and the deep job's call of ci-job-formal-models.yaml, whose jobs' if:s and whose model
// legs' concurrency group it reads under the caller's run, beside the group of tests-closed.yaml,
// which joins one of ci.yaml's, and the call of ci.yaml in large-pr-lanes.yaml; and, for a pull
// request's draft and ready runs (Decision 47), the trigger's types, the changes job's step if:s
// and outputs, and every job's if:. Each file is read with yaml 2.9.0, and each expression is
// lexed, parsed and evaluated by GitHub's own library, @actions/expressions 0.3.61 (the version
// .github/ci-notes/ci.md records); a value with text around its expressions is evaluated as the
// format() call GitHub's workflow parser makes of it.
// This file is a test-only evaluator of the real files: no rule or reader of the workflows
// evaluates an expression, and nothing here routes a run.
//
// A run's inputs are built as GitHub builds them from the inputs ci.yaml declares for its
// trigger, with their defaults and types. A dispatch that gives an input ci.yaml does not declare
// is one GitHub refuses, and its row says so. GitHub compares group names with no regard to case
// ("The concurrency group name is case insensitive", the workflow syntax reference), so the rows
// compare them that way. A job's if: with no status function is evaluated as `success() && (...)`,
// where success() is true when every job it needs succeeded, as GitHub does.
//
// Each row is a function of the four files and returns what it found wrong, nothing when the
// files hold. Its negative control runs the same row over a copy of the files in which the one
// expression the control names is changed, and requires the row to refuse that copy.
import { describe, expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { join } from "node:path";
import { data, Evaluator, Lexer, Parser } from "@actions/expressions";
import type { FunctionDefinition } from "@actions/expressions/funcs/info";
import { TokenType } from "@actions/expressions/lexer";
import { truthy } from "@actions/expressions/result";
import { parse } from "yaml";

type Obj = Record<string, unknown>;
interface Files {
  ci: Obj;
  closed: Obj;
  lanes: Obj;
  models: Obj;
}

function isObj(value: unknown): value is Obj {
  return typeof value === "object" && value !== null && !Array.isArray(value);
}
function obj(value: unknown): Obj {
  return isObj(value) ? value : {};
}

const WORKFLOWS = join(import.meta.dir, "..", "workflows");
function load(name: string): Obj {
  const document = parse(readFileSync(join(WORKFLOWS, name), "utf8"));
  if (!isObj(document)) throw new Error(`.github/workflows/${name} is no mapping`);
  return document;
}
const REAL: Files = {
  ci: load("ci.yaml"),
  closed: load("tests-closed.yaml"),
  lanes: load("large-pr-lanes.yaml"),
  models: load("ci-job-formal-models.yaml"),
};

// ---------------------------------------------------------------------------------------------
// Expressions, through @actions/expressions' Lexer, Parser and Evaluator.

// The contexts GitHub offers each field ("Context availability" in GitHub's contexts
// reference); the Parser refuses an expression that names any other.
const RUN_NAME = ["github", "inputs", "vars"];
const WORKFLOW_GROUP = ["github", "inputs", "vars"];
const JOB_IF = ["github", "needs", "vars", "inputs"];
const JOB_GROUP = ["github", "needs", "strategy", "matrix", "vars", "inputs"];
const CALL_WITH = ["github", "needs", "strategy", "matrix", "inputs", "vars"];

function evaluate(
  expression: string,
  contexts: Obj,
  names: readonly string[],
  functions: FunctionDefinition[] = []
): data.ExpressionData {
  const ast = new Parser(new Lexer(expression).lex().tokens, [...names], functions).parse();
  const dictionary = new data.Dictionary();
  for (const name of names) {
    const value = JSON.parse(JSON.stringify(contexts[name] ?? {}), data.reviver);
    dictionary.add(name, value as data.ExpressionData);
  }
  return new Evaluator(ast, dictionary, new Map(functions.map((f) => [f.name, f]))).evaluate();
}

const quote = (text: string) => `'${text.replaceAll("'", "''")}'`;

/** The index of the `}}` that closes the expression starting at `from`, past quoted strings. */
function closing(value: string, from: number): number {
  let quoted = false;
  for (let at = from; at < value.length - 1; at++) {
    if (value[at] === "'") {
      if (quoted && value[at + 1] === "'") at++;
      else quoted = !quoted;
    } else if (!quoted && value[at] === "}" && value[at + 1] === "}") return at;
  }
  throw new Error(`no }} closes the expression at ${from} of ${value}`);
}

/** The expression GitHub evaluates for a field's value: its one `${{ }}`, the format() call of
 * its text and its expressions, or the quoted text of a value that holds none. */
function fieldExpression(value: string): string {
  const parts: { text: string; expression: boolean }[] = [];
  let at = 0;
  while (at < value.length) {
    const open = value.indexOf("${{", at);
    if (open < 0) {
      parts.push({ text: value.slice(at), expression: false });
      break;
    }
    if (open > at) parts.push({ text: value.slice(at, open), expression: false });
    const close = closing(value, open + 3);
    parts.push({ text: value.slice(open + 3, close).trim(), expression: true });
    at = close + 2;
  }
  const expressions = parts.filter((part) => part.expression);
  if (expressions.length === 0) return quote(value);
  if (parts.length === 1) return expressions[0].text;
  let format = "";
  const args: string[] = [];
  for (const part of parts) {
    if (part.expression) {
      format += `{${args.length}}`;
      args.push(`(${part.text})`);
    } else format += part.text.replace(/[{}]/g, (brace) => brace + brace);
  }
  return `format(${quote(format)}, ${args.join(", ")})`;
}

function field(value: unknown, contexts: Obj, names: readonly string[]): string {
  return evaluate(fieldExpression(String(value)), contexts, names).coerceString();
}

/** An `if:`'s expression: an if: written without `${{ }}` is an expression whole. */
function conditionExpression(raw: unknown): string {
  if (raw === undefined || raw === null) return "";
  const text = String(raw).trim();
  return text.includes("${{") ? fieldExpression(text) : text;
}

const STATUS_FUNCTIONS: Record<string, true> = {
  success: true,
  failure: true,
  cancelled: true,
  always: true,
};
function callsStatusFunction(expression: string): boolean {
  const tokens = new Lexer(expression).lex().tokens;
  return tokens.some(
    (token, at) =>
      token.type === TokenType.IDENTIFIER &&
      Object.hasOwn(STATUS_FUNCTIONS, token.lexeme.toLowerCase()) &&
      tokens[at + 1]?.type === TokenType.LEFT_PAREN &&
      tokens[at - 1]?.type !== TokenType.DOT
  );
}

interface Need {
  result: "success" | "failure" | "cancelled" | "skipped";
  outputs: Obj;
}

function needsOf(job: Obj): string[] {
  const needs = job.needs;
  if (needs === undefined || needs === null) return [];
  return Array.isArray(needs) ? needs.map(String) : [String(needs)];
}

/** Whether GitHub starts `job` in a run whose earlier jobs ended as `ended` says: its needs
 * context and status functions hold only the jobs it needs, and the workflow run is live. */
function starts(job: Obj, contexts: Obj, ended: Record<string, Need>): boolean {
  const needed = needsOf(job);
  const needs = Object.fromEntries(needed.map((name) => [name, ended[name] ?? null]));
  const results = needed.map((name) => ended[name]?.result);
  const status = (name: string, value: boolean): FunctionDefinition => ({
    name,
    minArgs: 0,
    maxArgs: 0,
    call: () => new data.BooleanData(value),
  });
  const functions = [
    status(
      "success",
      results.every((result) => result === "success")
    ),
    status(
      "failure",
      results.some((result) => result === "failure")
    ),
    status("cancelled", false),
    status("always", true),
  ];
  const condition = conditionExpression(job.if);
  const effective =
    condition === ""
      ? "success()"
      : callsStatusFunction(condition)
        ? condition
        : `success() && (${condition})`;
  return truthy(evaluate(effective, { ...contexts, needs }, JOB_IF, functions));
}

// ---------------------------------------------------------------------------------------------
// Runs: the github context of each event, and inputs as GitHub builds them.

const REPOSITORY = "cybermonklabs/legion";
const PULL = 7520;
const BRANCH = "refs/heads/legion/INFRA-7843";
const HEAD_A = "a".repeat(40);
const HEAD_B = "b".repeat(40);
const MERGE_A = "c".repeat(40);
const MERGE_B = "d".repeat(40);
const MAIN_SHA = "e".repeat(40);
const QUEUE_SHA = "f".repeat(40);
const QUEUE_REF = `refs/heads/gh-readonly-queue/main/pr-${PULL}-${QUEUE_SHA}`;
const REQUEST = {
  job: "test",
  "pull-request": String(PULL),
  "head-sha": HEAD_A,
  issue: "INFRA-7843",
  check: "c-7844-test-at-head",
};

function githubContext(event: string, ref: string, sha: string, runId: string, more: Obj): Obj {
  return {
    event_name: event,
    ref,
    ref_name: ref.replace(/^refs\/(heads|tags)\//, ""),
    sha,
    run_id: runId,
    run_attempt: "1",
    actor: "legion-implementer[bot]",
    triggering_actor: "legion-implementer[bot]",
    repository: REPOSITORY,
    workflow: "CI",
    head_ref: "",
    base_ref: "",
    event: {},
    ...more,
  };
}

function pullRequestPayload(head: string, action: string): Obj {
  return {
    action,
    number: PULL,
    pull_request: {
      number: PULL,
      draft: false,
      labels: [{ name: "large-pr" }],
      head: { sha: head, ref: "legion/INFRA-7843", repo: { full_name: REPOSITORY } },
      base: { ref: "main", repo: { full_name: REPOSITORY } },
    },
  };
}

/** A pull_request run of PULL at `head`: `action` is opened, synchronize, reopened,
 * ready_for_review or closed. */
function pullRequestRun(head: string, merge: string, runId: string, action = "synchronize"): Obj {
  return {
    github: githubContext("pull_request", `refs/pull/${PULL}/merge`, merge, runId, {
      head_ref: "legion/INFRA-7843",
      base_ref: "main",
      event: pullRequestPayload(head, action),
    }),
    inputs: {},
    vars: {},
  };
}

type Given = Record<string, string | boolean>;

function typed(value: unknown, type: string): unknown {
  if (type === "boolean") return value === true || value === "true";
  if (type === "number") return value === undefined || value === "" ? null : Number(value);
  return value === undefined || value === null ? "" : String(value);
}

/** The inputs context of a run of `workflow` by `trigger` that gives `given`, the strings
 * github.event.inputs holds for them, and GitHub's refusal of each input the trigger does not
 * declare (that input is kept as given, so the row still reads what the run would make of it). */
function inputsOf(workflow: Obj, trigger: string, given: Given) {
  const declared = obj(obj(obj(workflow.on)[trigger]).inputs);
  const inputs: Obj = {};
  const strings: Obj = {};
  const refused: string[] = [];
  for (const [name, spec] of Object.entries(declared)) {
    const value = Object.hasOwn(given, name) ? given[name] : obj(spec).default;
    inputs[name] = typed(value, String(obj(spec).type ?? "string"));
    strings[name] = value === undefined || value === null ? "" : String(value);
  }
  for (const [name, value] of Object.entries(given)) {
    if (Object.hasOwn(declared, name)) continue;
    refused.push(
      `GitHub refuses a ${trigger} run that gives the input ${name}: ci.yaml's on.${trigger} declares no such input`
    );
    inputs[name] = value;
    strings[name] = String(value);
  }
  return { inputs, strings, refused };
}

interface Run {
  contexts: Obj;
  refused: string[];
}

function dispatchRun(
  files: Files,
  ref: string,
  sha: string,
  runId: string,
  given: Given,
  more: Obj = {}
): Run {
  const { inputs, strings, refused } = inputsOf(files.ci, "workflow_dispatch", given);
  const github = githubContext("workflow_dispatch", ref, sha, runId, {
    event: { inputs: strings, ref },
    ...more,
  });
  return { contexts: { github, inputs, vars: {} }, refused };
}

function mergeGroupRun(runId: string, attempt: string): Obj {
  return {
    github: githubContext("merge_group", QUEUE_REF, QUEUE_SHA, runId, {
      run_attempt: attempt,
      actor: "github-merge-queue[bot]",
      triggering_actor: "github-merge-queue[bot]",
      event: {
        action: "checks_requested",
        merge_group: {
          head_sha: QUEUE_SHA,
          head_ref: QUEUE_REF,
          base_sha: MAIN_SHA,
          base_ref: "refs/heads/main",
        },
      },
    }),
    inputs: {},
    vars: {},
  };
}

function scheduleRun(runId: string): Obj {
  return {
    github: githubContext("schedule", "refs/heads/main", MAIN_SHA, runId, {
      actor: "github-actions[bot]",
      triggering_actor: "github-actions[bot]",
      event: { schedule: "37 16 * * *" },
    }),
    inputs: {},
    vars: {},
  };
}

/** ci.yaml's run as large-pr-lanes.yaml's call makes it at a trusted approval: the called
 * workflow runs under the caller's event, with the inputs the calling job's with: gives. */
function approvalCall(files: Files, runId: string): Run {
  const github = githubContext("pull_request_review", `refs/pull/${PULL}/merge`, MERGE_A, runId, {
    head_ref: "legion/INFRA-7843",
    base_ref: "main",
    event: {
      ...pullRequestPayload(HEAD_A, "submitted"),
      review: {
        state: "approved",
        author_association: "MEMBER",
        user: { type: "User", login: "reviewer" },
      },
    },
  });
  const caller = Object.entries(obj(files.lanes.jobs)).find(
    ([, job]) => obj(job).uses === "./.github/workflows/ci.yaml"
  );
  if (!caller) {
    return {
      contexts: { github, inputs: {}, vars: {} },
      refused: ["large-pr-lanes.yaml has no job that calls ./.github/workflows/ci.yaml"],
    };
  }
  const callerContexts = {
    github,
    needs: { lead: { result: "success", outputs: { run: "true" } } },
    strategy: {},
    matrix: {},
    inputs: {},
    vars: {},
  };
  const given: Given = {};
  for (const [name, value] of Object.entries(obj(obj(caller[1]).with))) {
    given[name] = field(value, callerContexts, CALL_WITH);
  }
  const { inputs, refused } = inputsOf(files.ci, "workflow_call", given);
  return { contexts: { github, inputs, vars: {} }, refused };
}

// ---------------------------------------------------------------------------------------------
// The fields the rows read.

function groupOf(concurrency: unknown): unknown {
  return isObj(concurrency) ? concurrency.group : concurrency;
}

/** The workflow-level group of `workflow` for a run, or a problem when it has none. */
function workflowGroup(workflow: Obj, contexts: Obj, file: string): string {
  const group = groupOf(workflow.concurrency);
  if (group === undefined || group === null) throw new Error(`${file} has no concurrency group`);
  return field(group, contexts, WORKFLOW_GROUP);
}

const DEEP_JOB = "formal-models-deep";
// The workflow the deep job calls, INFRA-7803's: its jobs run the models, one leg a model.
const DEEP_WORKFLOW = "./.github/workflows/ci-job-formal-models.yaml";

/** ci.yaml's deep job, which calls DEEP_WORKFLOW, or a problem. */
function deepJob(files: Files): Obj {
  if (!Object.hasOwn(obj(files.ci.jobs), DEEP_JOB)) {
    throw new Error(
      `ci.yaml has no job ${DEEP_JOB}, the deep job of INFRA-7803's formal-models contract`
    );
  }
  const job = obj(obj(files.ci.jobs)[DEEP_JOB]);
  if (job.uses !== DEEP_WORKFLOW)
    throw new Error(`job ${DEEP_JOB} calls ${String(job.uses)}, not ${DEEP_WORKFLOW}`);
  return job;
}

/** The contexts of DEEP_WORKFLOW's run that the deep job's call makes in `run`, whose changes job
 * ended as `changes` says: the caller's github context, which GitHub gives a called workflow, and
 * the inputs the call's with: gives, evaluated in the calling job. */
function deepCall(files: Files, run: Run, changes: Need): Obj {
  const caller = { ...run.contexts, needs: { changes }, strategy: {}, matrix: {} };
  const given: Given = {};
  for (const [name, value] of Object.entries(obj(deepJob(files).with))) {
    given[name] = field(value, caller, CALL_WITH);
  }
  const declared = obj(obj(obj(files.models.on).workflow_call).inputs);
  const undeclared = Object.keys(given).filter((name) => !Object.hasOwn(declared, name));
  if (undeclared.length > 0) {
    throw new Error(
      `job ${DEEP_JOB} gives ci-job-formal-models.yaml the inputs ${undeclared.join(", ")}, which it does not declare, so GitHub refuses the call`
    );
  }
  return {
    github: run.contexts.github,
    inputs: inputsOf(files.models, "workflow_call", given).inputs,
    vars: {},
  };
}

/** DEEP_WORKFLOW's job that runs one leg for each model: the job whose matrix expands `model`. */
function legJob(models: Obj): [string, Obj] {
  const found = Object.entries(obj(models.jobs)).find(([, job]) =>
    Object.hasOwn(obj(obj(obj(job).strategy).matrix), "model")
  );
  if (!found)
    throw new Error(
      "ci-job-formal-models.yaml has no job whose matrix expands model, a leg a model"
    );
  return [found[0], obj(found[1])];
}

/** The group of the deep job's leg of `model` in `run`, whose changes job published `refIsMain` as
 * ref_is_main: the legs job's own group, under the call's contexts. */
function deepGroup(files: Files, run: Run, model: string, refIsMain: string): string {
  const contexts = deepCall(files, run, { result: "success", outputs: { ref_is_main: refIsMain } });
  const [name, job] = legJob(files.models);
  const group = groupOf(job.concurrency);
  if (group === undefined || group === null) {
    throw new Error(
      `job ${name} of ci-job-formal-models.yaml, the deep job's model legs, has no concurrency group of its own`
    );
  }
  const needs = Object.fromEntries(
    needsOf(job).map((need) => [need, { result: "success", outputs: {} }])
  );
  return field(
    group,
    { ...contexts, needs, strategy: {}, matrix: { model: { id: model } } },
    JOB_GROUP
  );
}

const same = (a: string, b: string) => a.toLowerCase() === b.toLowerCase();
/** Whether `text` holds `word` whole, not inside a longer run of letters and digits: a group's
 * run id 49000000101 is no run id 4900000010. */
function holds(text: string, word: string): boolean {
  const escaped = word.replace(/[.*+?^${}()|[\]\\]/g, "\\$&");
  return new RegExp(`(^|[^A-Za-z0-9])${escaped}($|[^A-Za-z0-9])`, "i").test(text);
}

/** Runs `row`, each finding once (two runs of one dispatch are refused alike), turning a thrown
 * problem (a missing field) into the row's one finding. */
function findings(row: (files: Files) => string[], files: Files): string[] {
  try {
    return [...new Set(row(files))];
  } catch (error) {
    return [error instanceof Error ? error.message : String(error)];
  }
}

// ---------------------------------------------------------------------------------------------
// The copies the negative controls run the rows over.

/** A field's value replaced by `${{ (<condition>) && (<replacement>) || (<its own expression>) }}`:
 * condition "true" replaces it on every run. */
function overridden(value: unknown, condition: string, replacement: string): string {
  const own = value === undefined || value === null ? "''" : fieldExpression(String(value));
  return `\${{ (${condition}) && (${replacement}) || (${own}) }}`;
}

function withWorkflowGroup(
  files: Files,
  which: "ci" | "closed",
  condition: string,
  replacement: string
): Files {
  const copy = structuredClone(files);
  const concurrency = obj(copy[which].concurrency);
  copy[which].concurrency = {
    ...concurrency,
    group: overridden(groupOf(copy[which].concurrency), condition, replacement),
  };
  return copy;
}

function withRunName(files: Files, condition: string, replacement: string): Files {
  const copy = structuredClone(files);
  copy.ci["run-name"] = overridden(copy.ci["run-name"], condition, replacement);
  return copy;
}

function withDeepGroup(files: Files, replacement: string): Files {
  const copy = structuredClone(files);
  const [, job] = legJob(copy.models);
  job.concurrency = { ...obj(job.concurrency), group: `\${{ ${replacement} }}` };
  return copy;
}

function withPrTitle(files: Files, needs: string | undefined, condition: string): Files {
  const copy = structuredClone(files);
  const jobs = obj(copy.ci.jobs);
  jobs["pr-title"] = { ...obj(jobs["pr-title"]), needs, if: condition };
  return copy;
}

function row(
  name: string,
  check: (files: Files) => string[],
  controls: [string, (files: Files) => Files][] = []
) {
  test(name, () => {
    expect(findings(check, REAL)).toEqual([]);
  });
  for (const [control, copy] of controls) {
    test(`${name} [negative control: ${control}]`, () => {
      expect(findings(check, copy(REAL))).not.toEqual([]);
    });
  }
}

// ---------------------------------------------------------------------------------------------
// R2: a request cannot displace another (plan #workflow-verdict; R2 rows of the trace).

describe("R2: the groups of dispatches and of the other events", () => {
  const REQUEST_RUNS = ["49000000101", "49000000102"];
  const REQUEST_GROUP_IS_REF: [string, (files: Files) => Files] = [
    "a copy whose request group is the ref",
    (files) =>
      withWorkflowGroup(
        files,
        "ci",
        "github.event_name == 'workflow_dispatch' && inputs.job",
        "format('ci-{0}', github.ref)"
      ),
  ];

  row(
    "two dispatches that name job with the same inputs at one ref and head evaluate to two groups, each holding its own run id",
    (files) => {
      const runs = REQUEST_RUNS.map((id) => dispatchRun(files, BRANCH, HEAD_A, id, REQUEST));
      const problems = runs.flatMap((run) => run.refused);
      const groups = runs.map((run) => workflowGroup(files.ci, run.contexts, "ci.yaml"));
      if (same(groups[0], groups[1])) {
        problems.push(
          `runs ${REQUEST_RUNS.join(" and ")} both evaluate to the group ${groups[0]}, so the later one cancels or replaces the earlier`
        );
      }
      REQUEST_RUNS.forEach((id, at) => {
        if (!holds(groups[at], id))
          problems.push(
            `the group of run ${id} is ${groups[at]}, which holds no run id of its own`
          );
      });
      return problems;
    },
    [REQUEST_GROUP_IS_REF]
  );

  row(
    "a refused dispatch's group differs from a valid request's",
    (files) => {
      const valid = dispatchRun(files, BRANCH, HEAD_A, "49000000111", REQUEST);
      const refusals = [
        {
          label: "the same inputs once the head moved on",
          run: dispatchRun(files, BRANCH, HEAD_A, "49000000112", REQUEST),
        },
        {
          label: "a job that names no source job",
          run: dispatchRun(files, BRANCH, HEAD_A, "49000000113", {
            ...REQUEST,
            job: "no-such-source",
          }),
        },
      ];
      const problems = [valid, ...refusals.map((refusal) => refusal.run)].flatMap(
        (run) => run.refused
      );
      const validGroup = workflowGroup(files.ci, valid.contexts, "ci.yaml");
      for (const { label, run } of refusals) {
        const group = workflowGroup(files.ci, run.contexts, "ci.yaml");
        if (same(group, validGroup)) {
          problems.push(
            `a refused dispatch (${label}) evaluates to ${group}, the valid request's group, so it can take that request's pending place`
          );
        }
      }
      return problems;
    },
    [REQUEST_GROUP_IS_REF]
  );

  // The groups 4e46160e's ci.yaml gives, read from that file and held here as literals.
  row(
    "a dispatch that names no job keeps the group 4e46160e gives it",
    (files) => {
      const cases: { label: string; run: Run; want: string }[] = [
        {
          label: `a dispatch of ${BRANCH}`,
          run: dispatchRun(files, BRANCH, HEAD_A, "49000000121", {}),
          want: `ci-${BRANCH}`,
        },
        {
          label: `a dispatch of ${BRANCH} naming two-builds-previous v0.15.0`,
          run: dispatchRun(files, BRANCH, HEAD_A, "49000000122", {
            "two-builds-previous": "v0.15.0",
          }),
          want: `ci-${BRANCH}-v0.15.0`,
        },
        {
          label: "a dispatch of refs/heads/main naming migration-base",
          run: dispatchRun(files, "refs/heads/main", MAIN_SHA, "49000000123", {
            "migration-base": MERGE_A,
          }),
          want: `ci-${MAIN_SHA}`,
        },
      ];
      const problems = cases.flatMap((c) => c.run.refused);
      for (const { label, run, want } of cases) {
        const group = workflowGroup(files.ci, run.contexts, "ci.yaml");
        if (!same(group, want))
          problems.push(`${label} evaluates to the group ${group}, where 4e46160e gives ${want}`);
      }
      return problems;
    },
    [
      [
        "a copy whose every dispatch takes a group of its own run id",
        (files) =>
          withWorkflowGroup(
            files,
            "ci",
            "github.event_name == 'workflow_dispatch'",
            "format('ci-request-{0}', github.run_id)"
          ),
      ],
    ]
  );

  // The deep job is INFRA-7803's (plan #model-binding): its reuse pull request supplies it.
  const DEEP = { ...REQUEST, job: "formal-models", "formal-models-deep": true };
  row(
    "the deep job's own concurrency group evaluates to one group per run and model leg off main",
    (files) => {
      const problems: string[] = [];
      for (const ref of [BRANCH, "refs/heads/Main"]) {
        const runs = ["49000000131", "49000000132"].map((id) => ({
          id,
          run: dispatchRun(files, ref, HEAD_A, id, DEEP),
        }));
        problems.push(...runs.flatMap(({ run }) => run.refused));
        const groups = runs.map(({ run }) => deepGroup(files, run, "lease", "false"));
        if (same(groups[0], groups[1]))
          problems.push(`two deep runs of ${ref} share the leg group ${groups[0]}`);
        runs.forEach(({ id }, at) => {
          if (!holds(groups[at], id))
            problems.push(
              `the leg group of run ${id} of ${ref} is ${groups[at]}, which holds no run id of its own`
            );
        });
        const legs = ["lease", "queue"].map((model) =>
          deepGroup(files, runs[0].run, model, "false")
        );
        if (same(legs[0], legs[1]))
          problems.push(
            `the legs lease and queue of one deep run of ${ref} share the group ${legs[0]}`
          );
      }
      return problems;
    },
    [
      [
        "a copy whose deep model-leg group lacks the run",
        (files) =>
          withDeepGroup(files, "format('formal-models-deep-{0}:{1}', github.ref, matrix.model.id)"),
      ],
      [
        "a copy whose deep model-leg group is the run alone",
        (files) => withDeepGroup(files, "format('formal-models-deep-{0}', github.run_id)"),
      ],
    ]
  );

  row(
    "on exactly refs/heads/main the deep job keeps one group for each model leg across runs",
    (files) => {
      const runs = ["49000000141", "49000000142"].map((id) =>
        dispatchRun(files, "refs/heads/main", MAIN_SHA, id, { "formal-models-deep": true })
      );
      const problems = runs.flatMap((run) => run.refused);
      const groups = runs.map((run) => deepGroup(files, run, "lease", "true"));
      if (!same(groups[0], groups[1]))
        problems.push(`two deep runs of main evaluate to the leg groups ${groups.join(" and ")}`);
      if (!holds(groups[0], "lease"))
        problems.push(`the leg group ${groups[0]} of main names no model leg`);
      const legs = ["lease", "queue"].map((model) => deepGroup(files, runs[0], model, "true"));
      if (same(legs[0], legs[1]))
        problems.push(`the legs lease and queue of a deep run of main share the group ${legs[0]}`);
      return problems;
    },
    [
      [
        "a copy whose deep group on main holds the run",
        (files) =>
          withDeepGroup(
            files,
            "format('formal-models-deep-{0}:{1}', github.run_id, matrix.model.id)"
          ),
      ],
    ]
  );

  // The groups 4e46160e's ci.yaml gives, read from that file and held here as literals.
  row(
    "merge_group, schedule and the workflow_call from large-pr-lanes.yaml keep the group 4e46160e gives",
    (files) => {
      const call = approvalCall(files, "49000000153");
      const cases: { label: string; contexts: Obj; want: string }[] = [
        {
          label: "a merge group's run",
          contexts: mergeGroupRun("49000000151", "1"),
          want: `ci-${QUEUE_SHA}`,
        },
        {
          label: "the daily scheduled run",
          contexts: scheduleRun("49000000152"),
          want: "ci-schedule-49000000152",
        },
        {
          label: "large-pr-lanes.yaml's call at a trusted approval",
          contexts: call.contexts,
          want: `ci-${MERGE_A}`,
        },
      ];
      const problems = [...call.refused];
      for (const { label, contexts, want } of cases) {
        const group = workflowGroup(files.ci, contexts, "ci.yaml");
        if (!same(group, want))
          problems.push(`${label} evaluates to the group ${group}, where 4e46160e gives ${want}`);
      }
      return problems;
    },
    [
      [
        "a copy whose merge-group, scheduled and called runs take a group of their own run id",
        (files) =>
          withWorkflowGroup(
            files,
            "ci",
            "github.event_name != 'workflow_dispatch' && github.event_name != 'pull_request'",
            "format('ci-{0}', github.run_id)"
          ),
      ],
    ]
  );
});

// ---------------------------------------------------------------------------------------------
// R5: the replacement's run name and group (plan #replacement; c-replacement-accept).

describe("R5: an accepted replacement's run name and group", () => {
  const REPLACED = "49000000200";
  const replacement = (
    files: Files,
    runId: string,
    job: string,
    attempt: string,
    reconcile: boolean
  ) =>
    dispatchRun(
      files,
      QUEUE_REF,
      QUEUE_SHA,
      runId,
      { "replaces-run": REPLACED, job, attempt, reconcile },
      { actor: "github-actions[bot]", triggering_actor: "github-actions[bot]" }
    );
  const runName = (files: Files, run: Run) => {
    if (files.ci["run-name"] === undefined) {
      throw new Error(
        "ci.yaml has no run-name, so GitHub names a replacement by its event and no reader finds it by the run it replaces"
      );
    }
    return field(files.ci["run-name"], run.contexts, RUN_NAME);
  };

  row(
    "its run name is `CI replacement: run <run>, work <work>, attempt <n>, head <sha>`, keeping a colon in <work>, and names reconcile only when that input is true",
    (files) => {
      const problems: string[] = [];
      for (const [job, attempt] of [
        ["shard:x86-64-1", "1"],
        ["browser-report", "2"],
      ]) {
        const run = replacement(files, "49000000211", job, attempt, false);
        problems.push(...run.refused);
        const name = runName(files, run);
        const want = `CI replacement: run ${REPLACED}, work ${job}, attempt ${attempt}, head ${QUEUE_SHA}`;
        if (name !== want)
          problems.push(`the replacement of ${job} is named "${name}", where it is "${want}"`);
      }
      const reconciled = replacement(files, "49000000212", "browser-report", "1", true);
      problems.push(...reconciled.refused);
      const name = runName(files, reconciled);
      for (const part of [
        "reconcile",
        `run ${REPLACED}`,
        "work browser-report",
        "attempt 1",
        `head ${QUEUE_SHA}`,
      ]) {
        if (!holds(name, part))
          problems.push(
            `the reconcile replacement of browser-report is named "${name}", which does not name ${part}`
          );
      }
      return problems;
    },
    [
      [
        "a copy whose run name does not name replaces-run",
        (files) =>
          withRunName(
            files,
            "inputs.replaces-run",
            "format('CI replacement: work {0}, attempt {1}, head {2}', inputs.job, inputs.attempt, github.sha)"
          ),
      ],
    ]
  );

  row(
    "its group holds its own run id: two replacements on one gh-readonly-queue/ branch evaluate to two groups, and neither is the ref",
    (files) => {
      const runs = [
        { id: "49000000221", run: replacement(files, "49000000221", "shard:x86-64-1", "1", false) },
        { id: "49000000222", run: replacement(files, "49000000222", "browser:alone", "1", false) },
      ];
      const problems = runs.flatMap(({ run }) => run.refused);
      const groups = runs.map(({ run }) => workflowGroup(files.ci, run.contexts, "ci.yaml"));
      if (same(groups[0], groups[1]))
        problems.push(`two replacements on ${QUEUE_REF} share the group ${groups[0]}`);
      runs.forEach(({ id }, at) => {
        if (!holds(groups[at], id))
          problems.push(
            `the group of replacement run ${id} is ${groups[at]}, which holds no run id of its own`
          );
        if (same(groups[at], QUEUE_REF) || same(groups[at], `ci-${QUEUE_REF}`)) {
          problems.push(
            `the group of replacement run ${id} is ${groups[at]}, the ref's, so a later dispatch on the queue branch cancels it`
          );
        }
      });
      return problems;
    },
    [
      [
        "a copy whose replacement group is the ref",
        (files) =>
          withWorkflowGroup(files, "ci", "inputs.replaces-run", "format('ci-{0}', github.ref)"),
      ],
    ]
  );
});

// ---------------------------------------------------------------------------------------------
// R6: a pull request's group is its head's (plan #same-head; c-same-head).

describe("R6: the pull-request group of one head", () => {
  const prGroup = (
    files: Files,
    head: string,
    merge: string,
    runId: string,
    action = "synchronize"
  ) => workflowGroup(files.ci, pullRequestRun(head, merge, runId, action), "ci.yaml");

  row(
    "two pushes of one pull request at two heads evaluate to two groups",
    (files) => {
      const groups = [
        prGroup(files, HEAD_A, MERGE_A, "49000000301"),
        prGroup(files, HEAD_B, MERGE_B, "49000000302"),
      ];
      const problems: string[] = [];
      if (same(groups[0], groups[1]))
        problems.push(`the pushes of heads ${HEAD_A} and ${HEAD_B} share the group ${groups[0]}`);
      [HEAD_A, HEAD_B].forEach((head, at) => {
        if (!holds(groups[at], String(PULL)) || !holds(groups[at], head)) {
          problems.push(
            `the group of head ${head} is ${groups[at]}, which does not name pull request ${PULL} and that head`
          );
        }
      });
      return problems;
    },
    [
      [
        "a copy keyed on the pull request number alone",
        (files) =>
          withWorkflowGroup(
            files,
            "ci",
            "github.event_name == 'pull_request'",
            "format('ci-{0}', github.event.pull_request.number)"
          ),
      ],
    ]
  );

  row(
    "the events of one head evaluate to one group",
    (files) => {
      const actions = ["opened", "synchronize", "reopened", "ready_for_review"];
      const groups = actions.map((action, at) =>
        prGroup(files, HEAD_A, MERGE_A, `4900000031${at}`, action)
      );
      return groups.flatMap((group, at) =>
        same(group, groups[0])
          ? []
          : [
              `the ${actions[at]} run of head ${HEAD_A} evaluates to ${group}, and the opened run to ${groups[0]}`,
            ]
      );
    },
    [
      [
        "a copy whose pull-request group holds the run id",
        (files) =>
          withWorkflowGroup(
            files,
            "ci",
            "github.event_name == 'pull_request'",
            "format('ci-{0}-{1}', github.event.pull_request.number, github.run_id)"
          ),
      ],
    ]
  );

  row(
    "tests-closed.yaml's group and ci.yaml's pull-request group evaluate to one string for one pull request and head",
    (files) =>
      [
        [HEAD_A, MERGE_A],
        [HEAD_B, MERGE_B],
      ].flatMap(([head, merge], at) => {
        const open = prGroup(files, head, merge, `4900000032${at}`);
        const closed = workflowGroup(
          files.closed,
          pullRequestRun(head, merge, `4900000033${at}`, "closed"),
          "tests-closed.yaml"
        );
        return same(open, closed)
          ? []
          : [
              `the close of head ${head} joins ${closed}, and that head's run is in ${open}, which the close then leaves live`,
            ];
      }),
    [
      [
        "a copy whose close group differs from the one it joins",
        (files) => {
          const copy = structuredClone(files);
          const own = fieldExpression(String(groupOf(copy.closed.concurrency) ?? ""));
          const group = `\${{ format('{0}-closed', (${own})) }}`;
          copy.closed.concurrency = { ...obj(copy.closed.concurrency), group };
          return copy;
        },
      ],
    ]
  );
});

// ---------------------------------------------------------------------------------------------
// Decision 41: pr-title takes no planned gate (plan #workflow-verdict; c-workflow-rules).

describe("Decision 41: when pr-title starts", () => {
  const prTitle = (files: Files) => {
    const job = obj(files.ci.jobs)["pr-title"];
    if (!isObj(job)) throw new Error("ci.yaml has no pr-title job");
    return job;
  };
  const changes = (result: Need["result"], outputs: Obj = {}): Record<string, Need> => ({
    changes: { result, outputs },
  });

  row(
    "pr-title runs after a failed and after a skipped changes on a pull-request event and on a merge group's re-run attempt",
    (files) => {
      const states: { label: string; contexts: Obj; ended: Record<string, Need> }[] = [
        {
          label: "a pull request's run whose changes failed",
          contexts: pullRequestRun(HEAD_A, MERGE_A, "49000000401"),
          ended: changes("failure"),
        },
        {
          label: "a pull request's run whose changes was skipped",
          contexts: pullRequestRun(HEAD_A, MERGE_A, "49000000402"),
          ended: changes("skipped"),
        },
        {
          label: "a merge group's re-run attempt, whose changes was skipped",
          contexts: mergeGroupRun("49000000403", "2"),
          ended: changes("skipped"),
        },
        {
          label: "a merge group's re-run attempt whose changes failed",
          contexts: mergeGroupRun("49000000404", "2"),
          ended: changes("failure"),
        },
      ];
      const job = prTitle(files);
      return states.flatMap(({ label, contexts, ended }) =>
        starts(job, contexts, ended)
          ? []
          : [`on ${label}, pr-title's if: is false, so it skips and posts a passing pr-title`]
      );
    },
    [
      [
        "a copy whose pr-title takes the plain planned gate",
        (files) =>
          withPrTitle(
            files,
            "changes",
            `\${{ !github.event.pull_request.draft && needs.changes.outputs.pr_title_planned == 'true' }}`
          ),
      ],
    ]
  );

  row(
    "on a dispatch pr-title starts only when changes succeeded and planned it",
    (files) => {
      const job = prTitle(files);
      const request = dispatchRun(files, BRANCH, HEAD_A, "49000000411", REQUEST);
      const main = dispatchRun(files, "refs/heads/main", MAIN_SHA, "49000000412", {
        "migration-base": MERGE_A,
      });
      const states: { label: string; run: Run; ended: Record<string, Need>; want: boolean }[] = [
        {
          label: "a request of test, whose changes succeeded and did not plan pr-title",
          run: request,
          ended: changes("success", { pr_title_planned: "false" }),
          want: false,
        },
        {
          label: "a dispatch of main whose changes planned pr-title and then failed",
          run: main,
          ended: changes("failure", { pr_title_planned: "true" }),
          want: false,
        },
        {
          label: "a dispatch of main whose changes succeeded and planned pr-title",
          run: main,
          ended: changes("success", { pr_title_planned: "true" }),
          want: true,
        },
      ];
      const problems = [...request.refused, ...main.refused];
      for (const { label, run, ended, want } of states) {
        if (starts(job, run.contexts, ended) !== want)
          problems.push(`on ${label}, pr-title ${want ? "skips" : "starts"}`);
      }
      return problems;
    },
    [
      [
        "a copy whose pr-title keeps its d679cfeb if: and needs no job",
        (files) => withPrTitle(files, undefined, `\${{ !github.event.pull_request.draft }}`),
      ],
    ]
  );
});

// ---------------------------------------------------------------------------------------------
// Decision 47: marking a draft ready is a same-head event (plan #same-head; c-same-head).

// The contexts GitHub offers a step's if: and a job's outputs.
const STEP_IF = [
  "github",
  "needs",
  "strategy",
  "matrix",
  "job",
  "runner",
  "env",
  "vars",
  "secrets",
  "steps",
  "inputs",
];

/** The activity types of the pull_request trigger of ci.yaml: its types, GitHub's default where
 * it gives none, nothing where it has no such trigger. */
function pullRequestTypes(files: Files): string[] {
  const on = obj(files.ci.on);
  if (!Object.hasOwn(on, "pull_request")) return [];
  const types = obj(on.pull_request).types;
  if (types === undefined || types === null) return ["opened", "synchronize", "reopened"];
  return (Array.isArray(types) ? types : [types]).map(String);
}

/** The changes job's steps as GitHub runs them in a run of `contexts`: each step's if: evaluated
 * over the steps before it, a step that runs succeeding with the outputs `written` gives its id,
 * and a skipped one writing none; and the job's outputs over those steps. */
function changesRun(files: Files, contexts: Obj, written: Record<string, Obj>) {
  const job = obj(obj(files.ci.jobs).changes);
  const status = (name: string, value: boolean): FunctionDefinition => ({
    name,
    minArgs: 0,
    maxArgs: 0,
    call: () => new data.BooleanData(value),
  });
  const functions = [
    status("success", true),
    status("failure", false),
    status("cancelled", false),
    status("always", true),
  ];
  const steps: Record<string, Obj> = {};
  for (const step of Array.isArray(job.steps) ? job.steps.map(obj) : []) {
    const condition = conditionExpression(step.if);
    const effective =
      condition === ""
        ? "success()"
        : callsStatusFunction(condition)
          ? condition
          : `success() && (${condition})`;
    const runs = truthy(evaluate(effective, { ...contexts, steps }, STEP_IF, functions));
    if (typeof step.id !== "string") continue;
    steps[step.id] = runs
      ? { outputs: written[step.id] ?? {}, outcome: "success", conclusion: "success" }
      : { outputs: {}, outcome: "skipped", conclusion: "skipped" };
  }
  const outputs: Obj = {};
  for (const [name, value] of Object.entries(obj(job.outputs))) {
    outputs[name] = field(value, { ...contexts, steps }, STEP_IF);
  }
  return { steps, outputs };
}

/** The jobs GitHub starts in a run of `contexts` whose changes job wrote `outputs`: each job once
 * every job it needs has ended, when its if: holds; a job that starts succeeds. */
function startedJobs(files: Files, contexts: Obj, outputs: Obj): string[] {
  const jobs = obj(files.ci.jobs);
  const ended: Record<string, Need> = {};
  const started: string[] = [];
  let left = Object.keys(jobs);
  while (left.length > 0) {
    const ready = left.filter((name) =>
      needsOf(obj(jobs[name])).every((need) => Object.hasOwn(ended, need))
    );
    if (ready.length === 0) throw new Error(`ci.yaml's jobs ${left.join(", ")} never start`);
    for (const name of ready) {
      const runs = starts(obj(jobs[name]), contexts, ended);
      if (runs) started.push(name);
      ended[name] = {
        result: runs ? "success" : "skipped",
        outputs: name === "changes" && runs ? outputs : {},
      };
    }
    left = left.filter((name) => !ready.includes(name));
  }
  return started;
}

function withChangesStepIf(files: Files, id: string, condition: string): Files {
  const copy = structuredClone(files);
  const steps = obj(obj(copy.ci.jobs).changes).steps;
  for (const step of Array.isArray(steps) ? steps : []) {
    if (isObj(step) && step.id === id) step.if = condition;
  }
  return copy;
}

function withJobIf(files: Files, job: string, condition: string): Files {
  const copy = structuredClone(files);
  const jobs = obj(copy.ci.jobs);
  jobs[job] = { ...obj(jobs[job]), if: condition };
  return copy;
}

describe("Decision 47: a draft's run does the work, and marking it ready runs pr-title", () => {
  const DRAFT_RUN = "49000000501";
  const READY_RUN = "49000000502";
  // The jobs a skip run still starts (Verification's c-same-head); every other job is work.
  const SKIP_RUN_JOBS = ["changes", "ci-ok", "pr-title", "changelog-fragments"];
  // What the plan step of a pull request's push writes: work for shard, lint and
  // priority-conflicts.
  const PLAN: Obj = {
    shard: JSON.stringify([{ entry: "x86-64-1" }]),
    browser: "[]",
    lint: JSON.stringify([{ entry: "lint" }]),
    shard_planned: "true",
    browser_planned: "false",
    lint_planned: "true",
    browser_report_planned: "false",
    priority_conflicts_planned: "true",
    pr_title_planned: "true",
  };
  const PLANNED_WORK = ["shard", "lint", "priority-conflicts"];
  /** The pull_request run of `action` at HEAD_A, the pull request a draft or not, whose same-head
   * step finds `sameHead` (a run id, or "" for none): whether ci.yaml runs on that action, and the
   * jobs the run starts. */
  const prRun = (files: Files, runId: string, action: string, draft: boolean, sameHead: string) => {
    const contexts = pullRequestRun(HEAD_A, MERGE_A, runId, action);
    obj(obj(obj(contexts.github).event).pull_request).draft = draft;
    const { outputs } = changesRun(files, contexts, {
      ref: { is_main: "false" },
      "same-head": sameHead ? { same_head_run: sameHead } : {},
      base: { sha: MAIN_SHA, registry_mode: "head" },
      plan: PLAN,
    });
    return {
      triggered: pullRequestTypes(files).includes(action),
      started: startedJobs(files, contexts, outputs),
    };
  };

  row(
    "a draft's push runs the work and skips pr-title; marking it ready starts a run that starts no work job and runs changes, pr-title, changelog-fragments and ci-ok",
    (files) => {
      const problems: string[] = [];
      const draft = prRun(files, DRAFT_RUN, "synchronize", true, "");
      if (!draft.triggered) problems.push("a draft's push starts no run of ci.yaml");
      for (const job of PLANNED_WORK) {
        if (!draft.started.includes(job))
          problems.push(`the draft's run, whose plan holds ${job}'s work, does not start ${job}`);
      }
      if (draft.started.includes("pr-title"))
        problems.push("the draft's run starts pr-title, which the draft term skips");
      // The ready run's same-head step finds the draft's run, which did the head's work.
      const ready = prRun(files, READY_RUN, "ready_for_review", false, DRAFT_RUN);
      if (!ready.triggered) {
        problems.push(
          "marking the draft ready starts no run of ci.yaml, so the head gets no pr-title until its next push"
        );
        return problems;
      }
      const work = ready.started.filter((job) => !SKIP_RUN_JOBS.includes(job));
      if (work.length > 0) {
        problems.push(
          `the ready run, whose changes found run ${DRAFT_RUN} done with the head's work, starts ${work.join(", ")} a second time`
        );
      }
      for (const job of SKIP_RUN_JOBS) {
        if (!ready.started.includes(job)) problems.push(`the ready run does not start ${job}`);
      }
      return problems;
    },
    [
      [
        "a copy whose same-head step skips the ready event, whose ready run runs the work a second time",
        (files) =>
          withChangesStepIf(
            files,
            "same-head",
            "github.event_name == 'pull_request' && github.event.action != 'ready_for_review'"
          ),
      ],
      [
        "a copy whose pull_request types leave out ready_for_review, which starts no ready run and so no pr-title",
        (files) => {
          const copy = structuredClone(files);
          obj(obj(copy.ci.on).pull_request).types = ["opened", "reopened", "synchronize"];
          return copy;
        },
      ],
      [
        "a copy whose pr-title carries the skip term, whose ready run starts no pr-title",
        (files) =>
          withJobIf(
            files,
            "pr-title",
            `\${{ (${conditionExpression(obj(obj(files.ci.jobs)["pr-title"]).if)}) && !needs.changes.outputs.same_head_run }}`
          ),
      ],
      [
        "a copy whose shard carries the draft term of the router before #7520, whose draft run runs no shard work",
        (files) =>
          withJobIf(
            files,
            "shard",
            `\${{ (${conditionExpression(obj(obj(files.ci.jobs).shard).if)}) && !github.event.pull_request.draft }}`
          ),
      ],
    ]
  );

  row(
    "only a pull_request run reads its head's other runs: on a trusted approval's call, a merge group, a schedule and a dispatch no same-head step runs",
    (files) => {
      const sameHeadRuns = (contexts: Obj) =>
        changesRun(files, contexts, {}).steps["same-head"]?.outcome === "success";
      const problems: string[] = [];
      if (!sameHeadRuns(pullRequestRun(HEAD_A, MERGE_A, "49000000511")))
        problems.push("a pull_request run's same-head step does not run");
      const others: { label: string; contexts: Obj }[] = [
        {
          label: "a trusted approval's call",
          contexts: approvalCall(files, "49000000512").contexts,
        },
        { label: "a merge group", contexts: mergeGroupRun("49000000513", "1") },
        { label: "the daily schedule", contexts: scheduleRun("49000000514") },
        {
          label: "a request of test",
          contexts: dispatchRun(files, BRANCH, HEAD_A, "49000000515", REQUEST).contexts,
        },
      ];
      for (const { label, contexts } of others) {
        if (sameHeadRuns(contexts))
          problems.push(
            `on ${label} the same-head step runs, so another run of the pull request's head can skip its work`
          );
      }
      return problems;
    },
    [
      [
        "a copy whose same-head step runs wherever the payload carries a pull request",
        (files) => withChangesStepIf(files, "same-head", "github.event.pull_request"),
      ],
    ]
  );
});

// ---------------------------------------------------------------------------------------------
// Decision 28: a deep request reaches the supplied model workflow only after admission
// (plan #model-binding; c-one-job). Admission's reasons are exercised by ci-request.test.sh;
// the empty plan by bazel-shards' tests. These rows hold the workflow between them.

describe("Decision 28: the deep request reaches only the supplied model work", () => {
  const DEEP_REQUEST = { ...REQUEST, job: "formal-models", "formal-models-deep": true };
  const NOTHING: Obj = {
    shard: "[]",
    browser: "[]",
    lint: "[]",
    shard_planned: "false",
    browser_planned: "false",
    lint_planned: "false",
    browser_report_planned: "false",
    priority_conflicts_planned: "false",
    pr_title_planned: "false",
  };
  const MAIN_DEEP = { ...NOTHING, priority_conflicts_planned: "true", pr_title_planned: "true" };
  const MODELS_REQUEST = {
    ...NOTHING,
    shard: JSON.stringify([{ entry: "request_formal-models_arm64-formal-models_1" }]),
    shard_planned: "true",
  };
  const WORK_JOBS = [
    "shard",
    "browser",
    "lint",
    "browser-report",
    "priority-conflicts",
    "pr-title",
  ];

  /** What changes publishes from its ref, admission and plan steps, not a second set of job
   * outputs: in particular a refused admission skips the plan step and publishes no gates. */
  const changesOf = (files: Files, run: Run, main: boolean, mode: string, plan: Obj): Need => ({
    result: "success",
    outputs: changesRun(files, run.contexts, {
      ref: { is_main: String(main) },
      request: {
        dispatch_mode: mode,
        requested_job: mode === "request" || (mode === "deep" && !main) ? "formal-models" : "",
        refusal: mode === "refused" ? "formal-models-deep needs job=formal-models off main" : "",
      },
      plan,
    }).outputs,
  });

  /** The jobs of the model workflow that start, including their transitive needs: its selector
   * stands in as succeeding and publishing one model, so the row holds a leg to starting too. */
  const modelsStarted = (files: Files, run: Run, changes: Need): string[] => {
    if (!starts(deepJob(files), run.contexts, { changes })) return [];
    const contexts = deepCall(files, run, changes);
    const jobs = obj(files.models.jobs);
    const ended: Record<string, Need> = {};
    const started: string[] = [];
    let left = Object.keys(jobs);
    while (left.length > 0) {
      const ready = left.filter((name) =>
        needsOf(obj(jobs[name])).every((need) => Object.hasOwn(ended, need))
      );
      if (ready.length === 0) throw new Error("the model workflow's jobs never reach their needs");
      for (const name of ready) {
        const job = obj(jobs[name]);
        const runs = starts(job, contexts, ended);
        if (runs) started.push(name);
        ended[name] = {
          result: runs ? "success" : "skipped",
          outputs: runs ? { models: JSON.stringify([{ id: "fixture" }]) } : {},
        };
      }
      left = left.filter((name) => !ready.includes(name));
    }
    return started;
  };

  row(
    "an admitted branch deep request starts only the model work, main keeps its ancillary jobs, and refusals, non-deep runs and failed changes start no model work",
    (files) => {
      const states = [
        {
          label: "an admitted deep request off main",
          run: dispatchRun(files, BRANCH, HEAD_A, "49000000601", DEEP_REQUEST),
          main: false,
          mode: "deep",
          plan: NOTHING,
          want: [],
          deep: true,
        },
        {
          label: "a deep dispatch of exactly main",
          run: dispatchRun(files, "refs/heads/main", MAIN_SHA, "49000000602", {
            "formal-models-deep": true,
          }),
          main: true,
          mode: "deep",
          plan: MAIN_DEEP,
          want: ["priority-conflicts", "pr-title"],
          deep: true,
        },
        ...[BRANCH, "refs/heads/Main", "refs/tags/main"].map((ref, at) => ({
          label: `a deep dispatch of ${ref} admission refused`,
          run: dispatchRun(files, ref, HEAD_A, `4900000061${at}`, {
            "formal-models-deep": true,
          }),
          main: false,
          mode: "refused",
          plan: MAIN_DEEP, // must not leak gates from a plan step the refusal skips
          want: [],
          deep: false,
        })),
        {
          label: "an ordinary request of formal-models at ci depth",
          run: dispatchRun(files, BRANCH, HEAD_A, "49000000621", {
            ...REQUEST,
            job: "formal-models",
          }),
          main: false,
          mode: "request",
          plan: MODELS_REQUEST,
          want: ["shard"],
          deep: false,
        },
      ];
      const problems = states.flatMap(({ run }) => run.refused);
      const [leg] = legJob(files.models);
      for (const state of states) {
        const changes = changesOf(files, state.run, state.main, state.mode, state.plan);
        const models = modelsStarted(files, state.run, changes);
        if (state.deep ? !models.includes(leg) : models.length > 0) {
          problems.push(`${state.label}: model jobs ${models.join(", ") || "none"} start`);
        }
        const work = startedJobs(files, state.run.contexts, changes.outputs).filter((job) =>
          WORK_JOBS.includes(job)
        );
        if (JSON.stringify(work.sort()) !== JSON.stringify(state.want.sort())) {
          problems.push(`${state.label}: work jobs ${work.join(", ") || "none"} start`);
        }
        if (state.deep) {
          for (const outputs of [{}, changes.outputs]) {
            if (modelsStarted(files, state.run, { result: "failure", outputs }).length > 0) {
              problems.push(`${state.label}: model work starts after a failed changes`);
            }
          }
        }
      }
      return problems;
    },
    [
      [
        "a copy whose model selector ignores admission",
        (files) => {
          const copy = structuredClone(files);
          const [, legs] = legJob(copy.models);
          const selector = needsOf(legs)[0];
          obj(obj(copy.models.jobs)[selector]).if = "true";
          return copy;
        },
      ],
      [
        "a copy whose deep job runs a non-deep request's models",
        (files) => {
          const copy = withJobIf(
            files,
            DEEP_JOB,
            "${{ github.event_name == 'workflow_dispatch' }}"
          );
          const [, legs] = legJob(copy.models);
          obj(obj(copy.models.jobs)[needsOf(legs)[0]]).if = "true";
          return copy;
        },
      ],
      [
        "a copy whose deep job ignores changes' failure after admission",
        (files) => withJobIf(files, DEEP_JOB, "${{ always() && inputs.formal-models-deep }}"),
      ],
    ]
  );

  row(
    "the deep job passes the model subset string to the supplied workflow unchanged, on main and off it",
    (files) => {
      const problems: string[] = [];
      for (const ref of [BRANCH, "refs/heads/main", "refs/heads/Main"]) {
        for (const subset of ["", "airlock", "  fixture   airlock  "]) {
          const run = dispatchRun(files, ref, HEAD_A, "49000000631", {
            ...DEEP_REQUEST,
            "formal-models-models": subset,
          });
          problems.push(...run.refused);
          const contexts = deepCall(files, run, { result: "success", outputs: {} });
          if (obj(contexts.inputs).models !== subset) {
            problems.push(
              `${ref}: the call gives models ${JSON.stringify(obj(contexts.inputs).models)}, not ${JSON.stringify(subset)}`
            );
          }
        }
      }
      return problems;
    },
    [
      [
        "a copy whose call drops the model subset",
        (files) => {
          const copy = structuredClone(files);
          obj(deepJob(copy).with).models = "";
          return copy;
        },
      ],
    ]
  );

  row(
    "a deep dispatch's ci-ok name and reconcile guard use the raw input even when changes failed or published no mode",
    (files) => {
      const verdict = obj(obj(files.ci.jobs)["ci-ok"]);
      const steps = Array.isArray(verdict.steps) ? verdict.steps.map(obj) : [];
      const reconcile = steps.find((step) => step.run === ".github/scripts/ci-ok-reconcile.sh");
      if (!reconcile) throw new Error("ci-ok has no reconcile step");
      const problems: string[] = [];
      for (const ref of ["refs/heads/main", BRANCH, "refs/heads/Main"]) {
        const run = dispatchRun(files, ref, MAIN_SHA, "49000000641", {
          ...DEEP_REQUEST,
        });
        problems.push(...run.refused);
        for (const changes of [
          { result: "failure", outputs: {} },
          { result: "failure", outputs: { ref_is_main: "true" } },
          { result: "failure", outputs: { ref_is_main: "true", dispatch_mode: "deep" } },
          { result: "success", outputs: { ref_is_main: "true", dispatch_mode: "deep" } },
        ] satisfies Need[]) {
          const contexts = {
            ...run.contexts,
            needs: { changes },
            steps: { verdict: { outcome: "failure" } },
          };
          const name = field(verdict.name, contexts, JOB_IF);
          if (name !== "ci-ok (dispatch)")
            problems.push(`${ref} with changes ${JSON.stringify(changes)} reports ${name}`);
          if (
            truthy(
              evaluate(conditionExpression(reconcile.if), contexts, STEP_IF, [
                { name: "always", minArgs: 0, maxArgs: 0, call: () => new data.BooleanData(true) },
              ])
            )
          ) {
            problems.push(`${ref} with changes ${JSON.stringify(changes)} reconciles ci-ok`);
          }
        }
      }
      return problems;
    },
    [
      [
        "a copy whose name reads the mode instead of the raw deep input",
        (files) => {
          const copy = structuredClone(files);
          const verdict = obj(obj(copy.ci.jobs)["ci-ok"]);
          verdict.name = String(verdict.name).replaceAll(
            "inputs.formal-models-deep",
            "needs.changes.outputs.dispatch_mode == 'deep'"
          );
          return copy;
        },
      ],
      [
        "a copy whose reconcile guard reads the mode instead of the raw deep input",
        (files) => {
          const copy = structuredClone(files);
          const verdict = obj(obj(copy.ci.jobs)["ci-ok"]);
          for (const step of Array.isArray(verdict.steps) ? verdict.steps.map(obj) : []) {
            if (step.run === ".github/scripts/ci-ok-reconcile.sh") {
              step.if = String(step.if).replaceAll(
                "inputs.formal-models-deep",
                "needs.changes.outputs.dispatch_mode == 'deep'"
              );
            }
          }
          return copy;
        },
      ],
    ]
  );

  row(
    "a deep run's workflow and model-leg groups never cancel in progress, on main and off it",
    (files) => {
      const problems: string[] = [];
      const [, legs] = legJob(files.models);
      for (const [ref, main] of [
        [BRANCH, false],
        ["refs/heads/Main", false],
        ["refs/heads/main", true],
      ] as const) {
        const run = dispatchRun(files, ref, MAIN_SHA, "49000000651", DEEP_REQUEST);
        problems.push(...run.refused);
        const call = deepCall(files, run, {
          result: "success",
          outputs: { ref_is_main: String(main) },
        });
        for (const [label, value, contexts, names] of [
          [
            "workflow",
            obj(files.ci.concurrency)["cancel-in-progress"],
            run.contexts,
            WORKFLOW_GROUP,
          ],
          [
            "model leg",
            obj(legs.concurrency)["cancel-in-progress"],
            { ...call, needs: {}, strategy: {}, matrix: { model: { id: "fixture" } } },
            JOB_GROUP,
          ],
        ] as const) {
          if (field(value, contexts, names) !== "false")
            problems.push(`${ref}: the ${label} group cancels in progress`);
        }
      }
      return problems;
    },
    [
      [
        "a copy whose model legs cancel in progress",
        (files) => {
          const copy = structuredClone(files);
          const [, legs] = legJob(copy.models);
          obj(legs.concurrency)["cancel-in-progress"] = true;
          return copy;
        },
      ],
    ]
  );
});

describe("Decision 28: a deep dispatch keeps its workflow-level run-id group", () => {
  row(
    "two deep dispatches on one ref keep distinct workflow groups on main and off it",
    (files) => {
      const problems: string[] = [];
      for (const ref of [BRANCH, "refs/heads/main", "refs/heads/Main"]) {
        const groups = ["49000000661", "49000000662"].map((id) => {
          const run = dispatchRun(files, ref, MAIN_SHA, id, { "formal-models-deep": true });
          problems.push(...run.refused);
          const group = workflowGroup(files.ci, run.contexts, "ci.yaml");
          if (!holds(group, id)) problems.push(`${ref}: ${group} holds no run id ${id}`);
          return group;
        });
        if (same(groups[0], groups[1]))
          problems.push(`${ref}: two deep dispatches share workflow group ${groups[0]}`);
      }
      return problems;
    },
    [
      [
        "a copy whose deep workflow group is its ref",
        (files) => withWorkflowGroup(files, "ci", "inputs.formal-models-deep", "github.ref"),
      ],
    ]
  );
});
