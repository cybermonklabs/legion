/** @stack real each row signs in with the new page on and reads or writes an issue the server
 *  seeded: a comment and its reply box beside the drawer, a margin thread and its unsent draft
 *  across the drawer's moves, each drawer control's write, a refused write that opens the drawer,
 *  Blocked by's editor, the reads of a first load, a write held between the head and the drawer,
 *  the Retry of a refused read and of a refused unsubscribe, and the body's edges */

import { ANSWER_LINES, CONTROL_LABELS } from "../web/src/features/issue-page/page-words";
import {
  createComment,
  createIssue,
  createProject,
  getArtifact,
  getIssue,
  patchIssue,
} from "./api";
import { listTrigger } from "./filters";
import { nextFrames, resizeTo } from "./frames";
import {
  closeDetails,
  detailsClose,
  detailsControl,
  gotoIssue,
  marginResizeHandle,
  marginShell,
  openDetails,
  viewportAt,
} from "./issue-page";
import {
  CLAIM_TITLE,
  COMMENTED_WORDS,
  type ConversationScene,
  DRAWER_KEY,
  type DrawerScene,
  drawer,
  group,
  groupFold,
  phoneSheet,
  property,
  ROWS,
  SUBSCRIBER_SESSION,
  SUBSCRIBER_TITLE,
  seedConversation,
  seedDrawerIssue,
  storedChoice,
  WIDTH_KEY,
  watchBoxes,
} from "./issue-page-drawer";
import { focusRow } from "./issue-page-g";
import { composer } from "./issue-page-l";
import { withIssuePage } from "./issue-page-option";
import { actionsControl, actionsMenu } from "./issue-page-p";
import { test as dispatchTest, expect, type Locator, type Page } from "./test";
import { expectLoadSettled, watchApiRequests } from "./traffic";

const test = dispatchTest.extend({
  context: async ({ context, signedIn }, use) => {
    if (signedIn !== false) await withIssuePage(context, signedIn);
    await use(context);
  },
});

const BESIDE_THE_BODY = [
  { height: 900, width: 1440 },
  { height: 720, width: 1280 },
] as const;

async function seedReplyBox(): Promise<string> {
  await createProject({ key: "SDB", name: "Sidebar" });
  const { key } = await createIssue({ project: "SDB", title: "The drawer beside the body" });
  await createComment(key, { body: "Does the drawer leave the reply box alone?" });
  return key;
}

async function coveredPoints(parts: Readonly<Record<string, Locator>>) {
  const covered: string[] = [];
  let sampled = 0;
  for (const [name, part] of Object.entries(parts)) {
    await expect(part, `${name} is not drawn`).toBeVisible();
    const hits = await part.evaluate((element) => {
      const drawer = document.querySelector('[data-testid="desktop-margin-shell"]');
      const box = element.getBoundingClientRect();
      const under: string[] = [];
      let seen = 0;
      const bottom = Math.min(box.bottom, window.innerHeight);
      for (let x = box.left + 2; x < box.right - 1; x += 16) {
        for (let y = Math.max(box.top + 2, 0); y < bottom - 1; y += 16) {
          seen += 1;
          const hit = document.elementFromPoint(x, y);
          if (hit !== null && drawer?.contains(hit))
            under.push(`${Math.round(x)},${Math.round(y)}`);
        }
      }
      return { seen, under };
    });
    sampled += hits.seen;
    covered.push(...hits.under.map((point) => `${name} at ${point}`));
  }
  return { covered, sampled };
}

for (const viewport of BESIDE_THE_BODY) {
  test(`at ${viewport.width}x${viewport.height} with Details open no point of the body, of a reply box or of the tabs lies under Details`, async ({
    page,
  }) => {
    const key = await seedReplyBox();
    await page.setViewportSize(viewport);
    await gotoIssue(page, `/issues/${key}/conversation`);
    const column = page.getByTestId("issue-column");
    const replyBox = composer(page);
    await openDetails(page);
    await expect(marginShell(page)).toBeVisible();
    const { covered, sampled } = await coveredPoints({
      "the body column": column,
      "the reply box": replyBox,
      "the tabs": page.getByTestId("issue-presets"),
    });
    expect(sampled, "no point was sampled").toBeGreaterThan(100);
    expect(covered, `${covered.length} of ${sampled} points lie under Details`).toEqual([]);
  });
}

