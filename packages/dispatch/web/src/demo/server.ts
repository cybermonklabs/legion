// The Rewrite with instructions demo's stubbed Dispatch (packages/dispatch/e2e/
// rewrite-instructions-demo/README.md): every `/api/` and `/auth/` request the page makes,
// answered in the browser from the invented asks (`seed.ts`). A write changes this
// in-memory state, which the tab keeps in sessionStorage across a reload, and goes out on the
// event feed as the server's own event would.
//
// Rewrite answers as the design says the server answers it: `202` at once with the rewrite
// running, then the rewritten question streams into the ask's read word by word, and the rewrite
// ends with `ask.edited`, or with `ask.rewrite_failed` and its reason. Its words are the
// fixtures' own, chosen by the kind of instruction (`instructionKind`), not a model's.

import blockSchema from "../../../../envoy/internal/dispatch/pmdoc/schema/blocks.json";
import type { AskRead, Comment, DispatchEvent, InboxRow } from "../api/types";
import type { RewriteRead } from "../features/inbox/ask-rewrite";
import {
  AGENTS,
  ASKS,
  type DemoAsk,
  type InstructionKind,
  ISSUES,
  issueSummary,
  LABEL_REFUSAL,
  PROJECT,
  PROJECTS,
  READER,
  USERS,
  type Wording,
} from "./seed";
import { type DemoAnswer, type DemoRoute, goTime, notFound, ok } from "./http";

/** How long a rewrite waits before its first words, as a model's first token does. */
const FIRST_WORDS_MS = 700;
/** How long each step of the stream takes, and how many words it adds. */
const STREAM_STEP_MS = 60;
const STREAM_STEP_WORDS = 3;
/** The most characters instructions hold, as the route refuses past. */
const INSTRUCTIONS_MAX = 2_000;
const KEPT_STATE = "dispatch-rewrite-instructions-demo.state";

type DemoRow = InboxRow & { rewrite?: RewriteRead };

interface KeptState {
  asks: Record<string, DemoRow>;
  replies: Record<string, Comment[]>;
  eventId: number;
}

/** The kind of instruction a person's words ask for, as the stub tells them apart; `refused`
 *  for an instruction to change an option's label, which the check of what a rewrite keeps
 *  refuses. */
export function instructionKind(instructions: string | undefined): InstructionKind | "refused" {
  if (instructions === undefined) return "plain";
  const words = instructions.toLowerCase();
  if (/\blabels?\b|rename|reword the options?|change the options?/.test(words)) return "refused";
  if (/french|français|francais/.test(words)) return "french";
  if (/\bkeep\b/.test(words)) return "keep";
  if (/short|brief|concise|tl;?dr/.test(words)) return "shorter";
  if (/plain|simple|jargon|easier/.test(words)) return "plainer";
  if (/detail|context|explain|more/.test(words)) return "detail";
  return "plain";
}

export class DemoServer {
  private readonly asks = new Map<string, DemoRow>();
  private readonly plans = new Map<string, DemoAsk>();
  private readonly replies = new Map<string, Comment[]>();
  private eventId = 1_000;
  private readonly eventListeners = new Set<(id: string, event: DispatchEvent) => void>();
  /** Every request no route of the stub answered, for the screenshot run to read. */
  readonly unanswered: string[] = [];

  constructor() {
    for (const plan of ASKS) {
      this.asks.set(plan.row.id, structuredClone(plan.row));
      this.plans.set(plan.row.id, plan);
    }
    const kept = readKept();
    if (kept !== null) {
      for (const [id, row] of Object.entries(kept.asks)) {
        // A rewrite that was streaming when the tab reloaded did not finish.
        this.asks.set(id, row.rewrite?.state === "rewriting" ? this.stopped(row) : row);
      }
      for (const [id, list] of Object.entries(kept.replies)) this.replies.set(id, list);
      this.eventId = kept.eventId;
    }
  }

  eventHead(): string {
    return String(this.eventId);
  }

  onEvent(listener: (id: string, event: DispatchEvent) => void): () => void {
    this.eventListeners.add(listener);
    return () => this.eventListeners.delete(listener);
  }

  /** The answer to one request, or `undefined` where no route of the stub answers it. */
  handle(method: string, url: URL, body: unknown): DemoAnswer | Promise<DemoAnswer> | undefined {
    for (const route of this.routes) {
      if (route.method !== method) continue;
      const match = route.pattern.exec(url.pathname);
      if (match !== null)
        return route.answer(match.slice(1).map(decodeURIComponent), url.searchParams, body);
    }
    return undefined;
  }

