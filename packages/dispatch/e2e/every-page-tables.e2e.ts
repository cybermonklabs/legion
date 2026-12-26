/** @stack real only the running shell identifies its every-page requests, and the real server's
 *  statements hook attributes their SQL on the migrated catalog. */
import { randomUUID } from "node:crypto";
import { readFileSync } from "node:fs";

import {
  DISPATCH_WEB_BUILD_HEADER,
  DISPATCH_WEB_CAPABILITIES_HEADER,
  INBOX_THREAD_KINDS,
} from "@legion/contracts";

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
import { expectQueriesSettled, watchApiRequests } from "./traffic";
import { asUser } from "./users";

const EVERY_PAGE_TABLES_FILE = new URL(
  "../../envoy/cmd/dispatch-migration-locks/every_page_tables.json",
  import.meta.url
);
const LIST_PATH = EVERY_PAGE_TABLES_FILE.pathname;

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

async function relationIdentities(observed: readonly string[]): Promise<{
  readonly listed: ReadonlySet<number>;
  readonly observed: ReadonlyMap<string, number | null>;
}> {
  const entries = [
    ...[...listedRelations.keys()].map((name) => ({ name, listed: true })),
    ...observed.map((name) => ({ name, listed: false })),
  ];
  const result = await sql(
    `with entries as (select name, listed, pg_catalog.parse_ident(name) as parts ` +
      `from pg_catalog.jsonb_to_recordset(${sqlLiteral(JSON.stringify(entries))}::pg_catalog.jsonb) ` +
      `as entry(name pg_catalog.text, listed pg_catalog.bool)), resolved as (` +
      `select name, listed, pg_catalog.to_regclass(case when pg_catalog.cardinality(parts)=1 ` +
      `then pg_catalog.format('public.%I',parts[1]) else name end)::pg_catalog.oid::pg_catalog.int8 as oid from entries) ` +
      `select pg_catalog.jsonb_build_object(` +
      `'listed',coalesce(pg_catalog.jsonb_agg(oid) filter(where listed and oid is not null),'[]'::pg_catalog.jsonb),` +
      `'observed',coalesce(pg_catalog.jsonb_object_agg(name,oid) filter(where not listed),'{}'::pg_catalog.jsonb)) from resolved`
  );
  const parsed = JSON.parse(result) as {
    listed: number[];
    observed: Record<string, number | null>;
  };
  return { listed: new Set(parsed.listed), observed: new Map(Object.entries(parsed.observed)) };
}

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
  "browser_principals",
  "github_connections",
  "text_trees",
  "event_horizon",
  "issue_resolved",
] as const;

const COMPACT_QUERY = "(width < 80rem)";

const VIEWPORTS = [
  { compact: false, name: "desktop", size: { height: 900, width: 1440 } },
  { compact: true, name: "compact", size: { height: 768, width: 1024 } },
] as const;

interface PageAddress {
  readonly address: string;
  readonly heading: string;
}

const PAIR = [
  { address: "/agents/broadcasts", heading: "Broadcasts" },
  { address: "/priorities", heading: "Priorities" },
] as const satisfies readonly PageAddress[];

const NO_PAGE: PageAddress = {
  address: "/every-page-tables-names-no-page",
  heading: "Page not found",
};

const REPLAYED_HEADERS = [
  "dispatch-trees",
  DISPATCH_WEB_BUILD_HEADER.toLowerCase(),
  DISPATCH_WEB_CAPABILITIES_HEADER.toLowerCase(),
];

interface SentRequest {
  readonly method: string;
  readonly path: string;
  readonly headers: Readonly<Record<string, string>>;
  readonly client: BrowserContext["request"];
}

interface PageReads {
  readonly address: string;
  readonly requests: ReadonlyMap<string, SentRequest>;
  readonly socket: SentRequest | undefined;
  readonly views: ReadonlyMap<string, LiveSubscribe>;
}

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
    await expectQueriesSettled(page, traffic, () =>
      expect
        .poll(() => sockets.received.includes("events_start"), {
          message: `${address} never started its event feed: no events_start reached its live socket`,
          timeout: 30_000,
        })
        .toBe(true)
    );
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

function sharedReads(first: PageReads, second: PageReads): PageReads {
  return {
    address: `${first.address} and ${second.address}`,
    requests: new Map([...first.requests].filter(([key]) => second.requests.has(key))),
    socket: second.socket === undefined ? undefined : first.socket,
    views: new Map([...first.views].filter(([kind]) => second.views.has(kind))),
  };
}

function replayFrames(views: ReadonlyMap<string, LiveSubscribe>): string[] {
  const taken = new Set<string>();
  return [...views.values()].map((frame) => {
    const sub = taken.has(frame.sub) ? `${frame.sub}-${frame.view.kind}` : frame.sub;
    taken.add(sub);
    return JSON.stringify({ ...frame, sub });
  });
}

