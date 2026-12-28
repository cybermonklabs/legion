import { createAsk, createIssue, createProject } from "./api";
import { nextFrames } from "./frames";
import { contentsPane, gotoIssue, outlineControl, outlineSheet, phase } from "./issue-page";
import { expect, test } from "./test";

// SLOW(>=2s): seed a scrolling Contents tree and exercise it across the sidebar breakpoints.
test("Contents stays within the visible body and reaches its last entry", async ({ browser }, info) => {
  await phase(browser, async () => {
    await createProject({ key: "CORE", name: "Core" });
    const issue = await createIssue({ project: "CORE", title: "Window allocation" });
    for (let index = 1; index <= 48; index++) {
      await createAsk(issue.key, { question: `Which mirror verifies rollout window ${index}?` });
    }
    return issue;
  }, async (page, issue) => {
    for (const size of [
      { height: 768, width: 1023 },
      { height: 768, width: 1024 },
      { height: 820, width: 1180 },
      { height: 900, width: 1280 },
      { height: 900, width: 1440 },
      { height: 1080, width: 1920 },
      { height: 1080, width: 2560 },
      { height: 1080, width: 3840 },
    ]) {
      await test.step(`${size.width} × ${size.height}`, async () => {
        await page.setViewportSize(size);
        await gotoIssue(page, `/issues/${issue.key}/conversation`);
        const pane = contentsPane(page);
        const trigger = outlineControl(page);
        const sheet = outlineSheet(page);
        const beside = page.locator("[data-issue-sidebar-slot]");
        let frame: number = size.width;
        if (size.width >= 1280) {
          await expect(beside).toBeVisible();
          const sidebar = await beside.boundingBox();
          if (sidebar === null) throw new Error("No sidebar beside the body");
          frame = sidebar.x;
        }
        if (size.width === 1280) expect(frame).toBeLessThan(1024);
        if (size.width >= 1920) expect(frame).toBeGreaterThanOrEqual(1024);
        const split = frame >= 1024;
        if (split) {
          await expect(pane).toBeVisible();
          await expect(trigger).toHaveCount(0);
        } else {
          await expect(pane).toHaveCount(0);
          await trigger.click();
          await expect(sheet).toBeVisible();
        }
        const host = split ? pane : sheet;
        const tree = host.getByRole("tree", { name: "Contents" });
        const entries = tree.getByRole("treeitem");
        await expect(entries).toHaveCount(48);
        await nextFrames(page);
        const box = await host.boundingBox();
        if (box === null) throw new Error("Contents has no visible box");
        const scroll = await tree.evaluate((node) => ({ client: node.clientHeight, height: node.scrollHeight }));
        const readingWidth = await page.getByTestId("issue-column").evaluate((column) => {
          const style = getComputedStyle(column);
          const padding = Number.parseFloat(style.paddingLeft) + Number.parseFloat(style.paddingRight);
          return column.clientWidth - padding;
        });
        console.log("CONTENTS_LAYOUT " + JSON.stringify({ ...size, frame, box, readingWidth, scroll }));
        await page.screenshot({ animations: "disabled", path: info.outputPath(`${size.width}-contents.png`) });
        expect(Math.round(box.y + box.height), "visible Contents ends at the viewport foot").toBe(size.height);
        if (split) {
          expect(box.width).toBe(Math.min(420, Math.max(280, Math.round(frame / 4))));
          expect(Math.round(box.x + box.width + readingWidth + 48)).toBeLessThanOrEqual(Math.round(frame));
          expect(readingWidth).toBeGreaterThanOrEqual(600);
        } else {
          expect(box.width).toBe(size.width);
          expect(box.height).toBeGreaterThan(size.height - 64);
        }
        expect(scroll.client).toBeGreaterThanOrEqual(384);
        await entries.first().scrollIntoViewIfNeeded();
        await expect(entries.first()).toBeInViewport();
        expect(scroll.height).toBeGreaterThan(scroll.client);
        const last = entries.last();
        const id = await last.getAttribute("data-contents-entry");
        if (id === null) throw new Error("The last Contents entry has no target");
        await last.scrollIntoViewIfNeeded();
        expect(await tree.evaluate((node) => node.scrollTop)).toBeGreaterThan(0);
        await last.click();
        const target = page.locator(`[data-node-row][data-node-id="${id}"]`);
        await expect(target).toBeFocused();
        await expect(target).toBeInViewport();
        if (!split) await expect(sheet).toHaveCount(0);
        if (size.width === 1023) {
          const original = await page.getByTestId("issue-column").elementHandle();
          for (const width of [1024, 1023, 1024]) {
            await page.setViewportSize({ height: size.height, width });
            if (width === 1023) await trigger.click();
            const live = width === 1023 ? sheet : pane;
            const rows = live.getByRole("tree", { name: "Contents" }).getByRole("treeitem");
            await expect(rows).toHaveCount(48);
            await expect(rows.last()).toHaveAttribute("data-contents-entry", id);
            await rows.last().scrollIntoViewIfNeeded();
            await rows.last().click();
            await expect(target).toBeFocused();
            await expect(target).toBeInViewport();
            expect(await original?.evaluate((node) => node.isConnected)).toBe(true);
          }
          const review = page.getByRole("button", { name: "Open review panel (48 open asks)" });
          await review.click();
          await expect(page.getByRole("dialog", { name: "Review panel" })).toBeVisible();
          await page.keyboard.press("Escape");
          await expect(review).toHaveAttribute("aria-expanded", "false");
          const panel = page.getByTestId("margin-sheet");
          const besideContents = async () => {
            const left = await pane.boundingBox();
            const right = await panel.boundingBox();
            return left && right ? Math.abs(left.x + left.width - right.x) : Infinity;
          };
          await expect
            .poll(besideContents, "Review must leave the last Contents entry clear")
            .toBeLessThanOrEqual(1);
          const comment = page.getByTestId("issue-composer").getByRole("textbox", {
            name: "Comment",
            exact: true,
          });
          await comment.click();
          const draft = "Keep my draft when Review opens\nKeep this second line too";
          await comment.fill(draft);
          await expect(comment).toBeFocused();
          await expect.poll(async () => {
            const field = await comment.boundingBox();
            const toggle = await review.boundingBox();
            return field !== null && toggle !== null && field.y + field.height <= toggle.y;
          }).toBe(true);
          await page.screenshot({ path: info.outputPath("1024-comment-review.png") });
          await page.evaluate(() => window.scrollTo(0, document.documentElement.scrollHeight));
          await nextFrames(page);
          const reviewPosition = () => page.evaluate(() => ({
            y: window.scrollY,
            reserve: getComputedStyle(document.documentElement).getPropertyValue("--review-panel-inset"),
          }));
          const before = await reviewPosition();
          expect(before.y, "the seeded conversation can scroll to its foot").toBeGreaterThan(0);
          expect(Number.parseFloat(before.reserve), "Review reserves space in the document").toBeGreaterThan(0);
          await review.click();
          await expect(page.getByRole("dialog", { name: "Review panel" })).toBeVisible();
          await nextFrames(page);
          const opened = await reviewPosition();
          await page.keyboard.press("Escape");
          await nextFrames(page);
          const closed = await reviewPosition();
          console.log("REVIEW_AT_FOOT", { before, opened, closed });
          expect(opened.reserve, "Review holds the reading space while its dialog is open").toBe(before.reserve);
          expect(Math.abs(opened.y - before.y), "opening Review keeps the reading position").toBeLessThanOrEqual(1);
          expect(Math.abs(closed.y - before.y), "closing Review keeps the reading position").toBeLessThanOrEqual(1);
          await expect(review).toBeFocused();
          await expect(comment).toHaveValue(draft);
          await comment.click();
          const position = draft.indexOf("\n") + 3;
          await comment.evaluate((node, start) => {
            if (!(node instanceof HTMLTextAreaElement)) throw new Error("Comment is not a textarea");
            node.setSelectionRange(start, start);
          }, position);
          const expectDraftAndCaret = async () => {
            await expect(comment).toHaveValue(draft);
            await expect(comment).toBeFocused();
            await expect
              .poll(() => comment.evaluate((node) =>
                node instanceof HTMLTextAreaElement
                  ? [node.selectionStart, node.selectionEnd]
                  : null
              ))
              .toEqual([position, position]);
          };
          await page.setViewportSize({ height: size.height, width: 1023 });
          await expect(pane).toHaveCount(0);
          await expect.poll(async () => (await panel.boundingBox())?.x).toBe(0);
          await expectDraftAndCaret();
          await page.setViewportSize({ height: size.height, width: 1024 });
          await expect.poll(besideContents).toBeLessThanOrEqual(1);
          await expectDraftAndCaret();
          expect(await original?.evaluate((node) => node.isConnected)).toBe(true);
        }
      });
    }
  });
});

