import { beforeAll, expect, jest, type Mock, spyOn, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import type { ReactNode } from "react";
import { MemoryRouter } from "react-router-dom";

import { appQueryClient } from "../../__tests__/app-query-client";
import { displayTree } from "../../__tests__/display-trees";
import { realClock, settle } from "../../__tests__/fake-clock";
import { afterFrameAndTasks } from "../../__tests__/frames";
import { focusedName } from "../../__tests__/held-press";
import { keptWriteOf, reloadWith, signedInClient } from "../../__tests__/reloaded-write";
import { answerIssueComments } from "../../__tests__/send-answers";
import { stopTheLateWrite } from "../../__tests__/stop-late-write";
import {
  answerStoppedRolePicker,
  KEPT_ROLE_ROW,
  stoppedReviewerRow,
} from "../../__tests__/stopped-role-picker";
import { userOnFakeClock } from "../../__tests__/user";
import { ApiError, api } from "../../api/client";
import type {
  Artifact,
  ArtifactText,
  Comment,
  Decision,
  DecisionEntry,
  DecisionKeep,
  IssueDecisions,
} from "../../api/types";
import {
  pageFailedText,
  pageHairBorder,
  pagePaperBg,
  pageWordsText,
  textMutedOnCanvas,
} from "../../theme/classes";
import {
  borderDefault,
  dangerText,
  inputClasses,
  pageInkText,
  pageLineBorder,
  pageMutedText,
  textSecondaryOnCanvas,
} from "../../theme/shell-classes";
import { DecisionCard } from "../margin/DecisionCard";
import type { DecisionMarginItem } from "../margin/useMarginItems";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { ReferenceNamesProvider } from "../refs/reference-names";
import { PendingWritesIndicator } from "../writes/PendingWritesIndicator";
import { writesOf } from "../writes/write-store";
import { DISCARD_LABEL } from "../writes/write-words";
import { emulateChromiumFocusFixup } from "./chromium-focus-fixup";
import { ChangeDraftsProvider, DecisionActions } from "./DecisionActions";
import { NoTooltips } from "./NoTooltips";
import { ANSWER_LINES, CONTROL_LABELS } from "./page-words";
import { Publisher, publishedNames } from "./projection-fixture";

/**
 * The two controls a decision's node draws (R7). The tree is one tab stop,
 * so neither takes the tab order and the row's own keys press them (`useTreeKeymap.ts`); what
 * this file reads is what the controls themselves do, which is what both a pointer and those
 * keys get.
 */

const KEY = "CORE-1";
const REFERENCE = `dispatch://${KEY}/spec#b-d1`;

/** The issue's spec, whose `decision` blocks are the agent's decisions: the document a Keep is
 *  written against and a Change is anchored in. */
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

/** A decision's text as the decisions read answers it: its one `decision` block of the spec. */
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
  // The first block below the heading is what a change is anchored to, so a decision with one
  // is a decision whose Change control is drawn.
  text: decisionText(
    "d1",
    "## One tree, five presets\n\nThe presets are queries over the one tree."
  ),
  text_sha256: "sum",
  unsure: false,
  waiting_review: true,
};

/** The entry the decisions read answers beside the agent's decision `row` of the spec
 *  (`api/decisions.go`'s `decisionEntry`): the block node that holds it, the spec's block it
 *  stands at and the asks its `from_ask` settles, each member an agent's decision holds none of
 *  null. */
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

/** The decisions read over the agent's decisions `rows` of the spec, as this build's server
 *  answers it: an entry for each, which is all the controls read of it, so the old `decisions`
 *  member holds none of them, and no decisions document, which is retired. */
function readOf(rows: readonly Decision[]): IssueDecisions {
  return {
    decisions: [],
    document: null,
    entries: rows.map(entryOf),
    open_questions: [],
  };
}

const read = readOf([decision]);

/** The spec `read` is the read of: its title, then its `## Decisions` part holding the one
 *  decision. */
const DOCUMENT_TEXT = `# Spec of CORE-1\n\n## Decisions\n\n${decision.text}`;

/** The spy on the spec's text read, which a Change's send makes. */
type DocumentTextSpy = Mock<typeof api.getArtifactText>;

/** The spec's text read's answer (`api.getArtifactText`) for the document `markdown` holds, with
 *  the reading the server sends of it. */
function artifactTextOf(markdown: string): ArtifactText {
  return {
    markdown,
    markdown_tree: displayTree(markdown),
    token: "token",
    version: 1,
    unsettled: false,
  };
}

/** Answers the spec's text read (`api.getArtifactText`) with the document `markdown` holds and
 *  the reading the server sends of it, or refuses it. */
function spyDocumentText(markdown: string | Error): DocumentTextSpy {
  return spyOn(api, "getArtifactText").mockImplementation(async (): Promise<ArtifactText> => {
    if (markdown instanceof Error) throw markdown;
    return artifactTextOf(markdown);
  });
}

/** Draws the decision's controls over `answer`, with the spec's text read answered by
 *  `documentText`; inside the page's `NoTooltips` where `page` says so, as the issue page draws
 *  them. */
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

