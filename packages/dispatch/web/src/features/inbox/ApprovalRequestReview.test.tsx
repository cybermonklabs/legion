import { expect, jest, test } from "bun:test";
import { QueryClientProvider, useQuery } from "@tanstack/react-query";
import { act, render, renderHook, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import type { ReactNode } from "react";
import { realClock, tick } from "../../__tests__/fake-clock";
import { noAnswer, refusal } from "../../__tests__/kept-page";
import {
  keptBeforeReload,
  keptWriteOf,
  reloadWith,
  signedInClient,
} from "../../__tests__/reloaded-write";
import { answerAskAnswers } from "../../__tests__/send-answers";
import { specFormRefusal, specFormRefusalBody } from "../../__tests__/spec-form-fixture";
import { userOnFakeClock } from "../../__tests__/user";
import { NoTextError } from "../../api/artifact-version";
import { ApiError, answerAskRequest, NetworkError } from "../../api/client";
import type { PageRead } from "../../api/page-error";
import { DispatchQueryClient } from "../../api/query-client";
import type { Artifact, Ask, InboxRow } from "../../api/types";
import { requestRefusalKey, takeFormRefusalFocus, useRefusalSurface } from "../doc/form-refusals";
import { SEND_DEADLINE_MS, SendStoppedError } from "../writes/keyed-write";
import { PendingWritesIndicator } from "../writes/PendingWritesIndicator";
import { writesOf } from "../writes/write-store";
import { ApprovalRequestReview, useRequestDocuments } from "./ApprovalRequestReview";
import { artifactQueryOptions } from "./PaneDocument";

const S2_APPROVAL =
  "Still sending — Dispatch has not confirmed it yet. It keeps trying, and the approval is recorded once.";
const S3_APPROVAL =
  "Dispatch has not confirmed your approval: it may have been recorded. Retry sends it again. If you retry within 24 hours of the first try, Dispatch keeps it only once. After 24 hours, a Retry is a new write, and it can be recorded twice.";
const S4_APPROVAL =
  "Not sent: this page was closed before your approval went out. Retry sends it again. If you retry within 24 hours of the first try, Dispatch keeps it only once. After 24 hours, a Retry is a new write, and it can be recorded twice.";

const droppedApproval = () =>
  new NetworkError("/api/v1/asks/ask-a/answer", new TypeError("Failed to fetch"));

function leadDocument(): Artifact {
  return {
    approval: { ask_id: "ask-a", carries_version: null, latest_version: 4, state: "awaiting" },
    created_at: "2026-10-01T00:00:00Z",
    created_by: { id: "alice", kind: "user" },
    id: "artifact-1",
    issue_key: "CORE-1",
    kind: "doc",
    name: "spec.md",
    primary: true,
    project: "CORE",
    ref_key: "CORE-1/spec",
    session_id: null,
    slug: "spec",
    versions: [],
  };
}

function approvalRow(version = 4): InboxRow {
  return {
    answer: null,
    approval: {
      artifact_id: "artifact-1",
      documents: [
        { artifact_id: "artifact-1", name: "spec.md", requested_version: 4, version },
        { artifact_id: "artifact-v", name: "verification.md", requested_version: 2, version: 2 },
      ],
      name: "spec.md",
      requested_version: 4,
      version,
    },
    asked_by: { id: "alice", kind: "user" },
    body: "Approve spec.md at version 4?",
    created_at: "2026-10-02T09:00:00Z",
    edited_at: "2026-10-02T09:00:00Z",
    id: "ask-a",
    issue_key: "CORE-1",
    kind: "approval",
    options: [{ label: "Approve" }, { label: "Request changes" }],
    owner: { issue_key: "CORE-1", kind: "issue", title: "Ship it" },
    project: "CORE",
    ref: "/issues/CORE-1/docs/spec",
    state: "open",
    urgency: "normal",
  } as unknown as InboxRow;
}

const currentRead: PageRead = {
  ended: { error: null },
  fetchStatus: "idle",
  kind: "current",
  refetch: () => Promise.reject(new Error("a current read is not asked again")),
  replaced: false,
  stateNow: () => ({ kind: "current", replaced: false }),
};

const waitingDocuments = [
  {
    document: { artifact_id: "artifact-1", name: "spec.md", requested_version: 4, version: 4 },
    read: currentRead,
    state: "awaiting" as const,
  },
  {
    document: {
      artifact_id: "artifact-v",
      name: "verification.md",
      requested_version: 2,
      version: 2,
    },
    read: currentRead,
    state: "awaiting" as const,
  },
];

function ReviewFromReads({ version }: { version?: number }): ReactNode {
  const ask = approvalRow(version);
  const documents = useRequestDocuments(ask.approval, false);
  const lead = useQuery({ ...artifactQueryOptions("artifact-1"), enabled: false }).data;
  return lead === undefined ? null : (
    <ApprovalRequestReview
      artifact={lead}
      ask={ask}
      documents={documents}
      onAnswered={() => undefined}
    />
  );
}

function leadDocumentAt(number: number): Artifact {
  return {
    ...leadDocument(),
    versions: [
      {
        authors: [{ id: "alice", kind: "user" }],
        created_at: "2026-10-01T00:00:00Z",
        named: false,
        number,
        summary: null,
      },
    ],
  };
}

const UNREAD_DOCUMENTS = [
  [
    "of a newer version than the text shown, while that text may be old,",
    "artifact-1",
    3,
    noAnswer,
    "This request is for a newer version than the text shown here, which could not be refreshed. You can approve it once the text refreshes.",
  ],
  [
    "of a newer version than the text shown, while that version loads,",
    "artifact-1",
    3,
    undefined,
    "This request is for a newer version than the text shown here. That version is loading now, and you can approve it once it is shown here.",
  ],
  [
    "of a document that can no longer be read",
    "artifact-1",
    4,
    refusal,
    "This document can no longer be read. You can approve it once it can be read again.",
  ],
  [
    "of two documents, whose second one can no longer be read,",
    "artifact-v",
    4,
    refusal,
    "A document of this request can no longer be read. You can approve the request once it can be read again.",
  ],
] as const;

test.each(UNREAD_DOCUMENTS)(
  "the Inbox's Approve %s sends nothing by pointer or key, nor does the Retry beside it, and both say why",
  async (_what, unread, version, error, why) => {
    const user = userEvent.setup();
    const shown = leadDocumentAt(version);
    const answerAsk = answerAskAnswers().mockRejectedValue(new SendStoppedError());
    const queryClient = new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } });
    queryClient.setQueryData(["whoami"], { event_head: "0", kind: "user", login: "alice" });
    const { queryKey } = artifactQueryOptions(unread);
    queryClient.setQueryData(artifactQueryOptions(shown.id).queryKey, shown);
    for (const number of [3, 4]) {
      queryClient.setQueryData(["artifact", shown.id, "version", number], { markdown: "", number });
    }
    const drawn = (requested: number) => (
      <QueryClientProvider client={queryClient}>
        <ReviewFromReads version={requested} />
      </QueryClientProvider>
    );
    const view = render(drawn(version));
    const read = (queryFn: () => Promise<Artifact>) =>
      act(() => queryClient.fetchQuery({ queryFn, queryKey }).catch(() => undefined));
    try {
      const approve = screen.getByRole("button", { name: "Approve" });
      await user.click(approve);
      const retry = await screen.findByRole("button", { name: "Retry" });
      expect(answerAsk).toHaveBeenCalledTimes(1);

      view.rerender(drawn(4));

      if (error !== undefined) await read(() => Promise.reject(error()));
      const [sight] = screen.getAllByText(why);
      expect(sight?.closest(".sr-only")).toBeNull();
      for (const button of [approve, retry]) {
        expect(button).toHaveAccessibleDescription(why);
        await user.click(button);
        act(() => button.focus());
        await user.keyboard("{Enter}");
        expect(button).toHaveFocus();
      }
      expect(answerAsk).toHaveBeenCalledTimes(1);

      await read(async () => ({ ...leadDocumentAt(4), id: unread }));
      expect(screen.queryByText(why)).toBeNull();
      await user.click(retry);
      expect(answerAsk).toHaveBeenCalledTimes(2);
    } finally {
      writesOf(queryClient).clear();
      view.unmount();
      queryClient.clear();
      answerAsk.mockRestore();
    }
  }
);

