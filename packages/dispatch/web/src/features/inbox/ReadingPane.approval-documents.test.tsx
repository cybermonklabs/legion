import { afterEach, beforeAll, beforeEach, expect, type Mock, spyOn, test } from "bun:test";
import type { ChangeDecorations } from "@legion/proof-editor";
import type { ProseMirrorNode } from "@legion/proof-editor/display";
import { QueryClient, QueryClientProvider, useQuery } from "@tanstack/react-query";
import { act, render, screen, waitFor, within } from "@testing-library/react";
import userEvent, { type UserEvent } from "@testing-library/user-event";
import type { ReactNode } from "react";
import { MemoryRouter } from "react-router-dom";

import { disarm } from "../../__tests__/armed-press";
import { commentDeliveryFields } from "../../__tests__/comment-fixture";
import { fakeDocumentRuntime } from "../../__tests__/document-runtime";
import { afterFrameAndTasks } from "../../__tests__/frames";
import { pressWithoutConnection } from "../../__tests__/held-press";
import { waitOutTheSecondOfANewVersion } from "../../__tests__/press-places";
import { keptBeforeReload } from "../../__tests__/reloaded-write";
import { answerAskAnswers } from "../../__tests__/send-answers";
import { ApiError, answerAskRequest, api, type MyInboxRead } from "../../api/client";
import { inboxQuery } from "../../api/queries";
import type {
  Actor,
  Artifact,
  ArtifactReview,
  ArtifactVersionText,
  Ask,
  AskRead,
  DisplayTree,
  InboxRow,
  IssueDetails,
  Version,
} from "../../api/types";
import { CHANGED_BLOCK_CLASS } from "../doc/change-marks";
import type { CreateEditor, EditorHandle } from "../doc/editor";
import { DocumentRuntime } from "../doc/runtime";
import { emulateChromiumFocusFixup } from "../issue-page/chromium-focus-fixup";
import { MarginProvider } from "../margin/margin-context";
import { loadedEngine, type MarkdownEngine, warmMarkdownRenderer } from "../refs/markdown-engine";
import { KEPT_SEND_RESUME_MS } from "../writes/write-storage";
import { writesOf } from "../writes/write-store";
import { DOCUMENT_READ_FAILED } from "./ApprovalDocumentPicks";
import { AskAssignWritesProvider } from "./AssignToMe";
import { SnoozeWrites } from "./ask-snooze-fixture";
import { installInboxApiMocks, installInboxIssueAskReads, issueAsk } from "./inbox-fixture";
import { AskAnswerWritesContext, useOutstandingAnswerWrites } from "./outstanding-answers";
import { ReadingPane } from "./ReadingPane";
import { AskHandOnWritesContext, useAskHandOnWrites } from "./useAskHandOn";

const SPEC_V3 = "# Spec\n\nThe first rule waits.\n\nThe second rule waits.\n";
const SPEC_V4 = "# Spec\n\nThe first rule ships.\n\nThe second rule ships.\n";
const NOTES = "# Notes\n\nThe notes hold.\n";
const VERIFICATION_V1 = "# Verification\n\nThe check reads the log.\n";
const VERIFICATION_V2 = "# Verification\n\nThe check reads the ledger.\n";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

installInboxApiMocks();
installInboxIssueAskReads("CORE-1");

let getArtifactWithVersions: Mock<typeof api.getArtifactWithVersions>;
let getArtifactVersion: Mock<typeof api.getArtifactVersion>;
let getArtifactText: Mock<typeof api.getArtifactText>;
let getArtifactTextWithBlocks: Mock<typeof api.getArtifactTextWithBlocks>;
let getIssue: Mock<typeof api.getIssue>;
let listArtifactReviews: Mock<typeof api.listArtifactReviews>;

function engine(): MarkdownEngine {
  const ready = loadedEngine();
  if (ready === undefined) throw new Error("the markdown engine is not warm");
  return ready;
}

function treeOf(markdown: string): DisplayTree {
  const parsed = engine().parse(markdown);
  if (parsed === undefined) throw new Error(`the engine rendered nothing for "${markdown}"`);
  return parsed.toJSON() as DisplayTree;
}

function version(number: number): Version {
  return {
    authors: [{ id: "alice", kind: "user" }],
    created_at: "2026-10-02T00:00:00Z",
    named: false,
    number,
    summary: null,
  };
}

function versionText(number: number, markdown: string): ArtifactVersionText {
  return {
    authors: [{ id: "alice", kind: "user" }],
    created_at: "2026-10-02T00:00:00Z",
    markdown,
    markdown_tree: treeOf(markdown),
    named: false,
    number,
    summary: null,
  };
}

const SPEC: Artifact = {
  approval: { carries_version: null, latest_version: 4, state: "awaiting" },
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
  versions: [version(4), version(3)],
};

const NOTES_DOCUMENT: Artifact = {
  ...SPEC,
  approval: { carries_version: null, latest_version: 2, state: "awaiting" },
  id: "artifact-n",
  name: "notes.md",
  primary: false,
  ref_key: "CORE-1/notes-md",
  slug: "notes-md",
  versions: [version(2), version(1)],
};

const VERIFICATION: Artifact = {
  ...SPEC,
  approval: { carries_version: null, latest_version: 2, state: "awaiting", version: 1 },
  id: "artifact-v",
  name: "verification.md",
  primary: false,
  ref_key: "CORE-1/verification-md",
  role: "verification",
  slug: "verification-md",
  versions: [version(2), version(1)],
};

const DOCUMENTS: readonly Artifact[] = [SPEC, NOTES_DOCUMENT, VERIFICATION];

const BOB: Actor = { id: "bob", kind: "user" };

function review(
  artifactId: string,
  number: number,
  state: "approved" | "changes_requested",
  actor: Actor = BOB,
  kind = "person"
): ArtifactReview {
  return {
    actor,
    artifact_id: artifactId,
    ask_id: null,
    carries_version: null,
    content_sha256: null,
    content_sha256_source: null,
    created_at: "2026-10-01T00:00:00Z",
    id: `review-${artifactId}-${number}-${state}-${actor.id}-${kind}`,
    kind,
    reason: null,
    state,
    version: number,
  };
}

let texts: Record<string, ArtifactVersionText> = {};
let reviews: Record<string, readonly ArtifactReview[]> = {};

beforeEach(() => {
  texts = {
    "artifact-1:3": versionText(3, SPEC_V3),
    "artifact-1:4": versionText(4, SPEC_V4),
    "artifact-n:1": versionText(1, NOTES),
    "artifact-n:2": versionText(2, NOTES),
    "artifact-v:1": versionText(1, VERIFICATION_V1),
    "artifact-v:2": versionText(2, VERIFICATION_V2),
  };
  reviews = { "artifact-v": [review("artifact-v", 1, "approved")] };
  listArtifactReviews = spyOn(api, "listArtifactReviews").mockImplementation(async (id: string) => [
    ...(reviews[id] ?? []),
  ]);
  getArtifactWithVersions = spyOn(api, "getArtifactWithVersions").mockImplementation(
    async (id: string) => serveDocuments(id)
  );
  getArtifactVersion = spyOn(api, "getArtifactVersion").mockImplementation(
    async (id: string, number: number) => {
      const text = texts[`${id}:${number}`];
      if (text === undefined) throw new Error(`no version seeded for ${id} v${number}`);
      return text;
    }
  );
  getArtifactText = spyOn(api, "getArtifactText").mockResolvedValue({
    markdown: "",
    token: "",
    version: null,
    unsettled: true,
  });
  getArtifactTextWithBlocks = spyOn(api, "getArtifactTextWithBlocks").mockRejectedValue(
    new Error("no document seeded")
  );
  getIssue = spyOn(api, "getIssue").mockResolvedValue({
    closed_at: null,
  } as unknown as IssueDetails);
});

afterEach(() => {
  getArtifactWithVersions.mockRestore();
  getArtifactVersion.mockRestore();
  getArtifactText.mockRestore();
  getArtifactTextWithBlocks.mockRestore();
  getIssue.mockRestore();
  listArtifactReviews.mockRestore();
});

function paintChanges(inner: CreateEditor): CreateEditor {
  return async (root, options) => {
    const handle: EditorHandle = await inner(root, options);
    const state = handle.view.state as unknown as { doc: ProseMirrorNode | undefined };
    const writtenMarkdown = handle.setMarkdown;
    handle.setMarkdown = (markdown: string) => {
      writtenMarkdown(markdown);
      state.doc = engine().parse(markdown);
    };
    const writtenDocument = handle.setDocumentJSON;
    handle.setDocumentJSON = (tree) => {
      writtenDocument(tree);
      state.doc = engine().draw(tree as DisplayTree);
    };
    handle.setChangeDecorations = (marks: ChangeDecorations) => {
      for (const mark of marks.text) {
        if (mark.range !== undefined) continue;
        const block = globalThis.document.createElement("p");
        block.className = mark.className;
        block.textContent = `A marked block ${mark.blockIndex}`;
        root.append(block);
      }
      for (const widget of marks.widgets) {
        if (widget.offset !== undefined) continue;
        const removed = globalThis.document.createElement("div");
        removed.className = widget.className;
        removed.textContent = widget.text;
        root.append(removed);
      }
    };
    return handle;
  };
}

const EARLIER_APPROVAL = {
  at: "2026-10-01T00:00:00Z",
  by: { id: "alice", kind: "user" },
  carries_version: null,
} as const;

function specApproval(): InboxRow {
  return issueAsk({
    approval: {
      approved: { ...EARLIER_APPROVAL, version: 3 },
      artifact_id: "artifact-1",
      documents: null,
      name: "spec.md",
      requested_version: 4,
      version: 4,
    },
    approval_artifact: { name: "spec.md", primary: true, project: "CORE", slug: "spec" },
    id: "ask-spec",
    kind: "approval",
    question: "Approve spec.md at version 4?",
  });
}

function notesApproval(): InboxRow {
  return issueAsk({
    approval: {
      approved: { ...EARLIER_APPROVAL, version: 1 },
      artifact_id: "artifact-n",
      documents: null,
      name: "notes.md",
      requested_version: 2,
      version: 2,
    },
    approval_artifact: { name: "notes.md", primary: false, project: "CORE", slug: "notes-md" },
    id: "ask-notes",
    kind: "approval",
    question: "Approve notes.md at version 2?",
  });
}

function twoDocumentApproval(): InboxRow {
  return issueAsk({
    approval: {
      approved: { ...EARLIER_APPROVAL, version: 3 },
      artifact_id: "artifact-1",
      documents: [
        { artifact_id: "artifact-1", name: "spec.md", requested_version: 4, version: 4 },
        { artifact_id: "artifact-v", name: "verification.md", requested_version: 1, version: 2 },
      ],
      name: "spec.md",
      requested_version: 4,
      version: 4,
    },
    approval_artifact: { name: "spec.md", primary: true, project: "CORE", slug: "spec" },
    id: "ask-both",
    kind: "approval",
    question: "Approve spec.md (version 4) and verification.md (version 1)?",
  });
}

function AnswerWrites({ children }: { children: ReactNode }): ReactNode {
  const writes = useOutstandingAnswerWrites();
  return <AskAnswerWritesContext value={writes}>{children}</AskAnswerWritesContext>;
}

function HandOnWrites({ children }: { children: ReactNode }): ReactNode {
  const writes = useAskHandOnWrites();
  return <AskHandOnWritesContext value={writes}>{children}</AskHandOnWritesContext>;
}

function Pane({ ask }: { readonly ask: InboxRow }): ReactNode {
  return <ReadingPane onAnswered={() => {}} row={{ ask, kind: "ask" }} viewer="alice" />;
}

