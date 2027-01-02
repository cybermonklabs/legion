/**
 * @stack real each row writes to Dispatch from the keyboard, and reads where the focus is once
 * Dispatch refuses the read that follows and the page gives way to its error; a save that was made
 * before reads the page itself, and after an ordinary one the live event does
 */
import {
  answerAsk,
  baseUrl,
  createComment,
  createIssue,
  createPriority,
  createProject,
  editComment,
  getAsk,
  mintAgentToken,
  patchIssue,
  userHeaders,
} from "./api";
import { listTrigger, pickFromList } from "./filters";
import { afterPress, expectFocus, untilRoutesSeeRequests } from "./held-press";
import { seedAsk } from "./inbox-drawer";
import { answerCard, DONE, inboxPane, inboxRow } from "./inbox-pane";
import { inboxAt, seedOpenPage } from "./inbox-reading-pane";
import { openIssueDetails } from "./issue-details";
import { openDetails } from "./issue-page";
import { withIssuePage } from "./issue-page-option";
import { expectFocusKept, expectHandedOn, returnToTab } from "./refused-read";
import { expect, type Locator, type Page, test } from "./test";

const WINDOW_WIDTH = 1280;

test.use({ viewport: { height: 900, width: WINDOW_WIDTH } });

const TITLE = "Hang the lanterns";

const READS = [
  { after: "the read of a save made before", savedBefore: true },
  { after: "the read that the live event of the save starts", savedBefore: false },
] as const;

async function refuseReadsAfterWrite(
  page: Page,
  path: string | RegExp,
  {
    held,
    reads,
    savedBefore = false,
  }: { held?: Promise<void>; reads?: string; savedBefore?: boolean } = {}
) {
  let asked = 0;
  let written = 0;
  let refused = 0;
  await page.route(
    ({ pathname }) =>
      pathname === reads || (typeof path === "string" ? pathname === path : path.test(pathname)),
    async (route) => {
      if (route.request().method() === "GET") {
        if (written === 0) return route.fallback();
        refused += 1;
        return route.fulfill({
          json: { code: "FORBIDDEN", error: "not your project" },
          status: 403,
        });
      }
      if (route.request().postDataJSON()?.dry_run === true) return route.fallback();
      asked += 1;
      await held;
      const response = await route.fetch();
      expect(response.ok(), `Dispatch answered the write with ${response.status()}`).toBe(true);
      written += 1;
      return savedBefore
        ? route.fulfill({
            json: { code: "KEY_COMMITTED", error: "this write was made before" },
            status: 409,
          })
        : route.fulfill({ response });
    }
  );
  return { asked: () => asked, refused: () => refused, written: () => written };
}

interface Box {
  readonly box: string;
  readonly opener: string;
  readonly text: (other: string) => string;
}

const boxesOn: Record<"new" | "old", (key: string) => Record<string, Box>> = {
  new: (key) => ({
    title: {
      box: "Issue title",
      opener: "Edit title",
      text: () => "Hang more lanterns",
    },
    route: {
      box: "Messages go to",
      opener: "Messages default to no route",
      text: () => "role:reviewer",
    },
    parent: {
      box: "Parent",
      opener: "Set parent issue",
      text: (other) => other,
    },
    "Blocked by": {
      box: `Issues ${key} waits on`,
      opener: `Add issues ${key} waits on`,
      text: (other) => other,
    },
    "due date": {
      box: `Due date of ${key}`,
      opener: `None, Due date of ${key}`,
      text: () => "2027-03-04",
    },
    repository: {
      box: `Repository of ${key}`,
      opener: `None, Repository of ${key}`,
      text: () => "acme/gadgets",
    },
  }),
  old: () => ({
    title: {
      box: "Issue title",
      opener: "Edit title",
      text: () => "Hang more lanterns",
    },
    route: {
      box: "Message route",
      opener: "Messages default to no route",
      text: () => "role:reviewer",
    },
    parent: {
      box: "Parent",
      opener: "None, set parent issue",
      text: (other) => other,
    },
  }),
};

for (const which of ["new", "old"] as const) {
  const fields = Object.keys(boxesOn[which]("CORE-1"));
  for (const { after, field, savedBefore } of fields.flatMap((field) =>
    READS.map((read) => ({ ...read, field }))
  )) {
    // SLOW(>=2s): Open the issue page and its Details, then wait for the real write and the refused read.
    test(`the ${field} box of the ${which} issue page, sent with Enter, hands the focus to the error's Back to inbox when Dispatch refuses ${after}`, async ({
      page,
    }) => {
      await createProject({ key: "CORE", name: "Core" });
      const other = await createIssue({ project: "CORE", title: "Buy the lanterns" });
      const { key } = await createIssue({ project: "CORE", spec: "The plan.", title: TITLE });
      const entry = boxesOn[which](key)[field];
      if (entry === undefined) throw new Error(`no box ${field}`);
      if (which === "new") await withIssuePage(page.context(), "alice");
      const reads = await refuseReadsAfterWrite(page, `/api/v1/issues/${key}`, { savedBefore });
      await page.goto(`/issues/${key}`);
      await expect(page.getByRole("button", { exact: true, name: "Edit title" })).toBeVisible();
      if (field !== "title") await (which === "new" ? openDetails(page) : openIssueDetails(page));
      await page.getByRole("button", { exact: true, name: entry.opener }).focus();
      await page.keyboard.press("Enter");
      const box = page.getByLabel(entry.box, { exact: true });
      await expect(box).toBeFocused();
      await box.fill(entry.text(other.key));
      await page.keyboard.press("Enter");
      const back = page.getByRole("link", { exact: true, name: "Back to inbox" });
      await expect(back).toBeVisible();
      expect(reads.written(), "Enter sends one write").toBe(1);
      expect(reads.refused(), "Dispatch refuses the read after it").toBeGreaterThan(0);
      await expect(box).toHaveCount(0);
      await expectFocus(back, { message: "focus goes to Back to inbox, not BODY", timeout: 1000 });
    });
  }
}

