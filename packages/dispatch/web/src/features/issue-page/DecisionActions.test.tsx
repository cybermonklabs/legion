import { beforeAll, expect, jest, type Mock, spyOn, test } from "bun:test";
import type {
  Artifact,
  ArtifactText,
  Comment,
  Decision,
  DecisionEntry,
  DecisionKeep,
  IssueDecisions,
} from "@legion/contracts";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import type { ReactNode } from "react";
import { MemoryRouter } from "react-router-dom";
import { appQueryClient } from "../../__tests__/app-query-client";
import { displayTree } from "../../__tests__/display-trees";
import { onFakeClock, realClock, settle, tick } from "../../__tests__/fake-clock";
import { afterFrameAndTasks } from "../../__tests__/frames";
import { expectWords, focusedName } from "../../__tests__/held-press";
import { lateEndings } from "../../__tests__/late-endings";
import { pressEachControlAtItsOwnPlace } from "../../__tests__/press-places";
import { refusedBeforeKey } from "../../__tests__/refused-before-key";
import { keptWriteOf, reloadWith, signedInClient } from "../../__tests__/reloaded-write";
import { ReplacingError } from "../../__tests__/replacing-error";
import { answerIssueComments } from "../../__tests__/send-answers";
import { stopTheLateWrite } from "../../__tests__/stop-late-write";
import {
  answerStoppedRolePicker,
  KEPT_ROLE_ROW,
  stoppedReviewerRow,
} from "../../__tests__/stopped-role-picker";
import { userOnFakeClock } from "../../__tests__/user";
import { PENDING_ORDERS, walkKeptRefusals } from "../../__tests__/walk-kept-refusals";
import { ApiError, api, NetworkError } from "../../api/client";
import { DECISION_ACT_WORDS } from "../decision-card/decision-card-words";
import { DecisionCard } from "../margin/DecisionCard";
import type { DecisionMarginItem } from "../margin/useMarginItems";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { ReferenceNamesProvider } from "../refs/reference-names";
import { stoppedWriteNote } from "../writes/keyed-write";
import { PendingWritesIndicator } from "../writes/PendingWritesIndicator";
import { writesOf } from "../writes/useWrites";
import { KEPT_SEND_RESUME_MS } from "../writes/write-storage";
import { DISCARD_LABEL } from "../writes/write-words";
import { emulateChromiumFocusFixup } from "./chromium-focus-fixup";
import { ChangeDraftsProvider, DecisionActions } from "./DecisionActions";
import { NoTooltips } from "./NoTooltips";
import { ANSWER_LINES, CONTROL_LABELS } from "./page-words";
import { Publisher, publishedNames } from "./projection-fixture";

pressEachControlAtItsOwnPlace();

const KEY = "CORE-1";
const REFERENCE = `dispatch://${KEY}/spec#b-d1`;

const CHANGE_NOT_CONFIRMED =
  "Dispatch has not confirmed your change: it may have been posted. Send posts it again as a new comment.";

const document_: Artifact = {
  created_at: "2026-11-05T00:00:00Z",
  created_by: { id: "alice", kind: "user" },
  id: "artifact-spec",
  issue_key: KEY,
  kind: "doc",
  name: "spec.md",
  primary: true,
  project: "CORE",
  ref_key: "artifact:artifact-spec",
  session_id: null,
  slug: "spec",
  versions: [],
};

function decisionText(blockId: string, own: string): string {
  return `:::decision{#${blockId}}\n${own}\n:::\n`;
}

const decision: Decision = {
  asks: [],
  block_id: "d1",
  changed_at: null,
  changed_version: 1,
  heading: "One tree, five presets",
  kept: null,
  kind: "agent",
  links: [],
  ref: REFERENCE,
  replaced: false,
  text: decisionText(
    "d1",
    "## One tree, five presets\n\nThe presets are queries over the one tree."
  ),
  text_sha256: "sum",
  unsure: false,
  waiting_review: true,
};

function entryOf(row: Decision): DecisionEntry {
  const node = `${document_.ref_key}#${row.block_id}`;
  return {
    answer: null,
    answer_state: null,
    answered_at: null,
    answered_by: null,
    changed_at: row.changed_at,
    changed_version: row.changed_version,
    decided_by: { id: "planner", kind: "session" },
    declined: false,
    declined_note: null,
    document: {
      artifact_id: document_.id,
      block: node,
      block_id: row.block_id,
      ref: `dispatch://${KEY}/spec`,
    },
    from_ask: row.asks ?? [],
    kept: row.kept,
    kept_by: row.kept?.kept_by ?? null,
    kept_text_sum: row.kept === null ? null : row.text_sha256,
    kind: "agent",
    multiple: null,
    node: { id: node, kind: "block" },
    options: null,
    question: null,
    readings: [],
    ref: row.ref,
    replaced: row.replaced,
    resolution: null,
    selected: null,
    shaped: row.links,
    text: row.text,
    text_sha256: row.text_sha256,
    ...(row.text_tree === undefined ? {} : { text_tree: row.text_tree }),
    uncertainty: row.unsure ? "high" : null,
    uncertainty_reason: null,
    urgency: null,
    waiting_review: row.waiting_review,
  };
}

function readOf(rows: readonly Decision[]): IssueDecisions {
  return {
    decisions: [],
    document: null,
    entries: rows.map(entryOf),
    open_questions: [],
  };
}

const read = readOf([decision]);

const DOCUMENT_TEXT = `# Spec of CORE-1\n\n## Decisions\n\n${decision.text}`;

type DocumentTextSpy = Mock<typeof api.getArtifactText>;

function artifactTextOf(markdown: string): ArtifactText {
  return {
    markdown,
    markdown_tree: displayTree(markdown),
    token: "token",
    version: 1,
    unsettled: false,
  };
}

function spyDocumentText(markdown: string | Error): DocumentTextSpy {
  return spyOn(api, "getArtifactText").mockImplementation(async (): Promise<ArtifactText> => {
    if (markdown instanceof Error) throw markdown;
    return artifactTextOf(markdown);
  });
}

function renderActions(
  answer: IssueDecisions = read,
  documentText: string | Error = DOCUMENT_TEXT,
  { page = false }: { page?: boolean } = {}
): { text: DocumentTextSpy; unmount: () => void } {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  client.setQueryData(["decisions", KEY], answer);
  const decisions = spyOn(api, "getIssueDecisions").mockResolvedValue(answer);
  const text = spyDocumentText(documentText);
  const wrapper = ({ children }: { children: ReactNode }) => (
    <QueryClientProvider client={client}>
      {page ? <NoTooltips>{children}</NoTooltips> : children}
    </QueryClientProvider>
  );
  const view = render(
    <DecisionActions document={document_} isClosed={false} nodeReference={REFERENCE} />,
    { wrapper }
  );
  return {
    text,
    unmount: () => {
      view.unmount();
      decisions.mockRestore();
      text.mockRestore();
    },
  };
}

test("the change form opens with the caret in its field", async () => {
  const user = userEvent.setup();
  const { unmount } = renderActions();
  try {
    await user.click(await screen.findByRole("button", { name: CONTROL_LABELS.change_decision }));
    const field = screen.getByLabelText(CONTROL_LABELS.your_change);
    expect(field.tagName).toBe("TEXTAREA");
    expect(
      document.activeElement,
      "the form opened with the caret somewhere other than the field a reader opened it to type in"
    ).toBe(field);
  } finally {
    unmount();
  }
});

test("Cancel gives the focus back to Change", async () => {
  const user = userEvent.setup();
  const { unmount } = renderActions();
  try {
    const change = await screen.findByRole("button", { name: CONTROL_LABELS.change_decision });
    await user.click(change);
    const field = screen.getByLabelText(CONTROL_LABELS.your_change);
    await user.click(screen.getByRole("button", { name: CONTROL_LABELS.cancel }));
    expect(field.isConnected).toBe(false);
    expect(change).toHaveFocus();
  } finally {
    unmount();
  }
});

test("a Keep marks the decision's entry in the decisions read kept and no longer waiting", async () => {
  const user = userEvent.setup();
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
  });
  client.setQueryData(["decisions", KEY], read);
  const decisions = spyOn(api, "getIssueDecisions").mockResolvedValue(read);
  const kept: DecisionKeep = {
    artifact_id: document_.id,
    block_id: "d1",
    changed_version: 1,
    kept_at: "2026-11-06T00:00:00Z",
    kept_by: "alice",
  };
  const keep = spyOn(api, "keepDecision").mockResolvedValue(kept);
  const view = render(
    <QueryClientProvider client={client}>
      <DecisionActions document={document_} isClosed={false} nodeReference={REFERENCE} />
    </QueryClientProvider>
  );
  try {
    await user.click(await screen.findByRole("button", { name: CONTROL_LABELS.keep_decision }));
    await waitFor(() => expect(keep).toHaveBeenCalledTimes(1));
    expect(keep.mock.calls[0]?.slice(0, 3)).toEqual([document_.id, "d1", "sum"]);
    await waitFor(() =>
      expect(client.getQueryData<IssueDecisions>(["decisions", KEY])?.entries?.[0]).toMatchObject({
        kept,
        kept_by: "alice",
        waiting_review: false,
      })
    );
    expect(screen.queryByRole("button", { name: CONTROL_LABELS.keep_decision })).toBeNull();
  } finally {
    view.unmount();
    decisions.mockRestore();
    keep.mockRestore();
  }
});