function PaneOfTheList({ ask }: { readonly ask: InboxRow }): ReactNode {
  const { data } = useQuery({ ...inboxQuery(), initialData: [ask] });
  return <Pane ask={data.find(({ id }) => id === ask.id) ?? ask} />;
}

function PaneInMain({ ask }: { readonly ask: InboxRow }): ReactNode {
  return (
    <main>
      <Pane ask={ask} />
    </main>
  );
}

function renderApproval(
  ask: InboxRow,
  fake = fakeDocumentRuntime({ text: "The live document" }),
  Shown = Pane
) {
  const runtime = { ...fake.runtime, createEditor: paintChanges(fake.runtime.createEditor) };
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
  });
  client.setQueryData(["whoami"], { event_head: "0", kind: "user", login: "alice" });
  const tree = (row: InboxRow) => (
    <MemoryRouter>
      <QueryClientProvider client={client}>
        <DocumentRuntime.Provider value={runtime}>
          <MarginProvider>
            <AnswerWrites>
              <HandOnWrites>
                <SnoozeWrites>
                  <AskAssignWritesProvider>
                    <Shown ask={row} />
                  </AskAssignWritesProvider>
                </SnoozeWrites>
              </HandOnWrites>
            </AnswerWrites>
          </MarginProvider>
        </DocumentRuntime.Provider>
      </QueryClientProvider>
    </MemoryRouter>
  );
  const view = render(tree(ask));
  return { client, rerender: (row: InboxRow) => view.rerender(tree(row)), view };
}

function markingLine(): HTMLElement {
  const line = screen
    .getByTestId("inbox-pane")
    .querySelector<HTMLElement>("[data-approval-marking]");
  if (line === null) throw new Error("the card draws no marking line");
  return line;
}

function nextChangeOnLine(): HTMLElement | null {
  return within(markingLine()).queryByRole("button", { name: "Next change" });
}

test("the marking line keeps Next change's room from its first drawing, until the marks are drawn", async () => {
  const fake = fakeDocumentRuntime({ text: "The live document" });
  const releaseBuild = fake.holdBuilds();
  const { view } = renderApproval(specApproval(), fake);

  try {
    await waitFor(() => expect(fake.editors).toHaveLength(1));
    await waitFor(() =>
      expect(markingLine().textContent).toContain("spec.md v4: 2 changes since v3")
    );
    const room = markingLine().querySelector('[data-strip-size="Next change"]')?.parentElement;
    expect(nextChangeOnLine()).toBeNull();
    expect(room).toBeInstanceOf(HTMLElement);
    expect(markingLine()).toHaveClass("min-h-9", "touch-floor:min-h-11");
    expect(markingLine()).not.toHaveAttribute("data-pane-stuck-line");

    await act(async () => releaseBuild());

    await waitFor(() => expect(nextChangeOnLine()).not.toBeNull());
    expect(room).toContainElement(nextChangeOnLine());
    expect(markingLine()).toHaveClass("min-h-9", "touch-floor:min-h-11");
    expect(markingLine()).toHaveAttribute("data-pane-stuck-line");
  } finally {
    releaseBuild();
    view.unmount();
  }
});

test("stepping from an approval with changes to one with none moves the count and takes Next change away", async () => {
  const { rerender, view } = renderApproval(specApproval());

  try {
    expect(await screen.findByLabelText("Document version 4")).toBeInTheDocument();
    await waitFor(() =>
      expect(markingLine().textContent).toContain("spec.md v4: 2 changes since v3")
    );
    await waitFor(() => expect(nextChangeOnLine()).not.toBeNull());

    rerender(notesApproval());

    expect(await screen.findByLabelText("Document version 2")).toBeInTheDocument();
    await waitFor(() =>
      expect(markingLine().textContent).toContain("notes.md v2: 0 changes since v1")
    );
    expect(nextChangeOnLine()).toBeNull();
  } finally {
    view.unmount();
  }
});

test("stepping from an approval with no change to one with changes counts them and offers Next change", async () => {
  const { rerender, view } = renderApproval(notesApproval());

  try {
    expect(await screen.findByLabelText("Document version 2")).toBeInTheDocument();
    await waitFor(() =>
      expect(markingLine().textContent).toContain("notes.md v2: 0 changes since v1")
    );
    expect(nextChangeOnLine()).toBeNull();

    rerender(specApproval());

    expect(await screen.findByLabelText("Document version 4")).toBeInTheDocument();
    await waitFor(() =>
      expect(markingLine().textContent).toContain("spec.md v4: 2 changes since v3")
    );
    await waitFor(() => expect(nextChangeOnLine()).not.toBeNull());
  } finally {
    view.unmount();
  }
});

function seededText(id: string, number: number): ArtifactVersionText {
  const text = texts[`${id}:${number}`];
  if (text === undefined) throw new Error(`no version seeded for ${id} v${number}`);
  return text;
}

test("a version that only adds a block counts it as a change and offers Next change", async () => {
  texts["artifact-1:3"] = versionText(3, "# Spec\n\nThe first rule ships.\n");
  texts["artifact-1:4"] = versionText(
    4,
    "# Spec\n\nThe first rule ships.\n\nA new rule ships with it.\n"
  );
  const { view } = renderApproval(specApproval());

  try {
    expect(await screen.findByLabelText("Document version 4")).toBeInTheDocument();
    await waitFor(() =>
      expect(markingLine().textContent).toContain("spec.md v4: 1 change since v3")
    );
    await waitFor(() => expect(nextChangeOnLine()).not.toBeNull());
  } finally {
    view.unmount();
  }
});

test("a version that only removes a block counts it as a change and offers Next change", async () => {
  texts["artifact-1:3"] = versionText(3, "# Spec\n\nThe first rule ships.\n\nAn old rule.\n");
  texts["artifact-1:4"] = versionText(4, "# Spec\n\nThe first rule ships.\n");
  const { view } = renderApproval(specApproval());

  try {
    expect(await screen.findByLabelText("Document version 4")).toBeInTheDocument();
    await waitFor(() =>
      expect(markingLine().textContent).toContain("spec.md v4: 1 change since v3")
    );
    await waitFor(() => expect(nextChangeOnLine()).not.toBeNull());
  } finally {
    view.unmount();
  }
});

test("an approved version that held no text marks every block of the version and offers Next change", async () => {
  texts["artifact-1:3"] = versionText(3, "");
  const { view } = renderApproval(specApproval());

  try {
    expect(await screen.findByLabelText("Document version 4")).toBeInTheDocument();
    await waitFor(() =>
      expect(markingLine().textContent).toContain("spec.md v4: 3 changes since v3")
    );
    await waitFor(() =>
      expect(
        screen.getByTestId("inbox-pane").querySelectorAll(`.${CHANGED_BLOCK_CLASS}`)
      ).toHaveLength(3)
    );
    await waitFor(() => expect(nextChangeOnLine()).not.toBeNull());
  } finally {
    view.unmount();
  }
});

test("while the version is still being read, the line says it reads the changes and counts none", async () => {
  const latest = Promise.withResolvers<ArtifactVersionText>();
  getArtifactVersion.mockImplementation(async (id: string, number: number) =>
    id === "artifact-1" && number === 4 ? latest.promise : seededText(id, number)
  );
  const { view } = renderApproval(specApproval());

  try {
    await waitFor(() =>
      expect(markingLine().textContent).toContain("spec.md v4: reading the changes since v3")
    );
    expect(markingLine().textContent).not.toMatch(/\d+ changes? since/);
    expect(nextChangeOnLine()).toBeNull();

    latest.resolve(seededText("artifact-1", 4));

    expect(await screen.findByLabelText("Document version 4")).toBeInTheDocument();
    await waitFor(() =>
      expect(markingLine().textContent).toContain("spec.md v4: 2 changes since v3")
    );
    await waitFor(() => expect(nextChangeOnLine()).not.toBeNull());
  } finally {
    view.unmount();
  }
});

test("a read of the approved version that failed says the changes could not be read, with no count", async () => {
  getArtifactVersion.mockImplementation(async (id: string, number: number) => {
    if (id === "artifact-1" && number === 3) throw new Error("the approved version is unread");
    return seededText(id, number);
  });
  const { view } = renderApproval(specApproval());

  try {
    expect(await screen.findByLabelText("Document version 4")).toBeInTheDocument();
    await waitFor(() =>
      expect(markingLine().textContent).toContain("spec.md v4: could not read the changes since v3")
    );
    expect(markingLine().textContent).not.toMatch(/\d+ changes? since/);
    expect(nextChangeOnLine()).toBeNull();
  } finally {
    view.unmount();
  }
});

function readFailure(words = DOCUMENT_READ_FAILED): HTMLElement {
  const failure = screen.getByText(words).closest<HTMLElement>('[role="alert"]');
  if (failure === null) throw new Error("the card draws no read failure");
  return failure;
}

function serveDocuments(id: string): Artifact {
  const found = DOCUMENTS.find((artifact) => artifact.id === id);
  if (found === undefined) throw new Error(`no document seeded for ${id}`);
  return found;
}

test("a read of the version that failed says so with Retry and counts no change, and Retry draws the version", async () => {
  const user = userEvent.setup();
  let refusing = true;
  getArtifactVersion.mockImplementation(async (id: string, number: number) => {
    if (refusing && id === "artifact-1" && number === 4) throw new Error("the version is unread");
    return seededText(id, number);
  });
  const { view } = renderApproval(specApproval());

  try {
    expect(await screen.findByText(DOCUMENT_READ_FAILED)).toBeInTheDocument();
    expect(screen.queryByLabelText("Document version 4")).toBeNull();
    expect(screen.getByTestId("inbox-pane").textContent).not.toMatch(/\d+ changes? since/);

    refusing = false;
    await user.click(within(readFailure()).getByRole("button", { name: "Retry" }));

    expect(await screen.findByLabelText("Document version 4")).toBeInTheDocument();
    await waitFor(() =>
      expect(markingLine().textContent).toContain("spec.md v4: 2 changes since v3")
    );
    expect(screen.queryByText(DOCUMENT_READ_FAILED)).toBeNull();
  } finally {
    view.unmount();
  }
});

test("a read of the request's document that failed says so with Retry, and Retry draws the document", async () => {
  const user = userEvent.setup();
  let refusing = true;
  getArtifactWithVersions.mockImplementation(async (id: string) => {
    if (refusing) throw new Error("the document is unread");
    return serveDocuments(id);
  });
  const { view } = renderApproval(specApproval());

  try {
    expect(await screen.findByText("Could not open spec.md.")).toBeInTheDocument();
    expect(screen.queryByLabelText("Document version 4")).toBeNull();

    refusing = false;
    await user.click(
      within(readFailure("Could not open spec.md.")).getByRole("button", { name: "Retry" })
    );

    expect(await screen.findByLabelText("Document version 4")).toBeInTheDocument();
    await waitFor(() =>
      expect(markingLine().textContent).toContain("spec.md v4: 2 changes since v3")
    );
    expect(screen.queryByText("Could not open spec.md.")).toBeNull();
  } finally {
    view.unmount();
  }
});

