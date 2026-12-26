/** The question-map page of one open issue: the graph its seed writes, and the helpers that read
 *  what a page sends for that graph and what it draws of it.
 *
 *  The graph is the one `packages/envoy/loadtest/testdata/map-page-seed.json` describes: issue A
 *  of project CORE with a 4,096-byte spec that holds the question blocks q1, q2 and q3, a second
 *  document `review-notes.md` that holds n1, and, in the CI shape, 24 comments that write 12 `#`
 *  candidates and four asks on no block; then four texts that each name one block: a comment
 *  (#q1), an ask (#q2), a message (#q3) and an issue comment anchored to the second document
 *  (#n1). `seedQuestionPage` writes it and answers each object it wrote by the synthetic id that
 *  file names it by, with the graph it wrote in that file's shape, so a caller can hold the
 *  graph it seeded equal to the file.
 *
 *  With no writer, each write and read goes as the default person, alice, through dev sign-in
 *  (e2e/api.ts). A run under DISPATCH_E2E_SIGNIN=oidc mounts no dev sign-in route
 *  (e2e/harness-signin.ts), so its caller names a writer: the agent bearer for every write and
 *  read, and, as the project's default assignee, the person its browser signed in as, since a
 *  project an agent creates must name one.
 */

import {
  createAsk,
  createComment,
  createIssue,
  createIssueArtifact,
  createMessage,
  createProject,
  getDocumentQuestions,
} from "./api";
import { expect, type Page, type Request } from "./test";

/** The options of one e2e/api.ts call: who it goes as, with which bearer, to which process. That
 *  module keeps the type to itself, so it is read here off a call that takes it. */
type ApiOptions = NonNullable<Parameters<typeof createProject>[1]>;

/** Who writes the graph, where it is not the default person: the options every write and every
 *  settled-question read go with, and the login the project names as its default assignee. */
interface SeedWriter {
  readonly api: ApiOptions;
  readonly defaultAssignee: string;
}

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

/** Records reads at send time and marks them answered only after their response is decoded.
 *  Carried reads are opt-in because the page-capture trace matches physical requests only. */
