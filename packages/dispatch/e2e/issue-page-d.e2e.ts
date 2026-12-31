/** @stack real each row signs in for real and turns the new page on through that login's stored
 *  preference, and the view row's counts are the server's coverage, results and block reads of the
 *  seeded issue */
import { ISSUE_TAB_LABELS } from "../web/src/features/issue/issue-tab-list";
import { HEADER_SCROLLS_QUERY } from "../web/src/features/issue-page/identity-block";
import { presetPath } from "../web/src/features/issue-page/issue-address";
import { PRESET_NAMES, PRESET_ORDER, type Preset } from "../web/src/features/issue-page/page-words";
import {
  createAsk,
  createComment,
  createIssue,
  createIssueArtifact,
  createProject,
  createProjectDocument,
} from "./api";
import { expectMark, marginCard, markSpan } from "./editor";
import { acrossABreakpoint, nextFrames, openAt, scrollOffsets } from "./frames";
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
  openMenu,
  outlineControl,
  outlineSheet,
  phase,
  presetChooser,
  presetCount,
  presetMenu,
  presetMenuItem,
  presetRow,
  presetToggle,
  presetToggles,
  presetToolbar,
  viewportAt,
} from "./issue-page";
import { expectOpeningLanded, expectViewTookFocus, focusThePage, tree } from "./issue-page-g";
import { focusedNodeId } from "./issue-page-i";
import { seedTallSpec } from "./issue-page-j";
import { withIssuePage } from "./issue-page-option";
import { commentWithBody } from "./margin-helpers";
import { expect, type Locator, type Page, type Request, type Route, test } from "./test";
import { assertNoSidewaysScroll, assertPageFits, assertWhole } from "./unclipped";
import { asUser } from "./users";

const SPEC = `:::requirement{#r1}
The frame keeps the page's width.
:::

:::requirement{#r2}
The view row is one line at every width.
:::
`;

const SEEDED_COUNTS: Readonly<Record<Exclude<Preset, "dashboard" | "threads" | "graph">, number>> = {
  conversation: 0,
  decisions: 0,
  plan: 0,
  spec: 2,
  verification: 1,
};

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
    const inbox = await holdInboxCode(page);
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

    const columnWidth = (await boxOf(issuePage(page), "the page")).width;

    await expect(marginShell(page), "Details is open on a fresh load").toBeHidden();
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
    expect((await boxOf(issuePage(page), "the page")).width, "Details took a column").toBe(
      columnWidth
    );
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
    await expect(marginShell(page), "a load opened Details").toBeHidden();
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
    await expect(marginShell(page), "coming back to the issue found Details open").toBeHidden();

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
          outlineSheet(page).locator(":scope > div").last(),
          `the Outline sheet's scrolling box at ${width} px`
        );
        await page.keyboard.press("Escape");
        await expect(outlineSheet(page)).toHaveCount(0);
      }
    }
  });
});

const INBOX_CODE = "**/assets/inbox-surface-*.js";

async function holdInboxCode(page: Page) {
  const code = Promise.withResolvers<void>();
  const calls: Promise<void>[] = [];
  let request: Request | undefined;
  let continueFailure: { error: unknown } | undefined;
  const hold = (route: Route) => {
    request ??= route.request();
    const call = code.promise
      .then(() => route.continue())
      .catch((error: unknown) => {
        // Removing the last route can let Playwright handle the request first.
        if (
          error instanceof Error &&
          error.message === "route.continue: Route is already handled!"
        ) {
          return;
        }
        continueFailure ??= { error };
      });
    calls.push(call);
    return call;
  };
  async function release(): Promise<void> {
    try {
      await page.unroute(INBOX_CODE, hold);
    } finally {
      code.resolve();
      await Promise.all(calls);
    }
    if (continueFailure !== undefined) throw continueFailure.error;
  }

  await page.route(INBOX_CODE, hold);
  return {
    async expectFallback() {
      await expect
        .poll(() => request !== undefined, { message: "Inbox code was not held" })
        .toBe(true);
      await expect(
        page.getByTestId("main-content").locator('[aria-busy="true"]'),
        "the shell did not show its fallback while the Inbox code was held"
      ).toBeVisible();
    },
    async whileHeld(assertions: () => Promise<void>) {
      try {
        await assertions();
      } catch (error) {
        await release().catch(() => {});
        throw error;
      }
      await release();
    },
    async expectLoaded() {
      const response = await request?.response();
      expect(response?.ok(), "the released Inbox code did not respond").toBe(true);
      expect(await response?.finished(), "the released Inbox response did not finish").toBeNull();
      const url = request?.url();
      if (url === undefined) throw new Error("Inbox code was not held");
      await page.evaluate(async (module) => {
        await import(module);
      }, url);
    },
  };
}

// SLOW(>=2s): a signed-in page on a real stack, two navigations and the held Inbox code's release.
test("Back from the loading Inbox refocuses the addressed comment @phone", async ({
  browser,
}, info) => {
  const widths = info.project.name === "iphone" ? [390] : [390, 1440];
  for (const width of widths) {
    await test.step(`${width} px`, async () => {
      await phase(
        browser,
        async () => {
          await createProject({ key: "FRM", name: "Frame" });
          const { key } = await createIssue({
            project: "FRM",
            title: "A conversation to return to",
          });
          await createComment(key, { body: "The first comment." });
          const comment = await createComment(key, { body: "The comment to return to." });
          return { key, commentId: comment.id };
        },
        async (page, { key, commentId }) => {
          await page.setViewportSize(viewportAt(width));
          const inbox = await holdInboxCode(page);
          await inbox.whileHeld(async () => {
            await gotoIssue(page, `${presetPath(key, "conversation")}?comment=${commentId}`);
            expect(await page.evaluate(() => window.innerWidth)).toBe(width);
            await expect.poll(() => focusedNodeId(page)).toBe(commentId);
            const issueUrl = page.url();
            await tree(page).evaluate((outline) =>
              Reflect.set(window, "outlineBeforeBack", outline)
            );

            if (width === 390) {
              await page
                .locator("[data-issue-header]")
                .getByRole("button", { exact: true, name: "Open navigation" })
                .click();
            }
            const navigation =
              width === 390
                ? page.getByRole("dialog", { exact: true, name: "Navigation" })
                : iconRail(page);
            await navigation.getByRole("link", { exact: true, name: "Dispatch" }).click();
            await expect(page).toHaveURL((url) => url.pathname === "/");
            await inbox.expectFallback();
            await expect.poll(() => focusedNodeId(page)).not.toBe(commentId);

            await page.goBack();
            await expect(page).toHaveURL(issueUrl);
            await issueRead(page);
            expect(
              await tree(page).evaluate(
                (outline) => Reflect.get(window, "outlineBeforeBack") === outline
              ),
              "Back drew the issue page again rather than revealing the one the shell kept"
            ).toBe(true);
            await expect
              .poll(() => focusedNodeId(page), {
                message: "Back did not return focus to the addressed comment",
                timeout: 15_000,
              })
              .toBe(commentId);
          });
          await inbox.expectLoaded();
          await nextFrames(page);
          expect(await focusedNodeId(page), "the released Inbox code took the issue's focus").toBe(
            commentId
          );
          await page.keyboard.press("Shift");
          await focusThePage(page, commentId);
        }
      );
    });
  }
});