for (const [read, key, refuse] of [
  [
    "the request's document",
    ["artifact", "artifact-1"],
    () => getArtifactWithVersions.mockRejectedValue(new Error("the document is unread")),
  ],
  [
    "the drawn version",
    ["artifact", "artifact-1", "version", 4],
    () => getArtifactVersion.mockRejectedValue(new Error("the version is unread")),
  ],
] as const) {
  test(`a read of ${read} that fails once the document is drawn keeps the document, its tabs and its change line, and says nothing`, async () => {
    const { client, view } = renderApproval(twoDocumentApproval());

    try {
      expect(await screen.findByLabelText("Document version 4")).toBeInTheDocument();
      await waitFor(() =>
        expect(markingLine().textContent).toContain("spec.md v4: 2 changes since v3")
      );

      refuse();
      await act(() => client.refetchQueries({ exact: true, queryKey: [...key] }));

      expect(client.getQueryState([...key])?.status).toBe("error");
      expect(screen.queryByText("Could not open spec.md.")).toBeNull();
      expect(screen.queryByText(DOCUMENT_READ_FAILED)).toBeNull();
      expect(screen.queryByRole("button", { name: "Retry" })).toBeNull();
      expect(screen.getByLabelText("Document version 4")).toBeInTheDocument();
      expect(tabs().map((tab) => tab.textContent)).toEqual(["spec.md v4", "verification.md v2"]);
      expect(markingLine().textContent).toContain("spec.md v4: 2 changes since v3");
    } finally {
      view.unmount();
    }
  });
}

const REFUSED = new ApiError(403, { code: "FORBIDDEN", error: "Not a reader." });

for (const [read, key, refuse, restore, words] of [
  [
    "the request's document",
    ["artifact", "artifact-1"],
    () => getArtifactWithVersions.mockRejectedValue(REFUSED),
    () => getArtifactWithVersions.mockImplementation(async (id: string) => serveDocuments(id)),
    "Could not open spec.md.",
  ],
  [
    "the drawn version",
    ["artifact", "artifact-1", "version", 4],
    () => getArtifactVersion.mockRejectedValue(REFUSED),
    () =>
      getArtifactVersion.mockImplementation(async (id: string, number: number) =>
        seededText(id, number)
      ),
    DOCUMENT_READ_FAILED,
  ],
] as const) {
  test(`a later read of ${read} that Dispatch refuses says so over the drawn document with no Retry, and the line goes with the next read`, async () => {
    const { client, view } = renderApproval(twoDocumentApproval());

    try {
      expect(await screen.findByLabelText("Document version 4")).toBeInTheDocument();
      await waitFor(() =>
        expect(markingLine().textContent).toContain("spec.md v4: 2 changes since v3")
      );

      refuse();
      await act(() => client.refetchQueries({ exact: true, queryKey: [...key] }));

      expect(await screen.findByText(words)).toBeInTheDocument();
      expect(screen.getByLabelText("Document version 4")).toBeInTheDocument();
      expect(within(readFailure(words)).queryByRole("button", { name: "Retry" })).toBeNull();

      restore();
      await act(() => client.refetchQueries({ exact: true, queryKey: [...key] }));

      await waitFor(() => expect(screen.queryByText(words)).toBeNull());
      expect(screen.getByLabelText("Document version 4")).toBeInTheDocument();
    } finally {
      view.unmount();
    }
  });
}

function tabs(): HTMLElement[] {
  return within(screen.getByRole("tablist", { name: "Document shown" })).getAllByRole("tab");
}

test("a request over two documents draws a tab for each, and a tab press draws the other document", async () => {
  const user = userEvent.setup();
  const { view } = renderApproval(twoDocumentApproval());

  try {
    expect(await screen.findByLabelText("Document version 4")).toBeInTheDocument();
    expect(tabs().map((tab) => tab.textContent)).toEqual(["spec.md v4", "verification.md v2"]);
    expect(tabs().map((tab) => tab.getAttribute("aria-selected"))).toEqual(["true", "false"]);
    await waitFor(() =>
      expect(markingLine().textContent).toContain("spec.md v4: 2 changes since v3")
    );

    await user.click(screen.getByRole("tab", { name: "verification.md v2" }));

    expect(await screen.findByLabelText("Document version 2")).toBeInTheDocument();
    expect(screen.queryByLabelText("Document version 4")).toBeNull();
    expect(tabs().map((tab) => tab.getAttribute("aria-selected"))).toEqual(["false", "true"]);
    await waitFor(() =>
      expect(markingLine().textContent).toContain("verification.md v2: 1 change since v1")
    );
  } finally {
    view.unmount();
  }
});

test("the version picker lists every version of the shown document, and picking an older one draws it", async () => {
  const user = userEvent.setup();
  const { view } = renderApproval(twoDocumentApproval());

  try {
    expect(await screen.findByLabelText("Document version 4")).toBeInTheDocument();
    const picker = screen.getByRole("combobox", { name: "Version 4" });
    expect(picker).toHaveAttribute("data-approval-version", "");
    expect(
      within(picker)
        .getAllByRole("option")
        .map((option) => option.textContent)
    ).toEqual(["Version 4", "Version 3"]);

    await user.selectOptions(picker, "3");

    expect(await screen.findByLabelText("Document version 3")).toBeInTheDocument();
    expect(screen.queryByLabelText("Document version 4")).toBeNull();
    expect(screen.getByRole("combobox", { name: "Version 3" })).toBeInTheDocument();

    await user.click(screen.getByRole("tab", { name: "verification.md v2" }));

    expect(await screen.findByLabelText("Document version 2")).toBeInTheDocument();
    expect(
      within(screen.getByRole("combobox", { name: "Version 2" }))
        .getAllByRole("option")
        .map((option) => option.textContent)
    ).toEqual(["Version 2", "Version 1"]);
  } finally {
    view.unmount();
  }
});

test("the change count and Next change follow the document and version the reader chose", async () => {
  const user = userEvent.setup();
  const { view } = renderApproval(twoDocumentApproval());

  try {
    expect(await screen.findByLabelText("Document version 4")).toBeInTheDocument();
    await waitFor(() =>
      expect(markingLine().textContent).toContain("spec.md v4: 2 changes since v3")
    );
    await waitFor(() => expect(nextChangeOnLine()).not.toBeNull());

    await user.click(screen.getByRole("tab", { name: "verification.md v2" }));
    expect(await screen.findByLabelText("Document version 2")).toBeInTheDocument();
    await waitFor(() =>
      expect(markingLine().textContent).toContain("verification.md v2: 1 change since v1")
    );
    await waitFor(() => expect(nextChangeOnLine()).not.toBeNull());

    await user.click(screen.getByRole("tab", { name: "spec.md v4" }));
    expect(await screen.findByLabelText("Document version 4")).toBeInTheDocument();
    await user.selectOptions(screen.getByRole("combobox", { name: "Version 4" }), "3");

    expect(await screen.findByLabelText("Document version 3")).toBeInTheDocument();
    await waitFor(() =>
      expect(markingLine().textContent).toContain("spec.md v3: 0 changes since v3")
    );
    expect(nextChangeOnLine()).toBeNull();
  } finally {
    view.unmount();
  }
});

test("a version older than the approved one counts its differences from the approved version, not changes since it", async () => {
  const user = userEvent.setup();
  texts["artifact-1:2"] = versionText(
    2,
    "# Spec\n\nThe first rule drafts.\n\nThe second rule drafts.\n"
  );
  getArtifactWithVersions.mockImplementation(async (id: string) =>
    id === SPEC.id
      ? { ...SPEC, versions: [version(4), version(3), version(2)] }
      : serveDocuments(id)
  );
  const { view } = renderApproval(specApproval());

  try {
    expect(await screen.findByLabelText("Document version 4")).toBeInTheDocument();
    await user.selectOptions(screen.getByRole("combobox", { name: "Version 4" }), "2");

    expect(await screen.findByLabelText("Document version 2")).toBeInTheDocument();
    await waitFor(() =>
      expect(markingLine().textContent).toContain(
        "spec.md v2: 2 differences from v3, which alice approved"
      )
    );
    expect(markingLine().textContent).not.toContain("since");
  } finally {
    view.unmount();
  }
});

function serveVerification(approval: NonNullable<Artifact["approval"]>): void {
  getArtifactWithVersions.mockImplementation(async (id: string) =>
    id === VERIFICATION.id ? { ...VERIFICATION, approval } : serveDocuments(id)
  );
}

async function openVerification(user: UserEvent): Promise<void> {
  expect(await screen.findByLabelText("Document version 4")).toBeInTheDocument();
  await user.click(screen.getByRole("tab", { name: "verification.md v2" }));
  expect(await screen.findByLabelText("Document version 2")).toBeInTheDocument();
}

const VERIFICATION_SINCE_V1 = "verification.md v2: 1 change since v1, which bob approved";

for (const state of ["awaiting", "stale"] as const) {
  test(`a second document approved at an earlier version and now ${state} counts the changes since that version, and names who approved it`, async () => {
    const user = userEvent.setup();
    serveVerification({ carries_version: null, latest_version: 2, state, version: 1 });
    const { view } = renderApproval(twoDocumentApproval());

    try {
      await openVerification(user);
      await waitFor(() => expect(markingLine().textContent).toContain(VERIFICATION_SINCE_V1));
      await waitFor(() => expect(nextChangeOnLine()).not.toBeNull());
    } finally {
      view.unmount();
    }
  });
}

test("a request for changes after an approval leaves the approved version as the one a second document's changes count from", async () => {
  const user = userEvent.setup();
  reviews["artifact-v"] = [
    review("artifact-v", 2, "changes_requested", { id: "carol", kind: "user" }),
    review("artifact-v", 1, "approved"),
  ];
  serveVerification({ carries_version: null, latest_version: 2, state: "awaiting", version: 2 });
  const { view } = renderApproval(twoDocumentApproval());

  try {
    await openVerification(user);
    await waitFor(() => expect(markingLine().textContent).toContain(VERIFICATION_SINCE_V1));
  } finally {
    view.unmount();
  }
});

test("an approval by a plan review is not the version a second document's changes count from", async () => {
  const user = userEvent.setup();
  reviews["artifact-v"] = [
    review("artifact-v", 2, "approved", { id: "planner", kind: "session" }, "plan_review"),
    review("artifact-v", 1, "approved"),
  ];
  serveVerification({
    carries_version: null,
    kind: "plan_review",
    latest_version: 2,
    state: "approved",
    version: 2,
  });
  const { view } = renderApproval(twoDocumentApproval());

  try {
    await openVerification(user);
    await waitFor(() => expect(markingLine().textContent).toContain(VERIFICATION_SINCE_V1));
  } finally {
    view.unmount();
  }
});

test("a pick of a second document is drawn only once its reviews are read, and the drawn one stands until then", async () => {
  const user = userEvent.setup();
  const held = Promise.withResolvers<void>();
  listArtifactReviews.mockImplementation(async (id: string) => {
    if (id === "artifact-v") await held.promise;
    return [...(reviews[id] ?? [])];
  });
  const { view } = renderApproval(twoDocumentApproval());

  try {
    expect(await screen.findByLabelText("Document version 4")).toBeInTheDocument();
    await waitFor(() =>
      expect(markingLine().textContent).toContain("spec.md v4: 2 changes since v3")
    );

    await user.click(screen.getByRole("tab", { name: "verification.md v2" }));
    await waitFor(() => expect(listArtifactReviews).toHaveBeenCalledWith("artifact-v"));
    await waitFor(() => expect(getArtifactVersion).toHaveBeenCalledWith("artifact-v", 2));

    expect(screen.getByRole("status", { name: "Opening verification.md" })).toBeInTheDocument();
    expectDrawnStands("spec.md v4: 2 changes since v3", ["true", "false"]);
    expect(screen.queryByLabelText("Document version 2")).toBeNull();

    await act(async () => held.resolve());

    expect(await screen.findByLabelText("Document version 2")).toBeInTheDocument();
    expect(markingLine().textContent).toContain(VERIFICATION_SINCE_V1);
  } finally {
    view.unmount();
  }
});

