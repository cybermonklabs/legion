/** The tables every page of Dispatch reads, read off the pages rather than written down. A
 *  migration that takes ACCESS EXCLUSIVE on such a
 *  table stops every page for as long as it holds it, so the migration lock job
 *  (packages/envoy/cmd/dispatch-migration-locks) fails a migration that takes that lock on a
 *  relation of its committed list, `every_page_tables.json`. This row holds that list to what the
 *  web shell reads on every page.
 *
 *  A browser sees no SQL. At two widths - the desktop shell with its sidebar, and the compact one
 *  below 80rem, which mounts no sidebar - the row loads two pages that read nothing of each
 *  other's, and the page of an address that names no page, which reads nothing but the shell's.
 *  The requests both pages send and the live views both subscribe are the shell's: the row holds
 *  them to what the third page sends, so the choice of the two pages is read off their requests,
 *  not their names. Each of those requests, from either width, is then served again alone through
 *  the server's statements hook, as the same signed-in person with the headers the page sent it
 *  with, and each relation its SQL reads must be one the list holds.
 *  An Inbox reply then gets a unique text through the SQL fixture, with every discovery page
 *  closed: the captured Inbox request must SELECT text_trees cold and skip that SELECT warm.
 *  This proves cold process memory for that text, not a process restart.
 *
 *  @stack real the server's statements test hook serves each of the shell's requests again, alone,
 *  as the signed-in person, and reads from the migrated schema's catalog the relations of the SQL
 *  it sent; the requests are the real shell's, over a seeded database */
import { randomUUID } from "node:crypto";
import { readFileSync } from "node:fs";

import { DISPATCH_WEB_BUILD_HEADER, INBOX_THREAD_KINDS } from "@legion/contracts";

import type { LiveSubscribe } from "../web/src/api/types";
import { listedSession, seedUnreadReply, setLiveSessions } from "./agents";
import {
  createAsk,
  createComment,
  createIssue,
  createPriority,
  createProject,
  getAgentStates,
  getInbox,
  getMyState,
  listMyReplies,
  listPriorities,
  patchIssue,
  putIssueState,
  readRequestStatements,
} from "./api";
import { watchLiveSockets } from "./live-socket-watch";
import { sql } from "./psql";
import { sqlLiteral } from "./seed";
import { type BrowserContext, expect, test } from "./test";
import { expectLoadSettled, watchApiRequests } from "./traffic";
import { asUser } from "./users";

/** The committed list, read by its path at module load, as `visual-guard.ts` reads its own list:
 *  it is the lock command's embedded file (`list.go`), not a module of this package. */
const EVERY_PAGE_TABLES_FILE = new URL(
  "../../envoy/cmd/dispatch-migration-locks/every_page_tables.json",
  import.meta.url
);
const LIST_PATH = EVERY_PAGE_TABLES_FILE.pathname;

/** The list's relations, each with its source, refused as `list.go` (readEveryPageList) refuses
 *  them: an entry with no relation or no source, a relation listed twice, or no entry at all fails
 *  every row of this file rather than holding the shell to part of a list. */
function readListedRelations(): ReadonlyMap<string, string> {
  const parsed: unknown = JSON.parse(readFileSync(EVERY_PAGE_TABLES_FILE, "utf8"));
  const entries: unknown = (parsed as { relations?: unknown } | null)?.relations;
  if (!Array.isArray(entries) || entries.length === 0) {
    throw new Error(`${LIST_PATH} holds no list of relations: the shell would be held to nothing`);
  }
  const listed = new Map<string, string>();
  for (const [index, entry] of entries.entries()) {
    const { relation, source } = (entry ?? {}) as { relation?: unknown; source?: unknown };
    if (typeof relation !== "string" || relation === "") {
      throw new Error(`${LIST_PATH}: entry ${index} names no relation`);
    }
    if (typeof source !== "string" || source === "") {
      throw new Error(`${LIST_PATH}: ${relation} names no source`);
    }
    if (listed.has(relation)) {
      throw new Error(`${LIST_PATH}: ${relation} is listed twice; join its sources in one entry`);
    }
    listed.set(relation, source);
  }
  return listed;
}

const listedRelations = readListedRelations();

/** The relations retained even when the shell's captured requests miss them: messages and projects,
 *  read for unread replies and the Inbox, and server_processes, read during socket registration;
 *  the seven other Inbox-count and unread-reply tables; the identity path's two, which the
 *  harness's development sign-in reads only in part; and three conditional reads a warm capture
 *  can miss. */