for (const viewport of BESIDE_THE_BODY) {
  test(`${ROWS.contentsRoom} at ${viewport.width}x${viewport.height}`, async ({ page }) => {
    const key = await seedReplyBox();
    await page.setViewportSize(viewport);
    await gotoIssue(page, `/issues/${key}/conversation`);
    await closeDetails(page);
    const pane = page.getByRole("complementary", { exact: true, name: CONTROL_LABELS.contents });
    const column = page.getByTestId("issue-column");
    await expect(pane, "the Contents pane does not stand with the drawer shut").toBeVisible();
    await openDetails(page);
    await expect(marginShell(page)).toBeVisible();
    await expect
      .poll(async () => {
        if (!(await pane.isVisible())) return "the pane folds";
        const room = await column.evaluate((box) => {
          const style = getComputedStyle(box);
          return (
            box.clientWidth -
            Number.parseFloat(style.paddingLeft) -
            Number.parseFloat(style.paddingRight)
          );
        });
        return room >= 600 ? "the body keeps 600 px" : `the body keeps ${room} px`;
      })
      .toMatch(/^the (pane folds|body keeps 600 px)$/);
  });
}

function sortedKeys(keys: readonly string[] | null | undefined): string[] {
  return [...(keys ?? [])].sort();
}

const DRAFT = "An unsent reply the drawer must keep";

function replyField(page: Page): Locator {
  return page.getByRole("textbox", { exact: true, name: "Reply" }).filter({ visible: true });
}

async function openThreadWithDraft(page: Page, scene: ConversationScene): Promise<void> {
  const card = drawer(page).locator(`[data-margin-item="${scene.comment}"]`);
  if (!(await card.isVisible())) {
    const row = await focusRow(page, scene.row);
    await row.press("Enter");
  }
  await openAgain(page);
  await expect(card, "the drawer draws no margin thread").toBeVisible();
  if ((await card.getAttribute("aria-expanded")) !== "true") {
    await card.getByRole("button", { expanded: false }).first().click();
  }
  await expect(card).toHaveAttribute("aria-expanded", "true");
  const field = card.getByRole("textbox", { exact: true, name: "Reply" });
  if (!(await field.isVisible())) {
    await card.getByRole("button", { exact: true, name: "Reply" }).click();
  }
  await field.fill(DRAFT);
  await expect(field).toHaveValue(DRAFT);
}

async function lateComments(page: Page): Promise<string[]> {
  const held: string[] = [];
  await page.route(/\/api\/v1\/(issues|artifacts)\/[^/]+\/comments/, async (route) => {
    if (route.request().method() === "GET") {
      held.push(new URL(route.request().url()).pathname);
      await new Promise((resolve) => setTimeout(resolve, 1_500));
    }
    await route.fallback();
  });
  return held;
}

async function expectKept(page: Page, comment: string, after: string): Promise<void> {
  await expect(replyField(page), `${after}: the reply box is gone`).toHaveCount(1);
  await expect(replyField(page), `${after}: the unsent draft is gone`).toHaveValue(DRAFT);
  const card = page.locator(`[data-margin-item="${comment}"]`).filter({ visible: true });
  if ((await card.count()) > 0) {
    await expect(card.first(), `${after}: the thread closed`).toHaveAttribute(
      "aria-expanded",
      "true"
    );
  }
}

async function pressOutsideFields(page: Page, key: string): Promise<void> {
  await detailsControl(page).focus();
  await page.keyboard.press(key);
}

async function openAgain(page: Page): Promise<void> {
  if ((await detailsControl(page).getAttribute("aria-expanded")) === "true") return;
  await detailsControl(page).click();
  await expect(drawer(page)).toBeVisible();
}

// SLOW(>=2s): one seeded spec thread, then about a dozen opens, closes, resizes and width changes.
test(`${ROWS.conversation} at 1440 px and across 1280, 1024, 768, 767, 761 and 760 px`, async ({
  page,
}) => {
  test.setTimeout(180_000);
  const scene = await seedConversation();
  await page.setViewportSize(viewportAt(1440));
  await gotoIssue(page, scene.path);
  await openThreadWithDraft(page, scene);
  await closeDetails(page);
  await openAgain(page);
  await expectKept(page, scene.comment, "a close and an open by the control");
  await detailsClose(page).click();
  await expect(drawer(page)).toBeHidden();
  await pressOutsideFields(page, "Shift+M");
  await expect(drawer(page)).toBeVisible();
  await expectKept(page, scene.comment, "Close and Shift+M");
  await pressOutsideFields(page, "Shift+M");
  await expect(drawer(page)).toBeHidden();
  await page.keyboard.press("Shift+M");
  await expect(drawer(page)).toBeVisible();
  await expectKept(page, scene.comment, "Shift+M twice");
  const handle = marginResizeHandle(page);
  await handle.focus();
  for (const key of ["ArrowLeft", "ArrowLeft", "ArrowRight", "ArrowRight", "ArrowRight"]) {
    await page.keyboard.press(key);
  }
  await expectKept(page, scene.comment, "a resize of the drawer");
  for (const width of [1280, 1279, 1280, 1024, 1023, 1024, 768, 767, 768, 761, 760, 761]) {
    await resizeTo(page, viewportAt(width));
    await openAgain(page);
    await expectKept(page, scene.comment, `a width change to ${width} px`);
  }
});

