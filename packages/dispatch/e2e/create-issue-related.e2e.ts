/** @stack real the server's similar-issue search answers the typed title */
import { setTimeout as sleep } from "node:timers/promises";
import { IDEMPOTENCY_KEY_COMMITTED } from "@legion/contracts";

import { RELATED_DEBOUNCE_MS } from "../web/src/features/issue/related-timing";
import { SAME_KEY_RETRY_WORDS } from "../web/src/features/writes/write-words";
import { createIssue, createProject, listIssues } from "./api";
import { pressDialogBackdrop } from "./dialog-backdrop";
import { listTrigger } from "./filters";
import { iconRail } from "./issue-page";
import { pendingWrites } from "./keyed-writes";
import { stopOfflineWrite } from "./offline-writes";
import { stopTrying } from "./pick-writes";
import { answeredPost, holdPosts } from "./sends";
import { expect, type Locator, type Page, test } from "./test";
import { asUser } from "./users";

/** The no-write check the dialog asks, for any project. A glob would read `?` as a wildcard. */
const relatedRoute = /\/api\/v1\/projects\/[^/]+\/related(\?|$)/u;

const astrolabeTitle = "Astrolabe drift spoils the mooring calibration";
const zeppelinTitle = "Zeppelin ballast valve sticks in the cold";

/** The check the dialog asks for a title holding `word`, awaited where the row needs its answer
 *  to have reached the page. */
function checkFor(page: Page, word: string): Promise<unknown> {
  return page.waitForResponse(
    (response) =>
      relatedRoute.test(response.url()) &&
      (new URL(response.url()).searchParams.get("title") ?? "").includes(word)
  );
}

/** Hold the page's clock still, so a check about the debounce cannot race it. `install()` alone
 * leaves the clock running at real speed; `pauseAt` is what stops it. It takes a time on the
 * page's own installed clock, and the Node process's `Date.now()` can already be behind that
 * clock, which would ask it to move backwards, so the lead of a second is past any skew. It runs
 * every page timer that falls due inside the jump; at both call sites the title box is still
 * empty, so no check is armed and the jump arms none. */
async function pauseClock(page: Page): Promise<void> {
  await page.clock.pauseAt(Date.now() + 1000);
}

async function seedProject(): Promise<{ astrolabe: string; zeppelin: string }> {
  await createProject({ key: "CORE", name: "Core" });
  const astrolabe = await createIssue({
    project: "CORE",
    spec: "The astrolabe drifts while the mooring mast is calibrated.",
    title: astrolabeTitle,
  });
  const zeppelin = await createIssue({
    project: "CORE",
    spec: "The zeppelin's ballast valve sticks below freezing.",
    title: zeppelinTitle,
  });
  return { astrolabe: astrolabe.key, zeppelin: zeppelin.key };
}

/** The create dialog, opened with `c` from the shell, and its title box and related section. */
async function openCreateDialog(
  page: Page
): Promise<{ dialog: Locator; related: Locator; title: Locator }> {
  await page.locator("body").focus();
  await page.keyboard.press("c");
  const dialog = page.getByRole("dialog", { name: "Create issue" });
  await expect(dialog).toBeVisible();
  const title = dialog.getByRole("textbox", { name: "Title" });
  await expect(title).toBeFocused();
  return { dialog, related: dialog.getByRole("region", { name: "Related items" }), title };
}

