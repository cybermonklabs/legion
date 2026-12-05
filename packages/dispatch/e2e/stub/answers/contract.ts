/** Answer body types for Dispatch's stubbed browser layer (plan D2).
 *
 *  Routes in `packages/contracts/schemas/dispatch-openapi.json` take their JSON body type from the
 *  generated `paths` interface of `@legion/contracts` (its `dispatch-api` module): the declared numeric status
 *  when present, otherwise the operation's `default` (`ErrorBody`), and `undefined` for a 204.
 *  Routes outside the OpenAPI document (`/auth/whoami` and `/api/github/rest/**`) take the types
 *  the dashboard reads them with. */
import type { AuthenticatedUser, paths } from "@legion/contracts";

import type { ErrorPayload } from "../../../web/src/api/client";
import type {
  CheckRunsResponse,
  GitHubIssue,
  GitHubReference,
  WorkflowRunsResponse,
} from "../../../web/src/api/github-rest";

export type HttpMethod = "GET" | "POST" | "PUT" | "PATCH" | "DELETE";

export type OpenApiRoute = keyof paths;
export type WhoamiRoute = "/auth/whoami";
export type GitHubProxyRoute =
  | "/api/github/rest/repos/{owner}/{repo}/pulls/{number}"
  | "/api/github/rest/repos/{owner}/{repo}/issues/{number}"
  | "/api/github/rest/repos/{owner}/{repo}/commits/{ref}/check-runs"
  | "/api/github/rest/repos/{owner}/{repo}/actions/runs";

export type AnswerRoute = OpenApiRoute | WhoamiRoute | GitHubProxyRoute;

/** Every HTTP method declared on an OpenAPI path template. */
export type OpenApiMethodsOf<R extends OpenApiRoute> = {
  [M in HttpMethod]: paths[R][Lowercase<M>] extends never | undefined ? never : M;
}[HttpMethod];

/** Every HTTP method an answer route accepts. */
export type AnswerMethodsOf<R extends AnswerRoute> = R extends OpenApiRoute
  ? OpenApiMethodsOf<R>
  : "GET";

/** Every GET route in `dispatch-openapi.json`, plus `/auth/whoami`. */
export type ContractGetRoute =
  | {
      [R in OpenApiRoute]: paths[R] extends { get: infer O }
        ? [O] extends [never]
          ? never
          : O extends undefined
            ? never
            : R
        : never;
    }[OpenApiRoute]
  | WhoamiRoute;

/** Every non-GET route declared in `dispatch-openapi.json`, formatted as `<METHOD> <route>`. */
export type WriteMethod = Exclude<HttpMethod, "GET">;

export type OpenApiWriteRouteKey = {
  [R in OpenApiRoute]: {
    [M in WriteMethod]: paths[R][Lowercase<M>] extends never | undefined ? never : `${M} ${R}`;
  }[WriteMethod];
}[OpenApiRoute];

type OperationOf<R extends OpenApiRoute, M extends OpenApiMethodsOf<R>> = Exclude<
  paths[R][Lowercase<M>],
  undefined
>;

type ResponsesOf<O> = O extends { responses: infer Resp } ? Resp : never;

type JsonContentOf<Resp> = Resp extends { content: { "application/json": infer Body } }
  ? Body
  : Resp extends { content?: never }
    ? undefined
    : never;

/** JSON response body of an OpenAPI route, method and HTTP status: declared status first, then
 *  `default` (`ErrorBody`), and `undefined` for 204 No Content. */
export type OpenApiAnswerBody<
  R extends OpenApiRoute,
  M extends OpenApiMethodsOf<R>,
  S extends number,
> = S extends 204
  ? undefined
  : S extends keyof ResponsesOf<OperationOf<R, M>>
    ? JsonContentOf<ResponsesOf<OperationOf<R, M>>[S]>
    : "default" extends keyof ResponsesOf<OperationOf<R, M>>
      ? JsonContentOf<ResponsesOf<OperationOf<R, M>>["default"]>
      : never;

type GitHubProxySuccessBody<R extends GitHubProxyRoute> =
  R extends "/api/github/rest/repos/{owner}/{repo}/pulls/{number}"
    ? GitHubReference
    : R extends "/api/github/rest/repos/{owner}/{repo}/issues/{number}"
      ? GitHubReference & GitHubIssue
      : R extends "/api/github/rest/repos/{owner}/{repo}/commits/{ref}/check-runs"
        ? CheckRunsResponse
        : R extends "/api/github/rest/repos/{owner}/{repo}/actions/runs"
          ? WorkflowRunsResponse
          : never;

/** The typed answer body for any route, method and numeric HTTP status. */
export type AnswerBody<
  R extends AnswerRoute,
  M extends AnswerMethodsOf<R>,
  S extends number,
> = R extends OpenApiRoute
  ? M extends OpenApiMethodsOf<R>
    ? OpenApiAnswerBody<R, M, S>
    : never
  : R extends WhoamiRoute
    ? S extends 200
      ? AuthenticatedUser
      : ErrorPayload
    : R extends GitHubProxyRoute
      ? S extends 200
        ? GitHubProxySuccessBody<R>
        : ErrorPayload
      : never;
