import type { CheckV2 } from "@legion/contracts/dispatch-api-v2";
import {
  formatBlockReference,
  parseCanonicalBlockReference,
} from "@legion/contracts/dispatch-block-ref";
import { z } from "zod";
import { defaultExec, type ExecFn } from "../dispatch-cwd";
import type { DispatchClient } from "../dispatch-http";
import type { CommandContext } from "./context";

const CASE_PARAGRAPH = "Joint delivery case ";

const GO_PACKAGE = /^[a-zA-Z0-9][a-zA-Z0-9._~/-]*$/;

const DELIVERY = /^[^\s/#]+\/[^\s/#]+#[1-9][0-9]*$/;

const GO_TEST_EVENT = z.object({
  Action: z.string(),
  Package: z.string(),
  Test: z.string().optional(),
});

interface JointCase {
  readonly delivery: string;
  readonly name: string;
  readonly pkg: string;
  readonly test: string;
}

export interface JointPass {
  readonly check: string;
  readonly observed: string;
}

export async function jointPass(
  { client, input }: CommandContext,
  issue: string,
  check: string,
  commit: string
): Promise<JointPass | undefined> {
  const approved = await checkInScope(client, issue, check);
  if (approved === undefined) return undefined;
  const cases = jointCases(approved);
  if (cases.length === 0) return undefined;
  const pinned = pinnedReference(approved);
  const named = `check ${approved.block_id} of ${approved.issue_key}`;
  const asked = parseCanonicalBlockReference(check)?.pin;
  if (asked !== undefined && asked !== String(approved.version)) {
    throw new Error(
      `Nothing was recorded: ${check} names version ${asked} of ${named}, and its approved words, which name joint delivery cases, are of version ${approved.version}. ` +
        `This command runs the cases of the approved words: name the check as ${pinned} or with no version.`
    );
  }
  const exec = input.exec ?? defaultExec;
  const options = { cwd: input.cwd, signal: input.signal ?? new AbortController().signal };
  await requireCheckout(exec, options, named, commit);
  const run = await goTest(exec, options, cases);
  await requireCheckout(exec, options, named, commit);
  const missing = cases.flatMap((entry) => {
    const status = caseStatus(run, entry);
    return status === "pass" ? [] : [`- ${entry.delivery} ${entry.name}: ${status}`];
  });
  if (missing.length > 0) {
    throw new Error(
      `Nothing was recorded: ${named} names a joint delivery case for each delivery that its pass covers, ` +
        `and the run at ${commit} did not pass each of them. ` +
        `A pass of this check covers every delivery that the build holds, so it needs each case to pass in one run at one build.\n` +
        `Missing work:\n${missing.join("\n")}${run.unstarted}\n` +
        "Run the whole check at a build that holds each delivery and record the pass again, or record a fail."
    );
  }
  return {
    check: pinned,
    observed:
      `The dispatch command ran the joint delivery cases of ${pinned} at ${commit}, and each passed in one run:\n` +
      cases.map(({ delivery, name }) => `- ${delivery} ${name}`).join("\n"),
  };
}

async function checkInScope(
  client: DispatchClient,
  issue: string,
  check: string
): Promise<CheckV2 | undefined> {
  const reference = parseCanonicalBlockReference(check);
  if (reference !== undefined) {
    if (reference.issue === undefined) return undefined;
    const checks = await client.issueCheckWords(reference.issue);
    return checks.find(
      ({ block_id, ref }) =>
        block_id === reference.block &&
        parseCanonicalBlockReference(ref)?.document === reference.document
    );
  }
  const found: CheckV2[] = [];
  const walked = new Set<string>();
  let key: string | null | undefined = issue;
  while (key !== null && key !== undefined && !walked.has(key)) {
    walked.add(key);
    found.push(...(await client.issueCheckWords(key)).filter(({ block_id }) => block_id === check));
    key = (await client.getIssue(key, [])).parent;
  }
  if (found.length > 1 && found.some((candidate) => jointCases(candidate).length > 0)) {
    throw new Error(
      `Nothing was recorded: check ${check} is a check of ${found.map(({ issue_key }) => issue_key).join(" and ")}, and one of them names joint delivery cases. ` +
        `Name one with its reference: ${found.map(({ ref }) => ref).join(" or ")}.`
    );
  }
  return found.length === 1 ? found[0] : undefined;
}

function jointCases(check: CheckV2): JointCase[] {
  const named = new Set<string>();
  return check.text
    .split("\n")
    .map((line) => line.trim())
    .filter((line) => line.startsWith(CASE_PARAGRAPH))
    .map((line) => {
      const entry = line.slice(CASE_PARAGRAPH.length).trim();
      const [delivery, name, extra] = entry.split(/\s+/);
      const separator = name?.indexOf(":") ?? -1;
      const pkg = name?.slice(0, separator) ?? "";
      const test = name?.slice(separator + 1).split("/")[0] ?? "";
      if (
        delivery === undefined ||
        !DELIVERY.test(delivery) ||
        name === undefined ||
        extra !== undefined ||
        separator <= 0 ||
        !GO_PACKAGE.test(pkg) ||
        pkg.includes("...") ||
        !/^Test[^/]*$/.test(test)
      ) {
        throw new Error(
          `Nothing was recorded: check ${check.block_id} of ${check.issue_key} has a joint delivery case that this command cannot run: "${line}". ` +
            "Each such paragraph reads `Joint delivery case <owner>/<repo>#<pull request> <Go package>:<Test>[/<subtest>]`."
        );
      }
      if (named.has(name)) {
        throw new Error(
          `Nothing was recorded: check ${check.block_id} of ${check.issue_key} names joint delivery case ${name} twice.`
        );
      }
      named.add(name);
      return { delivery, name, pkg, test };
    });
}

function pinnedReference(check: CheckV2): string {
  const reference = parseCanonicalBlockReference(check.ref);
  if (reference === undefined || !Number.isSafeInteger(check.version) || check.version < 1) {
    throw new Error(
      `Nothing was recorded: Dispatch named no version of check ${check.block_id} of ${check.issue_key}, so this command cannot tie its joint delivery cases to the approved words.`
    );
  }
  return formatBlockReference({ ...reference, pin: String(check.version) });
}

type ExecOptions = Parameters<ExecFn>[2];

async function requireCheckout(exec: ExecFn, options: ExecOptions, named: string, commit: string) {
  let head: string;
  let changes: string;
  try {
    head = (await exec("git", ["rev-parse", "--verify", "HEAD"], options)).stdout.trim();
    changes = (
      await exec("git", ["status", "--porcelain=v1", "--untracked-files=all"], options)
    ).stdout.trim();
  } catch (error) {
    throw new Error(
      `Nothing was recorded: ${named} names joint delivery cases, and this command runs them in a clean checkout of ${commit}, but ${options.cwd} is no Git checkout that it can read.`,
      { cause: error }
    );
  }
  if (head.toLowerCase() !== commit.toLowerCase() || changes !== "") {
    throw new Error(
      `Nothing was recorded: ${named} names joint delivery cases, and this command runs them in a clean checkout of ${commit}. ` +
        `${options.cwd} is at ${head}${changes === "" ? "" : " and has changes"}.`
    );
  }
}

interface GoRun {
  readonly cases: ReadonlyMap<string, string>;
  readonly packages: ReadonlyMap<string, string>;
  readonly unstarted: string;
}

async function goTest(
  exec: ExecFn,
  options: ExecOptions,
  cases: readonly JointCase[]
): Promise<GoRun> {
  const packages = [...new Set(cases.map(({ pkg }) => pkg))];
  const tests = [...new Set(cases.map(({ test }) => test.replace(/[.*+?^${}()|[\]\\]/g, "\\$&")))];
  let stdout: string;
  let unstarted = "";
  try {
    ({ stdout } = await exec(
      "go",
      ["test", "-json", "-count=1", "-run", `^(${tests.join("|")})$`, ...packages],
      options
    ));
  } catch (error) {
    stdout =
      typeof error === "object" &&
      error !== null &&
      "stdout" in error &&
      typeof error.stdout === "string"
        ? error.stdout
        : "";
    if (stdout === "") {
      unstarted = `\ngo test printed no event: ${error instanceof Error ? error.message : String(error)}`;
    }
  }
  const caseStates = new Map<string, string>();
  const packageStates = new Map<string, string>();
  for (const line of stdout.split("\n")) {
    let parsed: unknown;
    try {
      parsed = JSON.parse(line);
    } catch {
      continue;
    }
    const event = GO_TEST_EVENT.safeParse(parsed);
    if (!event.success) continue;
    const { Action, Package, Test } = event.data;
    if (packageStates.has(Package)) {
      packageStates.set(Package, "its package reported events after it finished");
      continue;
    }
    if (Test === undefined) {
      if (Action === "pass" || Action === "fail" || Action === "skip") {
        packageStates.set(Package, Action);
      }
      continue;
    }
    const key = `${Package}:${Test}`;
    const state = caseStates.get(key);
    if (Action === "run") {
      caseStates.set(key, state === undefined ? "run" : "ran more than once");
    } else if (Action === "pass" || Action === "fail" || Action === "skip") {
      caseStates.set(key, state === "run" ? Action : "ran more than once");
    }
  }
  return { cases: caseStates, packages: packageStates, unstarted };
}

function caseStatus(run: GoRun, { name, pkg }: JointCase): string {
  const state = run.cases.get(name);
  const finished = run.packages.get(pkg);
  switch (state) {
    case undefined:
    case "run":
      return "did not run";
    case "fail":
      return "failed";
    case "skip":
      return "skipped";
    case "pass":
      if (finished === "pass") return "pass";
      return finished === undefined || finished === "fail" || finished === "skip"
        ? "passed, but its package did not pass"
        : finished;
    default:
      return state;
  }
}