// R7, WCAG 2.1.1: a reader who asked to change a decision is there to type. The field takes the
// caret as it mounts, so the caret is in it on the commit that draws the form - no frame of its
// own, and no second form on the page to find it among - whether the Change was a pointer's or
// the row's own key (`useTreeKeymap.ts`'s `tree-change`, which presses this very control).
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

// A Keep the server took is the reader's at once: the decisions read the tree, its count and the
// Decisions tab draw from holds the decision's entry kept and no longer waiting for review, so
// nothing draws it as waiting until that read is asked again.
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

// A Keep's answer goes over a read of the decisions still out, as the decision card's own Keep
// does (`replaceQueryData`): Dispatch composed that read before the Keep, so it answers the
// decision waiting, and landing after the answer it would draw Keep again on a decision the
// reader has kept. The row runs on the page's own client (`appQueryClient`), whose reads the
// Keep gives up and asks again.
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
  // What Dispatch holds: the decision waiting, and kept once the Keep is in. Each read answers
  // what Dispatch held when it was asked, once the row lets it answer.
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

// A keyboard reader who presses Keep stays on it while the Keep is out: Keep is held
// (`heldPress`, `aria-disabled`), never disabled, which would drop the focus to the page's body in
// a browser and does here under `emulateChromiumFocusFixup`, and a second press keeps nothing more. The
// controls are drawn with no row around them, so the focus stays the control's own: in the tree
// the press hands it to the decision's row (`keepFocusOnRow`).
test("Keep keeps the focus while its Keep is out, held rather than disabled, and a second press keeps nothing", async () => {
  // Dispatch never answers the Keep.
  const keepDecision = spyOn(api, "keepDecision").mockImplementation(
    () => new Promise<never>(() => {})
  );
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
    await user.keyboard("{Enter}");
    await user.click(keep);
    expect(keepDecision, "a second press of Keep kept the decision again").toHaveBeenCalledTimes(1);
  } finally {
    stopFocusFixup();
    unmount();
    keepDecision.mockRestore();
  }
});

// Guard: Keep puts the focus on the decision's own row at its press (`keepFocusOnRow`), before its
// write goes out, so how that write ends decides nothing: a Keep that lands with no answer to give
// (`KEY_COMMITTED`) leaves the focus on the row through the read after it.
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

// The same for Send change, the form's submit button: while the send reads the document the
// decision stands in and while the comment is out it is held, never disabled, so the focus the
// press gave it is still on it once the comment is out, and a second press - Enter on it, or a
// click - submits nothing: no second read of the document and no second comment.
test("Send change keeps the focus while its change is out, held rather than disabled, and a second press sends nothing", async () => {
  // Dispatch never answers the send.
  const createComment = answerIssueComments().mockImplementation(
    () => new Promise<never>(() => {})
  );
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
    await user.keyboard("{Enter}");
    await user.click(send);
    expect(text, "a second press read the document again").toHaveBeenCalledTimes(1);
    expect(createComment, "a second press sent the change again").toHaveBeenCalledTimes(1);
  } finally {
    stopFocusFixup();
    unmount();
    createComment.mockRestore();
  }
});

