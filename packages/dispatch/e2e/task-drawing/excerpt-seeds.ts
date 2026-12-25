import { MAX_BLOCK_ID_BYTES } from "@legion/contracts";
import {
  answerAsk,
  baseUrl,
  createArtifactAsk,
  createAsk,
  createComment,
  createIssue,
  createProject,
  createProjectDocument,
  getArtifactBlocks,
  getArtifactText,
  userHeaders,
} from "../api";
import { blockId } from "../editor";
import { sql } from "../psql";
import { sqlLiteral } from "../seed";
import { expect, type Locator } from "../test";
import { processHook } from "../witness/surfaces";
import {
  answerHeadCutFixture,
  type CalloutIndexing,
  calloutMentionFixtures,
  codeFormFixture,
  type DrawingFixture,
  formFixtures,
  itemHeadCutFixture,
  mentionInFormFixture,
  slicedFixture,
  wordsAfterFixture,
} from "./fixtures";
import { asker, PROJECT } from "./rows";
import { latestText, publishedWrite, storedVersion, WITH_TREES } from "./seed";
import { formOf } from "./surfaces";
import { COMMENT, type FormInput, formInputOf } from "./trees";

const BLOCK_EXCERPT_RUNES = 480;

export type MissCause = "gone source" | "no proven whole text" | "guard stopped" | null;

const MAX_DOCUMENT_ELEMENTS = 65_536;

function overWideTableText(form: DrawingFixture): string {
  return `${form.markdown}\n  | H |\n  | - |\n  | a | EXTRA |\n`;
}

function weighedLimitText(form: DrawingFixture): string {
  return `${form.markdown}\n${"# a\n".repeat(MAX_DOCUMENT_ELEMENTS / 4 + 1)}`;
}

function guardStoppedText(form: DrawingFixture): string {
  return `${form.markdown}\n${"a\n".repeat(70_000)}`;
}

export interface ReadNode {
  readonly kind?: string;
  readonly id?: string;
  readonly block_id?: string;
  readonly ref?: string;
  readonly document?: string;
  readonly parent?: { readonly kind?: string; readonly id?: string } | null;
}

export interface SeededExcerpt {
  readonly name: string;
  readonly source:
    | "document block"
    | "document mention"
    | "comment block"
    | "ask part"
    | "item head";
  readonly fixture: DrawingFixture;
  readonly form: FormInput;
  readonly hidden: boolean;
  readonly cause: MissCause;
  readonly clamped: boolean;
  readonly text: (text: string) => boolean;
  readonly is: (node: ReadNode) => boolean;
  readonly rows: (panel: Locator) => Locator;
  readonly clause?: string;
}

export interface ExcerptTarget {
  readonly id: string;
  readonly slug: string;
  readonly path: string;
  readonly address: string;
}

export interface CitingDocument {
  readonly id: string;
  readonly slug: string;
  readonly word: string;
  readonly excerpts: readonly (SeededExcerpt & {
    readonly blockId: string;
    readonly cut: string;
  })[];
}

function profile(stage: string, started: number, state?: string): void {
  console.log("EXCERPT_PROFILE", JSON.stringify({
    stage,
    ms: Math.round(performance.now() - started),
    ...(state === undefined ? {} : { state }),
  }));
}

async function awaitBlockIndexSettled(artifactId: string, what: string): Promise<void> {
  const started = performance.now();
  const id = sqlLiteral(artifactId);
  const queued = (table: string, kinds: string) =>
    `'${table}', exists (select 1 from ${table} where kind in (${kinds}) and id = ${id}::uuid)`;
  let seen = "no read";
  try {
    await expect
      .poll(
        async () => {
          const prior = seen;
          seen = await sql(
            `select json_build_object('version', b.version, 'store_version', b.store_version,
               'store_owed_at', b.store_owed_at,
               ${queued("refs_forms_owed", "'artifact'")},
               ${queued("refs_decisions_forms_owed", "'artifact'")},
               ${queued("refs_decisions_forms_seed_owed", "'artifact'")},
               ${queued("refs_store_forms_owed", "'artifact'")},
               ${queued("refs_result_forms_owed", "'artifact'")},
               ${queued("refs_grammar_owed", "'artifact', 'scope'")})::text
             from document_block_versions b where b.artifact_id = ${id}::uuid`
          );
          if (seen !== prior) profile(`${what} index transition`, started, seen);
          if (seen === "") return false;
          const { version, store_version, store_owed_at, ...queues } = JSON.parse(seen) as {
            version: number | null;
            store_version: number | null;
            store_owed_at: string | null;
          } & Record<string, unknown>;
          return (
            version !== null &&
            store_version === version &&
            store_owed_at === null &&
            Object.values(queues).every((held) => held === false)
          );
        },
        { timeout: 120_000 }
      )
      .toBe(true);
    profile(`${what} index settled`, started);
  } catch (error) {
    throw new Error(`${what}: the document's index did not settle; the last read was ${seen}`, {
      cause: error,
    });
  }
}