// SLOW(>=2s): one seeded spec thread, a draft, then the width crosses 1023 and back.
test(`${ROWS.conversation}: at 1024 px an unsent draft survives 1023 px`, async ({ page }) => {
  const scene = await seedConversation();
  const held = await lateComments(page);
  await page.setViewportSize(viewportAt(1024));
  await gotoIssue(page, scene.path);
  await expect(drawer(page), "the thread's address did not open the drawer").toBeVisible();
  await openThreadWithDraft(page, scene);
  expect(held.length, "no comments read was held").toBeGreaterThan(0);
  for (const width of [1023, 1024]) {
    await resizeTo(page, viewportAt(width));
    await openAgain(page);
    await expectKept(page, scene.comment, `a width change to ${width} px`);
  }
});

// SLOW(>=2s): one seeded spec thread, then a resize and Shift+M at 1280x720.
test(`${ROWS.conversation}: at 1280x720 with the comments open`, async ({ page }) => {
  const scene = await seedConversation();
  await page.setViewportSize({ height: 720, width: 1280 });
  await gotoIssue(page, scene.path);
  await expect(page.getByText(COMMENTED_WORDS.split(" ").slice(0, 3).join(" "))).toBeVisible();
  await openThreadWithDraft(page, scene);
  await marginResizeHandle(page).focus();
  await page.keyboard.press("ArrowLeft");
  await expectKept(page, scene.comment, "a resize at 1280x720");
  await pressOutsideFields(page, "Shift+M");
  await expect(drawer(page)).toBeHidden();
  await page.keyboard.press("Shift+M");
  await expect(drawer(page)).toBeVisible();
  await expectKept(page, scene.comment, "Shift+M twice at 1280x720");
});

async function seedWrites() {
  const scene = await seedDrawerIssue();
  const parent = await createIssue({ force: true, project: scene.project, title: "A new parent" });
  const third = await createIssue({
    force: true,
    project: scene.project,
    title: "A third blocker",
  });
  await patchIssue(scene.issue, { assignee: null, due_date: null, labels: [], parent: null });
  return { ...scene, newParent: parent.key, third: third.key };
}

async function valueControl(page: Page, label: string, name: RegExp): Promise<void> {
  await property(page, label).getByRole("button", { name }).click();
}

