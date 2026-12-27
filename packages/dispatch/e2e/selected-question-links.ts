import { randomUUID } from "node:crypto";

import {
  createAsk,
  createComment,
  createIssue,
  createIssueArtifact,
  createMessage,
  editAsk,
  editComment,
  editMessage,
  getAsk,
  getCommentBlocks,
  getIssueEvents,
  patchIssue,
} from "./api";
import type { DispatchProcess } from "./harness-processes";
import { untilRoutesSeeRequests } from "./held-press";
import { sql } from "./psql";
import {
  ANCHOR,
  conversationTurn,
  expandedComment,
  questionBlock,
  questionText,
  RENDERED_BODY,
  type ReferenceWorld,
  settledQuestions,
} from "./reference-surfaces";
import { sqlLiteral } from "./seed";
import { setSelectedQuestionReserved } from "./selected-question-reservation";
import { settledState, settledValue } from "./settled";
import type { Locator, Page, Request, Response, Route } from "./test";
import { expect } from "./test";

const WRAPPED_READ = /^\/api\/v[12]\/reference-reads$/u;
const QUESTION_MAP = /^\/api\/v1\/references\/questions$/u;
export const MISSING_QUESTION_DOCUMENT = "00000000-0000-4000-8000-000000000076";

export interface AcceptedRead {
  readonly read: string;
  readonly outer: string;
  readonly outerStatus: number;
  readonly status: number;
  readonly body: unknown;
  readonly retryAfter: unknown;
  readonly attribution: string | null;
}

export interface SelectedQuestionResponses {
  readonly accepted: AcceptedRead[];
  readonly requested: string[];
  settled(): Promise<void>;
  healthy(): Promise<void>;
  evidence(): {
    readonly accepted: readonly AcceptedRead[];
    readonly requested: readonly string[];
    readonly failed: readonly { readonly read: string; readonly error: string | null }[];
    readonly unreadable: readonly { readonly read: string; readonly error: string }[];
  };
  stop(): void;
}

export type SelectedQuestionResponseWindow = Omit<SelectedQuestionResponses, "stop">;

export interface SelectedQuestionResponseMark {
  readonly accepted: number;
  readonly requested: number;
  readonly failed: number;
  readonly unreadable: number;
}

export function markSelectedQuestionResponses(
  observed: SelectedQuestionResponseWindow
): SelectedQuestionResponseMark {
  const evidence = observed.evidence();
  return {
    accepted: evidence.accepted.length,
    requested: evidence.requested.length,
    failed: evidence.failed.length,
    unreadable: evidence.unreadable.length,
  };
}

export function selectedQuestionResponseWindow(
  observed: SelectedQuestionResponseWindow,
  from: SelectedQuestionResponseMark,
  through?: SelectedQuestionResponseMark
): SelectedQuestionResponseWindow {
  const evidence = () => {
    const all = observed.evidence();
    return {
      accepted: all.accepted.slice(from.accepted, through?.accepted),
      requested: all.requested.slice(from.requested, through?.requested),
      failed: all.failed.slice(from.failed, through?.failed),
      unreadable: all.unreadable.slice(from.unreadable, through?.unreadable),
    };
  };
  return {
    get accepted() {
      return evidence().accepted;
    },
    get requested() {
      return evidence().requested;
    },
    settled: () => observed.settled(),
    async healthy(): Promise<void> {
      await observed.settled();
      const { failed, unreadable } = evidence();
      expect(unreadable, "a decode failure is not an intentional no-document answer").toEqual([]);
      expect(failed, "a transport failure is not an intentional no-document answer").toEqual([]);
    },
    evidence,
  };
}

export type SelectedQuestionException = "missing" | "denied";
export type SelectedQuestionFault = "malformed" | "transport" | "silent-decode";

const unformattedFailureStacks = new WeakMap<object, string>();

export function selectedQuestionFailures(
  failures: readonly unknown[],
  message: string
): AggregateError {
  const error = new AggregateError(failures, message);
  const heading = `${error.name}: ${message}`;
  const stack = error.stack ?? heading;
  unformattedFailureStacks.set(error, stack);
  const details = formatSelectedQuestionFailure(error).slice(stack.length);
  error.message += details;
  error.stack = stack;
  return error;
}

export function formatSelectedQuestionFailure(error: unknown): string {
  const seen = new Set<object>();
  const render = (value: unknown, indent: string): string => {
    const object =
      (typeof value === "object" && value !== null) || typeof value === "function"
        ? value
        : undefined;
    if (object !== undefined && seen.has(object)) return "";
    if (object !== undefined) seen.add(object);
    const stack: unknown =
      object === undefined
        ? undefined
        : (unformattedFailureStacks.get(object) ?? Reflect.get(object, "stack"));
    const message: unknown = object === undefined ? undefined : Reflect.get(object, "message");
    const text =
      typeof stack === "string"
        ? stack
        : value instanceof Error
          ? `${value.name}: ${value.message}`
          : typeof message === "string"
            ? message
            : String(value);
    const lines = text.split("\n").map((line) => `${indent}${line}`);
    if (object !== undefined) {
      const errors: unknown = Reflect.get(object, "errors");
      if (Array.isArray(errors)) {
        for (const [index, nested] of errors.entries()) {
          const text = render(nested, `${indent}  `);
          if (text !== "") lines.push(`${indent}errors[${index}]:`, text);
        }
      }
      if ("cause" in object) {
        const text = render(Reflect.get(object, "cause"), `${indent}  `);
        if (text !== "") lines.push(`${indent}cause:`, text);
      }
    }
    return lines.join("\n");
  };
  return render(error, "");
}

export async function releaseAfter<Value>(
  body: () => Promise<Value>,
  release: () => Promise<void>
): Promise<Value> {
  let value!: Value;
  let bodyFailed = false;
  let bodyError: unknown;
  try {
    value = await body();
  } catch (error) {
    bodyFailed = true;
    bodyError = error;
  }
  try {
    await release();
  } catch (error) {
    if (!bodyFailed) throw error;
    throw selectedQuestionFailures(
      [bodyError, error],
      "selected-question body failed; release also failed"
    );
  }
  if (bodyFailed) throw bodyError;
  return value;
}

export async function releaseAll(steps: readonly (() => Promise<void>)[]): Promise<void> {
  const failures: unknown[] = [];
  for (const step of steps) {
    try {
      await step();
    } catch (error) {
      failures.push(error);
    }
  }
  if (failures.length === 1) throw failures[0];
  if (failures.length > 1)
    throw selectedQuestionFailures(failures, "multiple selected-question releases failed");
}

export interface MapSource {
  readonly kind: string;
  readonly id: string;
}

export interface SelectedQuestionLinks {
  readonly issue: string;
  readonly root: string;
  readonly document: string;
  readonly question: string;
  readonly replies: readonly { readonly id: string; readonly body: string }[];
}

export type SelectedQuestionForm =
  | "comment-body"
  | "ask-body"
  | "message-body"
  | "comment-quotation"
  | "message-quotation"
  | "comment-derived-body"
  | "comment-parent-text"
  | "ask-parent-text"
  | "message-parent-text"
  | "quoted-ask"
  | "associated-ask"
  | "earlier-local-choice";

export const SELECTED_QUESTION_FORMS: readonly SelectedQuestionForm[] = [
  "comment-body",
  "ask-body",
  "message-body",
  "comment-quotation",
  "message-quotation",
  "comment-derived-body",
  "comment-parent-text",
  "ask-parent-text",
  "message-parent-text",
  "quoted-ask",
  "associated-ask",
  "earlier-local-choice",
];

export interface SelectedQuestionSurface {
  readonly form: SelectedQuestionForm;
  readonly issue: string;
  readonly document: string;
  readonly question: string;
  readonly title: string;
  readonly source: { readonly kind: "ask" | "comment" | "message"; readonly id: string };
  readonly text: string;
  readonly root: string;
  readonly holder?: string;
  readonly block?: string;
  readonly event?: { readonly id: number; readonly seq: number };
  readonly associatedAsk?: string;
  readonly anchorTable?: "asks" | "comments";
  readonly anchorId?: string;
  readonly anchor: string | null;
}

type Source = {
  readonly kind: "ask" | "comment" | "message";
  readonly id: string;
  readonly text: string;
};

export function record(value: unknown): Record<string, unknown> | undefined {
  return typeof value === "object" && value !== null && !Array.isArray(value)
    ? (value as Record<string, unknown>)
    : undefined;
}

export function logicalReads(url: URL): URL[] {
  return WRAPPED_READ.test(url.pathname)
    ? url.searchParams.getAll("read").map((read) => new URL(read, url))
    : [url];
}

