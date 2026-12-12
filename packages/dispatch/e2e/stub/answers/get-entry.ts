/** `defineGetEntry`: an `http` inventory entry for a `GET` the signed-in reader sends.
 *
 *  Every family's entries of reads share one request shape (a path, an optional query, the
 *  reader, and the headers the page sends beside its own on that route), so this states only those
 *  and leaves `defineHttpEntry` the rest. A `path` or a `query` that is a function of the state's
 *  ids makes the entry need that state's ids (inventory test row 8); a plain string or record
 *  needs none. */
import { DISPATCH_ASKS_HEADER } from "@legion/contracts";
import { MAX_THREAD_PAGE_LIMIT } from "@legion/contracts/dispatch-api-constants";

import { ISSUE_PAGE_ROWS } from "../../../web/src/api/issue-pages";
import type { StubHttpAnswer } from "./answer";
import { issueCommentThreads } from "./builders/comments";
import { issueSummaryPage } from "./builders/issues";
import type { AnswerBody } from "./contract";
import {
  type AnswerComparison,
  defineHttpEntry,
  type HttpInventoryEntry,
  type IdMap,
  type RequestPrincipal,
  type StateDefinition,
} from "./types";

/** A read's query; a repeated parameter (`status=backlog&status=icebox`) is a list. */
type Query = Readonly<Record<string, string | readonly string[]>>;

const READER: RequestPrincipal = { kind: "user", login: "alice" };

/** What the page sends on a read of a text route beside the headers of every read:
 *  `Dispatch-Asks: 1` (`web/src/api/client.ts#readsAsks`), which has Dispatch serve markdown with
 *  none of an ask block's server-owned attributes. A read without it is served the form kept for
 *  the readers of the release before, whose ask blocks keep their state, answerer and time. */
export const READS_ASKS: Readonly<Record<string, string>> = { [DISPATCH_ASKS_HEADER]: "1" };

export function defineGetEntry<Ids extends IdMap, Scene, A extends StubHttpAnswer>(
  state: StateDefinition<Ids, Scene>,
  def: {
    readonly id: string;
    readonly answer: (ids: Ids) => A;
    readonly compare: readonly [AnswerComparison, ...AnswerComparison[]];
    readonly minted?: readonly string[];
    readonly varies?: readonly string[];
    readonly path: string | ((ids: Ids) => string);
    readonly query?: Query | ((ids: Ids) => Query);
    /** Who sends the read; the reader `alice` unless the row's claim is another's. */
    readonly principal?: RequestPrincipal;
    /** The headers the page sends on this route beside those of every read (`READS_ASKS`). */
    readonly headers?: Readonly<Record<string, string>>;
  }
): HttpInventoryEntry<IdMap, A> {
  return defineHttpEntry(state, {
    id: def.id,
    answer: def.answer,
    compare: def.compare,
    minted: def.minted ?? [],
    varies: def.varies,
    request: (ids) => {
      const query = typeof def.query === "function" ? def.query(ids) : def.query;
      return {
        method: "GET",
        path: typeof def.path === "function" ? def.path(ids) : def.path,
        ...(query === undefined ? {} : { query }),
        principal: def.principal ?? READER,
        ...(def.headers === undefined ? {} : { headers: def.headers }),
      };
    },
  });
}

/** A query variant keeps the base entry and request's other fields, including later additions. */
export function deriveGetEntry<Ids extends IdMap, A extends StubHttpAnswer>(
  base: HttpInventoryEntry<Ids, A>,
  def: { readonly id: string; readonly query: Query | ((ids: Ids) => Query) }
): HttpInventoryEntry<Ids, A> {
  return {
    ...base,
    id: def.id,
    request: (ids) => ({
      ...base.request(ids),
      query: typeof def.query === "function" ? def.query(ids) : def.query,
    }),
  };
}

type CommentsRoute = "/api/v1/issues/{key}/comments";
type CommentsBody = AnswerBody<CommentsRoute, "GET", 200>;
type CommentList = Extract<CommentsBody, readonly unknown[]>;
type ThreadRow = NonNullable<Exclude<CommentsBody, readonly unknown[]>["threads"]>[number];

/** Where a comment of the flat list stands in the page: its thread, and its place among that
 *  thread's replies, or `null` for the thread's root. */
interface PagePlace {
  readonly thread: number;
  readonly reply: number | null;
}

/** A `created_at` as a page writes its thread's `last_activity_at`: UTC with six fractional
 *  digits, cut and never rounded (`api/thread_pages.go`, `threadActivityTime`). */