for (const { after, name, option, savedBefore } of [
  { name: "Add a priority to", option: TITLE },
  { name: "Add a label to", option: "urgent" },
].flatMap((list) => READS.map((read) => ({ ...read, ...list })))) {
  // SLOW(>=2s): Open the issue page and its Details, then wait for the real write and the refused read.
  test(`"${name}" an issue, saved as its list closes, hands the focus to the error's Back to inbox when Dispatch refuses ${after}`, async ({
    page,
  }) => {
    await createProject({ key: "CORE", name: "Core" });
    await createPriority({ title: TITLE });
    await createIssue({ labels: ["urgent"], project: "CORE", title: "Buy the lanterns" });
    const { key } = await createIssue({ project: "CORE", spec: "The plan.", title: "Light them" });
    await withIssuePage(page.context(), "alice");
    const reads = await refuseReadsAfterWrite(page, `/api/v1/issues/${key}`, { savedBefore });
    await page.goto(`/issues/${key}`);
    await expect(page.getByRole("button", { exact: true, name: "Edit title" })).toBeVisible();
    await openDetails(page);
    await page.getByRole("button", { exact: true, name: `${name} ${key}` }).focus();
    await page.keyboard.press("Enter");
    await expect(page.getByRole("option", { name: option })).toBeVisible();
    await page.keyboard.type(option);
    await page.keyboard.press("Enter");
    expect(reads.written(), "a pick in the open list writes nothing").toBe(0);
    await page.keyboard.press("Escape");
    const back = page.getByRole("link", { exact: true, name: "Back to inbox" });
    await expect(back).toBeVisible();
    expect(reads.written(), "the closed list sends one write").toBe(1);
    await expectFocus(back, { message: "focus goes to Back to inbox, not BODY", timeout: 1000 });
  });
}

for (const { after, savedBefore } of READS) {
  // SLOW(>=2s): Open the issue page, then wait for the real write and the refused read.
  test(`a picked Status hands the focus to the error's Back to inbox when Dispatch refuses ${after}`, async ({
    page,
  }) => {
    await createProject({ key: "CORE", name: "Core" });
    const { key } = await createIssue({ project: "CORE", spec: "The plan.", title: TITLE });
    await withIssuePage(page.context(), "alice");
    const reads = await refuseReadsAfterWrite(page, `/api/v1/issues/${key}`, { savedBefore });
    await page.goto(`/issues/${key}`);
    const status = page.getByRole("combobox", { name: /^Status / });
    await pickFromList(status, "In progress");
    const back = page.getByRole("link", { exact: true, name: "Back to inbox" });
    await expect(back).toBeVisible();
    expect(reads.written(), "the pick sends one write").toBe(1);
    await expectFocus(back, { message: "focus goes to Back to inbox, not BODY", timeout: 1000 });
  });
}

async function pressPriorityKey(page: Page): Promise<void> {
  await page.getByRole("button", { exact: true, name: "Edit title" }).focus();
  await page.keyboard.press("1");
}

async function pressCloseIssue(page: Page): Promise<void> {
  await page.getByRole("button", { exact: true, name: "Close issue" }).focus();
  await page.keyboard.press("Enter");
}

interface PageSave {
  readonly child?: boolean;
  readonly oldPage?: boolean;
  readonly press: (page: Page, key: string) => Promise<void>;
}

const SAVES: Record<string, PageSave> = {
  "Close issue in the head": { press: pressCloseIssue },
  "Move them with it, in the dialog that closing a parent opens,": {
    child: true,
    press: async (page) => {
      await pressCloseIssue(page);
      const choice = page.getByRole("button", { exact: true, name: "Move them with it" });
      await expect(choice, "the dry run leaves the choice ready").toBeEnabled();
      await choice.focus();
      await page.keyboard.press("Enter");
    },
  },
  "The key 1 for a priority": { press: pressPriorityKey },
  "The key 1 for a priority on the old page": { oldPage: true, press: pressPriorityKey },
  "Tab out of an edited due date": {
    press: async (page, key) => {
      await openDetails(page);
      await page.getByRole("button", { exact: true, name: `None, Due date of ${key}` }).focus();
      await page.keyboard.press("Enter");
      const box = page.getByLabel(`Due date of ${key}`, { exact: true });
      await box.fill("2027-03-04");
      for (
        let part = 0;
        part < 4 && (await box.evaluate((own) => own === document.activeElement));
        part++
      )
        await page.keyboard.press("Tab");
      await expect(box, "Tab leaves the box").not.toBeFocused();
    },
  },
};

for (const [what, { child, oldPage, press }] of Object.entries(SAVES)) {
  // SLOW(>=2s): Open the issue page, then wait for the real write and the refused read.
  test(`${what} hands the focus to the error's Back to inbox when Dispatch refuses the read that the live event of the save starts`, async ({
    page,
  }) => {
    await createProject({ key: "CORE", name: "Core" });
    const { key } = await createIssue({ project: "CORE", spec: "The plan.", title: TITLE });
    if (child) await createIssue({ parent: key, project: "CORE", title: "Trim the wicks" });
    if (!oldPage) await withIssuePage(page.context(), "alice");
    const reads = await refuseReadsAfterWrite(
      page,
      new RegExp(`^/api/v1/issues/${key}(/status-change)?$`)
    );
    await page.goto(`/issues/${key}`);
    await expect(page.getByRole("button", { exact: true, name: "Edit title" })).toBeVisible();
    await press(page, key);
    const back = page.getByRole("link", { exact: true, name: "Back to inbox" });
    await expect(back).toBeVisible();
    expect(reads.written(), "one write is sent").toBe(1);
    expect(reads.refused(), "Dispatch refuses the read after it").toBeGreaterThan(0);
    await expectFocus(back, { message: "focus goes to Back to inbox, not BODY", timeout: 1000 });
  });
}

