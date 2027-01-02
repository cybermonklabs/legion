import { expect, spyOn } from "bun:test";
import type { Artifact, Ask, Comment, InboxRow, IssueDetails } from "@legion/contracts";
import type { ConnectionCallbacks } from "@legion/proof-editor/transport";
import { act, render, screen, waitFor } from "@testing-library/react";
import type { UserEvent } from "@testing-library/user-event";
import { type ReactNode, useEffect } from "react";
import { MemoryRouter, Route, Routes } from "react-router-dom";
import { commentThreadPage } from "../../__tests__/comment-fixture";
import { documentPage } from "../../__tests__/document-page";
import { fakeDocumentRuntime } from "../../__tests__/document-runtime";
import { RegisterDocument } from "../../__tests__/draft-matrix-fixture";
import { afterFrameAndTasks } from "../../__tests__/frames";
import { answerIssuePageReads } from "../../__tests__/issue-page-reads";
import { signedInHolding } from "../../__tests__/issue-picks";
import { expectReplaced } from "../../__tests__/kept-page";
import { ApiError, api } from "../../api/client";
import { DocumentRuntime } from "../doc/runtime";
import { DocumentPage } from "../document/DocumentPage";
import { mockAskReads } from "../inbox/inbox-fixture";
import { IssuePage } from "../issue/IssuePage";
import { IssueOutlinePage } from "../issue-page/IssueOutlinePage";
import { MarginSlotProvider, useMarginDrawerState } from "../issue-page/margin-slot";
import { AppProviders, stubReads, stubViewRowReads } from "../issue-page/slots/stage-fixtures";
import { DocumentList } from "../project/DocumentList";
import { DocumentsHeadEnd } from "../project/ProjectPage";
import { Margin } from "./Margin";
import { issue, specArtifact } from "./margin-fixture";

const WHOLE_PAGES = {
  "a project document": "/projects/CORE/documents/spec",
  "a project's Documents": "/projects/CORE/documents",
  "the new issue page": "/issues/CORE-1",
  "the old issue page": "/issues/CORE-1/activity",
} as const;

export type WholePage = keyof typeof WHOLE_PAGES;

type Reread = "page" | "comments" | "artifacts";

export type RereadOf = Reread | "page and comments" | "page and artifacts";

export const projectDocument: Artifact = { ...specArtifact, issue_key: null, primary: false };

function DetailsOpen({
  children,
  issueKey,
}: {
  readonly children: ReactNode;
  readonly issueKey: string;
}): ReactNode {
  const drawer = useMarginDrawerState(issueKey);
  const { setOpen } = drawer;
  useEffect(() => setOpen(true, "reader"), [setOpen]);
  return (
    <MarginSlotProvider drawer={drawer} drawsSlot>
      <RegisterDocument />
      {children}
    </MarginSlotProvider>
  );
}