function addressOf(key: string, view: Preset): RegExp {
  return new RegExp(`${presetPath(key, view)}$`);
}

function rowControls(page: Page): Promise<{ height: number; text: string; width: number }[]> {
  return filterRow(page)
    .locator("button, a, input, select")
    .evaluateAll((all) =>
      all
        .filter((control) => control.closest('[role="menu"], [role="dialog"]') === null)
        .map((control) => {
          const { height, width } = control.getBoundingClientRect();
          return { height, text: (control as HTMLElement).innerText.trim(), width };
        })
    );
}

// If this test fails because it is brittle, delete it.
test("the controls are toggles with an address each, and the t chords reach them @phone", async ({
  browser,
}) => {
  test.setTimeout(180_000);
  await phase(browser, seedFrame, async (page, { key }) => {
    await gotoIssue(page, `/issues/${key}/conversation`);

    await expect(presetToolbar(page), "no toolbar named Filters holds the controls").toHaveCount(1);
    await expect(presetToggles(page)).toHaveCount(PRESET_ORDER.length);
    const expectedNames = PRESET_ORDER.map((preset) => PRESET_NAMES[preset]);
    expect(
      await presetToggles(page).evaluateAll((buttons) =>
        buttons.map((button) => button.querySelector("[data-preset-name]")?.textContent ?? "")
      ),
      `the row's controls are not ${expectedNames.join(", ")}`
    ).toEqual(expectedNames);
    for (const preset of PRESET_ORDER) {
      const toggle = presetToggle(page, preset);
      await expect(toggle, `no toggle named ${PRESET_NAMES[preset]}`).toHaveCount(1);
      await expect(toggle).toHaveAttribute(
        "aria-pressed",
        preset === "conversation" ? "true" : "false"
      );
      if (preset === "dashboard" || preset === "conversation") continue;
      if (preset === "threads") {
        await expect(presetCount(page, preset), `${preset} draws a count`).toHaveCount(0);
        continue;
      }
      await expect(presetCount(page, preset)).toHaveText(String(SEEDED_COUNTS[preset]));
      await expect(
        toggle,
        `${PRESET_NAMES[preset]} is not described by its count`
      ).toHaveAccessibleDescription(new RegExp(`^${SEEDED_COUNTS[preset]}\\b`));
    }
    await expect(presetCount(page, "conversation"), "Conversation drew a count").toHaveCount(0);
    await expect(presetToggle(page, "conversation")).toHaveAccessibleDescription("");

    for (const view of ["spec", "verification", "plan", "decisions"] as const) {
      await presetToggle(page, view).click();
      await expect(page).toHaveURL(addressOf(key, view));
      for (const other of PRESET_ORDER) {
        await expect(presetToggle(page, other)).toHaveAttribute(
          "aria-pressed",
          other === view ? "true" : "false"
        );
      }
      await presetToggle(page, view).click();
      await expect(page).toHaveURL(addressOf(key, "conversation"));
      await expect(presetToggle(page, "conversation")).toHaveAttribute("aria-pressed", "true");
    }
    for (const view of PRESET_ORDER) {
      await gotoIssue(page, presetPath(key, view));
      await expect(presetToggle(page, view)).toHaveAttribute("aria-pressed", "true");
    }
    await gotoIssue(page, `/issues/${key}/collaborators`);
    await expect(marginShell(page)).toBeVisible();
    await closeDetails(page);
    await presetToggle(page, "conversation").click();
    await expect(page).toHaveURL(addressOf(key, "conversation"));

    expect(
      await presetToggles(page).evaluateAll(
        (buttons) => buttons.filter((button) => (button as HTMLElement).tabIndex === 0).length
      ),
      "the toolbar is not one tab stop"
    ).toBe(1);
    await presetToggle(page, "conversation").focus();
    await page.keyboard.press("ArrowRight");
    await expect(presetToggle(page, "spec")).toBeFocused();
    await page.keyboard.press("End");
    await expect(presetToggle(page, PRESET_ORDER[PRESET_ORDER.length - 1])).toBeFocused();
    await page.keyboard.press("Home");
    await expect(presetToggle(page, PRESET_ORDER[0])).toBeFocused();
    await page.keyboard.press("ArrowLeft");
    await expect(presetToggle(page, PRESET_ORDER[PRESET_ORDER.length - 1])).toBeFocused();

    await filterRow(page).getByRole("button", { exact: true, name: "Keys" }).click();
    const keys = page.getByRole("dialog", { name: "Keyboard shortcuts" });
    await expect(keys).toBeVisible();
    for (const view of ["spec", "verification", "plan", "decisions"] as const) {
      await expect(keys).toContainText(`Turn the ${PRESET_NAMES[view]} filter on or off`);
    }
    await expect(keys).toContainText(`${PRESET_NAMES.conversation}: turn every filter off`);
    await page.keyboard.press("Escape");
    await expect(keys).toBeHidden();

    for (const [second, view] of [
      ["s", "spec"],
      ["k", "verification"],
      ["p", "plan"],
      ["d", "decisions"],
      ["c", "conversation"],
    ] as const) {
      await focusThePage(page);
      await page.keyboard.press("t");
      await page.keyboard.press(second);
      await expect(page, `t ${second} did not open ${PRESET_NAMES[view]}`).toHaveURL(
        addressOf(key, view)
      );
      await expect(presetToggle(page, view)).toHaveAttribute("aria-pressed", "true");
      if (view === "conversation" || SEEDED_COUNTS[view] > 0) {
        await expectViewTookFocus(page);
      }
    }
    await focusThePage(page);
    await page.keyboard.press("t");
    await page.keyboard.press("s");
    await expect(page).toHaveURL(addressOf(key, "spec"));
    await expectViewTookFocus(page);
    await focusThePage(page);
    await page.keyboard.press("t");
    await page.keyboard.press("s");
    await expect(page, "t s on Spec did not turn it off").toHaveURL(addressOf(key, "conversation"));
    await expect(presetToggle(page, "conversation")).toHaveAttribute("aria-pressed", "true");

    for (const width of [1279, 390]) {
      await page.setViewportSize(viewportAt(width));
      await gotoIssue(page, presetPath(key, "spec"));
      await expect(
        presetChooser(page),
        `the one control does not name Spec and its count at ${width} px`
      ).toHaveAccessibleName(new RegExp(`^${PRESET_NAMES.spec} ${SEEDED_COUNTS.spec}\\b`));
      await presetChooser(page).click();
      await expect(openMenu(page)).toHaveCount(1);
      await expect(
        presetMenu(page).getByRole("radio"),
        "the menu does not hold every view"
      ).toHaveCount(PRESET_ORDER.length);
      for (const preset of PRESET_ORDER) {
        await expect(presetMenuItem(page, preset)).toBeChecked({ checked: preset === "spec" });
      }
      await page.keyboard.press("Escape");
      await expect(openMenu(page)).toHaveCount(0);
      await expect(presetChooser(page), "Escape left the focus off the one control").toBeFocused();
      await presetChooser(page).click();
      await presetMenuItem(page, "spec").click();
      await expect(openMenu(page)).toHaveCount(0);
      await expect(page, "the checked item turned Spec off").toHaveURL(addressOf(key, "spec"));
      await expect(presetChooser(page), "a chosen item left the focus nowhere").toBeFocused();
      await gotoIssue(page, `/issues/${key}/collaborators`);
      await expect(marginShell(page)).toBeVisible();
      await closeDetails(page);
      await presetChooser(page).click();
      await presetMenuItem(page, "conversation").click();
      await expect(page).toHaveURL(addressOf(key, "conversation"));
    }
    await presetChooser(page).click();
    await expect(openMenu(page)).toHaveCount(1);
    await outlineControl(page).click();
    await expect(outlineSheet(page)).toHaveCount(1);
    await expect(openMenu(page), "opening the sheet left the menu open under it").toHaveCount(0);
    await page.keyboard.press("Escape");
    await expect(outlineSheet(page), "Escape in the sheet did not close it").toHaveCount(0);
    await expect(openMenu(page), "Escape in the sheet opened the menu again").toHaveCount(0);
    await presetChooser(page).click();
    await expect(openMenu(page)).toHaveCount(1);
    await page.keyboard.press("Escape");
    await expect(openMenu(page)).toHaveCount(0);
    for (const width of [1023, 390]) {
      await openAt(page, viewportAt(width), `/issues/${key}/conversation`, true);
      await expect(outlineControl(page), `no Outline control at ${width} px`).toHaveCount(1);
    }

    for (const [index, width] of PHONE_FIRST.entries()) {
      const previous = PHONE_FIRST[index - 1];
      if (previous !== undefined) {
        await openAt(
          page,
          viewportAt(width),
          `/issues/${key}/conversation`,
          acrossABreakpoint(previous, width)
        );
      }
      await assertPageFits(page);
      await expect(filterRow(page)).toBeVisible();
      const controls = await rowControls(page);
      expect(controls.length, `no view controls at ${width} px`).toBeGreaterThan(0);
      for (const control of controls) {
        expect(
          control.height,
          `"${control.text}" is under 24 px tall at ${width} px`
        ).toBeGreaterThanOrEqual(24);
        expect(
          control.width,
          `"${control.text}" is under 24 px wide at ${width} px`
        ).toBeGreaterThanOrEqual(24);
      }
      const named = filterRow(page).locator("button:visible");
      for (let at = 0; at < (await named.count()); at += 1) {
        const words = await named.nth(at).evaluate((control: HTMLElement) => {
          let text = control.innerText;
          for (const hidden of control.querySelectorAll<HTMLElement>('[aria-hidden="true"]')) {
            text = text.replace(hidden.innerText, " ");
          }
          return text.replace(/\s+/g, " ").trim();
        });
        if (words === "") continue;
        await expect(
          named.nth(at),
          `"${words}" is not inside its control's name`
        ).toHaveAccessibleName(new RegExp(words.replace(/[.*+?^${}()|[\]\\]/g, "\\$&")));
      }
    }

    for (const [width, stays] of [
      [390, true],
      [1440, false],
    ] as const) {
      await page.setViewportSize(viewportAt(width));
      await gotoIssue(page, `/issues/${key}/conversation`);
      await expectOpeningLanded(page);
      await page.evaluate(() => window.scrollTo(0, document.documentElement.scrollHeight));
      const row = await boxOf(filterRow(page), "the view row");
      if (stays) expect(Math.round(row.y), "the row left the top at 390 px").toBe(0);
      else expect(row.y, "the row stayed at the top at 1440 px").toBeLessThan(0);
    }
  });
});

