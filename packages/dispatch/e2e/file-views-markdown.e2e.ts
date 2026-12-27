/** @stack real: Markdown uploads use the file viewer and its bounded fallback. */
import { setTimeout as sleep } from "node:timers/promises";

import type { ArtifactUploadResponse } from "../web/src/api/types";

import { setLiveSessions } from "./agents";
import {
  createIssue,
  createProject,
  dashboardOrigin,
  uploadAgentFile,
  uploadIssueFile,
} from "./api";
import { filePage, fixtureText, versionPath } from "./file-kinds";
import { sessionIds } from "./session-ids";
import { expect, test } from "./test";
import { withAlice } from "./users";

// SLOW(>=2s): opens the file page and observes the raw-HTML control.
test("a Markdown file formats and keeps raw HTML inert", async ({ browser }) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Markdown upload" });
  const file = await uploadIssueFile(issue.key, {
    name: "notes.md",
    contentType: "text/plain",
    bytes: new TextEncoder().encode(
      `${fixtureText("notes.md")}\n\n<!-- block file comment -->\n\nBefore <!-- inline file comment --> after.\n`
    ),
  });
  await withAlice(browser, async (page) => {
    await page.goto(filePage(issue.key, file.artifact.slug));
    const control = await page.context().newPage();
    try {
      await control.goto("/");
      await control.evaluate(() => {
        const scratch = document.createElement("div");
        scratch.append(
          document
            .createRange()
            .createContextualFragment(
              "<script>window.mdProbe = 1</script><img src=x onerror='window.mdProbe = 2'>"
            )
        );
        document.body.append(scratch);
      });
      await expect.poll(() => control.evaluate(() => Reflect.get(window, "mdProbe"))).toBe(2);
    } finally {
      await control.close();
    }
    const view = page.getByRole("region", { name: "notes.md version 1" });
    await expect(view.getByRole("heading", { name: "Notes fixture" })).toBeVisible();
    await expect(view.getByRole("listitem")).toHaveText(["one", "two"]);
    await expect(view.getByRole("cell", { name: "0.25" })).toBeVisible();
    await expect(view.getByRole("link", { name: "synthetic link" })).toHaveAttribute(
      "href",
      "https://example.invalid/"
    );
    await expect(view.getByText("CORE-123 remains text.", { exact: true })).toBeVisible();
    await expect(view.getByRole("link", { name: "CORE-123" })).toHaveCount(0);
    await expect(
      view.getByText("<script>window.mdProbe = 1</script>", { exact: false })
    ).toBeVisible();
    await expect(
      view.getByText("<img src=x onerror='window.mdProbe = 2'>", { exact: false })
    ).toBeVisible();
    await expect(view.getByText("<!-- block file comment -->", { exact: true })).toBeVisible();
    await expect(view.getByText("<!-- inline file comment -->", { exact: true })).toBeVisible();
    await expect(view.locator("p", { hasText: /^Before /u })).toHaveText(
      /^Before <!-- inline file comment --> after\.$/u
    );
    await expect(view.locator("script, img")).toHaveCount(0);
    await sleep(1_000);
    expect(await page.evaluate(() => Reflect.get(window, "mdProbe"))).toBeUndefined();
  });
});

