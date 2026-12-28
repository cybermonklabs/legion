import {
  createComment,
  createIssue,
  createIssueArtifact,
  createProject,
  editArtifact,
  getArtifact,
  getIssueArtifactText,
  uploadIssueFile,
} from "./api";
import {
  connectedDot,
  documentEditor,
  holdFirstRequest,
  openSpec,
  paste,
  pickVersion,
  typeAtEnd,
} from "./editor";
import { ONE_PIXEL_PNG } from "./one-pixel-png";
import { type BrowserContext, expect, type Locator, type Page, test } from "./test";
import { asUser } from "./users";

declare global {
  interface Window {
    __linkedImagesOpened?: string[][];
    __linkedImagesPage?: string;
    __pwned?: unknown;
  }
}

const agentSession = {
  actor: { kind: "session" as const, id: "e2e-linked-images" },
  as: "agent" as const,
};

const BADGE = "https://pictures.example/badge.png";
const BUILD = "https://ci.example/build";

function linkedPicture(alt: string, src: string, link: string, title?: string): string {
  return `[![${alt}](${src})](${link}${title === undefined ? "" : ` "${title}"`})`;
}

async function servePictures(context: BrowserContext): Promise<void> {
  await context.route(`${new URL(BADGE).origin}/**`, (route) =>
    route.fulfill({ body: Buffer.from(ONE_PIXEL_PNG, "base64"), contentType: "image/png" })
  );
}

async function recordOpens(page: Page): Promise<() => Promise<string[][]>> {
  await page.addInitScript(() => {
    const opened: string[][] = [];
    window.__linkedImagesOpened = opened;
    window.open = (url?: string | URL, target?: string, features?: string) => {
      opened.push([String(url), target ?? "", features ?? ""]);
      return null;
    };
  });
  return () => page.evaluate(() => window.__linkedImagesOpened ?? []);
}

function newTab(url: string): string[] {
  return [url, "_blank", "noopener,noreferrer"];
}

function buildTabs(count: number): string[][] {
  return Array.from({ length: count }, () => newTab(BUILD));
}

async function expectLoaded(picture: Locator): Promise<void> {
  await picture.scrollIntoViewIfNeeded();
  await expect(picture).toBeVisible();
  await expect
    .poll(() => picture.evaluate((image: HTMLImageElement) => image.naturalWidth))
    .toBeGreaterThan(0);
}

function linkAround(picture: Locator): Locator {
  return picture.locator("xpath=ancestor::a[1]");
}

async function markThePage(page: Page): Promise<void> {
  await page.evaluate(() => {
    window.__linkedImagesPage = "before the click";
  });
}

async function expectTheSamePage(page: Page): Promise<void> {
  expect(await page.evaluate(() => window.__linkedImagesPage)).toBe("before the click");
}

async function newestVersion(artifactId: string): Promise<number> {
  const newest = async () =>
    Math.max(...((await getArtifact(artifactId)).versions ?? []).map(({ number }) => number));
  await expect.poll(newest).toBeGreaterThan(1);
  return newest();
}

async function specIssue(title: string) {
  await createProject({ key: "CORE", name: "Core" });
  return createIssue({ project: "CORE", spec: "# Linked pictures\n\nIntro.", title });
}

async function uploadShot(key: string): Promise<void> {
  await uploadIssueFile(key, {
    bytes: new Uint8Array(Buffer.from(ONE_PIXEL_PNG, "base64")),
    contentType: "image/png",
    name: "shot.png",
  });
}

function issuePath(key: string): RegExp {
  return new RegExp(`/issues/${key}(?:[/?#]|$)`);
}

test("a linked picture pasted into a spec keeps its link through a save and a reload, and a click opens it, with Ctrl or Cmd too @pr", async ({
  browser,
}) => {
  const issue = await specIssue("A pasted linked picture");
  const pasted = linkedPicture("build status", BADGE, BUILD, "Build");
  const alice = await asUser(browser, "alice");
  try {
    await servePictures(alice);
    const page = await alice.newPage();
    const opened = await recordOpens(page);
    await openSpec(page, issue.key, "Intro.");
    await typeAtEnd(page, "Badge: ");
    await paste(page, { html: "", text: pasted });
    await expect
      .poll(async () => (await getIssueArtifactText(issue.key, "spec")).markdown)
      .toContain(`[![build status](${BADGE} "build status")](${BUILD} "Build")`);

    await page.reload();
    await expect(documentEditor(page)).toContainText("Badge:");
    await expect(connectedDot(page)).toHaveText("connected");
    const editor = documentEditor(page);
    const picture = editor.getByRole("img", { name: "build status" });
    await expectLoaded(picture);
    const link = linkAround(picture);
    await expect(link).toHaveAttribute("href", BUILD);
    await expect(link).toHaveAttribute("title", "Build");

    const here = page.url();
    await picture.click();
    await expect(link).toHaveClass(/ProseMirror-selectednode/);
    await expect.poll(opened).toEqual(buildTabs(1));
    await picture.click({ modifiers: ["ControlOrMeta"] });
    await expect.poll(opened).toEqual(buildTabs(2));
    expect(page.url()).toBe(here);
  } finally {
    await alice.close();
  }
});

