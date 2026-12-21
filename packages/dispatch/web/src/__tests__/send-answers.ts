import { type Mock, mock, spyOn } from "bun:test";
import type { CommentBodyInput, CommentBodyV2 } from "@legion/contracts/dispatch-api-v2";

import {
  ApiError,
  api,
  type CreateArtifactReviewInput,
  type DeclineAskInput,
  type WriteBounds,
  type WriteMethod,
  type WriteRequest,
} from "../api/client";
import type { Body, Result } from "../api/paths";
import type {
  AnswerAskInput,
  ArtifactReview,
  Ask,
  AskSnooze,
  Comment,
  CreateAgentMessageInput,
  CreateCommentInput,
  InboxDismissRequest,
  InboxDismissResponse,
  InboxReadRequest,
  InboxReadResponse,
  InboxTypedDismissRequest,
  InboxTypedReadRequest,
  Issue,
  Message,
  PatchPriorityInput,
  Priority,
  UpdateIssueInput,
  UserAgentState,
  UserAgentStateInput,
  UserIssueState,
} from "../api/types";

/** What a test answers the writes made from their request alone with (`answerSends`). */
export interface SendAnswers {
  /** Has `fn` answer every attempt of `request`, and hands `request` back. */
  readonly answer: <R extends WriteRequest>(
    request: R,
    fn: (bounds: WriteBounds) => Promise<unknown>
  ) => R;
  /** Every request answered here, in order. */
  readonly calls: readonly WriteRequest[];
  /** Puts `api.send` back. */
  readonly restore: () => void;
}

/**
 * Answers the writes a test makes from their request alone (`WriteSpec.request`, every plain write
 * on a line): each attempt of such a write is `api.send(request)` with the very request it named,
 * so `answer(request, fn)` has `fn` answer every attempt of it, telling `sent` the request first as
 * the client does. A request the test named no answer for goes through the real `api.send`.
 */
export function answerSends(): SendAnswers {
  const answers = new WeakMap<WriteRequest, (bounds: WriteBounds) => Promise<unknown>>();
  const calls: WriteRequest[] = [];
  const real = api.send.bind(api);
  const spy = spyOn(api, "send").mockImplementation(((
    request: WriteRequest,
    bounds: WriteBounds,
    timingRoute?: Parameters<typeof api.send>[2]
  ) => {
    const answer = answers.get(request);
    if (answer === undefined) return real(request, bounds, timingRoute);
    calls.push(request);
    bounds.sent?.(request);
    return answer(bounds);
  }) as typeof api.send);
  return {
    answer: (request, fn) => {
      answers.set(request, fn);
      return request;
    },
    calls,
    restore: () => spy.mockRestore(),
  };
}

/** A route's answer, called with the segments its path's `*`s matched, the body and the bounds. */
type RouteAnswer = (...args: never[]) => Promise<unknown>;

/** The same answer as the router calls it, with what one request carries. */
type RouteCall = (...args: unknown[]) => Promise<unknown>;

/** One route a test answers: its method, its path with each `*` one segment, and the answer. */
interface Route {
  readonly method: WriteMethod;
  readonly path: RegExp;
  readonly answer: RouteCall;
}

/** The routes tests answer now, newest first, and the one spy on `api.send` that reads them. */
const routes: Route[] = [];
let routing: { restore: () => void } | undefined;

/**
 * Answers every write to Dispatch whose request is `method` on `path` - each `*` in it one path
 * segment - with a mock of its own, however the page made it: from its request alone (a plain write
 * on a line), or through the client method that builds the same request. The mock is called with
 * each segment the `*`s matched (decoded), the request's body and the attempt's bounds - its key
 * among them - so a test asserts the request a write sent, its method and path by the route it
 * answered on and its body and key by the call (`toHaveBeenCalledWith("CORE-1", { priority: 2 },
 * keyedAttempt)`). The newest route that matches answers; any other request goes to the real
 * `api.send`. A route answers until its test ends (`resetRouteAnswers`); `mockRestore` only
 * takes its answers back.
 */
export function answerRoute<F extends RouteAnswer>(method: WriteMethod, path: string): Mock<F> {
  const pattern = new RegExp(
    `^${path
      .split("*")
      .map((part) => part.replace(/[.?+^$|()[\]{}\\]/gu, "\\$&"))
      .join("([^/?]+)")}$`,
    "u"
  );
  // Unanswered until the test says how: the route's answer type is the test's to name.
  const unanswered = (async () => undefined) as unknown as F;
  const answer = mock<F>(unanswered);
  // The router hands each answer what one request carries, whatever the route's own signature.
  const call = answer as unknown as RouteCall;
  const route: Route = { answer: call, method, path: pattern };
  routes.unshift(route);
  if (routing === undefined) {
    const real = api.send.bind(api);
    const spy = spyOn(api, "send").mockImplementation(((
      request: WriteRequest,
      bounds: WriteBounds,
      timingRoute?: Parameters<typeof api.send>[2]
    ) => {
      for (const { answer: answered, method: on, path: at } of routes) {
        const matched = request.method === on ? at.exec(request.path) : null;
        if (matched === null) continue;
        bounds.sent?.(request);
        return answered(...matched.slice(1).map(decodeURIComponent), request.body, bounds);
      }
      return real(request, bounds, timingRoute);
    }) as typeof api.send);
    routing = { restore: () => spy.mockRestore() };
  }
  return answer;
}