// If this test fails because it is brittle, delete it.
test("at 760 px the header scrolls away and the view row stays at the top of a scrolled page", async ({
  browser,
}) => {
  await phase(browser, seedFrame, async (page, { key }) => {
    await page.setViewportSize(viewportAt(760));
    await gotoIssue(page, `/issues/${key}/conversation`);
    expect(
      await page.evaluate((query) => window.matchMedia(query).matches, HEADER_SCROLLS_QUERY),
      `${HEADER_SCROLLS_QUERY} does not match at 760 px`
    ).toBe(true);
    const band = await filterRow(page).evaluate((row) => {
      for (let at: Element | null = row; at !== null; at = at.parentElement) {
        const style = getComputedStyle(at);
        if (style.position === "sticky") {
          return { height: at.getBoundingClientRect().height, top: style.top };
        }
      }
      return null;
    });
    expect(band, "the view row has no sticky box at 760 px").not.toBeNull();
    expect(band?.top, "the view row's sticky box is not at the top of the screen").toBe("0px");
    expect(band?.height ?? 0, "the band that stays is 0 px tall at 760 px").toBeGreaterThan(0);
    expect(
      await presetRow(page).evaluate((control) => getComputedStyle(control).flexGrow),
      "the one control does not fill the row at 760 px"
    ).toBe("1");

    await page.evaluate(() => window.scrollTo(0, document.documentElement.scrollHeight));
    await expect
      .poll(() => page.evaluate(() => window.scrollY), {
        message: "the page did not scroll at 760 px",
      })
      .toBeGreaterThan(0);
    const row = await boxOf(filterRow(page), "the view row");
    expect(Math.round(row.y), "the row left the top at 760 px").toBe(0);
  });
});

async function scrollYInTwoFrames(page: Page): Promise<number> {
  return page.evaluate(() => {
    const { promise, resolve } = Promise.withResolvers<number>();
    requestAnimationFrame(() => requestAnimationFrame(() => resolve(window.scrollY)));
    return promise;
  });
}

// SLOW(>=2s): a seeded frame, then the menu opened and pressed closed at two widths.
// If this test fails because it is brittle, delete it.
test("below 1280 px a second press on the view chooser's control closes its menu with the focus on the control @firefox @webkit", async ({
  browser,
}) => {
  await phase(browser, seedFrame, async (page, { key }) => {
    for (const width of [1279, 390]) {
      await page.setViewportSize(viewportAt(width));
      await gotoIssue(page, presetPath(key, "spec"));
      await presetChooser(page).click();
      await expect(openMenu(page)).toHaveCount(1);
      await expect(
        presetMenuItem(page, "spec"),
        `at ${width} px the menu did not take the focus on the view that is on`
      ).toBeFocused();
      await presetChooser(page).click();
      await expect(
        openMenu(page),
        `at ${width} px the second press left the menu open`
      ).toHaveCount(0);
      await expect(
        presetChooser(page),
        `at ${width} px the second press on the control left the focus off it`
      ).toBeFocused();
    }
  });
});

