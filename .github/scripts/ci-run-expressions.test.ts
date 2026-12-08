// .github/scripts/ci-run-expressions.test.ts
//
// The expressions of .github/workflows/ci.yaml that a check reads in a requested test run (plan
// Decision 43; checks c-one-job, c-replacement-accept, c-same-head and c-workflow-rules),
// evaluated as GitHub evaluates them: the workflow's concurrency group and run-name, pr-title's
// if:, and the deep job's call of ci-job-formal-models.yaml, whose jobs' if:s and whose model
// legs' concurrency group it reads under the caller's run, beside the group of tests-closed.yaml,
// which joins one of ci.yaml's, and the call of ci.yaml in large-pr-lanes.yaml; and, for a pull
// request's draft and ready runs (Decision 47), the trigger's types, the changes job's step if:s
// and outputs, and every job's if:, which the rows of each mode of a dispatch whose changes job
// fails read too (c-one-job). Each file is read with yaml 2.9.0, and each expression is lexed,
// parsed and evaluated by GitHub's own library, @actions/expressions 0.3.61 (the version
// .github/ci-notes/ci.md records); a value with text around its expressions is evaluated as the
// format() call GitHub's workflow parser makes of it.
// And, for .github/workflows/dispatch-browser-nightly.yaml (plan #nightly; check
// c-nightly-branch), the workflow's concurrency group, every job's if: and the shell of its guard,
// the job the full browser lane needs: the guard's steps run through bash as the runner runs them,
// since an expression compares strings with no regard to case and the guard does not, and the
// ci.yaml request its warning names is read against ci.yaml's inputs and the source jobs of
// .github/ci/configurations.json.
// And, for ci.yaml's shard job (plan Decision 49), its steps in their order: identity-out.sh and
// the step that lists the browser row lists run through bash, each upload by a stand-in that keeps
// what it would send, and every other step stands in as a success, over Bazel's own captured cold
// invocation, so that a value of the cache's identity planted in a row list is never uploaded.
// This file is a test-only evaluator of the real files: no rule or reader of the workflows
// evaluates an expression, and nothing here routes a run.
//
// A run's inputs are built as GitHub builds them from the inputs its workflow declares for its
// trigger, with their defaults and types. A dispatch that gives an input ci.yaml does not declare
// is one GitHub refuses, and its row says so. GitHub compares group names with no regard to case
// ("The concurrency group name is case insensitive", the workflow syntax reference), so the rows
// compare them that way. A job's if: with no status function is evaluated as `success() && (...)`,
// where success() is true when every job it needs succeeded, as GitHub does.
//
// Each row is a function of the files and returns what it found wrong, nothing when the files
// hold. Its negative control runs the same row over a copy of the files in which the one
// expression, script line or job the control names is changed, and requires the row to refuse
// that copy.
import { describe, expect, test } from "bun:test";
import { spawnSync } from "node:child_process";
import {
  appendFileSync,
  copyFileSync,
  cpSync,
  existsSync,
  mkdirSync,
  mkdtempSync,
  readdirSync,
  readFileSync,
  rmSync,
  statSync,
  writeFileSync,
} from "node:fs";
import { tmpdir } from "node:os";
import { dirname, join, normalize, relative } from "node:path";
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
  nightly: Obj;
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
  nightly: load("dispatch-browser-nightly.yaml"),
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

/** The condition GitHub evaluates for an if:: success() where it has none, the if: as written
 * where it calls a status function, and `success() && (...)` around any other. */
function effectiveCondition(raw: unknown): string {
  const condition = conditionExpression(raw);
  return condition === ""
    ? "success()"
    : callsStatusFunction(condition)
      ? condition
      : `success() && (${condition})`;
}

/** The status function `name`, which answers `value`. */
function statusFunction(name: string, value: boolean): FunctionDefinition {
  return { name, minArgs: 0, maxArgs: 0, call: () => new data.BooleanData(value) };
}

/** The four status functions of a job or a step whose earlier work succeeded as `success` says
 * and failed as `failure` says. */
function statusFunctions(success: boolean, failure = !success): FunctionDefinition[] {
  return [
    statusFunction("success", success),
    statusFunction("failure", failure),
    statusFunction("cancelled", false),
    statusFunction("always", true),
  ];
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
  const functions = statusFunctions(
    results.every((result) => result === "success"),
    results.some((result) => result === "failure")
  );
  return truthy(evaluate(effectiveCondition(job.if), { ...contexts, needs }, JOB_IF, functions));
}

/** The jobs of `jobs` GitHub starts in a run of `contexts`, and how each ended: each job once
 * every job it needs has ended, when its if: holds, ending as `endOf` says, and a job that does not
 * start ending skipped. `stuck` is the error of the jobs left when none of them can start. */
