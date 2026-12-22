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
 * One route is answered from the level above: the read of several records
 * (`GET /api/v1/reference-reads`), each of whose members is a single read that a test answers at
 * its api-client method (`spyOn(api, "getAsk")`). A member is answered by that method as the
 * test's mocks stood when the page sent the request, not when MSW runs its handler: this module
 * wraps the client's `getReferenceReads` (`sendReads`), so the call that sends the read first
 * calls each member's method, in the same task, and the handler answers with what those calls
 * answered. MSW runs a handler tens of milliseconds after its request is sent, and a page may send
 * its read just before its test ends and restores its spies; a member asked for at the handler
 * would then miss its spy and reach the network. A member whose method no test answers still
 * makes a request of its own, which is reported as any other.
 *
 * Both transports are answered. `fetch` carries every request but one; an upload goes through
 * `XMLHttpRequest` for its progress events (`api/client.ts`, `xhrUpload`), and happy-dom's
 * `XMLHttpRequest` does not go through `globalThis.fetch`, so the two are intercepted apart. The
 * `/web` interceptors are the ones that reach this runtime: the default export of each is the
 * node build, which intercepts neither `fetch` nor `XMLHttpRequest` here.
 */

import type { WhoamiUser } from "@legion/contracts";
import { INBOX_THREAD_KINDS } from "@legion/contracts/dispatch-api-constants";
import type { MeInboxEntry } from "@legion/contracts/dispatch-api-v2";
import { FetchInterceptor } from "@mswjs/interceptors/fetch/web";
import { XMLHttpRequestInterceptor } from "@mswjs/interceptors/XMLHttpRequest/web";
import { http, type RequestHandler } from "msw";
import { defineNetwork, InterceptorSource } from "msw/experimental";
// The client is imported statically, and this import loads nothing: the preload (`setup.ts`)
// imports `../api/client` above its import of this module, so the client's module graph (its
// build, origins and timing modules) is evaluated before this module's body runs, and every test
// file that imports this module (`answerRequests`) loads after the preloads. Bound at the top,
// `api` is reached with no `await`, so `sendReads` calls each member's method in the very task
// that sends the read.
import { ApiError, api, type MyInboxRead } from "../api/client";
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
 * member as each single read was answered when the page sent it (`sendReads`). A test that
 * asserts one of these answers spies the `api` method that fetches it, and such a test never
 * reaches a handler. Every other route is answered by the file that needs it (`answerRequests`).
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
  // The one Inbox read is answered from the asks read and the threads read in this suite
  // (`answerMyInbox` below), so a test that reads the Inbox's threads alone - a write's hook,
  // with no Inbox page - makes the asks read too, without being about asks. The answer is the
  // server's own for a reader with no open ask; a test about asks spies `api.getInbox`.
  http.get("/api/v1/inbox", () => Response.json([])),
  // Done reads the reader's answers beside their dismissed threads wherever it is drawn
  // (`useInboxThreadRows`), and the Agree marks of each page of answers it holds, so every test
  // that opens Done makes the first read without being about answers. The answer is the server's
  // own for a reader who has answered nothing, which reads no marks; a test about an answered
  // ask spies `api.listMyAnswers` and `api.listMyAgreements` above MSW.
  http.get("/api/v1/me/answers", () => Response.json({ rows: [], total: 0, limit: 50, offset: 0 })),
  http.get("/api/v1/me/agreements", () =>
    Response.json({ rows: [], total: 0, limit: 200, offset: 0 })
  ),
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
  // A card whose own press started a rewrite reads that run's draft stream (`useAskRewrite`), so
  // every test that presses Rewrite into a run makes this read without being about the draft. The
  // answer is the server's own for an ask whose run is not there: one end frame and nothing else,
  // after which the card reads the ask's thread again, so such a test answers that read too. A
  // test about the draft holds `api.readStream` itself (`__tests__/held-streams.ts`) and never
  // reaches this handler.
  http.get(
    "/api/v1/asks/:id/rewrites/stream",
    () =>
      new Response("event: end\ndata: {}\n\n", { headers: { "Content-Type": "text/event-stream" } })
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
  // A read of several records (`GET /api/v1/reference-reads`), which a document view sends for
  // its links (`features/refs/reference-reads-together.ts`), answered as the server answers it:
  // each member is what that single read answers, here by the api client's own method for that
  // read, so a test that answers a comment's read - by a spy on `api.getComment` or by a handler
  // of its route - answers it whether the page sends it alone or inside a read of several. The
  // members of a read sent through `api.getReferenceReads` were asked for as it was sent, of the
  // mocks that stood then (`sendReads`), and are what this answers; a request no such call sent,
  // a test's own `fetch`, has its members asked for here. A test about the read of several itself
  // spies `api.getReferenceReads` above this.
  http.get("/api/v1/reference-reads", async ({ request }) => {
    const reads = new URL(request.url).searchParams.getAll("read");
    const started = takeSentRead(reads);
    const items = await (started ?? Promise.all(reads.map((read) => answerSingleRead(read))));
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
  "reference-targets",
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
 *  (`singleReadOf`) is that member's 400 INVALID_QUERY, as the server answers it. The method is
 *  called before this function's first `await`, so a member started as the page sends its read
 *  (`sendReads`) is answered by the mocks that stood then, whenever its handler runs. */
async function answerSingleRead(read: string): Promise<ReadMember> {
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
      case "reference-targets":
        return api.getReferenceTargets(query.getAll("ref"));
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

/**
 * The members of each read of several records the page sent through `api.getReferenceReads`
 * whose request no handler has answered yet, started as it was sent (`sendReads`), by the list of
 * reads the request names (`JSON.stringify`), in the order sent. Two requests of one list go
 * through the same chain of MSW's handlers, so they reach the handler in the order they were
 * sent, and a request's handler takes the oldest of its list.
 */
const sentReads = new Map<string, Promise<ReadMember[]>[]>();

/** Forgets `members`, those of a read of `key` the page sent: its request is answered. */
function forgetSentRead(key: string, members: Promise<ReadMember[]>): void {
  const sent = sentReads.get(key) ?? [];
  const at = sent.indexOf(members);
  if (at === -1) return;
  sent.splice(at, 1);
  if (sent.length === 0) sentReads.delete(key);
}

/** The members started as the page sent the oldest read of `reads` that no handler has answered,
 *  which this hands over and forgets; undefined where no call of `api.getReferenceReads` sent
 *  one, as for a test's own `fetch`. */
function takeSentRead(reads: readonly string[]): Promise<ReadMember[]> | undefined {
  const key = JSON.stringify(reads);
  const members = sentReads.get(key)?.[0];
  if (members !== undefined) forgetSentRead(key, members);
  return members;
}

/** The client's own `getReferenceReads`, which `sendReads` sends each read through. */
const sendReferenceReads = api.getReferenceReads;

/**
 * Sends a read of several records as the client does, having started each of its members: each
 * member's api method is called here, before the request leaves, since `answerSingleRead` calls
 * it before its first `await`. The handler answers the request with those members, so a member is
 * answered by the mocks that stood as the page sent the read: a spy a test restores before MSW
 * runs the handler, tens of milliseconds later, answers it all the same. A member whose method
 * nothing answers still makes its own request here, which is reported as any other.
 *
 * The members are kept until the handler takes them or the request is answered another way - by
 * a test's own handler or `fetch`, or by its failure. So a request still out when its test ends,
 * whose handler runs after the preload's `afterEach`, is answered with the members its test's
 * spies answered as it was sent, and none outlives its request.
 */
function sendReads(reads: readonly string[]) {
  const key = JSON.stringify(reads);
  const members = Promise.all(reads.map((read) => answerSingleRead(read)));
  // The handler awaits these and sees their rejection; a read answered another way leaves them
  // unawaited, which is no unhandled rejection.
  members.catch(() => undefined);
  const sent = sentReads.get(key);
  if (sent === undefined) sentReads.set(key, [members]);
  else sent.push(members);
  const answer = sendReferenceReads.call(api, reads);
  const forget = () => forgetSentRead(key, members);
  answer.then(forget, forget);
  return answer;
}

// The one client every page and test shares sends its reads of several records through
// `sendReads`. A test's `spyOn(api, "getReferenceReads")` goes over it: one that calls through
// reaches it, one with an implementation of its own sends no request and starts no member, and
// its `mockRestore` puts `sendReads` back.
api.getReferenceReads = sendReads;

/**
 * The one Inbox read (`api.getMyInbox`, `GET /api/v2/me/inbox`), answered from the reads it
 * stands for as a test answers them: its asks from `api.getInbox`, its threads from
 * `api.listMyReplies` with `state: "inbox"`, and its counts from `api.getAsksWaitingCount` and the
 * unread total `api.listMyReplies` answers for one row. So a test written against those reads -
 * a spy on any of them, or the shell's answers below - answers the page's one read, field for
 * field, which is the read's own contract (`TestMeInboxAskEntriesEqualTheInboxRead`,
 * `TestMeInboxThreadEntriesEqualTheThreadsRead`). Every member is asked for before the first
 * `await`, by the mocks that stand as the page reads. `waiting_on` narrows nothing here: the asks
 * are every ask the test answers, which the page narrows by its Assignee choice. A test
 * about the one read itself spies `api.getMyInbox`, which goes over this.
 */
async function answerMyInbox(
  query: Parameters<typeof api.getMyInbox>[0] = {}
): Promise<MyInboxRead> {
  // Each member is asked for here, in this task - the list's before the counts', as the page
  // asked for its list before its count - and all are awaited at once, so a refusal of one is the
  // read's refusal and none is left unhandled.
  const [list, waiting, unread] = await Promise.all([
    query.shape === "counts"
      ? undefined
      : Promise.all([
          api.getInbox(),
          api.listMyReplies({ kind: INBOX_THREAD_KINDS, state: "inbox" }),
        ]),
    api.getAsksWaitingCount(),
    api.listMyReplies({ kind: INBOX_THREAD_KINDS, limit: 1 }),
  ]);
  const counts = {
    asks_waiting: waiting.count,
    by_type: {},
    needs_you: waiting.count + unread.total,
    threads_unread: unread.total,
  };
  // The counts alone carry the time the unread page was read at, as the server's answer carries
  // the time it read at in its `Dispatch-As-Of` header.
  if (list === undefined) return { answer: { counts, items: [], total: 0 }, asOf: unread.as_of };
  const [asks, threads] = list;
  const items: MeInboxEntry[] = [
    ...asks.map(
      (ask): MeInboxEntry => ({
        ask: ask as unknown as MeInboxEntry["ask"],
        at: ask.created_at,
        kind: "ask",
        type: ask.kind === "approval" ? "approval" : ask.block_id == null ? "question" : "decision",
      })
    ),
    ...(threads.rows ?? []).map(
      (thread): MeInboxEntry => ({
        at: threads.as_of,
        kind: "thread",
        thread: thread as unknown as MeInboxEntry["thread"],
        type: "thread",
      })
    ),
  ];
  return { answer: { counts, items, total: items.length }, asOf: threads.as_of };
}

api.getMyInbox = answerMyInbox;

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

/** Forgets every route a test answered, leaving the shell's: the preload's `afterEach`. The
 *  members a read of several records started as the test sent it are forgotten with its request
 *  (`sendReads`), not here: MSW runs a handler tens of milliseconds after its request is sent, so
 *  the handler of a read a page sends as its test ends can run after this, and were they forgotten
 *  here, its members would be asked for again, of mocks the test had restored. */
export function forgetTestAnswers(): void {
  network.resetHandlers();
}
