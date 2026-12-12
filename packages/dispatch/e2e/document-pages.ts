import { artifactVersionPath } from "../web/src/api/client";
import { buildProjectPath } from "../web/src/features/refs/page-routes";
import {
  createIssue,
  createIssueArtifact,
  createProject,
  createProjectDocument,
  getArtifact,
  latestVersion,
  patchIssue,
} from "./api";
import { documentEditor, placeCaret } from "./editor";
import { type Browser, expect, type Locator, type Page } from "./test";
import { asUser } from "./users";

const project = "CORE";

export type SeededDocument = {
  id: string;
  slug: string;
  path: string;
  owner: { issue: string } | { project: string };
};

async function seedIssue(spec?: string) {
  await createProject({ key: project, name: "Core" });
  return createIssue({ project, spec, title: "Edit a document" });
}

async function seedSpec(markdown: string): Promise<SeededDocument & { owner: { issue: string } }> {
  const issue = await seedIssue(markdown);
  const { slug } = await getArtifact(issue.primary_artifact_id);
  return {
    id: issue.primary_artifact_id,
    slug,
    path: `/issues/${issue.key}/spec`,
    owner: { issue: issue.key },
  };
}

/** A document named `name` of the issue `issueKey`, opened on its own page or on the issue's
 *  `tab`. */
export async function seedIssueArtifact(
  issueKey: string,
  name: string,
  markdown: string,
  tab?: string
): Promise<SeededDocument> {
  const { artifact } = await createIssueArtifact(issueKey, { content: markdown, name });
  return {
    id: artifact.id,
    slug: artifact.slug,
    path: `/issues/${issueKey}/${tab ?? `artifacts/${artifact.slug}`}`,
    owner: { issue: issueKey },
  };
}

function issueDocument(name: string, tab?: string) {
  return async (markdown: string): Promise<SeededDocument> => {
    const issue = await seedIssue();
    return seedIssueArtifact(issue.key, name, markdown, tab);
  };
}

/** The pages that edit a document on its own page, and the owner of its uploaded files. */
export const DOCUMENT_PAGES = [
  { name: "Spec tab", seed: seedSpec },
  { name: "Plan tab", seed: issueDocument("plan.md", "plan") },
  { name: "Verification tab", seed: issueDocument("verification.md", "verification") },
  { name: "issue document", seed: issueDocument("notes.md") },
  {
    name: "project document",
    seed: async (markdown: string): Promise<SeededDocument> => {
      await createProject({ key: project, name: "Core" });
      const { artifact } = await createProjectDocument(project, {
        content: markdown,
        name: "notes.md",
      });
      return {
        id: artifact.id,
        slug: artifact.slug,
        path: buildProjectPath({ kind: "document", project, slug: artifact.slug }),
        owner: { project },
      };
    },
  },
] as const;

export const spec = DOCUMENT_PAGES[0];
export const documentViewport = { width: 1440, height: 900 };
export const withinFive = { timeout: 5_000 };

export function insertButton(page: Page) {
  return page.getByRole("button", { name: "Insert", exact: true });
}

export function insertMenu(page: Page) {
  return page.getByRole("menu", { name: "Insert", exact: true });
}

export function item(menu: Locator, name: string) {
  return menu.getByRole("menuitem", { exact: true, name });
}

/** Puts the caret after `text` and presses Enter, which leaves the caret on a new empty line. */
export async function emptyLineAfter(page: Page, text: string) {
  await placeCaret(page, "after", text);
  await page.keyboard.press("Enter");
}

export async function openDocument(page: Page, document: SeededDocument, text?: string) {
  await page.goto(document.path);
  const editor = expect(documentEditor(page));
  if (text === undefined) await editor.toBeVisible();
  else await editor.toContainText(text);
  // Plan and Verification embed the document without a toolbar connection indicator.
  await expect(page.getByRole("article", { name: "Document", exact: true })).toHaveAttribute(
    "data-document-drawn",
    "true"
  );
}

export async function withPeer(browser: Browser, check: (peer: Page) => Promise<void>) {
  const context = await asUser(browser, "bob", { viewport: documentViewport });
  try {
    await check(await context.newPage());
  } finally {
    await context.close();
  }
}

export const DOCUMENT_PAGES_WITHOUT_MENUS = {
  closedSpec: async (markdown: string) => {
    const document = await seedSpec(markdown);
    await patchIssue(document.owner.issue, { status: "done" });
    return document;
  },
  newIssuePage: async (page: Page, markdown: string) => {
    const document = await seedSpec(markdown);
    await page.goto("/settings");
    await page
      .getByRole("region", { name: "Preview" })
      .getByRole("checkbox", { exact: true, name: "New issue page" })
      .check();
    return { ...document, path: `/issues/${document.owner.issue}/conversation` };
  },
};

/** Read the newest stored version, not a live read that can name an older matching version. */
export async function savedDocument(page: Page, document: SeededDocument): Promise<string> {
  const version = await latestVersion(document.id);
  const path = artifactVersionPath(document.owner, document.slug, version);
  const response = await page.request.get(`${path}?download=true`);
  await expect(response).toBeOK();
  return response.text();
}

export async function expectSaved(page: Page, document: SeededDocument, expected: string | RegExp) {
  let saved = "";
  const poll = expect.poll(
    async () => {
      saved = await savedDocument(page, document);
      return saved;
    },
    { timeout: 10_000 }
  );
  if (typeof expected === "string") await poll.toBe(expected);
  else await poll.toMatch(expected);
  return saved;
}