// SLOW(>=2s): a seeded frame, then the menu and the sheet opened and closed at two widths.
// If this test fails because it is brittle, delete it.
test("below 1024 px Outline pressed while the view chooser's menu is open opens the sheet, and Escape gives the focus back to Outline @webkit", async ({
  browser,
}) => {
  await phase(browser, seedFrame, async (page, { key }) => {
    for (const width of [1023, 390]) {
      await page.setViewportSize(viewportAt(width));
      await gotoIssue(page, presetPath(key, "conversation"));
      await presetChooser(page).click();
      await expect(openMenu(page)).toHaveCount(1);
      const outline = outlineControl(page);
      await outline.evaluate((button) =>
        button.addEventListener("mousedown", (event) => event.preventDefault())
      );
      await outline.click();
      const sheet = outlineSheet(page);
      await expect(sheet).toBeVisible();
      await expect(
        openMenu(page),
        `at ${width} px the press on Outline left the view chooser's menu open`
      ).toHaveCount(0);

      await page.keyboard.press("Escape");
      await expect(sheet).toHaveCount(0);
      await expect(
        outline,
        `at ${width} px the sheet's Escape left the focus off Outline`
      ).toBeFocused();
    }
  });
});

// If this test fails because it is brittle, delete it.
test("below 1280 px Space on the view that is on closes the view chooser's menu with the focus on the control and changes nothing, as Enter does @firefox @webkit", async ({
  browser,
}) => {
  await phase(browser, seedFrame, async (page, { key }) => {
    for (const width of [1279, 390]) {
      await page.setViewportSize(viewportAt(width));
      for (const close of ["Enter", " "] as const) {
        const name = close === " " ? "Space" : close;
        await gotoIssue(page, presetPath(key, "spec"));
        await presetChooser(page).focus();
        await page.keyboard.press("Enter");
        await expect(openMenu(page)).toHaveCount(1);
        await expect(presetMenuItem(page, "spec")).toBeFocused();
        await page.keyboard.press(close);
        await expect(
          openMenu(page),
          `at ${width} px ${name} on the view that is on left the menu open`
        ).toHaveCount(0);
        await expect(
          presetChooser(page),
          `at ${width} px ${name} on the view that is on left the focus off the control`
        ).toBeFocused();
        await expect(page).toHaveURL(addressOf(key, "spec"));
      }
    }
  });
});

// If this test fails because it is brittle, delete it.
test("at 390 px a focus that enters the view row leaves a scrolled page where it is: Escape in the view menu, Tab and the Outline sheet's Close", async ({
  browser,
}) => {
  await phase(browser, seedFrame, async (page, { key }) => {
    await page.setViewportSize(viewportAt(390));
    await gotoIssue(page, `/issues/${key}/conversation`);
    await page.evaluate(() => window.scrollTo(0, document.documentElement.scrollHeight));
    await expect
      .poll(() => page.evaluate(() => window.scrollY), {
        message: "the page did not scroll at 390 px",
      })
      .toBeGreaterThan(0);
    const from = await scrollYInTwoFrames(page);
    const padding = await page.evaluate(
      () => getComputedStyle(document.documentElement).scrollPaddingTop
    );
    const chooser = await boxOf(presetChooser(page), "the one control");
    expect(
      chooser.y,
      `the one control does not stand in the ${padding} the scroll padding keeps clear`
    ).toBeLessThan(Number.parseFloat(padding));
    const stays = async (what: string) =>
      expect(await scrollYInTwoFrames(page), `${what} moved the page`).toBe(from);
    const pressChooser = () =>
      page.mouse.click(chooser.x + chooser.width / 2, chooser.y + chooser.height / 2);

    await pressChooser();
    await expect(presetMenuItem(page, "conversation")).toBeFocused();
    await stays("opening the view menu");
    await page.keyboard.press("Escape");
    await expect(openMenu(page)).toHaveCount(0);
    await expect(presetChooser(page), "Escape left the focus off the one control").toBeFocused();
    await stays("Escape in the view menu");

    await page.keyboard.press("Tab");
    await expect(outlineControl(page), "Tab did not move on to Outline").toBeFocused();
    await stays("Tab into Outline");
    await page.keyboard.press("Shift+Tab");
    await expect(presetChooser(page), "Shift+Tab did not move back").toBeFocused();
    await stays("Shift+Tab into the one control");

    await page.keyboard.press("Tab");
    await page.keyboard.press("Enter");
    await expect(outlineSheet(page)).toHaveCount(1);
    await outlineSheet(page).getByRole("button", { exact: true, name: "Close" }).click();
    await expect(outlineSheet(page)).toHaveCount(0);
    await expect(outlineControl(page), "the sheet left the focus off Outline").toBeFocused();
    await stays("closing the Outline sheet");

    await pressChooser();
    await expect(openMenu(page)).toHaveCount(1);
    const margins = await filterRow(page).evaluate((row) =>
      [...row.querySelectorAll("button, a[href], input, select, [tabindex]")].map(
        (control) => getComputedStyle(control).scrollMarginTop
      )
    );
    expect(margins.length, "the view row holds no control").toBeGreaterThan(0);
    expect(
      new Set(margins),
      "a control of the view row takes no top scroll margin of minus the padding"
    ).toEqual(new Set([`-${padding}`]));
    await stays("opening the view menu again");
    await expect(
      presetMenu(page).getByRole("radio"),
      "the view menu does not hold every view"
    ).toHaveCount(PRESET_ORDER.length);
    for (const preset of PRESET_ORDER) {
      await presetMenuItem(page, preset).focus();
      await expect(presetMenuItem(page, preset)).toBeFocused();
      await stays(`a focus on ${PRESET_NAMES[preset]} in the view menu`);
    }
  });
});

const MANY_ROWS = 5000;

const RECALCULATED_FOR_ONE_ROW = 100;

