/**
 * The captured answers under `web/src`: each JSON file of the directories that hold answers a
 * real Dispatch gave (`capturedDirectories`), with the route that answered it, so that a test
 * reads a capture only through its route's schema (`capturedAnswer`), and a capture the head's
 * document has outgrown is replaced by the typed builder of `fake-answers/` its row names.
 * `fake-server.test.ts` lists every JSON file of the directories and fails for a file with no
 * row, for a row whose file is gone, for a builder's row whose file is still there, and for a
 * file that does not match its route's schema.
 *
 * A file is named by its directory's name and its path there (`threads/ask-404.json`), which
 * `capturedPath` turns into its path under `web/src`.
 */

import { readFileSync } from "node:fs";
import type { components } from "@legion/contracts/dispatch-api-v2";
import type { PathsOf, Result } from "../api/paths";
import { type AnswerProblem, checkAnswer, documentOf, problemLine } from "./contract";
import type { Method } from "./fake-server";

type ErrorBody = components["schemas"]["ErrorBody"];

/** The directories that hold captured answers under `web/src`, each by the name its files' names
 *  start with. Each README there says how its files were captured. */
export const capturedDirectories = {
  dashboard: "features/dashboard/fixtures",
  "issue-page": "features/issue-page/fixtures",
  threads: "features/issue-page/threads/fixtures",
} as const;

/** How a captured file is read: the document and the operation that answered it, the status it
 *  answered at, and, where the file is not the whole body, the member of the route's schema it is
 *  (`memberPointer` in `contract.ts`), or `each` for a file that is a list of whole answers. A
 *  refusal is read through the operation's `default` where it declares no schema at its status. */
export interface CapturedRead<T> {
  readonly document: "/api/v1" | "/api/v2";
  readonly each?: true;
  readonly member?: string;
  readonly method: Method;
  readonly route: string;
  readonly status: number;
  /** Never set: the type the file is read as. */
  readonly type?: T;
}

/** A captured file that a typed builder of `fake-answers/` replaced, and the builder, named by its
 *  module and its export (`fake-answers/steps.ts reportedStepRun`), as the check of every answer
 *  the fake server holds names it: `fake-server.test.ts` reads the builder's default value
 *  through its route's schema in the file's place. The table names it rather than imports it, so
 *  that it imports no fake server and a test that draws nothing reads its captures with no DOM. */
export interface CapturedReplacement {
  readonly builder: string;
}

/** A file that is the whole body of `route`'s answer at `status`. */
function wholeBody<M extends Method, P extends PathsOf<M>>(
  method: M,
  route: P,
  status: number
): CapturedRead<Result<P, M>> {
  return { document: documentOf(route).name, method, route, status };
}

/** A file that is a list of `route`'s answers at `status`, each the whole body. */
function eachBody<M extends Method, P extends PathsOf<M>>(
  method: M,
  route: P,
  status: number
): CapturedRead<Result<P, M>[]> {
  return { document: documentOf(route).name, each: true, method, route, status };
}

/** A file that is the refusal `route` answered at `status`. */
function refusal<M extends Method, P extends PathsOf<M>>(
  method: M,
  route: P,
  status: number
): CapturedRead<ErrorBody> {
  return { document: documentOf(route).name, method, route, status };
}

/** A file that the typed builder `name` of the `fake-answers/` module `module` replaced. */
function replacedBy(module: `fake-answers/${string}.ts`, name: string): CapturedReplacement {
  return { builder: `${module} ${name}` };
}

/** The `legion` member of `GET /api/v2/issues/{key}?include=legion`: the body the live socket's
 *  `legion_issue` view sends as its snapshot. */
const legionMember: CapturedRead<NonNullable<Result<"/api/v2/issues/{key}", "get">["legion"]>> = {
  document: "/api/v2",
  member: "properties/legion",
  method: "get",
  route: "/api/v2/issues/{key}",
  status: 200,
};

