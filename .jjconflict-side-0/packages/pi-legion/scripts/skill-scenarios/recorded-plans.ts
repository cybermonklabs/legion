/**
 * The readers of a recorded plans answer, whose shapes are scored-runs-contracts.ts's
 * (`PlansAnswerSource`, `RecordedPlans`, `RecordedPlan`): the answer and its source from their files
 * (`readRecordedPlans`), the answer held to its source (`readPlansAnswer`), and a text of it with
 * each recorded key replaced by the run's (`mapRecordedKeys`, `wholeKeys`). The proxy, the seed,
 * the world builder and the scorer read a recording only through these.
 */
import { createHash } from "node:crypto";
import { readFileSync } from "node:fs";
import path from "node:path";
import { PlansAnswerSource, type RecordedPlan, RecordedPlans } from "./scored-runs-contracts";

/** A recorded plans answer held to its source (readPlansAnswer): the answer, and each of its
 * issues with its run key, in the order of those keys' numbers. */
export interface HeldPlansAnswer {
  answer: RecordedPlans;
  plans: RecordedPlan[];
}

/** The source of a recorded plans answer: `plans-answer.source`, beside the answer. */
export const PLANS_SOURCE = "plans-answer.source";

/** A recorded plans answer as readRecordedPlans reads it: its raw bytes, its source, and the
 * answer held to that source. */
export interface RecordedPlansFiles {
  raw: Buffer;
  source: PlansAnswerSource;
  held: HeldPlansAnswer;
}

/**
 * The recorded plans answer in `answerFile`, held to its source beside it (PLANS_SOURCE) by
 * readPlansAnswer for `project`: its raw bytes, its source and the held answer. A file it cannot
 * read, a source that does not parse and an answer its source does not hold all throw one error
 * that names both files. The proxy, the seed, the world builder and the scorer read a recording
 * only through this.
 */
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

/**
 * The recorded plans answer `raw`, held to its source: its sha256 is the source's, it is a plans
 * answer, and the source's key map takes its project to `project`, each of its issues to a key of
 * `project`, no two of them to one key, and nothing the answer does not hold. Anything else
 * throws, naming each fault. readRecordedPlans reads a recording from its files through this.
 */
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

/** Every whole key of `keys` in a text, the longest tried first: a key no letter, digit, `-` or `_`
 * stands beside, so a key that begins another (`P-1` and `P-12`) is only itself. Global. */
export function wholeKeys(keys: Iterable<string>): RegExp {
  const alternatives = [...keys]
    .sort((a, b) => b.length - a.length)
    .map((key) => key.replace(/[.*+?^${}()|[\]\\]/g, "\\$&"));
  return alternatives.length === 0
    ? /(?!)/g
    : new RegExp(`(?<![A-Za-z0-9_-])(?:${alternatives.join("|")})(?![A-Za-z0-9_-])`, "g");
}

/** `text` with each whole key of `keyMap` (wholeKeys) replaced by its value, in one pass, so no
 * value is read again as a key: the text of the recorded plans answer as the proxy serves it, and
 * so as the run's agents read it. */
export function mapRecordedKeys(text: string, keyMap: Readonly<Record<string, string>>): string {
  return text.replace(wholeKeys(Object.keys(keyMap)), (key) => keyMap[key] ?? key);
}