// If this test fails because it is brittle, delete it.
test("adding one row to a page of many rows recalculates the style of that row alone, not of the whole page", async ({
  browser,
}) => {
  await phase(browser, seedFrame, async (page, { key }) => {
    for (const width of [390, 1440]) {
      await page.setViewportSize(viewportAt(width));
      await gotoIssue(page, `/issues/${key}/conversation`);
      const elements = await issuePage(page).evaluate((root, many) => {
        const list = document.createElement("ol");
        list.id = "e2e-many-rows";
        for (let at = 0; at < many; at += 1) {
          const row = document.createElement("li");
          row.textContent = `row ${at}`;
          list.append(row);
        }
        root.append(list);
        getComputedStyle(list.lastElementChild ?? list).color;
        return document.getElementsByTagName("*").length;
      }, MANY_ROWS);
      await browser.startTracing(page, { categories: ["devtools.timeline"] });
      await page.evaluate(() => {
        const row = document.createElement("li");
        row.setAttribute("data-added", "");
        document.getElementById("e2e-many-rows")?.append(row);
        getComputedStyle(row).color;
      });
      const trace = JSON.parse((await browser.stopTracing()).toString()) as {
        traceEvents: { args?: { elementCount?: number }; name: string }[];
      };
      const recalculations = trace.traceEvents.filter((event) => event.name === "UpdateLayoutTree");
      expect(recalculations.length, "the trace read no style recalculation").toBeGreaterThan(0);
      const recalculated = recalculations.reduce(
        (sum, event) => sum + (event.args?.elementCount ?? 0),
        0
      );
      expect(
        recalculated,
        `adding one row recalculated the style of ${recalculated} elements of the page's ${elements} at ${width} px`
      ).toBeLessThan(RECALCULATED_FOR_ONE_ROW);
    }
  });
});

// SLOW(>=2s): a seeded frame, a load waited on until the outline puts the focus on the
// If this test fails because it is brittle, delete it.
test("from an address that names a node, a press on Spec, on Decisions and on Verification's count moves to each view's address, one history entry each, and leaves the focus where it was", async ({
  browser,
}) => {
  await phase(browser, seedFrame, async (page, { key }) => {
    await gotoIssue(page, `/issues/${key}#b-r1`);
    await expect(page).toHaveURL(new RegExp(`/issues/${key}#b-r1$`));
    await expectOpeningLanded(page);
    await page.keyboard.press("Shift");
    const holder = iconRail(page).getByRole("link", { exact: true, name: key.split("-")[0] });
    await holder.focus();
    await expect(holder, "the icon rail's project link took no focus").toBeFocused();
    const entries = () => page.evaluate(() => window.history.length);
    const before = await entries();
    await presetToggle(page, "spec").click();
    await expect(page, "a press on Spec did not move to Spec's address").toHaveURL(
      addressOf(key, "spec")
    );
    expect(await entries(), "a press on Spec added no history entry").toBe(before + 1);
    await expect(holder, "a press on Spec took the focus").toBeFocused();
    await presetToggle(page, "decisions").click();
    await expect(page, "a press on Decisions did not move to Decisions' address").toHaveURL(
      addressOf(key, "decisions")
    );
    expect(await entries(), "a press on Decisions added no history entry").toBe(before + 2);
    await expect(holder, "a press on Decisions took the focus").toBeFocused();
    await presetCount(page, "verification").click();
    await expect(page, "a press on Verification's count did not move to its address").toHaveURL(
      addressOf(key, "verification")
    );
    expect(await entries(), "a press on Verification's count added no history entry").toBe(
      before + 3
    );
    await expect(holder, "a press on Verification's count took the focus").toBeFocused();
  });
});

// If this test fails because it is brittle, delete it.
test("at 390 px a press on Details' text keeps the focus in the sheet, and Shift+M then closes it", async ({
  browser,
}) => {
  await phase(browser, seedFrame, async (page, { key }) => {
    await page.setViewportSize(viewportAt(390));
    await gotoIssue(page, `/issues/${key}/conversation`);
    await expectOpeningLanded(page);
    await focusThePage(page);
    await page.keyboard.press("Shift+M");
    const phoneDetails = page.getByRole("dialog", { exact: true, name: "Details" });
    await expect(phoneDetails, "Shift+M did not open the phone's Details").toBeVisible();
    await expect(detailsClose(page)).toBeFocused();
    await phoneDetails.getByRole("heading", { exact: true, name: "Details" }).click();
    expect(
      await phoneDetails.evaluate((sheet) => sheet.contains(document.activeElement)),
      "a press on Details' text took the focus out of the sheet"
    ).toBe(true);
    await page.keyboard.press("Shift+M");
    await expect(
      phoneDetails,
      "Shift+M after a press on Details' text did not close the sheet"
    ).toBeHidden();
  });
});

async function seedTodaysPage(): Promise<{ key: string }> {
  await createProject({ key: "OFF", name: "Today" });
  const target = await createIssue({ project: "OFF", title: "The issue the spec links" });
  const issue = await createIssue({
    project: "OFF",
    spec: `See [the other issue](dispatch://${target.key}) for context.\n`,
    title: "A reader with the preference off",
  });
  return { key: issue.key };
}

// If this test fails because it is brittle, delete it.
test("a reader with the preference off keeps today's shell on the issue page", async ({
  browser,
}) => {
  const { key } = await seedTodaysPage();
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.setViewportSize({ height: 900, width: 1440 });
    await page.goto(`/issues/${key}/spec`);
    await expect(page.getByTestId("main-content")).toBeVisible();
    await expect(iconRail(page), "today's issue page draws the rail").toHaveCount(0);
    await expect(
      page.getByRole("complementary", { exact: true, name: "Navigation" }),
      "today's issue page lost its sidebar"
    ).toBeVisible();
    await expect(marginShell(page), "today's issue page lost its margin column").toBeVisible();
    await expect(marginShell(page).getByRole("tab", { name: "Comments" })).toBeVisible();
    await expect(marginResizeHandle(page)).toHaveCount(1);
    await focusThePage(page);
    await page.keyboard.press("Shift+M");
    await expect(page.getByTestId("margin-rail"), "Shift+M did not fold the margin").toBeVisible();
    await page.keyboard.press("Shift+M");
    await expect(page.getByTestId("margin-rail")).toHaveCount(0);
    const reference = page.locator("[data-dispatch-href]").first();
    await expect(reference).toBeVisible();
    await reference.hover();
    await expect(page.getByRole("tooltip"), "a hover opened no card on today's page").toBeVisible();

    const held = Promise.withResolvers<void>();
    await page.route("**/assets/IssuePage-*.js", async (route) => {
      await held.promise;
      await route.continue();
    });
    const arrival = page.goto(`/issues/${key}`).catch(() => undefined);
    const tabs = page.locator('[aria-busy="true"] [role="tablist"]');
    await expect(tabs).toBeVisible();
    expect(
      (await tabs.innerText())
        .split("\n")
        .map((word) => word.trim())
        .filter((word) => word !== ""),
      "today's skeleton does not name its nine tabs"
    ).toEqual([...ISSUE_TAB_LABELS]);
    held.resolve();
    await arrival;
  } finally {
    await alice.close();
  }
});

const ISSUE_PANEL = "[data-details]";

