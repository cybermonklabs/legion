import { createHash } from "node:crypto";
import { readFileSync } from "node:fs";
import path from "node:path";
import { z } from "zod";
import { parseInstant } from "./production-dispatch";
import { PlansAnswerSource, type RecordedPlan, RecordedPlans } from "./scored-runs-contracts";

export interface HeldPlansAnswer {
  answer: RecordedPlans;
  plans: RecordedPlan[];
}

export const PLANS_SOURCE = "plans-answer.source";

export const plansRoute = (project: string) => `/api/v2/projects/${project}/plans`;
export const oldPlansRoute = (project: string) => `/api/v1/projects/${project}/plans`;

export function readsPlans(path: string, project: string): boolean {
  const { pathname, searchParams } = new URL(path, "http://localhost");
  if (pathname === oldPlansRoute(project)) return true;
  const counts =
    searchParams.get("limit") === "1" && searchParams.get("planned_or_rated") !== "true";
  return pathname === plansRoute(project) && !counts;
}

export interface RecordedPlansFiles {
  raw: Buffer;
  source: PlansAnswerSource;
  held: HeldPlansAnswer;
}

export function readRecordedPlans(answerFile: string, project: string): RecordedPlansFiles {
  const sourceFile = path.join(path.dirname(answerFile), PLANS_SOURCE);
  try {
    const raw = readFileSync(answerFile);
    const source = PlansAnswerSource.parse(JSON.parse(readFileSync(sourceFile, "utf8")));
    return { raw, source, held: readPlansAnswer(raw, source, project) };
  } catch (error) {
    throw new Error(
      `${answerFile}, with its source ${sourceFile}: ${error instanceof Error ? error.message : String(error)}`
    );
  }
}

export function readPlansAnswer(
  raw: Uint8Array,
  source: PlansAnswerSource,
  project: string
): HeldPlansAnswer {
  const sum = createHash("sha256").update(raw).digest("hex");
  if (sum !== source.sha256)
    throw new Error(
      `its sha256 is ${sum}, and its source records ${source.sha256}: it is not the answer the capture recorded`
    );
  let parsed: unknown;
  try {
    parsed = JSON.parse(Buffer.from(raw).toString("utf8"));
  } catch (error) {
    throw new Error(`it is no JSON: ${error}`);
  }
  const read = RecordedPlans.safeParse(parsed);
  if (!read.success) throw new Error(`it is no plans answer: ${read.error.message}`);
  const answer = read.data;
  const { keyMap } = source;
  const problems: string[] = [];
  if (keyMap[answer.project] !== project)
    problems.push(
      `it maps the recorded project ${answer.project} to ${keyMap[answer.project] ?? "nothing"}, not ${project}`
    );
  const runKey = new RegExp(`^${project}-[1-9]\\d*$`);
  const plans = answer.issues.flatMap((issue) => {
    const key = keyMap[issue.issue];
    if (key !== undefined && runKey.test(key))
      return [{ recorded: issue.issue, key, title: issue.title }];
    problems.push(
      `it maps the recorded issue ${issue.issue} to ${key ?? "nothing"}, which is no key of ${project}`
    );
    return [];
  });
  const held = new Set([answer.project, ...answer.issues.map((issue) => issue.issue)]);
  for (const from of Object.keys(keyMap))
    if (!held.has(from)) problems.push(`it maps ${from}, which the answer does not hold`);
  const keys = plans.map((plan) => plan.key);
  for (const key of new Set(keys.filter((key, at) => keys.indexOf(key) !== at)))
    problems.push(`it maps two recorded issues to ${key}`);
  if (problems.length > 0)
    throw new Error(`the key map of its source does not fit it: ${problems.join("; ")}`);
  const number = (key: string) => Number(key.slice(key.lastIndexOf("-") + 1));
  return { answer, plans: plans.sort((a, b) => number(a.key) - number(b.key)) };
}

const integer = z
  .string()
  .regex(/^[+-]?\d+$/)
  .transform(Number);
const time = z.string().transform(parseInstant).pipe(z.bigint());
const once = <T extends z.ZodType>(value: T) => z.tuple([value]).optional();

const PlansQuery = z
  .strictObject({
    limit: once(integer.pipe(z.number().min(1).max(200))),
    offset: once(integer.pipe(z.number().min(0))),
    planned_or_rated: once(z.enum(["true", "false"])),
    from: once(time),
    to: once(time),
  })
  .refine(({ from, to }) => from === undefined || to === undefined || from[0] < to[0]);

export function recordedPlansPage(answer: RecordedPlans, query: URLSearchParams) {
  const asked = PlansQuery.safeParse(
    Object.fromEntries([...query.keys()].map((name) => [name, query.getAll(name)]))
  );
  if (!asked.success) return undefined;
  const total = answer.total ?? answer.issues.length;
  const [limit] = asked.data.limit ?? [answer.issues.length];
  const [offset] = asked.data.offset ?? [0];
  return {
    items: answer.issues.slice(offset, offset + limit),
    total: asked.data.planned_or_rated?.[0] === "true" ? total : (answer.finished_total ?? total),
    limit,
    offset,
  };
}

export function wholeKeys(keys: Iterable<string>): RegExp {
  const alternatives = [...keys]
    .sort((a, b) => b.length - a.length)
    .map((key) => key.replace(/[.*+?^${}()|[\]\\]/g, "\\$&"));
  return alternatives.length === 0
    ? /(?!)/g
    : new RegExp(`(?<![A-Za-z0-9_-])(?:${alternatives.join("|")})(?![A-Za-z0-9_-])`, "g");
}

export function mapRecordedKeys(text: string, keyMap: Readonly<Record<string, string>>): string {
  return text.replace(wholeKeys(Object.keys(keyMap)), (key) => keyMap[key] ?? key);
}
