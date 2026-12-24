import { DISPATCH_TEXT_REFERENCES } from "@legion/contracts";
import { expect, type Locator, type Page } from "@playwright/test";

import type { Issue } from "../web/src/api/types";
import { statusGlyph } from "../web/src/components/status-glyph";
import { statusText } from "../web/src/features/project/board-model";
import { parseIssuePath } from "../web/src/features/refs/page-routes";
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
import { answerEntries, inboxRow } from "./inbox-pane";
import { replyRowId } from "./inbox-threads";
import { recordEntry, threadsPath } from "./issue-page-threads";
import { pressOnceTheShellListens } from "./keyboard";
import { searchable } from "./search";
import { navigateInApp } from "./sends";
import { sessionIds } from "./session-ids";
import { clickWithRendererDiagnosis } from "./settled";

export const REFERENCE_AGENT_TITLE = "Reference agent";
export const referenceAgent = {
  actor: {
    id: "e2e-references-agent",
    kind: "session" as const,
    origin: { session_title: REFERENCE_AGENT_TITLE },
  },
  as: "agent" as const,
};

export const ANCHOR = "The margin anchor sits here.";

export const HOST_KEY = "CORE-1";
export const TARGET_KEY = "CORE-2";
export const OTHER_KEY = "XCORE-1";
export const ACME_KEY = "ACME-12";

export const QUESTION_IDS: readonly string[] = [
  ...new Set(DISPATCH_TEXT_REFERENCES.flatMap((row) => Object.keys(row.questions ?? {}))),
];

export function questionText(id: string, scope: string): string {
  return `Which way does question ${id} of ${scope} go?`;
}

export function questionBlock(id: string, scope: string): string {
  return `:::ask{#${id} urgency="med" multiple="false"}\n${questionText(id, scope)}\n\n- Yes\n- No\n:::`;
}

export interface SettledQuestion {
  readonly id: string;
  readonly question: string;
}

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

export interface Target {
  readonly address: string;
  readonly name: string;
  readonly title: string;
}

export const TARGET_KINDS = ["Issue", "Document", "Question", "Comment", "Message"] as const;
export type TargetKind = (typeof TARGET_KINDS)[number];

export interface ShortenableItem {
  readonly id: string;
  readonly reference: string;
}

export const COMPONENT_REPO = "legion/reference-arch";
export const COMPONENT_ID = "web";
export const COMPONENT_TITLE = "Web";
export const COMPONENT_REFERENCE = `dispatch://CORE/component/${COMPONENT_ID}`;
export const COMPONENT_MODEL = { "web.md": `---\ntitle: ${COMPONENT_TITLE}\n---\nThe **SPA**.\n` };

export const SESSION_ID = sessionIds.tester;
export const SESSION_TITLE = "Reference tester";
export const SESSION_REFERENCE = `dispatch://agent/${SESSION_ID}`;
export const ROLE_TOKEN = "reference-reviewer";
export const ROLE_REFERENCE = `dispatch://role/${ROLE_TOKEN}`;

export const referenceSession: FakeSession = {
  capabilities: ["aside", "btw", "steer"],
  dir: "/srv/reference",
  machine_id: "box-reference",
  roles: [ROLE_TOKEN],
  session_id: SESSION_ID,
  title: SESSION_TITLE,
};

export const PERSON_LOGIN = "dana@example.test";
export const PERSON_REFERENCE = `dispatch://person/${PERSON_LOGIN}`;

export const UNKNOWN_PERSON_LOGIN = "nobody@example.test";
export const UNKNOWN_PERSON_REFERENCE = `dispatch://person/${UNKNOWN_PERSON_LOGIN}`;

export interface ReferenceWorld {
  readonly host: Issue;
  readonly target: Issue;
  readonly other: Issue;
  readonly acme: Issue;
  readonly questions: Readonly<Record<string, SettledQuestion>>;
  readonly items: Readonly<Record<"ask" | "comment" | "message" | "block", ShortenableItem>>;
  readonly targets: Readonly<Record<TargetKind, Target>>;
}