  /** Records a request no route answered. */
  missed(method: string, url: URL): void {
    const entry = `${method} ${url.pathname}${url.search}`;
    this.unanswered.push(entry);
    console.warn(`[rewrite instructions demo] no stub route answers ${entry}`);
  }

  private readonly routes: DemoRoute[] = [
    {
      method: "GET",
      pattern: /^\/auth\/whoami$/,
      answer: () => ok({ kind: "user", login: READER, event_head: this.eventHead() }),
    },
    {
      method: "GET",
      pattern: /^\/api\/v1\/whoami$/,
      answer: () =>
        ok({ kind: "user", login: READER, scopes: ["person", "agent"], session: null, project: null }),
    },
    { method: "GET", pattern: /^\/api\/v1\/inbox$/, answer: () => ok(this.inbox()) },
    {
      method: "GET",
      pattern: /^\/api\/v1\/asks\/([^/]+)$/,
      answer: ([id]) => {
        const row = this.asks.get(id);
        return row === undefined ? notFound("ASK_NOT_FOUND") : ok(this.askRead(row));
      },
    },
    {
      method: "POST",
      pattern: /^\/api\/v1\/asks\/([^/]+)\/answer$/,
      answer: ([id], _, body) => this.answer(id, body as { selected?: string[]; text?: string }),
    },
    {
      method: "POST",
      pattern: /^\/api\/v1\/asks\/([^/]+)\/decline$/,
      answer: ([id], _, body) => this.decline(id, (body ?? {}) as { note?: string }),
    },
    {
      method: "POST",
      pattern: /^\/api\/v1\/asks\/([^/]+)\/rewrites$/,
      answer: ([id], _, body) => this.rewrite(id, (body ?? {}) as { instructions?: unknown }),
    },
    {
      method: "POST",
      pattern: /^\/api\/v1\/definitions$/,
      answer: () => ({
        status: 503,
        body: { code: "DEMO_NO_DEFINE", error: "Define is not part of this demo." },
      }),
    },
    {
      method: "POST",
      pattern: /^\/api\/v1\/issues\/([^/]+)\/comments$/,
      answer: ([key], _, body) => this.comment(key, body as { body: string; ask_id?: string }),
    },
    {
      method: "GET",
      pattern: /^\/api\/v1\/users$/,
      answer: () => ok({ users: USERS.map((login) => ({ login })) }),
    },
    { method: "GET", pattern: /^\/api\/v1\/projects$/, answer: () => ok(PROJECTS) },
    {
      method: "GET",
      pattern: /^\/api\/v1\/projects\/([^/]+)$/,
      answer: ([key]) => (key === PROJECT ? ok(PROJECTS[0]) : notFound("PROJECT_NOT_FOUND")),
    },
    {
      method: "GET",
      pattern: /^\/api\/v1\/issues$/,
      answer: (_, q) =>
        ok(
          q.get("pinned") === "true"
            ? []
            : ISSUES.map((issue) => issueSummary(issue, this.openAsksOf(issue.key)))
        ),
    },
    { method: "GET", pattern: /^\/api\/v1\/agents$/, answer: () => ok(AGENTS) },
    { method: "GET", pattern: /^\/api\/v1\/me\/state$/, answer: () => ok({}) },
    { method: "GET", pattern: /^\/api\/v1\/me\/agents\/state$/, answer: () => ok({}) },
    {
      method: "GET",
      pattern: /^\/api\/v1\/me\/replies$/,
      answer: (_, q) =>
        ok({
          rows: [],
          total: 0,
          limit: Number(q.get("limit") ?? 50),
          offset: 0,
          as_of: goTime(new Date()),
        }),
    },
    { method: "GET", pattern: /^\/api\/v1\/schema\/blocks$/, answer: () => ok(blockSchema) },
    { method: "GET", pattern: /^\/api\/v1\/credential-requests$/, answer: () => ok(null) },
    {
      method: "GET",
      pattern: /^\/api\/v1\/me\/asks\/waiting-count$/,
      answer: () => ok({ count: this.inbox().length }),
    },
    {
      method: "GET",
      pattern: /^\/api\/v1\/agents\/states$/,
      answer: () => ok({ items: [], total: 0, limit: 50, offset: 0 }),
    },
    {
      method: "GET",
      pattern: /^\/api\/v1\/priorities$/,
      answer: () =>
        ok({ empty: true, priorities: [], priority_work_parked: [], work_under_no_priority: [] }),
    },
    { method: "GET", pattern: /^\/api\/v1\/settings\/legion$/, answer: () => ok([]) },
    {
      method: "GET",
      pattern: /^\/api\/v1\/issues\/([^/]+)\/subscribers$/,
      answer: () => ok([]),
    },
    { method: "POST", pattern: /^\/auth\/logout$/, answer: () => ({ status: 204, body: null }) },
  ];

