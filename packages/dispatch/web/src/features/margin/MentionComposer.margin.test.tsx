import { beforeAll, beforeEach, expect, jest, spyOn, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
// biome-ignore lint/style/noRestrictedImports: a drop of files, and a press on a keystroke React has not rendered, neither of which user-event has a form for
import { act, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import userEvent, { type UserEvent } from "@testing-library/user-event";
import { type ReactNode, useEffect } from "react";
import { MemoryRouter } from "react-router-dom";

import { jump, onFakeClock } from "../../__tests__/fake-clock";
import { keyedAttempt } from "../../__tests__/keyed-attempt";
import { answerIssueComments } from "../../__tests__/send-answers";
import { userOnFakeClock } from "../../__tests__/user";
import { ApiError, api, commentBodyRequest } from "../../api/client";
import { setPeriodForTests } from "../../lib/periods";
import {
  type ComposerAnchor,
  type ComposerKind,
  hasUnsavedInput,
} from "../conversation/composer-model";
import { canSubmitComposer, MentionComposer } from "../conversation/MentionComposer";
import type { SaveCommentEdit } from "../conversation/send-request";
import type { RecordMarkPlacement } from "../doc/editor";
import { createPendingWaiter } from "../doc/pending-waiter";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { buildIssuePath } from "../refs/page-routes";
import { Margin } from "./Margin";
import {
  type DocumentBridge,
  MarginProvider,
  REANCHOR_IN_PROGRESS,
  useMargin,
} from "./margin-context";
import { issue, specArtifact, stubDocumentBridge } from "./margin-fixture";
import type { MarginOwner } from "./useMarginItems";

// The rows draw through the shared renderer, whose Markdown engine loads lazily, and they run in
// random order, so the file loads the engine before its first row, whichever row that is.
beforeAll(async () => {
  await warmMarkdownRenderer();
});

beforeEach(() => {
  // These rows check what the composer sends, not the draft's reference pills.
  setPeriodForTests("draftPillsDebounce", 120_000);
});

function Composer({
  onSaved,
  owner,
  ...props
}: {
  anchor?: ComposerAnchor;
  autoFocus?: boolean;
  closed?: boolean;
  edit?: { body: string; id: string };
  inline?: boolean;
  kind: ComposerKind;
  onClose: () => void;
  onSaved?: () => void;
  owner: MarginOwner;
  replyTo?: string;
  saveEdit?: SaveCommentEdit;
}) {
  return (
    <MentionComposer
      {...props}
      box={props.edit === undefined ? "margin-composer" : "margin-comment-edit"}
      onSent={onSaved ?? (() => {})}
      owner={
        owner.kind === "issue"
          ? { issueKey: owner.key, kind: "issue" }
          : { artifactId: owner.artifactId, kind: "artifact", project: owner.project }
      }
      replyTo={
        props.replyTo === undefined
          ? null
          : {
              actor: { id: "alice", kind: "user" },
              excerpt: "",
              id: props.replyTo,
              parentKind: "comment",
            }
      }
    />
  );
}

test("Composer uploads dropped files and inserts their references", async () => {
  const queryClient = new QueryClient({
    defaultOptions: { mutations: { retry: false }, queries: { retry: false } },
  });
  const uploadArtifact = spyOn(api, "uploadArtifact").mockResolvedValue({
    artifact: {
      created_at: "2026-09-09T00:00:00Z",
      created_by: { id: "alice", kind: "user" },
      id: "artifact-1",
      issue_key: "CORE-1",
      kind: "file",
      name: "notes.md",
      primary: false,
      project: "CORE",
      ref_key: "CORE-1/notes-md",
      session_id: null,
      slug: "notes-md",
      versions: [],
    },
    version: {
      authors: [{ id: "alice", kind: "user" }],
      created_at: "2026-09-09T00:00:00Z",
      mime: "text/markdown",
      named: false,
      number: 1,
      sha256: "sha",
      size: 1,
      summary: null,
    },
  });

  try {
    const view = render(
      <QueryClientProvider client={queryClient}>
        <Composer
          anchor={{ artifact: "document-1", mark_id: "mark-1", quote: "text" }}
          owner={{ key: "CORE-1", kind: "issue" }}
          kind="comment"
          onClose={() => {}}
        />
      </QueryClientProvider>
    );

    const textarea = screen.getByLabelText<HTMLTextAreaElement>("Comment");
    // user-event's drop carries no files, and the upload is what this row is about.
    fireEvent.drop(textarea, {
      dataTransfer: {
        files: [new File(["# Notes"], "notes.md", { type: "text/markdown" })],
      },
    });

    await waitFor(() => expect(textarea.value).toBe("dispatch://CORE-1/artifact/notes-md"));
    view.unmount();
  } finally {
    uploadArtifact.mockRestore();
  }
});

test("Composer posts a document ask and comment to the artifact routes", async () => {
  const user = userEvent.setup();
  const createArtifactAsk = spyOn(api, "createArtifactAsk").mockResolvedValue(undefined as never);
  const createArtifactComment = spyOn(api, "createArtifactComment").mockResolvedValue(
    undefined as never
  );
  const queryClient = new QueryClient({
    defaultOptions: { mutations: { retry: false }, queries: { retry: false } },
  });
  const owner = {
    artifactId: "document-1",
    kind: "document" as const,
    project: "CORE",
    slug: "design-notes",
  };

  try {
    const ask = render(
      <QueryClientProvider client={queryClient}>
        <Composer
          anchor={{ artifact: "document-1", mark_id: "mark-1", quote: "selected" }}
          kind="ask"
          onClose={() => {}}
          owner={owner}
        />
      </QueryClientProvider>
    );
    await user.click(screen.getByLabelText("Question"));
    await user.paste("Why this text?");
    await user.click(screen.getByRole("button", { name: "Ask" }));
    await waitFor(() =>
      expect(createArtifactAsk).toHaveBeenCalledWith(
        "document-1",
        {
          anchor: { artifact: "document-1", mark_id: "mark-1" },
          multiple: false,
          options: [],
          question: "Why this text?",
          urgency: "med",
        },
        keyedAttempt
      )
    );
    ask.unmount();

    const comment = render(
      <QueryClientProvider client={queryClient}>
        <Composer
          anchor={{ artifact: "document-1", mark_id: "mark-1", quote: "selected" }}
          kind="comment"
          onClose={() => {}}
          owner={owner}
        />
      </QueryClientProvider>
    );
    await user.click(screen.getByLabelText("Comment"));
    await user.paste("Please revise.");
    await user.click(screen.getByRole("button", { name: "Send" }));
    await waitFor(() =>
      expect(createArtifactComment).toHaveBeenCalledWith(
        "document-1",
        {
          anchor: { artifact: "document-1", mark_id: "mark-1" },
          body: "Please revise.",
          reply_to: undefined,
        },
        keyedAttempt
      )
    );
    comment.unmount();
  } finally {
    createArtifactAsk.mockRestore();
    createArtifactComment.mockRestore();
  }
});

function renderComposer(kind: "ask" | "comment" | "suggestion") {
  const queryClient = new QueryClient({
    defaultOptions: { mutations: { retry: false }, queries: { retry: false } },
  });
  return render(
    <QueryClientProvider client={queryClient}>
      <Composer
        anchor={{ artifact: "document-1", mark_id: "mark-1", quote: "selected" }}
        owner={{ key: "CORE-1", kind: "issue" }}
        kind={kind}
        onClose={() => {}}
      />
    </QueryClientProvider>
  );
}

test("Composer sends the browser mark id for asks, comments, and suggestions", async () => {
  const user = userEvent.setup();
  const createAsk = spyOn(api, "createAsk").mockResolvedValue(undefined as never);
  const createComment = spyOn(api, "createComment").mockResolvedValue(undefined as never);
  const anchor = { artifact: "document-1", mark_id: "mark-1", quote: "selected" };

  try {
    const ask = renderComposer("ask");
    await user.click(screen.getByLabelText("Question"));
    await user.paste("Why this text?");
    await user.click(screen.getByRole("button", { name: "Ask" }));
    await waitFor(() => expect(createAsk).toHaveBeenCalledTimes(1));
    const askPayload = createAsk.mock.calls[0]?.[1];
    expect(askPayload).toMatchObject({
      multiple: false,
      options: [],
      question: "Why this text?",
      urgency: "med",
    });
    expect(askPayload?.anchor).toEqual({ artifact: anchor.artifact, mark_id: anchor.mark_id });
    ask.unmount();

    const comment = renderComposer("comment");
    await user.click(screen.getByLabelText("Comment"));
    await user.paste("Please revise.");
    await user.click(screen.getByRole("button", { name: "Send" }));
    await waitFor(() => expect(createComment).toHaveBeenCalledTimes(1));
    const commentPayload = createComment.mock.calls[0]?.[1];
    expect(commentPayload).toMatchObject({ body: "Please revise." });
    expect(commentPayload?.anchor).toEqual({ artifact: anchor.artifact, mark_id: anchor.mark_id });
    comment.unmount();

    const suggestion = renderComposer("suggestion");
    await user.click(screen.getByLabelText("Replacement"));
    await user.paste("replacement");
    await user.click(screen.getByRole("button", { name: "Send" }));
    await waitFor(() => expect(createComment).toHaveBeenCalledTimes(2));
    const suggestionPayload = createComment.mock.calls[1]?.[1];
    expect(suggestionPayload).toMatchObject({
      body: "Suggested replacement.",
      suggestion: { replace_with: "replacement" },
    });
    expect(suggestionPayload?.anchor).toEqual({
      artifact: anchor.artifact,
      mark_id: anchor.mark_id,
    });
    suggestion.unmount();
  } finally {
    createAsk.mockRestore();
    createComment.mockRestore();
  }
});

// A closed issue's document holds no provisional mark: the composer names the text by quote and
// occurrence, which the server anchors, and offers no other kind.
test("Composer on a closed issue sends a quote anchor by its quote and occurrence", async () => {
  const user = userEvent.setup();
  const queryClient = new QueryClient({
    defaultOptions: { mutations: { retry: false }, queries: { retry: false } },
  });
  const createComment = spyOn(api, "createComment").mockResolvedValue(undefined as never);

  try {
    const view = render(
      <QueryClientProvider client={queryClient}>
        <Composer
          anchor={{ artifact: "document-1", occurrence: 2, quote: "brown" }}
          closed
          kind="comment"
          onClose={() => {}}
          owner={{ key: "CORE-1", kind: "issue" }}
        />
      </QueryClientProvider>
    );
    expect(screen.queryByRole("button", { name: "Suggest" })).toBeNull();
    expect(screen.queryByRole("button", { name: "Ask" })).toBeNull();
    await user.click(screen.getByLabelText("Comment"));
    await user.paste("After the close");
    await user.click(screen.getByRole("button", { name: "Send" }));
    await waitFor(() => expect(createComment).toHaveBeenCalledTimes(1));
    expect(createComment.mock.calls[0]?.slice(0, 2)).toEqual([
      "CORE-1",
      {
        anchor: { artifact: "document-1", occurrence: 2, quote: "brown" },
        body: "After the close",
      },
    ]);
    view.unmount();
  } finally {
    createComment.mockRestore();
  }
});

test("Composer submits the configured ask options, multiple selection, and urgency", async () => {
  const user = userEvent.setup();
  const createAsk = spyOn(api, "createAsk").mockResolvedValue(undefined as never);
  const anchor = { artifact: "document-1", mark_id: "mark-1", quote: "selected" };

  try {
    const composer = renderComposer("ask");
    await user.click(screen.getByLabelText("Question"));
    await user.paste("Which path?");
    await user.click(screen.getByRole("button", { name: "High" }));
    await user.click(screen.getByRole("checkbox", { name: "Allow multiple" }));
    const firstLabel = screen.getByLabelText("Option 1 label");
    await user.click(firstLabel);
    await user.paste("Ship");
    await user.click(screen.getByLabelText("Option 1 description"));
    await user.paste("Proceed now");
    await user.click(firstLabel);
    await user.keyboard("{Enter}");
    await waitFor(() => expect(screen.getByLabelText("Option 2 label")).toHaveFocus());
    await user.click(screen.getByLabelText("Option 2 label"));
    await user.paste("Hold");
    await user.click(screen.getByRole("button", { name: "Ask" }));

    await waitFor(() =>
      expect(createAsk).toHaveBeenCalledWith(
        "CORE-1",
        {
          anchor: { artifact: anchor.artifact, mark_id: anchor.mark_id },
          multiple: true,
          options: [{ description: "Proceed now", label: "Ship" }, { label: "Hold" }],
          question: "Which path?",
          urgency: "high",
        },
        keyedAttempt
      )
    );
    composer.unmount();
  } finally {
    createAsk.mockRestore();
  }
});

// A send clears the whole draft, not the body alone. In a host that keeps the composer mounted,
// as this harness does, a sent suggestion's replacement or a sent ask's options left standing
// would read as a second draft waiting to go.
test("a sent suggestion or ask leaves no replacement or options behind", async () => {
  const user = userEvent.setup();
  const createAsk = spyOn(api, "createAsk").mockResolvedValue(undefined as never);
  const createComment = spyOn(api, "createComment").mockResolvedValue(undefined as never);

  try {
    const suggestion = renderComposer("suggestion");
    const replacement = screen.getByLabelText<HTMLTextAreaElement>("Replacement");
    await user.click(replacement);
    await user.paste("replacement");
    await user.click(screen.getByRole("button", { name: "Send" }));
    await waitFor(() => expect(createComment).toHaveBeenCalledTimes(1));
    await waitFor(() => expect(replacement.value).toBe(""));
    suggestion.unmount();

    const ask = renderComposer("ask");
    await user.click(screen.getByLabelText("Question"));
    await user.paste("Which path?");
    await user.click(screen.getByLabelText("Option 1 label"));
    await user.paste("Ship");
    await user.click(screen.getByLabelText("Option 1 description"));
    await user.paste("Proceed now");
    await user.click(screen.getByRole("button", { name: "Add option" }));
    await user.click(screen.getByLabelText("Option 2 label"));
    await user.paste("Hold");
    await user.click(screen.getByRole("button", { name: "Ask" }));
    await waitFor(() => expect(createAsk).toHaveBeenCalledTimes(1));
    await waitFor(() => expect(screen.getAllByLabelText(/Option \d+ label/)).toHaveLength(1));
    expect(screen.getByLabelText<HTMLTextAreaElement>("Question").value).toBe("");
    expect(screen.getByLabelText<HTMLInputElement>("Option 1 label").value).toBe("");
    expect(screen.getByLabelText<HTMLInputElement>("Option 1 description").value).toBe("");
    ask.unmount();
  } finally {
    createAsk.mockRestore();
    createComment.mockRestore();
  }
});

test("Composer adds and removes ask option rows", async () => {
  const user = userEvent.setup();
  const composer = renderComposer("ask");

  try {
    expect(screen.getAllByLabelText(/Option \d+ label/)).toHaveLength(1);
    await user.click(screen.getByRole("button", { name: "Add option" }));
    expect(screen.getAllByLabelText(/Option \d+ label/)).toHaveLength(2);
    await user.click(screen.getByRole("button", { name: "Remove option 2" }));
    expect(screen.getAllByLabelText(/Option \d+ label/)).toHaveLength(1);
  } finally {
    composer.unmount();
  }
});

test("Escape after typing only an ask option prompts before discarding", async () => {
  const user = userEvent.setup();
  const queryClient = new QueryClient({
    defaultOptions: { mutations: { retry: false }, queries: { retry: false } },
  });
  let closed = false;
  const view = render(
    <QueryClientProvider client={queryClient}>
      <Composer
        anchor={{ artifact: "document-1", mark_id: "mark-1", quote: "selected" }}
        owner={{ key: "CORE-1", kind: "issue" }}
        kind="ask"
        onClose={() => {
          closed = true;
        }}
      />
    </QueryClientProvider>
  );

  try {
    const label = screen.getByLabelText("Option 1 label");
    await user.click(label);
    await user.paste("Ship");
    await user.keyboard("{Escape}");

    await waitFor(() => expect(screen.getByText("Discard draft?")).toBeDefined());
    expect(closed).toBe(false);
  } finally {
    view.unmount();
  }
});

// A margin comment's Close is the reader's own control, and asks as Escape does: what they typed
// is not dropped with nothing said, and Discard is what drops it.
test("Close over a typed margin comment prompts before discarding, as Escape does", async () => {
  const user = userEvent.setup();
  const queryClient = new QueryClient({
    defaultOptions: { mutations: { retry: false }, queries: { retry: false } },
  });
  let closed = 0;
  const view = render(
    <QueryClientProvider client={queryClient}>
      <Composer
        anchor={{ artifact: "document-1", mark_id: "mark-1", quote: "selected" }}
        owner={{ key: "CORE-1", kind: "issue" }}
        kind="comment"
        onClose={() => {
          closed += 1;
        }}
      />
    </QueryClientProvider>
  );

  try {
    const field = screen.getByRole<HTMLTextAreaElement>("textbox", { name: "Comment" });
    await user.click(field);
    await user.paste("A note worth keeping");
    await user.click(screen.getByRole("button", { name: "Close" }));

    await waitFor(() => expect(screen.getByText("Discard draft?")).toBeDefined());
    expect(closed).toBe(0);
    expect(field.value).toBe("A note worth keeping");
    await user.click(screen.getByRole("button", { name: "Discard" }));
    expect(closed).toBe(1);
  } finally {
    view.unmount();
  }
});

const MARK_ANCHOR = {
  artifact: specArtifact.id,
  mark_id: "m-1",
  // The words the editor read on each side of the selected ones, in the block it marked them in:
  // what it reported when the bar wrote the mark, and all the margin has to find them by once
  // the mark is gone.
  placement: { blockId: "b-1", prefix: "The quick brown fox ", readings: 1, suffix: "." },
  quote: "jumps over the lazy dog",
};

const ANCHOR_MISSING = new ApiError(409, {
  code: "ANCHOR_MISSING",
  error: "anchor mark is not in the document",
});

function RegisterDocument({ bridge }: { bridge: DocumentBridge }): ReactNode {
  const { registerDocument } = useMargin();
  useEffect(() => {
    registerDocument(bridge);
    return () => registerDocument(undefined);
  }, [bridge, registerDocument]);
  return null;
}

/** The same registration on a press: a document whose editor binds only once it has synced, which
 *  a resumed send's refusal can beat (`whenBridgeBinds` in margin-context.tsx). */
function BindDocument({ bridge }: { bridge: DocumentBridge }): ReactNode {
  const { registerDocument } = useMargin();
  return (
    <button onClick={() => registerDocument(bridge)} type="button">
      Bind the document
    </button>
  );
}

function ComposeOnMark({ kind }: { kind: ComposerKind }): ReactNode {
  const { composeForMark } = useMargin();
  return (
    <button
      onClick={() => {
        void composeForMark({ anchor: MARK_ANCHOR, kind }).catch(() => {});
      }}
      type="button"
    >
      Compose on the selection
    </button>
  );
}

/** The margin of an issue whose document `bridge` is, with the selection bar's compose on a
 *  press, as the document page renders it. `bindOnPress` leaves the document unregistered until
 *  the test presses for it, as a document still building its editor is. */
function renderMarginCompose(
  bridge: DocumentBridge,
  kind: ComposerKind = "comment",
  bindOnPress = false
) {
  const queryClient = new QueryClient({
    defaultOptions: {
      mutations: { retry: false },
      queries: { retry: false, staleTime: Number.POSITIVE_INFINITY },
    },
  });
  queryClient.setQueryData(["issue", issue.key], issue);
  queryClient.setQueryData(["inbox"], []);
  queryClient.setQueryData(["asks", issue.key], []);
  queryClient.setQueryData(["user-state"], {});
  queryClient.setQueryData(["comments", issue.key], []);
  // Each send re-reads the issue, its comments and the inbox; the answers are the ones the
  // cache above was seeded with, so a refetch leaves the margin showing what the test set up.
  const reads = [
    spyOn(api, "getIssue").mockResolvedValue(issue),
    spyOn(api, "listComments").mockResolvedValue([]),
    spyOn(api, "getInbox").mockResolvedValue([]),
  ];
  const view = render(
    <MemoryRouter initialEntries={[buildIssuePath({ key: issue.key, kind: "issue" })]}>
      <QueryClientProvider client={queryClient}>
        <MarginProvider>
          {bindOnPress ? <BindDocument bridge={bridge} /> : <RegisterDocument bridge={bridge} />}
          <ComposeOnMark kind={kind} />
          <Margin />
        </MarginProvider>
      </QueryClientProvider>
    </MemoryRouter>
  );
  return {
    ...view,
    unmount: () => {
      view.unmount();
      for (const read of reads) read.mockRestore();
    },
  };
}

/** Writes the draft `body` in the margin's composer and presses Send. */
async function sendMarginComment(user: UserEvent, body: string): Promise<HTMLElement> {
  await user.click(screen.getByRole("button", { name: "Compose on the selection" }));
  const composer = await screen.findByRole("form", { name: "Comment composer" });
  await user.click(within(composer).getByLabelText("Comment"));
  await user.paste(body);
  await user.click(within(composer).getByRole("button", { name: "Send" }));
  return composer;
}

/** Writes the draft `question` in the margin's ask composer and presses Ask. */
async function sendMarginAsk(user: UserEvent, question: string): Promise<HTMLElement> {
  await user.click(screen.getByRole("button", { name: "Compose on the selection" }));
  const composer = await screen.findByRole("form", { name: "Comment composer" });
  await user.click(within(composer).getByLabelText("Question"));
  await user.paste(question);
  // The last "Ask" in the composer is its submit; the first is the kind switch's own button.
  await user.click(within(composer).getAllByRole("button", { name: "Ask" }).at(-1) as HTMLElement);
  return composer;
}

test("the margin marks the words again and sends once more, under a key of its own, when the server refuses the anchor", async () => {
  const user = userEvent.setup();
  const remarked: [string, string, string, RecordMarkPlacement | undefined][] = [];
  const bridge = stubDocumentBridge(specArtifact.id, {
    remarkMark(markId, kind, quote, placement) {
      remarked.push([markId, kind, quote, placement]);
      return { markId: "m-2", placement: placement ?? null, quote: MARK_ANCHOR.quote };
    },
  });
  let attempts = 0;
  const createComment = spyOn(api, "createComment").mockImplementation(async () => {
    attempts += 1;
    if (attempts === 1) throw ANCHOR_MISSING;
    return undefined as never;
  });
  const view = renderMarginCompose(bridge);

  try {
    await sendMarginComment(user, "Please revise.");
    await waitFor(() => expect(createComment).toHaveBeenCalledTimes(2));
    // The words the refused send itself carries reach the editor, and the reading of them the
    // composer kept with them: the editor may hold nothing else by the time another writer's
    // change has rebuilt the document.
    expect(remarked).toEqual([["m-1", "comment", MARK_ANCHOR.quote, MARK_ANCHOR.placement]]);
    expect(createComment.mock.calls[0]?.[1].anchor).toEqual({
      artifact: MARK_ANCHOR.artifact,
      mark_id: "m-1",
    });
    // The retry is a press of its own: the mark the margin wrote, under a key Dispatch has not
    // answered - a second body under the refused one would be refused again.
    expect(createComment.mock.calls[1]?.[1].anchor).toEqual({
      artifact: MARK_ANCHOR.artifact,
      mark_id: "m-2",
    });
    expect(createComment.mock.calls[1]?.[1].body).toBe("Please revise.");
    const keys = createComment.mock.calls.map((call) => call[2].key);
    expect(keys[0]).not.toBe(keys[1]);
  } finally {
    view.unmount();
    createComment.mockRestore();
  }
});

test("a second missing anchor after the margin re-anchored is the reader's to see, with no further retry", async () => {
  const user = userEvent.setup();
  let minted = 1;
  const remarked: string[] = [];
  const bridge = stubDocumentBridge(specArtifact.id, {
    remarkMark(markId) {
      remarked.push(markId);
      minted += 1;
      return { markId: `m-${minted}`, placement: null, quote: MARK_ANCHOR.quote };
    },
  });
  const createComment = spyOn(api, "createComment").mockRejectedValue(ANCHOR_MISSING);
  const view = renderMarginCompose(bridge);

  try {
    const composer = await sendMarginComment(user, "Please revise.");
    await waitFor(() => expect(createComment).toHaveBeenCalledTimes(2));
    await waitFor(() =>
      expect(within(composer).getByText("anchor mark is not in the document")).toBeTruthy()
    );
    expect(remarked).toEqual(["m-1"]);
    expect(createComment).toHaveBeenCalledTimes(2);
    expect(within(composer).getByLabelText<HTMLTextAreaElement>("Comment").value).toBe(
      "Please revise."
    );
  } finally {
    view.unmount();
    createComment.mockRestore();
  }
});

// The held send stays refused while the margin waits for the mark it wrote to reach the server:
// `readdress` only amends that send, so a composer left with no line of the margin's own falls
// back to the server's words - "anchor mark is not in the document", about a mark the reader
// never saw - between the re-mark and the retry (dispatch://INFRA-727).
test("the composer never shows the server's words between the re-mark and the retry's outcome", async () => {
  const user = userEvent.setup();
  const sent = Promise.withResolvers<void>();
  let waiting = false;
  const bridge = stubDocumentBridge(specArtifact.id, {
    remarkMark: (_markId, _kind, quote, placement) => ({
      markId: "m-2",
      placement: placement ?? null,
      quote,
    }),
    whenSent: async () => {
      waiting = true;
      return sent.promise;
    },
  });
  let attempts = 0;
  const createComment = spyOn(api, "createComment").mockImplementation(async () => {
    attempts += 1;
    if (attempts === 1) throw ANCHOR_MISSING;
    return undefined as never;
  });
  const view = renderMarginCompose(bridge);

  try {
    const composer = await sendMarginComment(user, "Please revise.");
    // The mark is written and the send re-addressed to it, and the retry is waiting on this
    // browser's edits: what the composer shows now it shows for the whole of that wait.
    await waitFor(() => expect(waiting).toBe(true));
    await act(async () => {
      await Promise.resolve();
    });
    expect(within(composer).getByText(REANCHOR_IN_PROGRESS("comment"))).toBeTruthy();
    expect(within(composer).queryByText("anchor mark is not in the document")).toBeNull();
    expect(createComment).toHaveBeenCalledTimes(1);

    sent.resolve();
    await waitFor(() => expect(createComment).toHaveBeenCalledTimes(2));
    // The retry was answered, and the line the recovery put up went with it.
    await waitFor(() => expect(screen.queryByText(REANCHOR_IN_PROGRESS("comment"))).toBeNull());
  } finally {
    view.unmount();
    createComment.mockRestore();
  }
});

test("a re-anchored send retries at the pending-edit deadline when the document reports nothing", async () => {
  const sendWaitMs = 337;
  setPeriodForTests("reanchorSendWait", sendWaitMs);
  await onFakeClock(async () => {
    const pending = createPendingWaiter();
    const bridge = stubDocumentBridge(specArtifact.id, {
      remarkMark: (_markId, _kind, quote, placement) => ({
        markId: "m-2",
        placement: placement ?? null,
        quote,
      }),
      whenSent: (timeoutMs) => pending.whenSent(specArtifact.id, timeoutMs),
    });
    const refusal = Promise.withResolvers<never>();
    const accepted = Promise.withResolvers<never>();
    const createComment = answerIssueComments()
      .mockReturnValueOnce(refusal.promise)
      .mockReturnValueOnce(accepted.promise);
    const view = renderMarginCompose(bridge);
    try {
      const user = userOnFakeClock();
      await user.click(screen.getByRole("button", { name: "Compose on the selection" }));
      const composer = screen.getByRole("form", { name: "Comment composer" });
      await user.click(within(composer).getByLabelText("Comment"));
      await user.paste("Please revise.");
      await user.click(within(composer).getByRole("button", { name: "Send" }));
      await act(async () => refusal.reject(ANCHOR_MISSING));
      await jump(sendWaitMs - 2);
      expect(createComment).toHaveBeenCalledTimes(1);
      expect(within(composer).getByText(REANCHOR_IN_PROGRESS("comment"))).toBeInTheDocument();
      await jump(0);
      expect(createComment).toHaveBeenCalledTimes(2);
      await act(async () => {
        accepted.resolve(undefined as never);
        await accepted.promise;
      });
      expect(screen.queryByText(REANCHOR_IN_PROGRESS("comment"))).not.toBeInTheDocument();
    } finally {
      view.unmount();
      createComment.mockRestore();
    }
  });
});

test("a refused re-anchor tells the reader the words are gone and keeps the draft", async () => {
  const user = userEvent.setup();
  const bridge = stubDocumentBridge(specArtifact.id, {
    remarkMark: () => ({ refused: "gone" }),
  });
  const createComment = spyOn(api, "createComment").mockRejectedValue(ANCHOR_MISSING);
  const view = renderMarginCompose(bridge);

  try {
    const composer = await sendMarginComment(user, "Please revise.");
    await waitFor(() =>
      expect(
        within(composer).getByText(
          "The text you selected was changed or deleted, so this comment has nothing to attach to. Your draft is kept — select the text again to attach it."
        )
      ).toBeTruthy()
    );
    expect(createComment).toHaveBeenCalledTimes(1);
    expect(within(composer).queryByText("anchor mark is not in the document")).toBeNull();
    expect(within(composer).getByLabelText<HTMLTextAreaElement>("Comment").value).toBe(
      "Please revise."
    );
    // Retry is still the reader's, and still the draft as it stands.
    await user.click(within(composer).getByRole("button", { name: "Retry" }));
    await waitFor(() => expect(createComment).toHaveBeenCalledTimes(2));
  } finally {
    view.unmount();
    createComment.mockRestore();
  }
});

// What the reader is told is about what they are writing. An ask is no comment, and a refusal
// that calls it one tells them about something they never wrote (dispatch://INFRA-727).
test("a refused re-anchor on an ask calls it an ask, and never a comment", async () => {
  const user = userEvent.setup();
  const bridge = stubDocumentBridge(specArtifact.id, {
    remarkMark: () => ({ refused: "gone" }),
  });
  const createAsk = spyOn(api, "createAsk").mockRejectedValue(ANCHOR_MISSING);
  const view = renderMarginCompose(bridge, "ask");

  try {
    const composer = await sendMarginAsk(user, "Which dog?");
    await waitFor(() =>
      expect(
        within(composer).getByText(
          "The text you selected was changed or deleted, so this ask has nothing to attach to. Your draft is kept — select the text again to attach it."
        )
      ).toBeTruthy()
    );
    expect(composer.textContent).not.toContain("this comment");
    expect(within(composer).getByLabelText<HTMLTextAreaElement>("Question").value).toBe(
      "Which dog?"
    );
  } finally {
    view.unmount();
    createAsk.mockRestore();
  }
});

// A reload resumes a margin send pressed within `KEPT_SEND_RESUME_MS`, and the server's
// `ANCHOR_MISSING` for it can land before the reader's own document has bound its bridge - that
// happens only after `onSynced`, `createEditor` and `bindEditor`. Telling the reader looking at
// that very document that it "is not open" would be false, so the recovery waits for the bridge
// and runs when it binds (dispatch://INFRA-727).
test("a missing anchor that lands before the document binds is recovered once it does", async () => {
  const user = userEvent.setup();
  const remarked: string[] = [];
  const bridge = stubDocumentBridge(specArtifact.id, {
    remarkMark(markId, _kind, quote, placement) {
      remarked.push(markId);
      return { markId: "m-2", placement: placement ?? null, quote };
    },
  });
  let attempts = 0;
  const createComment = spyOn(api, "createComment").mockImplementation(async () => {
    attempts += 1;
    if (attempts === 1) throw ANCHOR_MISSING;
    return undefined as never;
  });
  const view = renderMarginCompose(bridge, "comment", true);

  try {
    const composer = await sendMarginComment(user, "Please revise.");
    await waitFor(() => expect(createComment).toHaveBeenCalledTimes(1));
    // While no document is registered the margin neither writes a mark nor tells the reader
    // their document is closed: it is loading, and its bridge is seconds away.
    expect(remarked).toEqual([]);
    expect(within(composer).queryByText(/is not open/)).toBeNull();

    await user.click(screen.getByRole("button", { name: "Bind the document" }));
    await waitFor(() => expect(createComment).toHaveBeenCalledTimes(2));
    expect(remarked).toEqual(["m-1"]);
    expect(createComment.mock.calls[1]?.[1].anchor).toEqual({
      artifact: MARK_ANCHOR.artifact,
      mark_id: "m-2",
    });
    expect(createComment.mock.calls[1]?.[1].body).toBe("Please revise.");
  } finally {
    view.unmount();
    createComment.mockRestore();
  }
});

// Retry is the reader's throughout the wait, and it sends the mark the server has already
// refused, which is refused again. A second recovery for that mark would write a second mark
// when the bridge binds, and the first of the two would stay in the shared document with no
// record to hold it, so a recovery is marked as running before the wait (dispatch://INFRA-727).
test("a Retry pressed while the document is still binding leaves one written mark, not two", async () => {
  const user = userEvent.setup();
  let minted = 1;
  const remarked: string[] = [];
  const bridge = stubDocumentBridge(specArtifact.id, {
    remarkMark(markId, _kind, quote, placement) {
      remarked.push(markId);
      minted += 1;
      return { markId: `m-${minted}`, placement: placement ?? null, quote };
    },
  });
  let attempts = 0;
  const createComment = spyOn(api, "createComment").mockImplementation(async () => {
    attempts += 1;
    if (attempts <= 2) throw ANCHOR_MISSING;
    return undefined as never;
  });
  const view = renderMarginCompose(bridge, "comment", true);

  try {
    const composer = await sendMarginComment(user, "Please revise.");
    // While the wait is out the composer says what the margin is doing, in place of the
    // server's words for a mark the reader never saw.
    await waitFor(() =>
      expect(
        within(composer).getByText(
          "Re-attaching this comment to the text you selected, and sending it again…"
        )
      ).toBeTruthy()
    );
    expect(createComment).toHaveBeenCalledTimes(1);

    await user.click(within(composer).getByRole("button", { name: "Retry" }));
    await waitFor(() => expect(createComment).toHaveBeenCalledTimes(2));
    // That press carried the same stale mark, and the server refused it again.
    expect(createComment.mock.calls[1]?.[1].anchor).toEqual({
      artifact: MARK_ANCHOR.artifact,
      mark_id: "m-1",
    });
    expect(remarked).toEqual([]);

    await user.click(screen.getByRole("button", { name: "Bind the document" }));
    await waitFor(() => expect(createComment).toHaveBeenCalledTimes(3));
    // One mark written for the two refusals, and the send that goes out names it.
    expect(remarked).toEqual(["m-1"]);
    expect(createComment.mock.calls[2]?.[1].anchor).toEqual({
      artifact: MARK_ANCHOR.artifact,
      mark_id: "m-2",
    });
    expect(createComment.mock.calls[2]?.[1].body).toBe("Please revise.");
  } finally {
    view.unmount();
    createComment.mockRestore();
  }
});

// The reader is on no document at all - a page that registers no bridge - so nothing can be
// read about their words from here. The wait ends with the refusal they can act on: opening
// the document the draft belongs to (dispatch://INFRA-727).
test("a refusal no document binds for ends at the wait's bound, telling the reader to open that document", async () => {
  const bindMs = 247;
  setPeriodForTests("bridgeBindWait", bindMs);
  const remarked: string[] = [];
  const bridge = stubDocumentBridge(specArtifact.id, {
    remarkMark(markId) {
      remarked.push(markId);
      return { markId: "m-2", placement: null, quote: MARK_ANCHOR.quote };
    },
  });
  // Held, and given inside `act` after the press, as docs/testing.md ("The act rule of a Dispatch
  // unit test") says.
  const refusal = Promise.withResolvers<never>();
  const createComment = spyOn(api, "createComment").mockReturnValue(refusal.promise);
  jest.useFakeTimers();
  const user = userOnFakeClock();
  const view = renderMarginCompose(bridge, "comment", true);

  try {
    await user.click(screen.getByRole("button", { name: "Compose on the selection" }));
    const composer = screen.getByRole("form", { name: "Comment composer" });
    await user.click(within(composer).getByLabelText("Comment"));
    await user.paste("Please revise.");
    await user.click(within(composer).getByRole("button", { name: "Send" }));
    await act(async () => {
      refusal.reject(ANCHOR_MISSING);
    });
    expect(createComment).toHaveBeenCalledTimes(1);
    expect(within(composer).queryByText(/is not open/)).toBeNull();

    await act(async () => {
      jest.advanceTimersByTime(bindMs - 1);
    });
    expect(within(composer).queryByText(/is not open/)).toBeNull();
    await act(async () => {
      jest.advanceTimersByTime(1);
    });
    expect(
      within(composer).getByText(
        "The document you selected the text in is not open, so there is nothing here to attach this comment to. Your draft is kept — open that document and send it again to attach it."
      )
    ).toBeTruthy();
    // Nothing was marked, and the draft is where the reader left it.
    expect(remarked).toEqual([]);
    expect(within(composer).getByLabelText<HTMLTextAreaElement>("Comment").value).toBe(
      "Please revise."
    );
  } finally {
    jest.useRealTimers();
    view.unmount();
    createComment.mockRestore();
  }
});

test("Escape on a suggestion with only a replacement shows the discard prompt instead of closing silently", async () => {
  const user = userEvent.setup();
  const queryClient = new QueryClient({
    defaultOptions: { mutations: { retry: false }, queries: { retry: false } },
  });
  let closed = false;
  const view = render(
    <QueryClientProvider client={queryClient}>
      <Composer
        anchor={{ artifact: "document-1", mark_id: "mark-1", quote: "selected" }}
        owner={{ key: "CORE-1", kind: "issue" }}
        kind="suggestion"
        onClose={() => {
          closed = true;
        }}
      />
    </QueryClientProvider>
  );

  try {
    await user.click(screen.getByLabelText("Replacement"));
    await user.paste("red");
    await user.click(screen.getByLabelText("Reason"));
    await user.keyboard("{Escape}");

    await waitFor(() => expect(screen.getByText("Discard draft?")).toBeDefined());
    expect(closed).toBe(false);
  } finally {
    view.unmount();
  }
});

test("Composer reports onSaved before onClose", async () => {
  const user = userEvent.setup();
  const createComment = spyOn(api, "createComment").mockResolvedValue(undefined as never);
  const calls: string[] = [];
  const queryClient = new QueryClient({
    defaultOptions: { mutations: { retry: false }, queries: { retry: false } },
  });
  const view = render(
    <QueryClientProvider client={queryClient}>
      <Composer
        anchor={{ artifact: "document-1", mark_id: "mark-1", quote: "selected" }}
        owner={{ key: "CORE-1", kind: "issue" }}
        kind="comment"
        onClose={() => calls.push("closed")}
        onSaved={() => calls.push("saved")}
      />
    </QueryClientProvider>
  );

  try {
    await user.click(screen.getByLabelText("Comment"));
    await user.paste("Please revise.");
    await user.click(screen.getByRole("button", { name: "Send" }));
    await waitFor(() => expect(calls).toEqual(["saved", "closed"]));
  } finally {
    view.unmount();
    createComment.mockRestore();
  }
});

test("inline Composer posts a reply to its thread root with Ctrl+Enter", async () => {
  const user = userEvent.setup();
  const createComment = spyOn(api, "createComment").mockResolvedValue(undefined as never);
  const queryClient = new QueryClient({
    defaultOptions: { mutations: { retry: false }, queries: { retry: false } },
  });
  const view = render(
    <QueryClientProvider client={queryClient}>
      <Composer
        inline
        kind="comment"
        onClose={() => {}}
        owner={{ key: "CORE-1", kind: "issue" }}
        replyTo="root-1"
      />
    </QueryClientProvider>
  );

  try {
    const reply = screen.getByLabelText("Reply");
    await user.click(reply);
    await user.paste("Inline reply");
    await user.keyboard("{Control>}{Enter}{/Control}");

    await waitFor(() =>
      expect(createComment).toHaveBeenCalledWith(
        "CORE-1",
        {
          body: "Inline reply",
          reply_to: "root-1",
        },
        keyedAttempt
      )
    );
    expect(screen.getByRole("button", { name: "Send" })).not.toBeNull();
  } finally {
    view.unmount();
    createComment.mockRestore();
  }
});

test("edit Composer PUTs the author comment body held to the ETag it read, and reads Save", async () => {
  const user = userEvent.setup();
  const saveCommentBody = spyOn(api, "saveCommentBody").mockResolvedValue(undefined);
  // The edit reads the comment's body with its ETag; this comment is not indexed, so the save
  // carries no block ids.
  const getCommentBody = spyOn(api, "getCommentBody").mockResolvedValue({
    answer: { blocks: [], body: "Original comment", id: "comment-1", indexed: false },
    etag: '"0"',
  });
  const queryClient = new QueryClient({
    defaultOptions: { mutations: { retry: false }, queries: { retry: false } },
  });
  const view = render(
    <QueryClientProvider client={queryClient}>
      <Composer
        edit={{ body: "Original comment", id: "comment-1" }}
        owner={{ key: "CORE-1", kind: "issue" }}
        kind="comment"
        onClose={() => {}}
      />
    </QueryClientProvider>
  );

  try {
    // Save names itself once the read it is held to is in.
    expect(await screen.findByRole("button", { name: "Save" })).not.toBeNull();
    const comment = screen.getByLabelText<HTMLTextAreaElement>("Edit comment");
    expect(comment.value).toBe("Original comment");
    await user.click(comment);
    await user.keyboard("{Control>}a{/Control}");
    await user.paste("Revised comment");
    await user.click(screen.getByRole("button", { name: "Save" }));

    await waitFor(() =>
      expect(saveCommentBody).toHaveBeenCalledWith(
        commentBodyRequest("comment-1", { body: "Revised comment" }, '"0"'),
        keyedAttempt
      )
    );
  } finally {
    view.unmount();
    saveCommentBody.mockRestore();
    getCommentBody.mockRestore();
  }
});

test("edit Composer saves the text in the field at Save time, not the text of the last render", async () => {
  // A keystroke and the Save click can land in the same frame under load: the textarea already
  // holds the new text while React has not re-rendered with the new state. Saving the render's
  // text would PUT the unedited body and mark it "edited".
  const saveCommentBody = spyOn(api, "saveCommentBody").mockResolvedValue(undefined);
  // The edit reads the comment's body with its ETag, which Save waits for; this comment is not
  // indexed, so the save carries no block ids.
  const getCommentBody = spyOn(api, "getCommentBody").mockResolvedValue({
    answer: { blocks: [], body: "Original comment", id: "comment-1", indexed: false },
    etag: '"0"',
  });
  const queryClient = new QueryClient({
    defaultOptions: { mutations: { retry: false }, queries: { retry: false } },
  });
  const view = render(
    <QueryClientProvider client={queryClient}>
      <Composer
        edit={{ body: "Original comment", id: "comment-1" }}
        owner={{ key: "CORE-1", kind: "issue" }}
        kind="comment"
        onClose={() => {}}
      />
    </QueryClientProvider>
  );

  try {
    const save = await screen.findByRole("button", { name: "Save" });
    const comment = screen.getByLabelText<HTMLTextAreaElement>("Edit comment");
    // The browser has applied the keystroke; no change event has reached React yet.
    comment.value = "Edited comment";
    // user-event has no form for this: its click renders before the press, and that render
    // would put the last rendered body back into the field, undoing the keystroke above.
    fireEvent.click(save);

    await waitFor(() =>
      expect(saveCommentBody).toHaveBeenCalledWith(
        commentBodyRequest("comment-1", { body: "Edited comment" }, '"0"'),
        keyedAttempt
      )
    );
  } finally {
    view.unmount();
    saveCommentBody.mockRestore();
    getCommentBody.mockRestore();
  }
});

// The composer writes what the reader types into the held-send store a keystroke's wait later
// (the `keepDraft` period), and the margin's own re-send carries what that store holds. So a reader who
// goes on typing while the margin waits for its new mark to reach the server would have that text
// sent nowhere and then cleared off the screen by the send that lands. The margin asks the
// composer for its draft first; this is the row that fails without that.
test("the margin's own re-send carries what the reader typed while it waited", async () => {
  const user = userEvent.setup();
  const sent = Promise.withResolvers<void>();
  const bridge = stubDocumentBridge(specArtifact.id, {
    remarkMark: (_markId, _kind, quote, placement) => ({
      markId: "m-2",
      placement: placement ?? null,
      quote,
    }),
    whenSent: () => sent.promise,
  });
  let attempts = 0;
  const createComment = spyOn(api, "createComment").mockImplementation(async () => {
    attempts += 1;
    if (attempts === 1) throw ANCHOR_MISSING;
    return undefined as never;
  });
  const view = renderMarginCompose(bridge);

  try {
    const composer = await sendMarginComment(user, "Please revise.");
    await waitFor(() => expect(createComment).toHaveBeenCalledTimes(1));
    // The mark is written again and the margin is waiting for it; the reader is still writing.
    await user.click(within(composer).getByLabelText("Comment"));
    await user.paste(" And say which dog.");
    sent.resolve();

    await waitFor(() => expect(createComment).toHaveBeenCalledTimes(2));
    expect(createComment.mock.calls[1]?.[1].body).toBe("Please revise. And say which dog.");
  } finally {
    view.unmount();
    createComment.mockRestore();
  }
});

test("composer holds Save until every image upload settles", () => {
  // A draft nothing refuses (`draftRefusal` returned no reason) still waits on its upload.
  expect(canSubmitComposer(undefined, false, 1)).toBe(false);
  expect(canSubmitComposer(undefined, false, 0)).toBe(true);
});

test("hasUnsavedInput counts a suggestion's optional reason even with no replacement typed", () => {
  expect(hasUnsavedInput("because", "")).toBe(true);
});

test("hasUnsavedInput is false with every field blank", () => {
  expect(hasUnsavedInput("", "")).toBe(false);
  expect(hasUnsavedInput("   ", "  ")).toBe(false);
});

test("hasUnsavedInput counts typed option labels and descriptions", () => {
  expect(hasUnsavedInput("", "", [{ description: "", label: "Ship" }])).toBe(true);
  expect(hasUnsavedInput("", "", [{ description: "Explain why", label: "" }])).toBe(true);
});
