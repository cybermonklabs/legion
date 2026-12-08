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

import type { WhoamiUser } from "@legion/contracts";
import { NO_ROUTE_MESSAGE_PREFIX } from "@legion/contracts/dispatch-api-constants";
import { FetchInterceptor } from "@mswjs/interceptors/fetch/web";
import { XMLHttpRequestInterceptor } from "@mswjs/interceptors/XMLHttpRequest/web";
import { http, type RequestHandler } from "msw";
import { defineNetwork, InterceptorSource } from "msw/experimental";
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
  http.get("/api/v1/whoami", () =>
    Response.json({
      kind: "user",
      login: "alice",
      scopes: ["person", "approve", "p0"],
    } satisfies WhoamiUser)
  ),
  http.get("/api/v1/agents", () => Response.json([])),
  // The one read a cold page makes before it draws anything (`api/queries.ts`, `readLanding`),
  // answered as a Dispatch older than that route answers it: the 404 its router gives a path no
  // route serves (`writeNoRoute` in `packages/envoy/internal/dispatch/routes/router.go`), whose
  // message the client reads as no route (`isNoRoute`, `api/client.ts`). That is a real answer of
  // this deployment - a rolling deploy puts such a server in front of a browser - and it is the
  // one that leaves the suite measuring what it already measured: the read falls back to
  // `/auth/whoami` and seeds nothing, so every page under test reads each resource from the
  // route its own test answers or spies. A test of the landing itself spies `api.getLanding`,
  // above this handler.
  http.get("/api/v1/landing", () =>
    Response.json(
      {
        code: "NOT_FOUND",
        error: `${NO_ROUTE_MESSAGE_PREFIX}GET /api/v1/landing`,
        hint: "GET /api/v1 lists every route",
      },
      { status: 404 }
    )
  ),
  // Every page that draws an agent's name reads the states of the sessions and roles it draws
  // (`features/refs/agent-registry.ts`), so every test that renders a name makes this read
  // without being about the registry. The answer is the server's own for sessions the listener
  // does not list: no row, which a name draws as not running. A test that asserts on a state
  // spies `api.listAgentStates` above MSW.
  http.get("/api/v1/agents/states", () =>
    Response.json({ items: [], limit: 100, offset: 0, total: 0 })
  ),
  // The sidebar reads the project list wherever it is drawn - on a wide viewport with the sidebar
  // shown, or in the compact navigation drawer while it is open - with no `enabled` guard
  // (`features/sidebar/Sidebar.tsx`, `Sidebar`'s `projects` query, drawn by the `<Sidebar` of
  // `app.tsx`'s `NavigationContents`). The issue header reads the same `projectsQuery` key for
  // every root issue, to learn which design steps are gated (`features/issue/IssueHeader.tsx`,
  // `IssueHeader`'s `projects` query, `enabled: issue.parent === null`), and that is the reader
  // this answer exists for: without it, 36 rows of pages carrying the header fail on an
  // unanswered read, none of them about projects. `CreateIssueDialog`, `ProjectPage`, the
  // palette's project mode and three settings sections (the `projects` query of each of
  // `ArchitectureSourcesSection`, `ProjectsSection` and `SettingsPage`) read it too. An empty list
  // is a project with no gate, which is what a page with no `api.listProjects` spy drew before,
  // and every row that asserts on project content spies that method above MSW.
  http.get("/api/v1/projects", () => Response.json([])),
  // The Settings page's daemon section reads every project's Legion daemon with no `enabled` guard
  // beyond the project being known (`useLegionDaemons`), so the read happens wherever that section
  // is drawn. `null` is a project that names no daemon, not a failure (`legionDaemonQuery`'s own
  // doc), and that is what the page drew before MSW: an empty daemon list. Every row that asserts
  // on a daemon spies `api.getLegionDaemon` above MSW and never reaches this.
  http.get("/api/v1/projects/:key/legion/daemon", () => Response.json(null)),
  http.get("/api/v1/me/replies", () => Response.json({ rows: [], total: 0, limit: 50, offset: 0 })),
  http.get("/api/v1/credential-requests", () => Response.json({ pending: [] })),
  // The shell's Inbox number reads the count of the asks waiting on the reader wherever a person is
  // signed in (`useInboxCount`, drawn by the sidebar and the compact header), the project page
  // reads one project's count for its Blocked on you pill (`ProjectPage.tsx`), and the Agents page
  // and a machine page read each session's counts (`sessionAskCountsQuery`), so every test that
  // renders the shell or one of those pages for a person makes these reads without being about
  // counts. The answers are the server's own for a reader nothing waits on and no session that
  // wrote an open ask, which draw no number. A test that asserts a count answers the route itself,
  // or spies the `api` method that reads it.
  http.get("/api/v1/me/asks/waiting-count", () => Response.json({ count: 0 })),
  http.get("/api/v1/projects/:key/asks/waiting-count", () => Response.json({ count: 0 })),
  http.get("/api/v1/me/asks/by-session", () => Response.json({ sessions: [] })),
  http.get("/api/v1/me/agents/state", () => Response.json({})),
  // The base an upload names: before it posts a markdown file, the Upload control reads the
  // token of the document the owner already holds under that name
  // (`features/artifacts/ArtifactUpload.tsx`'s `captureUploadBase`), so every page that can
  // take a dropped or pasted `.md` reads this route. The owner holds no such document in a unit
  // test's world, which is Dispatch's own `404` and what `captureUploadBase` takes as no base,
  // so the upload it sends is the one those pages asserted before this read existed. A test
  // about the base spies `api.ownerArtifactText` and never reaches this handler.
  http.get("/api/v1/issues/:key/artifacts/:slug/text", () =>
    Response.json({ code: "ARTIFACT_NOT_FOUND", error: "artifact not found" }, { status: 404 })
  ),
  http.get("/api/v1/projects/:key/artifacts/:slug/text", () =>
    Response.json({ code: "ARTIFACT_NOT_FOUND", error: "artifact not found" }, { status: 404 })
  ),
  // The navigation rail reads the two fault counts on every page it is drawn on
  // (`features/sidebar/Sidebar.tsx`, `prioritySummaryQuery`), so every test that renders the
  // rail or the shell around it makes this read without being about priorities. The answer is
  // the server's own for a deployment that has written no priority: both counts zero and the
  // sentence that says why, which is the case where the rail draws no number at all. A test
  // that asserts on a count spies `api.listPriorities` above MSW.
  http.get("/api/v1/priorities", () =>
    Response.json({
      empty:
        "No priority is live now, so the list is empty. Write one, then say which work advances it.",
      priorities: [],
      priority_work_parked: { by_priority: {}, count: 0, issues: [] },
      work_under_no_priority: { by_project: {}, count: 0, issues: [] },
    })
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
