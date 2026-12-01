/**
 * The unit suite's network, enabled by the preload (`setup.ts`), which imports this module after
 * `register-dom.ts` and never before it.
 *
 * A unit test has no Dispatch, so every request it makes is answered by something the test set up
 * or it fails that test, reads included: MSW resolves each request against the handlers this file
 * and each test file install, and a request no handler answers is recorded with its method and
 * path and the request itself is errored. The preload fails the test with what was recorded
 * (`requestsThatReachedNetwork`), so a read the page swallowed in a `catch` is reported all the
 * same, and one a retry makes after the file's last test is reported there too.
 *
 * Most of the suite answers a level above this one, at the api-client method
 * (`spyOn(api, "issue")`) or at the request identity `send-answers.ts` and `keyed-attempt.ts`
 * carry; MSW sits below both, so for those calls there is no request for it to see. What this
 * answers is what reaches `fetch` or `XMLHttpRequest`: the page's own reads of the routes a test
 * did not spy.
 *
 * Both transports are answered. `fetch` carries every request but one; an upload goes through
 * `XMLHttpRequest` for its progress events (`api/client.ts`, `xhrUpload`), and happy-dom's
 * `XMLHttpRequest` does not go through `globalThis.fetch`, so the two are intercepted apart. The
 * `/web` interceptors are the ones that reach this runtime: the default export of each is the
 * node build, which intercepts neither `fetch` nor `XMLHttpRequest` here.
 */

import { FetchInterceptor } from "@mswjs/interceptors/fetch/web";
import { XMLHttpRequestInterceptor } from "@mswjs/interceptors/XMLHttpRequest/web";
import { type HttpResponseResolver, http, type RequestHandler } from "msw";
import { defineNetwork, InterceptorSource } from "msw/experimental";
import type { Result } from "../api/paths";
import { TEST_ORIGIN } from "./register-dom";

/** Every request a test let reach the network since the last report, each `<METHOD> <path>`. */
const reached: string[] = [];

/**
 * Every request that reached the network since this was last called, and forgets them: the
 * preload's `afterEach` fails the test with them, so a request still retrying after a file's last
 * test is reported rather than lost with the test runner's exit.
 */
export function requestsThatReachedNetwork(): string[] {
  return reached.splice(0);
}

/** A list route's page holding no row, as `/api/v2` answers one: its envelope at the route's
 *  default limit. A test's own Dispatch answers it where a read must see a list with no member. */
export const emptyPage = { items: [], limit: 50, offset: 0, total: 0 };

/** The answer to a read of an owner's documents at a `slug`: an empty page. */
const noDocumentAtTheSlug: HttpResponseResolver = ({ request }) =>
  new URL(request.url).searchParams.has("slug") ? Response.json(emptyPage) : undefined;

/**
 * The routes the application shell reads on every rendered page, answered with the API's empty
 * shape so that a page under test renders its loaded-empty state rather than its error state. A
 * test that asserts one of these answers spies the `api` method that fetches it, and such a test
 * never reaches a handler. Every other route is answered by the file that needs it
 * (`answerRequests`).
 */
