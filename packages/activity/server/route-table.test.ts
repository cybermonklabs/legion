import { expect, test } from "bun:test";
import type { Selection } from "../shared/contract";
import { apiRoutes } from "../shared/routes";
import { loadFirstReads } from "./first-reads";
import { loadSurfaceModules } from "./surface-modules";
import { registerSurfaces } from "./surface-registry";

/** The routes that the real server registry registers, each with its method: the read workers'
 * routes and the routes that the service's main process serves. */
async function registeredRoutes(): Promise<{ path: string; method: string }[]> {
  const registry = registerSurfaces(await loadSurfaceModules(), () => {
    throw new Error("Reading the route table must not query the store");
  });
  const unused = () => {
    throw new Error("Reading the route table must not start a request");
  };
  const model = registry.openWriter(":memory:");
  try {
    const routes = [
      ...registry.routes({
        model,
        sources: {
          async *issues() {},
          async *memberships() {},
          async *activity() {},
          async *intervals() {},
          async *markers() {},
          async coverage() {
            return [];
          },
          async transcript() {
            return [];
          },
        },
      }),
      ...registry.mainRoutes({ issueTimelineVisibility: unused, spawnSurface: unused }),
    ];
    return routes.map(({ path, method }) => ({ path, method: method ?? "GET" }));
  } finally {
    model.close();
  }
}

const getPaths = async () =>
  (await registeredRoutes()).filter(({ method }) => method === "GET").map(({ path }) => path);

// Fails if a path of the shared routes module names no route that the server registers (a page,
// test or tool would read a path the server does not serve), or if the server registers a route
// that the module does not name (its path would be written out somewhere else).
test("the shared API paths are the routes that the server registry registers", async () => {
  const registered = [...new Set((await registeredRoutes()).map(({ path }) => path))].sort();
  expect(registered.length).toBeGreaterThan(0);
  // toStrictEqual, not toEqual: toEqual skips an undefined item, and a route that reads its path
  // from a name the module no longer has registers the path undefined.
  expect<string[]>(Object.values(apiRoutes).sort()).toStrictEqual(registered);
});

// Fails if a page reads a path with GET that the server serves with another method, or not at all.
// Each page's first read is built for each kind of scope and window, so every branch of a builder
// that sends a read is checked, with no list of addresses written per page.
test("every page's first read is a GET route of the server registry", async () => {
  const paths = await getPaths();
  const pages = await loadFirstReads();
  expect(pages.length).toBeGreaterThan(0);
  const scopes: Selection["scope"][] = [
    { kind: "all" },
    { kind: "project", project: "DEMO" },
    { kind: "roots", roots: ["DEMO-3"] },
    { kind: "experiments", ids: ["demo-experiment"] },
    { kind: "experiments", ids: ["a", "b"] },
  ];
  const windows: Selection["window"][] = [
    { hours: 24 },
    { hours: 168 },
    { from: "2025-01-01T00:00:00.000Z", to: "2025-01-02T00:00:00.000Z" },
  ];
  const reads = pages.flatMap((page) =>
    scopes.flatMap((scope) =>
      windows.map((window) => ({
        page: page.path,
        read: page.read({ scope, window }, new URLSearchParams())?.path ?? null,
      }))
    )
  );
  // A builder that sent no read for any selection would check nothing.
  for (const page of pages) {
    expect(reads.some((entry) => entry.page === page.path && entry.read !== null)).toBe(true);
  }
  expect(reads.filter(({ read }) => read !== null && !paths.includes(read))).toEqual([]);
});

test("the preview deploy summary probe resolves to a GET entry in the server route table", async () => {
  const script = await Bun.file(new URL("../deploy/activity-preview.sh", import.meta.url)).text();
  const [, summaryUrl] = /^summary_url="([^"\r\n]+)"$/mu.exec(script) ?? [];
  if (!summaryUrl) throw new Error("The preview deploy script has no summary_url assignment");
  const { pathname } = new URL(summaryUrl.replace("$port", "1"));
  expect(await getPaths()).toContain(pathname);
});
