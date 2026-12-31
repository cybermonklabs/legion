import { test, expect } from "bun:test";
import { waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import type { ReactNode } from "react";
import { commentDeliveryFields } from "../../__tests__/comment-fixture";
import { answerIssueComments } from "../../__tests__/send-answers";
import { ApiError } from "../../api/client";
import type { Artifact, Ask, Comment, InboxRow } from "../../api/types";
import { ApprovalRequestReview } from "./ApprovalRequestReview";
import { AskCard } from "./AskCard";
import { AskCardHeadFrame } from "./AskCardHeadFrame";
import { answerDraft } from "./answer-drafts";
import { answeredAsk, installAskCardApiMocks, renderCard, thread } from "./ask-card-fixture";
import { AskAnswerWritesContext, useOutstandingAnswerWrites } from "./outstanding-answers";
installAskCardApiMocks();
function approvalAsk(approval: Partial<NonNullable<Ask["approval"]>> = {}): Ask {
  return answeredAsk({
    answer: null,
    approval: {
      artifact_id: "artifact-1",
      documents: null,
      name: "spec.md",
      requested_version: 12,
      version: 12,
      ...approval,
    },
    approval_artifact: { name: "spec.md", primary: true, project: "CORE", slug: "spec-md" },
    kind: "approval",
    options: [{ label: "Approve" }, { label: "Request changes" }],
    question: "Approve spec.md (version 12)?",
    state: "open",
  });
}
const NOTE_DOCUMENTS = [
  {
    artifact: noteDocument("ask-a"),
    document: { artifact_id: "artifact-1", name: "spec.md", requested_version: 12, version: 12 },
    state: "awaiting" as const,
  },
];

function noteDocument(askId: string): Artifact {
  return {
    approval: { ask_id: askId, carries_version: null, latest_version: 12, state: "awaiting" },
    created_at: "2026-10-01T00:00:00Z",
    created_by: { id: "alice", kind: "user" },
    id: "artifact-1",
    issue_key: "CORE-1",
    kind: "doc",
    name: "spec.md",
    primary: true,
    project: "CORE",
    ref_key: "CORE-1/spec-md",
    session_id: null,
    slug: "spec-md",
    versions: [],
  };
}

function NoteWrites({ children }: { children: ReactNode }): ReactNode {
  const writes = useOutstandingAnswerWrites();
  return <AskAnswerWritesContext value={writes}>{children}</AskAnswerWritesContext>;
}

type FootDocuments = Parameters<typeof ApprovalRequestReview>[0]["documents"];
function approvalNoteCard(
  ask: Ask,
  onAnswered: () => void,
  {
    approvalAwaits,
    documents = NOTE_DOCUMENTS,
  }: { approvalAwaits?: boolean; documents?: FootDocuments } = {}
): ReactNode {
  return (
    <NoteWrites>
      <AskCard
        approvalAwaits={approvalAwaits}
        approvalFoot={({ held, note, refusal }) => (
          <ApprovalRequestReview
            artifact={noteDocument(ask.id)}
            ask={ask as unknown as InboxRow}
            documents={documents}
            held={held}
            note={note}
            noteRefusal={refusal}
            onAnswered={onAnswered}
          />
        )}
        ask={ask}
        documents={null}
        getAskThread={async () => thread(ask)}
        headFrame={AskCardHeadFrame}
        head={{
          issue: { status: "in_progress", title: "Ledger cluster move" },
          priority: { priority: null, priority_from: null, resolved_priority: null },
        }}
        initialThread={thread(ask)}
      />
    </NoteWrites>
  );
}
function askReply(id: string, createdAt: string): Comment {
  return {
    anchor: null,
    ask_id: "ask-1",
    author: { id: "session-1", kind: "session" },
    body: `Reply ${id}`,
    created_at: createdAt,
    edited_at: null,
    id,
    issue_key: "CORE-1",
    reply_to: null,
    resolved: false,
    resolved_at: null,
    resolved_by: null,
    suggestion: null,
    turn: null,
    ...commentDeliveryFields(),
  };
}
const NOTE = { name: "Note (optional)" } as const;

test("approval reply Retry should keep the different note currently in the box", async () => {
  const user = userEvent.setup();
  const open = { ...approvalAsk(), id: "ask-card-send-retry-draft" };
  const first = "Can you explain the rollout?";
  const second = "The staging result is the reason for this review.";
  const posted = answerIssueComments()
    .mockRejectedValueOnce(new ApiError(409, { error: "Dispatch refused the reply" }))
    .mockImplementation(async (_key, body) => ({ ...askReply("reply-send", "2026-12-01T03:00:00Z"), ask_id: open.id, body: body.body }));
  const drawn = renderCard(approvalNoteCard(open, () => {}));
  const scope = within(drawn.view.container);
  try {
    const box = await scope.findByRole("textbox", NOTE);
    await user.type(box, first);
    await user.click(scope.getByRole("button", { name: "Reply" }));
    const error = await scope.findByRole("alert");
    expect(error).toHaveTextContent("Dispatch refused the reply");
    expect(box).toHaveValue(first);
    await user.clear(box);
    await user.type(box, second);
    expect(answerDraft(open.id)).toBe(second);
    await user.click(within(error).getByRole("button", { name: "Retry" }));
    await waitFor(() => expect(posted).toHaveBeenCalledTimes(2));
    expect(posted.mock.calls.map(([, input]) => input.body)).toEqual([first, first]);
    await waitFor(() => expect(scope.queryByRole("alert")).toBeNull());
    const remaining = { store: answerDraft(open.id), box: (box as HTMLTextAreaElement).value };
    expect(remaining).toEqual({ store: second, box: second });
  } finally {
    drawn.view.unmount();
  }
});
