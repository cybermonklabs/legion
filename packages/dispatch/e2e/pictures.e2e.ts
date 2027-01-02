/** @stack real pastes and uploads, with the live editor and stored markdown read back */
import type { ArtifactUploadResponse } from "../web/src/api/types";
import {
  REF_PREVIEW_CLOSE_DELAY_MS,
  REF_PREVIEW_OPEN_DELAY_MS,
} from "../web/src/features/refs/ref-preview-timing";
import { agentRow, setLiveSessions } from "./agents";
import {
  createAsk,
  createComment,
  createIssue,
  createIssueArtifact,
  createProject,
  dashboardOrigin,
  editArtifact,
  getArtifact,
  getIssueArtifactText,
  uploadIssueFile,
} from "./api";
import { documentEditor, openSpec, pickVersion, typeAtEnd } from "./editor";
import { versionPath } from "./file-kinds";
import { serveNextBuild, updateBanner } from "./foot-floats";
import { gotoIssue } from "./issue-page";
import { withIssuePage } from "./issue-page-option";
import { viewPanel } from "./issue-views";
import { ONE_PIXEL_PNG } from "./one-pixel-png";
import { pastePicture } from "./sends";
import { sessionIds } from "./session-ids";
import { expect, type Locator, type Page, type Response, test } from "./test";
import { comment as treeComment } from "./tree-arrivals";
import { asUser } from "./users";

const agentSession = {
  actor: { kind: "session" as const, id: "e2e-pictures" },
  as: "agent" as const,
};

async function expectDrawn(picture: Locator, src: string): Promise<void> {
  await expect(picture).toBeVisible();
  await expect(picture).toHaveAttribute("src", src);
  await expect(picture).toHaveAttribute("loading", "lazy");
  await picture.scrollIntoViewIfNeeded();
  await expect
    .poll(() => picture.evaluate((image: HTMLImageElement) => image.naturalWidth))
    .toBeGreaterThan(0);
}

async function expectFullSize(page: Page, caption: string, src: string): Promise<Locator> {
  const lightbox = page.getByRole("dialog", { name: caption });
  const picture = lightbox.getByRole("img", { name: caption });
  await expect(picture).toBeVisible();
  await expect(picture).toHaveAttribute("src", src);
  await expect
    .poll(() => picture.evaluate((image: HTMLImageElement) => image.naturalWidth))
    .toBeGreaterThan(0);
  return lightbox;
}

function posted(page: Page, path: string) {
  return page.waitForResponse(
    (response) =>
      response.request().method() === "POST" && new URL(response.url()).pathname === path
  );
}

async function expectSucceeded(answer: Promise<Response>): Promise<Response> {
  const response = await answer;
  expect(response.status(), `POST ${new URL(response.url()).pathname}`).toBeLessThan(300);
  return response;
}

async function storedPicture(answer: Promise<Response>): Promise<string> {
  const { artifact } = (await (await expectSucceeded(answer)).json()) as ArtifactUploadResponse;
  return versionPath(artifact);
}

test("a picture pasted into an issue message shows inline in the conversation", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Pictures in messages" });
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.goto(`/issues/${issue.key}/conversation`);
    const composer = page.getByRole("form", { name: "Comment composer" });
    const field = composer.getByRole("textbox", { name: "Comment" });
    await field.fill("The broken layout:");

    const uploaded = posted(page, `/api/v1/issues/${issue.key}/artifacts`);
    await pastePicture(field, "shot.png");
    const src = await storedPicture(uploaded);
    const syntax = `![shot.png](dispatch://${issue.key}/artifact/shot-png@v1)`;
    await expect(field).toHaveValue(`The broken layout: ${syntax}`);

    const sent = posted(page, `/api/v1/issues/${issue.key}/comments`);
    await field.press("Control+Enter");
    expect((await expectSucceeded(sent)).request().postDataJSON()).toMatchObject({
      body: `The broken layout: ${syntax}`,
    });

    const link = viewPanel(page, "Conversation")
      .getByRole("link", { name: "shot.png" })
      .filter({ has: page.locator("img") });
    await expect(link).toHaveAttribute("href", `/issues/${issue.key}/artifacts/shot-png?v=1`);
    await expectDrawn(link.locator("img"), src);

    await link.click();
    await expect(page).toHaveURL(`/issues/${issue.key}/artifacts/shot-png?v=1`);
    await expect(page.getByRole("heading", { name: "shot.png" })).toBeVisible();
    await expect(page.getByRole("img", { name: "shot.png version 1" })).toBeVisible();
    await expect(page.getByRole("region", { name: "Versions for shot.png" })).toBeVisible();
    await expect(page.getByRole("link", { name: "Download version 1" }).first()).toBeVisible();
  } finally {
    await alice.close();
  }
});