test("a decisions read asked before a Keep and answered after it leaves the decision kept, with no Keep", async () => {
  const user = userEvent.setup();
  const client = appQueryClient();
  client.setQueryData(["decisions", KEY], read);
  const kept: DecisionKeep = {
    artifact_id: document_.id,
    block_id: decision.block_id,
    changed_version: decision.changed_version,
    kept_at: "2026-11-06T00:00:00Z",
    kept_by: "alice",
  };
  let served = read;
  const reads: (() => void)[] = [];
  const decisions = spyOn(api, "getIssueDecisions").mockImplementation(() => {
    const answer = served;
    const { promise, resolve } = Promise.withResolvers<IssueDecisions>();
    reads.push(() => resolve(answer));
    return promise;
  });
  const keepAnswer = Promise.withResolvers<DecisionKeep>();
  const keep = spyOn(api, "keepDecision").mockImplementation(async () => {
    const answer = await keepAnswer.promise;
    served = readOf([{ ...decision, kept: answer, waiting_review: false }]);
    return answer;
  });
  const view = render(
    <QueryClientProvider client={client}>
      <DecisionActions document={document_} isClosed={false} nodeReference={REFERENCE} />
    </QueryClientProvider>
  );
  try {
    const button = await screen.findByRole("button", { name: CONTROL_LABELS.keep_decision });
    act(() => {
      void client.invalidateQueries({ exact: true, queryKey: ["decisions", KEY] });
    });
    await waitFor(() => expect(reads).toHaveLength(1));
    const query = client.getQueryCache().find({ exact: true, queryKey: ["decisions", KEY] });
    const before = query?.promise;
    if (before === undefined) throw new Error("the refresh asked no read of the decisions");

    await user.click(button);
    await waitFor(() => expect(keep).toHaveBeenCalledTimes(1));
    await act(async () => {
      keepAnswer.resolve(kept);
      await settle();
    });
    await waitFor(() =>
      expect(screen.queryByRole("button", { name: CONTROL_LABELS.keep_decision })).toBeNull()
    );

    await act(async () => {
      reads[0]?.();
      await before.catch(() => undefined);
    });
    expect(client.getQueryData<IssueDecisions>(["decisions", KEY])?.entries?.[0]).toMatchObject({
      kept,
      kept_by: "alice",
      waiting_review: false,
    });
    expect(
      screen.queryByRole("button", { name: CONTROL_LABELS.keep_decision }),
      "the read asked before the Keep offered Keep again"
    ).toBeNull();
  } finally {
    await act(async () => {
      view.unmount();
      keepAnswer.resolve(kept);
      for (const answer of reads) answer();
      await client.cancelQueries();
      client.clear();
    });
    decisions.mockRestore();
    keep.mockRestore();
  }
});

test.each(lateEndings)(
  "a Keep %s says that it may have been made",
  async (_ending, { stopped }) => {
    const keepDecision = spyOn(api, "keepDecision").mockRejectedValue(stopped);
    const { unmount } = renderActions();
    const { keep, keep_anew, keep_done } = DECISION_ACT_WORDS.stopped;
    try {
      await userEvent
        .setup()
        .click(await screen.findByRole("button", { name: CONTROL_LABELS.keep_decision }));
      expect((await screen.findByRole("alert")).textContent).toBe(
        stoppedWriteNote(`${keep.before}One tree, five presets${keep.after}`, keep_done, {
          anew: keep_anew,
          stopped,
        })
      );
    } finally {
      unmount();
      keepDecision.mockRestore();
    }
  }
);

test("Keep says that it keeps the decision and keeps the focus while its Keep is out, held rather than disabled, a second press keeps nothing, and it says Keep again once Dispatch refuses it", async () => {
  const answer = Promise.withResolvers<DecisionKeep>();
  const keepDecision = spyOn(api, "keepDecision").mockReturnValue(answer.promise);
  const user = userEvent.setup();
  const { unmount } = renderActions();
  const stopFocusFixup = emulateChromiumFocusFixup();
  try {
    const keep = await screen.findByRole("button", { name: CONTROL_LABELS.keep_decision });
    act(() => keep.focus());
    await user.keyboard("{Enter}");
    await waitFor(() => expect(keepDecision).toHaveBeenCalledTimes(1));
    await waitFor(() => expect(keep).toHaveAttribute("aria-disabled", "true"));
    expect(keep).toBeEnabled();
    expect(keep, "Keep dropped the focus while its Keep was out").toHaveFocus();
    expectWords(keep, { words: "Keeping…" });
    await user.keyboard("{Enter}");
    await user.click(keep);
    expect(keepDecision, "a second press of Keep kept the decision again").toHaveBeenCalledTimes(1);

    await act(async () =>
      answer.reject(new ApiError(409, { code: "DECISION_CHANGED", error: "the decision changed" }))
    );
    expect(await screen.findByRole("alert")).toHaveTextContent("the decision changed");
    expectWords(keep, { words: "Keep" });
  } finally {
    stopFocusFixup();
    unmount();
    keepDecision.mockRestore();
  }
});

test("guard: Keep pressed by keyboard puts the focus on the decision's row at its press, and a landing with no answer leaves it there", async () => {
  const keepDecision = spyOn(api, "keepDecision").mockRejectedValue(
    new ApiError(409, { code: "KEY_COMMITTED", error: "already made" })
  );
  const decisions = spyOn(api, "getIssueDecisions").mockResolvedValue(read);
  const text = spyDocumentText(DOCUMENT_TEXT);
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  client.setQueryData(["decisions", KEY], read);
  const view = render(
    <QueryClientProvider client={client}>
      <main>
        <div data-node-row="" tabIndex={-1}>
          <DecisionActions document={document_} isClosed={false} nodeReference={REFERENCE} />
        </div>
      </main>
    </QueryClientProvider>
  );
  const stopFocusFixup = emulateChromiumFocusFixup();
  try {
    const user = userEvent.setup();
    const row = view.container.querySelector<HTMLElement>("[data-node-row]");
    if (row === null) throw new Error("the page drew no decision row");
    const keep = await screen.findByRole("button", { name: CONTROL_LABELS.keep_decision });
    act(() => keep.focus());
    await user.keyboard("{Enter}");
    expect(focusedName(row, "the decision's row")).toBe("the decision's row");
    await waitFor(() => expect(keepDecision).toHaveBeenCalledTimes(1));
    await waitFor(() => expect(decisions.mock.calls.length).toBeGreaterThan(0));
    await afterFrameAndTasks();
    expect(focusedName(row, "the decision's row")).toBe("the decision's row");
  } finally {
    stopFocusFixup();
    view.unmount();
    client.clear();
    keepDecision.mockRestore();
    decisions.mockRestore();
    text.mockRestore();
  }
});

test("Send change hands the focus, which it gave to the decision's row, to an error that takes the page's place after it", async () => {
  const answer = Promise.withResolvers<never>();
  const createComment = answerIssueComments().mockReturnValue(answer.promise);
  const decisions = spyOn(api, "getIssueDecisions").mockResolvedValue(read);
  const text = spyDocumentText(DOCUMENT_TEXT);
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  client.setQueryData(["decisions", KEY], read);
  const page = (failed: boolean) => (
    <QueryClientProvider client={client}>
      {failed ? (
        <main key="failed">
          <ReplacingError label="Back to inbox" />
        </main>
      ) : (
        <main>
          <div data-node-row="" tabIndex={-1}>
            <DecisionActions document={document_} isClosed={false} nodeReference={REFERENCE} />
          </div>
        </main>
      )}
    </QueryClientProvider>
  );
  const view = render(page(false));
  const stopFocusFixup = emulateChromiumFocusFixup();
  try {
    const user = userEvent.setup();
    await user.click(await screen.findByRole("button", { name: CONTROL_LABELS.change_decision }));
    await user.type(screen.getByLabelText(CONTROL_LABELS.your_change), "Keep one preset.");
    const send = screen.getByRole("button", { name: CONTROL_LABELS.send_change });
    act(() => send.focus());
    await user.keyboard("{Enter}");
    await waitFor(() => expect(createComment).toHaveBeenCalledTimes(1));
    await act(async () => answer.resolve({ id: "comment-1" } as never));
    await waitFor(() => expect(send).not.toBeInTheDocument());
    await afterFrameAndTasks();
    expect(document.activeElement).not.toBe(document.body);
    view.rerender(page(true));
    const back = screen.getByRole("button", { name: "Back to inbox" });
    expect(focusedName(back, "Back to inbox")).toBe("Back to inbox");
  } finally {
    stopFocusFixup();
    view.unmount();
    client.clear();
    createComment.mockRestore();
    decisions.mockRestore();
    text.mockRestore();
  }
});

test("Send change says that it sends and keeps the focus while its change is out, held rather than disabled, a second press sends nothing, and it says Send change again once Dispatch refuses it", async () => {
  const answer = Promise.withResolvers<Comment>();
  const createComment = answerIssueComments().mockReturnValue(answer.promise);
  const user = userEvent.setup();
  const { text, unmount } = renderActions();
  const stopFocusFixup = emulateChromiumFocusFixup();
  try {
    await user.click(await screen.findByRole("button", { name: CONTROL_LABELS.change_decision }));
    await user.type(screen.getByLabelText(CONTROL_LABELS.your_change), "Keep one preset.");
    const send = screen.getByRole("button", { name: CONTROL_LABELS.send_change });
    act(() => send.focus());
    await user.keyboard("{Enter}");
    await waitFor(() => expect(createComment).toHaveBeenCalledTimes(1));
    await waitFor(() => expect(send).toHaveAttribute("aria-disabled", "true"));
    expect(send).toBeEnabled();
    expect(send, "Send change dropped the focus while its change was out").toHaveFocus();
    expectWords(send, { words: "Sending…" });
    await user.keyboard("{Enter}");
    await user.click(send);
    expect(text, "a second press read the document again").toHaveBeenCalledTimes(1);
    expect(createComment, "a second press sent the change again").toHaveBeenCalledTimes(1);

    await act(async () =>
      answer.reject(new ApiError(409, { code: "QUOTE_NOT_FOUND", error: "the quote is gone" }))
    );
    expect(await screen.findByRole("alert")).toHaveTextContent(ANSWER_LINES.change_not_sent);
    expectWords(send, { words: "Send change" });
  } finally {
    stopFocusFixup();
    unmount();
    createComment.mockRestore();
  }
});

