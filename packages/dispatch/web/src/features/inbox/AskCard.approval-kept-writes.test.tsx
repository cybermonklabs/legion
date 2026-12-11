import { afterEach, beforeAll, beforeEach, expect, jest, type Mock, spyOn, test } from "bun:test";
import { type QueryClient, QueryClientProvider, type QueryKey } from "@tanstack/react-query";
import { act, render, renderHook, screen, waitFor, within } from "@testing-library/react";
import type { ReactNode } from "react";
import { MemoryRouter } from "react-router-dom";

import { realClock, tick } from "../../__tests__/fake-clock";
import { keptWriteOf, reloadWith, signedInClient } from "../../__tests__/reloaded-write";
import { answerAskAnswers } from "../../__tests__/send-answers";
import { specFormRefusal, specFormRefusalBody } from "../../__tests__/spec-form-fixture";
import { userOnFakeClock } from "../../__tests__/user";
import { ApiError, answerAskRequest, api, NetworkError } from "../../api/client";
import type { Artifact, Ask } from "../../api/types";
import { requestRefusalKey, takeFormRefusalFocus, useRefusalSurface } from "../doc/form-refusals";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { SEND_DEADLINE_MS } from "../writes/keyed-write";
import { PendingWritesIndicator } from "../writes/PendingWritesIndicator";
import { plainWrite, type Writes, writesOf } from "../writes/write-store";
import { AskCard } from "./AskCard";
import { answerAskInput } from "./answer-ask";
import {
  answeredAsk,
  firstAnswer,
  installAskCardApiMocks,
  renderCard,
  statusWords,
  thread,
} from "./ask-card-fixture";
import { AskAnswerWritesContext, useOutstandingAnswerWrites } from "./outstanding-answers";

// An approval request's Approve, which the ask card draws under the thread (`AskBody`'s
// `approvalActions`) and answers through its form (`useAskAnswerForm`): what it says of an
// approval whose outcome is unknown, or that a reload kept, in the request's own words
// (`ASK_APPROVAL_WORDS.stopped`), its Retry under the key the approval went out under, and the
// one alert Dispatch's refusal of that Retry is. The reading column drew an Approve of its own
// before the card answered requests there, and kept it under `approval:<ask id>`: a kept
// approval of that column is taken up by the card after a reload (`write-storage.ts`'s `load`),
// as rows 3 to 6 make it.

beforeAll(warmMarkdownRenderer);

installAskCardApiMocks();

/** The Inbox's answer-write hold, kept while one card replaces another. */
function AnswerWrites({ children }: { children: ReactNode }): ReactNode {
  const writes = useOutstandingAnswerWrites();
  return <AskAnswerWritesContext value={writes}>{children}</AskAnswerWritesContext>;
}

/** A document the request covers, at the version it names, awaiting the reader's approval. */
function reviewedDocument(id: string, name: string, version: number): Artifact {
  return {
    approval: {
      ask_id: "ask-a",
      carries_version: null,
      latest_version: version,
      state: "awaiting",
    },
    created_at: "2026-10-01T00:00:00Z",
    created_by: { id: "alice", kind: "user" },
    id,
    issue_key: "CORE-1",
    kind: "doc",
    name,
    primary: id === "artifact-1",
    project: "CORE",
    ref_key: `CORE-1/${name}`,
    session_id: null,
    slug: name.replace(".", "-"),
    versions: [],
  };
}

/** The two documents the request covers, by id. */
const REVIEWED_DOCUMENTS: Readonly<Record<string, Artifact>> = {
  "artifact-1": reviewedDocument("artifact-1", "spec.md", 4),
  "artifact-v": reviewedDocument("artifact-v", "verification.md", 2),
};

// The card reads each document the request covers that it links by its own read
// (`AskApprovalLink`'s `["artifact", id]`), and reads it again once that read goes stale: every
// read of one answers it as Dispatch holds it.
let getArtifact: Mock<typeof api.getArtifact>;
beforeEach(() => {
  getArtifact = spyOn(api, "getArtifact").mockImplementation(async (id) => {
    const document = REVIEWED_DOCUMENTS[id];
    if (document === undefined) throw new Error(`the request covers no document ${id}`);
    return document;
  });
});
afterEach(() => {
  getArtifact.mockRestore();
});

