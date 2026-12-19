/** The GitHub source repositories the snippet rows of the verified OIDC two-process profile read
 *  (`e2e/github-line-snippets.e2e.ts`, `e2e/github-snippet-cache.multiprocess.e2e.ts`): each a
 *  cold repository of its own at the fake GitHub, with a commit of its own and two numbered Go
 *  files, named by a Dispatch project of its own, so no file, decision or proof another row or
 *  another API version made answers it; and the reads those rows make of them through the snippet
 *  route of each process and through a drawn page. */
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
import { navigateInApp } from "./navigate";
import { sql } from "./psql";
import { expandedComment } from "./reference-surfaces";
import { expect } from "./test";
import { dispatchOrigin, signInVerified, type VerifiedPerson } from "./verified-identity";

/** The two files every source holds, thirty numbered Go lines each. */
export const SOURCE_PATHS = ["src/first.go", "src/second.go"] as const;

export function goLine(line: number): string {
  return `var line${line} = "line ${line}"`;
}

export function goFile(count: number): string {
  return Array.from({ length: count }, (_, at) => goLine(at + 1)).join("\n");
}

/** The numbered lines `from` to `to`, as a snippet of a source file draws them. */
export function linesOf(from: number, to: number): string[] {
  return Array.from({ length: to - from + 1 }, (_, at) => goLine(from + at));
}

/** The commit the fake GitHub's branches of a repository name: the sha1 of its architecture files
 *  (`commitFor` in e2e/fake-github.ts), `{}` for a repository that holds none. A row that changes
 *  those files moves every branch to another commit. */
export function branchHeadOf(files: Record<string, string> = {}): string {
  return createHash("sha1").update(JSON.stringify(files)).digest("hex");
}

/** What a row asks of one source: its GitHub visibility (`omit` answers no visibility field,
 *  `null` a null one), whether the App is installed on it, the events its installation sends, and
 *  files beside or in place of the two numbered ones. */
export interface SourceSeed {
  readonly label: string;
  readonly visibility: NonNullable<FakeGithubRepo["visibility"]>;
  readonly installationMissing?: boolean;
  readonly installationEvents?: readonly string[];
  readonly files?: Record<string, string>;
  readonly binaryFiles?: readonly string[];
}

/** One seeded source: its full name, its numeric and node ids as the fake GitHub gives them, the
 *  commit each row's links pin, the commit `main` names, and its two numbered files. */
export interface Source {
  readonly repo: string;
  readonly databaseId: number;
  readonly nodeId: string;
  readonly commit: string;
  readonly branchHead: string;
  readonly paths: typeof SOURCE_PATHS;
}

/** Replaces the fake GitHub's repositories with one cold source for each seed, every one the App
 *  can read (but one seeded as not installed on), and answers them in order. The fake's preview
 *  and snippet counts start over. */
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

/** A Dispatch project whose default repository is `repo`, the project filter every snippet read
 *  passes before any GitHub authority is asked: seen by Alice alone (its creator, the project
 *  private), or by every signed-in person. Answers its key. */
export async function projectNaming(repo: string, seenBy: "alice" | "everyone"): Promise<string> {
  projects += 1;
  const key = `GH${String(projects).padStart(2, "0")}${randomBytes(2).toString("hex").toUpperCase()}`;
  await createProject({ key, name: `Source ${key}` });
  await putProjectDefaultRepository(key, repo);
  if (seenBy === "alice")
    await sql(`update projects set visibility = 'private' where key = '${key}'`);
  return key;
}

/** The blob of `path` at `ref`, as a snippet query names it. */
export function blobOf(ref: string, path: string): string {
  return `${ref}/${path}`;
}

/** The snippet route's answer to `context` through each process, pinned, at the same moment:
 *  `[A's, B's]`. */
