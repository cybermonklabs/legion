import { DISPATCH_TEXT_REFERENCES, isIdPrefix } from "@legion/contracts";

import {
  answerAsk,
  baseUrl,
  createAsk,
  createComment,
  createIssueArtifact,
  dashboardOrigin,
  editComment,
  getArtifactText,
  getComment,
  listMyAnswers,
  userHeaders,
} from "./api";
import { seedDecisionBody } from "./decision-bodies";
import { connectedDot, documentEditor, openSpec } from "./editor";
import {
  ANCHOR,
  ANSWER_PREVIEW,
  ANSWER_ROW_ATTRIBUTE,
  answeredQuestionPreview,
  expectIssueReference,
  FOUND_REFERENCE,
  HOST_KEY,
  issueReferenceName,
  type NamedIssue,
  OTHER_KEY,
  openMarginThread,
  QUESTION_IDS,
  questionBlock,
  questionText,
  RENDERED_BODY,
  type ReferenceWorld,
  referenceAgent,
  type SettledQuestion,
  seedReferenceWorld,
  settledQuestions,
} from "./reference-surfaces";
import { expect, type Locator, type Page, test } from "./test";
import { asUser } from "./users";

/**
 * The browser's half of the shared text table (`@legion/contracts`'s DISPATCH_TEXT_REFERENCES,
 * which the Go reader and the dashboard's reader are both held to): every row written into a
 * real Dispatch, read on the three surfaces a person reads text on — the rendered markdown of a
 * Conversation turn, the one-line preview of an Answers row, and the live document editor —
 * each linking exactly the references its row names and nothing else, inside code included,
 * against a server that resolves them for real.
 *
 * The table is written against `https://dispatch.test` and against ids of its own; this world
 * is a real one, so each row is rewritten into it (`casesFor`): the origin becomes this run's,
 * the ask a `#id` names becomes the question block's settled ask, and each id a row writes short
 * becomes the same number of characters of the real record's id, so an eight-character prefix
 * stays an eight-character prefix.
 */

type Row = (typeof DISPATCH_TEXT_REFERENCES)[number];

/** The origin the table's dashboard addresses are written against, unless a row names its own. */
const TABLE_ORIGIN = "https://dispatch.test";

/** The one row that needs CORE-1 to name no issue, which this world's host holds: it reads with
 *  CORE-404 instead, the key the table's own rows use for an issue that does not exist. */
const NO_ISSUE_ROW = "Blocked on CORE-1, which no issue holds.";
const NO_ISSUE_KEY = "CORE-404";

/** The one row of the table whose body is a decision block. The server refuses a body that
 *  holds one (400 DECISION_BLOCK_IN_BODY, INFRA-1201), so the reply that carries this row is
 *  seeded straight into `comments` (`e2e/decision-bodies.ts`) rather than written through the
 *  API. It stays on the rendered surface, which is the only browser surface it can be read on:
 *  the preview takes rows of at most 160 characters with no line break, and this body has two. */
const DECISION_BLOCK_ROW = ":::ask{#q2}\nWhich region first?\n:::";

/** Why a row that nests blocks past the server's bound is no line of a document: the server
 *  counts quotes, lists, list items and footnote definitions toward `maxNesting` and refuses a
 *  document that opens a block past it (`nestingGuard` and `nestingRefusal`,
 *  `packages/envoy/internal/dispatch/pmdoc/nesting.go`). Such a row is about where the readers of
 *  text stop nesting, as the renderer does, not about the editor. */
const NESTED_PAST_THE_BOUND =
  "it nests blocks past the bound the server holds a document to, so the upload of every row would be refused whole";

/** Rows no document can hold as a line of its text, each with the reason. They are read on the
 *  rendered and preview surfaces like any other.
 *
 *  A row's `refs` is a property of the body string, which a comment, an ask and a message store
 *  verbatim. A document stores a tree, and the parse that makes that tree reads both spellings
 *  of an escaped `#` as a plain `#` (`pmdoc.Parse`), so the escape is gone before anything
 *  renders the document or reads it: `GET /api/v1/artifacts/{id}/text` for a document uploaded
 *  with `See &#35;q2 here.` answers `See #q2 here.`, the line the table itself reads as a
 *  citation of q2 (the row `See #q2 for the rollout.`). No writer can put the escape back,
 *  since a text `#q2` the author wrote bare, which cites q2, and one they escaped are the same
 *  characters by then. The two rows below are true of a body stored as written, untestable on a
 *  document, and proved on the rendered and preview surfaces; their exclusion is no gap in the
 *  grammar. */