// SLOW(>=2s): load both readers at three widths and open Review from both scroll ends.
// WebKit covers native textarea value and focus when the Review dialog closes.
test("Review keeps the reading position and comment draft on both issue readers @phone @webkit", async ({
  page,
}, info) => {
  await createProject({ key: "REVIEW", name: "Review positions" });
  const issue = await createIssue({ project: "REVIEW", title: "A conversation with a long review margin" });
  for (let index = 1; index <= 24; index++) {
    await createAsk(issue.key, { question: `Which mirror verifies the review window ${index}?` });
  }

  const readingPosition = () => page.evaluate(() => window.scrollY);
  for (const reader of ["tabs", "outline"] as const) {
    for (const width of [390, 1024, 1180]) {
      await test.step(`${reader} at ${width} px`, async () => {
        await page.setViewportSize({ height: 844, width });
        const path = `/issues/${issue.key}/conversation${reader === "outline" ? "?issue_page=new" : ""}`;
        await page.goto(path);
        await expect(page.locator("[data-issue-page]")).toHaveCount(reader === "outline" ? 1 : 0);
        const composer = reader === "outline"
          ? page.getByTestId("issue-composer")
          : page.getByRole("form", { exact: true, name: "Comment composer" });
        const comment = composer.getByRole("textbox", { exact: true, name: "Comment" });
        const review = page.getByRole("button", { name: /^Open review panel/ });
        const dialog = page.getByRole("dialog", { exact: true, name: "Review panel" });
        const draft = `${reader} at ${width}\nKeep the draft after Review closes.`;
        await expect(review).toBeVisible();
        await comment.fill(draft);
        for (const atFoot of [false, true]) {
          await page.evaluate((foot) => {
            window.scrollTo(0, foot ? document.documentElement.scrollHeight : 0);
          }, atFoot);
          await nextFrames(page);
          const before = await readingPosition();
          if (atFoot) expect(before, "the seeded conversation scrolls").toBeGreaterThan(0);
          else expect(before, "the reader starts at the top").toBe(0);
          if (info.project.use.hasTouch) await review.tap();
          else await review.click();
          await expect(dialog).toBeVisible();
          await nextFrames(page);
          const opened = await readingPosition();
          await page.keyboard.press("Escape");
          await expect(dialog).toBeHidden();
          await nextFrames(page);
          const closed = await readingPosition();
          const startingPlace = atFoot ? "foot" : "top";
          console.log("REVIEW_SCROLL", { reader, width, startingPlace, before, opened, closed });
          expect(Math.abs(opened - before), `opening Review keeps the reader at the ${startingPlace}`)
            .toBeLessThanOrEqual(1);
          expect(Math.abs(closed - before), `closing Review keeps the reader at the ${startingPlace}`)
            .toBeLessThanOrEqual(1);
          await expect(review).toBeFocused();
          await expect(comment).toHaveValue(draft);
        }
      });
    }
  }
});
