import { DISPATCH_TEXT_REFERENCES } from "@legion/contracts";
import { expect, type Locator, type Page } from "@playwright/test";

import type { Issue } from "../web/src/api/types";
import { statusGlyph } from "../web/src/components/status-glyph";
import { statusText } from "../web/src/features/project/board-model";
import { type FakeSession, openAgents, setLiveSessions } from "./agents";
import {
  createAsk,
  createComment,
  createIssue,
  createIssueArtifact,
  createMessage,
  createProject,
  listIssueAsks,
  putArchitectureSource,
  syncArchitectureSource,
} from "./api";
import { blockId, openedThreadCard, setSheet } from "./editor";
import { seedFakeGithub } from "./fake-github-helpers";
import { replyRowId } from "./inbox-threads";
import { searchable } from "./search";
import { sessionIds } from "./session-ids";
import { clickWithRendererDiagnosis } from "./settled";

/**
 * The one world every reference spec is walked across, and the surfaces it is read on.
 *
 * One fixture rather than four: the forms a reference is written in (a `dispatch://` reference, a
 * dashboard address, an issue key on its own, a `#` and a question block's id, and any of their
 * ids written short) all resolve against the same records, so the margin, the Conversation, the
 * Inbox's thread rows, the Answers page, the live editor and a past version are read against
 * one seeding.
 * `seedReferenceWorld` makes it; the helpers below are how each surface is reached.
 */

/** The agent session these specs write as, so a write is never the reader's own. Its write
 *  carries its title, which names it wherever a post it wrote is cited, on every surface alike. */
export const REFERENCE_AGENT_TITLE = "Reference agent";
export const referenceAgent = {
  actor: {
    id: "e2e-references-agent",
    kind: "session" as const,
    origin: { session_title: REFERENCE_AGENT_TITLE },
  },
  as: "agent" as const,
};

/** The paragraph of the host's spec every margin thread here is anchored to. It is also the
 *  spec block whose id a short block reference names. */
export const ANCHOR = "The margin anchor sits here.";

/** The keys the world's projects and issues take. This repository is public, so the fixture
 *  names no real project. */
export const HOST_KEY = "CORE-1";
export const TARGET_KEY = "CORE-2";
export const OTHER_KEY = "XCORE-1";
export const ACME_KEY = "ACME-12";

/** The question block ids the host's spec declares: every id the shared text table's `#id` rows
 *  name, so the one world answers every row of it (`@legion/contracts`'s
 *  DISPATCH_TEXT_REFERENCES, the table the Go reader and the dashboard's reader share). */
export const QUESTION_IDS: readonly string[] = [
  ...new Set(DISPATCH_TEXT_REFERENCES.flatMap((row) => Object.keys(row.questions ?? {}))),
];

/** What a question block of `scope`'s document asks. Each document asks its own words, so a
 *  block another document declares under the same id is that document's question and not this
 *  one's. */
export function questionText(id: string, scope: string): string {
  return `Which way does question ${id} of ${scope} go?`;
}

/** The `:::ask` block that declares question `id` of `scope`'s document. */
export function questionBlock(id: string, scope: string): string {
  return `:::ask{#${id} urgency="med" multiple="false"}\n${questionText(id, scope)}\n\n- Yes\n- No\n:::`;
}

/** A question block's ask once the server has settled it. */
export interface SettledQuestion {
  readonly id: string;
  readonly question: string;
}

/**
 * The asks the question blocks of the document `slug` names under `issueKey` have settled into,
 * by block id, once every id of `ids` has one: the server indexes a block into its ask row after
 * the version holding it is written, one block at a time.
 */
export async function settledQuestions(
  issueKey: string,
  slug: string,
  ids: readonly string[]
): Promise<Record<string, SettledQuestion>> {
  const read = async () => {
    const settled: Record<string, SettledQuestion> = {};
    for (const ask of await listIssueAsks(issueKey)) {
      if (ask.block_id && ask.block_artifact?.slug === slug) {
        settled[ask.block_id] = { id: ask.id, question: ask.question };
      }
    }
    return settled;
  };
  await expect
    .poll(async () => Object.keys(await read()).sort(), { timeout: 60_000 })
    .toEqual([...ids].sort());
  return read();
}