test("a picture pasted into an ask's answer shows inline in the answer", async ({ browser }) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Pictures in answers" });
  const ask = await createAsk(
    issue.key,
    { question: "Which screen is wrong?" },
    { actor: { id: sessionIds.planner, kind: "session" }, as: "agent" }
  );
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.goto("/");
    const card = page.getByTestId(`ask-${ask.id}`);
    const answer = card.getByLabel("Your answer");

    const uploaded = posted(page, `/api/v1/issues/${issue.key}/artifacts`);
    await pastePicture(answer, "screen.png");
    const src = await storedPicture(uploaded);
    const syntax = `![screen.png](dispatch://${issue.key}/artifact/screen-png@v1)`;
    await expect(answer).toHaveValue(syntax);

    const answered = posted(page, `/api/v1/asks/${ask.id}/answer`);
    await card.getByRole("button", { exact: true, name: "Answer" }).click();
    expect((await expectSucceeded(answered)).request().postDataJSON()).toMatchObject({
      text: syntax,
    });

    await page.goto(`/issues/${issue.key}/conversation`);
    const picture = viewPanel(page, "Conversation").getByRole("img", { name: "screen.png" });
    await expectDrawn(picture, src);
  } finally {
    await alice.close();
  }
});

test("a picture pasted into a direct message on the Agents page shows inline and opens its page", async ({
  browser,
}) => {
  const planner = {
    capabilities: ["aside", "btw", "steer"],
    dir: "/workspaces/planner",
    machine_id: "planner-host",
    roles: ["planner"],
    session_id: sessionIds.planner,
    title: "Planner",
  };
  await setLiveSessions([planner]);
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.goto("/agents");
    const row = agentRow(page, planner.session_id);
    await row.getByRole("button", { exact: true, name: "Planner" }).click();
    const field = row.getByRole("textbox", { name: "Comment" });

    const uploaded = posted(page, `/api/v1/agents/${planner.session_id}/artifacts`);
    await pastePicture(field, "shot.png");
    const src = await storedPicture(uploaded);
    const syntax = `![shot.png](dispatch://agent/${planner.session_id}/artifact/shot-png@v1)`;
    await expect(field).toHaveValue(syntax);

    const sent = posted(page, `/api/v1/agents/${planner.session_id}/messages`);
    await field.press("Control+Enter");
    expect((await expectSucceeded(sent)).request().postDataJSON()).toMatchObject({ body: syntax });

    const conversation = row.getByRole("list", { name: "Conversation with Planner" });
    const picture = conversation.getByRole("img", { name: "shot.png" });
    await expectDrawn(picture, src);

    await picture.click();
    const lightbox = await expectFullSize(page, "shot.png", src);
    await lightbox.click();
    await expect(lightbox).toHaveCount(0);
    await expect(page).not.toHaveURL(/\/artifacts\//);

    const pagePath = await picture.locator("xpath=ancestor::a[1]").getAttribute("href");
    expect(pagePath).toBe(`/agents/${planner.session_id}/artifacts/shot-png?v=1`);
    await page.goto(pagePath ?? "");
    await expect(page.getByRole("heading", { name: "shot.png" })).toBeVisible();
    await expect(page.getByRole("img", { name: "shot.png version 1" })).toBeVisible();
  } finally {
    await alice.close();
  }
});