for (const which of ["new", "old"] as const) {
  // SLOW(>=2s): Open the issue page, then wait for the real write and the refused read.
  test(`a reader who takes the focus off every control of the ${which} issue page with Escape, while the save of a priority key is out, gets none when Dispatch refuses the read after it`, async ({
    page,
  }) => {
    await createProject({ key: "CORE", name: "Core" });
    const { key } = await createIssue({ project: "CORE", spec: "The plan.", title: TITLE });
    if (which === "new") await withIssuePage(page.context(), "alice");
    const left = Promise.withResolvers<void>();
    const reads = await refuseReadsAfterWrite(page, `/api/v1/issues/${key}`, {
      held: left.promise,
    });
    await page.goto(`/issues/${key}`);
    const priority = listTrigger(page, `Priority of ${key}`);
    await pressPriorityKey(page);
    await expect.poll(reads.asked, { message: "the key starts one save" }).toBe(1);
    await page.keyboard.press("p");
    await expect(priority, "p goes to Priority").toBeFocused();
    await page.keyboard.press("Escape");
    await expect(priority, "Escape leaves it").not.toBeFocused();
    left.resolve();
    await expect(page.getByRole("link", { exact: true, name: "Back to inbox" })).toBeVisible();
    expect(reads.written(), "one write is sent").toBe(1);
    const onBody = await page.evaluate(async () => {
      for (let frame = 0; frame < 3; frame++) await new Promise(requestAnimationFrame);
      return document.activeElement === document.body;
    });
    expect(onBody, "the error takes no focus from a reader who has left").toBe(true);
  });
}

const AFTER_A_SAVE: Record<
  string,
  {
    readonly at?: string;
    readonly goesOn: (page: Page) => Promise<void>;
    readonly moves: boolean;
    readonly newPage?: boolean;
  }
> = {
  "opened another tab of the issue": {
    moves: true,
    goesOn: async (page) => {
      await page.getByRole("tab", { name: "Activity" }).press("Enter");
      await expect(page.getByRole("list", { name: "Issue activity" })).toBeVisible();
      await page.getByRole("button", { exact: true, name: "Edit title" }).focus();
    },
  },
  "named a version of the spec, which opens the version's address": {
    at: "/spec",
    moves: true,
    goesOn: async (page) => {
      const opener = page.getByRole("button", { exact: true, name: "Name version" });
      await opener.press("Enter");
      const dialog = page.getByRole("dialog", { name: "Name this version" });
      await dialog.getByRole("textbox", { name: "What changed?" }).fill("The first plan");
      await dialog.getByRole("button", { exact: true, name: "Save" }).press("Enter");
      await expect(dialog).toHaveCount(0);
      await expect(opener).toBeFocused();
    },
  },
  "typed in the title's box": {
    moves: false,
    goesOn: async (page) => {
      await page.getByRole("button", { exact: true, name: "Edit title" }).press("Enter");
      await expect
        .poll(() => page.evaluate(() => document.activeElement?.tagName))
        .toBe("TEXTAREA");
      await page.keyboard.type("more");
    },
  },
  "typed in the text of the spec": {
    at: "/spec",
    moves: false,
    goesOn: async (page) => {
      const text = page.locator('.ProseMirror[contenteditable="true"]').first();
      await text.click();
      await expect(text).toBeFocused();
      await page.keyboard.type("more");
    },
  },
  "typed the month and the day of a due date": {
    moves: false,
    newPage: true,
    goesOn: async (page) => {
      await openDetails(page);
      await page.getByRole("button", { name: /^None, Due date of/ }).press("Enter");
      const box = page.getByLabel(/^Due date of/).and(page.locator("input"));
      await expect(box).toBeFocused();
      await page.keyboard.type("0304");
      await expect(box, "the browser reports no date before it is whole").toHaveValue("");
    },
  },
  "left for the Inbox by its link and come back": {
    moves: false,
    goesOn: async (page) => {
      await page
        .getByRole("link", { name: /^Inbox/ })
        .first()
        .press("Enter");
      await expect(page.getByRole("region", { exact: true, name: "Inbox" })).toBeVisible();
      await page.goBack();
      const edit = page.getByRole("button", { exact: true, name: "Edit title" });
      await expect(edit).toBeVisible();
      await edit.focus();
    },
  },
};

for (const [what, { at = "", goesOn, moves, newPage }] of Object.entries(AFTER_A_SAVE)) {
  // SLOW(>=2s): Open the issue page, save, go on, and wait for the read that a second save elsewhere starts.
  test(`a reader who saved a priority and then ${what} ${moves ? "gets the focus on the error's Back to inbox" : "gets no focus"} when Dispatch refuses a later read of the issue`, async ({
    page,
  }) => {
    await createProject({ key: "CORE", name: "Core" });
    const { key } = await createIssue({ project: "CORE", spec: "The plan.", title: TITLE });
    let refuses = false;
    await page.route(
      ({ pathname }) => pathname === `/api/v1/issues/${key}`,
      (route) =>
        refuses && route.request().method() === "GET"
          ? route.fulfill({ json: { code: "FORBIDDEN", error: "not your project" }, status: 403 })
          : route.fallback()
    );
    if (newPage) await withIssuePage(page.context(), "alice");
    await page.goto(`/issues/${key}${at}`);
    await expect(page.getByRole("button", { exact: true, name: "Edit title" })).toBeVisible();
    const saved = page.waitForResponse((answer) => answer.request().method() === "PATCH");
    await pressPriorityKey(page);
    await saved;
    await goesOn(page);
    refuses = true;
    await patchIssue(key, { title: "Hang every lantern" });
    const back = page.getByRole("link", { exact: true, name: "Back to inbox" });
    await expect(back).toBeVisible();
    if (moves) await expectFocus(back, { message: "focus goes to Back to inbox", timeout: 1000 });
    else expect(await page.evaluate(() => document.activeElement === document.body)).toBe(true);
  });
}

// SLOW(>=2s): Open Settings and the token's dialog, then wait for the real write and the refused read.
test("Save in an agent token's Edit dialog hands the focus on when Dispatch refuses the read of a save made before", async ({
  page,
}) => {
  await mintAgentToken("Lantern bot", "alice");
  await page.goto("/settings");
  const edit = page.getByRole("button", { exact: true, name: "Edit Lantern bot" });
  await expect(edit).toBeVisible();
  const reads = await refuseReadsAfterWrite(page, /^\/api\/v2\/me\/agent-tokens(\/|$)/, {
    savedBefore: true,
  });
  await edit.focus();
  await page.keyboard.press("Enter");
  const dialog = page.getByRole("dialog", { name: "Edit Lantern bot" });
  await dialog.getByRole("checkbox").first().focus();
  await page.keyboard.press("Space");
  await dialog.getByRole("button", { exact: true, name: "Save" }).focus();
  await page.keyboard.press("Enter");
  const error = page.getByRole("alert").filter({ hasText: "Couldn't load agent tokens." });
  await expect(error).toBeVisible();
  await expect(edit).toHaveCount(0);
  expect(reads.written(), "Save sends one write").toBe(1);
  await expectHandedOn(error);
});