export function mapSource(url: URL): MapSource | undefined {
  if (QUESTION_MAP.test(url.pathname)) {
    return { id: url.searchParams.get("id") ?? "", kind: url.searchParams.get("kind") ?? "" };
  }
  if (url.pathname !== "/api/v2/asks") return undefined;
  const source = url.searchParams.get("source");
  if (source === null) return undefined;
  const colon = source.indexOf(":");
  return { id: source.slice(colon + 1), kind: source.slice(0, colon) };
}

function textRows(value: unknown): Record<string, unknown>[] {
  if (Array.isArray(value)) return value.flatMap(textRows);
  const row = record(value);
  if (row === undefined) return [];
  const result =
    typeof row.id === "string" && (typeof row.body === "string" || typeof row.question === "string")
      ? [row]
      : [];
  for (const member of [
    "comment",
    "ask",
    "message",
    "replies",
    "threads",
    "thread",
    "items",
    "rows",
    "body",
  ]) {
    if (Object.hasOwn(row, member)) result.push(...textRows(row[member]));
  }
  return result;
}

function eventRows(value: unknown): Record<string, unknown>[] {
  if (Array.isArray(value)) return value.flatMap(eventRows);
  const row = record(value);
  if (row === undefined) return [];
  if (
    typeof row.id === "number" &&
    typeof row.type === "string" &&
    record(row.payload) !== undefined
  )
    return [row];
  return Array.isArray(row.items) ? row.items.flatMap(eventRows) : [];
}

export async function seedSelectedQuestionLinks(
  world: ReferenceWorld
): Promise<SelectedQuestionLinks> {
  const made = await createIssueArtifact(
    world.host.key,
    {
      content: `${ANCHOR}\n\n${questionBlock("q2", "selected notes")}\n`,
      name: "selected-notes.md",
    },
    { login: "alice" }
  );
  const question = (await settledQuestions(world.host.key, made.artifact.slug, ["q2"])).q2;
  if (question === undefined) throw new Error("the selected notes declare no q2");
  expect(question.id).not.toBe(world.questions.q2?.id);
  expect(made.artifact.id).not.toBe(world.host.primary_artifact_id);
  const root = await createComment(
    world.host.key,
    { anchor: { artifact: made.artifact.slug, quote: ANCHOR }, body: "Read the selected notes." },
    { login: "alice" }
  );
  expect(root.anchor?.artifact_id).toBe(made.artifact.id);
  const replies: { id: string; body: string }[] = [];
  for (const body of ["#q2", "Beside the reference: #q2 today."]) {
    const reply = await createComment(
      world.host.key,
      { body, reply_to: root.id },
      { login: "alice" }
    );
    expect(reply.body).toBe(body);
    expect(reply.reply_to).toBe(root.id);
    replies.push({ body, id: reply.id });
  }
  return {
    document: made.artifact.id,
    issue: world.host.key,
    question: question.id,
    replies,
    root: root.id,
  };
}

async function requireMissingDocument(document: string): Promise<void> {
  expect(
    await sql(`select count(*) from artifacts where id = ${sqlLiteral(document)}::uuid`),
    "the selected UUID has no document row, rather than a deleted or retired row"
  ).toBe("0");
}

export async function selectQuestionDocument(
  fixture: SelectedQuestionLinks,
  document: string
): Promise<void> {
  if (document !== fixture.document) await requireMissingDocument(document);
  const selected = await sql(`
    with changed as (
      update comments set anchor = jsonb_set(anchor, '{artifact_id}', to_jsonb(${sqlLiteral(document)}::text))
      where id = ${sqlLiteral(fixture.root)}::uuid
        and issue_key = ${sqlLiteral(fixture.issue)} and anchor is not null
      returning anchor->>'artifact_id' as selected
    ) select selected from changed`);
  expect(selected, "the fixture changed its original selected document").toBe(document);
}

export function watchResponses(
  page: Page,
  relevant: (url: URL) => boolean
): SelectedQuestionResponses {
  const accepted: AcceptedRead[] = [];
  const requested: string[] = [];
  const failed: { read: string; error: string | null }[] = [];
  const unreadable: { read: string; error: string }[] = [];
  const pending: Promise<void>[] = [];
  const observe = async (response: Response): Promise<void> => {
    const outer = new URL(response.url());
    if (!logicalReads(outer).some(relevant)) return;
    try {
      const body: unknown = await response.json();
      const attribution = await response.headerValue("X-Dispatch-E2E-Response");
      if (!WRAPPED_READ.test(outer.pathname)) {
        accepted.push({
          attribution,
          body,
          outer: outer.href,
          outerStatus: response.status(),
          read: outer.href,
          retryAfter: await response.headerValue("retry-after"),
          status: response.status(),
        });
        return;
      }
      expect(response.status(), "the wrapper itself accepted the reads").toBe(200);
      const items = record(body)?.items;
      if (!Array.isArray(items)) throw new Error("the wrapper answered no items");
      const reads = logicalReads(outer);
      expect(items, "the wrapper answered every requested member").toHaveLength(reads.length);
      for (const [index, item] of items.entries()) {
        const member = record(item);
        const read = reads[index];
        if (
          read === undefined ||
          typeof member?.read !== "string" ||
          typeof member.status !== "number" ||
          !Object.hasOwn(member, "body")
        ) {
          throw new Error("the wrapper answered an unidentified member");
        }
        expect(
          new URL(member.read, outer).href,
          "the inner response keeps its requested place"
        ).toBe(read.href);
        if (relevant(read))
          accepted.push({
            attribution,
            body: member.body,
            outer: outer.href,
            outerStatus: response.status(),
            read: read.href,
            retryAfter: member.retry_after,
            status: member.status,
          });
      }
    } catch (error) {
      unreadable.push({ error: formatSelectedQuestionFailure(error), read: outer.href });
    }
  };
  const onRequest = (request: Request) => {
    for (const read of logicalReads(new URL(request.url())))
      if (relevant(read)) requested.push(read.href);
  };
  const onFailed = (request: Request) => {
    for (const read of logicalReads(new URL(request.url()))) {
      if (relevant(read))
        failed.push({ error: request.failure()?.errorText ?? null, read: read.href });
    }
  };
  const onResponse = (response: Response) => {
    pending.push(observe(response));
  };
  const settled = async (): Promise<void> => {
    for (let cursor = 0; cursor < pending.length; ) {
      const batch = pending.slice(cursor);
      cursor = pending.length;
      await Promise.all(batch);
    }
  };
  page.on("request", onRequest);
  page.on("requestfailed", onFailed);
  page.on("response", onResponse);
  return {
    accepted,
    requested,
    settled,
    async healthy(): Promise<void> {
      await settled();
      expect(unreadable, "a decode failure is not an intentional no-document answer").toEqual([]);
      expect(failed, "a transport failure is not an intentional no-document answer").toEqual([]);
    },
    evidence: () => ({ accepted, failed, requested, unreadable }),
    stop(): void {
      page.off("request", onRequest);
      page.off("requestfailed", onFailed);
      page.off("response", onResponse);
    },
  };
}

export function sourceRefusal(read: AcceptedRead | undefined, source: Source): void {
  expect(read?.status).toBe(404);
  expect(record(read?.body)?.code).toBe("NOT_FOUND");
  expect(record(read?.body)?.error).toBe(
    `the text of ${source.kind} ${source.id} belongs to no document`
  );
  for (const member of ["document", "questions", "items"])
    expect(record(read?.body)).not.toHaveProperty(member);
}

function assertMaps(
  observed: SelectedQuestionResponseWindow,
  document: string | null,
  question: string,
  issue: string,
  omitted: readonly Source[],
  cachedDocument = false
): void {
  const maps = observed.requested.flatMap((read) => {
    const source = mapSource(new URL(read));
    return source === undefined ? [] : [source];
  });
  const expected = [
    ...omitted.map(({ id, kind }) => ({ id, kind })),
    ...(document === null || cachedDocument ? [] : [{ id: document, kind: "artifact" }]),
  ];
  expect(
    maps,
    "null makes no lookup; an omitted source reads once; each uncached document reads once, with no substitute or retry"
  ).toEqual(expect.arrayContaining(expected));
  expect(maps).toHaveLength(expected.length);
  for (const source of omitted) {
    const answers = observed.accepted.filter((read) => {
      const from = mapSource(new URL(read.read));
      return from?.kind === source.kind && from.id === source.id;
    });
    expect(
      answers,
      `omitted metadata requires ${source.kind} ${source.id}'s own accepted response`
    ).toHaveLength(1);
    if (document === null) sourceRefusal(answers[0], source);
    else {
      expect(answers[0]?.status, "the authentic earlier source binding read succeeds").toBe(200);
      expect(record(answers[0]?.body)?.document).toBe(document);
    }
  }
  if (document === null || cachedDocument) return;
  const answers = observed.accepted.filter(
    (read) => mapSource(new URL(read.read))?.kind === "artifact"
  );
  expect(answers).toHaveLength(1);
  expect(answers[0]?.status).toBe(200);
  expect(record(answers[0]?.body)?.document).toBe(document);
  if (new URL(answers[0]?.read ?? "", "http://invalid.test").pathname === "/api/v2/asks") {
    expect(record(answers[0]?.body)?.items).toEqual(
      expect.arrayContaining([expect.objectContaining({ id: question, question_block_id: "q2" })])
    );
  } else {
    expect(record(answers[0]?.body)?.questions).toContainEqual({
      ask: question,
      block_id: "q2",
      reference: `dispatch://${issue}/ask/${question}`,
    });
  }
}