export async function expectCutsHeld(citing: CitingDocument, reader: string): Promise<void> {
  for (const excerpt of citing.excerpts) {
    const raw = await sql(
      `select to_json(excerpt)::text from document_blocks
       where artifact_id = ${sqlLiteral(citing.id)}::uuid and block_id = ${sqlLiteral(excerpt.blockId)}`
    );
    const what = `${excerpt.name}: the hooked cut stands before ${reader} reads it`;
    expect(raw, `${what}: the block's row is read`).not.toBe("");
    const stored: unknown = JSON.parse(raw);
    expect(stored, what).toBe(excerpt.cut);
    expect(stored, `${what}, holding the comment`).toContain(COMMENT);
  }
}

interface StoredCut {
  readonly name: string;
  readonly fixture: DrawingFixture;
  readonly excerpt: string;
  readonly text?: string;
  readonly gone?: boolean;
  readonly form: FormInput;
  readonly hidden: boolean;
  readonly cause: MissCause;
  readonly clause?: string;
  readonly clamped: boolean;
}

function cutAfterComment(fixture: DrawingFixture): string {
  const at = fixture.markdown.indexOf(COMMENT);
  if (at < 0) throw new Error(`${fixture.name} holds no ${COMMENT}`);
  return fixture.markdown.slice(0, at + COMMENT.length);
}

function formWith(fixture: DrawingFixture, block: boolean): FormInput {
  const form = formInputOf(fixture.tree, fixture.name, false);
  return block ? form : { ...form, block: null };
}
function cards(panel: Locator): Locator {
  return panel.locator(":scope > ul > li");
}

function rowsOf(card: Locator): Locator {
  return card.locator(":scope > ul > li");
}

async function seedTarget(name: string): Promise<ExcerptTarget> {
  const { artifact } = await createProjectDocument(PROJECT, { content: "", name });
  return {
    address: `dispatch://${PROJECT}/artifact/${artifact.slug}`,
    id: artifact.id,
    path: `/projects/${PROJECT}/documents/${artifact.slug}`,
    slug: artifact.slug,
  };
}

async function seedCitingDocument(
  word: string,
  target: ExcerptTarget,
  cuts: readonly StoredCut[]
): Promise<CitingDocument> {
  const created = performance.now();
  const paragraphs = cuts.map((_, index) => `Cut ${index + 1} of ${word} cites ${target.address}.`);
  const { artifact } = await createProjectDocument(
    PROJECT,
    { content: `${paragraphs.join("\n\n")}\n`, name: `${word}.md` },
    { process: "a" }
  );
  profile(`${word} created`, created);
  await awaitBlockIndexSettled(artifact.id, `${word}.md`);
  const hooked = performance.now();
  const excerpts: (SeededExcerpt & { readonly blockId: string; readonly cut: string })[] = [];
  for (const [index, cut] of cuts.entries()) {
    const block = await blockId(artifact.id, paragraphs[index] ?? "");
    const answer = await processHook(
      "a",
      "POST",
      `/api/v1/artifacts/${artifact.id}/_test/block-cut`,
      {
        body: {
          block_id: block,
          excerpt: cut.excerpt,
          ...(cut.text === undefined ? {} : { text: cut.text }),
          ...(cut.gone === true ? { text_gone: true } : {}),
        },
      }
    );
    expect(answer.status, `the block-cut hook: ${JSON.stringify(answer.body)}`).toBe(200);
    excerpts.push({
      blockId: block,
      cut: cut.excerpt,
      cause: cut.cause,
      clamped: cut.clamped,
      ...(cut.clause === undefined ? {} : { clause: cut.clause }),
      fixture: cut.fixture,
      form: cut.form,
      hidden: cut.hidden,
      is: (node) => node.kind === "block" && node.block_id === block,
      name: cut.name,
      rows: (panel) =>
        rowsOf(cards(panel)).filter({ has: panel.page().locator(`a[href$="#b-${block}"]`) }),
      source: "document block",
      text: (text) => text === cut.excerpt,
    });
  }
  profile(`${word} cuts installed`, hooked);
  return { excerpts, id: artifact.id, slug: artifact.slug, word };
}

