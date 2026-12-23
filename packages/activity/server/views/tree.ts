import { z } from "zod";
import { defaultRelatedRoots, defaultRoot, issueKeyPattern } from "../../shared/types";
import { RequestError, type Route } from "../routes";
import type { Store } from "../store";
import { createTree, type IssueRecord } from "../tree";

const issueKey = z.string().trim().toUpperCase().regex(issueKeyPattern);
const scopeSql = await Bun.file(new URL("../sql/tree/scope.sql", import.meta.url)).text();

export async function readTree(store: Store, params: URLSearchParams, signal?: AbortSignal) {
  const root = issueKey.parse(params.get("root") ?? defaultRoot);
  const extras = params.has("related")
    ? params
        .getAll("related")
        .flatMap((value) => value.split(","))
        .filter(Boolean)
        .map((key) => issueKey.parse(key))
    : root === defaultRoot
      ? defaultRelatedRoots
      : [];
  const roots = [...new Set([root, ...extras])];
  if (roots.length > 8) throw new RequestError(400, "Choose no more than eight issue roots.");
  const rows = await store.query<IssueRecord>(
    "tree.scope",
    scopeSql,
    { roots },
    { limit: 2001, signal }
  );
  if (rows.length > 2000)
    throw new RequestError(422, "This scope has more than 2,000 issues. Choose a smaller tree.");
  const missing = roots.find((key) => !rows.some((row) => row.key === key));
  if (missing) throw new RequestError(404, `No issue record found for ${missing}.`);
  const tree = createTree(root, rows, roots.slice(1));
  if (!tree) throw new RequestError(404, `No issue record found for ${root}.`);
  return tree;
}

export const treeRoutes: Route[] = [
  {
    method: "GET",
    path: "/api/tree",
    async handle({ store, url, request }) {
      return Response.json(await readTree(store, url.searchParams, request.signal));
    },
  },
];