test.each([
  {
    drawn: 4,
    name: "the version that the pane shows while that text may be old",
    unanswered: "artifact-1",
  },
  {
    drawn: 4,
    name: "two documents while the read of the second one got no answer",
    unanswered: "artifact-v",
  },
  { drawn: 5, name: "an older version than the one that the pane shows", unanswered: undefined },
  {
    drawn: 5,
    name: "an older version than the one that the pane shows, while that text may be old",
    unanswered: "artifact-1",
  },
  { drawn: 4, name: "a second document newer than its last read", unanswered: undefined },
  {
    drawn: 4,
    file: true,
    name: "a version that Dispatch keeps as a file, with no text to show",
    unanswered: undefined,
  },
])("the Inbox's Approve still sends for $name", async ({ drawn, file = false, unanswered }) => {
  const user = userEvent.setup();
  const shown = leadDocumentAt(drawn);
  const answerAsk = answerAskAnswers().mockRejectedValue(new SendStoppedError());
  const queryClient = new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } });
  queryClient.setQueryData(["whoami"], { event_head: "0", kind: "user", login: "alice" });
  queryClient.setQueryData(artifactQueryOptions(shown.id).queryKey, shown);
  const textKey = ["artifact", shown.id, "version", drawn];
  if (file) {
    await queryClient
      .fetchQuery({ queryFn: () => Promise.reject(new NoTextError("no text")), queryKey: textKey })
      .catch(() => undefined);
  } else queryClient.setQueryData(textKey, { markdown: "", number: drawn });
  queryClient.setQueryData(artifactQueryOptions("artifact-v").queryKey, {
    ...leadDocumentAt(1),
    id: "artifact-v",
  });
  const view = render(
    <QueryClientProvider client={queryClient}>
      <ReviewFromReads />
    </QueryClientProvider>
  );
  try {
    if (unanswered !== undefined) {
      await act(() =>
        queryClient
          .fetchQuery({
            queryFn: () => Promise.reject(noAnswer()),
            queryKey: artifactQueryOptions(unanswered).queryKey,
            staleTime: 0,
          })
          .catch(() => undefined)
      );
    }
    const approve = screen.getByRole("button", { name: "Approve" });
    expect(approve).not.toHaveAttribute("aria-disabled");
    expect(screen.queryByText(/^This request is for a newer version/)).toBeNull();
    act(() => approve.focus());
    await user.keyboard("{Enter}");
    await waitFor(() => expect(answerAsk).toHaveBeenCalledTimes(1));
  } finally {
    writesOf(queryClient).clear();
    view.unmount();
    queryClient.clear();
    answerAsk.mockRestore();
  }
});