async function seedHeadAsk(
  name: string,
  target: ExcerptTarget,
  fixture: DrawingFixture,
  expected: Pick<SeededExcerpt, "cause" | "clamped" | "form" | "hidden" | "text">
): Promise<SeededExcerpt & { readonly askId: string }> {
  const ask = await createArtifactAsk(target.id, { question: fixture.markdown }, asker);
  return {
    ...expected,
    askId: ask.id,
    fixture,
    is: (node) => node.kind === "ask" && node.id === ask.id,
    name,
    rows: (panel) => rowsOf(cards(panel).filter({ hasText: /(Owned|Anchored) item · / })),
    source: "item head",
  };
}

export interface ReferencedExcerpts {
  readonly target: ExcerptTarget;
  readonly citing: CitingDocument;
  readonly comment: SeededExcerpt & { readonly commentId: string };
  readonly ask: SeededExcerpt & { readonly askId: string };
  readonly askPart: SeededExcerpt & { readonly askId: string; readonly words: string };
  readonly literal: readonly {
    readonly name: string;
    readonly id: string;
    readonly version: number;
    readonly form: string;
  }[];
  readonly host: string;
}

export async function seedReferencedExcerpts(): Promise<ReferencedExcerpts> {
  const started = performance.now();
  await createProject({ key: PROJECT, name: "Drawing" });
  const target = await seedTarget("drawntarget.md");
  const [checkedHeading, uncheckedHeading, checkedQuote, uncheckedQuote] = formFixtures();
  if (
    checkedHeading === undefined ||
    uncheckedHeading === undefined ||
    checkedQuote === undefined ||
    uncheckedQuote === undefined
  ) {
    throw new Error("the corpus holds fewer than four task forms");
  }
  const onItsCut = (fixture: DrawingFixture): StoredCut => ({
    cause: null,
    clamped: false,
    excerpt: fixture.markdown,
    fixture,
    form: formWith(fixture, true),
    hidden: true,
    name: `${fixture.name}, decided on its cut`,
    text: fixture.markdown,
  });
  const overTheText = (text: string, what: string, clause: string): StoredCut => ({
    ...onItsCut(checkedHeading),
    clause,
    name: `${checkedHeading.name} cut where its heading closes the task, over ${what}, decided on its cut`,
    text,
  });
  const long = slicedFixture();
  const citing = await seedCitingDocument("drawncuts", target, [
    onItsCut(checkedHeading),
    onItsCut(uncheckedHeading),
    onItsCut(checkedQuote),
    {
      cause: null,
      clamped: false,
      excerpt: uncheckedQuote.markdown.trimEnd(),
      fixture: uncheckedQuote,
      form: formWith(uncheckedQuote, true),
      hidden: true,
      name: `${uncheckedQuote.name}, decided on its proven whole text`,
      text: uncheckedQuote.markdown,
    },
    {
      cause: null,
      clamped: true,
      excerpt: long.markdown.slice(0, BLOCK_EXCERPT_RUNES),
      fixture: long,
      form: formWith(long, true),
      hidden: true,
      name: `${long.name}'s stored head, decided on its cut`,
      text: long.markdown,
    },
    overTheText(
      overWideTableText(checkedHeading),
      "c-drawing's over-wide-table text",
      "c-drawing: the over-wide-table fixture at a known offset after its heading's line: the qualifying node is left out of the excerpt tree, the checked state and the child block stay, and the comment adds no word to what is drawn"
    ),
    overTheText(
      weighedLimitText(checkedHeading),
      "c-drawing's weighed-limit text",
      "c-drawing: the weighed-limit fixture at the matching offset: the qualifying node is left out of the excerpt tree, the checked state and the child block stay, and the comment adds no word to what is drawn"
    ),
    overTheText(
      guardStoppedText(checkedHeading),
      "c-drawing's guard-stopped text",
      "c-drawing: the guard-stopped fixture at an offset where a complete line inside the cut closes the paragraph: the on-cut way leaves the node out"
    ),
  ]);
  const commented = await createIssue({
    force: true,
    project: PROJECT,
    title: "Drawn comment excerpt",
  });
  const body = `${checkedHeading.markdown}  See ${target.address}.\n`;
  const posted = await createComment(commented.key, { body }, asker);
  const comment: SeededExcerpt & { readonly commentId: string } = {
    cause: null,
    clamped: false,
    commentId: posted.id,
    fixture: checkedHeading,
    form: formWith(checkedHeading, true),
    hidden: true,
    is: (node) =>
      node.kind === "block" && node.parent?.kind === "comment" && node.parent.id === posted.id,
    name: `${checkedHeading.name} in a comment's block, read in the body mode`,
    rows: (panel) => rowsOf(cards(panel).filter({ hasText: `Comment · ${commented.key}` })),
    source: "comment block",
    text: (text) => text === body.trimEnd(),
  };
  const code = codeFormFixture();
  const ask = await seedHeadAsk(`${code.name}, its question's head cut at the read`, target, code, {
    cause: null,
    clamped: true,
    form: formWith(code, true),
    hidden: true,
    text: (text) => text.trimEnd() === code.markdown.trimEnd(),
  });
  const askPart: SeededExcerpt & { readonly askId: string; readonly words: string } = {
    askId: ask.askId,
    cause: null,
    clamped: false,
    clause:
      "c-drawing: a block excerpt in the reference picker, here the block of an ask's part; the picker draws no item's head as a graph excerpt, and its ask row draws a search snippet (task drawing/headline)",
    fixture: code,
    form: formWith(code, true),
    hidden: true,
    is: (node) =>
      node.kind === "block" && node.parent?.kind === "ask" && node.parent.id === ask.askId,
    name: `${code.name}, the block of an ask's part`,
    rows: () => {
      throw new Error("an ask's part is listed by the picker's Blocks control alone");
    },
    source: "ask part",
    text: (text) => text.trimEnd() === code.markdown.trimEnd(),
    words: "code CHARLIE",
  };
  const literalsStarted = performance.now();
  const literal = await Promise.all(
    [
      { name: "c-drawing's over-wide-table text", text: overWideTableText(checkedHeading) },
      { name: "c-drawing's weighed-limit text", text: weighedLimitText(checkedHeading) },
    ].map(async ({ name, text }) => {
      const issue = await createIssue({ force: true, project: PROJECT, title: `Stored ${name}` });
      const answer = await processHook(
        "a",
        "POST",
        `/api/v1/artifacts/${issue.primary_artifact_id}/_test/stored-version`,
        { body: { markdown: text, task_progress: "uncounted" } }
      );
      expect(
        answer.status,
        `${name}: the stored-version hook: ${JSON.stringify(answer.body)}`
      ).toBe(200);
      const version = (answer.body as { version?: { number?: unknown } } | null)?.version?.number;
      expect(typeof version, `${name}: the stored version's number`).toBe("number");
      return {
        form: checkedHeading.markdown,
        id: issue.primary_artifact_id,
        name,
        version: Number(version),
      };
    })
  );
  profile("drawncuts literals stored", literalsStarted);
  const host = await createIssue({ force: true, project: PROJECT, title: "Picker host" });
  profile("drawncuts full fixture", started);
  return { ask, askPart, citing, comment, host: host.key, literal, target };
}

