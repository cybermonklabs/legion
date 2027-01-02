import { randomUUID } from "node:crypto";
import type { GoingCapability } from "@legion/contracts";
import type {
  GoingApprovalMode,
  GoingCancellation,
  GoingConversation,
  GoingConversationRead,
  GoingConversationTurn,
  GoingLine,
  GoingPlan,
  GoingPlanCount,
  GoingPlanRow,
  GoingRequest,
  GoingRunContext,
  GoingRunWithPlan,
  SearchResultsV2,
  Undo,
  UndoLine,
} from "@legion/contracts/dispatch-api-v2";
import {
  GOING_EVENT_END,
  GOING_EVENT_ITEM,
  GOING_EVENT_TEXT,
  type GoingBlockData,
  type GoingEndEvent,
  type GoingItemEvent,
  type GoingTextEvent,
} from "@legion/contracts/going";

import {
  type Answer,
  type Ask,
  answers,
  type Endpoint,
  getEndpoint,
  named,
  singleQuery,
  UnmodelledRequest,
} from "../endpoint";
import { refusalFor } from "../server";
import type { Issue, World } from "../world";

type ShortGoingEvent = GoingTextEvent | GoingItemEvent | GoingEndEvent;
type Level = GoingRunWithPlan["level"];
type Mode = GoingRunWithPlan["mode"];
type RunLine = "ask" | "do" | "file";

const STEP_MS = 250;
const KEPT_MS = 7 * 24 * 3_600_000;
const REQUEST_MS = 3_600_000;
const EVENT_STREAM = { "content-type": "text/event-stream" };
const ISSUE_KEY = /\b[A-Za-z][A-Za-z0-9]{1,9}-[1-9][0-9]*\b/gu;
const ASKS = /\?\s*$|^(what|which|who|why|how|when|where|is|are|does|do|can|did)\b/iu;
const CHANGES =
  /^(raise|lower|set|move|close|assign|mark|rename|label|add|make|change|give|put|reopen)\b/iu;
const FILES = /^file\b/iu;
const DUPLICATE = /\bduplicate of ([A-Za-z][A-Za-z0-9]{1,9}-[1-9][0-9]*)\b/iu;

interface CallData {
  readonly call: number;
  readonly count?: number;
  readonly kind?: string;
  readonly label: string;
  readonly noun?: string;
  readonly state: "done" | "running";
  readonly step: number;
}

type Written =
  | { readonly name: "call"; readonly data: CallData }
  | { readonly name: "text"; readonly data: { readonly text: string } }
  | { readonly name: "reply"; readonly data: { readonly text: string; readonly beforePlan?: true } }
  | { readonly name: "block"; readonly data: GoingBlockData }
  | { readonly name: "plan"; readonly data: { readonly plan: number } }
  | { readonly name: "row"; readonly data: { readonly row: number } }
  | {
      readonly name: "end";
      readonly data: { readonly reason: string; readonly state: "done" | "stopped" | "failed" };
    };

type Frame = Written & { readonly sequence: number; readonly at: number };

type Named<Name extends Written["name"]> = Extract<Frame, { readonly name: Name }>;

function framesNamed<Name extends Written["name"]>(
  frames: readonly Frame[],
  name: Name
): Named<Name>[] {
  return frames.filter((frame): frame is Named<Name> => frame.name === name);
}

interface HeldRun {
  readonly id: string;
  readonly conversation: string;
  readonly continues: string | null;
  readonly words: string;
  readonly level: Level;
  readonly line: RunLine;
  readonly mode: Mode;
  readonly context: GoingRunContext | null;
  readonly created: number;
  readonly issues: readonly string[];
  readonly frames: Frame[];
  plan: GoingPlan | undefined;
  stopReason: string | null;
  reversals: UndoLine[] | undefined;
}

interface HeldRequest {
  readonly id: string;
  readonly words: string;
  readonly cited: readonly Issue[];
}

interface Going {
  mode: Mode;
  readonly runs: Map<string, HeldRun>;
  readonly requests: Map<string, HeldRequest>;
}

export interface PastQuestion {
  readonly words: string;
  readonly minutesAgo: number;
}