test("unknown outcome: a kept Change's Send keeps the focus while its read is out, held rather than disabled, and keeps it in the page once its write takes the line away", async () => {
  const posted = answerIssueComments().mockImplementation(() => new Promise<never>(() => {}));
  const decisions = spyOn(api, "getIssueDecisions").mockResolvedValue(read);
  const documentText = spyDocumentText(DOCUMENT_TEXT);
  try {
    const { key, kept } = await keptChangeOf();

    const { client, writes } = reloadWith(key, kept);
    client.setQueryData(["decisions", KEY], read);
    const second = render(<main>{changePage(client)}</main>);
    const stopFocusFixup = emulateChromiumFocusFixup();
    const reread = Promise.withResolvers<ArtifactText>();
    try {
      const user = userEvent.setup();
      const line = (await screen.findByText(CHANGE_NOT_CONFIRMED)).parentElement as HTMLElement;
      const send = within(line).getByRole("button", { name: CONTROL_LABELS.send_change });
      documentText.mockImplementation(() => reread.promise);
      const reads = documentText.mock.calls.length;
      act(() => send.focus());
      await user.keyboard("{Enter}");
      await waitFor(() => expect(documentText.mock.calls.length).toBe(reads + 1));
      await waitFor(() => expect(send).toHaveAttribute("aria-disabled", "true"));
      expect(send).toBeEnabled();
      expectWords(send, { words: "Sending…" });
      expect(send, "the kept Change's Send dropped the focus while its read was out").toHaveFocus();
      await user.keyboard("{Enter}");
      await user.click(send);
      expect(documentText.mock.calls.length, "a second press read the document again").toBe(
        reads + 1
      );
      expect(posted, "a second press sent the Change").toHaveBeenCalledTimes(1);

      await act(async () => reread.resolve(artifactTextOf(DOCUMENT_TEXT)));
      await waitFor(() => expect(posted).toHaveBeenCalledTimes(2));
      await waitFor(() => expect(send).not.toBeInTheDocument());
      await waitFor(() =>
        expect(
          screen.getByRole("main").contains(document.activeElement),
          "the focus dropped to the page's body"
        ).toBe(true)
      );
    } finally {
      reread.resolve(artifactTextOf(DOCUMENT_TEXT));
      stopFocusFixup();
      second.unmount();
      writes.clear();
    }
  } finally {
    decisions.mockRestore();
    documentText.mockRestore();
  }
});

test("nothing went out: a kept Change's Retry keeps the focus in the page once its write takes the line away", async () => {
  const posted = answerIssueComments().mockImplementation(() => new Promise<never>(() => {}));
  const decisions = spyOn(api, "getIssueDecisions").mockResolvedValue(read);
  const documentText = spyDocumentText(DOCUMENT_TEXT);
  try {
    const { key, kept } = await keptChangeOf({ held: true });

    const { client, writes } = reloadWith(key, kept);
    client.setQueryData(["decisions", KEY], read);
    const second = render(<main>{changePage(client)}</main>);
    const stopFocusFixup = emulateChromiumFocusFixup();
    try {
      const user = userEvent.setup();
      const line = (await screen.findByText(ANSWER_LINES.change_interrupted))
        .parentElement as HTMLElement;
      const retry = within(line).getByRole("button", { name: CONTROL_LABELS.retry });
      act(() => retry.focus());
      await user.keyboard("{Enter}");
      await waitFor(() => expect(posted).toHaveBeenCalledTimes(1));
      await waitFor(() => expect(retry).not.toBeInTheDocument());
      await waitFor(() =>
        expect(
          screen.getByRole("main").contains(document.activeElement),
          "the focus dropped to the page's body"
        ).toBe(true)
      );
      expect(posted, "the Retry sent the Change more than once").toHaveBeenCalledTimes(1);
    } finally {
      stopFocusFixup();
      second.unmount();
      writes.clear();
    }
  } finally {
    decisions.mockRestore();
    documentText.mockRestore();
  }
});

test("unknown outcome: a kept Change's Discard hands the focus on at its press", async () => {
  answerIssueComments().mockImplementation(() => new Promise<never>(() => {}));
  const decisions = spyOn(api, "getIssueDecisions").mockResolvedValue(read);
  const documentText = spyDocumentText(DOCUMENT_TEXT);
  try {
    const { key, kept } = await keptChangeOf();

    const { client, writes } = reloadWith(key, kept);
    client.setQueryData(["decisions", KEY], read);
    const second = render(
      <MemoryRouter>
        <QueryClientProvider client={client}>
          <main>
            <div data-node-row="" tabIndex={-1}>
              <DecisionActions document={document_} isClosed={false} nodeReference={REFERENCE} />
            </div>
          </main>
        </QueryClientProvider>
      </MemoryRouter>
    );
    const stopFocusFixup = emulateChromiumFocusFixup();
    try {
      const user = userEvent.setup();
      const row = second.container.querySelector<HTMLElement>("[data-node-row]");
      if (row === null) throw new Error("the page drew no decision row");
      const line = (await screen.findByText(CHANGE_NOT_CONFIRMED)).parentElement as HTMLElement;
      const discard = within(line).getByRole("button", { name: DISCARD_LABEL });
      act(() => discard.focus());
      await user.keyboard("{Enter}");
      await waitFor(() => expect(discard).not.toBeInTheDocument());
      expect(focusedName(row, "the decision's row")).toBe("the decision's row");
    } finally {
      stopFocusFixup();
      second.unmount();
      writes.clear();
    }
  } finally {
    decisions.mockRestore();
    documentText.mockRestore();
  }
});

function renderBody(): { close: () => void; open: () => void; unmount: () => void } {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  client.setQueryData(["decisions", KEY], read);
  const decisions = spyOn(api, "getIssueDecisions").mockResolvedValue(read);
  const text = spyDocumentText(DOCUMENT_TEXT);
  const body = (drawn: boolean) => (
    <QueryClientProvider client={client}>
      <ChangeDraftsProvider>
        {drawn ? (
          <DecisionActions document={document_} isClosed={false} nodeReference={REFERENCE} />
        ) : null}
      </ChangeDraftsProvider>
    </QueryClientProvider>
  );
  const view = render(body(true));
  return {
    close: () => view.rerender(body(false)),
    open: () => view.rerender(body(true)),
    unmount: () => {
      view.unmount();
      decisions.mockRestore();
      text.mockRestore();
    },
  };
}

test("a Change being written comes back with its words when the body opens again", async () => {
  const user = userEvent.setup();
  const body = renderBody();
  try {
    await user.click(await screen.findByRole("button", { name: CONTROL_LABELS.change_decision }));
    await user.type(screen.getByLabelText(CONTROL_LABELS.your_change), "Keep one preset.");
    body.close();
    expect(screen.queryByLabelText(CONTROL_LABELS.your_change)).toBeNull();
    body.open();
    const field = screen.getByLabelText(CONTROL_LABELS.your_change);
    expect(
      field instanceof HTMLTextAreaElement ? field.value : "",
      "the words typed before the body closed did not come back"
    ).toBe("Keep one preset.");
    expect(
      screen
        .getByRole("button", { name: CONTROL_LABELS.change_decision })
        .getAttribute("aria-expanded")
    ).toBe("true");
    expect(document.activeElement, "the form that came back took the caret").not.toBe(field);
  } finally {
    body.unmount();
  }
});

test("a Change sent and left before Dispatch answers comes back closed", async () => {
  const createComment = answerIssueComments().mockImplementation(
    () => new Promise<never>(() => {})
  );
  const user = userEvent.setup();
  const body = renderBody();
  try {
    await user.click(await screen.findByRole("button", { name: CONTROL_LABELS.change_decision }));
    await user.type(screen.getByLabelText(CONTROL_LABELS.your_change), "Keep one preset.");
    await user.click(screen.getByRole("button", { name: CONTROL_LABELS.send_change }));
    await waitFor(() => expect(createComment).toHaveBeenCalledTimes(1));
    body.close();
    body.open();
    expect(
      screen.queryByLabelText(CONTROL_LABELS.your_change),
      "the sent Change came back open, with Send to press again"
    ).toBeNull();
    expect(
      screen
        .getByRole("button", { name: CONTROL_LABELS.change_decision })
        .getAttribute("aria-expanded")
    ).toBe("false");
  } finally {
    body.unmount();
    createComment.mockRestore();
  }
});

test("a Change that Dispatch refuses keeps its words when the body closes and opens again", async () => {
  const createComment = answerIssueComments().mockRejectedValue(
    new ApiError(409, { code: "QUOTE_NOT_FOUND", error: "the quote is not in the document" })
  );
  const user = userEvent.setup();
  const body = renderBody();
  try {
    await user.click(await screen.findByRole("button", { name: CONTROL_LABELS.change_decision }));
    await user.type(screen.getByLabelText(CONTROL_LABELS.your_change), "Keep one preset.");
    await user.click(screen.getByRole("button", { name: CONTROL_LABELS.send_change }));
    await screen.findByRole("alert");
    expect(createComment).toHaveBeenCalledTimes(1);
    body.close();
    body.open();
    const field = screen.queryByLabelText(CONTROL_LABELS.your_change);
    expect(field, "the refused Change came back closed, its words lost").not.toBeNull();
    expect(field instanceof HTMLTextAreaElement ? field.value : "").toBe("Keep one preset.");
  } finally {
    body.unmount();
    createComment.mockRestore();
  }
});

test("a refused send shows the plain words and keeps the draft", async () => {
  const refusal =
    "anchor quote matches 2 places; pass a zero-based occurrence to choose one of them";
  const createComment = answerIssueComments().mockRejectedValue(
    new ApiError(409, { code: "QUOTE_AMBIGUOUS", error: refusal })
  );
  const user = userEvent.setup();
  const body = renderBody();
  try {
    await user.click(await screen.findByRole("button", { name: CONTROL_LABELS.change_decision }));
    await user.type(screen.getByLabelText(CONTROL_LABELS.your_change), "Keep one preset.");
    await user.click(screen.getByRole("button", { name: CONTROL_LABELS.send_change }));
    const alert = await screen.findByRole("alert");
    expect(alert.textContent).toBe(ANSWER_LINES.change_not_sent);
    expect(document.body.textContent, "the row draws the server's own words").not.toContain(
      "occurrence"
    );
    const field = screen.getByLabelText(CONTROL_LABELS.your_change);
    expect(field instanceof HTMLTextAreaElement ? field.value : "").toBe("Keep one preset.");
  } finally {
    body.unmount();
    createComment.mockRestore();
  }
});