test("a read of a second document's reviews that failed draws the document, says which version was approved could not be read, and Retry reads it", async () => {
  const user = userEvent.setup();
  let refusing = true;
  listArtifactReviews.mockImplementation(async (id: string) => {
    if (refusing) throw new Error("the reviews are unread");
    return [...(reviews[id] ?? [])];
  });
  const { view } = renderApproval(twoDocumentApproval());

  try {
    await openVerification(user);
    await waitFor(() =>
      expect(markingLine().textContent).toContain(
        "verification.md v2: could not read which version was approved"
      )
    );
    expect(markingLine().textContent).not.toMatch(/\d+ changes? since/);
    expect(nextChangeOnLine()).toBeNull();

    refusing = false;
    await user.click(within(markingLine()).getByRole("button", { name: "Retry" }));

    await waitFor(() => expect(markingLine().textContent).toContain(VERIFICATION_SINCE_V1));
    expect(screen.getByLabelText("Document version 2")).toBeInTheDocument();
  } finally {
    view.unmount();
  }
});

async function openHeadReviews(user: UserEvent): Promise<HTMLElement> {
  const more = screen
    .getByTestId("inbox-pane")
    .querySelector<HTMLElement>("[data-ask-card-head] [data-ask-more]");
  if (more === null) throw new Error("the card head has no More");
  await user.click(more);
  await user.click(await screen.findByRole("menuitem", { name: "Reviews" }));
  return screen.findByRole("dialog", { name: "Reviews" });
}

test("Reviews in the head's More opens the reviews of the document shown, not those of the request's first", async () => {
  const user = userEvent.setup();
  const { view } = renderApproval(twoDocumentApproval());

  try {
    expect(await screen.findByLabelText("Document version 4")).toBeInTheDocument();
    const specReviews = await openHeadReviews(user);
    await waitFor(() => expect(specReviews).toHaveTextContent("No reviews yet."));
    await user.click(within(specReviews).getByRole("button", { name: "Close" }));

    await user.click(screen.getByRole("tab", { name: "verification.md v2" }));
    expect(await screen.findByLabelText("Document version 2")).toBeInTheDocument();
    const verificationReviews = await openHeadReviews(user);
    await waitFor(() => expect(verificationReviews).toHaveTextContent("approved v1"));
    expect(verificationReviews).not.toHaveTextContent("No reviews yet.");
  } finally {
    view.unmount();
  }
});

function unmarkedSpecApproval(): InboxRow {
  return issueAsk({
    approval: {
      artifact_id: "artifact-1",
      documents: null,
      name: "spec.md",
      requested_version: 4,
      version: 4,
    },
    approval_artifact: { name: "spec.md", primary: true, project: "CORE", slug: "spec" },
    id: "ask-unmarked",
    kind: "approval",
    question: "Approve spec.md at version 4?",
  });
}

function selectedTabs(): (string | null)[] {
  const list = screen.queryByRole("tablist", { name: "Document shown" });
  return list === null
    ? []
    : within(list)
        .getAllByRole("tab")
        .map((tab) => tab.getAttribute("aria-selected"));
}

const PICKS = [
  {
    drawnLine: "spec.md v4: 2 changes since v3",
    drawnTabs: ["true", "false"],
    lands: "Document version 2",
    opening: "Opening verification.md",
    pick: "another document's tab",
    picked: ["artifact-v", 2],
    press: (user: UserEvent) => user.click(screen.getByRole("tab", { name: "verification.md v2" })),
    row: twoDocumentApproval,
  },
  {
    drawnLine: "No change is marked: no earlier version of spec.md was approved",
    drawnTabs: [],
    lands: "Document version 3",
    opening: "Opening spec.md",
    pick: "an older version",
    picked: ["artifact-1", 3],
    press: (user: UserEvent) =>
      user.selectOptions(screen.getByRole("combobox", { name: "Version 4" }), "3"),
    row: unmarkedSpecApproval,
  },
] as const;

function expectDrawnStands(drawnLine: string, drawnTabs: readonly string[]): void {
  expect(screen.getByLabelText("Document version 4")).toBeInTheDocument();
  expect(screen.getByRole("combobox", { name: "Version 4" })).toBeInTheDocument();
  expect(selectedTabs()).toEqual([...drawnTabs]);
  expect(markingLine().textContent).toContain(drawnLine);
}

for (const { drawnLine, drawnTabs, lands, opening, pick, picked, press, row } of PICKS) {
  test(`a pick of ${pick} still being read keeps the drawn document, its picks and its change line, and says what it opens`, async () => {
    const user = userEvent.setup();
    const held = Promise.withResolvers<void>();
    getArtifactVersion.mockImplementation(async (id: string, number: number) => {
      if (id === picked[0] && number === picked[1]) await held.promise;
      return seededText(id, number);
    });
    const { view } = renderApproval(row());

    try {
      expect(await screen.findByLabelText("Document version 4")).toBeInTheDocument();
      await waitFor(() => expect(markingLine().textContent).toContain(drawnLine));

      await press(user);

      expect(await screen.findByRole("status", { name: opening })).toBeInTheDocument();
      expectDrawnStands(drawnLine, drawnTabs);

      await act(async () => held.resolve());

      expect(await screen.findByLabelText(lands)).toBeInTheDocument();
      expect(screen.queryByLabelText("Document version 4")).toBeNull();
      expect(screen.queryByRole("status", { name: opening })).toBeNull();
    } finally {
      view.unmount();
    }
  });

  test(`a pick of ${pick} whose read fails keeps the drawn document, its picks and its change line under the failure, and Retry reads the picked one`, async () => {
    const user = userEvent.setup();
    let refusing = true;
    getArtifactVersion.mockImplementation(async (id: string, number: number) => {
      if (refusing && id === picked[0] && number === picked[1]) {
        throw new Error("the version is unread");
      }
      return seededText(id, number);
    });
    const { view } = renderApproval(row());

    try {
      expect(await screen.findByLabelText("Document version 4")).toBeInTheDocument();
      await waitFor(() => expect(markingLine().textContent).toContain(drawnLine));

      await press(user);

      expect(await screen.findByText(DOCUMENT_READ_FAILED)).toBeInTheDocument();
      expectDrawnStands(drawnLine, drawnTabs);
      expect(screen.queryByRole("status", { name: opening })).toBeNull();

      refusing = false;
      getArtifactVersion.mockClear();
      await user.click(within(readFailure()).getByRole("button", { name: "Retry" }));

      expect(await screen.findByLabelText(lands)).toBeInTheDocument();
      expect(getArtifactVersion).toHaveBeenCalledWith(picked[0], picked[1]);
      expect(screen.queryByLabelText("Document version 4")).toBeNull();
      expect(screen.queryByText(DOCUMENT_READ_FAILED)).toBeNull();
    } finally {
      view.unmount();
    }
  });
}

const CLOSED_APPROVALS: readonly (readonly [string, Partial<InboxRow>])[] = [
  [
    "answered",
    {
      answer: { at: "2026-10-08T01:00:00Z", selected: ["Approve"], text: null, user: "alice" },
      state: "answered",
    },
  ],
  [
    "withdrawn",
    {
      answer: null,
      resolution: {
        actor: { id: "session-1", kind: "session" },
        at: "2026-10-08T03:00:00Z",
        kind: "withdrawn",
        reason: "Settled elsewhere.",
      },
      state: "resolved",
    },
  ],
];

test("a pick of a version that holds a file, not text, says it could not open and keeps the drawn document", async () => {
  const user = userEvent.setup();
  getArtifactVersion.mockImplementation(async (id: string, number: number) =>
    number === 3
      ? { blob: new Blob(["%PDF"]), mime: "application/pdf", version: 3 }
      : seededText(id, number)
  );
  const { view } = renderApproval(unmarkedSpecApproval());

  try {
    expect(await screen.findByLabelText("Document version 4")).toBeInTheDocument();
    await user.selectOptions(screen.getByRole("combobox", { name: "Version 4" }), "3");

    expect(await screen.findByText(DOCUMENT_READ_FAILED)).toBeInTheDocument();
    expect(screen.getByLabelText("Document version 4")).toBeInTheDocument();
    expect(screen.queryByRole("status", { name: "Opening spec.md" })).toBeNull();

    getArtifactVersion.mockImplementation(async (id: string, number: number) =>
      seededText(id, number)
    );
    await user.click(within(readFailure()).getByRole("button", { name: "Retry" }));
    expect(await screen.findByLabelText("Document version 3")).toBeInTheDocument();
  } finally {
    view.unmount();
  }
});

test("a pick of a version that holds a file, not text, retried without a connection, hands the focus on once the text lands", async () => {
  const user = userEvent.setup();
  let file = true;
  getArtifactVersion.mockImplementation(async (id: string, number: number) =>
    number === 3 && file
      ? { blob: new Blob(["%PDF"]), mime: "application/pdf", version: 3 }
      : seededText(id, number)
  );
  const stopFocusFixup = emulateChromiumFocusFixup();
  const { view } = renderApproval(unmarkedSpecApproval(), undefined, PaneInMain);

  try {
    expect(await screen.findByLabelText("Document version 4")).toBeInTheDocument();
    await user.selectOptions(screen.getByRole("combobox", { name: "Version 4" }), "3");
    expect(await screen.findByText(DOCUMENT_READ_FAILED)).toBeInTheDocument();

    file = false;
    const retry = within(readFailure()).getByRole("button", { name: "Retry" });
    await pressWithoutConnection(user, retry, "Retry");
    expect(await screen.findByLabelText("Document version 3")).toBeInTheDocument();
    expect(screen.queryByText(DOCUMENT_READ_FAILED)).toBeNull();
    await afterFrameAndTasks();
    expect(document.activeElement).not.toBe(document.body);
    expect(view.container.querySelector("main")?.contains(document.activeElement)).toBe(true);
  } finally {
    disarm();
    view.unmount();
    stopFocusFixup();
  }
});

test("pressing the drawn document's tab while another is still being read keeps the drawn one", async () => {
  const user = userEvent.setup();
  const held = Promise.withResolvers<void>();
  getArtifactVersion.mockImplementation(async (id: string, number: number) => {
    if (id === "artifact-v" && number === 2) await held.promise;
    return seededText(id, number);
  });
  const { view } = renderApproval(twoDocumentApproval());

  try {
    expect(await screen.findByLabelText("Document version 4")).toBeInTheDocument();
    await waitFor(() => expect(markingLine().textContent).toContain("2 changes since v3"));
    await user.click(screen.getByRole("tab", { name: "verification.md v2" }));
    expect(
      await screen.findByRole("status", { name: "Opening verification.md" })
    ).toBeInTheDocument();

    await user.click(screen.getByRole("tab", { name: "spec.md v4" }));
    expect(screen.queryByRole("status", { name: "Opening verification.md" })).toBeNull();
    await act(async () => held.resolve());

    expectDrawnStands("2 changes since v3", ["true", "false"]);
    expect(screen.queryByLabelText("Document version 2")).toBeNull();
  } finally {
    view.unmount();
  }
});

test("pressing the shown document's tab keeps the version the reader picked", async () => {
  const user = userEvent.setup();
  const { view } = renderApproval(twoDocumentApproval());

  try {
    expect(await screen.findByLabelText("Document version 4")).toBeInTheDocument();
    await user.selectOptions(screen.getByRole("combobox", { name: "Version 4" }), "3");
    expect(await screen.findByLabelText("Document version 3")).toBeInTheDocument();

    expect(tabs().map((tab) => tab.textContent)).toEqual(["spec.md v3", "verification.md v2"]);
    await user.click(screen.getByRole("tab", { name: "spec.md v3" }));

    expect(screen.getByLabelText("Document version 3")).toBeInTheDocument();
    expect(screen.getByRole("combobox", { name: "Version 3" })).toBeInTheDocument();
  } finally {
    view.unmount();
  }
});

