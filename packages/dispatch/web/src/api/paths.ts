import type { paths as PathsV1 } from "@legion/contracts";
import type { paths as PathsV2 } from "@legion/contracts/dispatch-api-v2";
import { parseGitHubRepository } from "@legion/contracts/github-repository-names";

export type paths = PathsV1 & PathsV2;

export type PathsOf<M extends string> = {
  [P in keyof paths]: paths[P] extends { [K in M]: infer O }
    ? O extends never
      ? never
      : P
    : never;
}[keyof paths];

export type Op<P extends keyof paths, M extends string> = paths[P] extends { [K in M]: infer O }
  ? O
  : never;

export type Json200<O> = O extends {
  responses: { 200: { content: { "application/json": infer R } } };
}
  ? R
  : never;

export type Json201<O> = O extends {
  responses: { 201: { content: { "application/json": infer R } } };
}
  ? R
  : never;

export type Answer<O> = [Json200<O> | Json201<O>] extends [never]
  ? undefined
  : Json200<O> | Json201<O>;

export type PathParams<O> = object &
  (O extends { parameters: { path: infer P } }
    ? P extends undefined
      ? Record<never, never>
      : P
    : Record<never, never>);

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

export type RequestBody<O> = O extends { requestBody: infer R }
  ? JsonBodyOf<R>
  : O extends { requestBody?: infer R }
    ? JsonBodyOf<R> | undefined
    : undefined;

export type FormBody<O> = O extends {
  requestBody: { content: { "multipart/form-data": unknown } };
}
  ? FormData
  : never;

export type Query<P extends keyof paths, M extends string> = QueryParams<Op<P, M>>;

export type Body<P extends keyof paths, M extends string> = RequestBody<Op<P, M>>;

export type Result<P extends keyof paths, M extends string> = Answer<Op<P, M>>;

export function resolveDispatchRequestUrl(path: string): URL {
  const runtime: object = globalThis;
  const document = "document" in runtime ? runtime.document : undefined;
  const base =
    document &&
    typeof document === "object" &&
    "baseURI" in document &&
    typeof document.baseURI === "string"
      ? document.baseURI
      : "http://localhost/";
  return new URL(path, base);
}

export function artifactDeleteSegment(request: {
  readonly method: string;
  readonly path: string;
}): string | undefined {
  if (request.method !== "DELETE") return undefined;
  try {
    return artifactDeletePathSegment(resolveDispatchRequestUrl(request.path).pathname);
  } catch {
    return undefined;
  }
}

export function artifactDeletePathSegment(pathname: string): string | undefined {
  try {
    // The server cleans repeated slashes and compares decoded route segments.
    const match = /^\/+([^/]+)\/+([^/]+)\/+([^/]+)\/+([^/]+)$/u.exec(pathname);
    if (match === null) return undefined;
    const [, root = "", version = "", resource = "", id] = match;
    const apiVersion = decodeURIComponent(version);
    return decodeURIComponent(root) === "api" &&
      (apiVersion === "v1" || apiVersion === "v2") &&
      decodeURIComponent(resource) === "artifacts"
      ? id
      : undefined;
  } catch {
    return undefined;
  }
}

function pathSegment(value: string): string {
  return encodeURIComponent(value);
}

function queryString(values: object): string {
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

function repoPathName(name: string): string {
  return name.endsWith(".git") ? `${name}.git` : name;
}

export function repoParams(repo: string): { owner: string; repo: string } {
  const repository = parseGitHubRepository(repo);
  if (repository === undefined) {
    throw new Error(NOT_OWNER_REPO);
  }
  return { owner: repository.owner, repo: repoPathName(repository.name) };
}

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