// SLOW(>=2s): uploads both sides of the one-MiB boundary and switches versions.
test("Markdown formatting stops just above one MiB", async ({ browser }) => {
  test.setTimeout(120_000);
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Markdown bounds" });
  const encoder = new TextEncoder();
  const formattedTail = " formatted tail β";
  const formattedHeading = "# Bound marker\n\n";
  const formattedBody =
    "x".repeat(1_048_576 - encoder.encode(formattedHeading + formattedTail).length) + formattedTail;
  const overHeading = "# Text version\n\n";
  const overTail = "\r\nText tail é.\r\n";
  const overSource =
    overHeading + "x".repeat(1_048_577 - encoder.encode(overHeading + overTail).length) + overTail;
  const first = await uploadIssueFile(issue.key, {
    name: "bound.md",
    contentType: "text/plain",
    bytes: encoder.encode(formattedHeading + formattedBody),
  });
  await uploadIssueFile(issue.key, {
    name: "bound.md",
    contentType: "text/plain",
    bytes: encoder.encode(overSource),
  });
  await withAlice(browser, async (page) => {
    await page.goto(filePage(issue.key, first.artifact.slug));
    const overView = page.getByRole("region", { name: "bound.md version 2" });
    await expect(
      overView.getByText(
        "This Markdown file is 1,048,577 bytes. Dispatch formats Markdown files up to 1,048,576 bytes, so it shows the text.",
        { exact: true }
      )
    ).toBeVisible();
    const preview = overView.locator("pre");
    await expect(preview).toBeVisible();
    expect(
      (await preview.textContent()) === overSource,
      "the text preview keeps the whole uploaded file, including its final line endings"
    ).toBe(true);
    await expect(overView.getByRole("heading", { name: "Bound marker" })).toHaveCount(0);

    await page.getByLabel("Version", { exact: true }).click();
    await page.getByRole("option", { name: /^Version 1(?: — |$)/u }).click();
    const atView = page.getByRole("region", { name: "bound.md version 1" });
    await expect(atView.getByRole("heading", { name: "Bound marker" })).toBeVisible();
    const paragraph = atView.locator("[data-file-view-drawn] .dispatch-markdown > p");
    await expect(paragraph).toBeVisible();
    expect(
      (await paragraph.textContent()) === formattedBody,
      "the formatted paragraph keeps the whole body, including its tail"
    ).toBe(true);
    await expect(atView.locator("pre")).toHaveCount(0);
    await expect(atView.getByText("Text tail é.", { exact: false })).toHaveCount(0);
  });
});

// SLOW(>=2s): uploads rejected Markdown previews and opens each error state.
test("Markdown fallback reports why text is unavailable", async ({ browser }) => {
  test.setTimeout(120_000);
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Unavailable Markdown previews" });
  const refused = await uploadIssueFile(issue.key, {
    name: "too-large.md",
    contentType: "text/plain",
    bytes: new Uint8Array(5_242_881).fill(0x78),
  });
  const bytes = new Uint8Array(1_048_577).fill(0x78);
  bytes[bytes.length - 1] = 0xe9;
  const invalid = await uploadIssueFile(issue.key, {
    name: "invalid.md",
    contentType: "text/plain",
    bytes,
  });

  await withAlice(browser, async (page) => {
    await page.goto(filePage(issue.key, refused.artifact.slug));
    const tooLarge = page.getByRole("region", { name: "too-large.md version 1" });
    await expect(
      tooLarge.getByText(
        "This file is 5,242,881 bytes. Dispatch shows text files up to 5,242,880 bytes.",
        { exact: true }
      )
    ).toBeVisible();
    await expect.soft(tooLarge.getByText(/so it shows the text\./u)).toHaveCount(0);
    await expect(tooLarge.locator("pre")).toHaveCount(0);

    await page.goto(filePage(issue.key, invalid.artifact.slug));
    const unreadable = page.getByRole("region", { name: "invalid.md version 1" });
    await expect(unreadable.getByText("This file is not UTF-8 text.", { exact: true })).toBeVisible();
    await expect.soft(unreadable.getByText(/so it shows the text\./u)).toHaveCount(0);
    await expect(unreadable.locator("pre")).toHaveCount(0);
  });

  await withAlice(browser, async (page) => {
    const { id, slug } = invalid.artifact;
    const path = versionPath({ id, name: "invalid.md", slug });
    await page.route(`**${path}`, (route) =>
      route.fulfill({ status: 404, json: { error: "version is unavailable" } })
    );
    await page.goto(filePage(issue.key, slug));
    const missing = page.getByRole("region", { name: "invalid.md version 1" });
    await expect(
      missing.getByText("Dispatch could not read this file (404).", { exact: true })
    ).toBeVisible();
    await expect.soft(missing.getByText(/so it shows the text\./u)).toHaveCount(0);
    await expect(missing.locator("pre")).toHaveCount(0);
  });
});