/** The `items` of `GET /api/v2/issues/{key}/handoffs`, kept from both pages of the list. */
const handoffRows: CapturedRead<Result<"/api/v2/issues/{key}/handoffs", "get">["items"]> = {
  document: "/api/v2",
  member: "properties/items",
  method: "get",
  route: "/api/v2/issues/{key}/handoffs",
  status: 200,
};

const capturedAnswers = {
  "dashboard/asks-open-v2.json": replacedBy("fake-answers/dashboard-seed.ts", "seededOpenAsks"),
  "dashboard/changes-v2.json": wholeBody("get", "/api/v2/issues/{key}/comments", 200),
  "dashboard/coverage-v2.json": wholeBody("get", "/api/v2/issues/{key}/coverage", 200),
  "dashboard/decisions-v2.json": wholeBody("get", "/api/v2/issues/{key}/decisions", 200),
  "dashboard/handoffs-v2.json": handoffRows,
  "dashboard/issue-v2.json": replacedBy("fake-answers/dashboard-seed.ts", "seededIssue"),
  "dashboard/legion-issue/accepting.json": legionMember,
  "dashboard/legion-issue/admitted.json": legionMember,
  "dashboard/legion-issue/another.json": legionMember,
  "dashboard/legion-issue/awaiting_merge.json": legionMember,
  "dashboard/legion-issue/awaiting_person.json": legionMember,
  "dashboard/legion-issue/configured-false.json": legionMember,
  "dashboard/legion-issue/done.json": legionMember,
  "dashboard/legion-issue/held.json": legionMember,
  "dashboard/legion-issue/implementing.json": legionMember,
  "dashboard/legion-issue/integrating.json": legionMember,
  "dashboard/legion-issue/merging.json": legionMember,
  "dashboard/legion-issue/planning.json": legionMember,
  "dashboard/legion-issue/retro.json": legionMember,
  "dashboard/legion-issue/reviewing.json": legionMember,
  "dashboard/legion-issue/state-null.json": legionMember,
  "dashboard/legion-issue/testing.json": legionMember,
  "dashboard/legion-issue/unrecorded.json": legionMember,
  "dashboard/my-replies-v2.json": wholeBody("get", "/api/v2/me/threads", 200),
  "dashboard/results-v2.json": wholeBody("get", "/api/v2/issues/{key}/checks", 200),
  "issue-page/handoff-bodies.json": eachBody("get", "/api/v2/handoffs/{id}", 200),
  "issue-page/step-with-report.json": replacedBy("fake-answers/steps.ts", "reportedStepRun"),
  "threads/ask-404.json": refusal("get", "/api/v2/asks/{id}", 404),
  "threads/ask.json": wholeBody("get", "/api/v2/asks/{id}", 200),
  "threads/asks-thread-author.json": wholeBody("get", "/api/v2/issues/{key}/ask-threads", 200),
  "threads/asks-thread.json": wholeBody("get", "/api/v2/issues/{key}/ask-threads", 200),
  "threads/comment-404.json": refusal("get", "/api/v2/comments/{id}", 404),
  "threads/comment-head.json": wholeBody("get", "/api/v2/comments/{id}", 200),
  "threads/comment-quote-reply.json": wholeBody("get", "/api/v2/comments/{id}", 200),
  "threads/comment-reply-to.json": wholeBody("get", "/api/v2/comments/{id}", 200),
  "threads/comments-in-author.json": wholeBody("get", "/api/v2/issues/{key}/comment-threads", 200),
  "threads/comments-in-before.json": wholeBody("get", "/api/v2/issues/{key}/comment-threads", 200),
  "threads/comments-in.json": wholeBody("get", "/api/v2/issues/{key}/comment-threads", 200),
  "threads/events-past-200.json": wholeBody("get", "/api/v2/issues/{key}/events", 200),
  "threads/events.json": wholeBody("get", "/api/v2/issues/{key}/events", 200),
  "threads/me-state-fresh.json": wholeBody("get", "/api/v2/me/marks", 200),
  "threads/me-state.json": wholeBody("get", "/api/v2/me/marks", 200),
  "threads/message-404.json": refusal("get", "/api/v2/messages/{id}", 404),
  "threads/message-created.json": wholeBody("post", "/api/v2/issues/{key}/messages", 201),
  "threads/message-reply.json": wholeBody("get", "/api/v2/messages/{id}", 200),
  "threads/message-root.json": wholeBody("get", "/api/v2/messages/{id}", 200),
  "threads/messages-in-author.json": wholeBody("get", "/api/v2/issues/{key}/message-threads", 200),
  "threads/messages-in.json": wholeBody("get", "/api/v2/issues/{key}/message-threads", 200),
  "threads/messages-list.json": wholeBody("get", "/api/v2/issues/{key}/messages", 200),
  "threads/messages-none-author.json": wholeBody(
    "get",
    "/api/v2/issues/{key}/message-threads",
    200
  ),
  "threads/messages-none.json": wholeBody("get", "/api/v2/issues/{key}/message-threads", 200),
  "threads/replies-limit-200.json": wholeBody("get", "/api/v2/me/threads", 200),
  "threads/replies-unread.json": wholeBody("get", "/api/v2/me/threads", 200),
} as const satisfies Record<string, CapturedRead<unknown> | CapturedReplacement>;

