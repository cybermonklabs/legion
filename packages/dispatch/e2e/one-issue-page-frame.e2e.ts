/** @stack real each row signs in for real and turns the one issue page on through that login's
 *  stored preference, and reads a conversation tree, an ask and a spec that the server seeded */
import { treeRowPath } from "../web/src/features/refs/page-routes";
import { setLiveSessions } from "./agents";
import {
  createAsk,
  createComment,
  createIssue,
  createProject,
  createProjectDocument,
  deleteComment,
} from "./api";
import { expectStillOnBody, nextFrames, scrollOffsets } from "./frames";
import { holdRouteCode } from "./held-route-code";
import {
  closeDetails,
  detailsClose,
  gotoIssue,
  iconRail,
  issuePage,
  issueRead,
  marginResizeHandle,
  marginShell,
  openDetails,
  phase,
  viewportAt,
} from "./issue-page";
import { withIssuePage } from "./issue-page-option";
import { NEW_THREAD, threadsPath } from "./issue-page-threads";
import { expectPageLanded } from "./one-issue-page-landed";
import { settingsDrawn } from "./settings-drawn";
import { expect, type Locator, type Page, type Route, test } from "./test";
import { comment } from "./tree-arrivals";
import { assertNoSidewaysScroll, assertPageFits, assertWhole } from "./unclipped";
import { asUser } from "./users";

const SPEC = `:::requirement{#r1}
The frame keeps the page's width.
:::

:::requirement{#r2}
The row of tabs is one line at every width.
:::
`;

const AGENT = { actor: { id: "e2e-frame-agent", kind: "session" as const }, as: "agent" as const };

const POSTS = 40;

async function seedFrame(): Promise<{ key: string; posts: readonly string[] }> {
  await createProject({ key: "FRM", name: "Frame" });
  const issue = await createIssue({ project: "FRM", spec: SPEC, title: "The one page's frame" });
  const posts: string[] = [];
  for (let line = 1; line <= POSTS; line += 1) {
    posts.push(
      await comment(issue.key, `dispatch://${issue.key}`, `Line ${line} of the frame.`, false)
    );
  }
  const waiting = await createIssue({ project: "FRM", title: "A question for the reader" });
  await createAsk(waiting.key, { question: "Is the frame ready?" }, AGENT);
  return { key: issue.key, posts };
}

async function seedFrameWithoutPosts(): Promise<{ key: string }> {
  await createProject({ key: "FRM", name: "Frame" });
  const issue = await createIssue({ project: "FRM", spec: SPEC, title: "The one page's frame" });
  const waiting = await createIssue({ project: "FRM", title: "A question for the reader" });
  await createAsk(waiting.key, { question: "Is the frame ready?" }, AGENT);
  return { key: issue.key };
}

const WIDTHS = [320, 390, 768, 1024, 1280, 1440] as const;

const PHONE_FIRST = [390, ...WIDTHS.filter((width) => width !== 390)] as const;

function conversationAddress(key: string): string {
  return `/issues/${key}/conversation?conversation=tree`;
}

function tabsRow(page: Page): Locator {
  return page.getByTestId("issue-tabs");
}

function tabsMenu(page: Page): Locator {
  return tabsRow(page).locator("[data-tabs-menu]");
}

function tabNamed(page: Page, name: string): Locator {
  return tabsRow(page).getByRole("tab", { name: new RegExp(`^${name}( \\d+)?$`) });
}

function outline(page: Page): Locator {
  return tabsRow(page).getByRole("button", { exact: true, name: "Outline" });
}

function outlineSheet(page: Page): Locator {
  return page.getByRole("dialog", { exact: true, name: "Contents" });
}

function contentsPane(page: Page): Locator {
  return page.getByTestId("tree-tab").locator("[data-tree-map-pane]");
}

function treeRow(page: Page, id: string): Locator {
  return page.locator(`[role="treeitem"][data-tree-row="${id}"]`);
}

function headNavigation(page: Page): Locator {
  return page
    .locator("[data-issue-header]")
    .getByRole("button", { exact: true, name: "Open navigation" });
}

function focusedRow(page: Page): Promise<string | null> {
  return page.evaluate(
    () =>
      document.activeElement?.closest('[role="treeitem"]')?.getAttribute("data-tree-row") ?? null
  );
}

function onThePath(path: string): (url: URL) => boolean {
  return (url) => url.pathname === path;
}

async function boxOf(
  locator: Locator,
  what: string
): Promise<{ height: number; width: number; x: number; y: number }> {
  await expect(locator, `${what} is not drawn`).toBeVisible();
  const box = await locator.boundingBox();
  if (box === null) throw new Error(`${what} draws no box`);
  return box;
}

async function leaveForThePage(page: Page): Promise<void> {
  const holder = await page.evaluate(async () => {
    const twoFrames = () => {
      const frames = Promise.withResolvers<void>();
      requestAnimationFrame(() => requestAnimationFrame(() => frames.resolve()));
      return frames.promise;
    };
    await twoFrames();
    const left = document.activeElement;
    if (left instanceof HTMLElement || left instanceof SVGElement) left.blur();
    await twoFrames();
    const active = document.activeElement;
    if (active === null || active === document.body) return null;
    const words = (active.getAttribute("aria-label") ?? active.textContent ?? "")
      .replace(/\s+/g, " ")
      .trim()
      .slice(0, 60);
    return `${active.tagName.toLowerCase()} "${words}"`;
  });
  expect(holder, `the focus left for the page itself, and ${holder} took it back`).toBeNull();
}

async function belowWhatSticks(page: Page, target: Locator): Promise<number> {
  await nextFrames(page);
  return target.evaluate((element) => {
    const own = element.getBoundingClientRect();
    let lowest = 0;
    for (const each of document.querySelectorAll<HTMLElement>("body *")) {
      if (each.contains(element) || element.contains(each)) continue;
      const style = getComputedStyle(each);
      if (style.position !== "sticky" && style.position !== "fixed") continue;
      const box = each.getBoundingClientRect();
      if (box.height === 0 || box.width === 0 || box.top > 1 || box.bottom <= 0) continue;
      if (box.right <= own.left || box.left >= own.right) continue;
      if (!each.checkVisibility({ visibilityProperty: true })) continue;
      lowest = Math.max(lowest, box.bottom);
    }
    return own.top - lowest;
  });
}

