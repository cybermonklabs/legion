import { expect, jest, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, render, screen, waitFor, within } from "@testing-library/react";
import { realClock, tick } from "../../__tests__/fake-clock";
import { answerAskAnswers } from "../../__tests__/send-answers";
import { userOnFakeClock } from "../../__tests__/user";
import { NetworkError } from "../../api/client";
import type { Artifact, Ask, InboxRow } from "../../api/types";
import { SEND_DEADLINE_MS } from "../writes/keyed-write";
import { PendingWritesIndicator } from "../writes/PendingWritesIndicator";
import { KEPT_SEND_RESUME_MS } from "../writes/write-storage";
import { writesOf } from "../writes/write-store";
import { ApprovalRequestReview } from "./ApprovalRequestReview";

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
    approval: { ask_id: "ask-a", latest_version: 4, state: "awaiting" },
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

function approvalRow(): InboxRow {
  return {
    answer: null,
    approval: {
      artifact_id: "artifact-1",
      documents: [
        { artifact_id: "artifact-1", name: "spec.md", requested_version: 4, version: 4 },
        { artifact_id: "artifact-v", name: "verification.md", requested_version: 2, version: 2 },
      ],
      name: "spec.md",
      requested_version: 4,
      version: 4,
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

const waitingDocuments = [
  {
    document: { artifact_id: "artifact-1", name: "spec.md", requested_version: 4, version: 4 },
    state: "awaiting" as const,
  },
  {
    document: {
      artifact_id: "artifact-v",
      name: "verification.md",
      requested_version: 2,
      version: 2,
    },
    state: "awaiting" as const,
  },
];

/** Creates a QueryClient signed in as `alice`, matching what the Inbox holds while drawn. */
function signedInClient(): QueryClient {
  const client = new QueryClient({
    defaultOptions: { mutations: { retry: false }, queries: { retry: false } },
  });
  client.setQueryData(["whoami"], { event_head: "0", kind: "user", login: "alice" });
  return client;
}

// Past SEND_DEADLINE_MS, the Inbox's Approve shows S2 with Stop trying and no Retry, and leaves
// that state once the approval lands.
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

    // Before SEND_DEADLINE_MS neither S2 nor Stop trying nor Retry is shown.
    await tick(SEND_DEADLINE_MS - 1_000);
    expect(screen.queryByText(S2_APPROVAL)).not.toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "Stop trying" })).not.toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "Retry" })).not.toBeInTheDocument();

    // Past SEND_DEADLINE_MS: S2 in a status region with Stop trying and no Retry.
    await tick(1_000);
    expect(screen.getByRole("status").textContent).toBe(S2_APPROVAL);
    expect(screen.getByRole("button", { name: "Stop trying" })).toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "Retry" })).not.toBeInTheDocument();

    // Once the approval lands, it leaves S2 and reports the answered ask.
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

// After Stop trying, the Inbox's Approve shows S3 with Retry, and Retry sends under the original
// Idempotency-Key and lands the approval.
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