function requestAt(row: InboxRow, at: number, editedAt = MOVED_AT): InboxRow {
  const approval = row.approval;
  if (approval === undefined || approval === null) throw new Error("the row is no approval");
  const moved = { requested_version: at, version: at };
  return {
    ...row,
    approval: {
      ...approval,
      ...moved,
      documents:
        approval.documents?.map((document) =>
          document.artifact_id === approval.artifact_id ? { ...document, ...moved } : document
        ) ?? null,
    },
    edited_at: editedAt,
  };
}

const MOVED_AT = "2026-10-09T00:00:00Z";

async function moveSpecTo5(
  client: QueryClient,
  rerender: (row: InboxRow) => void,
  row: InboxRow
): Promise<void> {
  texts["artifact-1:5"] = versionText(5, SPEC_V4);
  getArtifactWithVersions.mockImplementation(async (id: string) =>
    id === SPEC.id
      ? { ...SPEC, versions: [version(5), version(4), version(3)] }
      : serveDocuments(id)
  );
  rerender(requestAt(row, 5));
  await act(() => client.refetchQueries({ exact: true, queryKey: ["artifact", SPEC.id] }));
}

for (const pressed of [false, true]) {
  test(`a move of the request to a new version of the shown document draws it ${pressed ? "after its own tab was pressed" : "with no tab pressed"}`, async () => {
    const user = userEvent.setup();
    const { client, rerender, view } = renderApproval(twoDocumentApproval());

    try {
      expect(await screen.findByLabelText("Document version 4")).toBeInTheDocument();
      if (pressed) await user.click(screen.getByRole("tab", { name: "spec.md v4" }));

      await moveSpecTo5(client, rerender, twoDocumentApproval());

      expect(await screen.findByLabelText("Document version 5")).toBeInTheDocument();
    } finally {
      view.unmount();
    }
  });
}

const DECISIONS = [
  { description: "", label: "Approve" },
  { description: "", label: "Request changes" },
];

function decided(row: InboxRow): InboxRow {
  return { ...row, edited_at: "2026-10-08T00:00:00Z", options: DECISIONS };
}

function foot() {
  return within(screen.getByTestId("inbox-pane"));
}

async function expectHeld(
  user: UserEvent,
  answerAsk: { mock: { calls: readonly unknown[] } },
  reason: string
): Promise<void> {
  const approve = foot().getByRole("button", { name: "Approve" });
  const changes = foot().getByRole("button", { name: "Request changes" });
  expect(foot().getByText(reason, { ignore: ".sr-only" })).toBeInTheDocument();
  expect(approve).toHaveAttribute("aria-disabled", "true");
  expect(approve).toHaveAccessibleDescription(reason);
  expect(changes).toHaveAttribute("aria-disabled", "true");
  expect(changes).toHaveAccessibleDescription(reason);
  await user.click(approve);
  await user.click(changes);
  await afterFrameAndTasks();
  expect(foot().queryByRole("button", { name: "Send request for changes" })).toBeNull();
  expect(answerAsk.mock.calls).toHaveLength(0);
}

async function expectApproves(
  user: UserEvent,
  answerAsk: { mock: { calls: readonly (readonly unknown[])[] } },
  editedAt: string,
  moved = false
): Promise<void> {
  const approve = foot().getByRole("button", { name: "Approve" });
  await waitFor(() => expect(approve).not.toHaveAttribute("aria-disabled"));
  expect(foot().queryByText(/^You (are reading|read) version/)).toBeNull();
  if (moved) await waitOutTheSecondOfANewVersion();
  await user.click(approve);
  await waitFor(() => expect(answerAsk.mock.calls).toHaveLength(1));
  expect(answerAsk.mock.calls[0]?.[1]).toEqual({
    expected_edited_at: editedAt,
    selected: ["Approve"],
  });
}

const QUESTION_CHANGED = "Your answer was not saved, because the question changed.";
const READS_4_ASKS_5 = "You are reading version 4 of spec.md. This request is for version 5.";

test("a pick of the version the request names follows the request: when it moves, Approve is held until the new version is drawn", async () => {
  const user = userEvent.setup();
  const answerAsk = answerAskAnswers().mockResolvedValue({} as Ask);
  const row = decided(specApproval());
  const { client, rerender, view } = renderApproval(row);
  const five = Promise.withResolvers<void>();

  try {
    expect(await screen.findByLabelText("Document version 4")).toBeInTheDocument();
    await user.selectOptions(screen.getByRole("combobox", { name: "Version 4" }), "3");
    expect(await screen.findByLabelText("Document version 3")).toBeInTheDocument();
    await user.selectOptions(screen.getByRole("combobox", { name: "Version 3" }), "4");
    expect(await screen.findByLabelText("Document version 4")).toBeInTheDocument();
    getArtifactVersion.mockImplementation(async (id: string, number: number) => {
      if (id === SPEC.id && number === 5) await five.promise;
      return seededText(id, number);
    });

    await moveSpecTo5(client, rerender, row);

    expect(await screen.findByRole("status", { name: "Opening spec.md" })).toBeInTheDocument();
    expect(screen.getByLabelText("Document version 4")).toBeInTheDocument();
    await expectHeld(user, answerAsk, READS_4_ASKS_5);

    await act(async () => five.resolve());

    expect(await screen.findByLabelText("Document version 5")).toBeInTheDocument();
    expect(screen.getByRole("combobox", { name: "Version 5" })).toBeInTheDocument();
    await waitFor(() => expect(markingLine().textContent).toContain("spec.md v5"));
    await expectApproves(user, answerAsk, MOVED_AT, true);
  } finally {
    five.resolve();
    view.unmount();
    answerAsk.mockRestore();
  }
});

test("a request for changes that a newer version refused names the version the card shows, also when only its thread has read the newer one", async () => {
  const user = userEvent.setup();
  const row = decided(specApproval());
  const moved = requestAt(row, 5);
  texts["artifact-1:5"] = versionText(5, SPEC_V4);
  const getAsk = spyOn(api, "getAsk").mockResolvedValue({ ask: moved, ...moved.thread });
  const edited = new ApiError(409, { code: "ASK_EDITED", error: "the request changed" });
  const answerAsk = answerAskAnswers().mockRejectedValue(edited);
  const { client, rerender, view } = renderApproval(row);
  const named = () => answerAsk.mock.calls.map(([, input]) => input.expected_edited_at);
  const send = async (times: number, moved = false) => {
    if (moved) await waitOutTheSecondOfANewVersion();
    await user.click(foot().getByRole("button", { name: "Send request for changes" }));
    await waitFor(() => expect(answerAsk).toHaveBeenCalledTimes(times));
  };

  try {
    expect(await screen.findByLabelText("Document version 4")).toBeInTheDocument();
    await user.click(foot().getByRole("button", { name: "Request changes" }));
    await user.type(foot().getByRole("textbox", { name: "Reason (required)" }), "Name the step.");
    await send(1);
    await waitFor(() =>
      expect(client.getQueryData<AskRead>(["ask-thread", row.id])?.ask.edited_at).toBe(MOVED_AT)
    );
    expect(await screen.findByLabelText("Document version 5")).toBeInTheDocument();
    await user.click(foot().getByRole("button", { name: "Send request for changes" }));
    await afterFrameAndTasks();
    expect(named()).toEqual([row.edited_at]);

    await moveSpecTo5(client, rerender, row);
    expect(await screen.findByLabelText("Document version 5")).toBeInTheDocument();
    answerAsk.mockReturnValue(new Promise<never>(() => {}));
    await waitFor(() =>
      expect(foot().getByRole("button", { name: "Send request for changes" })).not.toHaveAttribute(
        "aria-disabled"
      )
    );
    await send(2, true);
    expect(answerAsk.mock.calls[1]?.[1]).toEqual({
      expected_edited_at: MOVED_AT,
      selected: ["Request changes"],
      text: "Name the step.",
    });
  } finally {
    view.unmount();
    answerAsk.mockRestore();
    getAsk.mockRestore();
  }
});

function inboxHolding(ask: InboxRow): MyInboxRead {
  return {
    answer: {
      counts: { asks_waiting: 1, by_type: {}, needs_you: 1, threads_unread: 0 },
      items: [{ ask, at: ask.created_at, kind: "ask", type: "approval" }],
      total: 1,
    },
    asOf: ask.created_at,
  } as unknown as MyInboxRead;
}

for (const press of ["Approve", "Send request for changes"] as const) {
  test(`${press} that Dispatch refuses because the request changed reads the Inbox's list again, so the next one names the newer version`, async () => {
    const user = userEvent.setup();
    const row = decided(specApproval());
    const moved = requestAt(row, 5);
    texts["artifact-1:5"] = versionText(5, SPEC_V4);
    const getAsk = spyOn(api, "getAsk").mockResolvedValue({ ask: moved, ...moved.thread });
    const getMyInbox = spyOn(api, "getMyInbox").mockResolvedValue(inboxHolding(moved));
    const answerAsk = answerAskAnswers().mockRejectedValue(
      new ApiError(409, { code: "ASK_EDITED", error: "the request changed" })
    );
    const { view } = renderApproval(row, undefined, PaneOfTheList);
    const send = async (times: number, moved = false) => {
      const button = foot().getByRole("button", { name: press });
      await waitFor(() => expect(button).not.toHaveAttribute("aria-disabled"));
      if (moved) await waitOutTheSecondOfANewVersion();
      await user.click(button);
      await waitFor(() => expect(answerAsk).toHaveBeenCalledTimes(times));
    };

    try {
      expect(await screen.findByLabelText("Document version 4")).toBeInTheDocument();
      if (press !== "Approve") {
        await user.click(foot().getByRole("button", { name: "Request changes" }));
        await user.type(foot().getByRole("textbox", { name: "Reason (required)" }), "Name it.");
      }
      await send(1);
      expect(await screen.findByLabelText("Document version 5")).toBeInTheDocument();
      await send(2, true);
      expect(answerAsk.mock.calls.map(([, input]) => input.expected_edited_at)).toEqual([
        row.edited_at,
        MOVED_AT,
      ]);
    } finally {
      view.unmount();
      answerAsk.mockRestore();
      getAsk.mockRestore();
      getMyInbox.mockRestore();
    }
  });
}

function refusedChanges() {
  const row = decided(specApproval());
  const moved = requestAt(row, 5);
  texts["artifact-1:5"] = versionText(5, SPEC_V4);
  const getAsk = spyOn(api, "getAsk").mockResolvedValue({ ask: moved, ...moved.thread });
  const answerAsk = answerAskAnswers().mockRejectedValue(
    new ApiError(409, { code: "ASK_EDITED", error: "the request changed" })
  );
  return { answerAsk, getAsk, moved, row };
}

async function sendChanges(user: UserEvent): Promise<HTMLElement> {
  expect(await screen.findByLabelText("Document version 4")).toBeInTheDocument();
  await user.click(foot().getByRole("button", { name: "Request changes" }));
  await user.type(foot().getByRole("textbox", { name: "Reason (required)" }), "Name it.");
  const send = foot().getByRole("button", { name: "Send request for changes" });
  await user.click(send);
  return send;
}

