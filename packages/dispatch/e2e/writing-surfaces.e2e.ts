import {
  type DispatchWriting,
  type DispatchWritingBox,
  dispatchWritingBox,
} from "@legion/contracts";

import { CONTROL_LABELS } from "../web/src/features/issue-page/page-words";
import { REF_PICKER_WORDS } from "../web/src/features/refs/ref-picker";
import { agentRow, type FakeSession, issueOption, setLiveSessions } from "./agents";
import {
  answerAsk,
  createIssueArtifact,
  createPriority,
  getArtifactText,
  listPriorities,
  publishAgentStreamFrame,
  requestApproval,
} from "./api";
import {
  barAction,
  composer,
  documentEditor,
  marginCard,
  openSpec,
  selectEditorText,
} from "./editor";
import { listTrigger } from "./filters";
import { askCard, inboxPane, selectRow } from "./inbox-pane";
import { replyRowId } from "./inbox-threads";
import { expectIssuePageDrawn, focusRow } from "./issue-page-g";
import { withIssuePage } from "./issue-page-option";
import { openedRecord, recordBox, recordEntry, threadsPath } from "./issue-page-threads";
import { commentField, pickerRows, pickReference, refPicker } from "./ref-picker";
import { sessionIds } from "./session-ids";
import { expect, type Locator, type Page, test } from "./test";
import { asUser } from "./users";
import {
  ANCHOR,
  type BoxWorld,
  type CommentRecipients,
  coveredBoxes,
  DOOR_ROWS,
  expectDeliveryClaim,
  expectDescription,
  expectIssueRows,
  expectSend,
  heldRow,
  heldRows,
  keyboardOnly,
  NO_MATCH,
  OFF_ISSUE_PERSON,
  QUERY,
  rowsOfBox,
  SESSION,
  SESSION_MENTION,
  type SendBox,
  seedArchitecture,
  seedWritingBoxes,
  startHolding,
  walkBox,
} from "./writing-boxes";

/**
 * The check that every box has the picker: the same picker in every box a person writes in.
 *
 * One `test()` per covered box of `DISPATCH_WRITING_BOXES`, generated from that list, so a box
 * the list gains with no way to drive it fails a row of its own and a driver for a box the list
 * no longer holds fails every row. In each box the three doors open over the same rows in each
 * door's own order, the words of a list with no rows are the same, and Enter takes the
 * highlighted row and the pick lands at the caret with the words after it untouched. Which
 * people a box lists is the one thing its own row decides (`issueRows`), and each box is held to
 * its row's answer.
 *
 * The check that delivery is unchanged is held in the same rows: each box whose write delivers is
 * sent through its own send control, which its driver hands to `expectRow`, and the fake Envoy
 * listener takes exactly one frame per distinct recipient, in the mode the composer's rule
 * gives, read again once the server has settled the deliveries (`expectSend`). A send can close
 * the box or end the reply a later step starts, so each driver that goes on after one waits for
 * the send to land first, and says what it waits on. Each row a driver holds is recorded
 * (`heldRows`), and every box's test ends by holding that record to the box's covered rows of
 * the list, so a row with no driver fails as a box with no driver does.
 *
 * `e2e/writing-boxes.ts` holds the world and the checks; this file holds how each box is
 * reached. Three boxes draw the picker in an editor of their own rather than in the shared text
 * field, and carry what is theirs alone: the document body, where a pick goes through the
 * editor's own transaction into the document's stored text and reaches another reader of it; a
 * priority's description, drawn in the same editor, where a pick goes into the priority's stored
 * description; and the agent live conversation, where `/` still opens the session's commands and
 * Enter takes a row rather than sending the message.
 */

test.setTimeout(120_000);

/** The people the box lists and what it does with a picked party, which are what its own row of
 *  the list decides, and its description where its page holds it to words of its own. A row whose
 *  write delivers takes `send`, the box's own send control, and is sent through it
 *  (`expectDeliveryClaim`). */
async function expectRow(
  page: Page,
  field: Locator,
  box: DispatchWritingBox,
  write: DispatchWriting,
  send?: SendBox,
  recipients?: CommentRecipients
): Promise<void> {
  await expectDescription(page, field, box, write);
  await expectIssueRows(field, dispatchWritingBox(box, write).issueRows);
  await expectDeliveryClaim(field, box, write, send, recipients);
}

