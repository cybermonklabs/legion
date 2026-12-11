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
  putArchitectureSource,
  replyToMessageDelivery,
  requestApproval,
  resolveAsk,
  reviewArtifact,
  syncArchitectureSource,
  withOpenedAsk,
} from "./api";
import { connectedDot, documentEditor, indexedBlockAsk, openSpec } from "./editor";
import { seedFakeGithub } from "./fake-github-helpers";
import { askCard, headControls, inboxPane, selectRow } from "./inbox-pane";
import { asSession, replyRowId } from "./inbox-threads";
import { issueReferencedBy } from "./issue-details";
import { blockNode, focusRow, nodeRow, openIssue, READER, rowWords } from "./issue-page-g";
import { daemonOf, historyItem, historyPanel } from "./issue-page-m";
import { withIssuePage } from "./issue-page-option";
import { frontLiveView } from "./live-views";
import {
  COMPONENT_ID,
  COMPONENT_REPO,
  COMPONENT_TITLE,
  conversationTurn,
  openMarginThread,
  referenceSession,
  SESSION_ID,
  SESSION_TITLE,
} from "./reference-surfaces";
import { MESSAGE_REFUSED, refusePosts } from "./sends";
import { settledState } from "./settled";
import { type Browser, type BrowserContext, expect, type Locator, type Page, test } from "./test";
import { asUser } from "./users";

const PROJECT = "CORE";
const ANCHOR = "The table records the release checks.";
const STATEMENT = "table-layout";
const TABLE_NOTE = "table-note";
const DECISION = "Store the release checks";
const QUESTION = "Which checks should run first?";
const FOOTER_ASK = "release-check-order";
const HANDOFF_SUMMARY = '[data-handoff-field="summary"]';
const AGENT = asSession(referenceSession);
// At or above the issue page's phone boundary (768 px, `issuePagePhone`) to keep its desktop
// layout, but narrow enough for a table with 12-glyph cells to overflow the Referenced by panel.
const BACKLINK_DESKTOP_WIDTH = 800;
export const POST_TABLE = "div.dispatch-markdown table";
export const SPEC_TABLE_PLACE = "spec on its own page";

type OpenPlace = () => Promise<Locator>;
type AlternatePostHost = { name: string; open: OpenPlace };

type PostPlaceGroup = "agents" | "conversation" | "documents" | "inbox";
export type TablePlaceGroup = "editors" | PostPlaceGroup;

interface PostPlace {
  alternate?: AlternatePostHost;
  group: PostPlaceGroup;
  open: OpenPlace;
}

function postPlaces(group: PostPlaceGroup) {
  return (open: OpenPlace, alternate?: AlternatePostHost): PostPlace => ({
    alternate,
    group,
    open,
  });
}

const agents = postPlaces("agents");
const turns = postPlaces("conversation");
const documents = postPlaces("documents");
const inbox = postPlaces("inbox");

