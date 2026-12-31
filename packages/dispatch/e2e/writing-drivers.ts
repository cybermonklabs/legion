import type { DispatchWriting, DispatchWritingBox } from "@legion/contracts";

import { CONTROL_LABELS } from "../web/src/features/issue-page/page-words";
import { REF_PICKER_WORDS } from "../web/src/features/refs/ref-picker";
import { agentRow, type FakeSession, issueOption } from "./agents";
import {
  answerAsk,
  createPriority,
  editArtifact,
  getArtifactText,
  listAgentMessages,
  listPriorities,
  publishAgentStreamFrame,
  requestApproval,
} from "./api";
import { pressMenuItem } from "./ask-card";
import { doorRowsFault } from "./door-rows";
import {
  barAction,
  composer,
  documentEditor,
  installEditorHandles,
  openMarginCard,
  openSpec,
  selectEditorText,
} from "./editor";
import { listTrigger } from "./filters";
import { askCard, inboxPane, inboxRow, selectRow } from "./inbox-pane";
import { replyRowId } from "./inbox-threads";
import { expectIssuePageDrawn, focusRow } from "./issue-page-g";
import { withIssuePage } from "./issue-page-option";
import { openedRecord, recordBox, recordEntry, threadsPath } from "./issue-page-threads";
import {
  commentField,
  expectPickerArrowWalk,
  highlightedRow,
  pickerRows,
  pickReference,
  refPicker,
} from "./ref-picker";
import { expectIssueReference } from "./reference-surfaces";
import { sessionIds } from "./session-ids";
import { type Browser, expect, type Locator, type Page } from "./test";
import { asUser } from "./users";
import {
  ANCHOR,
  AUTOSAVED_DOOR_ROWS,
  type BoxWorld,
  type BoxWorldOptions,
  CALENDAR_DAY,
  CALENDAR_DAY_LINK,
  type CommentRecipients,
  coveredBoxes,
  DOOR_ROWS,
  dateDialog,
  expectDateMention,
  expectDeliveryClaim,
  expectOffIssuePerson,
  expectSend,
  heldRow,
  heldRows,
  insertCalendarDate,
  keyboardOnly,
  NO_MATCH,
  OFF_ISSUE_PERSON,
  openDateMention,
  QUERY,
  rowsOfBox,
  SCROLL_QUERY,
  SCROLL_ROWS,
  SESSION,
  SESSION_MENTION,
  type SendBox,
  seedArchitecture,
  seedWritingBoxes,
  startHolding,
  walkBox,
  withoutAuthorship,
} from "./writing-boxes";

async function expectRow(
  field: Locator,
  box: DispatchWritingBox,
  write: DispatchWriting,
  send?: SendBox,
  recipients?: CommentRecipients
): Promise<void> {
  await expectOffIssuePerson(field);
  await expectDeliveryClaim(field, box, write, send, recipients);
}

interface Driver {
  readonly extraSessions?: readonly FakeSession[];
  readonly seed?: (world: BoxWorld) => Promise<void>;
  readonly drive: (page: Page, world: BoxWorld, browser: Browser) => Promise<void>;
}

const BROADCAST_RECIPIENT: FakeSession = {
  capabilities: ["aside", "btw", "steer"],
  dir: "/srv/checker",
  machine_id: "box-checker",
  roles: [],
  session_id: sessionIds.tester,
  title: "Checker",
};

async function marginComposer(page: Page, kind: "Comment" | "Suggest" | "Ask"): Promise<Locator> {
  await selectEditorText(page, ANCHOR);
  await barAction(page, kind);
  return composer(page);
}

function composerSend(
  page: Page,
  box: "Comment" | "Reason" | "Reply",
  scope: Page | Locator = page
): Locator {
  return scope
    .getByRole("form", { name: "Comment composer" })
    .filter({ has: page.getByRole("textbox", { exact: true, name: box }) })
    .getByRole("button", { exact: true, name: "Send" });
}

const DECISION = "Store notices in a table";
const WRITTEN_INSTANT = "2026-03-08T03:30:00-04:00";