/** One reference: its title, which its card and its peek head it with, and the name a bare
 *  address of it reads as on every surface. An issue reads as its status mark and its key, so
 *  its name is its key; its title is in the reference's accessible name (`issueReferenceName`).
 *  A document reads as its title, and a post as its citation: its issue's key, its kind and its
 *  author. */
export interface Target {
  readonly address: string;
  readonly name: string;
  readonly title: string;
}

/** The kinds of target a reference names in these specs. */
export const TARGET_KINDS = ["Issue", "Document", "Question", "Comment", "Message"] as const;
export type TargetKind = (typeof TARGET_KINDS)[number];

/** An item of the host a reference may write with a short id, and the reference that names it
 *  whole. */
export interface ShortenableItem {
  readonly id: string;
  readonly reference: string;
}

/** The architecture CORE imports: one component, which is the only way a component exists -
 *  the fake GitHub serves the model and the source sync reads it in (`e2e/architecture.e2e.ts`). */
export const COMPONENT_REPO = "legion/reference-arch";
export const COMPONENT_ID = "web";
export const COMPONENT_TITLE = "Web";
export const COMPONENT_REFERENCE = `dispatch://CORE/component/${COMPONENT_ID}`;
export const COMPONENT_MODEL = { "web.md": `---\ntitle: ${COMPONENT_TITLE}\n---\nThe **SPA**.\n` };

/** The live session a reference names and the role it holds. The id is a UUID because the
 *  agent routes take no other (`agentStreamSessionID`), so a session named anything else would
 *  list on the Agents page with no live view to open. */
export const SESSION_ID = sessionIds.tester;
export const SESSION_TITLE = "Reference tester";
export const SESSION_REFERENCE = `dispatch://agent/${SESSION_ID}`;
export const ROLE_TOKEN = "reference-reviewer";
export const ROLE_REFERENCE = `dispatch://role/${ROLE_TOKEN}`;

/** The session the world's live list holds, which a row that sets the list again keeps in it. */
export const referenceSession: FakeSession = {
  capabilities: ["aside", "btw", "steer"],
  dir: "/srv/reference",
  machine_id: "box-reference",
  roles: [ROLE_TOKEN],
  session_id: SESSION_ID,
  title: SESSION_TITLE,
};

/** The person a reference names. A stored login is an email (`model.CanonicalLogin`, and
 *  `text/refs.go`'s `personLoginPattern`), and the two logins the reset re-creates - `alice`
 *  and `bob` - are not, so a reference naming one of them names nobody Dispatch holds. This
 *  person posts on the host, which is what puts them among its people and so among the
 *  picker's rows. */
export const PERSON_LOGIN = "dana@example.test";
export const PERSON_REFERENCE = `dispatch://person/${PERSON_LOGIN}`;

/** A person reference the world answers for nobody: a login nobody has signed in as, which
 *  every surface reads as the words it is written with, with no link (R8). */
export const UNKNOWN_PERSON_LOGIN = "nobody@example.test";
export const UNKNOWN_PERSON_REFERENCE = `dispatch://person/${UNKNOWN_PERSON_LOGIN}`;

export interface ReferenceWorld {
  /** CORE-1, the host: its spec holds the anchor, filler that puts the questions below the
   *  fold, and one question block per `QUESTION_IDS`. The texts these specs write live on it. */
  readonly host: Issue;
  /** CORE-2, the issue references name, which owns the document, question, comment and message
   *  of `targets`. */
  readonly target: Issue;
  /** XCORE-1 and ACME-12, the two other keys a text writes bare. */
  readonly other: Issue;
  readonly acme: Issue;
  /** The host's spec's questions, by block id. */
  readonly questions: Readonly<Record<string, SettledQuestion>>;
  /** The host's own ask, comment, message and spec block, the four records whose ids a text may
   *  write short (`dispatch://CORE-1/ask/2a7f1c90`). */
  readonly items: Readonly<Record<"ask" | "comment" | "message" | "block", ShortenableItem>>;
  /** What each kind of target reads as, by its reference. */
  readonly targets: Readonly<Record<TargetKind, Target>>;
}

/** How many filler paragraphs stand between the anchor and the first question block, so a link
 *  to a question opens a document whose question starts below the fold. */
const FILLER_PARAGRAPHS = 40;