const EDITOR_EXCLUDED: Readonly<Record<string, string>> = {
  "```\ndispatch://CORE-1":
    "an unclosed fence, which in a document opens a block that swallows every row written after it",
  "```a`b\ndispatch://CORE-1\n```":
    "a backtick in a fence's info string: the two readers of a reference follow CommonMark, which takes this for no fence at all, and the document editor's own parser does not - it opens a block here and swallows every row after it. So a party written on that line is delivered while a reader of the document sees code, which is the milder of the two directions and is left as it stands: aligning the readers would make them wrong against the server's renderer and every other reader of the stored text, and aligning the editor means changing vendored parsing for every document",
  ':::callout{#d1 affects="dispatch://CORE-1/spec#b-a dispatch://CORE-1/spec#b-b"}':
    "an unclosed directive, which in a document opens a block that swallows the text after it",
  [DECISION_BLOCK_ROW]:
    "written into a document it is the q2 question block's own declaration, not text in it",
  "See &#35;q2 here.":
    "a document stores no numeric character reference: the parse reads it as the text `See #q2 here.`",
  "See \\#q2 and #q3 here.":
    "a document stores no backslash escape: the parse reads it as the text `See #q2 and #q3 here.`",
  [`${"- ".repeat(51)}    dispatch://role/reviewer\n`]: NESTED_PAST_THE_BOUND,
  [`${"> ".repeat(100)}>     dispatch://role/reviewer\n`]: NESTED_PAST_THE_BOUND,
};

/** Whether `row` writes a prefix two of its own items carry: the table proves an ambiguous
 *  short id with two ids that differ past their eighth character, and ids are minted, so no
 *  world made through the API holds two that one prefix names. The ambiguous prefix is proved
 *  on its own (e2e/prefix-links.e2e.ts, which writes its twin straight into Postgres); here the
 *  row is left out, since rewriting both of its ids into this world's one item of that kind
 *  would make the prefix name exactly one. */
function writesAnAmbiguousPrefix(row: Row): boolean {
  const ids = Object.keys(row.items ?? {});
  return ids.some((id, at) =>
    ids.some((other, index) => index > at && other.slice(0, 8) === id.slice(0, 8))
  );
}

/** One table row as this world holds it. */
interface Case {
  /** The row's place in the table, which names it in a failure. */
  readonly index: number;
  readonly row: Row;
  /** The row's body, rewritten into this world. */
  readonly body: string;
  /** What a renderer links for it, in order, rewritten into this world. */
  readonly links: readonly string[];
  /** What the live editor draws a title for, in order: the links whose target this world holds
   *  and whose row writes them where the editor reads them. */
  readonly drawn: readonly string[];
}

function rowName(item: Case): string {
  return `row ${item.index} ${JSON.stringify(item.row.body)}`;
}

/** The case of the row whose body is `body`, which a check after the table's reaches for. */
function caseOf(cases: readonly Case[], body: string): Case {
  const found = cases.find((item) => item.row.body === body);
  if (found === undefined) {
    throw new Error(`setup: the table no longer holds ${JSON.stringify(body)}`);
  }
  return found;
}

/** `send` for each of `items`, ten requests at a time, each answer in its item's place: the bound
 *  the suite's bulk seeding writes in (`tenAtATime`, `e2e/scale-seed.ts`), taken over the items
 *  themselves rather than their indices. */
async function tenAtATime<Item, Answer>(
  items: readonly Item[],
  send: (item: Item) => Promise<Answer>
): Promise<Answer[]> {
  const answered: Answer[] = [];
  for (let start = 0; start < items.length; start += 10) {
    answered.push(...(await Promise.all(items.slice(start, start + 10).map((item) => send(item)))));
  }
  return answered;
}

/**
 * `text` with each id of `ids` replaced by the real record's: every prefix of the written id
 * eight characters or longer becomes that many characters of the real one, in the case it was
 * written in, so `2a7f1c90` and `2A7F1C90-1f4e` stay a prefix of the same length and shape and
 * the seven-character value the table writes to prove it is no prefix stays one.
 */
function substituteIds(text: string, ids: ReadonlyMap<string, string>): string {
  let written = text;
  for (const [table, real] of ids) {
    for (let length = table.length; length >= 8; length -= 1) {
      const short = table.slice(0, length);
      written = written.replaceAll(short, real.slice(0, length));
      written = written.replaceAll(short.toUpperCase(), real.slice(0, length).toUpperCase());
    }
  }
  return written;
}

/** The kind of record the table's `items` entry names, read from the reference it maps to. */
function itemKindOf(reference: string): "ask" | "comment" | "message" | "block" {
  if (reference.includes("#b-")) return "block";
  if (reference.includes("/ask/")) return "ask";
  if (reference.includes("/comment/")) return "comment";
  if (reference.includes("/message/")) return "message";
  throw new Error(`setup: the table names an item of no kind this world makes: ${reference}`);
}

/**
 * The table's rows in this world. `questions` is the question map the texts' own document
 * declares — the host's spec for a comment or a message of the host, the uploaded document for
 * its own text — so a `#id` reads as the ask that document's block settled into.
 */