const NAMED_RELATIONS = [
  "messages",
  "server_processes",
  "projects",
  "asks",
  "issues",
  "artifacts",
  "user_ask_snooze",
  "user_agent_read",
  "user_agent_state",
  "user_agent_reply_read",
  "people",
  "user_sessions",
  "text_trees",
  "event_horizon",
  "issue_resolved",
] as const;

/** The shell's compact widths (`COMPACT_VIEWPORT_QUERY`, web/src/features/shell/useDialog.ts):
 *  under it the shell draws its compact bar and mounts the sidebar only in the open drawer. */
const COMPACT_QUERY = "(width < 80rem)";

/** The two shells, each at a width set here rather than the project's default: the desktop one
 *  past the 1280 px the compact query ends at, and the compact one below it. */
const VIEWPORTS = [
  { compact: false, name: "desktop", size: { height: 900, width: 1440 } },
  { compact: true, name: "compact", size: { height: 768, width: 1024 } },
] as const;

/** One page the row loads, and the heading that says it has drawn. */
interface PageAddress {
  readonly address: string;
  readonly heading: string;
}

/** Two pages that each read something of their own and share nothing but the shell, with no
 *  margin: neither the Inbox, whose phone layout draws a bar of its own, nor an issue, whose
 *  frame replaces the sidebar with its icon rail. */
const PAIR = [
  { address: "/answers", heading: "Answered by you" },
  { address: "/priorities", heading: "Priorities" },
] as const satisfies readonly PageAddress[];

/** An address that names no page: its page (`NotFoundPage.tsx`) reads nothing, so what it sends
 *  is the shell's alone, which the pair's shared requests are held to. */
const NO_PAGE: PageAddress = {
  address: "/every-page-tables-names-no-page",
  heading: "Page not found",
};

/** The headers of a page's request that decide what the server reads for it, which the replay
 *  carries from the hook's own request: `Dispatch-Trees`, which the web client sends on every read
 *  (`answered`, web/src/api/client.ts), and the page's build. Playwright names a request's headers
 *  in lower case. */
const REPLAYED_HEADERS = ["dispatch-trees", DISPATCH_WEB_BUILD_HEADER.toLowerCase()];

/** One request a page sent, as the hook replays it. */
interface SentRequest {
  readonly method: string;
  /** Its path and query, as sent. */
  readonly path: string;
  /** The ones of REPLAYED_HEADERS the page sent it with. */
  readonly headers: Readonly<Record<string, string>>;
  /** The request client of the browser context the page ran in, which holds that context's
   *  cookie, so the replay is the request of the person the page was signed in as. */
  readonly client: BrowserContext["request"];
}

/** What one load of one page sent: each request under `/api/` and `/auth/`, the first of each by
 *  its method, path and query; its live socket; and each kind of live view it subscribed to, with
 *  the first frame that subscribed one of that kind. */
interface PageReads {
  readonly address: string;
  readonly requests: ReadonlyMap<string, SentRequest>;
  readonly socket: SentRequest | undefined;
  readonly views: ReadonlyMap<string, LiveSubscribe>;
}

/** Loads the page at `address` in a page of its own in `context` - a whole load, since a
 *  navigation inside the app keeps the query cache and sends none of the shell's reads again -
 *  and reads what it sent once it has drawn `heading`, started its event feed (`events_start`)
 *  and gone quiet. `compact` is whether the shell must be the compact one at the context's width.
 */
async function pageReads(
  context: BrowserContext,
  compact: boolean,
  { address, heading }: PageAddress
): Promise<PageReads> {
  const page = await context.newPage();
  try {
    const traffic = watchApiRequests(page);
    const sockets = watchLiveSockets(page);
    const requests = new Map<string, SentRequest>();
    page.on("request", (request) => {
      const url = new URL(request.url());
      if (!url.pathname.startsWith("/api/") && !url.pathname.startsWith("/auth/")) return;
      const path = `${url.pathname}${url.search}`;
      const key = `${request.method()} ${path}`;
      if (requests.has(key)) return;
      const sent = request.headers();
      const headers: Record<string, string> = {};
      for (const name of REPLAYED_HEADERS) {
        const value = sent[name];
        if (value !== undefined) headers[name] = value;
      }
      requests.set(key, { client: context.request, headers, method: request.method(), path });
    });
    await page.goto(address);
    const drawn = page.getByRole("heading", { exact: true, level: 1, name: heading });
    await expect(drawn).toBeVisible();
    const compactShell = await page.evaluate(
      (query) => window.matchMedia(query).matches,
      COMPACT_QUERY
    );
    expect(compactShell, `${address}: whether the shell is the compact one`).toBe(compact);
    await expect
      .poll(() => sockets.received.includes("events_start"), {
        message: `${address} never started its event feed: no events_start reached its live socket`,
        timeout: 30_000,
      })
      .toBe(true);
    await expectLoadSettled(traffic);
    const views = new Map<string, LiveSubscribe>();
    for (const frame of sockets.sent) {
      if (frame.type === "subscribe" && !views.has(frame.view.kind)) {
        views.set(frame.view.kind, frame);
      }
    }
    const opened = sockets.opened[0];
    let socket: SentRequest | undefined;
    if (opened !== undefined) {
      const live = new URL(opened.url());
      const path = `${live.pathname}${live.search}`;
      socket = { client: context.request, headers: {}, method: "GET", path };
    }
    return { address, requests, socket, views };
  } finally {
    await page.close();
  }
}

