import { DISPATCH_READING_SURFACES, type DispatchReadingSurface } from "@legion/contracts";

import { agentRow, setLiveSessions } from "./agents";
import {
  answerAsk,
  createArtifactComment,
  createAsk,
  createBroadcast,
  createComment,
  createHandoff,
  createIssue,
  createIssueArtifact,
  createMessage,
  createPriority,
  createProject,
  createProjectDocument,
  editArtifact,
  editAsk,
  publishAgentStreamFrame,
  replyToMessageDelivery,
  requestApproval,
  resolveAsk,
  reviewArtifact,
  withOpenedAsk,
} from "./api";
import { connectedDot, documentEditor, openSpec, setSheet } from "./editor";
import { askCard, inboxPane, inboxRow, selectRow } from "./inbox-pane";
import { asSession, replyRowId } from "./inbox-threads";
import { openIssueDetails } from "./issue-details";
import { blockNode, focusRow, nodeRow, openIssue, READER, rowWords } from "./issue-page-g";
import { daemonOf, historyItem } from "./issue-page-m";
import { withIssuePage } from "./issue-page-option";
import { frontLiveView } from "./live-views";
import {
  conversationTurn,
  openMarginThread,
  referenceSession,
  SESSION_ID,
  SESSION_TITLE,
} from "./reference-surfaces";
import { type Browser, type BrowserContext, expect, type Locator, type Page, test } from "./test";
import { asUser } from "./users";

const PROJECT = "CORE";
const ANCHOR = "The table records the release checks.";
const STATEMENT = "table-layout";
const TABLE_NOTE = "table-note";
const DECISION = "Store the release checks";
const QUESTION = "Which checks should run first?";
const AGENT = asSession(referenceSession);
const BACKLINK_DESKTOP_WIDTH = 800;
export const POST_TABLE = "div.dispatch-markdown table";

type OpenPlace = () => Promise<Locator>;

type PostPlaceGroup = "agents" | "conversation" | "documents" | "inbox";
export type TablePlaceGroup = "control-posts" | "editors" | PostPlaceGroup;

/** The six post places Verification k-places names, in its order: a comment in the margin,
 *  a reply in the reading pane of the Inbox, an ask's card, a message in the Conversation tab,
 *  a handoff in the Conversation tab, and an agent's turn in the live view. */
export const CONTROL_POST_SURFACES: readonly DispatchReadingSurface[] = [
  "margin-comment-body",
  "inbox-thread-turn",
  "ask-card-question",
  "conversation-message",
  "conversation-handoff-body",
  "agent-turn-text",
];

interface PostPlace {
  group: PostPlaceGroup;
  open: OpenPlace;
}

function postPlaces(group: PostPlaceGroup) {
  return (open: OpenPlace): PostPlace => ({ group, open });
}

const agents = postPlaces("agents");
const turns = postPlaces("conversation");
const documents = postPlaces("documents");
const inbox = postPlaces("inbox");

/** Every other rendered record in the registry shows inline text, not block tables. Keep the
 * reason beside each ID: an unclassified registry addition must fail the browser row. */
const noBlockTable: Partial<Record<DispatchReadingSurface, string>> = {
  "answers-chosen-options": "Inline MarkdownBody in option pills",
  "answers-reply": "PostPreview",
  "answers-subject": "MarkdownPreview",
  "ask-option-text": "Inline MarkdownBody for both label and description",
  "body-reference-cards": "Only a body of references alone is the registered surface",
  "dispatch-reference-card": "MarkdownPreview under the card's title",
  "earlier-chosen-option": "Inline MarkdownBody in completion and activity",
  "event-line": "MarkdownPreview or inline MarkdownBody in SentenceParts",
  "inbox-ask-row": "MarkdownPreview",
  "inbox-thread-title": "MarkdownPreview inside the row's owner link",
  "margin-thread-preview": "PostPreview of a closed thread",
  "my-reply-subject": "MarkdownPreview",
  "person-node-title": "A first line drawn by MarkdownPreview",
  "reference-hover-card": "MarkdownPreview inside the card's link",
  "reference-hover-card-ask": "MarkdownPreview of the question",
  "reply-quote": "PostPreview of the quoted line",
  "search-ask-chosen-options": "Inline MarkdownBody inside the hit's status",
  "search-ask-status": "MarkdownPreview of the answer",
  "search-result": "MarkdownPreview of the result snippet",
  "session-switch-answer": "Inline MarkdownBody inside the header",
};

