import { beforeAll, expect, jest, spyOn, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
// biome-ignore lint/style/noRestrictedImports: a drop of files, and a press on a keystroke React has not rendered, neither of which user-event has a form for
import { act, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import userEvent, { type UserEvent } from "@testing-library/user-event";
import { type ReactNode, useEffect } from "react";
import { MemoryRouter } from "react-router-dom";

import { commentThreadPage } from "../../__tests__/comment-fixture";
import { keyedAttempt } from "../../__tests__/keyed-attempt";
import { installRefusingCloses } from "../../__tests__/refusing-closes-storage";
import { userOnFakeClock } from "../../__tests__/user";
import { ApiError, api, commentBodyRequest } from "../../api/client";
import {
  type ComposerAnchor,
  type ComposerKind,
  hasUnsavedInput,
} from "../conversation/composer-model";
import { canSubmitComposer, MentionComposer } from "../conversation/MentionComposer";
import type { SaveCommentEdit } from "../conversation/send-request";
import type { RecordMarkPlacement } from "../doc/editor";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { buildIssuePath } from "../refs/page-routes";
import { EARLIER_TRY_KEPT_TEXT } from "../writes/write-words";
import { Margin } from "./Margin";
import {
  BRIDGE_BIND_WAIT_MS,
  type DocumentBridge,
  MarginProvider,
  REANCHOR_IN_PROGRESS,
  useMargin,
} from "./margin-context";
import { issue, specArtifact, stubDocumentBridge } from "./margin-fixture";
import { issueMarginCommentsKey, type MarginOwner } from "./useMarginItems";

beforeAll(async () => {
  await warmMarkdownRenderer();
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
  placement: { blockId: "b-1", prefix: "The quick brown fox ", readings: 1, suffix: "." },
  quote: "jumps over the lazy dog",
};

const CELLS_ANCHOR = {
  apart: true,
  artifact: specArtifact.id,
  mark_id: "m-1",
  quote: "yes\nno",
} as const;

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

function BindDocument({ bridge }: { bridge: DocumentBridge }): ReactNode {
  const { registerDocument } = useMargin();
  return (
    <button onClick={() => registerDocument(bridge)} type="button">
      Bind the document
    </button>
  );
}

function ComposeOnMark({
  anchor,
  kind,
}: {
  anchor: ComposerAnchor;
  kind: ComposerKind;
}): ReactNode {
  const { composeForMark } = useMargin();
  return (
    <button
      onClick={() => {
        void composeForMark({ anchor, kind }).catch(() => {});
      }}
      type="button"
    >
      Compose on the selection
    </button>
  );
}

function renderMarginCompose(
  bridge: DocumentBridge,
  kind: ComposerKind = "comment",
  bindOnPress = false,
  anchor: ComposerAnchor = MARK_ANCHOR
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
  queryClient.setQueryData(
    ["asks", issue.key, "document", issue.primary_artifact_id, "include-open"],
    []
  );
  queryClient.setQueryData(["user-state"], {});
  queryClient.setQueryData(issueMarginCommentsKey(issue.key, issue.primary_artifact_id), []);
  const reads = [
    spyOn(api, "getIssue").mockResolvedValue(issue),
    spyOn(api, "listCommentThreads").mockResolvedValue(commentThreadPage([])),
    spyOn(api, "getInbox").mockResolvedValue([]),
  ];
  const view = render(
    <MemoryRouter initialEntries={[buildIssuePath({ key: issue.key, kind: "issue" })]}>
      <QueryClientProvider client={queryClient}>
        <MarginProvider>
          {bindOnPress ? <BindDocument bridge={bridge} /> : <RegisterDocument bridge={bridge} />}
          <ComposeOnMark anchor={anchor} kind={kind} />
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

async function sendMarginComment(user: UserEvent, body: string): Promise<HTMLElement> {
  await user.click(screen.getByRole("button", { name: "Compose on the selection" }));
  const composer = await screen.findByRole("form", { name: "Comment composer" });
  await user.click(within(composer).getByLabelText("Comment"));
  await user.paste(body);
  await user.click(within(composer).getByRole("button", { name: "Send" }));
  return composer;
}

async function sendMarginAsk(user: UserEvent, question: string): Promise<HTMLElement> {
  await user.click(screen.getByRole("button", { name: "Compose on the selection" }));
  const composer = await screen.findByRole("form", { name: "Comment composer" });
  await user.click(within(composer).getByLabelText("Question"));
  await user.paste(question);
  await user.click(within(composer).getAllByRole("button", { name: "Ask" }).at(-1) as HTMLElement);
  return composer;
}

test("the margin marks the words again and sends once more, under a key of its own, when the server refuses the anchor", async () => {
  const user = userEvent.setup();
  const remarked: [string, string, string, RecordMarkPlacement | "apart" | undefined][] = [];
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
    expect(remarked).toEqual([["m-1", "comment", MARK_ANCHOR.quote, MARK_ANCHOR.placement]]);
    expect(createComment.mock.calls[0]?.[1].anchor).toEqual({
      artifact: MARK_ANCHOR.artifact,
      mark_id: "m-1",
    });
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

test("a comment on several cells whose mark is gone is not looked for by its words, and keeps its draft", async () => {
  const user = userEvent.setup();
  const placements: unknown[] = [];
  const bridge = stubDocumentBridge(specArtifact.id, {
    remarkMark(_markId, _kind, _quote, placement) {
      placements.push(placement);
      return { refused: "unplaceable" };
    },
  });
  const createComment = spyOn(api, "createComment").mockRejectedValue(ANCHOR_MISSING);
  const view = renderMarginCompose(bridge, "comment", false, CELLS_ANCHOR);

  try {
    const composer = await sendMarginComment(user, "Please revise.");
    await within(composer).findByText(/no longer where you selected it/);
    expect(placements).toEqual(["apart"]);
    expect(createComment.mock.calls.map(([, { anchor }]) => anchor)).toEqual([
      { artifact: CELLS_ANCHOR.artifact, mark_id: CELLS_ANCHOR.mark_id },
    ]);
    expect(within(composer).getByLabelText<HTMLTextAreaElement>("Comment").value).toBe(
      "Please revise."
    );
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
    await waitFor(() => expect(waiting).toBe(true));
    await act(async () => {
      await Promise.resolve();
    });
    expect(within(composer).getByText(REANCHOR_IN_PROGRESS("comment"))).toBeTruthy();
    expect(within(composer).queryByText("anchor mark is not in the document")).toBeNull();
    expect(createComment).toHaveBeenCalledTimes(1);

    sent.resolve();
    await waitFor(() => expect(createComment).toHaveBeenCalledTimes(2));
    await waitFor(() => expect(screen.queryByText(REANCHOR_IN_PROGRESS("comment"))).toBeNull());
  } finally {
    view.unmount();
    createComment.mockRestore();
  }
});

test("a re-anchor whose earlier try cannot be retired says the earlier try is kept, and sends nothing more", async () => {
  const user = userEvent.setup();
  let restore = () => {};
  const bridge = stubDocumentBridge(specArtifact.id, {
    remarkMark: (_markId, _kind, quote, placement) => ({
      markId: "m-2",
      placement: placement ?? null,
      quote,
    }),
    whenSent: async () => {
      restore = installRefusingCloses();
    },
  });
  const createComment = spyOn(api, "createComment").mockRejectedValue(ANCHOR_MISSING);
  const view = renderMarginCompose(bridge);

  try {
    const composer = await sendMarginComment(user, "Please revise.");
    await waitFor(() => expect(within(composer).getByText(EARLIER_TRY_KEPT_TEXT)).toBeTruthy());
    await act(async () => {
      await new Promise((done) => setTimeout(done, 0));
    });
    expect(within(composer).queryByText(REANCHOR_IN_PROGRESS("comment"))).toBeNull();
    expect(createComment).toHaveBeenCalledTimes(1);
    expect(within(composer).getByLabelText<HTMLTextAreaElement>("Comment").value).toBe(
      "Please revise."
    );
  } finally {
    restore();
    view.unmount();
    createComment.mockRestore();
  }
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
    await user.click(within(composer).getByRole("button", { name: "Retry" }));
    await waitFor(() => expect(createComment).toHaveBeenCalledTimes(2));
  } finally {
    view.unmount();
    createComment.mockRestore();
  }
});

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
    expect(remarked).toEqual([]);
    expect(within(composer).queryByText(/is not open/)).toBeNull();

    await user.click(screen.getByText("Bind the document"));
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
    expect(createComment.mock.calls[1]?.[1].anchor).toEqual({
      artifact: MARK_ANCHOR.artifact,
      mark_id: "m-1",
    });
    expect(remarked).toEqual([]);

    await user.click(screen.getByText("Bind the document"));
    await waitFor(() => expect(createComment).toHaveBeenCalledTimes(3));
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

test("a refusal no document binds for ends at the wait's bound, telling the reader to open that document", async () => {
  const remarked: string[] = [];
  const bridge = stubDocumentBridge(specArtifact.id, {
    remarkMark(markId) {
      remarked.push(markId);
      return { markId: "m-2", placement: null, quote: MARK_ANCHOR.quote };
    },
  });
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
      jest.advanceTimersByTime(BRIDGE_BIND_WAIT_MS);
    });
    expect(
      within(composer).getByText(
        "The document you selected the text in is not open, so there is nothing here to attach this comment to. Your draft is kept — open that document and send it again to attach it."
      )
    ).toBeTruthy();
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
  const saveCommentBody = spyOn(api, "saveCommentBody").mockResolvedValue(undefined);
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
    comment.value = "Edited comment";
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