async function expectStoredAgentDate(page: Page, field: Locator): Promise<void> {
  const option = await openDateMention(field);
  await field.press("Escape");
  await expect(option).toBeHidden();
  await expect(field).toBeFocused();
  await expect(field).toHaveValue("@date");

  const prefix = "Check the rollout on ";
  const suffix = " with the team.";
  await field.fill(suffix);
  await field.press("Home");
  await field.pressSequentially(prefix);
  await insertCalendarDate(field, "pointer");
  await page
    .getByTestId("agent-composer")
    .getByRole("button", { exact: true, name: "Send" })
    .click();
  await expect
    .poll(async () =>
      (await listAgentMessages(SESSION.session_id))
        .map(({ message }) => message.body)
        .filter((body) => body.startsWith(prefix))
    )
    .toEqual([`${prefix}${CALENDAR_DAY_LINK}${suffix}`]);
  await page.reload();
  await expect(
    page.getByTestId("agent-thread").getByText(`${prefix}${CALENDAR_DAY}${suffix}`, { exact: true })
  ).toBeVisible();
}

async function expectStoredDocumentDates(
  editor: Locator,
  world: BoxWorld,
  browser: Browser
): Promise<void> {
  await editor.press("Control+End");
  await editor.press("Enter");
  await editor.pressSequentially("Calendar day: ");
  await insertCalendarDate(editor, "pointer");
  await editor.press("End");
  await editor.press("Enter");
  await editor.pressSequentially("Timed handoff: ");
  await insertCalendarDate(editor, "keyboard", "03:30");

  await expect
    .poll(
      async () =>
        withoutAuthorship((await getArtifactText(world.spec)).markdown)
          .split("\n")
          .map((line) => line.trimEnd())
          .filter((line) => /^(Calendar day|Timed handoff):/.test(line)),
      { timeout: 30_000 }
    )
    .toEqual([
      `Calendar day: ${CALENDAR_DAY_LINK}`,
      `Timed handoff: [${WRITTEN_INSTANT}](dispatch-time:${WRITTEN_INSTANT})`,
    ]);
  await editor.page().close();
  const readers = [
    { local: "3/7/2026, 11:30:00 PM PST", timezoneId: "America/Los_Angeles" },
    { local: "3/8/2026, 4:30:00 PM GMT+9", timezoneId: "Asia/Tokyo" },
  ];
  for (const { local, timezoneId } of readers) {
    const reader = await asUser(browser, "alice", { locale: "en-US", timezoneId });
    await reader.grantPermissions(["clipboard-read", "clipboard-write"]);
    try {
      const page = await reader.newPage();
      await openSpec(page, world.host, ANCHOR);
      const reopened = documentEditor(page);
      await expect(reopened).toContainText(`Calendar day: ${CALENDAR_DAY}`);
      await expect(reopened).toContainText(`Timed handoff: ${WRITTEN_INSTANT}`);
      const picker = dateDialog(reopened);
      const day = picker.getByLabel("Date", { exact: true });
      await reopened.getByText(CALENDAR_DAY, { exact: true }).hover();
      await expect(day).toHaveValue(CALENDAR_DAY);
      await expect(picker.getByLabel("Time", { exact: true })).toHaveValue("");
      await expect(picker.locator("output")).toHaveCount(0);
      await page.keyboard.press("Escape");
      await expect(picker).toBeHidden();
      await reopened.getByText(WRITTEN_INSTANT, { exact: true }).hover();
      await expect(day).toHaveValue(CALENDAR_DAY);
      await expect(picker.getByLabel("Time", { exact: true })).toHaveValue("03:30");
      await expect(picker.locator("output")).toHaveText(local);
      await page.keyboard.press("Escape");
      await expect(picker).toBeHidden();
      await keyboardOnly(reopened);
      await page.evaluate(() => navigator.clipboard.writeText(""));
      await reopened.press("Control+End");
      await reopened.press("Shift+Home");
      await page.keyboard.press("ControlOrMeta+C");
      await expect
        .poll(() => page.evaluate(() => navigator.clipboard.readText()))
        .toContain(WRITTEN_INSTANT);
      if (timezoneId === "Asia/Tokyo") {
        await reopened.press("Control+End");
        await reopened.press("ArrowLeft");
        await reopened.press("Alt+ArrowDown");
        await expect(day).toBeFocused();
        await picker.getByLabel("Time", { exact: true }).fill("03:45");
        await picker.getByRole("button", { exact: true, name: "Update date" }).press("Enter");
        await expect(picker).toBeHidden();
        await expect(reopened).toBeFocused();
        const updated = "2026-03-08T03:45:00-04:00";
        await expect
          .poll(async () => withoutAuthorship((await getArtifactText(world.spec)).markdown))
          .toContain(`Timed handoff: [${updated}](dispatch-time:${updated})`);
      }
    } finally {
      await reader.close();
    }
  }
}