test.each([
  ["its document", "artifact-1"],
  ["the second document of its request", "artifact-v"],
])(
  "the Retry of an approval kept through a reload sends nothing while %s can no longer be read",
  async (_what, unread) => {
    const user = userEvent.setup();
    const ask = approvalRow();
    const shown = leadDocumentAt(4);
    const answerAsk = answerAskAnswers().mockImplementation(() => new Promise<never>(() => {}));
    const { key, kept } = await keptBeforeReload({
      label: "Approval of spec.md and verification.md",
      request: answerAskRequest(ask.id, {
        expected_edited_at: ask.edited_at,
        selected: ["Approve"],
      }),
      subject: `approval:${ask.id}`,
    });
    const { client, writes } = reloadWith(key, kept);
    const { queryKey } = artifactQueryOptions(unread);
    client.setQueryData(artifactQueryOptions(shown.id).queryKey, shown);
    const view = render(
      <QueryClientProvider client={client}>
        <ReviewFromReads />
      </QueryClientProvider>
    );
    try {
      const note = await screen.findByText(S3_APPROVAL);
      await act(() =>
        client
          .fetchQuery({ queryFn: () => Promise.reject(refusal()), queryKey, retry: false })
          .catch(() => undefined)
      );
      const retry = within(note.parentElement as HTMLElement).getByRole("button", {
        name: "Retry",
      });
      act(() => retry.focus());
      await user.keyboard("{Enter}");
      expect(retry).toHaveFocus();
      expect(answerAsk).toHaveBeenCalledTimes(1);
    } finally {
      act(() => writes.clear());
      view.unmount();
      answerAsk.mockRestore();
    }
  }
);

