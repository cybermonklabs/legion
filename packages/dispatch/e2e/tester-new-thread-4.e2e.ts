/** @stack real Dispatch stores the thread; the case holds or refuses the reads after it, or the write. */
import { createComment, createIssue, createProject } from "./api";
import { expect, type Page, test } from "./test";

const at = (page: Page) =>
  page.evaluate(() => {
    const own = document.activeElement as HTMLElement | null;
    if (own === null || own === document.body) return "BODY";
    const where =
      own.closest("[data-issue-threads-new]") !== null
        ? "in New thread"
        : own.closest("[data-inbox-pane-scroller]") !== null
          ? "in the open thread"
          : own.closest("[data-held-foot]") !== null
            ? "in the open thread's foot"
          : own.closest("[data-inbox-row]") !== null
            ? "in the list"
            : own.closest("#issue-threads-panel") !== null
              ? "in the tab"
              : "elsewhere";
    return `${own.tagName}${own.matches("[data-inbox-pane-scroller]") ? "(scroller)" : ""} "${(own.getAttribute("aria-label") ?? own.textContent ?? "").trim().replace(/\s+/gu, " ").slice(0, 40)}" ${where}`;
  });

type Ends = "answered" | "answered, its reads late" | "answered, the event first" | "answered, its reads refused" | "refused";

for (const width of [1440, 800, 390])
  for (const [way, ends] of [
    ["Send by key", "answered"],
    ["Send by key", "answered, its reads late"],
    ["Send by key", "answered, the event first"],
    ["Send by key", "answered, its reads refused"],
    ["Send by key", "refused"],
    ["Ctrl+Enter", "answered"],
    ["Ctrl+Enter", "answered, its reads late"],
    ["Send by mouse", "answered"],
    ["Send by mouse", "answered, its reads late"],
  ] as readonly (readonly [string, Ends])[]) {
    // SLOW(>=2s): a page load, a new thread, and reads after it that are held.
    test(`own new thread again at ${width} px: ${way}, ${ends}, leaves the focus on a control of the tab`, async ({ page }) => {
      test.setTimeout(90_000);
      await page.setViewportSize({ height: 900, width });
      await createProject({ key: "CORE", name: "Core" });
      const { key } = await createIssue({ project: "CORE", title: "Mirror catch-up" });
      for (const words of ["Mirror 1 caught up.", "Mirror 2 caught up."]) await createComment(key, { body: words });
      await page.goto(`/issues/${key}/threads?threads=1`);
      await expect(page.locator("#issue-threads-panel [data-inbox-row]").first()).toBeVisible({ timeout: 30_000 });
      await page.waitForTimeout(500);
      await page.getByRole("button", { exact: true, name: "New thread" }).click();
      const writing = page.getByRole("region", { exact: true, name: "New thread" });
      const body = "Audit the clocks.";
      const box = writing.getByRole("textbox", { exact: true, name: "Comment" });
      await box.fill(body);
      const threads = `/api/v1/issues/${key}/comments`;
      const late = Promise.withResolvers<void>();
      const told = Promise.withResolvers<void>();
      let sent = false;
      let writes = 0;
      await page.route("**/api/**", async (route) => {
        const request = route.request();
        const { pathname } = new URL(request.url());
        if (request.method() === "POST" && pathname === threads) {
          sent = true;
          writes += 1;
          if (ends === "refused") return route.fulfill({ json: { code: "FORBIDDEN", error: "You cannot write here" }, status: 403 });
          const response = await route.fetch();
          if (ends === "answered, the event first") await told.promise;
          return route.fulfill({ response });
        }
        const tells = pathname === threads || pathname.startsWith("/api/v1/comments/");
        if (!sent || request.method() !== "GET" || !tells) return route.fallback();
        if (ends === "answered, its reads late") {
          await late.promise;
          return route.fallback();
        }
        if (ends === "answered, its reads refused") return route.fulfill({ json: { code: "FORBIDDEN", error: "You cannot read this" }, status: 403 });
        return route.fallback();
      });
      await page.waitForTimeout(200);
      const send = writing.getByRole("button", { exact: true, name: "Send" });
      if (way === "Ctrl+Enter") {
        await box.focus();
        await page.keyboard.press("ControlOrMeta+Enter");
      } else if (way === "Send by key") {
        await send.focus();
        await page.keyboard.press("Enter");
      } else await send.click();
      const seen: string[] = [];
      const watch = async (ms: number) => {
        const until = Date.now() + ms;
        while (Date.now() < until) {
          const now = await at(page);
          if (seen.at(-1) !== now) seen.push(now);
          await page.waitForTimeout(50);
        }
      };
      await watch(2500);
      const half = seen.length;
      late.resolve();
      told.resolve();
      await watch(ends === "answered, its reads refused" ? 9000 : 4000);
      const end = await at(page);
      const drawn = await page.locator("[data-inbox-thread-turn]").getByText(body).count();
      const alerts = (await page.getByRole("alert").allInnerTexts()).map((line) => line.replaceAll("\n", " "));
      console.log(
        `NEW-THREAD ${width}/${way}/${ends}: ${seen.slice(0, half).join(" > ")} || ${seen.slice(half).join(" > ") || "same"} | end ${end} | thread drawn ${drawn} | New thread open ${await writing.count()} | writes ${writes} | path ${new URL(page.url()).pathname.replace(/[0-9a-f-]{36}/u, "ID")} | alerts ${JSON.stringify(alerts)}`
      );
      expect(writes, "STEP one write").toBe(1);
      if (ends === "answered, the event first") {
        const path = new URL(page.url()).pathname;
        await page.waitForTimeout(1300);
        await page.keyboard.press("Enter");
        await page.waitForTimeout(900);
        console.log(`NEW-THREAD ${width}/${way}/${ends}: one more Enter on ${end} | writes ${writes} | focus ${await at(page)} | same page ${new URL(page.url()).pathname === path}`);
        expect.soft(writes, "one more Enter sends nothing").toBe(1);
      }
      expect(end, "the focus at the end").not.toBe("BODY");
      expect.soft(seen.filter((each) => each === "BODY"), "the focus on the way").toEqual([]);
      if (ends === "refused") {
        await expect(box, "the words stay").toHaveValue(body);
      } else if (!ends.endsWith("refused")) {
        expect(drawn, "STEP the thread is open").toBeGreaterThan(0);
        expect(end, "the focus is in the open thread, on its row, or beside the list on the divider that stays").toMatch(width === 1440 ? /in the (open thread|open thread's foot|list)$|^HR "Resize the list" in the tab$/u : /in the (open thread|list)$/u);
      }
    });
  }