/** How one box is reached and driven. `seed` runs before the browser opens. */
interface Driver {
  readonly seed?: (world: BoxWorld) => Promise<void>;
  readonly drive: (page: Page, world: BoxWorld) => Promise<void>;
}

/** The dialog's other recipient, whose title does not match the shared picker query. */
const BROADCAST_RECIPIENT: FakeSession = {
  capabilities: ["aside", "btw", "steer"],
  dir: "/srv/checker",
  machine_id: "box-checker",
  roles: [],
  session_id: sessionIds.tester,
  title: "Checker",
};

/** Opens the margin's composer of `kind` over the spec's anchor paragraph. */
async function marginComposer(page: Page, kind: "Comment" | "Suggest" | "Ask"): Promise<Locator> {
  await selectEditorText(page, ANCHOR);
  await barAction(page, kind);
  return composer(page);
}

/** The margin's own thread, expanded beside the document. */
async function openMarginCard(page: Page, id: string): Promise<Locator> {
  const card = marginCard(page, id);
  await card.getByRole("button", { expanded: false }).first().click();
  await expect(card).toHaveAttribute("aria-expanded", "true");
  return card;
}

/** The Send of the comment composer in `scope` that draws the box named `box`. Every
 *  `MentionComposer` is a form named `Comment composer`, and a thread card expanded beside the
 *  box draws one of its own, whose box is its Reply, so the form is narrowed to the one holding
 *  this box. The form's submit is named for its write, which is Send for a comment and for a
 *  suggestion alike. */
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

/** The decision the Decisions panel's box changes: the heading of the issue's `decisions.md`,
 *  which the form the change is written in is named after (`ChangeComposer`). */
