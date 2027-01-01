export type DispatchReadingSurface =
  | "activity-event-body"
  | "event-line"
  | "attribution-move-reason"
  | "earlier-chosen-option"
  | "agents-row-reply"
  | "agents-row-message"
  | "agent-turn-text"
  | "agent-turn-reasoning"
  | "agent-event-words"
  | "broadcast-recipient-reply"
  | "broadcast-sent-body"
  | "broadcast-send-row"
  | "broadcasts-list-body"
  | "answers-subject"
  | "answers-answer"
  | "answers-chosen-options"
  | "answers-reply"
  | "component-prose"
  | "not-architectural-reason"
  | "conversation-reply"
  | "conversation-message"
  | "conversation-targeted-message"
  | "reply-quote"
  | "approval-review-reason"
  | "agent-held-send"
  | "session-switch-answer"
  | "conversation-handoff-body"
  | "conversation-handoff-data"
  | "ask-card-question"
  | "ask-edit-history"
  | "ask-answer-history"
  | "answered-ask"
  | "resolved-ask"
  | "ask-option-text"
  | "ask-thread-reply"
  | "ask-rewrite-reason"
  | "define-agent-answer"
  | "inbox-ask-row"
  | "inbox-control-name"
  | "approval-ask-question"
  | "inbox-thread-turn"
  | "my-reply-subject"
  | "inbox-thread-title"
  | "issue-decision"
  | "decision-heading-words"
  | "decision-change-quote"
  | "decision-statement-line"
  | "issue-open-question"
  | "item-match-first-line"
  | "spec-version-summary"
  | "artifact-version-summary"
  | "change-view-diff"
  | "credential-request-reason"
  | "issue-components-reason"
  | "margin-decision-passage"
  | "margin-pinned-conversation"
  | "margin-suggestion-diff"
  | "margin-comment-body"
  | "margin-thread-preview"
  | "anchor-quote"
  | "kept-draft"
  | "compose-earlier-send"
  | "document-body"
  | "document-version-body"
  | "document-open-decision"
  | "check-text"
  | "check-negative-control"
  | "check-result-observed"
  | "check-result-negative-control"
  | "check-retraction-reason"
  | "referenced-by-excerpt"
  | "referenced-by-title"
  | "artifacts-reference-name"
  | "person-node-title"
  | "priority-description"
  | "body-reference-cards"
  | "dispatch-reference-card"
  | "reference-card-words"
  | "github-reference-card"
  | "reference-hover-card"
  | "reference-hover-card-ask"
  | "search-ask-status"
  | "search-ask-chosen-options"
  | "search-result"
  | "ref-picker-row-label"
  | "agent-message-issue-option"
  | "issue-page-title"
  | "issue-outline-page-title"
  | "node-row-words"
  | "node-row-child-title"
  | "node-row-first-line"
  | "node-row-parent-line"
  | "node-row-chip"
  | "outline-crumb"
  | "issue-pin"
  | "issue-page-history-turn"
  | "issue-page-history-handoff-body"
  | "issue-page-history-handoff-data"
  | "issue-page-history-block"
  | "plan-task-line"
  | "timeline-task-name"
  | "timeline-output-name"
  | "timeline-child-title"
  | "spec-decision-line"
  | "document-page-title"
  | "agent-artifact-page-title"
  | "write-label"
  | "delivery-production-jobs"
  | "delivery-population-authors"
  | "delivery-excluded-repos";

export const DISPATCH_READING_FORMS = [
  "bare-key",
  "address",
  "dashboard-url",
  "question-id",
  "short-id",
  "party",
  "worded-link",
] as const;

export type DispatchReadingForm = (typeof DISPATCH_READING_FORMS)[number];

export interface DispatchReadingSurfaceRow {
  readonly surface: DispatchReadingSurface;
  readonly files: readonly string[];
  readonly reach: string;
  readonly record: boolean;
  readonly rendered: boolean;
  readonly reason?: string;
  readonly cannotCarry?: DispatchReadingUncarried;
  readonly proof?: DispatchReadingProof | readonly DispatchReadingProof[];
  readonly arms?: readonly DispatchReadingArm[];
}

export interface DispatchReadingProof {
  readonly file: string;
  readonly test: string;
}

export interface DispatchReadingArm {
  readonly arm: string;
  readonly reach: string;
  readonly cannotCarry: DispatchReadingUncarried;
}

export interface DispatchReadingUncarried {
  readonly forms: readonly DispatchReadingForm[];
  readonly why: string;
}

const NO_QUESTION_ID: DispatchReadingUncarried = {
  forms: ["question-id"],
  why: "The text is no record, so the renderer is given no `source` for it and a `#id` in it names nothing.",
};

const NO_DOCUMENT: DispatchReadingUncarried = {
  forms: ["question-id"],
  why: "A message sent to one session on no issue belongs to no document whose question a `#id` could name (`refs.ScopeOf`), so a `#id` in it, or in a reply to it, names nothing.",
};

const DIRECT_MESSAGE_REACH =
  "/agents, a row's message sent to its session on no issue (`POST /api/v1/agents/{session_id}/messages`), and the session's reply to it";

const DECISIONS_PANEL_PROOF: DispatchReadingProof = {
  file: "packages/dispatch/web/src/features/issue/DecisionsPanel.test.tsx",
  test: "an open question and the Change's name read their text's plain-text projection",
};

const BROADCAST_REASON =
  "A broadcast is no record of the reference graph - the graph holds the copy each recipient got, never the broadcast - so a `#id` in it declares nothing and names nothing.";

const NO_MARKUP_REASON =
  "The element holds no markup, and the line it shows is one line of text already - no markdown body to render or strip - so it goes in as the characters it is.";

const SETTINGS_REASON =
  "One setting per line rather than prose: a job name, a login or an owner/repo, which is stored and shown as the characters it is.";

const NOT_ARCHITECTURAL_REASON =
  "An issue's reason for touching no component is no record of the reference graph: it is none of the four kinds a `TextSource` names (an artifact, an ask, a comment, a message), and the components write stores it as an attribute of the issue's attachment and indexes nothing from it - so a `#id` in it declares nothing and names nothing.";

const PLAIN_WORDS_REASON =
  "The place holds no markup, so it draws the text's plain-text projection (`PlainText`, `usePlainHeadline`): its words with the formatting gone and each reference read as its target's name - an issue's as its key alone - never the text's source.";

const LOAD_STATE_REASON =
  "Until the reader's engine has answered, the place carries the text as written, which is a load state rather than a second reader.";

const NODE_LINE_NO_QUESTION_ID: DispatchReadingUncarried = {
  forms: ["question-id"],
  why: "A node's one line names its references by the rule its row does: a `#id` is read against its document's questions, one read for each document, which no row of the outline makes (`row-references.ts`), so it is drawn as written, in the line as in the row.",
};

const COMMAND_OUTPUT_REASON =
  "A check's words and a result's report are commands and what running them printed - a shell line, a log, a diff - where a `*`, a `_` or a `[` is a character of the output, so reading them as markdown would change what they say. They are shown as the characters they are.";

const ONE_LINE_FIELD_REASON =
  "It is a one-line field its writer fills in, which the reference framework leaves out, as it leaves a title: it is stored and shown as the characters its writer gave it.";

const EDITOR_REASON =
  "The Proof editor paints a document's body itself, from the document it edits, and draws each reference the body holds as a decoration over the stored text (`doc/document-references.tsx`, `@legion/proof-editor`'s `src/reference-decorations.ts`) - the renderer draws a read-only copy and the editor cannot be one. The references are read by the one reader every rendered body is read by (`refs/text-references.ts`), so a bare key, a `#id`, an address and a mention resolve by the same rules there.";

