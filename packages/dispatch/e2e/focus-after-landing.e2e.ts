/**
 * The real Dispatch server supplies the Inbox rows and answers the writes that change them.
 * The harness holds each write so Chromium can check focus before and after the answer,
 * without replacing the server's reads or writes with recorded answers.
 */
import { setLiveSessions } from "./agents";
import {
  createAsk,
  createIssue,
  createProject,
  requestApproval,
  snoozeAsk,
  withOpenedAsk,
} from "./api";
import {
  afterPress,
  captureControl,
  expectFocus,
  expectRetainedFocus,
  holdRequests,
} from "./held-press";
import {
  askCard,
  askControls,
  headControls,
  inboxList,
  inboxPane,
  inboxRow,
  paneScroller,
  readingView,
  selectedRow,
} from "./inbox-pane";
import { asSession, THREAD_SESSION } from "./inbox-threads";
import { sql } from "./psql";
import { READING_PANE_WIDTH } from "./reading-pane";
import { sqlLiteral } from "./seed";
import { settledState } from "./settled";
import { expect, type Locator, type Page, test } from "./test";

test.use({ viewport: { height: 900, width: READING_PANE_WIDTH } });

async function seedProject() {
  await setLiveSessions([THREAD_SESSION]);
  await createProject({ key: "CORE", name: "Core" });
}

async function seedAsk(title: string, question: string, options?: { label: string }[]) {
  const issue = await createIssue({ project: "CORE", title });
  const ask = await createAsk(issue.key, { options, question }, asSession());
  return { ask, issue };
}

async function pressAndRelease(
  control: Locator,
  method: string,
  path: RegExp,
  {
    beforeRelease,
    key = "Enter",
    whileHeld,
  }: {
    beforeRelease?: () => Promise<unknown>;
    key?: string;
    whileHeld?: Locator;
  } = {}
) {
  const page = control.page();
  const pressed = await captureControl(control, "before the write");
  const held = await holdRequests(page, method, path);
  try {
    await pressed.focus();
    await expect(control).toBeFocused();
    await page.keyboard.press(key);
    await expect.poll(held.count, { message: `${key} sends one write` }).toBe(1);
    await afterPress(page);
    if (whileHeld === undefined) {
      await expectRetainedFocus(pressed, "while the write is held");
    } else {
      await expect(whileHeld).toHaveAttribute("aria-disabled", "true");
      await expect(whileHeld).toBeFocused();
    }
    await beforeRelease?.();
  } finally {
    await held.release();
  }
  return pressed;
}

async function expectHandoff(target: Locator, name: string) {
  await expectFocus(target, {
    message: `focus goes to ${name}, not BODY`,
    timeout: 1000,
  });
}

test("Un-snooze hands the focus on once its write lands", async ({ page }) => {
  await seedProject();
  const { ask, issue } = await seedAsk("Lease handover", "Ship the lease handover?");
  await snoozeAsk(ask.id, new Date(Date.now() + 24 * 3_600_000).toISOString());
  await page.goto("/");
  const later = page.getByRole("button", { name: /^Later \(1\)/ });
  const state = await settledState("Later band", [
    ["open", later.and(page.locator('[aria-expanded="true"]'))],
    ["closed", later.and(page.locator('[aria-expanded="false"]'))],
  ]);
  if (state === "closed") await later.press("Enter");
  const head = await askControls(page, ask.id);
  const unsnooze = head.getByRole("button", { name: new RegExp(`^Un-snooze ${issue.key}:`) });
  const pressed = await pressAndRelease(
    unsnooze,
    "DELETE",
    new RegExp(`/api/v1/me/asks/${ask.id}/snooze$`)
  );

  await expect(head.getByRole("combobox", { name: /^Snooze / })).toBeVisible();
  expect(await pressed.evaluate((node) => node.isConnected)).toBe(false);
  const copy = `Copy reference dispatch://${issue.key}/ask/${ask.id}`;
  await expectHandoff(head.getByRole("button", { exact: true, name: copy }), copy);
});

