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
} from "./api";
import { documentEditor, openSpec, pickVersion, typeAtEnd } from "./editor";
import { ONE_PIXEL_PNG } from "./one-pixel-png";
import { pastePicture } from "./sends";
import { sessionIds } from "./session-ids";
import { expect, type Locator, type Page, type Response, test } from "./test";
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
    await expectSucceeded(uploaded);
    const syntax = `![shot.png](dispatch://${issue.key}/artifact/shot-png@v1)`;
    await expect(field).toHaveValue(`The broken layout: ${syntax}`);

    const sent = posted(page, `/api/v1/issues/${issue.key}/comments`);
    await field.press("Control+Enter");
    expect((await expectSucceeded(sent)).request().postDataJSON()).toMatchObject({
      body: `The broken layout: ${syntax}`,
    });

    const link = page
      .locator("#issue-conversation-panel")
      .getByRole("link", { name: "shot.png" })
      .filter({ has: page.locator("img") });
    await expect(link).toHaveAttribute("href", `/issues/${issue.key}/artifacts/shot-png?v=1`);
    await expectDrawn(
      link.locator("img"),
      `/api/v1/issues/${issue.key}/artifacts/shot-png/versions/1`
    );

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
    await expectSucceeded(uploaded);
    const syntax = `![screen.png](dispatch://${issue.key}/artifact/screen-png@v1)`;
    await expect(answer).toHaveValue(syntax);

    const answered = posted(page, `/api/v1/asks/${ask.id}/answer`);
    await card.getByRole("button", { exact: true, name: "Answer" }).click();
    expect((await expectSucceeded(answered)).request().postDataJSON()).toMatchObject({
      text: syntax,
    });

    await page.goto(`/issues/${issue.key}/conversation`);
    const picture = page
      .locator("#issue-conversation-panel")
      .getByRole("img", { name: "screen.png" });
    await expectDrawn(picture, `/api/v1/issues/${issue.key}/artifacts/screen-png/versions/1`);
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
    await expectSucceeded(uploaded);
    const syntax = `![shot.png](dispatch://agent/${planner.session_id}/artifact/shot-png@v1)`;
    await expect(field).toHaveValue(syntax);

    const sent = posted(page, `/api/v1/agents/${planner.session_id}/messages`);
    await field.press("Control+Enter");
    expect((await expectSucceeded(sent)).request().postDataJSON()).toMatchObject({ body: syntax });

    const conversation = row.getByRole("list", { name: "Conversation with Planner" });
    const picture = conversation.getByRole("img", { name: "shot.png" });
    await expectDrawn(
      picture,
      `/api/v1/agents/${planner.session_id}/artifacts/shot-png/versions/1`
    );

    await picture.click();
    const lightbox = await expectFullSize(
      page,
      "shot.png",
      `/api/v1/agents/${planner.session_id}/artifacts/shot-png/versions/1`
    );
    await lightbox.click();
    await expect(lightbox).toHaveCount(0);
    await expect(page).not.toHaveURL(/\/artifacts\//);

    const pagePath = await picture.locator("xpath=ancestor::a[1]").getAttribute("href");
    expect(pagePath).toBe(`/agents/${planner.session_id}/artifacts/shot-png?v=1`);
    await page.goto(pagePath ?? "");
    await expect(page.getByRole("heading", { name: "shot.png" })).toBeVisible();
    await expect(page.getByRole("img", { name: "shot.png version 1" })).toBeVisible();
    await expect(page.getByRole("region", { name: "Versions for shot.png" })).toBeVisible();
    await expect(page.getByRole("link", { name: "Download version 1" }).first()).toBeVisible();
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
  const src = `/api/v1/issues/${issue.key}/artifacts/shot-png/versions/1`;
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.goto(`/issues/${issue.key}/conversation`);
    const field = page
      .getByRole("form", { name: "Comment composer" })
      .getByRole("textbox", { name: "Comment" });
    const uploaded = posted(page, `/api/v1/issues/${issue.key}/artifacts`);
    await pastePicture(field, "shot.png");
    await expectSucceeded(uploaded);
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

test("a long-named picture in a comment draws, its link to a long-named document opens it, and the bare page URL stays a plain link", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Long names" });
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    const pictureName = `${"a".repeat(2600)}.png`;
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
    const pictureSlug = ((await upload.json()) as ArtifactUploadResponse).artifact.slug;
    const design = await createIssueArtifact(issue.key, {
      content: "# Design\n\nThe long-named design.\n",
      name: `${"design ".repeat(372)}.md`,
    });
    const designSlug = design.artifact.slug;
    for (const slug of [pictureSlug, designSlug]) {
      const keyBytes = Buffer.byteLength(`${issue.key}/${slug}`);
      expect(keyBytes).toBeGreaterThan(2048);
      expect(keyBytes).toBeLessThanOrEqual(2692);
    }
    const designTarget = `dispatch://${issue.key}/artifact/${designSlug}`;
    const path = `/issues/${issue.key}/artifacts/${designSlug}`;
    const bareUrl = `${dashboardOrigin}${path}`;
    const blockTarget = `dispatch://${issue.key}/spec#b-${"b".repeat(257)}`;
    const comment = await createComment(issue.key, {
      body: `![shot](dispatch://${issue.key}/artifact/${pictureSlug}@v1)\n\nSee [design](${designTarget}).\n\nBare: ${bareUrl}\n\nAngle: <${designTarget}>\n\nSelf: [${designTarget}](${designTarget})\n\nBlock: <${blockTarget}>`,
    });

    await page.clock.install();
    await page.goto(`/issues/${issue.key}/conversation`);
    const thread = page.locator(`[data-turn="comment:${comment.id}"]`);
    await thread.getByRole("button", { name: "Expand thread" }).click();

    const src = `/api/v1/issues/${issue.key}/artifacts/${pictureSlug}/versions/1`;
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
      ["Angle:", designTarget],
      ["Self:", designTarget],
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

test("a picture open at full size keeps the page's keys from the page behind it, and Escape closes it and gives the focus back to its link", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Full-size pictures" });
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
    const slug = ((await upload.json()) as ArtifactUploadResponse).artifact.slug;
    const comment = await createComment(issue.key, {
      body: `![shot.png](dispatch://${issue.key}/artifact/${slug}@v1)`,
    });

    await page.goto(`/issues/${issue.key}/conversation`);
    const src = `/api/v1/issues/${issue.key}/artifacts/${slug}/versions/1`;
    const thread = page.locator(`[data-turn="comment:${comment.id}"]`);
    await thread.getByRole("button", { name: "Expand thread" }).click();
    const shot = thread.getByRole("img", { name: "shot.png" });
    await expectDrawn(shot, src);
    const keys = page.getByRole("dialog", { includeHidden: true, name: "Keyboard shortcuts" });

    await shot.click();
    const lightbox = await expectFullSize(page, "shot.png", src);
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
