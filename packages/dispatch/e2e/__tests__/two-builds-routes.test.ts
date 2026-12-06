import { describe, expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { fileURLToPath } from "node:url";

import {
  AGENT_ARTIFACT_PATH,
  AGENT_LIVE_PATH,
  AGENT_WORKSPACE_PATH,
  ANSWERS_PATH,
  PERSON_PATH,
} from "../../web/src/features/refs/page-routes";
import { walkRoutes } from "../two-builds-routes";

// The two-builds walk (e2e/two-builds.multiprocess.e2e.ts) asks the other build's process for
// exactly the chunks the routes it visits load, so a page app.tsx adds without a row in
// e2e/two-builds-routes.ts is a page whose chunk a rolling release can fail to serve unseen.
const app = readFileSync(fileURLToPath(new URL("../../web/src/app.tsx", import.meta.url)), "utf8");

/** The path constants app.tsx's router names instead of a literal. */
const pathConstants: Record<string, string> = {
  AGENT_ARTIFACT_PATH,
  AGENT_LIVE_PATH,
  AGENT_WORKSPACE_PATH,
  ANSWERS_PATH,
  PERSON_PATH,
};

/** The page each address builder a redirect of app.tsx sends its reader to lands on. */
const builtPages: Record<string, string> = { buildInboxPath: "InboxPage" };

const lazyPages = [...app.matchAll(/^const (\w+) = lazy\(/gm)].map((match) => match[1]);

function routePath(row: string, literal?: string, constant?: string): string {
  const path = literal ?? (constant === undefined ? undefined : pathConstants[constant]);
  if (path === undefined) {
    throw new Error(`app.tsx's ${row} names a path constant this test does not resolve`);
  }
  return path;
}

const pageRoutes = [
  ...app.matchAll(/<Route element=\{<(\w+) \/>\} path=(?:"([^"]+)"|\{(\w+)\}) \/>/g),
].map(([row, page, literal, constant]) => ({ page, path: routePath(row, literal, constant) }));

// A route that sends an old address on renders the page of the address it sends to, which the
// walk loads as it lands there.
const redirectRoutes = [
  ...app.matchAll(
    /<Route\s+element=\{\s*<Navigate replace to=\{(\w+)\([\s\S]*?\)\} \/>\s*\}\s+path=(?:"([^"]+)"|\{(\w+)\})\s*\/>/g
  ),
].map(([row, builder, literal, constant]) => {
  const page = builder === undefined ? undefined : builtPages[builder];
  if (page === undefined) {
    throw new Error(`app.tsx's ${row} sends its reader to a page this test does not resolve`);
  }
  return { page, path: routePath(row, literal, constant) };
});

const routerRoutes = [...pageRoutes, ...redirectRoutes];

const walked = (route: { page?: string; path: string }) => `${route.page} at ${route.path}`;

describe("the two-builds walk's route list", () => {
  test("app.tsx declares lazy pages, routes and redirects this test can read", () => {
    expect(lazyPages.length).toBeGreaterThan(0);
    expect(pageRoutes.length).toBeGreaterThan(0);
    expect(redirectRoutes.map((route) => route.path).sort()).toEqual(["/answers", "/replies"]);
  });

  test("covers every page app.tsx loads with lazy()", () => {
    const walkedPages = new Set<string>(walkRoutes.map((route) => route.page));
    expect(lazyPages.filter((page) => page !== undefined && !walkedPages.has(page))).toEqual([]);
  });

  test("is exactly app.tsx's router: every route, each with the page it renders", () => {
    expect(walkRoutes.map(walked).sort()).toEqual(routerRoutes.map(walked).sort());
  });
});