test("unknown outcome: past SEND_DEADLINE_MS the Inbox Approve shows Still sending with Stop trying and no Retry, and leaves it when the approval lands", async () => {
  jest.useFakeTimers();
  const user = userOnFakeClock();
  const ask = approvalRow();
  let landing: { promise: Promise<Ask>; resolve: (value: Ask) => void } | undefined;
  const answerAsk = answerAskAnswers().mockImplementation(() => {
    if (landing === undefined) return Promise.reject(droppedApproval());
    return landing.promise;
  });
  const queryClient = signedInClient();
  const answered: string[] = [];
  const view = render(
    <QueryClientProvider client={queryClient}>
      <ApprovalRequestReview
        artifact={leadDocument()}
        ask={ask}
        documents={waitingDocuments}
        onAnswered={(id) => answered.push(id)}
      />
    </QueryClientProvider>
  );

  try {
    await user.click(screen.getByRole("button", { name: "Approve" }));
    await waitFor(() => expect(answerAsk).toHaveBeenCalledTimes(1));

    await tick(SEND_DEADLINE_MS - 1_000);
    expect(screen.queryByText(S2_APPROVAL)).not.toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "Stop trying" })).not.toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "Retry" })).not.toBeInTheDocument();

    await tick(1_000);
    expect(screen.getByRole("status").textContent).toBe(S2_APPROVAL);
    expect(screen.getByRole("button", { name: "Stop trying" })).toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "Retry" })).not.toBeInTheDocument();

    landing = Promise.withResolvers<Ask>();
    await tick(30_000);
    await act(async () => {
      landing?.resolve({} as Ask);
    });
    await waitFor(() => expect(answered).toEqual([ask.id]));
    expect(screen.queryByText(S2_APPROVAL)).not.toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "Stop trying" })).not.toBeInTheDocument();
  } finally {
    writesOf(queryClient).clear();
    view.unmount();
    realClock();
  }
});

test("unknown outcome: after Stop trying the Inbox Approve shows S3 and Retry keeps the original Idempotency-Key", async () => {
  jest.useFakeTimers();
  const user = userOnFakeClock();
  const ask = approvalRow();
  const firstAttempt = Promise.withResolvers<Ask>();
  const answerAsk = answerAskAnswers().mockImplementation(() => firstAttempt.promise);
  const queryClient = signedInClient();
  const answered: string[] = [];
  const view = render(
    <QueryClientProvider client={queryClient}>
      <ApprovalRequestReview
        artifact={leadDocument()}
        ask={ask}
        documents={waitingDocuments}
        onAnswered={(id) => answered.push(id)}
      />
    </QueryClientProvider>
  );

  try {
    await user.click(screen.getByRole("button", { name: "Approve" }));
    await waitFor(() => expect(answerAsk).toHaveBeenCalledTimes(1));
    const originalKey = answerAsk.mock.calls[0]?.[2].key;
    expect(originalKey).toBeTruthy();

    await tick(SEND_DEADLINE_MS);
    await user.click(screen.getByRole("button", { name: "Stop trying" }));
    expect(screen.getByRole("button", { name: "Stopping…" })).toBeInTheDocument();
    await act(async () => {
      firstAttempt.reject(droppedApproval());
    });
    await tick(0);

    const alert = await screen.findByRole("alert");
    expect(alert.querySelector("p")?.textContent).toBe(S3_APPROVAL);
    expect(screen.queryByText(S2_APPROVAL)).not.toBeInTheDocument();

    const callsBeforeRetry = answerAsk.mock.calls.length;
    const retried = Promise.withResolvers<Ask>();
    answerAsk.mockImplementation(() => retried.promise);
    await user.click(within(alert).getByRole("button", { name: "Retry" }));
    await waitFor(() => expect(answerAsk.mock.calls.length).toBe(callsBeforeRetry + 1));
    expect(answerAsk.mock.calls.at(-1)?.[2].key).toBe(originalKey);
    await act(async () => {
      retried.resolve({} as Ask);
    });
    await waitFor(() => expect(answered).toEqual([ask.id]));
    expect(screen.queryByRole("alert")).not.toBeInTheDocument();
  } finally {
    writesOf(queryClient).clear();
    view.unmount();
    realClock();
  }
});