const DECISION = "Store notices in a table";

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
      await expectRow(page, field, "agent-live-composer", "agent-message");
      // Enter took the row; nothing was sent by it.
      expect(sent, "Enter on a picker row sent a message").toEqual([]);
      // The `/` door is still the session's own commands, beside the three reference doors.
      await field.fill("/");
      await expect(page.getByRole("listbox", { name: "Slash commands" })).toBeVisible();
      await field.fill("");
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
      // With no issue picked the write is a message to the session, which names no issue and so
      // lists everyone who has signed in.
      await expectRow(page, field, "agents-row-composer", "agent-message");
      await row.getByRole("button", { name: "Choose issue" }).click();
      // The issue pick is the shared list (`components/MultiSelect.tsx`): its options read as the
      // issue's key and title, and a click on one picks it (`issueOption`).
      await issueOption(row, world.host).click();
      await expectRow(page, field, "agents-row-composer", "comment", () =>
        composerSend(page, "Comment", row).click()
      );
      // The send has landed once the box holds the issue's own mention of the session again: the
      // composer clears its draft to that seed as it calls `onSent`, which ends any reply. Reply
      // is pressed only then, so the landing cannot take back the reply it starts.
      await expect(field).toHaveValue(`${SESSION_MENTION} `);
      // The reply under the message the row shows goes to that thread's target.
      await row.getByRole("button", { exact: true, name: "Reply" }).first().click();
      await expectRow(page, field, "agents-row-composer", "message-reply");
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
      await expectRow(page, field, "approval-reason", "approval-reason");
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
      await expectRow(page, field, "architecture-reason", "architecture-reason");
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
      // One box, two writes: the reader chooses there whether it answers or asks back. The field
      // itself is handed the `ask-answer` row (`AskCard.tsx`, `writing={dispatchWritingBox(
      // "ask-answer", "ask-answer")}`), so that row's claim is the one its party list draws.
      await expectRow(page, field, "ask-answer", "ask-answer");
      // The `ask-back` row's own people, which the same field draws under that write.
      await expectIssueRows(field, dispatchWritingBox("ask-answer", "ask-back").issueRows);
      // And that row's `delivers`, which no state of the field draws, is driven instead: a
      // question back with a party picked in it is a comment on the ask, so the party is told,
      // and the fake listener takes one frame for it carrying the body the reader wrote.
      await keyboardOnly(field);
      await pickReference(field, `@${QUERY}`, new RegExp(`^${SESSION.title}`));
      await field.press("End");
      const back = " which window does it replay?";
      await field.pressSequentially(back);
      const body = `${SESSION_MENTION}${back}`;
      await expect(field).toHaveValue(body);
      await expectSend("ask-answer", "ask-back", body, () =>
        card.getByRole("button", { exact: true, name: "Ask back" }).click()
      );
    },
  },
  "ask-decline-note": {
    drive: async (page, world) => {
      await page.goto("/");
      const card = await askCard(page, world.ask);
      await card.getByRole("button", { exact: true, name: "Decline to answer" }).click();
      const dialog = page.getByRole("dialog", { name: "Decline to answer" });
      const field = dialog.getByRole("textbox", { name: "Note (optional)" });
      await expect(field).toBeVisible();
      await walkBox(field, world);
      await expectRow(page, field, "ask-decline-note", "ask-decline");
    },
  },
  "ask-option-description": {
    drive: async (page, world) => {
      await openSpec(page, world.host, ANCHOR);
      const form = await marginComposer(page, "Ask");
      const field = form.getByRole("textbox", { name: "Option 1 description" });
      await walkBox(field, world);
      await expectRow(page, field, "ask-option-description", "ask");
    },
  },
  "ask-option-label": {
    drive: async (page, world) => {
      await openSpec(page, world.host, ANCHOR);
      const form = await marginComposer(page, "Ask");
      const field = form.getByRole("textbox", { name: "Option 1 label" });
      await walkBox(field, world);
      await expectRow(page, field, "ask-option-label", "ask");
      // Enter took the picker's row rather than adding the option Enter adds here.
      await expect(form.getByRole("textbox", { name: "Option 2 label" })).toHaveCount(0);
    },
  },
  "ask-thread-reply": {
    drive: async (page, world) => {
      // The answered ask's own thread, which the Conversation draws behind `Write a reply`:
      // the reply form belongs to an ask somebody has answered (`AskReplyComposer`).
      await page.goto(`/issues/${world.host}/conversation`);
      const turn = page.locator(`[data-turn="ask:${world.ask}"]`);
      await turn.getByRole("button", { exact: true, name: "Write a reply" }).click();
      const field = turn.getByRole("textbox", { name: "Reply" });
      await expect(field).toBeVisible();
      await walkBox(field, world);
      await expectRow(page, field, "ask-thread-reply", "comment", () =>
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
      await expectRow(page, field, "broadcast", "broadcast");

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
      // The dialog's `compositionDelivery` uses `broadcastDelivery`: both sessions take BTW, so
      // the control defaults to BTW, and `sendIssueComment` chooses it for every mention.
      await expect(listTrigger(dialog, "Delivery mode")).toHaveAccessibleName("Delivery mode BTW");
      await expectRow(
        page,
        comment,
        "broadcast",
        "comment",
        () => dialog.getByRole("button", { exact: true, name: "Send to 2" }).click(),
        { mode: "btw", sessionIds: [SESSION.session_id, BROADCAST_RECIPIENT.session_id] }
      );
    },
    seed: () => setLiveSessions([SESSION, BROADCAST_RECIPIENT]),
  },
  "conversation-composer": {
    drive: async (page, world) => {
      await page.goto(`/issues/${world.host}/conversation`);
      const field = commentField(page);
      await walkBox(field, world);
      await expectRow(page, field, "conversation-composer", "comment", () =>
        composerSend(page, "Comment").click()
      );
      // The docked box stays after a send, and clears its draft as it calls `onSent`, which ends
      // any reply. The Reply below is pressed once the box is empty, so the landing cannot take
      // back the reply it starts.
      await expect(field).toHaveValue("");
      // A Reply under a message makes the same box answer that thread's target.
      await page
        .locator(`[data-turn="message:${world.message}"]`)
        .getByRole("button", { name: "Reply" })
        .first()
        .click();
      await expectRow(page, field, "conversation-composer", "message-reply");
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
      await expectRow(page, field, "create-issue-spec", "issue-spec");
    },
  },
  "decisions-change": {
    drive: async (page, world) => {
      await page.goto(`/issues/${world.host}/decisions`);
      await page.getByRole("button", { exact: true, name: "Change" }).first().click();
      const field = page.getByRole("textbox", { name: "Your change" });
      await expect(field).toBeVisible();
      await walkBox(field, world);
      await expectRow(page, field, "decisions-change", "comment", () =>
        page
          .getByRole("form", { name: `Change ${DECISION}` })
          .getByRole("button", { exact: true, name: "Send change" })
          .click()
      );
    },
    seed: async (world) => {
      const decisions = await createIssueArtifact(
        world.host,
        {
          content: `## ${DECISION}\n\nChosen for the simplest storage.\n`,
          name: "decisions.md",
        },
        { actor: { id: SESSION.session_id, kind: "session" }, as: "agent" }
      );
      expect(decisions.artifact.slug).toBe("decisions-md");
    },
  },
  "document-body": {
    drive: async (page, world) => {
      // The document's other reader, open before the pick: what the editor writes reaches them
      // through the collaboration socket, as it reaches the document's stored text.
      const other = await page.context().newPage();
      await openSpec(other, world.host, ANCHOR);

      await openSpec(page, world.host, ANCHOR);
      const editor = documentEditor(page);
      const list = refPicker(page);
      /** Clears the line the caret is on, picker and all. */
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
      for (const door of ["[[", "@", "#"] as const) {
        await page.keyboard.type(`${door}${QUERY}`);
        await expect
          .poll(() => pickerRows(list), { message: `the ${door} door's rows` })
          .toEqual(DOOR_ROWS[door]);
        await clearLine();
      }
      // The editor stores what is typed in it, and the search reads the stored text, so a query
      // typed here comes back naming this document and its issue once the draft is stored. The
      // empty state the other boxes show for a query nothing answers is a race in this box (CI
      // run 44453148990 drew this document's row for `[[zzqqxx`), so the box holds no such probe,
      // and its people rule is held on the rows the picker draws after the search has answered.
      // The document belongs to an issue, so the picker offers that issue's people alone.
      const searched = page.waitForResponse((response) => {
        const url = new URL(response.url());
        return (
          url.pathname === "/api/v1/search/results" &&
          url.searchParams.get("q") === OFF_ISSUE_PERSON
        );
      });
      await page.keyboard.type(`@${OFF_ISSUE_PERSON}`);
      await searched;
      // The rule is read from a list that is open: with no list there are no rows to read.
      await expect(list).toBeVisible();
      await expect(list.getByTestId("ref-picker-loading")).toHaveCount(0);
      expect((await pickerRows(list)).filter((row) => row.startsWith("People:"))).toEqual([]);
      await clearLine();

      // The pick lands at the caret, written through the editor's own transaction.
      await page.keyboard.type(" then deploy");
      await page.keyboard.press("Home");
      await page.keyboard.type(`Ship after #${QUERY}`);
      await expect.poll(() => pickerRows(list)).toEqual(DOOR_ROWS["#"]);
      await page.keyboard.press("Enter");
      const written = `Ship after dispatch://${world.target} then deploy`;
      await expect
        .poll(async () => (await getArtifactText(world.spec)).markdown, { timeout: 30_000 })
        .toContain(written);
      // The other reader has it, drawn by the name of what it names.
      await expect(documentEditor(other)).toContainText(`Ship after ${world.target} Zephyr`);

      // A party picked with `@` is stored as the link that names it, not as the characters of
      // one: a document is read far outside this dashboard - `dispatch read`, an export, the Go
      // renderer - and only the link carries the party's name there (R4). The earlier shape
      // wrote the markdown as text, so the stored document held `\[Zephyr bot]\(dispatch://…)`
      // and every reader saw the brackets.
      await page.keyboard.press("Control+End");
      await page.keyboard.press("Enter");
      await page.keyboard.type(`Ask @${QUERY}`);
      await expect.poll(() => pickerRows(list)).toEqual(DOOR_ROWS["@"]);
      await page.keyboard.press("Enter");
      const mention = `Ask [@${SESSION.title}](dispatch://agent/${SESSION.session_id})`;
      await expect
        .poll(async () => (await getArtifactText(world.spec)).markdown, { timeout: 30_000 })
        .toContain(mention);
      // And the other reader sees the party's name, with no bracket of the address it carries.
      await expect(documentEditor(other)).toContainText(`Ask @${SESSION.title}`);
      await expect(documentEditor(other)).not.toContainText("](dispatch://agent/");
      await other.close();
      // The editor draws no party list, so the stored text and the other reader are its claim.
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
      await expectRow(page, field, "inbox-thread-reply", "comment", () =>
        composerSend(page, "Reply", inboxPane(page)).click()
      );
      // The box clears its draft once the reply lands, and the thread stays in the Inbox until it
      // is dismissed. The message's row is selected only then, so no send of this box is still
      // out when the row it belongs to is left.
      await expect(field).toHaveValue("");
      await selectRow(page, replyRowId(world.message));
      const onMessage = inboxPane(page).getByRole("textbox", { name: "Reply" });
      await expect(onMessage).toBeVisible();
      await expectRow(page, onMessage, "inbox-thread-reply", "message-reply");
    },
  },
  // The new issue page's one box, at the foot of its outline, which a
  // reader gets once their `issue.page` is `outline` (`withIssuePage`). The line's name follows
  // what it writes, so it is reached by the attribute its form carries. It answers no ask
  // (`OutlineWriter.answer`), so it draws no answer field. An edit of the reader's own comment is
  // opened only by an Edit of that comment, which the page does not draw yet, so the list leaves
  // `comment-edit` uncovered until such an Edit is under the box.
  "issue-page-composer": {
    drive: async (page, world) => {
      await withIssuePage(page.context(), "alice");
      await page.goto(`/issues/${world.host}/conversation`);
      await expectIssuePageDrawn(page);
      const box = page.getByTestId("issue-composer");
      const field = box.locator("[data-issue-composer] textarea");
      await expect(field).toBeVisible();
      // With no target the line writes on the issue: a comment while Comment is pressed, as it
      // is at first, sent with the line's own Send, and a question once Question is.
      await walkBox(field, world);
      await expectRow(page, field, "issue-page-composer", "comment", () =>
        box.getByRole("button", { exact: true, name: CONTROL_LABELS.send }).click()
      );
      // The box stays at the foot after a send, and clears its draft as the comment lands.
      await expect(field).toHaveValue("");
      const question = box.locator('[data-composer-kind="ask"]');
      await question.click();
      await expect(question).toHaveAttribute("aria-pressed", "true");
      await expectRow(page, field, "issue-page-composer", "ask");
      // `r` on the reader's own message aims the line at a reply in that thread, which goes to
      // the thread's target. A target takes no kind, so Question left pressed makes no ask of it.
      await focusRow(page, world.message);
      await page.keyboard.press("r");
      await expect(field).toBeFocused();
      await expectRow(page, field, "issue-page-composer", "message-reply");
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
      await expectRow(page, field, "margin-comment-edit", "comment-edit");
    },
  },
  "margin-composer": {
    drive: async (page, world) => {
      await openSpec(page, world.host, ANCHOR);
      const comment = await marginComposer(page, "Comment");
      const body = comment.getByRole("textbox", { exact: true, name: "Comment" });
      await walkBox(body, world);
      await expectRow(page, body, "margin-composer", "comment", () =>
        composerSend(page, "Comment").click()
      );
      // A send closes the margin's composer once it lands, and the selection bar refuses a new
      // compose while the document's compose is still out; so the next kind is opened over the
      // anchor afresh, once this box is gone.
      await expect(body).toBeHidden();

      const suggestion = await marginComposer(page, "Suggest");
      const reason = suggestion.getByRole("textbox", { name: "Reason" });
      // A suggestion goes with its replacement or not at all, so its send writes one first. The
      // Reason box is the one that delivers, and the frame carries the reason's words alone.
      await expectRow(page, reason, "margin-composer", "suggestion", async () => {
        await suggestion
          .getByRole("textbox", { name: "Replacement" })
          .fill("The anchor paragraph, reworded.");
        await composerSend(page, "Reason").click();
      });
      // The suggestion's send closes the composer as the comment's did.
      await expect(reason).toBeHidden();

      const ask = await marginComposer(page, "Ask");
      const question = ask.getByRole("textbox", { name: "Question" });
      await expectRow(page, question, "margin-composer", "ask");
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
      await expectRow(page, field, "margin-thread-reply", "comment", () =>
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
      // The thread's own Reply, named exactly: the card's reply composer the thread opens with
      // has a `Cancel reply` control, which a substring match takes first, and which closes the
      // thread, leaving the conversation's composer at the foot of the page as the one `Comment`
      // box a page-wide read finds. Reply docks the thread's composer, this box, in the dialog.
      await thread.getByRole("button", { exact: true, name: "Reply" }).click();
      const field = thread.getByRole("textbox", { exact: true, name: "Comment" });
      await expect(field).toBeVisible();
      await walkBox(field, world);
      await expectRow(page, field, "phone-thread-composer", "comment", () =>
        composerSend(page, "Comment", thread).click()
      );
    },
  },
  // A priority belongs to no issue, so its box is on the priority's own page rather than the
  // world's host, and lists everyone who has signed in. The description is drawn in the documents'
  // editor (`PriorityDescription`), which hosts the picker as a document's body does, so the box
  // is driven by the keyboard as that body is, and its pick is read in the priority's stored
  // description. An unwritten description reads as the prompt above the empty editor.
  "priority-description": {
    drive: async (page, world) => {
      const priority = await createPriority({ owner: "alice", title: "Keep one build" });
      await page.goto(`/priorities/${priority.id}`);
      await expect(page.getByText("No description is written. Write one below.")).toBeVisible();
      const editor = page.getByRole("textbox", { exact: true, name: "Description" });
      const list = refPicker(page);
      /** Clears the line the caret is on, picker and all. */
      const clearLine = async () => {
        await page.keyboard.press("Escape");
        await page.keyboard.press("Shift+Home");
        await page.keyboard.press("Backspace");
        await expect(list).toHaveCount(0);
      };
      await editor.click();
      await keyboardOnly(editor);
      for (const door of ["[[", "@", "#"] as const) {
        await page.keyboard.type(`${door}${QUERY}`);
        await expect
          .poll(() => pickerRows(list), { message: `the ${door} door's rows` })
          .toEqual(DOOR_ROWS[door]);
        await clearLine();
      }
      // A priority's description is indexed by nothing, so a query nothing answers stays one
      // while the typing in it is stored.
      await page.keyboard.type(`[[${NO_MATCH}`);
      await expect(list.getByTestId("ref-picker-empty")).toHaveText(REF_PICKER_WORDS.empty);
      await clearLine();
      // The box writes on no issue, so the picker lists everyone who has signed in.
      await page.keyboard.type(`@${OFF_ISSUE_PERSON}`);
      await expect(
        list.getByRole("option", { name: new RegExp(`^${OFF_ISSUE_PERSON}$`) }),
        "a box that writes on no issue lists everyone signed in"
      ).toBeVisible();
      await clearLine();

      // The pick lands at the caret, written through the editor's own transaction, and is
      // written as the priority's description.
      await page.keyboard.type(" then deploy");
      await page.keyboard.press("Home");
      await page.keyboard.type(`Ship after #${QUERY}`);
      await expect.poll(() => pickerRows(list)).toEqual(DOOR_ROWS["#"]);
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
      // The editor draws no party list and its write delivers nothing, so the stored text is
      // its claim.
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
      await expectRow(page, field, "suggestion-replacement", "suggestion");
    },
  },
  // Threads on the new issue page (dispatch://INFRA-5704), which a reader gets once their
  // `issue.page` is `outline` (`withIssuePage`): the reader's own comment thread opened at its
  // address, where the box at its foot writes a reply to its root and Edit opens the comment's
  // words in the editor.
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
      await expectRow(page, field, "threads-comment-edit", "comment-edit");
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
      await expectRow(page, field, "threads-reply", "comment", () =>
        composerSend(page, "Reply", box).click()
      );
    },
  },
};

