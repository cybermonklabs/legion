/** @stack real each row signs in for real and turns the new page on through that login's stored
 *  preference */
import { presetPath } from "../web/src/features/issue-page/issue-address";
import type { Preset } from "../web/src/features/issue-page/page-words";
import { createAsk, createIssue, createIssueArtifact, createProject } from "./api";
import { acrossABreakpoint, expectStillOnBody, nextFrames, openAt, scrollOffsets } from "./frames";
import { holdRouteCode } from "./held-route-code";
import {
  closeDetails,
  contentsPane,
  detailsClose,
  filterRow,
  gotoIssue,
  iconRail,
  issuePage,
  issueRead,
  marginResizeHandle,
  marginShell,
  openDetails,
  outlineControl,
  outlineSheet,
  phase,
  presetToggle,
  viewportAt,
} from "./issue-page";
import { expectOpeningLanded, focusThePage } from "./issue-page-g";
import { seedTallSpec } from "./issue-page-j";
import { settingsDrawn } from "./settings-drawn";
import { expect, type Locator, test } from "./test";
import { assertNoSidewaysScroll, assertPageFits, assertWhole } from "./unclipped";

test.use({ conversation: "rule" });

const SPEC = `:::requirement{#r1}
The frame keeps the page's width.
:::

:::requirement{#r2}
The view row is one line at every width.
:::
`;

const AGENT = { actor: { id: "e2e-frame-agent", kind: "session" as const }, as: "agent" as const };

async function seedFrame(): Promise<{ key: string }> {
  await createProject({ key: "FRM", name: "Frame" });
  const issue = await createIssue({ project: "FRM", spec: SPEC, title: "The new page's frame" });
  await createIssueArtifact(issue.key, {
    content: `:::check{#c1 serves="dispatch://${issue.key}/spec#b-r1" surface="browser" run="bun run e2e -- e2e/issue-page-d.e2e.ts"}
The frame keeps the page's width.
:::
`,
    name: "verification.md",
  });
  const waiting = await createIssue({ project: "FRM", title: "A question for the reader" });
  await createAsk(waiting.key, { question: "Is the frame ready?" }, AGENT);
  return { key: issue.key };
}

const WIDTHS = [320, 390, 768, 1024, 1280, 1440] as const;

const PHONE_FIRST = [390, ...WIDTHS.filter((width) => width !== 390)] as const;

async function boxOf(
  locator: Locator,
  what: string
): Promise<{
  height: number;
  width: number;
  x: number;
  y: number;
}> {
  await expect(locator, `${what} is not drawn`).toBeVisible();
  const box = await locator.boundingBox();
  if (box === null) throw new Error(`${what} draws no box`);
  return box;
}

