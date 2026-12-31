import { afterEach, beforeAll, beforeEach, expect, type Mock, spyOn, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import type { ReactNode } from "react";
import { MemoryRouter } from "react-router-dom";

import { fakeDocumentRuntime } from "../../__tests__/document-runtime";
import { answerAskAnswers } from "../../__tests__/send-answers";
import { api } from "../../api/client";
import type {
  Ask,
  Artifact,
  ArtifactReview,
  ArtifactVersionText,
  DisplayTree,
  InboxRow,
  IssueDetails,
  Version,
} from "../../api/types";
import { DocumentRuntime } from "../doc/runtime";
import { MarginProvider } from "../margin/margin-context";
import { loadedEngine, warmMarkdownRenderer } from "../refs/markdown-engine";
import { AskAssignWritesProvider } from "./AssignToMe";
import { SnoozeWrites } from "./ask-snooze-fixture";
import { installInboxApiMocks, installInboxIssueAskReads, issueAsk } from "./inbox-fixture";
import { AskAnswerWritesContext, useOutstandingAnswerWrites } from "./outstanding-answers";
import { ReadingPane } from "./ReadingPane";
import { AskHandOnWritesContext, useAskHandOnWrites } from "./useAskHandOn";

const SPEC_V3 = "# Spec\n\nThe first rule waits.\n\nThe second rule waits.\n";
const SPEC_V4 = "# Spec\n\nThe first rule ships.\n\nThe second rule ships.\n";
const SPEC_V5 = "# Spec\n\nThe first rule is deleted.\n\nNothing ships.\n";
const VERIFICATION_V1 = "# Verification\n\nThe check reads the log.\n";
const VERIFICATION_V2 = "# Verification\n\nThe check reads the ledger.\n";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

installInboxApiMocks();
installInboxIssueAskReads("CORE-1");

function treeOf(markdown: string): DisplayTree {
  const parsed = loadedEngine()?.parse(markdown);
  if (parsed === undefined) throw new Error("no engine");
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

let served: Record<string, Artifact> = {};
let texts: Record<string, ArtifactVersionText> = {};
let getArtifact: Mock<typeof api.getArtifact>;
let getArtifactVersion: Mock<typeof api.getArtifactVersion>;
let getArtifactText: Mock<typeof api.getArtifactText>;
let getArtifactTextWithBlocks: Mock<typeof api.getArtifactTextWithBlocks>;
let getIssue: Mock<typeof api.getIssue>;
let listArtifactReviews: Mock<typeof api.listArtifactReviews>;

beforeEach(() => {
  served = { [SPEC.id]: SPEC, [VERIFICATION.id]: VERIFICATION };
  texts = {
    "artifact-1:3": versionText(3, SPEC_V3),
    "artifact-1:4": versionText(4, SPEC_V4),
    "artifact-1:5": versionText(5, SPEC_V5),
    "artifact-v:1": versionText(1, VERIFICATION_V1),
    "artifact-v:2": versionText(2, VERIFICATION_V2),
  };
  const reviews: Record<string, ArtifactReview[]> = {};
  listArtifactReviews = spyOn(api, "listArtifactReviews").mockImplementation(async (id) => [
    ...(reviews[id] ?? []),
  ]);
  getArtifact = spyOn(api, "getArtifact").mockImplementation(async (id: string) => {
    const found = served[id];
    if (found === undefined) throw new Error(`no document ${id}`);
    return found;
  });
  getArtifactVersion = spyOn(api, "getArtifactVersion").mockImplementation(
    async (id: string, number: number) => {
      const text = texts[`${id}:${number}`];
      if (text === undefined) throw new Error(`no version ${id} v${number}`);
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
  getArtifact.mockRestore();
  getArtifactVersion.mockRestore();
  getArtifactText.mockRestore();
  getArtifactTextWithBlocks.mockRestore();
  getIssue.mockRestore();
  listArtifactReviews.mockRestore();
});

const EARLIER = { at: "2026-10-01T00:00:00Z", by: { id: "alice", kind: "user" }, carries_version: null } as const;

function specRequest(at: number, editedAt: string | null): InboxRow {
  return issueAsk({
    approval: {
      approved: { ...EARLIER, version: 3 },
      artifact_id: "artifact-1",
      documents: null,
      name: "spec.md",
      requested_version: at,
      version: at,
    },
    approval_artifact: { name: "spec.md", primary: true, project: "CORE", slug: "spec" },
    edited_at: editedAt,
    id: "ask-spec",
    kind: "approval",
    options: [
      { description: "", label: "Approve" },
      { description: "", label: "Request changes" },
    ],
    question: `Approve spec.md (version ${at})?`,
  });
}

function twoRequest(specAt: number, editedAt: string | null): InboxRow {
  return issueAsk({
    approval: {
      approved: { ...EARLIER, version: 3 },
      artifact_id: "artifact-1",
      documents: [
        { artifact_id: "artifact-1", name: "spec.md", requested_version: specAt, version: specAt },
        { artifact_id: "artifact-v", name: "verification.md", requested_version: 2, version: 2 },
      ],
      name: "spec.md",
      requested_version: specAt,
      version: specAt,
    },
    approval_artifact: { name: "spec.md", primary: true, project: "CORE", slug: "spec" },
    edited_at: editedAt,
    id: "ask-both",
    kind: "approval",
    options: [
      { description: "", label: "Approve" },
      { description: "", label: "Request changes" },
    ],
    question: `Approve spec.md (version ${specAt}) and verification.md (version 2)?`,
  });
}

function Writes({ children }: { children: ReactNode }): ReactNode {
  const writes = useOutstandingAnswerWrites();
  const handOn = useAskHandOnWrites();
  return (
    <AskAnswerWritesContext value={writes}>
      <AskHandOnWritesContext value={handOn}>{children}</AskHandOnWritesContext>
    </AskAnswerWritesContext>
  );
}

function renderApproval(ask: InboxRow) {
  const fake = fakeDocumentRuntime({ text: "The live document" });
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
  });
  client.setQueryData(["whoami"], { event_head: "0", kind: "user", login: "alice" });
  const tree = (row: InboxRow) => (
    <MemoryRouter>
      <QueryClientProvider client={client}>
        <DocumentRuntime.Provider value={fake.runtime}>
          <MarginProvider>
            <Writes>
              <SnoozeWrites>
                <AskAssignWritesProvider>
                  <ReadingPane onAnswered={() => {}} row={{ ask: row, kind: "ask" }} viewer="alice" />
                </AskAssignWritesProvider>
              </SnoozeWrites>
            </Writes>
          </MarginProvider>
        </DocumentRuntime.Provider>
      </QueryClientProvider>
    </MemoryRouter>
  );
  const view = render(tree(ask));
  return { client, rerender: (row: InboxRow) => view.rerender(tree(row)), view };
}

function drawnVersions(): string[] {
  return Array.from(
    screen.getByTestId("inbox-pane").querySelectorAll<HTMLElement>("[aria-label^='Document version']")
  ).map((node) => node.getAttribute("aria-label") ?? "");
}

function markingText(): string {
  return (
    screen.getByTestId("inbox-pane").querySelector<HTMLElement>("[data-approval-marking]")
      ?.textContent ?? "(no marking line)"
  );
}

async function landVersion5(
  client: QueryClient,
  rerender: (row: InboxRow) => void,
  row: InboxRow
): Promise<void> {
  served = { ...served, [SPEC.id]: { ...SPEC, versions: [version(5), version(4), version(3)] } };
  rerender(row);
  await act(() => client.refetchQueries({ exact: true, queryKey: ["artifact", SPEC.id] }));
  await act(async () => {
    await new Promise((resolve) => setTimeout(resolve, 300));
  });
}

async function pressApprove(): Promise<unknown> {
  let sent: unknown;
  const answer = answerAskAnswers().mockImplementation(async (id, input) => {
    sent = input;
    return { id } as unknown as Ask;
  });
  const user = userEvent.setup();
  const approve = await screen.findByRole("button", { name: "Approve" });
  await user.click(approve);
  await waitFor(() => expect(answer).toHaveBeenCalledTimes(1));
  return sent as never;
}

for (const pinned of [false, true]) {
  test(`REVIEW: v5 lands while the card is open, ${pinned ? "after the reader picked v4 in the picker" : "no pick (control)"}`, async () => {
    const user = userEvent.setup();
    const { client, rerender, view } = renderApproval(specRequest(4, null));
    try {
      expect(await screen.findByLabelText("Document version 4")).toBeInTheDocument();
      if (pinned) {
        await user.selectOptions(screen.getByRole("combobox", { name: "Version 4" }), "3");
        expect(await screen.findByLabelText("Document version 3")).toBeInTheDocument();
        await user.selectOptions(screen.getByRole("combobox", { name: "Version 3" }), "4");
        expect(await screen.findByLabelText("Document version 4")).toBeInTheDocument();
      }
      await landVersion5(client, rerender, specRequest(5, "2026-10-09T00:00:00Z"));
      const shownAtPress = drawnVersions();
      const markingAtPress = `${markingText()} | picker=${screen.getByRole("combobox").getAttribute("aria-label")} | named=${Array.from(screen.getByTestId("inbox-pane").querySelectorAll("[data-request-document]")).map((n) => n.textContent).join(",")}`;
      const sent = await pressApprove();
      console.log(
        `REVIEW pinned=${pinned} shown=${JSON.stringify(shownAtPress)} marking=${JSON.stringify(markingAtPress)} sent=${JSON.stringify(sent)} (server approves the row's version: 5)`
      );
      expect(sent).toMatchObject({ expected_edited_at: "2026-10-09T00:00:00Z", selected: ["Approve"] });
      if (pinned) {
        expect(shownAtPress).toEqual(["Document version 4"]);
      } else {
        expect(shownAtPress).toEqual(["Document version 5"]);
      }
    } finally {
      view.unmount();
    }
  });
}

test("REVIEW: Approve pressed while an older version is picked sends the request's version", async () => {
  const user = userEvent.setup();
  const { view } = renderApproval(specRequest(4, "2026-10-08T00:00:00Z"));
  try {
    expect(await screen.findByLabelText("Document version 4")).toBeInTheDocument();
    await user.selectOptions(screen.getByRole("combobox", { name: "Version 4" }), "3");
    expect(await screen.findByLabelText("Document version 3")).toBeInTheDocument();
    await waitFor(() => expect(markingText()).toContain("spec.md v3"));
    const shownAtPress = drawnVersions();
    const markingAtPress = markingText();
    const sent = await pressApprove();
    console.log(
      `REVIEW older-pick shown=${JSON.stringify(shownAtPress)} marking=${JSON.stringify(markingAtPress)} sent=${JSON.stringify(sent)} (server approves v4)`
    );
    expect(shownAtPress).toEqual(["Document version 3"]);
    expect(sent).toMatchObject({ expected_edited_at: "2026-10-08T00:00:00Z", selected: ["Approve"] });
  } finally {
    view.unmount();
  }
});

test("REVIEW: two documents; spec moves to v5 while the reader reads the verification tab", async () => {
  const user = userEvent.setup();
  const { client, rerender, view } = renderApproval(twoRequest(4, null));
  try {
    expect(await screen.findByLabelText("Document version 4")).toBeInTheDocument();
    await user.click(screen.getByRole("tab", { name: "verification.md v2" }));
    expect(await screen.findByLabelText("Document version 2")).toBeInTheDocument();
    await landVersion5(client, rerender, twoRequest(5, "2026-10-09T00:00:00Z"));
    const tabsAtPress = within(screen.getByRole("tablist", { name: "Document shown" }))
      .getAllByRole("tab")
      .map((tab) => `${tab.textContent}${tab.getAttribute("aria-selected") === "true" ? "*" : ""}`);
    const shownAtPress = drawnVersions();
    const sent = await pressApprove();
    console.log(
      `REVIEW two-docs tabs=${JSON.stringify(tabsAtPress)} shown=${JSON.stringify(shownAtPress)} sent=${JSON.stringify(sent)} (server approves spec v5 + verification v2)`
    );
  } finally {
    view.unmount();
  }
});

test("REVIEW: unpinned; the row names v5 before v5's text has been read", async () => {
  let release: () => void = () => {};
  const held = new Promise<void>((resolve) => {
    release = resolve;
  });
  const { client, rerender, view } = renderApproval(specRequest(4, null));
  try {
    expect(await screen.findByLabelText("Document version 4")).toBeInTheDocument();
    getArtifactVersion.mockImplementation(async (id: string, number: number) => {
      if (id === SPEC.id && number === 5) await held;
      const text = texts[`${id}:${number}`];
      if (text === undefined) throw new Error(`no version ${id} v${number}`);
      return text;
    });
    await landVersion5(client, rerender, specRequest(5, "2026-10-09T00:00:00Z"));
    const shownAtPress = drawnVersions();
    const loading = screen.queryAllByLabelText("Opening spec.md").length;
    const approve = screen.getByRole("button", { name: "Approve" });
    const heldAttr = approve.getAttribute("aria-disabled");
    const sent = await pressApprove();
    console.log(
      `REVIEW in-flight shown=${JSON.stringify(shownAtPress)} openingSkeletons=${loading} approveAriaDisabled=${heldAttr} sent=${JSON.stringify(sent)}`
    );
    expect(shownAtPress).toEqual(["Document version 4"]);
  } finally {
    release();
    view.unmount();
  }
});
