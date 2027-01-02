/** @stack real the reader's own comment is edited in the reading pane of the Inbox and of an
 *  issue's Threads tab; the server stores the new words and answers them after a reload */
import { buildIssuePath } from "../web/src/features/refs/page-routes";
import { setLiveSessions } from "./agents";
import { createComment, createIssue, createProject } from "./api";
import { inboxPane, openFootConversation, readingView, selectRow } from "./inbox-pane";
import { replyRowId, THREAD_SESSION } from "./inbox-threads";
import { expect, type Locator, type Page, test } from "./test";

const INBOX = "/?assignee=everyone";
const ROOT = "The mirror holds a refused lease for a minute before it hands it back.";
const REPLY = "A minute is too long while the ledger moves.";
const EDITED = "The mirror holds a refused lease for ten seconds before it hands it back.";

interface Seeded {
  readonly key: string;
  readonly reply: string;
  readonly root: string;
}

async function seed(): Promise<Seeded> {
  await setLiveSessions([THREAD_SESSION]);
  await createProject({ key: "EDIT", name: "Edit" });
  const issue = await createIssue({ project: "EDIT", title: "Lease handover" });
  const root = await createComment(issue.key, { body: ROOT });
  const reply = await createComment(
    issue.key,
    { body: REPLY, reply_to: root.id },
    { login: "bob" }
  );
  return { key: issue.key, reply: reply.id, root: root.id };
}

type Place = "Inbox" | "Threads tab";

async function openPane(page: Page, place: Place, seeded: Seeded): Promise<Locator> {
  if (place === "Threads tab") {
    await page.goto(
      `${buildIssuePath({ key: seeded.key, kind: "threads", record: seeded.root })}?threads=1&section=all`
    );
    const pane = page.locator("#issue-threads-panel [data-testid='inbox-pane']");
    await expect(pane.locator(`[data-inbox-thread-turn="${seeded.root}"]`)).toBeVisible();
    return pane;
  }
  await selectRow(page, replyRowId(seeded.root));
  const card = ((page.viewportSize()?.width ?? 0) >= 1024 ? inboxPane(page) : readingView(page))
    .locator("article[data-inbox-thread-card]")
    .first();
  await expect(card.locator(`[data-inbox-thread-turn="${seeded.root}"]`)).toBeVisible();
  return card;
}

function turn(pane: Locator, id: string): Locator {
  return pane.locator(`[data-inbox-thread-turn="${id}"]`);
}

function edit(pane: Locator, id: string): Locator {
  return turn(pane, id).getByRole("button", { exact: true, name: "Edit" });
}

function editor(page: Page): Locator {
  return page.getByRole("textbox", { exact: true, name: "Edit comment" });
}

async function actLine(
  acts: Locator
): Promise<{ apart: number; inside: boolean; lines: number; names: string[] }> {
  return acts.evaluate((line) => {
    const buttons = [...line.querySelectorAll("button")].filter(
      (button) => button.getBoundingClientRect().width > 0
    );
    const centres = new Set(
      buttons.map((button) => {
        const box = button.getBoundingClientRect();
        return Math.round(box.top + box.height / 2);
      })
    );
    const [edit, next] = buttons.slice(0, 2).map((button) => button.getBoundingClientRect());
    return {
      apart: Math.round((next?.left ?? 0) - (edit?.right ?? 0)),
      inside: buttons.every((button) => {
        const box = button.getBoundingClientRect();
        const seen = document.elementFromPoint(box.left + box.width / 2, box.top + box.height / 2);
        return box.left >= 0 && box.right <= innerWidth && seen !== null && button.contains(seen);
      }),
      lines: centres.size,
      names: buttons.map(
        (button) => button.getAttribute("aria-label") ?? button.textContent?.trim() ?? ""
      ),
    };
  });
}

for (const [width, height] of [
  [1440, 900],
  [390, 844],
] as const) {
  for (const place of ["Inbox", "Threads tab"] as const) {
    test(`in the ${place} at ${width} px the author edits their comment in the reading pane, saves it, and reads it back after a reload; another person's reply offers no Edit`, async ({
      page,
    }) => {
      const seeded = await seed();
      await page.setViewportSize({ height, width });
      if (place === "Inbox") await page.goto(INBOX);
      let pane = await openPane(page, place, seeded);
      const acts = turn(pane, seeded.root).locator("[data-inbox-turn-actions]");
      await expect(acts.getByRole("button", { exact: true, name: "Edit" })).toBeVisible();
      if (place === "Threads tab") {
        expect(await actLine(acts), "Edit, Pin and Resolve stand on one line").toEqual({
          apart: 12,
          inside: true,
          lines: 1,
          names: ["Edit", "Pin", "Resolve"],
        });
      }
      await openFootConversation(pane);
      await expect(turn(pane, seeded.reply)).toContainText(REPLY);
      await expect(edit(pane, seeded.reply), "bob's reply").toHaveCount(0);

      await edit(pane, seeded.root).click();
      await expect(editor(page)).toHaveValue(ROOT);
      await editor(page).fill(EDITED);
      await turn(pane, seeded.root).getByRole("button", { exact: true, name: "Save" }).click();
      await expect(editor(page)).toHaveCount(0);
      await expect(turn(pane, seeded.root)).toContainText(EDITED);
      await expect(turn(pane, seeded.root)).toContainText("edited");

      await page.reload();
      pane = await openPane(page, place, seeded);
      await expect(turn(pane, seeded.root)).toContainText(EDITED);
      await expect(turn(pane, seeded.root)).not.toContainText(ROOT);
    });
  }
}