// SLOW(>=2s): forty posts seeded, the Inbox code held across a visit and Back, then two widths.
test("the one page draws an icon rail of Dispatch, the Inbox with its count, Agents, Priorities, the project and Settings, and Back from the loading Inbox lands on the tree", async ({
  browser,
}) => {
  test.setTimeout(180_000);
  await phase(
    browser,
    seedFrame,
    async (page, { key }) => {
      const inbox = await holdRouteCode(page);
      await inbox.whileHeld(async () => {
        await gotoIssue(page, conversationAddress(key));
        await expect(iconRail(page), "the one page draws no icon rail").toHaveCount(1);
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
        await expect(
          iconRail(page).getByRole("link", { exact: true, name: "FRM" })
        ).toHaveAttribute("aria-current", "true");
        expect(
          await iconRail(page).locator("[title]").count(),
          "a rail entry carries a title"
        ).toBe(0);
        await expect(
          page.getByRole("complementary", { exact: true, name: "Navigation" }),
          "the one page draws the sidebar beside its rail"
        ).toHaveCount(0);
        await iconRail(page).getByRole("button", { exact: true, name: "Open navigation" }).click();
        const navigation = page.getByRole("dialog", { exact: true, name: "Navigation" });
        await expect(navigation, "the rail's foot opens no navigation").toBeVisible();
        await page.keyboard.press("Escape");
        await expect(navigation).toBeHidden();
        await leaveForThePage(page);
        await page.keyboard.press("Shift+S");
        await expect(
          page.getByRole("complementary", { exact: true, name: "Navigation" }),
          "Shift+S drew the sidebar on the one page"
        ).toHaveCount(0);
        await expect(iconRail(page), "Shift+S took the rail away").toHaveCount(1);
        await iconRail(page).getByRole("link", { exact: true, name: "Dispatch" }).click();
        await expect(
          page.getByRole("complementary", { exact: true, name: "Navigation" }),
          "Shift+S on the one page folded the sidebar of today's pages"
        ).toBeVisible();
        await expect(page.getByTestId("sidebar-rail")).toHaveCount(0);
        await inbox.expectFallback();
        await page.goBack();
        await expect(page).toHaveURL(onThePath(`/issues/${key}/conversation`));
        await issueRead(page);
        await expectPageLanded(page, { timeout: 15_000 });
      });

      await page.setViewportSize(viewportAt(768));
      await expect(iconRail(page), "no rail at 768 px").toHaveCount(1);
      await page.setViewportSize(viewportAt(767));
      await expect(iconRail(page), "a rail at 767 px").toHaveCount(0);
      await expect(
        headNavigation(page),
        "the head draws no navigation control at 767 px"
      ).toHaveCount(1);
    },
    { details: "shut" }
  );
});

// SLOW(>=2s): forty posts seeded, Details opened, dragged, loaded again and moved by keys.
test("at 1440 px Details opens beside the column with the focus on its Close, closes by Escape back to the control that had the focus, and keeps the width its handle gives it after a load", async ({
  browser,
}) => {
  test.setTimeout(180_000);
  await phase(
    browser,
    seedFrame,
    async (page, { key }) => {
      await gotoIssue(page, conversationAddress(key));
      await expectPageLanded(page);
      await expect(marginShell(page), "Details is open with the reader's choice shut").toBeHidden();
      await expect(
        contentsPane(page),
        "Conversation draws no Contents pane at 1440 px"
      ).toBeVisible();
      const shutRow = (await boxOf(tabsRow(page), "the row of tabs")).width;

      const opener = tabNamed(page, "Conversation");
      await opener.focus();
      await page.keyboard.press("Shift+M");
      await expect(marginShell(page), "Shift+M did not open Details").toBeVisible();
      await expect(
        detailsClose(page),
        "opening Details left the focus off its Close"
      ).toBeFocused();
      await expect(marginShell(page).getByRole("tab"), "Details draws a tab").toHaveCount(0);
      await expect(
        page.getByTestId("details-shade"),
        "Details shades the page at 1440 px"
      ).toBeHidden();
      const drawer = await boxOf(marginShell(page), "Details");
      const row = await boxOf(tabsRow(page), "the row of tabs");
      expect(row.width, "the column did not narrow while Details is open").toBeLessThan(shutRow);
      expect(drawer.x, "Details covers the column").toBeGreaterThanOrEqual(row.x + row.width - 0.5);
      await page.keyboard.press("Escape");
      await expect(marginShell(page), "Escape did not close Details").toBeHidden();
      await expect(
        opener,
        "Escape left the focus off the control that opened Details"
      ).toBeFocused();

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
      expect(resized, "dragging the handle did not widen Details").toBeGreaterThan(
        drawer.width + 50
      );
      await page.reload();
      await issueRead(page);
      await expectPageLanded(page);
      await openDetails(page);
      expect(
        (await boxOf(marginShell(page), "Details")).width,
        "the width was not kept"
      ).toBeCloseTo(resized, 0);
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
    },
    { details: "shut" }
  );
});