test("Assign to me in the Unassigned view hands the focus on once its write lands", async ({
  page,
}) => {
  await seedProject();
  const { ask, issue } = await seedAsk("Replay budget", "How far back?");
  const other = await seedAsk("Replay mirror", "Which mirror?");
  // The API gives each project a default assignee. Seed blank issue assignees so the real
  // Inbox read shows two unassigned questions. The blank hand-on on the first question keeps
  // the optimistic assignment from removing its pane before the PATCH reaches the server.
  await sql(
    `UPDATE issues SET assignee = '' WHERE key IN (${sqlLiteral(issue.key)}, ${sqlLiteral(other.issue.key)})`,
    `UPDATE asks SET asked_of = '' WHERE id = ${sqlLiteral(ask.id)}`
  );
  await page.goto("/?assignee=unassigned");
  const otherRow = inboxRow(page, other.ask.id);
  await expect(otherRow).toBeVisible();
  const head = await askControls(page, ask.id);
  const assign = head.getByRole("button", { exact: true, name: `Assign ${issue.key} to me` });
  const pressed = await pressAndRelease(
    assign,
    "PATCH",
    new RegExp(`/api/v1/issues/${issue.key}$`),
    {
      // Remove the fixture's hand-on before the real PATCH. The ask still waits on nobody until
      // the server sets the issue assignee, so the assignment is what removes it from the view.
      beforeRelease: () => sql(`UPDATE asks SET asked_of = NULL WHERE id = ${sqlLiteral(ask.id)}`),
    }
  );

  await expect(inboxRow(page, ask.id)).toHaveCount(0);
  expect(await pressed.evaluate((node) => node.isConnected)).toBe(false);
  await expect(otherRow).toHaveAttribute("data-inbox-selected", "true");
  await expectHandoff(paneScroller(page), "the next item's reading pane scroller");
});

const inboxWrites = [
  ["button", "Answer pressed from the keyboard"],
  ["box", "Answer by Ctrl+Enter (Cmd+Enter on macOS) in the answer box"],
  ["option", "Answer by Enter in an option"],
  ["decline", "Decline to answer through its confirmation"],
  ["snooze", "Snooze selected from the keyboard with Later folded"],
] as const;

async function openWrite(page: Page, askId: string, write: (typeof inboxWrites)[number][0]) {
  const card = await askCard(page, askId);
  if (write === "snooze") {
    const head = await headControls(page);
    return {
      control: head.getByRole("combobox", { name: /^Snooze / }),
      key: "ArrowDown",
      method: "PUT",
      path: new RegExp(`/api/v1/me/asks/${askId}/snooze$`),
      whileHeld: head.getByRole("button", { name: /^Snoozing…/ }),
    };
  }
  if (write === "decline") {
    await card.getByRole("button", { name: "Decline to answer" }).press("Enter");
    const dialog = page.getByRole("dialog", { name: "Decline to answer" });
    return {
      control: dialog.getByRole("button", { name: "Decline to answer" }),
      method: "POST",
      path: new RegExp(`/api/v1/asks/${askId}/decline$`),
    };
  }

  const ship = card.getByRole("radio", { exact: true, name: "Ship" });
  const field = card.getByLabel("Your answer");
  await ship.check();
  if (write === "box") await field.fill("Ship it on Friday.");
  const controls = {
    box: field,
    button: card.getByRole("button", { exact: true, name: "Answer" }),
    option: ship,
  };
  return {
    control: controls[write],
    key: write === "box" ? "ControlOrMeta+Enter" : "Enter",
    method: "POST",
    path: new RegExp(`/api/v1/asks/${askId}/answer$`),
  };
}

