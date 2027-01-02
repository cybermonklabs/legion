/** @stack real a file reaches the server from the upload area, the server answers the private switch, and it orders the priorities */
import {
  createAsk,
  createIssue,
  createPriority,
  createProject,
  createProjectDocument,
} from "./api";
import { type Box, drawnBox } from "./head-note";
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

const middle = (box: Box) => (box.top + box.bottom) / 2;

for (const width of WIDTHS) {
  // SLOW(>=2s): a project with a waiting question and a document, its page opened by touch.
  test(`at ${width} px New document stands ${width < 768 ? "in a row of its own under the tabs" : "at the right of the tabs' row"}, its form opens in a row under the head, and one line parts the upload area from the documents`, async ({
    browser,
  }) => {
    await createProject({ key: "CORE", name: "Core" });
    const waiting = await createIssue({ project: "CORE", title: "Needs an answer" });
    await createAsk(
      waiting.key,
      { question: "Does this need review?" },
      { actor: { id: "e2e-project-controls", kind: "session" }, as: "agent" }
    );
    await createProjectDocument("CORE", { content: "# Runbook\n", name: "Runbook" });
    const context = await asUser(browser, "alice", {
      hasTouch: true,
      viewport: { height: 900, width },
    });
    try {
      const page = await context.newPage();
      await page.goto("/projects/CORE/documents");
      const create = page.getByRole("button", { exact: true, name: "New document" });
      const blocked = page.getByRole("link", { exact: true, name: "Blocked on you · 1" });
      const document = page.getByRole("link", { exact: true, name: "Runbook" });
      const documents = page.getByRole("region", { exact: true, name: "Project documents" });
      await expect(create).toBeVisible();
      await expect(blocked).toBeVisible();
      await expect(document).toBeVisible();
      await expectOneClearPress(create, width);

      const button = await drawnBox(create, "New document");
      const pill = await drawnBox(blocked, "Blocked on you");
      const tabs = await drawnBox(
        page.getByRole("tablist", { exact: true, name: "Project" }),
        "the tabs"
      );
      const panel = await drawnBox(documents, "the panel");
      if (width < 768) {
        expect(button.top, "New document under the tabs").toBeGreaterThanOrEqual(tabs.bottom);
        expect(button.left, "New document at the start of its row").toBeCloseTo(panel.left, 0);
        expect(pill.bottom, "Blocked on you over the tabs").toBeLessThanOrEqual(tabs.top);
      } else {
        expect(middle(button), "New document in the tabs' row").toBeGreaterThan(tabs.top);
        expect(middle(button), "New document in the tabs' row").toBeLessThan(tabs.bottom);
        expect(middle(pill), "one row").toBeCloseTo(middle(button), 0);
        expect(pill.left - button.right, "New document beside Blocked on you").toBeCloseTo(8, 0);
        expect(pill.right, "the end of the row").toBeCloseTo(panel.right, 0);
      }
      expect(button.bottom, "New document over the panel").toBeLessThanOrEqual(panel.top);

      const area = await drawnBox(
        page.getByText("Drop a file here, or choose one to upload.").locator(".."),
        "the upload area"
      );
      const row = await drawnBox(document, "the first document");
      const lines = await documents.evaluate(
        (region, [from, to]) =>
          [...region.querySelectorAll("*")]
            .flatMap((element) => {
              const { bottom, top } = element.getBoundingClientRect();
              const { borderBottomWidth, borderTopWidth } = getComputedStyle(element);
              return [
                ...(Number.parseFloat(borderTopWidth) > 0 ? [top] : []),
                ...(Number.parseFloat(borderBottomWidth) > 0 ? [bottom] : []),
              ];
            })
            .filter((y) => y > from + 1 && y < to),
        [area.bottom, row.top] as const
      );
      expect(lines, "the lines between the upload area and the first document").toHaveLength(1);

      await create.tap();
      const form = page.getByRole("form", { exact: true, name: "New document" });
      await expect(form.getByRole("textbox", { name: "Title" })).toBeFocused();
      const opened = await drawnBox(form, "the form");
      expect(opened.left, "the form from the start of its row").toBeCloseTo(panel.left, 0);
      expect(opened.right, "the form to the end of its row").toBeCloseTo(panel.right, 0);
      expect(opened.top, "the form under the button").toBeGreaterThanOrEqual(button.bottom);
      expect(await drawnBox(blocked, "Blocked on you, the form open")).toEqual(pill);
      expect(await drawnBox(create, "New document, the form open")).toEqual(button);
      await expectOneClearPress(create, width);
      await form.getByRole("button", { exact: true, name: "Cancel" }).tap();
      await expect(create).toBeFocused();
      expect(await drawnBox(documents, "the panel, the form closed")).toEqual(panel);
      await create.tap();
      await expect(form).toBeVisible();
      await create.tap();
      await expect(form).toHaveCount(0);
    } finally {
      await context.close();
    }
  });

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
      const toggle = page.getByRole("switch", {
        exact: true,
        includeHidden: true,
        name: "Private project",
      });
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

// SLOW(>=2s): a project with a waiting question, its Issues and Documents opened at one width.
test("where a long project name leaves the tabs' row no room, a tab's own controls and Blocked on you go to the next row together, at its right end", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "A project whose name fills half of its head" });
  const waiting = await createIssue({ project: "CORE", title: "Needs an answer" });
  await createAsk(
    waiting.key,
    { question: "Does this need review?" },
    { actor: { id: "e2e-project-controls", kind: "session" }, as: "agent" }
  );
  const context = await asUser(browser, "alice", { viewport: { height: 900, width: 820 } });
  try {
    const page = await context.newPage();
    const blocked = page.getByRole("link", { exact: true, name: "Blocked on you · 1" });
    for (const [tab, control] of [
      ["Issues", page.getByRole("group", { exact: true, name: "Issue view" })],
      ["Documents", page.getByRole("button", { exact: true, name: "New document" })],
    ] as const) {
      await page.goto(`/projects/CORE/${tab.toLowerCase()}`);
      const pill = await drawnBox(blocked, `${tab}: Blocked on you`);
      const own = await drawnBox(control, `${tab}: the tab's own control`);
      const tabs = await drawnBox(
        page.getByRole("tablist", { exact: true, name: "Project" }),
        `${tab}: the tabs`
      );
      const panel = await drawnBox(
        page.getByRole("tabpanel", { exact: true, name: tab }),
        `${tab}: the panel`
      );
      expect(own.top, `${tab}: the control under the tabs`).toBeGreaterThanOrEqual(tabs.bottom);
      expect(middle(pill), `${tab}: one row`).toBeCloseTo(middle(own), 0);
      expect(pill.left - own.right, `${tab}: side by side`).toBeCloseTo(8, 0);
      expect(pill.right, `${tab}: the end of the row`).toBeCloseTo(panel.right, 0);
    }
  } finally {
    await context.close();
  }
});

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