// SLOW(>=2s): forty posts seeded, then Details and the Outline sheet opened and closed at 390 px.
test("at 390 px Details is a sheet of the screen's width that keeps the focus and closes by Escape and by Shift+M, and the Outline sheet closes by Close and by Escape @phone", async ({
  browser,
}) => {
  await phase(
    browser,
    seedFrame,
    async (page, { key }) => {
      await page.setViewportSize(viewportAt(390));
      await gotoIssue(page, conversationAddress(key));
      await expect(iconRail(page), "the phone draws the rail").toHaveCount(0);
      await expect(
        headNavigation(page),
        "the head draws no navigation control at 390 px"
      ).toHaveCount(1);
      await expect
        .poll(
          () =>
            page
              .getByRole("button", { exact: true, name: "Open navigation" })
              .evaluateAll(
                (all) => all.filter((one) => one.closest("[data-issue-header]") === null).length
              ),
          { message: "the page draws a second navigation control at 390 px" }
        )
        .toBe(0);
      await expectPageLanded(page);
      await leaveForThePage(page);
      await page.keyboard.press("Shift+M");
      const phoneDetails = page.getByRole("dialog", { exact: true, name: "Details" });
      await expect(phoneDetails, "Details is no dialog on the phone").toBeVisible();
      expect(Math.round((await boxOf(phoneDetails, "Details")).width)).toBe(390);
      await expect(detailsClose(page)).toBeFocused();
      await expect(
        page.getByTestId("details-shade"),
        "Details draws no shade on the phone"
      ).toBeVisible();
      for (let press = 0; press < 12; press += 1) {
        await page.keyboard.press("Tab");
        expect(
          await phoneDetails.evaluate((element) => element.contains(document.activeElement)),
          "a Tab took the focus out of the phone's Details"
        ).toBe(true);
      }
      await page.keyboard.press("Escape");
      await expect(phoneDetails).toBeHidden();
      await leaveForThePage(page);
      await page.keyboard.press("Shift+M");
      await expect(phoneDetails).toBeVisible();
      await expect(detailsClose(page)).toBeFocused();
      await page.keyboard.press("Shift+M");
      await expect(phoneDetails, "Shift+M did not close the phone's Details").toBeHidden();

      await outline(page).click();
      await expect(outlineSheet(page)).toBeVisible();
      await outlineSheet(page).getByRole("button", { exact: true, name: "Close" }).click();
      await expect(outlineSheet(page)).toBeHidden();
      await outline(page).click();
      await expect(outlineSheet(page)).toBeVisible();
      await page.keyboard.press("Escape");
      await expect(outlineSheet(page)).toBeHidden();
    },
    { details: "shut" }
  );
});

// SLOW(>=2s): forty posts seeded, then six widths loaded, each with Details shut, open and the sheet.
test("from 320 to 1440 px the page, the row of tabs, the rail, Contents, Details and the Outline sheet scroll no way but down", async ({
  browser,
}) => {
  test.setTimeout(240_000);
  await phase(
    browser,
    seedFrame,
    async (page, { key }) => {
      for (const width of PHONE_FIRST) {
        await page.setViewportSize(viewportAt(width));
        await gotoIssue(page, conversationAddress(key));
        await expectPageLanded(page);
        await leaveForThePage(page);
        for (const open of [false, true]) {
          if (open) await openDetails(page);
          await assertPageFits(page);
          await assertWhole(tabsRow(page));
          await assertNoSidewaysScroll(tabsRow(page), `the row of tabs at ${width} px`);
          if ((await iconRail(page).count()) > 0) {
            await assertWhole(iconRail(page));
            await assertNoSidewaysScroll(iconRail(page), `the rail at ${width} px`);
          }
          if (await contentsPane(page).isVisible()) {
            await assertNoSidewaysScroll(contentsPane(page), `Contents at ${width} px`);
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
        if (await outline(page).isVisible()) {
          await outline(page).click();
          await expect(outlineSheet(page)).toBeVisible();
          await assertNoSidewaysScroll(outlineSheet(page), `the Outline sheet at ${width} px`);
          await assertNoSidewaysScroll(
            outlineSheet(page).locator("[tabindex='-1'].overflow-y-auto"),
            `the Outline sheet's scrolling box at ${width} px`
          );
          await page.keyboard.press("Escape");
          await expect(outlineSheet(page)).toHaveCount(0);
        }
      }
    },
    { details: "shut" }
  );
});

// SLOW(>=2s): a signed-in page on a real stack, two navigations and the held Inbox code's release.
test("Back from the loading Inbox puts the focus back on the post the address names @phone", async ({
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
          await comment(key, `dispatch://${key}`, "The first post.", false);
          const post = await comment(key, `dispatch://${key}`, "The post to return to.", false);
          return { key, row: `comment/${post}` };
        },
        async (page, { key, row }) => {
          await page.setViewportSize(viewportAt(width));
          const inbox = await holdRouteCode(page);
          await inbox.whileHeld(async () => {
            await gotoIssue(page, treeRowPath(key, row));
            expect(await page.evaluate(() => window.innerWidth)).toBe(width);
            await expect.poll(() => focusedRow(page)).toBe(row);
            const issueUrl = page.url();
            await page
              .getByTestId("tree-tab")
              .evaluate((tree) => Reflect.set(window, "treeBeforeBack", tree));

            if (width === 390) await headNavigation(page).click();
            const toInbox =
              width === 390
                ? page
                    .getByRole("dialog", { exact: true, name: "Navigation" })
                    .getByRole("link", { name: /^Inbox/ })
                : iconRail(page).getByRole("link", { exact: true, name: "Dispatch" });
            await toInbox.click();
            await expect(page).toHaveURL(onThePath("/"));
            await inbox.expectFallback();
            await expect.poll(() => focusedRow(page)).not.toBe(row);

            await page.goBack();
            await expect(page).toHaveURL(issueUrl);
            await issueRead(page);
            expect(
              await page
                .getByTestId("tree-tab")
                .evaluate((tree) => Reflect.get(window, "treeBeforeBack") === tree),
              "Back drew the issue page again rather than revealing the one the shell kept"
            ).toBe(true);
            await expect
              .poll(() => focusedRow(page), {
                message: "Back did not return the focus to the post the address names",
                timeout: 15_000,
              })
              .toBe(row);
          });
          await inbox.expectLoaded();
          await nextFrames(page);
          expect(await focusedRow(page), "the released Inbox code took the issue's focus").toBe(
            row
          );
          await leaveForThePage(page);
        }
      );
    });
  }
});

// SLOW(>=2s): forty posts seeded, then the menu opened and pressed closed at two widths.
test("at 1024 and 390 px a second press on the tabs' one control closes its menu with the focus on the control @firefox @webkit", async ({
  browser,
}) => {
  await phase(browser, seedFrame, async (page, { key }) => {
    for (const width of [1024, 390]) {
      await page.setViewportSize(viewportAt(width));
      await gotoIssue(page, `/issues/${key}/spec`);
      await tabsMenu(page).click();
      const menu = page.getByRole("menu");
      await expect(menu).toHaveCount(1);
      await expect
        .poll(() => menu.evaluate((popup) => popup.contains(document.activeElement)), {
          message: `at ${width} px the menu did not take the focus`,
        })
        .toBe(true);
      await tabsMenu(page).click();
      await expect(menu, `at ${width} px the second press left the menu open`).toHaveCount(0);
      await expect(
        tabsMenu(page),
        `at ${width} px the second press on the control left the focus off it`
      ).toBeFocused();
    }
  });
});

