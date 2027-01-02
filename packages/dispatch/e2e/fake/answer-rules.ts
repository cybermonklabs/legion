import { type Ask, isJsonObject, segmentsOf, taken } from "./endpoint";

export const ANSWER_RULES_PATH = "/__fake/answer";
export const MAX_DELAY_MS = 120_000;

export interface Refusal {
  readonly status: number;
  readonly code: string;
  readonly error: string;
}

export interface AnswerRule {
  readonly method: RuleMethod;
  readonly path: string;
  readonly delay_ms: number;
  readonly refuse: Refusal | null;
}

const METHODS = ["DELETE", "GET", "HEAD", "PATCH", "POST", "PUT"] as const;
type RuleMethod = (typeof METHODS)[number];
const RULE_FIELDS: readonly (keyof AnswerRule)[] = ["delay_ms", "method", "path", "refuse"];
const REFUSAL_FIELDS: readonly (keyof Refusal)[] = ["code", "error", "status"];

function isRuleMethod(value: unknown): value is RuleMethod {
  return METHODS.some((method) => method === value);
}

function unknownFields(given: object, known: readonly string[]): string[] {
  return Object.keys(given)
    .filter((name) => !known.includes(name))
    .sort();
}

function wholeNumberFrom(value: unknown, least: number, most: number): value is number {
  return typeof value === "number" && Number.isInteger(value) && value >= least && value <= most;
}

function refusalOf(given: unknown): Refusal | string {
  if (!isJsonObject(given)) return "refuse must be an object with status, code and error";
  const extra = unknownFields(given, REFUSAL_FIELDS);
  if (extra.length > 0) return `unknown refuse field: ${extra.join(", ")}`;
  const { code, error, status } = given;
  if (!wholeNumberFrom(status, 400, 599)) {
    return "refuse.status must be a whole number from 400 to 599";
  }
  if (typeof code !== "string" || code === "") return "refuse.code must be a nonempty string";
  if (typeof error !== "string") return "refuse.error must be a string";
  return { code, error, status };
}

export function ruleOf(input: unknown): AnswerRule | string {
  if (!isJsonObject(input)) return "expected a JSON object";
  const extra = unknownFields(input, RULE_FIELDS);
  if (extra.length > 0) return `unknown field: ${extra.join(", ")}`;
  const { method, path, refuse: given } = input;
  if (!isRuleMethod(method)) {
    return `method must be one of ${METHODS.join(", ")}`;
  }
  if (typeof path !== "string" || !path.startsWith("/")) return "path must start with /";
  if (
    /[?#\\\p{Cc}]/u.test(path) ||
    segmentsOf(path).some((part) => part === "." || part === "..")
  ) {
    return "path must be a pathname without a query, fragment, backslash, control or dot segment";
  }
  const delay = input.delay_ms === undefined ? 0 : input.delay_ms;
  if (!wholeNumberFrom(delay, 0, MAX_DELAY_MS)) {
    return `delay_ms must be a whole number from 0 to ${MAX_DELAY_MS}`;
  }
  const refuse = given === undefined || given === null ? null : refusalOf(given);
  if (typeof refuse === "string") return refuse;
  if (delay === 0 && refuse === null) return "a rule needs delay_ms, refuse or both";
  return { delay_ms: delay, method, path, refuse };
}

export class AnswerRules {
  #rules: AnswerRule[] = [];

  get list(): readonly AnswerRule[] {
    return this.#rules;
  }

  add(rule: AnswerRule): void {
    this.#rules = [
      ...this.#rules.filter((held) => held.method !== rule.method || held.path !== rule.path),
      rule,
    ];
  }

  clear(): void {
    this.#rules = [];
  }

  for(ask: Pick<Ask, "method" | "path">): AnswerRule | undefined {
    return [...this.#rules].reverse().find((rule) => taken(rule, ask));
  }
}