test("a picture written into a spec draws in the editor and in a past version, with or without a version, and its markdown is kept", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({
    project: "CORE",
    spec: "# Pictures\n\nIntro.",
    title: "Pictures in specs",
  });
  const syntax = `![shot.png](dispatch://${issue.key}/artifact/shot-png@v1)`;
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.goto(`/issues/${issue.key}/conversation`);
    const field = page
      .getByRole("form", { name: "Comment composer" })
      .getByRole("textbox", { name: "Comment" });
    const uploaded = posted(page, `/api/v1/issues/${issue.key}/artifacts`);
    await pastePicture(field, "shot.png");
    const src = await storedPicture(uploaded);
    await expect(field).toHaveValue(syntax);
    const sent = posted(page, `/api/v1/issues/${issue.key}/comments`);
    await field.press("Control+Enter");
    await expectSucceeded(sent);

    const latestSyntax = `![latest shot](dispatch://${issue.key}/artifact/shot-png)`;
    await editArtifact(
      issue.primary_artifact_id,
      {
        ops: [
          {
            after: "end",
            markdown: `${syntax}\n\n${latestSyntax}\n\nBelow the picture.`,
            op: "insert",
          },
        ],
      },
      agentSession
    );
    const newestVersion = async () =>
      Math.max(
        ...((await getArtifact(issue.primary_artifact_id)).versions ?? []).map(
          ({ number }) => number
        )
      );
    await expect.poll(newestVersion).toBeGreaterThan(1);
    const pictured = await newestVersion();

    await openSpec(page, issue.key, "Below the picture.");
    await expectDrawn(documentEditor(page).getByRole("img", { name: "shot.png" }), src);
    await expectDrawn(documentEditor(page).getByRole("img", { name: "latest shot" }), src);

    await documentEditor(page).getByRole("img", { name: "shot.png" }).click();
    const lightbox = await expectFullSize(page, "shot.png", src);
    await lightbox.click();
    await expect(lightbox).toHaveCount(0);

    await typeAtEnd(page, "Typed in the editor.");
    await expect
      .poll(async () => (await getIssueArtifactText(issue.key, "spec")).markdown)
      .toContain("Typed in the editor.");
    expect((await getIssueArtifactText(issue.key, "spec")).markdown).toContain(syntax);
    expect((await getIssueArtifactText(issue.key, "spec")).markdown).toContain(latestSyntax);

    await pickVersion(page, pictured);
    const versionView = page.getByTestId("version-view");
    await expectDrawn(versionView.getByRole("img", { name: "shot.png" }), src);
    await expectDrawn(versionView.getByRole("img", { name: "latest shot" }), src);
    await expect(versionView.getByRole("textbox", { name: "Document editor" })).toHaveAttribute(
      "contenteditable",
      "false"
    );
  } finally {
    await alice.close();
  }
});