for (const { after, savedBefore } of READS) {
  // SLOW(>=2s): Open the priority, then wait for the real write and the refused read.
  test(`a priority's title, sent with Enter, hands the focus on when Dispatch refuses ${after}`, async ({
    page,
  }) => {
    const priority = await createPriority({ title: TITLE });
    const reads = await refuseReadsAfterWrite(page, `/api/v2/priorities/${priority.id}`, {
      reads: "/api/v2/priorities",
      savedBefore,
    });
    await page.goto(`/priorities/${priority.id}`);
    const title = page.getByRole("heading", { level: 1, name: TITLE });
    await title.focus();
    await page.keyboard.type(" again");
    await page.keyboard.press("Enter");
    await expectHandedOn(
      page.getByRole("alert").filter({ hasText: "Could not load the priority." })
    );
    expect(reads.written(), "Enter sends one write").toBe(1);
  });
}

for (const { after, savedBefore } of READS) {
  // SLOW(>=2s): Open the priorities, then wait for the real write and the refused read.
  test(`New priority, sent with Enter, hands the focus on when Dispatch refuses ${after}`, async ({
    page,
  }) => {
    const reads = await refuseReadsAfterWrite(page, "/api/v2/priorities", { savedBefore });
    await page.goto("/priorities");
    await page.getByRole("button", { exact: true, name: "New priority" }).focus();
    await page.keyboard.press("Enter");
    await page.getByLabel("Title of the new priority").fill(TITLE);
    await page.keyboard.press("Enter");
    await expectHandedOn(
      page.getByRole("alert").filter({ hasText: "Could not load the priorities." })
    );
    expect(reads.written(), "Enter sends one write").toBe(1);
  });
}

async function expectFocusInMargin(margin: Locator): Promise<void> {
  await expect
    .poll(() => margin.evaluate((element) => element.contains(document.activeElement)), {
      message: "the focus stays in the margin, not on BODY",
    })
    .toBe(true);
}

