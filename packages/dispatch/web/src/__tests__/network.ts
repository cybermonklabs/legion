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
import { FetchInterceptor } from "@mswjs/interceptors/fetch/web";
import { XMLHttpRequestInterceptor } from "@mswjs/interceptors/XMLHttpRequest/web";
import { http, type RequestHandler } from "msw";
import { defineNetwork, InterceptorSource } from "msw/experimental";
import type { GoingCapability } from "../api/types";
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

/** What a Dispatch with nothing configured answers for what the command bar can do
 *  (`GET /api/v1/going/capability`): the server's own answer with every setting unset, so a bar
 *  under it asks no model. */
export const UNCONFIGURED_CAPABILITY: GoingCapability = {
  answer: { blocks: "unknown", configured: false, model: "" },
  decision: { configured: false, model: "", reachable: false },
  label: { configured: false },
  model_configured: false,
  session: { configured: false },
};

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
  // Set P0 and Create issues boxes only where they name those scopes, so every test that renders
  // Settings makes this read without being about scopes. The answer is the server's own for a
  // person at a browser, who holds every scope of a person's own credential. A test about an
  // older build, a read still out, or a failed read answers this route itself.
  http.get("/api/v1/whoami", () =>
    Response.json({
      kind: "user",
      login: "alice",
      scopes: ["person", "approve", "p0", "issue-create"],
    } satisfies WhoamiUser)
  ),
  http.get("/api/v1/agents", () => Response.json([])),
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
  // (`features/sidebar/Sidebar.tsx:91`, drawn by `app.tsx:375`). The issue header reads the same
  // `projectsQuery` key for every root issue, to learn which design steps are gated
  // (`features/issue/IssueHeader.tsx:292`, `enabled: issue.parent === null`), and that is the
  // reader this answer exists for: without it, 36 rows of pages carrying the header fail on an
  // unanswered read, none of them about projects. `CreateIssueDialog`, `ProjectPage`, the
  // palette's project mode and three settings sections (`ArchitectureSourcesSection.tsx:52`,
  // `ProjectsSection.tsx:42`, `SettingsPage.tsx:75`) read it too. An empty list is a project with
  // no gate, which is what a page with no `api.listProjects` spy drew before, and every row that
  // asserts on project content spies that method above MSW.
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
  // The command bar reads what this Dispatch can do as it opens (`goingCapabilityQuery`), on
  // every page the bar opens over. The answer is a Dispatch with nothing configured - the
  // server's own answer with every setting unset - so a bar under test asks no model; a test of
  // the answer spies `api.goingCapability` above this. It is answered at any origin (`*/`):
  // a test that renders the bar on a page whose origin is not the suite's still opens it, as
  // the bar's other reads are answered there by that test's own spies.
  http.get("*/api/v1/going/capability", () => Response.json(UNCONFIGURED_CAPABILITY)),
  // The Settings page's Command bar section reads the person's own setting
  // (`goingSettingsQuery`) wherever the page renders. The answer is a person who never set it -
  // the server's own default, Ask - and a test of the setting spies `api.myGoingSettings`. It is
  // answered at any origin, as the capability read above is.
  http.get("*/api/v1/me/going/settings", () => Response.json({ mode: "ask" })),
  // The Inbox lists the plans of the person's runs that wait for them (`goingWaitingPlansQuery`)
  // wherever it is drawn, the drawer included. The answer is a person with no plan waiting, which
  // draws nothing; a test of the waiting plans spies `api.myGoingPlans`.
  http.get("*/api/v1/me/going-plans", () =>
    Response.json({ limit: 50, offset: 0, rows: [], total: 0 })
  ),
  // The command bar reads History as it opens (`goingConversationsQuery`), to offer Continue on
  // a conversation of the last hour. The answer is a person with no conversation, which offers
  // none; a test of History or of Continue spies `api.myGoingRuns`. It is answered at any origin,
  // as the capability read above is.
  http.get("*/api/v1/me/going-runs", () =>
    Response.json({ limit: 50, offset: 0, rows: [], total: 0 })
  ),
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