test("a picture line the browser cannot draw, at a version or not, shows a link; a web picture stays an <img>", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({
    project: "CORE",
    spec: "# Pictures\n\nIntro.",
    title: "Pictures that are links",
  });
  await createIssueArtifact(issue.key, { content: "# Notes\n", name: "notes.md" }, agentSession);
  const versioned = `dispatch://${issue.key}/artifact/notes-md@v1`;
  const unversioned = `dispatch://${issue.key}/artifact/notes-md`;
  await editArtifact(
    issue.primary_artifact_id,
    {
      ops: [
        {
          after: "end",
          markdown: `![notes.md](${versioned})\n\n![notes.md](${unversioned})\n\n![logo](https://example.invalid/logo.png)\n\nBelow the pictures.`,
          op: "insert",
        },
      ],
    },
    agentSession
  );
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await openSpec(page, issue.key, "Below the pictures.");
    const editor = documentEditor(page);
    const linkName = `${issue.key} notes-md`;

    const versionedPicture = editor.locator(`[data-dispatch-doc-picture="${versioned}"]`);
    await versionedPicture.scrollIntoViewIfNeeded();
    const versionedLink = versionedPicture.getByRole("link", { name: linkName });
    await expect(versionedLink).toHaveAttribute(
      "href",
      `/issues/${issue.key}/artifacts/notes-md?v=1`
    );
    await expect(versionedPicture.locator("img")).toHaveCount(0);

    const unversionedPicture = editor.locator(`[data-dispatch-doc-picture="${unversioned}"]`);
    await expect(unversionedPicture.getByRole("link", { name: linkName })).toHaveAttribute(
      "href",
      `/issues/${issue.key}/artifacts/notes-md`
    );
    await expect(unversionedPicture.locator("img")).toHaveCount(0);

    const logo = editor.getByRole("img", { name: "logo" });
    await expect(logo).toHaveAttribute("src", "https://example.invalid/logo.png");
    await expect(logo).toHaveJSProperty("complete", true);

    const below = editor.getByText("Below the pictures.");
    await below.evaluate((paragraph) => paragraph.scrollIntoView({ block: "nearest" }));
    await expect(versionedLink).toBeInViewport();
    await versionedLink.dragTo(below);
    const versionedLine = `![notes.md](${versioned})`;
    const unversionedLine = `![notes.md](${unversioned})`;
    const markdown = async () => (await getIssueArtifactText(issue.key, "spec")).markdown;
    await expect
      .poll(async () => {
        const text = await markdown();
        return text.indexOf(versionedLine) > text.indexOf(unversionedLine);
      })
      .toBe(true);
    const moved = await markdown();
    expect(moved.split(versionedLine)).toHaveLength(2);
    expect(moved).not.toContain(`[${linkName}](`);

    await versionedLink.click();
    await expect(page).toHaveURL(`/issues/${issue.key}/artifacts/notes-md?v=1`);
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): one issue's comment, its page and its spec are opened, and five files are saved.
test("a picture and a link stored at an old file address show and save the file in a comment and a spec, and the spec keeps its text through an edit", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({
    project: "CORE",
    spec: "# Pictures\n\nIntro.",
    title: "Old file addresses",
  });
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    const upload = await page.request.post(`/api/v1/issues/${issue.key}/artifacts`, {
      headers: { Origin: dashboardOrigin },
      multipart: {
        file: {
          buffer: Buffer.from(ONE_PIXEL_PNG, "base64"),
          mimeType: "image/png",
          name: "shot.png",
        },
        name: "shot.png",
      },
    });
    expect(upload.status(), await upload.text()).toBeLessThan(300);
    const { artifact } = (await upload.json()) as ArtifactUploadResponse;
    const { slug } = artifact;
    const bySlug = `/api/v1/issues/${issue.key}/artifacts/${slug}/versions/1`;
    const byId = `${dashboardOrigin}${versionPath(artifact)}`;
    const missing = `/api/v1/issues/${issue.key}/artifacts/gone-png/versions/1`;
    const stored = [
      `![by slug](${bySlug}) ![by id](${byId})`,
      `[the page](${bySlug}), [save by slug](${bySlug}?download=true), [save by id](${byId}?download=true) and [a missing file](${missing}?download=true)`,
    ].join("\n\n");
    const filePage = `/issues/${issue.key}/artifacts/${slug}?v=1`;

    async function expectFileShownAndSaved(text: Locator): Promise<void> {
      for (const name of ["by slug", "by id"]) {
        const picture = text.getByRole("img", { name });
        await picture.scrollIntoViewIfNeeded();
        await expect
          .poll(() => picture.evaluate((image: HTMLImageElement) => image.naturalWidth), {
            message: `the picture ${name}`,
          })
          .toBeGreaterThan(0);
      }
      await expect(text.getByRole("link", { name: "the page" })).toHaveAttribute("href", filePage);
      for (const name of ["save by slug", "save by id"]) {
        const saved = page.waitForEvent("download");
        await text.getByRole("link", { name }).click();
        expect((await saved).suggestedFilename(), name).toBe("shot.png");
      }
    }

    const comment = await createComment(issue.key, { body: stored });
    await page.goto(`/issues/${issue.key}/conversation`);
    const thread = page.locator(`[data-turn="comment:${comment.id}"]`);
    await thread.getByRole("button", { name: "Expand thread" }).click();
    await expectFileShownAndSaved(thread);
    await thread.getByRole("link", { name: "a missing file" }).click();
    await expect(page).toHaveURL(`/issues/${issue.key}/artifacts/gone-png?v=1`);

    const line = await treeComment(
      issue.key,
      `dispatch://${issue.key}`,
      `[save from a row](${bySlug}?download=true)`,
      false
    );
    const issueAddress = `/issues/${issue.key}/conversation?conversation=tree&issue_page=new`;
    await gotoIssue(page, issueAddress);
    const savedFromRow = page.waitForEvent("download");
    await page
      .locator(`[data-tree-row="comment/${line}"]`)
      .getByRole("link", { name: "save from a row" })
      .click();
    expect((await savedFromRow).suggestedFilename()).toBe("shot.png");
    await expect(page).toHaveURL(issueAddress);

    await editArtifact(
      issue.primary_artifact_id,
      { ops: [{ after: "end", markdown: `${stored}\n\nBelow the picture.`, op: "insert" }] },
      agentSession
    );
    await openSpec(page, issue.key, "Below the picture.");
    await expectFileShownAndSaved(documentEditor(page));
    await typeAtEnd(page, "Typed in the editor.");
    const markdown = async () => (await getIssueArtifactText(issue.key, "spec")).markdown;
    await expect.poll(markdown).toContain("Typed in the editor.");
    expect(await markdown()).toContain(stored);
    await documentEditor(page).getByRole("link", { name: "the page" }).click();
    await expect(page).toHaveURL(filePage);
  } finally {
    await alice.close();
  }
});