test("a linked picture written through the documents API opens its link, a linked Dispatch picture opens its link and no full-size view, and a picture that fails is its short form inside the link", async ({
  browser,
}) => {
  const issue = await specIssue("Linked pictures written by an agent");
  await uploadShot(issue.key);
  await createIssueArtifact(issue.key, { content: "# Notes\n", name: "notes.md" }, agentSession);
  const shot = `dispatch://${issue.key}/artifact/shot-png@v1`;
  const notes = `dispatch://${issue.key}/artifact/notes-md@v1`;
  const lines = [
    `Web: ${linkedPicture("build status", BADGE, BUILD, "Build")}`,
    `Shot: ${linkedPicture("shot.png", shot, BUILD)}`,
    `Notes: ${linkedPicture("notes.md", notes, BUILD)}`,
  ];
  await editArtifact(
    issue.primary_artifact_id,
    {
      ops: [
        { after: "end", markdown: [...lines, "Below the pictures."].join("\n\n"), op: "insert" },
      ],
    },
    agentSession
  );
  const written = await newestVersion(issue.primary_artifact_id);
  const stored = (await getIssueArtifactText(issue.key, "spec")).markdown;
  for (const line of lines) {
    expect(stored).toContain(line);
  }

  const alice = await asUser(browser, "alice");
  try {
    await servePictures(alice);
    const page = await alice.newPage();
    const opened = await recordOpens(page);
    await openSpec(page, issue.key, "Below the pictures.");
    const editor = documentEditor(page);
    const here = page.url();

    const shotPicture = editor.getByRole("img", { name: "shot.png" });
    await expectLoaded(shotPicture);
    await expect(shotPicture).toHaveAttribute(
      "src",
      `/api/v1/issues/${issue.key}/artifacts/shot-png/versions/1`
    );
    const shotLink = linkAround(shotPicture);
    await expect(shotLink).toHaveAttribute("href", BUILD);
    await shotPicture.click();
    await expect(shotLink).toHaveClass(/ProseMirror-selectednode/);
    await expect.poll(opened).toEqual(buildTabs(1));
    await shotPicture.click({ modifiers: ["ControlOrMeta"] });
    await expect.poll(opened).toEqual(buildTabs(2));
    await expect(page.getByRole("dialog", { name: "shot.png" })).toHaveCount(0);
    expect(page.url()).toBe(here);

    const notesPicture = editor.locator(`[data-dispatch-doc-picture="${notes}"]`);
    await notesPicture.scrollIntoViewIfNeeded();
    await expect(notesPicture).toHaveText(`${issue.key} notes-md`);
    await expect(notesPicture.locator("a, img")).toHaveCount(0);
    await expect(linkAround(notesPicture)).toHaveAttribute("href", BUILD);

    await pickVersion(page, written);
    const versionView = page.getByTestId("version-view");
    const pastPicture = versionView.getByRole("img", { name: "build status" });
    await expectLoaded(pastPicture);
    await expect(linkAround(pastPicture)).toHaveAttribute("title", "Build");
    const pastHere = page.url();
    await pastPicture.click();
    await expect.poll(opened).toEqual(buildTabs(3));
    const pastShot = versionView.getByRole("img", { name: "shot.png" });
    await expectLoaded(pastShot);
    await expect(pastShot).toHaveAttribute(
      "src",
      `/api/v1/issues/${issue.key}/artifacts/shot-png/versions/1`
    );
    await expect(linkAround(pastShot)).toHaveAttribute("href", BUILD);
    await pastShot.click();
    await expect.poll(opened).toEqual(buildTabs(4));
    await expect(page.getByRole("dialog", { name: "shot.png" })).toHaveCount(0);
    const pastNotes = versionView.locator(`[data-dispatch-doc-picture="${notes}"]`);
    await pastNotes.scrollIntoViewIfNeeded();
    await expect(pastNotes).toHaveText(`${issue.key} notes-md`);
    await expect(pastNotes.locator("a, img")).toHaveCount(0);
    await pastNotes.click();
    await expect.poll(opened).toEqual(buildTabs(5));
    expect(page.url()).toBe(pastHere);
  } finally {
    await alice.close();
  }
});

