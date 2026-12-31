import { createProject } from "./api";
import { withIssuePage } from "./issue-page-option";
import { settingsDrawn } from "./settings-drawn";
import { expect, test } from "./test";
import { asUser } from "./users";

for (const wait of [false, true]) {
  const name = wait ? "with the wait" : "without the wait";

  test(`probe: the lists of Settings held until the button goes down, at most 1 s, the test's own uncheck, ${name} @webkit`, async ({
    browser,
  }) => {
    test.setTimeout(300_000);
    await createProject({ key: "CORE", name: "Core" });
    const alice = await asUser(browser, "alice");
    await withIssuePage(alice, "alice");
    await alice.addInitScript(() => {
      const down = Promise.withResolvers<void>();
      window.addEventListener("pointerdown", () => down.resolve(), { capture: true, once: true });
      const lists = /projects|agent-tokens|credential|signins|architecture|delivery/;
      const real = window.fetch;
      window.fetch = async (input, init) => {
        const response = await real(input, init);
        const address = input instanceof Request ? input.url : String(input);
        if (!lists.test(new URL(address, location.href).pathname)) return response;
        const late = Promise.withResolvers<void>();
        window.setTimeout(late.resolve, 1_000);
        await Promise.race([down.promise, late.promise]);
        return response;
      };
    });
    const lines: string[] = [];
    let missed = 0;
    for (let load = 1; load <= 15; load += 1) {
      const page = await alice.newPage();
      await page.setViewportSize({ height: 900, width: 1440 });
      await page.goto("/settings");
      if (wait) await settingsDrawn(page);
      const choice = page
        .getByRole("region", { name: "Preview" })
        .getByRole("checkbox", { exact: true, name: "New issue page" });
      await expect(choice).toBeChecked();
      let words = "no error";
      await choice.uncheck().catch((error: Error) => {
        words = error.message.split("\n")[0] ?? "";
      });
      await settingsDrawn(page);
      const still = await choice.isChecked();
      if (still) missed += 1;
      lines.push(`PROBE2 ${name} | load ${load} | stored nothing ${still} | ${words}`);
      await page.close();
    }
    console.log(lines.join("\n"));
    expect(missed, "loads in which uncheck() stored nothing").toBe(0);
    await alice.close();
  });
}