const S2_APPROVAL =
  "Still sending — Dispatch has not confirmed it yet. It keeps trying, and the approval is recorded once.";
const S3_APPROVAL =
  "Dispatch has not confirmed your approval: it may have been recorded. Retry sends it again. If you retry within 24 hours of the first try, Dispatch keeps it only once. After 24 hours, a Retry is a new write, and it can be recorded twice.";
const S4_APPROVAL =
  "Not sent: this page was closed before your approval went out. Retry sends it again. If you retry within 24 hours of the first try, Dispatch keeps it only once. After 24 hours, a Retry is a new write, and it can be recorded twice.";

const droppedApproval = () =>
  new NetworkError("/api/v1/asks/ask-a/answer", new TypeError("Failed to fetch"));

/** An open request to approve spec.md v4 and verification.md v2. */
function approvalAsk(): Ask {
  return answeredAsk({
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
    approval_artifact: { name: "spec.md", primary: true, project: "CORE", slug: "spec" },
    edited_at: "2026-10-02T09:00:00Z",
    id: "ask-a",
    kind: "approval",
    options: [{ label: "Approve" }, { label: "Request changes" }],
    question: "Approve spec.md at version 4?",
    state: "open",
  });
}

/** The request once Dispatch has recorded its approval. */
function approvedAsk(ask: Ask): Ask {
  return {
    ...ask,
    answer: { ...firstAnswer, selected: ["Approve"], text: null },
    state: "answered",
  };
}

/** The request's card, which reports each ask whose answer it saw land to `answered`. */
function card(ask: Ask, answered: string[]): ReactNode {
  return (
    <AskCard
      ask={ask}
      getAskThread={async () => thread(approvedAsk(ask))}
      initialThread={thread(ask, [])}
      onAnswered={(id) => answered.push(id)}
    />
  );
}

/** Page 2 of a reload, over `client`: Pending changes, and the request's card while `shown`,
 *  inside the `column` test id. */
function reloadedPage(client: QueryClient, ask: Ask, answered: string[], shown = true): ReactNode {
  return (
    <MemoryRouter>
      <QueryClientProvider client={client}>
        <PendingWritesIndicator />
        <div data-testid="column">{shown ? card(ask, answered) : null}</div>
      </QueryClientProvider>
    </MemoryRouter>
  );
}

/**
 * Page 1 of a reload as the reading column's own Approve made it before the card answered
 * requests there: the request the column sent, under its key, named in Pending changes as the
 * column named it, of the column's subject (`approval:<ask id>`). `went` says whether its
 * request went out before the page closed. What the tab keeps of it is returned, as page 1
 * leaves it.
 */
async function columnApprovalBeforeReload(
  ask: Ask,
  went: boolean
): Promise<{ readonly key: string; readonly kept: Record<string, unknown> }> {
  const writes: Writes = writesOf(signedInClient());
  // Another tab's sign-out holds alice's writes, so the press keeps its request with nothing
  // sent (`carried: null`).
  if (!went) writes.holdFor("alice");
  try {
    void writes
      .run({
        detail: null,
        kind: plainWrite,
        label: "Approval of spec.md and verification.md",
        made: "recorded",
        presentation: "indicator",
        request: answerAskRequest(ask.id, answerAskInput(ask, ["Approve"], "")),
        subject: `approval:${ask.id}`,
      })
      .catch(() => {});
    await waitFor(() => expect(writes.rows()).toHaveLength(1));
    if (went) await waitFor(() => expect(writes.rows()[0]?.sent).toBe(true));
    const key = writes.rows()[0]?.key ?? "";
    const kept = keptWriteOf(key);
    expect(kept.subject).toBe(`approval:${ask.id}`);
    return { key, kept };
  } finally {
    writes.clear();
  }
}

/** The reload takes the column's approval up under the card's subject, with the key and the
 *  request it was kept with. */
function expectTakenUpByTheCard(writes: Writes, ask: Ask, key: string): void {
  const rows = writes.rows();
  expect(rows).toHaveLength(1);
  const [row] = rows;
  expect(row?.subject).toBe(`answer:${ask.id}`);
  expect(row?.key).toBe(key);
  const request = row === undefined ? undefined : writes.requestOf(row.id);
  expect(request?.method).toBe("POST");
  expect(request?.path).toBe(`/api/v1/asks/${ask.id}/answer`);
}

