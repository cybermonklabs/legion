import { ISSUE_KEY_PATTERN } from "@legion/contracts/dispatch-block-ref";
import type { z } from "zod";
import { declaredAt, ignoredKeys, isV2 } from "./dispatch-v2";
import {
  asksQueryAtV1,
  documentsAtV1,
  included,
  latestHandoffAtV1,
  MOVED_READS,
  NO_V1_FORM,
  ownedLog,
  renamed,
  v1At,
} from "./dispatch-v2-reads";
import { PLANS_ROUTE } from "./planning-capture";

interface V1Form {
  readonly routes: readonly string[];
  readonly unnamed?: string;
}

function v1Form(route: string): V1Form {
  const url = new URL(route, "http://localhost");
  const found = declaredAt("GET", url.pathname);
  const template = found?.route[1].slice("/api/v2".length) ?? "";
  if (found === undefined || NO_V1_FORM.has(template)) return { routes: [] };
  const { params } = found;
  const { v1 = template, query: names } = MOVED_READS[template] ?? {};
  const include = included(url, found.route[2]);
  const query = renamed(url.searchParams, names);
  for (const name of ["include", "limit", "offset"]) query.delete(name);
  const own = v1At(v1, params, query);
  const issue = v1At("/issues/{key}", params);
  const contents = (base: string) => [
    base,
    ...(include.has("text") ? [`${base}/text`] : []),
    ...(include.has("blocks") ? [`${base}/blocks`] : []),
    ...(include.has("text") && include.has("blocks") ? [`${base}/text?blocks=true`] : []),
  ];
  const paged = (): V1Form => {
    if (Number(url.searchParams.get("offset") ?? 0) > 0) return { routes: [] };
    const limit = found.route[2].query.get("limit")?.schema.default;
    query.set("limit", String(url.searchParams.get("limit") ?? limit));
    return { routes: [v1At(v1, params, query)] };
  };
  switch (template) {
    case "/issues": {
      const reference = query.get("ref");
      if (reference === null) return paged();
      const resolved = v1At("/issues/resolve", {}, new URLSearchParams({ ref: reference }));
      return ISSUE_KEY_PATTERN.test(reference)
        ? { routes: [resolved, v1At("/issues/{key}", { key: reference })] }
        : { routes: [resolved], unnamed: "the issue" };
    }
    case "/issues/{key}":
      return { routes: [issue, ...(include.has("legion") ? [`${issue}/legion`] : [])] };
    case "/issues/{key}/checks":
    case "/issues/{key}/decisions":
      return { routes: [own, issue] };
    case "/issues/{key}/asks":
    case "/artifacts/{id}/asks":
      return {
        routes: [
          v1At(v1, params, asksQueryAtV1(template, query, include)),
          template.startsWith("/issues/") ? issue : v1At("/artifacts/{id}", params),
        ],
        ...(include.has("thread") && template.startsWith("/artifacts/")
          ? { unnamed: "the thread of each ask" }
          : {}),
      };
    case "/asks":
      query.delete("state");
      return { routes: [v1At("/asks/open", {}, query)], unnamed: "each ask and its issue" };
    case "/events": {
      const log = ownedLog(url);
      if (log === undefined) return { routes: [v1At(v1, params, query)] };
      if (log.byId) return { routes: [] };
      for (const name of ["sort", "limit", "offset"]) log.query.delete(name);
      const whole = v1At(log.template, log.params);
      return { routes: [...new Set([whole, v1At(log.template, log.params, log.query)])] };
    }
    case "/issues/{key}/events":
    case "/artifacts/{id}/events": {
      query.delete("sort");
      const between = query.has("after") && query.has("before");
      const windowed = between ? [] : [v1At(v1, params, query)];
      return { routes: [...new Set([v1At(v1, params), ...windowed])] };
    }
    case "/issues/{key}/handoffs": {
      const latest = latestHandoffAtV1(params, url.searchParams);
      if (include.has("body") && latest !== undefined) return { routes: [latest] };
      const listed = [v1At(template, params)];
      return include.has("body")
        ? { routes: listed, unnamed: "the body of each handoff" }
        : { routes: listed };
    }
    case "/artifacts/{id}":
      return { routes: contents(own) };
    case "/artifacts/{id}/references":
      return { routes: [v1At(template, params)] };
    case "/artifacts/{id}/versions":
      return { routes: [v1At("/artifacts/{id}", params)] };
    case "/artifacts/{id}/versions/{number}":
      return { routes: [`${own}${include.has("blocks") ? "?blocks=true" : ""}`] };
    case "/comments/{id}":
    case "/messages/{id}":
      return { routes: [own, ...(include.has("blocks") ? [`${own}/blocks`] : [])] };
    case "/issues/{key}/artifacts":
    case "/agents/{session_id}/artifacts":
    case "/projects/{key}/artifacts": {
      const listed = documentsAtV1(template, query);
      if (listed.suffix !== undefined)
        return { routes: contents(`${v1At(template, params)}${listed.suffix}`) };
      const routes = [v1At(template, params, listed.query)];
      return include.has("text") || include.has("blocks")
        ? { routes, unnamed: "the text of each document" }
        : { routes };
    }
    case "/me":
      return { routes: ["/api/v1/whoami"] };
    case "/projects":
      return {
        routes: [
          own,
          ...(include.has("default_assignee")
            ? [v1At("/settings/project-default-assignees", {})]
            : []),
        ],
      };
    default:
      query.delete("sort");
      return { routes: [v1At(v1, params, query)] };
  }
}

export function v1Routes(route: string): readonly string[] {
  return v1Form(route).routes;
}

function readAt(path: string) {
  return declaredAt("GET", new URL(path, "http://localhost").pathname);
}

function capturedAsSent(route: string): boolean {
  if (!isV2(route) || PLANS_ROUTE.test(route)) return true;
  const found = readAt(route)?.route;
  return found?.[2].query.has("as_of") === true && NO_V1_FORM.has(found[1].slice("/api/v2".length));
}

export function capturedAtV1(route: string, context: z.RefinementCtx): readonly string[] {
  if (capturedAsSent(route)) return [route];
  const { routes, unnamed } = v1Form(route);
  const refuse = (why: string) => context.addIssue({ code: "custom", message: `${route} ${why}` });
  if (routes.length === 0 || routes.some((path) => readAt(path) === undefined))
    refuse("has no /api/v1 read to capture at the case's time");
  else if (routes.some((path) => ignoredKeys(path).length > 0))
    refuse(
      `needs ${routes.flatMap(ignoredKeys).join(" and ")}, which the /api/v1 read it is made of ignores`
    );
  else if (unnamed !== undefined)
    refuse(
      `also needs ${unnamed}, which only its answer names; name the /api/v1 reads it is made of`
    );
  return routes;
}

export function overridesAtV1(
  overrides: readonly { readonly path: string }[],
  context: z.RefinementCtx
): void {
  for (const { path } of overrides)
    if (!capturedAsSent(path))
      context.addIssue({
        code: "custom",
        message: `the Dispatch override of ${path} must name the /api/v1 read it replaces`,
      });
}

export function withheldPaths(paths: readonly string[]): string[] {
  return [...new Set(paths.flatMap((path) => (isV2(path) ? [path, ...v1Routes(path)] : [path])))];
}