const DRIVERS: Partial<Record<DispatchWritingBox, Driver>> = {
  "agent-live-composer": {
    drive: async (page, world) => {
      const sent: string[] = [];
      page.on("request", (request) => {
        if (new URL(request.url()).pathname.endsWith("/messages") && request.method() === "POST") {
          sent.push(request.url());
        }
      });
      await page.goto(`/agents/${SESSION.session_id}/live`);
      const field = page.getByTestId("agent-composer").locator("textarea");
      await expect(field).toBeVisible();
      await walkBox(field, world);
      await expectRow(field, "agent-live-composer", "agent-message");
      expect(sent, "Enter on a picker row sent a message").toEqual([]);
      await field.fill("/");
      await expect(page.getByRole("listbox", { name: "Slash commands" })).toBeVisible();
      await field.fill("");
      await expectStoredAgentDate(page, field);
    },
    seed: async () => {
      await publishAgentStreamFrame(
        SESSION.session_id,
        {
          frames: [
            {
              commands: [
                { description: "Compact the context", name: "compact", source: "builtin" },
              ],
              kind: "commands",
              seq: 1,
              v: 1,
            },
          ],
          session_id: SESSION.session_id,
          v: 1,
        },
        "replay"
      );
    },
  },
  "agents-row-composer": {
    drive: async (page, world) => {
      await page.goto("/agents");
      const row = agentRow(page, SESSION.session_id);
      await row.getByRole("button", { exact: true, name: SESSION.title }).click();
      const field = row.getByRole("textbox", { name: "Comment" });
      await expect(field).toBeVisible();
      await walkBox(field, world);
      await expectRow(field, "agents-row-composer", "agent-message");
      await row.getByRole("button", { name: "Choose issue" }).click();
      await issueOption(row, world.host).click();
      await expectRow(field, "agents-row-composer", "comment", () =>
        composerSend(page, "Comment", row).click()
      );
      await expect(field).toHaveValue(`${SESSION_MENTION} `);
      await row.getByRole("button", { exact: true, name: "Reply" }).first().click();
      await expectRow(field, "agents-row-composer", "message-reply");
    },
  },
  "approval-reason": {
    drive: async (page, world) => {
      await page.goto(`/issues/${world.host}`);
      await page.getByRole("button", { name: "Request changes" }).click();
      const dialog = page.getByRole("dialog", { name: "Request changes" });
      const field = dialog.getByRole("textbox", { name: "Reason" });
      await expect(field).toBeVisible();
      await walkBox(field, world);
      await expectRow(field, "approval-reason", "approval-reason");
    },
    seed: async (world) => {
      await requestApproval(
        world.spec,
        {},
        { actor: { id: SESSION.session_id, kind: "session" }, as: "agent" }
      );
    },
  },
  "architecture-reason": {
    drive: async (page, world) => {
      await page.goto("/projects/CORE/architecture");
      await page
        .getByRole("button", { name: /unassigned$/ })
        .first()
        .click();
      const unassigned = page.getByTestId("unassigned-list");
      await unassigned.getByRole("button", { name: `Not architectural…` }).first().click();
      const field = page.getByRole("textbox", { name: `Why ${world.host} is not architectural` });
      await expect(field).toBeVisible();
      await walkBox(field, world);
      await expectRow(field, "architecture-reason", "architecture-reason");
    },
    seed: async () => {
      await seedArchitecture();
    },
  },
  "ask-answer": {
    drive: async (page, world) => {
      await page.goto("/");
      const card = await askCard(page, world.ask);
      const field = card.locator("[data-ask-answer]");
      await expect(field).toBeVisible();
      await walkBox(field, world);
      await keyboardOnly(field);
      await pickReference(field, `@${QUERY}`, new RegExp(`^${SESSION.title}`));
      await field.press("End");
      const back = " which window does it replay?";
      await field.pressSequentially(back);
      const body = `${SESSION_MENTION}${back}`;
      await expect(field).toHaveValue(body);
      await expect(card.locator("[data-ask-action]")).toHaveText("Ask back");
      await expectSend("ask-answer", "ask-back", body, () =>
        card.locator("[data-ask-action]").click()
      );
      await expect(field).toHaveValue("");
      await expectRow(field, "ask-answer", "ask-answer", async () => {
        await card.getByRole("radio", { name: "Other" }).check();
        await card.getByRole("button", { exact: true, name: "Answer" }).click();
      });
    },
  },
  "ask-decline-note": {
    drive: async (page, world) => {
      await page.goto("/");
      const card = await askCard(page, world.ask);
      await pressMenuItem(card, "decline");
      const dialog = page.getByRole("dialog", { name: "Decline to answer" });
      const field = dialog.getByRole("textbox", { name: "Note (optional)" });
      await expect(field).toBeVisible();
      await walkBox(field, world);
      await expectRow(field, "ask-decline-note", "ask-decline");
    },
  },
  "ask-option-description": {
    drive: async (page, world) => {
      await openSpec(page, world.host, ANCHOR);
      const form = await marginComposer(page, "Ask");
      const field = form.getByRole("textbox", { name: "Option 1 description" });
      await walkBox(field, world);
      await expectRow(field, "ask-option-description", "ask");
    },
  },
  "ask-option-label": {
    drive: async (page, world) => {
      await openSpec(page, world.host, ANCHOR);
      const form = await marginComposer(page, "Ask");
      const field = form.getByRole("textbox", { name: "Option 1 label" });
      await walkBox(field, world);
      await expectRow(field, "ask-option-label", "ask");
      await expect(form.getByRole("textbox", { name: "Option 2 label" })).toHaveCount(0);
    },
  },
  "ask-thread-reply": {
    drive: async (page, world) => {
      await page.goto(`/issues/${world.host}/conversation`);
      const turn = page.locator(`[data-turn="ask:${world.ask}"]`);
      await turn.getByRole("button", { exact: true, name: "Write a reply" }).click();
      const field = turn.getByRole("textbox", { name: "Reply" });
      await expect(field).toBeVisible();
      await walkBox(field, world);
      await expectRow(field, "ask-thread-reply", "comment", () =>
        turn.getByRole("button", { exact: true, name: "Reply" }).click()
      );
    },
    seed: async (world) => {
      await answerAsk(world.ask, { expected_edited_at: null, selected: ["Ship"] });
    },
  },
  broadcast: {
    drive: async (page, world) => {
      await page.goto("/agents");
      await page.getByRole("checkbox", { name: `Select ${SESSION.title} for broadcast` }).check();
      const region = page.getByRole("region", { name: "Broadcast" });
      const field = region.getByRole("textbox", { name: "Broadcast message" });
      await expect(field).toBeVisible();
      await walkBox(field, world);
      await expectRow(field, "broadcast", "broadcast");

      await page.goto("/");
      await page.getByRole("button", { exact: true, name: "New message" }).click();
      const dialog = page.getByRole("dialog", { name: "New message" });
      await listTrigger(dialog, "Recipients").click();
      const recipients = page.getByRole("listbox", { name: "Recipients options" });
      await recipients.getByRole("option", { exact: true, name: SESSION.title }).click();
      await recipients
        .getByRole("option", { exact: true, name: BROADCAST_RECIPIENT.title })
        .click();
      await page.keyboard.press("Escape");
      await expect(recipients).toHaveCount(0);
      await dialog.getByRole("button", { name: "Choose issue" }).click();
      await issueOption(dialog, world.host).click();
      const comment = dialog.getByRole("textbox", { name: "Broadcast message" });
      await walkBox(comment, world);
      await expect(listTrigger(dialog, "Delivery mode")).toHaveAccessibleName("Delivery mode BTW");
      await expectRow(
        comment,
        "broadcast",
        "comment",
        () => dialog.getByRole("button", { exact: true, name: "Send to 2" }).click(),
        { mode: "btw", sessionIds: [SESSION.session_id, BROADCAST_RECIPIENT.session_id] }
      );
    },
    extraSessions: [BROADCAST_RECIPIENT],
  },
  "conversation-composer": {
    drive: async (page, world) => {
      await page.goto(`/issues/${world.host}/conversation`);
      const field = commentField(page);
      await walkBox(field, world);
      await expectRow(field, "conversation-composer", "comment", () =>
        composerSend(page, "Comment").click()
      );
      await expect(field).toHaveValue("");
      await page
        .locator(`[data-turn="message:${world.message}"]`)
        .getByRole("button", { name: "Reply" })
        .first()
        .click();
      await expectRow(field, "conversation-composer", "message-reply");
    },
  },
  "create-issue-spec": {
    drive: async (page, world) => {
      await page.goto("/projects/CORE");
      await page
        .getByRole("complementary", { name: "Navigation" })
        .getByRole("button", { name: "New issue" })
        .click();
      const dialog = page.getByRole("dialog", { name: "Create issue" });
      const field = dialog.getByRole("textbox", { name: "Spec (optional)" });
      await expect(field).toBeVisible();
      await walkBox(field, world);
      await expectRow(field, "create-issue-spec", "issue-spec");
    },
  },
  "decisions-change": {
    drive: async (page, world) => {
      await page.goto(`/issues/${world.host}/decisions`);
      await page.getByRole("button", { exact: true, name: "Change" }).first().click();
      const field = page.getByRole("textbox", { name: "Your change" });
      await expect(field).toBeVisible();
      await walkBox(field, world);
      await expectRow(field, "decisions-change", "comment", () =>
        page
          .getByRole("form", { name: `Change ${DECISION}` })
          .getByRole("button", { exact: true, name: "Send change" })
          .click()
      );
    },
    seed: async (world) => {
      await editArtifact(
        world.spec,
        {
          ops: [
            {
              after: "end",
              markdown: `## Decisions\n\n:::decision{#d-store}\n### ${DECISION}\n\nChosen for the simplest storage.\n:::\n`,
              op: "insert",
            },
          ],
          summary: "decided",
        },
        { actor: { id: SESSION.session_id, kind: "session" }, as: "agent" }
      );
    },
  },
  "document-body": {
    drive: async (page, world, browser) => {
      const other = await page.context().newPage();
      await openSpec(other, world.host, ANCHOR);

      await openSpec(page, world.host, ANCHOR);
      const editor = documentEditor(page);
      const list = refPicker(page);
      const clearLine = async () => {
        await page.keyboard.press("Escape");
        await page.keyboard.press("Shift+Home");
        await page.keyboard.press("Backspace");
        await expect(list).toHaveCount(0);
      };
      await editor.click();
      await keyboardOnly(editor);
      await page.keyboard.press("Control+End");
      await page.keyboard.press("Enter");
      await expectDateMention(editor);
      await page.keyboard.type(SCROLL_QUERY);
      await expectPickerArrowWalk(editor, SCROLL_ROWS);
      await clearLine();
      for (const door of ["[[", "@", "#"] as const) {
        await page.keyboard.type(`${door}${QUERY}`);
        await expect
          .poll(
            async () =>
              doorRowsFault(await pickerRows(list), DOOR_ROWS[door], AUTOSAVED_DOOR_ROWS[door]),
            { message: `the ${door} door's rows` }
          )
          .toBeUndefined();
        await clearLine();
      }
      await page.keyboard.type(`@${OFF_ISSUE_PERSON}`);
      await expect(
        list.locator('[data-ref-kind="person"]').filter({ hasText: OFF_ISSUE_PERSON })
      ).toBeVisible();
      await clearLine();

      await page.keyboard.type(" then deploy");
      await page.keyboard.press("Home");
      await page.keyboard.type(`Ship after #${QUERY}`);
      await expect.poll(async () => (await pickerRows(list))[0]).toBe(DOOR_ROWS["#"][0]);
      await expect(highlightedRow(list)).toContainText(world.target);
      await page.keyboard.press("Enter");
      const written = `Ship after dispatch://${world.target} then deploy`;
      await expect
        .poll(async () => (await getArtifactText(world.spec)).markdown, { timeout: 30_000 })
        .toContain(written);
      await expect(documentEditor(other)).toContainText("Ship after");
      await expectIssueReference(
        documentEditor(other).locator(
          `a.dispatch-reference[data-dispatch-href="dispatch://${world.target}"]`
        ),
        { key: world.target, status: "triage", title: "Zephyr rollout" }
      );

      await page.keyboard.press("Control+End");
      await page.keyboard.press("Enter");
      await page.keyboard.type(`Ask @${QUERY}`);
      await expect.poll(() => pickerRows(list)).toEqual(DOOR_ROWS["@"]);
      await page.keyboard.press("Enter");
      const mention = `Ask [@${SESSION.title}](dispatch://agent/${SESSION.session_id})`;
      await expect
        .poll(async () => (await getArtifactText(world.spec)).markdown, { timeout: 30_000 })
        .toContain(mention);
      await expect(documentEditor(other)).toContainText(`Ask @${SESSION.title}`);
      await expect(documentEditor(other)).not.toContainText("](dispatch://agent/");
      await other.close();
      await expectStoredDocumentDates(editor, world, browser);
      heldRow("document-body", "document-text");
    },
  },
  "inbox-thread-reply": {
    drive: async (page, world) => {
      await page.goto("/");
      await selectRow(page, replyRowId(world.comment));
      const field = inboxPane(page).getByRole("textbox", { name: "Reply" });
      await expect(field).toBeVisible();
      await walkBox(field, world);
      await expectRow(field, "inbox-thread-reply", "comment", () =>
        composerSend(page, "Reply", inboxPane(page)).click()
      );
      await expect(field).toHaveValue("");
      await expect(inboxRow(page, replyRowId(world.comment))).toHaveAttribute(
        "data-inbox-selected",
        "true"
      );
      await selectRow(page, replyRowId(world.message));
      const onMessage = inboxPane(page).getByRole("textbox", { name: "Reply" });
      await expect(onMessage).toBeVisible();
      await expectDateMention(onMessage);
      await expectRow(onMessage, "inbox-thread-reply", "message-reply");
    },
  },
  "issue-page-composer": {
    drive: async (page, world) => {
      await withIssuePage(page.context(), "alice");
      await page.goto(`/issues/${world.host}/conversation`);
      await expectIssuePageDrawn(page);
      const box = page.getByTestId("issue-composer");
      const field = box.locator("[data-issue-composer] textarea");
      await expect(field).toBeVisible();
      await walkBox(field, world);
      await expectRow(field, "issue-page-composer", "comment", () =>
        box.getByRole("button", { exact: true, name: CONTROL_LABELS.send }).click()
      );
      await expect(field).toHaveValue("");
      const question = box.locator('[data-composer-kind="ask"]');
      await question.click();
      await expect(question).toHaveAttribute("aria-pressed", "true");
      await expectRow(field, "issue-page-composer", "ask");
      await focusRow(page, world.message);
      await page.keyboard.press("r");
      await expect(field).toBeFocused();
      await expectRow(field, "issue-page-composer", "message-reply");
    },
  },
  "margin-comment-edit": {
    drive: async (page, world) => {
      await openSpec(page, world.host, ANCHOR);
      const card = await openMarginCard(page, world.anchored);
      await card.getByRole("button", { exact: true, name: "Edit" }).click();
      const field = card.getByRole("textbox", { name: "Edit comment" });
      await expect(field).toBeVisible();
      await walkBox(field, world);
      await expectRow(field, "margin-comment-edit", "comment-edit");
    },
  },
  "margin-composer": {
    drive: async (page, world) => {
      await openSpec(page, world.host, ANCHOR);
      const comment = await marginComposer(page, "Comment");
      const body = comment.getByRole("textbox", { exact: true, name: "Comment" });
      await walkBox(body, world);
      await expectRow(body, "margin-composer", "comment", () =>
        composerSend(page, "Comment").click()
      );
      await expect(body).toBeHidden();

      const suggestion = await marginComposer(page, "Suggest");
      const reason = suggestion.getByRole("textbox", { name: "Reason" });
      await expectDateMention(reason);
      await expectRow(reason, "margin-composer", "suggestion", async () => {
        await suggestion
          .getByRole("textbox", { name: "Replacement" })
          .fill("The anchor paragraph, reworded.");
        await composerSend(page, "Reason").click();
      });
      await expect(reason).toBeHidden();

      const ask = await marginComposer(page, "Ask");
      const question = ask.getByRole("textbox", { name: "Question" });
      await expectDateMention(question);
      await expectRow(question, "margin-composer", "ask");
    },
  },
  "margin-thread-reply": {
    drive: async (page, world) => {
      await openSpec(page, world.host, ANCHOR);
      const card = await openMarginCard(page, world.anchored);
      const field = card
        .getByRole("form", { name: "Comment composer" })
        .getByRole("textbox", { name: "Reply" });
      await expect(field).toBeVisible();
      await walkBox(field, world);
      await expectRow(field, "margin-thread-reply", "comment", () =>
        composerSend(page, "Reply", card).click()
      );
    },
  },
  "phone-thread-composer": {
    drive: async (page, world) => {
      await page.setViewportSize({ height: 844, width: 390 });
      await page.goto(`/issues/${world.host}/conversation`);
      const card = page.locator(`[data-turn="comment:${world.comment}"]`);
      await card.getByRole("button", { name: "Expand thread" }).click();
      const thread = page.getByRole("dialog", { name: "Thread" });
      await expect(thread).toBeVisible();
      await thread.getByRole("button", { exact: true, name: "Reply" }).click();
      const field = thread.getByRole("textbox", { exact: true, name: "Comment" });
      await expect(field).toBeVisible();
      await walkBox(field, world);
      await expectRow(field, "phone-thread-composer", "comment", () =>
        composerSend(page, "Comment", thread).click()
      );
    },
  },
  "priority-description": {
    drive: async (page, world) => {
      const priority = await createPriority({ owner: "alice", title: "Keep one build" });
      await page.goto(`/priorities/${priority.id}`);
      await expect(page.getByText("No description is written. Write one below.")).toBeVisible();
      const editor = page.getByRole("textbox", { exact: true, name: "Description" });
      const list = refPicker(page);
      const clearLine = async () => {
        await page.keyboard.press("Escape");
        await page.keyboard.press("Shift+Home");
        await page.keyboard.press("Backspace");
        await expect(list).toHaveCount(0);
      };
      await editor.click();
      await keyboardOnly(editor);
      await expectDateMention(editor);
      await page.keyboard.type(SCROLL_QUERY);
      await expectPickerArrowWalk(editor, SCROLL_ROWS);
      await clearLine();
      for (const door of ["[[", "@", "#"] as const) {
        await page.keyboard.type(`${door}${QUERY}`);
        await expect
          .poll(() => pickerRows(list), { message: `the ${door} door's rows` })
          .toEqual(DOOR_ROWS[door]);
        await clearLine();
      }
      await page.keyboard.type(`[[${NO_MATCH}`);
      await expect(list.getByTestId("ref-picker-empty")).toHaveText(REF_PICKER_WORDS.empty);
      await clearLine();
      await page.keyboard.type(`@${OFF_ISSUE_PERSON}`);
      await expect(
        list.locator('[data-ref-kind="person"]').filter({ hasText: OFF_ISSUE_PERSON })
      ).toBeVisible();
      await clearLine();

      await page.keyboard.type(" then deploy");
      await page.keyboard.press("Home");
      await page.keyboard.type(`Ship after #${QUERY}`);
      await expect.poll(() => pickerRows(list)).toEqual(DOOR_ROWS["#"]);
      await expect(highlightedRow(list)).toContainText(world.target);
      await page.keyboard.press("Enter");
      const written = `Ship after dispatch://${world.target} then deploy`;
      await expect
        .poll(
          async () =>
            (await listPriorities()).priorities?.find((row) => row.id === priority.id)
              ?.description ?? "",
          { timeout: 30_000 }
        )
        .toContain(written);
      heldRow("priority-description", "priority-description");
    },
  },
  "suggestion-replacement": {
    drive: async (page, world) => {
      await openSpec(page, world.host, ANCHOR);
      const form = await marginComposer(page, "Suggest");
      const field = form.getByRole("textbox", { name: "Replacement" });
      await expect(field).toBeVisible();
      await walkBox(field, world);
      await expectRow(field, "suggestion-replacement", "suggestion");
    },
  },
  "threads-comment-edit": {
    drive: async (page, world) => {
      await withIssuePage(page.context(), "alice");
      await page.goto(threadsPath(world.host, world.comment));
      await expect(openedRecord(page)).toHaveAttribute("data-thread-record", world.comment);
      const entry = recordEntry(page, world.comment);
      await entry.getByRole("button", { exact: true, name: CONTROL_LABELS.edit }).click();
      const field = entry.getByRole("textbox", { name: "Edit comment" });
      await expect(field).toBeVisible();
      await walkBox(field, world);
      await expectRow(field, "threads-comment-edit", "comment-edit");
    },
  },
  "threads-reply": {
    drive: async (page, world) => {
      await withIssuePage(page.context(), "alice");
      await page.goto(threadsPath(world.host, world.comment));
      await expect(openedRecord(page)).toHaveAttribute("data-thread-record", world.comment);
      const box = recordBox(page, "foot");
      const field = box.getByRole("textbox", { exact: true, name: CONTROL_LABELS.reply });
      await expect(field).toBeVisible();
      await walkBox(field, world);
      await expectRow(field, "threads-reply", "comment", () =>
        composerSend(page, "Reply", box).click()
      );
    },
  },
};

