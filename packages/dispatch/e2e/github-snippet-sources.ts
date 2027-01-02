import { createHash, randomBytes } from "node:crypto";
import type { BrowserContext, Locator, Page } from "@playwright/test";

import { createComment, createIssue, createProject, putProjectDefaultRepository } from "./api";
import {
  type FakeGithubPreviewRead,
  type FakeGithubRepo,
  type FakeGithubUser,
  fakeGithubRequests,
  seedFakeGithub,
} from "./fake-github-helpers";
import { linkThroughSettings, readSnippet, type SnippetRead } from "./github-account";
import { type DispatchProcess, dispatchProcesses } from "./harness-processes";
import { sql } from "./psql";
import { expandedComment } from "./reference-surfaces";
import { navigateInApp } from "./sends";
import { expect } from "./test";
import { dispatchOrigin, signInVerified, type VerifiedPerson } from "./verified-identity";

export const SOURCE_PATHS = ["src/first.go", "src/second.go"] as const;

export function goLine(line: number): string {
  return `var line${line} = "line ${line}"`;
}

export function goFile(count: number): string {
  return Array.from({ length: count }, (_, at) => goLine(at + 1)).join("\n");
}

export function linesOf(from: number, to: number): string[] {
  return Array.from({ length: to - from + 1 }, (_, at) => goLine(from + at));
}

export function branchHeadOf(files: Record<string, string> = {}): string {
  return createHash("sha1").update(JSON.stringify(files)).digest("hex");
}

export interface SourceSeed {
  readonly label: string;
  readonly visibility: NonNullable<FakeGithubRepo["visibility"]>;
  readonly installationMissing?: boolean;
  readonly installationEvents?: readonly string[];
  readonly files?: Record<string, string>;
  readonly binaryFiles?: readonly string[];
}

export interface Source {
  readonly repo: string;
  readonly databaseId: number;
  readonly nodeId: string;
  readonly commit: string;
  readonly branchHead: string;
  readonly paths: typeof SOURCE_PATHS;
}

export async function seedSources(seeds: readonly SourceSeed[]): Promise<Source[]> {
  const planned = seeds.map((seed) => ({
    commit: randomBytes(20).toString("hex"),
    repo: `acme/${seed.label}-${randomBytes(4).toString("hex")}`,
    seed,
  }));
  await seedFakeGithub(
    Object.fromEntries(
      planned.map(({ commit, repo, seed }) => [
        repo,
        {
          binary_files: seed.binaryFiles === undefined ? undefined : [...seed.binaryFiles],
          branches: ["main"],
          commits: [commit],
          contents: "read",
          installation_events: seed.installationEvents,
          installation_id: 4900,
          installation_missing: seed.installationMissing,
          source_files: {
            [SOURCE_PATHS[0]]: goFile(30),
            [SOURCE_PATHS[1]]: goFile(30),
            ...seed.files,
          },
          visibility: seed.visibility,
        } satisfies FakeGithubRepo,
      ])
    )
  );
  const ids = (await fakeGithubRequests()).repositories;
  return planned.map(({ commit, repo }) => {
    const id = ids[repo];
    if (id === undefined) throw new Error(`the fake GitHub lists no ids for ${repo}`);
    return {
      branchHead: branchHeadOf(),
      commit,
      databaseId: id.database_id,
      nodeId: id.node_id,
      paths: SOURCE_PATHS,
      repo,
    };
  });
}

let projects = 0;

export async function projectNaming(repo: string, seenBy: "alice" | "everyone"): Promise<string> {
  projects += 1;
  const key = `GH${String(projects).padStart(2, "0")}${randomBytes(2).toString("hex").toUpperCase()}`;
  await createProject({ key, name: `Source ${key}` });
  await putProjectDefaultRepository(key, repo);
  if (seenBy === "alice")
    await sql(`update projects set visibility = 'private' where key = '${key}'`);
  return key;
}

export function blobOf(ref: string, path: string): string {
  return `${ref}/${path}`;
}

export async function readThroughBoth(
  context: BrowserContext,
  repo: string,
  query: { readonly blob: string; readonly from: number; readonly to?: number },
  version: 1 | 2 = 2
): Promise<readonly [SnippetRead, SnippetRead]> {
  const [a, b] = await Promise.all(
    dispatchProcesses.map((target) =>
      readSnippet(context, repo, query, { process: target, version })
    )
  );
  if (a === undefined || b === undefined) throw new Error("two processes answer two reads");
  for (const [target, read] of [
    ["A", a],
    ["B", b],
  ] as const) {
    expect(read.status, `the snippet route on Dispatch ${target}, /api/v${version}`).toBe(200);
  }
  return [a, b];
}