  private openAsksOf(key: string): number {
    return [...this.asks.values()].filter((row) => row.issue_key === key && row.state === "open")
      .length;
  }

  private inbox(): DemoRow[] {
    return [...this.asks.values()].filter((row) => row.state === "open");
  }

  private askRead(row: DemoRow): AskRead {
    const { thread, issue: _issue, priority: _priority, snoozed_until: _snoozed, ...ask } = row;
    return {
      ...thread,
      ask: ask as unknown as AskRead["ask"],
      replies: (this.replies.get(row.id) ?? []) as unknown as AskRead["replies"],
    } as unknown as AskRead;
  }

  private set(id: string, next: DemoRow, type: string): DemoRow {
    this.asks.set(id, next);
    this.keep();
    this.publish(next, type);
    return next;
  }

  private answer(id: string, input: { selected?: string[]; text?: string }): DemoAnswer {
    const held = this.asks.get(id);
    if (held === undefined) return notFound("ASK_NOT_FOUND");
    const next = this.set(
      id,
      {
        ...held,
        state: "answered",
        waiting_on: undefined,
        answer: {
          at: goTime(new Date()),
          selected: input.selected ?? [],
          text: input.text ?? null,
          user: READER,
        },
      } as unknown as DemoRow,
      "ask.answered"
    );
    return ok(this.askRead(next).ask);
  }

  private decline(id: string, input: { note?: string }): DemoAnswer {
    const held = this.asks.get(id);
    if (held === undefined) return notFound("ASK_NOT_FOUND");
    const next = this.set(
      id,
      {
        ...held,
        state: "resolved",
        waiting_on: undefined,
        resolution: {
          actor: { id: READER, kind: "user" },
          at: goTime(new Date()),
          kind: "declined",
          reason: input.note ?? "",
        },
      } as unknown as DemoRow,
      "ask.resolved"
    );
    return ok(this.askRead(next).ask);
  }

  /** A person's Rewrite: refused as the route refuses it, or `202` at once with the rewrite
   *  running, the rewrite then streaming into the ask's read (`stream`). */
  private rewrite(id: string, input: { instructions?: unknown }): DemoAnswer {
    const held = this.asks.get(id);
    const plan = this.plans.get(id);
    if (held === undefined || plan === undefined) return notFound("NOT_FOUND");
    if (held.kind !== "question") {
      return {
        status: 409,
        body: { code: "ASK_KIND_FIXED", error: "an approval request is not rewritten" },
      };
    }
    if (held.state !== "open") {
      return { status: 409, body: { code: "ASK_NOT_OPEN", error: "the question is not open" } };
    }
    const given = typeof input.instructions === "string" ? input.instructions.trim() : "";
    if ([...given].length > INSTRUCTIONS_MAX) {
      return {
        status: 400,
        body: {
          code: "REWRITE_INSTRUCTIONS_TOO_LONG",
          error: `instructions hold at most ${INSTRUCTIONS_MAX} characters`,
        },
      };
    }
    if (held.rewrite?.state === "rewriting") {
      return { status: 202, body: { ask_id: id, started: false, rewrite: held.rewrite } };
    }
    const instructions = given === "" ? undefined : given;
    const original: Wording & { body: string } = held.rewrite?.state === "rewritten"
      ? {
          body: held.rewrite.original.body,
          question: held.rewrite.original.body,
          options: [...(held.rewrite.original.options ?? [])],
        }
      : { body: held.question, question: held.question, options: [...(held.options ?? [])] };
    const rewrite: RewriteRead = {
      at: goTime(new Date()),
      by: "person",
      ...(instructions === undefined ? {} : { instructions }),
      original: { body: original.body, options: original.options },
      state: "rewriting",
    };
    const running = this.set(id, { ...held, rewrite }, "ask.rewriting");
    void this.stream(id, plan, running, original, instructions);
    return { status: 202, body: { ask_id: id, started: true, rewrite } };
  }