export async function driveWritingBox(
  browser: Browser,
  box: DispatchWritingBox,
  options: BoxWorldOptions = {}
): Promise<void> {
  expect(Object.keys(DRIVERS).sort(), "the suite's boxes and the list's covered boxes").toEqual(
    [...coveredBoxes()].sort()
  );
  const driver = DRIVERS[box];
  if (driver === undefined) throw new Error(`no driver for ${box}`);
  expect(rowsOfBox(box).length, `${box} has no covered row`).toBeGreaterThan(0);

  const seeded = await seedWritingBoxes(
    driver.extraSessions === undefined
      ? options
      : { ...options, extraSessions: driver.extraSessions }
  );
  await driver.seed?.(seeded);
  const alice = await asUser(
    browser,
    "alice",
    box === "document-body" ? { locale: "en-US", timezoneId: "America/New_York" } : {}
  );
  startHolding();
  try {
    const page = await alice.newPage();
    if (box === "document-body" || box === "priority-description") {
      await installEditorHandles(page);
    }
    await driver.drive(page, seeded, browser);
  } finally {
    await alice.close();
  }
  expect(heldRows(), `${box}: the rows its driver held`).toEqual(
    rowsOfBox(box)
      .map((row) => `${box}/${row.write}`)
      .sort()
  );
}