export function watchSelectedQuestionLinks(page: Page, fixture: SelectedQuestionLinks) {
  const observed = watchResponses(
    page,
    (url) =>
      mapSource(url) !== undefined ||
      /^\/api\/v[12]\/comments\//u.test(url.pathname) ||
      /^\/api\/v[12]\/issues\/[^/]+\/comments$/u.test(url.pathname)
  );
  return {
    ...observed,
    async assert(
      document: string | null,
      metadata: "named" | "omitted" | "either" = "either",
      cachedDocument = false
    ): Promise<void> {
      await assertSelectedQuestionLinks(observed, fixture, document, metadata, cachedDocument);
    },
  };
}

export async function assertSelectedQuestionLinks(
  observed: SelectedQuestionResponseWindow,
  fixture: SelectedQuestionLinks,
  document: string | null,
  metadata: "named" | "omitted" | "either" = "either",
  cachedDocument = false
): Promise<void> {
  await observed.healthy();
  const omitted: Source[] = [];
  for (const source of fixture.replies) {
    const rows = observed.accepted
      .filter((read) => read.status === 200 && mapSource(new URL(read.read)) === undefined)
      .flatMap((read) => textRows(read.body))
      .filter((row) => row.id === source.id);
    expect(rows.length, `accepted comment ${source.id} is present`).toBeGreaterThan(0);
    let named = false;
    let absent = false;
    for (const row of rows) {
      expect(row.issue_key).toBe(fixture.issue);
      expect(row.body, `accepted comment ${source.id} retains its complete text`).toBe(source.body);
      if (Object.hasOwn(row, "question_document")) {
        named = true;
        expect(
          row.question_document,
          row.question_document === document
            ? `comment ${source.id} names the selected result`
            : `comment ${source.id} names a different scope: ${JSON.stringify({
                document,
                fixture,
                metadata,
                observations: observed.evidence(),
                row,
                source,
              })}`
        ).toBe(document);
      } else absent = true;
    }
    if (metadata === "named") expect(absent, "the modern source names scope").toBe(false);
    if (metadata === "omitted")
      expect(absent, "the actual earlier response omits scope").toBe(true);
    expect(named && absent, "one source does not mix named and omitted metadata in this load").toBe(
      false
    );
    if (absent) omitted.push({ id: source.id, kind: "comment", text: source.body });
  }
  assertMaps(observed, document, fixture.question, fixture.issue, omitted, cachedDocument);
}

export async function selectedQuestionBodies(
  page: Page,
  fixture: SelectedQuestionLinks
): Promise<readonly { readonly reply: Locator; readonly body: Locator }[]> {
  const thread = await expandedComment(page, fixture.root);
  const bodies: { reply: Locator; body: Locator }[] = [];
  for (const source of fixture.replies) {
    const reply = thread.locator(`li[data-reply][data-issue-comment-result="${source.id}"]`);
    await expect(reply, `comment ${source.id} is drawn by identity`).toHaveCount(1);
    await expect(reply).toBeVisible();
    const body = reply.locator(RENDERED_BODY);
    await expect(body, `comment ${source.id} has one complete text node`).toHaveCount(1);
    bodies.push({ body, reply });
  }
  return bodies;
}

export interface SelectedQuestionDrawnCheck {
  immediate(): Promise<string[]>;
  ordinary(): Promise<void>;
}

export interface SelectedQuestionSurfaceDrawn {
  readonly body: Locator;
  readonly container: Locator;
  readonly inert: boolean;
  readonly lead?: string;
}

function normalizeVisibleText(text: string): string {
  return text
    .replace(/[\u200b-\u200d\ufeff]/gu, "")
    .replace(/\s+/gu, " ")
    .trim();
}

interface BodySnapshot {
  readonly visible: boolean;
  readonly text: string;
  readonly links: readonly {
    readonly href: string | null;
    readonly ref: string | null;
    readonly text: string;
  }[];
}

async function readBodySnapshots(locator: Locator): Promise<BodySnapshot[]> {
  return locator.evaluateAll((elements) =>
    elements.map((element) => {
      const html = element as HTMLElement;
      const style = window.getComputedStyle(html);
      const rect = html.getBoundingClientRect();
      const visible =
        style.display !== "none" &&
        style.visibility !== "hidden" &&
        rect.width > 0 &&
        rect.height > 0;
      const links = Array.from(html.querySelectorAll("a[href], [role=link]")).map((link) => ({
        href: link.getAttribute("href"),
        ref: link.getAttribute("data-dispatch-ref"),
        text: (link as HTMLElement).innerText ?? "",
      }));
      return { links, text: html.innerText ?? "", visible };
    })
  );
}

export async function selectedQuestionTextProblems(
  bodies: readonly { readonly reply: Locator; readonly body: Locator }[],
  fixture: SelectedQuestionLinks,
  linked: boolean
): Promise<string[]> {
  const problems: string[] = [];
  if (bodies.length !== fixture.replies.length) {
    problems.push(`expected ${fixture.replies.length} reply bodies, got ${bodies.length}`);
    return problems;
  }
  const title = questionText("q2", "selected notes");
  const href = `/issues/${fixture.issue}/asks/${fixture.question}`;
  const ref = `dispatch://${fixture.issue}/ask/${fixture.question}`;
  for (const [index, source] of fixture.replies.entries()) {
    const drawn = bodies[index];
    if (drawn === undefined) {
      problems.push(`comment ${source.id} has no text locator`);
      continue;
    }
    const { body, reply } = drawn;
    const regions = await reply.getByRole("region", { name: "References" }).count();
    if (!linked) {
      const snapshots = await readBodySnapshots(body);
      if (snapshots.length !== 1)
        problems.push(`comment ${source.id} expected 1 body node, got ${snapshots.length}`);
      else {
        const [snapshot] = snapshots;
        if (!snapshot?.visible) problems.push(`comment ${source.id} body is not visible`);
        if (normalizeVisibleText(snapshot?.text ?? "") !== normalizeVisibleText(source.body)) {
          problems.push(
            `comment ${source.id} visible text ${JSON.stringify(snapshot?.text)} !== ${JSON.stringify(source.body)}`
          );
        }
        if ((snapshot?.links.length ?? 0) !== 0)
          problems.push(
            `comment ${source.id} exception text has ${snapshot?.links.length} link(s)`
          );
      }
      if (regions !== 0)
        problems.push(`comment ${source.id} exception rendered ${regions} References region(s)`);
    } else if (index === 0) {
      const cards = await reply
        .getByRole("region", { name: "References" })
        .getByRole("link")
        .evaluateAll((elements) =>
          elements.map((element) => {
            const html = element as HTMLElement;
            const style = window.getComputedStyle(html);
            const rect = html.getBoundingClientRect();
            return {
              href: html.getAttribute("href"),
              title: (html.querySelector("span") as HTMLElement | null)?.innerText ?? "",
              visible:
                style.display !== "none" &&
                style.visibility !== "hidden" &&
                rect.width > 0 &&
                rect.height > 0,
            };
          })
        );
      if (cards.length !== 1)
        problems.push(`comment ${source.id} expected 1 References card link, got ${cards.length}`);
      else {
        const [card] = cards;
        if (!card?.visible)
          problems.push(`comment ${source.id} References card link is not visible`);
        if (card?.href !== href)
          problems.push(
            `comment ${source.id} card href ${JSON.stringify(card?.href)} !== ${JSON.stringify(href)}`
          );
        if (normalizeVisibleText(card?.title ?? "") !== normalizeVisibleText(title)) {
          problems.push(
            `comment ${source.id} card title ${JSON.stringify(card?.title)} !== ${JSON.stringify(title)}`
          );
        }
      }
    } else {
      const snapshots = await readBodySnapshots(body);
      if (snapshots.length !== 1)
        problems.push(`comment ${source.id} expected 1 body node, got ${snapshots.length}`);
      else {
        const [snapshot] = snapshots;
        if (!snapshot?.visible) problems.push(`comment ${source.id} body is not visible`);
        const expectedText = `Beside the reference: ${title} today.`;
        if (normalizeVisibleText(snapshot?.text ?? "") !== normalizeVisibleText(expectedText)) {
          problems.push(
            `comment ${source.id} visible text ${JSON.stringify(snapshot?.text)} !== ${JSON.stringify(expectedText)}`
          );
        }
        const matched = (snapshot?.links ?? []).filter((link) => link.ref === ref);
        if (matched.length !== 1)
          problems.push(`comment ${source.id} expected 1 link for ${ref}, got ${matched.length}`);
        else {
          if (matched[0]?.href !== href)
            problems.push(
              `comment ${source.id} link href ${JSON.stringify(matched[0]?.href)} !== ${JSON.stringify(href)}`
            );
          if (normalizeVisibleText(matched[0]?.text ?? "") !== normalizeVisibleText(title)) {
            problems.push(
              `comment ${source.id} link text ${JSON.stringify(matched[0]?.text)} !== ${JSON.stringify(title)}`
            );
          }
        }
      }
      if (regions !== 0)
        problems.push(`comment ${source.id} beside-text rendered ${regions} References region(s)`);
    }
  }
  return problems;
}