test("a long-named picture in a comment draws, its link to a long-named document opens it, and a page URL past a reference's bound stays a plain link", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Long names" });
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    const longestKey = 512;
    const pictureName = `${"a".repeat(longestKey - `${issue.key}/-png`.length)}.png`;
    const upload = await page.request.post(`/api/v1/issues/${issue.key}/artifacts`, {
      headers: { Origin: dashboardOrigin },
      multipart: {
        file: {
          buffer: Buffer.from(ONE_PIXEL_PNG, "base64"),
          mimeType: "image/png",
          name: pictureName,
        },
        name: pictureName,
      },
    });
    expect(upload.status(), await upload.text()).toBeLessThan(300);
    const { id: pictureId, slug: pictureSlug } = ((await upload.json()) as ArtifactUploadResponse)
      .artifact;
    const design = await createIssueArtifact(issue.key, {
      content: "# Design\n\nThe long-named design.\n",
      name: `${"d".repeat(longestKey - `${issue.key}/-md`.length)}.md`,
    });
    const designSlug = design.artifact.slug;
    for (const slug of [pictureSlug, designSlug]) {
      expect(Buffer.byteLength(`${issue.key}/${slug}`)).toBe(longestKey);
    }
    const designTarget = `dispatch://${issue.key}/artifact/${designSlug}`;
    const path = `/issues/${issue.key}/artifacts/${designSlug}`;
    const unreferableSlug = "u".repeat(2048);
    const unreferableTarget = `dispatch://${issue.key}/artifact/${unreferableSlug}`;
    const bareUrl = `${dashboardOrigin}/issues/${issue.key}/artifacts/${unreferableSlug}`;
    const blockTarget = `dispatch://${issue.key}/spec#b-${"b".repeat(257)}`;
    const comment = await createComment(issue.key, {
      body: `![shot](dispatch://${issue.key}/artifact/${pictureSlug}@v1)\n\nSee [design](${designTarget}).\n\nBare: ${bareUrl}\n\nAngle: <${unreferableTarget}>\n\nSelf: [${unreferableTarget}](${unreferableTarget})\n\nBlock: <${blockTarget}>`,
    });

    await page.clock.install();
    await page.goto(`/issues/${issue.key}/conversation`);
    const thread = page.locator(`[data-turn="comment:${comment.id}"]`);
    await thread.getByRole("button", { name: "Expand thread" }).click();

    const src = versionPath({ id: pictureId });
    const shot = thread.getByRole("img", { name: "shot" });
    await expect(shot).toHaveAttribute("src", src);
    await expectDrawn(shot, src);

    const link = thread
      .locator("p", { hasText: "See" })
      .locator(`a[data-dispatch-href="${designTarget}"]`);
    await expect(link).toHaveAttribute("href", path);
    await expect(link).toHaveText("design");
    const bare = thread.locator("p", { hasText: "Bare:" }).getByRole("link");
    await expect(bare).toHaveAttribute("href", bareUrl);
    await expect(bare).toHaveText(bareUrl);
    await expect(bare).not.toHaveAttribute("data-dispatch-ref");
    for (const [label, words] of [
      ["Angle:", unreferableTarget],
      ["Self:", unreferableTarget],
      ["Block:", blockTarget],
    ] as const) {
      const paragraph = thread.locator("p", { hasText: label });
      await expect(paragraph).toHaveText(`${label} ${words}`);
      await expect(paragraph.getByRole("link")).toHaveCount(0);
      await expect(paragraph.locator("[data-dispatch-href],[data-dispatch-ref]")).toHaveCount(0);
      await page.mouse.move(0, 0);
      await page.clock.runFor(2 * REF_PREVIEW_CLOSE_DELAY_MS);
      await paragraph.hover();
      await page.clock.runFor(2 * REF_PREVIEW_OPEN_DELAY_MS);
      await expect(page.getByRole("tooltip")).toHaveCount(0);
    }
    await page.mouse.move(0, 0);
    await page.clock.runFor(2 * REF_PREVIEW_CLOSE_DELAY_MS);
    const lastLine = await link.evaluate((anchor) => {
      const box = anchor.getBoundingClientRect();
      const lines = [...anchor.getClientRects()].filter((line) => line.width > 0);
      const line = lines[lines.length - 1] ?? box;
      return { x: line.left + line.width / 2 - box.left, y: line.top + line.height / 2 - box.top };
    });
    await link.click({ position: lastLine });
    await expect(page).toHaveURL(path);
    await expect(documentEditor(page)).toContainText("The long-named design.");
  } finally {
    await alice.close();
  }
});