export async function readThroughBoth(
  context: BrowserContext,
  repo: string,
  query: { readonly blob: string; readonly from: number; readonly to?: number },
  version: 1 | 2 = 1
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

/** The lines both processes answer `context` for lines 10 to 12 of `path` at `ref`. */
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

/** `user`, with read authority at GitHub over each repository of `repos` and over nothing else. */
export function withReads(user: FakeGithubUser, repos: readonly string[]): FakeGithubUser {
  return { ...user, repos: Object.fromEntries(repos.map((repo) => [repo, "read" as const])) };
}

/** The preview reads of `repo` the fake GitHub answered from now on: call `since` before the
 *  reads a row counts, then `reads()` for those made after it. File, visibility and proof reads
 *  count together, as the request budget counts them. */
export async function previewCounter(
  repo: string
): Promise<{ reads(): Promise<FakeGithubPreviewRead[]> }> {
  const before = (await fakeGithubRequests()).previews.length;
  return {
    reads: async () =>
      (await fakeGithubRequests()).previews.slice(before).filter((read) => read.repo === repo),
  };
}

/** The upstream process each snippet request the round-robin proxy forwarded since its last reset
 *  went to (`GET /_proxy/requests`, e2e/round-robin-proxy.ts). */
export async function snippetUpstreams(): Promise<DispatchProcess[]> {
  const response = await fetch(`${dispatchOrigin()}/_proxy/requests`);
  expect(response.status, "GET /_proxy/requests").toBe(200);
  const forwarded = (await response.json()) as { path: string; upstream: DispatchProcess }[];
  return forwarded
    .filter((request) => /^\/api\/v[12]\/repositories\/[^/]+\/[^/]+\/snippet\?/.test(request.path))
    .map((request) => request.upstream);
}

/** Starts the proxy's request list over (`POST /_proxy/reset`), so `snippetUpstreams` names only
 *  what follows. */
export async function resetProxyRequests(): Promise<void> {
  const response = await fetch(`${dispatchOrigin()}/_proxy/reset`, { method: "POST" });
  expect(response.status, "POST /_proxy/reset").toBe(204);
}

/** The twenty line links of a comment: link `index` to `paths[index % 2]` at `refOf(index)`, each
 *  its own range, so no two links send one query. */
export function twentyLinks(source: Source, refOf: (index: number) => string): string[] {
  return Array.from({ length: 20 }, (_, index) => {
    const first = 1 + Math.floor(index / 2);
    return `https://github.com/${source.repo}/blob/${refOf(index)}/${source.paths[index % 2]}#L${first}-L${first + 5}`;
  });
}

/** Writes `hrefs`, each alone in its paragraph, as a comment on an issue of `project` of its own,
 *  then opens it in `page` through the proxy, unpinned, and waits until `drawn` snippets are
 *  drawn (all of them, unless a row says fewer; `unchecked` for a row that reads what the page
 *  asked rather than what it drew). The page sends its reads at once, so the proxy spreads them
 *  over both processes concurrently. Answers the comment's scope. */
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

/** A browser of its own for `person`, signed in through a fresh verified sign-in, and its GitHub
 *  account linked to `githubUser` through Settings when one is given. */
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

/** Every GitHub line link `page` draws as a snippet from its next navigation on, in the order each
 *  figure appears, by the href its header links to: a MutationObserver installed before any of the
 *  page's scripts, so a figure the page draws and removes again is recorded as surely as one that
 *  stays. Answers the reader of the list. */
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

/** Every snippet request `page` sends for `repo` from now on: the blobs and ranges it asked. */
export function snippetRequests(page: Page, repo: string): string[] {
  const asked: string[] = [];
  page.on("request", (request) => {
    const url = new URL(request.url());
    if (url.pathname.endsWith(`/repositories/${repo}/snippet`)) asked.push(url.search);
  });
  return asked;
}

/** One answer of the snippet route: the whole query it answered (`queryKey`), its status and its
 *  body. */
export interface SnippetAnswer {
  readonly key: string;
  readonly status: number;
  readonly body: unknown;
}

/** A snippet query as the route reads it: the blob, the first line, and the last, "" for a link
 *  to one line, which sends none. A link at a commit, one to one line and one past the file's end
 *  send one blob, so only the whole query tells their answers apart. */
export function queryKey(blob: string, from: string, to: string): string {
  return `${blob}#${from}-${to}`;
}

/** Every answer the snippet route gives `page` from now on, of `repo` when one is named, in the
 *  order the page is given each. Each read goes through the test, which keeps its answer: the page
 *  reads an answer's body as a stream (`watchBody`, web/src/api/client.ts), and the route answers
 *  `Cache-Control: private, no-store`. For such an answer, which no cache keeps, Chromium can
 *  report the read as ended early (`net::ERR_ABORTED`) once the page has its whole body, when the
 *  body's end reaches the page apart from its headers, and keep none of it, so a response
 *  listener's `json()` fails with "No data found for resource with given identifier". The read
 *  carries the page read's headers and the context's cookies. A read whose page has closed is not
 *  an answer. */
export async function snippetAnswers(page: Page, repo?: string): Promise<SnippetAnswer[]> {
  const answers: SnippetAnswer[] = [];
  await page.route(
    (url) =>
      /\/api\/v[12]\/repositories\/[^/]+\/[^/]+\/snippet$/.test(url.pathname) &&
      (repo === undefined || url.pathname.endsWith(`/repositories/${repo}/snippet`)),
    async (route) => {
      const request = route.request();
      if (
        request.resourceType() !== "fetch" ||
        new URL(request.url()).origin !== new URL(page.url()).origin
      ) {
        throw new Error(`not a same-origin fetch: ${request.resourceType()} ${request.url()}`);
      }
      // Chromium adds the fetch metadata after the route pauses the read, so a routed read
      // sends the values Chromium gives a same-origin fetch().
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

/** Leaves `drawn`'s conversation for Settings and comes back, then expands its comment's card: a
 *  new mount of the card's links. Until Settings is drawn, the conversation can stay in the page,
 *  hidden under a loading page with what it drew before; once it has gone, it comes back with
 *  every card collapsed, and a collapsed card's preview asks for no snippet. */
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

/** The record `snippetAnswersHandled` reads, kept by each page of `context` from its next
 *  navigation on, before the page's own scripts run. A wrapper of `fetch` counts each snippet
 *  read as it starts and as it settles, and names a successful read in a header of its answer:
 *  the client reads a copy of the response, with its headers and an empty `url` (`watchBody`,
 *  web/src/api/client.ts). A wrapper of `Response.json` counts an answer that names a read once
 *  a task queued as its JSON is read has run. */
export async function watchSnippetAnswers(context: BrowserContext): Promise<void> {
  await context.addInitScript(() => {
    const answers = { handled: 0, received: 0, settled: 0, started: 0 };
    (window as unknown as { __snippetAnswers: typeof answers }).__snippetAnswers = answers;
    const snippetRoute = /^\/api\/v[12]\/repositories\/[^/]+\/[^/]+\/snippet$/;
    const readHeader = "x-e2e-snippet-read";
    const fetch = window.fetch;
    const watched = async (input: RequestInfo | URL, init?: RequestInit) => {
      const { pathname } = new URL(
        input instanceof Request ? input.url : String(input),
        location.href
      );
      if (!snippetRoute.test(pathname)) return fetch(input, init);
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

/** Waits until every snippet read `page` started has settled and the page has handled every
 *  answer it received (`watchSnippetAnswers`). The page handles an answer in microtasks alone,
 *  which all run before the task that counts it, so by then the page has drawn, or left plain,
 *  what each answer names. Call it once the reads it waits for have started. */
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