// SLOW(>=2s): forty posts seeded, then the menu and the sheet opened and closed at two widths.
test("at 1023 and 390 px Outline pressed while the tabs' menu is open opens the sheet and closes the menu, and Escape gives the focus back to Outline @webkit", async ({
  browser,
}) => {
  await phase(browser, seedFrame, async (page, { key }) => {
    for (const width of [1023, 390]) {
      await page.setViewportSize(viewportAt(width));
      await gotoIssue(page, conversationAddress(key));
      await expectPageLanded(page);
      await tabsMenu(page).click();
      await expect(page.getByRole("menu")).toHaveCount(1);
      await outline(page).evaluate((button) =>
        button.addEventListener("mousedown", (event) => event.preventDefault())
      );
      await outline(page).click();
      await expect(outlineSheet(page)).toBeVisible();
      await expect(
        page.getByRole("menu"),
        `at ${width} px the press on Outline left the tabs' menu open`
      ).toHaveCount(0);
      await page.keyboard.press("Escape");
      await expect(outlineSheet(page)).toHaveCount(0);
      await expect(
        outline(page),
        `at ${width} px the sheet's Escape left the focus off Outline`
      ).toBeFocused();
    }
  });
});

// SLOW(>=2s): forty posts seeded, then the menu opened and closed by two keys at two widths.
test("at 1024 and 390 px Enter and Space on the open tab in the tabs' menu close it with the focus on the control and change nothing @firefox @webkit", async ({
  browser,
}) => {
  await phase(browser, seedFrame, async (page, { key }) => {
    for (const width of [1024, 390]) {
      await page.setViewportSize(viewportAt(width));
      for (const close of ["Enter", " "] as const) {
        const name = close === " " ? "Space" : close;
        await gotoIssue(page, `/issues/${key}/spec`);
        await tabsMenu(page).focus();
        await page.keyboard.press("Enter");
        await expect(page.getByRole("menu")).toHaveCount(1);
        const open = page.getByRole("menuitemradio", { name: /^Spec( \d+)?$/ });
        await open.focus();
        await expect(open).toBeFocused();
        await page.keyboard.press(close);
        await expect(
          page.getByRole("menu"),
          `at ${width} px ${name} on the open tab left the menu open`
        ).toHaveCount(0);
        await expect(
          tabsMenu(page),
          `at ${width} px ${name} on the open tab left the focus off the control`
        ).toBeFocused();
        await expect(page).toHaveURL(onThePath(`/issues/${key}/spec`));
      }
    }
  });
});

// SLOW(>=2s): forty posts seeded and a load waited on until the tree holds the focus.
test("from an address that names a post, a press on Spec, on Decisions and on Verification moves to each tab's address with one history entry each", async ({
  browser,
}) => {
  await phase(browser, seedFrame, async (page, { key, posts }) => {
    const row = `comment/${posts[0]}`;
    await gotoIssue(page, treeRowPath(key, row));
    await expectPageLanded(page);
    const entries = () => page.evaluate(() => window.history.length);
    const before = await entries();
    for (const [at, name] of ["Spec", "Decisions", "Verification"].entries()) {
      await tabNamed(page, name).click();
      await expect(page, `a press on ${name} did not move to its address`).toHaveURL(
        onThePath(`/issues/${key}/${name.toLowerCase()}`)
      );
      expect(await entries(), `a press on ${name} added no history entry, or more than one`).toBe(
        before + at + 1
      );
    }
  });
});

// SLOW(>=2s): forty posts seeded, then the phone's Details opened and pressed.
test("at 390 px a press on Details' words keeps the focus in the sheet, and Shift+M then closes it", async ({
  browser,
}) => {
  await phase(
    browser,
    seedFrame,
    async (page, { key }) => {
      await page.setViewportSize(viewportAt(390));
      await gotoIssue(page, conversationAddress(key));
      await expectPageLanded(page);
      await leaveForThePage(page);
      await page.keyboard.press("Shift+M");
      const phoneDetails = page.getByRole("dialog", { exact: true, name: "Details" });
      await expect(phoneDetails, "Shift+M did not open the phone's Details").toBeVisible();
      await expect(detailsClose(page)).toBeFocused();
      await phoneDetails.getByRole("heading", { exact: true, name: "Details" }).click();
      expect(
        await phoneDetails.evaluate((sheet) => sheet.contains(document.activeElement)),
        "a press on Details' words took the focus out of the sheet"
      ).toBe(true);
      await page.keyboard.press("Shift+M");
      await expect(
        phoneDetails,
        "Shift+M after a press on Details' words did not close the sheet"
      ).toBeHidden();
    },
    { details: "shut" }
  );
});

const REQUIREMENTS = 60;

async function seedTallSpec(): Promise<{ key: string }> {
  await createProject({ key: "TALL", name: "A tall spec" });
  const spec = Array.from(
    { length: REQUIREMENTS },
    (_unused, at) => `:::requirement{#r${at + 1}}\nRequirement ${at + 1} of the tall spec.\n:::\n`
  ).join("\n");
  const issue = await createIssue({ project: "TALL", spec, title: "A spec longer than a screen" });
  return { key: issue.key };
}

// SLOW(>=2s): sixty requirements seeded, Details opened, and the page choice changed in another tab.
test("another tab's choice of today's page closes the phone's Details on the Spec tab without scrolling @webkit", async ({
  browser,
}) => {
  await phase(
    browser,
    seedTallSpec,
    async (page, { key }) => {
      await page.setViewportSize(viewportAt(390));
      await gotoIssue(page, `/issues/${key}/spec`);
      await expect(
        issuePage(page).getByText(`Requirement ${REQUIREMENTS} of the tall spec.`, { exact: true }),
        "the Spec tab did not draw the last requirement"
      ).toHaveCount(1);
      const second = await page.context().newPage();
      await second.goto("/settings");
      await settingsDrawn(second);
      const choice = second
        .getByRole("region", { name: "Preview" })
        .getByRole("checkbox", { exact: true, name: "New issue page" });
      await expect(choice, "the second tab did not read the stored choice").toBeChecked();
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
      await expect(dialog, "Shift+M opened no phone Details").toBeVisible();
      await expect(detailsClose(page), "the phone's Details took no focus").toBeFocused();
      const offsets = await scrollOffsets(page);
      const before = await offsets();
      expect(
        await scroller.evaluate((box) => box.scrollTop),
        "the scroll comparison started at the top"
      ).toBeGreaterThan(0);
      await choice.uncheck();
      await expect(choice, "the second tab kept the choice of the one page").not.toBeChecked();
      await expect(
        issuePage(page),
        "the stored choice did not replace the first tab's page"
      ).toHaveCount(0);
      await expect(dialog, "the stored choice left the phone's Details open").toHaveCount(0);
      await expect(main, "the swap of pages removed the persistent opener").toHaveCount(1);
      expect(
        await opener.evaluate((element) => element.isConnected),
        "the swap of pages disconnected the saved opener"
      ).toBe(true);
      await expectStillOnBody(page, offsets, before, "another tab replaced the phone's Details");
    },
    { details: "shut" }
  );
});