export async function expectSelectedQuestionText(
  bodies: readonly { readonly reply: Locator; readonly body: Locator }[],
  fixture: SelectedQuestionLinks,
  linked: boolean
): Promise<void> {
  expect(bodies).toHaveLength(fixture.replies.length);
  for (const [index, source] of fixture.replies.entries()) {
    const drawn = bodies[index];
    if (drawn === undefined) throw new Error(`comment ${source.id} has no text locator`);
    const { body, reply } = drawn;
    if (!linked) {
      await expect(body, `comment ${source.id} retains its complete visible text`).toBeVisible();
      await expect(
        body,
        `comment ${source.id} retains its complete visible text and literal #q2`
      ).toHaveText(source.body, { useInnerText: true });
      await expect(reply.getByRole("region", { name: "References" })).toHaveCount(0);
      await expect(
        body.locator("a[href], [role=link]"),
        "the exception text has no link"
      ).toHaveCount(0);
    } else if (index === 0) {
      const card = reply.getByRole("region", { name: "References" }).getByRole("link");
      await expect(card).toBeVisible();
      await expect(card).toHaveCount(1);
      await expect(card).toHaveAttribute(
        "href",
        `/issues/${fixture.issue}/asks/${fixture.question}`
      );
      await expect(card.locator("span").first()).toHaveText(questionText("q2", "selected notes"));
    } else {
      await expect(body, `comment ${source.id} retains its complete visible text`).toBeVisible();
      const link = body.locator(
        `a[data-dispatch-ref="dispatch://${fixture.issue}/ask/${fixture.question}"]`
      );
      await expect(link).toHaveCount(1);
      await expect(link).toHaveText(questionText("q2", "selected notes"));
      await expect(link).toHaveAttribute(
        "href",
        `/issues/${fixture.issue}/asks/${fixture.question}`
      );
      await expect(body).toHaveText(
        `Beside the reference: ${questionText("q2", "selected notes")} today.`,
        { useInnerText: true }
      );
      await expect(reply.getByRole("region", { name: "References" })).toHaveCount(0);
    }
  }
}

export function selectedQuestionTextCheck(
  bodies: readonly { readonly reply: Locator; readonly body: Locator }[],
  fixture: SelectedQuestionLinks,
  linked: boolean
): SelectedQuestionDrawnCheck {
  return {
    immediate: () => selectedQuestionTextProblems(bodies, fixture, linked),
    ordinary: () => expectSelectedQuestionText(bodies, fixture, linked),
  };
}

export async function seedSelectedQuestionSurface(
  form: SelectedQuestionForm,
  project = "CORE"
): Promise<SelectedQuestionSurface> {
  const issue = await createIssue(
    {
      project,
      spec: `${ANCHOR}\n\n${questionBlock("q2", "substitute spec")}\n`,
      title: `Selected question ${form}`,
    },
    { login: "alice" }
  );
  const notes = await createIssueArtifact(
    issue.key,
    {
      content: `${ANCHOR}\n\n${questionBlock("q2", "selected notes")}\n`,
      name: "selected-notes.md",
    },
    { login: "alice" }
  );
  const selected = (await settledQuestions(issue.key, notes.artifact.slug, ["q2"])).q2;
  const primary = (await settledQuestions(issue.key, "spec", ["q2"])).q2;
  if (selected === undefined || primary === undefined)
    throw new Error("both documents must declare the matching q2");
  expect(selected.id).not.toBe(primary.id);
  const message =
    form === "message-body" || form === "message-quotation" || form === "message-parent-text";
  const document = message ? issue.primary_artifact_id : notes.artifact.id;
  const question = message ? primary.id : selected.id;
  const title = questionText("q2", message ? "substitute spec" : "selected notes");
  const text = `The ${form} keeps #q2 today.`;
  const anchor = { artifact: notes.artifact.slug, quote: ANCHOR };
  let source: SelectedQuestionSurface["source"];
  let root: string;
  let holder: string | undefined;
  let block: string | undefined;
  let associatedAsk: string | undefined;
  let anchorTable: SelectedQuestionSurface["anchorTable"];
  let anchorId: string | undefined;
  let storedAnchor: string | null = null;
  if (message) {
    const made = await createMessage(issue.key, { body: text }, { login: "alice" });
    source = { id: made.id, kind: "message" };
    root = made.id;
    if (form === "message-quotation") {
      const reply = await createMessage(
        issue.key,
        {
          body: "The quoted message stays above this reply.",
          in_reply_to: made.id,
          in_reply_to_block: "b1",
        },
        { login: "alice" }
      );
      expect(reply.reply_block).toMatchObject({
        block_id: "b1",
        node: `message/${made.id}#b1`,
        text,
      });
      holder = reply.id;
      block = "b1";
    } else if (form === "message-parent-text") {
      block = "b1";
      holder = (
        await createComment(
          issue.key,
          { body: `Read dispatch://${issue.key}/message/${made.id}#b-b1 here.` },
          { login: "alice" }
        )
      ).id;
    }
  } else if (form === "ask-body" || form === "quoted-ask" || form === "ask-parent-text") {
    const made = await createAsk(
      issue.key,
      form === "ask-parent-text"
        ? {
            anchor,
            options: [{ label: text }, { label: "Wait" }],
            question: "Which selection stays in this option?",
          }
        : { anchor, question: text },
      { login: "alice" }
    );
    source = { id: made.id, kind: "ask" };
    root = made.id;
    anchorId = made.id;
    anchorTable = "asks";
    storedAnchor = JSON.stringify(made.anchor);
    if (form === "quoted-ask")
      holder = (
        await createComment(
          issue.key,
          { ask_id: made.id, body: "This reply keeps the captured question above it." },
          { login: "alice" }
        )
      ).id;
    if (form === "ask-parent-text") {
      const read = await getAsk(made.id);
      const part = read.ask.options?.[0]?.id;
      if (part === undefined || part === "")
        throw new Error("the actual ask read names no option part");
      block = part;
      holder = (
        await createMessage(
          issue.key,
          { body: `Read dispatch://${issue.key}/ask/${made.id}#b-${part} here.` },
          { login: "alice" }
        )
      ).id;
    }
  } else if (form === "associated-ask" || form === "earlier-local-choice") {
    const ask = await createAsk(
      issue.key,
      { question: "The associated ask has an implicit issue-spec choice." },
      { login: "alice" }
    );
    associatedAsk = ask.id;
    const made =
      form === "associated-ask"
        ? await createComment(issue.key, { ask_id: ask.id, body: text }, { login: "alice" })
        : await createComment(issue.key, { anchor, body: text }, { login: "alice" });
    if (form === "earlier-local-choice") {
      expect(
        await sql(
          `with changed as (update comments set ask_id = ${sqlLiteral(ask.id)}::uuid where id = ${sqlLiteral(made.id)}::uuid and issue_key = ${sqlLiteral(issue.key)} and anchor->>'artifact_id' = ${sqlLiteral(document)} returning ask_id) select ask_id::text from changed`
        )
      ).toBe(ask.id);
    }
    source = { id: made.id, kind: "comment" };
    root = made.id;
  } else {
    const made = await createComment(issue.key, { anchor, body: text }, { login: "alice" });
    source = { id: made.id, kind: "comment" };
    root = made.id;
    anchorId = made.id;
    anchorTable = "comments";
    storedAnchor = JSON.stringify(made.anchor);
    if (form === "comment-quotation") {
      const blocks = await getCommentBlocks(made.id);
      expect(blocks.indexed).toBe(true);
      expect((blocks.blocks ?? []).map(({ id, text: words }) => ({ id, text: words }))).toEqual([
        { id: "b1", text },
      ]);
      const reply = await createComment(
        issue.key,
        {
          body: "The quoted comment stays above this reply.",
          reply_to: made.id,
          reply_to_block: "b1",
        },
        { login: "alice" }
      );
      expect(reply.reply_block).toMatchObject({
        block_id: "b1",
        node: `comment/${made.id}#b1`,
        text,
      });
      holder = reply.id;
      block = "b1";
    }
    if (form === "comment-parent-text") {
      const blocks = await getCommentBlocks(made.id);
      expect((blocks.blocks ?? []).map(({ id, text: words }) => ({ id, text: words }))).toEqual([
        { id: "b1", text },
      ]);
      block = "b1";
      holder = (
        await createMessage(
          issue.key,
          { body: `Read dispatch://${issue.key}/comment/${made.id}#b-b1 here.` },
          { login: "alice" }
        )
      ).id;
    }
  }
  const eventSource = form === "quoted-ask" ? holder : source.id;
  const events = (await getIssueEvents(issue.key, {}, { login: "alice" })).filter((event) => {
    const payload = record(event.payload);
    return (
      payload?.id === eventSource &&
      event.type === (form === "ask-body" ? "ask.opened" : "comment.created")
    );
  });
  const needsEvent = [
    "quoted-ask",
    "associated-ask",
    "earlier-local-choice",
    "comment-derived-body",
  ].includes(form);
  if (needsEvent)
    expect(events, "the pinned derived text has one actual source event").toHaveLength(1);
  const event = needsEvent ? events[0] : undefined;
  return {
    anchor: storedAnchor,
    anchorId,
    anchorTable,
    associatedAsk,
    block,
    document: form === "associated-ask" ? issue.primary_artifact_id : document,
    event: event === undefined ? undefined : { id: event.id, seq: event.seq },
    form,
    holder,
    issue: issue.key,
    question: form === "associated-ask" ? primary.id : question,
    root,
    source,
    text,
    title: form === "associated-ask" ? questionText("q2", "substitute spec") : title,
  };
}