/** What both of two loads sent: the requests both sent and the kinds of live view both
 *  subscribed to, each as the first load sent it. */
function sharedReads(first: PageReads, second: PageReads): PageReads {
  return {
    address: `${first.address} and ${second.address}`,
    requests: new Map([...first.requests].filter(([key]) => second.requests.has(key))),
    socket: second.socket === undefined ? undefined : first.socket,
    views: new Map([...first.views].filter(([kind]) => second.views.has(kind))),
  };
}

/** The subscribe frames a socket's replay sends: one of each kind of view, as a page sent it,
 *  each under a sub no frame before it holds, since two pages number their subscriptions alike. */
function replayFrames(views: ReadonlyMap<string, LiveSubscribe>): string[] {
  const taken = new Set<string>();
  return [...views.values()].map((frame) => {
    const sub = taken.has(frame.sub) ? `${frame.sub}-${frame.view.kind}` : frame.sub;
    taken.add(sub);
    return JSON.stringify({ ...frame, sub });
  });
}

/** One every-page request served again through the hook, and what its SQL read. */
interface Replay {
  readonly request: string;
  readonly phase: "normal" | "cold" | "warm";
  readonly method: string;
  /** Its exact path and query, as sent. */
  readonly path: string;
  readonly login: "alice";
  /** Only the captured REPLAYED_HEADERS, never credentials or the request client. */
  readonly headers: Readonly<Record<string, string>>;
  readonly frames?: readonly string[];
  readonly status: number;
  readonly error_code: string;
  readonly relations: readonly string[];
  readonly reasons: readonly string[];
  readonly statements: readonly string[];
}

/** Serves `request` again, alone, through the statements hook, with `frames` on a live socket,
 *  and answers the relations its SQL read. It fails unless the replay answered as the page's own
 *  request did - a 2xx, or the socket's 101 - with no refusal, and unless the hook recorded a
 *  statement of it: every one of these requests authenticates a cookie by reading its session.
 *  It keeps the full answer in replays before asserting, so a failed replay remains attached. */
async function replayed(
  request: SentRequest,
  replays: Replay[],
  phase: Replay["phase"] = "normal",
  frames?: readonly string[]
): Promise<Replay> {
  const name = `${request.method} ${request.path}`;
  const answer = await readRequestStatements(
    request.client,
    {
      method: request.method,
      path: request.path,
      ...(frames === undefined ? {} : { frames: [...frames] }),
    },
    request.headers
  );
  const statements = answer.statements ?? [];
  const replay: Replay = {
    error_code: answer.error_code ?? "",
    ...(frames === undefined ? {} : { frames }),
    headers: request.headers,
    login: "alice",
    method: request.method,
    path: request.path,
    phase,
    reasons: answer.reasons ?? [],
    relations: answer.relations ?? [],
    request: name,
    statements,
    status: answer.status,
  };
  replays.push(replay);
  const wanted = frames === undefined ? "a 2xx" : "101";
  const served =
    frames === undefined ? answer.status >= 200 && answer.status < 300 : answer.status === 101;
  expect(
    { refusal: answer.error_code ?? "", served },
    `${name}, served again through the statements hook, answered ${answer.status} ` +
      `${answer.error_code ?? ""} rather than ${wanted}, so what it read is no page's`
  ).toEqual({ refusal: "", served: true });
  expect(
    statements.length,
    `the statements hook recorded no statement of ${name}: a replay it records nothing of reads ` +
      "no relation, which any list holds"
  ).toBeGreaterThan(0);
  return replay;
}