// @pr: Create through answer to close: the related-issue check behind the create dialog must ask again once an issue was filed, not answer from before.
test("a title checked before an issue was filed is checked again, not answered from before @pr", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  await createIssue({ project: "CORE", title: "Quadrant bezel polishing rota" });
  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    // The dialog waits out `RELATED_DEBOUNCE_MS` before it checks a title; that is a page timer,
    // so the page's own clock is what spends it.
    await page.clock.install();
    await page.goto("/");
    await expect(page.getByRole("heading", { name: "Inbox" })).toBeVisible();

    const draft = "Astrolabe drift spoils the mooring calibration";
    const first = await openCreateDialog(page);
    await first.title.fill(draft);
    await page.clock.runFor(RELATED_DEBOUNCE_MS);
    await expect(first.related.getByText(/searched .*and found nothing\.$/u)).toBeVisible();
    await page.keyboard.press("Escape");
    await expect(first.dialog).toHaveCount(0);

    // Filed between the two checks, as a colleague's issue would be. The section is advice about
    // what exists now, so the second draft of the same title must be checked again rather than
    // answered from what the dialog already held for it.
    const filed = await createIssue({
      project: "CORE",
      spec: "The astrolabe drifts while the mooring mast is calibrated.",
      title: draft,
    });

    const second = await openCreateDialog(page);
    await second.title.fill(draft);
    await page.clock.runFor(RELATED_DEBOUNCE_MS);
    await expect(second.related.getByRole("link", { name: `${filed.key} ${draft}` })).toBeVisible();
  } finally {
    await context.close();
  }
});

/** The phone-sized window the dashboard's own sheet layout is for: the dialog is full-bleed
 *  below `xl`, so everything it offers has to stand in these 667 pixels. */
const phone = { height: 667, width: 375 };

/** Four long-titled issues on one subject, so the check fills the section with its three items
 *  and the title typed in the dialog is a possible duplicate of them. */
async function seedCrowdedProject(): Promise<void> {
  await createProject({ key: "CORE", name: "Core" });
  for (let index = 0; index < 4; index += 1) {
    await createIssue({
      force: true,
      project: "CORE",
      spec: `Astrolabe drift ${index} spoils the mooring calibration of the quadrant bezel and the sextant mirror, read against the chronometer every watch.`,
      title: `Astrolabe drift ${index} spoils the mooring calibration of the quadrant bezel and the sextant mirror assembly`,
    });
  }
}

/** A control a person can press: brought into view as a browser brings it, it stands whole in
 *  the window. A dialog that scrolls meets this; one that paints past the bottom edge with
 *  nothing to scroll does not. */
async function expectReachable(control: Locator, page: Page, what: string): Promise<void> {
  await control.scrollIntoViewIfNeeded();
  const box = await control.boundingBox();
  const height = page.viewportSize()?.height ?? 0;
  expect(box, `${what} has no box`).not.toBeNull();
  const top = box?.y ?? 0;
  const bottom = top + (box?.height ?? 0);
  expect(
    { bottom: bottom <= height, top: top >= 0 },
    `${what} stands outside the ${height}px window: top ${top}, bottom ${bottom}`
  ).toEqual({ bottom: true, top: true });
}

test("the dialog's own actions stay in the window once the section fills", async ({ browser }) => {
  await seedCrowdedProject();
  const context = await asUser(browser, "alice", { viewport: phone });
  try {
    const page = await context.newPage();
    await page.goto("/");
    await expect(page.getByRole("heading", { name: "Inbox" })).toBeVisible();
    const { dialog, related, title } = await openCreateDialog(page);

    await title.fill("Astrolabe drift mooring calibration quadrant bezel sextant mirror");
    await expect(related.getByRole("link")).toHaveCount(3);
    await expectReachable(
      dialog.getByRole("button", { exact: true, name: "Create" }),
      page,
      "Create"
    );

    // The refusal and its override sit below the section too, and the override is the only way
    // past a possible duplicate - which is what a title this close to the listed items gets.
    await title.press("Enter");
    const anyway = dialog.getByRole("button", { name: "Create anyway" });
    await expect(anyway).toBeAttached();
    await expectReachable(anyway, page, "Create anyway");
  } finally {
    await context.close();
  }
});