export async function setSelectedQuestionSurfaceMissing(
  fixture: SelectedQuestionSurface,
  missing: boolean
): Promise<void> {
  if (
    fixture.anchorTable === undefined ||
    fixture.anchorId === undefined ||
    fixture.anchor === null
  )
    throw new Error(`${fixture.form} exposes no explicit stored anchor`);
  if (missing) await requireMissingDocument(MISSING_QUESTION_DOCUMENT);
  const anchor = JSON.parse(fixture.anchor) as Record<string, unknown>;
  if (missing) anchor.artifact_id = MISSING_QUESTION_DOCUMENT;
  expect(
    await sql(
      `with changed as (update ${fixture.anchorTable} set anchor = ${sqlLiteral(JSON.stringify(anchor))}::jsonb where id = ${sqlLiteral(fixture.anchorId)}::uuid and issue_key = ${sqlLiteral(fixture.issue)} returning anchor->>'artifact_id' as selected) select selected from changed`
    )
  ).toBe(missing ? MISSING_QUESTION_DOCUMENT : fixture.document);
}

export async function setSelectedQuestionSurfaceReserved(
  fixture: SelectedQuestionSurface,
  reserved: boolean
): Promise<void> {
  await setSelectedQuestionReserved(
    fixture.associatedAsk === undefined
      ? { id: fixture.document, issue: fixture.issue, kind: "artifact" }
      : { id: fixture.associatedAsk, issue: fixture.issue, kind: "ask" },
    reserved
  );
}

async function openSelectedQuestionParentPreview(
  page: Page,
  fixture: SelectedQuestionSurface
): Promise<Locator> {
  const citation = conversationTurn(
    page,
    fixture.form === "message-parent-text" ? "comment" : "message",
    fixture.holder ?? ""
  ).locator(
    `a[data-dispatch-ref="dispatch://${fixture.issue}/${fixture.source.kind}/${fixture.source.id}#b-${fixture.block}"]`
  );
  await expect(citation).toHaveCount(1);
  await page.keyboard.press("Escape");
  await page.mouse.move(0, 0);
  await page.keyboard.press("Tab");
  await citation.focus();
  const preview = page.locator("#ref-preview");
  await expect(preview).toBeVisible();
  return preview;
}

export async function selectedQuestionSurfaceBody(
  page: Page,
  fixture: SelectedQuestionSurface
): Promise<{
  readonly body: Locator;
  readonly container: Locator;
  readonly inert: boolean;
  readonly lead?: string;
}> {
  if (fixture.event !== undefined) {
    const row = page.locator(`[data-event-seq="${fixture.event.seq}"]`);
    await expect(row, `event ${fixture.event.id} is drawn at its accepted sequence`).toHaveCount(1);
    if (fixture.form === "quoted-ask")
      return { body: row.locator("[data-markdown-preview]"), container: row, inert: false };
    const pin = await settledState("the source event's pin", [
      ["unpinned", row.getByRole("button", { exact: true, name: "Pin" })],
      ["pinned", row.getByRole("button", { exact: true, name: "Unpin" })],
    ]);
    if (pin === "unpinned") await row.getByRole("button", { exact: true, name: "Pin" }).click();
    await expect(row.getByRole("button", { exact: true, name: "Unpin" })).toHaveAttribute(
      "aria-pressed",
      "true"
    );
    const margin = page.getByTestId("margin-sheet");
    await margin.getByRole("tab", { exact: true, name: "Pinned" }).click();
    const container = margin.getByRole("article");
    await expect(container, `only source event ${fixture.event.id} was pinned`).toHaveCount(1);
    return { body: container.locator(RENDERED_BODY), container, inert: false };
  }
  if (fixture.form.endsWith("-parent-text")) {
    const container = await openSelectedQuestionParentPreview(page, fixture);
    return { body: container.locator("[data-markdown-preview]"), container, inert: true };
  }
  if (fixture.form === "comment-body" || fixture.form === "comment-quotation") {
    const thread = await expandedComment(page, fixture.root);
    if (fixture.form === "comment-body")
      return {
        body: thread
          .locator(`[data-issue-comment-result="${fixture.root}"]`)
          .locator(RENDERED_BODY),
        container: thread,
        inert: false,
      };
    const reply = thread.locator(`li[data-reply][data-issue-comment-result="${fixture.holder}"]`);
    await expect(reply).toHaveCount(1);
    return {
      body: reply.locator("[data-markdown-preview]"),
      container: reply,
      inert: false,
      lead: "— ",
    };
  }
  if (fixture.form === "ask-body") {
    const container = conversationTurn(page, "ask", fixture.root);
    await expect(container).toHaveCount(1);
    return {
      body: container.locator("[data-ask-question]").locator(RENDERED_BODY),
      container,
      inert: false,
    };
  }
  const container = conversationTurn(page, "message", fixture.holder ?? fixture.root);
  await expect(container).toHaveCount(1);
  return {
    body: container.locator(
      fixture.form === "message-quotation" ? "[data-markdown-preview]" : RENDERED_BODY
    ),
    container,
    inert: fixture.form === "message-quotation",
    lead: fixture.form === "message-quotation" ? "— " : "",
  };
}

export function selectedQuestionSurfacePath(fixture: SelectedQuestionSurface): string {
  return `/issues/${fixture.issue}/${fixture.event === undefined ? "conversation" : "activity"}`;
}

export async function selectedQuestionSurfaceTextProblems(
  drawn: SelectedQuestionSurfaceDrawn,
  fixture: SelectedQuestionSurface,
  linked: boolean
): Promise<string[]> {
  const problems: string[] = [];
  const snapshots = await readBodySnapshots(drawn.body);
  if (snapshots.length !== 1) {
    problems.push(
      `${fixture.form} ${fixture.source.id} expected 1 body node, got ${snapshots.length}`
    );
    return problems;
  }
  const [snapshot] = snapshots;
  if (!snapshot?.visible) problems.push(`${fixture.form} ${fixture.source.id} body is not visible`);
  const shown = `${drawn.lead ?? ""}${linked ? fixture.text.replace("#q2", fixture.title) : fixture.text}`;
  if (normalizeVisibleText(snapshot?.text ?? "") !== normalizeVisibleText(shown)) {
    problems.push(
      `${fixture.form} visible text ${JSON.stringify(snapshot?.text)} !== ${JSON.stringify(shown)}`
    );
  }
  const links = snapshot?.links ?? [];
  if (!linked || drawn.inert) {
    if (links.length !== 0)
      problems.push(`${fixture.form} drew ${links.length} link(s) where none is allowed`);
  } else {
    const href = `/issues/${fixture.issue}/asks/${fixture.question}`;
    const ref = `dispatch://${fixture.issue}/ask/${fixture.question}`;
    if (links.length !== 1) problems.push(`${fixture.form} expected 1 link, got ${links.length}`);
    else {
      if (links[0]?.href !== href)
        problems.push(
          `${fixture.form} link href ${JSON.stringify(links[0]?.href)} !== ${JSON.stringify(href)}`
        );
      if (links[0]?.ref !== ref)
        problems.push(
          `${fixture.form} link ref ${JSON.stringify(links[0]?.ref)} !== ${JSON.stringify(ref)}`
        );
      if (normalizeVisibleText(links[0]?.text ?? "") !== normalizeVisibleText(fixture.title)) {
        problems.push(
          `${fixture.form} link text ${JSON.stringify(links[0]?.text)} !== ${JSON.stringify(fixture.title)}`
        );
      }
    }
  }
  return problems;
}

