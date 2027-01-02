/** @stack real the pictures show files and a sign-in of the server */
import { createIssue, createIssueArtifact, createProject, uploadIssueFile } from "./api";
import { openDetails } from "./issue-page";
import { withIssuePage } from "./issue-page-option";
import { ONE_PIXEL_PNG } from "./one-pixel-png";
import { expect, test } from "./test";
import { asUser } from "./users";

// SLOW(>=2s): seeds an issue with three files and draws it in two schemes and two widths
test("pictures of the foot box, Details and the navigation", async ({ browser }, testInfo) => {
  test.setTimeout(180_000);
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Ship the release notes" });
  await createIssueArtifact(issue.key, { content: "# Notes\n\nOne line.\n", name: "notes.md" });
  await uploadIssueFile(issue.key, {
    bytes: new Uint8Array(Buffer.from(ONE_PIXEL_PNG, "base64")),
    contentType: "image/png",
    name: "release.png",
  });
  await uploadIssueFile(issue.key, {
    bytes: new TextEncoder().encode("a,b\n1,2\n"),
    contentType: "text/csv",
    name: "sizes.csv",
  });
  for (const colorScheme of ["light", "dark"] as const) {
    for (const width of [1440, 390]) {
      const context = await asUser(browser, "alice", {
        colorScheme,
        deviceScaleFactor: 2,
        viewport: { height: 900, width },
      });
      try {
        const name = (part: string) => `${part}-${colorScheme}-${width}.png`;
        const picture = async (part: string, path: string) =>
          testInfo.attach(name(part), { contentType: "image/png", path });
        const page = await context.newPage();
        if (width === 1440) {
          await page.goto("/");
          const agents = page.getByRole("link", { exact: true, name: "Agents" }).first();
          await agents.waitFor();
          const path = testInfo.outputPath(name("navigation"));
          await page.screenshot({ clip: { height: 260, width: 240, x: 0, y: 0 }, path });
          await picture("navigation", path);
        }
        await withIssuePage(context, "alice");
        const own = await context.newPage();
        await own.goto(`/issues/${issue.key}/conversation`);
        await expect(own.locator("[data-issue-page]")).toHaveCount(1);
        await own.locator('[data-testid="issue-composer"] textarea:visible').first().click();
        const question = own.locator('[data-composer-kind="ask"]');
        await expect(question).toBeVisible();
        const sizes = await own.locator("[data-composer-kind]").evaluateAll((chips) =>
          chips.map((chip) => {
            const box = chip.getBoundingClientRect();
            return `${chip.textContent?.trim()}: ${box.width.toFixed(1)} x ${box.height.toFixed(1)}`;
          })
        );
        console.log(`SIZES ${colorScheme} ${width} ${sizes.join("; ")}`);
        const foot = testInfo.outputPath(name("foot"));
        await own.getByTestId("issue-composer").screenshot({ path: foot });
        await picture("foot", foot);
        if (width === 1440) {
          await own.evaluate(() => (document.activeElement as HTMLElement | null)?.blur());
          const files = own.getByTestId("issue-files");
          await openDetails(own);
          await files.scrollIntoViewIfNeeded();
          const rows = await files.locator("li").evaluateAll((items) =>
            items.map((item) => {
              const icon = item.querySelector("svg")?.getBoundingClientRect();
              const name = item.querySelector("a")?.children[1]?.getBoundingClientRect();
              const row = item.getBoundingClientRect();
              return [row.height, icon?.width, icon?.height, (icon?.y ?? 0) - row.y, (name?.y ?? 0) - row.y]
                .map((value) => (value ?? 0).toFixed(1))
                .join("/");
            })
          );
          console.log(`ROWS ${colorScheme} row/icon width/icon height/icon top/name top ${rows.join("; ")}`);
          const path = testInfo.outputPath(name("files"));
          await files.screenshot({ path });
          await picture("files", path);
          const whole = testInfo.outputPath(name("page"));
          await own.screenshot({ path: whole });
          await picture("page", whole);
        }
      } finally {
        await context.close();
      }
    }
  }
});