// A create pressed while the browser cannot send keeps trying under its key, and at the send
// deadline (`SEND_DEADLINE_MS`) the shell's Pending changes offers Stop trying for it, behind the
// dialog. Escape closes the dialog while the create is out, and once the reader stops the create
// at the shell, Pending changes still says, outside any dialog, that Dispatch has not confirmed
// the issue, with Retry and Discard. The `Not saved` assertion fails where the store lets go of a
// stopped create as one its dialog shows itself (`inline`, CreateIssueDialog.tsx): the shell
// unmounts the dialog on close (`app.tsx`), so nothing would say what became of it.
test("a create pressed offline lets its dialog close, and the stopped create is still shown in the shell's pending writes", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    await page.clock.install();
    await page.goto("/");
    await expect(page.getByRole("heading", { name: "Inbox" })).toBeVisible();
    const draft = "Filed while the network is down";
    const { dialog, title } = await openCreateDialog(page);
    await expect(listTrigger(dialog, "Project")).toHaveAccessibleName("Project CORE · Core");
    await title.fill(draft);
    const label = `New issue “${draft}”`;
    const line = pendingWrites(page).getByRole("listitem").filter({ hasText: label });
    await stopOfflineWrite(page, {
      busy: "Creating…",
      dialog,
      press: "Create",
      stop: stopTrying(page, label),
      // The reader stopped the create at the shell, and the shell's line says, outside any
      // dialog, that Dispatch has not confirmed the issue, with a Retry under its key and Discard.
      stopped: async () => {
        await expect(line, "the stopped create is shown nowhere").toContainText(
          `Not saved: New issue “${draft}”`
        );
        await expect(line).toContainText(SAME_KEY_RETRY_WORDS.before);
        await expect(line.getByRole("button", { exact: true, name: "Retry" })).toBeVisible();
        await expect(line.getByRole("button", { exact: true, name: "Discard" })).toBeVisible();
      },
    });
    // Dispatch never had the create.
    expect((await listIssues("CORE")).map((issue) => issue.title)).not.toContain(draft);
  } finally {
    await context.close();
  }
});

// A create that lands closes only the dialog that sent it. The reader closes the dialog while its
// create is out, here held at the route, and opens it again to write another draft; the first
// create then lands with its answer. The page opens the new issue, and the dialog opened again
// stays open with its draft. The assertion that the dialog opened again is still visible fails
// where a landing calls `onClose` whichever dialog is drawn (`CreateIssueDialog.tsx`): that closes
// the dialog the reader opened since, and its draft goes with it.
test("a create that lands after its dialog closed opens its issue and leaves the dialog opened again since open with its draft", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    // The create waits at the route until the row lets it through.
    const creates = await holdPosts(page, "**/api/v1/issues");
    await page.goto("/");
    await expect(page.getByRole("heading", { name: "Inbox" })).toBeVisible();
    const first = await openCreateDialog(page);
    await expect(listTrigger(first.dialog, "Project")).toHaveAccessibleName("Project CORE · Core");
    await first.title.fill("Filed first");
    await first.dialog.getByRole("button", { exact: true, name: "Create" }).click();
    await expect(
      first.dialog.getByRole("button", { exact: true, name: "Creating…" })
    ).toBeVisible();
    await expect.poll(() => creates.posts()).toBe(1);
    await page.keyboard.press("Escape");
    await expect(first.dialog).toHaveCount(0);

    // Opened again, with a draft of its own, while the first create is still out.
    const second = await openCreateDialog(page);
    await second.title.fill("Second draft");
    const created = answeredPost(page, "/api/v1/issues", 201);
    creates.release();
    const answer = await created;
    expect(answer.ok()).toBe(true);
    const filed = (await answer.json()) as { key: string };
    await expect(page).toHaveURL(new RegExp(`/issues/${filed.key}$`));
    await expect(
      second.dialog,
      "the first create's landing closed the dialog opened again since"
    ).toBeVisible();
    await expect(second.title).toHaveValue("Second draft");
    expect(creates.posts()).toBe(1);
  } finally {
    await context.close();
  }
});