/** A session whose reply alice has not read; the agent routes take a UUID. */
const AGENT_SESSION = "01a0e200-8275-7473-acc5-00000000000e";

/** What each of the shell's reads has rows to read through, for alice: an open ask with a reply in
 *  its thread, which the Inbox lists with that thread; a thread of hers somebody answered after
 *  she wrote; an agent's reply to her that she has not read; a pinned issue in a project; and the
 *  priority it advances. The agent's reply is written last, so it is the newest of her unread
 *  rows and the count's one-row page names its session. Everything is written before any page
 *  loads: an event after a page's event_head reaches the page and has it read again. */
async function seedTheShell() {
  await createProject({ key: "SHELL", name: "Shell" });
  const issue = await createIssue({ project: "SHELL", title: "Every page reads the shell" });
  const priority = await createPriority({ owner: "alice", title: "Keep every page quick" });
  await patchIssue(issue.key, { advances: [priority.id] });
  await putIssueState(issue.key, { pinned: true });
  const ask = await createAsk(
    issue.key,
    { question: "Which pages share the shell?" },
    { as: "agent" }
  );
  const askReply = await createComment(
    issue.key,
    { ask_id: ask.id, body: "Every page but an issue's frame." },
    { login: "bob" }
  );
  const root = await createComment(issue.key, { body: "Is the sidebar shell?" }, { login: "bob" });
  await createComment(issue.key, { body: "On a desktop, yes.", reply_to: root.id });
  await createComment(issue.key, { body: "And compact?", reply_to: root.id }, { login: "bob" });
  await setLiveSessions([listedSession(AGENT_SESSION, "Builder")]);
  await seedUnreadReply(AGENT_SESSION, "The shell reads the same requests on every page.");
  return { ask: ask.id, askReply: askReply.id, issue: issue.key, priority: priority.id };
}

