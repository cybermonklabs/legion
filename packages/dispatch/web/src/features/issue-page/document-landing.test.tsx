import { afterEach, beforeEach, expect, spyOn, test } from "bun:test";
import { act, cleanup, render, screen, waitFor } from "@testing-library/react";
import { http } from "msw";
import type { ReactNode } from "react";
import { MemoryRouter, useLocation } from "react-router-dom";

import { type FakeDocumentRuntime, fakeDocumentRuntime } from "../../__tests__/document-runtime";
import { graphNode } from "../../__tests__/graph-fixture";
import { answerRequests } from "../../__tests__/network";
import {
  answerTextReadsWithTheSeededText,
  artifactRecordHandler,
  createQueryClient,
  documentSurfaceHandlers,
} from "../../__tests__/proof-document";
import { api } from "../../api/client";
import type {
  ArtifactBlock,
  GraphReferences,
  IssueCoverage,
  IssueDetails,
  IssueReferences,
} from "../../api/types";
import { KEY } from "../decision-card/decision-fixture";
import { BLOCK_ID_ATTRIBUTE } from "../doc/block-id";
import { DocumentRuntime, type DocumentRuntimeValue } from "../doc/runtime";
import { parseIssuePath } from "../refs/page-routes";
import { DOCUMENTS_LIST_ATTRIBUTE } from "./DocumentsList";
import { artifact, issueDetails, SPEC_SLUG, specRef } from "./decisions-filter/decisions-fixtures";
import { CONTROL_LABELS } from "./page-words";
import { ProvidersSlot } from "./slots/providers";
import { StageSlot } from "./slots/stage";
import { AppProviders, focusedRow, stubReads } from "./slots/stage-fixtures";
import { blockNodeId } from "./statement-rules";

/**
 * What an address to a block of a document opens (part N's R6, the parts' decision 449): the
 * document in place of the outline, with the focus on the block, where the outline draws no node
 * of that block - a task of a document of tasks that is no plan of the issue, which the outline is
 * not built from - and the outline on the block's node where it does. The stage is drawn at the
 * address, as `opened-document.test.tsx` draws it, with a fake room for the document's editor.
 */

answerTextReadsWithTheSeededText();

/** A document of the issue that plays no part: the outline is built from the spec, the plan, the
 *  Verification document and the decisions document alone (`useIssueTree.ts`'s
 *  `treeDocumentIds`), so it holds no node of any block of this one. */
const TASKS = artifact("artifact-tasks", "plan-one-plan-md");
const ISSUE: IssueDetails = {
  ...issueDetails(),
  artifacts: [...(issueDetails().artifacts ?? []), TASKS],
};

/** A typed block of the tasks document, and a typed block of the spec. */
const TASK = "t-far";
const STATEMENT = "r1";

/** The words of the tasks document's task, which its block draws. */
const TASK_WORDS = "Draw the task that a reference to it opens on.";

/** One typed block of a document as the blocks read answers it. */
function typedBlock(id: string, type: string): ArtifactBlock {
  return {
    attributes: [],
    from: 0,
    id,
    references: { asks: 0, comments: 0 },
    to: 1,
    token: id,
    type,
  };
}

/** Each document's blocks, by its id. */
const BLOCKS: Readonly<Record<string, readonly ArtifactBlock[]>> = {
  "artifact-spec": [typedBlock(STATEMENT, "requirement")],
  [TASKS.id]: [typedBlock(TASK, "plan_task")],
};

/** The coverage read with the spec's one statement, which is what the outline draws its node
 *  from. */
const COVERAGE: IssueCoverage = {
  gaps: [],
  has_plan: false,
  issue: KEY,
  requirements: [
    {
      block_id: STATEMENT,
      checks: 0,
      gaps: [],
      plan_tasks: 0,
      ref: specRef(STATEMENT),
      text: "The page draws the statement.",
    },
  ],
  spec_artifact_id: "artifact-spec",
};

