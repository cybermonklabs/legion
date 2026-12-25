import { fixture } from "../web/src/__tests__/pmdoc-fixtures";
import { ASK_FORM_WORDS } from "../web/src/features/ask-body/ask-body-words";
import { blockedByControlName } from "../web/src/features/issue-page/details-names";
import { CONTROL_LABELS } from "../web/src/features/issue-page/page-words";
import { PROPERTY_LABELS } from "../web/src/features/issue-page/property-labels";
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
import { pastePicture } from "./sends";
import { sessionIds } from "./session-ids";

/**
 * The act of each row of `AWAITED_SAVE_ROWS`, by its id, on each page the row names. Every
 * locator is one an existing spec drives the same act with, or the component's own name for it;
 * each act's comment names where.
 */
export const AWAITED_ACTS: Readonly<Record<string, AwaitedAct>> = {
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

  "post-citing-item": {
    prepare: async ({ page, pageKind, tag }) => {
      const said = `Awaited save ${tag} cites`;
      const host = await awaitedIssue(tag);
      await loadIssue(page, pageKind, host.key);
      if (pageKind === "today") {
        const composer = page.getByRole("form", { name: "Comment composer" });
        const summaryRead = page.waitForResponse(
          (response) =>
            response.request().method() === "GET" &&
            new URL(response.url()).pathname === `/api/v1/issues/${PRIMARY_ISSUE}/summary` &&
            response.status() === 200
        );
        await composer.getByRole("textbox", { name: "Comment" }).fill(`${said} ${CITATION}.`);
        await summaryRead;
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

  "new-message-thread": {
    beforeRuns: async () => {
      await setLiveSessions([listedSession(sessionIds.planner, "Planner")]);
      return async () => {};
    },
    prepare: async ({ page, tag }) => {
      const said = `Awaited save ${tag} cites`;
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

  "new-version-or-rebuild": {
    prepare: async ({ page, tag }) => {
      const said = `Awaited save ${tag}`;
      const host = await awaitedIssue(tag, { spec: `${said}: a document to name a version of.\n` });
      await loadIssue(page, "today", host.key, "spec");
      await expect(documentEditor(page)).toContainText(said);
      await expect(connectedDot(page)).toHaveText("connected");
      const spec = primaryDocument(host);
      const newestBefore = Math.max(
        0,
        ...((await getArtifact(spec)).versions ?? []).map((version) => version.number)
      );
      const dialog = page.getByRole("dialog", { name: "Name this version" });
      const dialogGone = toHaveCount(byRole("dialog", { has: "Name this version" }), 0);
      return {
        after: async () => {
          await page.keyboard.press("Escape");
        },
        changedBySave: async () => {
          const written = ((await getArtifact(spec)).versions ?? [])
            .filter((version) => version.number > newestBefore)
            .sort((a, b) => a.number - b.number);
          expect(
            written[0],
            `the spec's first version after ${newestBefore} is not the one the timed Save named "${said}": the room settled the typed citation by itself before the Save, so the Save did not write what changed the count`
          ).toMatchObject({ named: true, summary: said });
        },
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

  "accept-suggestion": {
    prepare: async ({ page, pageKind, tag }) =>
      decideSuggestion(page, pageKind, tag, {
        today: "Accept suggestion",
        new: CONTROL_LABELS.accept,
      }),
  },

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

  "request-changes-approval": {
    prepare: async ({ page, pageKind, tag }) => {
      const host = await awaitedIssue(tag, {
        assignee: "alice",
        spec: `Awaited save ${tag}: the plan to review.\n`,
      });
      await requestApproval(primaryDocument(host), {}, ASKER);
      const pageClock =
        pageKind === "new"
          ? requestChangesClock(page, {
              id: primaryDocument(host),
              issue_key: host.key,
              project: host.project,
            })
          : undefined;
      await pageClock?.observe();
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
        ...(pageClock === undefined ? {} : { pageClock }),
        save: () => dialog.getByRole("button", { exact: true, name: "Request changes" }).click(),
        setup: NOTHING,
      };
    },
  },
};