for (const place of ["Inbox", "Threads tab"] as const) {
  test(`in the ${place} at 1440 px, by keyboard alone, Enter on Edit puts the focus in the editor, and Save gives it back to Edit`, async ({
    page,
  }) => {
    const seeded = await seed();
    await page.setViewportSize({ height: 900, width: 1440 });
    if (place === "Inbox") await page.goto(INBOX);
    const pane = await openPane(page, place, seeded);
    await edit(pane, seeded.root).focus();
    await page.keyboard.press("Enter");
    await expect(editor(page)).toBeFocused();
    await page.keyboard.press("ControlOrMeta+a");
    await page.keyboard.type(EDITED);
    await page.keyboard.press("Tab");
    await expect(
      turn(pane, seeded.root).getByRole("button", { exact: true, name: "Save" })
    ).toBeFocused();
    await page.keyboard.press("Enter");
    await expect(editor(page)).toHaveCount(0);
    await expect(turn(pane, seeded.root)).toContainText(EDITED);
    await expect(edit(pane, seeded.root)).toBeFocused();
  });
}

for (const place of ["Inbox", "Threads tab"] as const) {
  test(`in the ${place} at 390 px, by tap, Cancel leaves the pane's editor as Escape does: unchanged words close it, changed words ask to discard first, and the focus goes back to Edit @phone-only`, async ({
    page,
  }) => {
    const seeded = await seed();
    await page.setViewportSize({ height: 844, width: 390 });
    if (place === "Inbox") await page.goto(INBOX);
    const pane = await openPane(page, place, seeded);
    const cancel = turn(pane, seeded.root).getByRole("button", { exact: true, name: "Cancel" });

    await edit(pane, seeded.root).tap();
    await expect(editor(page)).toHaveValue(ROOT);
    const reach = await cancel.evaluate((button) =>
      Math.max(
        button.getBoundingClientRect().height,
        Number.parseFloat(getComputedStyle(button, "::before").height) || 0
      )
    );
    expect(reach, "the height Cancel takes under a finger").toBeGreaterThanOrEqual(44);
    await cancel.tap();
    await expect(editor(page)).toHaveCount(0);
    await expect(turn(pane, seeded.root)).toContainText(ROOT);
    await expect(edit(pane, seeded.root)).toBeFocused();

    await edit(pane, seeded.root).tap();
    await editor(page).fill(EDITED);
    await cancel.tap();
    const question = turn(pane, seeded.root)
      .getByRole("alert")
      .filter({ hasText: "Discard draft?" });
    await expect(question).toBeVisible();
    await expect(editor(page)).toHaveValue(EDITED);
    await question.getByRole("button", { exact: true, name: "Discard" }).tap();
    await expect(editor(page)).toHaveCount(0);
    await expect(turn(pane, seeded.root)).toContainText(ROOT);
    await expect(turn(pane, seeded.root)).not.toContainText(EDITED);
    await expect(edit(pane, seeded.root)).toBeFocused();
  });
}

test("the words typed in an open edit in the Inbox's pane are kept when the window narrows from 1024 to 1023 px and widens again", async ({
  page,
}) => {
  const seeded = await seed();
  const words = `${ROOT} Unless the ledger is moving.`;
  await page.setViewportSize({ height: 768, width: 1024 });
  await page.goto(INBOX);
  const pane = await openPane(page, "Inbox", seeded);
  await edit(pane, seeded.root).click();
  await editor(page).fill(words);

  await page.setViewportSize({ height: 768, width: 1023 });
  await expect(page.getByTestId("inbox-pane-divider"), "one column").toHaveCount(0);
  await openPane(page, "Inbox", seeded);
  await expect(editor(page), "one column").toHaveValue(words);

  await page.setViewportSize({ height: 768, width: 1024 });
  await expect(inboxPane(page), "two columns").toBeVisible();
  await openPane(page, "Inbox", seeded);
  await expect(editor(page), "two columns again").toHaveValue(words);
});