async function commentWithPicture() {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Full-size pictures" });
  const { artifact } = await uploadIssueFile(issue.key, {
    bytes: new Uint8Array(Buffer.from(ONE_PIXEL_PNG, "base64")),
    contentType: "image/png",
    name: "shot.png",
  });
  const comment = await createComment(issue.key, {
    body: `![shot.png](dispatch://${issue.key}/artifact/${artifact.slug}@v1)`,
    under: `dispatch://${issue.key}`,
  });
  const src = versionPath(artifact);
  return { comment, issue, src };
}

async function pictureInTheTree(page: Page) {
  const { comment, issue, src } = await commentWithPicture();
  await page.goto(`/issues/${issue.key}/conversation?conversation=tree`);
  const row = page.locator(`[data-tree-row="comment/${comment.id}"]`);
  const shot = row.getByRole("img", { name: "shot.png" });
  await expectDrawn(shot, src);
  return { row, shot, src };
}

// SLOW(>=2s): a picture is uploaded, and its comment's row is opened with the page's list of keys after it.
test("a picture open at full size keeps the focus and the page's keys from the page behind it, and Escape gives the focus back to the picture's link", async ({
  browser,
}) => {
  const { comment, issue, src } = await commentWithPicture();
  const alice = await asUser(browser, "alice");
  await withIssuePage(alice, "alice");
  try {
    const page = await alice.newPage();
    await gotoIssue(page, `/issues/${issue.key}/conversation?conversation=tree`);
    const shot = page
      .locator(`[data-tree-row="comment/${comment.id}"]`)
      .getByRole("img", { name: "shot.png" });
    await expectDrawn(shot, src);
    const keys = page.getByRole("dialog", { includeHidden: true, name: "Keyboard shortcuts" });

    await shot.click();
    const lightbox = await expectFullSize(page, "shot.png", src);
    await expect(lightbox).toHaveAttribute("aria-modal", "true");
    for (const key of [undefined, "Tab", "Tab", "Shift+Tab", "Shift+Tab"]) {
      if (key !== undefined) await page.keyboard.press(key);
      await expect
        .poll(
          () => lightbox.evaluate((dialog) => dialog.contains(document.activeElement)),
          `the focus is in the open picture after ${key ?? "the click"}`
        )
        .toBe(true);
    }
    await page.keyboard.press("?");
    await expect(keys).toHaveCount(0);
    await expect(lightbox).toBeVisible();

    await page.keyboard.press("Escape");
    await expect(lightbox).toHaveCount(0);
    await expect(shot.locator("xpath=ancestor::a[1]")).toBeFocused();
    await page.keyboard.press("?");
    await expect(keys).toBeVisible();
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): a picture is uploaded, and its comment's thread is opened.
test("Escape closes a picture that is open over a thread of the issue page, and leaves the thread open", async ({
  browser,
}) => {
  const { comment, issue, src } = await commentWithPicture();
  const alice = await asUser(browser, "alice");
  await withIssuePage(alice, "alice");
  try {
    const page = await alice.newPage();
    const thread = `/issues/${issue.key}/threads/${comment.id}`;
    await gotoIssue(page, thread);
    const shot = page.getByRole("img", { name: "shot.png" }).filter({ visible: true }).last();
    await expectDrawn(shot, src);

    await shot.click();
    const lightbox = await expectFullSize(page, "shot.png", src);
    await page.keyboard.press("Escape");
    await expect(lightbox).toHaveCount(0);
    await expect(shot.locator("xpath=ancestor::a[1]")).toBeFocused();
    await expect(page).toHaveURL(thread);
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): a picture is uploaded, and its comment's row is opened in the conversation tree.
test("a picture in the conversation tree opens at full size, and Escape gives the focus back to its link", async ({
  page,
}) => {
  const { shot, src } = await pictureInTheTree(page);

  await shot.click();
  const lightbox = await expectFullSize(page, "shot.png", src);
  await expect(lightbox).toHaveAttribute("aria-modal", "true");
  await page.keyboard.press("Escape");
  await expect(lightbox).toHaveCount(0);
  await expect(shot.locator("xpath=ancestor::a[1]")).toBeFocused();
});

// SLOW(>=2s): a picture is uploaded, and its comment's row is opened in the conversation tree.
test("a picture that cannot be drawn at full size says so above the page, which stands still, and opens at the next press", async ({
  page,
}) => {
  const { row, shot, src } = await pictureInTheTree(page);
  const link = shot.locator("xpath=ancestor::a[1]");
  const before = await row.boundingBox();
  await page.evaluate(() => {
    const make = document.createElement;
    document.createElement = (name: string, options?: ElementCreationOptions) => {
      if (name === "img") throw new Error("this window draws no picture");
      return make.call(document, name, options);
    };
  });

  await shot.click();
  const message = page
    .getByRole("alert")
    .filter({ hasText: "Something went wrong in the picture." });
  await expect(message).toBeInViewport({ ratio: 1 });
  await expect(link).toBeFocused();
  expect(await row.boundingBox()).toEqual(before);

  await serveNextBuild(page);
  await page.evaluate(() => window.dispatchEvent(new Event("focus")));
  await expect(updateBanner(page)).toBeVisible();
  await expect
    .poll(async () => {
      const [above, below] = await Promise.all(
        [message, updateBanner(page)].map((part) => part.boundingBox())
      );
      return (below?.y ?? 0) - ((above?.y ?? 0) + (above?.height ?? 0));
    }, "the message stands over the notice of a new version, with a gap")
    .toBeGreaterThan(0);

  await page.evaluate(() => Reflect.deleteProperty(document, "createElement"));
  await shot.click();
  const lightbox = await expectFullSize(page, "shot.png", src);
  await expect(message).toHaveCount(0);
  await page.keyboard.press("Escape");
  await expect(lightbox).toHaveCount(0);
  await expect(link).toBeFocused();
});