// If this test fails because it is brittle, delete it.
test("a project document page draws its margin, and none of the issue page's panel", async ({
  browser,
}) => {
  await createProject({ key: "DOC", name: "Documents" });
  const document = await createProjectDocument("DOC", {
    content: "# The handbook\n\nIts margin is the margin every document page has.\n",
    name: "handbook.md",
  });
  const alice = await asUser(browser, "alice");
  try {
    await withIssuePage(alice, "alice");
    const page = await alice.newPage();
    await page.setViewportSize({ height: 900, width: 1440 });
    await page.goto(`/projects/DOC/documents/${document.artifact.slug}`);
    await expect(page.getByRole("heading", { level: 1, name: "The handbook" })).toBeVisible();
    await expect(iconRail(page), "a project document page draws the rail").toHaveCount(0);
    await expect(page.getByTestId("desktop-margin-shell")).toHaveCount(1);
    await expect(page.getByTestId("margin-sheet")).toBeVisible();
    await expect(page.getByRole("tab", { name: "Comments" })).toBeVisible();
    await expect(page.getByLabel("Resize margin")).toHaveCount(1);
    await expect(page.locator(ISSUE_PANEL)).toHaveCount(0);
  } finally {
    await alice.close();
  }
});

// If this test fails because it is brittle, delete it.
test("the Inbox keeps its margin-less layout", async ({ browser }) => {
  await createProject({ key: "INB", name: "Inbox" });
  await createIssue({ project: "INB", spec: SPEC, title: "An issue to list" });
  const alice = await asUser(browser, "alice");
  try {
    await withIssuePage(alice, "alice");
    const page = await alice.newPage();
    await page.setViewportSize({ height: 900, width: 1440 });
    await page.goto("/");
    await expect(page.getByTestId("main-content")).toBeVisible();
    await expect(iconRail(page), "the Inbox draws the rail").toHaveCount(0);
    await expect(page.getByTestId("desktop-margin-shell")).toHaveCount(0);
    await expect(page.locator(ISSUE_PANEL)).toHaveCount(0);
  } finally {
    await alice.close();
  }
});

// If this test fails because it is brittle, delete it.
test("an Agents page keeps its margin-less layout", async ({ browser }) => {
  const alice = await asUser(browser, "alice");
  try {
    await withIssuePage(alice, "alice");
    const page = await alice.newPage();
    await page.setViewportSize({ height: 900, width: 1440 });
    await page.goto("/agents");
    await expect(page.getByTestId("main-content")).toBeVisible();
    await expect(iconRail(page), "the Agents page draws the rail").toHaveCount(0);
    await expect(page.getByTestId("desktop-margin-shell")).toHaveCount(0);
    await expect(page.locator(ISSUE_PANEL)).toHaveCount(0);
  } finally {
    await alice.close();
  }
});

// If this test fails because it is brittle, delete it.
test("the issue page's skeleton fits a phone and names no tab @phone", async ({ browser }) => {
  await phase(browser, seedFrame, async (page, { key }) => {
    for (const width of PHONE_FIRST) {
      await page.setViewportSize(viewportAt(width));
      const held = Promise.withResolvers<void>();
      const hold = async (route: Route) => {
        await held.promise;
        await route.continue();
      };
      await page.route("**/assets/IssuePage-*.js", hold);
      const arrival = page.goto(`/issues/${key}`).catch(() => undefined);
      const skeleton = page.getByTestId("main-content").locator('[aria-busy="true"]');
      await expect(skeleton).toBeVisible();
      expect(
        (await skeleton.innerText()).trim(),
        `the frame's skeleton names a tab at ${width} px`
      ).toBe("");
      await expect(skeleton.locator('[role="toolbar"] > *')).toHaveCount(5);
      const layout = await page.evaluate(() => ({
        client: document.documentElement.clientWidth,
        scroll: document.documentElement.scrollWidth,
      }));
      expect(
        layout.scroll,
        `the skeleton made the page ${layout.scroll}px wide in a ${layout.client}px viewport`
      ).toBeLessThanOrEqual(layout.client);
      held.resolve();
      await arrival;
      await page.unroute("**/assets/IssuePage-*.js", hold);
    }
  });
});

// SLOW(>=2s): seeds sixty requirements and changes the reader in another tab.
test("another tab's issue.page choice keeps the phone sidebar and references without scrolling @webkit", async ({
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
    await expect(page.locator("[data-issue-references]")).toHaveCount(1);
    await expect(page.locator("[data-issue-sidebar]")).toHaveCount(1);
    const dialog = page.getByRole("dialog", { exact: true, name: "Details" });
    await expect(dialog).toHaveCount(0);
    const offsets = await scrollOffsets(page);
    const before = await offsets();
    expect(
      await scroller.evaluate((box) => box.scrollTop),
      "the scroll comparison started at the top"
    ).toBeGreaterThan(0);
    const flow = await page.evaluateHandle(() => {
      const changes: Array<{
        anchor: string;
        reader: string;
        range: number;
        top: number;
      }> = [];
      const observe = () => {
        const view = document.documentElement;
        const next = {
          anchor: view.style.overflowAnchor,
          reader: document.querySelector("[data-issue-page]") === null ? "tabs" : "outline",
          range: view.scrollHeight - view.clientHeight,
          top: view.scrollTop,
        };
        const previous = changes.at(-1);
        if (JSON.stringify(previous) !== JSON.stringify(next)) changes.push(next);
      };
      observe();
      new MutationObserver(observe).observe(document.documentElement, {
        attributeFilter: ["style"], attributes: true, childList: true, subtree: true,
      });
      addEventListener("scroll", observe);
      return changes;
    });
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
    await expect(page.locator("[data-issue-references]")).toHaveCount(1);
    await expect(page.locator("[data-issue-sidebar]")).toHaveCount(1);
    await nextFrames(page);
    const after = await offsets();
    console.log("PHONE_SWAP", JSON.stringify({ before, after, flow: await flow.jsonValue() }));
    expect(before.window[1]).toBe(400);
    expect(after, "the page or a box scrolled during a same-entry swap").toEqual(before);
    await expect(main).toBeFocused();
    await page.mouse.move(200, 500);
    await page.mouse.wheel(0, 120);
    await expect.poll(() => page.evaluate(() => window.scrollY)).toBeGreaterThan(400);
    await expect.poll(() => scroller.evaluate((box) => (box as HTMLElement).style.overflowAnchor)).toBe("");
  });
});