const shellHandlers: RequestHandler[] = [
  // No identity, which is what a page with no `api.whoami` spy showed before MSW: the read failed
  // and the shell rendered signed out. This is Dispatch's own answer for a visitor it does not
  // know, status and code both.
  http.get("/auth/whoami", () =>
    Response.json({ code: "NO_IDENTITY", error: "no identity" }, { status: 401 })
  ),
  // Settings reads the scopes Dispatch says the signed-in person's own credential holds, and offers
  // the Set P0 box only where they name p0 (`features/settings/AgentTokensSection.tsx`), so every
  // test that renders Settings makes this read without being about scopes. The answer is the
  // server's own for a person at a browser, who holds every scope of a person's own credential,
  // p0 among them. A test about another answer - a build before p0, a read still out, a failed
  // read - answers this route itself.
  http.get("/api/v2/me", () =>
    Response.json({
      cut: null,
      kind: "user",
      person: "alice",
      project: null,
      project_scope: null,
      scopes: ["person", "approve", "p0"],
      service: null,
      session: null,
      sign_in_required: false,
    } satisfies Result<"/api/v2/me", "get">)
  ),
  http.get("/api/v2/agents", () =>
    Response.json(emptyPage satisfies Result<"/api/v2/agents", "get">)
  ),
  // The sidebar reads the project list wherever it is drawn - on a wide viewport with the sidebar
  // shown, or in the compact navigation drawer while it is open - with no `enabled` guard
  // (`features/sidebar/Sidebar.tsx:91`, drawn by `app.tsx:375`). The issue header reads the same
  // `projectsQuery` key for every root issue, to learn which design steps are gated
  // (`features/issue/IssueHeader.tsx:292`, `enabled: issue.parent === null`), and that is the
  // reader this answer exists for: without it, 36 rows of pages carrying the header fail on an
  // unanswered read, none of them about projects. `CreateIssueDialog`, `ProjectPage`, the
  // palette's project mode and three settings sections (`ArchitectureSourcesSection.tsx:52`,
  // `ProjectsSection.tsx:42`, `SettingsPage.tsx:75`) read it too. An empty list is a project with
  // no gate, which is what a page with no `api.listProjects` spy drew before, and every row that
  // asserts on project content spies that method above MSW.
  http.get("/api/v2/projects", () =>
    Response.json(emptyPage satisfies Result<"/api/v2/projects", "get">)
  ),
  // The Settings page's daemon section reads every project's Legion daemon with no `enabled` guard
  // beyond the project being known (`useLegionDaemons`), so the read happens wherever that section
  // is drawn. `null` is a project that names no daemon, not a failure (`legionDaemonQuery`'s own
  // doc), and that is what the page drew before MSW: an empty daemon list. Every row that asserts
  // on a daemon spies `api.getLegionDaemon` above MSW and never reaches this.
  http.get("/api/v2/projects/:key/legion/daemon", () =>
    Response.json(null satisfies Result<"/api/v2/projects/{key}/legion/daemon", "get">)
  ),
  http.get("/api/v2/me/threads", () =>
    Response.json({
      ...emptyPage,
      as_of: "2026-09-01T00:00:00Z",
    } satisfies Result<"/api/v2/me/threads", "get">)
  ),
  http.get("/api/v2/credential-requests", () =>
    Response.json(emptyPage satisfies Result<"/api/v2/credential-requests", "get">)
  ),
  // The person's marks, of every kind the page reads them by (`?kind=agent`, `?kind=issue`).
  http.get("/api/v2/me/marks", () =>
    Response.json(emptyPage satisfies Result<"/api/v2/me/marks", "get">)
  ),
  // The base an upload names: before it posts a markdown file, the Upload control reads the
  // token of the document the owner already holds under that name, the owner's list at that slug
  // with its text (`features/artifacts/ArtifactUpload.tsx`'s `captureUploadBase`,
  // `api.ownerArtifactText`), so every page that can take a dropped or pasted `.md` reads it. The
  // owner holds no such document in a unit test's world, which is an empty page and what
  // `captureUploadBase` takes as no base, so the upload it sends is the one those pages asserted
  // before this read existed. A list read with no `slug` is no base read and is left to the file
  // that answers it. A test about the base spies `api.ownerArtifactText` and never reaches this.
  http.get("/api/v2/issues/:key/artifacts", noDocumentAtTheSlug),
  http.get("/api/v2/projects/:key/artifacts", noDocumentAtTheSlug),
  // The navigation rail reads the two fault counts on every page it is drawn on
  // (`features/sidebar/Sidebar.tsx`, `prioritySummaryQuery`), so every test that renders the
  // rail or the shell around it makes this read without being about priorities. The answer is
  // the server's own for a deployment that has written no priority: both counts zero and the
  // sentence that says why, which is the case where the rail draws no number at all. A test
  // that asserts on a count spies `api.listPriorities` above MSW.
  http.get("/api/v2/priorities", () =>
    Response.json({
      ...emptyPage,
      empty:
        "No priority is live now, so the list is empty. Write one, then say which work advances it.",
      priority_work_parked: { by_priority: {}, count: 0, issues: [] },
      work_under_no_priority: { by_project: {}, count: 0, issues: [] },
    } satisfies Result<"/api/v2/priorities", "get">)
  ),
];

const network = defineNetwork({
  sources: [
    new InterceptorSource({
      // The `/web` interceptors and msw's `InterceptorSource` take their `Interceptor` base from
      // two of the package's type entries, the browser one and the node one, so TypeScript reports
      // a private-brand mismatch between classes that are one class at run time.
      interceptors: [
        new FetchInterceptor(),
        new XMLHttpRequestInterceptor(),
      ] as unknown as ConstructorParameters<typeof InterceptorSource>[0]["interceptors"],
    }),
  ],
  handlers: shellHandlers,
  context: { baseUrl: TEST_ORIGIN, quiet: true },
  // msw 3's `defaults.error()` only prints its message - it does not error the frame - and a frame
  // no handler resolved is performed for real, so the request is errored by throwing from here.
  onUnhandledFrame: ({ frame }) => {
    const { request } = frame.data as { request: Request };
    const named = `${request.method} ${new URL(request.url).pathname}`;
    reached.push(named);
    throw new Error(`a unit test's request reached the network, answered by nothing: ${named}`);
  },
});

// `enable()` may answer a promise (msw's `MaybePromise`): the preload's tests start once it settles.
await network.enable();

/** The routes this test answers, for the rest of it: the preload forgets them after each test. */
export function answerRequests(...handlers: RequestHandler[]): void {
  network.use(...handlers);
}

/** Forgets every route a test answered, leaving the shell's: the preload's `afterEach`. */
export function forgetTestAnswers(): void {
  network.resetHandlers();
}