// SLOW(>=2s): a signed-in issue with New thread's box open and the Inbox code held for Back.
test("Back after the Inbox chord puts the focus back on Open navigation, not in New thread's box @phone", async ({
  browser,
}) => {
  await phase(
    browser,
    async () => {
      await createProject({ key: "FRM", name: "Frame" });
      return createIssue({ project: "FRM", title: "An unsent new thread" });
    },
    async (page, { key }) => {
      await page.setViewportSize(viewportAt(390));
      const inbox = await holdRouteCode(page);
      await inbox.whileHeld(async () => {
        await gotoIssue(page, threadsPath(key));
        const issueUrl = page.url();
        await page.getByRole("button", { exact: true, name: NEW_THREAD }).click();
        const box = page.locator("[data-issue-threads-new]").getByRole("textbox");
        await expect(box, "New thread put the focus in no box").toBeFocused();
        await headNavigation(page).focus();
        await expect(headNavigation(page)).toBeFocused();
        await expect(headNavigation(page)).toHaveAttribute("aria-expanded", "false");
        await page.keyboard.press("g");
        await page.keyboard.press("i");
        await expect(page).toHaveURL(onThePath("/"));
        await inbox.expectFallback();
        await page.goBack();
        await expect(page).toHaveURL(issueUrl);
        await expect(box, "Back removed the open box").toBeVisible();
        await expect(
          headNavigation(page),
          "Back sent the keyboard's focus away from Open navigation"
        ).toBeFocused({ timeout: 5_000 });
      });
    }
  );
});

for (const width of [1440, 800, 390]) {
  // SLOW(>=2s): forty posts seeded, then a row scrolled under what stays at the top and focused.
  test(`at ${width} px a row focused with no scroll stands below what stays at the top of the page`, async ({
    browser,
  }) => {
    await phase(
      browser,
      seedFrame,
      async (page, { key }) => {
        await page.setViewportSize(viewportAt(width));
        await gotoIssue(page, conversationAddress(key));
        await expectPageLanded(page);
        await leaveForThePage(page);
        const id = await page.evaluate(() => {
          const room = document.documentElement.scrollHeight - window.innerHeight;
          let last: { at: number; id: string | null } | null = null;
          for (const row of document.querySelectorAll<HTMLElement>(
            '[data-testid="tree-tab"] [role="treeitem"]'
          )) {
            const at = row.getBoundingClientRect().top + window.scrollY - 10;
            if (at > 0 && at <= room) last = { at, id: row.getAttribute("data-tree-row") };
          }
          if (last === null) return null;
          window.scrollTo({ behavior: "instant", top: last.at });
          return last.id;
        });
        expect(id, "no row has room below it to be scrolled under the top").not.toBeNull();
        const row = treeRow(page, id ?? "");
        expect(
          await belowWhatSticks(page, row),
          "the row was not scrolled under what stays at the top"
        ).toBeLessThan(0);
        await row.evaluate((element) => (element as HTMLElement).focus({ preventScroll: true }));
        await expect(row).toBeFocused();
        await expect
          .poll(() => belowWhatSticks(page, row), {
            message: "a row focused with no scroll lies under what stays at the top",
          })
          .toBeGreaterThanOrEqual(-1);
      },
      { details: "shut" }
    );
  });
}

// SLOW(>=2s): forty posts seeded, then a load at 760 px scrolled to the page's foot.
test("at 760 px the head scrolls away and the row of tabs stays at the top of a scrolled page", async ({
  browser,
}) => {
  await phase(
    browser,
    seedFrame,
    async (page, { key }) => {
      await page.setViewportSize(viewportAt(760));
      await gotoIssue(page, conversationAddress(key));
      await expectPageLanded(page);
      const stays = await tabsRow(page).evaluate((row) => {
        const style = getComputedStyle(row);
        return {
          height: row.getBoundingClientRect().height,
          position: style.position,
          top: style.top,
        };
      });
      expect(stays.position, "the row of tabs does not stick at 760 px").toBe("sticky");
      expect(stays.top, "the row of tabs does not stick at the top of the screen").toBe("0px");
      expect(stays.height, "the row of tabs is 0 px tall at 760 px").toBeGreaterThan(0);
      expect(
        await page
          .locator("[data-issue-header]")
          .evaluate((head) => getComputedStyle(head).position),
        "the head sticks at 760 px"
      ).not.toBe("sticky");
      await page.evaluate(() => window.scrollTo(0, document.documentElement.scrollHeight));
      await expect
        .poll(() => page.evaluate(() => window.scrollY), {
          message: "the page did not scroll at 760 px",
        })
        .toBeGreaterThan(0);
      expect(
        Math.round((await boxOf(tabsRow(page), "the row of tabs")).y),
        "the row of tabs left the top at 760 px"
      ).toBe(0);
    },
    { details: "shut" }
  );
});

async function scrollYInTwoFrames(page: Page): Promise<number> {
  return page.evaluate(() => {
    const { promise, resolve } = Promise.withResolvers<number>();
    requestAnimationFrame(() => requestAnimationFrame(() => resolve(window.scrollY)));
    return promise;
  });
}