test("a picture linked to a dispatch:// issue opens that issue in the dashboard, in a new tab on a Ctrl or Cmd click, and stays drawn", async ({
  browser,
}) => {
  const issue = await specIssue("A picture linked to another issue");
  const other = await createIssue({ project: "CORE", title: "The issue the picture names" });
  const target = `dispatch://${other.key}`;
  await editArtifact(
    issue.primary_artifact_id,
    {
      ops: [
        {
          after: "end",
          markdown: `Other: ${linkedPicture("other badge", BADGE, target)}\n\nBelow the picture.`,
          op: "insert",
        },
      ],
    },
    agentSession
  );
  const written = await newestVersion(issue.primary_artifact_id);
  expect((await getIssueArtifactText(issue.key, "spec")).markdown).toContain(
    linkedPicture("other badge", BADGE, target)
  );

  const alice = await asUser(browser, "alice");
  try {
    await servePictures(alice);
    const page = await alice.newPage();
    const opened = await recordOpens(page);
    await openSpec(page, issue.key, "Below the picture.");
    await page.reload();
    await expect(connectedDot(page)).toHaveText("connected");
    const editor = documentEditor(page);
    const picture = editor.getByRole("img", { name: "other badge" });
    await expectLoaded(picture);
    await expect(linkAround(picture)).toHaveAttribute("data-dispatch-href", target);
    await expect(linkAround(picture)).toHaveAttribute("href", `/issues/${other.key}`);

    const here = page.url();
    await picture.click({ modifiers: ["ControlOrMeta"] });
    await expect.poll(opened).toEqual([newTab(new URL(`/issues/${other.key}`, here).href)]);
    expect(page.url()).toBe(here);
    await expect(picture).toBeVisible();

    await markThePage(page);
    await picture.click();
    await expect(page).toHaveURL(issuePath(other.key));
    await expectTheSamePage(page);

    await openSpec(page, issue.key, "Below the picture.");
    await pickVersion(page, written);
    const versionView = page.getByTestId("version-view");
    const pastPicture = versionView.getByRole("img", { name: "other badge" });
    await expectLoaded(pastPicture);
    await markThePage(page);
    await pastPicture.click();
    await expect(page).toHaveURL(issuePath(other.key));
    await expectTheSamePage(page);
  } finally {
    await alice.close();
  }
});

test("a linked picture in a comment is drawn inside its link and follows it, to a web page or to the issue a dispatch:// link names", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "A comment holding linked pictures" });
  const other = await createIssue({ project: "CORE", title: "The issue the picture names" });
  const comment = await createComment(
    issue.key,
    {
      body: `Web: ${linkedPicture("build status", BADGE, BUILD, "Build")}\n\nOther: ${linkedPicture("other badge", BADGE, `dispatch://${other.key}`)}`,
    },
    agentSession
  );

  const alice = await asUser(browser, "alice");
  try {
    await servePictures(alice);
    const page = await alice.newPage();
    const opened = await recordOpens(page);
    const expandComment = async (): Promise<Locator> => {
      await page.goto(`/issues/${issue.key}/conversation`);
      const thread = page.locator(`[data-turn="comment:${comment.id}"]`);
      await thread.getByRole("button", { name: "Expand thread" }).click();
      return thread;
    };

    let thread = await expandComment();
    const otherPicture = thread.getByRole("img", { name: "other badge" });
    await expectLoaded(otherPicture);
    await expect(linkAround(otherPicture)).toHaveAttribute("href", `/issues/${other.key}`);
    await otherPicture.click();
    await expect(page).toHaveURL(issuePath(other.key));

    thread = await expandComment();
    const webPicture = thread.getByRole("img", { name: "build status" });
    await expectLoaded(webPicture);
    const webLink = linkAround(webPicture);
    await expect(webLink).toHaveAttribute("href", BUILD);
    await expect(webLink).toHaveAttribute("title", "Build");
    const here = page.url();
    await webPicture.click();
    await expect.poll(opened).toEqual(buildTabs(1));
    expect(page.url()).toBe(here);
  } finally {
    await alice.close();
  }
});

