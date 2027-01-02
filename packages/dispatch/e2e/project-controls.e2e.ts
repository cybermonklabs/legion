/** @stack real a file reaches the server from the upload area, the server answers the private switch, and it orders the priorities */
import { createPriority, createProject } from "./api";
import { readPresses } from "./press-areas";
import { sql } from "./psql";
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
  test(`by touch at ${width} px, Choose file and the area around it each open one file chooser, the area leaves the focus on Choose file, and a dropped file uploads`, async ({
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

      const again = page.waitForEvent("filechooser");
      await words.tap();
      await again;
      await expect(choose).toBeFocused();
      const byKey = page.waitForEvent("filechooser");
      await page.keyboard.press("Enter");
      await byKey;
      expect(choosers, "Enter opens it again after the area opened it").toBe(4);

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

  // SLOW(>=2s): a project of its own, its page opened, and two writes that the server answers.
  test(`by touch at ${width} px, a press on the private switch's words asks about the daemon's person, and the answer adds them and makes the project private`, async ({
    browser,
  }) => {
    await createProject({ key: "CORE", name: "Core" });
    await sql(
      "insert into session_owners (session_id, login) values ('legion-daemon:CORE', 'dora@example.com')"
    );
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

      const asked: unknown[] = [];
      page.on("request", (request) => {
        if (request.method() === "PUT" && new URL(request.url()).pathname.endsWith("/access")) {
          asked.push(request.postDataJSON());
        }
      });
      await page.getByText("Private project", { exact: true }).tap();
      const question = page.getByRole("dialog", {
        name: "This project's Legion daemon signs in for dora@example.com.",
      });
      await expect(question).toBeVisible();
      expect(asked).toEqual([{ visibility: "private" }]);
      await expect(toggle).not.toBeChecked();
      await expect(toggle).toBeEnabled();
      await expect(page.getByText("Visibility: Public", { exact: true })).toBeVisible();

      await question.getByRole("button", { name: "Add and make private" }).tap();
      await expect(page.getByText("Visibility: Private", { exact: true })).toBeVisible();
      await expect(toggle).toBeChecked();
      await expect(question).toHaveCount(0);
      await expect(page.getByRole("button", { name: "Remove dora@example.com" })).toBeVisible();
      expect(asked).toEqual([
        { visibility: "private" },
        { add_daemon_person: "dora@example.com", visibility: "private" },
      ]);
    } finally {
      await context.close();
    }
  });

  // SLOW(>=2s): two priorities of its own, and the page of priorities opened.
  test(`by touch at ${width} px, the handle that moves a priority and the arrow that opens it each take a press of 44 px over nothing`, async ({
    browser,
  }) => {
    await createPriority({ owner: "alice", title: "First" });
    await createPriority({ owner: "alice", title: "Second" });
    const context = await asUser(browser, "alice", {
      hasTouch: true,
      viewport: { height: 900, width },
    });
    try {
      const page = await context.newPage();
      await page.goto("/priorities");
      for (const [place, title] of [
        ["#1", "First"],
        ["#2", "Second"],
      ]) {
        const row = page.getByRole("row", { exact: true, name: `${place} ${title}` });
        const handle = row.getByRole("button", { name: `Move ${place} ${title}: drag it` });
        await expect(handle).toHaveText(place ?? "");
        await expectOneClearPress(handle, width);
        await expectOneClearPress(
          row.getByRole("button", { exact: true, name: `Open ${place} ${title}` }),
          width
        );
      }
    } finally {
      await context.close();
    }
  });
}

// SLOW(>=2s): a priority of its own, and the page of priorities read at three widths.
test("with a mouse, the handle that moves a priority is 28 px high from a width of 768 px and 36 px below it", async ({
  browser,
}) => {
  await createPriority({ owner: "alice", title: "First" });
  const context = await asUser(browser, "alice", { viewport: { height: 900, width: 1280 } });
  try {
    const page = await context.newPage();
    await page.goto("/priorities");
    const handle = page.getByRole("button", { name: "Move #1 First: drag it" });
    for (const [width, height] of [
      [1280, 28],
      [768, 28],
      [390, 36],
    ] as const) {
      await page.setViewportSize({ height: 900, width });
      await expect.soft(handle, `at ${width} px`).toHaveCSS("height", `${height}px`);
    }
  } finally {
    await context.close();
  }
});