function scheduleJobs(
  jobs: Obj,
  contexts: Obj,
  endOf: (name: string, job: Obj, ended: Record<string, Need>) => Need,
  stuck: (left: string[]) => string
): { started: string[]; ended: Record<string, Need> } {
  const ended: Record<string, Need> = {};
  const started: string[] = [];
  let left = Object.keys(jobs);
  while (left.length > 0) {
    const ready = left.filter((name) =>
      needsOf(obj(jobs[name])).every((need) => Object.hasOwn(ended, need))
    );
    if (ready.length === 0) throw new Error(stuck(left));
    for (const name of ready) {
      const job = obj(jobs[name]);
      if (starts(job, contexts, ended)) {
        started.push(name);
        ended[name] = endOf(name, job, ended);
      } else {
        ended[name] = { result: "skipped", outputs: {} };
      }
    }
    left = left.filter((name) => !ready.includes(name));
  }
  return { started, ended };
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

/** A negative control: its name, and the copy of the files it runs a row over. */
type Control = [string, (files: Files) => Files];

function row(name: string, check: (files: Files) => string[], controls: Control[] = []) {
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
  const REQUEST_GROUP_IS_REF: Control = [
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
          run: dispatchRun(files, BRANCH, HEAD_B, "49000000112", REQUEST),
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
 * and a skipped one writing none, but for the step whose id is `fails`, which fails once it has
 * written its outputs, as GitHub keeps them, so that success() is false and failure() true for
 * every step after it; and the job's outputs over those steps, and whether a step failed. */
function changesRun(files: Files, contexts: Obj, written: Record<string, Obj>, fails = "") {
  const job = obj(obj(files.ci.jobs).changes);
  const steps: Record<string, Obj> = {};
  let failed = false;
  for (const step of Array.isArray(job.steps) ? job.steps.map(obj) : []) {
    const effective = effectiveCondition(step.if);
    const functions = statusFunctions(!failed);
    const runs = truthy(evaluate(effective, { ...contexts, steps }, STEP_IF, functions));
    const outcome = runs && step.id === fails ? "failure" : "success";
    if (outcome === "failure") failed = true;
    if (typeof step.id !== "string") continue;
    steps[step.id] = runs
      ? { outputs: written[step.id] ?? {}, outcome, conclusion: outcome }
      : { outputs: {}, outcome: "skipped", conclusion: "skipped" };
  }
  const outputs: Obj = {};
  for (const [name, value] of Object.entries(obj(job.outputs))) {
    outputs[name] = field(value, { ...contexts, steps }, STEP_IF);
  }
  return { steps, outputs, failed };
}

/** The jobs GitHub starts in a run of `contexts` whose changes job ended `result` having written
 * `outputs`: each job once every job it needs has ended, when its if: holds; any other job that
 * starts succeeds. */
function startedJobs(
  files: Files,
  contexts: Obj,
  outputs: Obj,
  result: Need["result"] = "success"
): string[] {
  return scheduleJobs(
    obj(files.ci.jobs),
    contexts,
    (name) => (name === "changes" ? { result, outputs } : { result: "success", outputs: {} }),
    (left) => `ci.yaml's jobs ${left.join(", ")} never start`
  ).started;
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
    return scheduleJobs(
      obj(files.models.jobs),
      deepCall(files, run, changes),
      () => ({ result: "success", outputs: { models: JSON.stringify([{ id: "fixture" }]) } }),
      () => "the model workflow's jobs never reach their needs"
    ).started;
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
                statusFunction("always", true),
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

// ---------------------------------------------------------------------------------------------
// c-one-job: a dispatch whose changes job fails starts no work job (plan #workflow-verdict). Each
// mode of a dispatch meets each fault of changes: a step that fails after the step that publishes
// the mode's plan or refusal, that step failing before it publishes, and a changes that publishes
// no outputs, as after a lost runner or a failed job setup. changesRun runs changes' steps, and
// each job's if: is read over the results of the jobs it needs. Only changes and ci-ok start;
// ci-ok.test.sh holds the verdict's failure and the fault it names.

describe("c-one-job: a dispatch whose changes job fails starts no work job", () => {
  // A branch that is the head of no open pull request, as c-one-job's dispatches name.
  const LONE_BRANCH = "refs/heads/infra-7843-one-job";
  const RELEASE_TAG = "refs/tags/legion-envoy-v30.12.0";
  // The jobs whose start reads the plan on a dispatch: the five gated jobs and pr-title.
  const PLANNED_JOBS = [
    "shard",
    "browser",
    "lint",
    "browser-report",
    "priority-conflicts",
    "pr-title",
  ];
  const gate = (job: string) => `${job.replaceAll("-", "_")}_planned`;
  // What the plan step publishes in each mode: the three matrices and the six gates of one plan.
  const ENVOY_GO_PLAN: Obj = {
    shard: JSON.stringify([
      { entry: "request_envoy-go_arm64-envoy_1" },
      { entry: "request_envoy-go_arm64-timeout-900_1" },
    ]),
    browser: "[]",
    lint: "[]",
    shard_planned: "true",
    browser_planned: "false",
    lint_planned: "false",
    browser_report_planned: "true",
    priority_conflicts_planned: "false",
    pr_title_planned: "false",
  };
  // The planner's refusal of a request whose queries give no target to run: the empty plan, no
  // gate, and a refusal that names the head, the base and the job.
  const REFUSED_PLAN: Obj = {
    shard: "[]",
    browser: "[]",
    lint: "[]",
    shard_planned: "false",
    browser_planned: "false",
    lint_planned: "false",
    browser_report_planned: "false",
    priority_conflicts_planned: "false",
    pr_title_planned: "false",
    refusal: `refused: the request of docs at head ${HEAD_A} (base ${MAIN_SHA}, mode request) has no target to run: each query of its pattern sets succeeded and gave none, or only manual targets no pattern names`,
  };
  const MAIN_PLAN: Obj = {
    shard: JSON.stringify([{ entry: "x86-64-1" }, { entry: "arm64-1" }]),
    browser: JSON.stringify([{ entry: "browser-alone" }]),
    lint: JSON.stringify([{ entry: "lint" }]),
    shard_planned: "true",
    browser_planned: "true",
    lint_planned: "true",
    browser_report_planned: "true",
    priority_conflicts_planned: "true",
    pr_title_planned: "true",
  };
  // The release comparison: dispatch-two-builds' and lint's sets, and priority-conflicts.
  const RELEASE_PLAN: Obj = {
    shard: JSON.stringify([{ entry: "x86-64-1" }]),
    browser: "[]",
    lint: JSON.stringify([{ entry: "lint" }, { entry: "lint-base" }]),
    shard_planned: "true",
    browser_planned: "false",
    lint_planned: "true",
    browser_report_planned: "false",
    priority_conflicts_planned: "true",
    pr_title_planned: "false",
  };

  interface Mode {
    label: string;
    run: (files: Files) => Run;
    /** What the ref, request, base and plan steps of changes write where they run. */
    written: Record<string, Obj>;
    /** The step that publishes what changes decided: the plan step, or the request step of a
     * refusal, after which no other step of changes runs. */
    publisher: "plan" | "request";
  }
  const NOT_MAIN = { is_main: "false" };
  const BASE = { sha: MAIN_SHA, registry_mode: "head" };
  const MODES: Mode[] = [
    {
      label: "a request of envoy-go",
      run: (files) => dispatchRun(files, LONE_BRANCH, HEAD_A, "49000000701", { job: "envoy-go" }),
      written: {
        ref: NOT_MAIN,
        request: { dispatch_mode: "request", requested_job: "envoy-go" },
        base: BASE,
        plan: ENVOY_GO_PLAN,
      },
      publisher: "plan",
    },
    {
      label: "a request of a job that is no source job, which the request step refuses",
      run: (files) =>
        dispatchRun(files, LONE_BRANCH, HEAD_A, "49000000702", { job: "no-such-source" }),
      written: {
        ref: NOT_MAIN,
        request: {
          dispatch_mode: "refused",
          refusal:
            "job no-such-source is no source job: no pattern set of .github/ci/configurations.json comes from it",
        },
      },
      publisher: "request",
    },
    {
      label: "a request of docs whose queries give no target to run, which the planner refuses",
      run: (files) => dispatchRun(files, LONE_BRANCH, HEAD_A, "49000000703", { job: "docs" }),
      written: {
        ref: NOT_MAIN,
        request: { dispatch_mode: "request", requested_job: "docs" },
        base: BASE,
        plan: REFUSED_PLAN,
      },
      publisher: "plan",
    },
    {
      label: "a dispatch of refs/heads/main",
      run: (files) => dispatchRun(files, "refs/heads/main", MAIN_SHA, "49000000704", {}),
      written: {
        ref: { is_main: "true" },
        request: { dispatch_mode: "all" },
        base: { sha: MERGE_A, registry_mode: "merged-range" },
        plan: MAIN_PLAN,
      },
      publisher: "plan",
    },
    {
      label: "the release comparison at a release's tag",
      run: (files) =>
        dispatchRun(files, RELEASE_TAG, HEAD_B, "49000000705", { "two-builds-previous": MERGE_B }),
      written: {
        ref: NOT_MAIN,
        request: { dispatch_mode: "release" },
        base: BASE,
        plan: RELEASE_PLAN,
      },
      publisher: "plan",
    },
  ];

  interface Fault {
    label: string;
    /** The step of changes that fails, or "" for a changes that publishes no outputs. */
    fails: string;
    /** What the steps of changes write before that step fails. */
    written: Record<string, Obj>;
    /** Whether the outputs of the mode's publisher reach the outputs of changes. */
    published: boolean;
  }
  const faultsOf = (mode: Mode): Fault[] => {
    const what = mode.publisher === "plan" ? "its plan" : "its refusal";
    const before = Object.fromEntries(
      Object.entries(mode.written).filter(([id]) => id !== mode.publisher)
    );
    return [
      {
        label: `fails after ${what} was published`,
        fails: mode.publisher === "plan" ? "identity-out" : "request",
        written: mode.written,
        published: true,
      },
      {
        label: `fails before ${what} was published`,
        fails: mode.publisher,
        written: before,
        published: false,
      },
      {
        label: "publishes no outputs, as after a lost runner or a failed job setup",
        fails: "",
        written: {},
        published: false,
      },
    ];
  };

  /** What is wrong with the run of `mode` whose changes fails at `fault`: a fault that does not
   * happen, outputs of changes other than the fault leaves, and each job but changes and ci-ok
   * that starts, or either of those that does not. */
  const found = (mode: Mode, fault: Fault, files: Files): string[] => {
    const run = mode.run(files);
    const problems = [...run.refused];
    let outputs: Obj = {};
    if (fault.fails !== "") {
      const changes = changesRun(files, run.contexts, fault.written, fault.fails);
      if (!changes.failed)
        problems.push(`its ${fault.fails} step does not run, so changes does not fail there`);
      outputs = changes.outputs;
      // The outputs of changes that carry what the mode's publisher decided.
      const names =
        mode.publisher === "plan"
          ? [...PLANNED_JOBS.map(gate), "refusal"]
          : ["dispatch_mode", "refusal"];
      const published = obj(mode.written[mode.publisher]);
      for (const name of names) {
        const want = fault.published ? String(published[name] ?? "") : "";
        if (outputs[name] !== want) {
          problems.push(
            `changes publishes ${name}=${JSON.stringify(outputs[name])}, where this fault leaves ${JSON.stringify(want)}`
          );
        }
      }
    }
    const started = startedJobs(files, run.contexts, outputs, "failure");
    const work = started.filter((job) => job !== "changes" && job !== "ci-ok");
    if (work.length > 0) problems.push(`${work.join(", ")} start after changes failed`);
    for (const job of ["changes", "ci-ok"]) {
      if (!started.includes(job)) problems.push(`${job} does not start`);
    }
    return problems;
  };

  /** A copy whose `job` starts after a failed changes, as a fail-open job did before a dispatch
   * failed closed. */
  const failsOpen = (job: string): Control => [
    `a copy whose ${job} fails open after a failed changes`,
    (files) =>
      withJobIf(
        files,
        job,
        `\${{ !cancelled() && (needs.changes.result != 'success' || (${conditionExpression(obj(obj(files.ci.jobs)[job]).if)})) }}`
      ),
  ];
  /** A copy whose `job` reads the gate a failed changes published as if changes had succeeded. */
  const trustsGate = (job: string): Control => [
    `a copy whose ${job} trusts the gate a failed changes published`,
    (files) =>
      withJobIf(
        files,
        job,
        `\${{ !cancelled() && (${conditionExpression(obj(obj(files.ci.jobs)[job]).if).replaceAll("needs.changes.result == 'success'", "true")}) }}`
      ),
  ];

  for (const mode of MODES) {
    for (const fault of faultsOf(mode)) {
      const plan = fault.published ? obj(mode.written.plan) : {};
      row(
        `${mode.label}: changes ${fault.label}, and only changes and ci-ok start`,
        (files) => found(mode, fault, files),
        [
          ...PLANNED_JOBS.map(failsOpen),
          ...PLANNED_JOBS.filter((job) => plan[gate(job)] === "true").map(trustsGate),
        ]
      );
    }
  }
});

// ---------------------------------------------------------------------------------------------
// R8: a dispatch off main holds back the nightly's full browser lane alone (plan #nightly;
// c-nightly-branch). Every job of dispatch-browser-nightly.yaml that calls dispatch-browser.yaml
// is the full lane, the jobs those need are its guard, and every other job, re-record among them,
// is work a dispatch of any ref keeps. The guard's steps run through the shell as the runner runs
// them; a job of the lane that starts is taken to succeed, and every other job to end as its row
// says.

const NIGHTLY = "dispatch-browser-nightly.yaml";
const LANE_WORKFLOW = "./.github/workflows/dispatch-browser.yaml";
// What ci-request.sh requires of a request at the head branch of an open pull request.
const PULL_REQUEST_VALUES = ["pull-request", "head-sha", "issue", "check"];

/** The source jobs a request of ci.yaml may name: the part of each pattern set's from before its
 * first slash, as ci-request.sh reads them from .github/ci/configurations.json. */
function sourceJobs(): Set<string> {
  const file = JSON.parse(
    readFileSync(join(import.meta.dir, "..", "ci", "configurations.json"), "utf8")
  );
  const jobs = new Set<string>();
  const configurations = obj(file).configurations;
  for (const configuration of Array.isArray(configurations) ? configurations : []) {
    const sets = obj(configuration).pattern_sets;
    for (const set of Array.isArray(sets) ? sets : [])
      jobs.add(String(obj(set).from).split("/")[0]);
  }
  return jobs;
}
const SOURCE_JOBS = sourceJobs();

/** A workflow_dispatch of the nightly on `ref` that gives `given`, with the inputs GitHub builds
 * from those the nightly declares. */
function nightlyDispatch(files: Files, ref: string, runId: string, given: Given = {}): Obj {
  const { inputs, strings } = inputsOf(files.nightly, "workflow_dispatch", given);
  return {
    github: githubContext("workflow_dispatch", ref, HEAD_A, runId, {
      workflow: String(files.nightly.name),
      event: { inputs: strings, ref },
    }),
    inputs,
    vars: {},
  };
}

/** The nightly's scheduled run at `cron`, which GitHub starts on main's tip alone. */
function nightlySchedule(files: Files, runId: string, cron: string): Obj {
  return {
    github: githubContext("schedule", "refs/heads/main", MAIN_SHA, runId, {
      workflow: String(files.nightly.name),
      actor: "github-actions[bot]",
      triggering_actor: "github-actions[bot]",
      event: { schedule: cron },
    }),
    inputs: {},
    vars: {},
  };
}

function nightlyCrons(files: Files): string[] {
  const schedule = obj(files.nightly.on).schedule;
  const crons = (Array.isArray(schedule) ? schedule : []).map((entry) => String(obj(entry).cron));
  if (crons.length === 0) throw new Error(`${NIGHTLY} has no schedule`);
  return crons;
}

/** The inputs a dispatch of the nightly can give: none, each boolean input true, and each option
 * of a choice input, so that no input the nightly declares opens the full lane off main. */
function dispatchVariants(files: Files): Given[] {
  const variants: Given[] = [{}];
  const declared = obj(obj(obj(files.nightly.on).workflow_dispatch).inputs);
  for (const [name, spec] of Object.entries(declared)) {
    const { type, options } = obj(spec);
    if (type === "boolean") variants.push({ [name]: true });
    if (type === "choice" && Array.isArray(options)) {
      for (const option of options) variants.push({ [name]: String(option) });
    }
  }
  return variants;
}

function nightlyJobs(files: Files): Obj {
  return obj(files.nightly.jobs);
}

/** The jobs of the full browser lane: each job that calls LANE_WORKFLOW. */
function laneJobs(files: Files): string[] {
  const lanes = Object.entries(nightlyJobs(files))
    .filter(([, job]) => obj(job).uses === LANE_WORKFLOW)
    .map(([name]) => name);
  if (lanes.length === 0)
    throw new Error(`${NIGHTLY} has no job that calls ${LANE_WORKFLOW}, the full browser lane`);
  return lanes;
}

/** The guard: the jobs the full lane's jobs need. */
function guardJobs(files: Files): string[] {
  const jobs = nightlyJobs(files);
  return [...new Set(laneJobs(files).flatMap((lane) => needsOf(obj(jobs[lane]))))];
}

/** Every job that is neither the full lane's nor its guard: re-record among them. */
function otherJobs(files: Files): string[] {
  const held = [...laneJobs(files), ...guardJobs(files)];
  const others = Object.keys(nightlyJobs(files)).filter((name) => !held.includes(name));
  if (others.length === 0)
    throw new Error(`${NIGHTLY} has no job but the full lane and its guard: re-record is gone`);
  return others;
}

// The command the runner runs a step's script with, by the step's shell (GitHub's workflow syntax,
// `jobs.<job_id>.steps[*].shell`); "" is a step, job and workflow that name none.
const SHELLS: Record<string, string[]> = {
  "": ["bash", "-e"],
  bash: ["bash", "--noprofile", "--norc", "-eo", "pipefail"],
  sh: ["sh", "-e"],
};

// Runs the script on its stdin as the runner runs a step, `<shell command> <file>`, with
// $GITHUB_OUTPUT and $GITHUB_STEP_SUMMARY files of its own in a directory it makes and removes,
// and prints the step's exit status, then its stdout, $GITHUB_OUTPUT and stderr, each base64 on a
// line of its own.
const STEP_RUNNER = `dir=$(mktemp -d)
trap 'rm -rf "$dir"' EXIT
cat > "$dir/step.sh"
: > "$dir/output"
: > "$dir/summary"
status=0
GITHUB_OUTPUT=$dir/output GITHUB_STEP_SUMMARY=$dir/summary "$@" "$dir/step.sh" < /dev/null \\
  > "$dir/stdout" 2> "$dir/stderr" || status=$?
echo "$status"
for part in stdout output stderr; do base64 < "$dir/$part" | tr -d '\\n'; echo; done`;

/** The outputs a $GITHUB_OUTPUT file holds, read as the runner reads them: `name=value`, or
 * `name<<delimiter`, the value's lines, then the delimiter alone on a line. */
function stepOutputs(text: string): Obj {
  const outputs: Obj = {};
  const lines = text.split("\n");
  for (let at = 0; at < lines.length; at++) {
    const line = lines[at];
    if (line === "") continue;
    const equals = line.indexOf("=");
    const heredoc = line.indexOf("<<");
    if (heredoc >= 0 && (equals < 0 || heredoc < equals)) {
      const delimiter = line.slice(heredoc + 2);
      const value: string[] = [];
      for (at++; at < lines.length && lines[at] !== delimiter; at++) value.push(lines[at]);
      if (at >= lines.length)
        throw new Error(`$GITHUB_OUTPUT's ${line.slice(0, heredoc)} has no closing ${delimiter}`);
      outputs[line.slice(0, heredoc)] = value.join("\n");
    } else if (equals >= 0) {
      outputs[line.slice(0, equals)] = line.slice(equals + 1);
    } else {
      throw new Error(`$GITHUB_OUTPUT holds the line ${line}, which the runner refuses`);
    }
  }
  return outputs;
}

/** The messages of the `::warning` workflow commands a step printed, unescaped as the runner
 * reads them. */
function warningsOf(stdout: string): string[] {
  return stdout.split("\n").flatMap((line) => {
    const command = /^::warning(?: [^:]*)?::(.*)$/.exec(line.replace(/\r$/, ""));
    if (!command) return [];
    return [command[1].replaceAll("%0D", "\r").replaceAll("%0A", "\n").replaceAll("%25", "%")];
  });
}

/** The variables the runner gives a step of `job` in a run of `github`, with this process's PATH
 * and TMPDIR. */
function runnerVariables(github: Obj, job: string): Record<string, string> {
  const ref = String(github.ref);
  const variables: Record<string, string> = {
    CI: "true",
    GITHUB_ACTIONS: "true",
    GITHUB_ACTOR: String(github.actor),
    GITHUB_EVENT_NAME: String(github.event_name),
    GITHUB_JOB: job,
    GITHUB_REF: ref,
    GITHUB_REF_NAME: String(github.ref_name),
    GITHUB_REF_TYPE: ref.startsWith("refs/tags/") ? "tag" : "branch",
    GITHUB_REPOSITORY: String(github.repository),
    GITHUB_RUN_ATTEMPT: String(github.run_attempt),
    GITHUB_RUN_ID: String(github.run_id),
    GITHUB_SHA: String(github.sha),
    GITHUB_TRIGGERING_ACTOR: String(github.triggering_actor),
    GITHUB_WORKFLOW: String(github.workflow),
  };
  for (const name of ["PATH", "TMPDIR"]) {
    const value = process.env[name];
    if (value !== undefined) variables[name] = value;
  }
  return variables;
}

interface GuardRun extends Need {
  warnings: string[];
}

/** What a step runStep ran did: its outcome, by its exit status, what it printed on stdout and
 * stderr, and what it wrote to $GITHUB_OUTPUT. */
interface StepRun {
  outcome: "success" | "failure";
  stdout: string;
  output: string;
  stderr: string;
}

/** Step `at` of job `jobName` of `workflow`, run through its shell as the runner runs it: the
 * step's shell, else its job's default, else its workflow's; with `env` and then the workflow's,
 * the job's and the step's env:, each evaluated over `contexts`; in `cwd` where one is given. */
function runStep(
  workflow: Obj,
  jobName: string,
  job: Obj,
  step: Obj,
  at: number,
  contexts: Obj,
  env: Record<string, string>,
  cwd?: string
): StepRun {
  const shell = String(
    step.shell ?? obj(obj(job.defaults).run).shell ?? obj(obj(workflow.defaults).run).shell ?? ""
  );
  if (!Object.hasOwn(SHELLS, shell))
    throw new Error(`step ${at + 1} of ${jobName} runs in the shell ${shell}, which no row runs`);
  const variables = { ...env };
  for (const scope of [workflow.env, job.env, step.env]) {
    for (const [key, value] of Object.entries(obj(scope))) {
      variables[key] = field(value, contexts, STEP_IF);
    }
  }
  const ran = spawnSync("bash", ["-eu", "-c", STEP_RUNNER, "step-runner", ...SHELLS[shell]], {
    input: String(step.run ?? ""),
    env: variables,
    cwd,
    encoding: "utf8",
  });
  if (ran.status !== 0)
    throw new Error(
      `the runner of step ${at + 1} of ${jobName} exited ${ran.status}: ${ran.stderr}`
    );
  const [exit, ...parts] = ran.stdout.split("\n");
  const [stdout, output, stderr] = parts.map((part) =>
    Buffer.from(part, "base64").toString("utf8")
  );
  return { outcome: exit === "0" ? "success" : "failure", stdout, output, stderr };
}

/** Each guard run, by its files, its contexts, and its job and needs: a guard's steps read nothing
 * else, so a second run of one is the first run again, and takes the first run's answer. */
const guardRuns = new WeakMap<Files, WeakMap<Obj, Map<string, GuardRun>>>();

/** Guard job `name` in a run of `contexts` whose jobs it needs ended as `needs` says: each step's
 * if: over the steps before it, each step that runs run through its shell, and the job's outputs
 * over its steps. A step that uses an action is one these rows cannot run, and is refused. */
function runGuard(
  files: Files,
  name: string,
  contexts: Obj,
  needs: Record<string, Need>
): GuardRun {
  const runKey = `${name}\0${JSON.stringify(needs)}`;
  let byContexts = guardRuns.get(files);
  if (byContexts === undefined) {
    byContexts = new WeakMap();
    guardRuns.set(files, byContexts);
  }
  let runs = byContexts.get(contexts);
  if (runs === undefined) {
    runs = new Map();
    byContexts.set(contexts, runs);
  }
  const known = runs.get(runKey);
  if (known !== undefined) return known;
  const job = obj(nightlyJobs(files)[name]);
  const steps: Record<string, Obj> = {};
  const warnings: string[] = [];
  let failed = false;
  const stepContexts = () => ({
    ...contexts,
    needs,
    steps,
    strategy: {},
    matrix: {},
    job: {},
    runner: {},
    env: {},
    secrets: {},
  });
  for (const [at, step] of (Array.isArray(job.steps) ? job.steps.map(obj) : []).entries()) {
    if (step.uses !== undefined)
      throw new Error(`step ${at + 1} of ${name} uses ${String(step.uses)}, an action`);
    const effective = effectiveCondition(step.if);
    if (!truthy(evaluate(effective, stepContexts(), STEP_IF, statusFunctions(!failed)))) {
      if (typeof step.id === "string")
        steps[step.id] = { outputs: {}, outcome: "skipped", conclusion: "skipped" };
      continue;
    }
    const env = runnerVariables(obj(contexts.github), name);
    const ran = runStep(files.nightly, name, job, step, at, stepContexts(), env);
    warnings.push(...warningsOf(ran.stdout));
    const continues = String(step["continue-on-error"]) === "true";
    if (ran.outcome === "failure" && !continues) failed = true;
    if (typeof step.id === "string") {
      steps[step.id] = {
        outputs: stepOutputs(ran.output),
        outcome: ran.outcome,
        conclusion: continues ? "success" : ran.outcome,
      };
    }
  }
  const outputs: Obj = {};
  for (const [key, value] of Object.entries(obj(job.outputs))) {
    outputs[key] = field(value, stepContexts(), STEP_IF);
  }
  const run: GuardRun = { result: failed ? "failure" : "success", outputs, warnings };
  runs.set(runKey, run);
  return run;
}

interface NightlyRun {
  started: string[];
  ended: Record<string, Need>;
  warnings: string[];
  conclusion: "success" | "failure";
}

/** The nightly's run of `contexts`: each job once every job it needs has ended, when its if:
 * holds. The guard's jobs run their steps, or end as `guard` says when it is given; a job of the
 * lane that starts succeeds, and every other job that starts ends as `others` says. The run fails
 * when a job of it failed. */
function runNightly(
  files: Files,
  contexts: Obj,
  others: "success" | "failure" = "success",
  guard?: Need
): NightlyRun {
  const jobs = nightlyJobs(files);
  const lanes = laneJobs(files);
  const guards = guardJobs(files);
  const warnings: string[] = [];
  const { started, ended } = scheduleJobs(
    jobs,
    contexts,
    (name, job, earlier) => {
      if (!guards.includes(name))
        return { result: lanes.includes(name) ? "success" : others, outputs: {} };
      if (guard) return guard;
      const needs = Object.fromEntries(needsOf(job).map((need) => [need, earlier[need]]));
      const run = runGuard(files, name, contexts, needs);
      warnings.push(...run.warnings);
      return { result: run.result, outputs: run.outputs };
    },
    (left) => `${NIGHTLY}'s jobs ${left.join(", ")} never start`
  );
  const failed = Object.values(ended).some((need) => need.result === "failure");
  return { started, ended, warnings, conclusion: failed ? "failure" : "success" };
}

/** What is wrong with the nightly's run of `contexts`, labelled `label`, whose ref is exactly main
 * when `main`: its guard ends success, the full lane starts exactly on main, every other job
 * starts, and the run concludes as those jobs do, whether they succeed or fail. */
function heldProblems(files: Files, label: string, contexts: Obj, main: boolean): string[] {
  const lanes = laneJobs(files);
  const others = otherJobs(files);
  const problems: string[] = [];
  for (const result of ["success", "failure"] as const) {
    const run = runNightly(files, contexts, result);
    for (const guard of guardJobs(files)) {
      if (run.ended[guard].result !== "success")
        problems.push(`${label}: the guard ${guard} ends ${run.ended[guard].result}`);
    }
    for (const lane of lanes) {
      if (run.started.includes(lane) !== main)
        problems.push(
          `${label}: the full lane's job ${lane} ${main ? "does not start" : "starts"}`
        );
    }
    for (const other of others) {
      if (!run.started.includes(other)) problems.push(`${label}: ${other} does not start`);
    }
    if (run.conclusion !== result) {
      problems.push(
        `${label}: ${others.join(", ")} ended ${result}, and the run concludes ${run.conclusion}`
      );
    }
  }
  return problems;
}

/** A copy whose guard's step scripts have `from` replaced by `to`. A guard that holds no `from` is
 * one the control would leave as it is, and is refused. */
function withGuardScript(files: Files, from: string, to: string): Files {
  const copy = structuredClone(files);
  let replaced = false;
  for (const name of guardJobs(copy)) {
    const steps = obj(nightlyJobs(copy)[name]).steps;
    for (const step of Array.isArray(steps) ? steps.map(obj) : []) {
      if (typeof step.run === "string" && step.run.includes(from)) {
        step.run = step.run.replaceAll(from, to);
        replaced = true;
      }
    }
  }
  if (!replaced) throw new Error(`no step of ${NIGHTLY}'s guard holds ${from}`);
  return copy;
}

/** A copy in which the nightly's job `name` has `fields` over its own. */
function withNightlyJob(files: Files, name: string, fields: Obj): Files {
  const copy = structuredClone(files);
  const jobs = nightlyJobs(copy);
  if (!Object.hasOwn(jobs, name)) throw new Error(`${NIGHTLY} has no job ${name}`);
  jobs[name] = { ...obj(jobs[name]), ...fields };
  return copy;
}

function withNightlyGroup(files: Files, group: string): Files {
  const copy = structuredClone(files);
  copy.nightly.concurrency = { ...obj(copy.nightly.concurrency), group };
  return copy;
}

/** The guard and the output of it that the lane's if: reads, for the controls that rewrite it. */
function guardAnswer(files: Files): { guard: string; output: string } {
  const [guard] = guardJobs(files);
  const [output] = Object.keys(obj(obj(nightlyJobs(files)[guard]).outputs));
  if (guard === undefined || output === undefined)
    throw new Error(`${NIGHTLY}'s full lane needs no job with an output`);
  return { guard, output };
}

describe("R8: a dispatch off main holds back the nightly's full browser lane alone", () => {
  const MAIN = "refs/heads/main";
  /** The problems of the dispatches of `ref`, one for each set of inputs it can give. */
  const dispatches = (files: Files, ref: string, runId: string) =>
    dispatchVariants(files).flatMap((given, at) =>
      heldProblems(
        files,
        `a dispatch of ${ref}${Object.keys(given).length > 0 ? ` giving ${JSON.stringify(given)}` : ""}`,
        nightlyDispatch(files, ref, `${runId}${at}`, given),
        ref === MAIN
      )
    );

  row(
    "a dispatch of exactly refs/heads/main and the scheduled run at each cron start the full lane beside re-record, the guard ending success",
    (files) => [
      ...dispatches(files, MAIN, "4900000080"),
      ...nightlyCrons(files).flatMap((cron, at) =>
        heldProblems(
          files,
          `the scheduled run at ${cron}`,
          nightlySchedule(files, `4900000081${at}`, cron),
          true
        )
      ),
    ],
    [
      [
        "a copy whose guard reads no ref as main",
        (files) => withGuardScript(files, "= refs/heads/main ]", "= refs/heads/trunk ]"),
      ],
    ]
  );

  const CASE_FOLDED: Control = [
    "a copy whose guard folds the ref's case, as an expression's comparison does",
    (files) =>
      withGuardScript(
        files,
        '"$GITHUB_REF" = refs/heads/main',
        '"${GITHUB_REF,,}" = refs/heads/main'
      ),
  ];
  const LANE_IF_COMPARES_REF: Control = [
    "a copy whose full lane compares github.ref with main in its if:",
    (files) => withNightlyJob(files, laneJobs(files)[0], { if: "github.ref == 'refs/heads/main'" }),
  ];
  const OFF_MAIN: [string, string, Control[]][] = [
    ["refs/heads/Main", "a branch named Main", [CASE_FOLDED, LANE_IF_COMPARES_REF]],
    ["refs/heads/MAIN", "a branch named MAIN", [CASE_FOLDED, LANE_IF_COMPARES_REF]],
    [
      "refs/tags/main",
      "a tag named main",
      [
        [
          "a copy whose guard reads the ref's name, which is main for the tag",
          (files) =>
            withGuardScript(files, '"$GITHUB_REF" = refs/heads/main', '"$GITHUB_REF_NAME" = main'),
        ],
      ],
    ],
    [
      "refs/heads/main/x",
      "the branch main/x",
      [
        [
          "a copy whose guard takes every ref that starts refs/heads/main",
          (files) =>
            withGuardScript(
              files,
              '[ "$GITHUB_REF" = refs/heads/main ]',
              "[[ $GITHUB_REF == refs/heads/main* ]]"
            ),
        ],
      ],
    ],
    [
      BRANCH,
      "this issue's branch",
      [
        [
          "a copy whose guard takes every branch",
          (files) =>
            withGuardScript(
              files,
              '[ "$GITHUB_REF" = refs/heads/main ]',
              "[[ $GITHUB_REF == refs/heads/* ]]"
            ),
        ],
        [
          "a copy whose guard fails a run off main after its warning, so the run fails while re-record passes",
          (files) =>
            withGuardScript(
              files,
              'echo "$note" >> "$GITHUB_STEP_SUMMARY"',
              'echo "$note" >> "$GITHUB_STEP_SUMMARY"\nexit 1'
            ),
        ],
        [
          "a copy whose re-record waits on the guard and runs on main alone",
          (files) => {
            const { guard, output } = guardAnswer(files);
            return withNightlyJob(files, "re-record", {
              needs: guard,
              if: `needs.${guard}.outputs.${output} == 'true'`,
            });
          },
        ],
        [
          "a copy with a second job of the full lane, which needs no guard",
          (files) => {
            const copy = structuredClone(files);
            nightlyJobs(copy)["dispatch-browser-branch"] = {
              permissions: { contents: "read", actions: "read" },
              uses: LANE_WORKFLOW,
              with: { lane: "full", job: "dispatch-browser" },
            };
            return copy;
          },
        ],
        [
          "a copy whose dispatch input full-lane starts the full lane past the guard",
          (files) => {
            const copy = structuredClone(files);
            obj(copy.nightly.on).workflow_dispatch = {
              inputs: { "full-lane": { type: "boolean", default: false } },
            };
            const lane = obj(nightlyJobs(copy)[laneJobs(copy)[0]]);
            lane.if = `(${conditionExpression(lane.if)}) || inputs.full-lane`;
            return copy;
          },
        ],
      ],
    ],
  ];
  OFF_MAIN.forEach(([ref, label, controls], at) => {
    row(
      `a dispatch of ${label} (${ref}) runs re-record and no job of the full lane, the guard ending success and the run concluding as re-record does`,
      (files) => dispatches(files, ref, `490000008${2 + at}`),
      controls
    );
  });

  row(
    "off main the guard's warning names a request of ci.yaml that admission takes: the full lane's source job, with the four values a pull request's head branch needs",
    (files) => {
      const declared = obj(obj(obj(files.ci.on).workflow_dispatch).inputs);
      const lanes = laneJobs(files).map((lane) =>
        String(obj(obj(nightlyJobs(files)[lane]).with).job)
      );
      const problems: string[] = [];
      OFF_MAIN.forEach(([ref], at) => {
        const run = runNightly(files, nightlyDispatch(files, ref, `4900000085${at}`));
        const request = run.warnings.find((warning) => warning.includes("gh workflow run ci.yaml"));
        if (request === undefined) {
          problems.push(
            `a dispatch of ${ref} warns of no request of ci.yaml; its warnings: ${JSON.stringify(run.warnings)}`
          );
          return;
        }
        const named = [...request.matchAll(/(?:^|\s)-f\s+([^\s=]+)=/g)].map((match) => match[1]);
        for (const name of named) {
          if (!Object.hasOwn(declared, name))
            problems.push(
              `the warning names -f ${name}, an input ci.yaml's workflow_dispatch does not declare, so GitHub refuses the command`
            );
        }
        for (const value of PULL_REQUEST_VALUES) {
          if (!named.includes(value))
            problems.push(
              `the warning names no -f ${value}, which ci-request.sh requires of a request at an open pull request's head branch`
            );
        }
        const job = /(?:^|\s)-f\s+job=([A-Za-z0-9_-]+)/.exec(request)?.[1];
        if (job === undefined) {
          problems.push("the warning names no -f job, so ci-request.sh refuses its request");
        } else {
          if (!SOURCE_JOBS.has(job))
            problems.push(
              `the warning requests job=${job}, which no pattern set of .github/ci/configurations.json comes from, so ci-request.sh refuses it`
            );
          if (!lanes.includes(job))
            problems.push(
              `the warning requests job=${job}, not ${lanes.join(", ")}, the source job of the full lane the run held back`
            );
        }
      });
      return problems;
    },
    [
      [
        "a copy whose warning requests the embedder preview's source job, dispatch-browser-pr",
        (files) =>
          withGuardScript(files, "-f job=dispatch-browser,", "-f job=dispatch-browser-pr,"),
      ],
      [
        "a copy whose warning requests dispatch-browser-nightly, which is no source job",
        (files) =>
          withGuardScript(files, "-f job=dispatch-browser,", "-f job=dispatch-browser-nightly,"),
      ],
      [
        "a copy whose warning leaves head-sha out",
        (files) => withGuardScript(files, " -f head-sha=<40-hex head>", ""),
      ],
      [
        "a copy whose warning names -f pr, which ci.yaml does not declare",
        (files) => withGuardScript(files, "-f pull-request=", "-f pr="),
      ],
      [
        "a copy whose guard prints no warning",
        (files) => withGuardScript(files, 'echo "::warning::$note"', "true"),
      ],
    ]
  );

  row(
    "on main a guard that failed, was cancelled or skipped, or answered nothing starts no job of the full lane and holds back no other job",
    (files) => {
      const guards = guardJobs(files);
      if (guards.length === 0)
        return [`the full lane of ${NIGHTLY} needs no job to hold it to main`];
      const answered: Obj = {};
      for (const guard of guards) {
        for (const output of Object.keys(obj(obj(nightlyJobs(files)[guard]).outputs)))
          answered[output] = "true";
      }
      const states: [string, Need][] = [
        ["failed after answering main", { result: "failure", outputs: answered }],
        ["failed with no answer", { result: "failure", outputs: {} }],
        ["cancelled after answering main", { result: "cancelled", outputs: answered }],
        ["skipped", { result: "skipped", outputs: {} }],
        ["succeeded with no answer", { result: "success", outputs: {} }],
      ];
      const runs = [
        { label: `a dispatch of ${MAIN}`, contexts: nightlyDispatch(files, MAIN, "49000000861") },
        ...nightlyCrons(files).map((cron, at) => ({
          label: `the scheduled run at ${cron}`,
          contexts: nightlySchedule(files, `4900000086${2 + at}`, cron),
        })),
      ];
      const problems: string[] = [];
      for (const { label, contexts } of runs) {
        for (const [state, guard] of states) {
          const run = runNightly(files, contexts, "success", guard);
          for (const lane of laneJobs(files)) {
            if (run.started.includes(lane))
              problems.push(`${label}, its guard ${state}: the full lane's job ${lane} starts`);
          }
          for (const other of otherJobs(files)) {
            if (!run.started.includes(other))
              problems.push(`${label}, its guard ${state}: ${other} does not start`);
          }
        }
      }
      return problems;
    },
    [
      [
        "a copy whose full lane starts after any guard that answered main, failed or not",
        (files) => {
          const { guard, output } = guardAnswer(files);
          return withNightlyJob(files, laneJobs(files)[0], {
            if: `always() && needs.${guard}.outputs.${output} == 'true'`,
          });
        },
      ],
      [
        "a copy whose full lane starts unless the guard answered that the ref is not main",
        (files) => {
          const { guard, output } = guardAnswer(files);
          return withNightlyJob(files, laneJobs(files)[0], {
            if: `needs.${guard}.outputs.${output} != 'false'`,
          });
        },
      ],
      [
        "a copy whose re-record needs the guard",
        (files) => withNightlyJob(files, "re-record", { needs: guardAnswer(files).guard }),
      ],
    ]
  );

  const scheduledGroups = (files: Files) =>
    nightlyCrons(files).map((cron, at) => ({
      cron,
      group: workflowGroup(files.nightly, nightlySchedule(files, `4900000087${at}`, cron), NIGHTLY),
    }));
  /** What is wrong with the dispatches of `refs`: each whose group GitHub reads as a scheduled
   * run's, comparing with no regard to case. */
  const apartFromSchedule = (files: Files, refs: string[]) => {
    const scheduled = scheduledGroups(files);
    return refs.flatMap((ref, at) => {
      const group = workflowGroup(
        files.nightly,
        nightlyDispatch(files, ref, `4900000088${at}`),
        NIGHTLY
      );
      return scheduled
        .filter((run) => same(run.group, group))
        .map(
          (run) =>
            `a dispatch of ${ref} evaluates to the group ${group}, which GitHub reads as the scheduled run's at ${run.cron} (${run.group}), so the dispatch can take that run's pending place`
        );
    });
  };
  const ONE_GROUP: Control = [
    "a copy that keeps 4e46160e's one group, dispatch-browser-nightly",
    (files) => withNightlyGroup(files, "dispatch-browser-nightly"),
  ];

  row(
    "a dispatch of this issue's branch evaluates to a group that no scheduled run of main has",
    (files) => apartFromSchedule(files, [BRANCH]),
    [ONE_GROUP]
  );

  row(
    "a dispatch of a branch named Main or MAIN evaluates to a group that no scheduled run of main has, compared with no regard to case",
    (files) => apartFromSchedule(files, ["refs/heads/Main", "refs/heads/MAIN"]),
    [
      ONE_GROUP,
      [
        "a copy whose group is keyed on the ref alone",
        (files) => withNightlyGroup(files, "dispatch-browser-nightly-${{ github.ref }}"),
      ],
    ]
  );

  row(
    "the scheduled runs at both crons evaluate to one group, so a run that overran queues the next, as at 4e46160e",
    (files) => {
      const [first, ...rest] = scheduledGroups(files);
      return rest
        .filter((run) => !same(run.group, first.group))
        .map(
          (run) =>
            `the scheduled run at ${run.cron} evaluates to ${run.group}, and the one at ${first.cron} to ${first.group}`
        );
    },
    [
      [
        "a copy whose group holds the run id",
        (files) => withNightlyGroup(files, "dispatch-browser-nightly-${{ github.run_id }}"),
      ],
    ]
  );
});

// ---------------------------------------------------------------------------------------------
// Decision 49: a shard entry's row lists reach their upload only through a check of their own
// (.github/ci-notes/ci.md#no-upload-holds-a-value-of-the-caches-identity).

const ROOT = join(import.meta.dir, "..", "..");
const SHARD_ENTRY = "x86-64-1";
// The invocation of the configuration that holds the full-lane shard targets, in a job's results.
const FULL_LANE_RESULTS = "bazel-results/x86-64-browser-full-0000";
// The row lists' glob, which the upload read before any check until Decision 49.
const ROW_GLOB =
  "${{ runner.temp }}/bazel-results/*-0000/testlogs/*/test.outputs/rows/shard-*.jsonl";
// The values of the cache's identity that the shard job holds, identity-out.test.sh's dummies,
// each with the characters a real one holds: a secret key's / and +, a session token's base64
// padding (=, which bep.json writes as \u003d) and an ARN's colons. Written as [name, value] pairs,
// as identity-out.test.sh writes them as [name]=value entries, so no line reads as an assignment of
// a credential to its variable.
const IDENTITY: Record<string, string> = Object.fromEntries([
  ["AWS_ACCESS_KEY_ID", "DUMMYIDENTITYOUTKEYID"],
  ["AWS_SECRET_ACCESS_KEY", "dummy/identity-out+secret/access+key"],
  ["AWS_SESSION_TOKEN", "dummy+identity-out/session/token=="],
  ["LEGION_CACHE_BUCKET", "identity-out-dummy-bucket"],
  ["LEGION_CACHE_READER_ROLE", "arn:aws:iam::000000000000:role/identity-out-dummy-reader"],
]);

/** Every file under `path` as the upload takes it, sorted: a symlink followed, a broken one
 * skipped, and a hidden file or directory left out unless `hidden`. */
function filesUnder(path: string, hidden: boolean): string[] {
  const stat = statSync(path, { throwIfNoEntry: false });
  if (stat === undefined) return [];
  if (!stat.isDirectory()) return [normalize(path)];
  return readdirSync(path)
    .sort()
    .filter((entry) => hidden || !entry.startsWith("."))
    .flatMap((entry) => filesUnder(join(path, entry), hidden));
}

/** The deepest directory that holds each of `paths`. */
function commonAncestor(paths: string[]): string {
  const split = paths.map((path) => path.split("/"));
  const common: string[] = [];
  for (let at = 0; split.every((parts) => at < parts.length && parts[at] === split[0][at]); at++) {
    common.push(split[0][at]);
  }
  return common.join("/") || "/";
}

/** The stand-in of actions/upload-artifact v7.0.1 for the step whose with: is `given`: it keeps a
 * copy of each file the step's path: takes in `<uploaded>/<name>/`, under its path from the root
 * the action's src/shared/search.ts gives the artifact: the least common ancestor of several
 * search paths, a lone file's directory, or the one search path. A line's search path is the line,
 * or a glob's directories before its first wildcard. False where the step fails. */
function uploadStandIn(given: Obj, contexts: Obj, uploaded: string): boolean {
  const value = (key: string, fallback: string) =>
    given[key] === undefined ? fallback : field(given[key], contexts, STEP_IF);
  const name = value("name", "artifact");
  const hidden = value("include-hidden-files", "false") === "true";
  const searches: string[] = [];
  const files: string[] = [];
  const lines = value("path", "").split("\n");
  for (const pattern of lines.map((line) => line.trim()).filter((line) => line !== "")) {
    const parts = pattern.split("/");
    const wild = parts.findIndex((part) => /[*?[]/.test(part));
    if (pattern.startsWith("!") || (wild >= 0 && hidden))
      throw new Error(`the stand-in upload takes no ${pattern}`);
    if (wild < 0) {
      searches.push(normalize(pattern));
      files.push(...filesUnder(pattern, hidden));
      continue;
    }
    const search = normalize(parts.slice(0, wild).join("/") || "/");
    searches.push(search);
    if (!existsSync(search)) continue;
    const glob = new Bun.Glob(parts.slice(wild).join("/"));
    const options = { cwd: search, absolute: true, onlyFiles: false, followSymlinks: true };
    for (const match of [...glob.scanSync(options)].sort()) {
      files.push(...filesUnder(match, hidden));
    }
  }
  const roots = [...new Set(searches)].filter(
    (path, _, all) => !all.some((other) => other !== path && path.startsWith(`${other}/`))
  );
  const kept = [...new Set(files)];
  if (kept.length === 0) return value("if-no-files-found", "warn") !== "error";
  const root =
    roots.length > 1
      ? commonAncestor(roots)
      : kept.length === 1 && kept[0] === roots[0]
        ? dirname(kept[0])
        : roots[0];
  const artifact = join(uploaded, name);
  if (existsSync(artifact)) throw new Error(`the job uploads ${name} twice`);
  for (const file of kept) {
    const copy = join(artifact, relative(root, file));
    mkdirSync(dirname(copy), { recursive: true });
    copyFileSync(file, copy);
  }
  return true;
}

interface ShardRun {
  conclusion: "success" | "failure";
  /** What the steps that ran printed, stdout and stderr. */
  printed: string;
  /** The names of the artifacts the job's uploads kept, sorted. */
  artifacts: string[];
}

/** The shard job of `files`, entry SHARD_ENTRY of a merge group's run, over the runner temp
 * directory `temp`, its uploads kept in `uploaded`: each step's if: over the steps before it, as
 * runGuard reads one. A step whose run: is identity-out.sh, or reads the row lists (it names
 * test.outputs/rows/), runs through its shell in the checkout's root with its env: evaluated, as
 * runGuard runs one; an actions/upload-artifact step is uploadStandIn; and every other step needs
 * Bazel, GitHub or the cache, and stands in as a success with no output, but setup-bazel's, whose
 * outputs are the reader session's three credentials. */
function runShard(files: Files, temp: string, uploaded: string): ShardRun {
  const job = obj(obj(files.ci.jobs).shard);
  const run = mergeGroupRun("49000000901", "1");
  const github = { ...obj(run.github), job: "shard" };
  const steps: Record<string, Obj> = {};
  let failed = false;
  let printed = "";
  const stepContexts = () => ({
    ...run,
    github,
    needs: { changes: { result: "success", outputs: {} } },
    strategy: {},
    matrix: { entry: { entry: SHARD_ENTRY, architecture: "x86-64" } },
    job: {},
    runner: { temp },
    env: {},
    secrets: {
      LEGION_CACHE_BUCKET: IDENTITY.LEGION_CACHE_BUCKET,
      LEGION_CACHE_READER_ROLE: IDENTITY.LEGION_CACHE_READER_ROLE,
    },
    steps,
  });
  for (const [at, step] of (Array.isArray(job.steps) ? job.steps.map(obj) : []).entries()) {
    const effective = effectiveCondition(step.if);
    if (!truthy(evaluate(effective, stepContexts(), STEP_IF, statusFunctions(!failed)))) {
      if (typeof step.id === "string")
        steps[step.id] = { outputs: {}, outcome: "skipped", conclusion: "skipped" };
      continue;
    }
    const uses = String(step.uses ?? "");
    const script = typeof step.run === "string" ? step.run : "";
    const runsHere =
      script.trim() === ".github/scripts/identity-out.sh" || script.includes("test.outputs/rows/");
    let outcome = "success";
    let outputs: Obj = {};
    if (uses.startsWith("actions/upload-artifact@")) {
      if (!uploadStandIn(obj(step.with), stepContexts(), uploaded)) outcome = "failure";
    } else if (runsHere) {
      const env = { ...runnerVariables(github, "shard"), RUNNER_TEMP: temp };
      const ran = runStep(files.ci, "shard", job, step, at, stepContexts(), env, ROOT);
      printed += ran.stdout + ran.stderr;
      outcome = ran.outcome;
      outputs = stepOutputs(ran.output);
    } else if (uses.startsWith("./.github/actions/setup-bazel")) {
      outputs = {
        "aws-access-key-id": IDENTITY.AWS_ACCESS_KEY_ID,
        "aws-secret-access-key": IDENTITY.AWS_SECRET_ACCESS_KEY,
        "aws-session-token": IDENTITY.AWS_SESSION_TOKEN,
      };
    }
    const continues = String(step["continue-on-error"]) === "true";
    if (outcome === "failure" && !continues) failed = true;
    if (typeof step.id === "string")
      steps[step.id] = { outputs, outcome, conclusion: continues ? "success" : outcome };
  }
  const artifacts = existsSync(uploaded) ? readdirSync(uploaded).sort() : [];
  return { conclusion: failed ? "failure" : "success", printed, artifacts };
}

/** Row list `kind` of full-lane shard target n in a shard job's runner temp directory. */
function rowList(temp: string, n: number, kind: "selection" | "ran"): string {
  return join(
    temp,
    FULL_LANE_RESULTS,
    `testlogs/d00000${n}/test.outputs/rows/shard-${n}.${kind}.jsonl`
  );
}

/** A row list's lines in the reporter's row-id format, one for each id. */
function rowLines(...ids: string[]): string {
  return ids.map((id) => `["chromium","first.spec.ts","row ${id}"]\n`).join("");
}

/** What `judge` finds wrong with the shard job of `files`, run in a directory of its own that it
 * removes after: over a runner temp directory as the job's run leaves it, whose results hold
 * Bazel's own cold invocation and the two row lists of each target n of `targets`, and whose
 * cache holds a blob with a name as a compiled binary holds it; `plant` changes it first. */
function shardCase(
  files: Files,
  targets: number[],
  plant: (temp: string) => void,
  judge: (run: ShardRun, temp: string, uploaded: string) => string[]
): string[] {
  const dir = mkdtempSync(join(tmpdir(), "shard-rows-"));
  try {
    const temp = join(dir, "temp");
    const uploaded = join(dir, "uploaded");
    mkdirSync(join(temp, "bazel-cache", "cas", "ab"), { recursive: true });
    mkdirSync(uploaded);
    cpSync(join(ROOT, "tools/bazelci/testdata/bazel/cold"), join(temp, "bazel-results/cold-0000"), {
      recursive: true,
      dereference: true,
    });
    writeFileSync(
      join(temp, "bazel-cache/cas/ab/blob"),
      Buffer.from("\x7fELF\x02\x01\x00\x00AWS_SESSION_TOKEN\x00\xff", "latin1")
    );
    for (const n of targets) {
      mkdirSync(dirname(rowList(temp, n, "ran")), { recursive: true });
      writeFileSync(rowList(temp, n, "selection"), rowLines(`${n}.1`, `${n}.2`));
      writeFileSync(rowList(temp, n, "ran"), rowLines(`${n}.2`));
    }
    plant(temp);
    return judge(runShard(files, temp, uploaded), temp, uploaded);
  } finally {
    rmSync(dir, { recursive: true, force: true });
  }
}

/** A copy whose shard job's steps are what `edit` makes of them. */
function withShardSteps(files: Files, edit: (steps: Obj[]) => Obj[]): Files {
  const copy = structuredClone(files);
  const job = obj(obj(copy.ci.jobs).shard);
  job.steps = edit(Array.isArray(job.steps) ? job.steps.map(obj) : []);
  return copy;
}

/** The step of `steps` that `matches`, or a problem where none does. */
function shardStep(steps: Obj[], what: string, matches: (step: Obj) => boolean): Obj {
  const step = steps.find(matches);
  if (step === undefined) throw new Error(`ci.yaml's shard job has no ${what}`);
  return step;
}
const rowCheck = (steps: Obj[]) =>
  shardStep(steps, "step identity-rows", (step) => step.id === "identity-rows");
const rowUpload = (steps: Obj[]) =>
  shardStep(
    steps,
    "upload of browser-rows-<entry>-<attempt>",
    (step) =>
      String(step.uses ?? "").startsWith("actions/upload-artifact@") &&
      String(obj(step.with).name ?? "").startsWith("browser-rows-")
  );

describe("Decision 49: the shard row lists reach their upload through their own check", () => {
  const ROWS = `browser-rows-${SHARD_ENTRY}-1`;
  const RESULTS = `bazel-results-shard-${SHARD_ENTRY}-1`;
  const CACHE = `bazel-cache-shard-${SHARD_ENTRY}-1`;

  const uploads = (run: ShardRun, want: string[]) => {
    const [got, wanted] = [run.artifacts, want].map((names) => names.join(", ") || "nothing");
    return got === wanted ? [] : [`the job uploads ${got}, where it should upload ${wanted}`];
  };
  /** A problem for each value of IDENTITY that the job's steps printed, as it is or as bep.json
   * writes it. */
  const prints = (run: ShardRun) => {
    const problems: string[] = [];
    for (const [name, value] of Object.entries(IDENTITY)) {
      if (run.printed.includes(value) || run.printed.includes(value.replaceAll("=", "\\u003d"))) {
        problems.push(`the job's steps print the value of ${name}`);
      }
    }
    return problems;
  };

  const plantToken = (temp: string) =>
    appendFileSync(rowList(temp, 1, "ran"), rowLines(IDENTITY.AWS_SESSION_TOKEN));
  const uploadsNothing = (run: ShardRun, temp: string, uploaded: string) => {
    const named = `${rowList(temp, 1, "ran")}: 1 lines hold the value of AWS_SESSION_TOKEN`;
    const problems = [...uploads(run, []), ...prints(run)];
    if (run.conclusion !== "failure") problems.push(`the job ends ${run.conclusion}`);
    if (!run.printed.includes(named)) problems.push("no check names the planted row list");
    for (const file of filesUnder(uploaded, true)) {
      if (readFileSync(file, "latin1").includes(IDENTITY.AWS_SESSION_TOKEN)) {
        problems.push(`the uploaded ${relative(uploaded, file)} holds the planted value`);
      }
    }
    return problems;
  };
  const keepsEachListOnce = (run: ShardRun, temp: string, uploaded: string) => {
    const kept = filesUnder(join(uploaded, ROWS), true);
    const problems = [...uploads(run, [CACHE, RESULTS, ROWS]), ...prints(run)];
    if (run.conclusion !== "success") problems.push(`the job ends ${run.conclusion}`);
    for (const n of [3, 4]) {
      for (const kind of ["selection", "ran"] as const) {
        const found = kept.filter((file) => file.endsWith(`/shard-${n}.${kind}.jsonl`));
        if (found.length !== 1) {
          problems.push(`${ROWS} holds ${found.length} files named shard-${n}.${kind}.jsonl`);
        } else if (!readFileSync(found[0]).equals(readFileSync(rowList(temp, n, kind)))) {
          problems.push(`${ROWS}'s shard-${n}.${kind}.jsonl is not the results' bytes`);
        }
      }
    }
    if (kept.length !== 4) {
      problems.push(`${ROWS} holds ${kept.length} files, not the four row lists alone`);
    }
    return problems;
  };
  const uploadsNoLists = (run: ShardRun) => {
    const problems = uploads(run, [CACHE, RESULTS]);
    if (run.conclusion !== "success") problems.push(`the job ends ${run.conclusion}`);
    return problems;
  };

  /** 50f0d116's order: the row lists' upload under always(), reading the raw glob, before any
   * check. */
  const oldOrder = (steps: Obj[]) => {
    const upload = rowUpload(steps);
    upload.if = "always()";
    upload.with = { ...obj(upload.with), path: ROW_GLOB };
    return steps.filter((step) => step.id !== "row-lists" && step.id !== "identity-rows");
  };
  const cacheOnlyCheck = (steps: Obj[]) => {
    const check = rowCheck(steps);
    check.env = { ...obj(check.env), UPLOADS: "rows ${{ runner.temp }}/bazel-cache" };
    const upload = rowUpload(steps);
    upload.with = { ...obj(upload.with), path: ROW_GLOB };
    return steps;
  };
  const wholeTreeCheck = (steps: Obj[]) => {
    const check = rowCheck(steps);
    check.env = { ...obj(check.env), UPLOADS: "rows ${{ runner.temp }}/bazel-results" };
    return steps;
  };
  const unconditionalCheck = (steps: Obj[]) => {
    rowCheck(steps).if = "always()";
    return steps;
  };

  row(
    "a value planted in a row list fails the check before the lists' upload, and the job uploads nothing",
    (files) => shardCase(files, [1], plantToken, uploadsNothing),
    [
      [
        "a copy in 50f0d116's order: the row lists' upload under always(), reading the raw glob, before any check",
        (files) => withShardSteps(files, oldOrder),
      ],
      [
        "a copy whose row check scans the cache alone, and whose upload reads the raw glob after it",
        (files) => withShardSteps(files, cacheOnlyCheck),
      ],
    ]
  );

  row(
    "clean row lists of two targets reach browser-rows-<entry>-<attempt>, each once with its bytes, and no other file does",
    (files) => shardCase(files, [3, 4], () => {}, keepsEachListOnce),
    [
      [
        "a copy whose row check, and so the upload, takes the whole result tree",
        (files) => withShardSteps(files, wholeTreeCheck),
      ],
    ]
  );

  row(
    "an entry with no row list checks none and uploads none, and the job succeeds",
    (files) => shardCase(files, [], () => {}, uploadsNoLists),
    [
      [
        "a copy whose row check runs under always(), with no row list to name",
        (files) => withShardSteps(files, unconditionalCheck),
      ],
    ]
  );
});