test("unknown outcome: after a reload interrupted a sent approval, Inbox Approve shows S3 beside one Pending changes row with no alert, and Retry keeps the original key", async () => {
  jest.useFakeTimers();
  const user = userOnFakeClock();
  const ask = approvalRow();
  const doc = leadDocument();
  const pending = Promise.withResolvers<Ask>();
  const answerAsk = answerAskAnswers().mockImplementation(() => pending.promise);

  const beforeClient = signedInClient();
  const before = render(
    <QueryClientProvider client={beforeClient}>
      <ApprovalRequestReview
        artifact={doc}
        ask={ask}
        documents={waitingDocuments}
        onAnswered={() => undefined}
      />
    </QueryClientProvider>
  );
  let originalKey = "";
  let kept: Record<string, unknown> = {};
  try {
    await user.click(screen.getByRole("button", { name: "Approve" }));
    await waitFor(() => expect(answerAsk).toHaveBeenCalledTimes(1));
    originalKey = answerAsk.mock.calls[0]?.[2].key ?? "";
    expect(originalKey).toBeTruthy();

    kept = keptWriteOf(originalKey);
    expect(kept.subject).toBe(`approval:${ask.id}`);
    expect(kept.carried).toBe("POST");
  } finally {
    writesOf(beforeClient).clear();
    before.unmount();
  }

  const { client: afterClient, writes: afterWrites } = reloadWith(originalKey, kept);
  const answered: string[] = [];

  const renderPage = (showReview: boolean) => (
    <QueryClientProvider client={afterClient}>
      <PendingWritesIndicator />
      {showReview ? (
        <ApprovalRequestReview
          artifact={doc}
          ask={ask}
          documents={waitingDocuments}
          onAnswered={(id) => answered.push(id)}
        />
      ) : null}
    </QueryClientProvider>
  );

  const page = render(renderPage(true));
  try {
    const note = await screen.findByText(S3_APPROVAL);
    expect(note).toBeInTheDocument();
    expect(screen.queryByRole("alert")).toBeNull();
    expect(screen.queryByRole("status")).toBeNull();
    const corner = screen.getByTestId("pending-writes");
    expect(within(corner).getAllByRole("listitem")).toHaveLength(1);
    expect(
      within(corner).getByText(/^Not confirmed: Approval of spec\.md and verification\.md/)
    ).toBeInTheDocument();
    expect(within(corner).queryByRole("alert")).toBeNull();
    expect(screen.getAllByRole("button", { name: "Discard" })).toHaveLength(2);

    page.rerender(renderPage(false));
    expect(within(screen.getByTestId("pending-writes")).getAllByRole("listitem")).toHaveLength(1);
    expect(screen.queryByRole("alert")).toBeNull();

    page.rerender(renderPage(true));
    const again = await screen.findByText(S3_APPROVAL);
    expect(screen.queryByRole("alert")).toBeNull();
    expect(within(screen.getByTestId("pending-writes")).getAllByRole("listitem")).toHaveLength(1);

    const retried = Promise.withResolvers<Ask>();
    answerAsk.mockImplementation(() => retried.promise);
    await user.click(
      within(again.parentElement as HTMLElement).getByRole("button", { name: "Retry" })
    );
    await waitFor(() => expect(answerAsk).toHaveBeenCalledTimes(2));
    expect(answerAsk.mock.calls[1]?.[2].key).toBe(originalKey);
    await act(async () => {
      retried.resolve({} as Ask);
    });
    await waitFor(() => expect(answered).toEqual([ask.id]));
    expect(screen.queryByText(S3_APPROVAL)).toBeNull();
    expect(screen.queryByRole("alert")).not.toBeInTheDocument();
    expect(screen.queryByTestId("pending-writes")).toBeNull();
    expect(afterWrites.rows()).toEqual([]);
  } finally {
    afterWrites.clear();
    page.unmount();
    realClock();
  }
});

