/** @stack real the server stores each version, names its download and serves the live text */
import { readFile } from "node:fs/promises";

import { setLiveSessions } from "./agents";
import {
  createProject,
  createProjectDocument,
  editArtifact,
  getArtifactVersion,
  uploadAgentFile,
} from "./api";
import { documentEditor } from "./editor";
import { sessionIds } from "./session-ids";
import { expect, type Page, test } from "./test";
import { assertPageFits } from "./unclipped";

const RUNS = ["first run\n", "second run\n", "third run\n"];

async function press(page: Page, width: number, name: "Compare" | "Download"): Promise<void> {
  const header = page.getByTestId("artifact-header");
  if (width < 768) {
    await header.getByRole("button", { name: "More" }).click();
    await page.getByRole("menuitem", { name }).click();
    return;
  }
  await header.getByRole(name === "Download" ? "link" : "button", { exact: true, name }).click();
}

async function downloaded(page: Page, width: number): Promise<{ name: string; text: string }> {
  const saved = page.waitForEvent("download");
  await press(page, width, "Download");
  const download = await saved;
  return {
    name: download.suggestedFilename(),
    text: await readFile(await download.path(), "utf8"),
  };
}

async function pick(page: Page, menu: string, version: string): Promise<void> {
  await page.getByRole("button", { name: new RegExp(`^${menu}(?: |$)`, "u") }).click();
  await page.getByLabel("Search versions").fill(version);
  await page.getByRole("option", { name: new RegExp(`^${version}(?: — |, |$)`, "u") }).click();
}

// SLOW(>=2s): three file pages and two document pages are opened at each of the two widths.
test("an agent's file and a project's document open one page, which downloads the version it shows and compares two chosen ones, at 1440 and 390 px @webkit", async ({
  page,
}, testInfo) => {
  await createProject({ key: "CORE", name: "Core" });
  const session = { session_id: sessionIds.planner, title: "Planner" };
  await setLiveSessions([session]);
  for (const run of RUNS) {
    await uploadAgentFile(session.session_id, {
      bytes: new Uint8Array(Buffer.from(run)),
      contentType: "text/plain",
      name: "trial-runs.txt",
    });
  }
  const { artifact } = await createProjectDocument("CORE", {
    content: "# Words\n\nA cart holds goods.\n",
    name: "words.md",
  });
  for (const [find, word] of [
    ["goods", "orders"],
    ["orders", "parcels"],
  ]) {
    await editArtifact(
      artifact.id,
      { ops: [{ find: `holds ${find}`, op: "replace", with: `holds ${word}` }], summary: word },
      { as: "agent" }
    );
  }
  const file = `/agents/${session.session_id}/artifacts/trial-runs-txt`;
  const document = `/projects/CORE/documents/${artifact.slug}`;
  const header = page.getByTestId("artifact-header");
  const changes = page.getByTestId("change-view");

  for (const width of [1440, 390]) {
    await test.step(`${width} px`, async () => {
      await page.setViewportSize({ height: 900, width });

      await page.goto(file);
      await expect(header.getByRole("heading", { name: "trial-runs.txt" })).toBeVisible();
      await expect(header.getByRole("link", { name: "Planner" })).toBeVisible();
      await expect(header).toContainText("Version 3 uploaded");
      await expect(page.getByText("third run")).toBeVisible();

      await page.goto(`${file}?v=2`);
      await expect(header).toContainText("Version 2 uploaded");
      await expect(page.getByText("second run")).toBeVisible();
      await expect(page.getByText("third run")).toHaveCount(0);
      expect(await downloaded(page, width)).toEqual({ name: "trial-runs-v2.txt", text: RUNS[1] });

      await press(page, width, "Compare");
      await pick(page, "Compare trial-runs.txt from", "Version 1");
      await pick(page, "Compare trial-runs.txt to", "Version 2");
      const files = page.getByRole("region", { name: "Blob version comparison" });
      await expect(files).toContainText("From · Version 1");
      await expect(files).toContainText("To · Version 2");
      await assertPageFits(page);
      await page.screenshot({ path: testInfo.outputPath(`agent-file-compared-${width}.png`) });

      await page.goto(document);
      await expect(documentEditor(page)).toContainText("A cart holds parcels.");
      await press(page, width, "Compare");
      await pick(page, "Compare words.md from", "Version 1");
      await expect(changes.locator("del")).toHaveText("goods");
      await expect(changes.locator("ins")).toHaveText("parcels");
      await pick(page, "Compare words.md to", "Version 2");
      await expect(changes.locator("ins")).toHaveText("orders");
      await assertPageFits(page);
      await page.screenshot({ path: testInfo.outputPath(`document-compared-${width}.png`) });

      await page.goto(`${document}?version=2`);
      await expect(page.getByTestId("version-view")).toContainText("A cart holds orders.");
      const second = await getArtifactVersion(artifact.id, 2);
      expect(await downloaded(page, width)).toEqual({
        name: "words-v2.md",
        text: "markdown" in second ? second.markdown : "",
      });
    });
  }
});