/** Every way out the create dialog offers while a create is out: it draws no Close, so the
 *  reader leaves it by Cancel, by Escape or by the backdrop (`CreateIssueDialog.tsx`). */
const CREATE_WAYS_OUT = ["cancel", "escape", "backdrop"] as const;

/** What each way out is called in the row's message, so a failure says which one dropped the
 *  focus. */
const createWayOutSaid: Readonly<Record<(typeof CREATE_WAYS_OUT)[number], string>> = {
  backdrop: "the backdrop while the create is out",
  cancel: "Cancel while the create is out",
  escape: "Escape while the create is out",
};

// The new issue page draws an icon rail in place of the sidebar, and the rail's foot control,
// Open navigation, opens the whole navigation over the page; New issue stands in that
// navigation, and pressing it closes the navigation and opens the create dialog in one handler
// (`app.tsx`). The control the dialog opened from goes with the navigation, so the dialog takes
// over what the navigation was to give the focus back to (`handOverFocus`,
// `features/shell/useDialog.ts`): Open navigation, the one control of the rail that leads back
// to New issue. Here the reader presses Create with the create held at the route and leaves the
// dialog each way it offers while that create is out, and each time the focus is back on Open
// navigation. The focus assertion fails where a dialog opened as another closed leaves the
// reader on the page's body.
// SLOW(>=2s): an issue written, a sign-in, one load of its new page, and three creates held at
// the route until the row lets them through.
test("every way out of the New issue dialog opened from the issue page's rail while the create is out gives the focus back to the rail's Open navigation", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "The rail opens a create" });
  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    // Wide enough for the frame to draw its icon rail rather than the shell's own bar.
    await page.setViewportSize({ width: 1440, height: 900 });
    // Every create waits at the route, so each way out is taken with one still out.
    const creates = await holdPosts(page, "**/api/v1/issues");
    await page.goto(`/issues/${issue.key}?issue_page=new`);
    await expect(page.getByRole("heading", { level: 1, name: issue.title })).toBeVisible();
    const rail = iconRail(page).getByRole("button", { exact: true, name: "Open navigation" });
    const dialog = page.getByRole("dialog", { name: "Create issue" });
    for (const way of CREATE_WAYS_OUT) {
      await rail.click();
      await page
        .getByRole("dialog", { name: "Navigation" })
        .getByRole("button", { name: "New issue" })
        .click();
      const title = dialog.getByRole("textbox", { name: "Title" });
      await expect(title).toBeFocused();
      await title.fill(`Held create, left by ${way}`);
      await dialog.getByRole("button", { exact: true, name: "Create" }).click();
      await expect(dialog.getByRole("button", { exact: true, name: "Creating…" })).toBeVisible();
      if (way === "cancel") {
        await dialog.getByRole("button", { exact: true, name: "Cancel" }).click();
      } else if (way === "escape") {
        await page.keyboard.press("Escape");
      } else {
        await pressDialogBackdrop(page);
      }
      await expect(dialog).toHaveCount(0);
      await expect(
        rail,
        `${createWayOutSaid[way]}: the focus did not come back to the rail's Open navigation`
      ).toBeFocused();
    }
    await expect.poll(() => creates.posts()).toBe(CREATE_WAYS_OUT.length);
    creates.release();
    await creates.settled();
  } finally {
    await context.close();
  }
});