/**
 * Seeds the world: the three projects, the host whose spec declares every question block, the
 * target with a document, an ask, a comment and a message, the cross-project issue, and the
 * host's own ask, comment, message and spec block whose ids a short reference names.
 *
 * Beside the records it seeds the parties a reference names: CORE's one architecture component,
 * the live session and the role it holds, and the person whose login is a stored login's own
 * shape, each of them a kind the picker offers and a page a reference opens.
 *
 * The keys are deterministic — an issue's key is its project's next number — and the seeding
 * refuses any other, so a change in how keys are minted fails here rather than inside a row.
 */
export async function seedReferenceWorld(): Promise<ReferenceWorld> {
  await createProject({ key: "CORE", name: "Core" });
  await createProject({ key: "XCORE", name: "Cross core" });
  await createProject({ key: "ACME", name: "Acme" });
  // CORE's architecture, the one component a reference names: the fake GitHub serves the model
  // and the source sync reads it in, which is how every component of a project is made.
  await seedFakeGithub({
    [COMPONENT_REPO]: { contents: "read", files: COMPONENT_MODEL, installation_id: 101 },
  });
  await putArchitectureSource("CORE", { branch: "main", repo: COMPONENT_REPO });
  const source = await syncArchitectureSource("CORE", COMPONENT_REPO);
  expect(source.last_error).toBeNull();
  // The live session and the role it holds: a row of the picker, and a page a reference opens.
  await setLiveSessions([referenceSession]);
  const filler = Array.from(
    { length: FILLER_PARAGRAPHS },
    (_, index) => `Filler paragraph ${index + 1} keeps the questions below the fold.`
  );
  const spec = [ANCHOR, ...filler, ...QUESTION_IDS.map((id) => questionBlock(id, "spec")), ""].join(
    "\n\n"
  );
  const host = await createIssue({ project: "CORE", spec, title: "Reference host" });
  const target = await createIssue({ project: "CORE", title: "Warm the cache" });
  const other = await createIssue({ project: "XCORE", title: "Cross-project target" });
  // ACME-12 is the twelfth issue of ACME, so eleven stand before it.
  let acme = await createIssue({ project: "ACME", title: "Acme first" });
  for (let made = 2; made <= 12; made += 1) {
    acme = await createIssue({ project: "ACME", title: `Acme number ${made}` });
  }
  const made = { acme: acme.key, host: host.key, other: other.key, target: target.key };
  const want = { acme: ACME_KEY, host: HOST_KEY, other: OTHER_KEY, target: TARGET_KEY };
  for (const [name, key] of Object.entries(want)) {
    if (made[name as keyof typeof made] !== key) {
      throw new Error(`setup: the world made ${JSON.stringify(made)}, not ${JSON.stringify(want)}`);
    }
  }

  const document = await createIssueArtifact(
    target.key,
    { content: "# Notes\n\nThe cache notes.\n", name: "notes.md" },
    referenceAgent
  );
  expect(document.artifact.slug).toBe("notes-md");
  const targetAsk = await createAsk(
    target.key,
    { question: "Should the cache be warmed first?" },
    referenceAgent
  );
  const targetComment = await createComment(
    target.key,
    { body: "The warm cache halves start-up time." },
    referenceAgent
  );
  const targetMessage = await createMessage(
    target.key,
    { body: "The rollout finished at noon." },
    referenceAgent
  );

  // The host's own four, which a text writes short: an ask, a comment, a message and the spec
  // block the anchor is.
  const hostAsk = await createAsk(
    host.key,
    { question: "Which cache backs the rollout?" },
    referenceAgent
  );
  const hostComment = await createComment(
    host.key,
    { body: "The rollout waits on the cache." },
    referenceAgent
  );
  const hostMessage = await createMessage(
    host.key,
    { body: "The cache is warm now." },
    referenceAgent
  );
  const hostBlock = await blockId(host.primary_artifact_id, ANCHOR);
  // The person: their own post on the host, which is what puts them among its people. Writing
  // it signs them in, which is the only way Dispatch holds a person at all. Nothing reads the
  // comment itself; writing it is the whole point.
  await createComment(host.key, { body: "The cache is the slow part." }, { login: PERSON_LOGIN });

  const questions = await settledQuestions(host.key, "spec", QUESTION_IDS);
  for (const id of ["q2", "q3"]) {
    if (questions[id] === undefined) {
      throw new Error(`setup: the shared text table no longer declares the question ${id}`);
    }
  }

  // The records the specs find by their words through the picker's search, each searchable
  // before a spec types its words: search reads the search items, which the server fills from
  // these writes a tick later. A key or a number is answered from the issues themselves.
  await searchable("warm", "issue", target.key);
  await searchable("Cross-project", "issue", other.key);
  await searchable("notes", "document", document.artifact.id);
  await searchable("warmed", "ask", targetAsk.id);
  await searchable("halves", "comment", targetComment.id);
  await searchable("noon", "message", targetMessage.id);

  return {
    acme,
    host,
    items: {
      ask: { id: hostAsk.id, reference: `dispatch://${host.key}/ask/${hostAsk.id}` },
      block: { id: hostBlock, reference: `dispatch://${host.key}/spec#b-${hostBlock}` },
      comment: {
        id: hostComment.id,
        reference: `dispatch://${host.key}/comment/${hostComment.id}`,
      },
      message: {
        id: hostMessage.id,
        reference: `dispatch://${host.key}/message/${hostMessage.id}`,
      },
    },
    other,
    questions,
    target,
    targets: {
      Comment: {
        address: `dispatch://${target.key}/comment/${targetComment.id}`,
        name: `${target.key} · comment by ${REFERENCE_AGENT_TITLE}`,
        title: "The warm cache halves start-up time.",
      },
      Document: {
        address: `dispatch://${target.key}/artifact/notes-md`,
        name: "notes.md",
        title: "notes.md",
      },
      Issue: {
        address: `dispatch://${target.key}`,
        name: target.key,
        title: `${target.key} Warm the cache`,
      },
      Message: {
        address: `dispatch://${target.key}/message/${targetMessage.id}`,
        name: `${target.key} · message by ${REFERENCE_AGENT_TITLE}`,
        title: "The rollout finished at noon.",
      },
      Question: {
        address: `dispatch://${target.key}/ask/${targetAsk.id}`,
        name: `${target.key} · question by ${REFERENCE_AGENT_TITLE}`,
        title: "Should the cache be warmed first?",
      },
    },
  };
}

