/** State of `e2e/unknown-directive.stub.e2e.ts`: one issue of `CORE` whose Conversation holds a
 *  `:::note` container directive the block schema does not know, in a comment, a message and an
 *  ask; a typed block whose content breaks its rule, in a message and an ask; and two messages
 *  whose fence lines follow a lone carriage return and a leading byte-order mark. An agent session
 *  writes every body.
 *
 *  The broken message's `::::ask` opens a decision block for the browser reader, so the server
 *  refuses a message carrying it (400 DECISION_BLOCK_IN_BODY) and the state writes its body
 *  straight into `messages` with `e2e/decision-bodies.ts#seedDecisionMessage`, the helper the
 *  family's seed called; such a message appends no event. The broken ask's question is no refused
 *  path: a decision block is what an ask is.
 *
 *  The server writes each lone carriage return of a message as a line feed where the text enters
 *  (`pmdoc.LineFeeds`), so that message is read back with `\n` line ends (`texts.json`'s
 *  `unknown-directive-line-feeds-body`). A leading U+FEFF is stored as sent. */
import { defineState } from "../types";

/** One card whose typed block breaks its rule, with the lines it must still draw. */
export interface BrokenTurn {
  readonly lines: readonly string[];
  readonly turn: string;
}

export interface UnknownDirectiveScene {
  readonly broken: readonly BrokenTurn[];
  readonly container: { readonly ask: string; readonly comment: string; readonly message: string };
  readonly issue: string;
  readonly stored: readonly string[];
}

const agent = {
  actor: { id: "e2e-directive-agent", kind: "session" as const },
  as: "agent" as const,
};

export const UNKNOWN_DIRECTIVE_TITLE = "Unknown directive";

/** A body whose `:::note` container directive no Dispatch block type claims. */
const unknownContainer = "Some **bold** text\n\n:::note\nA note with **inner** words\n:::\n";

/** Bodies whose typed block is one the schema knows and whose content breaks its rule: an ask
 *  takes `paragraph+ bullet_list?`, so the drawn `:::note`'s lines after the list break it, and so
 *  does a heading. The browser editor's parser drops such a block with its text, so every line
 *  must still be drawn. */
const brokenTypedBlocks = {
  ask: {
    body: "Lead **bold**\n\n:::ask{#a1}\n# A heading\n\nBody text\n:::\n",
    lines: [":::ask{#a1}", "A heading", "Body text"],
  },
  message: {
    body: "Lead **bold**\n\n::::ask\nWhich option?\n\n- first\n\n:::note\nA note line\n:::\n::::\n",
    lines: ["::::ask", "Which option?", "first", ":::note", "A note line"],
  },
};

export const unknownDirectiveState = defineState({
  id: "unknown-directive",
  fixed: {
    issueKey: "CORE-1",
    specId: "7676b469-e06c-4706-a76e-450eff1ff482",
    containerAskId: "2dcb8320-c768-477e-a0c2-eae32783a8e0",
    containerCommentId: "560e927c-af9c-48b4-8717-dc24a59d78e5",
    containerMessageId: "c298446f-9982-482e-890e-7b321c5d695f",
    brokenAskId: "cecdd56a-23c3-496f-84ef-70c47f6b7220",
    brokenMessageId: "ba512072-0eec-4a8d-8d7b-e1488a8f3760",
    lineFeedsMessageId: "74efedef-1e0a-4e71-8a05-d3d8363fe9b3",
    byteOrderMarkMessageId: "2a11bf49-7386-4bda-98dd-ccb4ba73ce6a",
  },
  scene: (ids): UnknownDirectiveScene => ({
    broken: [
      { lines: brokenTypedBlocks.ask.lines, turn: `ask:${ids.brokenAskId}` },
      { lines: brokenTypedBlocks.message.lines, turn: `message:${ids.brokenMessageId}` },
    ],
    container: {
      ask: ids.containerAskId,
      comment: ids.containerCommentId,
      message: ids.containerMessageId,
    },
    issue: ids.issueKey,
    stored: [ids.lineFeedsMessageId, ids.byteOrderMarkMessageId],
  }),
  make: async ({ api, decisionBodies }) => {
    await api.createProject({ key: "CORE", name: "Core" });
    const issue = await api.createIssue({ project: "CORE", title: UNKNOWN_DIRECTIVE_TITLE });
    const containerAsk = await api.createAsk(issue.key, { question: unknownContainer }, agent);
    const containerComment = await api.createComment(issue.key, { body: unknownContainer }, agent);
    const containerMessage = await api.createMessage(issue.key, { body: unknownContainer }, agent);
    // The ask is made before the message, which is the order their turns stand in the
    // Conversation.
    const brokenAsk = await api.createAsk(
      issue.key,
      { question: brokenTypedBlocks.ask.body },
      agent
    );
    const brokenMessageId = await decisionBodies.seedDecisionMessage({
      author: agent.actor,
      body: brokenTypedBlocks.message.body,
      issueKey: issue.key,
    });
    const lineFeeds = await api.createMessage(
      issue.key,
      { body: "Lead **bold**\n\n:::a\rbody words\r:::\n\nAfter" },
      agent
    );
    const byteOrderMark = await api.createMessage(
      issue.key,
      { body: "\ufeffLead **bold**\n\n:::a\nbody words\n:::\n\nAfter" },
      agent
    );
    const detail = await api.getIssue(issue.key);
    return {
      issueKey: issue.key,
      specId: detail.primary_artifact_id,
      containerAskId: containerAsk.id,
      containerCommentId: containerComment.id,
      containerMessageId: containerMessage.id,
      brokenAskId: brokenAsk.id,
      brokenMessageId,
      lineFeedsMessageId: lineFeeds.id,
      byteOrderMarkMessageId: byteOrderMark.id,
    };
  },
});
