import { type Mock, mock, spyOn } from "bun:test";
import type {
  CommentBodyInput,
  CommentBodyV2,
  MarksPatchV2Input,
  MarkUpdatesV2,
  MarkV2,
} from "@legion/contracts/dispatch-api-v2";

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
  Comment,
  CreateAgentMessageInput,
  CreateCommentInput,
  InboxDismissResponse,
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

export interface SendAnswers {
  readonly answer: <R extends WriteRequest>(
    request: R,
    fn: (bounds: WriteBounds) => Promise<unknown>
  ) => R;
  readonly calls: readonly WriteRequest[];
  readonly restore: () => void;
}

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

type RouteAnswer = (...args: never[]) => Promise<unknown>;

type RouteCall = (...args: unknown[]) => Promise<unknown>;

interface Route {
  readonly method: WriteMethod;
  readonly path: RegExp;
  readonly accepts: (body: unknown) => boolean;
  readonly answer: RouteCall;
  readonly handed: (body: unknown) => unknown;
}

const routes: Route[] = [];
let routing: { restore: () => void } | undefined;

export function answerRoute<F extends RouteAnswer>(
  method: WriteMethod,
  path: string,
  accepts: (body: unknown) => boolean = () => true,
  handed: (body: unknown) => unknown = (body) => body
): Mock<F> {
  const pattern = new RegExp(
    `^${path
      .split("*")
      .map((part) => part.replace(/[.?+^$|()[\]{}\\]/gu, "\\$&"))
      .join("([^/?]+)")}$`,
    "u"
  );
  const unanswered = (async () => undefined) as unknown as F;
  const answer = mock<F>(unanswered);
  const call = answer as unknown as RouteCall;
  const route: Route = { accepts, answer: call, handed, method, path: pattern };
  routes.unshift(route);
  if (routing === undefined) {
    const real = api.send.bind(api);
    const spy = spyOn(api, "send").mockImplementation(((
      request: WriteRequest,
      bounds: WriteBounds,
      timingRoute?: Parameters<typeof api.send>[2]
    ) => {
      for (const {
        accepts: takes,
        answer: answered,
        handed: fields,
        method: on,
        path: at,
      } of routes) {
        const matched = request.method === on && takes(request.body) ? at.exec(request.path) : null;
        if (matched === null) continue;
        bounds.sent?.(request);
        const parts = matched.slice(1).map(decodeURIComponent);
        return answered(...parts, fields(request.body), bounds);
      }
      return real(request, bounds, timingRoute);
    }) as typeof api.send);
    routing = { restore: () => spy.mockRestore() };
  }
  return answer;
}

export type IssuePatchRoute = (
  key: string,
  input: UpdateIssueInput,
  bounds: WriteBounds
) => Promise<Issue>;

export const answerIssuePatches = () => answerRoute<IssuePatchRoute>("PATCH", "/api/v1/issues/*");

export const answerPriorityPatches = () =>
  answerRoute<(id: string, input: PatchPriorityInput, bounds: WriteBounds) => Promise<Priority>>(
    "PATCH",
    "/api/v2/priorities/*"
  );

export const PRIORITY_TITLE_CHANGED = new ApiError(409, {
  code: "PRIORITY_CHANGED",
  error: "the title was written meanwhile",
});

export const PRIORITY_DESCRIPTION_CHANGED = new ApiError(409, {
  code: "PRIORITY_CHANGED",
  error: "the description was written meanwhile",
});

export function namesStored(
  expected: string | readonly string[] | null | undefined,
  stored: string
): boolean {
  return Array.isArray(expected) ? expected.includes(stored) : expected === stored;
}

export const answerIssueStates = () =>
  answerRoute<
    (key: string, input: Partial<UserIssueState>, bounds: WriteBounds) => Promise<UserIssueState>
  >("PUT", "/api/v1/me/issues/*/state");

export const answerAgentStates = () =>
  answerRoute<
    (session: string, input: UserAgentStateInput, bounds: WriteBounds) => Promise<UserAgentState>
  >("PUT", "/api/v1/me/agents/*/state");

export const answerThreadReads = () =>
  answerRoute<
    (id: string, body: { read_through: string }, bounds: WriteBounds) => Promise<unknown>
  >("PATCH", "/api/v2/me/marks/thread/*");

type MarksRoute = (body: MarksPatchV2Input, bounds: WriteBounds) => Promise<MarkUpdatesV2>;

const marksRead = (body: unknown) => (body as MarksPatchV2Input).set?.read_through !== undefined;

export const answerInboxReads = () =>
  answerRoute<MarksRoute>("PATCH", "/api/v2/me/marks", marksRead);

