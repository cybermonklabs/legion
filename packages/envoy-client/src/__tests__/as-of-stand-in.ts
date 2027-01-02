import { generateKeyPairSync } from "node:crypto";
import { mkdirSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { FORM_AS_OF } from "@legion/cipher-client/wire";
import {
  DISPATCH_AS_OF_ABSENT_HEADER,
  DISPATCH_AS_OF_HEADER,
  DISPATCH_AS_OF_TOKEN_NOT_SERVED,
  type SearchResult,
  type SessionAnswer,
  type WhoamiAgent,
} from "@legion/contracts";
import type { AgentStateRow } from "@legion/contracts/dispatch-api-v2";
import { cipherTokenResponse } from "@legion/test-fixtures/cipher-exchange";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { asksForLegion, partsAskedIn } from "../../test/issue-answers";
import { forgetBrokerClients } from "../broker-credential";
import { runDispatchCli } from "../dispatch-cli";
import type { DispatchEnvironment } from "../dispatch-config";
import { resetAdviceMemory } from "../dispatch-execute";
import { forgetShownPictures } from "../dispatch-picture-tools";
import {
  ARTIFACT_ID,
  AT,
  actor,
  askBody,
  askReadBody,
  commentBody,
  coverageBody,
  ISSUE,
  issueReadBody,
  issueResultsBody,
} from "./dispatch-command-surface-responses";
import { fakeSearchResponse } from "./fake-search-response";
import { WHOAMI_NO_CUT } from "./whoami-stand-in";

const SESSION = WHOAMI_NO_CUT.session;
export const OWNER = WHOAMI_NO_CUT.owner;
const HOLDER = "ses-holder";
export const HOLDER_TITLE = "Implementer";

const COMMENT = "c0e00001-0000-4000-8000-000000000001";
const REPLY = "c0e00002-0000-4000-8000-000000000002";
const ASK = "a5c00001-0000-4000-8000-000000000001";
const ASK_REPLY = "c0e00003-0000-4000-8000-000000000003";

const HOUR = 3_600_000;

export type RouteKind = "answers" | "no history" | "caller now";

const ANSWERS_ROUTES = [
  "/api/v2/issues/{key}",
  "/api/v1/issues",
  "/api/v2/issues",
  "/api/v1/issues/{key}/events",
  "/api/v1/artifacts/{id}/events",
  "/api/v1/events/log",
  "/api/v1/issues/{key}/comments",
  "/api/v1/artifacts/{id}/comments",
  "/api/v1/comments/{id}",
  "/api/v1/issues/{key}/messages",
  "/api/v1/comments/{id}/history",
  "/api/v1/messages/{id}/history",
  "/api/v1/issues/{key}/messages/{id}",
  "/api/v1/messages/{id}",
  "/api/v1/issues/{key}/asks",
  "/api/v1/artifacts/{id}/asks",
  "/api/v1/asks/{id}",
  "/api/v1/issues/{key}/artifacts",
  "/api/v1/issues/{key}/artifacts/{slug}",
  "/api/v1/projects/{key}/artifacts",
  "/api/v1/projects/{key}/artifacts/{slug}",
  "/api/v1/agents/{session_id}/artifacts/{slug}",
  "/api/v1/artifacts/{id}",
  "/api/v1/artifacts/{id}/text",
  "/api/v1/artifacts/{id}/versions/{number}",
  "/api/v1/issues/{key}/artifacts/{slug}/blocks",
  "/api/v1/projects/{key}/artifacts/{slug}/blocks",
  "/api/v1/issues/{key}/results",
  "/api/v1/search",
  "/api/v1/search/results",
  "/api/v1/agents/{session_id}/answers",
  "/api/v1/asks/open",
  "/api/v2/me/inbox",
];

const NO_HISTORY_ROUTES = [
  "/api/v2/issues/{key}/comments",
  "/api/v2/artifacts/{id}/comments",
  "/api/v2/comments/{id}",
  "/api/v2/issues/{key}/messages",
  "/api/v2/comments/{id}/corrections",
  "/api/v2/messages/{id}/corrections",
  "/api/v2/messages/{id}",
  "/api/v2/references",
  "/api/v2/issues/{key}/reference-summary",
  "/api/v1/issues/{key}/coverage",
  "/api/v2/agents/states",
  "/api/v2/credential-requests",
];

const WHOAMI_ROUTE = "/api/v1/whoami";

interface MatchedRoute {
  readonly route: string;
  readonly kind: RouteKind;
  readonly params: Readonly<Record<string, string>>;
}

function matchRoute(method: string, pathname: string): MatchedRoute {
  const segments = pathname.split("/").slice(1).map(decodeURIComponent);
  let best: { readonly matched: MatchedRoute; readonly literals: number } | undefined;
  const tables: [readonly string[], RouteKind][] = [
    [ANSWERS_ROUTES, "answers"],
    [NO_HISTORY_ROUTES, "no history"],
    [[WHOAMI_ROUTE], "caller now"],
  ];
  for (const [paths, kind] of tables) {
    for (const path of paths) {
      const parts = path.split("/").slice(1);
      if (parts.length !== segments.length) continue;
      const params: Record<string, string> = {};
      let literals = 0;
      const fits = parts.every((part, index) => {
        const segment = segments[index] ?? "";
        if (part.startsWith("{")) {
          params[part.slice(1, -1)] = segment;
          return true;
        }
        literals += 1;
        return part === segment;
      });
      if (fits && (best === undefined || literals > best.literals)) {
        best = { matched: { route: `${method} ${path}`, kind, params }, literals };
      }
    }
  }
  return best?.matched ?? { route: `${method} ${pathname}`, kind: "no history", params: {} };
}

function iso(ms: number): string {
  return new Date(ms).toISOString();
}

function cutTime(asOf: string): number {
  return Date.parse(asOf.replace(/(T\d{2}:\d{2}:\d{2}),/, "$1."));
}

interface When {
  readonly ms: number;
  readonly cut: string | undefined;
}

interface Answered {
  readonly body: unknown;
  readonly absent?: readonly string[];
}

function presentOnly<T extends Record<string, unknown>>(
  value: T,
  when: When,
  keys: readonly string[]
): T {
  if (when.cut === undefined) return value;
  const kept: Record<string, unknown> = { ...value };
  for (const key of keys) delete kept[key];
  return kept as T;
}

const COMPONENTS_ABSENT = ["/components/ids", "/components/unknown"];

const OPEN_ASKS_ABSENT = [
  "/open_asks/*/question",
  "/open_asks/*/options",
  "/open_asks/*/multiple",
  "/open_asks/*/urgency",
];

const HELD_BY_THE_DESIGN_GATE = {
  start_wait: "approval",
  start_hold_reason: "design_gate",
  legion: {
    issue: ISSUE,
    project: "DSP",
    configured: true,
    state: null,
    read: null,
    runs_revision: 0,
  },
};

function issueRead(when: When, include: readonly string[]): Answered {
  const openAsk = presentOnly(
    {
      ...askBody(),
      id: ASK,
      question: "Which way should the release go?",
      anchor: {
        artifact_id: ARTIFACT_ID,
        block_id: null,
        mark_id: "m1",
        orphaned: false,
        quote: "The workspace opens natively.",
        version: 1,
      },
    },
    when,
    ["question", "options", "multiple", "urgency"]
  );
  const { reach, ...read } = issueReadBody(ISSUE, include);
  const issue = {
    ...read,
    claim: { actor: { kind: "session", id: HOLDER }, at: AT },
    route: "role:implementer",
    last_seq: 1,
    ...(reach === undefined
      ? {}
      : { reach: { ...reach, route_status: "live", route_holder: HOLDER, holder_state: "live" } }),
    components: presentOnly(
      { mode: "explicit", ids: ["cli"], unknown: [], reason: null, inherited_from: null },
      when,
      ["ids", "unknown"]
    ),
    ...(include.includes("open_asks") ? { open_asks: [openAsk] } : {}),
    ...(include.includes("legion") ? HELD_BY_THE_DESIGN_GATE : {}),
  };
  return {
    body: issue,
    absent: [...COMPONENTS_ABSENT, ...(include.includes("open_asks") ? OPEN_ASKS_ABSENT : [])],
  };
}

const EVENTS = [
  {
    id: 100,
    seq: 1,
    issue_key: ISSUE,
    actor,
    created_at: AT,
    type: "issue.created",
    payload: { status: "todo" },
  },
];

const HOLDER_AGENT: AgentStateRow = {
  capabilities: [],
  dir: "/workspace",
  host: "omp",
  last_seen: null,
  machine_id: "machine-1",
  roles: ["implementer"],
  session_id: HOLDER,
  state: "live",
  title: HOLDER_TITLE,
};

function commentParts(when: When) {
  const block = {
    block_id: "b1",
    node: `comment/${COMMENT}#b1`,
    ref: `dispatch://${ISSUE}/comment/${COMMENT}#b-b1`,
    removed: false,
    text: "The quoted words.",
  };
  return {
    comment: presentOnly(
      { ...commentBody(), id: COMMENT, body: "The words before the long edit." },
      when,
      ["body"]
    ),
    replies: [
      {
        ...commentBody(),
        id: REPLY,
        reply_to: COMMENT,
        body: "A reply.",
        reply_block: presentOnly(block, when, ["removed", "text"]),
      },
    ],
  };
}

function commentRead(when: When): Answered {
  return {
    body: commentParts(when),
    absent: ["/comment/body", "/replies/*/reply_block/removed", "/replies/*/reply_block/text"],
  };
}

function askRead(when: When): Answered {
  const ask = {
    ...askBody(),
    id: ASK,
    options: [{ label: "Ship it" }],
  };
  const reply = {
    ...commentBody(),
    id: ASK_REPLY,
    ask_id: ASK,
    body: "The words of the reply before its edit.",
  };
  return {
    body: {
      ...askReadBody(),
      ask: presentOnly(ask, when, ["question", "options", "multiple", "urgency"]),
      replies: [presentOnly(reply, when, ["body"])],
    },
    absent: ["/ask/question", "/ask/options", "/ask/multiple", "/ask/urgency", "/replies/*/body"],
  };
}

function issueListing(when: When): Answered {
  const row = {
    key: ISSUE,
    title: "Native workspace",
    status: "todo",
    priority: 1,
    labels: ["infra"],
    parent: null,
    open_asks: 0,
    claim: { actor: { kind: "session", id: HOLDER }, at: AT },
    route: "role:implementer",
    route_status: "no_holder",
    route_holder: null,
    route_status_reason: null,
    updated_at: AT,
    progress: { tasks: null, children: null },
    components: presentOnly(
      { mode: "explicit", ids: ["cli"], unknown: [], reason: null, inherited_from: null },
      when,
      ["ids", "unknown"]
    ),
  };
  return {
    body: {
      issues: [presentOnly(row, when, ["route_status", "route_holder", "route_status_reason"])],
      total: 1,
      limit: 50,
      offset: 0,
    },
    absent: [
      "/issues/*/route_status",
      "/issues/*/route_holder",
      "/issues/*/route_status_reason",
      "/issues/*/components/ids",
      "/issues/*/components/unknown",
    ],
  };
}

function searchResults(when: When): Answered {
  const hit = {
    kind: "ask",
    owner: { kind: "issue", key: ISSUE, title: "Native workspace", status: "todo" },
    id: ASK,
    snippet: "Which way should the <mark>release</mark> go?",
    rank: 0.5,
    href: `/issues/${ISSUE}/ask/${ASK}`,
    ask: { state: "open" },
  };
  return {
    body: fakeSearchResponse([presentOnly(hit, when, ["href", "snippet"]) as SearchResult]),
    absent: ["/results/*/href", "/results/*/snippet"],
  };
}

const SPEC_TABLE = "| Mode | Opens |\n| --- | --- |\n| native | yes |";
const SPEC_MARKDOWN = `# Spec\n\nThe workspace opens natively.\n\n${SPEC_TABLE}\n`;

function documentText(when: When, blocks: boolean): Answered {
  const text = presentOnly(
    { markdown: SPEC_MARKDOWN, token: "sha256:spec-token", version: 1 },
    when,
    ["token"]
  );
  if (!blocks) return { body: text, absent: ["/token"] };
  const references = { comments: 0, asks: 0 };
  const heading = { id: "intro", type: "heading", from: 0, to: 6, token: "sha256:intro" };
  const paragraph = { id: "p-1", type: "paragraph", from: 8, to: 37, token: "sha256:p-1" };
  const tableFrom = SPEC_MARKDOWN.indexOf(SPEC_TABLE);
  const cell = (row: number, column: number, header: string, words: string) =>
    presentOnly({ id: `c-${row}-${column}`, row, column, header, text: words }, when, ["id"]);
  const row = (index: number, cells: readonly object[]) =>
    presentOnly({ id: `r-${index}`, index, cells }, when, ["id"]);
  const table = {
    id: "modes",
    type: "table",
    from: tableFrom,
    to: tableFrom + SPEC_TABLE.length,
    token: "sha256:modes",
    table: {
      rows: [
        row(0, [cell(0, 0, "Mode", "Mode"), cell(0, 1, "Opens", "Opens")]),
        row(1, [cell(1, 0, "Mode", "native"), cell(1, 1, "Opens", "yes")]),
      ],
    },
  };
  return {
    body: {
      ...text,
      blocks: [
        presentOnly({ ...heading, references }, when, ["token", "references"]),
        presentOnly({ ...paragraph, references }, when, ["token", "id", "references"]),
        presentOnly({ ...table, references }, when, ["token", "references"]),
      ],
    },
    absent: [
      "/token",
      "/blocks/*/token",
      "/blocks/*/embedding",
      "/blocks/*/id",
      "/blocks/*/references",
      "/blocks/*/table/rows/*/id",
      "/blocks/*/table/rows/*/cells/*/id",
    ],
  };
}

function results(when: When): Answered {
  const body = issueResultsBody();
  return {
    body: {
      ...body,
      checks: body.checks.map((check) =>
        presentOnly(
          {
            ...check,
            results: check.results.map((result) =>
              presentOnly({ ...result, currency: { answer: "current" } }, when, [
                "commit_stands",
                "check_words_moved",
                "currency",
              ])
            ),
          },
          when,
          [
            "compared_with",
            "compared_nothing",
            "pass_stands",
            "ci",
            "ci_unread",
            "version",
            "sha256",
            "repo",
          ]
        )
      ),
    },
    absent: [
      "/checks/*/compared_with",
      "/checks/*/compared_nothing",
      "/checks/*/pass_stands",
      "/checks/*/ci",
      "/checks/*/ci_unread",
      "/checks/*/results/*/commit_stands",
      "/checks/*/results/*/currency",
      "/checks/*/version",
      "/checks/*/sha256",
      "/checks/*/results/*/check_words_moved",
      "/checks/*/repo",
    ],
  };
}

function sessionMessage(id: string, at: number, text: string): SessionAnswer {
  return {
    kind: "message",
    relation: "sent_you_a_message",
    id,
    at: iso(at),
    author: { kind: "user", id: "cy@example.com" },
    text,
    owner: null,
    ref: null,
    href: `/agents/${SESSION}/live`,
  };
}

function answers(when: When): Answered {
  const answered: SessionAnswer = {
    kind: "answer",
    relation: "answered_your_ask",
    id: ASK,
    at: iso(when.ms - HOUR),
    author: { kind: "user", id: "cy@example.com" },
    text: "The words of an hour before.",
    selected: ["Ship it"],
    ask: presentOnly({ id: ASK, question: "Which way should the release go?" }, when, ["question"]),
    owner: { issue: { key: ISSUE, title: "Native workspace" } },
    ref: `dispatch://${ISSUE}/ask/${ASK}`,
    href: `/issues/${ISSUE}/asks/${ASK}`,
  };
  return {
    body: {
      session_id: SESSION,
      since: iso(when.ms - 72 * HOUR),
      total: 2,
      items: [
        answered,
        sessionMessage("m-old", when.ms - 80 * HOUR, "The words of 80 hours before."),
      ],
    },
    absent: ["/items/*/ask/question"],
  };
}

export const ASK_OPENED = "2026-11-01T09:30:00Z";

function openAsk(id: string, waitingOn: string, when: When) {
  return {
    id,
    kind: "question",
    question: `Which way, ${id}?`,
    priority: 1,
    urgency: "med",
    created_at: ASK_OPENED,
    age_seconds: Math.floor((when.ms - Date.parse(ASK_OPENED)) / 1000),
    human_replied: false,
    last_reply: null,
    owner: { issue: { key: ISSUE, title: "Native workspace" } },
    ref: `dispatch://${ISSUE}/ask/${id}`,
    waiting_on: waitingOn,
    waiting_on_person: OWNER,
  };
}

function openAsks(when: When): Answered {
  const asks = [
    openAsk("ask-human", "human", when),
    presentOnly(openAsk("ask-agent", "agent", when), when, ["waiting_on_person"]),
  ];
  return {
    body: {
      session_id: SESSION,
      as_of: iso(when.ms),
      opened_since: false,
      count: asks.length,
      waiting_on_human: 1,
      waiting_on_agent: 1,
      asks,
    },
    absent: ["/asks/*/waiting_on_person"],
  };
}

function inboxRow(id: string, key: string, waitingOn: string, snoozedUntil: number | null) {
  return {
    id,
    issue_key: key,
    issue: { key, title: `Issue ${key}`, assignee: OWNER },
    author: { kind: "session", id: "ses-9" },
    kind: "question",
    question: `Question of ${key}?`,
    options: [],
    multiple: false,
    urgency: "med",
    anchor: null,
    state: "open",
    answer: null,
    opened_event_id: 1,
    created_at: AT,
    edited_at: null,
    priority: 1,
    waiting_on: waitingOn,
    snoozed_until: snoozedUntil === null ? null : iso(snoozedUntil),
    thread: { replies: [], edits: [], answers: [], followers: [] },
  };
}

function inbox(when: When): Answered {
  const rows = [
    inboxRow("11111111-1111-4111-8111-111111111111", "DSP-11", "human", null),
    inboxRow("22222222-2222-4222-8222-222222222222", "DSP-12", "human", when.ms + 24 * HOUR),
    inboxRow("33333333-3333-4333-8333-333333333333", "DSP-13", "human", when.ms - 24 * HOUR),
    presentOnly(inboxRow("44444444-4444-4444-8444-444444444444", "DSP-14", "agent", null), when, [
      "question",
      "options",
      "multiple",
      "urgency",
    ]),
  ];
  const asks = rows.map((row) => ({
    kind: "ask",
    type: "question",
    at: iso(when.ms),
    ask: presentOnly(row, when, ["snoozed_until"]),
  }));
  const threads =
    when.cut === undefined
      ? myReplies(when.ms).map((thread) => ({
          kind: "thread",
          type: "thread",
          at: thread.reply.created_at,
          thread,
        }))
      : [];
  const items = [...asks, ...threads];
  return {
    body: {
      items,
      counts: {
        asks_waiting: 3,
        threads_unread: threads.length,
        needs_you: 3 + threads.length,
        by_type: {},
      },
      total: items.length,
    },
    absent: [
      "/items/*/ask/snoozed_until",
      "/items/*/ask/question",
      "/items/*/ask/options",
      "/items/*/ask/multiple",
      "/items/*/ask/urgency",
      "/items/*/thread",
      "/total",
      "/counts/asks_waiting",
      "/counts/threads_unread",
      "/counts/needs_you",
      "/counts/by_type",
    ],
  };
}

function myReplies(now: number) {
  return [
    {
      kind: "comment",
      thread_id: "66666666-6666-4666-8666-666666666666",
      ref: "/issues/DSP-16/comments/66666666-6666-4666-8666-666666666666",
      subject: "The staging box lost its disk again",
      issue: { key: "DSP-16", title: "Staging keeps falling over" },
      priority: 2,
      project: "DSP",
      read_through: iso(now - 30 * 60_000),
      unread: true,
      unread_count: 1,
      reply: {
        id: "99999999-9999-4999-8999-999999999999",
        kind: "reply",
        author: { kind: "user", id: "bob@example.com" },
        first_line: "I swapped the disk.",
        created_at: iso(now - 5 * 60_000 - 30_000),
      },
    },
  ];
}

function answerFor(
  route: string,
  params: Readonly<Record<string, string>>,
  query: URLSearchParams,
  when: When
): Answered | undefined {
  switch (route) {
    case "GET /api/v1/issues":
      return issueListing(when);
    case "GET /api/v2/issues/{key}":
      return params["key"] === ISSUE ? issueRead(when, partsAskedIn(query)) : undefined;
    case "GET /api/v1/issues/{key}/events": {
      const after = Number(query.get("after") ?? 0);
      return { body: EVENTS.filter((event) => event.seq > after) };
    }
    case "GET /api/v1/issues/{key}/comments":
      return { body: [] };
    case "GET /api/v1/comments/{id}":
      return params["id"] === COMMENT ? commentRead(when) : undefined;
    case "GET /api/v2/issues/{key}/comments":
      return { body: { items: [], total: 0, limit: 200, offset: 0 } };
    case "GET /api/v2/comments/{id}": {
      if (params["id"] !== COMMENT) return undefined;
      const { comment, replies } = commentParts(when);
      return { body: { ...comment, replies } };
    }
    case "GET /api/v1/asks/{id}":
      return params["id"] === ASK ? askRead(when) : undefined;
    case "GET /api/v1/artifacts/{id}/text":
      return documentText(when, query.get("blocks") === "true");
    case "GET /api/v1/issues/{key}/results":
      return results(when);
    case "GET /api/v1/search":
    case "GET /api/v1/search/results":
      return searchResults(when);
    case "GET /api/v1/agents/{session_id}/answers":
      return answers(when);
    case "GET /api/v1/asks/open":
      return openAsks(when);
    case "GET /api/v2/me/inbox":
      return inbox(when);
    case "GET /api/v2/references":
      return {
        body: {
          node: { kind: "issue", id: query.get("to") ?? query.get("from") ?? "" },
          items: [],
          total: 0,
        },
      };
    case "GET /api/v2/issues/{key}/reference-summary": {
      const none = { deliberate: [], mentions: { items: [], total: 0, limit: 50, offset: 0 } };
      return { body: { links: none, linked_from: none } };
    }
    case "GET /api/v1/issues/{key}/coverage":
      return { body: coverageBody() };
    case "GET /api/v2/agents/states":
      return { body: { items: [HOLDER_AGENT], total: 1, limit: 100, offset: 0 } };
    case "GET /api/v2/credential-requests":
      return { body: { items: [], total: 0, limit: 200, offset: 0 } };
  }
  return undefined;
}

export interface Call {
  readonly text: string;
  readonly method: string;
  readonly route: string;
  readonly kind: RouteKind;
  readonly asOf: readonly string[];
}

export interface StandInOptions {
  readonly whoamiCut?: string;
  readonly credential?: "traded" | "token file" | { readonly tradedAt: string };
  readonly legionIssue?: string;
  readonly legacyCheckoutConfig?: boolean;
  readonly acknowledges?: boolean;
  readonly refuseAtCut?: () => Response | undefined;
  readonly omitSessionAnswers?: boolean;
}

export interface Run {
  readonly code: number;
  readonly stdout: string;
  readonly stderr: string;
  readonly calls: readonly Call[];
}

export function refusal(status: number, code: string, error: string): Response {
  return Response.json({ code, error }, { status });
}

export function brokerCut(ms: number): string {
  return iso(ms).replace(/Z$/, "000Z");
}

function secretPresented({ credential }: StandInOptions, secret: string): string {
  if (credential === undefined) return `Bearer ${secret}`;
  return credential === "token file" ? `DPoP ${secret}` : secret;
}

function credentialEnvironment(
  { credential }: StandInOptions,
  secret: string,
  brokerUrl: string,
  directory: string
): DispatchEnvironment {
  if (credential === undefined) return { DISPATCH_TOKEN: secret };
  const file = join(directory, "token");
  if (credential === "token file") {
    const { privateKey } = generateKeyPairSync("ec", { namedCurve: "P-256" });
    writeFileSync(join(directory, "key.pem"), privateKey.export({ type: "pkcs8", format: "pem" }));
    writeFileSync(
      file,
      JSON.stringify({
        access_token: secret,
        token_type: "DPoP",
        expires_at: iso(Date.now() + HOUR),
        session: SESSION,
      })
    );
    return {
      AGENT_SECRETS_URL: brokerUrl,
      AGENT_SECRETS_MACHINE_IDENTITY: "token-file",
      AGENT_SECRETS_KEY_DIR: directory,
      AGENT_SECRETS_SESSION: SESSION,
      CIPHER_TOKEN_FILE: file,
    };
  }
  writeFileSync(file, secret);
  return {
    AGENT_SECRETS_URL: brokerUrl,
    AGENT_SECRETS_MACHINE_IDENTITY: "kubernetes",
    AGENT_SECRETS_MACHINE_TOKEN_FILE: file,
    ...(credential === "traded"
      ? {}
      : { DISPATCH_TOKEN_BROKER_READ: "1", DISPATCH_TOKEN_BROKER_AS_OF: credential.tradedAt }),
  };
}

export interface AsOfStandIn {
  run(argv: readonly string[], options?: StandInOptions): Promise<Run>;
  stop(): void;
}

export function startAsOfStandIn(name: string): AsOfStandIn {
  const makeDirectory = temporaryDirectories(name);
  const runs = new Map<string, { readonly calls: Call[]; readonly options: StandInOptions }>();
  const trade = async (request: Request): Promise<Response> => {
    const form = new URLSearchParams(await request.text());
    const held = runs.get(form.get("subject_token") ?? "");
    if (held === undefined) return refusal(401, "UNAUTHORIZED", "the subject token is no run's");
    const asOf = form.get(FORM_AS_OF);
    const token = fixtureSecret("broker");
    runs.set(`DPoP ${token}`, {
      calls: held.calls,
      options:
        asOf === null ? held.options : { ...held.options, whoamiCut: brokerCut(cutTime(asOf)) },
    });
    return cipherTokenResponse(token, 600);
  };
  const server = Bun.serve({
    port: 0,
    fetch(request) {
      const url = new URL(request.url);
      if (url.pathname === "/v1/oauth/token") return trade(request);
      const held = runs.get(request.headers.get("Authorization") ?? "");
      if (held === undefined) return refusal(401, "UNAUTHORIZED", "the bearer is no run's");
      const { route, params, ...matched } = matchRoute(request.method, url.pathname);
      const kind = asksForLegion(url.searchParams) ? "no history" : matched.kind;
      const asOf = url.searchParams.getAll("as_of");
      const call: Call = {
        text: `${request.method} ${url.pathname}${url.search}`,
        method: request.method,
        route,
        kind,
        asOf,
      };
      held.calls.push(call);
      const { options } = held;
      if (kind === "caller now") {
        return Response.json({
          ...WHOAMI_NO_CUT,
          cut: options.whoamiCut ?? null,
        } satisfies WhoamiAgent);
      }
      const tokenCut = options.whoamiCut;
      if (tokenCut !== undefined && kind === "no history") {
        return refusal(
          403,
          DISPATCH_AS_OF_TOKEN_NOT_SERVED,
          `this token reads Dispatch as of ${tokenCut}; ${route} holds no past answer`
        );
      }
      const cut = tokenCut ?? asOf[0];
      const acknowledged =
        cut !== undefined && kind === "answers" && options.acknowledges !== false;
      if (acknowledged) {
        const refused = options.refuseAtCut?.();
        if (refused !== undefined) return refused;
        if (
          route === "GET /api/v2/issues/{key}" &&
          partsAskedIn(url.searchParams).includes("reach")
        ) {
          return refusal(400, "AS_OF_NOT_SERVED", "include=reach holds no past answer");
        }
      }
      const when: When = acknowledged
        ? { ms: cutTime(cut), cut }
        : { ms: Date.now(), cut: undefined };
      const answered =
        acknowledged &&
        options.omitSessionAnswers === true &&
        route === "GET /api/v1/agents/{session_id}/answers"
          ? {
              body: { session_id: SESSION, since: iso(when.ms - 72 * HOUR) },
              absent: ["/items", "/total"],
            }
          : answerFor(route, params, url.searchParams, when);
      if (answered === undefined) {
        return refusal(404, "NOT_FOUND", `the stand-in holds nothing at ${route}`);
      }
      const response = Response.json(answered.body);
      if (acknowledged) {
        response.headers.set(DISPATCH_AS_OF_HEADER, brokerCut(when.ms));
        if ((answered.absent ?? []).length > 0) {
          response.headers.set(DISPATCH_AS_OF_ABSENT_HEADER, (answered.absent ?? []).join(","));
        }
      }
      return response;
    },
  });
  return {
    async run(argv, options = {}) {
      const calls: Call[] = [];
      resetAdviceMemory();
      forgetBrokerClients();
      forgetShownPictures(SESSION);
      const stateDir = makeDirectory();
      if (options.legacyCheckoutConfig) {
        mkdirSync(join(stateDir, ".opencode"));
        writeFileSync(join(stateDir, ".opencode", "envoy.json"), "{}");
      }
      const url = `http://127.0.0.1:${server.port}`;
      const secret = fixtureSecret("dsp");
      runs.set(secretPresented(options, secret), { calls, options });
      let stdout = "";
      let stderr = "";
      const code = await runDispatchCli(
        argv,
        {
          HOME: stateDir,
          DISPATCH_URL: url,
          ...credentialEnvironment(options, secret, url, stateDir),
          DISPATCH_STATE_DIR: stateDir,
          DISPATCH_HOST: "omp",
          DISPATCH_SESSION_ID: SESSION,
          LEGION_ISSUE: options.legionIssue,
        },
        {
          stdout: (text) => {
            stdout += text;
          },
          stderr: (text) => {
            stderr += text;
          },
          readText: () => "",
          cwd: stateDir,
        }
      );
      return { code, stdout, stderr, calls: [...calls] };
    },
    stop() {
      server.stop(true);
    },
  };
}

export const READ_FORMS = {
  issue: ["read", "--issue", ISSUE],
  comment: ["read", "--ref", `dispatch://${ISSUE}/comment/${COMMENT}`],
  ask: ["read", "--ref", `dispatch://${ISSUE}/ask/${ASK}`],
  document: ["doc-read", "--issue", ISSUE],
  blocks: ["doc-read", "--issue", ISSUE, "--blocks"],
  search: ["search", "--query", "astrolabe"],
  answers: ["answers"],
  openAsks: ["open-asks"],
  inbox: ["inbox"],
  results: ["results", "--issue", ISSUE],
} as const satisfies Record<string, readonly string[]>;

export const READ_COMMANDS = [
  READ_FORMS.issue,
  READ_FORMS.blocks,
  READ_FORMS.search,
  READ_FORMS.answers,
  READ_FORMS.openAsks,
  READ_FORMS.inbox,
  READ_FORMS.results,
] as const;

export function callsAtCutProblems(run: Run, cut: string): string[] {
  const [first] = run.calls;
  return [
    ...(first?.kind === "caller now"
      ? []
      : [`the first call was ${first?.text ?? "none"}, not GET /api/v1/whoami`]),
    ...run.calls.flatMap((call) => {
      if (call.method !== "GET") return [`${call.text}: a read command wrote`];
      if (call.kind === "no history") return [`${call.text}: a route that holds no history`];
      if (call.kind === "caller now") {
        return call.asOf.length === 0 ? [] : [`${call.text}: whoami was sent as_of`];
      }
      const [sent, ...more] = call.asOf;
      if (sent === undefined) return [`${call.text}: sent no as_of, not ${cut}`];
      if (more.length > 0) return [`${call.text}: sent as_of ${call.asOf.length} times`];
      return cutTime(sent) === cutTime(cut) ? [] : [`${call.text}: as_of=${sent}, not ${cut}`];
    }),
  ];
}

export function routesCalled(run: Run, kind: RouteKind): string[] {
  return [
    ...new Set(run.calls.filter((call) => call.kind === kind).map((call) => call.route)),
  ].sort();
}

export function leftOutParts(output: string, cut: string): string[] | undefined {
  const head = `Left out at ${cut}: `;
  const line = output.split("\n").find((candidate) => candidate.startsWith(head));
  return line?.slice(head.length).split(", ").sort();
}