test("nothing went out: a kept approval interrupted before any request went out says Not sent and its Retry sends it", async () => {
  jest.useFakeTimers();
  const user = userOnFakeClock();
  const ask = approvalRow();
  const doc = leadDocument();
  const answerAsk = answerAskAnswers().mockResolvedValue({} as Ask);

  const beforeClient = signedInClient();
  const beforeWrites = writesOf(beforeClient);
  beforeWrites.holdFor("alice");
  const before = render(
    <QueryClientProvider client={beforeClient}>
      <ApprovalRequestReview
        artifact={doc}
        ask={ask}
        documents={waitingDocuments}
        onAnswered={() => undefined}
      />
    </QueryClientProvider>
  );
  let originalKey = "";
  let kept: Record<string, unknown> = {};
  try {
    await user.click(screen.getByRole("button", { name: "Approve" }));
    await waitFor(() => expect(beforeWrites.rows()).toHaveLength(1));
    expect(answerAsk).not.toHaveBeenCalled();

    originalKey = beforeWrites.rows()[0]?.key ?? "";
    kept = keptWriteOf(originalKey);
    expect(kept.carried).toBeNull();
    expect(kept.sent).toBe(false);
    expect(kept.subject).toBe(`approval:${ask.id}`);
  } finally {
    beforeWrites.clear();
    before.unmount();
  }

  const { client: afterClient, writes: afterWrites } = reloadWith(originalKey, kept);
  const answered: string[] = [];
  const after = render(
    <QueryClientProvider client={afterClient}>
      <ApprovalRequestReview
        artifact={doc}
        ask={ask}
        documents={waitingDocuments}
        onAnswered={(id) => answered.push(id)}
      />
    </QueryClientProvider>
  );
  try {
    const note = await screen.findByText(S4_APPROVAL);
    expect(screen.queryByRole("alert")).toBeNull();
    expect(screen.queryByRole("status")).toBeNull();
    expect(screen.getByRole("button", { name: "Discard" })).toBeInTheDocument();

    const retried = Promise.withResolvers<Ask>();
    answerAsk.mockImplementation(() => retried.promise);
    await user.click(
      within(note.parentElement as HTMLElement).getByRole("button", { name: "Retry" })
    );
    await waitFor(() => expect(answerAsk).toHaveBeenCalledTimes(1));
    expect(answerAsk.mock.calls[0]?.[0]).toBe(ask.id);
    expect(answerAsk.mock.calls[0]?.[1]).toEqual({
      expected_edited_at: "2026-10-02T09:00:00Z",
      selected: ["Approve"],
    });
    expect(answerAsk.mock.calls[0]?.[2].key).toBe(originalKey);
    await act(async () => {
      retried.resolve({} as Ask);
    });
    await waitFor(() => expect(answered).toEqual([ask.id]));
  } finally {
    afterWrites.clear();
    after.unmount();
    realClock();
  }
});