// SLOW(>=2s): a seeded issue with a claim and an approval, then nine writes, each read back from the server and again from the page after a reload.
test(ROWS.writes, async ({ page }) => {
  test.setTimeout(180_000);
  const scene = await seedWrites();
  const key = scene.issue;
  await page.setViewportSize(viewportAt(1440));
  await gotoIssue(page, `/issues/${key}`);
  await expect(drawer(page), "the drawer is not open on arrival").toBeVisible();

  await test.step("labels", async () => {
    await property(page, "Labels")
      .getByRole("button", { name: /^(Edit labels|Add a label|Add label)/ })
      .click();
    const search = page.getByRole("combobox", { name: "Search or create label" });
    await search.fill("frontend");
    await search.press("Enter");
    await page.keyboard.press("Escape");
    await expect.poll(async () => (await getIssue(key)).labels).toEqual(["frontend"]);
  });
  await test.step("assignee", async () => {
    const trigger = listTrigger(property(page, "Assignee"), `Assignee of ${key}`);
    await trigger.click();
    await page.getByRole("option", { exact: true, name: "bob" }).click();
    await expect.poll(async () => (await getIssue(key)).assignee).toBe("bob");
  });
  await test.step("route", async () => {
    await property(page, "Messages go to")
      .getByRole("button", { name: /^Messages default to / })
      .click();
    await property(page, "Messages go to")
      .getByRole("textbox", { name: "Messages go to" })
      .fill("role:legion-controller-core");
    await page.getByRole("button", { exact: true, name: "Save route" }).click();
    await expect.poll(async () => (await getIssue(key)).route).toBe("role:legion-controller-core");
  });
  await test.step("parent", async () => {
    await property(page, "Parent").getByRole("button", { name: "Set parent issue" }).click();
    await property(page, "Parent")
      .getByRole("textbox", { exact: true, name: "Parent" })
      .fill(scene.newParent);
    await page.getByRole("button", { exact: true, name: "Save parent" }).click();
    await expect.poll(async () => (await getIssue(key)).parent).toBe(scene.newParent);
  });
  await test.step("due date", async () => {
    await valueControl(page, "Due date", new RegExp(`Due date of ${key}$`));
    const due = property(page, "Due date").getByLabel(`Due date of ${key}`, { exact: true });
    await due.fill("2027-03-31");
    await due.press("Enter");
    await expect.poll(async () => (await getIssue(key)).due_date).toBe("2027-03-31");
  });
  await test.step("blocked by", async () => {
    await property(page, "Blocked by")
      .getByRole("button", { name: `Edit issues ${key} waits on` })
      .click();
    const box = property(page, "Blocked by").getByRole("textbox");
    await box.fill([...scene.blockers, scene.third].join(" "));
    await box.press("Enter");
    await expect
      .poll(async () => sortedKeys((await getIssue(key)).blocked_by))
      .toEqual(sortedKeys([...scene.blockers, scene.third]));
  });
  await test.step("repository", async () => {
    await valueControl(page, "Repository", new RegExp(`Repository of ${key}$`));
    const box = property(page, "Repository").getByLabel(`Repository of ${key}`, { exact: true });
    await box.fill("acme/gadgets");
    await box.press("Enter");
    await expect.poll(async () => (await getIssue(key)).repo).toBe("acme/gadgets");
  });
  await test.step("release the claim", async () => {
    await property(page, "Claimed by")
      .getByRole("button", { name: `Release the claim on ${key}` })
      .click();
    await expect.poll(async () => (await getIssue(key)).claim).toBeNull();
  });
  await test.step("approve", async () => {
    await group(page, "review")
      .getByRole("button", { name: /^Approve\b/ })
      .click();
    await expect.poll(async () => (await getArtifact(scene.spec)).approval?.state).toBe("approved");
  });

  await test.step("each value reads back after a reload", async () => {
    await page.reload();
    await expect(drawer(page)).toBeVisible();
    await expect(property(page, "Labels")).toContainText("frontend");
    await expect(property(page, "Assignee")).toContainText("bob");
    await expect(property(page, "Messages go to")).toContainText("role:legion-controller-core");
    await expect(property(page, "Parent")).toContainText(scene.newParent);
    await expect(property(page, "Due date")).toContainText("2027-03-31");
    await expect(
      property(page, "Blocked by").locator(`a[href="/issues/${scene.third}"]`)
    ).toBeVisible();
    await expect(property(page, "Repository")).toContainText("acme/gadgets");
    await expect(property(page, "Claimed by")).not.toContainText(CLAIM_TITLE);
    await expect(group(page, "review")).toContainText(/Approved/);
  });
});

interface Refusal {
  readonly label: string;
  readonly start: (page: Page, key: string, scene: DrawerScene) => Promise<void>;
}

const REFUSALS: readonly Refusal[] = [
  {
    label: "Messages go to",
    start: async (page) => {
      await property(page, "Messages go to")
        .getByRole("button", { name: /^Messages default to / })
        .click();
      await property(page, "Messages go to")
        .getByRole("textbox", { name: "Messages go to" })
        .fill("role:legion-refused");
      await page.getByRole("button", { exact: true, name: "Save route" }).click();
    },
  },
  {
    label: "Parent",
    start: async (page, _key, scene) => {
      await property(page, "Parent").getByRole("button", { name: "Edit parent issue" }).click();
      await property(page, "Parent")
        .getByRole("textbox", { exact: true, name: "Parent" })
        .fill(scene.blockers[1] ?? "");
      await page.getByRole("button", { exact: true, name: "Save parent" }).click();
    },
  },
  {
    label: "Due date",
    start: async (page, key) => {
      await valueControl(page, "Due date", new RegExp(`Due date of ${key}$`));
      const due = property(page, "Due date").getByLabel(`Due date of ${key}`, { exact: true });
      await due.fill("2027-04-30");
      await due.press("Enter");
    },
  },
  {
    label: "Repository",
    start: async (page, key) => {
      await valueControl(page, "Repository", new RegExp(`Repository of ${key}$`));
      const box = property(page, "Repository").getByLabel(`Repository of ${key}`, { exact: true });
      await box.fill("zed/elsewhere");
      await box.press("Enter");
    },
  },
];