// SLOW(>=2s): forty posts seeded, then the tabs' menu, Tab and the Outline sheet on a scrolled page.
test("at 390 px a focus that enters the row of tabs leaves a scrolled page where it is: Escape in the tabs' menu, Tab and the Outline sheet's Close", async ({
  browser,
}) => {
  await phase(
    browser,
    seedFrame,
    async (page, { key }) => {
      await page.setViewportSize(viewportAt(390));
      await gotoIssue(page, conversationAddress(key));
      await expectPageLanded(page);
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
      const control = await boxOf(tabsMenu(page), "the tabs' one control");
      expect(
        control.y,
        `the tabs' one control does not stand in the ${padding} the scroll padding keeps clear`
      ).toBeLessThan(Number.parseFloat(padding));
      const stays = async (what: string) =>
        expect(await scrollYInTwoFrames(page), `${what} moved the page`).toBe(from);
      const pressControl = () =>
        page.mouse.click(control.x + control.width / 2, control.y + control.height / 2);
      const menu = page.getByRole("menu");

      await pressControl();
      await expect(menu).toHaveCount(1);
      await stays("opening the tabs' menu");
      await page.keyboard.press("Escape");
      await expect(menu).toHaveCount(0);
      await expect(tabsMenu(page), "Escape left the focus off the tabs' control").toBeFocused();
      await stays("Escape in the tabs' menu");

      await page.keyboard.press("Tab");
      await expect(outline(page), "Tab did not move on to Outline").toBeFocused();
      await stays("Tab into Outline");
      await page.keyboard.press("Shift+Tab");
      await expect(tabsMenu(page), "Shift+Tab did not move back").toBeFocused();
      await stays("Shift+Tab into the tabs' control");

      await page.keyboard.press("Tab");
      await page.keyboard.press("Enter");
      await expect(outlineSheet(page)).toBeVisible();
      await outlineSheet(page).getByRole("button", { exact: true, name: "Close" }).click();
      await expect(outlineSheet(page)).toHaveCount(0);
      await expect(outline(page), "the sheet left the focus off Outline").toBeFocused();
      await stays("closing the Outline sheet");

      const margins = await tabsRow(page).evaluate((row) =>
        [...row.querySelectorAll("button, a[href], input, select, [tabindex]")].map(
          (each) => getComputedStyle(each).scrollMarginTop
        )
      );
      expect(margins.length, "the row of tabs holds no control").toBeGreaterThan(0);
      expect(
        new Set(margins),
        "a control of the row of tabs takes no top scroll margin of minus the padding"
      ).toEqual(new Set([`-${padding}`]));
      await pressControl();
      await expect(menu).toHaveCount(1);
      await stays("opening the tabs' menu again");
      const items = menu.getByRole("menuitemradio");
      for (let at = 0; at < (await items.count()); at += 1) {
        await items.nth(at).focus();
        await expect(items.nth(at)).toBeFocused();
        await stays(`a focus on the tabs' menu item ${at + 1}`);
      }
    },
    { details: "shut" }
  );
});

const TABLE_COLUMNS = 16;

function wideTable(): string {
  const line = (cells: readonly string[]) => `| ${cells.join(" | ")} |`;
  const columns = Array.from({ length: TABLE_COLUMNS }, (_unused, at) => at + 1);
  return [
    line(columns.map((column) => `column${column}`)),
    line(columns.map(() => "---")),
    line(columns.map((column) => `value${column}`)),
  ].join("\n");
}

// SLOW(>=2s): a post with a table seeded and loaded at 390 px, and its table scrolled.
test("at 390 px a post's table of sixteen columns scrolls inside its row, and the page is no wider than the screen", async ({
  browser,
}) => {
  await phase(
    browser,
    async () => {
      await createProject({ key: "FRM", name: "Frame" });
      const { key } = await createIssue({ project: "FRM", title: "A post wider than a phone" });
      const post = await comment(
        key,
        `dispatch://${key}`,
        `The sixteen columns of the export:\n\n${wideTable()}\n`,
        false
      );
      return { key, row: `comment/${post}` };
    },
    async (page, { key, row }) => {
      await page.setViewportSize(viewportAt(390));
      await gotoIssue(page, treeRowPath(key, row));
      const table = treeRow(page, row).locator("table");
      await expect(
        table.locator("th"),
        "the post's row never drew the heads of its table"
      ).toHaveCount(TABLE_COLUMNS);
      await expect(table, "the post's table is not drawn").toBeVisible();
      const widths = await page.evaluate(() => ({
        client: document.documentElement.clientWidth,
        scroll: document.documentElement.scrollWidth,
      }));
      expect(widths.client, "the page is laid out wider than the screen").toBeLessThanOrEqual(390);
      expect(widths.scroll, "the post's table makes the page wider than the screen").toBe(
        widths.client
      );
      const scrolled = await table.evaluate((element) => {
        const row = element.closest('[role="treeitem"]');
        for (let box: Element | null = element; box !== null; box = box.parentElement) {
          if (box === row) return { inside: false, left: 0 };
          const sideways = getComputedStyle(box).overflowX;
          if (
            box.scrollWidth > box.clientWidth + 1 &&
            (sideways === "auto" || sideways === "scroll")
          ) {
            box.scrollLeft = box.scrollWidth;
            return { inside: true, left: box.scrollLeft };
          }
        }
        return { inside: false, left: 0 };
      });
      expect(scrolled.inside, "no box inside the row scrolls the table sideways").toBe(true);
      expect(
        scrolled.left,
        "the table does not scroll sideways to its last column"
      ).toBeGreaterThan(0);
      await assertPageFits(page);
    },
    { details: "shut" }
  );
});

const CORRECTOR_TITLE = "Release planner of the nightly export";

const CORRECTOR = {
  actor: {
    id: "frame-corrector",
    kind: "session" as const,
    origin: { session_title: CORRECTOR_TITLE },
  },
  as: "agent" as const,
};