export function openWholePage(
  page: WholePage,
  {
    address = WHOLE_PAGES[page],
    answers = () => [],
    asks = [],
    comments = [],
    document = projectDocument,
    of = issue,
  }: {
    readonly address?: string;
    readonly answers?: () => { mockRestore(): void }[];
    readonly asks?: Ask[];
    readonly comments?: Comment[];
    readonly document?: Artifact;
    readonly of?: IssueDetails;
  } = {}
) {
  const documents = [...(of.artifacts ?? []), document];
  answerIssuePageReads((id) => documents.find((each) => each.id === id));
  const rereads = {
    artifacts: [
      spyOn(api, "listArtifacts").mockResolvedValue(of.artifacts ?? []),
      spyOn(api, "listProjectArtifacts").mockResolvedValue(documentPage([document])),
    ],
    comments: [
      spyOn(api, "listArtifactComments").mockResolvedValue(comments),
      spyOn(api, "listComments").mockResolvedValue(comments),
      spyOn(api, "listCommentThreads").mockResolvedValue(commentThreadPage(comments)),
    ],
    page: [
      spyOn(api, "getIssue").mockResolvedValue(of),
      spyOn(api, "getProjectArtifact").mockResolvedValue(document),
      ...(page === "a project document"
        ? [spyOn(api, "getArtifactWithVersions").mockResolvedValue(document)]
        : []),
    ],
  };
  const restoreReads = stubViewRowReads([
    ...stubReads(),
    spyOn(api, "listIssueAsks").mockResolvedValue(
      asks.map((ask) => ({ ...ask, last_reply: null }))
    ),
    mockAskReads(asks as InboxRow[]),
    ...Object.values(rereads).flat(),
    spyOn(api, "getArtifactSubscribers").mockResolvedValue({ rows: [] }),
    spyOn(api, "getCommentBody").mockImplementation(async (id) => ({
      answer: { blocks: [], body: comments[0]?.body ?? "", id, indexed: false },
      etag: '"0"',
    })),
    spyOn(api, "getInbox").mockResolvedValue([]),
    spyOn(api, "getIssueCollaborators").mockResolvedValue({
      agents: [],
      issue_key: of.key,
      legion_registry: "ok",
      people: [],
    }),
    spyOn(api, "getIssueEvents").mockResolvedValue([]),
    spyOn(api, "getIssueSubscribers").mockResolvedValue({ rows: [] }),
    spyOn(api, "getMyState").mockResolvedValue({}),
    spyOn(api, "listAgentStates").mockResolvedValue([]),
    spyOn(api, "listAgents").mockResolvedValue([]),
    spyOn(api, "listArtifactAsks").mockResolvedValue(asks),
    spyOn(api, "listHandoffs").mockResolvedValue([]),
    spyOn(api, "listIssueAskThreads").mockResolvedValue([]),
    spyOn(api, "listIssues").mockResolvedValue([]),
    spyOn(api, "listProjects").mockResolvedValue([]),
    ...answers(),
  ]);
  const restoreNegated = answerNegatedQueries();
  const reread = Promise.withResolvers<never>();
  const client = signedInHolding();
  const runtime = fakeDocumentRuntime({ text: "why?" });
  const synced = new Set<ConnectionCallbacks>();
  const beside = (
    <>
      <main>
        <Routes>
          <Route
            element={
              <>
                <DocumentsHeadEnd blockedOnYou={undefined} project="CORE" />
                <DocumentList project="CORE" />
              </>
            }
            path="/projects/:key/documents"
          />
          <Route element={<DocumentPage />} path="/projects/:key/documents/:slug" />
          <Route
            element={page === "the new issue page" ? <IssueOutlinePage /> : <IssuePage />}
            path="/issues/:key/*"
          />
        </Routes>
      </main>
      <Margin />
    </>
  );
  const view = render(
    <MemoryRouter initialEntries={[address]}>
      <DocumentRuntime.Provider value={runtime.runtime}>
        <AppProviders client={client}>
          {page === "the new issue page" ? (
            <DetailsOpen issueKey={of.key}>{beside}</DetailsOpen>
          ) : (
            beside
          )}
        </AppProviders>
      </DocumentRuntime.Provider>
    </MemoryRouter>
  );
  return {
    client,
    holdRereads: (named: RereadOf) => {
      for (const each of named.split(" and ") as Reread[]) {
        for (const read of rereads[each]) read.mockReturnValue(reread.promise);
      }
    },
    refuseRereads: (status: number) =>
      act(async () => {
        reread.reject(new ApiError(status, { error: "not yours" }));
        await reread.promise.catch(() => undefined);
      }),
    restore: () => {
      view.unmount();
      client.clear();
      restoreNegated();
      restoreReads();
    },
    syncDocuments: async () => {
      await waitFor(() => {
        if (runtime.callbacks.length === 0) throw new Error("no document is connected yet");
      });
      await act(async () => {
        for (const callbacks of runtime.callbacks) {
          if (synced.has(callbacks)) continue;
          synced.add(callbacks);
          callbacks.onSynced();
        }
      });
    },
  };
}

function answerNegatedQueries(): () => void {
  const { matchMedia } = window;
  window.matchMedia = (query) => {
    const negated = /^not all and (.+)$/.exec(query)?.[1];
    if (negated === undefined) return matchMedia(query);
    const list = matchMedia(negated);
    return { ...list, matches: !list.matches, media: query };
  };
  return () => {
    window.matchMedia = matchMedia;
  };
}

export async function pressFromKeys(user: UserEvent, control: HTMLElement): Promise<void> {
  act(() => control.focus());
  await user.keyboard("{Enter}");
}

function refusedWords(page: WholePage, of: RereadOf): string {
  if (of === "comments") return "Could not load this document's comments.";
  if (of !== "artifacts") return "Could not load this document.";
  return page === "a project's Documents"
    ? "Could not load documents."
    : "Could not load artifacts.";
}

export async function expectFocusAtError(
  page: WholePage,
  of: RereadOf,
  status: number
): Promise<void> {
  const part = of === "comments" || of === "artifacts";
  if (part || (page === "a project document" && status !== 404)) {
    const words = refusedWords(page, of);
    await screen.findByText(words);
    await afterFrameAndTasks();
    expectReplaced(words);
    return;
  }
  const name = page === "a project document" ? "Back to CORE documents" : "Back to inbox";
  const back = await screen.findByRole("link", { name });
  await afterFrameAndTasks();
  expect(focusAt(back, "the error's link")).toBe("the error's link");
}

export function focusAt(control: Element, named: string): string {
  const focused = document.activeElement;
  if (focused === control) return named;
  const words = focused?.getAttribute("aria-label") ?? focused?.textContent ?? "";
  return focused === document.body ? "the page body" : `${focused?.tagName} "${words}"`;
}