test("another tab's issue.page choice keeps a nested scrolled thread, live draft and expanded sidebar footer @webkit", async ({ browser }, info) => {
  test.slow();
  await phase(browser, async () => {
    await createProject({ key: "CRM", name: "Margin reader" });
    const parent = await createIssue({ project: "CRM", title: "Architecture", spec: "Read the margin carefully." });
    const child = await createIssue({ project: "CRM", title: "Detail", parent: parent.key });
    const thread = await createComment(parent.key, { body: "Which reader?", anchor: { artifact: "spec", quote: "margin" } });
    const reply = await createComment(parent.key, { body: "Both readers. " + "Coverage of the actual scroll container. ".repeat(80), reply_to: thread.id });
    return { key: parent.key, child: child.key, root: thread.id, reply: reply.id };
  }, async (page, { key, child, root, reply }) => {
    await page.setViewportSize({ width: 1600, height: 800 });
    await gotoIssue(page, `/issues/${key}/spec?comment=${root}`);
    const second = await page.context().newPage();
    await second.goto("/settings");
    const choice = second.getByRole("checkbox", { name: "New issue page", exact: true });
    await expect(choice).toBeChecked();
    await page.bringToFront();
    const footer = page.locator("[data-issue-references]");
    const toggle = footer.getByRole("button", { name: /^Referenced by/ });
    await toggle.click();
    await expect(footer.getByText(child, { exact: false }).first()).toBeVisible();
    const thread = page.getByTestId(`margin-comment-${root}`);
    await expect(thread).toBeVisible();
    if (await thread.getAttribute("aria-expanded") !== "true") {
      await thread.getByRole("button", { expanded: false }).first().click();
    }
    const field = thread.getByRole("textbox", { name: "Reply" });
    const draft = "Still editing in the same thread";
    await field.fill(draft);
    await expect(thread.getByText(/^Both readers\./).first()).toBeVisible();
    await field.click({ trial: true });
    const clear = () => field.evaluate((box) => {
      const rect = box.getBoundingClientRect();
      return [0.15, 0.5, 0.85].every((x) => box.contains(document.elementFromPoint(rect.left + rect.width * x, rect.top + rect.height / 2)));
    });
    expect(await clear(), "something covers the live reply field").toBe(true);
    await page.screenshot({ path: info.outputPath("outline-thread-clear.png") });
    const margin = page.locator("#review-margin");
    const before = await margin.evaluate((node) => {
      node.scrollTop = 140;
      return node.scrollTop;
    });
    expect(before).toBeGreaterThan(0);
    await nextFrames(page);
    expect(await margin.evaluate((node) => node.scrollTop), "the margin moved before the reader swap").toBe(before);
    for (const outline of [false, true]) {
      const previous = await footer.elementHandle();
      await choice.setChecked(outline);
      await expect(issuePage(page)).toHaveCount(outline ? 1 : 0);
      await expect(toggle).toHaveAttribute("aria-expanded", "true");
      await expect(footer.getByText(child, { exact: false }).first()).toBeVisible();
      expect(await previous.evaluate((node) => node.isConnected)).toBe(false);
      await expect(thread).toHaveAttribute("aria-expanded", "true");
      await expect(field).toHaveValue(draft);
      await expect(thread.getByText(/^Both readers\./).first()).toBeVisible();
      await nextFrames(page);
      const after = await margin.evaluate((node) => node.scrollTop);
      console.log("NESTED_SIDEBAR_SWAP", { outline, root, reply, before, after });
      expect(after).toBe(before);
      await margin.hover();
      await page.mouse.wheel(0, 200);
      await expect.poll(() => margin.evaluate((node) => node.scrollTop)).toBeGreaterThan(before);
      await margin.evaluate((node, value) => { node.scrollTop = value; }, before);
      await nextFrames(page);
      expect(await margin.evaluate((node) => node.scrollTop)).toBe(before);
    }
    await field.click({ trial: true });
    expect(await clear()).toBe(true);
  });
});

async function seedReaderLinks() {
  await createProject({ key: "JMP", name: "Reader navigation" });
  const issue = await createIssue({
    project: "JMP",
    spec: "Read the first section, then the second section.",
    title: "Read both sections",
  });
  const child = await createIssue({ parent: issue.key, project: "JMP", title: "Check the links" });
  const source = await createIssue({
    project: "JMP",
    spec: "Open this passage when following the reference.",
    title: "The citing document",
  });
  const entry = await createComment(issue.key, {
    anchor: { artifact: "spec", quote: "first" },
    body: "First section thread",
  });
  const other = await createComment(issue.key, {
    anchor: { artifact: "spec", quote: "second" },
    body: "Second section thread",
  });
  const cited = await createComment(source.key, {
    anchor: { artifact: "spec", quote: "passage" },
    body: `Compare dispatch://${issue.key} before editing.`,
  });
  return { child, cited, entry, issue, other, source };
}

async function switchToTabs(page: Page, { entry, issue }: Awaited<ReturnType<typeof seedReaderLinks>>) {
  await page.setViewportSize({ height: 800, width: 1600 });
  await gotoIssue(page, `/issues/${issue.key}/spec?comment=${entry.id}`);
  const settings = await page.context().newPage();
  await settings.goto("/settings");
  const choice = settings.getByRole("checkbox", { exact: true, name: "New issue page" });
  await expect(choice).toBeChecked();
  await page.bringToFront();
  const footer = page.locator("[data-issue-references]");
  const disclosure = footer.getByRole("button", { name: /^Referenced by/ });
  await disclosure.click();
  await expect(footer.getByRole("region", { name: "Referenced by" })).toBeVisible();
  const original = page.url();
  await choice.uncheck();
  await expect(issuePage(page)).toHaveCount(0);
  await expect(page).toHaveURL(original);
  await expect(disclosure).toHaveAttribute("aria-expanded", "true");
  return { choice, disclosure, footer, original };
}

// SLOW(>=2s): navigate through real backlink records and browser history on each reader.
test("a footer jump after changing readers opens its own target and resets on Back @webkit", async ({
  browser,
}) => {
  test.slow();
  await phase(browser, seedReaderLinks, async (page, seed) => {
    const { child, cited, entry, issue, source } = seed;
    const { choice, disclosure, footer, original } = await switchToTabs(page, seed);
    const title = page.getByTestId("issue-header").getByRole("heading", { level: 1 });
    const review = page.getByTestId("margin-sheet");
    const origin = review.getByTestId(`margin-comment-${entry.id}`);
    await expect(origin).toBeVisible();
    const link = footer.locator(`a[href*="/issues/${source.key}/comments/${cited.id}"]`);
    await expect(link).toHaveCount(1);
    await expect(link).toContainText(source.key);
    await link.click();
    await expect(title).toHaveText(source.title);
    await expect.poll(() => new URL(page.url()).pathname).toBe(`/issues/${source.key}/spec`);
    await expect.poll(() => new URL(page.url()).searchParams.get("comment")).toBe(cited.id);
    const target = review.getByTestId(`margin-comment-${cited.id}`);
    await expect(target).toHaveAttribute("aria-current", "true");
    await expect(target).toBeInViewport();
    await expect(target).toContainText("before editing.");
    await expect(disclosure).toHaveAttribute("aria-expanded", "false");
    await expect(footer.getByRole("region")).toHaveCount(0);
    console.log("FOOTER_LINK", page.url(), cited.id);
    await page.goBack();
    await expect(page).toHaveURL(original);
    await expect(title).toHaveText(issue.title);
    await expect(origin).toHaveAttribute("aria-current", "true");
    await expect(origin).toBeInViewport();
    await expect(disclosure).toHaveAttribute("aria-expanded", "false");
    console.log("FOOTER_BACK", page.url(), entry.id);
    await choice.check();
    await expect(issuePage(page)).toHaveCount(1);
    await expect(disclosure).toHaveAttribute("aria-expanded", "false");
    await disclosure.click();
    const childLink = footer.getByRole("link", { name: `Child issue · ${child.key}` });
    await childLink.click();
    await expect(title).toHaveText(child.title);
    await expect(disclosure).toHaveAttribute("aria-expanded", "false");
    await page.goBack();
    await expect(page).toHaveURL(original);
    await expect(title).toHaveText(issue.title);
    await expect(disclosure).toHaveAttribute("aria-expanded", "false");
    await disclosure.click();
    await expect(childLink).toBeVisible();
    await expect(link).toBeVisible();
    console.log("OUTLINE_BACK", page.url(), child.key);
  });
});