/** What a rendered body links: its reference anchors and the placeholder a Dispatch picture
 *  links its artifact's page from. */
export const RENDERED_REFERENCE = "a[data-dispatch-ref], a[data-dispatch-picture]";
/** Every reference a body draws, whether its host makes it a link or a link-styled span with
 *  no link inside it (a preview inside a control): the same attributes either way. */
export const DRAWN_REFERENCE = "[data-dispatch-ref], [data-dispatch-picture]";
/** Every reference a body's reader found in its text: each one it draws (`DRAWN_REFERENCE`),
 *  and each whose target Dispatch answered does not exist, which it draws as its writer's words
 *  with no link (`data-dispatch-missing`, holding the reference). Which of the two a reference
 *  is depends on what the world holds; that it was found depends on the text alone, which is
 *  what the shared table names. */
export const FOUND_REFERENCE = `${DRAWN_REFERENCE}, [data-dispatch-missing]`;
/** The rendered body of a turn or a card, which is never one of the one-line previews beside
 *  it (a reference card's two lines of its target, a reply's quote of its parent). */
export const RENDERED_BODY = ".dispatch-markdown:not([data-markdown-preview])";

/** What a bare issue reference reads its issue by: the key, the status and the title. */
export type NamedIssue = Pick<Issue, "key" | "status" | "title">;

/** The accessible name of a bare reference to `issue` once its issue is read: its key, its status's
 *  words and its title, as `CORE-2, Triage, Warm the cache`. The reference draws no title, so its
 *  name is where the title, and a rename of it, is read. */
export function issueReferenceName(issue: NamedIssue): string {
  return `${issue.key}, ${statusText(issue.status)}, ${issue.title}`;
}

/** Holds `mark` to the one status mark of `status` that `subject` draws: its shape, named by the
 *  status's words. */
export async function expectStatusMark(
  mark: Locator,
  status: string,
  subject = "the reference"
): Promise<void> {
  await expect(mark, `${subject} draws one status mark`).toHaveCount(1);
  await expect(mark, `${subject} draws the mark of ${status}`).toHaveAttribute(
    "data-status-glyph",
    statusGlyph(status)
  );
  await expect(mark).toHaveAttribute("role", "img");
  await expect(mark, `${subject}'s mark is named by its status`).toHaveAttribute(
    "aria-label",
    statusText(status)
  );
}