test("a picture with no link, and one linked to javascript:, have no link to follow in a document, a past version or a comment", async ({
  browser,
}) => {
  const issue = await specIssue("Pictures with nothing to follow");
  const unsafeLink = linkedPicture("unsafe badge", BADGE, "javascript:window.__pwned=1");
  const body = [`Plain: ![plain badge](${BADGE})`, `Unsafe: ${unsafeLink}`].join("\n\n");
  await editArtifact(
    issue.primary_artifact_id,
    { ops: [{ after: "end", markdown: `${body}\n\nBelow the pictures.`, op: "insert" }] },
    agentSession
  );
  const written = await newestVersion(issue.primary_artifact_id);
  expect((await getIssueArtifactText(issue.key, "spec")).markdown).toContain(unsafeLink);
  const comment = await createComment(issue.key, { body }, agentSession);

  const alice = await asUser(browser, "alice");
  try {
    await servePictures(alice);
    const page = await alice.newPage();
    const opened = await recordOpens(page);

    const expectNothingToFollow = async (scope: Locator): Promise<void> => {
      const plain = scope.getByRole("img", { name: "plain badge" });
      const unsafe = scope.getByRole("img", { name: "unsafe badge" });
      await expectLoaded(plain);
      await expectLoaded(unsafe);
      await expect(linkAround(plain)).toHaveCount(0);
      await expect(unsafe.locator("xpath=ancestor::a[@href][1]")).toHaveCount(0);
      const here = page.url();
      for (const picture of [plain, unsafe]) {
        await picture.click();
        await picture.click({ modifiers: ["ControlOrMeta"] });
      }
      expect(await opened()).toEqual([]);
      expect(await page.evaluate(() => window.__pwned)).toBeUndefined();
      expect(page.url()).toBe(here);
    };

    await openSpec(page, issue.key, "Below the pictures.");
    await expectNothingToFollow(documentEditor(page));
    await pickVersion(page, written);
    await expectNothingToFollow(page.getByTestId("version-view"));
    await page.goto(`/issues/${issue.key}/conversation`);
    const thread = page.locator(`[data-turn="comment:${comment.id}"]`);
    await thread.getByRole("button", { name: "Expand thread" }).click();
    await expectNothingToFollow(thread);
  } finally {
    await alice.close();
  }
});

test("a linked Dispatch picture that pins no version is its short form inside the link until its version is read, then opens no full-size view; an unlinked one still does", async ({
  browser,
}) => {
  const issue = await specIssue("A linked picture of the latest version");
  await uploadShot(issue.key);
  const latest = `dispatch://${issue.key}/artifact/shot-png`;
  await editArtifact(
    issue.primary_artifact_id,
    {
      ops: [
        {
          after: "end",
          markdown: `Latest: ${linkedPicture("latest shot", latest, BUILD)}\n\nUnlinked: ![shot.png](${latest}@v1)\n\nBelow the pictures.`,
          op: "insert",
        },
      ],
    },
    agentSession
  );
  await newestVersion(issue.primary_artifact_id);

  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    const opened = await recordOpens(page);
    const { held } = await holdFirstRequest(
      page,
      new RegExp(`/api/v1/issues/${issue.key}/summary(?:\\?|$)`)
    );
    await openSpec(page, issue.key, "Below the pictures.");
    const editor = documentEditor(page);
    const here = page.url();

    const latestPicture = editor.locator(`[data-dispatch-doc-picture="${latest}"]`);
    await expect(latestPicture).toHaveText(`${issue.key} shot-png`);
    await expect(latestPicture.locator("a")).toHaveCount(0);
    const latestLink = linkAround(latestPicture);
    await expect(latestLink).toHaveAttribute("href", BUILD);
    await (await held).continue();

    const drawn = latestPicture.getByRole("img", { name: "latest shot" });
    await expectLoaded(drawn);
    await expect(drawn).toHaveAttribute(
      "src",
      `/api/v1/issues/${issue.key}/artifacts/shot-png/versions/1`
    );
    await drawn.click();
    await expect(latestLink).toHaveClass(/ProseMirror-selectednode/);
    await expect(page.getByRole("dialog", { name: "latest shot" })).toHaveCount(0);
    await expect.poll(opened).toEqual(buildTabs(1));
    expect(page.url()).toBe(here);

    const unlinked = editor.getByRole("img", { name: "shot.png" });
    await expectLoaded(unlinked);
    await expect(linkAround(unlinked)).toHaveCount(0);
    await unlinked.click();
    await expect(page.getByRole("dialog", { name: "shot.png" })).toBeVisible();
  } finally {
    await alice.close();
  }
});
