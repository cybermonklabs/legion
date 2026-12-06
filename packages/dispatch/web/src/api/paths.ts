// Every request the dashboard makes is named by the route pattern the Dispatch route table holds
// it under (`/api/v2/issues/{key}/events`), and its path parameters, its query parameters, its
// request body and its response are read from `paths` in `@legion/contracts/dispatch-api-v2` -
// the module generated from that table's `/api/v2` document. Nothing here restates a wire shape:
// a route the table no longer holds, a path parameter it renamed, a query parameter it dropped
// and a response field it changed each stop the type checker at the call site that asks for them.
//
// `e2e/api.ts` reads the same helpers, so the two clients cannot drift apart.
import type { components, paths } from "@legion/contracts/dispatch-api-v2";
import { parseGitHubRepository } from "@legion/contracts/github-repository-names";

type Schemas = components["schemas"];

/** `Members`, each key of which must be a schema of the document and each value members of it. */
type OfSchemas<
  Members extends { [N in keyof Members]: N extends keyof Schemas ? keyof Schemas[N] : never },
> = Members;

/** The members of each schema that the document marks optional only because a read at a past
 *  time (`as_of`) can leave them out, where the records at that time do not give them
 *  (`Dispatch-As-Of-Absent`; `asof.AbsentFields` in the server): the live answer holds each. The
 *  names are the document's own, and so are the members, so a schema or a member the document
 *  renames stops the type checker here. */
type AbsentAtACut = OfSchemas<{
  AgentMessageV2: "body";
  AnchorV2: "block_id" | "orphaned";
  ArtifactBlockV2: "id" | "references" | "token";
  AskApprovalV2: "documents";
  AskThreadV2: "route_holder" | "route_status" | "route_status_reason";
  AskV2: "multiple" | "options" | "question" | "urgency";
  BlockTableCellV2: "id";
  BlockTableRowV2: "id";
  CheckV2: "compared_with" | "pass_stands" | "sha256" | "version";
  CommentDeliveryV2:
    | "created_at"
    | "delivery"
    | "envelope_id"
    | "reply_id"
    | "resolve_error"
    | "session_id"
    | "state";
  CommentReadV2: "body";
  CommentV2: "body";
  ComponentsV2: "ids" | "unknown";
  IssueReachV2:
    | "holder_state"
    | "last_seen"
    | "route_holder"
    | "route_status"
    | "route_status_reason"
    | "takeable_at";
  IssueSummaryV2: "route_holder" | "route_status" | "route_status_reason";
  MessageDeliveryV2:
    | "created_at"
    | "delivery"
    | "envelope_id"
    | "reply_id"
    | "requested_by"
    | "session_id"
    | "state";
  MessageReadV2: "body";
  MessageThreadV2: "body";
  MessageV2: "body";
  ReplyBlockV2: "removed" | "text";
  SearchQueryReadingV2: "broadened";
  SearchResultV2: "href" | "snippet";
}>;

/** The members the document marks nullable that Dispatch never answers null: a request for an
 *  approval names at least one document (`asks_approval_kind_check`), so the list of its
 *  documents, which a write's answer types `| null`, is never null. */
type NeverNull = OfSchemas<{
  AskApproval: "documents";
}>;

/** The members of `T` that `Members` names for the schema `T` is, `never` for a type that is none
 *  of its schemas. */
type MembersOf<T, Members> = {
  [N in keyof Members]: N extends keyof Schemas
    ? T extends Schemas[N]
      ? Members[N] & keyof T
      : never
    : never;
}[keyof Members];

/**
 * What a read that names no `as_of` answers where the document says `T`: the same shape with each
 * member that only a read at a past time leaves out (`AbsentAtACut`) present, and each member
 * that Dispatch never answers null (`NeverNull`) not null, in every object it reaches. The web
 * app reads the present. A whole-list read of a list that can change names `as_of` on the pages
 * after its first, the instant the first answer names in `Dispatch-As-Of` (`readWhole` in
 * `whole-list.ts`), and keeps no page whose answer names in `Dispatch-As-Of-Absent` a member its
 * views draw (or whose `as_of` the route refuses): it reads the whole list again at the present
 * then, so no member a view draws is ever absent from a row it keeps, and the rows of such a read
 * hold only the members its census entry names (`LiveDrawing`). That header on an answer at the
 * present names the instant of its read and marks no answer at a cut, and nothing here reads it
 * as one. A member the document marks optional for any other reason - an `include` that adds it,
 * a record that has none - stays optional.
 */
export type Live<T> = 0 extends 1 & T
  ? T
  : T extends readonly (infer Item)[]
    ? Live<Item>[]
    : T extends object
      ? {
          [K in keyof T as K extends MembersOf<T, AbsentAtACut> | MembersOf<T, NeverNull>
            ? never
            : K]: Live<T[K]>;
        } & {
          [K in keyof T as K extends MembersOf<T, AbsentAtACut> ? K : never]-?: Live<T[K]>;
        } & {
          [K in keyof T as K extends MembersOf<T, NeverNull> ? K : never]: NonNullable<Live<T[K]>>;
        }
      : T;

