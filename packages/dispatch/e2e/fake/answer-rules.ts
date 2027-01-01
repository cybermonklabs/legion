/**
 * Answer rules for the fake of `bun run ui`: they make matching requests wait, refuse them, or
 * both, so a page's waiting and refused states can be tried without a slow or refusing server.
 * `POST /__fake/answer` adds a rule, or replaces the rule for the same method and path;
 * `GET /__fake/answer` lists the rules; `DELETE /__fake/answer` removes them all.
 *
 *   {"method": "POST", "path": "/api/v1/issues/{key}/comments", "delay_ms": 3000}
 *   {"method": "POST", "path": "/api/v1/issues/{key}/comments",
 *    "refuse": {"status": 409, "code": "CONFLICT", "error": "the ask was withdrawn"}}
 *
 * A `{name}` segment of the path takes any one segment, as in an endpoint's path. The server
 * writes a refusal in Dispatch's form for the route and checks it against the contract.
 */

import { type Ask, taken } from "./endpoint";

export const ANSWER_RULES_PATH = "/__fake/answer";
export const MAX_DELAY_MS = 120_000;

export interface Refusal {
  readonly status: number;
  readonly code: string;
  readonly error: string;
}

export interface AnswerRule {
  readonly method: string;
  readonly path: string;
  readonly delay_ms: number;
  readonly refuse: Refusal | null;
}

const METHODS = ["DELETE", "GET", "HEAD", "PATCH", "POST", "PUT"];
const RULE_FIELDS = ["delay_ms", "method", "path", "refuse"];
const REFUSAL_FIELDS = ["code", "error", "status"];

function unknownFields(given: object, known: readonly string[]): string[] {
  return Object.keys(given)
    .filter((name) => !known.includes(name))
    .sort();
}

function refusalOf(given: unknown): Refusal | string {
  if (typeof given !== "object" || given === null || Array.isArray(given)) {
    return "refuse must be an object with status, code and error";
  }
  const extra = unknownFields(given, REFUSAL_FIELDS);
  if (extra.length > 0) return `unknown refuse field: ${extra.join(", ")}`;
  const { code, error, status } = given as Record<string, unknown>;
  if (typeof status !== "number" || !Number.isInteger(status) || status < 400 || status > 599) {
    return "refuse.status must be a whole number from 400 to 599";
  }
  if (typeof code !== "string" || code === "") return "refuse.code must be a nonempty string";
  if (typeof error !== "string") return "refuse.error must be a string";
  return { code, error, status };
}

/** `input` as a rule, or why it is not one. */
export function ruleOf(input: unknown): AnswerRule | string {
  if (typeof input !== "object" || input === null || Array.isArray(input)) {
    return "expected a JSON object";
  }
  const extra = unknownFields(input, RULE_FIELDS);
  if (extra.length > 0) return `unknown field: ${extra.join(", ")}`;
  const given = input as Record<string, unknown>;
  const { method, path } = given;
  if (typeof method !== "string" || !METHODS.includes(method)) {
    return `method must be one of ${METHODS.join(", ")}`;
  }
  if (typeof path !== "string" || !path.startsWith("/")) return "path must start with /";
  const delay = given.delay_ms ?? 0;
  if (typeof delay !== "number" || !Number.isInteger(delay) || delay < 0 || delay > MAX_DELAY_MS) {
    return `delay_ms must be a whole number from 0 to ${MAX_DELAY_MS}`;
  }
  const refuse =
    given.refuse === undefined || given.refuse === null ? null : refusalOf(given.refuse);
  if (typeof refuse === "string") return refuse;
  if (delay === 0 && refuse === null) return "a rule needs delay_ms, refuse or both";
  return { delay_ms: delay, method, path, refuse };
}

/** The rules a fake holds; the last rule added that takes a request applies to it. */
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
    for (let index = this.#rules.length - 1; index >= 0; index -= 1) {
      const rule = this.#rules[index];
      if (rule !== undefined && taken(rule, ask)) return rule;
    }
    return undefined;
  }
}