function iso(at: number): string {
  return new Date(at).toISOString();
}

function bodyOf(ask: Ask): Record<string, unknown> {
  let read: unknown;
  try {
    read = JSON.parse(ask.body?.toString("utf8") ?? "");
  } catch {
    throw new UnmodelledRequest("expected a JSON body");
  }
  if (typeof read !== "object" || read === null) throw new UnmodelledRequest("expected an object");
  return Object.fromEntries(Object.entries(read));
}

function textIn(body: Record<string, unknown>, name: string): string | undefined {
  const value = body[name];
  return typeof value === "string" ? value : undefined;
}

function issuesOf(world: World): Issue[] {
  const held = new Map<string, Issue>();
  for (const { issue } of world.threads) held.set(issue.key, issue);
  return [...held.values()];
}

function termsOf(words: string): Set<string> {
  return new Set(
    words
      .toLowerCase()
      .split(/[^\p{L}\p{N}]+/u)
      .filter((term) => term.length > 3)
  );
}

function citedBy(world: World, words: string): Issue[] {
  const all = issuesOf(world);
  const terms = termsOf(words);
  const sharing = all.filter((issue) => [...termsOf(issue.title)].some((term) => terms.has(term)));
  return sharing.length > 0 ? sharing : all.slice(0, 1);
}

function namedBy(world: World, words: string, context: GoingRunContext | null): Issue[] {
  const all = issuesOf(world);
  const keys = [...words.matchAll(ISSUE_KEY)].map(([key]) => key.toUpperCase());
  const given = keys.length > 0 ? keys : [...(context?.issues ?? []), context?.issue ?? ""];
  const found = all.filter((issue) => given.includes(issue.key));
  return found.length > 0 ? found : all.slice(0, 2);
}

function lineOf(words: string): GoingLine["line"] {
  const said = words.trim();
  if (FILES.test(said)) return "file";
  if (CHANGES.test(said)) return "do";
  return ASKS.test(said) ? "ask" : "search";
}

function chunks(text: string): string[] {
  return (
    text.match(/\S+\s*/gu)?.reduce<string[]>((parts, word, index) => {
      if (index % 4 === 0) parts.push(word);
      else parts[parts.length - 1] += word;
      return parts;
    }, []) ?? [text]
  );
}

function answerText(words: string, cited: readonly Issue[]): string {
  const count = cited.length === 1 ? "One issue bears" : `${cited.length} issues bear`;
  const named = cited.map(({ key }) => `[${key}](dispatch://${key})`).join(", ");
  return `${count} on “${words.trim()}”: ${named}. The table lists every issue this Dispatch holds.`;
}

function issueTable(world: World): GoingBlockData {
  return {
    kind: "table",
    rows: issuesOf(world).map(({ key, project, title }) => ({ issue: key, project, title })),
    spec: { columns: ["issue", "title", "project"], params: {}, source: "run", table: "issues" },
    title: "Issues in this Dispatch",
  };
}

function priorityIn(words: string): number {
  const said = /\bP([0-4])\b/iu.exec(words)?.[1];
  return said === undefined ? 1 : Number(said);
}

function planRows(issues: readonly Issue[], priority: number): GoingPlanRow[] {
  return issues.map((issue, index) => ({
    after: { priority },
    arguments: {},
    before: { priority: null, priority_from: null, resolved_priority: null },
    class: "field",
    fields: ["priority"],
    issue: issue.key,
    item: issue.key,
    needs: [],
    row: index,
    says: `Set the priority of ${issue.key} to P${priority}`,
    state: "waiting",
    tool: "dispatch_update_issue",
    undoable: true,
  }));
}

function framesOf(start: number, given: readonly Written[], first = 0): Frame[] {
  return given.map((written, index) => ({
    ...written,
    at: start + (index + 1) * STEP_MS,
    sequence: first + index + 1,
  }));
}

