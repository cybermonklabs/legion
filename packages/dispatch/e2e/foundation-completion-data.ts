import type { BaseCitation, CompletionAnchor } from "./foundation-completion";
import { BOARD_TRANSITIONS, DECISION_TRANSITIONS, THREAD_TRANSITIONS } from "./foundation-transition-data";

const revision = "5db63392d6bc885353cf42b1ee9e8aabbc9b494f";
const web = "packages/dispatch/web/src/";
const attachment = `${web}features/architecture/AttachmentLists.tsx`;
const architectureModel = `${web}features/architecture/logic/architecture-model.ts`;
const documentRemoval = `${web}features/artifacts/DocumentWayBack.tsx`;
const credential = `${web}features/credentials/CredentialRequestsSection.tsx`;
const pin: BaseCitation = {
  path: `${web}features/issue/pin-write.ts`,
  excerpt: "dismissed: applyPinStateOperation(state.dismissed ?? [], applied),",
};
const clarification: BaseCitation = {
  path: `${web}features/inbox/useAskAnswerForm.ts`,
  excerpt: "removesRow: () => false,",
};
const attachmentFocus: CompletionAnchor["focus"] = {
  owned: {
    outcome: "the surviving issue link at the original side-list index",
    citations: [
      {
        path: attachment,
        excerpt: "registry.finish(issue.key, leaving.take() !== undefined, accepted);",
      },
      { path: attachment, excerpt: "pendingFocus.current = finished.at;" },
      {
        path: attachment,
        excerpt: 'items[Math.min(at, items.length - 1)]?.querySelector("a")?.focus();',
      },
    ],
  },
  lost: {
    outcome:
      "document body after the outside focus owner is removed while the retry is pending; no focus theft",
    citations: [
      {
        path: attachment,
        excerpt: "leaving.start(true, (node) => registry.inRow(issue.key, node));",
      },
      {
        path: "packages/design/src/shell/roving.ts",
        excerpt:
          'if (!(into instanceof Node) || stays(into, "focus")) return;\n      if (pressed === null || !into.contains(pressed)) leave();',
      },
      {
        path: `${web}features/architecture/ArchitecturePage.test.tsx`,
        excerpt:
          "a write that settles after a live update took away the control the reader moved to leaves the focus on the body",
      },
    ],
  },
};
const noHandoff: BaseCitation = {
  path: "packages/design/src/components/focus-place.ts",
  excerpt:
    "Nothing armed, a loss is answered as the page\n * answered it before it had any hand-off: the focus stays on the body, and nothing scrolls.",
};
const outsideOwner: BaseCitation = {
  path: "packages/design/src/shell/roving.ts",
  excerpt:
    "export function focusOnDocument(): boolean {\n  const focused = document.activeElement;\n  return focused === null || focused === document.body;\n}",
};

