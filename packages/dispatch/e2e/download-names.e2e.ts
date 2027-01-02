/** @stack real the server computes each download's Content-Disposition, the name the browser saves,
 *  and its Cache-Control; the rows write a version and then download again, since an older
 *  version's name changes only once a newer one is written */
import { readFile } from "node:fs/promises";

import type { ArtifactUploadResponse } from "@legion/contracts";
import { setLiveSessions } from "./agents";
import {
  createIssue,
  createIssueArtifact,
  createMessage,
  createProject,
  dashboardOrigin,
  editArtifact,
  getArtifactVersion,
} from "./api";
import { connectedDot, documentEditor } from "./editor";
import { rowMenuItem } from "./filters";
import { ONE_PIXEL_PNG } from "./one-pixel-png";
import { expandedComment } from "./reference-surfaces";
import { sessionIds } from "./session-ids";
import { expect, type Locator, type Page, test } from "./test";
import { asUser } from "./users";

interface UploadFile {
  buffer: Buffer;
  mimeType: string;
  name: string;
}

function pdf(name: string, text: string): UploadFile {
  return { buffer: Buffer.from(`%PDF-1.4\n% ${text}\n`), mimeType: "application/pdf", name };
}

async function upload(
  page: Page,
  path: string,
  file: UploadFile
): Promise<ArtifactUploadResponse["artifact"]> {
  const answer = await page.request.post(path, {
    headers: { Origin: dashboardOrigin },
    multipart: { file, name: file.name },
  });
  expect(answer.status(), await answer.text()).toBeLessThan(300);
  return ((await answer.json()) as ArtifactUploadResponse).artifact;
}

async function uploadOnTab(page: Page, file: UploadFile): Promise<void> {
  await page.getByLabel("Upload artifact").setInputFiles(file);
  await page.getByRole("button", { exact: true, name: "Upload" }).click();
}

async function saveFrom(page: Page, link: Locator) {
  const saved = page.waitForEvent("download");
  await link.click();
  return saved;
}

function versionAddress(id: string, number: number, download = false): string {
  return `/api/v2/artifacts/${id}/versions/${number}${download ? "?download=true" : ""}`;
}

async function openArtifactsTab(page: Page, issueKey: string): Promise<void> {
  await page.goto(`/issues/${issueKey}`);
  await page.getByRole("tab", { name: "Artifacts" }).click();
}

