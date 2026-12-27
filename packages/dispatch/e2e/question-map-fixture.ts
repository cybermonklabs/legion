import { setTimeout as sleep } from "node:timers/promises";

import {
  createAsk,
  createComment,
  createIssue,
  createIssueArtifact,
  createMessage,
  createProject,
  getDocumentQuestions,
} from "./api";
import { expectTimeout } from "./expect-timeout";
import { expect, type Locator, type Page, type Request } from "./test";

export interface Shape {
  readonly comments: number;
  readonly candidates: number;
  readonly asks: number;
  readonly specBytes: number;
  readonly repeats: number;
  readonly timeoutMs?: number;
}

export const SHAPES: Readonly<Record<string, Shape>> = {
  ci: { asks: 4, candidates: 12, comments: 24, repeats: 2, specBytes: 4_096 },
  empty: { asks: 4, candidates: 0, comments: 24, repeats: 2, specBytes: 4_096 },
  production: {
    asks: 57,
    candidates: 152,
    comments: 463,
    repeats: 5,
    specBytes: 45_793,
    timeoutMs: 300_000,
  },
};

export const A_BLOCKS = ["q1", "q2", "q3"] as const;

/** One question-map read, sent directly or as a member of a reference-reads request. A source
 *  counts against only the document its successful answer names. Failed or refused reads,
 *  bodyless 304s and sources that name no document count against null. */
export interface MapRequest {
  readonly kind: string;
  readonly id: string;
  readonly read: string;
  readonly via: "direct" | "reference-reads";
  status: number | null;
  answered: boolean;
  document: string | null;
}

const FILLER =
  "the ledger and the mirror each keep a clock of their own, and a reader compares the two. ";

/** A spec of exactly `bytes` bytes: a heading, prose, and the question blocks `blocks`. The prose
 *  writes no `#` and no word shaped like an issue key, so the spec cites nothing. */
export function specOf(title: string, bytes: number, blocks: readonly string[]): string {
  const head = `# ${title}\n\n`;
  const tail = blocks
    .map(
      (id) =>
        `:::ask{#${id} urgency="med" multiple="false"}\nWhich way does ${id} settle?\n\n- Yes\n- No\n:::\n`
    )
    .join("\n");
  const room = bytes - head.length - tail.length - 2;
  const paragraphs: string[] = [];
  for (let size = 0, n = 1; size < room; n += 1) {
    const paragraph = `Paragraph ${n}: ${FILLER.repeat(3).trimEnd()}\n\n`;
    paragraphs.push(paragraph);
    size += paragraph.length;
  }
  const prose = paragraphs.join("").slice(0, room).trimEnd().padEnd(room, ".");
  const spec = `${head}${prose}\n\n${tail}`;
  if (Buffer.byteLength(spec) !== bytes) {
    throw new Error(`the spec is ${Buffer.byteLength(spec)} bytes, not ${bytes}`);
  }
  return spec;
}

export function commentBody(shape: Shape, index: number): string {
  const before = Math.floor((index * shape.candidates) / shape.comments);
  const through = Math.floor(((index + 1) * shape.candidates) / shape.comments);
  if (through === before) {
    return `Note ${index}: the ledger and the mirror agree on this one.`;
  }
  return before % 2 === 0
    ? `Note ${index}: see #${A_BLOCKS[(before / 2) % A_BLOCKS.length]} for the decision.`
    : `Note ${index}: the fix landed in #${6224 + before}.`;
}

/** Records reads at send time and marks them answered only after their response is decoded. */
export function recordMapRequests(page: Page): MapRequest[] {
  const sent: MapRequest[] = [];
  const byRequest = new Map<Request, { entry: MapRequest; index: number | null }[]>();
  page.on("request", (request) => {
    if (request.method() !== "GET") return;
    const url = new URL(request.url());
    const carried = url.pathname === "/api/v1/reference-reads";
    if (!carried && url.pathname !== "/api/v1/references/questions") return;
    const paths = carried ? url.searchParams.getAll("read") : [`${url.pathname}${url.search}`];
    const reads = paths.flatMap((read, index) => {
      const member = new URL(read, url);
      if (member.pathname !== "/api/v1/references/questions") return [];
      const entry: MapRequest = {
        answered: false,
        document: null,
        id: member.searchParams.get("id") ?? "",
        kind: member.searchParams.get("kind") ?? "",
        read,
        status: null,
        via: carried ? "reference-reads" : "direct",
      };
      sent.push(entry);
      return [{ entry, index: carried ? index : null }];
    });
    if (reads.length > 0) byRequest.set(request, reads);
  });
  page.on("requestfinished", async (request) => {
    const reads = byRequest.get(request);
    if (reads === undefined) return;
    const response = await request.response();
    const ok = response?.ok() === true;
    const answer: unknown = ok ? await response?.json().catch(() => undefined) : undefined;
    const items = field(answer, "items");
    for (const { entry, index } of reads) {
      if (index === null) {
        entry.status = response?.status() ?? null;
        entry.document = documentOf(entry, ok, answer);
      } else {
        const member: unknown = Array.isArray(items) ? items[index] : undefined;
        const body = field(member, "body");
        const document = field(body, "document");
        const status = field(member, "status");
        entry.status = typeof status === "number" ? status : null;
        entry.document = documentOf(
          entry,
          ok &&
            field(member, "read") === entry.read &&
            typeof status === "number" &&
            Number.isInteger(status) &&
            status >= 200 &&
            status < 300 &&
            typeof document === "string" &&
            document !== "" &&
            (entry.kind !== "artifact" || document === entry.id) &&
            Array.isArray(field(body, "questions")),
          body
        );
      }
      entry.answered = true;
    }
  });
  page.on("requestfailed", (request) => {
    for (const { entry } of byRequest.get(request) ?? []) entry.answered = true;
  });
  return sent;
}