// `Live<T>` for a row of a list read at an instant, where only the members of `Drawn` can be
// present among those a read at a past time leaves out (`AbsentAtACut`): each such member is
// present, as in `Live`, when its path from the row is in `Drawn`, and is not a member of the type
// at all otherwise. A path is the names from the row down to the member, joined by `/`, with `*`
// for each array it passes through, which is how `Dispatch-As-Of-Absent` names a member below
// `/items/*`: `question`, `components/ids`, `thread/replies/*/body`. `Drawn` is the `drawn` of the
// read's census entry (`INSTANT_READS`, `whole-list-census.ts`), so a view that starts to draw a
// member the entry does not name fails the type check until the entry names it. `Path` is where
// `T` stands in the row, with a `/` after each name.
export type LiveDrawing<T, Drawn extends string, Path extends string = ""> = 0 extends 1 & T
  ? T
  : T extends readonly (infer Item)[]
    ? LiveDrawing<Item, Drawn, `${Path}*/`>[]
    : T extends object
      ? {
          [K in keyof T as K extends MembersOf<T, AbsentAtACut> | MembersOf<T, NeverNull>
            ? never
            : K]: LiveDrawing<T[K], Drawn, `${Path}${K & string}/`>;
        } & {
          [K in keyof T as K extends MembersOf<T, AbsentAtACut>
            ? `${Path}${K & string}` extends Drawn
              ? K
              : never
            : never]-?: LiveDrawing<T[K], Drawn, `${Path}${K & string}/`>;
        } & {
          [K in keyof T as K extends MembersOf<T, NeverNull> ? K : never]: NonNullable<
            LiveDrawing<T[K], Drawn, `${Path}${K & string}/`>
          >;
        }
      : T;

/** Every route pattern the document holds an `M` operation for ("get", "post", …). A pattern the
 *  document does not hold, or holds no `M` for, is no member, so naming one is an error. */
export type PathsOf<M extends string> = {
  [P in keyof paths]: paths[P] extends { [K in M]: infer O }
    ? O extends never
      ? never
      : P
    : never;
}[keyof paths];

/** The document's operation for one route's `M`. */
export type Op<P extends keyof paths, M extends string> = paths[P] extends { [K in M]: infer O }
  ? O
  : never;

/** The JSON body of an operation's `200`, or `never` when it answers none, as `Live` holds it. */
export type Json200<O> = O extends {
  responses: { 200: { content: { "application/json": infer R } } };
}
  ? Live<R>
  : never;

/** The JSON body of an operation's `201`, or `never` when it answers none, as `Live` holds it. */
export type Json201<O> = O extends {
  responses: { 201: { content: { "application/json": infer R } } };
}
  ? Live<R>
  : never;

/** What an operation answers a caller that reads its body: its `200`, its `201`, or both where it
 *  answers either (a create whose `201` carries the server's write advice). `undefined` for an
 *  operation whose only success is a `204`, which carries no body — which is what the transport
 *  resolves with for an empty answer. */
export type Answer<O> = [Json200<O> | Json201<O>] extends [never]
  ? undefined
  : Json200<O> | Json201<O>;

/** An operation's path parameters, under the names the document gives them; `{}` for a route
 *  pattern that holds none. The `object &` is what lets `routeUrl` read the record's entries
 *  while `P` is still a type parameter: a path parameter record is always an object. */
export type PathParams<O> = object &
  (O extends { parameters: { path: infer P } }
    ? P extends undefined
      ? Record<never, never>
      : P
    : Record<never, never>);

/** An operation's query parameters; `{}` for an operation that takes none. `object &` reads as
 *  it does on `PathParams`. */
export type QueryParams<O> = object &
  (O extends { parameters: { query?: infer Q } }
    ? [Q] extends [never]
      ? Record<never, never>
      : NonNullable<Q>
    : Record<never, never>);

type JsonBodyOf<R> = [NonNullable<R>] extends [never]
  ? undefined
  : NonNullable<R> extends { content: { "application/json": infer B } }
    ? B
    : undefined;

/** The JSON request body an operation takes: the body's own type, `| undefined` where the
 *  document marks the body optional, and `undefined` for an operation that takes none. */
export type RequestBody<O> = O extends { requestBody: infer R }
  ? JsonBodyOf<R>
  : O extends { requestBody?: infer R }
    ? JsonBodyOf<R> | undefined
    : undefined;

/** `FormData` for an operation the document gives a `multipart/form-data` body (the three artifact
 *  uploads), and `never` for every other, which therefore takes none. */