function casesFor(
  world: ReferenceWorld,
  questions: Readonly<Record<string, SettledQuestion>>
): Case[] {
  for (const body of [NO_ISSUE_ROW, ...Object.keys(EDITOR_EXCLUDED)]) {
    if (DISPATCH_TEXT_REFERENCES.filter((row) => row.body === body).length !== 1) {
      throw new Error(`setup: the table no longer holds exactly one ${JSON.stringify(body)}`);
    }
  }

  // Every reference the live editor draws a title for: the issues this world holds, the records
  // a short id names, each question block's ask, and any document of an issue it holds - a
  // document's title is the name its own reference carries, so the editor draws one whether or
  // not that document exists, as it does for a block of one.
  const issues = [world.host.key, world.target.key, world.other.key, world.acme.key];
  const named = new Set<string>([
    ...issues.map((key) => `dispatch://${key}`),
    ...Object.values(world.items).map((item) => item.reference),
    ...QUESTION_IDS.map((id) => askReference(world, questions, id)),
  ]);
  // A spec is titled by its issue, and a document by its own name, which only a document the
  // world holds has: this world makes one, the target's `notes.md`, and any other document's
  // reference is its writer's words with no title (R8). A block's title is the block's own
  // text, so it draws only for a block this world holds.
  const document = new RegExp(
    `^dispatch://(?:(?:${issues.join("|")})/spec|${world.target.key}/artifact/notes-md(?:@v\\d+)?)$`
  );
  const made = (link: string) => named.has(link) || document.test(link);
  return DISPATCH_TEXT_REFERENCES.map((row, index) => {
    const ids = new Map(
      Object.entries(row.items ?? {}).map(([id, reference]) => [
        id,
        world.items[itemKindOf(reference)].id,
      ])
    );
    let body = substituteIds(row.body.replaceAll(row.origin ?? TABLE_ORIGIN, dashboardOrigin), ids);
    if (row.body === NO_ISSUE_ROW) {
      body = body.replace(HOST_KEY, NO_ISSUE_KEY);
    }
    const asks = new Map(
      Object.entries(row.questions ?? {}).map(([block, reference]) => [
        reference,
        askReference(world, questions, block),
      ])
    );
    const links = (row.links ?? row.refs).map((link) => asks.get(link) ?? substituteIds(link, ids));
    return { body, drawn: links.filter(made), index, links, row };
  });
}

/** The reference of the ask the question block `id` of that document settled into. */
function askReference(
  world: ReferenceWorld,
  questions: Readonly<Record<string, SettledQuestion>>,
  id: string
): string {
  const settled = questions[id];
  if (settled === undefined) {
    throw new Error(`setup: the question block ${id} never settled`);
  }
  return `dispatch://${world.host.key}/ask/${settled.id}`;
}

/** The keys a row writes where the bare-key grammar could read them: each issue-key-shaped
 *  token at the start of the text or after whitespace, `;` (a numeric reference to whitespace)
 *  or one of ( [ " ' * _ > ` ~ |, outside an address. A superset of what the grammar reads. */
function standaloneKeys(body: string): string[] {
  const keys: string[] = [];
  for (const chunk of body.split(/\s+/)) {
    if (chunk.includes("://")) {
      continue;
    }
    for (const match of chunk.matchAll(/[A-Z][A-Z0-9]*-\d+/g)) {
      const before = match.index === 0 ? "" : (chunk[match.index - 1] ?? "");
      if (before === "" || "([\"'*_>`~|;".includes(before)) {
        keys.push(match[0]);
      }
    }
  }
  return keys;
}

/** What `GET /api/v1/issues/{key}` answers alice. */
async function issueStatus(key: string): Promise<number> {
  const response = await fetch(new URL(`/api/v1/issues/${encodeURIComponent(key)}`, baseUrl), {
    headers: await userHeaders(),
  });
  return response.status;
}

/** The key of the issue `link` is the address of, as `dispatch://XCORE-1` is XCORE-1's. A key
 *  longer than a key can be names no issue, so its address is none. */
function issueKeyOf(link: string): string | undefined {
  return /^dispatch:\/\/([A-Z][A-Z0-9]{0,9}-[1-9]\d{0,8})$/.exec(link)?.[1];
}

/**
 * The world's precondition, a setup error when it fails: every key a row needs exists, every
 * other key it writes where the grammar could read it names no issue, every issue it links that
 * this world holds is one its case expects drawn, and each short id the table writes to name
 * nothing still names nothing once it has been rewritten into this world (the real ids are
 * minted, so a value the table chose to miss by one character could in principle hit).
 */