function documentOf(
  request: Pick<MapRequest, "id" | "kind">,
  ok: boolean,
  answer: unknown
): string | null {
  if (!ok) return null;
  if (request.kind === "artifact") return request.id;
  const named = field(answer, "document");
  return typeof named === "string" && named !== "" ? named : null;
}

export function field(value: unknown, key: string): unknown {
  return typeof value === "object" && value !== null ? Reflect.get(value, key) : undefined;
}

export type SourceKind = "comment" | "ask" | "message";

function askIdOf(reference: string): string {
  return reference.slice(reference.lastIndexOf("/") + 1);
}

/** The page address of the ask a question map's `reference` names, on issue `key`. */
export function askHref(key: string, reference: string): string {
  return `/issues/${key}/asks/${askIdOf(reference)}`;
}

export function questionBlock(id: string): string {
  return `:::ask{#${id} urgency="med" multiple="false"}\nWhich way does ${id} settle?\n\n- Yes\n- No\n:::`;
}

/** Wait on the real server, not the page clock: a version can precede its settled block asks. */
export async function settledQuestions(document: string, blocks: readonly string[]) {
  const read = async () => (await getDocumentQuestions(document)).questions ?? [];
  await expect
    .poll(
      async () => {
        const questions = await read();
        return blocks.every((block) =>
          questions.some((one) => one.block_id === block && one.reference !== "")
        );
      },
      { message: `all question blocks of ${document} settle`, timeout: 60_000 }
    )
    .toBe(true);
  return Object.fromEntries((await read()).map((one) => [one.block_id, one.reference]));
}

interface ShownText {
  readonly kind: SourceKind;
  readonly id: string;
  readonly block: string;
  readonly lead: string;
  readonly reference: string;
  readonly href: string;
}

const SECOND_QUOTE = "The second document keeps its own ledger.";

/** Writes issue A and its second document, and answers the four texts the page draws with their
 *  settled ask links (`texts`). `ciShape` adds the CI shape's comments and plain asks first. */
export async function seedQuestionPage(ciShape: boolean) {
  const shape = SHAPES.ci;
  await createProject({ key: "CORE", name: "Core" });
  const spec = specOf("Issue A", shape.specBytes, A_BLOCKS);
  const a = await createIssue({ project: "CORE", spec, title: "Issue A" });
  if (ciShape) {
    for (let index = 0; index < shape.comments; index += 1) {
      await createComment(a.key, { body: commentBody(shape, index) });
    }
    for (let index = 0; index < shape.asks; index += 1) {
      await createAsk(a.key, { question: `Open question ${index}: which reader goes first?` });
    }
  }
  const { artifact: second } = await createIssueArtifact(a.key, {
    content: `# Review notes\n\n${SECOND_QUOTE}\n\n${questionBlock("n1")}\n`,
    name: "review-notes.md",
  });
  const comment = await createComment(a.key, { body: "Comment reference: see #q1." });
  const ask = await createAsk(a.key, { question: "Ask reference: what follows #q2?" });
  const message = await createMessage(a.key, { body: "Message reference: see #q3." });
  const anchored = await createComment(a.key, {
    anchor: { artifact: second.slug, quote: SECOND_QUOTE },
    body: "Second document reference: see #n1.",
  });
  expect(anchored.anchor?.artifact_id, "the issue comment is anchored to the second document").toBe(
    second.id
  );
  const links = await settledQuestions(a.primary_artifact_id, A_BLOCKS);
  const secondLinks = await settledQuestions(second.id, ["n1"]);
  const text = (kind: SourceKind, id: string, block: string, lead: string): ShownText => {
    const reference = (block === "n1" ? secondLinks : links)[block];
    return { block, href: askHref(a.key, reference), id, kind, lead, reference };
  };
  const texts = [
    text("comment", comment.id, "q1", "Comment reference:"),
    text("ask", ask.id, "q2", "Ask reference:"),
    text("message", message.id, "q3", "Message reference:"),
    text("comment", anchored.id, "n1", "Second document reference:"),
  ];
  return { a, second, texts };
}

/** The href of the one `reference` link `scope` draws, or null where the wait ends with no such
 *  link or with several, so a row can still write its evidence before it asserts. */
export async function linkHref(scope: Locator, reference: string): Promise<string | null> {
  const links = scope.locator(`a[data-dispatch-ref="${reference}"]`);
  const deadline = Date.now() + expectTimeout;
  for (;;) {
    const hrefs = await links.evaluateAll((drawn) =>
      drawn.map((link) => link.getAttribute("href"))
    );
    if (hrefs.length === 1 && hrefs[0] !== null) return hrefs[0];
    if (Date.now() >= deadline) return null;
    await sleep(100);
  }
}

export async function drawnHref(page: Page, turn: string, reference: string) {
  return linkHref(page.locator(`[data-turn="${turn}"]`), reference);
}

export async function shownTexts(page: Page, texts: readonly ShownText[]) {
  for (const text of texts) {
    await expect(page.locator(`[data-turn="${text.kind}:${text.id}"]`)).toContainText(text.lead);
  }
}