for (const [write, title] of inboxWrites) {
  for (const width of [READING_PANE_WIDTH, 1024]) {
    for (const another of [true, false]) {
      const items = another ? "with another ask left" : "as the last item";
      // SLOW(>=2s): seed the Inbox, open the ask in its pane and wait for the real write and redraw.
      test(`${title} at ${width} px ${items} hands the focus on once its write lands`, async ({
        page,
      }) => {
        await page.setViewportSize({ height: 900, width });
        await seedProject();
        const next = another ? await seedAsk("Replay mirror", "Which mirror?") : undefined;
        const { ask } = await seedAsk("Lease handover", "Ship the lease handover?", [
          { label: "Ship" },
          { label: "Hold" },
        ]);
        await page.goto("/");
        const { control, key, method, path, whileHeld } = await openWrite(page, ask.id, write);
        await pressAndRelease(control, method, path, { key, whileHeld });

        await expect(inboxRow(page, ask.id)).toHaveCount(0);
        await expect(inboxPane(page).getByTestId(`ask-${ask.id}`)).toHaveCount(0);
        if (write === "snooze") {
          await expect(
            inboxList(page).getByRole("button", { includeHidden: true, name: /^Later \(1\)/ })
          ).toHaveAttribute("aria-expanded", "false");
        }
        const inColumns = width === READING_PANE_WIDTH;
        let target: Locator;
        let name: string;
        if (next !== undefined) {
          if (inColumns) {
            await expect(selectedRow(page)).toHaveAttribute("data-inbox-row", next.ask.id);
          } else {
            await expect(readingView(page)).toHaveAttribute("data-inbox-reading-row", next.ask.id);
          }
          name = "the next item's reading pane scroller";
          target = paneScroller(page);
        } else {
          await expect(paneScroller(page)).toHaveCount(0);
          name = inColumns ? "Inbox items" : "Inbox";
          target = page.getByRole("region", { exact: true, name });
        }
        await expectHandoff(target, name);
      });
    }
  }
}

// R2 of the spec, for the Inbox's open approval: once the change request that Request changes
// in its dialog sends has landed, the approval leaves the Inbox, and the focus goes where the
// Inbox's hand-off puts it, never to the page body. Measured in Chromium against the real
// server at 54ef4652: at 1024 px as the last item the focus is on BODY, three runs of three.
for (const width of [READING_PANE_WIDTH, 1024]) {
  for (const another of [true, false]) {
    const items = another ? "with another ask left" : "as the last item";
    // SLOW(>=2s): seed an approval, open it in its pane and wait for the real review and redraw.
    test(`Request changes on an approval at ${width} px ${items} hands the focus on once its review lands`, async ({
      page,
    }) => {
      await page.setViewportSize({ height: 900, width });
      await seedProject();
      const next = another ? await seedAsk("Replay mirror", "Which mirror?") : undefined;
      const issue = await createIssue({ project: "CORE", spec: "The plan.", title: "Design gate" });
      const artifact = issue.primary_artifact_id;
      const { ask } = withOpenedAsk(await requestApproval(artifact, {}, asSession()));
      await page.goto("/");
      const head = await askControls(page, ask.id);
      await head.getByRole("button", { exact: true, name: "Request changes" }).press("Enter");
      const dialog = page.getByRole("dialog", { name: "Request changes" });
      await expect(dialog).toBeVisible();
      await dialog.getByRole("textbox").fill("Name the rollback step.");
      const submit = dialog.getByRole("button", { exact: true, name: "Request changes" });
      await pressAndRelease(submit, "POST", new RegExp(`/api/v1/artifacts/${artifact}/reviews$`));

      await expect(inboxRow(page, ask.id)).toHaveCount(0);
      await expect(dialog).toHaveCount(0);
      const inColumns = width === READING_PANE_WIDTH;
      let target: Locator;
      let name: string;
      if (next !== undefined) {
        if (inColumns) {
          await expect(selectedRow(page)).toHaveAttribute("data-inbox-row", next.ask.id);
        } else {
          await expect(readingView(page)).toHaveAttribute("data-inbox-reading-row", next.ask.id);
        }
        name = "the next item's reading pane scroller";
        target = paneScroller(page);
      } else {
        await expect(paneScroller(page)).toHaveCount(0);
        name = inColumns ? "Inbox items" : "Inbox";
        target = page.getByRole("region", { exact: true, name });
      }
      await expectHandoff(target, name);
    });
  }
}