type CapturedRows = typeof capturedAnswers;

/** Every row of the table, by its file's name, for the check of every file. */
export const capturedAnswerRows: Readonly<
  Record<string, CapturedRead<unknown> | CapturedReplacement>
> = capturedAnswers;

/** Each captured file a test reads: every file of the table that no builder replaced. */
export type CapturedFile = {
  [F in keyof CapturedRows]: CapturedRows[F] extends CapturedRead<unknown> ? F : never;
}[keyof CapturedRows];

/** What a captured file is read as: its route's answer, or the member of it the file is. */
export type CapturedValue<F extends CapturedFile> =
  CapturedRows[F] extends CapturedRead<infer T> ? T : never;

/** The path under `web/src` of the file a captured file's name names. */
export function capturedPath(file: string): string {
  const [directory = "", ...rest] = file.split("/");
  const under = Object.entries(capturedDirectories).find(([name]) => name === directory)?.[1];
  if (under === undefined) throw new Error(`${file} names no directory of captured answers`);
  return `${under}/${rest.join("/")}`;
}

const webSource = new URL("../", import.meta.url);

/** The JSON a captured file holds, read from the disk. */
export function readCapturedFile(file: string): unknown {
  return JSON.parse(readFileSync(new URL(capturedPath(file), webSource), "utf8"));
}

/** Each way `body` is not what `read` says its route answered, each field from the root of the
 *  file: an element of an `each` file from its index. */
export function capturedProblems(read: CapturedRead<unknown>, body: unknown): AnswerProblem[] {
  const { each, member, method, route, status } = read;
  if (each === undefined) return checkAnswer({ body, member, method, route, status });
  if (!Array.isArray(body)) {
    return [{ field: "/", message: "must be a list of answers", method, route, status }];
  }
  return body.flatMap((element, index) =>
    checkAnswer({ body: element, method, route, status }).map((problem) => ({
      ...problem,
      field: `/${index}${problem.field === "/" ? "" : problem.field}`,
    }))
  );
}

/** `body` as the captured `file` holds it, once it is what its route answers; else an error
 *  that names the file and, for each problem, the method, the route, the status and the field. */
export function checkedCapture<F extends CapturedFile>(file: F, body: unknown): CapturedValue<F> {
  const problems = capturedProblems(capturedAnswers[file], body);
  if (problems.length > 0) {
    throw new Error(
      `${capturedPath(file)} is not what its route answers:\n${problems.map(problemLine).join("\n")}`
    );
  }
  return body as CapturedValue<F>;
}

/** The captured `file`, read from the disk through its route's schema, as a fresh value. */
export function capturedAnswer<F extends CapturedFile>(file: F): CapturedValue<F> {
  return checkedCapture(file, readCapturedFile(file));
}