// An issue Dispatch made once its create dialog had closed, with its answer lost: the create
// reaches Dispatch, which makes the issue, and the page is answered as Dispatch answers a repeat
// of a write it made and lost the answer to (`409 KEY_COMMITTED`). The shell's status corner says
// what was made until the reader dismisses it, and the Dismiss, pressed by keyboard, hands the
// focus to the main content's own stop as it goes with the note. A note with no way to go fails
// the assertion that it offers a Dismiss.
test("an issue made with no answer once its dialog closed is said in the status corner until the reader dismisses it", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    // The create waits at the route until the dialog has closed, then reaches Dispatch, and the
    // page is told it was made with no answer.
    const { promise: closed, resolve: letThrough } = Promise.withResolvers<void>();
    let creates = 0;
    await page.route("**/api/v1/issues", async (route) => {
      if (route.request().method() !== "POST") return route.fallback();
      creates += 1;
      await closed;
      await route.fetch();
      return route.fulfill({
        json: { code: IDEMPOTENCY_KEY_COMMITTED, error: "the create already landed" },
        status: 409,
      });
    });
    await page.goto("/");
    await expect(page.getByRole("heading", { name: "Inbox" })).toBeVisible();
    const draft = "Made with no answer";
    const { dialog, title } = await openCreateDialog(page);
    await expect(listTrigger(dialog, "Project")).toHaveAccessibleName("Project CORE · Core");
    await title.fill(draft);
    await dialog.getByRole("button", { exact: true, name: "Create" }).click();
    await expect.poll(() => creates).toBe(1);
    await page.keyboard.press("Escape");
    await expect(dialog).toHaveCount(0);
    letThrough();

    const made = page.getByTestId("landed-without-answer");
    await expect(made).toContainText(`The issue “${draft}” was made, but Dispatch lost its answer`);
    await expect
      .poll(async () => (await listIssues("CORE")).map((issue) => issue.title))
      .toContain(draft);
    const dismiss = page
      .getByTestId("issue-made-unanswered")
      .getByRole("button", { exact: true, name: "Dismiss" });
    await expect(
      dismiss,
      "the note on the issue made with no answer offers no Dismiss"
    ).toBeVisible();
    await dismiss.focus();
    await page.keyboard.press("Enter");
    await expect(made).toHaveCount(0);
    await expect(page.getByTestId("main-content")).toBeFocused();
    expect(creates).toBe(1);
  } finally {
    await context.close();
  }
});

test("a title whose rare words match an existing issue lists it with its link", async ({
  browser,
}, testInfo) => {
  const seeded = await seedProject();
  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    // The dialog waits out `RELATED_DEBOUNCE_MS` before it checks a title; that is a page timer,
    // so the page's own clock is what spends it.
    await page.clock.install();
    await page.goto("/");
    await expect(page.getByRole("heading", { name: "Inbox" })).toBeVisible();
    const { related, title } = await openCreateDialog(page);

    await title.fill("Astrolabe drift during mooring");
    await page.clock.runFor(RELATED_DEBOUNCE_MS);
    const hit = related.getByRole("link", { name: `${seeded.astrolabe} ${astrolabeTitle}` });
    await expect(hit).toBeVisible();
    await expect(hit).toHaveAttribute("href", `/issues/${seeded.astrolabe}`);
    // The draft must survive the click, so the link leaves this tab alone.
    await expect(hit).toHaveAttribute("target", "_blank");
    await expect(related.getByRole("link", { name: new RegExp(seeded.zeppelin) })).toHaveCount(0);
    await page.screenshot({
      path: testInfo.outputPath(`create-issue-related-${testInfo.project.name}.png`),
    });

    // The control: a title sharing no rare word with anything in the project says so, in words
    // that cannot be read as a check that never ran.
    await title.fill("Repaint the tender's bollards");
    await page.clock.runFor(RELATED_DEBOUNCE_MS);
    await expect(related.getByText(/searched .*and found nothing\.$/u)).toBeVisible();
    await expect(related.getByRole("link")).toHaveCount(0);
  } finally {
    await context.close();
  }
});