/** Seed one small issue and use the same locators and actions as the reading drivers. The
 * outline gets its own signed-in context so its page preference cannot change the legacy
 * Conversation, Decisions, and margin routes used by the other surfaces. */
export async function visitTablePlaces(
  browser: Browser,
  page: Page,
  project: string,
  group: TablePlaceGroup,
  tableMarkdown: (lastCell?: string) => string,
  visit: (place: string, table: Locator) => Promise<void>
): Promise<void> {
  const markdown = tableMarkdown();
  await createProject({ key: PROJECT, name: "Core" });
  await setLiveSessions([referenceSession]);
  const host = await createIssue({
    project: PROJECT,
    spec: [
      ANCHOR,
      "",
      `:::requirement{#${STATEMENT}}`,
      "The release keeps its checks.",
      ":::",
      "",
      ':::callout{#summary kind="note"}',
      "Checks for the release.",
      ":::",
      "",
      `:::callout{#${TABLE_NOTE} kind="note"}`,
      "The table lists each check.",
      "",
      markdown,
      ":::",
      "",
    ].join("\n"),
    title: "Release table places",
  });
  const spec = { id: host.primary_artifact_id, slug: "spec" };
  const key = host.key;
  const conversation = `/issues/${key}/conversation`;
  const conversationMessage = (id: string) =>
    page
      .getByRole("list", { name: "Conversation turns" })
      .locator(conversationTurn(page, "message", id));
  let outline: BrowserContext | undefined;
  let outlinePage: Page | undefined;
  const getOutlinePage = async () => {
    if (outlinePage === undefined) {
      outline = await asUser(browser, READER, { viewport: page.viewportSize() });
      await withIssuePage(outline, READER);
      outlinePage = await outline.newPage();
    }
    return outlinePage;
  };
  try {
    const ask = (question = QUESTION) => createAsk(key, { question }, AGENT);
    const answer = (id: string, text: string) =>
      answerAsk(id, { expected_edited_at: null, selected: [], text });
    const openAsk = async (id: string) => {
      await page.goto("/");
      return askCard(page, id);
    };
    // A later write by the session gives Alice a Reply row for the closed ask.
    const openAskRecord = async (id: string) => {
      await createComment(key, { ask_id: id, body: "The checks are ready." }, AGENT);
      await page.goto("/");
      await selectRow(page, replyRowId(id));
      return inboxPane(page).getByTestId(`ask-${id}`);
    };
    const targetedMessage = (body: string, delivery: "aside" | "steer") =>
      createMessage(key, { body, delivery, target: `session:${SESSION_ID}` });
    const openAgentRow = async () => {
      await page.goto("/agents");
      const row = agentRow(page, SESSION_ID);
      const toggle = row.locator("[data-agent-toggle]");
      await toggle.click();
      await expect(toggle).toHaveAttribute("aria-expanded", "true");
      return row;
    };
    // Pin is visible on hover in a Conversation turn. On the phone the Pinned tab lives
    // in the review sheet, not beside the page.
    const openPinned = async (target: Locator) => {
      await target.hover();
      await target.getByRole("button", { name: "Pin" }).click();
      await expect(target.getByRole("button", { name: "Unpin" })).toHaveAttribute(
        "aria-pressed",
        "true"
      );
      await setSheet(page, project, true);
      const margin = page.getByTestId("margin-sheet");
      await margin.getByRole("tab", { name: "Pinned" }).click();
      return margin.getByRole("article");
    };
    const editors: Record<string, OpenPlace> = {
      "spec on its own page": async () => {
        await openSpec(page, key, ANCHOR);
        return documentEditor(page).locator("table");
      },
      "older spec version": async () => {
        await editArtifact(
          spec.id,
          { ops: [{ after: "end", markdown: "A later version.", op: "insert" }] },
          AGENT
        );
        await page.goto(`/issues/${key}/artifacts/${spec.slug}?v=1`);
        const version = page.getByTestId("version-view");
        await expect(version.getByRole("textbox", { name: "Document editor" })).toHaveAttribute(
          "contenteditable",
          "false"
        );
        return version.locator(".milkdown table");
      },
      "Inbox reading-pane document": async () => {
        const root = await createComment(key, {
          anchor: { artifact: spec.slug, quote: ANCHOR },
          body: "Which checks should we run?",
        });
        await createComment(
          key,
          { body: "Run the checks in this table.", reply_to: root.id },
          AGENT
        );
        await page.goto("/");
        await selectRow(page, replyRowId(root.id));
        return inboxPane(page).locator('[data-inbox-pane-body="document"] .milkdown table');
      },
      "priority description": async () => {
        const priority = await createPriority({
          description: markdown,
          owner: "alice",
          title: "Release check priority",
        });
        await page.goto(`/priorities/${priority.id}`);
        return page.getByRole("textbox", { exact: true, name: "Description" }).locator("table");
      },
      "new issue page's editor box": async () => {
        const outlinePage = await getOutlinePage();
        await openIssue(outlinePage, key);
        const row = await focusRow(outlinePage, blockNode(spec.slug, TABLE_NOTE));
        await outlinePage.keyboard.press("Enter");
        const editor = row.locator('[data-editor-box] [contenteditable="true"]');
        await expect(editor).toBeFocused();
        return editor.locator("table");
      },
    };
    if (group === "editors") {
      for (const [place, open] of Object.entries(editors)) {
        await test.step(place, async () => visit(place, await open()));
      }
      return;
    }

    if (group === "documents") {
      // Both decision routes use the same decision, reached through the spec block it shaped
      // in the margin or the decision card on the Decisions tab.
      const statement = `dispatch://${key}/${spec.slug}#b-${STATEMENT}`;
      await createIssueArtifact(
        key,
        {
          content: `## ${DECISION}\n\nShapes ${statement}.\n\n${markdown}\n`,
          name: "decisions.md",
        },
        AGENT
      );
    }
    let askCardId: string | undefined;
    const routes: Partial<Record<DispatchReadingSurface, PostPlace>> = {
      "activity-event-body": turns(async () => {
        await createComment(key, { body: markdown }, AGENT);
        await page.goto(`/issues/${key}/activity`);
        const event = page
          .getByRole("list", { name: "Issue activity" })
          .getByRole("listitem")
          .filter({ hasText: "commented on" });
        await expect(event).toHaveCount(1);
        return openPinned(event);
      }),
      "agents-row-message": agents(async () => {
        const message = await targetedMessage(markdown, "aside");
        const row = await openAgentRow();
        return row.locator(`li[data-turn="message:${message.id}"]`);
      }),
      "agents-row-reply": agents(async () => {
        const message = await targetedMessage("Report on the checks.", "aside");
        const reply = await replyToMessageDelivery(
          message.id,
          { attempt: 1, body: markdown },
          AGENT.actor
        );
        // The endpoint can also answer a delivery receipt; only its stored message can be a turn.
        if (!("id" in reply)) throw new Error("the delivery did not create a reply turn");
        const row = await openAgentRow();
        return row.locator(`li[data-reply][data-turn="message:${reply.id}"]`);
      }),
      "agent-turn-text": agents(async () => {
        await publishAgentStreamFrame(
          SESSION_ID,
          {
            frames: [
              {
                kind: "message",
                message: {
                  at: 1_000,
                  id: "a1000",
                  parts: [{ text: markdown, type: "text" }],
                  role: "assistant",
                  streaming: false,
                },
                seq: 1,
                v: 1,
              },
            ],
            session_id: SESSION_ID,
            v: 1,
          },
          "replay"
        );
        await page.goto(`/agents/${SESSION_ID}/live`);
        return frontLiveView(page).getByTestId("agent-message-assistant");
      }),
      "answered-ask": inbox(async () => {
        const asked = await ask(markdown);
        await answer(asked.id, "Run every check.");
        return openAskRecord(asked.id);
      }),
      "answers-answer": inbox(async () => {
        const asked = await ask();
        await answer(asked.id, markdown);
        await page.goto("/answers");
        return page.locator(`[data-answer-row="${asked.id}"]`);
      }),
      "approval-ask-question": inbox(async () => {
        const { artifact } = await createIssueArtifact(
          key,
          { content: ANCHOR, name: "release-notes.md" },
          AGENT
        );
        // ApprovalQuestion adds its own first sentence before the summary. Start the table after
        // a paragraph break so it is still a block in the resulting question.
        const requested = withOpenedAsk(
          await requestApproval(
            artifact.id,
            { summary: `Review the checks:\n\n${markdown}` },
            AGENT
          )
        );
        await page.goto("/");
        await selectRow(page, requested.ask.id);
        return inboxPane(page).getByTestId("pane-approval-question");
      }),
      "approval-review-reason": documents(async () => {
        const { artifact } = await createProjectDocument(
          PROJECT,
          { content: ANCHOR, name: "review-notes.md" },
          AGENT
        );
        await reviewArtifact(
          artifact.id,
          { reason: markdown, state: "changes_requested" },
          { login: "bob" }
        );
        await page.goto(`/projects/${PROJECT}/documents/${artifact.slug}`);
        await page.getByRole("button", { name: "Changes requested" }).click();
        return page.getByRole("dialog", { name: "Reviews" });
      }),
      "ask-answer-history": inbox(async () => {
        const asked = await ask();
        const first = await answer(asked.id, markdown);
        if (first.answer == null) throw new Error("the first answer was not stored");
        await answerAsk(asked.id, {
          expected_answer_at: first.answer.at,
          expected_edited_at: null,
          selected: [],
          text: "Run the smoke check first.",
        });
        const record = await openAskRecord(asked.id);
        await record.getByText("Show 1 earlier answer").click();
        return record.locator("details");
      }),
      "ask-card-question": inbox(async () => {
        const asked = await ask(markdown);
        askCardId = asked.id;
        return openAsk(asked.id);
      }),
      "ask-edit-history": inbox(async () => {
        const asked = await ask(markdown);
        await editAsk(asked.id, { question: QUESTION }, AGENT);
        const card = await openAsk(asked.id);
        await card.getByText("Show 1 previous version").click();
        return card.locator("details");
      }),
      "ask-thread-reply": inbox(async () => {
        const asked = await ask();
        await createComment(key, { ask_id: asked.id, body: markdown }, AGENT);
        const card = await openAsk(asked.id);
        return card.getByTestId(`thread-${asked.id}`).locator("li[data-reply]");
      }),
      "broadcast-recipient-reply": agents(async () => {
        const sent = await createBroadcast({
          body: "Report on the checks.",
          delivery: "steer",
          session_ids: [SESSION_ID],
        });
        const recipient = sent.recipients?.[0];
        if (recipient === undefined) throw new Error("the broadcast reached no recipient");
        await replyToMessageDelivery(
          recipient.message.id,
          { attempt: 1, body: markdown },
          AGENT.actor
        );
        await page.goto(`/agents/broadcasts/${sent.id}`);
        return page
          .getByRole("region", { name: "Broadcast" })
          .getByRole("article", { name: SESSION_TITLE });
      }),
      "conversation-handoff-body": turns(async () => {
        await createHandoff(
          key,
          "implement",
          { issue: key, phase: "implement", schemaVersion: 1, summary: markdown },
          AGENT.actor
        );
        await page.goto(conversation);
        const card = page
          .getByRole("list", { name: "Conversation turns" })
          .locator(':scope > li[data-turn^="handoff:"]')
          .first();
        await card.getByRole("button", { name: "Show fields" }).click();
        return card.locator('[data-handoff-field="summary"]');
      }),
      "conversation-message": turns(async () => {
        const message = await createMessage(key, { body: markdown }, AGENT);
        await page.goto(conversation);
        return conversationMessage(message.id);
      }),
      "conversation-reply": turns(async () => {
        const root = await createMessage(key, { body: "Report on the checks." });
        const reply = await createMessage(key, { body: markdown, in_reply_to: root.id }, AGENT);
        await page.goto(conversation);
        const turn = conversationMessage(reply.id);
        await expect(turn).toHaveAttribute("data-reply", "");
        return turn;
      }),
      "conversation-targeted-message": turns(async () => {
        const message = await targetedMessage(markdown, "steer");
        await page.goto(conversation);
        const turn = conversationMessage(message.id);
        await expect(turn).toContainText(`Sent to ${SESSION_TITLE} (Send)`);
        return turn;
      }),
      "inbox-thread-turn": inbox(async () => {
        const root = await createComment(key, { body: "Report on the checks." });
        const reply = await createComment(key, { body: markdown, reply_to: root.id }, AGENT);
        await page.goto("/");
        await selectRow(page, replyRowId(root.id));
        return inboxPane(page).locator(`[data-inbox-thread-turn="${reply.id}"]`);
      }),
      "issue-decision": documents(async () => {
        await page.goto(`/issues/${key}/decisions`);
        const card = page.locator("[data-decision]").filter({ hasText: DECISION });
        await expect(card.getByRole("heading", { name: DECISION })).toBeVisible();
        return card;
      }),
      "issue-page-history-turn": turns(async () => {
        const turn = await createMessage(key, { body: markdown }, daemonOf(PROJECT));
        const outlinePage = await getOutlinePage();
        await outlinePage.goto(`/issues/${key}/activity`);
        return historyItem(outlinePage, turn.id);
      }),
      "margin-comment-body": documents(async () => {
        const { artifact } = await createProjectDocument(
          PROJECT,
          { content: ANCHOR, name: "margin-notes.md" },
          AGENT
        );
        const root = await createArtifactComment(
          artifact.id,
          { anchor: { artifact: artifact.slug, quote: ANCHOR }, body: markdown },
          AGENT
        );
        await page.goto(`/projects/${PROJECT}/documents/${artifact.slug}`);
        await expect(documentEditor(page)).toContainText(ANCHOR);
        await expect(connectedDot(page)).toHaveText("connected");
        return openMarginThread(page, project, root.id);
      }),
      "margin-decision-passage": documents(async () => {
        await openSpec(page, key, ANCHOR);
        await setSheet(page, project, true);
        return page
          .getByRole("article", { name: `Decision: ${DECISION}` })
          .locator("[data-decision-text]");
      }),
      "margin-pinned-conversation": turns(async () => {
        const lead = "Pinned release checks";
        const message = await createMessage(key, { body: `${lead}\n\n${markdown}` }, AGENT);
        await page.goto(conversation);
        const pinned = await openPinned(conversationMessage(message.id));
        return pinned.filter({ hasText: lead });
      }),
      "node-row-words": turns(async () => {
        const comment = await createComment(key, { body: markdown });
        const outlinePage = await getOutlinePage();
        await openIssue(outlinePage, key);
        return rowWords(nodeRow(outlinePage, comment.id));
      }),
      "referenced-by-excerpt": documents(async () => {
        const target = await createIssue({ project: PROJECT, title: "Cited by the release table" });
        // Put the citation in a cell, so either an item excerpt or the link's containing block
        // is the table itself. The compact fixture fits the server's excerpt cap.
        const excerpt = tableMarkdown(target.key);
        expect(
          excerpt.length,
          "the server's 240-character excerpt must include the whole table"
        ).toBeLessThan(240);
        await createComment(key, { body: excerpt }, AGENT);
        await page.goto(`/issues/${target.key}`);
        const details = await openIssueDetails(page);
        await details.getByRole("button", { name: /^Referenced by/ }).click();
        const panel = details.getByRole("region", { name: "Referenced by" });
        await panel.getByRole("button", { name: "Show more" }).click();
        return panel;
      }),
      "resolved-ask": inbox(async () => {
        const asked = await ask(markdown);
        await createComment(key, { ask_id: asked.id, body: "Are the checks ready?" });
        await createComment(key, { ask_id: asked.id, body: "The checks are ready." }, AGENT);
        await resolveAsk(asked.id, { kind: "resolved", reason: "Settled elsewhere." }, AGENT);
        await page.goto("/");
        await selectRow(page, replyRowId(asked.id));
        const record = inboxPane(page).getByTestId(`ask-${asked.id}`);
        await expect(record.getByTestId("ask-resolution-badge")).toHaveText("Resolved");
        return record;
      }),
    };
    if (group === "control-posts") {
      for (const surface of CONTROL_POST_SURFACES) {
        const route = routes[surface];
        if (route === undefined) {
          throw new Error(`${surface}: missing route for k-places post`);
        }
        await test.step(surface, async () => {
          await visit(surface, (await route.open()).locator(POST_TABLE));
          if (surface === "ask-card-question" && askCardId !== undefined) {
            // inbox-ask-row is listed in noBlockTable as MarkdownPreview: one-line draws no frame.
            const row = inboxRow(page, askCardId);
            await expect(row, "inbox-ask-row is drawn beside the ask card").toBeVisible();
            await expect(
              row.locator("[data-markdown-table-frame]"),
              "inbox-ask-row (one-line MarkdownPreview) draws no table frame"
            ).toHaveCount(0);
          }
        });
      }
    }
    for (const { record, rendered, surface } of DISPATCH_READING_SURFACES) {
      if (!rendered) continue;
      const route = routes[surface];
      if (!record && route === undefined) continue;
      if (route?.group === group) {
        await test.step(surface, async () => {
          // Its excerpt budget does not allow the three extra columns to reach 24em each.
          // Use a compact desktop window for that route, without resizing the phone.
          const viewport =
            surface === "referenced-by-excerpt" && project !== "iphone"
              ? page.viewportSize()
              : null;
          if (viewport !== null) {
            await page.setViewportSize({ ...viewport, width: BACKLINK_DESKTOP_WIDTH });
          }
          try {
            await visit(surface, (await route.open()).locator(POST_TABLE));
          } finally {
            if (viewport !== null) await page.setViewportSize(viewport);
          }
        });
      } else if (record && route === undefined) {
        expect(
          noBlockTable[surface],
          `${surface}: missing a block table route or a reason`
        ).toBeDefined();
      }
    }
  } finally {
    await outline?.close();
  }
}
