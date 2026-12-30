/** @stack real scratch: sizes for the text of F2a */
import { createProject } from "./api";
import { test } from "./test";
import { asUser } from "./users";

test("scratch: sizes of the page buttons", async ({ browser }) => {
  test.setTimeout(300_000);
  await createProject({ key: "CORE", name: "Core" });
  console.log("SEED ok");
  for (const hasTouch of [false, true]) {
    for (const width of [1440, 390]) {
      const context = await asUser(browser, "alice", {
        hasTouch,
        viewport: { height: 900, width },
      });
      const page = await context.newPage();
      const by = `${hasTouch ? "touch" : "mouse"} ${width}`;
      await page.goto("/projects/CORE/documents");
      const choose = page.getByRole("button", { name: /Choose file/ });
      await choose.waitFor();
      const area = page.locator(".border-dashed").first();
      for (const [name, one] of [
        ["choose", choose],
        ["area", area],
      ] as const) {
        const read = await one.evaluate((node) => {
          const box = node.getBoundingClientRect();
          return `${Math.round(box.width)}x${Math.round(box.height)} corner ${getComputedStyle(node).borderTopLeftRadius}`;
        });
        console.log(`READ ${by} ${name}: ${read}`);
      }
      if (!hasTouch) {
        const stops: string[] = [];
        await page.getByLabel("Summary (optional)").focus();
        for (let index = 0; index < 2; index += 1) {
          await page.keyboard.press("Tab");
          stops.push(
            await page.evaluate(
              () => `${document.activeElement?.tagName} "${(document.activeElement?.textContent ?? "").slice(0, 60)}"`
            )
          );
        }
        console.log(`READ ${by} Tab after Summary: ${stops.join(" then ")}`);
      }
      await page.goto("/projects/CORE/access");
      const toggle = page.getByRole("switch");
      await toggle.waitFor();
      const size = await toggle.evaluate((node) => {
        const box = node.getBoundingClientRect();
        const label = node.closest("label")?.getBoundingClientRect();
        return `${Math.round(box.width)}x${Math.round(box.height)}, label ${Math.round(label?.width ?? 0)}x${Math.round(label?.height ?? 0)}`;
      });
      console.log(`READ ${by} switch: ${size}`);
      await context.close();
    }
  }
});