export async function expectSelectedQuestionSurfaceText(
  drawn: SelectedQuestionSurfaceDrawn,
  fixture: SelectedQuestionSurface,
  linked: boolean
): Promise<void> {
  await expect(
    drawn.body,
    `${fixture.form} ${fixture.source.id} has one complete text node`
  ).toHaveCount(1);
  await expect(
    drawn.body,
    `${fixture.form} ${fixture.source.id} retains its complete visible text`
  ).toBeVisible();
  const shown = linked ? fixture.text.replace("#q2", fixture.title) : fixture.text;
  await expect(
    drawn.body,
    `${fixture.form} retains its complete visible text and literal #q2 in the exception`
  ).toHaveText(`${drawn.lead ?? ""}${shown}`, { useInnerText: true });
  const links = drawn.body.locator("a[href], [role=link]");
  if (!linked || drawn.inert)
    await expect(
      links,
      "no scope-derived link appears in the exception or an inert quotation"
    ).toHaveCount(0);
  else {
    await expect(links).toHaveCount(1);
    await expect(links).toHaveAttribute(
      "href",
      `/issues/${fixture.issue}/asks/${fixture.question}`
    );
    await expect(links).toHaveAttribute(
      "data-dispatch-ref",
      `dispatch://${fixture.issue}/ask/${fixture.question}`
    );
    await expect(links).toHaveText(fixture.title);
  }
}

export function selectedQuestionSurfaceTextCheck(
  drawn: SelectedQuestionSurfaceDrawn,
  fixture: SelectedQuestionSurface,
  linked: boolean
): SelectedQuestionDrawnCheck {
  return {
    immediate: () => selectedQuestionSurfaceTextProblems(drawn, fixture, linked),
    ordinary: () => expectSelectedQuestionSurfaceText(drawn, fixture, linked),
  };
}

export function selectedQuestionSurfaceReads(url: URL, fixture: SelectedQuestionSurface): boolean {
  if (mapSource(url) !== undefined) return false;
  if (fixture.event !== undefined)
    return (
      url.pathname === `/api/v1/issues/${fixture.issue}/events` ||
      url.pathname === `/api/v2/issues/${fixture.issue}/events`
    );
  if (fixture.form.endsWith("-parent-text"))
    return (
      (url.pathname === "/api/v1/references" || url.pathname === "/api/v2/references") &&
      url.searchParams.get("to") ===
        `dispatch://${fixture.issue}/${fixture.source.kind}/${fixture.source.id}#b-${fixture.block}`
    );
  const kind = fixture.form.startsWith("message")
    ? "messages"
    : fixture.form === "ask-body"
      ? "asks"
      : "comments";
  return (
    ((url.pathname === `/api/v1/issues/${fixture.issue}/${kind}` ||
      url.pathname === `/api/v2/issues/${fixture.issue}/${kind}`) &&
      (kind !== "comments" || !url.searchParams.has("artifact"))) ||
    url.pathname === `/api/v1/${kind}/${fixture.source.id}` ||
    url.pathname === `/api/v2/${kind}/${fixture.source.id}`
  );
}

export function selectedQuestionSurfaceScopes(
  value: unknown,
  fixture: SelectedQuestionSurface
): Record<string, unknown>[] {
  const scoped: Record<string, unknown>[] = [];
  if (fixture.event !== undefined) {
    for (const event of eventRows(value).filter((row) => row.id === fixture.event?.id)) {
      expect(event.issue_key).toBe(fixture.issue);
      expect(event.seq).toBe(fixture.event.seq);
      const payload = record(event.payload);
      if (fixture.form === "quoted-ask") {
        expect(payload?.id).toBe(fixture.holder);
        expect(payload?.ask_id).toBe(fixture.source.id);
        expect(payload?.ask_question, "the captured ask retains all its original words").toBe(
          fixture.text
        );
        scoped.push(event);
      } else {
        expect(payload?.id).toBe(fixture.source.id);
        expect(payload?.body).toBe(fixture.text);
        scoped.push(event);
      }
    }
  } else if (fixture.form.endsWith("-parent-text")) {
    const node = record(record(value)?.node);
    const parent = record(node?.parent);
    if (parent?.id === fixture.source.id) {
      expect(parent.kind).toBe(fixture.source.kind);
      expect(node?.text).toBe(fixture.text);
      scoped.push(parent);
    }
  } else if (fixture.block !== undefined) {
    for (const holder of textRows(value).filter((row) => row.id === fixture.holder)) {
      expect(holder.issue_key).toBe(fixture.issue);
      const block = record(holder.reply_block);
      expect(block?.node).toBe(`${fixture.source.kind}/${fixture.source.id}#${fixture.block}`);
      expect(block?.text).toBe(fixture.text);
      if (block !== undefined) scoped.push(block);
    }
  } else {
    for (const row of textRows(value).filter((row) => row.id === fixture.source.id)) {
      expect(row.issue_key).toBe(fixture.issue);
      expect(row[fixture.source.kind === "ask" ? "question" : "body"]).toBe(fixture.text);
      scoped.push(row);
    }
  }
  return scoped;
}

export function watchSelectedQuestionSurface(page: Page, fixture: SelectedQuestionSurface) {
  const observed = watchResponses(
    page,
    (url) => mapSource(url) !== undefined || selectedQuestionSurfaceReads(url, fixture)
  );
  return {
    ...observed,
    async assert(
      document: string | null,
      metadata: "named" | "omitted" | "either" = "named",
      cachedDocument = false
    ): Promise<void> {
      await assertSelectedQuestionSurface(observed, fixture, document, metadata, cachedDocument);
    },
  };
}

export async function assertSelectedQuestionSurface(
  observed: SelectedQuestionResponseWindow,
  fixture: SelectedQuestionSurface,
  document: string | null,
  metadata: "named" | "omitted" | "either" = "named",
  cachedDocument = false
): Promise<void> {
  await observed.healthy();
  const scoped = observed.accepted
    .filter((answer) => answer.status === 200 && mapSource(new URL(answer.read)) === undefined)
    .flatMap((read) => selectedQuestionSurfaceScopes(read.body, fixture))
    .map((row) =>
      fixture.form === "quoted-ask"
        ? Object.hasOwn(row, "ask_question_document")
          ? { question_document: row.ask_question_document }
          : {}
        : row
    );
  expect(
    scoped.length,
    `${fixture.form} accepted its exact source and complete text`
  ).toBeGreaterThan(0);
  const absent = scoped.filter((row) => !Object.hasOwn(row, "question_document"));
  if (metadata === "named") expect(absent, "the retained form names scope").toHaveLength(0);
  if (metadata === "omitted") expect(absent).toHaveLength(scoped.length);
  for (const row of scoped) {
    if (Object.hasOwn(row, "question_document")) {
      expect(
        row.question_document,
        row.question_document === document
          ? `${fixture.form} names the selected result`
          : `${fixture.form} names a different scope: ${JSON.stringify({
              document,
              fixture,
              metadata,
              observations: observed.evidence(),
              row,
            })}`
      ).toBe(document);
    }
  }
  const omitted = absent.length === 0 ? [] : [{ ...fixture.source, text: fixture.text }];
  assertMaps(observed, document, fixture.question, fixture.issue, omitted, cachedDocument);
}

export async function dropSelectedQuestionTextControl(
  body: Locator,
  check: SelectedQuestionDrawnCheck
): Promise<void> {
  expect(
    await settledValue("the exception text before its drop control", () => check.immediate()),
    "the settled exception text satisfies its predicate before the drop control"
  ).toEqual([]);
  const original = await body.innerHTML();
  await releaseAfter(
    async () => {
      await body.evaluate((element) => {
        element.textContent = "";
      });
      const problems = await check.immediate();
      expect(
        problems.length,
        "dropping the exception text must immediately fail its complete-text predicate"
      ).toBeGreaterThan(0);
      console.info(
        `selected-question control full-text-drop: rejected complete-text predicate: ${JSON.stringify(problems)}`
      );
    },
    () =>
      body.evaluate((element, html) => {
        element.innerHTML = html;
      }, original)
  );
  await check.ordinary();
  expect(
    await settledValue("the exception text after its drop control restores it", () =>
      check.immediate()
    ),
    "the restored exception text satisfies its predicate again"
  ).toEqual([]);
  console.info("selected-question control full-text-drop: restored complete-text predicate passed");
}

