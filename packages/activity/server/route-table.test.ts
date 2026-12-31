import { expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { join, posix } from "node:path";
import ts from "typescript";
import type { Selection } from "../shared/contract";
import { everyFile, kindOf, root } from "../shared/package-files.fixture";
import { routePaths } from "../shared/route-paths.fixture";
import { apiRoutes, timelineDetailRoutes } from "../shared/routes";
import { loadFirstReads } from "./first-reads";
import { callerHeader, createHandler } from "./http";
import { loadSurfaceModules } from "./surface-modules";
import { registerSurfaces } from "./surface-registry";

const caller = { [callerHeader]: "reader@example.invalid" };
const undocumented = new Map<string, string>([
  [apiRoutes.guide, "the agent guide is Markdown that points to the OpenAPI document"],
  [apiRoutes.openapi, "the OpenAPI document cannot list itself"],
  [
    apiRoutes.health,
    "the readiness probe answers before the caller check, for the service manager",
  ],
]);

interface Answer {
  method: string;
  path: string;
  status: number;
  body: string;
}

interface Served {
  documented: Record<string, Record<string, unknown>>;
  status: Map<string, number>;
  answers: Answer[];
  unknown: Answer;
}

async function readTable(): Promise<Served> {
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
    const answer = async (path: string, method = "GET"): Promise<Answer> => {
      const response = await handle(
        new Request(new URL(path, "http://localhost"), { method, headers: caller })
      );
      return { method, path, status: response.status, body: await response.text() };
    };
    const documented = JSON.parse((await answer(apiRoutes.openapi)).body)
      .paths as Served["documented"];
    const unknown = await answer("/api/no-such-route");
    const answers: Answer[] = [];
    for (const [path, operations] of Object.entries(documented))
      for (const method of Object.keys(operations))
        answers.push(await answer(path, method.toUpperCase()));
    const status = new Map<string, number>();
    for (const path of Object.values(apiRoutes))
      if (!(path in documented)) status.set(path, (await answer(path)).status);
    return { documented, status, answers, unknown };
  } finally {
    model.close();
  }
}

let table: Promise<Served> | undefined;
const served = () => (table ??= readTable());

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

test("each documented route answers its own method with something other than the answer to a path that does not exist", async () => {
  const { answers, unknown } = await served();
  expect(unknown.status).toBe(404);
  expect(JSON.parse(unknown.body)).toMatchObject({ error: { code: "not_found" } });
  expect(answers.length).toBeGreaterThan(20);
  expect(
    answers
      .filter(({ status, body }) => status === unknown.status && body === unknown.body)
      .map(({ method, path }) => `${method} ${path} answers that the path does not exist`)
  ).toEqual([]);
});

test("each path of the routes module is a documented route or one of the listed paths that the handler answers outside OpenAPI", async () => {
  const { documented, status } = await served();
  expect([
    ...[...status.keys()]
      .filter((path) => !undocumented.has(path))
      .map((path) => `${path} is a path of the routes module that OpenAPI does not document`),
    ...[...undocumented.keys()]
      .filter((path) => !status.has(path))
      .map((path) => `${path} is listed as answered outside OpenAPI, but OpenAPI documents it`),
  ]).toEqual([]);
  expect([...status].filter(([, code]) => code !== 200)).toEqual([]);
  expect([...Object.keys(documented), ...status.keys()].sort()).toEqual(
    Object.values(apiRoutes).sort()
  );
});