// SLOW(>=2s): it seeds two issues, a check and an ask, signs in with the new page on, then makes
// If this test fails because it is brittle, delete it.
test("the frame draws an icon rail, Details over the page and the Contents pane @phone", async ({
  browser,
}) => {
  test.setTimeout(180_000);
  await phase(browser, seedFrame, async (page, { key }) => {
    const inbox = await holdRouteCode(page);
    await inbox.whileHeld(async () => {
      await gotoIssue(page, `/issues/${key}/conversation`);

      await expect(iconRail(page), "the new page draws no icon rail").toHaveCount(1);
      await expect
        .poll(
          async () =>
            (await iconRail(page).getByRole("link").nth(1).getAttribute("aria-label")) ?? "",
          { message: "the rail's second link is not the Inbox with its count" }
        )
        .toMatch(/^Inbox [1-9]\d*$/);
      const links = await iconRail(page)
        .getByRole("link")
        .evaluateAll((all) => all.map((link) => link.getAttribute("aria-label") ?? ""));
      expect(
        [links[0], ...links.slice(2)],
        "the rail's links are not Dispatch, Inbox, Agents, Priorities, the project and Settings"
      ).toEqual(["Dispatch", "Agents", "Priorities", "FRM", "Settings"]);
      await expect(iconRail(page).getByRole("link", { exact: true, name: "FRM" })).toHaveAttribute(
        "aria-current",
        "true"
      );
      expect(await iconRail(page).locator("[title]").count(), "a rail entry carries a title").toBe(
        0
      );
      await expect(
        page.getByRole("complementary", { exact: true, name: "Navigation" }),
        "the new page draws the sidebar beside its rail"
      ).toHaveCount(0);
      await iconRail(page).getByRole("button", { exact: true, name: "Open navigation" }).click();
      const navigation = page.getByRole("dialog", { exact: true, name: "Navigation" });
      await expect(navigation, "the rail's foot opens no navigation").toBeVisible();
      await page.keyboard.press("Escape");
      await expect(navigation).toBeHidden();
      await focusThePage(page);
      await page.keyboard.press("Shift+S");
      await expect(
        page.getByRole("complementary", { exact: true, name: "Navigation" }),
        "Shift+S drew the sidebar in the frame"
      ).toHaveCount(0);
      await expect(iconRail(page), "Shift+S took the rail away").toHaveCount(1);
      await iconRail(page).getByRole("link", { exact: true, name: "Dispatch" }).click();
      await expect(
        page.getByRole("complementary", { exact: true, name: "Navigation" }),
        "Shift+S in the frame folded the sidebar of today's pages"
      ).toBeVisible();
      await expect(page.getByTestId("sidebar-rail")).toHaveCount(0);
      await inbox.expectFallback();
      await page.goBack();
      await expect(page).toHaveURL(addressOf(key, "conversation"));
      await issueRead(page);
      await expectOpeningLanded(page, { timeout: 15_000 });
    });

    const pageWidth = (await boxOf(issuePage(page), "the page")).width;

    await expect(marginShell(page), "Details is not open on a fresh load at 1440 px").toBeVisible();
    await closeDetails(page);
    const shut = await boxOf(page.getByTestId("issue-column"), "the issue's column");
    await presetToggle(page, "conversation").focus();
    await page.keyboard.press("Shift+M");
    await expect(marginShell(page), "Shift+M did not open Details").toBeVisible();
    const drawerWidth = (await boxOf(marginShell(page), "Details")).width;
    await expect(detailsClose(page), "opening Details left the focus off its Close").toBeFocused();
    await expect(marginShell(page).getByRole("tab"), "Details draws a tab").toHaveCount(0);
    await expect(
      page.getByTestId("details-shade"),
      "Details shades the page at 1440 px"
    ).toBeHidden();
    expect(
      (await boxOf(issuePage(page), "the page")).width,
      "Details changed the page's width"
    ).toBe(pageWidth);
    const docked = await boxOf(page.getByTestId("issue-column"), "the issue's column");
    expect(
      Math.abs(shut.x + shut.width - (docked.x + docked.width) - drawerWidth),
      "Details at 1440 px does not stand beside the issue's column in a column of its own"
    ).toBeLessThanOrEqual(1);
    await page.keyboard.press("Escape");
    await expect(marginShell(page), "Escape did not close Details").toBeHidden();
    await expect(presetToggle(page, "conversation")).toBeFocused();
    await openDetails(page);
    await page.keyboard.press("?");
    const keys = page.getByRole("dialog", { name: "Keyboard shortcuts" });
    await expect(keys).toBeVisible();
    await page.keyboard.press("Escape");
    await expect(keys).toBeHidden();
    await expect(marginShell(page), "Escape closed Details under the list of keys").toBeVisible();

    const handle = await boxOf(marginResizeHandle(page), "Details' handle");
    await page.mouse.move(handle.x + 2, handle.y + 2);
    await page.mouse.down();
    await page.mouse.move(handle.x - 120, handle.y + 2);
    await page.mouse.up();
    const resized = (await boxOf(marginShell(page), "Details")).width;
    expect(resized, "dragging the handle did not widen Details").toBeGreaterThan(drawerWidth + 50);
    await page.reload();
    await issueRead(page);
    await expectOpeningLanded(page);
    await expect(
      marginShell(page),
      "a load did not keep Details open as the reader left it"
    ).toBeVisible();
    await openDetails(page);
    expect((await boxOf(marginShell(page), "Details")).width, "the width was not kept").toBeCloseTo(
      resized,
      0
    );
    await marginResizeHandle(page).focus();
    await page.keyboard.press("ArrowLeft");
    await expect
      .poll(async () => (await boxOf(marginShell(page), "Details")).width, {
        message: "ArrowLeft on the handle did not widen Details",
      })
      .toBeGreaterThan(resized + 1);
    await page.keyboard.press("ArrowRight");
    await expect
      .poll(async () => (await boxOf(marginShell(page), "Details")).width, {
        message: "ArrowRight on the handle did not narrow Details",
      })
      .toBeCloseTo(resized, 0);

    await iconRail(page)
      .getByRole("link", { name: /^Inbox/ })
      .click();
    await expect(page).toHaveURL(/^https?:\/\/[^/]+\/(\?[^/]*)?$/);
    await page.goBack();
    await expect(page).toHaveURL(addressOf(key, "conversation"));
    await issueRead(page);
    await expect(
      marginShell(page),
      "coming back to the issue did not keep Details open as the reader left it"
    ).toBeVisible();
    await closeDetails(page);

    await expect(contentsPane(page), "Conversation draws no Contents pane").toBeVisible();
    await gotoIssue(page, presetPath(key, "spec"));
    await expect(contentsPane(page), "a view draws the pane").toHaveCount(0);

    await page.setViewportSize(viewportAt(768));
    await expect(iconRail(page), "no rail at 768 px").toHaveCount(1);
    await expect(page.getByRole("button", { exact: true, name: "Open navigation" })).toHaveCount(1);
    await page.setViewportSize(viewportAt(767));
    await expect(iconRail(page), "a rail at 767 px").toHaveCount(0);
    const cdp = await page.context().newCDPSession(page);
    await cdp.send("Page.setFontSizes", { fontSizes: { standard: 20 } });
    try {
      await page.setViewportSize(viewportAt(900));
      await gotoIssue(page, presetPath(key, "spec"));
      await expect(iconRail(page), "a rail at 900 px under a 20 px default font").toHaveCount(0);
      await assertPageFits(page);
      await page.setViewportSize(viewportAt(1000));
      await expect(iconRail(page), "no rail at 1000 px under a 20 px default font").toHaveCount(1);
    } finally {
      await cdp.send("Page.setFontSizes", { fontSizes: { standard: 16 } });
      await cdp.detach();
    }
    await page.setViewportSize(viewportAt(390));
    await gotoIssue(page, `/issues/${key}/conversation`);
    await expect(iconRail(page), "the phone draws the rail").toHaveCount(0);
    const openNavigation = { exact: true, name: "Open navigation" };
    await expect(
      page.locator("[data-issue-header]").getByRole("button", openNavigation),
      "the header draws no navigation control at 390 px"
    ).toHaveCount(1);
    await expect
      .poll(
        () =>
          page
            .getByRole("button", openNavigation)
            .evaluateAll(
              (all) => all.filter((one) => one.closest("[data-issue-header]") === null).length
            ),
        { message: "the frame draws today's compact bar at 390 px" }
      )
      .toBe(0);
    await expectOpeningLanded(page);
    await focusThePage(page);
    await page.keyboard.press("Shift+M");
    const phoneDetails = page.getByRole("dialog", { exact: true, name: "Details" });
    await expect(phoneDetails, "Details is no dialog on the phone").toBeVisible();
    expect(Math.round((await boxOf(phoneDetails, "Details")).width)).toBe(390);
    await expect(detailsClose(page)).toBeFocused();
    const shade = page.getByTestId("details-shade");
    await expect(shade, "Details draws no shade on the phone").toBeVisible();
    for (let press = 0; press < 12; press += 1) {
      await page.keyboard.press("Tab");
      expect(
        await phoneDetails.evaluate((element) => element.contains(document.activeElement)),
        "a Tab took the focus out of the phone's Details"
      ).toBe(true);
    }
    await page.keyboard.press("Escape");
    await expect(phoneDetails).toBeHidden();
    await focusThePage(page);
    await page.keyboard.press("Shift+M");
    await expect(phoneDetails).toBeVisible();
    await expect(detailsClose(page)).toBeFocused();
    await page.keyboard.press("Shift+M");
    await expect(phoneDetails, "Shift+M did not close the phone's Details").toBeHidden();
    await outlineControl(page).click();
    const sheet = page.getByRole("dialog", { exact: true, name: "Contents" });
    await expect(sheet).toBeVisible();
    await expect(outlineSheet(page)).toHaveCount(1);
    await sheet.getByRole("button", { exact: true, name: "Close" }).click();
    await expect(sheet).toBeHidden();
    await outlineControl(page).click();
    await expect(sheet).toBeVisible();
    await page.keyboard.press("Escape");
    await expect(sheet).toBeHidden();

    for (const [index, width] of PHONE_FIRST.entries()) {
      const previous = PHONE_FIRST[index - 1];
      if (previous !== undefined) {
        const load = acrossABreakpoint(previous, width);
        await openAt(page, viewportAt(width), `/issues/${key}/conversation`, load);
        if (load) await expectOpeningLanded(page);
      }
      await focusThePage(page);
      for (const open of [false, true]) {
        if (open) await openDetails(page);
        await assertPageFits(page);
        await assertWhole(filterRow(page));
        await assertNoSidewaysScroll(filterRow(page), `the view row at ${width} px`);
        if ((await iconRail(page).count()) > 0) {
          await assertWhole(iconRail(page));
          await assertNoSidewaysScroll(iconRail(page), `the rail at ${width} px`);
        }
        if ((await contentsPane(page).count()) > 0) {
          await assertNoSidewaysScroll(contentsPane(page), `the pane at ${width} px`);
        }
        if (open) {
          await assertNoSidewaysScroll(marginShell(page), `Details at ${width} px`);
          await assertNoSidewaysScroll(
            marginShell(page).getByTestId("margin-sheet"),
            `Details' scrolling box at ${width} px`
          );
          await closeDetails(page);
        }
      }
      if ((await outlineControl(page).count()) > 0) {
        await outlineControl(page).click();
        await assertNoSidewaysScroll(outlineSheet(page), `the Outline sheet at ${width} px`);
        await assertNoSidewaysScroll(
          outlineSheet(page).locator(":scope > div > div.overflow-y-auto"),
          `the Outline sheet's scrolling box at ${width} px`
        );
        await page.keyboard.press("Escape");
        await expect(outlineSheet(page)).toHaveCount(0);
      }
    }
  });
});