async function expectWorldHolds(world: ReferenceWorld, cases: readonly Case[]): Promise<void> {
  const statuses = new Map<string, Promise<number>>();
  const status = (key: string) => {
    let answered = statuses.get(key);
    if (answered === undefined) {
      answered = issueStatus(key);
      statuses.set(key, answered);
    }
    return answered;
  };
  // Every key the checks below ask about is asked first, ten at a time, since no read takes
  // another's answer. The checks then read each key's answer in the rows' order, as they did when
  // they asked one key at a time, so the first row that fails is still the one named.
  const asked = new Set(
    cases.flatMap((item) => [
      ...(item.row.issues ?? []),
      ...standaloneKeys(item.body),
      ...item.links
        .filter((link) => !item.drawn.includes(link))
        .flatMap((link) => issueKeyOf(link) ?? []),
    ])
  );
  await tenAtATime([...asked], status);
  const whole = new Map(
    Object.entries(world.items).map(([kind, item]) => [kind, item.id.toLowerCase()])
  );
  for (const item of cases) {
    for (const key of item.row.issues ?? []) {
      if ((await status(key)) !== 200) {
        throw new Error(`setup: ${rowName(item)} needs ${key}, which is missing`);
      }
    }
    for (const key of standaloneKeys(item.body)) {
      if (!(item.row.issues ?? []).includes(key) && (await status(key)) !== 404) {
        throw new Error(`setup: ${rowName(item)} needs ${key} to name no issue`);
      }
    }
    // The world holds issues `casesFor` does not expect drawn: ACME-1 to ACME-11 stand before
    // ACME-12 to give it its number, and they are rivals the rows of `reference-picker.e2e.ts`
    // rank ACME-12 among. The live editor draws a title for every issue that exists, so a row that
    // links one of them fails as though the editor drew too much. A key longer than a key can be
    // names no issue and is not asked about (`issueKeyOf`).
    for (const link of item.links) {
      if (item.drawn.includes(link)) {
        continue;
      }
      const key = issueKeyOf(link);
      if (key !== undefined && (await status(key)) === 200) {
        throw new Error(
          `setup: ${rowName(item)} cites ${key}, which exists in this world but is not in drawn`
        );
      }
    }
    // A row whose reference names nothing must still name nothing: its written id is no prefix
    // of the real record of that kind. Only a value the grammar resolves as a prefix can hit
    // one - `#b-a` is a block id of one character, which names nothing whatever this world
    // minted - so a shorter value is no collision, however the ids came out.
    for (const [index, link] of (item.row.links ?? item.row.refs).entries()) {
      if (item.links[index] !== link) {
        continue;
      }
      const written = /\/(ask|comment|message)\/([^/?#]+)$|#b-(.+)$/.exec(link);
      const value = written?.[2] ?? written?.[3];
      const kind = written?.[3] === undefined ? written?.[1] : "block";
      if (value === undefined || kind === undefined || !isIdPrefix(value)) {
        continue;
      }
      if (whole.get(kind)?.startsWith(value.toLowerCase()) === true) {
        throw new Error(
          `setup: ${rowName(item)} writes ${value}, which this world's ${kind} id starts with`
        );
      }
    }
  }
}

/** What each target this world made reads as, by its reference: the two kinds of target a bare
 *  key and a `#id` name. An issue is drawn as its status mark and its key, its title in its
 *  accessible name, and a question's ask as its question. */
function madeTitles(
  world: ReferenceWorld,
  questions: Readonly<Record<string, SettledQuestion>>,
  scope: string
): Map<string, string | NamedIssue> {
  return new Map<string, string | NamedIssue>([
    [`dispatch://${world.host.key}`, world.host],
    [`dispatch://${world.other.key}`, world.other],
    [`dispatch://${world.acme.key}`, world.acme],
    ...QUESTION_IDS.map(
      (id) => [askReference(world, questions, id), questionText(id, scope)] as const
    ),
  ]);
}

/**
 * What a reference that shows `shown` reads as, against its target's `title`: the title, where it
 * shows the title or the title's own opening, which a one-line preview ends with an ellipsis when
 * the title does not fit; otherwise what it shows, which is what a failure prints.
 */
function readsAs(shown: string, title: string): string {
  const opening = shown.endsWith("…") ? shown.slice(0, -1) : shown;
  return title.startsWith(opening) && (shown === title || shown.endsWith("…")) ? title : shown;
}

/**
 * Checks that every reference in scope to a target this world made reads as it: an issue as its
 * status mark and its key, named by its key, its status's words and its title
 * (`expectIssueReference`), and a question's ask as its question (`readsAs`). It lists the
 * references once, so its caller waits first until the references in scope are the row's links.
 */
async function expectMadeTitles(
  scope: Locator,
  selector: (reference: string) => string,
  titles: ReadonlyMap<string, string | NamedIssue>,
  item: Case
): Promise<void> {
  for (const link of new Set(item.links)) {
    const title = titles.get(link);
    if (title === undefined) {
      continue;
    }
    // Every caller first polls the scope's references until they are the row's links, so the
    // references this link names are all drawn when they are read here.
    for (const each of await scope.locator(selector(link)).all()) {
      if (typeof title !== "string") {
        await test.step(`${rowName(item)}: ${link} reads as its status mark and its key`, () =>
          expectIssueReference(each, title));
        continue;
      }
      // A reference is drawn before its target's title reaches it, so what it reads is polled
      // until it is the title or the title's opening.
      await expect
        .poll(async () => readsAs((await each.textContent()) ?? "", title), {
          message: `${rowName(item)}: ${link} reads as its title or the title's opening`,
        })
        .toBe(title);
    }
  }
}

/** What one element draws for its references, in the first match of a scope inside it. */
interface DrawnReferences {
  /** The element's own value of the `idAttribute` its caller names, which the caller matches the
   *  element by; null where it names none. */
  readonly id: string | null;
  /** What each reference names, in the order they are drawn: a Dispatch picture's
   *  `data-dispatch-picture`, a missing target's `data-dispatch-missing`, any other's
   *  `data-dispatch-ref`. */
  readonly links: readonly string[];
  /** What each reference that names its target by `data-dispatch-ref` shows, in the same order. */
  readonly shown: readonly { readonly ref: string; readonly text: string }[];
  /** How many references the scope draws by `data-dispatch-ref` that are no link into their
   *  target (`a[href]`). */
  readonly unlinked: number;
}

/**
 * What each element of `elements` draws for the references matching `references` in the first
 * match of `scope` inside it, as `elements.nth(i).locator(scope).first()` reads it: every element
 * read in one pass of the page, so a whole list is read at one moment for the price of one read.
 * An element with no such scope draws nothing, as a locator of a scope that is not there reads
 * nothing.
 */
function drawnReferences(
  elements: Locator,
  read: { readonly idAttribute?: string; readonly references: string; readonly scope: string }
): Promise<DrawnReferences[]> {
  return elements.evaluateAll(
    (all, { idAttribute, references, scope }) =>
      all.map((element) => {
        const root = element.querySelector(scope);
        const drawn = Array.from(root?.querySelectorAll(references) ?? []);
        return {
          id: idAttribute === undefined ? null : element.getAttribute(idAttribute),
          links: drawn.map(
            (reference) =>
              reference.getAttribute("data-dispatch-picture") ??
              reference.getAttribute("data-dispatch-missing") ??
              reference.getAttribute("data-dispatch-ref") ??
              ""
          ),
          shown: drawn.flatMap((reference) => {
            const ref = reference.getAttribute("data-dispatch-ref");
            return ref === null ? [] : [{ ref, text: reference.textContent ?? "" }];
          }),
          unlinked: root?.querySelectorAll("[data-dispatch-ref]:not(a[href])").length ?? 0,
        };
      }),
    read
  );
}

/** What each reference `shown` holds to a question this world made reads as (`readsAs`). An
 *  issue's reference draws its key and not its title, so `expectMadeTitles` reads it apart
 *  (`issueLinks`). */
function titlesShown(
  shown: DrawnReferences["shown"],
  titles: ReadonlyMap<string, string | NamedIssue>
): string[] {
  return shown.flatMap(({ ref, text }) => {
    const title = titles.get(ref);
    return typeof title === "string" ? [readsAs(text, title)] : [];
  });
}

/** The questions `item`'s links to a question this world made read as, in the row's order. */
function titlesOf(item: Case, titles: ReadonlyMap<string, string | NamedIssue>): string[] {
  return item.links.flatMap((link) => {
    const title = titles.get(link);
    return typeof title === "string" ? [title] : [];
  });
}

/** `item` with only its links to an issue this world made, which `expectMadeTitles` reads one
 *  reference at a time, down to its status mark and its name (`expectIssueReference`). */
function issueLinks(item: Case, titles: ReadonlyMap<string, string | NamedIssue>): Case {
  return { ...item, links: item.links.filter((link) => typeof titles.get(link) === "object") };
}

// SLOW(>=2s): the reference world, one reply per row of the shared table, and every reply read
// in the margin, each issue reference down to its status mark and its name.
test("a margin thread's replies link each reference the shared table links and nothing else, and a link opens its target", async ({
  browser,
}, testInfo) => {
  test.setTimeout(60_000 + DISPATCH_TEXT_REFERENCES.length * 1_500);
  const world = await seedReferenceWorld();
  const cases = casesFor(world, world.questions).filter(
    (item) => !writesAnAmbiguousPrefix(item.row)
  );
  await expectWorldHolds(world, cases);
  const titles = madeTitles(world, world.questions, "spec");
  // One thread on the host's spec, one reply per row: every row is drawn at once, each read
  // against the host's own questions (`source`, the margin's owner). No reply reads another's
  // answer, so they are written ten at a time, and each is known by its id rather than by the
  // place its row has in the table.
  const root = await createComment(
    world.host.key,
    { anchor: { artifact: "spec", quote: ANCHOR }, body: "Where does each row stand?" },
    referenceAgent
  );
  expect(root.anchor?.quote).toBe(ANCHOR);
  const rowOfReply = new Map(
    await tenAtATime(cases, async (item): Promise<readonly [string, Case]> => {
      if (item.row.body === DECISION_BLOCK_ROW) {
        const id = await seedDecisionBody({
          author: referenceAgent.actor,
          body: item.body,
          issueKey: world.host.key,
          replyTo: root.id,
        });
        return [id, item];
      }
      if (item.row.refs.includes("dispatch://agent/a(b)c")) {
        // The balanced-parentheses row is a readable session reference but not a delivery
        // target. An edit stores text without delivering it, so this row can still exercise the
        // renderer.
        const reply = await createComment(
          world.host.key,
          { body: "Text before the edit.", reply_to: root.id },
          referenceAgent
        );
        await editComment(reply.id, { body: item.body }, referenceAgent);
        return [reply.id, item];
      }
      const reply = await createComment(
        world.host.key,
        { body: item.body, reply_to: root.id },
        referenceAgent
      );
      return [reply.id, item];
    })
  );
  // The margin draws a thread's replies oldest first, by `created_at` and then id
  // (`web/src/features/margin/useMarginItems.ts`), the order the server answers a thread's replies
  // in (`replyChainQuery`, `packages/envoy/internal/dispatch/api/comment_queries.go`), and a drawn
  // reply's `li[data-reply]` holds no id. So the replies are read back from the server: the n-th
  // reply drawn is the n-th it answers, and that reply's id names its row.
  const drawnOrder = ((await getComment(root.id)).replies ?? []).map((reply) => {
    const item = rowOfReply.get(reply.id);
    if (item === undefined) {
      throw new Error(`setup: the thread holds ${reply.id}, a reply no row wrote`);
    }
    return item;
  });
  if (drawnOrder.length !== cases.length) {
    throw new Error(
      `setup: the thread holds ${drawnOrder.length} replies, not one for each of ${cases.length} rows`
    );
  }

  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    await openSpec(page, world.host.key, ANCHOR);
    const card = await openMarginThread(page, testInfo.project.name, root.id);
    const replies = card.locator("li[data-reply]");
    await expect(replies).toHaveCount(cases.length);
    const body = (item: Case) =>
      replies.nth(drawnOrder.indexOf(item)).locator(RENDERED_BODY).first();
    // Every reply read in one pass and compared at once: a reply that finds other references
    // than its row's, draws one as no link, or whose link to a question this world made does not
    // read as that question, is named in the comparison beside every reply that holds. The
    // reader finds exactly the row's references; each whose target this world holds is a link,
    // and each it does not hold is its writer's words (R8), which `reference-naming.e2e.ts` holds
    // on its own rows. It is polled, since a reference is drawn before its target's title
    // reaches it.
    const expected = drawnOrder.map((item) => ({
      links: [...item.links],
      row: rowName(item),
      titles: titlesOf(item, titles),
      unlinked: 0,
    }));
    await expect
      .poll(
        async () =>
          (
            await drawnReferences(replies, { references: FOUND_REFERENCE, scope: RENDERED_BODY })
          ).map((reply, at) => {
            const item = drawnOrder[at];
            return {
              links: reply.links,
              row: item === undefined ? `reply ${at}, which no row wrote` : rowName(item),
              titles: titlesShown(reply.shown, titles),
              unlinked: reply.unlinked,
            };
          }),
        {
          message:
            "each reply links its row's references, and each made question's as its question",
        }
      )
      .toEqual(expected);
    // Each reference to an issue this world made, once the poll above found every reply's links,
    // down to its status mark and its name.
    for (const item of cases) {
      await expectMadeTitles(
        body(item),
        (link) => `a[data-dispatch-ref="${link}"]`,
        titles,
        issueLinks(item, titles)
      );
    }

    // A bare key opens its issue.
    await body(caseOf(cases, "See XCORE-1 here."))
      .getByRole("link", { exact: true, name: issueReferenceName(world.other) })
      .click();
    await expect(page).toHaveURL(new RegExp(`/issues/${OTHER_KEY}$`));
    await expect(page.getByRole("heading", { name: world.other.title }).first()).toBeVisible();

    // A `#id` opens the document at that question, which starts below the fold. It is followed
    // from the thread opened again on a new load, not first from the thread already open: the
    // jump within the document folds that thread, so the bare key above could not be followed
    // from it afterwards.
    await openSpec(page, world.host.key, ANCHOR);
    const reopened = await openMarginThread(page, testInfo.project.name, root.id);
    await reopened
      .locator("li[data-reply]")
      .nth(drawnOrder.indexOf(caseOf(cases, "See #q2 for the rollout.")))
      .getByRole("link", { exact: true, name: questionText("q2", "spec") })
      .click();
    await expect(page).toHaveURL(new RegExp(`/issues/${HOST_KEY}/spec#b-q2$`));
    const block = documentEditor(page).locator('[data-dispatch-ask-block="q2"]');
    await expect(block).toBeInViewport();
  } finally {
    await context.close();
  }
});

// SLOW(>=2s): the reference world, one answered ask per row of the shared table, and every row's
// preview read on the Answers page.
test("the one-line preview shows each reference the shared table links as its target's name, an issue as its status mark and its key", async ({
  browser,
}) => {
  test.setTimeout(60_000 + DISPATCH_TEXT_REFERENCES.length * 1_500);
  const world = await seedReferenceWorld();
  // The Replies page carried this one-line preview until INFRA-450 deleted that page, and the
  // Inbox that took its rows draws a thread whole with live links rather than a preview of it.
  // The one-line preview a reader still meets is an answered ask's question on the
  // Answers page, so each row of the table is written as one question there. A preview is one
  // line of a list, so the table's longer and multi-line bodies are read on the rendered and
  // editor surfaces alone.
  const cases = casesFor(world, world.questions).filter(
    (item) =>
      !writesAnAmbiguousPrefix(item.row) &&
      item.row.body.length <= 160 &&
      !item.row.body.includes("\n")
  );
  await expectWorldHolds(world, cases);
  const titles = madeTitles(world, world.questions, "spec");
  // One ask per row, asked by the agent session and answered by alice: that is what puts a row
  // on her Answers page, and the row's preview is the question the session wrote. Each ask is
  // answered once it is asked, and no row's pair reads another's answer, so the rows go ten at a
  // time; every preview below is found by its ask's id.
  const asks = new Map<Case, string>(
    await tenAtATime(cases, async (item): Promise<readonly [Case, string]> => {
      const ask = await createAsk(
        world.host.key,
        { options: [{ label: "Yes" }, { label: "No" }], question: item.body },
        referenceAgent
      );
      await answerAsk(ask.id, { expected_edited_at: null, selected: ["Yes"] });
      return [item, ask.id];
    })
  );
  // The first page of alice's answers says how many the list holds, so the offset of every page
  // after it is known before any of them answers, and they are read together.
  const limit = 50;
  const first = await listMyAnswers({ limit, offset: 0 });
  const offsets = Array.from(
    { length: Math.max(0, Math.ceil(first.total / limit) - 1) },
    (_, page) => (page + 1) * limit
  );
  const questions = new Map<string, string>();
  for (const listed of [
    first,
    ...(await tenAtATime(offsets, (offset) => listMyAnswers({ limit, offset }))),
  ]) {
    for (const row of listed.rows ?? []) {
      questions.set(row.ask_id, row.question);
    }
  }
  expect(questions.size).toBe(asks.size);
  for (const [item, ask] of asks) {
    expect(questions.get(ask), rowName(item)).toBe(item.body);
  }

  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    await page.goto("/answers");
    const rows = page.locator("[data-answer-row]");
    const more = page.getByRole("button", { name: "Show more" });
    // The list draws a page at a time, with Show more under it while more are left; a press
    // reads "Loading…" on a disabled button until the next page is drawn. So each press waits
    // for the rows of the page it asked for, rather than retrying the whole step on a backoff,
    // and the claim is the count once no Show more is left.
    await expect(rows.first()).toBeVisible();
    // One instant's answer is safe: `AnswersPage.tsx` draws the rows and Show more in one render.
    while (await more.isVisible()) {
      const drawn = await rows.count();
      await more.click();
      await expect(rows).not.toHaveCount(drawn);
    }
    await expect(rows).toHaveCount(asks.size);
    // Every preview read in one pass and compared at once, so a row that differs is named in the
    // comparison beside every row that holds. An ask's preview is the first one in its row, as
    // `answeredQuestionPreview` reads it, and an ask with no row draws nothing. The Answers row is
    // a record a reader reads (`DISPATCH_READING_SURFACES`'s `answers-subject`), so each
    // reference it draws is a link into its target, in the same reading that shows its
    // references; a preview inside a control draws the same text with no link in it.
    const expected = [...asks.keys()].map((item) => ({
      links: [...item.links],
      row: rowName(item),
      titles: titlesOf(item, titles),
      unlinked: 0,
    }));
    await expect
      .poll(
        async () => {
          const previews = new Map<string, DrawnReferences>();
          for (const preview of await drawnReferences(rows, {
            idAttribute: ANSWER_ROW_ATTRIBUTE,
            references: FOUND_REFERENCE,
            scope: ANSWER_PREVIEW,
          })) {
            if (preview.id !== null && !previews.has(preview.id)) previews.set(preview.id, preview);
          }
          return [...asks].map(([item, ask]) => {
            const preview = previews.get(ask);
            return {
              links: preview?.links ?? [],
              row: rowName(item),
              titles: titlesShown(preview?.shown ?? [], titles),
              unlinked: preview?.unlinked ?? 0,
            };
          });
        },
        {
          message:
            "each preview shows its row's references, each made question's as its question, each as a link",
        }
      )
      .toEqual(expected);
    // Each reference to an issue this world made, once the poll above found every preview's
    // links, down to its status mark and its name.
    for (const [item, ask] of asks) {
      await expectMadeTitles(
        answeredQuestionPreview(page, ask),
        (link) => `[data-dispatch-ref="${link}"]`,
        titles,
        issueLinks(item, titles)
      );
    }
  } finally {
    await context.close();
  }
});