export function recordMapRequests(page: Page, { includeCarried = false } = {}): MapRequest[] {
  const sent: MapRequest[] = [];
  const byRequest = new Map<Request, { entry: MapRequest; index: number | null }[]>();
  page.on("request", (request) => {
    if (request.method() !== "GET") return;
    const url = new URL(request.url());
    const carried = includeCarried && url.pathname === "/api/v1/reference-reads";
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

/** The id of the ask a question map's `reference` names: its last path segment. */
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
export async function settledQuestions(
  document: string,
  blocks: readonly string[],
  options: ApiOptions = {}
) {
  const read = async () => (await getDocumentQuestions(document, options)).questions ?? [];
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

const PAGE_GRAPH_SOURCE =
  "9c298aaebc611c192b0af36ad3aacf0806eebdfa:packages/dispatch/e2e/question-map-load.e2e.ts";

/** A block of a document, which a text's `#` names. */
interface PageGraphBinding {
  readonly document: string;
  readonly block: string;
}

/** A document of the page graph, as `map-page-seed.json` holds it. */
interface PageGraphDocument {
  readonly id: string;
  readonly role: "primary_spec" | "artifact";
  readonly name?: string;
  readonly content: string;
  readonly blocks: readonly string[];
}

/** A write of the page graph, in the order the seed makes it, as `map-page-seed.json` holds it. */
interface PageGraphWrite {
  readonly id: string;
  readonly kind: SourceKind;
  readonly body?: string;
  readonly question?: string;
  readonly anchor?: { readonly document: string; readonly quote: string };
  readonly binds?: PageGraphBinding;
}

/** The page graph in `map-page-seed.json`'s shape, schema 1. */
interface PageGraph {
  readonly schema: 1;
  readonly source: string;
  readonly project: { readonly key: string; readonly name: string };
  readonly issue: { readonly id: string; readonly title: string };
  readonly documents: readonly PageGraphDocument[];
  readonly writes: readonly PageGraphWrite[];
}

const SECOND_QUOTE = "The second document keeps its own ledger.";

/** Writes the page graph and answers what it wrote: issue A and its second document, the four
 *  texts the page draws with their settled ask links (`texts`), each object's real id or key by
 *  its synthetic id (`ids`: A, A_spec, A_second, c00 to c23 and k0 to k3 in the CI shape, the four
 *  sources and the settled asks q1, q2, q3 and n1), and the graph in `map-page-seed.json`'s shape
 *  (`graph`). `writer` names who writes it, where that is not the default person. */
export async function seedQuestionPage(ciShape: boolean, writer?: SeedWriter) {
  const shape = SHAPES.ci;
  const options = writer?.api ?? {};
  const project = { key: "CORE", name: "Core" };
  await createProject(
    writer === undefined ? project : { ...project, default_assignee: writer.defaultAssignee },
    options
  );
  const spec = specOf("Issue A", shape.specBytes, A_BLOCKS);
  const a = await createIssue({ project: "CORE", spec, title: "Issue A" }, options);
  const ids: Record<string, string> = { A: a.key, A_spec: a.primary_artifact_id };
  const writes: PageGraphWrite[] = [];
  if (ciShape) {
    for (let index = 0; index < shape.comments; index += 1) {
      const body = commentBody(shape, index);
      const id = `c${String(index).padStart(2, "0")}`;
      ids[id] = (await createComment(a.key, { body }, options)).id;
      writes.push({ body, id, kind: "comment" });
    }
    for (let index = 0; index < shape.asks; index += 1) {
      const question = `Open question ${index}: which reader goes first?`;
      const id = `k${index}`;
      ids[id] = (await createAsk(a.key, { question }, options)).id;
      writes.push({ id, kind: "ask", question });
    }
  }
  const secondContent = `# Review notes\n\n${SECOND_QUOTE}\n\n${questionBlock("n1")}\n`;
  const { artifact: second } = await createIssueArtifact(
    a.key,
    { content: secondContent, name: "review-notes.md" },
    options
  );
  ids.A_second = second.id;
  const commentText = "Comment reference: see #q1.";
  const askText = "Ask reference: what follows #q2?";
  const messageText = "Message reference: see #q3.";
  const anchoredText = "Second document reference: see #n1.";
  const comment = await createComment(a.key, { body: commentText }, options);
  const ask = await createAsk(a.key, { question: askText }, options);
  const message = await createMessage(a.key, { body: messageText }, options);
  // An artifact-comment write can select a different owner. This must be an issue comment.
  const anchored = await createComment(
    a.key,
    { anchor: { artifact: second.slug, quote: SECOND_QUOTE }, body: anchoredText },
    options
  );
  expect(anchored.anchor?.artifact_id, "the issue comment is anchored to the second document").toBe(
    second.id
  );
  ids.s_comment_q1 = comment.id;
  ids.s_ask_q2 = ask.id;
  ids.s_message_q3 = message.id;
  ids.s_anchored_n1 = anchored.id;
  const links = await settledQuestions(a.primary_artifact_id, A_BLOCKS, options);
  const secondLinks = await settledQuestions(second.id, ["n1"], options);
  for (const block of A_BLOCKS) ids[block] = askIdOf(links[block]);
  ids.n1 = askIdOf(secondLinks.n1);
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
  const graph: PageGraph = {
    documents: [
      { blocks: [...A_BLOCKS], content: spec, id: "A_spec", role: "primary_spec" },
      {
        blocks: ["n1"],
        content: secondContent,
        id: "A_second",
        name: "review-notes.md",
        role: "artifact",
      },
    ],
    issue: { id: "A", title: "Issue A" },
    project,
    schema: 1,
    source: `${PAGE_GRAPH_SOURCE} seedQuestionPage(${ciShape})`,
    writes: [
      ...writes,
      {
        binds: { block: "q1", document: "A_spec" },
        body: commentText,
        id: "s_comment_q1",
        kind: "comment",
      },
      {
        binds: { block: "q2", document: "A_spec" },
        id: "s_ask_q2",
        kind: "ask",
        question: askText,
      },
      {
        binds: { block: "q3", document: "A_spec" },
        body: messageText,
        id: "s_message_q3",
        kind: "message",
      },
      {
        anchor: { document: "A_second", quote: SECOND_QUOTE },
        binds: { block: "n1", document: "A_second" },
        body: anchoredText,
        id: "s_anchored_n1",
        kind: "comment",
      },
    ],
  };
  return { a, graph, ids, second, texts };
}

export async function drawnHref(page: Page, turn: string, reference: string) {
  return page.evaluate(
    ({ turnId, ref }) => {
      const links = document.querySelectorAll(
        `[data-turn="${turnId}"] a[data-dispatch-ref="${ref}"]`
      );
      return links.length === 1 ? (links[0]?.getAttribute("href") ?? null) : null;
    },
    { ref: reference, turnId: turn }
  );
}

export async function shownTexts(page: Page, texts: readonly ShownText[]) {
  for (const text of texts) {
    await expect(page.locator(`[data-turn="${text.kind}:${text.id}"]`)).toContainText(text.lead);
  }
}