/** What `PATCH /api/v1/issues/{key}` (`issuePatchRequest`) is called with: the key, the change and
 *  the bounds. */
export type IssuePatchRoute = (
  key: string,
  input: UpdateIssueInput,
  bounds: WriteBounds
) => Promise<Issue>;

/** `PATCH /api/v1/issues/{key}` (`issuePatchRequest`). */
export const answerIssuePatches = () => answerRoute<IssuePatchRoute>("PATCH", "/api/v1/issues/*");

/** `PATCH /api/v1/priorities/{id}` (`priorityPatchRequest`): a change of a priority, called with
 *  its id, the change and the bounds. */
export const answerPriorityPatches = () =>
  answerRoute<(id: string, input: PatchPriorityInput, bounds: WriteBounds) => Promise<Priority>>(
    "PATCH",
    "/api/v1/priorities/*"
  );

/** Dispatch's refusal of a priority's title written over one another person wrote since the
 *  reader's edit started (`409 PRIORITY_CHANGED`), which an answer of `answerPriorityPatches`
 *  rejects with. */
export const PRIORITY_TITLE_CHANGED = new ApiError(409, {
  code: "PRIORITY_CHANGED",
  error: "the title was written meanwhile",
});

/** Dispatch's refusal of a priority's description written over one another person wrote since
 *  the reader's edit started (`409 PRIORITY_CHANGED`), which an answer of `answerPriorityPatches`
 *  rejects with. */
export const PRIORITY_DESCRIPTION_CHANGED = new ApiError(409, {
  code: "PRIORITY_CHANGED",
  error: "the description was written meanwhile",
});

/** Whether a priority write's `expected` for one attribute - the text its edit began from, or a
 *  list of the texts it may go over - names `stored`, so Dispatch takes it (`expectedValues` in
 *  envoy's `internal/dispatch/api/priorities.go`). A stand-in for Dispatch refuses one that does
 *  not with `PRIORITY_TITLE_CHANGED` or `PRIORITY_DESCRIPTION_CHANGED`. */
export function namesStored(
  expected: string | readonly string[] | null | undefined,
  stored: string
): boolean {
  return Array.isArray(expected) ? expected.includes(stored) : expected === stored;
}

/** `PUT /api/v1/me/issues/{key}/state` (`issueStateRequest`). */
export const answerIssueStates = () =>
  answerRoute<
    (key: string, input: Partial<UserIssueState>, bounds: WriteBounds) => Promise<UserIssueState>
  >("PUT", "/api/v1/me/issues/*/state");

/** `PUT /api/v1/me/agents/{session}/state` (`agentStateRequest`). */
export const answerAgentStates = () =>
  answerRoute<
    (session: string, input: UserAgentStateInput, bounds: WriteBounds) => Promise<UserAgentState>
  >("PUT", "/api/v1/me/agents/*/state");

/** `PUT /api/v1/me/threads/{id}/read` (`threadReadRequest`). */
export const answerThreadReads = () =>
  answerRoute<
    (id: string, body: { read_through: string }, bounds: WriteBounds) => Promise<unknown>
  >("PUT", "/api/v1/me/threads/*/read");

/** `POST /api/v1/me/inbox/read` (`markInboxReadRequest`): the Inbox's Mark all read, called
 *  with the body and the bounds. */
export const answerInboxReads = () =>
  answerRoute<(body: InboxReadRequest, bounds: WriteBounds) => Promise<InboxReadResponse>>(
    "POST",
    "/api/v1/me/inbox/read"
  );

/** `POST /api/v1/me/inbox/dismiss` (`inboxDismissRequest`): the Inbox's Dismiss and its Move to
 *  Inbox, called with the body and the bounds. */
export const answerInboxDismisses = () =>
  answerRoute<(body: InboxDismissRequest, bounds: WriteBounds) => Promise<InboxDismissResponse>>(
    "POST",
    "/api/v1/me/inbox/dismiss"
  );

/** `POST /api/v1/me/inbox/read-by-type` (`markInboxReadByTypeRequest`): Mark all read under a
 *  Type filter that narrows the threads, called with the body and the bounds. */
export const answerInboxReadsByType = () =>
  answerRoute<(body: InboxTypedReadRequest, bounds: WriteBounds) => Promise<InboxReadResponse>>(
    "POST",
    "/api/v1/me/inbox/read-by-type"
  );

