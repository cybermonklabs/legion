/** @stack real a file reaches the server from the upload area, and the private switch saves there */
import { createProject } from "./api";
import { readPresses } from "./press-areas";
import { expect, type Locator, test } from "./test";
import { asUser } from "./users";

const WIDTHS = [1280, 390] as const;

async function expectOneClearPress(control: Locator, width: number) {
  await expect(control).toHaveCount(1);
  const [read] = await readPresses(control);
  if (read === undefined) throw new Error("the control is not drawn");
  const { face, faults, name, press } = read;
  const size = `"${name}", ${face.width}x${face.height} px at ${width} px`;
  expect(Math.min(press.height, press.width), `the press of ${size}`).toBeGreaterThanOrEqual(44);
  expect(faults, `what the press of ${size} lies over`).toEqual([]);
}

for (const width of WIDTHS) {
  // SLOW(>=2s): three uploads, each listed once the server has it.
  test(`by touch at ${width} px, Choose file and the area around it each open one file chooser, and a dropped file uploads`, async ({
    browser,
  }) => {
    await createProject({ key: "CORE", name: "Core" });
    const context = await asUser(browser, "alice", {
      hasTouch: true,
      viewport: { height: 900, width },
    });
    try {
      const page = await context.newPage();
      await page.goto("/projects/CORE/documents");
      const choose = page.getByRole("button", { exact: true, name: "Choose file" });
      const words = page.getByText("Drop a file here, or choose one to upload.");
      await expect(choose).toBeVisible();
      await expectOneClearPress(choose, width);

      let choosers = 0;
      page.on("filechooser", () => {
        choosers += 1;
      });
      for (const [name, target] of [
        ["button.md", choose],
        ["area.md", words],
      ] as const) {
        const opened = page.waitForEvent("filechooser");
        await target.tap();
        await (await opened).setFiles({
          buffer: Buffer.from(`# ${name}\n`),
          mimeType: "text/markdown",
          name,
        });
        await expect(page.getByRole("link", { exact: true, name })).toBeVisible();
      }
      expect(choosers, "one chooser for each press").toBe(2);

      await words.evaluate((node) => {
        const data = new DataTransfer();
        data.items.add(new File(["# dropped.md\n"], "dropped.md", { type: "text/markdown" }));
        node.dispatchEvent(
          new DragEvent("drop", { bubbles: true, cancelable: true, dataTransfer: data })
        );
      });
      await expect(page.getByRole("link", { exact: true, name: "dropped.md" })).toBeVisible();
    } finally {
      await context.close();
    }
  });

  // SLOW(>=2s): two writes of the project's visibility and a reload between them.
  test(`by touch at ${width} px, the private switch saves, and the line beside it says the new visibility`, async ({
    browser,
  }) => {
    await createProject({ key: "CORE", name: "Core" });
    const context = await asUser(browser, "alice", {
      hasTouch: true,
      viewport: { height: 900, width },
    });
    try {
      const page = await context.newPage();
      await page.goto("/projects/CORE/access");
      const toggle = page.getByRole("switch", { exact: true, name: "Private project" });
      await expect(page.getByText("Visibility: Public", { exact: true })).toBeVisible();
      await expectOneClearPress(page.locator("label").filter({ has: toggle }), width);

      await toggle.tap();
      await expect(page.getByText("Visibility: Private", { exact: true })).toBeVisible();
      await page.reload();
      await expect(toggle).toBeChecked();
      await toggle.tap();
      await expect(page.getByText("Visibility: Public", { exact: true })).toBeVisible();
      await expect(toggle).not.toBeChecked();
    } finally {
      await context.close();
    }
  });
}