interface Replay {
  readonly request: string;
  readonly phase: "normal" | "cold" | "warm";
  readonly method: string;
  readonly path: string;
  readonly login: "alice";
  readonly headers: Readonly<Record<string, string>>;
  readonly frames?: readonly string[];
  readonly status: number;
  readonly error_code: string;
  readonly relations: readonly string[];
  readonly reasons: readonly string[];
  readonly statements: readonly string[];
}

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
  expect
    .soft(
      { refusal: answer.error_code ?? "", served },
      `${name}, served again through the statements hook, answered ${answer.status} ` +
        `${answer.error_code ?? ""} rather than ${wanted}, so what it read is no page's`
    )
    .toEqual({ refusal: "", served: true });
  return replay;
}

const AGENT_SESSION = "01a0e200-8275-7473-acc5-00000000000e";

async function seedTheShell() {
  const [, priority] = await Promise.all([
    createProject({ key: "SHELL", name: "Shell" }),
    createPriority({ owner: "alice", title: "Keep every page quick" }),
    setLiveSessions([listedSession(AGENT_SESSION, "Builder")]),
  ]);
  const [issue] = await Promise.all([
    createIssue({
      advances: [priority.id],
      project: "SHELL",
      title: "Every page reads the shell",
    }),
    seedUnreadReply(AGENT_SESSION, "The shell reads the same requests on every page."),
  ]);
  await patchIssue(issue.key, { route: `session:${AGENT_SESSION}` });
  const [, ask, root] = await Promise.all([
    putIssueState(issue.key, { pinned: true }),
    createAsk(issue.key, { question: "Which pages share the shell?" }, { as: "agent" }),
    createComment(issue.key, { body: "Is the sidebar shell?" }, { login: "bob" }),
  ]);
  const [askReply] = await Promise.all([
    createComment(
      issue.key,
      { ask_id: ask.id, body: "Every page but an issue's frame." },
      { login: "bob" }
    ),
    createComment(issue.key, { body: "On a desktop, yes.", reply_to: root.id }),
  ]);
  await createComment(issue.key, { body: "And compact?", reply_to: root.id }, { login: "bob" });
  return { ask: ask.id, askReply: askReply.id, issue: issue.key, priority: priority.id };
}