test("a request for changes refused because the request moved is held until the Inbox's list, read again, draws the new version, with no act of the reader", async () => {
  const user = userEvent.setup();
  const { answerAsk, getAsk, moved, row } = refusedChanges();
  getAsk.mockRejectedValue(new Error("the question is unread"));
  const listed = Promise.withResolvers<MyInboxRead>();
  const getMyInbox = spyOn(api, "getMyInbox").mockReturnValue(listed.promise);
  const { view } = renderApproval(row, undefined, PaneOfTheList);

  try {
    const send = await sendChanges(user);
    await waitFor(() => expect(getMyInbox).toHaveBeenCalledTimes(1));
    await waitFor(() => expect(send).toHaveAttribute("aria-disabled", "true"));
    expect(send).toHaveAccessibleDescription(QUESTION_CHANGED);
    expect(screen.getByLabelText("Document version 4")).toBeInTheDocument();

    answerAsk.mockReturnValue(new Promise<never>(() => {}));
    listed.resolve(inboxHolding(moved));
    expect(await screen.findByLabelText("Document version 5")).toBeInTheDocument();
    await waitFor(() => expect(send).not.toHaveAttribute("aria-disabled"));
    expect(answerAsk).toHaveBeenCalledTimes(1);
    await waitOutTheSecondOfANewVersion();
    await user.click(send);
    await waitFor(() => expect(answerAsk).toHaveBeenCalledTimes(2));
    expect(answerAsk.mock.calls.map(([, input]) => input.expected_edited_at)).toEqual([
      row.edited_at,
      MOVED_AT,
    ]);
  } finally {
    view.unmount();
    answerAsk.mockRestore();
    getAsk.mockRestore();
    getMyInbox.mockRestore();
  }
});

test("a request for changes refused because the request moved is held past a second until the new version is drawn, and from the draw a press waits one second", async () => {
  const user = userEvent.setup();
  const { answerAsk, getAsk, moved, row } = refusedChanges();
  getAsk.mockRejectedValue(new Error("the question is unread"));
  const listed = Promise.withResolvers<MyInboxRead>();
  const getMyInbox = spyOn(api, "getMyInbox").mockReturnValue(listed.promise);
  const { view } = renderApproval(row, undefined, PaneOfTheList);

  try {
    const send = await sendChanges(user);
    await waitFor(() => expect(send).toHaveAttribute("aria-disabled", "true"));
    await waitOutTheSecondOfANewVersion();
    await user.click(send);
    await afterFrameAndTasks();
    expect(answerAsk, "held until the new version is drawn").toHaveBeenCalledTimes(1);

    answerAsk.mockReturnValue(new Promise<never>(() => {}));
    listed.resolve(inboxHolding(moved));
    expect(await screen.findByLabelText("Document version 5")).toBeInTheDocument();
    await waitFor(() => expect(send).not.toHaveAttribute("aria-disabled"));
    await user.click(send);
    await afterFrameAndTasks();
    expect(answerAsk, "a press inside the second after the draw").toHaveBeenCalledTimes(1);

    await waitOutTheSecondOfANewVersion();
    await user.click(send);
    await waitFor(() => expect(answerAsk).toHaveBeenCalledTimes(2));
    expect(answerAsk.mock.calls.map(([, input]) => input.expected_edited_at)).toEqual([
      row.edited_at,
      MOVED_AT,
    ]);
  } finally {
    view.unmount();
    answerAsk.mockRestore();
    getAsk.mockRestore();
    getMyInbox.mockRestore();
  }
});

test("a request for changes refused because the request moved, whose list read fails, says so, draws the version the question's read names, and sends it a second after the draw", async () => {
  const user = userEvent.setup();
  const { answerAsk, getAsk, row } = refusedChanges();
  const getMyInbox = spyOn(api, "getMyInbox").mockRejectedValue(new Error("the list is unread"));
  const { view } = renderApproval(row, undefined, PaneOfTheList);

  try {
    const send = await sendChanges(user);
    await waitFor(() => expect(getMyInbox).toHaveBeenCalledTimes(1));
    expect(await screen.findByLabelText("Document version 5")).toBeInTheDocument();
    answerAsk.mockReturnValue(new Promise<never>(() => {}));
    await waitFor(() => expect(send).not.toHaveAttribute("aria-disabled"));
    expect(foot().getByRole("alert")).toHaveTextContent(
      "Your answer was not saved, because the question changed."
    );
    await user.click(send);
    await afterFrameAndTasks();
    expect(answerAsk, "a press inside the second after the draw").toHaveBeenCalledTimes(1);

    await waitOutTheSecondOfANewVersion();
    await user.click(send);
    await waitFor(() => expect(answerAsk).toHaveBeenCalledTimes(2));
    expect(answerAsk.mock.calls.map(([, input]) => input.expected_edited_at)).toEqual([
      row.edited_at,
      MOVED_AT,
    ]);
  } finally {
    view.unmount();
    answerAsk.mockRestore();
    getAsk.mockRestore();
    getMyInbox.mockRestore();
  }
});

test("Retry of a kept Approve that Dispatch refuses because the request changed reads the Inbox's list again, so the next one names the newer version", async () => {
  const user = userEvent.setup();
  const row = decided(specApproval());
  const moved = requestAt(row, 5);
  texts["artifact-1:5"] = versionText(5, SPEC_V4);
  const getAsk = spyOn(api, "getAsk").mockResolvedValue({ ask: moved, ...moved.thread });
  const getMyInbox = spyOn(api, "getMyInbox").mockResolvedValue(inboxHolding(moved));
  const answerAsk = answerAskAnswers().mockReturnValue(new Promise<never>(() => {}));
  const { key, kept } = await keptBeforeReload({
    label: "Approval of spec.md",
    request: answerAskRequest(row.id, {
      expected_edited_at: row.edited_at,
      selected: ["Approve"],
    }),
    subject: `approval:${row.id}`,
  });
  window.sessionStorage.setItem(
    `dispatch.write:${key}`,
    JSON.stringify({ ...kept, pressedAt: Date.now() - KEPT_SEND_RESUME_MS - 1_000 })
  );
  answerAsk.mockRejectedValue(
    new ApiError(409, { code: "ASK_EDITED", error: "the request changed" })
  );
  const { client, view } = renderApproval(row, undefined, PaneOfTheList);

  try {
    expect(await screen.findByLabelText("Document version 4")).toBeInTheDocument();
    act(() => writesOf(client).resume("alice"));
    await user.click(await foot().findByRole("button", { name: "Retry" }));
    expect(await screen.findByLabelText("Document version 5")).toBeInTheDocument();
    const approve = foot().getByRole("button", { name: "Approve" });
    await waitFor(() => expect(approve).not.toHaveAttribute("aria-disabled"));
    await waitOutTheSecondOfANewVersion();
    await user.click(approve);
    await waitFor(() => expect(answerAsk).toHaveBeenCalledTimes(3));
    expect(answerAsk.mock.calls.map(([, input]) => input.expected_edited_at)).toEqual([
      row.edited_at,
      row.edited_at,
      MOVED_AT,
    ]);
  } finally {
    view.unmount();
    writesOf(client).clear();
    answerAsk.mockRestore();
    getAsk.mockRestore();
    getMyInbox.mockRestore();
  }
});

test.each(["Approve", "Answer"] as const)(
  "a kept %s that was sent before the request's first edit, refused when the newer request is already drawn, does not hold it",
  async (control) => {
    const user = userEvent.setup();
    const question = control === "Answer";
    const asked = question ? issueAsk({ id: "ask-question" }) : decided(specApproval());
    const row = { ...asked, edited_at: MOVED_AT };
    const getAsk = spyOn(api, "getAsk").mockReturnValue(new Promise<never>(() => {}));
    const getMyInbox = spyOn(api, "getMyInbox").mockReturnValue(new Promise<never>(() => {}));
    const answerAsk = answerAskAnswers().mockReturnValue(new Promise<never>(() => {}));
    const { key, kept } = await keptBeforeReload({
      label: `${control} of the request`,
      request: answerAskRequest(row.id, {
        expected_edited_at: null,
        selected: question ? [] : ["Approve"],
        text: question ? "Ship it." : "",
      }),
      subject: `${question ? "answer" : "approval"}:${row.id}`,
    });
    window.sessionStorage.setItem(
      `dispatch.write:${key}`,
      JSON.stringify({ ...kept, pressedAt: Date.now() - KEPT_SEND_RESUME_MS - 1_000 })
    );
    answerAsk
      .mockReturnValue(new Promise<never>(() => {}))
      .mockRejectedValueOnce(new ApiError(409, { code: "ASK_EDITED", error: "it changed" }));
    const { client, view } = renderApproval(row, undefined, PaneOfTheList);
    const button = () => foot().getByRole("button", { name: control });
    const sent = () => answerAsk.mock.calls.map(([, input]) => input.expected_edited_at);

    try {
      if (!question) await screen.findByLabelText("Document version 4");
      act(() => writesOf(client).resume("alice"));
      await user.click(await foot().findByRole("button", { name: "Retry" }));
      await waitFor(() => expect(getMyInbox).toHaveBeenCalled());
      if (question) await user.type(await foot().findByLabelText("Your answer"), "Ship it now.");
      await waitOutTheSecondOfANewVersion();
      expect(button()).not.toHaveAttribute("aria-disabled");
      await user.click(button());
      await waitFor(() => expect(sent().at(-1)).toBe(MOVED_AT));
    } finally {
      view.unmount();
      writesOf(client).clear();
      answerAsk.mockRestore();
      getAsk.mockRestore();
      getMyInbox.mockRestore();
    }
  }
);

test("a move of the request whose document and version reads fail keeps the drawn version under the failure, holds Approve, and Retry draws the named one", async () => {
  const user = userEvent.setup();
  const answerAsk = answerAskAnswers().mockResolvedValue({} as Ask);
  const row = decided(specApproval());
  const { client, rerender, view } = renderApproval(row);

  try {
    expect(await screen.findByLabelText("Document version 4")).toBeInTheDocument();
    getArtifactWithVersions.mockRejectedValue(new Error("the document is unread"));
    rerender(requestAt(row, 5));
    await act(() => client.refetchQueries({ exact: true, queryKey: ["artifact", SPEC.id] }));

    expect(await screen.findByText(DOCUMENT_READ_FAILED)).toBeInTheDocument();
    expect(screen.getByLabelText("Document version 4")).toBeInTheDocument();
    await expectHeld(user, answerAsk, READS_4_ASKS_5);

    texts["artifact-1:5"] = versionText(5, SPEC_V4);
    await user.click(within(readFailure()).getByRole("button", { name: "Retry" }));

    expect(await screen.findByLabelText("Document version 5")).toBeInTheDocument();
    expect(screen.queryByText(DOCUMENT_READ_FAILED)).toBeNull();
    expect(
      within(screen.getByRole("combobox", { name: "Version 5" }))
        .getAllByRole("option")
        .map((option) => option.textContent)
    ).toEqual(["Version 5", "Version 4", "Version 3"]);
    await expectApproves(user, answerAsk, MOVED_AT, true);
  } finally {
    view.unmount();
    answerAsk.mockRestore();
  }
});