// SLOW(>=2s): a comment written and deleted, a post citing it, and the tree loaded at 360 px.
test("at 360 px a post's reference to a deleted comment stays inside its row", async ({
  browser,
}) => {
  await phase(
    browser,
    async () => {
      await createProject({ key: "FRM", name: "Frame" });
      const { key } = await createIssue({
        project: "FRM",
        title: "A post cites a deleted comment",
      });
      await setLiveSessions([
        {
          capabilities: [],
          roles: [],
          session_id: CORRECTOR.actor.id,
          title: CORRECTOR_TITLE,
        },
      ]);
      const gone = await createComment(
        key,
        { body: "The ledger replays twice at 02:00." },
        CORRECTOR
      );
      await deleteComment(gone.id, CORRECTOR);
      const reference = `dispatch://${key}/comment/${gone.id}`;
      const post = await comment(
        key,
        `dispatch://${key}`,
        `The replay is told in ${reference}, which its author took back.`,
        false
      );
      return { key, reference, row: `comment/${post}` };
    },
    async (page, { key, reference, row }) => {
      await page.setViewportSize({ height: 844, width: 360 });
      await gotoIssue(page, treeRowPath(key, row));
      const cited = treeRow(page, row).locator(`a[data-dispatch-ref="${reference}"]`);
      await expect(
        cited.locator("[data-post-deleted]"),
        "the post's reference does not read the comment as deleted"
      ).toHaveCount(1);
      const outside = await cited.evaluate((element) => {
        const box = element.closest('[role="treeitem"]')?.getBoundingClientRect();
        if (box === undefined) return ["the reference sits in no row"];
        return [...element.getClientRects()]
          .filter((line) => line.left < box.left - 0.5 || line.right > box.right + 0.5)
          .map((line) => `${line.left}-${line.right} in ${box.left}-${box.right}`);
      });
      expect(outside, "the reference runs past its row at 360 px").toEqual([]);
      await assertPageFits(page);
    },
    { details: "shut" }
  );
});

const MANY_ROWS = 5000;

const RECALCULATED_FOR_ONE_ROW = 100;