export type FormBody<O> = O extends {
  requestBody: { content: { "multipart/form-data": unknown } };
}
  ? FormData
  : never;

/** One route's query record, named by the route and the verb: what a caller of that route hands
 *  over as its query. */
export type Query<P extends keyof paths, M extends string> = QueryParams<Op<P, M>>;

/** One route's JSON request body, named by the route and the verb. */
export type Body<P extends keyof paths, M extends string> = RequestBody<Op<P, M>>;

/** What one route answers a caller that reads its body, named by the route and the verb. */
export type Result<P extends keyof paths, M extends string> = Answer<Op<P, M>>;

/** The one way a value enters a path: a parameter is encoded, never interpolated raw. */
function pathSegment(value: string): string {
  return encodeURIComponent(value);
}

/**
 * The query string `values` makes: an array's items are repeated under one name, a string,
 * number or boolean is written once, and anything else (an absent value) says nothing. The
 * names are the server's own, so this is a request's query rather than a page's address
 * (`lib/page-address.ts` holds that one): the Delivery page builds the filtered read it
 * subscribes to through this, under the names `GET /api/v2/delivery/timeline` reads.
 */
export function queryString(values: object): string {
  const query = new URLSearchParams();

  for (const [key, value] of Object.entries(values)) {
    if (Array.isArray(value)) {
      for (const item of value) {
        query.append(key, item);
      }
    } else if (
      typeof value === "string" ||
      typeof value === "number" ||
      typeof value === "boolean"
    ) {
      query.set(key, String(value));
    }
  }

  return query.toString();
}

function pathWithQuery(path: string, values: object): string {
  const search = queryString(values);
  return search ? `${path}?${search}` : path;
}

/** The URL one request goes to: `pattern` with each `{name}` replaced by `params`' value for it,
 *  encoded (`pathSegment`), and `query` appended (`pathWithQuery`). A build that would not match
 *  the pattern throws, naming the pattern and the parameter: a parameter with no value, or an
 *  empty one, would leave a path addressing another route or none, and a parameter the pattern
 *  does not hold would go nowhere. */
export function routeUrl(pattern: string, params: object, query?: object): string {
  const values = new Map(Object.entries(params));
  const path = pattern.replace(/\{([^}]+)\}/gu, (_whole, name: string) => {
    const value = values.get(name);
    if (value === undefined || value === null || value === "") {
      throw new Error(`${pattern} has no value for {${name}}`);
    }
    values.delete(name);
    return pathSegment(String(value));
  });
  if (values.size !== 0) {
    throw new Error(`${pattern} holds no {${values.keys().next().value}}`);
  }
  return query === undefined ? path : pathWithQuery(path, query);
}

const NOT_OWNER_REPO = "repository must be formatted as owner/repo";

/** A stored name as the `{repo}` path parameter that addresses it. A route reads its
 *  `{owner}/{repo}` through `refs.ParseGitHubRepo`, which trims one trailing `.git`, so a stored
 *  name that itself ends in `.git` (`x.git`, which a typed `x.git.git` is stored as) takes one
 *  more `.git` in the path, for that trim to take away. */
function repoPathName(name: string): string {
  return name.endsWith(".git") ? `${name}.git` : name;
}

/** `owner/name` as a person typed it, as the two path parameters every route that addresses a
 *  repository names it in. The value is read by the server's own rule (`parseGitHubRepository`)
 *  into the form the server stores, in lower case and with one trailing `.git` trimmed, and the
 *  name goes into the path as `repoPathName` puts it, so the route's own read of the path gives
 *  back that stored form. Anything the server would refuse throws, since it would build a URL
 *  addressing another repository or none. */
export function repoParams(repo: string): { owner: string; repo: string } {
  const repository = parseGitHubRepository(repo);
  if (repository === undefined) {
    throw new Error(NOT_OWNER_REPO);
  }
  return { owner: repository.owner, repo: repoPathName(repository.name) };
}

/** A repository's stored name, as the two path parameters that address it. It takes the server's
 *  stored form (`owner/name` as the server answers a source's `repo`): the name as it is, with no
 *  `.git` trimmed first, since `owner/x.git` is a stored name of its own, goes into the path as
 *  `repoPathName` puts it. A value in any other form throws: one whose path the rule, read as the
 *  route reads it (`refs.ParseGitHubRepo`), does not give back as that same owner and name. */
export function storedRepoParams(repo: string): { owner: string; repo: string } {
  const slash = repo.indexOf("/");
  if (slash !== -1) {
    const owner = repo.slice(0, slash);
    const name = repo.slice(slash + 1);
    const params = { owner, repo: repoPathName(name) };
    const read = parseGitHubRepository(`${params.owner}/${params.repo}`);
    if (read !== undefined && read.owner === owner && read.name === name) {
      return params;
    }
  }
  throw new Error(NOT_OWNER_REPO);
}