// SLOW(>=2s): load a real document and save a reply to a different mark after the swap.
test("a mark after changing readers focuses its own thread and accepts a reply @webkit", async ({
  browser,
}) => {
  test.slow();
  await phase(browser, seedReaderLinks, async (page, seed) => {
    const { entry, issue, other } = seed;
    const { disclosure, original } = await switchToTabs(page, seed);
    if (!other.anchor) throw new Error("Missing mark for the second section");
    const card = marginCard(page, other.id);
    await expect(marginCard(page, entry.id)).toBeVisible();
    await expect(card).not.toHaveAttribute("aria-current", "true");
    await expectMark(page, other.anchor.mark_id, "second");
    await markSpan(page, other.anchor.mark_id).click();
    await expect(card).toHaveAttribute("aria-current", "true");
    await expect(card).toHaveAttribute("aria-expanded", "true");
    await expect(card).toBeInViewport();
    await expect(card).toContainText(other.body);
    await expect(marginCard(page, entry.id)).not.toHaveAttribute("aria-current", "true");
    await expect(page).toHaveURL(original);
    const form = card.getByRole("form", { name: "Comment composer" });
    const field = form.getByRole("textbox", { name: "Reply" });
    const reply = "Confirm the second section only.";
    await field.fill(reply);
    const saved = page.waitForResponse((response) =>
      response.request().method() === "POST" &&
      new URL(response.url()).pathname === `/api/v1/issues/${issue.key}/comments`
    );
    await form.getByRole("button", { exact: true, name: "Send" }).click();
    expect((await saved).status()).toBe(201);
    const posted = await commentWithBody(issue.key, undefined, reply);
    expect(posted.reply_to).toBe(other.id);
    expect(posted.anchor).toBeNull();
    await expect(card.getByText(reply, { exact: true })).toBeVisible();
    await expect(field).toHaveValue("");
    await expect(disclosure).toHaveAttribute("aria-expanded", "true");
    console.log("MARK_REPLY", { first: entry.id, second: other.id, posted: posted.id });
  });
});

// SLOW(>=2s): make enough real threads to leave the linked one well above the reader.
test("switching readers leaves an offscreen linked card where the reader put it @webkit", async ({
  browser,
}) => {
  test.slow();
  await phase(browser, async () => {
    await createProject({ key: "OUT", name: "Review position" });
    const quotes = Array.from({ length: 20 }, (_, index) => `Passage ${index + 10}.`);
    const issue = await createIssue({
      project: "OUT",
      title: "Return to a different passage",
      spec: ["Beginning.", ...quotes].join("\n\n"),
    });
    for (const quote of quotes) {
      await createComment(issue.key, { body: `Read ${quote}`, anchor: { artifact: "spec", quote } });
    }
    const linked = await createComment(issue.key, {
      body: "Linked card at the beginning",
      anchor: { artifact: "spec", quote: "Beginning." },
    });
    return { issue, linked };
  }, async (page, { issue, linked }) => {
    await page.setViewportSize({ height: 800, width: 1600 });
    await gotoIssue(page, `/issues/${issue.key}/spec?comment=${linked.id}`);
    const settings = await page.context().newPage();
    await settings.goto("/settings");
    const toggle = settings.getByRole("checkbox", { name: "New issue page", exact: true });
    await expect(toggle).toBeChecked();
    await page.bringToFront();
    const margin = page.locator("#review-margin");
    const linkedCard = page.getByTestId(`margin-comment-${linked.id}`);
    await expect(linkedCard).toBeVisible();
    await expect(margin.locator("[data-margin-item]")).toHaveCount(21);
    await margin.hover();
    await page.mouse.wheel(0, 960);
    await expect.poll(() => margin.evaluate((el) => el.scrollTop)).toBeGreaterThan(650);
    await nextFrames(page);
    const top = await margin.evaluate((el) => el.scrollTop);
    await expect(linkedCard).not.toBeInViewport();
    const locations = await page.evaluateHandle(() => {
      const moves: { before: number; after: number }[] = [];
      const original = Element.prototype.scrollTo;
      Element.prototype.scrollTo = function (this: Element, ...args: unknown[]) {
        const before = this.scrollTop;
        Reflect.apply(original, this, args);
        if (this.id === "review-margin") moves.push({ before, after: this.scrollTop });
      };
      return moves;
    });
    // Drive the same native method once, then clear the control before changing readers.
    await margin.evaluate((el) => el.scrollTo({ top: el.scrollTop - 10 }));
    expect(await locations.jsonValue()).toEqual([{ before: top, after: top - 10 }]);
    await margin.evaluate((el, value) => { el.scrollTop = value; }, top);
    await nextFrames(page);
    await locations.evaluate((moves) => moves.splice(0));
    await toggle.uncheck();
    await expect(issuePage(page)).toHaveCount(0);
    await expect(page.getByRole("textbox", { name: "Document editor" })).toBeVisible();
    await expect(margin.locator("[data-margin-item]")).toHaveCount(21);
    await expect(linkedCard).toBeVisible();
    await nextFrames(page);
    await nextFrames(page);
    const after = await margin.evaluate((el) => el.scrollTop);
    const moves = await locations.jsonValue();
    console.log("OFFSCREEN_CARD", JSON.stringify({ top, after, moves, root: linked.id }));
    expect(moves.filter(({ before, after }) => before !== after), "a route scrolled the margin during the swap").toEqual([]);
    expect(after).toBe(top);
    await expect(linkedCard).not.toBeInViewport();
    await margin.hover();
    await page.mouse.wheel(0, -200);
    await expect.poll(() => margin.evaluate((el) => el.scrollTop)).toBeLessThan(top);
  });
});