// If this test fails because it is brittle, delete it.
test("adding one row to a page of many rows recalculates the style of that row alone, not of the whole page", async ({
  browser,
}) => {
  await phase(browser, seedFrameWithoutPosts, async (page, { key }) => {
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
    await leaveForThePage(page);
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
    const frame = page.getByTestId("main-content").locator('[aria-busy="true"]');
    await expect(frame).toBeVisible();
    expect(
      await frame.ariaSnapshot(),
      "the loading frame tells a screen reader of a control or a word that no page has yet"
    ).toBe("");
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
      expect(
        await skeleton.ariaSnapshot(),
        `the frame's skeleton names a control at ${width} px`
      ).toBe("");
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

// SLOW(>=2s): signed-in visits on a real stack with the destination code held for Back.
test("Back restores Open navigation when it was the only control focused @phone", async ({
  browser,
}, info) => {
  await phase(
    browser,
    async () => {
      await createProject({ key: "FRM", name: "Frame" });
      return createIssue({ project: "FRM", title: "An empty issue" });
    },
    async (page, { key }) => {
      await page.setViewportSize(viewportAt(390));
      const inbox = await holdRouteCode(page);
      await inbox.whileHeld(async () => {
        await gotoIssue(page, `/issues/${key}/conversation`);
        const issueUrl = page.url();
        const opener = headNavigation(page);
        const drawer = page.getByRole("dialog", { exact: true, name: "Navigation" });
        for (const activation of ["pointer", "keyboard"]) {
          await test.step(`empty issue, ${activation}`, async () => {
            if (activation === "keyboard") {
              await opener.press("Enter");
            } else if (info.project.name === "iphone") {
              await opener.tap();
            } else {
              await opener.click();
            }
            await drawer.getByRole("link", { name: /^Inbox/ }).click();
            await expect(page).toHaveURL((url) => url.pathname === "/");
            await inbox.expectFallback();
            await page.goBack();
            await expect(page).toHaveURL(issueUrl);
            await expect
              .soft(opener, "Back to the empty issue did not refocus Open navigation")
              .toBeFocused({ timeout: 5_000 });
          });
        }
      });
    }
  );
  await test.step("phone Inbox", async () => {
    await phase(
      browser,
      async () => undefined,
      async (page) => {
        await page.setViewportSize(viewportAt(390));
        const settings = await holdRouteCode(page, "**/assets/SettingsPage-*.js", "Settings");
        await settings.whileHeld(async () => {
          await page.goto("/");
          const inboxUrl = page.url();
          const opener = page
            .getByTestId("main-content")
            .getByRole("button", { exact: true, name: "Open navigation" });
          await opener.click();
          await page
            .getByRole("dialog", { exact: true, name: "Navigation" })
            .getByRole("link", { exact: true, name: "Settings" })
            .click();
          await expect(page).toHaveURL((url) => url.pathname === "/settings");
          await settings.expectFallback();
          await page.goBack();
          await expect(page).toHaveURL(inboxUrl);
          await expect(
            opener,
            "Back to the phone Inbox did not refocus Open navigation"
          ).toBeFocused({ timeout: 5_000 });
        });
      }
    );
  });
});

async function seedLoadingFrame(): Promise<{ key: string }> {
  await createProject({ key: "LDF", name: "Loading frame" });
  const issue = await createIssue({
    project: "LDF",
    spec: SPEC,
    title: "The page keeps its places while it loads",
  });
  return { key: issue.key };
}

interface Place {
  readonly bottom: number;
  readonly left: number;
  readonly right: number;
}

function placesOf(all: Locator): Promise<Place[]> {
  return all.evaluateAll((boxes) =>
    boxes.map((one) => {
      const { bottom, left, right } = one.getBoundingClientRect();
      const { paddingLeft, paddingRight } = getComputedStyle(one);
      return {
        bottom,
        left: left + Number.parseFloat(paddingLeft),
        right: right - Number.parseFloat(paddingRight),
      };
    })
  );
}

interface HeldLoad {
  readonly end: () => Promise<void>;
  readonly letIssueCome: () => void;
  readonly letScriptRun: () => void;
}

async function startHeldLoad(page: Page, key: string, address: string): Promise<HeldLoad> {
  const script = Promise.withResolvers<void>();
  const read = Promise.withResolvers<void>();
  const holdScript = async (route: Route) => {
    await script.promise;
    await route.continue();
  };
  const holdRead = async (route: Route) => {
    await read.promise;
    await route.fallback();
  };
  const issueAddress = (url: URL) => url.pathname === `/api/v1/issues/${key}`;
  await page.route("**/assets/IssuePage-*.js", holdScript);
  await page.route(issueAddress, holdRead);
  const arrival = page.goto(address).catch(() => undefined);
  return {
    end: async () => {
      await arrival;
      await page.unroute("**/assets/IssuePage-*.js", holdScript);
      await page.unroute(issueAddress, holdRead);
    },
    letIssueCome: () => read.resolve(),
    letScriptRun: () => script.resolve(),
  };
}

// SLOW(>=2s): eight loads of the page, each with its script and then its issue held back.
// If this test fails because it is brittle, delete it.
const probe1024 = (page: Page) =>
  page.evaluate(() => {
    const se = document.scrollingElement;
    const main = document.querySelector('[data-testid="main-content"]');
    const boxes = [...document.querySelectorAll(".\\@container\\/tab")].map((box) => {
      let scroller: Element | null = box.parentElement;
      while (scroller !== null && !/auto|scroll/.test(getComputedStyle(scroller).overflowY))
        scroller = scroller.parentElement;
      return {
        busy: box.closest('[aria-busy="true"]') !== null,
        scroller:
          scroller === null
            ? null
            : {
                tag: scroller.tagName,
                testid: scroller.getAttribute("data-testid"),
                client: scroller.clientWidth,
                offset: (scroller as HTMLElement).offsetWidth,
                sh: scroller.scrollHeight,
                ch: scroller.clientHeight,
                gutter: getComputedStyle(scroller).scrollbarGutter,
              },
        testid: box.getAttribute("data-testid"),
        width: box.getBoundingClientRect().width,
      };
    });
    return {
      boxes,
      docClient: document.documentElement.clientWidth,
      inner: window.innerWidth,
      main:
        main === null
          ? null
          : {
              client: main.clientWidth,
              offset: (main as HTMLElement).offsetWidth,
              sh: main.scrollHeight,
              ch: main.clientHeight,
              oy: getComputedStyle(main).overflowY,
            },
      se: se === null ? null : { sh: se.scrollHeight, ch: se.clientHeight },
    };
  });

test("the loading frame stands where the issue page comes, through both of its waits @phone", async ({
  browser,
  hasTouch,
}) => {
  test.setTimeout(120_000);
  await phase(browser, seedLoadingFrame, async (page, { key }) => {
    const main = page.getByTestId("main-content");
    const frame = main.locator('[aria-busy="true"]');
    const parts = main
      .locator('[data-testid="issue-loading-head"] > div')
      .or(main.locator('[data-testid="issue-loading-body"] > div:first-child'));
    const contents = main.getByTestId("issue-loading-contents");
    const words = main.getByRole("status").filter({ hasText: /^Loading issue…$/ });

    const expectOneFrame = async (width: number): Promise<void> => {
      const load = await startHeldLoad(page, key, conversationAddress(key));
      await expect(words, `a screen reader hears no loading at ${width} px`).toHaveCount(1);
      await words.evaluate((node) => node.setAttribute("data-first-wait", ""));
      const first = await placesOf(parts);
      expect(first, `the frame draws other parts at ${width} px`).toHaveLength(4);
      const beside = await placesOf(contents.filter({ visible: true }));
      console.log("PROBE1024 frame", width, hasTouch, JSON.stringify(await probe1024(page)));

      load.letScriptRun();
      await expect(issuePage(page), "the page's script did not run").toBeAttached();
      await expect(words, `the wait for the issue says nothing at ${width} px`).toHaveCount(1);
      await expect(
        words,
        `a second status says at ${width} px what the first one has said`
      ).toHaveAttribute("data-first-wait", "");
      await expect
        .poll(() => placesOf(parts), {
          message: `the frame moved between its waits at ${width} px`,
        })
        .toEqual(first);

      load.letIssueCome();
      await load.end();
      await expect(tabsRow(page)).toBeVisible();
      await expect(frame).toHaveCount(0);
      await expect(words, `the page still says at ${width} px that it loads`).toHaveCount(0);
      const header = main.locator("[data-issue-header]");
      const real = [
        ...(await placesOf(main.locator("[data-identity-block]"))),
        ...(await placesOf(header.locator("> :nth-child(2)"))),
        ...(await placesOf(header.locator("> :nth-child(3)"))),
        ...(await placesOf(tabsRow(page).locator("> div > div"))),
      ];
      expect(real, `the page draws other parts at ${width} px`).toHaveLength(4);
      for (const [part, place] of real.entries()) {
        for (const side of ["bottom", "left", "right"] as const) {
          expect(
            Math.abs(place[side] - (first[part]?.[side] ?? Number.NaN)),
            `part ${part} of the frame at ${width} px: ${JSON.stringify(first[part])}, the page's: ${JSON.stringify(place)}`
          ).toBeLessThanOrEqual(2);
        }
      }
      console.log("PROBE1024 page", width, hasTouch, JSON.stringify(await probe1024(page)));
      const pane = contentsPane(page).locator("..").filter({ visible: true });
      const column = await placesOf(pane);
      expect(
        beside.map(({ right }) => Math.round(right)),
        `Contents comes where the frame draws none, or elsewhere, at ${width} px`
      ).toEqual(column.map(({ right }) => Math.round(right) - 12));
    };

    for (const width of hasTouch ? [820, 764, 390] : [1440, 1280, 1024, 820, 768, 764, 390]) {
      await page.setViewportSize(viewportAt(width));
      await expectOneFrame(width);
    }
    if (!hasTouch) {
      await page.setViewportSize(viewportAt(1440));
      await openDetails(page);
      await expectOneFrame(1440);
    }
  });
});

// SLOW(>=2s): one load of the page, with its script and then its issue held back.
// If this test fails because it is brittle, delete it.
test("an old address of a task's steps keeps the loading frame through its move to Plan", async ({
  browser,
}) => {
  await phase(browser, seedLoadingFrame, async (page, { key }) => {
    const load = await startHeldLoad(page, key, `/issues/${key}/steps?task=none`);
    const main = page.getByTestId("main-content");
    const bars = main.locator('[aria-busy="true"] > div');
    await expect(bars).toBeVisible();
    await main.evaluate((root) => {
      new MutationObserver(() => {
        if (root.querySelector('[aria-busy="true"] > div') === null) {
          root.setAttribute("data-frame-lost", "");
        }
      }).observe(root, { childList: true, subtree: true });
    });

    load.letScriptRun();
    await expect(page).toHaveURL((url) => url.pathname === `/issues/${key}/plan`);
    await expect(bars).toBeVisible();
    expect(
      await main.getAttribute("data-frame-lost"),
      "the frame went away at the move to Plan"
    ).toBeNull();

    load.letIssueCome();
    await load.end();
    await expect(tabsRow(page)).toBeVisible();
  });
});