export const answerInboxDismisses = () =>
  answerRoute<MarksRoute>("PATCH", "/api/v2/me/marks", (body) => !marksRead(body));

export const answerInboxReadsByType = () =>
  answerRoute<(body: InboxTypedReadRequest, bounds: WriteBounds) => Promise<InboxReadResponse>>(
    "POST",
    "/api/v1/me/inbox/read-by-type"
  );

export const answerInboxDismissesByType = () =>
  answerRoute<
    (body: InboxTypedDismissRequest, bounds: WriteBounds) => Promise<InboxDismissResponse>
  >("POST", "/api/v1/me/inbox/dismiss-by-type");

function answerAskStates<F extends RouteAnswer>(state: "answered" | "declined"): Mock<F> {
  const stateOf = (body: unknown) => (body as { readonly state?: unknown }).state;
  const besideState = (body: unknown) => {
    const { state: _matched, ...fields } = body as { readonly state: unknown };
    return fields;
  };
  return answerRoute<F>(
    "PUT",
    "/api/v2/asks/*/state",
    (body) => stateOf(body) === state,
    besideState
  );
}

export const answerAskAnswers = () =>
  answerAskStates<(id: string, input: AnswerAskInput, bounds: WriteBounds) => Promise<Ask>>(
    "answered"
  );

export const answerAskDeclines = () =>
  answerAskStates<(id: string, input: DeclineAskInput, bounds: WriteBounds) => Promise<Ask>>(
    "declined"
  );

type ReviewBody = Omit<CreateArtifactReviewInput, "version">;

export const answerVersionReviews = () =>
  answerRoute<
    (id: string, version: string, input: ReviewBody, bounds: WriteBounds) => Promise<ArtifactReview>
  >("POST", "/api/v1/artifacts/*/versions/*/reviews");

export const answerArtifactReviews = () => {
  const answer = mock(
    async (_id: string, _input: ReviewBody, _bounds: WriteBounds) => undefined as never
  ) as Mock<(id: string, input: ReviewBody, bounds: WriteBounds) => Promise<ArtifactReview>>;
  answerVersionReviews().mockImplementation((id, version, input, bounds) => {
    if (!/^[1-9]\d*$/u.test(version)) {
      return Promise.reject(new Error(`a review of ${id} names version ${version}`));
    }
    return answer(id, input, bounds);
  });
  return answer;
};

export type AskSnoozeMark = Pick<MarkV2, "snoozed_until">;

function unsnoozes(body: unknown): boolean {
  return (body as { readonly snoozed_until?: unknown } | undefined)?.snoozed_until === null;
}

export const answerAskSnoozes = () =>
  answerRoute<
    (id: string, body: { snoozed_until: string }, bounds: WriteBounds) => Promise<AskSnoozeMark>
  >("PATCH", "/api/v2/me/marks/ask/*", (body) => !unsnoozes(body));

export const answerAgreements = () =>
  answerRoute<
    (
      id: string,
      body: Body<"/api/v1/asks/{id}/agreement", "put">,
      bounds: WriteBounds
    ) => Promise<Result<"/api/v1/asks/{id}/agreement", "put">>
  >("PUT", "/api/v1/asks/*/agreement");

export const answerAskUnsnoozes = () =>
  answerRoute<(id: string, body: { snoozed_until: null }, bounds: WriteBounds) => Promise<unknown>>(
    "PATCH",
    "/api/v2/me/marks/ask/*",
    unsnoozes
  );

export const answerAskHandOns = () =>
  answerRoute<(id: string, body: { asked_of: string }, bounds: WriteBounds) => Promise<Ask>>(
    "PATCH",
    "/api/v2/asks/*",
    (body) => typeof (body as { readonly asked_of?: unknown }).asked_of === "string"
  );

export const answerIssueComments = () =>
  answerRoute<(key: string, input: CreateCommentInput, bounds: WriteBounds) => Promise<Comment>>(
    "POST",
    "/api/v1/issues/*/comments"
  );

export const answerArtifactComments = () =>
  answerRoute<(id: string, input: CreateCommentInput, bounds: WriteBounds) => Promise<Comment>>(
    "POST",
    "/api/v1/artifacts/*/comments"
  );

export const answerCommentBodies = () =>
  answerRoute<(id: string, input: CommentBodyInput, bounds: WriteBounds) => Promise<CommentBodyV2>>(
    "PUT",
    "/api/v2/comments/*/body"
  );

export const answerAgentMessages = () =>
  answerRoute<
    (session: string, input: CreateAgentMessageInput, bounds: WriteBounds) => Promise<Message>
  >("POST", "/api/v1/agents/*/messages");

export function resetRouteAnswers(): void {
  routes.length = 0;
  routing?.restore();
  routing = undefined;
}