const noBlockTable: Partial<Record<DispatchReadingSurface, string>> = {
  "answers-chosen-options": "Inline MarkdownBody in option pills",
  "answers-reply": "PostPreview draws a clamped excerpt of the reply, not its blocks",
  "answers-subject": "MarkdownPreview draws a clamped excerpt of the question",
  "ask-option-text": "Inline MarkdownBody for both label and description",
  "body-reference-cards":
    "UnfurlRead draws cards for a body of references alone, not the body itself",
  "broadcast-send-row": "BroadcastSends uses a one-line MarkdownPreview for draft and sent text",
  "broadcasts-list-body": "BroadcastsPage uses a one-line MarkdownPreview inside the row's link",
  "dispatch-reference-card": "MarkdownPreview under the card's title",
  "earlier-chosen-option": "Inline MarkdownBody in completion and activity",
  "event-line": "MarkdownPreview or inline MarkdownBody in SentenceParts",
  "inbox-ask-row": "MarkdownPreview draws a clamped question in the list row",
  "inbox-phone-reply": "MarkdownPreview draws a clamped inline reply preview, not block tables",
  "inbox-thread-title": "MarkdownPreview inside the row's owner link",
  "issue-components-reason": "IssueComponentsLine draws the reason with inline MarkdownBody",
  "margin-suggestion-diff":
    "ThreadCard uses inline MarkdownBody under the diff host, which paints plain text",
  "margin-thread-preview": "PostPreview of a closed thread",
  // The Reply thread's subject line went with the bold head that drew the thread's first
  // message a second time (c-fixes row 19), so the page draws no `my-reply-subject` surface:
  // those words are read where the column draws them now, as `inbox-thread-turn`.
  "not-architectural-reason": "AttachmentLists draws the reason with inline MarkdownBody",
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
 * Conversation, Decisions, and margin routes used by the other surfaces.
 * Open the live spec first as the reference for the look of each table.
 * With a citation, `tableMarkdown` makes a narrower table to fit the server's item excerpt. */
export async function visitTablePlaces(
  browser: Browser,
  page: Page,
  project: string,
  group: TablePlaceGroup,
  tableMarkdown: (citation?: string) => string,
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
    // The fake session answers Dispatch's replay request with one finished assistant turn.
    const openLiveTurn = async (parts: readonly { text: string; type: "reasoning" | "text" }[]) => {
      await publishAgentStreamFrame(
        SESSION_ID,
        {
          frames: [
            {
              kind: "message",
              message: { at: 1_000, id: "a1000", parts, role: "assistant", streaming: false },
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
      return frontLiveView(page);
    };
    // The review margin is a sheet below 1280 px, including the Inbox's 1024 px split width
    // on a mouse. Open the sheet where it is drawn, not only on the iphone project.
    const openReviewPanel = async () => {
      const panel = page.getByTestId("margin-sheet");
      const toggle = panel.getByRole("button", { name: /Open review panel/ });
      const shown = await settledState("the review panel", [
        ["open", panel.getByRole("tab", { name: "Comments" })],
        ["shut", toggle],
      ]);
      if (shown === "shut") await toggle.click();
      await expect(panel.getByRole("tab", { name: "Comments" })).toBeVisible();
      return panel;
    };
    // Pin is visible on hover in a Conversation turn. Below 1280 px the Pinned tab lives
    // in the review sheet, not beside the page.
    const openPinned = async (target: Locator) => {
      await target.hover();
      await target.getByRole("button", { name: "Pin" }).click();
      await expect(target.getByRole("button", { name: "Unpin" })).toHaveAttribute(
        "aria-pressed",
        "true"
      );
      const margin = await openReviewPanel();
      await margin.getByRole("tab", { name: "Pinned" }).click();
      return margin.getByRole("article");
    };
    await test.step(SPEC_TABLE_PLACE, async () => {
      await openSpec(page, key, ANCHOR);
      await visit(SPEC_TABLE_PLACE, documentEditor(page).locator("table"));
    });
    const editors: Record<string, OpenPlace> = {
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
      // in the margin or the decision card on the Decisions tab. It is a decision block of a
      // document of the issue, tied to that block by its `shaped` attribute.
      const statement = `dispatch://${key}/${spec.slug}#b-${STATEMENT}`;
      await createIssueArtifact(
        key,
        {
          content: `:::decision{#d-table shaped="${statement}"}\n### ${DECISION}\n\nShapes ${statement}.\n\n${markdown}\n:::\n`,
          name: "choices.md",
        },
        AGENT
      );
    }
    if (group === "conversation") {
      // The legacy Conversation and new History read the same stored handoff field.
      await createHandoff(key, "implement", { phase: "implement", summary: markdown }, AGENT.actor);
    }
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
      "agent-turn-text": agents(async () => {
        const view = await openLiveTurn([{ text: markdown, type: "text" }]);
        return view.getByTestId("agent-message-assistant");
      }),
      "agent-turn-reasoning": agents(async () => {
        const view = await openLiveTurn([
          { text: markdown, type: "reasoning" },
          { text: "The release checks are ready.", type: "text" },
        ]);
        return view.getByTestId("agent-reasoning");
      }),
      "agent-held-send": agents(async () => {
        const lead = "Ready for the next check.";
        const view = await openLiveTurn([{ text: lead, type: "text" }]);
        await expect(view.getByTestId("agent-message-assistant")).toContainText(lead);
        const refuse = await refusePosts(
          page,
          `**/api/v1/agents/${SESSION_ID}/messages`,
          MESSAGE_REFUSED
        );
        const held = view.getByTestId("agent-send-held");
        try {
          await view.getByTestId("agent-composer").locator("textarea").fill(markdown);
          await view.getByRole("button", { name: "Send" }).click();
          await expect(held.getByRole("status")).toHaveText("Sending…");
        } finally {
          refuse();
        }
        await expect(held.getByTestId("agent-send-error")).toBeVisible();
        return held;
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
      "answered-ask": inbox(async () => {
        const asked = await ask(markdown);
        await answer(asked.id, "Run every check.");
        return openAskRecord(asked.id);
      }),
      "answers-answer": inbox(async () => {
        const asked = await ask();
        await answer(asked.id, markdown);
        // Done's record of the answered ask, in the card it opens as (the panels design, 6.5).
        await page.goto("/?show=done");
        await selectRow(page, asked.id);
        return page.locator(`[data-answer-card="${asked.id}"] [data-answer-row="${asked.id}"]`);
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
        // Design 9.3 keeps earlier answers one press away. The card now draws that answer
        // in the panel its button names, rather than under a native details disclosure.
        const earlier = record.getByRole("button", { name: "Show 1 earlier answer" });
        await earlier.click();
        return record.locator(`[id="${await earlier.getAttribute("aria-controls")}"]`);
      }),
      "ask-card-question": inbox(
        async () => {
          const asked = await ask(markdown);
          return openAsk(asked.id);
        },
        {
          // An approval request's question in the Inbox's reading column is this same mount:
          // the column hands the shared ask card the test id it marks the question with and
          // draws none of its own, so the one surface holds both (`dispatch-reading-surfaces.ts`,
          // where `approval-ask-question` is folded into `ask-card-question`).
          name: "approval request",
          open: async () => {
            const { artifact } = await createIssueArtifact(
              key,
              { content: ANCHOR, name: "release-notes.md" },
              AGENT
            );
            // ApprovalQuestion adds its own first sentence before the summary. Start the table
            // after a paragraph break so it is still a block in the resulting question.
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
          },
        }
      ),
      "ask-edit-history": inbox(async () => {
        const asked = await ask(markdown);
        await editAsk(asked.id, { question: QUESTION }, AGENT);
        const card = await openAsk(asked.id);
        await card.getByText("Show 1 previous version").click();
        return card.locator("details");
      }),
      "ask-thread-reply": inbox(
        async () => {
          const asked = await ask();
          await createComment(key, { ask_id: asked.id, body: markdown }, AGENT);
          const card = await openAsk(asked.id);
          return card.getByTestId(`thread-${asked.id}`).locator("li[data-reply]");
        },
        {
          name: "document footer",
          open: async () => {
            await editArtifact(
              spec.id,
              {
                ops: [
                  {
                    after: "end",
                    markdown: `:::ask{#${FOOTER_ASK} urgency="low" multiple="false" state="open"}\n${QUESTION}\n\n- Smoke checks\n- Full checks\n:::\n`,
                    op: "insert",
                  },
                ],
              },
              AGENT
            );
            const { id: askId } = await indexedBlockAsk(key, FOOTER_ASK);
            await createComment(key, { ask_id: askId, body: markdown }, AGENT);
            await openSpec(page, key, ANCHOR);
            return documentEditor(page)
              .locator(`[data-dispatch-ask-block="${FOOTER_ASK}"] [data-dispatch-ask-footer]`)
              .getByTestId(`thread-${askId}`)
              .locator("li[data-reply]");
          },
        }
      ),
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
      "broadcast-sent-body": agents(async () => {
        const sent = await createBroadcast({
          body: markdown,
          delivery: "steer",
          session_ids: [SESSION_ID],
        });
        expect(sent.excluded, "broadcast-sent-body: no recipient was excluded").toEqual([]);
        await page.goto(`/agents/broadcasts/${sent.id}`);
        return page.getByRole("region", { name: "Broadcast" }).locator("header");
      }),
      "component-prose": documents(async () => {
        await seedFakeGithub({
          [COMPONENT_REPO]: {
            contents: "read",
            files: { [`${COMPONENT_ID}.md`]: `---\ntitle: ${COMPONENT_TITLE}\n---\n${markdown}\n` },
            installation_id: 101,
          },
        });
        await putArchitectureSource(PROJECT, { branch: "main", repo: COMPONENT_REPO });
        const source = await syncArchitectureSource(PROJECT, COMPONENT_REPO);
        expect(source.last_error, "component-prose: the architecture source synced").toBeNull();
        await page.goto(`/projects/${PROJECT}/architecture?component=${COMPONENT_ID}`);
        const details = page.getByTestId("component-details");
        await expect(
          details.getByRole("heading", { level: 2, name: COMPONENT_TITLE })
        ).toBeVisible();
        return details;
      }),
      "conversation-handoff-body": turns(async () => {
        await page.goto(conversation);
        const card = page
          .getByRole("list", { name: "Conversation turns" })
          .locator(":scope > li[data-turn]")
          .filter({ has: page.getByText("implement handoff, version 1", { exact: true }) });
        await card.getByRole("button", { name: "Show fields" }).click();
        return card.locator(HANDOFF_SUMMARY);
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
      "issue-page-history-handoff-body": turns(async () => {
        const outlinePage = await getOutlinePage();
        await outlinePage.goto(`/issues/${key}/activity`);
        return historyPanel(outlinePage).locator(HANDOFF_SUMMARY);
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
        await openReviewPanel();
        return openMarginThread(page, project, root.id);
      }),
      "margin-decision-passage": documents(async () => {
        await openSpec(page, key, ANCHOR);
        await openReviewPanel();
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
        // is the table itself.
        const excerpt = tableMarkdown(target.key);
        expect(
          excerpt.length,
          "the server's 240-character excerpt must include the whole table"
        ).toBeLessThan(240);
        await createComment(key, { body: excerpt }, AGENT);
        const size = page.viewportSize();
        if (size !== null) {
          const width = Math.min(size.width, BACKLINK_DESKTOP_WIDTH);
          if (width !== size.width) await page.setViewportSize({ ...size, width });
        }
        await page.goto(`/issues/${target.key}`);
        // "Referenced by (N)" stands at the foot of the page, under the body (the design's
        // 11.3), not in the sidebar. The page draws each excerpt whole there, with no clamp and
        // no Show more (`refs/ReferencedBy.tsx`'s `Excerpt`, `whole`), so the panel holds the
        // whole table once it opens.
        //
        // The body above it is the Spec's document, whose editor is fetched and built after the
        // page's first paint: when it lands, the document grows from nothing to its lines and
        // moves the control down the page. A press in that moment puts its button down on the
        // control and its button up on the document, which presses nothing, and the list never
        // opens. The article carries `data-document-drawn="true"` once every block is built
        // (`DOCUMENT_DRAWN_ATTRIBUTE`, `web/src/features/doc/editor-attributes.ts`), so the control
        // is pressed where it stays.
        await expect(page.getByRole("article", { exact: true, name: "Document" })).toHaveAttribute(
          "data-document-drawn",
          "true"
        );
        const foot = issueReferencedBy(page);
        const control = foot.getByRole("button", { name: /^Referenced by/ });
        await control.click();
        await expect(control, "the press opened the list").toHaveAttribute("aria-expanded", "true");
        return foot.getByRole("region", { name: "Referenced by" });
      }),
      "resolved-ask": inbox(async () => {
        const asked = await ask(markdown);
        await createComment(key, { ask_id: asked.id, body: "Are the checks ready?" });
        await createComment(key, { ask_id: asked.id, body: "The checks are ready." }, AGENT);
        await resolveAsk(asked.id, { kind: "resolved", reason: "Settled elsewhere." }, AGENT);
        await page.goto("/");
        await selectRow(page, replyRowId(asked.id));
        const record = inboxPane(page).getByTestId(`ask-${asked.id}`);
        // CR-3 puts the settled state once in the frame's head, not in a second body badge.
        await expect((await headControls(page)).locator("[data-ask-state]")).toHaveText("Resolved");
        return record;
      }),
    };
    const visitPost = (place: string, open: OpenPlace) =>
      test.step(place, async () => {
        const viewport = page.viewportSize();
        try {
          await visit(place, (await open()).locator(POST_TABLE));
        } finally {
          const current = page.viewportSize();
          if (
            viewport !== null &&
            current !== null &&
            (current.width !== viewport.width || current.height !== viewport.height)
          ) {
            await page.setViewportSize(viewport);
          }
        }
      });
    const visited = new Set<DispatchReadingSurface>();
    for (const { rendered, surface } of DISPATCH_READING_SURFACES) {
      const route = routes[surface];
      if (!rendered || route?.group !== group) continue;
      await visitPost(surface, route.open);
      if (route.alternate !== undefined) {
        await visitPost(`${surface} (${route.alternate.name})`, route.alternate.open);
      }
      visited.add(surface);
    }
    // Count completed visits against the registry, not against the visit loop's selection.
    // A route assigned to a different row is checked there; a missing classification is not.
    for (const { rendered, surface } of DISPATCH_READING_SURFACES) {
      if (!rendered) continue;
      const route = routes[surface];
      if (route === undefined) {
        expect(noBlockTable[surface], `${surface}: no block table route or reason`).toBeDefined();
      } else if (route.group === group) {
        expect(visited.has(surface), `${surface}: block table route was not visited`).toBe(true);
      }
    }
  } finally {
    await outline?.close();
  }
}