test("the Timeline detail group is each documented route directly under the Timeline route", async () => {
  const { documented } = await served();
  const under = Object.keys(documented).filter(
    (path) => posix.dirname(path) === apiRoutes.timeline
  );
  expect(under.length).toBeGreaterThan(5);
  expect(under.sort()).toEqual([...timelineDetailRoutes].sort());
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

const sourceFile = /\.[cm]?[jt]sx?$/;
const readsRoutes = (file: string) => !sourceFile.test(file);

function strings(value: unknown, found: string[]): string[] {
  if (typeof value === "string") found.push(value);
  else if (typeof value === "object" && value !== null)
    for (const [key, item] of Object.entries(value)) {
      found.push(key);
      strings(item, found);
    }
  return found;
}

// tsc and Bun read tsconfig and jsconfig files with comments and trailing commas.
const configFile = /(?:^|\/)[jt]sconfig(?:\.[^/]*)?\.json$/;

/** A JSON or TOML file as its reader decodes it. A file that cannot be decoded is named. */
function decoded(file: string, text: string): unknown {
  try {
    if (configFile.test(file)) {
      const { config, error } = ts.parseConfigFileTextToJson(file, text);
      if (error !== undefined)
        throw new Error(ts.flattenDiagnosticMessageText(error.messageText, "\n"));
      return config;
    }
    if (file.endsWith(".json")) return JSON.parse(text);
    if (file.endsWith(".toml")) return Bun.TOML.parse(text);
    return undefined;
  } catch (error) {
    throw new Error(
      `${file} cannot be decoded: ${error instanceof Error ? error.message : String(error)}`
    );
  }
}

function namedPaths(file: string, text: string): string[] {
  // The text and each decoded string, a line each: the finder looks back only within a line.
  return [...new Set(routePaths(strings(decoded(file, text), [text]).join("\n")))];
}

function requests(file: string, text: string): { by: string; path: string }[] {
  if (file.endsWith(".sh"))
    return [...new Set(routePaths(text))].map((path) => ({ by: file, path }));
  if (posix.basename(file) !== "package.json") return [];
  const { scripts = {} } = decoded(file, text) as { scripts?: Record<string, string> };
  return Object.entries(scripts).flatMap(([name, command]) =>
    [...new Set(routePaths(command))].map((path) => ({ by: `${file} script ${name}`, path }))
  );
}

interface Table {
  routes: string[];
  gets: string[];
}

interface Named {
  file: string;
  text: string;
  paths: string[];
}

const findings = ({ file, text, paths }: Named, { routes, gets }: Table) => [
  ...paths
    .filter((path) => !routes.includes(path))
    .map((path) => `${file} names ${path}, which is not a path of the routes module`),
  ...requests(file, text)
    .filter(({ path }) => !gets.includes(path))
    .map(({ by, path }) => `${by} requests ${path}, which is not a GET route the handler serves`),
];

test("each route path that a file of the package other than TypeScript or JavaScript names is a path of the routes module, and each path that a shell script or a package.json script requests is a GET route the handler serves", async () => {
  const table = { routes: Object.values<string>(apiRoutes), gets: getPaths(await served()) };
  const read = everyFile()
    .filter(readsRoutes)
    .map((file): Named => {
      const text = readFileSync(join(root, file), "utf8");
      return { file, text, paths: namedPaths(file, text) };
    });
  expect(read.map(({ file }) => file)).toEqual(
    expect.arrayContaining([
      "bunfig.toml",
      "package.json",
      "server/sources/testdata/recorded-sql.json",
      "web/index.html",
    ])
  );
  expect([...new Set(read.map(({ file }) => kindOf(file)))]).toEqual(
    expect.arrayContaining([".html", ".json", ".md", ".service", ".sh", ".toml"])
  );
  const naming = read.filter(({ paths }) => paths.length > 0).map(({ file }) => file);
  expect(naming).toEqual(
    expect.arrayContaining([
      "README.md",
      "server/agent-guide.md",
      "deploy/activity-preview.sh",
      "deploy/activity-preview.test.sh",
    ])
  );
  expect(naming.length).toBeGreaterThan(5);
  expect(read.flatMap(({ paths }) => paths).length).toBeGreaterThan(10);
  expect(read.flatMap((named) => findings(named, table))).toEqual([]);
});

test("a TOML, JSON or HTML file is read for route paths, with JSON and TOML strings decoded, and a package.json script must request a GET route as a shell script must", async () => {
  const servedTable = await served();
  const table = { routes: Object.values<string>(apiRoutes), gets: getPaths(servedTable) };
  const [post] = Object.keys(servedTable.documented).filter((path) => !table.gets.includes(path));
  expect(post).toBeDefined();
  const miss = `${apiRoutes.timeline}x`;
  const copy = apiRoutes.timelineSummary;
  const check = (forms: [string, string][]) =>
    forms.map(([file, text]) =>
      readsRoutes(file) ? findings({ file, text, paths: namedPaths(file, text) }, table) : []
    );
  const names = (file: string) => `${file} names ${miss}, which is not a path of the routes module`;
  const requested = (script: string, path: string | undefined) =>
    `package.json script ${script} requests ${path}, which is not a GET route the handler serves`;
  const found: [string, string][] = [
    ["probe.toml", `[probe]\nurl = "http://localhost:8790${miss}"\n`],
    ["bunfig.toml", `[probe]\ncommand = "curl -sf \\"$ORIGIN${miss}\\""\n`],
    ["web/probe.html", `<a href="${miss}">probe</a>\n`],
    ["server/testdata/probe.json", `{ "url": "${miss.replaceAll("/", "\\/")}" }\n`],
    [
      "package.json",
      JSON.stringify({ scripts: { probe: `curl -sf http://localhost:8790${miss}` } }),
    ],
    ["package.json", JSON.stringify({ scripts: { cancel: `curl -sf "$ORIGIN${post}"` } })],
  ];
  expect(check(found)).toEqual([
    [names("probe.toml")],
    [names("bunfig.toml")],
    [names("web/probe.html")],
    [names("server/testdata/probe.json")],
    [names("package.json"), requested("probe", miss)],
    [requested("cancel", post)],
  ]);
  const quiet: [string, string][] = [
    ["probe.toml", `[probe]\nurl = "${copy}"\n`],
    ["web/probe.html", `<script>fetch("${copy}")</script>\n`],
    [
      "package.json",
      JSON.stringify({
        description: `Writes with POST ${post}`,
        scripts: { probe: `curl -sf http://localhost:8790${copy}` },
      }),
    ],
    [
      "server/testdata/probe.json",
      JSON.stringify({
        sql: "SELECT path FROM pages WHERE path LIKE '/apiary%'",
        file: "/home/reader/api/notes.md",
        prefix: "/api/",
        template: "/api/{name}",
      }),
    ],
  ];
  expect(check(quiet)).toEqual(quiet.map(() => []));
});

test("a tsconfig file is decoded as tsc decodes it, with comments and a trailing comma, and a file that cannot be decoded is named", async () => {
  const table = { routes: Object.values<string>(apiRoutes), gets: getPaths(await served()) };
  const config = (path: string) =>
    [
      "{",
      "  // Bun and tsc read comments here.",
      '  "compilerOptions": { "strict": true, /* "noEmit": true */ },',
      `  "include": ["${path.replaceAll("/", "\\/")}"],`,
      "}",
    ].join("\n");
  const miss = `${apiRoutes.timeline}x`;
  const read = (file: string, text: string) =>
    findings({ file, text, paths: namedPaths(file, text) }, table);
  expect(read("tsconfig.json", config(miss))).toEqual([
    `tsconfig.json names ${miss}, which is not a path of the routes module`,
  ]);
  expect(read("web/tsconfig.build.json", config(apiRoutes.timelineSummary))).toEqual([]);
  expect(() => read("tsconfig.json", '{ "include": [ }')).toThrow(
    "tsconfig.json cannot be decoded: "
  );
  expect(() => read("server/testdata/probe.json", config(miss))).toThrow(
    "server/testdata/probe.json cannot be decoded: "
  );
  expect(() => read("probe.toml", "[probe\n")).toThrow("probe.toml cannot be decoded: ");
});

test("a path is found before /{, /: or a final slash, and after host:port or %s, but not in a word or as the bare /api/ prefix, and a link target keeps its full stops", () => {
  const { timeline } = apiRoutes;
  const found = [
    `Read ${timeline}/{issue} for an issue.`,
    `Read ${timeline}/:id for one.`,
    `Read ${timeline}/ for all, or [it](${timeline}/).`,
    `Open localhost:8080${timeline} or 127.0.0.1:8790${timeline}.`,
    `curl "$(printf '%s${timeline}' "$ACTIVITY_URL")"`,
  ];
  expect(found.map(routePaths)).toEqual([
    [timeline],
    [timeline],
    [timeline, timeline],
    [timeline, timeline],
    [timeline],
  ]);
  const quiet = [
    "Every route lives under /api/ on the server.",
    "A route such as /api/{name} has a name.",
    `word${timeline} or ${timeline}/./x`,
    `localhost${timeline}x or %d${timeline}`,
  ];
  expect(quiet.map(routePaths)).toEqual([[], [], [], []]);
  const targets = [
    `[it](${timeline}.) and [it](http://localhost:8790${timeline}..)`,
    `<http://localhost:8790${timeline}.> and <a href="${timeline}.">it</a>`,
    `Read ${timeline}. (Read ${timeline}.) [it](${timeline}).`,
  ];
  expect(targets.map(routePaths)).toEqual([
    [`${timeline}.`, `${timeline}..`],
    [`${timeline}.`, `${timeline}.`],
    [timeline, timeline, timeline],
  ]);
});
