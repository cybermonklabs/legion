import { expect, test } from "bun:test";
import { readdirSync, readFileSync, statSync } from "node:fs";
import { join, resolve } from "node:path";
import type { Selection } from "../shared/contract";
import { apiRoutes } from "../shared/routes";
import { loadFirstReads } from "./first-reads";
import { callerHeader, createHandler } from "./http";
import { loadSurfaceModules } from "./surface-modules";
import { registerSurfaces } from "./surface-registry";

const packageRoot = resolve(import.meta.dir, "..");
const caller = { [callerHeader]: "reader@example.invalid" };
const outputs = new Set(["preview", ".preview-bundle", "dist", "web/dist", ".codegraph"]);

interface Served {
  documented: Record<string, Record<string, unknown>>;
  status: Map<string, number>;
}

async function served(): Promise<Served> {
  const registry = registerSurfaces(await loadSurfaceModules(), () => {
    throw new Error("Reading the route table must not query the store");
  });
  const unused = () => {
    throw new Error("Reading the route table must not start a request");
  };
  const model = registry.openWriter(":memory:");
  try {
    const handle = createHandler(
      [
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
      ],
      { guide: "# Activity API" }
    );
    const get = (path: string) =>
      handle(new Request(new URL(path, "http://localhost"), { headers: caller }));
    const document = await (await get(apiRoutes.openapi)).json();
    const documented = document.paths as Served["documented"];
    const status = new Map<string, number>();
    for (const path of Object.values(apiRoutes))
      if (!(path in documented)) status.set(path, (await get(path)).status);
    return { documented, status };
  } finally {
    model.close();
  }
}

const getPaths = ({ documented, status }: Served) => [
  ...Object.keys(documented).filter((path) => "get" in (documented[path] ?? {})),
  ...[...status].filter(([, code]) => code === 200).map(([path]) => path),
];

test("each route that the handler documents is a path of the routes module", async () => {
  const { documented } = await served();
  const paths = Object.keys(documented);
  expect(paths.length).toBeGreaterThan(20);
  expect(paths.filter((path) => !Object.values<string>(apiRoutes).includes(path))).toEqual([]);
});

test("each path of the routes module is a documented route or a path the handler answers", async () => {
  const { documented, status } = await served();
  const own = [...status.keys()];
  expect(own.length).toBeGreaterThan(0);
  expect([...status].filter(([, code]) => code !== 200)).toEqual([]);
  expect([...Object.keys(documented), ...own].sort()).toEqual(Object.values(apiRoutes).sort());
});

test("every page's first read is a GET route that the handler serves", async () => {
  const paths = getPaths(await served());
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
  for (const page of pages) {
    expect(reads.some((entry) => entry.page === page.path && entry.read !== null)).toBe(true);
  }
  expect(reads.filter(({ read }) => read !== null && !paths.includes(read))).toEqual([]);
});

function filesOfKind(extension: string, directory = "."): string[] {
  return readdirSync(join(packageRoot, directory), { withFileTypes: true }).flatMap((entry) => {
    const path = directory === "." ? entry.name : `${directory}/${entry.name}`;
    const kind = entry.isSymbolicLink() ? statSync(join(packageRoot, path)) : entry;
    if (kind.isDirectory())
      return entry.name === "node_modules" || outputs.has(path) ? [] : filesOfKind(extension, path);
    return path.endsWith(extension) ? [path] : [];
  });
}

function requestedPaths(script: string): string[] {
  const found: string[] = [];
  for (const match of script.matchAll(/\/(?:api|healthz)(?:\/[\w.-]+)*(?![\w/-])/g)) {
    const before = script.slice(0, match.index);
    if (/(?:^|[\s'"=(`])$/.test(before) || /[a-z]+:\/\/[^\s/'"]*$/.test(before))
      found.push(match[0]);
  }
  return found;
}

test("each path that a shell script of the package requests is a GET route that the handler serves", async () => {
  const paths = getPaths(await served());
  const requests = filesOfKind(".sh").flatMap((path) =>
    requestedPaths(readFileSync(join(packageRoot, path), "utf8")).map((request) => ({
      path,
      request,
    }))
  );
  expect([...new Set(requests.map(({ path }) => path))]).toEqual(
    expect.arrayContaining(["deploy/activity-preview.sh", "deploy/activity-preview.test.sh"])
  );
  expect(requests.length).toBeGreaterThan(3);
  expect(requests.filter(({ request }) => !paths.includes(request))).toEqual([]);
});

test("each route path that a Markdown file of the package names is a path of the routes module", () => {
  const named = filesOfKind(".md").flatMap((path) =>
    requestedPaths(readFileSync(join(packageRoot, path), "utf8")).map((request) => ({
      path,
      request,
    }))
  );
  expect([...new Set(named.map(({ path }) => path))]).toEqual(
    expect.arrayContaining(["README.md", "server/agent-guide.md"])
  );
  expect(named.length).toBeGreaterThan(10);
  expect(
    named.filter(({ request }) => !Object.values<string>(apiRoutes).includes(request))
  ).toEqual([]);
});
