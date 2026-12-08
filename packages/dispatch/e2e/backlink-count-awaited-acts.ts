// The `AWAITED_ACTS` table of awaited-save drivers (`e2e/backlink-count-awaited.e2e.ts`), one
// entry per row id of `e2e/awaited-saves.ts`.

import { fixture } from "../web/src/__tests__/pmdoc-fixtures";
import { ASK_FORM_WORDS } from "../web/src/features/ask-body/ask-body-words";
import { blockedByControlName } from "../web/src/features/issue-page/details-names";
import { PROPERTY_LABELS } from "../web/src/features/issue-page/page-structure";
import { CONTROL_LABELS } from "../web/src/features/issue-page/page-words";
import { blockNodeId } from "../web/src/features/issue-page/statement-rules";
import { listedSession, setLiveSessions } from "./agents";
import {
  createAsk,
  createComment,
  editArtifact,
  getArtifact,
  markInsertSuggestion,
  requestApproval,
} from "./api";
import { requestChangesClock } from "./backlink-count-awaited-clock";
import {
  ASKER,
  type AwaitedAct,
  awaitedIssue,
  CITATION,
  COMMENT_CITATION,
  clearMargin,
  conversationTurn,
  decideSuggestion,
  detailsRowTarget,
  inRun,
  loadIssue,
  NEW_HEADER,
  NEW_PAGE,
  NOTHING,
  nodeRowTarget,
  OPENED_RECORD,
  primaryDocument,
  removeUpload,
  smallCorpusIssue,
  statusMoveAct,
  suggestionDecision,
  watchUpload,
} from "./backlink-count-awaited-helpers";
import { PRIMARY_ISSUE } from "./backlink-count-pages-helpers";
import { expect } from "./corpus-test";
import {
  byCss,
  byRole,
  byTestId,
  cssString,
  toBeHidden,
  toBeVisible,
  toContainText,
  toHaveCount,
  toHaveValue,
} from "./drawn-watch";
import {
  connectedDot,
  documentEditor,
  typeAtEnd,
  VERSIONS_LIST,
  VERSIONS_TRIGGER,
  versionsList,
} from "./editor";
import { barAction } from "./filters";
import { issueDetailsRow, openIssueDetails } from "./issue-details";
import { closeDetails, openDetails } from "./issue-page";
import { SELECTORS as NODE_SELECTORS, nodeRow, nodeRows } from "./issue-page-g";
import { detailsRow } from "./issue-page-h";
import { openPreset } from "./issue-page-i";
import { composerField, composerTarget } from "./issue-page-l";
import { focusedRowFacts } from "./issue-page-m";
import { expectHeaderDrawn, issueHeader } from "./issue-page-p";
import {
  CHOOSER,
  loadThreads,
  NEW_THREAD,
  NEW_THREAD_BOX,
  newThreadPanel,
  openedRecord,
  recordBox,
  SEND,
  SELECTORS as THREAD_SELECTORS,
  threadsList,
} from "./issue-page-threads";
import { navigateInApp, pastePicture } from "./sends";
import { sessionIds } from "./session-ids";

/**
 * The act of each row of `AWAITED_SAVE_ROWS`, by its id, on each page the row names. Every
 * locator is one an existing spec drives the same act with, or the component's own name for it;
 * each act's comment names where.
 */