/** `POST /api/v1/me/inbox/dismiss-by-type` (`inboxDismissByTypeRequest`): the dismissal and the
 *  Move to Inbox under the list's narrowing, where its Type filter narrows the threads, called with
 *  the body and the bounds. */
export const answerInboxDismissesByType = () =>
  answerRoute<
    (body: InboxTypedDismissRequest, bounds: WriteBounds) => Promise<InboxDismissResponse>
  >("POST", "/api/v1/me/inbox/dismiss-by-type");

/** `POST /api/v1/asks/{id}/answer` (`answerAskRequest`). */
export const answerAskAnswers = () =>
  answerRoute<(id: string, input: AnswerAskInput, bounds: WriteBounds) => Promise<Ask>>(
    "POST",
    "/api/v1/asks/*/answer"
  );

/** `POST /api/v1/asks/{id}/decline` (`declineAskRequest`). */
export const answerAskDeclines = () =>
  answerRoute<(id: string, input: DeclineAskInput, bounds: WriteBounds) => Promise<Ask>>(
    "POST",
    "/api/v1/asks/*/decline"
  );

/** `POST /api/v1/artifacts/{id}/reviews` (`createArtifactReviewRequest`). */
export const answerArtifactReviews = () =>
  answerRoute<
    (id: string, input: CreateArtifactReviewInput, bounds: WriteBounds) => Promise<ArtifactReview>
  >("POST", "/api/v1/artifacts/*/reviews");

/** `PUT /api/v1/me/asks/{id}/snooze` (`askSnoozeRequest`). */
export const answerAskSnoozes = () =>
  answerRoute<
    (id: string, body: { snoozed_until: string }, bounds: WriteBounds) => Promise<AskSnooze>
  >("PUT", "/api/v1/me/asks/*/snooze");

/** `PUT /api/v1/asks/{id}/agreement` (`agreementRequest`): Done's Agree, called with the ask's
 *  id, the body naming the answer's event id, and the bounds. */
export const answerAgreements = () =>
  answerRoute<
    (
      id: string,
      body: Body<"/api/v1/asks/{id}/agreement", "put">,
      bounds: WriteBounds
    ) => Promise<Result<"/api/v1/asks/{id}/agreement", "put">>
  >("PUT", "/api/v1/asks/*/agreement");

/** `DELETE /api/v1/me/asks/{id}/snooze` (`askUnsnoozeRequest`): called with the ask's id, no body
 *  and the bounds. */
export const answerAskUnsnoozes = () =>
  answerRoute<(id: string, body: undefined, bounds: WriteBounds) => Promise<void>>(
    "DELETE",
    "/api/v1/me/asks/*/snooze"
  );

/** `PUT /api/v1/asks/{id}/asked-of` (`askHandOnRequest`): a hand-on, called with the ask's id,
 *  the body that names whom it is handed to and the bounds. */
export const answerAskHandOns = () =>
  answerRoute<(id: string, body: { asked_of: string }, bounds: WriteBounds) => Promise<Ask>>(
    "PUT",
    "/api/v1/asks/*/asked-of"
  );

/** `POST /api/v1/issues/{key}/comments` (`createCommentRequest`): a comment of an issue - a reply
 *  to an ask, Ask back, a decision's Change, a composer's comment - called with the issue's key,
 *  the comment and the bounds. */
export const answerIssueComments = () =>
  answerRoute<(key: string, input: CreateCommentInput, bounds: WriteBounds) => Promise<Comment>>(
    "POST",
    "/api/v1/issues/*/comments"
  );

/** `POST /api/v1/artifacts/{id}/comments` (`createArtifactCommentRequest`): a comment of a
 *  document, called with the document's id, the comment and the bounds. */
export const answerArtifactComments = () =>
  answerRoute<(id: string, input: CreateCommentInput, bounds: WriteBounds) => Promise<Comment>>(
    "POST",
    "/api/v1/artifacts/*/comments"
  );

/** `PUT /api/v2/comments/{id}/body` (`commentBodyRequest`): the save of a comment's edit, called
 *  with the comment's id, the body with the block ids its editor carried, and the bounds. */
export const answerCommentBodies = () =>
  answerRoute<(id: string, input: CommentBodyInput, bounds: WriteBounds) => Promise<CommentBodyV2>>(
    "PUT",
    "/api/v2/comments/*/body"
  );

/** `POST /api/v1/agents/{session}/messages` (`agentMessageRequest`). */
export const answerAgentMessages = () =>
  answerRoute<
    (session: string, input: CreateAgentMessageInput, bounds: WriteBounds) => Promise<Message>
  >("POST", "/api/v1/agents/*/messages");

/** Lets every route a test answered go, and puts `api.send` back: the unit-test preload, after
 *  each test. */
export function resetRouteAnswers(): void {
  routes.length = 0;
  routing?.restore();
  routing = undefined;
}
