import { expect, test } from "bun:test";
import { seeded } from "../__tests__/seeded";
import { ApiError, NetworkError } from "./client";
import { readState } from "./page-error";
import { issueQuery } from "./queries";
import { DispatchQueryClient } from "./query-client";

const KEYS = {
  other: issueQuery("CORE-1").queryKey as readonly unknown[],
  own: issueQuery("CORE-1", true).queryKey as readonly unknown[],
};
type Read = keyof typeof KEYS;

const refused = () => new ApiError(404, { error: "gone" });
const busy = () => new ApiError(503, { error: "busy" });
const ATTEMPTS = {
  answers: [undefined],
  "gets a 403": [() => new ApiError(403, { error: "no" })],
  "gets a 404": [refused],
  "gets a 408": [() => new ApiError(408, { error: "too slow" })],
  "gets a 429": [() => new ApiError(429, { error: "slow down" })],
  "gets a 503": [busy],
  "loses the network": [() => new NetworkError("/", new TypeError("Failed to fetch"))],
  "breaks off": [() => new TypeError("the body broke off")],
  "gets a page and not JSON": [() => new SyntaxError("Unexpected token <")],
  "gets a 404, then a 503": [refused, busy],
  "gets a 404, then answers": [refused, undefined],
} as const satisfies Record<string, readonly ((() => Error) | undefined)[]>;

const STEPS = [
  ...(Object.keys(ATTEMPTS) as (keyof typeof ATTEMPTS)[]),
  "gets a 404 and is cancelled",
  "is written over",
  "begins",
  "answers late",
] as const;

function isRefusal(error: Error): boolean {
  return error instanceof ApiError && [403, 404].includes(error.status);
}

/** The rule of `readState`, for the two reads of one item. */
class Rule {
  readonly #heard: Record<Read, Error | undefined> = { other: undefined, own: undefined };
  readonly #refusal: Record<Read, Error | undefined> = { other: undefined, own: undefined };
  readonly #failure: Record<Read, Error | undefined> = { other: undefined, own: undefined };
  readonly drawn = { other: false, own: false };

  attempt(error: Error): void {
    if (!isRefusal(error)) return;
    this.#heard.own ??= error;
    this.#heard.other ??= error;
  }

  succeeds(read: Read): void {
    this.#heard[read] = this.#refusal[read] = this.#failure[read] = undefined;
    this.drawn[read] = true;
  }

  fails(read: Read, error: Error): void {
    this.#failure[read] = error;
    if (this.#heard[read] === undefined) return;
    for (const each of ["own", "other"] as const) {
      this.#refusal[each] ??= this.#heard[each];
      this.#heard[each] = undefined;
    }
  }

  state(read: Read): { error: Error | undefined; kind: string } {
    const refusal = this.#refusal[read];
    if (refusal !== undefined) return { error: refusal, kind: "refused" };
    const error = this.#failure[read];
    const drawn = this.drawn[read];
    if (error === undefined) return { error, kind: drawn ? "current" : "loading" };
    return { error, kind: drawn ? "old" : "failed" };
  }
}

async function wrongAfter(seed: number): Promise<string | undefined> {
  const { pick } = seeded(seed);
  const client = new DispatchQueryClient();
  const rule = new Rule();
  const item = { id: "issue-1", key: "CORE-1", last_seq: 1 };
  const begun = new Map<Read, { readonly answer: () => void; readonly read: Promise<unknown> }>();
  const fetch = (read: Read, queryFn: () => Promise<unknown>, retry: number, retryDelay = 0) =>
    client.fetchQuery({ queryFn, queryKey: KEYS[read], retry, retryDelay, staleTime: 0 }).then(
      () => true,
      () => false
    );
  const run = async (read: Read, attempts: readonly ((() => Error) | undefined)[]) => {
    let at = 0;
    let last: Error | undefined;
    await fetch(
      read,
      async () => {
        last = attempts[at++]?.();
        if (last === undefined) return { ...item };
        rule.attempt(last);
        throw last;
      },
      attempts.length - 1
    );
    if (last === undefined) rule.succeeds(read);
    else rule.fails(read, last);
  };
  for (const read of ["own", "other"] as const) {
    if (pick([true, true, false])) await run(read, [undefined]);
    else client.getQueryCache().build(client, { queryKey: KEYS[read] });
  }
  const taken: string[] = [];
  try {
    for (let count = 0; count < 9; count += 1) {
      const read = pick(["own", "other"] as const);
      const step = pick(STEPS);
      const out = begun.get(read);
      if (step === "answers late") {
        if (out === undefined) continue;
        begun.delete(read);
        out.answer();
        await out.read;
        rule.succeeds(read);
      } else if (step === "is written over") {
        client.setQueryData(KEYS[read], { ...item, title: `${count}` });
        rule.drawn[read] = true;
      } else if (out !== undefined) {
        continue;
      } else if (step === "begins") {
        const answer = Promise.withResolvers<unknown>();
        begun.set(read, {
          answer: () => answer.resolve({ ...item }),
          read: fetch(read, () => answer.promise, 0),
        });
      } else if (step === "gets a 404 and is cancelled") {
        const error = refused();
        rule.attempt(error);
        const cut = fetch(read, () => Promise.reject(error), 1, 60_000);
        await new Promise((heard) => setTimeout(heard));
        await client.cancelQueries({ exact: true, queryKey: KEYS[read] });
        await cut;
      } else {
        await run(read, ATTEMPTS[step]);
      }
      taken.push(`${read} ${step}`);
      for (const each of ["own", "other"] as const) {
        const { error, kind } = readState(client, KEYS[each]);
        const right = rule.state(each);
        if (kind === right.kind && error === right.error) continue;
        return `seed ${seed}: ${taken.join(", ")}: ${each} is ${kind} with ${error}, not ${right.kind} with ${right.error}`;
      }
    }
    return undefined;
  } finally {
    client.clear();
  }
}

test("the reads of an item alone say what a page draws of it and which error, in any order of their ends", async () => {
  const wrong: string[] = [];
  for (let seed = 1; seed <= 400; seed += 1) {
    const found = await wrongAfter(seed);
    if (found !== undefined) wrong.push(found);
  }
  expect(wrong).toEqual([]);
});