export async function hideSelectedQuestionReferenceControl(
  body: Locator,
  check: SelectedQuestionDrawnCheck
): Promise<void> {
  expect(
    await settledValue("the exception text before its hidden-reference control", () =>
      check.immediate()
    ),
    "the settled exception text satisfies its predicate before #q2 is hidden"
  ).toEqual([]);
  const original = await body.innerHTML();
  await releaseAfter(
    async () => {
      await body.evaluate((element) => {
        const walker = document.createTreeWalker(element, NodeFilter.SHOW_TEXT);
        for (let node = walker.nextNode(); node !== null; node = walker.nextNode()) {
          const at = node.textContent?.indexOf("#q2") ?? -1;
          if (at < 0 || !(node instanceof Text)) continue;
          const reference = node.splitText(at);
          reference.splitText(3);
          const hidden = document.createElement("span");
          hidden.style.display = "none";
          reference.replaceWith(hidden);
          hidden.append(reference);
          return;
        }
        throw new Error("the complete exception text contains no literal #q2 to hide");
      });
      const problems = await check.immediate();
      expect(
        problems.length,
        "hiding only the literal reference must immediately fail the complete-visible-text predicate"
      ).toBeGreaterThan(0);
      console.info(
        `selected-question control hidden-reference: rejected complete-visible-text predicate: ${JSON.stringify(problems)}`
      );
    },
    () =>
      body.evaluate((element, html) => {
        element.innerHTML = html;
      }, original)
  );
  await check.ordinary();
  expect(
    await settledValue("the exception text after its hidden-reference control restores it", () =>
      check.immediate()
    ),
    "the restored reference satisfies the predicate again"
  ).toEqual([]);
  console.info(
    "selected-question control hidden-reference: restored complete-visible-text predicate passed"
  );
}

export const DECODE_CONTROL_HEADER = "X-Selected-Question-Decode-Control";
const DECODE_STATE_KEY = "__selectedQuestionDecodeControlState";

export interface SelectedQuestionDecodeObservation {
  readonly installId: string;
  readonly registered: readonly string[];
  readonly used: readonly string[];
}

export interface SelectedQuestionDecodeControl {
  readonly installId: string;
  register(body: unknown): Promise<string>;
  observation(): Promise<SelectedQuestionDecodeObservation>;
  stop(): Promise<void>;
}

function installDecodeWrapperInWindow(args: {
  readonly fallback: { readonly key: string; readonly value: unknown };
  readonly header: string;
  readonly installId: string;
  readonly stateKey: string;
}): void {
  interface DecodeState {
    readonly active: Set<string>;
    readonly fallbacks: Map<string, unknown>;
    readonly originalJson: typeof Response.prototype.json;
    readonly used: Set<string>;
    readonly wrappedJson: typeof Response.prototype.json;
  }
  let state = Reflect.get(window, args.stateKey) as DecodeState | undefined;
  if (state === undefined) {
    const originalJson = Response.prototype.json;
    const active = new Set<string>();
    const fallbacks = new Map<string, unknown>();
    const used = new Set<string>();
    const wrappedJson: typeof Response.prototype.json = async function (this: globalThis.Response) {
      try {
        return await originalJson.call(this);
      } catch (error) {
        const token = this.headers.get(args.header);
        if (token === null || !(error instanceof SyntaxError) || !fallbacks.has(token)) throw error;
        used.add(token);
        return structuredClone(fallbacks.get(token));
      }
    };
    state = { active, fallbacks, originalJson, used, wrappedJson };
    Reflect.set(window, args.stateKey, state);
    Response.prototype.json = wrappedJson;
  }
  state.active.add(args.installId);
  state.fallbacks.set(args.fallback.key, args.fallback.value);
}

export async function hasActiveDecodeControls(page: Page): Promise<boolean> {
  if (page.isClosed()) return false;
  return page.evaluate((stateKey) => {
    const state = Reflect.get(window, stateKey) as
      | { active: Set<string>; fallbacks: Map<string, unknown>; used: Set<string> }
      | undefined;
    return (
      state !== undefined &&
      (state.active.size > 0 || state.fallbacks.size > 0 || state.used.size > 0)
    );
  }, DECODE_STATE_KEY);
}

export async function installSelectedQuestionDecodeControl(
  page: Page
): Promise<SelectedQuestionDecodeControl> {
  const installId = randomUUID();
  const registered: string[] = [];
  let sequence = 0;
  return {
    installId,
    async register(body: unknown): Promise<string> {
      const token = `${installId}:${++sequence}`;
      registered.push(token);
      await page.evaluate(installDecodeWrapperInWindow, {
        fallback: { key: token, value: body },
        header: DECODE_CONTROL_HEADER,
        installId,
        stateKey: DECODE_STATE_KEY,
      });
      return token;
    },
    async observation(): Promise<SelectedQuestionDecodeObservation> {
      const used = page.isClosed()
        ? []
        : await page.evaluate(
            ({ keys, stateKey }) => {
              const state = Reflect.get(window, stateKey) as { used: Set<string> } | undefined;
              return state === undefined ? [] : keys.filter((key) => state.used.has(key));
            },
            { keys: registered, stateKey: DECODE_STATE_KEY }
          );
      return { installId, registered: [...registered], used };
    },
    async stop(): Promise<void> {
      if (page.isClosed()) return;
      await page.evaluate(
        ({ id, keys, stateKey }) => {
          const state = Reflect.get(window, stateKey) as
            | {
                readonly active: Set<string>;
                readonly fallbacks: Map<string, unknown>;
                readonly originalJson: typeof Response.prototype.json;
                readonly used: Set<string>;
                readonly wrappedJson: typeof Response.prototype.json;
              }
            | undefined;
          if (state === undefined) return;
          state.active.delete(id);
          for (const key of keys) {
            state.fallbacks.delete(key);
            state.used.delete(key);
          }
          if (state.active.size === 0 && state.fallbacks.size === 0) {
            if (Response.prototype.json === state.wrappedJson) {
              Response.prototype.json = state.originalJson;
            }
            Reflect.deleteProperty(window, stateKey);
          }
        },
        { id: installId, keys: registered, stateKey: DECODE_STATE_KEY }
      );
    },
  };
}

export async function installSelectedQuestionFault(
  page: Page,
  fixture: SelectedQuestionLinks,
  fault: "malformed" | "transport",
  silenceDecode = false
) {
  const captured: {
    readonly url: string;
    readonly status: number;
    readonly body: string;
    readonly delivery: string;
  }[] = [];
  const matches = (url: URL) =>
    logicalReads(url).some(
      (read) =>
        ((read.pathname === `/api/v1/issues/${fixture.issue}/comments` ||
          read.pathname === `/api/v2/issues/${fixture.issue}/comments`) &&
          !read.searchParams.has("artifact")) ||
        fixture.replies.some(
          (source) =>
            read.pathname === `/api/v1/comments/${source.id}` ||
            read.pathname === `/api/v2/comments/${source.id}`
        )
    );
  const decodeControl = silenceDecode
    ? await installSelectedQuestionDecodeControl(page)
    : undefined;
  const pending: Promise<void>[] = [];
  const intercept = async (route: Route) => {
    const response = await route.fetch();
    const body = await response.text();
    expect(
      response.status(),
      "the injected fault starts from an actual successful source response"
    ).toBe(200);
    const decoded: unknown = JSON.parse(body);
    const rows = textRows(decoded);
    const sources = fixture.replies.filter((source) => rows.some((row) => row.id === source.id));
    expect(sources.length, "the actual answer contains this case's source").toBeGreaterThan(0);
    for (const source of sources)
      expect(rows).toEqual(
        expect.arrayContaining([expect.objectContaining({ id: source.id, body: source.body })])
      );
    captured.push({
      body,
      delivery:
        fault === "transport"
          ? "aborted after capture"
          : silenceDecode
            ? "malformed; browser decode error converted to named null by control"
            : "malformed JSON",
      status: response.status(),
      url: route.request().url(),
    });
    if (fault === "transport") {
      await route.abort("connectionfailed");
      return;
    }
    if (decodeControl !== undefined) {
      const fallbackBody: unknown = JSON.parse(body);
      for (const row of textRows(fallbackBody)) {
        if (fixture.replies.some((source) => source.id === row.id)) row.question_document = null;
      }
      const token = await decodeControl.register(fallbackBody);
      await route.fulfill({
        response,
        body: `${body.slice(0, -1)}!`,
        headers: {
          ...response.headers(),
          "content-type": "application/json",
          [DECODE_CONTROL_HEADER]: token,
        },
      });
      return;
    }
    await route.fulfill({
      response,
      body: `${body.slice(0, -1)}!`,
      contentType: "application/json",
    });
  };
  const handler = (route: Route): Promise<void> => {
    const task = intercept(route);
    pending.push(task);
    return task;
  };
  const stop = () =>
    releaseAll([
      async () => {
        await page.unroute(matches, handler);
      },
      async () => {
        const results = await Promise.allSettled(pending);
        const failures = results.flatMap((result) =>
          result.status === "rejected" ? [result.reason] : []
        );
        if (failures.length > 0)
          throw selectedQuestionFailures(failures, "selected-question fault handlers failed");
      },
      async () => {
        await decodeControl?.stop();
      },
    ]);
  try {
    await page.route(matches, handler);
    if (/^https?:/u.test(page.url())) await untilRoutesSeeRequests(page);
  } catch (error) {
    return releaseAfter(async () => {
      throw error;
    }, stop);
  }
  return {
    captured,
    async decodeObservation(): Promise<SelectedQuestionDecodeObservation | undefined> {
      return decodeControl === undefined ? undefined : decodeControl.observation();
    },
    stop,
  };
}