export interface KeptExcerpts {
  readonly target: ExcerptTarget;
  readonly citing: CitingDocument;
  readonly ask: SeededExcerpt & { readonly askId: string };
  readonly mention: SeededMention;
  readonly callouts: readonly CalloutMention[];
  readonly answered: { readonly id: string; readonly fixture: DrawingFixture };
  readonly host: string;
}

export type SeededMention = SeededExcerpt & { readonly heading: string };

export async function seedKeptExcerpts(): Promise<KeptExcerpts> {
  const started = performance.now();
  await createProject({ key: PROJECT, name: "Drawing" });
  const target = await seedTarget("kepttarget.md");
  const after = wordsAfterFixture();
  const [checkedHeading, uncheckedHeading, checkedQuote] = formFixtures();
  if (
    checkedHeading === undefined ||
    uncheckedHeading === undefined ||
    checkedQuote === undefined
  ) {
    throw new Error("the corpus holds fewer than three task forms");
  }
  const citing = await seedCitingDocument("keptcuts", target, [
    {
      cause: null,
      clamped: false,
      excerpt: cutAfterComment(after),
      fixture: after,
      form: formWith(after, false),
      hidden: false,
      name: `${after.name} cut right after its comment`,
      text: after.markdown,
    },
    {
      cause: "gone source",
      clamped: false,
      excerpt: uncheckedHeading.markdown.trimEnd(),
      fixture: uncheckedHeading,
      form: formWith(uncheckedHeading, true),
      gone: true,
      hidden: false,
      name: `${uncheckedHeading.name} with its source text gone`,
    },
    {
      cause: "no proven whole text",
      clamped: false,
      excerpt: checkedQuote.markdown.trimEnd(),
      fixture: checkedQuote,
      form: formWith(checkedQuote, true),
      hidden: false,
      name: `${checkedQuote.name} over a source text that does not start with it`,
    },
    {
      cause: "guard stopped",
      clamped: false,
      clause:
        "c-drawing: the guard-stopped fixture at an offset where the paragraph runs to the cut's end: the comment keeps its node, draws as at main commit f6e969538d9747d457ad3cf40e39593b7e7e07c6, and the server logs the miss with the cause that the guard stopped the whole-text parse",
      excerpt: cutAfterComment(checkedHeading),
      fixture: checkedHeading,
      form: formWith(checkedHeading, false),
      hidden: false,
      name: `${checkedHeading.name} cut right after its comment, over c-drawing's guard-stopped text`,
      text: guardStoppedText(checkedHeading),
    },
  ]);
  const head = itemHeadCutFixture();
  const ask = await seedHeadAsk(`${head.name}, its question cut at the read`, target, head, {
    cause: null,
    clamped: false,
    form: formWith(head, false),
    hidden: false,
    text: (text) => text.endsWith(COMMENT) && head.markdown.startsWith(text),
  });
  const answerFixture = answerHeadCutFixture();
  const owner = await createIssue({ force: true, project: PROJECT, title: "Answered excerpt" });
  const answered = await createAsk(owner.key, { question: answerFixture.markdown });
  await answerAsk(answered.id, {
    expected_edited_at: null,
    selected: [],
    text: answerFixture.markdown,
  });
  const calloutsStarted = performance.now();
  const [mention, ...callouts] = await Promise.all([
    seedFormMention(target),
    seedCalloutMention(target, "unindexed"),
    seedCalloutMention(target, "indexed"),
  ]);
  profile("keptcuts callouts seeded", calloutsStarted);
  const host = await createIssue({ force: true, project: PROJECT, title: "Picker host" });
  profile("keptcuts full fixture", started);
  return {
    answered: { fixture: answerFixture, id: answered.id },
    ask,
    callouts,
    citing,
    host: host.key,
    mention,
    target,
  };
}