test("every relation the shell's every-page requests read, at the desktop and the compact width, is on the migration lock job's list", async ({
  browser,
}, testInfo) => {
  expect(
    NAMED_RELATIONS.filter((relation) => !listedRelations.has(relation)),
    `the relations ${LIST_PATH} holds whatever the shell sends`
  ).toEqual([]);

  const seeded = await seedTheShell();
  const [asks, unread, agents, state, priorities] = await Promise.all([
    getInbox(),
    listMyReplies({ kind: INBOX_THREAD_KINDS }),
    getAgentStates(),
    getMyState(),
    listPriorities(),
  ]);
  expect(
    asks.map((row) => row.id),
    "the Inbox lists the open ask"
  ).toContain(seeded.ask);
  expect(
    [...new Set((unread.rows ?? []).map((row) => row.kind))].sort(),
    "alice's unread rows hold a person's reply, a Reply row of a comment, and an agent's"
  ).toEqual(["agent", "comment"]);
  expect(agents[AGENT_SESSION]?.unread_replies, "the agent's reply").toBe(1);
  expect(state[seeded.issue]?.pinned, "alice's pin of the issue").toBe(true);
  expect(
    (priorities.priorities ?? []).map((priority) => priority.id),
    "the live priorities"
  ).toContain(seeded.priority);

  const contexts: BrowserContext[] = [];
  const replays: Replay[] = [];
  try {
    const shell = new Map<string, SentRequest>();
    const views = new Map<string, LiveSubscribe>();
    let socket: SentRequest | undefined;
    let inbox: SentRequest | undefined;
    for (const { compact, name, size } of VIEWPORTS) {
      const context = await asUser(browser, "alice", { viewport: size });
      contexts.push(context);
      const [first, second, none] = await Promise.all([
        pageReads(context, compact, PAIR[0]),
        pageReads(context, compact, PAIR[1]),
        pageReads(context, compact, NO_PAGE),
      ]);
      const both = sharedReads(first, second);
      const at = `at the ${name} width (${size.width} px)`;
      expect
        .soft(
          [...both.requests.keys()].sort(),
          `${at}, the requests both ${both.address} send are the ones ${NO_PAGE.address}, which ` +
            "draws the shell alone, sends: one more is a read the pair shares beyond the shell, " +
            "one fewer a read of the shell one of them leaves out"
        )
        .toEqual([...none.requests.keys()].sort());
      expect
        .soft(
          [...both.views.keys()].sort(),
          `${at}, the kinds of live view both ${both.address} subscribe to are the ones ` +
            `${NO_PAGE.address} subscribes to`
        )
        .toEqual([...none.views.keys()].sort());
      for (const reads of [first, second]) {
        expect
          .soft(
            [...reads.requests.keys()].filter((key) => !none.requests.has(key)),
            `${at}, the reads ${reads.address} sends beyond the shell's: a page that sends none ` +
              `is no page of its own beside ${NO_PAGE.address}`
          )
          .not.toEqual([]);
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
      if (inbox === undefined) {
        const inboxPage = await pageReads(context, compact, { address: "/", heading: "Inbox" });
        inbox = [...inboxPage.requests.values()].find(
          (request) => request.method === "GET" && request.path.split("?")[0] === "/api/v1/inbox"
        );
      }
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
    const normal = replays.filter(({ phase }) => phase === "normal");
    const identities = await relationIdentities([
      ...new Set(normal.flatMap(({ relations }) => relations)),
    ]);
    const unresolved = normal
      .filter(({ reasons }) => reasons.length > 0)
      .map(({ request, reasons }) => ({ request, reasons }));
    const unlisted = normal
      .filter(({ reasons }) => reasons.length === 0)
      .flatMap(({ relations, request }) =>
        relations
          .filter((relation) => {
            const oid = identities.observed.get(relation);
            return oid === undefined || oid === null || !identities.listed.has(oid);
          })
          .map((relation) => `${request} reads ${relation}`)
      );
    const subset = { unresolved, unlisted };
    console.log(
      `EVERY-PAGE-SUBSET ${JSON.stringify({
        ...subset,
        status: unresolved.length > 0 ? "unresolved" : unlisted.length > 0 ? "unlisted" : "listed",
      })}`
    );
    await testInfo.attach("every-page subset", {
      body: JSON.stringify(subset, null, 2),
      contentType: "application/json",
    });
    expect
      .soft(
        subset,
        `relations an every-page request reads that ${LIST_PATH} does not list, or requests ` +
          "whose attribution is unresolved: resolve each request, and add each unlisted relation " +
          "with the request that reads it as its source"
      )
      .toEqual({ unresolved: [], unlisted: [] });
    const pinned = replays.find(
      ({ phase, method, path }) =>
        phase === "normal" && method === "GET" && path === "/api/v1/issues?pinned=true"
    );
    expect.soft(pinned, "the shell captured and replayed its pinned-issues request").toBeDefined();
    expect
      .soft(pinned?.reasons, "the routed pinned issue has no unresolved SQL attribution")
      .toEqual([]);
    expect
      .soft(
        pinned?.statements.filter((statement) =>
          /\b(?:from|join)\s+route_roster\b/i.test(statement)
        ) ?? [],
        "the shell's pinned-issues replay reads the stored listener roster"
      )
      .not.toEqual([]);
    expect
      .soft(pinned?.relations, "the routed pinned issue's stored-roster dependency")
      .toContain("route_roster");

    if (inbox === undefined) {
      throw new Error("No captured GET /api/v1/inbox from the auxiliary Inbox page");
    }
    expect(inbox.headers["dispatch-trees"], "the captured Inbox requests display trees").toBe("1");
    expect(
      contexts.flatMap((context) => context.pages()),
      "every discovery page is closed before the unique reply text reaches the database"
    ).toEqual([]);
    const body = `An Inbox reply unseen by this process: ${randomUUID()}`;
    const updated = await sql(
      `WITH changed AS (UPDATE comments SET body = ${sqlLiteral(body)} ` +
        `WHERE id = ${sqlLiteral(seeded.askReply)}::uuid RETURNING id) SELECT id FROM changed`
    );
    expect(updated, "the SQL fixture updated the seeded ask-thread reply").toBe(seeded.askReply);
    const cold = await replayed(inbox, replays, "cold");
    const warm = await replayed(inbox, replays, "warm");
    const textTreeSelect = /\bselect\b[\s\S]*\bfrom\s+text_trees\b/i;
    expect
      .soft(
        cold.statements.filter((statement) => textTreeSelect.test(statement)),
        "the cold Inbox replay SELECTs text_trees for a text absent from process memory"
      )
      .not.toEqual([]);
    expect
      .soft(
        warm.statements.filter((statement) => textTreeSelect.test(statement)),
        "the identical immediate warm Inbox replay makes no text_trees SELECT"
      )
      .toEqual([]);

    console.log(
      "EVERY-PAGE-TABLES: each request every page sends, and the relations its SQL reads\n" +
        replays
          .filter(({ phase }) => phase === "normal")
          .map(({ phase, relations, request }) => `${phase} ${request}: ${relations.join(", ")}`)
          .join("\n")
    );
    console.log(
      "AUXILIARY-INBOX-TABLES: the captured Inbox request replayed cold and warm\n" +
        [cold, warm]
          .map(({ phase, relations, request }) => `${phase} ${request}: ${relations.join(", ")}`)
          .join("\n")
    );
    for (const { reasons, request, phase } of replays) {
      expect
        .soft(reasons, `${phase} ${request} has no unresolved relation attribution`)
        .toEqual([]);
    }
  } finally {
    try {
      console.log(`EVERY-PAGE-REPLAYS ${JSON.stringify(replays)}`);
      await testInfo.attach("every-page requests", {
        body: JSON.stringify(replays, null, 2),
        contentType: "application/json",
      });
    } finally {
      await Promise.all(contexts.map((context) => context.close()));
    }
  }
});
