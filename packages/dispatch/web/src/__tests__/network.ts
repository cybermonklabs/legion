import type { WhoamiUser } from "@legion/contracts";
import { INBOX_THREAD_KINDS } from "@legion/contracts/dispatch-api-constants";
import type { ArtifactV2, MeInboxEntry, PageOfArtifactV2 } from "@legion/contracts/dispatch-api-v2";
import { FetchInterceptor } from "@mswjs/interceptors/fetch/web";
import { XMLHttpRequestInterceptor } from "@mswjs/interceptors/XMLHttpRequest/web";
import { http, type RequestHandler } from "msw";
import { defineNetwork, InterceptorSource } from "msw/experimental";
import {
  ApiError,
  api,
  isArtifactDeleted,
  isArtifactNotFound,
  type MyInboxRead,
} from "../api/client";
import { rowLabelsOf } from "../api/inbox-one-read";
import type { ReadMember } from "../features/refs/reference-reads-together";
import { namedRow, pageOfRows } from "./document-rows";
import { prioritiesAnswer } from "./priorities-answer";
import { TEST_ORIGIN } from "./register-dom";

const reached: string[] = [];

export function requestsThatReachedNetwork(): string[] {
  return reached.splice(0);
}

const shellHandlers: RequestHandler[] = [
  http.get("/auth/whoami", () =>
    Response.json({ code: "NO_IDENTITY", error: "no identity" }, { status: 401 })
  ),
  http.get("/api/v1/whoami", () =>
    Response.json({
      kind: "user",
      login: "alice",
      scopes: ["person", "approve", "p0", "issue-create"],
    } satisfies WhoamiUser)
  ),
  http.get("/api/v2/me", () =>
    Response.json({
      kind: "user",
      person: "alice",
      scopes: ["person", "approve", "p0", "issue-create"],
      member_kind: "full",
      admin: false,
      cut: null,
      project: null,
      project_scope: null,
      service: null,
      session: null,
      sign_in_required: false,
    })
  ),
  http.get("/api/v2/members", () =>
    Response.json({ code: "ADMIN_REQUIRED", error: "Administrator required" }, { status: 403 })
  ),
  http.get("/api/v1/agents", () => Response.json([])),
  http.get("/api/v2/agents/states", () =>
    Response.json({ items: [], limit: 100, offset: 0, total: 0 })
  ),
  http.get("/api/v2/agents/pods", () =>
    Response.json({ items: [], limit: 100, offset: 0, total: 0 })
  ),
  http.get("/api/v1/projects", () => Response.json([])),
  http.get("/api/v1/projects/:key/legion/daemon", () => Response.json(null)),
  http.get("/api/v1/me/replies", () => Response.json({ rows: [], total: 0, limit: 50, offset: 0 })),
  http.get("/api/v1/inbox", () => Response.json([])),
  http.get("/api/v1/me/answers", () => Response.json({ rows: [], total: 0, limit: 50, offset: 0 })),
  http.get("/api/v1/me/agreements", () =>
    Response.json({ rows: [], total: 0, limit: 200, offset: 0 })
  ),
  http.get("/api/v1/credential-requests", () => Response.json({ pending: [] })),
  http.get("/api/v1/projects/:key/asks/waiting-count", () => Response.json({ count: 0 })),
  http.get("/api/v2/me/asks/by-session", () => Response.json({ sessions: [] })),
  http.get("/api/v1/me/agents/state", () => Response.json({})),
  http.get("/api/v2/issues/:key", ({ request, params }) => {
    const url = new URL(request.url);
    const include = url.searchParams.getAll("include");
    if (url.searchParams.get("exclude") !== "artifacts") return;
    const readsCheckIn = include.includes("check_in");
    const readsReminders = include.includes("check_in_reminders");
    if (!readsCheckIn && !readsReminders) return;
    return Response.json({
      key: params.key,
      ...(readsCheckIn ? { check_in: null } : {}),
      ...(readsReminders ? { check_in_reminders: [] } : {}),
    });
  }),
  http.get(
    "/api/v2/asks/:id/rewrite",
    () =>
      new Response("event: end\ndata: {}\n\n", { headers: { "Content-Type": "text/event-stream" } })
  ),
  http.get("/api/v2/:owners/:key/artifacts", () =>
    Response.json({ items: [], limit: 50, offset: 0, total: 0 })
  ),
  http.get("/api/v2/priorities", () =>
    Response.json(
      prioritiesAnswer([], {
        empty:
          "No priority is live now, so the list is empty. Write one, then say which work advances it.",
      })
    )
  ),
  http.get("/api/v2/reference-reads", async ({ request }) => {
    const reads = new URL(request.url).searchParams.getAll("read");
    const started = takeSentRead(reads);
    const items = await (started ?? Promise.all(reads.map((read) => answerSingleRead(read))));
    return Response.json({ items, limit: reads.length, offset: 0, total: reads.length });
  }),
];