export const DISPATCH_READING_SURFACES: readonly DispatchReadingSurfaceRow[] = [
  {
    files: ["packages/dispatch/web/src/features/activity/EventBody.tsx"],
    reach: "/issues/<ISSUE>/activity, pin an event, then the margin's Pinned tab",
    record: true,
    rendered: true,
    surface: "activity-event-body",
  },
  {
    files: [
      "packages/dispatch/web/src/features/activity/SentenceParts.tsx",
      "packages/dispatch/web/src/features/activity/activity-model.ts",
      "packages/dispatch/web/src/features/issue/event-description.ts",
    ],
    reach: "/issues/<ISSUE>/activity, an event's line; the same line in the margin's Pinned tab",
    record: true,
    rendered: true,
    surface: "event-line",
  },
  {
    files: [
      "packages/dispatch/web/src/features/activity/activity-model.ts",
      "packages/dispatch/web/src/features/issue/event-description.ts",
    ],
    reach:
      "/issues/<ISSUE>/activity, an `issue.pull_request_attribution_changed` event's line; the same line in the margin's Pinned tab",
    reason:
      "Dispatch's server writes an attribution move's reason as a fixed description of the deciding input, stored in the event's payload rather than as a markdown body. It names the deciding source (including an external-link URL or a head-branch name); a move a read of GitHub decides quotes the selected trailer line in Go's quoted form (`%q`), and a move the reconcile decides from the stored inputs names the key and the kind of text instead (for example `a Dispatch: trailer of the body names KEY`). It is shown as characters, like the event line's other fields: reading it as markdown or resolving references in it would change the quoted input.",
    record: true,
    rendered: false,
    surface: "attribution-move-reason",
  },
  {
    arms: [{ arm: "direct-message", cannotCarry: NO_DOCUMENT, reach: DIRECT_MESSAGE_REACH }],
    files: ["packages/dispatch/web/src/features/agents/AgentsPage.tsx"],
    reach: "/agents, a row's reply turn to a message sent on an issue",
    record: true,
    rendered: true,
    surface: "agents-row-reply",
  },
  {
    arms: [{ arm: "direct-message", cannotCarry: NO_DOCUMENT, reach: DIRECT_MESSAGE_REACH }],
    files: ["packages/dispatch/web/src/features/agents/AgentsPage.tsx"],
    reach: "/agents, a row's targeted message card for a message sent on an issue",
    record: true,
    rendered: true,
    surface: "agents-row-message",
  },
  {
    cannotCarry: NO_QUESTION_ID,
    files: [
      "packages/dispatch/web/src/features/agent-view/AgentThread.tsx",
      "packages/dispatch/web/src/features/going/card/AnswerPanel.tsx",
    ],
    reach: "A live agent turn, or a model's short answer in the command bar",
    reason:
      "These model turns are not addressable records in the reference graph. The text arrives as a stream of frames, and a question id in it has no source document.",
    record: false,
    rendered: true,
    surface: "agent-turn-text",
  },
  {
    cannotCarry: NO_QUESTION_ID,
    files: ["packages/dispatch/web/src/features/agent-view/reasoning-body.tsx"],
    reach: '/agents/<SESSION>/live, `[data-testid="agent-reasoning"]`',
    reason:
      "The reasoning beside a turn is that same live transcript, stored nowhere and indexed from nowhere.",
    record: false,
    rendered: true,
    surface: "agent-turn-reasoning",
  },
  {
    cannotCarry: NO_QUESTION_ID,
    files: ["packages/dispatch/web/src/features/agent-view/AgentThread.tsx"],
    reach: "/agents/<SESSION>/live, a runtime event or Envoy card's source heading and body",
    reason:
      "The live transcript supplies the heading and body, which Dispatch does not store or index. The literal host renders Markdown and references as written, without resolving them.",
    record: false,
    rendered: true,
    surface: "agent-event-words",
  },
  {
    cannotCarry: NO_DOCUMENT,
    files: ["packages/dispatch/web/src/features/agent-view/SessionSettings.tsx"],
    reach: "/agents/<SESSION>/live, the header's line after a model or thinking-level switch",
    record: true,
    rendered: true,
    surface: "session-switch-answer",
  },
  {
    cannotCarry: NO_QUESTION_ID,
    files: ["packages/dispatch/web/src/features/conversation/PendingSendTurn.tsx"],
    reach: '/agents/<SESSION>/live, `[data-testid="agent-send-held"]`',
    reason:
      "A message Dispatch has not made yet is the viewer's own draft rather than a record: the page parses it, as it parses every write the server has not stored, and draws it as the message it becomes, but it belongs to no document yet, so a `#id` in it names nothing until Dispatch makes it and the stored message takes its place.",
    record: false,
    rendered: true,
    surface: "agent-held-send",
  },
  {
    cannotCarry: {
      forms: ["question-id"],
      why: "A recipient's reply answers the copy of the broadcast it got, a message on no issue, so it belongs to no document whose question a `#id` could name (`refs.ScopeOf`).",
    },
    files: ["packages/dispatch/web/src/features/agents/BroadcastPage.tsx"],
    reach: "/agents/broadcasts/<ID>, a recipient row's reply",
    record: true,
    rendered: true,
    surface: "broadcast-recipient-reply",
  },
  {
    cannotCarry: NO_QUESTION_ID,
    files: ["packages/dispatch/web/src/features/agents/BroadcastPage.tsx"],
    reach: "/agents/broadcasts/<ID>, the body under the heading",
    reason: BROADCAST_REASON,
    record: false,
    rendered: true,
    surface: "broadcast-sent-body",
  },
  {
    cannotCarry: NO_QUESTION_ID,
    files: ["packages/dispatch/web/src/features/agents/BroadcastSends.tsx"],
    reach: "/agents, the Sends strip's row for a send Dispatch refused",
    reason: `${BROADCAST_REASON} A send still queued has not reached the server at all.`,
    record: false,
    rendered: true,
    surface: "broadcast-send-row",
  },
  {
    cannotCarry: NO_QUESTION_ID,
    files: ["packages/dispatch/web/src/features/agents/BroadcastsPage.tsx"],
    reach: "/agents/broadcasts, a row's one-line body",
    reason: BROADCAST_REASON,
    record: false,
    rendered: true,
    surface: "broadcasts-list-body",
  },
  {
    files: ["packages/dispatch/web/src/features/inbox/Inbox.tsx"],
    reach: "/?show=done, an answered ask's row, its question",
    record: true,
    rendered: true,
    surface: "answers-subject",
  },
  {
    files: ["packages/dispatch/web/src/features/inbox/DonePane.tsx"],
    reach: "/?show=done, an answered ask opened, an answer's text in Your answers and replies",
    record: true,
    rendered: true,
    surface: "answers-answer",
  },
  {
    files: [
      "packages/dispatch/web/src/features/inbox/DonePane.tsx",
      "packages/dispatch/web/src/features/issue-page/NodeRow.tsx",
    ],
    reach:
      "/?show=done, an answered ask opened, an answer's chosen options in Your answers and replies",
    record: true,
    rendered: true,
    surface: "answers-chosen-options",
  },
  {
    files: ["packages/dispatch/web/src/features/inbox/DonePane.tsx"],
    reach: "/?show=done, an answered ask opened, a reply's body in Your answers and replies",
    record: true,
    rendered: true,
    surface: "answers-reply",
  },
  {
    cannotCarry: NO_QUESTION_ID,
    files: ["packages/dispatch/web/src/features/architecture/ComponentDetails.tsx"],
    reach: "/projects/<PROJECT>/architecture, a component's Code & definition prose",
    reason:
      "A component's prose is the architecture model's, read from the repository, not a record of the reference graph - so a `#id` in it declares nothing and names nothing.",
    record: false,
    rendered: true,
    surface: "component-prose",
  },
  {
    cannotCarry: NO_QUESTION_ID,
    files: ["packages/dispatch/web/src/features/architecture/AttachmentLists.tsx"],
    reach: "/projects/<PROJECT>/architecture?view=none, a Not architectural row's reason",
    reason: NOT_ARCHITECTURAL_REASON,
    record: false,
    rendered: true,
    surface: "not-architectural-reason",
  },
  {
    files: ["packages/dispatch/web/src/features/conversation/ConversationCards.tsx"],
    reach: "/issues/<ISSUE>/conversation, a reply turn's body",
    record: true,
    rendered: true,
    surface: "conversation-reply",
  },
  {
    files: ["packages/dispatch/web/src/features/conversation/ConversationCards.tsx"],
    reach: "/issues/<ISSUE>/conversation, a message turn's body",
    record: true,
    rendered: true,
    surface: "conversation-message",
  },
  {
    files: ["packages/dispatch/web/src/features/conversation/ConversationCards.tsx"],
    reach: "/issues/<ISSUE>/conversation, a targeted message turn's body",
    record: true,
    rendered: true,
    surface: "conversation-targeted-message",
  },
  {
    cannotCarry: NO_QUESTION_ID,
    files: ["packages/dispatch/web/src/features/conversation/HandoffTurn.tsx"],
    reach: "/issues/<ISSUE>/conversation, a handoff card opened on its body",
    reason:
      "A handoff is no record of the reference graph (`textSourceKind`): the renderer draws the words its session wrote - each string field, each proof entry, a body that is no JSON object - from the reading the server sends for each (`field_trees`), and is given no `source`, so a `#id` in them names nothing.",
    record: false,
    rendered: true,
    surface: "conversation-handoff-body",
  },
  {
    files: ["packages/dispatch/web/src/features/conversation/HandoffTurn.tsx"],
    reach: "/issues/<ISSUE>/conversation, a handoff card's field of JSON",
    reason:
      "A handoff field that holds an array, an object, a number, a boolean or null is the data its session wrote, not words: it is shown as the JSON it is.",
    record: false,
    rendered: false,
    surface: "conversation-handoff-data",
  },
  {
    files: ["packages/dispatch/web/src/features/conversation/ReplyQuote.tsx"],
    reach: "/issues/<ISSUE>/conversation, the quoted line above a reply",
    record: true,
    rendered: true,
    surface: "reply-quote",
  },
  {
    cannotCarry: {
      forms: ["question-id"],
      why: "A row reads no question map: a `#id` is read against its document's questions, one read for each document, which a row of the outline does not make (`row-references.ts`), so it is drawn as written.",
    },
    files: [
      "packages/dispatch/web/src/features/issue-page/RowText.tsx",
      "packages/dispatch/web/src/features/issue-page/decisions-filter/DecisionsRow.tsx",
      "packages/dispatch/web/src/features/issue-page/threads/RecordEntry.tsx",
    ],
    proof: [
      {
        file: "packages/dispatch/web/src/features/issue-page/decisions-filter/DecisionsFilterBody.drawn.test.tsx",
        test: "a Change's body is drawn through the renderer, its marks gone",
      },
      {
        file: "packages/dispatch/web/src/features/issue-page/decisions-filter/DecisionsFilterBody.drawn.test.tsx",
        test: "a declined ask's note is drawn through the renderer, a reference in it read as its target",
      },
      {
        file: "packages/dispatch/web/src/features/issue-page/decisions-filter/DecisionsFilterBody.drawn.test.tsx",
        test: "a declined ask's note is drawn from the reading the asks read sends",
      },
      {
        file: "packages/dispatch/web/src/features/issue-page/threads/ThreadRecord.test.tsx",
        test: "an opened record draws an entry through the outline's renderer, a reference in it read as its target's name",
      },
    ],
    reach: "/issues/<ISSUE> with the new issue page on, a comment's row in the outline",
    record: true,
    rendered: true,
    surface: "node-row-words",
  },
  {
    files: ["packages/dispatch/web/src/features/issue-page/NodeRow.tsx"],
    reach: "/issues/<ISSUE> with the new issue page on, a child issue's row",
    reason: `${NO_MARKUP_REASON} A child issue's row is its title, which is that one line, as the title bar's is (\`issue-page-title\`).`,
    record: false,
    rendered: false,
    surface: "node-row-child-title",
  },
  {
    cannotCarry: NODE_LINE_NO_QUESTION_ID,
    files: [
      "packages/dispatch/web/src/features/issue-page/node-line.tsx",
      "packages/dispatch/web/src/features/issue-page/threads/ThreadRow.tsx",
    ],
    proof: [
      {
        file: "packages/dispatch/web/src/features/issue-page/NodeRow.drawn.test.tsx",
        test: "a folded branch's line reads a reference as its target's name, and as its author's words until it resolves",
      },
      {
        file: "packages/dispatch/web/src/features/issue-page/threads/ThreadRow.test.tsx",
        test: "a row's first line reads a reference in its root's words as its target's name",
      },
    ],
    reach: "/issues/<ISSUE> with the new issue page on, a folded branch's one line",
    reason: `A folded branch is one line, its node's first line, cut by R1's first-line rule with its ellipsis and drawn beside the count of what it holds. ${PLAIN_WORDS_REASON}`,
    record: true,
    rendered: false,
    surface: "node-row-first-line",
  },
  {
    cannotCarry: NODE_LINE_NO_QUESTION_ID,
    files: [
      "packages/dispatch/web/src/features/issue-page/node-line.tsx",
      "packages/dispatch/web/src/features/issue-page/decisions-filter/DecisionsRow.tsx",
    ],
    proof: [
      {
        file: "packages/dispatch/web/src/features/issue-page/NodeRow.drawn.test.tsx",
        test: "a parent line is its parent's projected first line, a reference in it read by its target's name",
      },
      {
        file: "packages/dispatch/web/src/features/issue-page/decisions-filter/DecisionsFilterBody.drawn.test.tsx",
        test: "an entry's parent line reads a reference in its parent's words by its target's name",
      },
    ],
    reach:
      "/issues/<ISSUE>/plan with the new issue page on, a plan task's line naming the statement it serves",
    reason: `A filter's row names a parent it draws no row for on one line, the parent's first line cut by R1's first-line rule, in the words of a link to it. ${PLAIN_WORDS_REASON}`,
    record: true,
    rendered: false,
    surface: "node-row-parent-line",
  },
  {
    files: [
      "packages/dispatch/web/src/features/issue-page/NodeRow.tsx",
      "packages/dispatch/web/src/features/issue-page/decisions-filter/DecisionsFilterBody.tsx",
      "packages/dispatch/web/src/features/issue-page/verification-filter/VerificationFilterBody.tsx",
    ],
    proof: [
      {
        file: "packages/dispatch/web/src/features/issue-page/NodeRow.drawn.test.tsx",
        test: "a numbered step keeps its number in a chip and in a folded line",
      },
      {
        file: "packages/dispatch/web/src/features/issue-page/decisions-filter/DecisionsFilterBody.drawn.test.tsx",
        test: "each statement on the informs line is named within 32 characters",
      },
      {
        file: "packages/dispatch/web/src/features/issue-page/plan-filter/PlanFilterBody.test.tsx",
        test: "under Tasks a step names the statement it serves and, as Also under, every other one by its projected line",
      },
      {
        file: "packages/dispatch/web/src/features/issue-page/verification-filter/VerificationFilterBody.drawn.test.tsx",
        test: "a check under two statements names the other by its words with no mark of markdown",
      },
    ],
    reach:
      "/issues/<ISSUE> with the new issue page on, a plan task's needs chip; /issues/<ISSUE>/plan with it on, under Tasks, a step's needs and Also under chips; /issues/<ISSUE>/verification with it on, a check's \"Also under\" line; /issues/<ISSUE>/decisions with it on, a decision's informs line",
    reason: `A chip is a link to a tie's target, worded with the target's name cut to a chip's room: the chip's address as the projection reads it standing alone, which names its target by the name the page published from its batched read (\`refs/reference-names.tsx\`), itself projected from the target's own words as a title over one record, and a block by the line the store projects beside that name, the first block of its words (\`KnownReferences.lines\`). Under Tasks the Plan view draws each step as the outline's own row, so a step's needs and Also under chips are these chips. The Verification view's "Also under" line, which names the other statements a check is drawn under, names each block as a tie's chip does, by that line cut to a chip's room (\`chipName\`), read off the store with no projection of its own, as words alone. The address is no record a \`#id\` could name a question of. ${PLAIN_WORDS_REASON}`,
    record: false,
    rendered: false,
    surface: "node-row-chip",
  },
  {
    cannotCarry: NODE_LINE_NO_QUESTION_ID,
    files: ["packages/dispatch/web/src/features/issue-page/IssueTree.tsx"],
    proof: {
      file: "packages/dispatch/web/src/features/issue-page/IssueTree.test.tsx",
      test: "a crumb reads a reference in its node's line as its target's name, and as its author's words until it resolves",
    },
    reach:
      "/issues/<ISSUE> with the new issue page on, below 1024 px, the crumb line above a node zoomed into",
    reason: `A crumb above a zoom names a node on one line, as a button: its first line cut by R1's first-line rule with its ellipsis, and its kind's word where its words hold none. ${PLAIN_WORDS_REASON}`,
    record: true,
    rendered: false,
    surface: "outline-crumb",
  },
  {
    cannotCarry: NODE_LINE_NO_QUESTION_ID,
    files: ["packages/dispatch/web/src/features/issue-page/IssuePins.tsx"],
    proof: {
      file: "packages/dispatch/web/src/features/issue-page/IssueMargin.test.tsx",
      test: "a pin's line reads an issue reference as its key alone",
    },
    reach: "/issues/<ISSUE> with the new issue page on, Details' Pinned section",
    reason: `A pin names its record on one line, its first line cut by R1's rule. ${PLAIN_WORDS_REASON}`,
    record: true,
    rendered: false,
    surface: "issue-pin",
  },
  {
    files: ["packages/dispatch/web/src/features/issue-page/history-entries.tsx"],
    reach: "/issues/<ISSUE>/activity with the new issue page on, a turn in Details' History",
    record: true,
    rendered: true,
    surface: "issue-page-history-turn",
  },
  {
    cannotCarry: NO_QUESTION_ID,
    files: ["packages/dispatch/web/src/features/issue-page/HistoryHandoff.tsx"],
    reach:
      "/issues/<ISSUE>/activity with the new issue page on, a handoff's opened fields in Details' History, in its own entry or in the entry of the run that reports it",
    reason:
      "A handoff is no record of the reference graph (`textSourceKind`): the renderer draws the words its session wrote - each string field at the top of its body, each proof entry, a body that is no JSON object - from the reading the server sends for each (`field_trees`), and is given no `source`, so a `#id` in them names nothing.",
    record: false,
    rendered: true,
    surface: "issue-page-history-handoff-body",
  },
  {
    files: ["packages/dispatch/web/src/features/issue-page/HistoryHandoff.tsx"],
    reach:
      "/issues/<ISSUE>/activity with the new issue page on, a handoff's field of data in Details' History, in its own entry or in the entry of the run that reports it",
    reason:
      "A handoff field that holds a list, an object, a number, a boolean or null is the data its session wrote, not words: a list is drawn as one numbered entry for each item and an object as each key with its value, each value inside them by the same rule, to 8 levels of lists and objects, past which the rest of the value is its JSON text in a box, and a string inside them, a number, a boolean or null as its plain text.",
    record: false,
    rendered: false,
    surface: "issue-page-history-handoff-data",
  },
  {
    cannotCarry: NODE_LINE_NO_QUESTION_ID,
    files: ["packages/dispatch/web/src/features/issue-page/history-entries.tsx"],
    proof: {
      file: "packages/dispatch/web/src/features/issue-page/IssueHistory.test.tsx",
      test: "a block's line in the history reads a reference to an issue as its key",
    },
    reach:
      "/issues/<ISSUE>/activity with the new issue page on, the line of a repaired or refused block in Details' History",
    reason: `A line of the history names a block by the one line of the node that carries it, its first line cut by the page's first-line rule. ${PLAIN_WORDS_REASON}`,
    record: true,
    rendered: false,
    surface: "issue-page-history-block",
  },
  {
    cannotCarry: NODE_LINE_NO_QUESTION_ID,
    files: ["packages/dispatch/web/src/features/issue-page/plan-filter/PlanFilterBody.tsx"],
    proof: {
      file: "packages/dispatch/web/src/features/issue-page/plan-filter/PlanFilterBody.test.tsx",
      test: "a cycle names a task by its projected line, not its stored marks",
    },
    reach:
      "/issues/<ISSUE>/plan with the new issue page on, under Tasks, a task's link in the line of steps that need each other",
    reason: `Under Tasks the Plan view names each task of a cycle on one line, as a link in the line of steps that need each other: its first line cut by R1's first-line rule with its ellipsis, and its kind's word where its words hold none, read as the task's folded line in the outline is (\`node-row-first-line\`). ${PLAIN_WORDS_REASON}`,
    record: true,
    rendered: false,
    surface: "plan-task-line",
  },
  {
    cannotCarry: {
      forms: ["question-id"],
      why: "The timeline reads no document's questions, so a `#id` in a task's name names nothing and is drawn as written.",
    },
    files: [
      "packages/dispatch/web/src/features/issue-page/timeline/task-names.tsx",
      "packages/dispatch/web/src/features/issue-page/timeline/TimelineRows.tsx",
    ],
    proof: {
      file: "packages/dispatch/web/src/features/issue-page/timeline/Timeline.test.tsx",
      test: "a task's name is the first sentence of its line as plain words, in its row and the words of the tasks that wait for it, with the whole line as its title",
    },
    reach:
      "/issues/<ISSUE>/plan, the timeline at the top of Plan, and with the new issue page on, the Timeline: a task's name in its row, the task that its \"waits for\", \"Waits for:\", \"Starts when\" and \"no date\" lines name, and each task in a child issue's list of tasks",
    reason: `The timeline names a task by the first sentence of the label its read sends (\`GET /api/v2/issues/{key}/timeline\`), the first line of the task's words, read through this projection for the issue that holds the task, and gives the whole projected line as the name's title; the lines of other tasks that name it, and a child issue's list of tasks, use the same name. ${PLAIN_WORDS_REASON}`,
    record: true,
    rendered: false,
    surface: "timeline-task-name",
  },
  {
    files: ["packages/dispatch/web/src/features/issue-page/timeline/TimelineRows.tsx"],
    reach:
      "/issues/<ISSUE>/plan, the timeline at the top of Plan, and with the new issue page on, the Timeline: a pull request's number and title, and a document's name, on its mark and in a row's links",
    reason:
      "A pull request is no record of this Dispatch: its title is the one line GitHub holds, which the timeline read sends as it is stored. A document is named by its name, a one-line field its writer fills in. Each is shown as the characters it is, as a title is.",
    record: false,
    rendered: false,
    surface: "timeline-output-name",
  },
  {
    files: ["packages/dispatch/web/src/features/issue-page/timeline/TimelineRows.tsx"],
    reach:
      "/issues/<ISSUE>/plan, the timeline at the top of Plan, and with the new issue page on, the Timeline: a child issue's row",
    reason: `${NO_MARKUP_REASON} A child issue's row in the timeline is named by its title, which is that one line, as the title bar's is (\`issue-page-title\`).`,
    record: false,
    rendered: false,
    surface: "timeline-child-title",
  },
  {
    files: ["packages/dispatch/web/src/features/issue-page/spec-filter/SpecFilterBody.tsx"],
    reach: "/issues/<ISSUE>/spec with the new issue page on, a decision cell or because line",
    reason:
      "The Spec view draws what decided a statement as one line of plain text with no markup: a decision's quote, the first sentence of the answer's or the decision's words, and the question an answer answers, each cut to one line by `specDecidedBy` (`spec-filter/spec-decided-by.ts`), which names each reference from the page's published names via `one-line.ts`'s `referenceStandIns` before the view draws the string, rather than mounting `PlainText` or `usePlainHeadline`. It passes no source record: the plain string reads no per-record question map for `#id` references and makes no per-record reads, drawing only from the page's published names.",
    record: false,
    rendered: false,
    surface: "spec-decision-line",
  },
  {
    files: [
      "packages/dispatch/web/src/features/doc/ApprovalChip.tsx",
      "packages/dispatch/web/src/features/issue/ApprovalSteps.tsx",
    ],
    reach: "/projects/<PROJECT>/documents/<SLUG>, the Reviews dialog's reason",
    record: true,
    rendered: true,
    surface: "approval-review-reason",
  },
  {
    files: ["packages/dispatch/web/src/features/ask-body/ask-text.tsx"],
    reach: "/, an ask card's question",
    record: true,
    rendered: true,
    surface: "ask-card-question",
  },
  {
    files: ["packages/dispatch/web/src/features/ask-body/ask-text.tsx"],
    reach: "/, an ask card's edit history",
    record: true,
    rendered: true,
    surface: "ask-edit-history",
  },
  {
    files: ["packages/dispatch/web/src/features/ask-body/ask-text.tsx"],
    reach: "/, an ask card's earlier answers",
    record: true,
    rendered: true,
    surface: "ask-answer-history",
  },
  {
    files: [
      "packages/dispatch/web/src/features/ask-body/ask-text.tsx",
      "packages/dispatch/web/src/features/activity/EventBody.tsx",
    ],
    reach:
      "/, an ask card's earlier answers, an option one chose; /issues/<ISSUE>/activity, a pinned changed answer's `was:` line",
    record: true,
    rendered: true,
    surface: "earlier-chosen-option",
  },
  {
    files: ["packages/dispatch/web/src/features/ask-body/ask-text.tsx"],
    reach: "/, an answered ask's question and answer",
    record: true,
    rendered: true,
    surface: "answered-ask",
  },
  {
    files: ["packages/dispatch/web/src/features/ask-body/ask-text.tsx"],
    reach: "/, a resolved ask's question and resolution reason",
    record: true,
    rendered: true,
    surface: "resolved-ask",
  },
  {
    files: [
      "packages/dispatch/web/src/features/ask-body/ask-text.tsx",
      "packages/dispatch/web/src/features/issue-page/NodeRow.tsx",
    ],
    reach: "/, an ask option's label and description",
    record: true,
    rendered: true,
    surface: "ask-option-text",
  },
  {
    files: ["packages/dispatch/web/src/features/inbox/AskThread.tsx"],
    reach: "/, a reply under an ask",
    record: true,
    rendered: true,
    surface: "ask-thread-reply",
  },
  {
    files: ["packages/dispatch/web/src/features/ask-body/AskBody.tsx"],
    reach:
      "/, the line under an ask card's Rewrite failed or Rewritten badge below 1280 px, after a Rewrite with instructions",
    reason:
      "Dispatch's server writes a rewrite's reason: the sentence of each rule of what a rewrite keeps that stopped the run, or that the run kept against the person's instructions, then the check's own words, which quote an option's label as the ask holds it; a press the server refused gives its refusal's message. The badge's tooltip draws it as characters, and the line repeats the tooltip: reading it as markdown or resolving references in it would change the quoted label.",
    record: true,
    rendered: false,
    surface: "ask-rewrite-reason",
  },
  {
    files: ["packages/dispatch/web/src/features/inbox/DefinePopover.tsx"],
    reach: '/, an ask card\'s question, Define on words of it, `[data-define-agent="answered"]`',
    reason:
      "The asking session's answer to Define's side question is no record of the reference graph: a definition is none of the four kinds a `TextSource` names (an artifact, an ask, a comment, a message), it is its reader's alone, and Dispatch keeps the answer on the definition's own row and indexes nothing from it - so a `#id` in it declares nothing and names nothing. The popover draws the meaning the model gave and this answer as plain paragraphs of its one muted text, so the answer goes in as the characters the session gave.",
    record: false,
    rendered: false,
    surface: "define-agent-answer",
  },
  {
    files: ["packages/dispatch/web/src/features/inbox/Inbox.tsx"],
    reach: "/, an ask row's one-line question",
    record: true,
    rendered: true,
    surface: "inbox-ask-row",
  },
  {
    files: [
      "packages/dispatch/web/src/features/inbox/useControlName.ts",
      "packages/dispatch/web/src/features/inbox/ask-name.ts",
    ],
    proof: {
      file: "packages/dispatch/web/src/features/inbox/useControlName.test.tsx",
      test: "a #id in an Inbox row's question names the question of its ask in the controls' name",
    },
    reach: "/, the name of an ask row's checkbox, of its Snooze and of the reading column's head",
    reason: `An Inbox row's controls are named in an \`aria-label\`, after the row's owner and the start of its question. ${PLAIN_WORDS_REASON} ${LOAD_STATE_REASON}`,
    record: true,
    rendered: false,
    surface: "inbox-control-name",
  },
  {
    files: ["packages/dispatch/web/src/features/inbox/ReadingPane.tsx"],
    reach: "/, an approval's question in the reading column",
    record: true,
    rendered: true,
    surface: "approval-ask-question",
  },
  {
    files: ["packages/dispatch/web/src/features/inbox/ThreadBody.tsx"],
    reach: "/, a thread turn's body in the reading column",
    record: true,
    rendered: true,
    surface: "inbox-thread-turn",
  },
  {
    files: ["packages/dispatch/web/src/features/inbox/ThreadPane.tsx"],
    reach: "/replies, a thread's subject line",
    record: true,
    rendered: true,
    surface: "my-reply-subject",
  },
  {
    files: [
      "packages/dispatch/web/src/features/inbox/ThreadTitle.tsx",
      "packages/dispatch/web/src/features/inbox/Inbox.tsx",
      "packages/dispatch/web/src/features/inbox/DismissControl.tsx",
    ],
    proof: {
      file: "packages/dispatch/web/src/features/refs/reference-naming.test.tsx",
      test: "a #id in an Inbox thread subject projects as its question where the row names its record",
    },
    reach: "/, a thread row's title",
    record: true,
    rendered: true,
    surface: "inbox-thread-title",
  },
  {
    files: ["packages/dispatch/web/src/features/issue/DecisionsPanel.tsx"],
    reach: "/issues/<ISSUE>/decisions, a decision's heading and paragraphs",
    record: true,
    rendered: true,
    surface: "issue-decision",
  },
  {
    files: ["packages/dispatch/web/src/features/issue/DecisionsPanel.tsx"],
    proof: DECISIONS_PANEL_PROOF,
    reach: "/issues/<ISSUE>/decisions, a link under Open questions",
    reason: `An open question is a link to its ask, worded with the question. ${PLAIN_WORDS_REASON} ${LOAD_STATE_REASON}`,
    record: true,
    rendered: false,
    surface: "issue-open-question",
  },
  {
    files: ["packages/dispatch/web/src/features/issue/ItemMatchList.tsx"],
    proof: {
      file: "packages/dispatch/web/src/features/issue/ItemMatchList.test.tsx",
      test: "a match's first line reads its plain-text projection",
    },
    reach: "An issue address whose short id names several items, a match's link",
    reason: `A match is a link to its item, worded with the first line of the item's text, which the server cuts and reads into a tree. ${PLAIN_WORDS_REASON} ${LOAD_STATE_REASON} A document's first line is its file's name, which has no tree: a name, drawn as the characters it is.`,
    record: true,
    rendered: false,
    surface: "item-match-first-line",
  },
  {
    files: [
      "packages/dispatch/web/src/features/issue/decision-heading.ts",
      "packages/dispatch/web/src/features/issue/DecisionsPanel.tsx",
      "packages/dispatch/web/src/features/margin/DecisionCard.tsx",
      "packages/dispatch/web/src/features/issue-page/DecisionActions.tsx",
    ],
    proof: [
      {
        file: "packages/dispatch/web/src/features/margin/DecisionCard.test.tsx",
        test: "a heading that holds markdown names the card and its link in plain words",
      },
      DECISIONS_PANEL_PROOF,
      {
        file: "packages/dispatch/web/src/features/issue-page/DecisionActions.test.tsx",
        test: "the Change form is named after the heading's plain words",
      },
    ],
    reach:
      "/issues/<ISSUE>/decisions, a waiting decision's Keep and Change; /issues/<ISSUE>/spec, a margin decision card's name and its heading's link",
    reason: `A decision's heading names a write, a form and a card, and words a link to the decision. ${PLAIN_WORDS_REASON} ${LOAD_STATE_REASON}`,
    record: true,
    rendered: false,
    surface: "decision-heading-words",
  },
  {
    files: ["packages/dispatch/web/src/features/issue-page/DecisionActions.tsx"],
    proof: {
      file: "packages/dispatch/web/src/features/issue-page/DecisionActions.test.tsx",
      test: "the Change quotes its block's plain-text projection and anchors to the document's own words",
    },
    reach:
      "/issues/<ISSUE>/decisions with the new issue page on, a waiting decision's Change, the quote over its box",
    reason: `The Change quotes the decision's first block below its heading, the words the change is anchored to, on one line over the box. ${PLAIN_WORDS_REASON} The write still anchors to the decisions document's own words, which the server matches (\`anchor-quote\`). ${LOAD_STATE_REASON}`,
    record: true,
    rendered: false,
    surface: "decision-change-quote",
  },
  {
    cannotCarry: {
      forms: ["question-id"],
      why: "The card is handed the statement's block and none of its document, so no question map is read for the line and a `#id` in it is drawn as written.",
    },
    files: ["packages/dispatch/web/src/features/decision-card/DecisionCard.tsx"],
    proof: {
      file: "packages/dispatch/web/src/features/decision-card/DecisionCard.test.tsx",
      test: "a statement's link reads its first line as plain words",
    },
    reach:
      "/issues/<ISSUE>/decisions, a decision's statement link; /issues/<ISSUE>/spec, a margin decision card's statement link",
    reason: `A statement a decision shaped is a link, worded with the first line of the block's text. ${PLAIN_WORDS_REASON} ${LOAD_STATE_REASON}`,
    record: true,
    rendered: false,
    surface: "decision-statement-line",
  },
  {
    files: ["packages/dispatch/web/src/features/issue/SpecToolbar.tsx"],
    reach: "/issues/<ISSUE>/spec, the options of the version pick (`components/MultiSelect.tsx`)",
    reason: `A version's summary names the version it was given to. ${ONE_LINE_FIELD_REASON}`,
    record: false,
    rendered: false,
    surface: "spec-version-summary",
  },
  {
    files: ["packages/dispatch/web/src/features/artifacts/ArtifactHeader.tsx"],
    reach: "/issues/<ISSUE>/artifacts/<SLUG>, a version's label",
    reason: `A version's summary names the version it was given to. ${ONE_LINE_FIELD_REASON}`,
    record: false,
    rendered: false,
    surface: "artifact-version-summary",
  },
  {
    files: [
      "packages/dispatch/web/src/features/doc/ChangeView.tsx",
      "packages/dispatch/web/src/features/artifacts/ArtifactDetails.tsx",
      "packages/dispatch/web/src/features/doc/ProofDocument.tsx",
      "packages/dispatch/web/src/features/ask-body/EarlierApproval.tsx",
    ],
    reach: "/projects/<PROJECT>/documents/<SLUG>, Compare between two versions",
    reason:
      "A diff shows the exact characters a change swaps, the removed beside the added, so it is drawn as the characters each version holds rather than rendered (R6): a rendered `**` or `[` would hide the change it is. Each version itself is drawn by the document's editor (`document-body`, `document-version-body`).",
    record: false,
    rendered: false,
    surface: "change-view-diff",
  },
  {
    files: [
      "packages/dispatch/web/src/features/credentials/CredentialRecordFacts.tsx",
      "packages/dispatch/web/src/features/credentials/CredentialRequestsSection.tsx",
      "packages/dispatch/web/src/features/credentials/MachineLoginPage.tsx",
      "packages/dispatch/web/src/features/credentials/MachineLoginsSection.tsx",
    ],
    reach: "/credentials/machine, a machine login request's reason",
    reason: `A credential request's reason is what the asking agent typed for it. ${ONE_LINE_FIELD_REASON}`,
    record: false,
    rendered: false,
    surface: "credential-request-reason",
  },
  {
    cannotCarry: NO_QUESTION_ID,
    files: ["packages/dispatch/web/src/features/issue/IssueComponentsLine.tsx"],
    reach: "/issues/<ISSUE>, the header's Components line",
    reason: NOT_ARCHITECTURAL_REASON,
    record: false,
    rendered: true,
    surface: "issue-components-reason",
  },
  {
    files: ["packages/dispatch/web/src/features/margin/DecisionCard.tsx"],
    reach: "/issues/<ISSUE>/spec, a margin decision card's heading and passage",
    record: true,
    rendered: true,
    surface: "margin-decision-passage",
  },
  {
    files: ["packages/dispatch/web/src/features/margin/PinnedTab.tsx"],
    reach: "/issues/<ISSUE>/conversation, pin a turn, then the margin's Pinned tab",
    record: true,
    rendered: true,
    surface: "margin-pinned-conversation",
  },
  {
    cannotCarry: NO_QUESTION_ID,
    files: ["packages/dispatch/web/src/features/margin/ThreadCard.tsx"],
    reach: "/projects/<PROJECT>/documents/<SLUG>, a suggestion card's `<del>` and `<ins>`",
    reason:
      "A suggestion's two sides are a fragment of the comment rather than the comment: the quote is the document's own characters and the replacement is what accepting would write. A diff shows the exact characters it swaps (`ReferenceHostIs host=\"diff\"`), so neither side is a record a `#id` could declare on.",
    record: false,
    rendered: true,
    surface: "margin-suggestion-diff",
  },
  {
    files: ["packages/dispatch/web/src/features/margin/ThreadCard.tsx"],
    reach: "/projects/<PROJECT>/documents/<SLUG>, a thread card's comment body",
    record: true,
    rendered: true,
    surface: "margin-comment-body",
  },
  {
    files: ["packages/dispatch/web/src/features/margin/ThreadCard.tsx"],
    reach: "/projects/<PROJECT>/documents/<SLUG>, a collapsed thread card's preview",
    record: true,
    rendered: true,
    surface: "margin-thread-preview",
  },
  {
    files: [
      "packages/dispatch/web/src/features/margin/ThreadCard.tsx",
      "packages/dispatch/web/src/features/ask-body/AskAnchorLink.tsx",
      "packages/dispatch/web/src/features/inbox/ThreadBody.tsx",
      "packages/dispatch/web/src/features/conversation/MentionComposer.tsx",
      "packages/dispatch/web/src/features/conversation/KeptDraftOffers.tsx",
      "packages/dispatch/web/src/features/margin/CommentsTab.tsx",
      "packages/dispatch/web/src/features/decision-card/DecisionCard.tsx",
      "packages/dispatch/web/src/features/activity/activity-model.ts",
      "packages/dispatch/web/src/features/issue-page/threads/ThreadRecord.tsx",
    ],
    reach: "/projects/<PROJECT>/documents/<SLUG>, the quote over a thread card's comment",
    reason:
      "An anchor's quote is the document's own words at the place a comment or an ask was left, not a text anyone wrote for this surface: the server matches and stores it as the document's flattened text, never its markdown (`pmdoc.FindQuote`), so a mention in the document is already the words it reads as there, and nothing in the quote is markdown to render. It is shown as the characters it is. A decision's quote is the words of its first block's reading, whichever reading it was read by, so it is those words here too.",
    record: false,
    rendered: false,
    surface: "anchor-quote",
  },
  {
    files: ["packages/dispatch/web/src/features/conversation/KeptDraftOffers.tsx"],
    reach: "/issues/<ISSUE>/conversation, a kept draft beside the docked composer's field",
    reason:
      "A kept draft is the reader's own text as the field holds it, not a record and not yet a message: Dispatch has stored nothing of it, and Use it here puts exactly these characters back in the field, which shows them as the characters they are. It is drawn the same way beside the field, so the reader sees what they will take back - a mention as the link they picked, `[@Planner](dispatch://agent/...)` - and reads the message it becomes only once it is sent.",
    record: false,
    rendered: false,
    surface: "kept-draft",
  },
  {
    files: ["packages/dispatch/web/src/features/inbox/ComposeDialog.tsx"],
    proof: {
      file: "packages/dispatch/web/src/features/inbox/ComposeDialog.test.tsx",
      test: "two stopped issue comments at one address show their own text beside the current refusal",
    },
    reach: "/inbox, New message, an earlier unconfirmed send below the editor",
    reason:
      "The dialog shows the text it kept from the editor, not a record read from Dispatch. It preserves the exact characters, including Markdown and delivery commands, so the reader can send the same text again.",
    record: false,
    rendered: false,
    surface: "compose-earlier-send",
  },
  {
    files: [
      "packages/dispatch/web/src/features/doc/ProofDocument.tsx",
      "packages/dispatch/web/src/features/doc/document-references.tsx",
    ],
    reach: "/projects/<PROJECT>/documents/<SLUG>, the document's body",
    reason: EDITOR_REASON,
    record: true,
    rendered: false,
    surface: "document-body",
  },
  {
    files: ["packages/dispatch/web/src/features/doc/VersionView.tsx"],
    reach: "/projects/<PROJECT>/documents/<SLUG>?v=<N>, a past version's body",
    reason: `${EDITOR_REASON} A past version is drawn by the same editor, read-only.`,
    record: true,
    rendered: false,
    surface: "document-version-body",
  },
  {
    files: ["packages/dispatch/web/src/features/doc/ProofDocument.tsx"],
    proof: {
      file: "packages/dispatch/web/src/features/doc/ProofDocument.decisions.test.tsx",
      test: "the open-decision link reads its question's plain-text projection",
    },
    reach: "/projects/<PROJECT>/documents/<SLUG>, the open decision named above the document",
    reason: `The bar above a document names its open decision in a link and in that link's \`title\`. ${PLAIN_WORDS_REASON}`,
    record: true,
    rendered: false,
    surface: "document-open-decision",
  },
  {
    files: ["packages/dispatch/web/src/features/verification/VerificationTab.tsx"],
    reach: "/issues/<ISSUE>/verification, a check's text",
    reason: COMMAND_OUTPUT_REASON,
    record: true,
    rendered: false,
    surface: "check-text",
  },
  {
    files: ["packages/dispatch/web/src/features/verification/VerificationTab.tsx"],
    reach: "/issues/<ISSUE>/verification, a check's negative control",
    reason: COMMAND_OUTPUT_REASON,
    record: true,
    rendered: false,
    surface: "check-negative-control",
  },
  {
    files: ["packages/dispatch/web/src/features/verification/VerificationTab.tsx"],
    reach: "/issues/<ISSUE>/verification, a result's Observed",
    reason: COMMAND_OUTPUT_REASON,
    record: true,
    rendered: false,
    surface: "check-result-observed",
  },
  {
    files: ["packages/dispatch/web/src/features/verification/VerificationTab.tsx"],
    reach: "/issues/<ISSUE>/verification, a result's Negative control",
    reason: COMMAND_OUTPUT_REASON,
    record: true,
    rendered: false,
    surface: "check-result-negative-control",
  },
  {
    files: [
      "packages/dispatch/web/src/features/verification/VerificationTab.tsx",
      "packages/dispatch/web/src/features/activity/activity-model.ts",
      "packages/dispatch/web/src/features/issue/event-description.ts",
    ],
    reach: "/issues/<ISSUE>/verification, a retracted result's reason; the retraction's event line",
    reason: `${COMMAND_OUTPUT_REASON} A retraction's reason is written beside the result it withdraws, in the same hand, and is shown the same way.`,
    record: true,
    rendered: false,
    surface: "check-retraction-reason",
  },
  {
    files: ["packages/dispatch/web/src/features/refs/ReferencedBy.tsx"],
    reach: "/issues/<ISSUE>, the Referenced by panel, a citing comment's excerpt",
    record: true,
    rendered: true,
    surface: "referenced-by-excerpt",
  },
  {
    files: ["packages/dispatch/web/src/features/refs/ReferencedBy.tsx"],
    reach: "/issues/<ISSUE>, the Referenced by panel, a citing issue's title",
    reason: `${NO_MARKUP_REASON} A citing issue, document, component or session is listed by its title or name, which is that one line; a citing block, ask, comment or message is listed by the head of its body, which the renderer draws (\`referenced-by-excerpt\`).`,
    record: false,
    rendered: false,
    surface: "referenced-by-title",
  },
  {
    files: ["packages/dispatch/web/src/features/artifacts/ArtifactsTab.tsx"],
    proof: {
      file: "packages/dispatch/web/src/features/artifacts/ArtifactsTab.test.tsx",
      test: "a references row reads an issue reference in its name as its key alone",
    },
    reach: "/issues/<ISSUE>/artifacts, a References or Referenced by row",
    reason: `A row of the issue's references read is a link to the node at its far end, worded with the name the read gives that node, as the server cut it. Where that name is the head of a comment's, an ask's or a message's text, whose \`#id\` is read against that record, it is drawn through this projection; a document's name, an issue's title and a component's are drawn as the characters they are. ${PLAIN_WORDS_REASON}`,
    record: true,
    rendered: false,
    surface: "artifacts-reference-name",
  },
  {
    files: ["packages/dispatch/web/src/features/people/PersonPage.tsx"],
    proof: [
      {
        file: "packages/dispatch/web/src/features/people/PersonPage.test.tsx",
        test: "a node's line is drawn through the renderer, its marks drawn and a reference read as its target",
      },
      {
        file: "packages/dispatch/web/src/features/people/PersonPage.test.tsx",
        test: "a node's line is drawn from the tree the person nodes read sends of it",
      },
    ],
    reach: "/people/<LOGIN>, a node's line",
    record: true,
    rendered: true,
    surface: "person-node-title",
  },
  {
    cannotCarry: NO_QUESTION_ID,
    files: [
      "packages/dispatch/web/src/features/priorities/PriorityDescription.tsx",
      "packages/dispatch/web/src/features/priorities/priorities-columns.tsx",
    ],
    proof: [
      {
        file: "packages/dispatch/web/src/features/priorities/PrioritiesPage.test.tsx",
        test: "a closed row runs a description's paragraphs together, a reference read as its key",
      },
      {
        file: "packages/dispatch/web/src/features/priorities/PrioritiesPage.test.tsx",
        test: "a closed row draws its description's excerpt from the tree the priorities read sends",
      },
      {
        file: "packages/dispatch/web/src/features/priorities/PriorityDescription.test.tsx",
        test: "the titles the priorities read answers stand in the drawn text and in the first commit that shows the editor, and no reference is read",
      },
      {
        file: "packages/dispatch/web/src/features/doc/drawn-titles.test.ts",
        test: "a one-line excerpt reads the references the read answered by the seed's names",
      },
    ],
    reach: "/priorities/<ID>, the Description editor, and /priorities, a closed row's excerpt",
    reason: `A priority's description is no record of the reference graph: a priority is none of the four kinds a \`TextSource\` names (an artifact, an ask, a comment, a message), and the priority write stores the description as an attribute of the priority and indexes nothing from it - so a \`#id\` in it declares nothing and names nothing. Whole, it is drawn in the documents' editor, as a document's body is: ${EDITOR_REASON} The priorities read resolves the references each description cites in one batched read (\`description_references\`), so until that editor is built the renderer draws the text in the editor's own boxes, as the editor will draw it (\`MarkdownBody\`'s \`editor\` variant): each reference the read answered as the title the editor draws over it, and every other as its words, as the editor draws one until its title is read. Neither reads a reference the read answered. A closed row of the priorities table shows its start, each reference the same read answered named by that answer (\`PlainText\`'s \`names\`): ${PLAIN_WORDS_REASON}`,
    record: false,
    rendered: false,
    surface: "priority-description",
  },
  {
    cannotCarry: {
      forms: ["worded-link"],
      why: "A body draws a card only when it is one reference and nothing else (`Unfurl.tsx`'s `soleReference`), and a worded link's words are words of the body's own, so a body that holds one draws no card. The worded link is held on every other rendered surface.",
    },
    files: ["packages/dispatch/web/src/features/refs/MarkdownBody.tsx"],
    reach:
      "Any rendered body whose text is nothing but references, `.dispatch-markdown` + the card after a body of one reference",
    record: true,
    rendered: true,
    surface: "body-reference-cards",
  },
  {
    files: ["packages/dispatch/web/src/features/refs/Unfurl.tsx"],
    reach: "A Dispatch reference card under a body, its two rendered lines",
    record: true,
    rendered: true,
    surface: "dispatch-reference-card",
  },
  {
    files: ["packages/dispatch/web/src/features/refs/Unfurl.tsx"],
    reach:
      "A Dispatch reference card under a body, its first line while the target's title loads and for a target that has none",
    reason:
      "A card names its target by its title, and by the reference as the body wrote it while the title loads and where the target has none (a session Dispatch knows with no title of its own). A card is drawn only under a body that is one reference and nothing else (`referenceCard`), so what the body wrote is one address, issue key or `#id`, never a link's words: a name, which holds no markdown, so it is shown as the characters it is - the words written, as R8 reads an unresolved reference.",
    record: true,
    rendered: false,
    surface: "reference-card-words",
  },
  {
    files: ["packages/dispatch/web/src/features/refs/Unfurl.tsx"],
    proof: [
      {
        file: "packages/dispatch/web/src/features/refs/Unfurl.test.tsx",
        test: "Unfurl renders a GitHub issue's body formatted, on one run of text, with no syntax",
      },
      {
        file: "packages/dispatch/web/src/features/refs/Unfurl.test.tsx",
        test: "Unfurl links a GitHub pull request's card to the URL the body wrote",
      },
    ],
    reach: "A GitHub issue or pull-request card under a body",
    reason:
      "A GitHub issue or pull request is no record of this Dispatch and no `dispatch://` address names one: the card matches the GitHub URL itself and reads the title and body from GitHub's API, which is the one reader this change does not fold into the shared one.",
    record: false,
    rendered: false,
    surface: "github-reference-card",
  },
  {
    files: [
      "packages/dispatch/web/src/app.tsx",
      "packages/dispatch/web/src/features/refs/RefPreview.tsx",
    ],
    reach: "Hover a reference link anywhere, `#ref-preview`",
    record: true,
    rendered: true,
    surface: "reference-hover-card",
  },
  {
    files: ["packages/dispatch/web/src/features/refs/RefPreview.tsx"],
    reach: "Hover a reference to an ask, `#ref-preview`",
    record: true,
    rendered: true,
    surface: "reference-hover-card-ask",
  },
  {
    files: ["packages/dispatch/web/src/features/search/AskHitStatus.tsx"],
    reach: "Ctrl+K, an ask hit's question and answer",
    record: true,
    rendered: true,
    surface: "search-ask-status",
  },
  {
    files: ["packages/dispatch/web/src/features/search/AskHitStatus.tsx"],
    reach: "Ctrl+K, an ask hit's `Chose …`",
    record: true,
    rendered: true,
    surface: "search-ask-chosen-options",
  },
  {
    files: ["packages/dispatch/web/src/features/search/SearchPalette.tsx"],
    reach: "Ctrl+K, a result row's snippet",
    record: true,
    rendered: true,
    surface: "search-result",
  },
  {
    files: ["packages/dispatch/web/src/features/refs/RefPickerList.tsx"],
    proof: {
      file: "packages/dispatch/web/src/features/refs/useRefPicker.test.tsx",
      test: "a hit's row reads its snippet as its plain words",
    },
    reach:
      "Any box with the picker: `[[` and two letters, a hit's row; ArrowRight on a hit, a block's row",
    reason: `A picker row is an option the reader takes, worded with a hit's matched words or the head of a block's text. ${PLAIN_WORDS_REASON} ${LOAD_STATE_REASON}`,
    record: true,
    rendered: false,
    surface: "ref-picker-row-label",
  },
  {
    files: ["packages/dispatch/web/src/features/agents/AgentMessageComposer.tsx"],
    reach: "/agents, the options of a row composer's issue pick (`components/MultiSelect.tsx`)",
    reason:
      "The shared pick takes each option's label as a string (`optionLabel`) and draws it as the characters it is, so an issue's key and title are that one line; the plain-text projection (`PlainText`) is for a record's own markdown, which a title is not.",
    record: false,
    rendered: false,
    surface: "agent-message-issue-option",
  },
  {
    files: ["packages/dispatch/web/src/features/issue/IssuePage.tsx"],
    reach: "/issues/<ISSUE>, the browser's title bar",
    reason: `${NO_MARKUP_REASON} The title bar holds an issue's key and title.`,
    record: false,
    rendered: false,
    surface: "issue-page-title",
  },
  {
    files: ["packages/dispatch/web/src/features/issue-page/IssueOutlinePage.tsx"],
    reach: "/issues/<ISSUE> with the new issue page, the browser's title bar",
    reason: `${NO_MARKUP_REASON} The title bar holds an issue's key and title.`,
    record: false,
    rendered: false,
    surface: "issue-outline-page-title",
  },
  {
    files: ["packages/dispatch/web/src/features/document/DocumentPage.tsx"],
    reach: "/projects/<PROJECT>/documents/<SLUG>, the browser's title bar",
    reason: `${NO_MARKUP_REASON} The title bar holds a document's name.`,
    record: false,
    rendered: false,
    surface: "document-page-title",
  },
  {
    files: ["packages/dispatch/web/src/features/artifacts/AgentArtifactPage.tsx"],
    reach: "/agents/<SESSION>/artifacts/<SLUG>, the browser's title bar",
    reason: `${NO_MARKUP_REASON} The title bar holds an artifact's name.`,
    record: false,
    rendered: false,
    surface: "agent-artifact-page-title",
  },
  {
    files: [
      "packages/dispatch/web/src/features/inbox/question-label.ts",
      "packages/dispatch/web/src/features/inbox/useAskAnswerForm.ts",
      "packages/dispatch/web/src/features/inbox/AskThread.tsx",
      "packages/dispatch/web/src/features/ask-body/DeclineControl.tsx",
      "packages/dispatch/web/src/features/issue/CreateIssueDialog.tsx",
    ],
    proof: {
      file: "packages/dispatch/web/src/features/inbox/question-label.test.tsx",
      test: "an answer's label reads the question's plain-text projection",
    },
    reach: "Any route, the Writes indicator's line for a write that is out",
    reason:
      "A write's label is one line the Writes indicator and its refusals read as text, naming which write this is, so it holds no markup. An ask's question is markdown, so a label on an ask draws the question's plain-text projection (`usePlainHeadline`, through `useQuestionLabel`): the words the card draws, formatting gone and each `dispatch://` address read as its target's name, never the question's source. An issue's title is one line of text already, so a new issue's label holds it as the characters it is.",
    record: false,
    rendered: false,
    surface: "write-label",
  },
  {
    files: ["packages/dispatch/web/src/features/delivery/DeliverySettingsForm.tsx"],
    reach: "/settings, the Production jobs box",
    reason: SETTINGS_REASON,
    record: false,
    rendered: false,
    surface: "delivery-production-jobs",
  },
  {
    files: ["packages/dispatch/web/src/features/delivery/DeliverySettingsForm.tsx"],
    reach: "/settings, the Population authors box",
    reason: SETTINGS_REASON,
    record: false,
    rendered: false,
    surface: "delivery-population-authors",
  },
  {
    files: ["packages/dispatch/web/src/features/delivery/DeliverySettingsForm.tsx"],
    reach: "/settings, the Excluded repositories box",
    reason: SETTINGS_REASON,
    record: false,
    rendered: false,
    surface: "delivery-excluded-repos",
  },
];