// Past SEND_DEADLINE_MS, the card's Approve shows S2 with Stop trying and no Retry, and leaves
// that state once the approval lands.
test("unknown outcome: past SEND_DEADLINE_MS the card's Approve shows Still sending with Stop trying and no Retry, and leaves it when the approval lands", async () => {
  jest.useFakeTimers();
  const user = userOnFakeClock();
  const ask = approvalAsk();
  let landing: { promise: Promise<Ask>; resolve: (value: Ask) => void } | undefined;
  const answerAsk = answerAskAnswers().mockImplementation(() => {
    if (landing === undefined) return Promise.reject(droppedApproval());
    return landing.promise;
  });
  const answered: string[] = [];
  const { queryClient, view } = renderCard(card(ask, answered), signedInClient());
  const drawn = within(view.container);

  try {
    await user.click(await drawn.findByRole("button", { name: "Approve" }));
    await waitFor(() => expect(answerAsk).toHaveBeenCalledTimes(1));

    // Before SEND_DEADLINE_MS neither S2 nor Stop trying nor Retry is shown.
    await tick(SEND_DEADLINE_MS - 1_000);
    expect(drawn.queryByText(S2_APPROVAL)).not.toBeInTheDocument();
    expect(drawn.queryByRole("button", { name: "Stop trying" })).not.toBeInTheDocument();
    expect(drawn.queryByRole("button", { name: "Retry" })).not.toBeInTheDocument();

    // Past SEND_DEADLINE_MS: S2 in a status region with Stop trying and no Retry.
    await tick(1_000);
    expect(statusWords(drawn)).toEqual([S2_APPROVAL]);
    expect(drawn.getByRole("button", { name: "Stop trying" })).toBeInTheDocument();
    expect(drawn.queryByRole("button", { name: "Retry" })).not.toBeInTheDocument();

    // Once the approval lands, it leaves S2 and reports the answered ask.
    landing = Promise.withResolvers<Ask>();
    await tick(30_000);
    await act(async () => {
      landing?.resolve(approvedAsk(ask));
    });
    await waitFor(() => expect(answered).toEqual([ask.id]));
    expect(drawn.queryByText(S2_APPROVAL)).not.toBeInTheDocument();
    expect(drawn.queryByRole("button", { name: "Stop trying" })).not.toBeInTheDocument();
  } finally {
    writesOf(queryClient).clear();
    view.unmount();
    realClock();
  }
});

// After Stop trying, the card's Approve shows S3 with Retry, and Retry sends under the original
// Idempotency-Key and lands the approval.
test("unknown outcome: after Stop trying the card's Approve shows S3 and Retry keeps the original Idempotency-Key", async () => {
  jest.useFakeTimers();
  const user = userOnFakeClock();
  const ask = approvalAsk();
  const firstAttempt = Promise.withResolvers<Ask>();
  const answerAsk = answerAskAnswers().mockImplementation(() => firstAttempt.promise);
  const answered: string[] = [];
  const { queryClient, view } = renderCard(card(ask, answered), signedInClient());
  const drawn = within(view.container);

  try {
    await user.click(await drawn.findByRole("button", { name: "Approve" }));
    await waitFor(() => expect(answerAsk).toHaveBeenCalledTimes(1));
    const originalKey = answerAsk.mock.calls[0]?.[2].key;
    expect(originalKey).toBeTruthy();

    await tick(SEND_DEADLINE_MS);
    await user.click(drawn.getByRole("button", { name: "Stop trying" }));
    expect(drawn.getByRole("button", { name: "Stopping…" })).toBeInTheDocument();
    await act(async () => {
      firstAttempt.reject(droppedApproval());
    });
    await tick(0);

    const alert = await drawn.findByRole("alert");
    expect(alert.querySelector("p")?.textContent).toBe(S3_APPROVAL);
    expect(drawn.queryByText(S2_APPROVAL)).not.toBeInTheDocument();

    const callsBeforeRetry = answerAsk.mock.calls.length;
    const retried = Promise.withResolvers<Ask>();
    answerAsk.mockImplementation(() => retried.promise);
    await user.click(within(alert).getByRole("button", { name: "Retry" }));
    await waitFor(() => expect(answerAsk.mock.calls.length).toBe(callsBeforeRetry + 1));
    expect(answerAsk.mock.calls.at(-1)?.[2].key).toBe(originalKey);
    await act(async () => {
      retried.resolve(approvedAsk(ask));
    });
    await waitFor(() => expect(answered).toEqual([ask.id]));
    expect(drawn.queryByRole("alert")).not.toBeInTheDocument();
  } finally {
    writesOf(queryClient).clear();
    view.unmount();
    realClock();
  }
});