const SINGLE_READS = [
  "v1/asks/*",
  "v1/comments/*",
  "v1/issues/*/summary",
  "v1/projects/*/architecture",
  "v1/reference-targets",
  "v1/references",
  "v1/references/questions",
  "v2/agents/*/artifacts",
  "v2/projects/*/artifacts",
] as const;

interface SingleRead {
  readonly path: readonly string[];
  readonly route: (typeof SINGLE_READS)[number];
  readonly url: URL;
}

function singleReadOf(read: string): SingleRead | undefined {
  const prefix = "/api/";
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

async function listHolding(named: Promise<ArtifactV2>, slug: string): Promise<PageOfArtifactV2> {
  try {
    return pageOfRows(await named);
  } catch (error) {
    if (isArtifactNotFound(error)) return pageOfRows();
    if (!(error instanceof ApiError) || !isArtifactDeleted(error)) throw error;
    const { deletedAt = "2026-09-11T00:00:00Z", deletedBy } = error;
    return pageOfRows(
      namedRow({
        deleted_at: deletedAt,
        ...(deletedBy === undefined ? {} : { deleted_by: deletedBy }),
        id: `deleted-${slug}`,
        name: slug,
        slug,
      })
    );
  }
}

async function answerSingleRead(read: string): Promise<ReadMember> {
  const named = singleReadOf(read);
  if (named === undefined) {
    return { body: { code: "INVALID_QUERY", error: `no single read ${read}` }, read, status: 400 };
  }
  const { path, route, url } = named;
  const query = url.searchParams;
  const [, , second = ""] = path;
  const slug = query.get("slug") ?? "";
  const single = async (): Promise<unknown> => {
    switch (route) {
      case "v1/asks/*":
        return api.getAsk(second);
      case "v1/comments/*":
        return api.getComment(second);
      case "v1/issues/*/summary":
        return api.getIssueSummary(second);
      case "v1/reference-targets":
        return api.getReferenceTargets(query.getAll("ref"));
      case "v1/references":
        return api.getReferences(query.get("to") ?? "", { kind: query.get("kind") ?? undefined });
      case "v1/references/questions": {
        const kind = query.get("kind") as Parameters<typeof api.getReferenceQuestions>[0];
        return api.getReferenceQuestions(kind, query.get("id") ?? "");
      }
      case "v1/projects/*/architecture":
        return api.getArchitecture(second);
      case "v2/agents/*/artifacts":
        return listHolding(api.getAgentArtifact(second, slug), slug);
      case "v2/projects/*/artifacts":
        return listHolding(api.getProjectArtifact(second, slug), slug);
    }
  };
  try {
    return { body: (await single()) as ReadMember["body"], read, status: 200 };
  } catch (error) {
    if (!(error instanceof ApiError)) throw error;
    const member = { body: { code: error.code, error: error.message }, read, status: error.status };
    return error.retryAfterMs === undefined
      ? member
      : { ...member, retry_after: String(error.retryAfterMs / 1_000) };
  }
}

const sentReads = new Map<string, Promise<ReadMember[]>[]>();

function forgetSentRead(key: string, members: Promise<ReadMember[]>): void {
  const sent = sentReads.get(key) ?? [];
  const at = sent.indexOf(members);
  if (at === -1) return;
  sent.splice(at, 1);
  if (sent.length === 0) sentReads.delete(key);
}

function takeSentRead(reads: readonly string[]): Promise<ReadMember[]> | undefined {
  const key = JSON.stringify(reads);
  const members = sentReads.get(key)?.[0];
  if (members !== undefined) forgetSentRead(key, members);
  return members;
}

const sendReferenceReads = api.getReferenceReads;

function sendReads(reads: readonly string[]) {
  const key = JSON.stringify(reads);
  const members = Promise.all(reads.map((read) => answerSingleRead(read)));
  members.catch(() => undefined);
  const sent = sentReads.get(key);
  if (sent === undefined) sentReads.set(key, [members]);
  else sent.push(members);
  const answer = sendReferenceReads.call(api, reads);
  const forget = () => forgetSentRead(key, members);
  answer.then(forget, forget);
  return answer;
}

api.getReferenceReads = sendReads;

export function asInboxAnswers<Row extends object>(rows: readonly Row[]): Row[] {
  return rows.map((row) => ({ ...row, labels: [...(rowLabelsOf(row) ?? [])] }));
}

export async function answerMyInbox(
  query: Parameters<typeof api.getMyInbox>[0] = {},
  asksWaiting = 0
): Promise<MyInboxRead> {
  const [list, unread] = await Promise.all([
    query.shape === "counts"
      ? undefined
      : Promise.all([
          api.getInbox(),
          api.listMyReplies({ kind: INBOX_THREAD_KINDS, state: "inbox" }),
        ]),
    api.listMyReplies({ kind: INBOX_THREAD_KINDS, limit: 1 }),
  ]);
  const counts = {
    asks_waiting: asksWaiting,
    by_type: {},
    needs_you: asksWaiting + unread.total,
    threads_unread: unread.total,
  };
  if (list === undefined) return { answer: { counts, items: [], total: 0 }, asOf: unread.as_of };
  const [asks, threads] = list;
  const items: MeInboxEntry[] = [
    ...asks.map(
      (ask): MeInboxEntry => ({
        ask: ask as unknown as MeInboxEntry["ask"],
        at: ask.created_at,
        kind: "ask",
        labels: [...(rowLabelsOf(ask) ?? [])],
        type: ask.kind === "approval" ? "approval" : ask.block_id == null ? "question" : "decision",
      })
    ),
    ...(threads.rows ?? []).map(
      (thread): MeInboxEntry => ({
        at: threads.as_of,
        kind: "thread",
        labels: [...(rowLabelsOf(thread) ?? [])],
        thread: thread as unknown as MeInboxEntry["thread"],
        type: "thread",
      })
    ),
  ];
  return { answer: { counts, items, total: items.length }, asOf: threads.as_of };
}

api.getMyInbox = (query) => answerMyInbox(query);

const network = defineNetwork({
  sources: [
    new InterceptorSource({
      interceptors: [
        new FetchInterceptor(),
        new XMLHttpRequestInterceptor(),
      ] as unknown as ConstructorParameters<typeof InterceptorSource>[0]["interceptors"],
    }),
  ],
  handlers: shellHandlers,
  context: { baseUrl: TEST_ORIGIN, quiet: true },
  onUnhandledFrame: ({ frame }) => {
    const { request } = frame.data as { request: Request };
    const named = `${request.method} ${new URL(request.url).pathname}`;
    reached.push(named);
    throw new Error(`a unit test's request reached the network, answered by nothing: ${named}`);
  },
});

await network.enable();

export function answerRequests(...handlers: RequestHandler[]): void {
  network.use(...handlers);
}

export function forgetTestAnswers(): void {
  network.resetHandlers();
}