export const COMPLETION_ANCHORS: Readonly<Record<string, CompletionAnchor>> = {
  "features/ask-body/AskHeader.tsx::DrawnAskHeader": {
    revision,
    mode: "mounted",
    lifetime: [
      clarification,
      {
        path: `${web}features/ask-body/AskHeader.tsx`,
        excerpt: "function CardAskHeader({",
      },
      {
        path: `${web}features/inbox/useAskAnswerForm.ts`,
        excerpt: 'onSuccess: (_comment, press) => {\n      setAnswerTextOf(press.ask.id, "");',
      },
    ],
  },
  "features/decision-card/DecisionCard.tsx::DecisionCard": {
    revision,
    mode: "mounted",
    lifetime: [
      {
        path: `${web}features/decision-card/DecisionCard.tsx`,
        excerpt: "const acts = decision.waiting_review && !decision.replaced;",
      },
      {
        path: `${web}features/decision-card/DecisionCard.tsx`,
        excerpt: '<div className="@container/decision-card flex gap-x-2" data-decision-card="">',
      },
      {
        path: `${web}features/decision-card/DecisionCard.tsx`,
        excerpt:
          "{ name: agentText.author(decision.kept_by), words: DECISION_STATE_WORDS.kept_by }",
      },
    ],
  },
  "features/credentials/CredentialRequestsSection.tsx::ExpiredRowLines": {
    revision,
    mode: "removed",
    lifetime: [
      {
        path: credential,
        excerpt: "write: ({ recordId }, bounds) => api.dismissCredentialRequest(recordId, bounds),",
      },
      { path: credential, excerpt: "<li key={row.record_id}>" },
      {
        path: "packages/dispatch/e2e/credential-expired.e2e.ts",
        excerpt: "await dismiss.click();\n    await expect(expired).toHaveCount(0);",
      },
    ],
    focus: {
      owned: {
        outcome:
          "document body after Dismiss and its native row are removed; no application handoff",
        citations: [
          {
            path: credential,
            excerpt:
              "onSuccess: (_result, { recordId }, press: WritePress) =>\n      holdThrough(\n        recordId,\n        invalidateWaitingForPaused(queryClient, credentialPendingQuery().queryKey),\n        press\n      ),",
          },
          noHandoff,
          outsideOwner,
        ],
      },
      lost: {
        outcome: "the same outside native focus owner; no application handoff or focus theft",
        citations: [
          { path: credential, excerpt: "onMutate: pressOfWrite," },
          noHandoff,
          outsideOwner,
        ],
      },
    },
  },
  "features/inbox/Inbox.tsx::ShortRowFrame": {
    revision,
    mode: "mounted",
    lifetime: [
      {
        path: `${web}features/inbox/mark-all.ts`,
        excerpt:
          "It takes no row out of the list. Reading and dismissing a thread are separate actions.",
      },
      {
        path: `${web}features/inbox/mark-all.ts`,
        excerpt: "rows: (answer.rows ?? []).map((row) =>",
      },
    ],
  },
  "features/inbox/Inbox.tsx::InboxCardRow": {
    revision,
    mode: "mounted",
    lifetime: [
      clarification,
      {
        path: `${web}features/inbox/Inbox.tsx`,
        excerpt:
          "<AskCard\n        ask={ask}\n        initialThread={{ ask, ...ask.thread }}\n        initialThreadUpdatedAt={threadUpdatedAt}\n        onAnswered={onAnswered}",
      },
    ],
  },
  "features/inbox/ReadingPaneHead.tsx::ReadingPaneHead": {
    revision,
    mode: "mounted",
    lifetime: [
      {
        path: `${web}features/inbox/ReadingPaneHead.tsx`,
        excerpt: "<PriorityControl issueKey={ask.issue_key} priority={issuePriority(ask)} />",
      },
      {
        path: `${web}features/issue/PriorityControl.tsx`,
        excerpt: "write.submit(picked === UNSET ? null : (Number(picked) as IssuePriority));",
      },
    ],
  },
  "features/inbox/ReadingPaneHead.tsx::ThreadPaneHead": {
    revision,
    mode: "mounted",
    lifetime: [
      {
        path: `${web}features/inbox/ThreadPane.tsx`,
        excerpt:
          '<PaneFrame head={<ThreadPaneHead thread={pane.thread} />} label="Selected thread">',
      },
      {
        path: `${web}features/inbox/ThreadBody.tsx`,
        excerpt: "const root = byId.get(thread.thread_id);",
      },
      { path: `${web}features/inbox/ThreadBody.tsx`, excerpt: "onSent={noReturn}" },
    ],
  },
  "features/inbox/ThreadRowCard.tsx::ThreadRowCard": {
    revision,
    mode: "mounted",
    lifetime: [
      {
        path: `${web}features/inbox/ThreadRowCard.tsx`,
        excerpt: "await api.markThreadRead(pressed.thread_id, pressed.reply.created_at, bounds);",
      },
      { path: `${web}features/inbox/ThreadRowCard.tsx`, excerpt: 'data-inbox-thread-card=""' },
    ],
  },
  "features/conversation/ConversationCards.tsx::MessageByline": {
    revision,
    mode: "mounted",
    lifetime: [
      pin,
      {
        path: `${web}features/conversation/ConversationCards.tsx`,
        excerpt: '<MessageByline item={item} layout="flex items-baseline gap-2" />',
      },
    ],
  },
  "features/conversation/HandoffTurn.tsx::HandoffTurn": {
    revision,
    mode: "mounted",
    lifetime: [
      pin,
      {
        path: `${web}features/conversation/HandoffTurn.tsx`,
        excerpt: "actions={<TurnPin onPin={onPin} pinned={pinned} />}",
      },
    ],
  },
  "features/conversation/ReplyTurn.tsx::ReplyTurn": {
    revision,
    mode: "mounted",
    lifetime: [
      {
        path: `${web}features/conversation/ReplyTurn.tsx`,
        excerpt:
          'return (\n    <li\n      aria-current={current ? "true" : undefined}\n      className="flex gap-3 rounded-lg py-1"\n      data-reply=""\n      data-turn={turnID}',
      },
      { path: `${web}features/conversation/ConversationCards.tsx`, excerpt: "key={reply.id}" },
    ],
  },
  "features/issue-page/NodeRow.tsx::NodeRow": {
    revision,
    mode: "mounted",
    lifetime: [
      {
        path: `${web}features/issue-page/NodeRow.tsx`,
        excerpt: "run: () => (item === undefined ? writer.writeOnIssue() : writer.replyTo(item)),",
      },
      { path: `${web}features/issue-page/NodeRow.tsx`, excerpt: "data-row-key={rowKey}" },
      {
        path: `${web}features/issue-page/IssueComposer.tsx`,
        excerpt: "under: { id: reply.id, kind: reply.parentKind },",
      },
    ],
  },
  "features/issue-page/threads/RecordEntry.tsx::RecordEntry": {
    revision,
    mode: "mounted",
    lifetime: [
      {
        path: `${web}features/issue-page/threads/RecordEntry.tsx`,
        excerpt: "data-thread-entry={post.id}",
      },
      {
        path: `${web}features/issue-page/threads/ThreadRecord.tsx`,
        excerpt: 'onReply={() => setOpen({ id: post.id, kind: "reply" })}',
      },
      { path: `${web}features/issue-page/threads/ThreadRecord.tsx`, excerpt: "key={post.id}" },
    ],
  },
  "features/margin/ThreadCard.tsx::ThreadCard": {
    revision,
    mode: "transition",
    transitions: THREAD_TRANSITIONS,
    lifetime: [
      {
        path: `${web}features/margin/useMarginItems.ts`,
        excerpt:
          'if (kind === "resolve") {\n            return { ...comment, resolved: true };\n          }',
      },
      {
        path: `${web}features/margin/useMarginItems.ts`,
        excerpt:
          "sortedThreads.filter((thread) => !(placement.get(thread.key) ?? thread.resolved))",
      },
      {
        path: `${web}features/margin/useMarginItems.ts`,
        excerpt:
          "it between them would remount its card, and the composer and what it holds with it.",
      },
    ],
  },
  "features/agents/AgentsPage.tsx::AgentTargetedMessage": {
    revision,
    mode: "mounted",
    lifetime: [
      {
        path: `${web}features/agents/AgentsPage.tsx`,
        excerpt:
          "write: (delivery, bounds) => api.createMessageDelivery(messageId, delivery, bounds),",
      },
      { path: `${web}features/agents/AgentsPage.tsx`, excerpt: "key={read.message.id}" },
    ],
  },
  "features/agents/AgentsPage.tsx::AgentRow": {
    revision,
    mode: "mounted",
    lifetime: [
      {
        path: `${web}features/agents/AgentsPage.tsx`,
        excerpt:
          "A pin no longer moves a row out of its group\n   *  (D3), but it does move it within one - pinned rows come first - and React moves its node,",
      },
      {
        path: `${web}features/agents/AgentsPage.tsx`,
        excerpt: "data-agent-row={agent.session_id}",
      },
    ],
  },
  "features/agents/BroadcastPage.tsx::BroadcastRecipientRow": {
    revision,
    mode: "mounted",
    lifetime: [
      {
        path: `${web}features/agents/BroadcastPage.tsx`,
        excerpt:
          "<article aria-label={label} className={`rounded-xl border p-3 ${card} ${borderDefault}`}>",
      },
      {
        path: `${web}features/agents/BroadcastPage.tsx`,
        excerpt: 'answeredBy !== undefined || latest?.state === "sent" ? null',
      },
    ],
  },
  "features/delivery/SessionGroupsEditor.tsx::GroupCard": {
    revision,
    mode: "mounted",
    lifetime: [
      {
        path: `${web}features/delivery/SessionGroupsEditor.test.tsx`,
        excerpt:
          "Rename pressed keeps the focus through its write, and once the live update draws the renamed group",
      },
      {
        path: `${web}features/delivery/SessionGroupsEditor.test.tsx`,
        excerpt: 'expect(screen.getByRole("group", { name: "Ship crew" })).toBe(group);',
      },
    ],
  },
  "features/answers/AnswersPage.tsx::AnswerRow": {
    revision,
    mode: "mounted",
    lifetime: [
      {
        path: `${web}features/answers/AnswersPage.tsx`,
        excerpt: 'puts the new answer at the top and marks the old row "Changed since".',
      },
      {
        path: `${web}features/answers/AnswersPage.tsx`,
        excerpt:
          '{row.kind === "answer" && !row.current ? <LabelPill>Changed since</LabelPill> : null}',
      },
    ],
  },
  "features/artifacts/ArtifactHeader.tsx::ArtifactHeader": {
    revision,
    mode: "mounted",
    lifetime: [
      {
        path: `${web}features/artifacts/ArtifactHeader.tsx`,
        excerpt: 'data-testid="artifact-header"',
      },
      {
        path: `${web}features/doc/ApprovalChip.tsx`,
        excerpt: "if (page === null) setRequestChangesOpen(false);",
      },
    ],
  },
  "features/artifacts/ArtifactsTab.tsx::ArtifactRow": {
    revision,
    mode: "removed",
    lifetime: [
      {
        path: documentRemoval,
        excerpt: "removedEvenIfGone(api.deleteArtifact(id, bounds), isArtifactNotFound)",
      },
      {
        path: `${web}features/artifacts/ArtifactsTab.test.tsx`,
        excerpt: "Remove on a document's row sends the delete and the row goes",
      },
      {
        path: `${web}features/artifacts/ArtifactsTab.test.tsx`,
        excerpt: 'expect(screen.queryByTestId("artifact-design-notes")).toBeNull()',
      },
    ],
    focus: {
      owned: {
        outcome:
          "document body after Remove and its native row are removed; no application handoff",
        citations: [
          {
            path: `${web}features/artifacts/ArtifactsTab.tsx`,
            excerpt:
              "<RemoveDocument\n            artifact={artifact}\n            refusal={isClosed ? CLOSED_ISSUE_REMOVE_REFUSAL : null}\n          />",
          },
          {
            path: documentRemoval,
            excerpt: "onRemoved?.(removed);\n      return holdThrough(removed.id, list, press);",
          },
          noHandoff,
          outsideOwner,
        ],
      },
      lost: {
        outcome: "the same outside native focus owner; no application handoff or focus theft",
        citations: [
          { path: documentRemoval, excerpt: "onMutate: pressOfWrite," },
          noHandoff,
          outsideOwner,
        ],
      },
    },
  },
  "features/project/IssueBoard.tsx::IssueCard": {
    revision,
    mode: "transition",
    transitions: BOARD_TRANSITIONS,
    lifetime: [
      {
        path: `${web}features/project/IssueBoard.tsx`,
        excerpt:
          "a status move remounts the article under its new\n  // column, so the old node cannot keep focus;",
      },
    ],
  },
  "features/architecture/AttachmentLists.tsx::UnassignedRow": {
    revision,
    mode: "removed",
    focus: attachmentFocus,
    lifetime: [
      {
        path: attachment,
        excerpt: 'onSave={(ids) => void write.submit({ ids, mode: "explicit" })}',
      },
      {
        path: attachment,
        excerpt: "registry.finish(issue.key, leaving.take() !== undefined, accepted);",
      },
      {
        path: architectureModel,
        excerpt:
          "const unassigned = (tree.unassigned ?? []).filter((row) => row.key !== issue.key);",
      },
    ],
  },
  "features/architecture/AttachmentLists.tsx::NotArchitecturalRow": {
    revision,
    mode: "removed",
    focus: attachmentFocus,
    lifetime: [
      { path: attachment, excerpt: 'onClick={() => void write.submit({ mode: "inherit" })}' },
      {
        path: architectureModel,
        excerpt:
          "const notArchitectural = (tree.not_architectural ?? []).filter((row) => row.key !== issue.key);",
      },
    ],
  },
  "features/architecture/AttachmentLists.tsx::RetiredRow": {
    revision,
    mode: "removed",
    focus: attachmentFocus,
    lifetime: [
      { path: attachment, excerpt: "triggerAriaLabel={`Re-attach ${issue.key} to components`}" },
      {
        path: architectureModel,
        excerpt:
          "const retired = (tree.retired_links ?? []).filter((row) => row.key !== issue.key);",
      },
    ],
  },
  "features/activity/ActivityTab.tsx::ActivityTab": {
    revision,
    mode: "mounted",
    lifetime: [
      pin,
      {
        path: `${web}features/activity/ActivityTab.tsx`,
        excerpt: "const pinned = isPinnedEvent(issueState.dismissed ?? [], item.event.id);",
      },
      { path: `${web}features/activity/ActivityTab.tsx`, excerpt: "key={item.id}" },
    ],
  },
  "features/issue-page/decisions-filter/DecisionsRow.tsx::DecisionsRow": {
    revision,
    mode: "transition",
    transitions: DECISION_TRANSITIONS,
    lifetime: [
      {
        path: `${web}features/issue-page/decisions-filter/DecisionsFilterBody.drawn.test.tsx`,
        excerpt: "a kept decision moves to the reader's own decisions and the focus to the next",
      },
      {
        path: `${web}features/issue-page/decisions-filter/DecisionsFilterBody.drawn.test.tsx`,
        excerpt:
          'expect(rowsOfPart(view, "yours")).toEqual([D("second"), D("kept"), "a-answered", "a-declined"]);',
      },
      {
        path: `${web}features/issue-page/decisions-filter/DecisionsFilterBody.tsx`,
        excerpt:
          "An entry the reader is on can move to another part of the list, and its row is drawn\n  // again there, which drops the focus to the page:",
      },
    ],
  },
  "features/issue-page/history-entries.tsx::Entry": {
    revision,
    mode: "mounted",
    lifetime: [
      pin,
      {
        path: `${web}features/issue-page/history-entries.tsx`,
        excerpt: "const isPinned = pinned(entry.event.id);",
      },
      {
        path: `${web}features/issue-page/history-entries.tsx`,
        excerpt: "onClick={() => onPin(entry.event.id)}",
      },
    ],
  },
  "features/issue-page/history-entries.tsx::HandoffParts": {
    revision,
    mode: "mounted",
    lifetime: [
      pin,
      {
        path: `${web}features/issue-page/history-entries.tsx`,
        excerpt: "const isPinned = recorded !== undefined && pinned(recorded);",
      },
      {
        path: `${web}features/issue-page/history-entries.tsx`,
        excerpt: "data-handoff-line={handoff.id}",
      },
    ],
  },
  "features/issue-page/spec-filter/SpecFilterBody.tsx::Statement": {
    revision,
    mode: "mounted",
    lifetime: [
      {
        path: `${web}features/issue-page/spec-filter/SpecFilterBody.tsx`,
        excerpt: "key={statement.node.id}",
      },
      {
        path: `${web}features/issue-page/spec-filter/SpecFilterBody.tsx`,
        excerpt: 'data-spec-statement=""',
      },
      {
        path: `${web}features/issue-page/IssueComposer.tsx`,
        excerpt: 'under: { id: statement.row, kind: "statement" },',
      },
    ],
  },
  "features/issue-page/spec-filter/SpecFilterBody.tsx::OtherRow": {
    revision,
    mode: "mounted",
    lifetime: [
      {
        path: `${web}features/issue-page/spec-filter/SpecFilterBody.tsx`,
        excerpt: "<OtherRow {...rowProps(node)} key={node.id} node={node} />",
      },
      {
        path: `${web}features/issue-page/IssueComposer.tsx`,
        excerpt: "under: { id: reply.id, kind: reply.parentKind },",
      },
    ],
  },
};

const architectureResponseGate = {
  revision,
  citations: [
    {
      path: "packages/dispatch/e2e/architecture.e2e.ts",
      excerpt: "a components write that settles after a live update took away the control the reader moved to leaves the focus on the body",
    },
    {
      path: "packages/dispatch/e2e/architecture.e2e.ts",
      excerpt: "const response = await route.fetch();\n      answer.resolve(() => route.fulfill({ response }));",
    },
  ],
};

export const COMPLETION_RETRY_GATES: Readonly<Record<string, typeof architectureResponseGate>> = {
  "features/architecture/AttachmentLists.tsx::UnassignedRow": architectureResponseGate,
  "features/architecture/AttachmentLists.tsx::NotArchitecturalRow": architectureResponseGate,
  "features/architecture/AttachmentLists.tsx::RetiredRow": architectureResponseGate,
};