async function seedFormMention(target: ExcerptTarget): Promise<SeededMention> {
  const fixture = mentionInFormFixture();
  expect(fixture.markdown, "the corpus file cites the target").toContain(target.address);
  const { artifact } = await createProjectDocument(PROJECT, {
    content: fixture.markdown,
    name: "keptmention.md",
  });
  const { markdown } = await getArtifactText(artifact.id);
  const headings = (await getArtifactBlocks(artifact.id)).filter(({ type }) => type === "heading");
  expect(headings.length, "the document holds one heading").toBe(1);
  const [heading] = headings;
  if (heading === undefined) throw new Error("the document holds no heading");
  const is = (node: ReadNode): boolean =>
    node.kind === "block" &&
    [node.ref, node.document].some((at) => at?.includes(`/${artifact.slug}`) === true);
  await awaitListed(target, "the block index lists the mention's edge", is);
  return {
    cause: null,
    clamped: false,
    fixture,
    form: formOf(fixture),
    heading: markdown.slice(heading.from, heading.to),
    hidden: false,
    is,
    name: `a mention in ${fixture.name}'s heading`,
    rows: (panel) =>
      rowsOf(
        cards(panel).filter({
          has: panel.page().locator(`a[href*="/documents/${artifact.slug}"]`),
        })
      ),
    source: "document block",
    text: () => true,
  };
}

export interface CalloutMention extends SeededExcerpt {
  readonly indexing: CalloutIndexing;
  readonly artifactId: string;
  readonly version: number;
  readonly calloutId: string;
  readonly cut: string;
}