export async function installSelectedQuestionSurfaceFault(
  page: Page,
  fixture: SelectedQuestionSurface,
  fault: SelectedQuestionFault
) {
  const captured: {
    readonly url: string;
    readonly rawBody: string;
    readonly body: unknown;
    readonly status: number;
    readonly inner: readonly {
      readonly read: string;
      readonly status: number;
      readonly retryAfter: unknown;
    }[];
  }[] = [];
  const decodeControl =
    fault === "silent-decode" ? await installSelectedQuestionDecodeControl(page) : undefined;
  const matches = (url: URL) =>
    logicalReads(url).some((read) => selectedQuestionSurfaceReads(read, fixture));
  const pending: Promise<void>[] = [];
  const intercept = async (route: Route) => {
    const response = await route.fetch();
    expect(response.status(), "the fault uses the actual source's accepted outer response").toBe(
      200
    );
    const text = await response.text();
    const body: unknown = JSON.parse(text);
    const outer = new URL(route.request().url());
    const members = WRAPPED_READ.test(outer.pathname) ? record(body)?.items : undefined;
    const selected = Array.isArray(members)
      ? members
          .map(record)
          .filter(
            (member) =>
              typeof member?.read === "string" &&
              selectedQuestionSurfaceReads(new URL(member.read, outer), fixture)
          )
      : [
          {
            body,
            read: outer.href,
            status: response.status(),
            retry_after: response.headers()["retry-after"],
          },
        ];
    const scopes = selected.flatMap((member) => {
      expect(member?.status).toBe(200);
      return selectedQuestionSurfaceScopes(member?.body, fixture);
    });
    if (scopes.length === 0 && fixture.event !== undefined) {
      await route.fulfill({ response });
      return;
    }
    expect(
      scopes.length,
      "the captured response identifies this exact source and complete text"
    ).toBeGreaterThan(0);
    captured.push({
      rawBody: text,
      body: JSON.parse(text),
      inner: selected.map((member) => ({
        read: String(member?.read),
        retryAfter: member?.retry_after,
        status: Number(member?.status),
      })),
      status: response.status(),
      url: outer.href,
    });
    if (fault === "transport") {
      await route.abort("connectionfailed");
      return;
    }
    if (decodeControl !== undefined) {
      const fallbackBody: unknown = JSON.parse(text);
      const fallbackMembers = WRAPPED_READ.test(outer.pathname)
        ? record(fallbackBody)?.items
        : undefined;
      const fallbackSelected = Array.isArray(fallbackMembers)
        ? fallbackMembers
            .map(record)
            .filter(
              (member) =>
                typeof member?.read === "string" &&
                selectedQuestionSurfaceReads(new URL(member.read, outer), fixture)
            )
        : [{ body: fallbackBody }];
      for (const member of fallbackSelected) {
        for (const scope of selectedQuestionSurfaceScopes(member?.body, fixture)) {
          scope[fixture.form === "quoted-ask" ? "ask_question_document" : "question_document"] =
            null;
        }
      }
      const token = await decodeControl.register(fallbackBody);
      await route.fulfill({
        response,
        body: `${text.slice(0, -1)}!`,
        headers: {
          ...response.headers(),
          "content-type": "application/json",
          [DECODE_CONTROL_HEADER]: token,
        },
      });
      return;
    }
    await route.fulfill({
      response,
      body: `${text.slice(0, -1)}!`,
      contentType: "application/json",
    });
  };
  const handler = (route: Route): Promise<void> => {
    const task = intercept(route);
    pending.push(task);
    return task;
  };
  const stop = () =>
    releaseAll([
      async () => {
        await page.unroute(matches, handler);
      },
      async () => {
        const results = await Promise.allSettled(pending);
        const failures = results.flatMap((result) =>
          result.status === "rejected" ? [result.reason] : []
        );
        if (failures.length > 0)
          throw selectedQuestionFailures(
            failures,
            "selected-question surface fault handlers failed"
          );
      },
      async () => {
        await decodeControl?.stop();
      },
    ]);
  try {
    await page.route(matches, handler);
    if (/^https?:/u.test(page.url())) await untilRoutesSeeRequests(page);
  } catch (error) {
    return releaseAfter(async () => {
      throw error;
    }, stop);
  }
  return {
    captured,
    async decodeObservation(): Promise<SelectedQuestionDecodeObservation | undefined> {
      return decodeControl === undefined ? undefined : decodeControl.observation();
    },
    stop,
  };
}

export async function selectedQuestionErrorAlertShown(page: Page, words: string): Promise<boolean> {
  const alert = page.getByRole("alert").filter({ hasText: `Could not load the ${words}.` });
  return (
    (await settledValue(`the "Could not load the ${words}." alert`, () =>
      alert.filter({ visible: true }).count()
    )) === 1
  );
}

export async function selectedQuestionSurfaceFaultProblems(
  page: Page,
  fixture: SelectedQuestionSurface
): Promise<string[]> {
  if (fixture.form.endsWith("-parent-text")) {
    const preview = await openSelectedQuestionParentPreview(page, fixture);
    const drawn = await settledValue("the parent preview's markdown after its parent read", () =>
      preview.locator("[data-markdown-preview]").count()
    );
    return drawn === 0
      ? []
      : [
          `the parent preview drew ${drawn} markdown preview(s) where a failed parent read draws none`,
        ];
  }
  if (fixture.event !== undefined) {
    const shown = await settledValue("the activity load error", () =>
      page
        .getByText("Could not load the activity.", { exact: true })
        .filter({ visible: true })
        .count()
    );
    return shown === 1 ? [] : ["the activity load error is not shown"];
  }
  const words =
    fixture.form === "ask-body"
      ? "questions"
      : fixture.form.startsWith("message")
        ? "messages"
        : "comments";
  return (await selectedQuestionErrorAlertShown(page, words))
    ? []
    : [`the "Could not load the ${words}." alert is not shown`];
}

export async function expectSelectedQuestionSurfaceFault(
  page: Page,
  fixture: SelectedQuestionSurface
): Promise<void> {
  if (fixture.form.endsWith("-parent-text")) {
    const preview = await openSelectedQuestionParentPreview(page, fixture);
    await expect(
      preview.locator("[data-markdown-preview]"),
      "a failed parent read draws none of the parent's words"
    ).toHaveCount(0);
    return;
  }
  if (fixture.event !== undefined) {
    await expect(page.getByText("Could not load the activity.", { exact: true })).toBeVisible();
    return;
  }
  const words =
    fixture.form === "ask-body"
      ? "questions"
      : fixture.form.startsWith("message")
        ? "messages"
        : "comments";
  await expect(
    page.getByRole("alert").filter({ hasText: `Could not load the ${words}.` })
  ).toBeVisible();
}

export async function refreshSelectedQuestionSurface(
  fixture: SelectedQuestionSurface,
  process?: DispatchProcess
): Promise<void> {
  const options = process === undefined ? { login: "alice" } : { login: "alice", process };
  if (fixture.form === "ask-parent-text") {
    await editAsk(
      fixture.source.id,
      { question: "Which selection stays in this option?" },
      options
    );
  } else if (fixture.source.kind === "ask") {
    await editAsk(fixture.source.id, { question: fixture.text }, options);
  } else if (fixture.source.kind === "message") {
    await editMessage(fixture.source.id, { body: fixture.text }, options);
  } else {
    await editComment(fixture.source.id, { body: fixture.text }, options);
  }
  await patchIssue(fixture.issue, { title: `Selected question ${fixture.form}` }, options);
}