let stubs: { mockRestore(): void }[] = [];
beforeEach(() => {
  stubs = [
    ...stubReads(),
    spyOn(api, "getIssueCoverage").mockResolvedValue(COVERAGE),
    spyOn(api, "getArtifactBlocks").mockImplementation(async (id: string) => [
      ...(BLOCKS[id] ?? []),
    ]),
  ];
  // The document's own reads, and what references it and the issue, which nothing does here.
  answerRequests(
    http.get("/api/v1/issues/:key/references", () =>
      Response.json({
        linked_from: [],
        links: [],
        members: [],
        truncated: false,
      } satisfies IssueReferences)
    ),
    http.get("/api/v1/references", ({ request }) =>
      Response.json({
        edges: [],
        node: graphNode({
          id: new URL(request.url).searchParams.get("to") ?? "",
          kind: "artifact",
        }),
      } satisfies GraphReferences)
    ),
    artifactRecordHandler((id) => (ISSUE.artifacts ?? []).find((one) => one.id === id)),
    ...documentSurfaceHandlers()
  );
});
afterEach(() => {
  cleanup();
  for (const stub of stubs) stub.mockRestore();
});

/** The page's stage at the address the router holds, for `issue`, inside the page's root, as the
 *  page's root draws it. */
function Page({ issue }: { issue: IssueDetails }): ReactNode {
  const { pathname, search } = useLocation();
  const route = parseIssuePath(pathname, search);
  if (route === undefined) throw new Error(`${pathname} names no route`);
  return (
    <div data-issue-page="">
      <ProvidersSlot issue={issue} route={route}>
        <StageSlot issue={issue} route={route} />
      </ProvidersSlot>
    </div>
  );
}

/** The fake room's editor, drawing the task as the real editor draws a block: an element of its
 *  own that names the block's id (`BLOCK_ID_ATTRIBUTE`), holding its words, in an editable that
 *  takes typing where the document does, and not where it takes none. Each focus of the editable
 *  is written to `focuses` with what it asked of the scroll. */
function blockRuntime(
  fake: FakeDocumentRuntime,
  focuses: (FocusOptions | undefined)[]
): DocumentRuntimeValue {
  return {
    ...fake.runtime,
    createEditor: async (root, options) => {
      const handle = await fake.runtime.createEditor(root, options);
      root.contentEditable = String(options.access === "edit");
      const block = document.createElement("div");
      block.setAttribute(BLOCK_ID_ATTRIBUTE, TASK);
      const words = document.createElement("p");
      words.textContent = TASK_WORDS;
      block.append(words);
      root.replaceChildren(block);
      const focus = root.focus.bind(root);
      root.focus = (asked) => {
        focuses.push(asked);
        focus(asked);
      };
      return handle;
    },
  };
}

/** The stage at `address` for `issue`, which the window holds as its own fragment as a browser
 *  does: the document's landing on a block reads the fragment from the window (`ProofDocument`'s
 *  `followBlockHash`), and a memory router leaves the window's untouched. The editor's focuses
 *  are written to `focuses`. Answers what takes the stage away and puts the fragment back. */
function drawAt(
  address: string,
  fake: FakeDocumentRuntime,
  issue: IssueDetails = ISSUE,
  focuses: (FocusOptions | undefined)[] = []
): () => void {
  const fragment = window.location.hash;
  window.history.replaceState(null, "", address.slice(address.indexOf("#")));
  const client = createQueryClient();
  const view = render(
    <MemoryRouter initialEntries={[address]}>
      <AppProviders client={client}>
        <DocumentRuntime.Provider value={blockRuntime(fake, focuses)}>
          <Page issue={issue} />
        </DocumentRuntime.Provider>
      </AppProviders>
    </MemoryRouter>
  );
  return () => {
    view.unmount();
    client.clear();
    window.history.replaceState(null, "", fragment || "/");
  };
}

/** What holds the focus, read as the browser row reads it: "the block" where the focus is on
 *  `blockId`'s block of the opened document or inside it, or on an element that holds the block
 *  with the selection's anchor inside the block - the editor, its caret in the block - and
 *  otherwise the element that holds it. */
function focusHolder(blockId: string): string {
  const block = document.querySelector(
    `[data-testid="opened-artifact"] [${BLOCK_ID_ATTRIBUTE}="${blockId}"]`
  );
  const active = document.activeElement;
  const anchor = window.getSelection()?.anchorNode ?? null;
  if (block !== null && active !== null) {
    if (block.contains(active)) return "the block";
    if (active.contains(block) && anchor !== null && block.contains(anchor)) return "the block";
  }
  if (active === null) return "nothing";
  return `${active.tagName.toLowerCase()} "${(active.textContent ?? "").trim().slice(0, 60)}"`;
}