test("a kept approval's Retry holds Approve as Approving… while it is out, and Dispatch's refusal of it is said once, by the column", async () => {
  jest.useFakeTimers();
  const user = userOnFakeClock();
  const ask = approvalRow();
  const doc = leadDocument();
  const answerAsk = answerAskAnswers().mockImplementation(() => new Promise<never>(() => {}));

  const beforeClient = signedInClient();
  const before = render(
    <QueryClientProvider client={beforeClient}>
      <ApprovalRequestReview
        artifact={doc}
        ask={ask}
        documents={waitingDocuments}
        onAnswered={() => undefined}
      />
    </QueryClientProvider>
  );
  let originalKey = "";
  let kept: Record<string, unknown> = {};
  try {
    await user.click(screen.getByRole("button", { name: "Approve" }));
    await waitFor(() => expect(answerAsk).toHaveBeenCalledTimes(1));
    originalKey = answerAsk.mock.calls[0]?.[2].key ?? "";
    kept = keptWriteOf(originalKey);
  } finally {
    writesOf(beforeClient).clear();
    before.unmount();
  }

  const { client: afterClient, writes: afterWrites } = reloadWith(originalKey, kept);
  const page = render(
    <QueryClientProvider client={afterClient}>
      <PendingWritesIndicator />
      <ApprovalRequestReview
        artifact={doc}
        ask={ask}
        documents={waitingDocuments}
        onAnswered={() => undefined}
      />
    </QueryClientProvider>
  );
  try {
    const note = await screen.findByText(S3_APPROVAL);
    expect(screen.queryByRole("alert")).toBeNull();
    const retried = Promise.withResolvers<Ask>();
    answerAsk.mockImplementation(() => retried.promise);
    await user.click(
      within(note.parentElement as HTMLElement).getByRole("button", { name: "Retry" })
    );
    await waitFor(() => expect(answerAsk).toHaveBeenCalledTimes(2));
    expect(answerAsk.mock.calls[1]?.[2].key).toBe(originalKey);

    const approving = screen.getByRole("button", { name: "Approving…" });
    expect(approving).toHaveAttribute("aria-disabled", "true");
    await user.click(approving);
    expect(answerAsk).toHaveBeenCalledTimes(2);

    await act(async () => {
      retried.reject(new ApiError(403, { code: "FORBIDDEN", error: "only a reviewer approves" }));
    });
    await tick(0);
    await waitFor(() =>
      expect(screen.getByRole("alert").textContent).toBe("only a reviewer approves")
    );
    expect(screen.getAllByRole("alert")).toHaveLength(1);
    expect(screen.queryByTestId("pending-writes")).toBeNull();
    expect(afterWrites.rows()).toEqual([]);
    expect(screen.getByRole("button", { name: "Approve" })).not.toHaveAttribute("aria-disabled");
  } finally {
    afterWrites.clear();
    page.unmount();
    realClock();
  }
});

test("a kept approval's refused own Retry is the column's one alert, in Dispatch's words, and no alert of Pending changes", async () => {
  jest.useFakeTimers();
  const user = userOnFakeClock();
  const ask = approvalRow();
  const doc = leadDocument();
  const answerAsk = answerAskAnswers().mockImplementation(() => new Promise<never>(() => {}));

  const beforeClient = signedInClient();
  const before = render(
    <QueryClientProvider client={beforeClient}>
      <ApprovalRequestReview
        artifact={doc}
        ask={ask}
        documents={waitingDocuments}
        onAnswered={() => undefined}
      />
    </QueryClientProvider>
  );
  let originalKey = "";
  let kept: Record<string, unknown> = {};
  try {
    await user.click(screen.getByRole("button", { name: "Approve" }));
    await waitFor(() => expect(answerAsk).toHaveBeenCalledTimes(1));
    originalKey = answerAsk.mock.calls[0]?.[2].key ?? "";
    kept = keptWriteOf(originalKey);
  } finally {
    writesOf(beforeClient).clear();
    before.unmount();
  }

  const { client: afterClient, writes: afterWrites } = reloadWith(originalKey, kept);
  const page = render(
    <QueryClientProvider client={afterClient}>
      <PendingWritesIndicator />
      <div data-testid="column">
        <ApprovalRequestReview
          artifact={doc}
          ask={ask}
          documents={waitingDocuments}
          onAnswered={() => undefined}
        />
      </div>
    </QueryClientProvider>
  );
  try {
    const column = screen.getByTestId("column");
    const note = await within(column).findByText(S3_APPROVAL);
    expect(screen.queryByRole("alert")).toBeNull();
    const retried = Promise.withResolvers<never>();
    answerAsk.mockImplementation(() => retried.promise);
    await user.click(
      within(note.parentElement as HTMLElement).getByRole("button", { name: "Retry" })
    );
    await waitFor(() => expect(answerAsk).toHaveBeenCalledTimes(2));
    const words = "this request cannot be approved";
    await act(async () => {
      retried.reject(new ApiError(422, { code: "APPROVAL_INVALID", error: words }));
    });
    await tick(0);
    await waitFor(() => expect(screen.getAllByRole("alert")).toHaveLength(1));
    const alert = screen.getByRole("alert");
    expect(alert.textContent).toContain(words);
    expect(column).toContainElement(alert);
    expect(screen.queryByTestId("pending-writes")).toBeNull();
  } finally {
    afterWrites.clear();
    page.unmount();
    realClock();
  }
});