function addressOf(key: string, view: Preset): RegExp {
  return new RegExp(`${presetPath(key, view)}$`);
}

// SLOW(>=2s): seeds sixty requirements, opens Details, and changes the page choice in another tab.
// If this test fails because it is brittle, delete it.
test("another tab's issue.page choice closes phone Details on the body without scrolling @webkit", async ({
  browser,
}) => {
  await phase(browser, seedTallSpec, async (page, { key, requirements }) => {
    await page.setViewportSize(viewportAt(390));
    await gotoIssue(page, presetPath(key, "spec"));
    const spec = issuePage(page).locator("[data-spec-tree]");
    await expect(spec, "the real Spec tree did not finish drawing").toBeVisible();
    await expect(
      spec.locator("[data-spec-statement]"),
      "the Spec tree did not draw the seeded requirement rows"
    ).toHaveCount(requirements.length);
    const second = await page.context().newPage();
    await second.goto("/settings");
    await settingsDrawn(second);
    const choice = second
      .getByRole("region", { name: "Preview" })
      .getByRole("checkbox", { exact: true, name: "New issue page" });
    await expect(choice, "the second tab did not read the stored outline choice").toBeChecked();
    await page.bringToFront();
    const main = page.getByRole("main");
    const opener = await main.evaluateHandle((element) => element);
    const scroller = await page.locator(":root").evaluateHandle((element) => element);
    await main.evaluate((element) => element.focus({ preventScroll: true }));
    await scroller.evaluate((box) => box.scrollTo({ behavior: "instant", top: 400 }));
    await nextFrames(page);
    await expect(main, "the persistent opener took no focus").toBeFocused();
    await page.keyboard.press("Shift+M");
    const dialog = page.getByRole("dialog", { exact: true, name: "Details" });
    await expect(dialog, "the row opened no phone margin dialog").toBeVisible();
    await expect(detailsClose(page), "the phone dialog took no focus").toBeFocused();
    const offsets = await scrollOffsets(page);
    const before = await offsets();
    expect(
      await scroller.evaluate((box) => box.scrollTop),
      "the scroll comparison started at the top"
    ).toBeGreaterThan(0);
    await choice.uncheck();
    await expect(choice, "the second tab kept the outline choice").not.toBeChecked();
    await expect(
      issuePage(page),
      "the stored choice did not replace the first tab's host"
    ).toHaveCount(0);
    await expect(dialog, "the stored choice left the phone dialog open").toHaveCount(0);
    await expect(main, "the host swap removed the persistent opener").toHaveCount(1);
    expect(
      await opener.evaluate((element) => element.isConnected),
      "the host swap disconnected the saved opener"
    ).toBe(true);
    await expectStillOnBody(
      page,
      offsets,
      before,
      "another tab replaced the open phone margin host"
    );
  });
});