for (const box of coveredBoxes()) {
  // SLOW(>=2s): each row seeds the world - a project, two issues, a document, a live session and
  // the threads its box answers - loads the page its box is on, and opens the picker seven times,
  // each open its own read of the registry, the issue's people and the search route; a box whose
  // write delivers then sends once and waits for the fake listener's frame.
  test(`${box}: three doors over the same rows, the same words and a pick at the caret`, async ({
    browser,
  }) => {
    // Both directions at once: a covered box with no driver fails here, and a driver for a box
    // the list does not cover fails every row.
    expect(Object.keys(DRIVERS).sort(), "the suite's boxes and the list's covered boxes").toEqual(
      [...coveredBoxes()].sort()
    );
    const driver = DRIVERS[box];
    if (driver === undefined) throw new Error(`no driver for ${box}`);
    expect(rowsOfBox(box).length, `${box} has no covered row`).toBeGreaterThan(0);

    const world = await seedWritingBoxes();
    await driver.seed?.(world);
    const alice = await asUser(browser, "alice");
    startHolding();
    try {
      const page = await alice.newPage();
      await driver.drive(page, world);
    } finally {
      await alice.close();
    }
    // Every covered row of the box, a delivering one included, is one its driver held.
    expect(heldRows(), `${box}: the rows its driver held`).toEqual(
      rowsOfBox(box)
        .map((row) => `${box}/${row.write}`)
        .sort()
    );
  });
}
