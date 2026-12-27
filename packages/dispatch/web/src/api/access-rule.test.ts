import { expect, test } from "bun:test";
import { QueryObserver } from "@tanstack/react-query";

import { seeded } from "../__tests__/seeded";
import { ApiError, NetworkError } from "./client";
import { errorReplaces } from "./page-error";
import { issueQuery } from "./queries";
import { DispatchQueryClient } from "./query-client";

const KEYS = {
  other: issueQuery("CORE-1").queryKey as readonly unknown[],
  own: issueQuery("CORE-1", true).queryKey as readonly unknown[],
};
type Read = keyof typeof KEYS;

const refused = () => new ApiError(404, { error: "gone" });
const ATTEMPTS = {
  answers: [null],
  "gets a 403": [new ApiError(403, { error: "no" })],
  "gets a 404": [refused()],
  "gets a 503": [new ApiError(503, { error: "busy" })],
  "gets a 429": [new ApiError(429, { error: "slow down" })],
  "loses the network": [new NetworkError("/", new TypeError("Failed to fetch"))],
  "breaks off": [new TypeError("the body broke off")],
  "gets a page and not JSON": [new SyntaxError("Unexpected token <")],
  "gets a 404, then a 503": [refused(), new ApiError(503, { error: "busy" })],
  "gets a 404, then answers": [refused(), null],
} as const satisfies Record<string, readonly (Error | null)[]>;

const STEPS = [
  ...(Object.keys(ATTEMPTS) as (keyof typeof ATTEMPTS)[]),
  "gets a 404 and is cancelled",
  "is written over",
  "begins",
  "answers late",
  "is left and drawn again",
] as const;

function isRefusal(error: Error | null | undefined): boolean {
  return error instanceof ApiError && [403, 404].includes(error.status);
}

/** The rule of `errorReplaces`, for a page that draws the read `own` of an item read twice. */
class Rule {
  readonly #heard = { other: false, own: false };
  readonly gone = { other: false, own: false };

  attempt(error: Error | null | undefined): void {
    if (isRefusal(error)) this.#heard.own = this.#heard.other = true;
  }

  succeeds(read: Read): void {
    this.#heard[read] = false;
    this.gone[read] = false;
  }

  fails(read: Read): void {
    if (!this.#heard[read]) return;
    for (const each of ["own", "other"] as const) {
      this.gone[each] ||= this.#heard[each];
      this.#heard[each] = false;
    }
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
  const run = async (read: Read, attempts: readonly (Error | null)[]) => {
    let at = 0;
    const answered = await fetch(
      read,
      async () => {
        const error = attempts[at++];
        rule.attempt(error);
        if (error != null) throw error;
        return { ...item };
      },
      attempts.length - 1
    );
    if (answered) rule.succeeds(read);
    else rule.fails(read);
  };
  await run("own", [null]);
  await run("other", [null]);
  const observer = new QueryObserver(client, { enabled: false, queryKey: KEYS.own });
  let leave = observer.subscribe(() => undefined);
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
      } else if (step === "is left and drawn again") {
        leave();
        leave = observer.subscribe(() => undefined);
      } else if (out !== undefined) {
        continue;
      } else if (step === "begins") {
        const answer = Promise.withResolvers<unknown>();
        begun.set(read, {
          answer: () => answer.resolve({ ...item }),
          read: fetch(read, () => answer.promise, 0),
        });
      } else if (step === "gets a 404 and is cancelled") {
        rule.attempt(refused());
        const cut = fetch(read, () => Promise.reject(refused()), 1, 60_000);
        await new Promise((heard) => setTimeout(heard));
        await client.cancelQueries({ exact: true, queryKey: KEYS[read] });
        await cut;
      } else {
        await run(read, ATTEMPTS[step]);
      }
      taken.push(`${read} ${step}`);
      const page = observer.getCurrentResult();
      const drawn = page.data !== undefined && !errorReplaces(client, KEYS.own, page);
      if (drawn === rule.gone.own) {
        return `seed ${seed}: ${taken.join(", ")}: the page is ${drawn ? "drawn" : "gone"}`;
      }
    }
    return undefined;
  } finally {
    leave();
    client.clear();
  }
}

test("a page goes with a refusal of its item, and comes back with an answer, in any order of its reads", async () => {
  const wrong: string[] = [];
  for (let seed = 1; seed <= 200; seed += 1) {
    const found = await wrongAfter(seed);
    if (found !== undefined) wrong.push(found);
  }
  expect(wrong).toEqual([]);
});