async function seedCalloutMention(
  target: ExcerptTarget,
  indexing: CalloutIndexing
): Promise<CalloutMention> {
  const { stamped, live } = calloutMentionFixtures(indexing);
  expect(stamped.markdown, `${stamped.name} cites the target`).toContain(target.address);
  expect(
    stamped.occurrences.map(({ qualifies }) => qualifies),
    `${stamped.name}: the comment is alone in its task's first paragraph`
  ).toEqual([true]);
  expect(
    live.occurrences.map(({ qualifies }) => qualifies),
    `${live.name}: the comment has words after it`
  ).toEqual([false]);
  const cut = stamped.markdown.slice(0, BLOCK_EXCERPT_RUNES);
  expect(cut.endsWith(COMMENT), `${stamped.name}: the cut ends right after the comment`).toBe(true);
  expect(
    live.markdown.slice(0, BLOCK_EXCERPT_RUNES),
    `${live.name}: the text with words after the comment differs from the stamped text only past the cut`
  ).toBe(cut);
  expect(
    live.markdown.slice(BLOCK_EXCERPT_RUNES).split("\n")[0]?.trim(),
    `${live.name}: the words after the comment stand past the cut`
  ).not.toBe("");
  const saved = indexing === "unindexed" ? stamped : live;
  const [callout] = saved.tree.content ?? [];
  expect(callout?.type, `${saved.name} opens with a callout`).toBe("callout");
  const calloutId = callout?.attrs?.blockId;
  if (typeof calloutId !== "string") throw new Error(`${saved.name}'s callout carries no id`);
  expect(
    Buffer.byteLength(calloutId) > MAX_BLOCK_ID_BYTES,
    `${saved.name}: the callout's id is past a graph node's bound only where it is unindexed`
  ).toBe(indexing === "unindexed");
  const written = await publishedWrite(
    PROJECT,
    `Mention in an ${indexing} callout`,
    saved.markdown
  );
  if (!written.accepted) {
    throw new Error(`${saved.name}: the real save was refused: ${written.refusal}`);
  }
  const { artifactId, issueKey } = written;
  const version = 1;
  expect(
    (await storedVersion(artifactId, version)).markdown,
    `${saved.name}: the saved version holds the text byte for byte`
  ).toBe(saved.markdown);
  expect(
    (await latestText(artifactId)).markdown,
    `${saved.name}: the live text equals the saved version`
  ).toBe(saved.markdown);
  const is =
    indexing === "unindexed"
      ? (node: ReadNode): boolean => node.kind === "artifact" && node.id === artifactId
      : (node: ReadNode): boolean => node.kind === "block" && node.block_id === calloutId;
  const what = `the real save lists the mention in the ${indexing} callout`;
  let served: unknown = "no edge of the node";
  try {
    await awaitListed(target, what, (node, excerpt) => {
      if (!is(node)) return false;
      served = { excerpt: excerpt ?? null, node };
      return excerpt === cut;
    });
  } catch (error) {
    const seen = `${JSON.stringify(served)}, where the cut is ${JSON.stringify(cut)}`;
    throw new Error(`${what}: the read served ${seen}`, { cause: error });
  }
  return {
    artifactId,
    calloutId,
    cause: indexing === "unindexed" ? "no proven whole text" : null,
    clamped: true,
    cut,
    fixture: stamped,
    form: formWith(stamped, false),
    hidden: false,
    indexing,
    is,
    name: `a mention in an ${indexing} callout's title, cut from its saved version`,
    rows: (panel) => {
      const link = panel.page().locator(`a[href^="/issues/${issueKey}/"]`);
      return rowsOf(cards(panel).filter({ has: link }));
    },
    source: indexing === "unindexed" ? "document mention" : "document block",
    text: (text) => text === cut,
    version,
  };
}
const LISTED_WITHIN = 75_000;

async function awaitListed(
  target: ExcerptTarget,
  what: string,
  listed: (node: ReadNode, excerpt: string | undefined) => boolean
): Promise<void> {
  const headers = { ...(await userHeaders("alice")), ...WITH_TREES };
  const url = new URL(`/api/v1/references?${new URLSearchParams({ to: target.address })}`, baseUrl);
  await expect
    .poll(
      async () => {
        const body: unknown = await (await fetch(url, { headers })).json();
        const edges =
          body !== null && typeof body === "object" && "edges" in body ? body.edges : undefined;
        return (
          Array.isArray(edges) &&
          edges.some(
            (edge) =>
              edge !== null &&
              typeof edge === "object" &&
              listed(edge.node ?? {}, edge.excerpt?.text)
          )
        );
      },
      { message: what, timeout: LISTED_WITHIN }
    )
    .toBe(true);
}