/** What a drawn reference shows, as `expectIssueReference` reads it in the page: its accessible
 *  name, its text with white space folded as `toHaveText` folds it, and each status mark in it. */
interface DrawnIssueReference {
  readonly label: string | null;
  readonly marks: readonly {
    readonly glyph: string | null;
    readonly label: string | null;
    readonly role: string | null;
  }[];
  readonly text: string;
}

/** Reads `element` as `DrawnIssueReference`; it runs in the page, so it names nothing outside. */
function readIssueReference(element: Element): DrawnIssueReference {
  return {
    label: element.getAttribute("aria-label"),
    marks: Array.from(element.querySelectorAll("svg[data-status-glyph]"), (mark) => ({
      glyph: mark.getAttribute("data-status-glyph"),
      label: mark.getAttribute("aria-label"),
      role: mark.getAttribute("role"),
    })),
    text: (element.textContent ?? "")
      .replace(/\u200b/gu, "")
      .replace(/\s+/gu, " ")
      .trim(),
  };
}

/** Holds `reference` to a bare reference to `issue`, read: the issue's status mark and its key,
 *  and no title, named by `issueReferenceName`, its one mark held to what `expectStatusMark`
 *  holds a mark to. The same in a rendered body, the document editor and a row of the new issue
 *  page. It reads all of it in one call to the page, polled until it holds: each assertion is a
 *  round trip that finds the reference again, and a page can cite hundreds of issues, as the live
 *  editor row of `bare-references.e2e.ts` does. */
export async function expectIssueReference(reference: Locator, issue: NamedIssue): Promise<void> {
  await expect
    .poll(() => reference.evaluate(readIssueReference), {
      message: `${issue.key} draws its status mark and its key, named by its key, status and title`,
    })
    .toEqual({
      label: issueReferenceName(issue),
      marks: [{ glyph: statusGlyph(issue.status), label: statusText(issue.status), role: "img" }],
      text: issue.key,
    });
}

/** The reference each element in scope matching `selector` names, in the order they are drawn:
 *  a Dispatch picture's `data-dispatch-picture`, a missing target's `data-dispatch-missing`,
 *  any other's `data-dispatch-ref`. */
export function referenceTargetsIn(scope: Locator, selector: string): Promise<string[]> {
  return scope
    .locator(selector)
    .evaluateAll((elements) =>
      elements.map(
        (element) =>
          element.getAttribute("data-dispatch-picture") ??
          element.getAttribute("data-dispatch-missing") ??
          element.getAttribute("data-dispatch-ref") ??
          ""
      )
    );
}

/** The `data-dispatch-href` of every title a document editor draws in scope, in the order it
 *  draws them (`@legion/proof-editor`'s reference decorations). */
export function editorTitlesIn(scope: Locator): Promise<string[]> {
  return scope
    .locator("a.dispatch-reference")
    .evaluateAll((elements) =>
      elements.map((element) => element.getAttribute("data-dispatch-href") ?? "")
    );
}

/** A margin thread's collapsed card: the toggle holding its one-line preview. On the phone
 *  layout the margin is a bottom sheet, which this opens first. */
export async function collapsedMarginThread(
  page: Page,
  project: string,
  rootId: string
): Promise<Locator> {
  await setSheet(page, project, true);
  const toggle = page
    .getByTestId("margin-sheet")
    .locator(`[data-margin-item="${rootId}"]`)
    .locator('button[aria-expanded="false"]');
  await expect(toggle).toBeVisible();
  return toggle;
}

/** Opens a margin thread from its collapsed card, as a reader's click does, and answers the
 *  opened card: beside the document, or in the Thread dialog on the phone layout. The click
 *  lands on the card's anchor quote, since its preview keeps its links live and the thread's
 *  root must be anchored. The opened card holds no collapsed preview, so what it renders is the
 *  comment itself. */
export async function openMarginThread(
  page: Page,
  project: string,
  rootId: string
): Promise<Locator> {
  await clickWithRendererDiagnosis(
    "the margin thread preview",
    (await collapsedMarginThread(page, project, rootId)).locator("blockquote")
  );
  const card = openedThreadCard(page, project, rootId);
  await expect(card).toBeVisible();
  await expect(card.locator('button[aria-expanded="false"]')).toHaveCount(0);
  return card;
}