// SLOW(>=2s): Open the document beside its comment, then wait for the real write and two live events.
test("Resolve on a comment hands the focus on in the margin when Dispatch refuses the read after it, and the live event's read brings the comments back", async ({
  page,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const { key } = await createIssue({ project: "CORE", spec: "The plan.", title: TITLE });
  await createComment(key, {
    anchor: { artifact: "spec", quote: "plan" },
    body: "Which plan?",
  });
  const held = Promise.withResolvers<void>();
  let written = 0;
  let refuses = true;
  let reads = 0;
  await page.route(
    ({ pathname }) => pathname.startsWith("/api/v1/"),
    async (route) => {
      const { pathname } = new URL(route.request().url());
      if (route.request().method() !== "GET") {
        const response = await route.fetch();
        if (pathname.startsWith("/api/v1/comments/")) written += 1;
        return route.fulfill({ response });
      }
      if (written === 0 || pathname !== `/api/v1/issues/${key}/comments`) {
        return route.fallback();
      }
      if (refuses) {
        return route.fulfill({ json: { code: "FORBIDDEN", error: "not yours" }, status: 403 });
      }
      reads += 1;
      await held.promise;
      return route.fallback();
    }
  );
  await page.goto(`/issues/${key}/spec`);
  const margin = page.getByRole("complementary", { name: "Review margin" });
  const card = margin.locator("[data-margin-item]").filter({ hasText: "Which plan?" });
  await expect(card).toBeVisible();
  await card.getByRole("button", { expanded: false }).first().press("Enter");
  await card.getByRole("button", { exact: true, name: "Resolve" }).focus();
  await page.keyboard.press("Enter");
  const error = margin
    .getByRole("alert")
    .filter({ hasText: "Could not load this document's comments." });
  await expectHandedOn(error);
  refuses = false;
  await createComment(key, { body: "And the date?" });
  await expect.poll(() => reads, { message: "the live event reads the comments" }).toBe(1);
  held.resolve();
  await expect(error).toHaveCount(0);
  await expectFocusInMargin(margin);
  expect(written, "Resolve sends one write").toBe(1);
});

// SLOW(>=2s): The comments' first read fails with its retries, then wait for a live event.
test("Enter on the Retry of the margin's comments, while a live event's read holds it, sends no read, and the focus stays in the margin once that read answers", async ({
  page,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const { key } = await createIssue({ project: "CORE", spec: "The plan.", title: TITLE });
  await createComment(key, {
    anchor: { artifact: "spec", quote: "plan" },
    body: "Which plan?",
  });
  const held = Promise.withResolvers<void>();
  let down = true;
  let reads = 0;
  await page.route(
    ({ pathname }) => pathname === `/api/v1/issues/${key}/comments`,
    async (route) => {
      if (route.request().method() !== "GET") return route.fallback();
      if (down) {
        return route.fulfill({ json: { code: "UNAVAILABLE", error: "busy" }, status: 503 });
      }
      reads += 1;
      await held.promise;
      return route.fallback();
    }
  );
  await page.goto(`/issues/${key}/spec`);
  const margin = page.getByRole("complementary", { name: "Review margin" });
  const error = margin
    .getByRole("alert")
    .filter({ hasText: "Could not load this document's comments." });
  const retry = error.getByRole("button", { name: /^Retry/ });
  await expect(retry).toBeVisible({ timeout: 20_000 });
  await retry.focus();
  down = false;
  await createComment(key, { body: "And the date?" });
  await expect.poll(() => reads, { message: "the live event reads the comments" }).toBe(1);
  await expect(retry).toHaveText("Retrying…");
  await page.keyboard.press("Enter");
  await afterPress(page);
  await untilRoutesSeeRequests(page);
  expect(reads, "a Retry that is held sends no read").toBe(1);
  held.resolve();
  await expect(retry).toHaveCount(0);
  await expectFocusInMargin(margin);
});

interface FailedPlace {
  readonly at: string;
  readonly back: Locator;
  readonly drawnAnew?: Locator;
  readonly error: Locator;
  readonly open?: () => Promise<void>;
  readonly read: string;
}

const PRESSED_THEN_REFUSED: Record<string, (page: Page) => Promise<FailedPlace>> = {
  "the agent tokens in Settings": async (page) => {
    await mintAgentToken("Lantern bot", "alice");
    return {
      at: "/settings",
      back: page.getByRole("button", { exact: true, name: "Edit Lantern bot" }),
      error: page.getByRole("alert").filter({ hasText: "Couldn't load agent tokens." }),
      read: "/api/v2/me/agent-tokens",
    };
  },
  "the comments in the review margin": async (page) => {
    await createProject({ key: "CORE", name: "Core" });
    const { key } = await createIssue({ project: "CORE", spec: "The plan.", title: TITLE });
    await createComment(key, { anchor: { artifact: "spec", quote: "plan" }, body: "Which plan?" });
    const margin = page.getByRole("complementary", { name: "Review margin" });
    return {
      at: `/issues/${key}/spec`,
      back: margin.locator("[data-margin-item]").filter({ hasText: "Which plan?" }),
      error: margin
        .getByRole("alert")
        .filter({ hasText: "Could not load this document's comments." }),
      read: `/api/v1/issues/${key}/comments`,
    };
  },
  "a thread in the Inbox's reading pane": async (page) => {
    const { answeredAskId, answeredThread } = await seedOpenPage();
    await page.setViewportSize({ height: 900, width: 1440 });
    const pane = inboxPane(page);
    return {
      at: inboxAt(answeredThread),
      back: pane.getByText("The host closes it, then."),
      error: pane.getByRole("alert").filter({ hasText: "Could not load this thread." }),
      read: `/api/v1/asks/${answeredAskId}`,
    };
  },
  "a question on an issue's Threads tab": async (page) => {
    await page.setViewportSize({ height: 900, width: 1440 });
    const { askId, issueKey } = await seedAsk("Ship the lanterns tonight?");
    const tab = page.getByRole("tabpanel", { name: /^Threads\b/ });
    return {
      at: `/issues/${issueKey}/threads?threads=1`,
      back: tab.locator(`[data-ask-card="${askId}"]`).filter({ visible: true }),
      drawnAnew: tab.getByRole("region", { exact: true, name: "Question body" }),
      error: tab.getByRole("alert").filter({ hasText: "Could not load this thread." }),
      open: () =>
        tab.locator(`[data-inbox-row="${askId}"] time[data-list-part="age"]`).first().click(),
      read: `/api/v1/asks/${askId}`,
    };
  },
  "the conversation tree of an issue": async (page) => {
    await createProject({ key: "CORE", name: "Core" });
    const { key } = await createIssue({ project: "CORE", title: TITLE });
    const posted = await fetch(new URL(`/api/v2/issues/${key}/comments`, baseUrl), {
      body: JSON.stringify({ body: "Hang them by the gate.", under: `dispatch://${key}` }),
      headers: { ...(await userHeaders("alice")), "Content-Type": "application/json" },
      method: "POST",
    });
    expect(posted.ok, `a post in the tree: ${await posted.clone().text()}`).toBe(true);
    return {
      at: `/issues/${key}/conversation?conversation=tree`,
      back: page.locator("[data-tree-row]"),
      error: page.getByRole("alert").filter({ hasText: "The tree could not be read." }),
      read: `/api/v2/issues/${key}/tree`,
    };
  },
};

for (const [place, seed] of Object.entries(PRESSED_THEN_REFUSED)) {
  // SLOW(>=2s): The first read fails with its retries, then wait for two refused ones, one more that fails, and the return to the tab.
  test(`Retry of ${place}, pressed with Enter, goes once Dispatch refuses its read and hands the focus on, comes again after a read with no answer, and the return to the tab brings the place back`, async ({
    page,
  }) => {
    const { at, back, drawnAnew, error, open, read } = await seed(page);
    const held = Promise.withResolvers<void>();
    let answer: 200 | 403 | 503 = 503;
    await page.route(
      ({ pathname }) => pathname === read,
      async (route) => {
        if (answer === 200 || route.request().method() !== "GET") return route.fallback();
        const status = answer;
        if (status === 403) await held.promise;
        return route.fulfill({ json: { code: "FAILED", error: "no" }, status });
      }
    );
    await page.goto(at);
    await open?.();
    const retry = error.getByRole("button", { name: /^Retry/ });
    await expect(retry).toBeVisible({ timeout: 20_000 });
    answer = 403;
    await retry.focus();
    await page.keyboard.press("Enter");
    await expect(retry).toHaveText("Retrying…");
    await afterPress(page);
    await expectFocus(retry, {
      message: "Retry keeps the focus while its read is out",
      timeout: 1000,
    });
    held.resolve();
    if (drawnAnew === undefined) await expectHandedOn(error);
    else {
      await expect(error).toBeVisible();
      await expect(retry).toHaveCount(0);
      await expectFocus(drawnAnew, {
        message: "the pane that the refusal draws anew takes the focus",
        timeout: 5000,
      });
    }

    answer = 503;
    await returnToTab(page);
    await expect(retry, "a read with no answer can be tried again").toBeVisible({
      timeout: 20_000,
    });
    answer = 403;
    await retry.press("Enter");
    await expectHandedOn(error);

    answer = 200;
    await returnToTab(page);
    await expect(back.first()).toBeVisible();
    await expect(error).toHaveCount(0);
    await expectFocusKept(page);
  });
}

interface SavedPlace extends FailedPlace {
  readonly acts?: Locator;
  readonly readAgain: () => Promise<unknown>;
  readonly save: () => Promise<void>;
}

const SAVED_THEN_REFUSED: Record<string, (page: Page) => Promise<SavedPlace>> = {
  "the issue page at a comment's address, after the key 1 for a priority": async (page) => {
    await createProject({ key: "CORE", name: "Core" });
    const { key } = await createIssue({ project: "CORE", title: TITLE });
    const { id } = await createComment(key, { body: "Which gate?" });
    return {
      at: `/issues/${key}/comments/${id}`,
      back: page.getByRole("button", { exact: true, name: "Edit title" }),
      error: page.getByRole("alert").filter({ hasText: "Couldn't load this comment." }),
      read: `/api/v1/comments/${id}`,
      readAgain: () => editComment(id, { body: "Which gate, and when?" }),
      save: async () => {
        await expect(page.getByRole("textbox", { exact: true, name: "Reply" })).toBeFocused();
        await pressPriorityKey(page);
      },
    };
  },
  "Done in the Inbox, after Save answer of Change answer": async (page) => {
    await page.setViewportSize({ height: 900, width: 1440 });
    const { askId } = await seedAsk("Ship the lanterns tonight?");
    await answerAsk(askId, { expected_edited_at: null, selected: ["Yes"] });
    const card = answerCard(page, askId);
    return {
      acts: inboxPane(page).getByRole("button", {
        name: /^(Agree|Dismiss|Move to Inbox|Reply)/,
      }),
      at: DONE,
      back: card.getByRole("button", { name: /^Change answer/ }),
      error: card.getByRole("alert").filter({ hasText: "Could not load the ask:" }),
      read: `/api/v1/asks/${askId}`,
      readAgain: async () =>
        answerAsk(askId, {
          expected_answer_at: (await getAsk(askId)).ask.answer?.at,
          expected_edited_at: null,
          selected: ["Yes"],
        }),
      save: async () => {
        await inboxRow(page, askId).locator(`[data-done-change="${askId}"]`).press("Enter");
        await card.getByRole("radio", { exact: true, name: "No" }).check();
        const save = card.getByRole("button", { exact: true, name: "Save answer" });
        await save.press("Enter");
        await expect(save).toHaveCount(0);
      },
    };
  },
};

for (const [place, seed] of Object.entries(SAVED_THEN_REFUSED)) {
  // SLOW(>=2s): Open the page, save, and wait for a refused read and for one that answers.
  test(`the focus that the refused read of ${place} handed on stays off the page body once the return to the tab brings the place back`, async ({
    page,
  }) => {
    const { acts, at, back, error, read, readAgain, save } = await seed(page);
    let refuses = false;
    await page.route(
      ({ pathname }) => pathname === read,
      (route) =>
        refuses && route.request().method() === "GET"
          ? route.fulfill({ json: { code: "FORBIDDEN", error: "not yours" }, status: 403 })
          : route.fallback()
    );
    await page.goto(at);
    const saved = page.waitForResponse(
      (answer) => answer.request().method() !== "GET" && /\/v\d\/(issues|asks)\//.test(answer.url())
    );
    await save();
    await saved;
    refuses = true;
    await readAgain();
    await expectHandedOn(error);

    refuses = false;
    await returnToTab(page);
    await expect(back.first()).toBeVisible();
    await expect(error).toHaveCount(0);
    await expectFocusKept(page);
    if (acts !== undefined) {
      const focused = acts.and(page.locator(":focus"));
      await expect(focused, "no act of the item has the focus").toHaveCount(0);
    }
  });
}

for (const width of [WINDOW_WIDTH, 390]) {
  // SLOW(>=2s): Open a project, and wait for a refused read and for one that answers.
  test(`at ${width} px the tab Done of a project's issues, pressed with Enter, hands the focus to the error's Back to inbox when Dispatch refuses its first read, and the return to the tab keeps it off the page body`, async ({
    page,
  }) => {
    await page.setViewportSize({ height: 900, width });
    await createProject({ key: "CORE", name: "Core" });
    const { key } = await createIssue({ force: true, project: "CORE", title: TITLE });
    await patchIssue(key, { status: "done" });
    let refuses = true;
    await page.route(
      ({ pathname, searchParams }) =>
        pathname === "/api/v2/issues" && searchParams.get("include") === "plan_facts",
      (route) =>
        refuses
          ? route.fulfill({ json: { code: "FORBIDDEN", error: "not yours" }, status: 403 })
          : route.fallback()
    );
    await page.goto("/projects/CORE/issues");
    await page.getByRole("tab", { name: /^Done/ }).press("Enter");
    const gone = page.getByRole("heading", { level: 1, name: "Page not found" });
    await expect(gone).toBeVisible();
    const back = page.getByRole("link", { exact: true, name: "Back to inbox" });
    await expectFocus(back, { message: "focus goes to Back to inbox, not BODY", timeout: 1000 });

    refuses = false;
    await returnToTab(page);
    await expect(page.getByRole("link", { exact: true, name: `${key} ${TITLE}` })).toBeVisible();
    await expect(gone).toHaveCount(0);
    await expectFocusKept(page);
  });
}

const SETTINGS_FRAME = /^\/api\/v1\/(projects|me\/state|me\/preferences|config)$/;
const DAEMONS_FAILED = "Couldn't load the Legion daemons.";
const SETTINGS_READS = /^\/api\/(v1\/|v2\/(projects$|settings\/))/;

async function openBrokenSettings(
  page: Page,
  fails: (path: string) => boolean,
  waits: (path: string) => boolean
) {
  const answer = Promise.withResolvers<void>();
  const reads = { answer: () => answer.resolve(), down: true };
  await createProject({ key: "CORE", name: "Core" });
  await page.route(
    ({ pathname }) => SETTINGS_READS.test(pathname) && fails(pathname),
    async (route) => {
      if (route.request().method() !== "GET") return route.fallback();
      if (reads.down) {
        return route.fulfill({ json: { code: "UNAVAILABLE", error: "busy" }, status: 503 });
      }
      if (waits(new URL(route.request().url()).pathname)) await answer.promise;
      return route.fallback();
    }
  );
  await page.goto("/settings");
  return reads;
}

async function expectNothingActsAtOnce(part: Locator): Promise<void> {
  const acts =
    "[data-acts-at-once], [type='submit'], select, input, textarea, [role='switch'], [role='checkbox'], [role='radio']";
  const focused = () =>
    part.evaluate((node, selector) => {
      const { activeElement } = document;
      if (activeElement === node) return "the part itself";
      const control = activeElement?.matches("a[href], button") && !activeElement.matches(selector);
      return control ? "a control at which no key acts at once" : activeElement?.outerHTML;
    }, acts);
  await expect
    .poll(focused, { message: "where the focus goes as the error goes" })
    .toMatch(/^(the part itself|a control at which no key acts at once)$/);
}

// SLOW(>=2s): Every read of Settings fails with its retries, then the network goes and comes back.
test("the last Retry of Settings hands its focus on when the sections above it fill first and the browser moves the scroll", async ({
  page,
}) => {
  const daemon = (path: string) => path.endsWith("/legion/daemon");
  const reads = await openBrokenSettings(page, (path) => !SETTINGS_FRAME.test(path), daemon);
  const errors = page.getByRole("alert");
  const last = errors.filter({ hasText: DAEMONS_FAILED });
  const retry = last.getByRole("button", { name: /^Retry/ });
  await expect(retry).toBeVisible({ timeout: 20_000 });
  await retry.focus();
  reads.down = false;
  await page.context().setOffline(true);
  await page.keyboard.press("Enter");
  await expect(retry).toHaveText("Retrying…");
  await page.context().setOffline(false);
  await expect(errors).toHaveCount(1);
  reads.answer();
  await expect(retry).toHaveCount(0);
  await expectNothingActsAtOnce(page.getByRole("region", { name: "Legion" }));
});

for (const [how, scroll] of [
  ["the wheel", (page: Page) => page.mouse.wheel(0, 700)],
  ["Page Down", (page: Page) => page.keyboard.press("PageDown")],
] as const) {
  // SLOW(>=2s): One read of Settings fails with its retries, and the page is scrolled a window at a time.
  test(`a pressed Retry that the reader scrolled out of the window with ${how} hands focus to its named section without moving what the reader reads`, async ({
    page,
  }) => {
    await page.setViewportSize({ height: 500, width: WINDOW_WIDTH });
    const sources = (path: string) => path.endsWith("/projects/CORE/architecture-sources");
    const reads = await openBrokenSettings(page, sources, sources);
    const part = page.getByRole("region", { name: "Architecture sources" });
    const retry = part.getByRole("button", { name: /^Retry/ });
    await expect(retry).toBeVisible({ timeout: 20_000 });
    await retry.focus();
    reads.down = false;
    await page.keyboard.press("Enter");
    await expect(retry).toHaveText("Retrying…");
    await page.mouse.move(WINDOW_WIDTH / 2, 250);
    await expect
      .poll(
        async () => {
          await scroll(page);
          return retry.evaluate((node) => node.getBoundingClientRect().bottom < 0);
        },
        { message: "the reader scrolled Retry out of the window" }
      )
      .toBe(true);
    await expectFocus(retry, { message: "Retry still has the focus", timeout: 1000 });
    let at = Number.NaN;
    await expect
      .poll(
        async () => {
          const last = at;
          at = await page.evaluate(() => window.scrollY);
          return at === last;
        },
        { intervals: [200], message: "the scroll has come to rest" }
      )
      .toBe(true);
    const read = await page.evaluateHandle(([x, y]) => document.elementFromPoint(x, y) as Element, [
      WINDOW_WIDTH / 2,
      250,
    ] as const);
    const topOf = () => read.evaluate((node) => Math.round(node.getBoundingClientRect().top));
    const before = await topOf();
    reads.answer();
    await expect(retry).toHaveCount(0);
    await expectFocus(part, {
      message: "the named section has the focus, not BODY",
      timeout: 1000,
    });
    expect(await topOf(), "what the reader reads stays where it is").toBe(before);
    await page.evaluate(() => {
      document.addEventListener(
        "click",
        () => document.body.setAttribute("data-e2e-clicked", ""),
        true
      );
    });
    await page.keyboard.press("Space");
    await page.keyboard.press("Enter");
    await expect(page.locator("body[data-e2e-clicked]")).toHaveCount(0);
    await expect(part).toBeFocused();
    await page.keyboard.press("Tab");
    await expect(listTrigger(part, "Source project")).toBeFocused();
  });
}

const DAEMON_PATH = "/api/v1/projects/CORE/legion/daemon";
const DAEMON_URL = "https://daemon.example";
const DAEMON_SETTING = {
  created_by: { id: "alice@example.com", kind: "user" },
  project: "CORE",
  state_url: DAEMON_URL,
  updated_at: "2026-10-07T12:00:00Z",
};

async function refuseDaemonAfterSave(page: Page, held?: Promise<void>) {
  const reads = { asked: false, down: true };
  let saved = false;
  await page.route(
    ({ pathname }) => pathname === DAEMON_PATH,
    async (route) => {
      if (route.request().method() !== "GET") {
        saved = true;
        return route.fulfill({ json: DAEMON_SETTING });
      }
      if (!saved) return route.fulfill({ json: null });
      if (!reads.down) return route.fulfill({ json: DAEMON_SETTING });
      reads.asked = true;
      await held;
      return route.fulfill({ json: { code: "FORBIDDEN", error: "not your project" }, status: 403 });
    }
  );
  return reads;
}

async function saveDaemon(page: Page) {
  const part = page.getByRole("region", { exact: true, name: "Legion" });
  await pickFromList(listTrigger(part, "Legion project"), /^CORE · /);
  const url = part.getByLabel("Legion daemon state URL");
  await url.fill(DAEMON_URL);
  await page.keyboard.press("Enter");
  const row = part.getByRole("row").filter({ hasText: DAEMON_URL });
  return { error: part.getByRole("alert").filter({ hasText: DAEMONS_FAILED }), part, row, url };
}

async function expectKeysWriteNothing(page: Page): Promise<void> {
  const written: string[] = [];
  page.on("request", (request) => {
    if (request.method() !== "GET") written.push(`${request.method()} ${request.url()}`);
  });
  await page.keyboard.press("Space");
  await page.keyboard.press("Enter");
  await untilRoutesSeeRequests(page);
  expect(written, "what the next keys wrote").toEqual([]);
}

async function wheelOutOfSight(page: Page, control: Locator, by: number): Promise<void> {
  await page.mouse.move(WINDOW_WIDTH / 2, 250);
  await expect
    .poll(async () => {
      await page.mouse.wheel(0, by);
      return control.evaluate((node) => {
        const { bottom, top } = node.getBoundingClientRect();
        return bottom < 0 || top > window.innerHeight;
      });
    })
    .toBe(true);
  let at = Number.NaN;
  await expect
    .poll(
      async () => {
        const last = at;
        at = await page.evaluate(() => window.scrollY);
        return at === last;
      },
      { intervals: [200], message: "the scroll has come to rest" }
    )
    .toBe(true);
}

async function readPast(page: Page, away: Locator, by: number): Promise<() => Promise<number>> {
  await wheelOutOfSight(page, away, by);
  const read = await page.evaluateHandle(([x, y]) => document.elementFromPoint(x, y) as Element, [
    WINDOW_WIDTH / 2,
    250,
  ] as const);
  return () => read.evaluate((node) => Math.round(node.getBoundingClientRect().top));
}

const JUST_OUT_OF_SIGHT = -100;
const FAR = -3000;

for (const { by, scrolls } of [
  { by: 0, scrolls: "never" },
  { by: JUST_OUT_OF_SIGHT, scrolls: "before the error" },
  { by: FAR, scrolls: "before the error" },
  { by: JUST_OUT_OF_SIGHT, scrolls: "after the error" },
] as const) {
  // SLOW(>=2s): A load of Settings, each of whose sections reads its own settings, and a save.
  test(`a reader who saved a Legion daemon and scrolled ${scrolls}${by === FAR ? ", far" : ""}: the form stays with the focus on its URL, without a scroll, when Dispatch refuses the read after the save, and no key writes there`, async ({
    page,
  }) => {
    await page.setViewportSize({ height: 500, width: WINDOW_WIDTH });
    await createProject({ key: "CORE", name: "Core" });
    const reread = Promise.withResolvers<void>();
    const reads = await refuseDaemonAfterSave(page, reread.promise);
    await page.goto("/settings");
    const { error, part, row, url } = await saveDaemon(page);
    await expect(row).toHaveCount(1);
    await expect
      .poll(() => reads.asked, { message: "the daemon is read after the save" })
      .toBe(true);
    let topOfWhatIsRead =
      scrolls === "before the error" ? await readPast(page, part.locator("form"), by) : undefined;
    let before = await topOfWhatIsRead?.();
    reread.resolve();
    await expect(error).toBeVisible();
    await expect(row).toHaveCount(0);
    await expectFocus(url, { message: "the form's URL keeps the focus", timeout: 1000 });
    if (topOfWhatIsRead === undefined) await expect(url).toBeInViewport();
    else expect(await topOfWhatIsRead(), "what the reader reads stays where it is").toBe(before);
    if (scrolls === "after the error") {
      topOfWhatIsRead = await readPast(page, error, by);
      before = await topOfWhatIsRead();
    }

    reads.down = false;
    await returnToTab(page);
    await expect(error).toHaveCount(0);
    await expect(row).toHaveCount(1);
    await expectFocus(url, { message: "the form's URL keeps the focus", timeout: 1000 });
    if (topOfWhatIsRead !== undefined)
      expect(await topOfWhatIsRead(), "what the reader reads stays where it is").toBe(before);
    await expectKeysWriteNothing(page);
  });
}

// SLOW(>=2s): A load of Settings, each of whose sections reads its own settings, and a save.
test("the refused read of the Legion daemons leaves the focus on the form's URL, where the next key writes nothing, when the sections above it fill in first", async ({
  page,
}) => {
  await page.setViewportSize({ height: 500, width: WINDOW_WIDTH });
  await createProject({ key: "CORE", name: "Core" });
  const above = Promise.withResolvers<void>();
  await page.route(
    ({ pathname }) => SETTINGS_READS.test(pathname) && !SETTINGS_FRAME.test(pathname),
    async (route) => {
      await above.promise;
      return route.fallback();
    }
  );
  const reads = await refuseDaemonAfterSave(page);
  await page.goto("/settings");
  const { error, url } = await saveDaemon(page);
  await expect(error).toBeVisible();
  await expectFocus(url, { message: "the form's URL keeps the focus", timeout: 1000 });
  above.resolve();
  await expect(page.getByRole("button", { name: "New token" })).toBeAttached();
  await expectFocus(url, { message: "the form's URL keeps the focus", timeout: 1000 });

  reads.down = false;
  await returnToTab(page);
  await expect(error).toHaveCount(0);
  await expectFocus(url, { message: "the form's URL keeps the focus", timeout: 1000 });
  await expectKeysWriteNothing(page);
});

// SLOW(>=2s): Open the issue page, save, scroll through a long spec, and wait for the refused read.
test("a reader who saved an issue's title and scrolled on gets the focus on the error's Back to inbox when Dispatch refuses the read after the save", async ({
  page,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const spec = Array.from({ length: 60 }, (_, line) => `Lantern ${line} hangs here.`).join("\n\n");
  const { key } = await createIssue({ project: "CORE", spec, title: TITLE });
  const reread = Promise.withResolvers<void>();
  let saved = false;
  await page.route(
    ({ pathname }) => pathname === `/api/v1/issues/${key}`,
    async (route) => {
      if (route.request().method() !== "GET") {
        const response = await route.fetch();
        saved = true;
        return route.fulfill({ response });
      }
      if (!saved) return route.fallback();
      await reread.promise;
      return route.fulfill({ json: { code: "FORBIDDEN", error: "not yours" }, status: 403 });
    }
  );
  await page.goto(`/issues/${key}/spec`);
  await expect(page.getByText("Lantern 59 hangs here.")).toBeAttached();
  const edit = page.getByRole("button", { exact: true, name: "Edit title" });
  await edit.press("Enter");
  await page.getByLabel("Issue title", { exact: true }).fill("Hang more lanterns");
  await page.keyboard.press("Enter");
  await expect.poll(() => saved).toBe(true);
  await expect(edit).toBeFocused();
  await wheelOutOfSight(page, edit, 700);
  reread.resolve();
  const back = page.getByRole("link", { exact: true, name: "Back to inbox" });
  await expectFocus(back, { message: "focus goes to Back to inbox", timeout: 5000 });
  await expect(back).toBeInViewport();
});
