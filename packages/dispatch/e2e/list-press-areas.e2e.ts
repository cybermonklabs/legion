/** @stack real scratch: sizes and pictures for the text of F2b */
import { createIssue, createPriority, createProject } from "./api";
import { test } from "./test";
import { asUser } from "./users";

test("scratch: sizes of the Board's choices and of an Owner", async ({ browser }, testInfo) => {
  test.setTimeout(300_000);
  await createProject({ key: "CORE", name: "Core" });
  await createIssue({ project: "CORE", title: "One card" });
  const { id } = await createPriority({ owner: "alice", title: "A short owner" });
  for (const hasTouch of [false, true]) {
    for (const width of [1280, 390]) {
      const context = await asUser(browser, "alice", {
        hasTouch,
        viewport: { height: 900, width },
      });
      const page = await context.newPage();
      const by = `${hasTouch ? "touch" : "mouse"} ${width}`;
      await page.goto("/projects/CORE/issues");
      await page.getByRole("button", { exact: true, name: "Board" }).click();
      await page.getByRole("button", { exact: true, name: "Show lanes" }).click();
      const read = (node: Element) => {
        const { height, width } = node.getBoundingClientRect();
        const style = getComputedStyle(node);
        return `${Math.round(width)}x${Math.round(height)} text ${style.fontSize} ${style.fontWeight} corner ${style.borderTopLeftRadius} ink ${style.color} fill ${style.backgroundColor} edge ${style.borderTopColor}`;
      };
      const group = page.getByRole("group", { name: "Issue view" });
      for (const [name, one] of [
        ["group", group],
        ["List", group.getByRole("button", { name: "List" })],
        ["Board", group.getByRole("button", { name: "Board" })],
        ["edges off", page.getByRole("button", { name: "Show Icebox and Done" })],
        ["lanes on", page.getByRole("button", { name: "Hide lanes" })],
        ["header", page.locator("section > header").first()],
      ] as const) {
        console.log(`READ ${by} ${name}: ${await one.evaluate(read)}`);
      }
      await page.mouse.move(2, 2);
      await page.waitForTimeout(400);
      await page.screenshot({
        clip: { height: 260, width, x: 0, y: 0 },
        path: testInfo.outputPath(`board-${by.replace(" ", "-")}.png`),
      });
      await page.goto(`/priorities/${id}`);
      const chip = page.getByRole("button", { name: "Owner alice" });
      const header = page.getByTestId("priority-header");
      console.log(`READ ${by} owner: ${await chip.evaluate(read)}`);
      console.log(`READ ${by} priority header: ${await header.evaluate(read)}`);
      await page.waitForTimeout(400);
      await header.screenshot({ path: testInfo.outputPath(`owner-${by.replace(" ", "-")}.png`) });
      await chip.click();
      await page.getByRole("combobox", { name: "Owner" }).waitFor();
      console.log(`READ ${by} priority header, open: ${await header.evaluate(read)}`);
      await context.close();
    }
  }
});