const GROUP_OF: Readonly<Record<string, "people" | "where" | "code">> = {
  "Due date": "where",
  "Messages go to": "people",
  Parent: "where",
  Repository: "code",
};

// SLOW(>=2s): one seeded issue, then four writes each held, the drawer shut, and refused.
test(ROWS.refusals, async ({ page }) => {
  test.setTimeout(180_000);
  const scene = await seedDrawerIssue();
  const key = scene.issue;
  await page.setViewportSize(viewportAt(1440));
  await gotoIssue(page, `/issues/${key}`);
  await expect(drawer(page)).toBeVisible();
  for (const refusal of REFUSALS) {
    await test.step(refusal.label, async () => {
      await openAgain(page);
      const { promise: held, resolve: release } = Promise.withResolvers<void>();
      let sent = false;
      await page.route(`**/api/v1/issues/${key}`, async (route) => {
        if (route.request().method() !== "PATCH") return route.fallback();
        sent = true;
        await held;
        await route.fulfill({
          json: { code: "INVALID_ISSUE", error: `${refusal.label} is refused here` },
          status: 400,
        });
      });
      await refusal.start(page, key, scene);
      await expect.poll(() => sent, { message: `${refusal.label} sent no write` }).toBe(true);
      const fold = groupFold(page, GROUP_OF[refusal.label] ?? "people");
      await fold.click();
      await expect(fold).toHaveAttribute("aria-expanded", "false");
      await detailsClose(page).click();
      await expect(drawer(page), "the drawer did not shut over the held write").toBeHidden();
      release();
      await expect(
        drawer(page),
        `a refused ${refusal.label} did not open the drawer`
      ).toBeVisible();
      await expect(fold, `a refused ${refusal.label} did not open its group`).toHaveAttribute(
        "aria-expanded",
        "true"
      );
      const alert = property(page, refusal.label).getByRole("alert");
      await expect(alert, `the ${refusal.label} row does not say the refusal`).toBeVisible();
      await expect(alert, `the ${refusal.label} row's refusal is out of view`).toBeInViewport();
      await page.unroute(`**/api/v1/issues/${key}`);
      await page.reload();
      await expect(detailsControl(page)).toBeVisible();
    });
  }
});

async function blockersWrite(page: Page, width: number): Promise<void> {
  const scene = await seedWrites();
  const key = scene.issue;
  await page.setViewportSize(viewportAt(width));
  await gotoIssue(page, `/issues/${key}`);
  if (width >= 1280) await expect(drawer(page), "the drawer is not open on arrival").toBeVisible();
  else await openAgain(page);
  const row = property(page, "Blocked by");
  const editors = row.getByRole("button", { name: `Edit issues ${key} waits on` });
  await expect(editors, `at ${width} px Blocked by keeps no one editor control`).toHaveCount(1);
  const box = row.getByRole("textbox", { exact: true, name: `Issues ${key} waits on` });
  const save = async (keys: string) => {
    await editors.click();
    await box.fill(keys);
    await box.press("Enter");
  };
  const all = [...scene.blockers, scene.third];
  await save(all.join(" "));
  await expect
    .poll(async () => sortedKeys((await getIssue(key)).blocked_by))
    .toEqual(sortedKeys(all));
  await expect(row.locator(`a[href="/issues/${scene.third}"]`).locator("xpath=..")).toContainText(
    "A third blocker"
  );
  const kept = [scene.blockers[0] ?? "", scene.third];
  await save(kept.join(" "));
  await expect
    .poll(async () => sortedKeys((await getIssue(key)).blocked_by))
    .toEqual(sortedKeys(kept));
  await expect(row.locator(`a[href="/issues/${scene.blockers[1]}"]`)).toHaveCount(0);
  await expect(row.locator(`a[href="/issues/${scene.third}"]`)).toBeVisible();
  const typed = `${scene.blockers[0]} ${scene.project}-999`;
  await editors.click();
  await box.fill(typed);
  await box.press("Enter");
  await expect(row.getByRole("alert"), "the missing key is not refused").toHaveText(
    `There is no issue ${scene.project}-999.`
  );
  await expect(box, "the typed keys left the box").toHaveValue(typed);
  expect(sortedKeys((await getIssue(key)).blocked_by), "the refused list was saved").toEqual(
    sortedKeys(kept)
  );
}