function activityTime(createdAt: string): string {
  const match = /^(\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d)(?:\.(\d+))?Z$/.exec(createdAt);
  if (match === null) throw new Error(`created_at ${createdAt} is not a UTC time`);
  return `${match[1]}.${(match[2] ?? "").padEnd(6, "0").slice(0, 6)}Z`;
}

/** The page the server answers for `comments`, the issue's flat list, as
 *  `api/thread_pages.go`'s `commentThreadPageQuery` and `readCommentThreadPage` build it: a
 *  comment on an ask is left out, each root with its replies is one thread whose activity is its
 *  newest entry's time, and threads come newest activity first, then largest root id. `places`
 *  says where each comment of the list stands in it. */
function commentThreadPage(comments: CommentList): {
  readonly threads: ThreadRow[];
  readonly places: readonly (PagePlace | undefined)[];
} {
  const groups = new Map<string, { root?: number; replies: number[]; at: string }>();
  for (const [index, comment] of comments.entries()) {
    if (comment.ask_id !== null) continue;
    const id = comment.reply_to ?? comment.id;
    const group = groups.get(id) ?? { replies: [], at: "" };
    if (comment.reply_to === null) group.root = index;
    else group.replies.push(index);
    const at = activityTime(comment.created_at);
    if (at > group.at) group.at = at;
    groups.set(id, group);
  }
  // Both keys order byte by byte, as Postgres orders these timestamps and lower-case UUIDs.
  const ordered = [...groups]
    .flatMap(([id, group]) =>
      group.root === undefined ? [] : [{ ...group, id, root: group.root }]
    )
    .sort((left, right) =>
      left.at !== right.at ? (left.at < right.at ? 1 : -1) : left.id < right.id ? 1 : -1
    );
  const places: (PagePlace | undefined)[] = comments.map(() => undefined);
  const threads: ThreadRow[] = [];
  for (const [thread, group] of ordered.entries()) {
    const root = comments[group.root];
    if (root === undefined) throw new Error(`comment ${group.id} is not in the list`);
    places[group.root] = { thread, reply: null };
    const replies: CommentList = [];
    for (const [reply, index] of group.replies.entries()) {
      const comment = comments[index];
      if (comment === undefined)
        throw new Error(`reply ${index} of ${group.id} is not in the list`);
      places[index] = { thread, reply };
      replies.push(comment);
    }
    threads.push({ comment: root, last_activity_at: group.at, replies });
  }
  return { threads, places };
}

/** The issue's flat comment list that `base` answers for `ids`. */
function commentListOf(base: HttpInventoryEntry, ids: IdMap): CommentList {
  const answer = base.answer(ids);
  if (
    answer.format !== "json" ||
    answer.route !== "/api/v1/issues/{key}/comments" ||
    answer.method !== "GET" ||
    answer.status !== 200 ||
    !Array.isArray(answer.body)
  ) {
    throw new Error(`${base.id} does not answer an issue's flat comment list`);
  }
  return answer.body as CommentList;
}

/** The query the Conversation sends for its first page of an issue's comment threads
 *  (`web/src/features/conversation/conversation-comments.ts`, `conversationCommentsQuery`, and
 *  `listCommentThreads` in `web/src/api/client.ts`). */
const CONVERSATION_PAGE: Query = { limit: String(MAX_THREAD_PAGE_LIMIT), order: "activity" };

/** The Conversation's read of the issue whose flat comment list `base` answers: the same reader,
 *  path and headers with `CONVERSATION_PAGE`, which the server answers with a page of threads
 *  where it answers `base`'s request with the flat list. The page is built from `base`'s answer,
 *  so a row keeps one statement of its comments, and `base`'s comparisons, minted and varying
 *  fields are moved to where each comment stands in the page, with the page's own cursor, count,
 *  each thread's replies and each thread's minted activity time beside them. */