// The same for the Send on a kept Change's own line, which a reload draws where Dispatch has not
// confirmed the Change: while the read of the document its press starts is out, it is held, never
// disabled, so it keeps the focus, and a second press reads nothing and sends nothing. The write
// that follows the read stands in for the kept one and takes the line away, and the press's
// hand-off keeps the focus in the page's main rather than dropping it to the body.
test("unknown outcome: a kept Change's Send keeps the focus while its read is out, held rather than disabled, and keeps it in the page once its write takes the line away", async () => {
  const posted = answerIssueComments().mockImplementation(() => new Promise<never>(() => {}));
  const decisions = spyOn(api, "getIssueDecisions").mockResolvedValue(read);
  const documentText = spyDocumentText(DOCUMENT_TEXT);
  try {
    const { key, kept } = await keptChangeOf();

    // Page 2, after the reload: the line's Send pressed with Enter while the spec's text read is
    // held.
    const { client, writes } = reloadWith(key, kept);
    client.setQueryData(["decisions", KEY], read);
    // The issue page draws the controls inside its main, the region a hand-off walks back over.
    const second = render(<main>{changePage(client)}</main>);
    const stopFocusFixup = emulateChromiumFocusFixup();
    const reread = Promise.withResolvers<ArtifactText>();
    try {
      const user = userEvent.setup();
      const line = (await screen.findByText(ANSWER_LINES.change_not_confirmed))
        .parentElement as HTMLElement;
      const send = within(line).getByRole("button", { name: CONTROL_LABELS.send_change });
      documentText.mockImplementation(() => reread.promise);
      const reads = documentText.mock.calls.length;
      act(() => send.focus());
      await user.keyboard("{Enter}");
      await waitFor(() => expect(documentText.mock.calls.length).toBe(reads + 1));
      await waitFor(() => expect(send).toHaveAttribute("aria-disabled", "true"));
      expect(send).toBeEnabled();
      expect(send).toHaveAccessibleName(/Sending/);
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

// The Retry on the line of a kept Change that never went out sends it again, and that write takes
// the line away at once: the press's hand-off keeps the focus in the page's main rather than
// dropping it to the body, and the press sends the Change once.
test("nothing went out: a kept Change's Retry keeps the focus in the page once its write takes the line away", async () => {
  const posted = answerIssueComments().mockImplementation(() => new Promise<never>(() => {}));
  const decisions = spyOn(api, "getIssueDecisions").mockResolvedValue(read);
  const documentText = spyDocumentText(DOCUMENT_TEXT);
  try {
    const { key, kept } = await keptChangeOf({ held: true });

    // Page 2, after the reload: the line's Retry pressed with Enter, and Dispatch never answers it.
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

// A kept Change's Discard drops the write in the browser and sends nothing, and its press takes
// the line away with it at once. The tree draws the controls inside the decision's row, which
// stays: the focus goes to it, so it never drops to the page's body and the row's body stays open.
test("unknown outcome: a kept Change's Discard hands the focus on at its press", async () => {
  answerIssueComments().mockImplementation(() => new Promise<never>(() => {}));
  const decisions = spyOn(api, "getIssueDecisions").mockResolvedValue(read);
  const documentText = spyDocumentText(DOCUMENT_TEXT);
  try {
    const { key, kept } = await keptChangeOf();

    // Page 2, after the reload: the line's Discard pressed with Enter.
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
      const line = (await screen.findByText(ANSWER_LINES.change_not_confirmed))
        .parentElement as HTMLElement;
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

/** The decision's node body as a view draws it, under the view's `ChangeDraftsProvider`:
 *  `close` takes the body away, as the focus leaving the rows does, and `open` draws it again. */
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

// A Change being written survives the body closing: the form and its words come back with the
// body, and the field takes no caret, because the reader came back to the row, not into it.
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

// A Change sent and left before Dispatch answers comes back closed: Send cannot be pressed
// again while the first comment is out, so the change is not written twice.
test("a Change sent and left before Dispatch answers comes back closed", async () => {
  // Dispatch never answers the send.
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

// A Change that Dispatch refuses keeps its words: the refusal gives them back to the draft, so a
// body that closes after it opens again with the Change and the words the reader wrote.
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

// Decision 92: a refused send says so in the page's own words and never in the server's, which
// name what the reader cannot act on - here a quote that matches two places of the document -
// and the words the reader wrote stay in the field, to send again.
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

/** The colours of the Change form's lines on each surface: `main`'s on today's page, and the new
 *  page's own pairs inside `NoTooltips`. */
const TONES = {
  main: {
    failed: dangerText,
    muted: textMutedOnCanvas,
    rule: borderDefault,
    words: textSecondaryOnCanvas,
  },
  page: {
    failed: pageFailedText,
    muted: pageMutedText,
    rule: pageLineBorder,
    words: pageWordsText,
  },
} as const;

/** Which of `TONES` each line of the Change form draws. */
const LINE_TONES = {
  cancel: ["rule", "muted"],
  name: ["muted"],
  quote: ["rule", "words"],
  refusal: ["failed"],
  send: ["rule", "muted"],
} as const;

/** Whether `element` carries every class each of `classes` names. */
function wears(element: Element, ...classes: readonly string[]): boolean {
  return classes.every((one) =>
    one.split(/\s+/u).every((token) => element.classList.contains(token))
  );
}

// Inside `NoTooltips`, the new page, the Change form's lines draw the page's own colour pairs,
// the ones `theme/classes.ts` names; on today's page they keep `main`'s: the quote's rule and
// words, the field's name, a refusal, and Send and Cancel.
test("the Change form draws the page's colours inside NoTooltips and main's outside it", async () => {
  const createComment = answerIssueComments().mockRejectedValue(
    new ApiError(409, { code: "QUOTE_NOT_FOUND", error: "the quote is not in the document" })
  );
  try {
    for (const surface of ["page", "main"] as const) {
      const own = TONES[surface];
      const other = TONES[surface === "page" ? "main" : "page"];
      const user = userEvent.setup();
      const { unmount } = renderActions(read, DOCUMENT_TEXT, { page: surface === "page" });
      try {
        await user.click(
          await screen.findByRole("button", { name: CONTROL_LABELS.change_decision })
        );
        await user.type(screen.getByLabelText(CONTROL_LABELS.your_change), "Keep one preset.");
        await user.click(screen.getByRole("button", { name: CONTROL_LABELS.send_change }));
        const lines = {
          cancel: screen.getByRole("button", { name: CONTROL_LABELS.cancel }),
          name: screen.getByText(CONTROL_LABELS.your_change),
          quote: screen.getByTestId("decision-quote"),
          refusal: await screen.findByRole("alert"),
          send: screen.getByRole("button", { name: CONTROL_LABELS.send_change }),
        };
        for (const [line, element] of Object.entries(lines)) {
          const tones = LINE_TONES[line as keyof typeof LINE_TONES];
          expect(
            wears(element, ...tones.map((tone) => own[tone])),
            `on the ${surface} surface the form's ${line} lacks its colours`
          ).toBe(true);
          expect(
            tones.some((tone) => wears(element, other[tone])),
            `on the ${surface} surface the form's ${line} draws the other surface's colours`
          ).toBe(false);
        }
      } finally {
        unmount();
      }
    }
  } finally {
    createComment.mockRestore();
  }
});

// The Change's box is the field every box a person writes a comment in mounts, with the
// reference picker in it (the writing list's `decisions-change`). Inside `NoTooltips` it takes
// the page's shape - its box and its name in the page's own colours, no `title` anywhere, and no
// face of its own, so it is drawn in the page's typeface - and outside it the field keeps its own
// box.
test("the Change's box is the shared field, in the page's shape inside NoTooltips", async () => {
  for (const surface of ["page", "main"] as const) {
    const user = userEvent.setup();
    const { unmount } = renderActions(read, DOCUMENT_TEXT, { page: surface === "page" });
    try {
      await user.click(await screen.findByRole("button", { name: CONTROL_LABELS.change_decision }));
      const box = screen.getByLabelText(CONTROL_LABELS.your_change);
      const name = box.closest("label");
      if (surface === "page") {
        expect(wears(box, pageHairBorder, pagePaperBg, pageInkText), "the box's colours").toBe(
          true
        );
        expect(wears(box, inputClasses(true)), "the box draws main's colours").toBe(false);
        expect(name !== null && wears(name, pageMutedText), "the name's colour").toBe(true);
        const form = box.closest("form");
        expect(
          form?.querySelectorAll("[title]").length,
          "an element of the form sets a title"
        ).toBe(0);
        const faces = [form, ...(form?.querySelectorAll("*") ?? [])].filter((element) =>
          [...(element?.classList ?? [])].some((one) => /^font-(?:sans|serif|mono)$/u.test(one))
        );
        expect(faces.length, "an element of the form draws in a face of its own").toBe(0);
      } else {
        expect(wears(box, inputClasses(true)), "the box keeps the field's own").toBe(true);
      }
    } finally {
      unmount();
    }
  }
});

// The Change is a comment of the issue the decision is on (`createCommentRequest`), so its
// mention of the issue's own role nobody holds is kept for the role's next session
// (`keptForIssueRole` in the Go API): the picker's row says so, as every box that writes a comment
// of the issue does.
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

// A write's label and a form's name hold no markup, so Keep's write and the Change form are
// named after the heading's plain words, as the Decisions panel names its own (the reading
// list's `decision-heading-words`), and never after its markdown.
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

/** Two decisions of the spec whose first blocks both hold "Draw it once.", the second's whole: a
 *  Change of the second quotes words that stand more than once in the spec. */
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

/** The 409 Dispatch answers a comment whose anchor quote stands in `places` places of the
 *  document and whose occurrence names none of them: `TARGET_AMBIGUOUS` with each place, as
 *  `writeAmbiguousTarget` writes `pmdoc.ErrTargetAmbiguous` (`api/handler_errors.go`). */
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

// With no reading of the document - its text read failed - the Change names no place: Dispatch
// takes it where the quote stands once, and refuses it where the quote stands more than once,
// which the form says in the page's words with the draft kept, rather than land it on a place
// counted without the document.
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

/** The quote the Change form offers for the one decision `fields` describe, which waits for
 *  review so its node draws the Change. */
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

// A Change anchors on the words of the decision's first block, which the server finds by
// matching them against the document's own flattened text: that text writes one space wherever
// two text runs are not adjacent in the document's positions (`pmdoc.buildFlattenedText`). The
// end of one list item and the start of the next are four positions apart, so the quote the
// form sends must hold that space too, or `pmdoc.FindQuote` finds nothing to anchor on. The
// words come from the reading the server sent (`Decision.text_tree`), which the test builds
// with the page's own engine (`__tests__/display-trees`).
test("the quote of a first block that is a list holds one space between its items", async () => {
  const text = decisionText(
    "d1",
    "## Name them notices\n\n- **alpha**\n- beta\n\nThat is the whole of it."
  );
  expect(await quoteOf({ text, text_tree: displayTree(text) })).toBe("alpha beta");
});

// The same rule at a hard break: the break is a leaf of its own and takes a position, so the
// two lines it divides are one space apart in the text the server matches a quote against.
test("the quote of a first block with a hard break holds one space between its lines", async () => {
  const text = decisionText(
    "d1",
    "## Wrap the lines\n\nline one  \nline two\n\nThat is the whole of it."
  );
  expect(await quoteOf({ text, text_tree: displayTree(text) })).toBe("line one line two");
});

// An answer with no reading of its text comes from a pod of the build before during a rolling
// deploy, and the Change still has a quote there: the first paragraph's own markdown, which is
// all the browser has.
test("a decision whose answer carried no reading quotes its first paragraph's markdown", async () => {
  const text = decisionText(
    "d1",
    "## Keep a log\n\nA log is enough.\n\nUnsure: the index may be slow."
  );
  expect(await quoteOf({ text, text_tree: undefined })).toBe("A log is enough.");
});

// R6, R8 and the reading list's `decision-change-quote`: the Change quotes the words it is
// anchored to as the reader reads the decision - the plain-text projection of its first block,
// an issue reference in it read, once named, as its key alone - while the change it sends is still
// anchored to the own words of the document the decision's block stands in, which the server
// matches (`pmdoc.FindQuote`).
test("the Change quotes its block's plain-text projection and anchors to the document's own words", async () => {
  const written = "The presets read dispatch://CORE-7 first.";
  const text = decisionText("d1", `## One tree, five presets\n\n${written}`);
  const cited: Decision = { ...decision, text, text_tree: displayTree(text) };
  const answer = readOf([cited]);
  // What the page's batched read publishes for the quote's row: the issue `CORE-7`, named.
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

// A Change's write names its issue at the press, as Keep does.
test("a Change's write names its issue on the write store", async () => {
  const out = Promise.withResolvers<unknown>();
  const createComment = answerIssueComments().mockReturnValue(out.promise as never);
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  client.setQueryData(["decisions", KEY], read);
  const decisions = spyOn(api, "getIssueDecisions").mockResolvedValue(read);
  const documentText = spyDocumentText(DOCUMENT_TEXT);
  const user = userEvent.setup();
  const view = render(
    <QueryClientProvider client={client}>
      <DecisionActions document={document_} isClosed={false} nodeReference={REFERENCE} />
    </QueryClientProvider>
  );
  try {
    await user.click(await screen.findByRole("button", { name: CONTROL_LABELS.change_decision }));
    await user.type(screen.getByLabelText(CONTROL_LABELS.your_change), "Say where.");
    await user.click(screen.getByRole("button", { name: CONTROL_LABELS.send_change }));
    await waitFor(() => expect(createComment).toHaveBeenCalledTimes(1));
    expect(
      writesOf(client).writesOutOf(KEY).length,
      "the Change's write did not name its issue on the write store"
    ).toBe(1);
    out.resolve({ id: "c-sent" });
    await waitFor(() => expect(writesOf(client).writesOutOf(KEY)).toEqual([]));
  } finally {
    view.unmount();
    client.clear();
    decisions.mockRestore();
    documentText.mockRestore();
    createComment.mockRestore();
  }
});

/** The decision's controls beside the shell's Pending changes, as the issue page draws them
 *  over `client`, the decisions read in its cache. */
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

/** Opens the decision's Change, writes `text` in it and presses Send change. */
async function sendChange(text: string): Promise<void> {
  const user = userEvent.setup();
  await user.click(await screen.findByRole("button", { name: CONTROL_LABELS.change_decision }));
  await user.type(screen.getByLabelText(CONTROL_LABELS.your_change), text);
  await user.click(screen.getByRole("button", { name: CONTROL_LABELS.send_change }));
}

/** The comment a Change of the decision posts, anchored to the words of its first block that is
 *  no heading, in the document its block stands in (`changeAnchor`). */
const CHANGE_INPUT = {
  anchor: {
    artifact: document_.id,
    occurrence: 0,
    quote: "The presets are queries over the one tree.",
  },
  body: "Keep one preset.",
};

// A Change a reload interrupted before any request of it went out reached nothing: the
// decision's controls after the reload say so in the page's one sentence, as plain text,
// beside one Pending changes row of the same write with no alert of its own, and its Retry sends
// it under its own key, which takes both away once it lands.
test("nothing went out: a Change a reload interrupted before its request went out says Not sent beside one Pending changes row with no alert, and its Retry sends it", async () => {
  const posted = answerIssueComments();
  const decisions = spyOn(api, "getIssueDecisions").mockResolvedValue(read);
  const documentText = spyDocumentText(DOCUMENT_TEXT);
  try {
    const before = signedInClient();
    before.setQueryData(["decisions", KEY], read);
    const beforeWrites = writesOf(before);
    // Another tab's sign-out holds alice's writes: the Change keeps its request and sends nothing.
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

// A Change a reload interrupted after its request went out may have been posted: the decision's
// controls say Dispatch has not confirmed it in the page's one sentence, as plain text, beside
// one Pending changes row of the same write with no alert of its own, and Send posts it again as
// a new comment, under a key of its own, since a Change's Retry is a new comment; the kept write
// goes as it does, from both places.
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
      const note = await screen.findByText(
        "Dispatch has not confirmed your change, which may have been posted, so Send posts it again as a new comment."
      );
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
      await waitFor(() =>
        expect(
          screen.queryByText(
            "Dispatch has not confirmed your change, which may have been posted, so Send posts it again as a new comment."
          )
        ).toBeNull()
      );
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

// A kept Change's Send is a new comment, anchored as every Send of a Change is: over the
// document as it is at the press, read again then, and not as it was when the first press went
// out. The decision's sentence comes to stand in a paragraph above its `## Decisions` part too,
// so the decision's own copy is the sentence's second place. Every Send holds while that read is
// out, the open form's too, and the comment goes once it answers.
test("unknown outcome: a kept Change's Send reads the decision's anchor again over the document as it is now", async () => {
  const posted = answerIssueComments().mockImplementation(() => new Promise<never>(() => {}));
  const decisions = spyOn(api, "getIssueDecisions").mockResolvedValue(read);
  const documentText = spyDocumentText(DOCUMENT_TEXT);
  try {
    // Page 1: the Change goes out anchored to the sentence's one place, and Dispatch never
    // answers it.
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

    // Page 2, after the reload: the form open beside the kept Change's line.
    const { client, writes } = reloadWith(key, kept);
    client.setQueryData(["decisions", KEY], read);
    const second = render(changePage(client));
    try {
      const user = userEvent.setup();
      const note = await screen.findByText(ANSWER_LINES.change_not_confirmed);
      const line = note.parentElement as HTMLElement;
      await user.click(screen.getByRole("button", { name: CONTROL_LABELS.change_decision }));
      await user.type(screen.getByLabelText(CONTROL_LABELS.your_change), "Say where.");
      const form = screen.getByRole("form");
      const formSend = within(form).getByRole("button", { name: CONTROL_LABELS.send_change });
      expect(formSend).not.toHaveAttribute("aria-disabled");

      // The spec now holds the decision's sentence in a paragraph above `## Decisions` too, and
      // its read answers once the row says so.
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

// A kept Change stays kept in the tab until the Change that takes its place is kept: while its
// Send reads the document again, a reload of the tab still finds a record of it, and Pending
// changes still names it, so the reader's words are never in no place (the root's R3).
test("unknown outcome: a kept Change stays kept in the tab while its Send reads the document again", async () => {
  const posted = answerIssueComments().mockImplementation(() => new Promise<never>(() => {}));
  const decisions = spyOn(api, "getIssueDecisions").mockResolvedValue(read);
  const documentText = spyDocumentText(DOCUMENT_TEXT);
  // Every record of a Change of this decision the tab keeps, which a reload takes up.
  const keptChanges = () =>
    Object.keys(window.sessionStorage)
      .filter((name) => name.startsWith("dispatch.write:"))
      .map(
        (name) => JSON.parse(window.sessionStorage.getItem(name) ?? "{}") as { subject?: string }
      )
      .filter((record) => record.subject === `change:${decision.ref}`);
  try {
    // Page 1: the Change goes out, and Dispatch never answers it.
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

    // Page 2, after the reload: the kept Change's Send pressed while the spec's text read is held.
    const { client, writes } = reloadWith(key, kept);
    client.setQueryData(["decisions", KEY], read);
    const second = render(changePage(client));
    try {
      const user = userEvent.setup();
      const note = await screen.findByText(ANSWER_LINES.change_not_confirmed);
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

// A kept Change the reader sends again from Pending changes while its line's Send reads the
// document goes out there, under its own key, and the line's Send then sends nothing once the
// read answers: the reader's own act on that write stands, and the Change is posted once.
test("unknown outcome: a kept Change retried from Pending changes while its Send reads the document goes out once", async () => {
  const posted = answerIssueComments().mockImplementation(() => new Promise<never>(() => {}));
  const decisions = spyOn(api, "getIssueDecisions").mockResolvedValue(read);
  const documentText = spyDocumentText(DOCUMENT_TEXT);
  try {
    // Page 1: the Change goes out, and Dispatch never answers it.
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

    // Page 2, after the reload: the kept Change's Send pressed while the spec's text read is held,
    // then Retry pressed on the Pending changes row of that write.
    const { client, writes } = reloadWith(key, kept);
    client.setQueryData(["decisions", KEY], read);
    const second = render(changePage(client));
    try {
      const user = userEvent.setup();
      const note = await screen.findByText(ANSWER_LINES.change_not_confirmed);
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

// A kept Change the reader sends again from Pending changes while its line's Send reads the
// document, and that Dispatch refuses there, stays in Pending changes with Dispatch's refusal: the
// line's Send then sends nothing once the read answers, since the reader's own act on that write
// stands, and the refusal is not dropped unread.
test("unknown outcome: a kept Change retried from Pending changes and refused while its Send reads the document keeps its refusal and sends nothing", async () => {
  const posted = answerIssueComments().mockImplementation(() => new Promise<never>(() => {}));
  const decisions = spyOn(api, "getIssueDecisions").mockResolvedValue(read);
  const documentText = spyDocumentText(DOCUMENT_TEXT);
  try {
    const { key, kept } = await keptChangeOf();

    // Page 2, after the reload: the kept Change's Send pressed while the spec's text read is held,
    // then Retry pressed on the Pending changes row of that write, which Dispatch refuses.
    const { client, writes } = reloadWith(key, kept);
    client.setQueryData(["decisions", KEY], read);
    const second = render(changePage(client));
    try {
      const user = userEvent.setup();
      const line = (await screen.findByText(ANSWER_LINES.change_not_confirmed))
        .parentElement as HTMLElement;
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
    } finally {
      second.unmount();
      writes.clear();
    }
  } finally {
    decisions.mockRestore();
    documentText.mockRestore();
  }
});

// The form's Send reads the document before its comment goes out, and a kept Change's Send holds
// while it does, as every Send of the decision holds while any of them is out: the reader cannot
// post the kept Change beside the form's, and only the form's words go out.
test("unknown outcome: the form's Send reading its anchor holds a kept Change's Send", async () => {
  const posted = answerIssueComments().mockImplementation(() => new Promise<never>(() => {}));
  const decisions = spyOn(api, "getIssueDecisions").mockResolvedValue(read);
  const documentText = spyDocumentText(DOCUMENT_TEXT);
  try {
    // Page 1: the Change goes out, and Dispatch never answers it.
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

    // Page 2, after the reload: the form's Send pressed beside the kept Change's line, while the
    // spec's text read is held.
    const { client, writes } = reloadWith(key, kept);
    client.setQueryData(["decisions", KEY], read);
    const second = render(changePage(client));
    try {
      const user = userEvent.setup();
      const note = await screen.findByText(ANSWER_LINES.change_not_confirmed);
      const line = note.parentElement as HTMLElement;
      const keptSend = within(line).getByRole("button", { name: CONTROL_LABELS.send_change });
      await user.click(screen.getByRole("button", { name: CONTROL_LABELS.change_decision }));
      await user.type(screen.getByLabelText(CONTROL_LABELS.your_change), "Say where.");
      expect(keptSend).toBeEnabled();

      const reread = Promise.withResolvers<ArtifactText>();
      documentText.mockImplementation(() => reread.promise);
      const form = screen.getByRole("form");
      await user.click(within(form).getByRole("button", { name: CONTROL_LABELS.send_change }));
      await waitFor(() => expect(keptSend).toHaveAttribute("aria-disabled", "true"));
      expect(
        posted.mock.calls[1]?.[1],
        "the form's Send posted before it read the document"
      ).toBeUndefined();

      await act(async () => reread.resolve(artifactTextOf(DOCUMENT_TEXT)));
      await waitFor(() => expect(posted).toHaveBeenCalledTimes(2));
      expect(posted.mock.calls[1]?.[1]).toEqual({ ...CHANGE_INPUT, body: "Say where." });
    } finally {
      second.unmount();
      writes.clear();
    }
  } finally {
    decisions.mockRestore();
    documentText.mockRestore();
  }
});

/** Dispatch out of reach: every attempt of a Change is answered 503, so it is tried again under
 *  its key until the reader stops it. */
const unreachable = () => new ApiError(503, { code: "UNAVAILABLE", error: "the server is down" });

// The decision's Change is one write, so a Change the reader stopped from its open form is said
// once, by the form, with its one Send: no second write of the decision takes it up as a kept
// Change beside it.
test("a Change stopped while its form is open is said once, by the form, with one Send", async () => {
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
    await stopTheLateWrite(client);

    const alert = await screen.findByRole("alert");
    expect(alert.textContent).toBe(ANSWER_LINES.change_not_confirmed);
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
});

// A kept Change's Send is a press of the decision's one write too: stopped while the form is
// open, it is said once, by the form, beside the form's one Send, and no line under the controls
// says it again with a Send of its own.
test("a kept Change's Send stopped while the form is open is said once, by the form, with one Send", async () => {
  const posted = answerIssueComments().mockImplementation(() => new Promise<never>(() => {}));
  const decisions = spyOn(api, "getIssueDecisions").mockResolvedValue(read);
  const documentText = spyDocumentText(DOCUMENT_TEXT);
  try {
    // Page 1: the Change goes out, and Dispatch never answers it.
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

    // Page 2, after the reload: the form open beside the kept Change's line, whose Send goes out
    // and is stopped.
    jest.useFakeTimers();
    const user = userOnFakeClock();
    const { client, writes } = reloadWith(key, kept);
    client.setQueryData(["decisions", KEY], read);
    const second = render(changePage(client));
    try {
      const line = (
        await screen.findByText(
          "Dispatch has not confirmed your change, which may have been posted, so Send posts it again as a new comment."
        )
      ).parentElement as HTMLElement;
      expect(screen.queryByRole("alert")).toBeNull();
      await user.click(screen.getByRole("button", { name: CONTROL_LABELS.change_decision }));
      await user.type(screen.getByLabelText(CONTROL_LABELS.your_change), "Say where.");
      posted.mockRejectedValue(unreachable());
      await user.click(within(line).getByRole("button", { name: CONTROL_LABELS.send_change }));
      await waitFor(() => expect(posted).toHaveBeenCalledTimes(2));
      expect(posted.mock.calls[1]?.[1]).toEqual(CHANGE_INPUT);
      await stopTheLateWrite(client);

      const alert = await screen.findByRole("alert");
      expect(alert.textContent).toBe(ANSWER_LINES.change_not_confirmed);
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

// A kept Change the controls made again (its Retry) is the decision's Change out: the form's
// Send holds while it is (`aria-disabled`, never `disabled`, as for its own send), so the reader
// cannot post a second Change beside it, and is pressable again once it lands.
test("a kept Change's Retry holds the form's Send while it is out", async () => {
  const posted = answerIssueComments();
  const decisions = spyOn(api, "getIssueDecisions").mockResolvedValue(read);
  const documentText = spyDocumentText(DOCUMENT_TEXT);
  try {
    // Page 1: another tab's sign-out holds alice's writes, so the Change sends nothing.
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

/** Page 1 of a reload that keeps the decision's Change: the form sends `CHANGE_INPUT.body`, whose
 *  request goes out, or, where `held`, which another tab's sign-out holds, so that it never goes
 *  out. Answers the key it was pressed under and what the tab keeps of it, which page 2 takes up
 *  (`reloadWith`). */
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

/** The decision as the comments margin draws it beside a block of the spec, with Keep and Change
 *  of its own (`margin/DecisionCard.tsx`), over the decisions read the controls read. */
const MARGIN_ITEM: DecisionMarginItem = {
  blockId: "p-plan",
  decision: entryOf(decision),
  documentId: document_.id,
  id: `decision:${document_.ref_key}#${decision.block_id}:p-plan`,
  kind: "decision",
};

// A kept Change is one write however many surfaces draw it. The issue page's controls and the
// decision's card in the margin both offer its Send, and a Send pressed on each while the one
// read of the document is out posts the Change once: the store says which Send stands for the
// kept write, the other sends nothing, and the tab keeps no record of the Change once it lands.
test("unknown outcome: a kept Change sent from the issue page and from its card during one read of the document is posted once", async () => {
  const posted = answerIssueComments().mockImplementation(() => new Promise<never>(() => {}));
  const decisions = spyOn(api, "getIssueDecisions").mockResolvedValue(read);
  const documentText = spyDocumentText(DOCUMENT_TEXT);
  // Every record of a Change of this decision the tab keeps, which a reload takes up.
  const keptChanges = () =>
    Object.keys(window.sessionStorage)
      .filter((name) => name.startsWith("dispatch.write:"))
      .map(
        (name) => JSON.parse(window.sessionStorage.getItem(name) ?? "{}") as { subject?: string }
      )
      .filter((record) => record.subject === `change:${decision.ref}`);
  try {
    const { key, kept } = await keptChangeOf();

    // Page 2, after the reload: the decision's controls, and its card in the comments margin.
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
      const line = (
        await within(screen.getByTestId("controls")).findByText(ANSWER_LINES.change_not_confirmed)
      ).parentElement as HTMLElement;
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
      // The card's Send, pressed while the controls' Send reads the document, waits on that read.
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

// A kept Change's Send that Dispatch refuses leaves its words where the form sends them again:
// pressed beside the open form with nothing typed in it, the Send writes the kept words in its
// field, and the refusal leaves them there under the form's word for it.
test("unknown outcome: a kept Change's Send that Dispatch refuses keeps its words in the open form", async () => {
  const posted = answerIssueComments().mockImplementation(() => new Promise<never>(() => {}));
  const decisions = spyOn(api, "getIssueDecisions").mockResolvedValue(read);
  const documentText = spyDocumentText(DOCUMENT_TEXT);
  try {
    const { key, kept } = await keptChangeOf();

    // Page 2, after the reload: the form open and empty beside the kept Change's line.
    const { client, writes } = reloadWith(key, kept);
    client.setQueryData(["decisions", KEY], read);
    const second = render(changePage(client));
    try {
      const user = userEvent.setup();
      const line = (await screen.findByText(ANSWER_LINES.change_not_confirmed))
        .parentElement as HTMLElement;
      await user.click(screen.getByRole("button", { name: CONTROL_LABELS.change_decision }));
      posted.mockRejectedValue(
        new ApiError(409, { code: "QUOTE_NOT_FOUND", error: "the quote is not in the document" })
      );
      await user.click(within(line).getByRole("button", { name: CONTROL_LABELS.send_change }));
      const alert = await screen.findByRole("alert");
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

// The same Send pressed while the open form holds words the reader typed leaves those words in
// the field, and a refusal puts the kept words above them, a blank line between: neither text is
// lost, and the reader edits the one field.
test("unknown outcome: a kept Change's Send that Dispatch refuses puts its words above the words typed in the open form", async () => {
  const posted = answerIssueComments().mockImplementation(() => new Promise<never>(() => {}));
  const decisions = spyOn(api, "getIssueDecisions").mockResolvedValue(read);
  const documentText = spyDocumentText(DOCUMENT_TEXT);
  try {
    const { key, kept } = await keptChangeOf();

    // Page 2, after the reload: the form open beside the kept Change's line, with words typed.
    const { client, writes } = reloadWith(key, kept);
    client.setQueryData(["decisions", KEY], read);
    const second = render(changePage(client));
    try {
      const user = userEvent.setup();
      const line = (await screen.findByText(ANSWER_LINES.change_not_confirmed))
        .parentElement as HTMLElement;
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

// Every surface of a decision's Change is busy while any write of it is out: while the form's
// Send reads the document, the Retry of a kept Change that never went out holds, so the kept
// Change does not go out under its own key beside the form's, and only the form's words go out.
test("nothing went out: a kept Change's Retry holds while the form's Send reads the document", async () => {
  const posted = answerIssueComments().mockImplementation(() => new Promise<never>(() => {}));
  const decisions = spyOn(api, "getIssueDecisions").mockResolvedValue(read);
  const documentText = spyDocumentText(DOCUMENT_TEXT);
  try {
    const { key, kept } = await keptChangeOf({ held: true });

    // Page 2, after the reload: the form's Send pressed beside the kept Change's line, while the
    // spec's text read is held, then the line's Retry pressed.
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
      await user.click(within(line).getByRole("button", { name: CONTROL_LABELS.retry }));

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

// A Retry pressed on the controls' own kept Change is a press in the page: where Dispatch refuses
// it, the decision's controls keep their line of the Change, which says Dispatch's refusal as the
// one alert, inside the controls, while Pending changes still names the write with no alert of its
// own (b-c-refused-retry).
test("nothing went out: a kept Change's refused own Retry is the controls' one alert, in Dispatch's words, and no alert of Pending changes", async () => {
  const posted = answerIssueComments().mockImplementation(() => new Promise<never>(() => {}));
  const decisions = spyOn(api, "getIssueDecisions").mockResolvedValue(read);
  const documentText = spyDocumentText(DOCUMENT_TEXT);
  try {
    const { key, kept } = await keptChangeOf({ held: true });

    // Page 2, after the reload: the decision's controls beside Pending changes.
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
    } finally {
      second.unmount();
      writes.clear();
    }
  } finally {
    decisions.mockRestore();
    documentText.mockRestore();
  }
});