test("the Change's box says a mention of the issue's stopped role waits for its next session", async () => {
  const restore = answerStoppedRolePicker();
  const user = userEvent.setup();
  const { unmount } = renderActions();
  try {
    await user.click(await screen.findByRole("button", { name: CONTROL_LABELS.change_decision }));
    const field = screen.getByLabelText(CONTROL_LABELS.your_change) as HTMLTextAreaElement;
    const row = await stoppedReviewerRow(user, field);
    expect(row).toContain(KEPT_ROLE_ROW);
    expect(row).not.toContain("not told");
  } finally {
    unmount();
    restore();
  }
});

test("the Change form is named after the heading's plain words", async () => {
  const text = decisionText(
    "d1",
    "## **One** tree, five presets\n\nThe presets are queries over the one tree."
  );
  const marked: Decision = {
    ...decision,
    heading: "**One** tree, five presets",
    text,
    text_tree: displayTree(text),
  };
  const user = userEvent.setup();
  const { unmount } = renderActions(readOf([marked]), DOCUMENT_TEXT, { page: true });
  try {
    await user.click(await screen.findByRole("button", { name: CONTROL_LABELS.change_decision }));
    expect(
      await screen.findByRole("form", {
        name: `${CONTROL_LABELS.change_decision} One tree, five presets`,
      })
    ).toBeTruthy();
  } finally {
    unmount();
  }
});

const ABOVE: Decision = {
  ...decision,
  block_id: "d0",
  heading: "Keep the model pure",
  ref: `dispatch://${KEY}/spec#b-d0`,
  text: decisionText("d0", "## Keep the model pure\n\nKeep the model pure. Draw it once."),
};
const OWN: Decision = {
  ...decision,
  heading: "Draw it once",
  text: decisionText("d1", "## Draw it once\n\nDraw it once."),
};

function ambiguousQuote(quote: string, places: number): ApiError {
  return new ApiError(409, {
    candidates: Array.from({ length: places }, (_unused, at) => ({
      context: quote,
      from: 40 * at + 1,
      to: 40 * at + 1 + quote.length,
    })),
    code: "TARGET_AMBIGUOUS",
    error: `"${quote}" matches ${places} places; pass a zero-based occurrence, or quote more of the surrounding text`,
  });
}

test("a Change whose document read fails names no place, and its refusal keeps the draft", async () => {
  const createComment = answerIssueComments().mockRejectedValue(ambiguousQuote("Draw it once.", 2));
  const user = userEvent.setup();
  const { text, unmount } = renderActions(
    readOf([ABOVE, OWN]),
    new ApiError(503, { code: "UNAVAILABLE", error: "the store is not reachable" })
  );
  try {
    await user.click(await screen.findByRole("button", { name: CONTROL_LABELS.change_decision }));
    await user.type(screen.getByLabelText(CONTROL_LABELS.your_change), "Say where.");
    await user.click(screen.getByRole("button", { name: CONTROL_LABELS.send_change }));
    const alert = await screen.findByRole("alert");
    expect(text).toHaveBeenCalledTimes(1);
    expect(
      text,
      "the Change read another document's text than its decision's"
    ).toHaveBeenCalledWith(document_.id);
    expect(createComment).toHaveBeenCalledTimes(1);
    const anchor = createComment.mock.calls[0]?.[1]?.anchor;
    expect(anchor?.quote).toBe("Draw it once.");
    expect(anchor?.occurrence, "a Change with no reading named a place").toBeUndefined();
    expect(alert.textContent).toBe(ANSWER_LINES.change_not_sent);
    const field = screen.getByLabelText(CONTROL_LABELS.your_change);
    expect(field instanceof HTMLTextAreaElement ? field.value : "").toBe("Say where.");
  } finally {
    unmount();
    createComment.mockRestore();
  }
});

beforeAll(async () => {
  await warmMarkdownRenderer();
});

async function quoteOf(fields: Pick<Decision, "text" | "text_tree">): Promise<string> {
  const user = userEvent.setup();
  const { unmount } = renderActions(readOf([{ ...decision, ...fields }]));
  try {
    await user.click(await screen.findByRole("button", { name: CONTROL_LABELS.change_decision }));
    return screen.getByTestId("decision-quote").textContent ?? "";
  } finally {
    unmount();
  }
}

test("the quote of a first block that is a list holds one space between its items", async () => {
  const text = decisionText(
    "d1",
    "## Name them notices\n\n- **alpha**\n- beta\n\nThat is the whole of it."
  );
  expect(await quoteOf({ text, text_tree: displayTree(text) })).toBe("alpha beta");
});

test("the quote of a first block with a hard break holds one space between its lines", async () => {
  const text = decisionText(
    "d1",
    "## Wrap the lines\n\nline one  \nline two\n\nThat is the whole of it."
  );
  expect(await quoteOf({ text, text_tree: displayTree(text) })).toBe("line one line two");
});

test("a decision whose answer carried no reading quotes its first paragraph's markdown", async () => {
  const text = decisionText(
    "d1",
    "## Keep a log\n\nA log is enough.\n\nUnsure: the index may be slow."
  );
  expect(await quoteOf({ text, text_tree: undefined })).toBe("A log is enough.");
});

test("the Change quotes its block's plain-text projection and anchors to the document's own words", async () => {
  const written = "The presets read dispatch://CORE-7 first.";
  const text = decisionText("d1", `## One tree, five presets\n\n${written}`);
  const cited: Decision = { ...decision, text, text_tree: displayTree(text) };
  const answer = readOf([cited]);
  const names = publishedNames(new Map([["dispatch://CORE-7", "Draw the rows"]]));
  const createComment = answerIssueComments().mockImplementation(
    () => new Promise<never>(() => {})
  );
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  client.setQueryData(["decisions", KEY], answer);
  const decisions = spyOn(api, "getIssueDecisions").mockResolvedValue(answer);
  const documentText = spyDocumentText(`# Spec of CORE-1\n\n## Decisions\n\n${text}`);
  const user = userEvent.setup();
  const view = render(
    <QueryClientProvider client={client}>
      <ReferenceNamesProvider>
        <Publisher published={names} />
        <DecisionActions document={document_} isClosed={false} nodeReference={REFERENCE} />
      </ReferenceNamesProvider>
    </QueryClientProvider>
  );
  try {
    await user.click(await screen.findByRole("button", { name: CONTROL_LABELS.change_decision }));
    await waitFor(() =>
      expect(screen.getByTestId("decision-quote").textContent).toBe(
        "The presets read CORE-7 first."
      )
    );
    await user.type(screen.getByLabelText(CONTROL_LABELS.your_change), "Say where.");
    await user.click(screen.getByRole("button", { name: CONTROL_LABELS.send_change }));
    await waitFor(() => expect(createComment).toHaveBeenCalledTimes(1));
    expect(createComment.mock.calls[0]?.[1]?.anchor?.quote).toBe(written);
  } finally {
    view.unmount();
    decisions.mockRestore();
    documentText.mockRestore();
    createComment.mockRestore();
  }
});

function changePage(client: QueryClient): ReactNode {
  return (
    <MemoryRouter>
      <QueryClientProvider client={client}>
        <PendingWritesIndicator />
        <DecisionActions document={document_} isClosed={false} nodeReference={REFERENCE} />
      </QueryClientProvider>
    </MemoryRouter>
  );
}

async function sendChange(text: string): Promise<void> {
  const user = userEvent.setup();
  await user.click(await screen.findByRole("button", { name: CONTROL_LABELS.change_decision }));
  await user.type(screen.getByLabelText(CONTROL_LABELS.your_change), text);
  await user.click(screen.getByRole("button", { name: CONTROL_LABELS.send_change }));
}

const CHANGE_INPUT = {
  anchor: {
    artifact: document_.id,
    occurrence: 0,
    quote: "The presets are queries over the one tree.",
  },
  body: "Keep one preset.",
};

test("nothing went out: a Change a reload interrupted before its request went out says Not sent beside one Pending changes row with no alert, and its Retry sends it", async () => {
  const posted = answerIssueComments();
  const decisions = spyOn(api, "getIssueDecisions").mockResolvedValue(read);
  const documentText = spyDocumentText(DOCUMENT_TEXT);
  try {
    const before = signedInClient();
    before.setQueryData(["decisions", KEY], read);
    const beforeWrites = writesOf(before);
    beforeWrites.holdFor("alice");
    const first = render(changePage(before));
    let key = "";
    let kept: Record<string, unknown> = {};
    try {
      await sendChange("Keep one preset.");
      await waitFor(() => expect(beforeWrites.rows()).toHaveLength(1));
      expect(posted).not.toHaveBeenCalled();
      key = beforeWrites.rows()[0]?.key ?? "";
      kept = keptWriteOf(key);
      expect(kept.carried).toBeNull();
      expect(kept.subject).toBe(`change:${REFERENCE}`);
    } finally {
      first.unmount();
      beforeWrites.clear();
    }

    const { client, writes } = reloadWith(key, kept);
    client.setQueryData(["decisions", KEY], read);
    const second = render(changePage(client));
    try {
      const note = await screen.findByText(
        "Not sent: this page was closed before your change went out."
      );
      const line = note.parentElement as HTMLElement;
      expect(screen.queryByRole("alert")).toBeNull();
      expect(screen.queryByRole("status")).toBeNull();
      expect(within(line).getByRole("button", { name: "Discard" })).toBeDefined();
      const corner = screen.getByTestId("pending-writes");
      expect(within(corner).getAllByRole("listitem")).toHaveLength(1);
      expect(
        within(corner).getByText(
          /^Not saved: Change One tree, five presets — this page was closed before it went out\./
        )
      ).toBeInTheDocument();
      expect(within(corner).queryByRole("alert")).toBeNull();
      const landed = Promise.withResolvers<Comment>();
      posted.mockImplementation(() => landed.promise);
      await userEvent.setup().click(within(line).getByRole("button", { name: "Retry" }));
      await waitFor(() => expect(posted).toHaveBeenCalledTimes(1));
      expect(posted.mock.calls[0]?.[0]).toBe(KEY);
      expect(posted.mock.calls[0]?.[1]).toEqual(CHANGE_INPUT);
      expect(posted.mock.calls[0]?.[2].key).toBe(key);
      await act(async () => landed.resolve({} as Comment));
      await waitFor(() =>
        expect(
          screen.queryByText("Not sent: this page was closed before your change went out.")
        ).toBeNull()
      );
      expect(screen.queryByTestId("pending-writes")).toBeNull();
    } finally {
      second.unmount();
      writes.clear();
    }
  } finally {
    decisions.mockRestore();
    documentText.mockRestore();
  }
});