test("typing sends one check per pause, never one per keystroke", async ({ browser }) => {
  await seedProject();
  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    // The debounce is the subject, so the page's timers are this test's to drive: wall-clock
    // typing would race the very timer being measured.
    await page.clock.install();
    await page.goto("/");
    await expect(page.getByRole("heading", { name: "Inbox" })).toBeVisible();

    let checks = 0;
    await page.route(relatedRoute, async (route) => {
      checks += 1;
      await route.continue();
    });

    const { title } = await openCreateDialog(page);
    await pauseClock(page);
    await title.pressSequentially("Astrolabe drift", { delay: 0 });
    await expect(title).toHaveValue("Astrolabe drift");
    expect(checks).toBe(0);

    // Fifteen keystrokes and all but the last millisecond of the rest have asked nothing.
    await page.clock.runFor(RELATED_DEBOUNCE_MS - 1);
    expect(checks).toBe(0);
    await page.clock.runFor(1);
    await expect.poll(() => checks).toBe(1);

    // The pause is over, so nothing more is asked while the title stands.
    await page.clock.runFor(RELATED_DEBOUNCE_MS * 3);
    expect(checks).toBe(1);
  } finally {
    await context.close();
  }
});

test("an answer that arrives after the title changed is not shown for the new title", async ({
  browser,
}) => {
  const seeded = await seedProject();
  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    await page.clock.install();
    await page.goto("/");
    await expect(page.getByRole("heading", { name: "Inbox" })).toBeVisible();

    // The first title's check is held, then released while the box already holds the second
    // one - inside its debounce window, so the first check is still the one in flight and its
    // answer really does land under the dialog's eyes. Released any later, react-query would
    // have aborted it and the gate would never be asked.
    const { promise: held, resolve: release } = Promise.withResolvers<void>();
    const { promise: firstAsked, resolve: asked } = Promise.withResolvers<string>();
    await page.route(relatedRoute, async (route) => {
      const title = new URL(route.request().url()).searchParams.get("title") ?? "";
      if (title.toLowerCase().includes("astrolabe")) {
        asked(title);
        await held;
      }
      await route.continue();
    });

    const { related, title } = await openCreateDialog(page);
    await pauseClock(page);
    await title.fill("Astrolabe drift during mooring");
    await page.clock.runFor(RELATED_DEBOUNCE_MS);
    expect(await firstAsked).toBe("Astrolabe drift during mooring");

    await title.fill("Zeppelin ballast valve");
    // Nothing on the page says a dropped answer was seen, so the row waits for the held answer
    // to reach the page, lets react-query deliver it, and then gives the render a margin. The
    // delivery needs a tick because react-query batches its notifications on a zero-delay
    // timer, and this page's timers are the test's; one millisecond is nowhere near the second
    // title's own 400 ms pause, which must not fire yet. The margin is Node's clock, since a
    // page-side wait would never return. It is proven by the mutation the pull request
    // records: with the display gate removed, this assertion fails, three runs of three.
    const answered = checkFor(page, "Astrolabe");
    release();
    await answered;
    await page.clock.runFor(1);
    // The render's margin, from the paragraph above: react-query delivered the answer on the
    // tick before this, and this window is what a render of it would show in. It is Node's
    // clock, since the page's is the test's and a page-side wait would never return.
    await sleep(250);

    // The answer that landed is the first title's, so the dialog still says it is checking and
    // shows no link to the issue that answer named.
    await expect(related.getByText("Checking for related items…")).toBeVisible();
    await expect(related.getByRole("link", { name: new RegExp(seeded.astrolabe) })).toHaveCount(0);
    // While a check is out the section is busy, so a screen reader is not read "Checking for
    // related items…" at every pause in someone's typing; it hears the answer alone.
    await expect(related).toHaveAttribute("aria-busy", "true");

    // The second title's own pause then brings its own answer, and the dropped one never appears.
    const second = checkFor(page, "Zeppelin");
    await page.clock.runFor(RELATED_DEBOUNCE_MS);
    await second;
    await page.clock.runFor(1);
    await expect(
      related.getByRole("link", { name: `${seeded.zeppelin} ${zeppelinTitle}` })
    ).toBeVisible();
    await expect(related.getByRole("link", { name: new RegExp(seeded.astrolabe) })).toHaveCount(0);
    await expect(related).toHaveAttribute("aria-busy", "false");
  } finally {
    await context.close();
  }
});
