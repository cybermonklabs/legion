import {
  CHECK_STATES_UNSETTLED,
  IDEMPOTENCY_KEY_IN_FLIGHT,
  putOrDeleteReadsKey,
} from "@legion/contracts/dispatch-api-constants";
import { IDEMPOTENCY_KEY_PATTERN } from "@legion/contracts/dispatch-api-limits";

const UNSTORED_CONFLICTS: ReadonlySet<string> = new Set([
  "STALE_EPOCH",
  "PARENT_CONTENDED",
  IDEMPOTENCY_KEY_IN_FLIGHT,
  "ANCHOR_MISSING",
]);

export function keyedRequest(method: string, path: string): boolean {
  if (!path.startsWith("/api/")) return false;
  if (method === "POST" || method === "PATCH") return true;
  return (method === "PUT" || method === "DELETE") && putOrDeleteReadsKey(path);
}

export function keyOf(header: string): string | undefined {
  const bare = header.trim();
  const key = /^"([^"]*)"$/u.exec(bare)?.[1] ?? bare;
  return IDEMPOTENCY_KEY_PATTERN.test(key) ? key : undefined;
}

export function storedAnswer(status: number, code: string | undefined): boolean {
  if (status === 403) return code !== "ISSUE_CREATE_SCOPE_REQUIRED";
  if (status === 409 && code !== undefined && UNSTORED_CONFLICTS.has(code)) return false;
  if (status === 503) return code === CHECK_STATES_UNSETTLED;
  return status < 500 && status !== 401 && status !== 408 && status !== 429;
}

export type Claim<A> =
  | { readonly kind: "run"; settle(answer: A | undefined): void }
  | { readonly kind: "in flight" }
  | { readonly kind: "reused" }
  | { readonly kind: "replay"; readonly answer: A };

interface Held<A> {
  readonly digest: string;
  answer?: A;
}

export class RequestKeys<A> {
  readonly #held = new Map<string, Held<A>>();

  constructor(private readonly stored: (answer: A) => boolean) {}

  claim(owner: string, key: string, digest: string): Claim<A> {
    const name = `${owner}\n${key}`;
    const held = this.#held.get(name);
    if (held !== undefined) {
      if (held.digest !== digest) return { kind: "reused" };
      return held.answer === undefined
        ? { kind: "in flight" }
        : { answer: held.answer, kind: "replay" };
    }
    const claimed: Held<A> = { digest };
    this.#held.set(name, claimed);
    return {
      kind: "run",
      settle: (answer) => {
        if (answer !== undefined && this.stored(answer)) claimed.answer = answer;
        else this.#held.delete(name);
      },
    };
  }
}