for (const moved of [true, false]) {
  const outcome = moved
    ? "owes no focus after a move inside main; a later same-key stand-in takes none"
    : "keeps its permission without a move and hands the refusal's focus to Approve";
  test(`a kept approval's Retry pressed with WebKit's focus on main ${outcome}`, async () => {
    jest.useFakeTimers();
    const user = userOnFakeClock();
    const ask = approvalRow();
    const doc = leadDocument();
    const answerAsk = answerAskAnswers().mockImplementation(() => new Promise<never>(() => {}));
    const { key, kept } = await keptBeforeReload({
      label: "Approval of spec.md and verification.md",
      request: answerAskRequest(ask.id, {
        expected_edited_at: ask.edited_at,
        selected: ["Approve"],
      }),
      subject: `approval:${ask.id}`,
    });
    const retried = Promise.withResolvers<Ask>();
    answerAsk.mockReturnValue(retried.promise);
    const { client, writes } = reloadWith(key, kept);
    const draw = (review: boolean, elsewhere: boolean) => (
      <QueryClientProvider client={client}>
        <main tabIndex={-1}>
          {review ? (
            <ApprovalRequestReview
              artifact={doc}
              ask={ask}
              documents={waitingDocuments}
              onAnswered={() => undefined}
            />
          ) : (
            <div data-testid="stand-in">
              <button type="button">Approve</button>
            </div>
          )}
          {elsewhere ? <button type="button">Another question</button> : null}
        </main>
      </QueryClientProvider>
    );
    const page = render(draw(true, true));
    try {
      const note = await screen.findByText(S3_APPROVAL);
      act(() => screen.getByRole("main").focus());
      const retry = within(note.parentElement as HTMLElement).getByRole("button", {
        name: "Retry",
      });
      retry.addEventListener("mousedown", (event) => event.preventDefault(), { once: true });
      await user.click(retry);
      expect(document.activeElement).toBe(screen.getByRole("main"));
      await waitFor(() => expect(answerAsk).toHaveBeenCalledTimes(2));
      expect(answerAsk.mock.calls[1]?.[2].key).toBe(key);
      if (moved) {
        act(() => screen.getByRole("button", { name: "Another question" }).focus());
        page.rerender(draw(true, false));
        expect(document.activeElement).toBe(document.body);
      }
      await act(async () => {
        retried.reject(specFormRefusal());
      });
      expect((await screen.findByRole("alert")).textContent).toBe(specFormRefusalBody.error);

      page.rerender(draw(false, !moved));
      const replacement = renderHook(useRefusalSurface);
      try {
        const root = screen.getByTestId("stand-in");
        const approve = within(root).getByRole("button", { name: "Approve" });
        act(() => {
          if (
            takeFormRefusalFocus(requestRefusalKey(ask.id), replacement.result.current, root, {
              kind: "answerForm",
              restoreDisabled: false,
            })
          ) {
            approve.focus();
          }
        });
        if (moved) {
          expect(document.activeElement).toBe(document.body);
          expect(approve).not.toHaveFocus();
        } else {
          expect(approve).toHaveFocus();
        }
      } finally {
        replacement.unmount();
      }
    } finally {
      writes.clear();
      page.unmount();
      realClock();
    }
  });
}