export async function bothLines(
  context: BrowserContext,
  source: Source,
  version: 1 | 2,
  options: { readonly ref?: string; readonly path?: string } = {}
): Promise<readonly [readonly string[] | null, readonly string[] | null]> {
  const blob = blobOf(options.ref ?? source.commit, options.path ?? source.paths[0]);
  const [a, b] = await readThroughBoth(context, source.repo, { blob, from: 10, to: 12 }, version);
  return [a.lines, b.lines];
}

export const tenToTwelve = linesOf(10, 12);

export function withReads(user: FakeGithubUser, repos: readonly string[]): FakeGithubUser {
  return { ...user, repos: Object.fromEntries(repos.map((repo) => [repo, "read" as const])) };
}

export async function previewCounter(
  repo: string
): Promise<{ reads(): Promise<FakeGithubPreviewRead[]> }> {
  const before = (await fakeGithubRequests()).previews.length;
  return {
    reads: async () =>
      (await fakeGithubRequests()).previews.slice(before).filter((read) => read.repo === repo),
  };
}

export function snippetRepository(url: URL): string | null {
  if (url.pathname === "/api/v2/snippets") return url.searchParams.get("repo");
  return /^\/api\/v1\/repositories\/([^/]+\/[^/]+)\/snippet$/.exec(url.pathname)?.[1] ?? null;
}

export async function snippetUpstreams(): Promise<DispatchProcess[]> {
  const response = await fetch(`${dispatchOrigin()}/_proxy/requests`);
  expect(response.status, "GET /_proxy/requests").toBe(200);
  const forwarded = (await response.json()) as { path: string; upstream: DispatchProcess }[];
  return forwarded
    .filter((request) => snippetRepository(new URL(request.path, dispatchOrigin())) !== null)
    .map((request) => request.upstream);
}

export async function resetProxyRequests(): Promise<void> {
  const response = await fetch(`${dispatchOrigin()}/_proxy/reset`, { method: "POST" });
  expect(response.status, "POST /_proxy/reset").toBe(204);
}

export function twentyLinks(source: Source, refOf: (index: number) => string): string[] {
  return Array.from({ length: 20 }, (_, index) => {
    const first = 1 + Math.floor(index / 2);
    return `https://github.com/${source.repo}/blob/${refOf(index)}/${source.paths[index % 2]}#L${first}-L${first + 5}`;
  });
}

export async function drawLinks(
  page: Page,
  project: string,
  hrefs: readonly string[],
  drawn: number | "unchecked" = hrefs.length
) {
  const issue = await createIssue({ force: true, project, title: "GitHub snippets" });
  const comment = await createComment(issue.key, { body: hrefs.join("\n\n") });
  await page.goto(`${dispatchOrigin()}/issues/${issue.key}/conversation`);
  const scope = await expandedComment(page, comment.id);
  if (drawn !== "unchecked")
    await expect(scope.locator("figure[data-github-snippet]")).toHaveCount(drawn);
  return { comment: comment.id, issue: issue.key, scope };
}

export async function readerBrowser(
  page: Page,
  person: VerifiedPerson,
  githubUser?: { readonly id: number; readonly login: string }
): Promise<BrowserContext> {
  const context = await page.context().browser()?.newContext({ baseURL: dispatchOrigin() });
  if (context === undefined) throw new Error("no browser for a reader of its own");
  await signInVerified(context, person);
  if (githubUser !== undefined) {
    const settings = await context.newPage();
    await linkThroughSettings(settings, githubUser);
    await settings.close();
  }
  return context;
}

export async function watchDrawnSnippets(page: Page): Promise<() => Promise<string[]>> {
  await page.addInitScript(() => {
    const seen: string[] = [];
    (window as unknown as { __drawnSnippets: string[] }).__drawnSnippets = seen;
    const record = (root: ParentNode) => {
      for (const figure of root.querySelectorAll("figure[data-github-snippet]")) {
        const href = figure.querySelector("figcaption a")?.getAttribute("href");
        if (href && !seen.includes(href)) seen.push(href);
      }
    };
    new MutationObserver(() => record(document)).observe(document, {
      childList: true,
      subtree: true,
    });
  });
  return () =>
    page.evaluate(() => [
      ...((window as unknown as { __drawnSnippets?: string[] }).__drawnSnippets ?? []),
    ]);
}