/** The document the editor rows are written in, which declares question blocks of its own: a
 *  `#id` written in it names this document's question, not the spec's. */
const DOCUMENT = { name: "table-rows.md", slug: "table-rows-md" } as const;

/** Where each row's blocks start in that document: a line of its own, which names no reference
 *  and holds no candidate. */
function marker(index: number): string {
  return `Row ${index}.`;
}

/** The titles the editor draws for each row of the document, by the row's index: the blocks are
 *  walked in order and each marker line opens the row it names. */
function drawnTitlesByRow(page: Page): Promise<Record<string, string[]>> {
  return documentEditor(page).evaluate((root) => {
    const drawn: Record<string, string[]> = {};
    let current: string[] | undefined;
    for (const block of Array.from(root.children)) {
      const found = /^Row (\d+)\.$/.exec(block.textContent?.trim() ?? "");
      if (found !== null && found[1] !== undefined) {
        current = [];
        drawn[found[1]] = current;
        continue;
      }
      if (current === undefined) {
        continue;
      }
      for (const title of Array.from(block.querySelectorAll("a.dispatch-reference"))) {
        current.push(title.getAttribute("data-dispatch-href") ?? "");
      }
    }
    return drawn;
  });
}

// SLOW(>=2s): the reference world, a document of every row of the shared table, and every
// reference the editor draws read, then followed twice.
// @pr: The live document: every reference of the shared table drawn in the editor, followed, and the stored text left as written.
test("the live editor draws each reference the shared table links whose target exists, follows it, and leaves the stored text as written @pr", async ({
  browser,
}) => {
  test.setTimeout(60_000 + DISPATCH_TEXT_REFERENCES.length * 1_500);
  const world = await seedReferenceWorld();
  // The questions first, so each marker line opens exactly its row's blocks, then one marker and
  // one row each.
  const written = casesFor(world, world.questions).filter(
    (item) => EDITOR_EXCLUDED[item.row.body] === undefined && !writesAnAmbiguousPrefix(item.row)
  );
  const content = [
    ...QUESTION_IDS.map((id) => questionBlock(id, DOCUMENT.slug)),
    ...written.flatMap((item) => [marker(item.index), item.body]),
    "",
  ].join("\n\n");
  const uploaded = await createIssueArtifact(
    world.host.key,
    { content, name: DOCUMENT.name },
    referenceAgent
  );
  expect(uploaded.artifact.slug).toBe(DOCUMENT.slug);
  const questions = await settledQuestions(world.host.key, DOCUMENT.slug, QUESTION_IDS);
  const cases = casesFor(world, questions).filter(
    (item) => EDITOR_EXCLUDED[item.row.body] === undefined && !writesAnAmbiguousPrefix(item.row)
  );
  const titles = madeTitles(world, questions, DOCUMENT.slug);
  // The world's precondition and the document's stored text share no input, so the two reads go
  // out together, once the document's questions have settled.
  const [, text] = await Promise.all([
    expectWorldHolds(world, cases),
    getArtifactText(uploaded.artifact.id),
  ]);
  const stored = text.markdown;

  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    const open = async () => {
      await page.goto(`/issues/${world.host.key}/artifacts/${DOCUMENT.slug}`);
      await expect(documentEditor(page)).toContainText(questionText("q2", DOCUMENT.slug));
      await expect(connectedDot(page)).toHaveText("connected");
    };
    await open();
    const expected = Object.fromEntries(cases.map((item) => [String(item.index), [...item.drawn]]));
    await expect.poll(() => drawnTitlesByRow(page), { timeout: 60_000 }).toEqual(expected);
    // The editor is the one scope of every row, so the titles a link draws are the same elements
    // for each row that writes it: each link's titles are read once, under the first row that
    // links it, rather than again for every row after it.
    const read = new Set<string>();
    for (const item of cases) {
      const links = item.links.filter((link) => !read.has(link));
      for (const link of links) read.add(link);
      await expectMadeTitles(
        documentEditor(page),
        (link) => `a.dispatch-reference[data-dispatch-href="${link}"]`,
        titles,
        { ...item, links }
      );
    }
    // The poll of every row's drawn references above waited for each of these, so none is still
    // to come, and one count of those that are not visible reads them all.
    await expect(
      documentEditor(page).locator("a.dispatch-reference").filter({ visible: false })
    ).toHaveCount(0);

    // A bare key opens its issue, and the document's stored text is what was written.
    await documentEditor(page)
      .locator(`a.dispatch-reference[data-dispatch-href="dispatch://${world.other.key}"]`)
      .first()
      .click();
    await expect(page).toHaveURL(new RegExp(`/issues/${OTHER_KEY}$`));
    await expect(page.getByRole("heading", { name: world.other.title }).first()).toBeVisible();
    expect((await getArtifactText(uploaded.artifact.id)).markdown).toBe(stored);

    // A `#id` opens this document at its own question, which stands above the fold it is
    // followed from. The bare key left the page on the other issue, so the page loads the
    // document again first, with the two checks of the first load.
    await open();
    // The line the `#id` row was written as. The editor draws a resolved reference's title in
    // front of the reference's own text, which it keeps and hides, so the line reads
    // `See <the question>#q2 for the rollout.`: the words around the reference name the line.
    const question = documentEditor(page)
      .locator("p")
      .filter({ hasText: /^See .*#q2 for the rollout\.$/ })
      .locator("a.dispatch-reference");
    await expect(question).toHaveAttribute(
      "data-dispatch-href",
      askReference(world, questions, "q2")
    );
    const block = documentEditor(page).locator('[data-dispatch-ask-block="q2"]');
    await expect(question).toBeVisible();
    await expect(block).not.toBeInViewport();
    await question.click();
    await expect(page).toHaveURL(
      new RegExp(`/issues/${HOST_KEY}/artifacts/${DOCUMENT.slug}#b-q2$`)
    );
    await expect(block).toBeInViewport();
    expect((await getArtifactText(uploaded.artifact.id)).markdown).toBe(stored);
  } finally {
    await context.close();
  }
});