test("unknown outcome: a Change a reload interrupted after its request went out says Dispatch has not confirmed it beside one Pending changes row with no alert, and Send posts it as a new comment", async () => {
  const posted = answerIssueComments().mockImplementation(() => new Promise<never>(() => {}));
  const decisions = spyOn(api, "getIssueDecisions").mockResolvedValue(read);
  const documentText = spyDocumentText(DOCUMENT_TEXT);
  try {
    const before = signedInClient();
    before.setQueryData(["decisions", KEY], read);
    const first = render(changePage(before));
    let key = "";
    let kept: Record<string, unknown> = {};
    try {
      await sendChange("Keep one preset.");
      await waitFor(() => expect(posted).toHaveBeenCalledTimes(1));
      key = posted.mock.calls[0]?.[2].key ?? "";
      kept = keptWriteOf(key);
      expect(kept.carried).toBe("POST");
      expect(kept.subject).toBe(`change:${REFERENCE}`);
    } finally {
      first.unmount();
      writesOf(before).clear();
    }

    const { client, writes } = reloadWith(key, kept);
    client.setQueryData(["decisions", KEY], read);
    const second = render(changePage(client));
    try {
      const note = await screen.findByText(CHANGE_NOT_CONFIRMED);
      const line = note.parentElement as HTMLElement;
      expect(screen.queryByRole("alert")).toBeNull();
      expect(screen.queryByRole("status")).toBeNull();
      expect(within(line).queryByRole("button", { name: "Retry" })).toBeNull();
      const corner = screen.getByTestId("pending-writes");
      expect(within(corner).getAllByRole("listitem")).toHaveLength(1);
      expect(
        within(corner).getByText(
          /^Not confirmed: Change One tree, five presets — it may have been posted\./
        )
      ).toBeInTheDocument();
      expect(within(corner).queryByRole("alert")).toBeNull();
      const landed = Promise.withResolvers<Comment>();
      posted.mockImplementation(() => landed.promise);
      await userEvent
        .setup()
        .click(within(line).getByRole("button", { name: CONTROL_LABELS.send_change }));
      await waitFor(() => expect(posted).toHaveBeenCalledTimes(2));
      expect(posted.mock.calls[1]?.[1]).toEqual(CHANGE_INPUT);
      expect(posted.mock.calls[1]?.[2].key).not.toBe(key);
      await act(async () => landed.resolve({} as Comment));
      await waitFor(() => expect(screen.queryByText(CHANGE_NOT_CONFIRMED)).toBeNull());
      expect(screen.queryByTestId("pending-writes")).toBeNull();
      expect(writes.rows()).toEqual([]);
    } finally {
      second.unmount();
      writes.clear();
    }
  } finally {
    decisions.mockRestore();
    documentText.mockRestore();
  }
});

test("unknown outcome: a kept Change's Send reads the decision's anchor again over the document as it is now", async () => {
  const posted = answerIssueComments().mockImplementation(() => new Promise<never>(() => {}));
  const decisions = spyOn(api, "getIssueDecisions").mockResolvedValue(read);
  const documentText = spyDocumentText(DOCUMENT_TEXT);
  try {
    const before = signedInClient();
    before.setQueryData(["decisions", KEY], read);
    const first = render(changePage(before));
    let key = "";
    let kept: Record<string, unknown> = {};
    try {
      await sendChange(CHANGE_INPUT.body);
      await waitFor(() => expect(posted).toHaveBeenCalledTimes(1));
      expect(posted.mock.calls[0]?.[1]).toEqual(CHANGE_INPUT);
      key = posted.mock.calls[0]?.[2].key ?? "";
      kept = keptWriteOf(key);
    } finally {
      first.unmount();
      writesOf(before).clear();
    }

    const { client, writes } = reloadWith(key, kept);
    client.setQueryData(["decisions", KEY], read);
    const second = render(changePage(client));
    try {
      const user = userEvent.setup();
      const note = await screen.findByText(CHANGE_NOT_CONFIRMED);
      const line = note.parentElement as HTMLElement;
      await user.click(screen.getByRole("button", { name: CONTROL_LABELS.change_decision }));
      await user.type(screen.getByLabelText(CONTROL_LABELS.your_change), "Say where.");
      const form = screen.getByRole("form");
      const formSend = within(form).getByRole("button", { name: CONTROL_LABELS.send_change });
      expect(formSend).not.toHaveAttribute("aria-disabled");

      const quotedAbove = DOCUMENT_TEXT.replace(
        "## Decisions",
        `${CHANGE_INPUT.anchor.quote}\n\n## Decisions`
      );
      const reread = Promise.withResolvers<ArtifactText>();
      documentText.mockImplementation(() => reread.promise);
      await user.click(within(line).getByRole("button", { name: CONTROL_LABELS.send_change }));
      await waitFor(() => expect(formSend).toHaveAttribute("aria-disabled", "true"));
      expect(
        posted.mock.calls[1]?.[1],
        "the kept Change's Send posted before it read the document again"
      ).toBeUndefined();

      await act(async () => reread.resolve(artifactTextOf(quotedAbove)));
      await waitFor(() => expect(posted).toHaveBeenCalledTimes(2));
      expect(posted.mock.calls[1]?.[1]).toEqual({
        ...CHANGE_INPUT,
        anchor: { ...CHANGE_INPUT.anchor, occurrence: 1 },
      });
      expect(posted.mock.calls[1]?.[2].key).not.toBe(key);
    } finally {
      second.unmount();
      writes.clear();
    }
  } finally {
    decisions.mockRestore();
    documentText.mockRestore();
  }
});

test("unknown outcome: a kept Change stays kept in the tab while its Send reads the document again", async () => {
  const posted = answerIssueComments().mockImplementation(() => new Promise<never>(() => {}));
  const decisions = spyOn(api, "getIssueDecisions").mockResolvedValue(read);
  const documentText = spyDocumentText(DOCUMENT_TEXT);
  const keptChanges = () =>
    Object.keys(window.sessionStorage)
      .filter((name) => name.startsWith("dispatch.write:"))
      .map(
        (name) => JSON.parse(window.sessionStorage.getItem(name) ?? "{}") as { subject?: string }
      )
      .filter((record) => record.subject === `change:${decision.ref}`);
  try {
    const before = signedInClient();
    before.setQueryData(["decisions", KEY], read);
    const first = render(changePage(before));
    let key = "";
    let kept: Record<string, unknown> = {};
    try {
      await sendChange(CHANGE_INPUT.body);
      await waitFor(() => expect(posted).toHaveBeenCalledTimes(1));
      key = posted.mock.calls[0]?.[2].key ?? "";
      kept = keptWriteOf(key);
    } finally {
      first.unmount();
      writesOf(before).clear();
    }

    const { client, writes } = reloadWith(key, kept);
    client.setQueryData(["decisions", KEY], read);
    const second = render(changePage(client));
    try {
      const user = userEvent.setup();
      const note = await screen.findByText(CHANGE_NOT_CONFIRMED);
      const line = note.parentElement as HTMLElement;
      expect(keptChanges()).toHaveLength(1);
      const reread = Promise.withResolvers<ArtifactText>();
      documentText.mockImplementation(() => reread.promise);
      await user.click(within(line).getByRole("button", { name: CONTROL_LABELS.send_change }));
      await waitFor(() => expect(documentText).toHaveBeenCalled());
      expect(posted.mock.calls[1]).toBeUndefined();
      expect(
        keptChanges(),
        "while the kept Change's Send reads the document, a reload finds no record of the Change"
      ).toHaveLength(1);

      await act(async () => reread.resolve(artifactTextOf(DOCUMENT_TEXT)));
      await waitFor(() => expect(posted).toHaveBeenCalledTimes(2));
      expect(keptChanges()).toHaveLength(1);
    } finally {
      second.unmount();
      writes.clear();
    }
  } finally {
    decisions.mockRestore();
    documentText.mockRestore();
  }
});