const FILLER_PARAGRAPHS = 40;

export async function seedReferenceWorld(): Promise<ReferenceWorld> {
  await createProject({ key: "CORE", name: "Core" });
  await createProject({ key: "XCORE", name: "Cross core" });
  await createProject({ key: "ACME", name: "Acme" });
  await seedFakeGithub({
    [COMPONENT_REPO]: { contents: "read", files: COMPONENT_MODEL, installation_id: 101 },
  });
  await putArchitectureSource("CORE", { branch: "main", repo: COMPONENT_REPO });
  const source = await syncArchitectureSource("CORE", COMPONENT_REPO);
  expect(source.last_error).toBeNull();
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
  await createComment(host.key, { body: "The cache is the slow part." }, { login: PERSON_LOGIN });

  const questions = await settledQuestions(host.key, "spec", QUESTION_IDS);
  for (const id of ["q2", "q3"]) {
    if (questions[id] === undefined) {
      throw new Error(`setup: the shared text table no longer declares the question ${id}`);
    }
  }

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

export const RENDERED_REFERENCE = "a[data-dispatch-ref], a[data-dispatch-picture]";
export const DRAWN_REFERENCE = "[data-dispatch-ref], [data-dispatch-picture]";
export const FOUND_REFERENCE = `${DRAWN_REFERENCE}, [data-dispatch-missing]`;
export const RENDERED_BODY = ".dispatch-markdown:not([data-markdown-preview])";

export type NamedIssue = Pick<Issue, "key" | "status" | "title">;

export function issueReferenceName(issue: NamedIssue): string {
  return `${issue.key}, ${statusText(issue.status)}, ${issue.title}`;
}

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

interface DrawnIssueReference {
  readonly label: string | null;
  readonly marks: readonly {
    readonly glyph: string | null;
    readonly label: string | null;
    readonly role: string | null;
  }[];
  readonly text: string;
}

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

export async function closeMarginThread(page: Page, project: string): Promise<void> {
  if (project !== "iphone") {
    return;
  }
  const thread = page.getByRole("dialog", { name: "Thread" });
  await thread.getByRole("button", { name: "Back" }).click();
  await expect(thread).toHaveCount(0);
}

export const ANSWER_PREVIEW =
  "[data-inbox-row-head] [data-markdown-preview], [data-inbox-row-text] [data-markdown-preview]";

export function answeredQuestionPreview(page: Page, askId: string): Locator {
  return inboxRow(page, askId).locator(ANSWER_PREVIEW).first();
}

export function answeredReplyPreview(page: Page, askId: string): Locator {
  return answerEntries(page, askId, "reply").locator("[data-markdown-preview]").first();
}

export async function openInboxReplies(page: Page): Promise<void> {
  await openAgents(page);
  await pressOnceTheShellListens(page, "i");
  await expect(page.getByRole("dialog", { name: "Inbox" })).toBeVisible();
}

export function inboxReplyTurn(page: Page, threadId: string, turnId: string): Locator {
  return page
    .locator(`[data-inbox-row="${replyRowId(threadId)}"]`)
    .locator(`[data-inbox-thread-turn="${turnId}"]`);
}

export function conversationTurn(
  page: Page,
  kind: "comment" | "message" | "ask",
  id: string
): Locator {
  return page.locator(`[data-turn="${kind}:${id}"]`);
}

export async function expandedComment(page: Page, id: string): Promise<Locator> {
  const route = parseIssuePath(new URL(page.url()).pathname);
  if (route === undefined) throw new Error("Cannot open an issue comment outside an issue page");
  const path = threadsPath(route.key, id);
  if (new URL(page.url()).pathname !== path) await navigateInApp(page, path);
  const entry = recordEntry(page, id);
  await expect(entry).toBeVisible();
  return entry;
}
