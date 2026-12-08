import { beforeAll, expect, type Mock, spyOn, test } from "bun:test";
import { QueryClient, QueryClientProvider, useQuery } from "@tanstack/react-query";
import { act, render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import type { ReactNode } from "react";

import { displayTree } from "../../__tests__/display-trees";
import { ApiError, api } from "../../api/client";
import type {
  Artifact,
  ArtifactText,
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
import { issueDecisionsQuery } from "../doc/spec-marks";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { ReferenceNamesProvider } from "../refs/reference-names";
import { writesOf } from "../writes/write-store";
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

/** The key of the decisions outline the new issue page reads, the one the controls read the
 *  decision from (`issueDecisionsOutlineQuery`). An agent's decision is whole in it, as here. */
const OUTLINE = ["decisions", KEY, { outline: true }] as const;

/** The spec `read` is the read of: its title, then its `## Decisions` part holding the one
 *  decision. */
const DOCUMENT_TEXT = `# Spec of CORE-1\n\n## Decisions\n\n${decision.text}`;

/** The spy on the spec's text read, which a Change's send makes. */
type DocumentTextSpy = Mock<typeof api.getArtifactText>;

/** Answers the spec's text read (`api.getArtifactText`) with the document `markdown` holds and
 *  the reading the server sends of it, or refuses it. */
function spyDocumentText(markdown: string | Error): DocumentTextSpy {
  return spyOn(api, "getArtifactText").mockImplementation(async (): Promise<ArtifactText> => {
    if (markdown instanceof Error) throw markdown;
    return {
      markdown,
      markdown_tree: displayTree(markdown),
      token: "token",
      version: 1,
      unsettled: false,
    };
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
  client.setQueryData(OUTLINE, answer);
  const decisions = spyOn(api, "getIssueDecisionsOutline").mockResolvedValue(answer);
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

// A Keep the server took is the reader's at once: the decisions outline the tree, its count and the
// Decisions view draw from holds the decision's entry kept and no longer waiting for review, so
// nothing draws it as waiting until that read is asked again. The whole read, which the new page
// holds none of, is not made by it: a Keep creates no partial whole read.
test.each([false, true])(
  "a Keep updates the outline without creating or overwriting a different-text default read (default held: %s)",
  async (held) => {
    const user = userEvent.setup();
    const client = new QueryClient({
      defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
    });
    client.setQueryData(OUTLINE, read);
    const otherText = {
      ...read,
      entries: (read.entries ?? []).map((entry) => ({ ...entry, text_sha256: "different-text" })),
    };
    if (held) client.setQueryData(["decisions", KEY], otherText);
    const decisions = spyOn(api, "getIssueDecisionsOutline").mockResolvedValue(read);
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
        expect(client.getQueryData<IssueDecisions>(OUTLINE)?.entries?.[0]).toMatchObject({
          kept,
          kept_by: "alice",
          waiting_review: false,
        })
      );
      expect(client.getQueryData<IssueDecisions>(["decisions", KEY])).toEqual(
        held ? otherText : undefined
      );
      expect(screen.queryByRole("button", { name: CONTROL_LABELS.keep_decision })).toBeNull();
    } finally {
      view.unmount();
      decisions.mockRestore();
      keep.mockRestore();
    }
  }
);

test("a Keep preserves both held decisions shapes when their older in-flight answers arrive", async () => {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
  });
  const fullBefore = Promise.withResolvers<IssueDecisions>();
  const outlineBefore = Promise.withResolvers<IssueDecisions>();
  const full = spyOn(api, "getIssueDecisions").mockReturnValueOnce(fullBefore.promise);
  const outline = spyOn(api, "getIssueDecisionsOutline").mockReturnValueOnce(outlineBefore.promise);
  const kept: DecisionKeep = {
    artifact_id: document_.id,
    block_id: "d1",
    changed_version: 1,
    kept_at: "2026-11-06T00:00:00Z",
    kept_by: "alice",
  };
  const after: IssueDecisions = {
    ...read,
    entries: (read.entries ?? []).map((entry) => ({
      ...entry,
      kept,
      kept_by: kept.kept_by,
      waiting_review: false,
    })),
  };
  full.mockResolvedValue(after);
  outline.mockResolvedValue(after);
  const keep = spyOn(api, "keepDecision").mockResolvedValue(kept);
  client.setQueryData(["decisions", KEY], read);
  client.setQueryData(OUTLINE, { entries: read.entries });
  function WholeReader(): ReactNode {
    useQuery(issueDecisionsQuery(KEY, true));
    return null;
  }
  const view = render(
    <QueryClientProvider client={client}>
      <WholeReader />
      <DecisionActions document={document_} isClosed={false} nodeReference={REFERENCE} />
    </QueryClientProvider>
  );
  try {
    act(() => {
      void client.invalidateQueries({ queryKey: ["decisions", KEY] });
    });
    await waitFor(() => {
      expect(full).toHaveBeenCalledTimes(1);
      expect(outline).toHaveBeenCalledTimes(1);
    });
    await userEvent
      .setup()
      .click(await screen.findByRole("button", { name: CONTROL_LABELS.keep_decision }));
    await waitFor(() => {
      expect(client.getQueryData<IssueDecisions>(OUTLINE)?.entries?.[0]?.kept).toEqual(kept);
      expect(client.getQueryData<IssueDecisions>(["decisions", KEY])?.entries?.[0]?.kept).toEqual(
        kept
      );
      expect(client.isFetching()).toBe(0);
    });
    await act(async () => {
      fullBefore.resolve(read);
      outlineBefore.resolve(read);
      await Promise.all([fullBefore.promise, outlineBefore.promise]);
    });
    for (const key of [OUTLINE, ["decisions", KEY]]) {
      expect(client.getQueryData<IssueDecisions>(key)?.entries?.[0]).toMatchObject({
        kept,
        kept_by: "alice",
        waiting_review: false,
      });
    }
    expect(screen.queryByRole("button", { name: CONTROL_LABELS.keep_decision })).toBeNull();
    expect(full).toHaveBeenCalledTimes(2);
    expect(outline).toHaveBeenCalledTimes(2);
  } finally {
    view.unmount();
    full.mockRestore();
    outline.mockRestore();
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

// The same for Send change, the form's submit button: while the send reads the document the
// decision stands in and while the comment is out it is held, never disabled, so the focus the
// press gave it is still on it once the comment is out, and a second press - Enter on it, or a
// click - submits nothing: no second read of the document and no second comment.
test("Send change keeps the focus while its change is out, held rather than disabled, and a second press sends nothing", async () => {
  // Dispatch never answers the send.
  const createComment = spyOn(api, "createComment").mockImplementation(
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

/** The decision's node body as a view draws it, under the view's `ChangeDraftsProvider`:
 *  `close` takes the body away, as the focus leaving the rows does, and `open` draws it again. */
function renderBody(): { close: () => void; open: () => void; unmount: () => void } {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  client.setQueryData(OUTLINE, read);
  const decisions = spyOn(api, "getIssueDecisionsOutline").mockResolvedValue(read);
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
  const createComment = spyOn(api, "createComment").mockImplementation(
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
  const createComment = spyOn(api, "createComment").mockRejectedValue(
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
  const createComment = spyOn(api, "createComment").mockRejectedValue(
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
  const createComment = spyOn(api, "createComment").mockRejectedValue(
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
  const createComment = spyOn(api, "createComment").mockRejectedValue(
    ambiguousQuote("Draw it once.", 2)
  );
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
  const createComment = spyOn(api, "createComment").mockImplementation(
    () => new Promise<never>(() => {})
  );
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  client.setQueryData(OUTLINE, answer);
  const decisions = spyOn(api, "getIssueDecisionsOutline").mockResolvedValue(answer);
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

// A Change's write names its issue at the press, as Keep does. The `api.createComment` mock
// hides the request's path from the write store, so only the press's `issue` names the write.
test("a Change's write names its issue on the write store", async () => {
  const out = Promise.withResolvers<unknown>();
  const createComment = spyOn(api, "createComment").mockReturnValue(out.promise as never);
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  client.setQueryData(OUTLINE, read);
  const decisions = spyOn(api, "getIssueDecisionsOutline").mockResolvedValue(read);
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
