/** @stack real Explicit base/math timing runs measure real production assets and server responses through
 *  the last formula's drawing; a recording cannot measure either build's load cost. */
import { writeFile } from "node:fs/promises";
import { createIssue, createProject } from "./api";
import { expect, test } from "./test";
import { asUser } from "./users";

declare global {
  interface Window {
    __mathPaintAt?: number;
  }
}

// Run this same driver against two separately built production servers. No route is
// intercepted, no clock is replaced, and neither build receives a renderer-disable flag.
test.skip(
  process.env.DISPATCH_MATH_TIMING_VARIANT === undefined,
  "requires an explicit base or math timing run"
);
test("record seven production loads through the last of fifty formulas", async ({
  browser,
}, testInfo) => {
  const variant = process.env.DISPATCH_MATH_TIMING_VARIANT;
  if (variant !== "base" && variant !== "math")
    throw new Error("DISPATCH_MATH_TIMING_VARIANT must be base or math.");
  await createProject({ key: "CORE", name: "Core" });
  const formulas = Array.from(
    { length: 50 },
    (_, index) => `x_{${index + 1}}^2+\\frac{a_1}{b^{2}}`
  );
  const issue = await createIssue({
    project: "CORE",
    title: "Fifty formulas",
    spec: formulas.map((source) => `$${source}$`).join("\n\n") + "\n",
  });
  const samples: number[] = [];
  for (let load = 0; load < 7; load++) {
    // Cold browser cache and fresh JS realm on every load, for both production builds.
    const alice = await asUser(browser, "alice");
    try {
      const page = await alice.newPage();
      await page.addInitScript(
        ({ variant, last }) => {
          const sample = (): void => {
            const editor = document.querySelector<HTMLElement>('[aria-label="Document editor"]');
            const lastFormula = editor?.querySelector<HTMLElement>("[data-math]:last-child");
            const math = editor?.querySelectorAll('[data-math-state="ready"] math');
            const ready =
              variant === "base"
                ? editor?.textContent?.includes(last) === true
                : math?.length === 50;
            const visible = editor !== null && editor.getClientRects().length > 0;
            if (ready && visible && document.fonts.status === "loaded") {
              lastFormula?.getBoundingClientRect();
              requestAnimationFrame(() => {
                window.__mathPaintAt = performance.now();
              });
            } else requestAnimationFrame(sample);
          };
          requestAnimationFrame(sample);
        },
        { variant, last: formulas[49] }
      );
      await page.goto(`/issues/${issue.key}/spec`);
      await expect.poll(() => page.evaluate(() => window.__mathPaintAt)).toBeGreaterThan(0);
      samples.push(await page.evaluate(() => window.__mathPaintAt as number));
      if (variant === "math") {
        const last = page.locator('[aria-label="Document editor"] [data-math]').last();
        await last.scrollIntoViewIfNeeded();
        await expect(last.locator(".katex-html")).toBeVisible();
        if (load === 6)
          await testInfo.attach("last-formula", {
            body: await last.screenshot(),
            contentType: "image/png",
          });
      }
    } finally {
      await alice.close();
    }
  }
  const result = {
    variant,
    samples_ms: samples,
    fastest_ms: Math.min(...samples),
    formulas: 50,
    loads: 7,
  };
  const json = JSON.stringify(result, null, 2) + "\n";
  console.log(json);
  await testInfo.attach(`math-speed-${variant}`, { body: json, contentType: "application/json" });
  if (process.env.DISPATCH_MATH_TIMING_OUTPUT)
    await writeFile(process.env.DISPATCH_MATH_TIMING_OUTPUT, json);
});