// After a reload that interrupted the reading column's sent approval, pressed more than
// KEPT_SEND_RESUME_MS before, the card shows S3 as plain text, and Pending changes shows the same
// write as one row with no alert of its own, whether the card is drawn or not. Its Retry sends
// under the original key, and once the approval lands both the note and the row go.
test("unknown outcome: after a reload interrupted the column's sent approval, the card shows S3 beside one Pending changes row with no alert, and Retry keeps the original key", async () => {
  jest.useFakeTimers();
  const user = userOnFakeClock();
  const ask = approvalAsk();
  const answerAsk = answerAskAnswers().mockImplementation(() => new Promise<never>(() => {}));
  const { key: originalKey, kept } = await columnApprovalBeforeReload(ask, true);
  expect(kept.carried).toBe("POST");
  expect(answerAsk).toHaveBeenCalledTimes(1);

  // Page 2 (after reload): the kept entry back in the tab, taken up by the card.
  const { client: afterClient, writes: afterWrites } = reloadWith(originalKey, kept);
  expectTakenUpByTheCard(afterWrites, ask, originalKey);
  // The reads of the documents the request covers, which an approval that lands reviews: each
  // read as the page holds it before the reload's write is made again.
  const reviewedReads: QueryKey[] = Object.keys(REVIEWED_DOCUMENTS).flatMap((id) => [
    ["artifact", id],
    ["artifact-reviews", id],
  ]);
  for (const [id, document] of Object.entries(REVIEWED_DOCUMENTS)) {
    afterClient.setQueryData(["artifact", id], document);
    afterClient.setQueryData(["artifact-reviews", id], []);
  }
  const answered: string[] = [];
  const page = render(reloadedPage(afterClient, ask, answered));
  try {
    // The card shows S3 as plain text (no alert or status role at load); Pending changes shows
    // the same write as one row with no alert.
    const note = await screen.findByText(S3_APPROVAL);
    expect(note).toBeInTheDocument();
    expect(screen.queryByRole("alert")).toBeNull();
    expect(statusWords()).toEqual([]);
    const corner = screen.getByTestId("pending-writes");
    expect(within(corner).getAllByRole("listitem")).toHaveLength(1);
    expect(
      within(corner).getByText(/^Not confirmed: Approval of spec\.md and verification\.md/)
    ).toBeInTheDocument();
    expect(within(corner).queryByRole("alert")).toBeNull();
    // Discard on the card's line and on the row: each drops the one write.
    expect(screen.getAllByRole("button", { name: "Discard" })).toHaveLength(2);

    // With the card gone, Pending changes still names it, and nothing on the page is an alert.
    page.rerender(reloadedPage(afterClient, ask, answered, false));
    expect(within(screen.getByTestId("pending-writes")).getAllByRole("listitem")).toHaveLength(1);
    expect(screen.queryByRole("alert")).toBeNull();

    // Drawn again, the card takes it up again as plain text, and Retry sends one request under
    // the original key.
    page.rerender(reloadedPage(afterClient, ask, answered));
    const again = await screen.findByText(S3_APPROVAL);
    expect(screen.queryByRole("alert")).toBeNull();
    expect(within(screen.getByTestId("pending-writes")).getAllByRole("listitem")).toHaveLength(1);
    // Every read of the documents is settled and fresh before the Retry goes.
    await waitFor(() => expect(afterClient.isFetching()).toBe(0));
    expect(
      reviewedReads.map((queryKey) => afterClient.getQueryState(queryKey)?.isInvalidated)
    ).toEqual(reviewedReads.map(() => false));
    const updatesBefore = reviewedReads.map(
      (queryKey) => afterClient.getQueryState(queryKey)?.dataUpdateCount ?? 0
    );

    const retried = Promise.withResolvers<Ask>();
    answerAsk.mockImplementation(() => retried.promise);
    await user.click(
      within(again.parentElement as HTMLElement).getByRole("button", { name: "Retry" })
    );
    await waitFor(() => expect(answerAsk).toHaveBeenCalledTimes(2));
    expect(answerAsk.mock.calls[1]?.[2].key).toBe(originalKey);
    await act(async () => {
      retried.resolve(approvedAsk(ask));
    });
    await waitFor(() => expect(answered).toEqual([ask.id]));
    // The landed approval reviewed both documents, so each read of them is stale, or was read
    // again where the card reads it, as a press's own landing leaves them.
    await waitFor(() =>
      expect(
        reviewedReads.map((queryKey, at) => {
          const state = afterClient.getQueryState(queryKey);
          return (
            state !== undefined &&
            (state.isInvalidated || state.dataUpdateCount > (updatesBefore[at] ?? 0))
          );
        })
      ).toEqual(reviewedReads.map(() => true))
    );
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

// After a reload interrupted the reading column's approval before any request went out
// (carried === null), the card says S4 ("Not sent: this page was closed before your approval
// went out.") with the same-key sentence, and Retry sends the request the column kept.
test("nothing went out: the column's kept approval interrupted before any request went out says Not sent on the card, and its Retry sends it", async () => {
  jest.useFakeTimers();
  const user = userOnFakeClock();
  const ask = approvalAsk();
  const answerAsk = answerAskAnswers().mockResolvedValue(approvedAsk(ask));
  const { key: originalKey, kept } = await columnApprovalBeforeReload(ask, false);
  expect(answerAsk).not.toHaveBeenCalled();
  expect(kept.carried).toBeNull();
  expect(kept.sent).toBe(false);

  // Page 2 (after reload): the unsent kept write, taken up by the card.
  const { client: afterClient, writes: afterWrites } = reloadWith(originalKey, kept);
  expectTakenUpByTheCard(afterWrites, ask, originalKey);
  const answered: string[] = [];
  const after = render(reloadedPage(afterClient, ask, answered));
  try {
    const note = await screen.findByText(S4_APPROVAL);
    expect(screen.queryByRole("alert")).toBeNull();
    expect(statusWords()).toEqual([]);
    expect(
      within(screen.getByTestId("column")).getByRole("button", { name: "Discard" })
    ).toBeInTheDocument();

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
      retried.resolve(approvedAsk(ask));
    });
    await waitFor(() => expect(answered).toEqual([ask.id]));
  } finally {
    afterWrites.clear();
    after.unmount();
    realClock();
  }
});

// The column's kept Approve the card makes again is the card's own press in all but name while
// it is out: Approve says Approving… and takes no press, so no second approval goes under a new
// key. Dispatch's refusal of it is said once, by the card: Pending changes, drawn beside it,
// holds no row of the refused write.
test("the column's kept approval's Retry holds the card's Approve as Approving… while it is out, and Dispatch's refusal of it is said once, by the card", async () => {
  jest.useFakeTimers();
  const user = userOnFakeClock();
  const ask = approvalAsk();
  const answerAsk = answerAskAnswers().mockImplementation(() => new Promise<never>(() => {}));
  const { key: originalKey, kept } = await columnApprovalBeforeReload(ask, true);

  // Page 2, after the reload: the card beside Pending changes.
  const { client: afterClient, writes: afterWrites } = reloadWith(originalKey, kept);
  expectTakenUpByTheCard(afterWrites, ask, originalKey);
  const page = render(reloadedPage(afterClient, ask, []));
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

// A Retry pressed on the column's kept Approve, drawn by the card, is a press in the page:
// Dispatch's refusal of it is the card's one alert, in Dispatch's words, inside the card and not
// in Pending changes, which holds no row of the refused write (b-c-refused-retry).
test("the column's kept approval's refused own Retry is the card's one alert, in Dispatch's words, and no alert of Pending changes", async () => {
  jest.useFakeTimers();
  const user = userOnFakeClock();
  const ask = approvalAsk();
  const answerAsk = answerAskAnswers().mockImplementation(() => new Promise<never>(() => {}));
  const { key: originalKey, kept } = await columnApprovalBeforeReload(ask, true);

  // Page 2, after the reload: the card beside Pending changes.
  const { client: afterClient, writes: afterWrites } = reloadWith(originalKey, kept);
  expectTakenUpByTheCard(afterWrites, ask, originalKey);
  const page = render(reloadedPage(afterClient, ask, []));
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

// The retired column's kept approval is now answered by the shared card. Retry owns its
// original permission across a same-kind replacement, never permission inferred from body focus.
for (const moved of [true, false]) {
  const outcome = moved
    ? "owes no focus after a move inside main; a later same-key card takes none"
    : "keeps its original permission and focuses the replacement card's required reason";
  test(`a kept approval's Retry pressed with WebKit's focus on main ${outcome}`, async () => {
    jest.useFakeTimers();
    const user = userOnFakeClock();
    const ask = approvalAsk();
    const answerAsk = answerAskAnswers().mockImplementation(() => new Promise<never>(() => {}));
    const { key, kept } = await columnApprovalBeforeReload(ask, true);
    const retried = Promise.withResolvers<Ask>();
    answerAsk.mockReturnValue(retried.promise);
    const { client, writes } = reloadWith(key, kept);
    const draw = (shown: boolean, elsewhere: boolean) => (
      <MemoryRouter>
        <QueryClientProvider client={client}>
          <AnswerWrites>
            <main tabIndex={-1}>
              {shown ? (
                <AskCard
                  ask={ask}
                  getAskThread={async () => thread(ask, [])}
                  initialThread={thread(ask, [])}
                />
              ) : (
                <div data-testid="stand-in">
                  <button type="button">Approve</button>
                </div>
              )}
              {elsewhere ? <button type="button">Another question</button> : null}
            </main>
          </AnswerWrites>
        </QueryClientProvider>
      </MemoryRouter>
    );
    const page = render(draw(true, true));
    try {
      const note = await screen.findByText(S3_APPROVAL);
      const originalForm = page.container.querySelector("[data-ask-answer-form]");
      act(() => screen.getByRole("main").focus());
      const retry = within(note.parentElement as HTMLElement).getByRole("button", {
        name: "Retry",
      });
      retry.addEventListener("mousedown", (event) => event.preventDefault(), { once: true });
      await user.click(retry);
      expect(document.activeElement).toBe(screen.getByRole("main"));
      await waitFor(() => expect(answerAsk).toHaveBeenCalledTimes(2));
      expect(answerAsk.mock.calls[1]?.[2].key).toBe(key);
      expect(answerAsk.mock.calls[1]?.[1]).toEqual({
        expected_edited_at: ask.edited_at,
        selected: ["Approve"],
      });
      if (moved) {
        act(() => screen.getByRole("button", { name: "Another question" }).focus());
        page.rerender(draw(true, false));
        expect(document.activeElement).toBe(document.body);
      }
      page.rerender(draw(false, !moved));
      page.rerender(draw(true, !moved));
      await act(async () => retried.reject(specFormRefusal()));
      const reason = await screen.findByRole("textbox", { name: "Reason (required)" });
      expect(page.container.querySelector("[data-ask-answer-form]")).not.toBe(originalForm);
      expect((await screen.findByRole("alert")).textContent).toContain(specFormRefusalBody.refusal);
      if (moved) {
        expect(document.activeElement).toBe(document.body);
        expect(reason).not.toHaveFocus();
      } else {
        await waitFor(() => expect(reason).toHaveFocus());
      }
      page.rerender(draw(false, !moved));
      const replacement = renderHook(() => useRefusalSurface("card"));
      try {
        const root = screen.getByTestId("stand-in");
        expect(
          takeFormRefusalFocus(requestRefusalKey(ask.id), replacement.result.current, root)
        ).toBe(false);
        expect(within(root).getByRole("button", { name: "Approve" })).not.toHaveFocus();
        if (moved) expect(document.activeElement).toBe(document.body);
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