test("unknown outcome: a kept Change retried from Pending changes while its Send reads the document goes out once", async () => {
  const posted = answerIssueComments().mockImplementation(() => new Promise<never>(() => {}));
  const decisions = spyOn(api, "getIssueDecisions").mockResolvedValue(read);
  const documentText = spyDocumentText(DOCUMENT_TEXT);
  try {
    const before = signedInClient();
    before.setQueryData(["decisions", KEY], read);
    const first = render(changePage(before));
    let key = "";
    let kept: Record<string, unknown> = {};
    try {
      await sendChange(CHANGE_INPUT.body);
      await waitFor(() => expect(posted).toHaveBeenCalledTimes(1));
      key = posted.mock.calls[0]?.[2].key ?? "";
      kept = keptWriteOf(key);
    } finally {
      first.unmount();
      writesOf(before).clear();
    }

    const { client, writes } = reloadWith(key, kept);
    client.setQueryData(["decisions", KEY], read);
    const second = render(changePage(client));
    try {
      const user = userEvent.setup();
      const note = await screen.findByText(CHANGE_NOT_CONFIRMED);
      const line = note.parentElement as HTMLElement;
      const reread = Promise.withResolvers<ArtifactText>();
      documentText.mockImplementation(() => reread.promise);
      const reads = documentText.mock.calls.length;
      await user.click(within(line).getByRole("button", { name: CONTROL_LABELS.send_change }));
      await waitFor(() => expect(documentText.mock.calls.length).toBeGreaterThan(reads));
      const landed = Promise.withResolvers<Comment>();
      posted.mockImplementation(() => landed.promise);
      const corner = screen.getByTestId("pending-writes");
      await user.click(within(corner).getByRole("button", { name: "Retry" }));
      await waitFor(() => expect(posted).toHaveBeenCalledTimes(2));
      expect(posted.mock.calls[1]?.[2].key).toBe(key);

      await act(async () => reread.resolve(artifactTextOf(DOCUMENT_TEXT)));
      await act(async () => landed.resolve({} as Comment));
      await waitFor(() => expect(writes.rows().some((row) => row.key === key)).toBe(false));
      expect(
        writes.rows(),
        "the kept Change's Send posted the Change again beside the reader's Retry"
      ).toEqual([]);
      expect(
        posted.mock.calls.map((call) => call[2].key),
        "a comment went out under a new key beside the reader's Retry"
      ).toEqual([key, key]);
    } finally {
      second.unmount();
      writes.clear();
    }
  } finally {
    decisions.mockRestore();
    documentText.mockRestore();
  }
});

test("unknown outcome: a kept Change retried from Pending changes and refused while its Send reads the document keeps its refusal and sends nothing", async () => {
  const posted = answerIssueComments().mockImplementation(() => new Promise<never>(() => {}));
  const decisions = spyOn(api, "getIssueDecisions").mockResolvedValue(read);
  const documentText = spyDocumentText(DOCUMENT_TEXT);
  try {
    const { key, kept } = await keptChangeOf();

    const { client, writes } = reloadWith(key, kept);
    client.setQueryData(["decisions", KEY], read);
    const second = render(changePage(client));
    try {
      const user = userEvent.setup();
      const line = (await screen.findByText(CHANGE_NOT_CONFIRMED)).parentElement as HTMLElement;
      const reread = Promise.withResolvers<ArtifactText>();
      documentText.mockImplementation(() => reread.promise);
      const reads = documentText.mock.calls.length;
      await user.click(within(line).getByRole("button", { name: CONTROL_LABELS.send_change }));
      await waitFor(() => expect(documentText.mock.calls.length).toBeGreaterThan(reads));
      posted.mockRejectedValue(
        new ApiError(422, { code: "COMMENT_INVALID", error: "the comment cannot be posted" })
      );
      const corner = screen.getByTestId("pending-writes");
      await user.click(within(corner).getByRole("button", { name: "Retry" }));
      const refusal = "Not saved: Change One tree, five presets — the comment cannot be posted";
      expect(await within(corner).findByText(refusal)).toBeInTheDocument();
      expect(within(corner).queryByRole("alert")).toBeNull();
      expect(posted.mock.calls[1]?.[2].key).toBe(key);

      await act(async () => reread.resolve(artifactTextOf(DOCUMENT_TEXT)));
      expect(
        posted.mock.calls.map((call) => call[2].key),
        "the kept Change's Send posted a new Change beside the reader's refused Retry"
      ).toEqual([key, key]);
      const shown = screen.getByTestId("pending-writes");
      expect(within(shown).getAllByRole("listitem")).toHaveLength(1);
      expect(
        within(shown).queryByText(refusal),
        "the kept Change's Send dropped the refusal of the reader's Retry unread"
      ).toBeInTheDocument();
      expect(within(shown).queryByRole("alert")).toBeNull();
      expectWords(screen.getByRole("button", { name: CONTROL_LABELS.send_change }), {
        words: "Send change",
      });
    } finally {
      second.unmount();
      writes.clear();
    }
  } finally {
    decisions.mockRestore();
    documentText.mockRestore();
  }
});

test("unknown outcome: the form's Send reading its anchor holds a kept Change's Send", async () => {
  const posted = answerIssueComments().mockImplementation(() => new Promise<never>(() => {}));
  const decisions = spyOn(api, "getIssueDecisions").mockResolvedValue(read);
  const documentText = spyDocumentText(DOCUMENT_TEXT);
  try {
    const before = signedInClient();
    before.setQueryData(["decisions", KEY], read);
    const first = render(changePage(before));
    let key = "";
    let kept: Record<string, unknown> = {};
    try {
      await sendChange(CHANGE_INPUT.body);
      await waitFor(() => expect(posted).toHaveBeenCalledTimes(1));
      key = posted.mock.calls[0]?.[2].key ?? "";
      kept = keptWriteOf(key);
    } finally {
      first.unmount();
      writesOf(before).clear();
    }

    const { client, writes } = reloadWith(key, kept);
    client.setQueryData(["decisions", KEY], read);
    const second = render(changePage(client));
    try {
      const user = userEvent.setup();
      const note = await screen.findByText(CHANGE_NOT_CONFIRMED);
      const line = note.parentElement as HTMLElement;
      const keptSend = within(line).getByRole("button", { name: CONTROL_LABELS.send_change });
      await user.click(screen.getByRole("button", { name: CONTROL_LABELS.change_decision }));
      await user.type(screen.getByLabelText(CONTROL_LABELS.your_change), "Say where.");
      expect(keptSend).toBeEnabled();

      const reread = Promise.withResolvers<ArtifactText>();
      documentText.mockImplementation(() => reread.promise);
      const form = screen.getByRole("form");
      const formSend = within(form).getByRole("button", { name: CONTROL_LABELS.send_change });
      await user.click(formSend);
      await waitFor(() => expect(keptSend).toHaveAttribute("aria-disabled", "true"));
      expectWords(formSend, { words: "Sending…" });
      expectWords(keptSend, { words: "Send change" });
      expect(
        posted.mock.calls[1]?.[1],
        "the form's Send posted before it read the document"
      ).toBeUndefined();

      await act(async () => reread.resolve(artifactTextOf(DOCUMENT_TEXT)));
      await waitFor(() => expect(posted).toHaveBeenCalledTimes(2));
      expect(posted.mock.calls[1]?.[1]).toEqual({ ...CHANGE_INPUT, body: "Say where." });

      second.unmount();
      const again = render(changePage(client));
      try {
        const keptLine = (await screen.findByText(CHANGE_NOT_CONFIRMED)).parentElement;
        const [send] = within(keptLine as HTMLElement).getAllByRole("button");
        expect(send).toHaveAttribute("aria-disabled", "true");
        expectWords(send as HTMLElement, { words: "Send change" });
      } finally {
        again.unmount();
      }
    } finally {
      second.unmount();
      writes.clear();
    }
  } finally {
    decisions.mockRestore();
    documentText.mockRestore();
  }
});

const unreachable = () => new ApiError(503, { code: "UNAVAILABLE", error: "the server is down" });

test.each(lateEndings)(
  "a Change %s while its form is open is said once, by the form, with one Send",
  async (_ending, { end, stopped }) => {
    jest.useFakeTimers();
    const user = userOnFakeClock();
    const posted = answerIssueComments().mockRejectedValue(unreachable());
    const decisions = spyOn(api, "getIssueDecisions").mockResolvedValue(read);
    const documentText = spyDocumentText(DOCUMENT_TEXT);
    const client = signedInClient();
    client.setQueryData(["decisions", KEY], read);
    const view = render(changePage(client));
    try {
      await user.click(await screen.findByRole("button", { name: CONTROL_LABELS.change_decision }));
      await user.type(screen.getByLabelText(CONTROL_LABELS.your_change), "Keep one preset.");
      await user.click(screen.getByRole("button", { name: CONTROL_LABELS.send_change }));
      await waitFor(() => expect(posted).toHaveBeenCalled());
      await end(client, posted);

      const alert = await screen.findByRole("alert");
      const { change, change_anew, change_done } = DECISION_ACT_WORDS.stopped;
      expect(alert.textContent).toBe(
        stoppedWriteNote(change, change_done, { anew: change_anew, stopped })
      );
      expect(screen.getAllByRole("alert")).toHaveLength(1);
      expect(screen.getAllByRole("button", { name: CONTROL_LABELS.send_change })).toHaveLength(1);
      expect(screen.getByLabelText(CONTROL_LABELS.your_change)).toHaveValue("Keep one preset.");
    } finally {
      view.unmount();
      writesOf(client).clear();
      decisions.mockRestore();
      documentText.mockRestore();
      realClock();
    }
  }
);

