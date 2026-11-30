import { type Mock, mock } from "bun:test";
import { readFileSync } from "node:fs";
import { join } from "node:path";

import { answerRoute } from "../../../__tests__/send-answers";
import { ApiError, type WriteBounds } from "../../../api/client";
import type { StatusChangeAnswer, StatusChangeInput } from "../../../api/types";
import type { StatusMove } from "./useParentStatusMove";

/** One answer of `POST /api/v1/issues/{key}/status-change` as the real server wrote it: its status
 *  and its body. */
interface Recorded {
  readonly status: number;
  readonly body: Record<string, unknown>;
}

/** The route's answers that packages/envoy/internal/dispatch/api's
 *  `TestStatusChangeAnswersMatchTheirFixtures` writes from the real server, read where they are
 *  and never copied, so a change of the route's answers reaches these tests. */
const FIXTURES = join(
  import.meta.dir,
  "..",
  "..",
  "..",
  "..",
  "..",
  "..",
  "envoy",
  "internal",
  "dispatch",
  "api",
  "testdata",
  "status-change"
);

/** The names of the recorded answers, each the file the Go test writes without its `.json`:
 *  `changed` (ACME-2 to `in_progress` with `include_parent` and `unlink_children`), `dry-run`
 *  (ACME-4 to `done` with `include_children`, a dry run), `conflict` (ACME-4 to `done` with no
 *  option, a child in work), `browser-only` (the same with `include_children` from a token),
 *  `conflict-midway` (a call refused after its first step) and `stale` (a stale
 *  `expected_sequence`). */
type StatusChangeFixture =
  | "browser-only"
  | "changed"
  | "conflict"
  | "conflict-midway"
  | "dry-run"
  | "stale";

/** Each recorded answer's text, read from its file once. Each call parses it anew, so no test
 *  changes what another reads. */
const fixtureTexts = new Map<StatusChangeFixture, string>();

function recorded(name: StatusChangeFixture): Recorded {
  let text = fixtureTexts.get(name);
  if (text === undefined) {
    text = readFileSync(join(FIXTURES, `${name}.json`), "utf8");
    fixtureTexts.set(name, text);
  }
  return JSON.parse(text) as Recorded;
}

/** The 200 body of `name`, as the page's client resolves it. */
export function fixtureAnswer(name: "changed" | "dry-run"): StatusChangeAnswer {
  const { body, status } = recorded(name);
  if (status !== 200) throw new Error(`${name}.json holds a ${status}, not an answer`);
  return body as unknown as StatusChangeAnswer;
}

/** The refusal of `name`, as the page's client rejects with it. */
export function fixtureRefusal(
  name: "browser-only" | "conflict" | "conflict-midway" | "stale"
): ApiError {
  const { body, status } = recorded(name);
  return new ApiError(status, body as ConstructorParameters<typeof ApiError>[1]);
}

/** One request of the route as a test answers it: the issue key, the body and the bounds. */
export type StatusChangeAnswerer = (
  key: string,
  input: StatusChangeInput,
  bounds: WriteBounds
) => Promise<StatusChangeAnswer>;

/** Every request of the route a test makes - each dry run and each status change - answered by
 *  one mock. */
export const answerStatusChanges = (): Mock<StatusChangeAnswerer> =>
  answerRoute<StatusChangeAnswerer>("POST", "/api/v1/issues/*/status-change");

/** Which request of the route `input` is: the dry run of the move itself, the dry run of one
 *  option, or a write with one option. */
export function requestOf(input: StatusChangeInput): string {
  const option = input.include_children
    ? "include_children"
    : input.unlink_children
      ? "unlink_children"
      : input.include_parent
        ? "include_parent"
        : "no option";
  return `${input.dry_run === true ? "dry run" : "write"} of ${input.status} with ${option}`;
}

/** Answers each request of the route by `requestOf`; a request the table names no answer for
 *  fails the test. */
export function answerBy(table: Readonly<Record<string, () => Promise<StatusChangeAnswer>>>) {
  const statusChanges = answerStatusChanges();
  statusChanges.mockImplementation(async (_key, input) => {
    const answer = table[requestOf(input)];
    if (answer === undefined) throw new Error(`no answer for the ${requestOf(input)}`);
    return answer();
  });
  return statusChanges;
}

/** Each request the route was sent, as `requestOf` names it, in order. */
export function requests(statusChanges: Mock<StatusChangeAnswerer>): string[] {
  return statusChanges.mock.calls.map(([, input]) => requestOf(input));
}

/** An answer that never comes. */
export const never = () => new Promise<StatusChangeAnswer>(() => {});

/** An answer that refuses with `refusal`. */
export const refuse = (refusal: Error) => () => Promise.reject(refusal);

/** ACME-4, which has a child in work, picked for `done`. */
export function closeAcme4(patch = mock(() => {})): StatusMove & { patch: typeof patch } {
  return { key: "ACME-4", patch, related: true, status: "done" };
}