  /** The rewrite's words, a few at a time into the ask's question while it runs, then the whole
   *  rewrite applied, or, for an instruction the check refuses, the ask's own wording back and
   *  the run failed with the rule it broke. */
  private async stream(
    id: string,
    plan: DemoAsk,
    running: DemoRow,
    original: Wording,
    instructions: string | undefined
  ): Promise<void> {
    const kind = instructionKind(instructions);
    const rewrites = plan.rewrites;
    if (rewrites === undefined) return;
    const target = kind === "refused" ? rewrites.plain : (rewrites[kind] ?? rewrites.plain);
    await pause(FIRST_WORDS_MS);
    const words = target.question.split(/(?<=\s)/);
    for (let end = STREAM_STEP_WORDS; end < words.length + STREAM_STEP_WORDS; end += STREAM_STEP_WORDS) {
      const now = this.asks.get(id);
      if (now?.rewrite === undefined || now.rewrite.at !== running.rewrite?.at) return;
      const draft = words.slice(0, end).join("");
      this.set(id, { ...now, rewrite: { ...now.rewrite, draft } }, "ask.rewriting");
      await pause(STREAM_STEP_MS);
    }
    const now = this.asks.get(id);
    if (now?.rewrite === undefined || now.rewrite.at !== running.rewrite?.at) return;
    const { draft: _draft, ...run } = now.rewrite;
    const at = goTime(new Date());
    if (kind === "refused") {
      const label = original.options[0]?.label ?? "";
      this.set(
        id,
        {
          ...now,
          rewrite: {
            ...run,
            at,
            reason: `${LABEL_REFUSAL.rule} Option 1 has the label “${LABEL_REFUSAL.label}” in the rewrite, and “${label}” in the ask.`,
            state: "failed",
          },
        },
        "ask.rewrite_failed"
      );
      return;
    }
    this.set(
      id,
      {
        ...now,
        question: target.question,
        options: target.options,
        edited_at: at,
        rewrite: { ...run, at, state: "rewritten" },
      },
      "ask.edited"
    );
  }

  /** A rewrite that was streaming when the tab went away, as the server reads a run whose process
   *  stopped: failed, with the ask's own wording. */
  private stopped(row: DemoRow): DemoRow {
    if (row.rewrite === undefined) return row;
    const { draft: _draft, ...run } = row.rewrite;
    return {
      ...row,
      rewrite: { ...run, at: goTime(new Date()), reason: "the rewrite did not finish", state: "failed" },
    };
  }

  private comment(key: string, input: { body: string; ask_id?: string }): DemoAnswer {
    const askId = input.ask_id ?? null;
    const comment = {
      anchor: null,
      answers: null,
      artifact_id: null,
      ask_id: askId,
      author: { id: READER, kind: "user" },
      body: input.body,
      created_at: goTime(new Date()),
      deliveries: [],
      edited_at: null,
      id: `reply-${Date.now()}`,
      issue_key: key,
      mentions: [],
      reply_block: null,
      reply_to: null,
      resolved: false,
      resolved_at: null,
      resolved_by: null,
      suggestion: null,
      turn: askId === null ? null : "agent",
    } as unknown as Comment;
    if (askId !== null) {
      this.replies.set(askId, [...(this.replies.get(askId) ?? []), comment]);
      const held = this.asks.get(askId);
      if (held !== undefined) {
        this.set(
          askId,
          {
            ...held,
            ...(held.state === "open" ? { waiting_on: "agent" as const } : {}),
            last_reply: { author: comment.author, created_at: comment.created_at },
          } as unknown as DemoRow,
          "comment.created"
        );
      }
    }
    return { status: 201, body: comment };
  }

  private publish(row: DemoRow, type: string): void {
    this.eventId += 1;
    const { thread: _thread, issue: _issue, ...ask } = row;
    const payload =
      type === "ask.rewriting" || type === "ask.rewrite_failed"
        ? { id: row.id, issue_key: row.issue_key, artifact_id: null, rewrite: row.rewrite }
        : type === "ask.edited"
          ? {
              ...ask,
              rewrite: {
                by: "person",
                asked_by: { id: READER, kind: "user" },
                reason: row.rewrite?.instructions ?? "",
                agent_answer: false,
              },
            }
          : ask;
    const event = {
      id: this.eventId,
      issue_key: row.issue_key,
      project: PROJECT,
      seq: this.eventId,
      type,
      actor: { kind: "user", id: READER },
      notify: false,
      created_at: goTime(new Date()),
      payload,
    } as unknown as DispatchEvent;
    for (const listener of this.eventListeners) listener(String(this.eventId), event);
  }

  private keep(): void {
    const kept: KeptState = {
      asks: Object.fromEntries(this.asks),
      replies: Object.fromEntries(this.replies),
      eventId: this.eventId,
    };
    try {
      sessionStorage.setItem(KEPT_STATE, JSON.stringify(kept));
    } catch {
      // A tab that cannot keep it starts from the fixtures again on a reload.
    }
  }
}

function pause(ms: number): Promise<void> {
  const done = Promise.withResolvers<void>();
  setTimeout(done.resolve, ms);
  return done.promise;
}

function readKept(): KeptState | null {
  try {
    const raw = sessionStorage.getItem(KEPT_STATE);
    return raw === null ? null : (JSON.parse(raw) as KeptState);
  } catch {
    return null;
  }
}