for (const width of [1440, 1024]) {
  // SLOW(>=2s): a seeded issue, then three saves through the editor, each read from the server.
  test(`${ROWS.blockersWrite} at ${width} px`, async ({ page }) => {
    await blockersWrite(page, width);
  });
}

// SLOW(>=2s): a seeded issue, then three saves through the editor in the phone sheet.
test(`${ROWS.blockersWrite} at 390 px @phone @phone-only`, async ({ page }) => {
  await blockersWrite(page, 390);
  await expect(phoneSheet(page)).toBeVisible();
});

// SLOW(>=2s): the seeded issue loaded once with every read counted until the page is quiet.
test(`${ROWS.gets} at 1440 px`, async ({ page }) => {
  const scene = await seedDrawerIssue();
  await page.setViewportSize(viewportAt(1440));
  const reads = watchApiRequests(page);
  await page.goto(`/issues/${scene.issue}`);
  await expect(page.locator("[data-issue-page]")).toHaveCount(1);
  await expectLoadSettled(reads);
  await nextFrames(page);
  const gets = reads.requests.filter((request) => request.method === "GET");
  const routes = new Map<string, number>();
  for (const request of gets) routes.set(request.route, (routes.get(request.route) ?? 0) + 1);
  const paths = new Map<string, number>();
  for (const request of gets) paths.set(request.path, (paths.get(request.path) ?? 0) + 1);
  const counted = {
    drawerOpen: await drawer(page).isVisible(),
    paths: Object.fromEntries([...paths].sort()),
    routes: Object.fromEntries([...routes].sort()),
    total: gets.length,
  };
  test.info().annotations.push({ description: JSON.stringify(counted), type: "first-load GETs" });
  console.log(`DRAWER-GETS ${JSON.stringify(counted)}`);
  expect(
    gets.some((request) => request.path.startsWith(`/api/v1/issues/${scene.issue}`)),
    "the load read no issue, so the count proves nothing"
  ).toBe(true);
});

// SLOW(>=2s): one seeded spec thread, loaded by its address over a stored shut choice.
test(ROWS.addressOpens, async ({ page }) => {
  const scene = await seedConversation();
  await page.addInitScript((key) => window.localStorage.setItem(key, "shut"), DRAWER_KEY);
  await page.setViewportSize(viewportAt(1440));
  await gotoIssue(page, `/issues/${scene.issue}`);
  await expect(detailsControl(page)).toBeVisible();
  await expect(drawer(page), "the stored shut choice was not followed").toBeHidden();
  await gotoIssue(page, scene.path);
  await expect(drawer(page), "the thread's address did not open the drawer").toBeVisible();
  await openThreadWithDraft(page, scene);
  expect(await storedChoice(page), "the address overwrote the stored choice").toBe("shut");
});

// SLOW(>=2s): the seeded issue loaded with the margin's code held back for 1.5 s.
test(`${ROWS.reserved} at 1440 px`, async ({ page }) => {
  const scene = await seedDrawerIssue();
  const watched = await watchBoxes(page, { body: '[data-testid="issue-column"]' });
  const held: string[] = [];
  await page.route(/\/assets\/[^/]*Margin[^/]*\.js$/, async (route) => {
    held.push(new URL(route.request().url()).pathname);
    await new Promise((resolve) => setTimeout(resolve, 1_500));
    await route.fallback();
  });
  await page.setViewportSize(viewportAt(1440));
  await gotoIssue(page, `/issues/${scene.issue}`);
  await expect(drawer(page)).toBeVisible();
  await nextFrames(page);
  expect(held, "no chunk of the margin's code was held, so the row proves nothing").not.toEqual([]);
  const first = (await watched.first()).body;
  const now = (await watched.now()).body;
  expect(first, "no frame drew the body").toBeDefined();
  const moved = Math.abs(
    (first?.x ?? 0) + (first?.width ?? 0) - ((now?.x ?? 0) + (now?.width ?? 0))
  );
  expect(
    moved,
    `the body's right edge moved ${Math.round(moved)} px as the drawer's code landed`
  ).toBeLessThanOrEqual(1);
});

function retryOf(alert: Locator): Locator {
  return alert.locator("xpath=..").getByRole("button", { exact: true, name: "Retry" });
}