// This row carries no `@pr` tag: the pull-request lane's real-stack share is at its cap
// (`realStackBudget`, e2e/__tests__/pull-request-lane.test.ts), so the full lane runs it.
// SLOW(>=2s): three whole page loads at each of two widths, each waited out to its quiet window,
// then each shell request's replay and the Inbox's cold-for-one-text and immediate warm replays.
test("every relation the shell's every-page requests read, at the desktop and the compact width, is on the migration lock job's list", async ({
  browser,
}, testInfo) => {
  // Six loads, each held to its 1.5 s quiet window, then normal and cold/warm replays.
  test.setTimeout(120_000);
  expect(
    NAMED_RELATIONS.filter((relation) => !listedRelations.has(relation)),
    `the relations ${LIST_PATH} holds whatever the shell sends`
  ).toEqual([]);

  const seeded = await seedTheShell();
  // What decides which reads the shell makes, read back before any page loads.
  expect(
    (await getInbox()).map((row) => row.id),
    "the Inbox lists the open ask"
  ).toContain(seeded.ask);
  const unread = await listMyReplies({ kind: INBOX_THREAD_KINDS });
  expect(
    [...new Set((unread.rows ?? []).map((row) => row.kind))].sort(),
    "alice's unread rows hold a person's reply, a Reply row of a comment, and an agent's"
  ).toEqual(["agent", "comment"]);
  expect((await getAgentStates())[AGENT_SESSION]?.unread_replies, "the agent's reply").toBe(1);
  expect((await getMyState())[seeded.issue]?.pinned, "alice's pin of the issue").toBe(true);
  expect(
    ((await listPriorities()).priorities ?? []).map((priority) => priority.id),
    "the live priorities"
  ).toContain(seeded.priority);

  const contexts: BrowserContext[] = [];
  const replays: Replay[] = [];
  try {
    // The shell's requests and live views at every width, each as the first page sent it.
    const shell = new Map<string, SentRequest>();
    const views = new Map<string, LiveSubscribe>();
    let socket: SentRequest | undefined;
    for (const { compact, name, size } of VIEWPORTS) {
      const context = await asUser(browser, "alice", { viewport: size });
      contexts.push(context);
      const first = await pageReads(context, compact, PAIR[0]);
      const second = await pageReads(context, compact, PAIR[1]);
      const none = await pageReads(context, compact, NO_PAGE);
      const both = sharedReads(first, second);
      const at = `at the ${name} width (${size.width} px)`;
      expect(
        [...both.requests.keys()].sort(),
        `${at}, the requests both ${both.address} send are the ones ${NO_PAGE.address}, which ` +
          "draws the shell alone, sends: one more is a read the pair shares beyond the shell, " +
          "one fewer a read of the shell one of them leaves out"
      ).toEqual([...none.requests.keys()].sort());
      expect(
        [...both.views.keys()].sort(),
        `${at}, the kinds of live view both ${both.address} subscribe to are the ones ` +
          `${NO_PAGE.address} subscribes to`
      ).toEqual([...none.views.keys()].sort());
      for (const reads of [first, second]) {
        expect(
          [...reads.requests.keys()].filter((key) => !none.requests.has(key)),
          `${at}, the reads ${reads.address} sends beyond the shell's: a page that sends none ` +
            `is no page of its own beside ${NO_PAGE.address}`
        ).not.toEqual([]);
      }
      console.log(
        `EVERY-PAGE-TABLES ${at}: the shell's requests ${[...both.requests.keys()].join(", ")}; ` +
          `its live views ${[...both.views.keys()].join(", ")}`
      );
      for (const [key, request] of both.requests) {
        if (!shell.has(key)) shell.set(key, request);
      }
      for (const [kind, frame] of both.views) {
        if (!views.has(kind)) views.set(kind, frame);
      }
      socket ??= both.socket;
    }

    expect(
      [...shell.keys()].filter((key) => !key.startsWith("GET ")),
      "requests every page sends that the statements hook cannot serve again: it replays a GET"
    ).toEqual([]);
    for (const key of [...shell.keys()].sort()) {
      const request = shell.get(key);
      if (request !== undefined) await replayed(request, replays);
    }
    if (socket !== undefined) await replayed(socket, replays, "normal", replayFrames(views));

    const inbox = shell.get("GET /api/v1/inbox");
    if (inbox === undefined) {
      throw new Error("No captured common GET /api/v1/inbox to replay cold and warm");
    }
    expect(inbox.headers["dispatch-trees"], "the captured Inbox requests display trees").toBe("1");
    expect(
      contexts.flatMap((context) => context.pages()),
      "every discovery page is closed before the unique reply text reaches the database"
    ).toEqual([]);
    // An API write or an open page's live-event encoding could warm this text before the cold
    // replay. Change only this seeded reply's body through SQL, without reading its new text.
    const body = `An Inbox reply unseen by this process: ${randomUUID()}`;
    const updated = await sql(
      `WITH changed AS (UPDATE comments SET body = ${sqlLiteral(body)} ` +
        `WHERE id = ${sqlLiteral(seeded.askReply)}::uuid RETURNING id) SELECT id FROM changed`
    );
    expect(updated, "the SQL fixture updated the seeded ask-thread reply").toBe(seeded.askReply);
    const cold = await replayed(inbox, replays, "cold");
    const warm = await replayed(inbox, replays, "warm");
    // Resolver fallback can list every relation without this SELECT having run. Check the
    // recorded SQL itself, retaining both replays in the relation-subset check below.
    const textTreeSelect = /\bselect\b[\s\S]*\bfrom\s+text_trees\b/i;
    expect(
      cold.statements.filter((statement) => textTreeSelect.test(statement)),
      "the cold Inbox replay SELECTs text_trees for a text absent from process memory"
    ).not.toEqual([]);
    expect(
      warm.statements.filter((statement) => textTreeSelect.test(statement)),
      "the identical immediate warm Inbox replay makes no text_trees SELECT"
    ).toEqual([]);

    console.log(
      "EVERY-PAGE-TABLES: each request every page sends, and the relations its SQL reads\n" +
        replays
          .map(({ phase, relations, request }) => `${phase} ${request}: ${relations.join(", ")}`)
          .join("\n")
    );
    for (const { reasons, request } of replays) {
      if (reasons.length > 0) {
        console.log(
          `EVERY-PAGE-TABLES: ${request} read as every existing table, for: ${reasons.join("; ")}`
        );
      }
    }

    const unlisted = replays.flatMap(({ reasons, relations, request }) =>
      relations
        .filter((relation) => !listedRelations.has(relation))
        .map((relation) =>
          reasons.length === 0
            ? `${request} reads ${relation}`
            : `${request} reads ${relation}, as every existing table, for: ${reasons.join("; ")}`
        )
    );
    expect(
      unlisted,
      `relations an every-page request reads that ${LIST_PATH} does not list: add each, with the ` +
        "request that reads it as its source"
    ).toEqual([]);
  } finally {
    try {
      await testInfo.attach("every-page requests", {
        body: JSON.stringify(replays, null, 2),
        contentType: "application/json",
      });
    } finally {
      await Promise.all(contexts.map((context) => context.close()));
    }
  }
});