// SLOW(>=2s): a cold load of the issue and its Artifacts tab, then the artifact's page and its
test("each Download version link names the download address and each picture the version address @webkit @firefox", async ({
  page,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Download addresses" });
  const picture = {
    buffer: Buffer.from(ONE_PIXEL_PNG, "base64"),
    mimeType: "image/png",
    name: "diagram.png",
  };
  const diagram = await upload(page, `/api/v1/issues/${issue.key}/artifacts`, picture);
  await upload(page, `/api/v1/issues/${issue.key}/artifacts`, picture);

  await openArtifactsTab(page, issue.key);
  const row = page.getByTestId("artifact-diagram-png");
  await expect(row).toContainText("2 versions");
  await expect(await rowMenuItem(row, "Download version 2")).toHaveAttribute(
    "href",
    versionAddress(diagram.id, 2, true)
  );
  await page.keyboard.press("Escape");
  await expect(row.getByRole("img", { name: "diagram.png version 2" })).toHaveAttribute(
    "src",
    versionAddress(diagram.id, 2)
  );

  await row.getByRole("link", { name: "diagram.png" }).click();
  await expect(page).toHaveURL(`/issues/${issue.key}/artifacts/diagram-png`);
  const shown = page.getByRole("region", { exact: true, name: "diagram.png version 2" });
  await expect(shown.getByRole("img", { name: "diagram.png version 2" })).toHaveAttribute(
    "src",
    versionAddress(diagram.id, 2)
  );
  await expect(shown.getByRole("link", { name: "Download version 2" })).toHaveAttribute(
    "href",
    versionAddress(diagram.id, 2, true)
  );
  const versions = page.getByRole("region", { exact: true, name: "Versions for diagram.png" });
  await versions.getByRole("button", { name: "Show all versions" }).click();
  for (const number of [1, 2]) {
    await expect(
      versions.getByRole("link", { name: `Download version ${number}` })
    ).toHaveAttribute("href", versionAddress(diagram.id, number, true));
  }
});

// SLOW(>=2s): two uploads through the tab, each written and listed, and four downloads the
test("a file saves under its own name, and its older version under its number once a newer one exists @webkit @firefox", async ({
  page,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Report downloads" });
  await openArtifactsTab(page, issue.key);
  const row = page.getByTestId("artifact-report-pdf");

  await uploadOnTab(page, pdf("report.pdf", "first draft"));
  await expect(row).toContainText("1 version");
  const first = await saveFrom(page, await rowMenuItem(row, "Download version 1"));
  expect(first.suggestedFilename()).toBe("report.pdf");

  await uploadOnTab(page, pdf("report.pdf", "second draft"));
  await expect(row).toContainText("2 versions");
  await row.getByRole("link", { name: "report.pdf" }).click();
  await expect(page).toHaveURL(`/issues/${issue.key}/artifacts/report-pdf`);
  const shown = page.getByRole("region", { exact: true, name: "report.pdf version 2" });
  const current = await saveFrom(page, shown.getByRole("link", { name: "Download version 2" }));
  expect(current.suggestedFilename()).toBe("report.pdf");

  const versions = page.getByRole("region", { exact: true, name: "Versions for report.pdf" });
  await versions.getByRole("button", { name: "Show all versions" }).click();
  const older = await saveFrom(page, versions.getByRole("link", { name: "Download version 1" }));
  expect(older.url()).toBe(first.url());
  expect(older.suggestedFilename()).toBe("report-v1.pdf");
  const newest = await saveFrom(page, versions.getByRole("link", { name: "Download version 2" }));
  expect(newest.suggestedFilename()).toBe("report.pdf");
});

// SLOW(>=2s): a cold load of the issue and its Artifacts tab, an upload through it, and the
test("a file whose name holds spaces and a character outside ASCII saves under that name @webkit @firefox", async ({
  page,
  browserName,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Accented downloads" });
  await openArtifactsTab(page, issue.key);

  const name = "Q3 final résumé.pdf";
  await uploadOnTab(page, pdf(name, "the quarter"));
  const row = page
    .getByRole("listitem")
    .filter({ has: page.getByRole("link", { exact: true, name }) });
  const saved = await saveFrom(page, await rowMenuItem(row, "Download version 1"));
  const expected = browserName === "webkit" ? "Q3_final_résumé.pdf" : name;
  expect(saved.suggestedFilename()).toBe(expected);
});

// SLOW(>=2s): a cold load of the issue and its Artifacts tab, and a download the browser saves
test("the spec saves as spec.md holding its Markdown @webkit @firefox", async ({ page }) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({
    project: "CORE",
    spec: "# Launch plan\n\nEvery download keeps its own name.\n",
    title: "Spec download",
  });
  await openArtifactsTab(page, issue.key);

  const row = page.getByTestId("artifact-spec");
  const saved = await saveFrom(page, await rowMenuItem(row, "Download version 1"));
  expect(saved.suggestedFilename()).toBe("spec.md");
  const spec = await getArtifactVersion(issue.primary_artifact_id, 1);
  expect(spec.markdown).toContain("Every download keeps its own name.");
  expect(await readFile(await saved.path(), "utf8")).toBe(spec.markdown);
});

// SLOW(>=2s): the signed-in reader opens the stored message and downloads the same Markdown from Artifacts
test("saved date links keep their day and written instant when copied or exported", async ({
  browser,
}) => {
  const day = "2026-03-08";
  const instant = "2026-03-08T03:30:00-04:00";
  const markdown = `Calendar day: [${day}](dispatch-time:${day})\n\nTimed handoff: [${instant}](dispatch-time:${instant})\n`;
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", spec: markdown, title: "Handoff dates" });
  const message = await createMessage(issue.key, { body: markdown });
  const readers = [
    { timezoneId: "America/Los_Angeles", time: "3/7/2026, 11:30:00 PM PST" },
    { timezoneId: "Asia/Tokyo", time: "3/8/2026, 4:30:00 PM GMT+9" },
  ];
  for (const { timezoneId, time } of readers) {
    const reader = await asUser(browser, "alice", { locale: "en-US", timezoneId });
    try {
      await reader.grantPermissions(["clipboard-read", "clipboard-write"]);
      const page = await reader.newPage();
      await page.goto(`/issues/${issue.key}/conversation`);
      const body = (await expandedComment(page, message.id)).locator(".dispatch-markdown");
      await expect(body.getByText(`Calendar day: ${day}`, { exact: true })).toBeVisible();
      await expect(body.locator("time")).toHaveAttribute("datetime", instant);
      await expect(body.locator("time")).toHaveText(time);
      await expect(body.locator("time")).toHaveAttribute("title", time);
      await expect(body.getByRole("link")).toHaveCount(0);

      await body.evaluate((element) => {
        const selection = document.getSelection();
        if (selection === null) throw new Error("Could not select the saved dates.");
        const range = document.createRange();
        range.selectNodeContents(element);
        selection.removeAllRanges();
        selection.addRange(range);
      });
      await page.keyboard.press("ControlOrMeta+C");
      const copy = await page.evaluate(async () => {
        const [item] = await navigator.clipboard.read();
        const html = item === undefined ? "" : await (await item.getType("text/html")).text();
        const rich = new DOMParser().parseFromString(html, "text/html").querySelector("time");
        return { plain: await navigator.clipboard.readText(), rich: rich?.textContent };
      });
      expect(copy.plain).toContain(`Calendar day: ${day}`);
      expect(copy.plain).toContain(`Timed handoff: ${instant}`);
      expect(copy.plain).not.toContain("dispatch-time:");
      expect(copy.rich).toBe(instant);

      await openArtifactsTab(page, issue.key);
      const saved = await saveFrom(
        page,
        page.getByTestId("artifact-spec").getByRole("link", { name: "Download version 1" })
      );
      expect(await readFile(await saved.path(), "utf8")).toBe(markdown);
    } finally {
      await reader.close();
    }
  }
});

// SLOW(>=2s): a cold load of a document's page, whose live editor connects before the version
test("an older version of a document saves with its number and its own Markdown @webkit @firefox", async ({
  page,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Notes download" });
  const notes = await createIssueArtifact(issue.key, {
    content: "# Review notes\n\nThe ledger keeps three leases.\n",
    name: "notes.md",
  });
  await editArtifact(
    notes.artifact.id,
    {
      ops: [
        {
          find: "The ledger keeps three leases.",
          op: "replace",
          with: "The ledger keeps seven leases.",
        },
      ],
      summary: "Seven leases",
    },
    { as: "agent" }
  );

  await page.goto(`/issues/${issue.key}/artifacts/notes-md`);
  await expect(documentEditor(page)).toContainText("The ledger keeps seven leases.");
  await expect(connectedDot(page)).toHaveText("connected");
  const versions = page.getByRole("region", { exact: true, name: "Versions for notes.md" });
  await versions.getByRole("button", { name: "Show all versions" }).click();
  await expect(versions.getByRole("button", { name: "Show named versions" })).toBeVisible();
  const saved = await saveFrom(page, versions.getByRole("link", { name: "Download version 1" }));
  expect(saved.suggestedFilename()).toBe("notes-v1.md");
  const first = await getArtifactVersion(notes.artifact.id, 1);
  expect(first.markdown).toContain("three leases");
  expect(await readFile(await saved.path(), "utf8")).toBe(first.markdown);
});

// SLOW(>=2s): three cold page loads, a project's file and a conversation's two versions, and the three
test("a project's file and a conversation's file save under their own names, an older version with its number @webkit @firefox", async ({
  page,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const brief = await upload(page, "/api/v1/projects/CORE/artifacts", pdf("brief.pdf", "brief"));
  await page.goto(`/projects/CORE/documents/${brief.slug}`);
  const downloadLink = page.getByTestId("artifact-header").getByRole("link", { name: "Download" });
  const projectFile = await saveFrom(page, downloadLink);
  expect(projectFile.suggestedFilename()).toBe("brief.pdf");

  const planner = { session_id: sessionIds.planner, title: "Planner" };
  await setLiveSessions([planner]);
  const conversation = `/api/v1/agents/${planner.session_id}/artifacts`;
  const trace = await upload(page, conversation, pdf("trace.pdf", "first run"));
  await upload(page, conversation, pdf("trace.pdf", "second run"));
  await page.goto(`/agents/${planner.session_id}/artifacts/${trace.slug}`);
  await expect(page.getByRole("region", { name: "trace.pdf version 2" })).toBeVisible();
  const current = await saveFrom(page, downloadLink);
  expect(current.suggestedFilename()).toBe("trace.pdf");
  await page.goto(`/agents/${planner.session_id}/artifacts/${trace.slug}?v=1`);
  await expect(page.getByRole("region", { name: "trace.pdf version 1" })).toBeVisible();
  const older = await saveFrom(page, downloadLink);
  expect(older.suggestedFilename()).toBe("trace-v1.pdf");
});