function askFrames(world: World, words: string, start: number): Frame[] {
  const cited = citedBy(world, words);
  const text = answerText(words, cited);
  const looked = `Dispatch for “${words.trim()}”`;
  return framesOf(start, [
    { data: { call: 1, label: `Searching ${looked}`, state: "running", step: 1 }, name: "call" },
    {
      data: {
        call: 1,
        count: cited.length,
        kind: "search",
        label: `Searched ${looked}`,
        noun: "issue",
        state: "done",
        step: 1,
      },
      name: "call",
    },
    ...chunks(text).map((part): Written => ({ data: { text: part }, name: "text" })),
    { data: { text }, name: "reply" },
    { data: issueTable(world), name: "block" },
    { data: { reason: "", state: "done" }, name: "end" },
  ]);
}

function doFrames(issues: readonly Issue[], priority: number, start: number): Frame[] {
  const keys = issues.map(({ key }) => key);
  return framesOf(start, [
    {
      data: { call: 1, label: `Reading ${keys.join(", ")}`, state: "running", step: 1 },
      name: "call",
    },
    {
      data: {
        call: 1,
        count: keys.length,
        kind: "read",
        label: `Read ${keys.join(", ")}`,
        noun: "issue",
        state: "done",
        step: 1,
      },
      name: "call",
    },
    {
      data: { text: `I would set ${keys.join(" and ")} to P${priority}.`, beforePlan: true },
      name: "reply",
    },
    { data: { plan: 1 }, name: "plan" },
  ]);
}

function fileRow(world: World, words: string, context: GoingRunContext | null): GoingPlanRow {
  const project = context?.project || (issuesOf(world)[0]?.project ?? "CORE");
  const title = words.trim().replace(FILES, "").trim();
  const duplicate = DUPLICATE.exec(words)?.[1]?.toUpperCase();
  const row: Omit<GoingPlanRow, "state" | "undoable"> = {
    after: { title },
    arguments: {},
    before: {},
    class: "create_plain",
    fields: ["title"],
    item: project,
    needs: [],
    row: 0,
    says: `File “${title}” as a new issue in ${project}`,
    tool: "dispatch_create_issue",
  };
  if (duplicate !== undefined) {
    return {
      ...row,
      reason: `possible duplicate of ${duplicate}`,
      state: "failed",
      undoable: false,
    };
  }
  const taken = issuesOf(world)
    .filter((issue) => issue.project === project)
    .map(({ key }) => Number(key.slice(key.lastIndexOf("-") + 1)));
  return {
    ...row,
    created: `${project}-${Math.max(0, ...taken) + 1}`,
    state: "approved",
    undoable: true,
  };
}

function fileFrames(row: GoingPlanRow, start: number): Frame[] {
  const made = row.state !== "failed";
  const landing: Written[] = made ? [{ data: { row: row.row }, name: "row" }] : [];
  return framesOf(start, [
    { data: { call: 1, label: `Filing in ${row.item}`, state: "running", step: 1 }, name: "call" },
    { data: { call: 1, label: `Filed in ${row.item}`, state: "done", step: 1 }, name: "call" },
    { data: { plan: 1 }, name: "plan" },
    ...landing,
    {
      data: { reason: made ? "" : (row.reason ?? ""), state: made ? "done" : "failed" },
      name: "end",
    },
  ]);
}

function filePlan(row: GoingPlanRow, run: string, mode: Mode): GoingPlan {
  return {
    mode,
    plan: 1,
    rows: [row],
    run,
    state: row.state === "failed" ? "done" : "approved",
    summary: row.says ?? "",
    titles: {},
    version: "v1",
  };
}

function stringsIn(value: unknown): string[] {
  return Array.isArray(value) ? value.filter((one) => typeof one === "string") : [];
}

function contextOf(given: unknown): GoingRunContext | null {
  if (typeof given !== "object" || given === null) return null;
  const read = Object.fromEntries(Object.entries(given));
  const text = (name: string) => textIn(read, name) ?? "";
  return {
    block: text("block"),
    blocks: stringsIn(read.blocks),
    issue: text("issue"),
    issues: stringsIn(read.issues),
    path: text("path"),
    project: text("project"),
  };
}

function ticksIn(value: unknown): Map<number, boolean> {
  const ticks = new Map<number, boolean>();
  if (!Array.isArray(value)) return ticks;
  for (const one of value) {
    if (typeof one !== "object" || one === null) continue;
    const row: unknown = Reflect.get(one, "row");
    const tick: unknown = Reflect.get(one, "tick");
    if (typeof row === "number" && typeof tick === "boolean") ticks.set(row, tick);
  }
  return ticks;
}