test("while the version a moved request names is read, the keys cannot send a request for changes, and the words and the focus stay", async () => {
  const user = userEvent.setup();
  const answerAsk = answerAskAnswers().mockReturnValue(Promise.withResolvers<Ask>().promise);
  const row = decided(specApproval());
  const { client, rerender, view } = renderApproval(row);
  const five = Promise.withResolvers<void>();
  const reason = "The second rule needs a test.";

  try {
    expect(await screen.findByLabelText("Document version 4")).toBeInTheDocument();
    await user.click(foot().getByRole("button", { name: "Request changes" }));
    const box = await foot().findByRole("textbox", { name: "Reason (required)" });
    await user.type(box, reason);
    getArtifactVersion.mockImplementation(async (id: string, number: number) => {
      if (id === SPEC.id && number === 5) await five.promise;
      return seededText(id, number);
    });

    await moveSpecTo5(client, rerender, row);

    expect(await screen.findByRole("status", { name: "Opening spec.md" })).toBeInTheDocument();
    const send = foot().getByRole("button", { name: "Send request for changes" });
    expect(foot().getByText(READS_4_ASKS_5, { ignore: ".sr-only" })).toBeInTheDocument();
    expect(send).toHaveAttribute("aria-disabled", "true");
    expect(send).toHaveAccessibleDescription(READS_4_ASKS_5);
    expect(box).toHaveFocus();
    await user.keyboard("{Control>}{Enter}{/Control}");
    act(() => send.focus());
    await user.keyboard("{Enter}");
    await afterFrameAndTasks();
    expect(send).toHaveFocus();
    expect(answerAsk).not.toHaveBeenCalled();
    expect(foot().getByRole("textbox", { name: "Reason (required)" })).toHaveValue(reason);

    await act(async () => five.resolve());

    expect(await screen.findByLabelText("Document version 5")).toBeInTheDocument();
    await waitFor(() => expect(send).not.toHaveAttribute("aria-disabled"));
    await waitOutTheSecondOfANewVersion();
    await user.click(send);
    await waitFor(() => expect(answerAsk).toHaveBeenCalledTimes(1));
    expect(answerAsk.mock.calls[0]?.[1]).toMatchObject({
      expected_edited_at: MOVED_AT,
      selected: ["Request changes"],
      text: reason,
    });
  } finally {
    five.resolve();
    view.unmount();
    answerAsk.mockRestore();
  }
});

test("a request for changes refused because the request moved sends nothing more while the reads after the refusal are out, then waits for the new version's draw and a second", async () => {
  const user = userEvent.setup();
  const { answerAsk, getAsk, moved, row } = refusedChanges();
  const thread = Promise.withResolvers<AskRead>();
  const listed = Promise.withResolvers<MyInboxRead>();
  const getMyInbox = spyOn(api, "getMyInbox").mockReturnValue(listed.promise);
  const { view } = renderApproval(row, undefined, PaneOfTheList);

  try {
    expect(await screen.findByLabelText("Document version 4")).toBeInTheDocument();
    getAsk.mockReturnValue(thread.promise);
    const send = await sendChanges(user);
    await waitFor(() => expect(getMyInbox).toHaveBeenCalledTimes(1));
    await waitFor(() => expect(send).toHaveAttribute("aria-disabled", "true"));
    expect(send).toHaveAccessibleDescription(QUESTION_CHANGED);
    await waitOutTheSecondOfANewVersion();
    await user.click(send);
    await afterFrameAndTasks();
    expect(answerAsk, "a press while both reads are out").toHaveBeenCalledTimes(1);

    answerAsk.mockReturnValue(new Promise<never>(() => {}));
    await act(async () => {
      thread.resolve({ ask: moved, ...moved.thread } as AskRead);
      listed.resolve(inboxHolding(moved));
    });
    expect(await screen.findByLabelText("Document version 5")).toBeInTheDocument();
    await waitFor(() => expect(send).not.toHaveAttribute("aria-disabled"));
    await user.click(send);
    await afterFrameAndTasks();
    expect(answerAsk, "a press inside the second after the draw").toHaveBeenCalledTimes(1);
    await waitOutTheSecondOfANewVersion();
    await user.click(send);
    await waitFor(() => expect(answerAsk).toHaveBeenCalledTimes(2));
    expect(answerAsk.mock.calls.map(([, input]) => input.expected_edited_at)).toEqual([
      row.edited_at,
      MOVED_AT,
    ]);
  } finally {
    view.unmount();
    answerAsk.mockRestore();
    getAsk.mockRestore();
    getMyInbox.mockRestore();
  }
});

test("a request for changes refused because the request moved, whose reads after the refusal both fail, frees Send request for changes, and a press sends again", async () => {
  const user = userEvent.setup();
  const { answerAsk, getAsk, row } = refusedChanges();
  const getMyInbox = spyOn(api, "getMyInbox").mockRejectedValue(new Error("the list is unread"));
  const { view } = renderApproval(row, undefined, PaneOfTheList);

  try {
    expect(await screen.findByLabelText("Document version 4")).toBeInTheDocument();
    getAsk.mockRejectedValue(new Error("the question is unread"));
    const send = await sendChanges(user);
    await waitFor(() => expect(getMyInbox).toHaveBeenCalledTimes(1));
    await waitFor(() => expect(send).not.toHaveAttribute("aria-disabled"));
    await user.click(send);
    await waitFor(() => expect(answerAsk).toHaveBeenCalledTimes(2));
    expect(answerAsk.mock.calls.map(([, input]) => input.expected_edited_at)).toEqual([
      row.edited_at,
      row.edited_at,
    ]);
  } finally {
    view.unmount();
    answerAsk.mockRestore();
    getAsk.mockRestore();
    getMyInbox.mockRestore();
  }
});

test("a request for changes refused because the request moved, whose question read fails while the list draws version 5, frees Send request for changes after the second, and the send names version 5", async () => {
  const user = userEvent.setup();
  const { answerAsk, getAsk, moved, row } = refusedChanges();
  const getMyInbox = spyOn(api, "getMyInbox").mockResolvedValue(inboxHolding(moved));
  const { view } = renderApproval(row, undefined, PaneOfTheList);

  try {
    expect(await screen.findByLabelText("Document version 4")).toBeInTheDocument();
    getAsk.mockRejectedValue(new Error("the question is unread"));
    const send = await sendChanges(user);
    expect(await screen.findByLabelText("Document version 5")).toBeInTheDocument();
    answerAsk.mockReturnValue(new Promise<never>(() => {}));
    await waitFor(() => expect(send).not.toHaveAttribute("aria-disabled"));
    await waitOutTheSecondOfANewVersion();
    await user.click(send);
    await waitFor(() => expect(answerAsk).toHaveBeenCalledTimes(2));
    expect(answerAsk.mock.calls.map(([, input]) => input.expected_edited_at)).toEqual([
      row.edited_at,
      MOVED_AT,
    ]);
  } finally {
    view.unmount();
    answerAsk.mockRestore();
    getAsk.mockRestore();
    getMyInbox.mockRestore();
  }
});

test("a request for changes refused because the request moved on draws the version the moved request names from the question's read, though the list still names the old one, and sends it a second after the draw", async () => {
  const user = userEvent.setup();
  const row = decided(specApproval());
  const moved = requestAt(row, 5);
  texts["artifact-1:5"] = versionText(5, SPEC_V4);
  let served = row;
  const getAsk = spyOn(api, "getAsk").mockImplementation(async () => ({
    answers: [],
    ask: served,
    claimant: null,
    edits: [],
    followers: [],
    replies: [],
    route: null,
    route_holder: null,
    route_status: null,
    route_status_reason: null,
  }));
  const answerAsk = answerAskAnswers()
    .mockRejectedValueOnce(
      new ApiError(409, { code: "ASK_EDITED", error: "Approval request edited" })
    )
    .mockReturnValue(Promise.withResolvers<Ask>().promise);
  const { client, rerender, view } = renderApproval(row);
  const reason = "The second rule needs a test.";

  try {
    expect(await screen.findByLabelText("Document version 4")).toBeInTheDocument();
    await user.click(foot().getByRole("button", { name: "Request changes" }));
    await user.type(await foot().findByRole("textbox", { name: "Reason (required)" }), reason);
    served = moved;
    await user.click(foot().getByRole("button", { name: "Send request for changes" }));
    expect(
      await foot().findByText("Your answer was not saved, because the question changed.")
    ).toBeInTheDocument();
    await waitFor(() =>
      expect(client.getQueryData<{ ask: Ask }>(["ask-thread", row.id])?.ask.edited_at).toBe(
        MOVED_AT
      )
    );
    expect(await screen.findByLabelText("Document version 5")).toBeInTheDocument();

    const send = foot().getByRole("button", { name: "Send request for changes" });
    await user.click(send);
    await afterFrameAndTasks();
    expect(answerAsk, "a press inside the second after the draw").toHaveBeenCalledTimes(1);
    expect(foot().getByRole("textbox", { name: "Reason (required)" })).toHaveValue(reason);

    await moveSpecTo5(client, rerender, row);

    expect(await screen.findByLabelText("Document version 5")).toBeInTheDocument();
    await waitFor(() => expect(send).not.toHaveAttribute("aria-disabled"));
    await waitOutTheSecondOfANewVersion();
    await user.click(send);
    await waitFor(() => expect(answerAsk).toHaveBeenCalledTimes(2));
    expect(answerAsk.mock.calls[1]?.[1]).toMatchObject({
      expected_edited_at: MOVED_AT,
      selected: ["Request changes"],
      text: reason,
    });
  } finally {
    view.unmount();
    answerAsk.mockRestore();
    getAsk.mockRestore();
  }
});

const REFUSED_ACTS = ["Approve", "Answer", "Send request for changes"] as const;
const REQUEST_CHANGES = ["documents", "only the text"] as const;

type ReadOutcome = "fails" | "lands";

const READS_AFTER_REFUSAL: Record<
  string,
  readonly { readonly list?: ReadOutcome; readonly thread?: ReadOutcome }[]
> = {
  "thread first": [{ thread: "lands" }, { list: "lands" }],
  "list first": [{ list: "lands" }, { thread: "lands" }],
  "both pending": [{ list: "lands", thread: "lands" }],
  "thread fails": [{ thread: "fails" }, { list: "lands" }],
  "list fails": [{ list: "fails" }, { thread: "lands" }],
  "both fail": [{ thread: "fails" }, { list: "fails" }],
};

for (const control of REFUSED_ACTS) {
  for (const change of REQUEST_CHANGES) {
    if (control === "Answer" && change === "documents") continue;
    test.each(Object.keys(READS_AFTER_REFUSAL))(
      `${control} refused because the request changed (${change}), its reads %s, never sends the refused version while a read is out, then sends the newest version once`,
      async (order) => {
        const user = userEvent.setup();
        const question = control === "Answer";
        const row = question
          ? { ...issueAsk({ id: "ask-question" }), edited_at: "2026-10-08T00:00:00Z" }
          : decided(specApproval());
        const moved =
          change === "documents"
            ? requestAt(row, 5)
            : { ...row, edited_at: MOVED_AT, question: `${row.question} Say why.` };
        texts["artifact-1:5"] = versionText(5, SPEC_V4);
        const thread = Promise.withResolvers<AskRead>();
        const listed = Promise.withResolvers<MyInboxRead>();
        const getAsk = spyOn(api, "getAsk").mockReturnValue(thread.promise);
        const getMyInbox = spyOn(api, "getMyInbox").mockReturnValue(listed.promise);
        const answerAsk = answerAskAnswers()
          .mockReturnValue(new Promise<never>(() => {}))
          .mockRejectedValueOnce(
            new ApiError(409, { code: "ASK_EDITED", error: "the request changed" })
          );
        const { view } = renderApproval(row, undefined, PaneOfTheList);
        const button = () => foot().getByRole("button", { name: control });
        const sent = () => answerAsk.mock.calls.map(([, input]) => input.expected_edited_at);

        let now = performance.now();
        const clock = spyOn(performance, "now").mockImplementation(() => now);
        const advancePastSecondPress = async () => {
          now += 1_050;
          await afterFrameAndTasks();
        };

        try {
          if (question) {
            await user.type(await foot().findByLabelText("Your answer"), "Ship it.");
          } else {
            expect(await screen.findByLabelText("Document version 4")).toBeInTheDocument();
          }
          if (control === "Send request for changes") {
            await user.click(foot().getByRole("button", { name: "Request changes" }));
            await user.type(foot().getByRole("textbox", { name: "Reason (required)" }), "Name it.");
          }
          await user.click(button());
          await waitFor(() => expect(getMyInbox).toHaveBeenCalledTimes(1));
          let landed = false;
          for (const reads of READS_AFTER_REFUSAL[order] ?? []) {
            await advancePastSecondPress();
            await user.click(button());
            await afterFrameAndTasks();
            expect(sent(), "a press while a read is out").toEqual([row.edited_at]);
            expect(button()).toHaveAttribute("aria-disabled", "true");
            expect(button()).toHaveAccessibleDescription(QUESTION_CHANGED);
            await act(async () => {
              if (reads.thread === "lands") thread.resolve({ ask: moved, ...moved.thread });
              if (reads.thread === "fails") thread.reject(new Error("the question is unread"));
              if (reads.list === "lands") listed.resolve(inboxHolding(moved));
              if (reads.list === "fails") listed.reject(new Error("the list is unread"));
            });
            landed = reads.thread === "lands" || reads.list === "lands";
            if (landed) break;
          }

          await waitFor(() => expect(button()).not.toHaveAttribute("aria-disabled"));
          const drawn =
            change === "documents"
              ? screen.queryByLabelText("Document version 5")
              : screen.queryByText(moved.question);
          if (control === "Approve" && change === "documents" && order === "both pending") {
            await afterFrameAndTasks();
          } else {
            await advancePastSecondPress();
          }
          await user.click(button());
          await waitFor(() => expect(answerAsk).toHaveBeenCalledTimes(2));
          expect(sent()).toEqual([row.edited_at, landed ? MOVED_AT : row.edited_at]);
          expect(drawn !== null, "the card drew the newest row at the press").toBe(landed);
        } finally {
          try {
            view.unmount();
          } finally {
            clock.mockRestore();
            answerAsk.mockRestore();
            getAsk.mockRestore();
            getMyInbox.mockRestore();
          }
        }
      }
    );
  }
}

