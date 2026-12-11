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
import type { ReadMember } from "../features/refs/reference-reads-together";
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
 * shape so that a page under test renders its loaded-empty state rather than its error state, and
 * the read of several records a page sends its references' single reads in, answered member by
 * member as each single read is answered (`answerSingleRead`). A test that asserts one of these
 * answers spies the `api` method that fetches it, and such a test never reaches a handler. Every
 * other route is answered by the file that needs it (`answerRequests`).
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
  // A read of several records (`GET /api/v1/reference-reads`), which a document view sends for
  // its links (`features/refs/reference-reads-together.ts`), answered as the server answers it:
  // each member is what that single read answers, here by the api client's own method for that
  // read, so a test that answers a comment's read - by a spy on `api.getComment` or by a handler
  // of its route - answers it whether the page sends it alone or inside a read of several. A
  // test about the read of several itself spies `api.getReferenceReads` above this.
  http.get("/api/v1/reference-reads", async ({ request }) => {
    const reads = new URL(request.url).searchParams.getAll("read");
    const items = await Promise.all(reads.map((read) => answerSingleRead(read)));
    return Response.json({ items, limit: reads.length, offset: 0, total: reads.length });
  }),
];

/** The path under `/api/v1` of each single read the server's route answers
 *  (`referenceReadRoutes`), one segment for each `*`, which names one record. */
const SINGLE_READS = [
  "asks/*",
  "comments/*",
  "issues/*/messages/*",
  "issues/*/summary",
  "projects/*/artifacts/*/summary",
  "references",
  "references/questions",
  "agents/*/artifacts/*",
  "projects/*/architecture",
] as const;

/** A single read a member names: its route, the segments of its path under `/api/v1`, decoded,
 *  and its URL, whose query the read takes. */
interface SingleRead {
  readonly path: readonly string[];
  readonly route: (typeof SINGLE_READS)[number];
  readonly url: URL;
}

/** The single read `read` names, or undefined where the server's route answers it none: a read
 *  that is no path under `/api/v1/` - one with a scheme or a host among them - one with a
 *  fragment, one whose path a client would clean (a dot segment, an empty one), or one whose path
 *  matches no route, segment for segment. */
function singleReadOf(read: string): SingleRead | undefined {
  const prefix = "/api/v1/";
  if (!read.startsWith(prefix) || read.includes("#")) return undefined;
  const url = new URL(read, TEST_ORIGIN);
  if (url.pathname !== read.split("?", 1)[0]) return undefined;
  const path = url.pathname.slice(prefix.length).split("/");
  if (path.some((segment) => segment === "")) return undefined;
  const route = SINGLE_READS.find((pattern) => {
    const parts = pattern.split("/");
    if (parts.length !== path.length) return false;
    return parts.every((part, index) => part === "*" || part === path[index]);
  });
  return route === undefined
    ? undefined
    : { path: path.map((segment) => decodeURIComponent(segment)), route, url };
}

/** One member of a read of several records, answered by the api client's method for the single
 *  read `read` names: its body, or the status, the error body and the `Retry-After` (whole
 *  seconds, as `retry_after`) of its refusal. A read the server's route answers none of
 *  (`singleReadOf`) is that member's 400 INVALID_QUERY, as the server answers it. */
async function answerSingleRead(read: string): Promise<ReadMember> {
  // Imported here rather than at the top: the preload loads this module before any test file,
  // and the client's module graph (its build, origins and timing modules) must load where a
  // test's own imports load it, not at the network's enable.
  const { ApiError, api } = await import("../api/client");
  const named = singleReadOf(read);
  if (named === undefined) {
    return { body: { code: "INVALID_QUERY", error: `no single read ${read}` }, read, status: 400 };
  }
  const { path, route, url } = named;
  const query = url.searchParams;
  const [, second = "", , fourth = ""] = path;
  const single = (): Promise<unknown> => {
    switch (route) {
      case "asks/*":
        return api.getAsk(second);
      case "comments/*":
        return api.getComment(second);
      case "issues/*/messages/*":
        return api.getMessage(second, fourth);
      case "issues/*/summary":
        return api.getIssueSummary(second);
      case "projects/*/artifacts/*/summary":
        return api.getProjectDocumentSummary(second, fourth);
      case "references":
        return api.getReferences(query.get("to") ?? "", { kind: query.get("kind") ?? undefined });
      case "references/questions": {
        const kind = query.get("kind") as Parameters<typeof api.getReferenceQuestions>[0];
        return api.getReferenceQuestions(kind, query.get("id") ?? "");
      }
      case "agents/*/artifacts/*":
        return api.getAgentArtifact(second, fourth);
      case "projects/*/architecture":
        return api.getArchitecture(second);
    }
  };
  try {
    // The single read's own body is what the member carries, whatever its route's shape.
    return { body: (await single()) as ReadMember["body"], read, status: 200 };
  } catch (error) {
    if (!(error instanceof ApiError)) throw error;
    const member = { body: { code: error.code, error: error.message }, read, status: error.status };
    return error.retryAfterMs === undefined
      ? member
      : { ...member, retry_after: String(error.retryAfterMs / 1_000) };
  }
}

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
