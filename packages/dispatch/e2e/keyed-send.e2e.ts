/** @stack real scratch: pictures of the message box of a thread with its Retry. Not for merge. */
import { createIssue, createMessage, createProject } from "./api";
import { viewportAt } from "./issue-page";
import { withIssuePage } from "./issue-page-option";
import { expect, test } from "./test";
import { asUser } from "./users";

for (const width of [1440, 390]) {
  for (const ending of ["lost", "refused"] as const) {
    test(`the message box of a thread whose reply was ${ending}, at ${width} px`, async ({
      browser,
    }, info) => {
      await createProject({ key: "CORE", name: "Core" });
      const issue = await createIssue({ project: "CORE", title: "Move the ledger to the new store" });
      const root = await createMessage(
        issue.key,
        { body: "The copy of the ledger is ready. Shall we move it tonight?" },
        { login: "bob" }
      );
      const context = await asUser(
        browser,
        "alice",
        width < 768 ? { hasTouch: true, isMobile: true } : {}
      );
      try {
        await withIssuePage(context, "alice");
        const page = await context.newPage();
        await page.emulateMedia({ colorScheme: "light" });
        await page.setViewportSize(viewportAt(width));
        let tries = 0;
        let refusing = true;
        await page.route(
          (url) => url.pathname === `/api/v1/issues/${issue.key}/messages`,
          async (route) => {
            if (route.request().method() !== "POST" || !refusing) return route.fallback();
            tries++;
            if (ending === "lost" && tries === 1) return route.abort("failed");
            return route.fulfill({
              body: JSON.stringify({ code: "INPUT_REFUSED", error: "Dispatch refused the write" }),
              contentType: "application/json",
              status: 400,
            });
          }
        );
        await page.goto(`/issues/${issue.key}/threads/${root.id}`);
        const form = page
          .locator(`[data-thread-record="${root.id}"]`)
          .locator("form")
          .filter({ has: page.getByRole("button", { exact: true, name: "Send" }) })
          .last();
        const field = form.getByRole("textbox");
        await field.fill("Yes, after the nightly copy has ended.");
        await form.getByRole("button", { exact: true, name: "Send" }).click();
        const alert = form.getByRole("alert");
        const retry = alert.getByRole("button", { exact: true, name: "Retry" });
        await expect(retry).toBeVisible({ timeout: 30_000 });
        await page.mouse.move(0, 0);
        const name = `message-box-${ending}-${width}`;
        await page.screenshot({ path: info.outputPath(`${name}-page.png`) });
        await form.screenshot({ path: info.outputPath(`${name}.png`) });
        const read = await retry.evaluate((node) => {
          const box = node.getBoundingClientRect();
          const style = getComputedStyle(node);
          const press = getComputedStyle(node, "::after");
          const before = getComputedStyle(node, "::before");
          return {
            color: style.color,
            decoration: style.textDecorationLine,
            font: style.fontSize,
            height: box.height,
            pageOverflow: document.documentElement.scrollWidth - document.documentElement.clientWidth,
            pressAfter: `${press.width} ${press.height}`,
            pressBefore: `${before.width} ${before.height}`,
            width: box.width,
          };
        });
        console.log("PICTURE", name, tries, JSON.stringify(read), await alert.innerText());

        refusing = false;
        const [answer] = await Promise.all([
          page.waitForResponse(
            (response) =>
              response.request().method() === "POST" &&
              new URL(response.url()).pathname === `/api/v1/issues/${issue.key}/messages`
          ),
          retry.click(),
        ]);
        expect(answer.status()).toBe(201);
        expect(await answer.json()).toMatchObject({ in_reply_to: root.id });
        await expect(alert).toHaveCount(0);
        await expect(field).toHaveValue("");
      } finally {
        await context.close();
      }
    });
  }
}