interface RunStart {
  readonly words: string;
  readonly line: RunLine;
  readonly level: Level;
  readonly mode: Mode;
  readonly context: GoingRunContext | null;
  readonly continues: HeldRun | undefined;
  readonly created: number;
}

function startRun(world: World, going: Going, start: RunStart): HeldRun {
  const id = randomUUID();
  const issues = namedBy(world, start.words, start.context);
  const priority = priorityIn(start.words);
  const filed = start.line === "file" ? fileRow(world, start.words, start.context) : undefined;
  const run: HeldRun = {
    context: start.context,
    continues: start.continues?.id ?? null,
    conversation: start.continues?.conversation ?? randomUUID(),
    created: start.created,
    frames:
      filed !== undefined
        ? fileFrames(filed, start.created)
        : start.line === "ask"
          ? askFrames(world, start.words, start.created)
          : doFrames(issues, priority, start.created),
    id,
    issues:
      filed !== undefined
        ? filed.created === undefined
          ? []
          : [filed.created]
        : start.line === "ask"
          ? []
          : issues.map(({ key }) => key),
    level: start.level,
    line: start.line,
    mode: start.mode,
    plan:
      filed !== undefined
        ? filePlan(filed, id, start.mode)
        : start.line === "ask"
          ? undefined
          : {
              mode: start.mode,
              plan: 1,
              rows: planRows(issues, priority),
              run: id,
              state: "waiting",
              summary: `Set ${issues.length === 1 ? "one issue" : `${issues.length} issues`} to P${priority}.`,
              titles: Object.fromEntries(issues.map(({ key, title }) => [key, title])),
              version: "v1",
            },
    reversals: undefined,
    stopReason: null,
    words: start.words,
  };
  going.runs.set(id, run);
  return run;
}

function landed(run: HeldRun, now: number): Frame[] {
  return run.frames.filter((frame) => frame.at <= now);
}

function endOf(run: HeldRun, now: number): Named<"end"> | undefined {
  return framesNamed(landed(run, now), "end")[0];
}

function stateAt(run: HeldRun, now: number): GoingRunWithPlan["state"] {
  const end = endOf(run, now);
  if (end !== undefined) return end.data.state;
  const planned = landed(run, now).some((frame) => frame.name === "plan");
  return planned && run.plan?.state === "waiting" ? "waiting" : "working";
}

function planAt(run: HeldRun, now: number): GoingPlan | undefined {
  const frames = landed(run, now);
  if (run.plan === undefined || !frames.some((frame) => frame.name === "plan")) return undefined;
  const done = new Set(framesNamed(frames, "row").map((frame) => frame.data.row));
  const ended = run.plan.state === "approved" && stateAt(run, now) === "done";
  return {
    ...run.plan,
    rows: (run.plan.rows ?? []).map((row) => (done.has(row.row) ? { ...row, state: "done" } : row)),
    state: ended ? "done" : run.plan.state,
  };
}

function replyAt(run: HeldRun, now: number): string | undefined {
  return framesNamed(landed(run, now), "reply").at(-1)?.data.text;
}

function runAt(run: HeldRun, now: number): GoingRunWithPlan {
  const frames = landed(run, now);
  const state = stateAt(run, now);
  const plan = planAt(run, now);
  const reply = replyAt(run, now);
  const end = endOf(run, now);
  const steps = framesNamed(frames, "call");
  const written = frames.find((frame) => frame.name === "text" || frame.name === "reply");
  return {
    continues: run.continues,
    conversation: run.conversation,
    created_at: iso(run.created),
    finished_at: end === undefined ? null : iso(end.at),
    first_step_at: steps[0] === undefined ? null : iso(steps[0].at),
    first_text_at: written === undefined ? null : iso(written.at),
    id: run.id,
    issues: [...run.issues],
    level: run.level,
    line: run.line,
    mode: run.mode,
    ...(plan === undefined ? {} : { plan }),
    ...(reply === undefined ? {} : { reply }),
    ...(run.reversals === undefined ? {} : { reversals: run.reversals }),
    state,
    stop_reason: run.stopReason,
    undoable:
      state === "done" &&
      run.reversals === undefined &&
      (plan?.rows ?? []).some((row) => row.state === "done" && row.undoable),
    used: {
      calls: steps.filter((frame) => frame.data.state === "done").length,
      tokens: 1200 * steps.length,
      working_ms: (end?.at ?? now) - run.created,
    },
    words: run.words,
  };
}