async function expectInboxLanding(
  page: Page,
  askId: string,
  nextId: string | undefined,
  width: number
) {
  await expect(inboxRow(page, askId)).toHaveCount(0);
  await expect(inboxPane(page).getByTestId(`ask-${askId}`)).toHaveCount(0);
  const inColumns = width === READING_PANE_WIDTH;
  if (nextId !== undefined) {
    if (inColumns) {
      await expect(selectedRow(page)).toHaveAttribute("data-inbox-row", nextId);
    } else {
      await expect(readingView(page)).toHaveAttribute("data-inbox-reading-row", nextId);
    }
    await expectHandoff(paneScroller(page), "the next item's reading pane scroller");
  } else {
    await expect(paneScroller(page)).toHaveCount(0);
    const name = inColumns ? "Inbox items" : "Inbox";
    await expectHandoff(page.getByRole("region", { exact: true, name }), name);
  }
}

for (const width of [READING_PANE_WIDTH, 1024]) {
  for (const another of [true, false]) {
    const items = another ? "with another ask left" : "as the last item";
    // SLOW(>=2s): seed the Unassigned view, open the ask and wait for the real assignment.
    test(`Assign to me at ${width} px ${items} hands the focus on once its write lands`, async ({
      page,
    }) => {
      await page.setViewportSize({ height: 900, width });
      await seedProject();
      const next = another ? await seedAsk("Replay mirror", "Which mirror?") : undefined;
      const { ask, issue } = await seedAsk("Replay budget", "How far back?");
      const unassigned = next === undefined ? [issue.key] : [issue.key, next.issue.key];
      // A blank hand-on keeps the open pane in Unassigned until the real PATCH lands.
      await sql(
        `UPDATE issues SET assignee = '' WHERE key IN (${unassigned.map(sqlLiteral).join(", ")})`,
        `UPDATE asks SET asked_of = '' WHERE id = ${sqlLiteral(ask.id)}`
      );
      await page.goto("/?assignee=unassigned");
      const head = await askControls(page, ask.id);
      const assign = head.getByRole("button", { exact: true, name: `Assign ${issue.key} to me` });
      await pressAndRelease(assign, "PATCH", new RegExp(`/api/v1/issues/${issue.key}$`), {
        // Let the ask follow the assignee that the server sets.
        beforeRelease: () =>
          sql(`UPDATE asks SET asked_of = NULL WHERE id = ${sqlLiteral(ask.id)}`),
      });

      await expectInboxLanding(page, ask.id, next?.ask.id, width);
    });

    // SLOW(>=2s): open the real ask, read the picker's people and wait for the hand-on and redraw.
    test(`Hand to at ${width} px ${items} hands the focus on once its write lands`, async ({
      page,
    }) => {
      await page.setViewportSize({ height: 900, width });
      await seedProject();
      const next = another ? await seedAsk("Replay mirror", "Which mirror?") : undefined;
      const { ask } = await seedAsk("Lease handover", "Ship the lease handover?");
      await page.goto("/");
      const card = await askCard(page, ask.id);
      const handTo = card.getByRole("combobox", { exact: true, name: "Hand this question to" });
      // The reset seeds Alice and Bob. Focusing the select loads Bob, the option after Alice.
      await handTo.focus();
      await expect(handTo).toHaveValue("alice");
      await expect(handTo.locator('option[value="bob"]')).toHaveCount(1);
      await pressAndRelease(handTo, "PUT", new RegExp(`/api/v1/asks/${ask.id}/asked-of$`), {
        key: "ArrowDown",
      });

      await expectInboxLanding(page, ask.id, next?.ask.id, width);
    });

    // SLOW(>=2s): seed an approval, open it in its pane and wait for the real review and redraw.
    test(`Approve on an approval at ${width} px ${items} hands the focus on once its review lands`, async ({
      page,
    }) => {
      await page.setViewportSize({ height: 900, width });
      await seedProject();
      const next = another ? await seedAsk("Replay mirror", "Which mirror?") : undefined;
      const issue = await createIssue({ project: "CORE", spec: "The plan.", title: "Design gate" });
      const { ask } = withOpenedAsk(
        await requestApproval(issue.primary_artifact_id, {}, asSession())
      );
      await page.goto("/");
      const head = await askControls(page, ask.id);
      const approve = head
        .getByRole("button", { exact: true, name: "Approve" })
        .and(head.locator("[data-approval-request-approve]"));
      await pressAndRelease(approve, "POST", new RegExp(`/api/v1/asks/${ask.id}/answer$`));

      await expectInboxLanding(page, ask.id, next?.ask.id, width);
    });
  }
}