// After a reload that interrupted a sent approval pressed more than KEPT_SEND_RESUME_MS before,
// ApprovalRequestReview claims it (hiding it from Pending changes while mounted, returning it on
// unmount), shows S3, and Retry sends under the original key and lands the approval.
test("unknown outcome: after a reload interrupted a sent approval, Inbox Approve shows S3, claims it from Pending changes while mounted, and Retry keeps the original key", async () => {
  jest.useFakeTimers();
  const user = userOnFakeClock();
  const ask = approvalRow();
  const doc = leadDocument();
  const pending = Promise.withResolvers<Ask>();
  const answerAsk = answerAskAnswers().mockImplementation(() => pending.promise);

  // Page 1: press Approve so the real request goes out and is kept in sessionStorage.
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
  let storedEntry = "";
  try {
    await user.click(screen.getByRole("button", { name: "Approve" }));
    await waitFor(() => expect(answerAsk).toHaveBeenCalledTimes(1));
    originalKey = answerAsk.mock.calls[0]?.[2].key ?? "";
    expect(originalKey).toBeTruthy();

    const raw = window.sessionStorage.getItem(`dispatch.write:${originalKey}`);
    expect(raw).not.toBeNull();
    const parsed = JSON.parse(raw ?? "{}") as Record<string, unknown>;
    expect(parsed.subject).toBe(`approval:${ask.id}`);
    expect(parsed.carried).toBe("POST");
    storedEntry = JSON.stringify({
      ...parsed,
      pressedAt: Date.now() - KEPT_SEND_RESUME_MS - 1_000,
    });
  } finally {
    writesOf(beforeClient).clear();
    before.unmount();
  }

  // Page 2 (after reload): restore the kept entry into sessionStorage and resume.
  window.sessionStorage.setItem(`dispatch.write:${originalKey}`, storedEntry);
  const afterClient = signedInClient();
  const afterWrites = writesOf(afterClient);
  afterWrites.resume("alice");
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
    // Component claims the kept write and shows S3; Pending changes does not show it a second time.
    const alert = await screen.findByRole("alert");
    expect(alert.querySelector("p")?.textContent).toBe(S3_APPROVAL);
    expect(screen.getByRole("button", { name: "Discard" })).toBeInTheDocument();
    expect(screen.queryByTestId("pending-writes")).toBeNull();

    // Unmounting hands the write back so Pending changes names it again.
    page.rerender(renderPage(false));
    await waitFor(() => expect(screen.getByTestId("pending-writes")).toBeInTheDocument());
    await user.click(screen.getByTestId("pending-writes"));
    expect(
      await screen.findByText(/Not confirmed: Approval of spec\.md and verification\.md/)
    ).toBeInTheDocument();

    // Mounting again re-claims it and Retry sends under the original key.
    page.rerender(renderPage(true));
    const reclaimed = await screen.findByRole("alert");
    expect(reclaimed.querySelector("p")?.textContent).toBe(S3_APPROVAL);
    expect(screen.queryByTestId("pending-writes")).toBeNull();

    const retried = Promise.withResolvers<Ask>();
    answerAsk.mockImplementation(() => retried.promise);
    await user.click(within(reclaimed).getByRole("button", { name: "Retry" }));
    await waitFor(() => expect(answerAsk).toHaveBeenCalledTimes(2));
    expect(answerAsk.mock.calls[1]?.[2].key).toBe(originalKey);
    await act(async () => {
      retried.resolve({} as Ask);
    });
    await waitFor(() => expect(answered).toEqual([ask.id]));
    expect(screen.queryByRole("alert")).not.toBeInTheDocument();
    expect(afterWrites.rows()).toEqual([]);
  } finally {
    afterWrites.clear();
    page.unmount();
    realClock();
  }
});

// After a reload interrupted an approval before any request went out (carried === null),
// ApprovalRequestReview says S4 ("Not sent: this page was closed before your approval went out.")
// with the same-key sentence, and Retry sends it.
test("nothing went out: a kept approval interrupted before any request went out says Not sent and its Retry sends it", async () => {
  jest.useFakeTimers();
  const user = userOnFakeClock();
  const ask = approvalRow();
  const doc = leadDocument();
  const answerAsk = answerAskAnswers().mockResolvedValue({} as Ask);

  // Page 1: another tab's sign-out holds alice's writes so pressing Approve keeps the request with
  // nothing sent (`carried: null`).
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
  let storedEntry = "";
  try {
    await user.click(screen.getByRole("button", { name: "Approve" }));
    await waitFor(() => expect(beforeWrites.rows()).toHaveLength(1));
    expect(answerAsk).not.toHaveBeenCalled();

    originalKey = beforeWrites.rows()[0]?.key ?? "";
    const raw = window.sessionStorage.getItem(`dispatch.write:${originalKey}`);
    expect(raw).not.toBeNull();
    const parsed = JSON.parse(raw ?? "{}") as Record<string, unknown>;
    expect(parsed.carried).toBeNull();
    expect(parsed.sent).toBe(false);
    expect(parsed.subject).toBe(`approval:${ask.id}`);
    storedEntry = JSON.stringify({
      ...parsed,
      pressedAt: Date.now() - KEPT_SEND_RESUME_MS - 1_000,
    });
  } finally {
    beforeWrites.clear();
    before.unmount();
  }

  // Page 2 (after reload): resume the unsent kept write and draw the request review.
  window.sessionStorage.setItem(`dispatch.write:${originalKey}`, storedEntry);
  const afterClient = signedInClient();
  const afterWrites = writesOf(afterClient);
  afterWrites.resume("alice");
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
    const alert = await screen.findByRole("alert");
    expect(alert.querySelector("p")?.textContent).toBe(S4_APPROVAL);
    expect(screen.getByRole("button", { name: "Discard" })).toBeInTheDocument();

    const retried = Promise.withResolvers<Ask>();
    answerAsk.mockImplementation(() => retried.promise);
    await user.click(within(alert).getByRole("button", { name: "Retry" }));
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