const REFUSED_READ = {
  json: { code: "INTERNAL", error: "The test refused this read." },
  status: 500,
};

// SLOW(>=2s): a seeded issue with a subscriber; the collaborators' read and the subscribers' read are refused and retried, then an unsubscribe is refused and retried.
test(ROWS.retries, async ({ page }) => {
  test.setTimeout(120_000);
  const scene = await seedDrawerIssue();
  const key = scene.issue;
  const refuse = { collaborators: true, subscribers: true, unsubscribe: true };
  let unsubscribes = 0;
  await page.route(
    (url) => url.pathname === `/api/v1/issues/${key}/collaborators`,
    async (route) => (refuse.collaborators ? route.fulfill(REFUSED_READ) : route.fallback())
  );
  await page.route(
    (url) => url.pathname === `/api/v2/issues/${key}/subscribers`,
    async (route) =>
      route.request().method() === "GET" && refuse.subscribers
        ? route.fulfill(REFUSED_READ)
        : route.fallback()
  );
  await page.route(
    (url) => url.pathname === `/api/v2/issues/${key}/subscribers/${SUBSCRIBER_SESSION}`,
    async (route) => {
      if (route.request().method() !== "DELETE") return route.fallback();
      unsubscribes += 1;
      if (!refuse.unsubscribe) return route.fallback();
      return route.fulfill({
        json: { code: "LISTENER_REFUSED", error: "The test refused this unsubscribe." },
        status: 400,
      });
    }
  );
  await page.setViewportSize(viewportAt(1440));
  await gotoIssue(page, `/issues/${key}`);
  await expect(drawer(page)).toBeVisible();

  await test.step("the collaborators' read", async () => {
    const row = property(page, "Collaborators");
    await row.getByRole("button", { exact: true, name: "Collaborators Count them" }).click();
    const alert = row.getByRole("alert");
    await expect(alert, "a refused read of the collaborators draws no line").toHaveText(
      "Couldn't load who worked this issue.",
      { timeout: 30_000 }
    );
    await expect(retryOf(alert), "the refused read has no Retry of its own").toHaveCount(1);
    refuse.collaborators = false;
    await retryOf(alert).click();
    await expect(row.getByRole("region", { exact: true, name: "Collaborators" })).toBeVisible();
    await expect(row.getByRole("alert")).toHaveCount(0);
  });

  const box = page.getByTestId("issue-following");
  await test.step("the subscribers' read", async () => {
    await actionsControl(page).click();
    await actionsMenu(page).getByRole("menuitem").filter({ hasText: "Agents following" }).click();
    const alert = box.getByRole("alert");
    await expect(alert, "a refused read of the subscribers draws no line").toHaveText(
      "Subscribed agents unavailable — Envoy listener unreachable.",
      { timeout: 30_000 }
    );
    await expect(retryOf(alert), "the refused read has no Retry of its own").toHaveCount(1);
    refuse.subscribers = false;
    await retryOf(alert).click();
    await expect(box.getByText(SUBSCRIBER_TITLE, { exact: true })).toBeVisible();
    await expect(box.getByRole("alert")).toHaveCount(0);
  });

  await test.step("the unsubscribe", async () => {
    const agent = box.getByRole("listitem").filter({ hasText: SUBSCRIBER_TITLE });
    await agent.getByRole("button", { exact: true, name: "Unsubscribe" }).click();
    const dialog = page.getByRole("dialog", { name: "Unsubscribe" });
    await dialog.getByRole("button", { exact: true, name: "Confirm" }).click();
    await expect.poll(() => unsubscribes, { message: "the unsubscribe was not sent" }).toBe(1);
    const alert = box.getByRole("alert");
    await expect(alert, "a refused unsubscribe draws no line").toHaveCount(1);
    await expect(retryOf(alert), "the refused unsubscribe has no Retry of its own").toHaveCount(1);
    await expect(box.getByRole("button", { exact: true, name: "Retry" })).toHaveCount(1);
    refuse.unsubscribe = false;
    await retryOf(alert).click();
    await expect
      .poll(() => unsubscribes, { message: "Retry sent the unsubscribe no second time" })
      .toBe(2);
    await expect(agent.getByText("Unsubscribe requested", { exact: true })).toBeVisible();
    await expect(box.getByRole("alert")).toHaveCount(0);
  });
});