export function snippetRequests(page: Page, repo: string): string[] {
  const asked: string[] = [];
  page.on("request", (request) => {
    const url = new URL(request.url());
    if (snippetRepository(url) === repo) asked.push(url.search);
  });
  return asked;
}

export interface SnippetAnswer {
  readonly key: string;
  readonly status: number;
  readonly body: unknown;
}

export function queryKey(blob: string, from: string, to: string): string {
  return `${blob}#${from}-${to}`;
}

export async function snippetAnswers(page: Page, repo?: string): Promise<SnippetAnswer[]> {
  const answers: SnippetAnswer[] = [];
  await page.route(
    (url) => {
      const asked = snippetRepository(url);
      return asked !== null && (repo === undefined || asked === repo);
    },
    async (route) => {
      const request = route.request();
      if (
        request.resourceType() !== "fetch" ||
        new URL(request.url()).origin !== new URL(page.url()).origin
      ) {
        throw new Error(`not a same-origin fetch: ${request.resourceType()} ${request.url()}`);
      }
      const headers = {
        ...Object.fromEntries(
          Object.entries(await request.allHeaders()).filter(([name]) => name !== "cookie")
        ),
        "sec-fetch-dest": "empty",
        "sec-fetch-mode": "cors",
        "sec-fetch-site": "same-origin",
      };
      const response = await route.fetch({ headers }).catch((error: unknown) => {
        if (page.isClosed()) return null;
        throw error;
      });
      if (response === null) return;
      const query = new URL(request.url()).searchParams;
      const key = queryKey(query.get("blob") ?? "", query.get("from") ?? "", query.get("to") ?? "");
      const body: unknown = await response.json();
      const given = await route.fulfill({ response }).then(
        () => true,
        (error: unknown) => {
          if (page.isClosed()) return false;
          throw error;
        }
      );
      if (given) answers.push({ body, key, status: response.status() });
    }
  );
  return answers;
}

export async function redrawComment(
  page: Page,
  drawn: { readonly comment: string; readonly issue: string }
): Promise<Locator> {
  await navigateInApp(page, "/settings");
  await expect(page.getByRole("heading", { level: 1, name: "Settings" })).toBeVisible();
  await expect(page.locator("figure[data-github-snippet]")).toHaveCount(0);
  await navigateInApp(page, `/issues/${drawn.issue}/conversation`);
  return expandedComment(page, drawn.comment);
}

export async function watchSnippetAnswers(context: BrowserContext): Promise<void> {
  await context.addInitScript(() => {
    const answers = { handled: 0, received: 0, settled: 0, started: 0 };
    (window as unknown as { __snippetAnswers: typeof answers }).__snippetAnswers = answers;
    const readHeader = "x-e2e-snippet-read";
    const fetch = window.fetch;
    const watched = async (input: RequestInfo | URL, init?: RequestInit) => {
      const { pathname } = new URL(
        input instanceof Request ? input.url : String(input),
        location.href
      );
      if (pathname !== "/api/v2/snippets") return fetch(input, init);
      answers.started += 1;
      let response: Response;
      try {
        response = await fetch(input, init);
      } finally {
        answers.settled += 1;
      }
      if (!response.ok) return response;
      answers.received += 1;
      const headers = new Headers(response.headers);
      headers.set(readHeader, pathname);
      return new Response(response.body, {
        headers,
        status: response.status,
        statusText: response.statusText,
      });
    };
    window.fetch = watched as typeof window.fetch;
    const json = Response.prototype.json;
    Response.prototype.json = function (this: Response) {
      const body = json.call(this);
      if (this.headers.has(readHeader)) {
        body.then(
          () => {
            const { port1, port2 } = new MessageChannel();
            port1.onmessage = () => {
              answers.handled += 1;
              port1.close();
            };
            port2.postMessage(null);
          },
          () => {}
        );
      }
      return body;
    };
  });
}

export async function snippetAnswersHandled(page: Page): Promise<void> {
  await expect
    .poll(
      () =>
        page.evaluate(() => {
          const { handled, received, settled, started } = (
            window as unknown as {
              __snippetAnswers: {
                handled: number;
                received: number;
                settled: number;
                started: number;
              };
            }
          ).__snippetAnswers;
          return settled === started && handled >= received;
        }),
      "every snippet read of the page settled and each answer handled"
    )
    .toBe(true);
}