export const AWAITED_ACTS: Readonly<Record<string, AwaitedAct>> = {
  // A child of the run's own takes the large issue as its parent: today's from its header's
  // Details (`issue.e2e.ts`'s parent rows, `IssueHeaderForms.tsx`), the new page's from Details'
  // Parent row (`issue-page-h.e2e.ts`'s "(9) TWO's parent", `IssueMargin.tsx`).
  "set-or-clear-parent": {
    prepare: async ({ page, pageKind, tag }) => {
      const child = await awaitedIssue(tag);
      await loadIssue(page, pageKind, child.key);
      const row =
        pageKind === "today"
          ? {
              box: issueDetailsRow(page, "parent").getByLabel("Parent", { exact: true }),
              drawnScope: byTestId("issue-details-parent", { within: byTestId("issue-header") }),
              open: "None, set parent issue",
              save: "Save parent",
              scope: issueDetailsRow(page, "parent"),
              where: "the header Details' Parent row",
            }
          : {
              box: detailsRow(page, PROPERTY_LABELS.parent).getByLabel(PROPERTY_LABELS.parent, {
                exact: true,
              }),
              drawnScope: detailsRowTarget(PROPERTY_LABELS.parent),
              open: CONTROL_LABELS.set_parent,
              save: CONTROL_LABELS.save_parent,
              scope: detailsRow(page, PROPERTY_LABELS.parent),
              where: "Details' Parent row",
            };
      if (pageKind === "today") await openIssueDetails(page);
      else await openDetails(page);
      await row.scope.getByRole("button", { exact: true, name: row.open }).click();
      await row.box.fill(PRIMARY_ISSUE);
      return {
        drawn: () =>
          expect(row.scope.getByRole("link", { exact: true, name: PRIMARY_ISSUE })).toBeVisible(),
        drawnWhen: {
          name: `the parent's link ${PRIMARY_ISSUE} shown in ${row.where}`,
          parts: [
            toBeVisible(byRole("link", { exact: PRIMARY_ISSUE }, { within: row.drawnScope })),
          ],
        },
        moves: { alone: true, arms: { children: 1 } },
        save: () => row.scope.getByRole("button", { exact: true, name: row.save }).click(),
        setup: NOTHING,
      };
    },
  },

  // An issue of the run's own waits on the large issue, from Details' Blocked by row
  // (`issue-page-h.e2e.ts`'s "(11) TWO's blockers", `BlockedByControl.tsx`).
  "save-blocked-by": {
    prepare: async ({ page, tag }) => {
      const waiter = await awaitedIssue(tag);
      await loadIssue(page, "new", waiter.key);
      await openDetails(page);
      const row = detailsRow(page, PROPERTY_LABELS.blocked_by);
      await row.getByRole("button", { name: blockedByControlName(waiter.key, 0) }).click();
      await row.getByLabel(`Issues ${waiter.key} waits on`, { exact: true }).fill(PRIMARY_ISSUE);
      return {
        drawn: () =>
          expect(row.getByRole("link", { exact: true, name: PRIMARY_ISSUE })).toBeVisible(),
        drawnWhen: {
          name: `the blocker's link ${PRIMARY_ISSUE} shown in Details' Blocked by row`,
          parts: [
            toBeVisible(
              byRole(
                "link",
                { exact: PRIMARY_ISSUE },
                { within: detailsRowTarget(PROPERTY_LABELS.blocked_by) }
              )
            ),
          ],
        },
        moves: { alone: true, arms: { blocked_issues: 1 } },
        save: () =>
          row.getByRole("button", { exact: true, name: CONTROL_LABELS.save_blocked_by }).click(),
        setup: NOTHING,
      };
    },
  },

  "status-move-unlinks-children": statusMoveAct(),

  // A comment citing the large issue, posted on an issue of the run's own: today's from the
  // Conversation's composer (`conversation.e2e.ts`'s sends, its `turn`), the new page's from the
  // box at the foot with Enter (`issue-page-l.ts`'s `sendFromComposer`, `issue-page-l.e2e.ts`'s
  // `expectLandedOn`). Not on the large issue's host, whose page draws the corpus's thousands of
  // citing items again after every send: the act times the save, which changes the large
  // issue's count wherever the citing comment stands.
  "post-citing-item": {
    prepare: async ({ page, pageKind, tag }) => {
      const said = `Awaited save ${tag} cites`;
      const host = await awaitedIssue(tag);
      await loadIssue(page, pageKind, host.key);
      if (pageKind === "today") {
        const composer = page.getByRole("form", { name: "Comment composer" });
        // The draft's pill reads the cited issue's summary 250 ms after the last keystroke
        // (`draft-pills.tsx`'s `useDraftPills`); without this wait that read can land in the act's
        // timed window on either server. The page is loaded afresh (`loadIssue`), so nothing on
        // it has read that summary before the fill.
        const summaryRead = page.waitForResponse(
          (response) =>
            response.request().method() === "GET" &&
            new URL(response.url()).pathname === `/api/v1/issues/${PRIMARY_ISSUE}/summary` &&
            response.status() === 200
        );
        await composer.getByRole("textbox", { name: "Comment" }).fill(`${said} ${CITATION}.`);
        await summaryRead;
        // The pill drawn from that summary, named as the stored record names the reference
        // (`RefLink`): the cited issue's key, then its status's words and its title
        // (`<key>, <status>, <title>`), or its key and title where it draws no status.
        await expect(
          composer
            .getByRole("region", { exact: true, name: "References" })
            .getByRole("link", { name: new RegExp(`^${PRIMARY_ISSUE}[, ]`) })
        ).toBeVisible();
        return {
          drawn: () => expect(conversationTurn(page, said)).toBeVisible(),
          drawnWhen: {
            name: `the comment's turn "${said}" shown in the Conversation`,
            parts: [
              toBeVisible(
                byCss(":scope > li", {
                  text: { has: said },
                  within: byRole("list", { has: "Conversation turns" }),
                })
              ),
            ],
          },
          moves: COMMENT_CITATION,
          save: () => composer.getByRole("button", { exact: true, name: "Send" }).click(),
          setup: NOTHING,
        };
      }
      const field = composerField(page);
      await field.click();
      await field.fill(`${said} ${CITATION}.`);
      return {
        drawn: () => expect(nodeRows(page).filter({ hasText: said }).first()).toBeVisible(),
        drawnWhen: {
          name: `the comment's row "${said}" shown in the outline`,
          parts: [
            toBeVisible(
              byCss(NODE_SELECTORS.nodeRow, { first: true, text: { has: said }, within: NEW_PAGE })
            ),
          ],
        },
        moves: COMMENT_CITATION,
        save: () => field.press("Enter"),
        setup: NOTHING,
      };
    },
  },

  // The reader's own comment on an issue of the run's own, citing nothing, edited to cite the
  // large issue: today's from its Conversation card (`mention-reference.e2e.ts`'s
  // `expandedComment` and `edit`), the new page's from Details' facts of its row, whose Edit aims
  // the box at the foot (`issue-page-m.ts`'s `focusedRowFacts`, `FocusedNodeFacts.tsx`'s Edit).
  // Not on the large issue's host, for the reason the post gives.
  "edit-comment-citation": {
    prepare: async ({ page, pageKind, tag }) => {
      const said = `Awaited save ${tag}`;
      const host = await awaitedIssue(tag);
      const comment = await createComment(host.key, { body: `${said} cites nothing yet.` });
      const edited = `${said} now cites ${CITATION}.`;
      await loadIssue(page, pageKind, host.key);
      if (pageKind === "today") {
        const cardCss = `[data-turn=${cssString(`comment:${comment.id}`)}]`;
        const card = page.locator(cardCss);
        const cardTarget = byCss(cardCss);
        await card.getByRole("button", { name: "Expand thread" }).click();
        await card.getByRole("button", { exact: true, name: "Edit" }).click();
        const field = card.getByRole("textbox", { name: "Edit comment" });
        await field.fill(edited);
        return {
          // At 390 px the page can draw two turns of the one comment after the save, so `.first()`
          // avoids a strict-mode refusal; the edited words drawn in one of them is the saved
          // result.
          drawn: async () => {
            await expect(field).toHaveCount(0);
            await expect(card.filter({ hasText: `${said} now cites` }).first()).toBeVisible();
          },
          drawnWhen: {
            name: `the comment's card closed its edit box and shows "${said} now cites"`,
            parts: [
              toHaveCount(byRole("textbox", { has: "Edit comment" }, { within: cardTarget }), 0),
              toBeVisible({ ...cardTarget, first: true, text: { has: `${said} now cites` } }),
            ],
          },
          moves: COMMENT_CITATION,
          save: () => card.getByRole("button", { exact: true, name: "Save" }).click(),
          setup: NOTHING,
        };
      }
      const facts = await focusedRowFacts(page, comment.id);
      await facts.getByRole("button", { exact: true, name: CONTROL_LABELS.edit }).click();
      await expect(composerTarget(page), "Edit aimed the box at the foot at nothing").toBeVisible();
      // Details is a sheet over the box at 390 px; closing it leaves the box aimed at the edit.
      await closeDetails(page);
      const field = composerField(page);
      await expect(field).toHaveValue(`${said} cites nothing yet.`);
      await field.fill(edited);
      return {
        drawn: () => expect(nodeRow(page, comment.id).first()).toContainText(`${said} now cites`),
        drawnWhen: {
          name: `the comment's row holds "${said} now cites"`,
          parts: [
            toContainText({ ...nodeRowTarget(comment.id), first: true }, `${said} now cites`),
          ],
        },
        moves: COMMENT_CITATION,
        save: () => field.press("Enter"),
        setup: NOTHING,
      };
    },
  },

  // A new thread on an issue of the run's own whose first message cites the large issue, sent to
  // an agent the thread's chooser lists, from Threads' New thread (`issue-page-threads.e2e.ts`'s
  // New thread rows, `issue-page-threads.ts`'s `newThreadPanel` and `openedRecord`,
  // `threads/MessageBox.tsx`).
  "new-message-thread": {
    beforeRuns: async () => {
      await setLiveSessions([listedSession(sessionIds.planner, "Planner")]);
      return async () => {};
    },
    prepare: async ({ page, tag }) => {
      const said = `Awaited save ${tag} cites`;
      // On an issue of the run's own, for the reason the post gives.
      const host = await awaitedIssue(tag);
      await loadThreads(page, host.key);
      await threadsList(page).getByRole("button", { exact: true, name: NEW_THREAD }).click();
      const panel = newThreadPanel(page);
      const party = panel
        .getByRole("listbox", { exact: true, name: CHOOSER })
        .locator(`[data-thread-party="session:${sessionIds.planner}"]`);
      await party.click();
      await expect(party).toHaveAttribute("aria-selected", "true");
      await panel
        .getByRole("textbox", { exact: true, name: NEW_THREAD_BOX })
        .fill(`${said} ${CITATION}.`);
      const send = panel.getByRole("button", { exact: true, name: SEND });
      await expect(send).toBeEnabled();
      return {
        drawn: () => expect(openedRecord(page)).toContainText(said),
        drawnWhen: {
          name: `the opened record holds "${said}"`,
          parts: [toContainText(OPENED_RECORD, said)],
        },
        moves: { alone: true, arms: { mentions: 1, message_block_links: 1 } },
        save: () => send.click(),
        setup: NOTHING,
      };
    },
  },

  // An agent's question on an issue of the run's own, which waits on its assignee, answered with
  // words that cite the large issue: today's from its Conversation turn (`answers.e2e.ts`'s turn,
  // `pictures.e2e.ts`'s "Your answer" and Answer), the new page's from the question's record in
  // Threads, which draws the ask's body (`issue-page-threads.e2e.ts`'s open ask answered in its
  // ask body, `ThreadRecord.tsx`'s `DashboardAskBody`): the new page's row Answer only marks the
  // question, and its line at the foot answers no ask (`outline-writer.tsx`'s `answer`). An
  // ask's own references are its question's, so the answer is one more link of its parts alone.
  "answer-decline-clarify-ask": {
    prepare: async ({ page, pageKind, tag }) => {
      const host = await awaitedIssue(tag, { assignee: "alice" });
      const ask = await createAsk(
        host.key,
        { question: `Awaited save ${tag}: which way does it go?` },
        ASKER
      );
      const said = `Awaited save ${tag} answers with`;
      if (pageKind === "today") {
        await loadIssue(page, "today", host.key);
        const turnCss = `[data-turn=${cssString(`ask:${ask.id}`)}]`;
        const turn = page.locator(turnCss);
        const turnTarget = byCss(turnCss);
        await turn.getByLabel(ASK_FORM_WORDS.your_answer).fill(`${said} ${CITATION}.`);
        return {
          drawn: async () => {
            await expect(turn).toContainText("Answered by alice");
            await expect(turn).toContainText(said);
          },
          drawnWhen: {
            name: `the question's turn holds "Answered by alice" and "${said}"`,
            parts: [
              toContainText(turnTarget, "Answered by alice"),
              toContainText(turnTarget, said),
            ],
          },
          moves: { alone: true, arms: { ask_block_links: 1 } },
          save: () =>
            turn.getByRole("button", { exact: true, name: ASK_FORM_WORDS.answer }).click(),
          setup: NOTHING,
        };
      }
      await loadThreads(page, host.key, ask.id);
      const body = openedRecord(page).locator("[data-ask-body]");
      await body.locator("[data-ask-answer]").fill(`${said} ${CITATION}.`);
      return {
        // The settled ask's record draws its answer and a reply box at its foot.
        drawn: async () => {
          await expect(openedRecord(page)).toContainText(said);
          await expect(recordBox(page, "foot")).toHaveCount(1);
        },
        drawnWhen: {
          name: `the opened record holds "${said}" and one reply box at its foot`,
          parts: [
            toContainText(OPENED_RECORD, said),
            toHaveCount(
              byCss(`${THREAD_SELECTORS.box}[data-thread-box="foot"]`, { within: OPENED_RECORD }),
              1
            ),
          ],
        },
        moves: { alone: true, arms: { ask_block_links: 1 } },
        save: () => body.getByRole("button", { exact: true, name: ASK_FORM_WORDS.answer }).click(),
        setup: NOTHING,
      };
    },
  },

  // A picture pasted into the draft of the large issue's own box, which uploads it to the issue
  // and writes its reference into the draft: today's Conversation composer, the new page's box
  // at the foot (`pictures.e2e.ts`'s paste rows, `sends.ts`'s `pastePicture`,
  // `ArtifactUpload.tsx`). The draft is emptied after the act, so no kept draft holds it, and the
  // picture the paste uploaded is removed (`removeUpload`), which takes the large issue's
  // artifacts and versions back down by the one each that the act moved.
  "paste-or-drop-file": {
    prepare: async (run) => {
      const { page, pageKind, tag } = run;
      await loadIssue(page, pageKind, PRIMARY_ISSUE);
      const field =
        pageKind === "today"
          ? page
              .getByRole("form", { name: "Comment composer" })
              .getByRole("textbox", { name: "Comment" })
          : composerField(page);
      // `field`, as the page's drawn watch reads it (`issue-page-l.ts`'s `composerField` on the
      // new page).
      const fieldTarget =
        pageKind === "today"
          ? byRole(
              "textbox",
              { has: "Comment" },
              { within: byRole("form", { has: "Comment composer" }) }
            )
          : byCss("textarea", { visible: true, within: byTestId("issue-composer") });
      await field.click();
      await field.fill("");
      const name = `awaited-${tag}.png`;
      const reference = new RegExp(
        `^!\\[${name.replaceAll(".", "\\.")}\\]\\(dispatch://${PRIMARY_ISSUE}/artifact/[^)]+\\)$`
      );
      const uploaded = watchUpload(page, PRIMARY_ISSUE);
      return {
        after: async () => {
          await field.fill("");
          await removeUpload(run, await uploaded());
        },
        afterMoves: { alone: true, arms: { issue_artifacts: -1, issue_versions: -1 } },
        drawn: () => expect(field).toHaveValue(reference),
        drawnWhen: {
          name: `the ${pageKind === "today" ? "Comment composer's" : "box at the foot's"} field holds the reference of ${name}`,
          parts: [toHaveValue(fieldTarget, reference)],
        },
        moves: { alone: true, arms: { issue_artifacts: 1, issue_versions: 1 } },
        save: () => pastePicture(field, name),
        setup: NOTHING,
      };
    },
  },

  // A document uploaded on a small corpus issue's Artifacts tab, whose count its documents arm
  // holds: the picked file, the corpus document `awaited-save-upload.md` (`inRun`), is staged,
  // and its Upload stores it (`artifacts.e2e.ts`'s "Upload artifact", `confirmUpload` and its
  // `artifact-<slug>` row, with the margin cleared off it). The document the upload stored is
  // removed after the act, and the tab draws its row gone (`removeUpload`); the large issue's
  // arms move with neither.
  "new-document-or-upload": {
    prepare: async (run) => {
      const { page, phone, tag } = run;
      const target = await smallCorpusIssue();
      await loadIssue(page, "today", target, "artifacts");
      await clearMargin(page, phone);
      const name = `awaited-${tag}.md`;
      await page.getByLabel("Upload artifact").setInputFiles({
        buffer: Buffer.from(inRun(fixture("awaited-save-upload").markdown, tag)),
        mimeType: "text/markdown",
        name,
      });
      const upload = page.getByRole("button", { exact: true, name: "Upload" });
      await expect(upload).toBeVisible();
      const uploaded = watchUpload(page, target);
      const rowTestId = `artifact-${name.replace(".", "-")}`;
      return {
        after: async () => {
          const stored = await uploaded();
          await removeUpload(run, stored, page.getByTestId(`artifact-${stored.slug}`));
        },
        afterMoves: NOTHING,
        drawn: () => expect(page.getByTestId(rowTestId)).toContainText(name),
        drawnWhen: {
          name: `the uploaded document's row holds ${name}`,
          parts: [toContainText(byTestId(rowTestId), name)],
        },
        moves: NOTHING,
        save: () => upload.click(),
        setup: NOTHING,
        target,
      };
    },
  },

  // A document the run makes on a small corpus issue's Artifacts tab and removes from its row
  // there while it holds nothing, which is when Dispatch removes one (`document-way-back.e2e.ts`'s
  // `createDocument` and its row's Remove, `DocumentWayBack.tsx`).
  "remove-document-or-file": {
    prepare: async ({ page, phone, tag }) => {
      const target = await smallCorpusIssue();
      const documents = `/issues/${target}/artifacts`;
      await loadIssue(page, "today", target, "artifacts");
      await clearMargin(page, phone);
      // New document lives in the Artifacts tab's control bar, behind its **More** menu below
      // 640 px (`filters.ts`'s `barAction`, as `create-document.e2e.ts` presses it).
      await (await barAction(page, "New document")).click();
      const form = page.getByRole("form", { name: "New document" });
      await form.getByRole("textbox", { name: "Title" }).fill(`Awaited save ${tag}`);
      await form.getByRole("button", { name: "Create" }).click();
      await expect(page).toHaveURL(new RegExp(`${documents}/[^/?#]+$`));
      await expect(documentEditor(page)).toBeAttached();
      const slug = new URL(page.url()).pathname.split("/").at(-1) ?? "";
      await navigateInApp(page, documents);
      await clearMargin(page, phone);
      const row = page.getByTestId(`artifact-${slug}`);
      const remove = row.getByRole("button", { exact: true, name: "Remove" });
      await expect(remove).toBeVisible();
      return {
        drawn: () => expect(row).toHaveCount(0),
        drawnWhen: {
          name: `the document's row artifact-${slug} gone from the Artifacts tab`,
          parts: [toHaveCount(byTestId(`artifact-${slug}`), 0)],
        },
        moves: NOTHING,
        save: () => remove.click(),
        setup: NOTHING,
        target,
      };
    },
  },

  // A version named of a document whose live text holds a citation of the large issue that no
  // version holds yet, from the document's Name version (`doc.e2e.ts`'s "Name this version"
  // dialog and its Version list, `ProofDocument.tsx`'s `nameVersion`). Naming the version
  // settles the typed text into blocks that cite the issue. The room also settles typed text by
  // itself once its last update is a settle delay old, 250 ms in this harness
  // (`DISPATCH_TEST_SETTLE_DELAY`, `e2e/run-server.sh`, in place of `docs.DefaultSettle`'s 2 s),
  // so the citation is typed in `ready`, after the count is read and after every untimed wait of
  // the run, and the dialog is filled at once after it; a run in which the room settled the
  // citation before the timed Save fails (`changedBySave`), since its Save did not write what
  // changed the count. The Version list is the shared single pick (`SpecToolbar.tsx`'s
  // `MultiSelect`), whose closed trigger shows the version on screen and not the list: the named
  // version is read in the open list, as `doc.e2e.ts` reads it (`openVersions`), on both servers
  // alike. The page's own watch opens that list, by the control `openVersions` presses, at the
  // first frame where the dialog is gone (`DrawnWhen.opens`), so that press stands inside the
  // timed span on both servers alike, and no poll from Node of the dialog comes before it.
  "new-version-or-rebuild": {
    prepare: async ({ page, tag }) => {
      const said = `Awaited save ${tag}`;
      const host = await awaitedIssue(tag, { spec: `${said}: a document to name a version of.\n` });
      await loadIssue(page, "today", host.key, "spec");
      await expect(documentEditor(page)).toContainText(said);
      await expect(connectedDot(page)).toHaveText("connected");
      const spec = primaryDocument(host);
      // The spec's newest version before `ready` types the citation.
      const newestBefore = Math.max(
        0,
        ...((await getArtifact(spec)).versions ?? []).map((version) => version.number)
      );
      const dialog = page.getByRole("dialog", { name: "Name this version" });
      const dialogGone = toHaveCount(byRole("dialog", { has: "Name this version" }), 0);
      return {
        // The list opened to read the named version closes before the next run loads its page.
        after: async () => {
          await page.keyboard.press("Escape");
        },
        // The first version written since the citation was typed is the one the timed Save
        // named: a settlement the room ran by itself before it would be an earlier one, unnamed.
        changedBySave: async () => {
          const written = ((await getArtifact(spec)).versions ?? [])
            .filter((version) => version.number > newestBefore)
            .sort((a, b) => a.number - b.number);
          expect(
            written[0],
            `the spec's first version after ${newestBefore} is not the one the timed Save named "${said}": the room settled the typed citation by itself before the Save, so the Save did not write what changed the count`
          ).toMatchObject({ named: true, summary: said });
        },
        // The watch opened the list, so its expects read the open list rather than press its
        // control again, which would close it.
        drawn: async () => {
          await expect(dialog).toHaveCount(0);
          await expect(versionsList(page)).toContainText(said);
        },
        drawnWhen: {
          name: `the Name this version dialog gone, and the Version list lists "${said}"`,
          opens: {
            press: byRole("button", { pattern: VERSIONS_TRIGGER.source }),
            when: [dialogGone],
          },
          parts: [dialogGone, toContainText(byRole("listbox", { has: VERSIONS_LIST }), said)],
        },
        moves: { alone: false, arms: {} },
        ready: async () => {
          await typeAtEnd(page, `Cites ${CITATION}.`);
          await page.getByRole("button", { name: "Name version" }).click();
          await dialog.getByLabel("What changed?").fill(said);
        },
        save: () => dialog.getByRole("button", { name: "Save" }).click(),
        setup: NOTHING,
      };
    },
  },

  // A suggestion on an issue of the run's own whose replacement cites the large issue, accepted:
  // today's from its Conversation card (`threads.e2e.ts`'s "Accept suggestion" and the card it
  // leaves decided, `ThreadCard.tsx`), the new page's from Details' facts of its row
  // (`issue-page-m.ts`'s `focusedRowFacts`, `FocusedNodeFacts.tsx`'s Accept). An accept writes
  // the document's blocks, whose rows the settlement shapes, so the act names none of them.
  "accept-suggestion": {
    prepare: async ({ page, pageKind, tag }) =>
      decideSuggestion(page, pageKind, tag, {
        today: "Accept suggestion",
        new: CONTROL_LABELS.accept,
      }),
  },

  // An insert suggestion on an issue of the run's own whose words cite the large issue, rejected:
  // today's from its Conversation card (`margin.e2e.ts`'s "Reject suggestion", `ThreadCard.tsx`),
  // the new page's from Details' facts of its row (`issue-page-m.ts`'s `focusedRowFacts`,
  // `FocusedNodeFacts.tsx`'s Reject). Only an insert's reject takes its words, and their link,
  // out of the document (`docs/marks.go`'s `applySuggestion`, `docs/reject.go`'s
  // `rejectedInsert`); a replace's leaves the document as it was. The page writes no insert, which
  // only an editor in suggestion mode writes around the words it typed, so the spec holds the
  // words and the test hook marks them as one (`api.ts`'s `markInsertSuggestion`). Making the
  // issue cites the large issue from its spec, and the reject's settlement moves the rows the
  // spec's blocks carry, so neither step names an arm.
  "reject-suggestion": {
    prepare: async ({ page, pageKind, tag }) => {
      const words = `these words cite ${CITATION}`;
      const host = await awaitedIssue(tag, { spec: `Awaited save ${tag}: ${words}.\n` });
      const markId = `insert-${tag}`;
      await markInsertSuggestion(primaryDocument(host), markId, words);
      const suggestion = await createComment(host.key, {
        anchor: { artifact: "spec", mark_id: markId },
        body: `Awaited save ${tag} suggests a citation.`,
        suggestion: { replace_with: words },
      });
      const prepared = await suggestionDecision(page, pageKind, host.key, suggestion.id, {
        today: "Reject suggestion",
        new: CONTROL_LABELS.reject,
      });
      return { ...prepared, setup: { alone: false, arms: {} } };
    },
  },

  // A decision of an issue of the run's own, changed by a comment that cites the large issue.
  // The decision is a `decision` block in the `## Decisions` part of the issue's spec, which an
  // agent writes over the agent bearer, as `decision-records.e2e.ts`'s `decisionsPart` does; the
  // spec's statement and that part are the corpus document `awaited-save-decision.md`, split where
  // the part opens and each written into the run (`inRun`). Its `decided_by` names a session, so
  // the server's decisions read answers it waiting for review, and its `shaped` names the spec's
  // one statement, which its words name too, so the new page's review list holds it as well
  // (`decision-review.ts`'s `inReviewList`). Alice, the issue's assignee, reads both pages.
  // Today's act is the Decisions tab's Change
  // (`decision-records.e2e.ts`'s "Waiting for your review", `Change <decision>` form and Send
  // change), the new page's the Change on the decision's row in the Decisions view, whose node is
  // the spec's block (`blockNodeId`; `issue-page-q.e2e.ts`'s `data-row-action="change"`, "Your
  // change" and Send change, `DecisionActions.tsx`'s `ChangeComposer`). The saved result is the
  // change drawn: today's form closed, the new row asking for its change with no Keep and no
  // Change left.
  "change-decision-by-comment": {
    prepare: async ({ page, pageKind, tag }) => {
      const heading = `Awaited save ${tag}`;
      const shape = fixture("awaited-save-decision").markdown;
      const decisionsAt = shape.indexOf("\n## Decisions\n");
      if (decisionsAt === -1) {
        throw new Error("setup: awaited-save-decision.md holds no ## Decisions part");
      }
      const host = await awaitedIssue(tag, {
        assignee: "alice",
        spec: inRun(shape.slice(0, decisionsAt), tag),
      });
      const spec = primaryDocument(host);
      // The corpus document's decision block.
      const decisionBlock = "d1";
      await editArtifact(
        spec,
        {
          ops: [
            {
              after: "end",
              markdown: inRun(shape.slice(decisionsAt + 1), tag, host.key),
              op: "insert",
            },
          ],
        },
        { as: "agent" }
      );
      const words = `${heading} asks for a change that cites ${CITATION}.`;
      if (pageKind === "today") {
        await loadIssue(page, "today", host.key, "decisions");
        await page
          .getByRole("region", { name: "Waiting for your review" })
          .getByRole("button", { exact: true, name: "Change" })
          .click();
        const composer = page.getByRole("form", { name: `Change ${heading}` });
        await composer.getByRole("textbox").fill(words);
        return {
          drawn: () => expect(composer).toBeHidden(),
          drawnWhen: {
            name: `the form Change ${heading} hidden`,
            parts: [toBeHidden(byRole("form", { has: `Change ${heading}` }))],
          },
          moves: COMMENT_CITATION,
          save: () => composer.getByRole("button", { name: "Send change" }).click(),
          setup: NOTHING,
        };
      }
      const decision = blockNodeId((await getArtifact(spec)).slug, decisionBlock);
      await openPreset(page, host.key, "decisions");
      const row = nodeRow(page, decision).first();
      await row.locator('button[data-row-action="change"]').click();
      await row.getByLabel(CONTROL_LABELS.your_change).fill(words);
      return {
        drawn: () => expect(row.locator("button[data-row-action]")).toHaveCount(0),
        drawnWhen: {
          name: "the decision's row offers no Keep and no Change",
          parts: [
            toHaveCount(
              byCss("button[data-row-action]", {
                within: { ...nodeRowTarget(decision), first: true },
              }),
              0
            ),
          ],
        },
        moves: COMMENT_CITATION,
        save: () =>
          row.getByRole("button", { exact: true, name: CONTROL_LABELS.send_change }).click(),
        setup: NOTHING,
      };
    },
  },

  // An agent's approval request of the spec of an issue of the run's own, which waits on its
  // assignee, sent back from the header's Request changes with a reason that cites the large
  // issue: today's header (`approval.e2e.ts`'s header rows), the new page's (`issue-page-p.e2e.ts`'s
  // Request changes and its "Changes requested", `ApprovalChip.tsx`). The review answers the
  // request's ask with the reason, which is one more link of the ask's parts. On the new page the
  // dialog closes only once the reads the review makes stale have landed, so the page's own clock
  // holds it there to three limits too (`requestChangesClock`).
  "request-changes-approval": {
    prepare: async ({ page, pageKind, tag }) => {
      const host = await awaitedIssue(tag, {
        assignee: "alice",
        spec: `Awaited save ${tag}: the plan to review.\n`,
      });
      await requestApproval(primaryDocument(host), {}, ASKER);
      await loadIssue(page, pageKind, host.key);
      const header = pageKind === "today" ? page.getByTestId("issue-header") : issueHeader(page);
      const headerTarget = pageKind === "today" ? byTestId("issue-header") : NEW_HEADER;
      if (pageKind === "new") await expectHeaderDrawn(page);
      await header.getByRole("button", { exact: true, name: "Request changes" }).click();
      const dialog = page.getByRole("dialog", { name: "Request changes" });
      await dialog.getByLabel("Reason").fill(`Awaited save ${tag} needs ${CITATION} first.`);
      return {
        drawn: async () => {
          await expect(dialog).toHaveCount(0);
          await expect(header.getByRole("button", { name: "Changes requested" })).toBeVisible();
        },
        drawnWhen: {
          name: "the Request changes dialog gone, and Changes requested shown in the header",
          parts: [
            toHaveCount(byRole("dialog", { has: "Request changes" }), 0),
            toBeVisible(byRole("button", { has: "Changes requested" }, { within: headerTarget })),
          ],
        },
        moves: { alone: true, arms: { ask_block_links: 1 } },
        ...(pageKind === "new" ? { pageClock: requestChangesClock(page) } : {}),
        save: () => dialog.getByRole("button", { exact: true, name: "Request changes" }).click(),
        setup: NOTHING,
      };
    },
  },
};