// SLOW(>=2s): opens a long file and checks formatting near both ends.
test("a long Markdown file preserves its paragraphs and reference links", async ({ browser }) => {
  test.setTimeout(180_000);
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Long Markdown formatting" });
  const filler = `${"word ".repeat(1_000).trim()}\n`;
  const head = `# Long notes\n\nA [home page][home] and *emphasis* and \`inline code\`.\n\n${filler}\n`;
  const middle = `${filler}\n`.repeat(12);
  const tail = [
    "## Across the boundary\n",
    "A soft\nwrapped\nparagraph with *emphasis across\nthe lines* and `inline\ncode`.\n",
    "<b>raw html stays text</b>\n",
    "- list one\n\n- list two\n",
    "[home]: https://example.invalid/home\n",
    "## The end marker\n",
  ].join("\n");
  const file = await uploadIssueFile(issue.key, {
    name: "long.md",
    contentType: "text/plain",
    bytes: new TextEncoder().encode(`${head}${middle}${tail}`),
  });
  await withAlice(browser, async (page) => {
    await page.goto(filePage(issue.key, file.artifact.slug));
    const view = page.getByRole("region", { name: "long.md version 1" });
    await expect(view.getByRole("heading", { name: "Long notes" })).toBeVisible();
    const opening = view.locator("p", { hasText: /^A home page /u });
    await expect(opening).toHaveText(/^A home page and emphasis and inline code\.$/u);
    await expect(opening.getByRole("link", { name: "home page" })).toHaveAttribute(
      "href",
      "https://example.invalid/home"
    );
    await expect(opening.locator("em")).toHaveText([/^emphasis$/u]);
    await expect(opening.locator("code")).toHaveText([/^inline code$/u]);
    const end = view.getByRole("heading", { name: "The end marker" });
    await expect.poll(async () => {
      await page.keyboard.press("End");
      await page.mouse.wheel(0, 20_000);
      return end.count();
    }).toBeGreaterThan(0);
    await expect(end).toBeVisible();
    const boundary = view.getByRole("heading", { name: "Across the boundary" });
    await expect(boundary).toBeVisible();
    await expect(view.getByText("<b>raw html stays text</b>", { exact: true })).toBeVisible();
    await expect(view.locator("b")).toHaveCount(0);
    const paragraph = view.locator("p", { hasText: /^A soft /u });
    await expect(paragraph).toHaveText(
      /^A soft wrapped paragraph with emphasis across the lines and inline\ncode\.$/u
    );
    await expect(paragraph.locator("em")).toHaveText([/^emphasis across the lines$/u]);
    await expect(paragraph.locator("code")).toHaveText([/^inline\ncode$/u]);
    await expect(paragraph.locator("code")).toHaveText(/^inline code$/u, { useInnerText: true });
    await expect(view.locator("code")).toHaveCount(2);
    await expect(view.getByRole("listitem")).toHaveText(["list one", "list two"]);
    await expect(
      view.getByText("[home]: https://example.invalid/home", { exact: true })
    ).toHaveCount(0);
  });
});

// SLOW(>=2s): opens synthetic project and conversation uploads.
test("project and conversation Markdown files are formatted", async ({ browser }) => {
  const session = sessionIds.planner;
  await setLiveSessions([{ session_id: session, title: "Planner" }]);
  await createProject({ key: "CORE", name: "Core" });
  const uploaded = await uploadAgentFile(session, {
    name: "notes.md",
    contentType: "text/plain",
    bytes: new TextEncoder().encode(fixtureText("notes.md")),
  });
  await withAlice(browser, async (page) => {
    await page.goto(`/agents/${session}/artifacts/${uploaded.artifact.slug}`);
    const view = page.getByRole("region", { name: "notes.md version 1" });
    await expect(view.getByRole("heading", { name: "Notes fixture" })).toBeVisible();
    const projectUpload = await page.request.post("/api/v1/projects/CORE/artifacts", {
      headers: { Origin: dashboardOrigin },
      multipart: {
        name: "notes.md",
        file: {
          name: "notes.md",
          mimeType: "text/plain",
          buffer: Buffer.from(fixtureText("notes.md")),
        },
      },
    });
    expect(projectUpload.status()).toBe(201);
    const projectFile = ((await projectUpload.json()) as ArtifactUploadResponse).artifact;
    await page.goto(`/projects/CORE/documents/${projectFile.slug}`);
    await expect(
      page
        .getByRole("region", { name: "notes.md version 1" })
        .getByRole("heading", { name: "Notes fixture" })
    ).toBeVisible();
  });
});