/** Opens the tasks document at the address of its task for `issue`, and waits for the editor to
 *  be made over the room, whose landing then reaches the task. */
async function openOnTheTask(
  fake: FakeDocumentRuntime,
  issue: IssueDetails,
  focuses: (FocusOptions | undefined)[]
): Promise<() => void> {
  const undraw = drawAt(`/issues/${KEY}/artifacts/${TASKS.slug}#b-${TASK}`, fake, issue, focuses);
  await waitFor(() =>
    expect(
      screen.queryByTestId("opened-artifact"),
      "the address of a typed block of a document no node of the outline stands for opened no document"
    ).not.toBeNull()
  );
  await waitFor(() => expect(fake.connections).toHaveLength(1));
  await act(async () => fake.sync());
  await waitFor(() => expect(fake.editors).toHaveLength(1));
  return undraw;
}

test("an address to a block of a document the outline does not draw opens the document with the focus on that block", async () => {
  const fake = fakeDocumentRuntime({ text: "The tasks" });
  const focuses: (FocusOptions | undefined)[] = [];
  const undraw = await openOnTheTask(fake, ISSUE, focuses);
  try {
    await waitFor(() =>
      expect(focusHolder(TASK), "the focus is not on the referenced block").toBe("the block")
    );
    expect(document.activeElement, "the editor does not hold the focus").toBe(
      fake.editors[0]?.root ?? null
    );
    expect(
      window.getSelection()?.anchorNode?.textContent,
      "the editor's caret is not in the block's words"
    ).toBe(TASK_WORDS);
    expect(window.getSelection()?.anchorOffset, "the caret is not at the block's start").toBe(0);
    expect(
      focuses.map((asked) => asked?.preventScroll),
      "the focus scrolled the block away from where the landing put it"
    ).toEqual(focuses.map(() => true));
    expect(
      screen.queryByRole("tree", { name: CONTROL_LABELS.tree }),
      "the outline is drawn beside the document"
    ).toBeNull();
    expect(
      document.querySelector(`[${DOCUMENTS_LIST_ATTRIBUTE}]`),
      "Documents' list is drawn in place of the document"
    ).toBeNull();
  } finally {
    undraw();
  }
});

test("an address to a block of a closed issue's document, which takes no typing, opens it with the focus on the editor and its selection in the block", async () => {
  const fake = fakeDocumentRuntime({ text: "The tasks" });
  const focuses: (FocusOptions | undefined)[] = [];
  const undraw = await openOnTheTask(
    fake,
    { ...ISSUE, closed_at: "2026-01-01T00:00:00Z" },
    focuses
  );
  try {
    expect(fake.editors[0]?.access, "the closed issue's document takes typing").not.toBe("edit");
    await waitFor(() =>
      expect(focusHolder(TASK), "the focus is not on the referenced block").toBe("the block")
    );
    expect(
      focuses.map((asked) => asked?.preventScroll),
      "the focus scrolled the block away from where the landing put it"
    ).toEqual(focuses.map(() => true));
    // The tab index the editable took for the focus is dropped once the focus leaves it.
    const editable = fake.editors[0]?.root;
    expect(editable?.getAttribute("tabindex"), "the editable took no focus of its own").toBe("-1");
    act(() => {
      (document.activeElement as HTMLElement | null)?.blur();
    });
    expect(editable?.hasAttribute("tabindex"), "the editable kept its tab index").toBe(false);
  } finally {
    undraw();
  }
});

test("an address to a typed block the outline draws opens the outline on its node", async () => {
  const fake = fakeDocumentRuntime({ text: "The spec" });
  const undraw = drawAt(`/issues/${KEY}/artifacts/${SPEC_SLUG}#b-${STATEMENT}`, fake);
  try {
    await waitFor(() =>
      expect(focusedRow(), "the outline did not take the focus on the block's node").toBe(
        blockNodeId(SPEC_SLUG, STATEMENT)
      )
    );
    expect(screen.queryByTestId("opened-artifact"), "the address opened the document").toBeNull();
    expect(fake.editors, "a document drew an editor").toHaveLength(0);
  } finally {
    undraw();
  }
});