test("a kept Change's Send stopped while the form is open is said once, by the form, with one Send", async () => {
  const posted = answerIssueComments().mockImplementation(() => new Promise<never>(() => {}));
  const decisions = spyOn(api, "getIssueDecisions").mockResolvedValue(read);
  const documentText = spyDocumentText(DOCUMENT_TEXT);
  try {
    const before = signedInClient();
    before.setQueryData(["decisions", KEY], read);
    const first = render(changePage(before));
    let key = "";
    let kept: Record<string, unknown> = {};
    try {
      await sendChange("Keep one preset.");
      await waitFor(() => expect(posted).toHaveBeenCalledTimes(1));
      key = posted.mock.calls[0]?.[2].key ?? "";
      kept = keptWriteOf(key);
    } finally {
      first.unmount();
      writesOf(before).clear();
    }

    jest.useFakeTimers();
    const user = userOnFakeClock();
    const { client, writes } = reloadWith(key, kept);
    client.setQueryData(["decisions", KEY], read);
    const second = render(changePage(client));
    try {
      const line = (await screen.findByText(CHANGE_NOT_CONFIRMED)).parentElement as HTMLElement;
      expect(screen.queryByRole("alert")).toBeNull();
      await user.click(screen.getByRole("button", { name: CONTROL_LABELS.change_decision }));
      await user.type(screen.getByLabelText(CONTROL_LABELS.your_change), "Say where.");
      posted.mockRejectedValue(unreachable());
      await user.click(within(line).getByRole("button", { name: CONTROL_LABELS.send_change }));
      await waitFor(() => expect(posted).toHaveBeenCalledTimes(2));
      expect(posted.mock.calls[1]?.[1]).toEqual(CHANGE_INPUT);
      await stopTheLateWrite(client);

      const alert = await screen.findByRole("alert");
      expect(alert.textContent).toBe(CHANGE_NOT_CONFIRMED);
      expect(screen.getAllByRole("alert")).toHaveLength(1);
      expect(screen.getAllByRole("button", { name: CONTROL_LABELS.send_change })).toHaveLength(1);
    } finally {
      second.unmount();
      writes.clear();
    }
  } finally {
    decisions.mockRestore();
    documentText.mockRestore();
    realClock();
  }
});

test("a kept Change's Retry holds the form's Send while it is out", async () => {
  const posted = answerIssueComments();
  const decisions = spyOn(api, "getIssueDecisions").mockResolvedValue(read);
  const documentText = spyDocumentText(DOCUMENT_TEXT);
  try {
    const before = signedInClient();
    before.setQueryData(["decisions", KEY], read);
    const beforeWrites = writesOf(before);
    beforeWrites.holdFor("alice");
    const first = render(changePage(before));
    let key = "";
    let kept: Record<string, unknown> = {};
    try {
      await sendChange("Keep one preset.");
      await waitFor(() => expect(beforeWrites.rows()).toHaveLength(1));
      key = beforeWrites.rows()[0]?.key ?? "";
      kept = keptWriteOf(key);
    } finally {
      first.unmount();
      beforeWrites.clear();
    }

    const { client, writes } = reloadWith(key, kept);
    client.setQueryData(["decisions", KEY], read);
    const second = render(changePage(client));
    try {
      const user = userEvent.setup();
      const line = (
        await screen.findByText("Not sent: this page was closed before your change went out.")
      ).parentElement as HTMLElement;
      expect(screen.queryByRole("alert")).toBeNull();
      await user.click(screen.getByRole("button", { name: CONTROL_LABELS.change_decision }));
      await user.type(screen.getByLabelText(CONTROL_LABELS.your_change), "Say where.");
      const send = screen.getByRole("button", { name: CONTROL_LABELS.send_change });
      expect(send).toBeEnabled();

      const landed = Promise.withResolvers<Comment>();
      posted.mockImplementation(() => landed.promise);
      await user.click(within(line).getByRole("button", { name: CONTROL_LABELS.retry }));
      await waitFor(() => expect(posted).toHaveBeenCalledTimes(1));
      expect(posted.mock.calls[0]?.[2].key).toBe(key);
      await waitFor(() => expect(send).toHaveAttribute("aria-disabled", "true"));
      expect(send).toBeEnabled();
      expectWords(send, { words: "Send change" });
      await user.click(send);
      expect(posted).toHaveBeenCalledTimes(1);

      await act(async () => landed.resolve({} as Comment));
      await waitFor(() => expect(send).not.toHaveAttribute("aria-disabled"));
      expect(send).toBeEnabled();
      expect(posted).toHaveBeenCalledTimes(1);
    } finally {
      second.unmount();
      writes.clear();
    }
  } finally {
    decisions.mockRestore();
    documentText.mockRestore();
  }
});

async function keptChangeOf({ held = false }: { held?: boolean } = {}): Promise<{
  key: string;
  kept: Record<string, unknown>;
}> {
  const before = signedInClient();
  before.setQueryData(["decisions", KEY], read);
  const beforeWrites = writesOf(before);
  if (held) beforeWrites.holdFor("alice");
  const first = render(changePage(before));
  try {
    await sendChange(CHANGE_INPUT.body);
    await waitFor(() => expect(beforeWrites.rows()[0]?.sent).toBe(!held));
    const key = beforeWrites.rows()[0]?.key ?? "";
    return { key, kept: keptWriteOf(key) };
  } finally {
    first.unmount();
    beforeWrites.clear();
  }
}

test.each([
  { held: true, line: ANSWER_LINES.change_interrupted, words: "Retry" },
  { held: false, line: CHANGE_NOT_CONFIRMED, words: "Send change" },
])(
  "$words of one kept Change leaves the words of another kept Change's $words alone while it is out",
  async ({ held, line, words }) => {
    const posted = answerIssueComments().mockImplementation(() => new Promise<never>(() => {}));
    const decisions = spyOn(api, "getIssueDecisions").mockResolvedValue(read);
    const documentText = spyDocumentText(DOCUMENT_TEXT);
    try {
      const first = await keptChangeOf({ held });
      const second = await keptChangeOf({ held });
      posted.mockClear();
      const pressedAt = Date.now() - 2 * KEPT_SEND_RESUME_MS;
      window.sessionStorage.setItem(
        `dispatch.write:${second.key}`,
        JSON.stringify({ ...second.kept, pressedAt })
      );
      const { client, writes } = reloadWith(first.key, first.kept);
      client.setQueryData(["decisions", KEY], read);
      const page = render(changePage(client));
      const keptLine = async () => (await screen.findByText(line)).parentElement as HTMLElement;
      const press = async () => within(await keptLine()).getAllByRole("button")[0] as HTMLElement;
      try {
        await userEvent.setup().click(await press());
        await waitFor(() => expect(posted).toHaveBeenCalledTimes(1));
        await act(afterFrameAndTasks);
        const other = await press();
        expect(other).toHaveAttribute("aria-disabled", "true");
        expectWords(other, { words });
      } finally {
        page.unmount();
        writes.clear();
      }
    } finally {
      decisions.mockRestore();
      documentText.mockRestore();
    }
  }
);

const MARGIN_ITEM: DecisionMarginItem = {
  blockId: "p-plan",
  decision: entryOf(decision),
  documentId: document_.id,
  id: `decision:${document_.ref_key}#${decision.block_id}:p-plan`,
  kind: "decision",
};

test("unknown outcome: a kept Change sent from the issue page and from its card during one read of the document is posted once", async () => {
  const posted = answerIssueComments().mockImplementation(() => new Promise<never>(() => {}));
  const decisions = spyOn(api, "getIssueDecisions").mockResolvedValue(read);
  const documentText = spyDocumentText(DOCUMENT_TEXT);
  const keptChanges = () =>
    Object.keys(window.sessionStorage)
      .filter((name) => name.startsWith("dispatch.write:"))
      .map(
        (name) => JSON.parse(window.sessionStorage.getItem(name) ?? "{}") as { subject?: string }
      )
      .filter((record) => record.subject === `change:${decision.ref}`);
  try {
    const { key, kept } = await keptChangeOf();

    const { client, writes } = reloadWith(key, kept);
    client.setQueryData(["decisions", KEY], read);
    const second = render(
      <MemoryRouter>
        <QueryClientProvider client={client}>
          <div data-testid="controls">
            <DecisionActions document={document_} isClosed={false} nodeReference={REFERENCE} />
          </div>
          <DecisionCard
            isClosed={false}
            issueKey={KEY}
            item={MARGIN_ITEM}
            onSelect={() => {}}
            selected={false}
            statementExcerpt={() => ({})}
          />
        </QueryClientProvider>
      </MemoryRouter>
    );
    try {
      const user = userEvent.setup();
      const line = (await within(screen.getByTestId("controls")).findByText(CHANGE_NOT_CONFIRMED))
        .parentElement as HTMLElement;
      const cardSend = await within(screen.getByRole("article")).findByRole("button", {
        name: "Send change",
      });
      expect(keptChanges()).toHaveLength(1);
      const reread = Promise.withResolvers<ArtifactText>();
      documentText.mockImplementation(() => reread.promise);
      const reads = documentText.mock.calls.length;
      const landed = Promise.withResolvers<Comment>();
      posted.mockImplementation(() => landed.promise);
      await user.click(within(line).getByRole("button", { name: CONTROL_LABELS.send_change }));
      await waitFor(() => expect(documentText.mock.calls.length).toBeGreaterThan(reads));
      await user.click(cardSend);
      expect(posted.mock.calls[1]).toBeUndefined();

      await act(async () => reread.resolve(artifactTextOf(DOCUMENT_TEXT)));
      await waitFor(() => expect(posted.mock.calls.length).toBeGreaterThan(1));
      await act(async () => landed.resolve({} as Comment));
      await waitFor(() => expect(writes.rows()).toEqual([]));
      expect(posted, "each surface's Send posted the kept Change").toHaveBeenCalledTimes(2);
      expect(keptChanges()).toEqual([]);
    } finally {
      second.unmount();
      writes.clear();
    }
  } finally {
    decisions.mockRestore();
    documentText.mockRestore();
  }
});