function later(run: HeldRun, now: number, given: readonly Written[]): void {
  const after = Math.max(now, ...run.frames.map((frame) => frame.at));
  run.frames.push(...framesOf(after, given, run.frames.length));
}

function wireData(frame: Written): unknown {
  if (frame.name !== "reply" || frame.data.beforePlan !== true) return frame.data;
  return JSON.parse(`{"text":${JSON.stringify(frame.data.text)},"then":"plan"}`);
}

function wireFrames(frames: readonly Frame[]): { sequence: number; name: string; data: unknown }[] {
  return frames.map((frame) => ({
    data: wireData(frame),
    name: frame.name,
    sequence: frame.sequence,
  }));
}

function streamOf(frames: readonly { sequence: number; name: string; data: unknown }[]): string {
  return frames
    .map(
      ({ data, name, sequence }) =>
        `id: ${sequence}\nevent: ${name}\ndata: ${JSON.stringify(data)}\n\n`
    )
    .join("");
}

function lastEventOf(ask: Ask): number {
  const given = Number(ask.headers?.get("last-event-id") ?? "0");
  return Number.isFinite(given) && given > 0 ? Math.floor(given) : 0;
}

let keepalives = 0;

function runEvents(run: HeldRun, ask: Ask, now: number): string {
  const after = lastEventOf(ask);
  const fresh = landed(run, now).filter((frame) => frame.sequence > after);
  if (endOf(run, now) !== undefined) return streamOf(wireFrames(fresh));
  keepalives += 1;
  const last = fresh.at(-1)?.sequence ?? after;
  return `${streamOf(wireFrames(fresh))}id: ${last}.${keepalives}\nevent: keepalive\ndata: {}\n\n`;
}

function planCount(run: HeldRun, now: number): GoingPlanCount | null {
  const plan = planAt(run, now);
  const planned = framesNamed(landed(run, now), "plan")[0];
  if (plan === undefined || planned === undefined) return null;
  const rows = plan.rows ?? [];
  return {
    at: iso(planned.at),
    changes: rows.length,
    issues: new Set(rows.map((row) => row.issue)).size,
    plan: plan.plan,
    run: run.id,
    state: plan.state,
    version: plan.version,
    waiting: rows.filter((row) => row.state === "waiting").length,
  };
}

function conversationState(run: HeldRun, now: number): GoingConversation["state"] {
  const state = stateAt(run, now);
  return state === "queued" ? "working" : state;
}

function conversationsOf(going: Going): { id: string; runs: HeldRun[] }[] {
  const held = new Map<string, HeldRun[]>();
  for (const run of going.runs.values()) {
    held.set(run.conversation, [...(held.get(run.conversation) ?? []), run]);
  }
  return [...held.entries()]
    .map(([id, runs]) => ({ id, runs: runs.sort((left, right) => left.created - right.created) }))
    .sort((left, right) => (right.runs.at(-1)?.created ?? 0) - (left.runs.at(-1)?.created ?? 0));
}

function conversationAt(id: string, runs: readonly HeldRun[], now: number): GoingConversation {
  const first = runs[0];
  const latest = runs.at(-1);
  if (first === undefined || latest === undefined)
    throw new UnmodelledRequest("empty conversation");
  return {
    at: iso(first.created),
    context: first.context,
    id,
    kept_until: iso(latest.created + KEPT_MS),
    latest: latest.id,
    latest_context: latest.context,
    latest_title: latest.words,
    level: latest.level,
    mode: latest.mode,
    offers: [],
    plan: planCount(latest, now),
    state: conversationState(latest, now),
    stop_reason: latest.stopReason,
    title: first.words,
    turn_count: runs.length,
  };
}