// SLOW(>=2s): an issue with no children; a route save from the drawer held at the network while the head closes the issue, then let through.
test(ROWS.heldWrite, async ({ page }) => {
  test.setTimeout(120_000);
  await createProject({ key: "SDB", name: "Sidebar" });
  const { key } = await createIssue({ project: "SDB", title: "A lone issue the head closes" });
  const { promise: held, resolve: release } = Promise.withResolvers<void>();
  const sent: string[] = [];
  await page.route(`**/api/v1/issues/${key}`, async (route) => {
    if (route.request().method() !== "PATCH") return route.fallback();
    sent.push(route.request().postData() ?? "");
    if (sent.length === 1) await held;
    return route.fallback();
  });
  await page.setViewportSize(viewportAt(1440));
  await gotoIssue(page, `/issues/${key}`);
  await expect(drawer(page)).toBeVisible();
  const close = page.locator('[data-issue-action="close"]');
  await expect(close, "the head draws no Close").toBeVisible();
  await expect(close).not.toHaveAttribute("aria-busy", "true");
  const route = property(page, "Messages go to");
  await route.getByRole("button", { name: /^Messages default to / }).click();
  await route.getByRole("textbox", { name: "Messages go to" }).fill("role:legion-held");
  await page.getByRole("button", { exact: true, name: "Save route" }).click();
  await expect.poll(() => sent.length, { message: "the route save sent no write" }).toBe(1);
  await close.click();
  await expect(
    close,
    "Close pressed while the drawer's write is out was not kept as Closing…"
  ).toHaveText(ANSWER_LINES.saving_close);
  await nextFrames(page);
  await page.waitForTimeout(500);
  expect(sent.length, "the head sent a second write while the first was out").toBe(1);
  release();
  await expect.poll(async () => (await getIssue(key)).route).toBe("role:legion-held");
  await expect(route, "the drawer does not show the saved route").toContainText("role:legion-held");
  await expect
    .poll(async () => (await getIssue(key)).status, {
      message: "the Close kept during the drawer's write did not go once that write landed",
    })
    .toBe("done");
  const bodies = sent.map((body) => JSON.parse(body) as Record<string, unknown>);
  expect(bodies.length, "the head sent the Close more than once, or not at all").toBe(2);
  expect(bodies[0]?.route, "the first write was not the drawer's route").toBe("role:legion-held");
  expect(bodies[1]?.status, "the second write was not the kept Close").toBe("done");
});

// SLOW(>=2s): a seeded issue loaded at 1280 px with a stored drawer width of 560 px.
test(ROWS.bodyEdges, async ({ page }) => {
  const scene = await seedDrawerIssue();
  await page.addInitScript((key) => window.localStorage.setItem(key, "560"), WIDTH_KEY);
  await page.setViewportSize({ height: 800, width: 1280 });
  await gotoIssue(page, `/issues/${scene.issue}`);
  await expect(drawer(page)).toBeVisible();
  await expect
    .poll(async () => Math.round((await drawer(page).boundingBox())?.width ?? 0))
    .toBe(560);
  const edges = await page.getByTestId("issue-column").evaluate((column) => {
    const box = column.getBoundingClientRect();
    const aside = document.querySelector("aside[data-details]")?.getBoundingClientRect();
    const parts: DOMRect[] = [];
    const range = document.createRange();
    const texts = document.createTreeWalker(column, NodeFilter.SHOW_TEXT);
    for (let text = texts.nextNode(); text !== null; text = texts.nextNode()) {
      const parent = text.parentElement;
      if ((text.textContent ?? "").trim() === "" || parent === null) continue;
      if (!parent.checkVisibility({ visibilityProperty: true })) continue;
      range.selectNodeContents(text);
      parts.push(
        ...[...range.getClientRects()].filter((part) => part.width > 0 && part.height > 0)
      );
    }
    const right = Math.min(box.right, aside?.left ?? box.right);
    return {
      left: Math.min(...parts.map((part) => part.left)) - box.left,
      parts: parts.length,
      right: right - Math.max(...parts.map((part) => part.right)),
      underDetails: aside === undefined ? 0 : box.right - aside.left,
    };
  });
  expect(edges.parts, "the body draws nothing to measure").toBeGreaterThan(0);
  expect(edges.underDetails, "the body runs under Details").toBeLessThanOrEqual(0.5);
  expect(edges.left, "the body's left edge keeps less than 24 px").toBeGreaterThanOrEqual(23.5);
  expect(edges.right, "the body's right edge keeps less than 24 px").toBeGreaterThanOrEqual(23.5);
});