export function deriveCommentThreadPage<Ids extends IdMap, Scene>(
  state: StateDefinition<Ids, Scene>,
  base: HttpInventoryEntry,
  id: string
): HttpInventoryEntry {
  if (base.state !== state.id) throw new Error(`${base.id} is not an entry of state ${state.id}`);
  const { threads, places } = commentThreadPage(commentListOf(base, state.fixed));
  if (threads.length > MAX_THREAD_PAGE_LIMIT) {
    throw new Error(`${base.id} holds more threads than one page of the Conversation's read`);
  }
  const move = (pointer: string): string => {
    if (pointer === "") return "/threads";
    const [, head = "", ...rest] = pointer.split("/");
    const place = /^\d+$/.test(head) ? places[Number(head)] : undefined;
    if (place === undefined) {
      throw new Error(`${base.id}'s pointer ${pointer} names no comment of a thread`);
    }
    const at =
      place.reply === null
        ? `/threads/${place.thread}/comment`
        : `/threads/${place.thread}/replies/${place.reply}`;
    return [at, ...rest].join("/");
  };
  return {
    ...base,
    id,
    compare: [
      { kind: "value", pointer: "/before" },
      { kind: "value", pointer: "/remaining" },
      ...base.compare.map((comparison) =>
        "pointer" in comparison ? { ...comparison, pointer: move(comparison.pointer) } : comparison
      ),
      ...threads.map((_, thread) => ({
        kind: "length" as const,
        pointer: `/threads/${thread}/replies`,
      })),
    ],
    minted: [
      ...base.minted.map(move),
      ...threads.map((_, thread) => `/threads/${thread}/last_activity_at`),
    ],
    ...(base.varies === undefined ? {} : { varies: base.varies.map(move) }),
    answer: (ids) =>
      issueCommentThreads({
        threads: commentThreadPage(commentListOf(base, ids)).threads,
        before: null,
        remaining: 0,
      }),
    request: (ids) => {
      const request = base.request(ids);
      if (request.method !== "GET" || request.query !== undefined) {
        throw new Error(`${base.id} is not a read of an issue's whole flat comment list`);
      }
      return { ...request, query: CONVERSATION_PAGE };
    },
  };
}

type IssuesBody = AnswerBody<"/api/v1/issues", "GET", 200>;
type IssueList = Extract<IssuesBody, readonly unknown[]>;

/** The issue listing that `base` answers for `ids`, whole. */
function issueListOf(base: HttpInventoryEntry, ids: IdMap): IssueList {
  const answer = base.answer(ids);
  if (
    answer.format !== "json" ||
    answer.route !== "/api/v1/issues" ||
    answer.method !== "GET" ||
    answer.status !== 200 ||
    !Array.isArray(answer.body)
  ) {
    throw new Error(`${base.id} does not answer a whole issue listing`);
  }
  return answer.body as IssueList;
}

/** The first page of the listing `base` answers whole, as the web app's paged issue reads ask for
 *  it beside their whole read (`web/src/api/queries.ts`, `listingFirstPageQuery`, and
 *  `listIssuePage` in `web/src/api/client.ts`): the same reader, path, filters and headers with
 *  `limit` `ISSUE_PAGE_ROWS` and `offset` 0, which the server answers with a page object where it
 *  answers `base`'s request with the bare list (`api/issue_page.go`). The page is cut from
 *  `base`'s answer, in the listing's own order, with the count of every issue it holds; `base`'s
 *  comparisons and minted and varying fields move under `issues`, beside the page's count, size
 *  and start. */
export function deriveIssueSummaryPage<Ids extends IdMap, Scene>(
  state: StateDefinition<Ids, Scene>,
  base: HttpInventoryEntry,
  id: string
): HttpInventoryEntry {
  if (base.state !== state.id) throw new Error(`${base.id} is not an entry of state ${state.id}`);
  if (issueListOf(base, state.fixed).length > ISSUE_PAGE_ROWS) {
    throw new Error(`${base.id} holds more issues than the first page of a paged read`);
  }
  const move = (pointer: string): string => {
    if (pointer === "") return "/issues";
    const [, head = "", ...rest] = pointer.split("/");
    if (!/^\d+$/.test(head)) throw new Error(`${base.id}'s pointer ${pointer} names no issue`);
    return ["/issues", head, ...rest].join("/");
  };
  return {
    ...base,
    id,
    compare: [
      { kind: "value", pointer: "/total" },
      { kind: "value", pointer: "/limit" },
      { kind: "value", pointer: "/offset" },
      ...base.compare.map((comparison) =>
        "pointer" in comparison ? { ...comparison, pointer: move(comparison.pointer) } : comparison
      ),
    ],
    minted: base.minted.map(move),
    ...(base.varies === undefined ? {} : { varies: base.varies.map(move) }),
    answer: (ids) => {
      const issues = issueListOf(base, ids);
      return issueSummaryPage({
        issues,
        total: issues.length,
        limit: ISSUE_PAGE_ROWS,
        offset: 0,
      });
    },
    request: (ids) => {
      const request = base.request(ids);
      if (request.method !== "GET") throw new Error(`${base.id} is not a read`);
      return {
        ...request,
        query: { ...request.query, limit: String(ISSUE_PAGE_ROWS), offset: "0" },
      };
    },
  };
}