test("a pick of an older version holds Approve with the reason, and a pick of the named version frees it", async () => {
  const user = userEvent.setup();
  const answerAsk = answerAskAnswers().mockResolvedValue({} as Ask);
  const { view } = renderApproval(decided(specApproval()));

  try {
    expect(await screen.findByLabelText("Document version 4")).toBeInTheDocument();
    await user.selectOptions(screen.getByRole("combobox", { name: "Version 4" }), "3");
    expect(await screen.findByLabelText("Document version 3")).toBeInTheDocument();
    await expectHeld(
      user,
      answerAsk,
      "You are reading version 3 of spec.md. This request is for version 4."
    );

    await user.selectOptions(screen.getByRole("combobox", { name: "Version 3" }), "4");
    expect(await screen.findByLabelText("Document version 4")).toBeInTheDocument();
    await expectApproves(user, answerAsk, "2026-10-08T00:00:00Z");
  } finally {
    view.unmount();
    answerAsk.mockRestore();
  }
});

test("a document whose newest version is newer than the one the request names opens on the named one, and a pick of the newer one holds Approve", async () => {
  const user = userEvent.setup();
  const answerAsk = answerAskAnswers().mockResolvedValue({} as Ask);
  texts["artifact-1:5"] = versionText(5, SPEC_V4);
  getArtifactWithVersions.mockImplementation(async (id: string) =>
    id === SPEC.id
      ? { ...SPEC, versions: [version(5), version(4), version(3)] }
      : serveDocuments(id)
  );
  const { view } = renderApproval(decided(specApproval()));

  try {
    expect(await screen.findByLabelText("Document version 4")).toBeInTheDocument();
    expect(screen.getByRole("combobox", { name: "Version 4" })).toBeInTheDocument();
    await waitFor(() =>
      expect(markingLine().textContent).toContain("spec.md v4: 2 changes since v3")
    );
    await expectApproves(user, answerAsk, "2026-10-08T00:00:00Z");
    answerAsk.mockClear();

    await user.selectOptions(screen.getByRole("combobox", { name: "Version 4" }), "5");
    expect(await screen.findByLabelText("Document version 5")).toBeInTheDocument();
    await expectHeld(
      user,
      answerAsk,
      "You are reading version 5 of spec.md. This request is for version 4."
    );
  } finally {
    view.unmount();
    answerAsk.mockRestore();
  }
});

test("a document the reader read at the named version and then looked at an older version of holds nothing once the reader leaves it", async () => {
  const user = userEvent.setup();
  const answerAsk = answerAskAnswers().mockResolvedValue({} as Ask);
  const { view } = renderApproval(decided(twoDocumentApproval()));

  try {
    await openVerification(user);
    await user.selectOptions(screen.getByRole("combobox", { name: "Version 2" }), "1");
    expect(await screen.findByLabelText("Document version 1")).toBeInTheDocument();
    expect(tabs().map((tab) => tab.textContent)).toEqual(["spec.md v4", "verification.md v1"]);
    await expectHeld(
      user,
      answerAsk,
      "You are reading version 1 of verification.md. This request is for version 2."
    );

    await user.click(screen.getByRole("tab", { name: "spec.md v4" }));
    expect(await screen.findByLabelText("Document version 4")).toBeInTheDocument();
    expect(tabs().map((tab) => tab.textContent)).toEqual(["spec.md v4", "verification.md v2"]);
    await expectApproves(user, answerAsk, "2026-10-08T00:00:00Z");
  } finally {
    view.unmount();
    answerAsk.mockRestore();
  }
});

function verificationAt(row: InboxRow, at: number, editedAt: string): InboxRow {
  return {
    ...row,
    approval: row.approval && {
      ...row.approval,
      documents:
        row.approval.documents?.map((document) =>
          document.artifact_id === VERIFICATION.id ? { ...document, version: at } : document
        ) ?? null,
    },
    edited_at: editedAt,
  };
}

test("a document the reader read only at a version the request no longer names holds Approve until the named version is drawn", async () => {
  const user = userEvent.setup();
  const answerAsk = answerAskAnswers().mockResolvedValue({} as Ask);
  const row = decided(twoDocumentApproval());
  const { rerender, view } = renderApproval(verificationAt(row, 1, "2026-10-08T00:00:00Z"));

  try {
    expect(await screen.findByLabelText("Document version 4")).toBeInTheDocument();
    await user.click(screen.getByRole("tab", { name: "verification.md v1" }));
    expect(await screen.findByLabelText("Document version 1")).toBeInTheDocument();
    await user.click(screen.getByRole("tab", { name: "spec.md v4" }));
    expect(await screen.findByLabelText("Document version 4")).toBeInTheDocument();

    rerender(verificationAt(row, 2, MOVED_AT));

    expect(await screen.findByRole("tab", { name: "verification.md v2" })).toBeInTheDocument();
    await expectHeld(
      user,
      answerAsk,
      "You read version 1 of verification.md. This request is for version 2."
    );

    await user.click(screen.getByRole("tab", { name: "verification.md v2" }));
    expect(await screen.findByLabelText("Document version 2")).toBeInTheDocument();
    await expectApproves(user, answerAsk, MOVED_AT, true);
  } finally {
    view.unmount();
    answerAsk.mockRestore();
  }
});

test("a document the reader read at the named version holds Approve when the request moves it on, until the new version is drawn", async () => {
  const user = userEvent.setup();
  const answerAsk = answerAskAnswers().mockResolvedValue({} as Ask);
  const row = decided(twoDocumentApproval());
  const { client, rerender, view } = renderApproval(row);

  try {
    await openVerification(user);
    await moveSpecTo5(client, rerender, row);

    expect(tabs().map((tab) => tab.textContent)).toEqual(["spec.md v5", "verification.md v2"]);
    expect(screen.getByLabelText("Document version 2")).toBeInTheDocument();
    await expectHeld(
      user,
      answerAsk,
      "You read version 4 of spec.md. This request is for version 5."
    );

    await user.click(screen.getByRole("tab", { name: "spec.md v5" }));
    expect(await screen.findByLabelText("Document version 5")).toBeInTheDocument();
    await expectApproves(user, answerAsk, MOVED_AT, true);
  } finally {
    view.unmount();
    answerAsk.mockRestore();
  }
});

test("a document the reader never opened holds nothing when the request moves it on", async () => {
  const user = userEvent.setup();
  const answerAsk = answerAskAnswers().mockResolvedValue({} as Ask);
  const row = decided(twoDocumentApproval());
  const { rerender, view } = renderApproval(row);

  try {
    expect(await screen.findByLabelText("Document version 4")).toBeInTheDocument();
    rerender(verificationAt(row, 3, MOVED_AT));

    expect(await screen.findByRole("tab", { name: "verification.md v3" })).toBeInTheDocument();
    await expectApproves(user, answerAsk, MOVED_AT, true);
  } finally {
    view.unmount();
    answerAsk.mockRestore();
  }
});

for (const [closing, closed] of CLOSED_APPROVALS) {
  test(`an approval whose ask is ${closing} keeps its document tabs, version picker, change line and document`, async () => {
    const user = userEvent.setup();
    const { view } = renderApproval({ ...twoDocumentApproval(), ...closed });

    try {
      expect(await screen.findByLabelText("Document version 4")).toBeInTheDocument();
      expect(tabs().map((tab) => tab.textContent)).toEqual(["spec.md v4", "verification.md v2"]);
      expect(screen.getByRole("combobox", { name: "Version 4" })).toBeInTheDocument();
      await waitFor(() =>
        expect(markingLine().textContent).toContain("spec.md v4: 2 changes since v3")
      );

      await user.click(screen.getByRole("tab", { name: "verification.md v2" }));

      expect(await screen.findByLabelText("Document version 2")).toBeInTheDocument();
      await waitFor(() =>
        expect(markingLine().textContent).toContain("verification.md v2: 1 change since v1")
      );
    } finally {
      view.unmount();
    }
  });
}

const REPLY = "Does the ledger check also read the old log?";

function withReply(row: InboxRow): InboxRow {
  return {
    ...row,
    thread: {
      ...row.thread,
      replies: [
        {
          ...commentDeliveryFields(),
          anchor: null,
          ask_id: row.id,
          author: { id: "bob", kind: "user" },
          body: REPLY,
          created_at: "2026-10-07T01:00:00Z",
          edited_at: null,
          id: "reply-bob",
          issue_key: "CORE-1",
          reply_to: null,
          resolved: false,
          resolved_at: null,
          resolved_by: null,
          suggestion: null,
          turn: null,
        },
      ],
    },
  };
}

for (const [state, settled] of [["open", {}], ...CLOSED_APPROVALS] as const) {
  test(`an approval whose ask is ${state} draws its conversation above the documents it names, and the documents stand right after the thread whose line they repeat`, async () => {
    const { view } = renderApproval(withReply({ ...twoDocumentApproval(), ...settled }));

    try {
      const thread = await screen.findByTestId("thread-ask-both");
      expect(await within(thread).findByText(REPLY)).toBeDefined();
      const documents = (await screen.findByLabelText("Document version 4")).closest(
        "[data-ask-documents]"
      );
      if (documents === null) throw new Error("the card draws the document outside its documents");
      const before = documents.previousElementSibling;
      expect({
        after: before === thread || thread.parentElement === before,
        nested: thread.contains(documents) || documents.contains(thread),
        ruled: thread.hasAttribute("data-ask-thread-ruled"),
        threadFirst:
          (thread.compareDocumentPosition(documents) & Node.DOCUMENT_POSITION_FOLLOWING) !== 0,
      }).toEqual({ after: true, nested: false, ruled: true, threadFirst: true });
    } finally {
      view.unmount();
    }
  });
}
