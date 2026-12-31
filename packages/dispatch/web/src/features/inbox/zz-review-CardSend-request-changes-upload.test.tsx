import { test, expect, spyOn } from "bun:test";
import { fireEvent, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import type { ReactNode } from "react";
import { answerAskAnswers } from "../../__tests__/send-answers";
import { afterFrameAndTasks } from "../../__tests__/frames";
import { api } from "../../api/client";
import type { Artifact, Ask, InboxRow } from "../../api/types";
import { ApprovalRequestReview } from "./ApprovalRequestReview";
import { AskCard } from "./AskCard";
import { AskCardHeadFrame } from "./AskCardHeadFrame";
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

test("Send request for changes waits for an attachment the reviewer pasted", async () => {
  const user = userEvent.setup();
  const open = { ...approvalAsk(), id: "ask-card-send-upload-draft" };
  const upload = Promise.withResolvers<Awaited<ReturnType<typeof api.uploadArtifact>>>();
  const uploadArtifact = spyOn(api, "uploadArtifact").mockReturnValue(upload.promise);
  const answer = answerAskAnswers().mockImplementation(() => Promise.withResolvers<Ask>().promise);
  const drawn = renderCard(approvalNoteCard(open, () => {}));
  const scope = within(drawn.view.container);
  const reason = "The screenshot shows the failing panel.";
  try {
    await user.click(await scope.findByRole("button", { name: "Request changes" }));
    const box = await scope.findByRole("textbox", { name: "Reason (required)" });
    await user.type(box, reason);
    fireEvent.paste(box, {
      clipboardData: {
        files: [new File([new Uint8Array([137, 80, 78, 71])], "shot.png", { type: "image/png" })],
      },
    });
    await scope.findByText("Uploading file…");
    await waitFor(() => expect(uploadArtifact).toHaveBeenCalledTimes(1));
    const send = scope.getByRole("button", { name: "Send request for changes" });
    await user.click(send);
    await afterFrameAndTasks();
    const premature = answer.mock.calls.length;
    upload.resolve({ artifact: { name: "shot.png", slug: "shot-png" }, version: { number: 1 } } as never);
    expect(premature, JSON.stringify(answer.mock.calls.map(([, input]) => input))).toBe(0);
    await waitFor(() => expect(box).toHaveValue(reason + " ![shot.png](dispatch://CORE-1/artifact/shot-png@v1)"));
    await user.click(send);
    await waitFor(() => expect(answer).toHaveBeenCalledTimes(1));
    expect(answer.mock.calls[0]?.[1]).toMatchObject({ selected: ["Request changes"], text: reason + " ![shot.png](dispatch://CORE-1/artifact/shot-png@v1)" });
  } finally {
    drawn.view.unmount();
    uploadArtifact.mockRestore();
  }
});