test("unknown outcome: a kept Change's Send that Dispatch refuses keeps its words in the open form", async () => {
  const posted = answerIssueComments().mockImplementation(() => new Promise<never>(() => {}));
  const decisions = spyOn(api, "getIssueDecisions").mockResolvedValue(read);
  const documentText = spyDocumentText(DOCUMENT_TEXT);
  try {
    const { key, kept } = await keptChangeOf();

    const { client, writes } = reloadWith(key, kept);
    client.setQueryData(["decisions", KEY], read);
    const second = render(changePage(client));
    try {
      const user = userEvent.setup();
      const line = (await screen.findByText(CHANGE_NOT_CONFIRMED)).parentElement as HTMLElement;
      await user.click(screen.getByRole("button", { name: CONTROL_LABELS.change_decision }));
      posted.mockRejectedValue(
        new ApiError(409, { code: "QUOTE_NOT_FOUND", error: "the quote is not in the document" })
      );
      const reread = Promise.withResolvers<ArtifactText>();
      documentText.mockImplementation(() => reread.promise);
      const formSend = within(screen.getByRole("form")).getByRole("button", {
        name: CONTROL_LABELS.send_change,
      });
      const keptSend = within(line).getByRole("button", { name: CONTROL_LABELS.send_change });
      await user.click(keptSend);
      await waitFor(() => expect(formSend).toHaveAttribute("aria-disabled", "true"));
      expectWords(keptSend, { words: "Sending…" });
      expectWords(formSend, { words: "Send change" });
      await act(async () => reread.resolve(artifactTextOf(DOCUMENT_TEXT)));
      const alert = await screen.findByRole("alert");
      expectWords(formSend, { words: "Send change" });
      expect(alert.textContent).toBe(ANSWER_LINES.change_not_sent);
      expect(screen.getByLabelText(CONTROL_LABELS.your_change)).toHaveValue(CHANGE_INPUT.body);
    } finally {
      second.unmount();
      writes.clear();
    }
  } finally {
    decisions.mockRestore();
    documentText.mockRestore();
  }
});

test("unknown outcome: a kept Change's Send that Dispatch refuses puts its words above the words typed in the open form", async () => {
  const posted = answerIssueComments().mockImplementation(() => new Promise<never>(() => {}));
  const decisions = spyOn(api, "getIssueDecisions").mockResolvedValue(read);
  const documentText = spyDocumentText(DOCUMENT_TEXT);
  try {
    const { key, kept } = await keptChangeOf();

    const { client, writes } = reloadWith(key, kept);
    client.setQueryData(["decisions", KEY], read);
    const second = render(changePage(client));
    try {
      const user = userEvent.setup();
      const line = (await screen.findByText(CHANGE_NOT_CONFIRMED)).parentElement as HTMLElement;
      await user.click(screen.getByRole("button", { name: CONTROL_LABELS.change_decision }));
      await user.type(screen.getByLabelText(CONTROL_LABELS.your_change), "Say where.");
      posted.mockRejectedValue(
        new ApiError(409, { code: "QUOTE_NOT_FOUND", error: "the quote is not in the document" })
      );
      await user.click(within(line).getByRole("button", { name: CONTROL_LABELS.send_change }));
      const alert = await screen.findByRole("alert");
      expect(alert.textContent).toBe(ANSWER_LINES.change_not_sent);
      expect(screen.getByLabelText(CONTROL_LABELS.your_change)).toHaveValue(
        `${CHANGE_INPUT.body}\n\nSay where.`
      );
    } finally {
      second.unmount();
      writes.clear();
    }
  } finally {
    decisions.mockRestore();
    documentText.mockRestore();
  }
});

test("nothing went out: a kept Change's Retry holds while the form's Send reads the document", async () => {
  const posted = answerIssueComments().mockImplementation(() => new Promise<never>(() => {}));
  const decisions = spyOn(api, "getIssueDecisions").mockResolvedValue(read);
  const documentText = spyDocumentText(DOCUMENT_TEXT);
  try {
    const { key, kept } = await keptChangeOf({ held: true });

    const { client, writes } = reloadWith(key, kept);
    client.setQueryData(["decisions", KEY], read);
    const second = render(changePage(client));
    try {
      const user = userEvent.setup();
      const line = (await screen.findByText(ANSWER_LINES.change_interrupted))
        .parentElement as HTMLElement;
      await user.click(screen.getByRole("button", { name: CONTROL_LABELS.change_decision }));
      await user.type(screen.getByLabelText(CONTROL_LABELS.your_change), "Say where.");
      const reread = Promise.withResolvers<ArtifactText>();
      documentText.mockImplementation(() => reread.promise);
      const reads = documentText.mock.calls.length;
      const form = screen.getByRole("form");
      await user.click(within(form).getByRole("button", { name: CONTROL_LABELS.send_change }));
      await waitFor(() => expect(documentText.mock.calls.length).toBeGreaterThan(reads));
      const retry = within(line).getByRole("button", { name: CONTROL_LABELS.retry });
      await user.click(retry);
      expect(retry).toHaveAttribute("aria-disabled", "true");
      expectWords(retry, { words: "Retry" });

      await act(async () => reread.resolve(artifactTextOf(DOCUMENT_TEXT)));
      await waitFor(() => expect(posted).toHaveBeenCalled());
      expect(
        posted.mock.calls.map((call) => call[2].key),
        "the kept Change went out under its own key beside the form's Send"
      ).not.toContain(key);
      expect(posted.mock.calls[0]?.[1]).toEqual({ ...CHANGE_INPUT, body: "Say where." });
    } finally {
      second.unmount();
      writes.clear();
    }
  } finally {
    decisions.mockRestore();
    documentText.mockRestore();
  }
});

test("nothing went out: a kept Change whose own Retry got no answer, and then a refusal before its key was read, says on its controls that it may have been posted", async () => {
  const posted = answerIssueComments().mockImplementation(() => new Promise<never>(() => {}));
  const decisions = spyOn(api, "getIssueDecisions").mockResolvedValue(read);
  const documentText = spyDocumentText(DOCUMENT_TEXT);
  try {
    const { key, kept } = await keptChangeOf({ held: true });
    jest.useFakeTimers();
    const { client, writes } = reloadWith(key, kept);
    client.setQueryData(["decisions", KEY], read);
    const page = render(changePage(client));
    try {
      await tick(0);
      const line = screen.getByText(ANSWER_LINES.change_interrupted).parentElement as HTMLElement;
      posted
        .mockRejectedValueOnce(new NetworkError("/comments", new TypeError("Failed to fetch")))
        .mockRejectedValueOnce(refusedBeforeKey());
      await userOnFakeClock().click(
        within(line).getByRole("button", { name: CONTROL_LABELS.retry })
      );
      await tick(2_000);
      expect(posted).toHaveBeenCalledTimes(2);
      expect(screen.getByRole("alert").textContent).toStartWith(
        'Dispatch has not confirmed your change: it may have been posted. Dispatch\'s last answer: "This attempt was forbidden".'
      );
    } finally {
      page.unmount();
      writes.clear();
    }
  } finally {
    decisions.mockRestore();
    documentText.mockRestore();
    realClock();
  }
});

test("nothing went out: a kept Change's refused own Retry is the controls' one alert, in Dispatch's words, and no alert of Pending changes", async () => {
  const posted = answerIssueComments().mockImplementation(() => new Promise<never>(() => {}));
  const decisions = spyOn(api, "getIssueDecisions").mockResolvedValue(read);
  const documentText = spyDocumentText(DOCUMENT_TEXT);
  try {
    const { key, kept } = await keptChangeOf({ held: true });

    const { client, writes } = reloadWith(key, kept);
    client.setQueryData(["decisions", KEY], read);
    const second = render(
      <MemoryRouter>
        <QueryClientProvider client={client}>
          <PendingWritesIndicator />
          <div data-testid="controls">
            <DecisionActions document={document_} isClosed={false} nodeReference={REFERENCE} />
          </div>
        </QueryClientProvider>
      </MemoryRouter>
    );
    try {
      const controls = screen.getByTestId("controls");
      const line = (await within(controls).findByText(ANSWER_LINES.change_interrupted))
        .parentElement as HTMLElement;
      expect(screen.queryByRole("alert")).toBeNull();
      const refused = Promise.withResolvers<never>();
      posted.mockImplementation(() => refused.promise);
      await userEvent
        .setup()
        .click(within(line).getByRole("button", { name: CONTROL_LABELS.retry }));
      await waitFor(() => expect(posted).toHaveBeenCalledTimes(1));
      expect(posted.mock.calls[0]?.[2].key).toBe(key);
      const words = "the comment cannot be posted";
      await act(async () => {
        refused.reject(new ApiError(422, { code: "COMMENT_INVALID", error: words }));
      });
      await waitFor(() => expect(screen.getAllByRole("alert")).toHaveLength(1));
      const alert = screen.getByRole("alert");
      expect(alert.textContent).toContain(words);
      expect(controls).toContainElement(alert);
      const corner = screen.getByTestId("pending-writes");
      expect(corner).not.toContainElement(alert);
      expect(within(corner).getAllByRole("listitem")).toHaveLength(1);
      expect(
        within(corner).getByText(`Not saved: Change One tree, five presets — ${words}`)
      ).toBeInTheDocument();
      expect(within(corner).queryByRole("alert")).toBeNull();
      expectWords(within(controls).getByRole("button", { name: CONTROL_LABELS.send_change }), {
        words: "Send change",
      });
    } finally {
      second.unmount();
      writes.clear();
    }
  } finally {
    decisions.mockRestore();
    documentText.mockRestore();
  }
});

test.each([...PENDING_ORDERS])(
  "a Change kept over a reload says on the issue page what its row in Pending changes says, sent again by $order",
  async ({ steps }) => {
    const sent = answerIssueComments().mockImplementation(() => new Promise<never>(() => {}));
    const decisions = spyOn(api, "getIssueDecisions").mockResolvedValue(read);
    const documentText = spyDocumentText(DOCUMENT_TEXT);
    try {
      const { key, kept } = await keptChangeOf();
      const { client, writes } = reloadWith(key, kept);
      client.setQueryData(["decisions", KEY], read);
      const view = render(<main>{changePage(client)}</main>);
      try {
        await screen.findByText(CHANGE_NOT_CONFIRMED);
        await onFakeClock(() =>
          walkKeptRefusals({
            client,
            doubt: "Dispatch has not confirmed your change: it may have been posted.",
            place: () =>
              screen.queryByRole("button", { name: CONTROL_LABELS.send_change })?.parentElement ??
              null,
            retriesOnPage: false,
            sent,
            steps,
            toldAloud: false,
          })
        );
      } finally {
        view.unmount();
        writes.clear();
      }
    } finally {
      decisions.mockRestore();
      documentText.mockRestore();
    }
  }
);