function turnAt(run: HeldRun, now: number): GoingConversationTurn {
  const { plan, reply: _reply, ...read } = runAt(run, now);
  return {
    ...read,
    context: run.context,
    frames: wireFrames(landed(run, now)),
    plan: plan ?? null,
    steps: [],
  };
}

export function goingEndpoints(history: readonly PastQuestion[] = []): Endpoint[] {
  const held = new WeakMap<World, Going>();
  const goingOf = (world: World): Going => {
    const known = held.get(world);
    if (known !== undefined) return known;
    const made: Going = { mode: "ask", requests: new Map(), runs: new Map() };
    held.set(world, made);
    for (const past of history) {
      startRun(world, made, {
        context: null,
        continues: undefined,
        created: Date.now() - past.minutesAgo * 60_000,
        level: "standard",
        line: "ask",
        mode: "ask",
        words: past.words,
      });
    }
    return made;
  };
  const runOf = (world: World, endpoint: Endpoint, ask: Ask): HeldRun => {
    const { id } = named(endpoint, ask);
    const run = goingOf(world).runs.get(id ?? "");
    if (run === undefined) throw new NoRun(ask.path);
    return run;
  };
  const withRun =
    (answer: (run: HeldRun, world: World, ask: Ask, now: number) => Answer) =>
    (endpoint: Omit<Endpoint, "answer">): Endpoint => {
      const made: Endpoint = {
        ...endpoint,
        answer: (world, ask) => {
          try {
            return answer(runOf(world, made, ask), world, ask, Date.now());
          } catch (error) {
            if (error instanceof NoRun) {
              return refusalFor(ask.method, ask.path, "GOING_RUN_NOT_FOUND", "no such run", 404);
            }
            throw error;
          }
        },
      };
      return made;
    };
  const requestOf = (world: World, endpoint: Endpoint, ask: Ask): HeldRequest => {
    const { id } = named(endpoint, ask);
    const request = goingOf(world).requests.get(id ?? "");
    if (request === undefined) throw new UnmodelledRequest(`no going request ${id ?? ""}`);
    return request;
  };

  const requestStream: Endpoint = {
    answer: (world, ask) => {
      const { cited, words } = requestOf(world, requestStream, ask);
      const text = answerText(words, cited);
      const frames: readonly ShortGoingEvent[] = [
        ...chunks(text).map(
          (part): ShortGoingEvent => ({ data: { text: part }, event: GOING_EVENT_TEXT })
        ),
        ...cited.map(
          ({ key, title }): ShortGoingEvent => ({
            data: { href: `/issues/${key}`, id: key, kind: "issue", title },
            event: GOING_EVENT_ITEM,
          })
        ),
        { data: { items: cited.length, words: text.split(/\s+/u).length }, event: GOING_EVENT_END },
      ];
      const after = lastEventOf(ask);
      const sent = frames
        .map(({ data, event }, index) => ({ data, name: event, sequence: index + 1 }))
        .filter((frame) => frame.sequence > after);
      return { body: streamOf(sent), headers: EVENT_STREAM, status: 200 };
    },
    method: "GET",
    path: "/api/v2/going-requests/{id}/stream",
    queries: ["session"],
  };
  const requestCancel: Endpoint = {
    answer: (world, ask) => {
      const { id } = requestOf(world, requestCancel, ask);
      return answers({ cancelled_at: iso(Date.now()), id } satisfies GoingCancellation);
    },
    method: "PUT",
    path: "/api/v2/going-requests/{id}/cancellation",
    queries: ["session"],
  };
  const conversation: Endpoint = getEndpoint(
    "/api/v2/going-conversations/{id}",
    (world, ask) => {
      const { id } = named(conversation, ask);
      const now = Date.now();
      const found = conversationsOf(goingOf(world)).find((held) => held.id === id);
      if (found === undefined) throw new UnmodelledRequest(`no conversation ${id ?? ""}`);
      return {
        ...conversationAt(found.id, found.runs, now),
        turns: found.runs.map((run) => turnAt(run, now)),
      } satisfies GoingConversationRead;
    },
    ["session"]
  );

  return [
    getEndpoint(
      "/api/v1/going/capability",
      () =>
        ({
          answer: { configured: true, model: "fake-answer-model" },
          can_answer: true,
          can_change: true,
          model_configured: true,
        }) satisfies GoingCapability,
      ["session"]
    ),
    getEndpoint(
      "/api/v2/me/approval-mode",
      (world) => ({ mode: goingOf(world).mode }) satisfies GoingApprovalMode,
      ["session"]
    ),
    {
      answer: (world, ask) => {
        const mode = textIn(bodyOf(ask), "mode");
        if (mode !== "ask" && mode !== "auto_review")
          throw new UnmodelledRequest("expected a mode");
        goingOf(world).mode = mode;
        return answers({ mode } satisfies GoingApprovalMode);
      },
      method: "PUT",
      path: "/api/v2/me/approval-mode",
      queries: ["session"],
    },
    {
      answer: (_world, ask) => {
        const words = textIn(bodyOf(ask), "words") ?? "";
        return answers({
          decided: true,
          file_second: false,
          line: lineOf(words),
        } satisfies GoingLine);
      },
      method: "POST",
      path: "/api/v2/going-lines",
      queries: ["session"],
    },
    {
      answer: (world, ask) => {
        const body = bodyOf(ask);
        const words = textIn(body, "words") ?? "";
        const now = Date.now();
        const request: GoingRequest = {
          author: { id: world.signedInAs.login, kind: "user" },
          created_at: iso(now),
          ends_at: iso(now + REQUEST_MS),
          id: randomUUID(),
          project: textIn(body, "project") ?? "",
          words,
        };
        goingOf(world).requests.set(request.id, {
          cited: citedBy(world, words),
          id: request.id,
          words,
        });
        return answers(request, 201);
      },
      method: "POST",
      path: "/api/v2/going-requests",
      queries: ["session"],
    },
    requestStream,
    requestCancel,
    {
      answer: (world, ask) => {
        const body = bodyOf(ask);
        const going = goingOf(world);
        const words = textIn(body, "words") ?? "";
        const said = textIn(body, "line");
        const level = textIn(body, "level");
        const mode = textIn(body, "mode");
        const run = startRun(world, going, {
          context: contextOf(body.context),
          continues: going.runs.get(textIn(body, "continues") ?? ""),
          created: Date.now(),
          level: level === "fast" || level === "deep" ? level : "standard",
          line:
            said === "file"
              ? "file"
              : said === "do" || (said === undefined && lineOf(words) === "do")
                ? "do"
                : "ask",
          mode: mode === "auto_review" ? mode : going.mode,
          words,
        });
        const {
          plan: _plan,
          reply: _reply,
          reversals: _reversals,
          undoable: _undoable,
          ...started
        } = runAt(run, run.created);
        return answers(started, 201);
      },
      method: "POST",
      path: "/api/v2/going-runs",
      queries: ["session"],
    },
    withRun((run, _world, _ask, now) => answers(runAt(run, now)))({
      method: "GET",
      path: "/api/v2/going-runs/{id}",
      queries: ["session"],
    }),
    withRun((run, _world, ask, now) => ({
      body: runEvents(run, ask, now),
      headers: EVENT_STREAM,
      status: 200,
    }))({ method: "GET", path: "/api/v2/going-runs/{id}/events", queries: ["session"] }),
    withRun((run, _world, ask, now) => {
      const review = bodyOf(ask);
      const plan = planAt(run, now);
      if (
        plan === undefined ||
        run.plan === undefined ||
        plan.state !== "waiting" ||
        review.plan !== plan.plan ||
        review.version !== plan.version
      ) {
        return refusalFor(
          ask.method,
          ask.path,
          "GOING_PLAN_MOVED",
          "this plan is not the one waiting",
          409
        );
      }
      const ticks = ticksIn(review.rows);
      const ticked = (row: GoingPlanRow) => ticks.get(row.row) ?? true;
      if (review.decision === "reject") {
        run.plan = { ...run.plan, state: "rejected" };
        later(run, now, [{ data: { reason: "", state: "done" }, name: "end" }]);
        return answers(planAt(run, now));
      }
      const rows = (run.plan.rows ?? []).map(
        (row): GoingPlanRow => ({ ...row, state: ticked(row) ? "approved" : "skipped" })
      );
      run.plan = { ...run.plan, rows, state: "approved" };
      later(run, now, [
        ...rows
          .filter((row) => row.state === "approved")
          .map((row): Written => ({ data: { row: row.row }, name: "row" })),
        { data: { reason: "", state: "done" }, name: "end" },
      ]);
      return answers(planAt(run, now));
    })({ method: "PUT", path: "/api/v2/going-runs/{id}/plan-review", queries: ["session"] }),
    withRun((run, _world, ask, now) => {
      if (textIn(bodyOf(ask), "state") !== "stopped")
        throw new UnmodelledRequest("expected stopped");
      if (endOf(run, Number.POSITIVE_INFINITY) === undefined) {
        run.stopReason = "STOPPED: its person stopped it";
        run.frames.splice(landed(run, now).length);
        later(run, now - STEP_MS, [
          { data: { reason: run.stopReason, state: "stopped" }, name: "end" },
        ]);
      }
      return answers(runAt(run, now));
    })({ method: "PUT", path: "/api/v2/going-runs/{id}/state", queries: ["session"] }),
    withRun((run, _world, ask, now) => {
      const state = runAt(run, now);
      if (!state.undoable) {
        return refusalFor(
          ask.method,
          ask.path,
          "GOING_RUN_NOT_UNDOABLE",
          "this run has nothing to undo",
          409
        );
      }
      const lines = (state.plan?.rows ?? [])
        .filter((row) => row.state === "done")
        .map(
          (row): UndoLine => ({
            fields: [
              {
                field: "priority",
                message: `Set ${row.issue ?? row.item} back to no priority.`,
                ok: true,
              },
            ],
            plan: state.plan?.plan ?? 1,
            row: row.row,
          })
        );
      run.reversals = lines;
      return answers({ lines, run: run.id } satisfies Undo);
    })({ method: "PUT", path: "/api/v2/going-runs/{id}/reversal", queries: ["session"] }),
    getEndpoint(
      "/api/v2/going-conversations",
      (world, ask) => {
        const now = Date.now();
        const state = singleQuery(ask, "state");
        const limit = Number(singleQuery(ask, "limit") ?? "50");
        const offset = Number(singleQuery(ask, "offset") ?? "0");
        const all = conversationsOf(goingOf(world))
          .map(({ id, runs }) => conversationAt(id, runs, now))
          .filter((item) => state === undefined || item.state === state);
        return { items: all.slice(offset, offset + limit), limit, offset, total: all.length };
      },
      ["limit", "offset", "session", "state"]
    ),
    conversation,
    getEndpoint("/api/v1/issues/{key}/summary", (world, ask) => {
      const key = ask.path.split("/").at(-2);
      const issue = issuesOf(world).find((held) => held.key === key);
      if (issue === undefined) throw new UnmodelledRequest(`no issue ${key ?? ""} in this world`);
      return {
        documents: [],
        key: issue.key,
        project: issue.project,
        status: "todo",
        title: issue.title,
      };
    }),
    getEndpoint(
      "/api/v2/search-results",
      (world, ask) => {
        const words = singleQuery(ask, "q") ?? "";
        const terms = termsOf(words);
        const keys = new Set([...words.matchAll(ISSUE_KEY)].map(([key]) => key.toUpperCase()));
        const found = issuesOf(world).filter(
          ({ key, title }) => keys.has(key) || [...termsOf(title)].some((term) => terms.has(term))
        );
        return {
          filters: { project: [] },
          items: found.map(({ key, title }, index) => ({
            href: `/issues/${key}`,
            id: key,
            kind: "issue",
            owner: { key, kind: "issue", status: "todo", title },
            rank: found.length - index,
            snippet: title,
          })),
          limit: 20,
          offset: 0,
          query: { broadened: false, operators: [] },
          reachable: found.length,
          took_ms: 1,
          total: found.length,
        } satisfies SearchResultsV2;
      },
      ["keywords_only", "kind", "limit", "offset", "project", "q", "session"]
    ),
  ];
}

class NoRun extends Error {}