/** The phone layout opens a margin thread in the Thread dialog over the sheet; Back closes it. */
export async function closeMarginThread(page: Page, project: string): Promise<void> {
  if (project !== "iphone") {
    return;
  }
  const thread = page.getByRole("dialog", { name: "Thread" });
  await thread.getByRole("button", { name: "Back" }).click();
  await expect(thread).toHaveCount(0);
}

/**
 * The one-line preview a reader still meets: an answered ask's question on its row in Done, the
 * Inbox's view of what the reader dismissed and answered, which `/?show=done` opens
 * (`web/src/features/inbox/Inbox.tsx`'s answered row, a `MarkdownPreview`). Its host is a record
 * a reader reads (`DISPATCH_READING_SURFACES`'s `answers-subject`), so its references are live
 * links (`ReferenceHostIs`).
 *
 * The Replies page's own row carried this before INFRA-450, and that page is gone: `/replies`
 * lands on the Inbox, which draws a thread row's thread whole with `MarkdownBody` and live links
 * (`features/inbox/ThreadBody.tsx`). Its compact rows draw a thread's newest reply as one line
 * ending in an ellipsis (spec R9 and R15; `RowParts.tsx`'s `ThreadReplyLine`, the
 * `inbox-phone-reply` host), which `reading-inbox-threads.e2e.ts` reads.
 */
export function answeredQuestionPreview(page: Page, askId: string): Locator {
  return page.locator(`[data-inbox-row="${askId}"]`).locator("[data-markdown-preview]").first();
}

/** A reply's preview in the record of its ask's card in Done (`data-answer-row` on the reply's
 *  entry; `web/src/features/inbox/DoneRecord.tsx`): the entry's one preview, its first line. */
export function answeredReplyPreview(row: Locator): Locator {
  return row.locator("[data-markdown-preview]").first();
}

/** Opens the Inbox drawer, over another page, which this navigates to. Its rows are the short
 *  rows of the list, each with its mark checkbox; the one row a press opens is the card
 *  (`features/inbox/Inbox.tsx`; the design's Part 2, 9.1, and INFRA-6758's architect,
 *  dispatch://INFRA-6758/comment/42920208-8f79-4f6f-8a54-49c835ad93ab, read in
 *  `e2e/header-ask-card.e2e.ts` row 58). `openDrawerRow` (`e2e/inbox-drawer.ts`) opens the one
 *  a row reads, by its `replyRowId`: a closed row draws the short row's one-line preview, whose
 *  references are no links, and the open one draws the thread's turns. */
export async function openInboxReplies(page: Page): Promise<void> {
  await openAgents(page);
  await page.keyboard.press("i");
  await expect(page.getByRole("dialog", { name: "Inbox" })).toBeVisible();
}

/** One turn of the thread an Inbox Reply row draws, once the row is open
 *  (`openDrawerRow`): the row is `[data-inbox-row="reply:<thread id>"]`
 *  (`features/inbox/list-row.ts`, `replyRowId`) and each turn in it carries the comment's or
 *  message's own id, as `refresh-freshness.e2e.ts` reads the same row. The turn's body is
 *  rendered rather than previewed, so a reference there is a live link. */
export function inboxReplyTurn(page: Page, threadId: string, turnId: string): Locator {
  return page
    .locator(`[data-inbox-row="${replyRowId(threadId)}"]`)
    .locator(`[data-inbox-thread-turn="${turnId}"]`);
}

/** A Conversation turn: the comment, message or ask the id names. */
export function conversationTurn(
  page: Page,
  kind: "comment" | "message" | "ask",
  id: string
): Locator {
  return page.locator(`[data-turn="${kind}:${id}"]`);
}

/** A comment's Conversation card, expanded. A collapsed card draws the inert one-line preview,
 *  whose references are spans rather than links; the comment itself, with live links and the
 *  card a body of one reference draws, is what the expanded card holds. */
export async function expandedComment(page: Page, id: string): Promise<Locator> {
  const card = conversationTurn(page, "comment", id);
  await card.getByRole("button", { name: "Expand thread" }).click();
  await expect(card.getByRole("button", { name: "Collapse thread" })).toBeVisible();
  return card;
}
