import { expect, type Mock, spyOn } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { type RenderResult, render, waitFor } from "@testing-library/react";
import { HttpResponse, http } from "msw";
import type { ReactNode } from "react";
import {
  createPath,
  MemoryRouter,
  type NavigateFunction,
  type Navigator,
  Router,
  useLocation,
  useNavigate,
} from "react-router-dom";

import { answerRequests } from "../../../__tests__/network";
import { ApiError, api } from "../../../api/client";
import type { IssueDetails } from "../../../api/types";
import { answerTreeRead } from "../../conversation-tree/tree-fixtures";
import { KEY } from "../../decision-card/decision-fixture";
import { MarginProvider } from "../../margin/margin-context";
import { DESKTOP_WIDTH, stubViewport } from "../../margin/margin-fixture";
import { parseIssuePath } from "../../refs/page-routes";
import { ReferenceNamesProvider } from "../../refs/reference-names";
import { KeymapProvider } from "../../shell/KeymapProvider";
import { decisionsRead, issueDetails } from "../decisions-filter/decisions-fixtures";
import { presetPath } from "../issue-address";
import type { Preset } from "../page-words";
import { FollowingReaderActsProvider } from "../reader-acts";
import { FAILED_READ_RETRY } from "../tree-focus";
import { ProvidersSlot } from "./providers";
import { type SlotsFilled, StageSlot, type ViewSlots } from "./stage";
import { ViewRowSlot } from "./view-row";

const NO_NAVIGATION: Navigator = {
  createHref: (to) => (typeof to === "string" ? to : createPath(to)),
  go: () => {},
  push: () => {},
  replace: () => {},
};

interface StageViews {
  readonly filled?: SlotsFilled;
  readonly views?: ViewSlots;
}

interface StageProps extends StageViews {
  readonly held: { navigate?: NavigateFunction };
  readonly issue: IssueDetails;
}

export function AddressedStage({ filled, held, issue, views }: StageProps): ReactNode {
  const { pathname, search } = useLocation();
  held.navigate = useNavigate();
  const route = parseIssuePath(pathname, search);
  if (route === undefined) throw new Error(`${pathname} names no route`);
  return (
    <ProvidersSlot issue={issue} route={route}>
      <StageSlot filled={filled} issue={issue} route={route} views={views} />
    </ProvidersSlot>
  );
}

export function ViewRowAndStage({
  children,
  issue,
  located,
  views,
}: {
  readonly children?: ReactNode;
  readonly issue: IssueDetails;
  readonly located?: string[];
  readonly views?: ViewSlots;
}): ReactNode {
  const { pathname, search } = useLocation();
  located?.push(pathname);
  const route = parseIssuePath(pathname, search);
  if (route === undefined) throw new Error(`${pathname} names no route`);
  return (
    <ProvidersSlot issue={issue} route={route}>
      <ViewRowSlot issue={issue} route={route} />
      <StageSlot issue={issue} route={route} views={views} />
      {children}
    </ProvidersSlot>
  );
}

export function stubViewRowReads(reads: { mockRestore(): void }[] = stubReads()): () => void {
  let restoreReplies: (() => void) | undefined;
  let restoreViewport: (() => void) | undefined;
  const restore = () => {
    try {
      restoreViewport?.();
    } finally {
      try {
        restoreReplies?.();
      } finally {
        for (const read of reads) read.mockRestore();
      }
    }
  };
  try {
    const replies = spyOn(api, "listMyReplies").mockResolvedValue({
      as_of: "2026-10-12T00:00:00Z",
      limit: 0,
      offset: 0,
      rows: [],
      total: 0,
    });
    restoreReplies = () => replies.mockRestore();
    restoreViewport = stubViewport(DESKTOP_WIDTH);
    return restore;
  } catch (error) {
    restore();
    throw error;
  }
}

export function AppProviders({
  children,
  client,
}: {
  readonly children: ReactNode;
  readonly client: QueryClient;
}): ReactNode {
  return (
    <QueryClientProvider client={client}>
      <KeymapProvider>
        <MarginProvider>
          <FollowingReaderActsProvider>
            <ReferenceNamesProvider>{children}</ReferenceNamesProvider>
          </FollowingReaderActsProvider>
        </MarginProvider>
      </KeymapProvider>
    </QueryClientProvider>
  );
}

function ProvidedStage({
  client,
  ...stage
}: StageProps & { readonly client: QueryClient }): ReactNode {
  return (
    <AppProviders client={client}>
      <AddressedStage {...stage} />
    </AppProviders>
  );
}

export function drawStage(
  after: string,
  {
    client = new QueryClient({ defaultOptions: { queries: { retry: false } } }),
    held = {},
    issue = issueDetails(),
    preset = "decisions",
  }: {
    client?: QueryClient;
    held?: { navigate?: NavigateFunction };
    issue?: IssueDetails;
    preset?: Preset;
  } = {}
): RenderResult {
  return render(
    <MemoryRouter initialEntries={[`${presetPath(KEY, preset)}${after}`]}>
      <ProvidedStage client={client} held={held} issue={issue} />
    </MemoryRouter>
  );
}

export function renderAtBrowserEntry(
  address: string,
  children: ReactNode
): RenderResult & { readonly follow: (to: string) => void } {
  const draw = (at: string): ReactNode => (
    <Router location={at} navigator={NO_NAVIGATION}>
      {children}
    </Router>
  );
  const view = render(draw(address));
  return { ...view, follow: (to) => view.rerender(draw(to)) };
}

export function drawAtBrowserEntry(
  address: string,
  issue: IssueDetails,
  stage: StageViews = {}
): RenderResult & { readonly follow: (to: string) => void } {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  return renderAtBrowserEntry(
    address,
    <ProvidedStage {...stage} client={client} held={{}} issue={issue} />
  );
}

export function drawnSlot(view: RenderResult): string {
  const { container } = view;
  if (container.querySelector("[data-issue-body]") !== null) return "the body";
  const drawn = container.querySelector(
    "[data-decisions-body], [data-plan-body], [data-spec-body], [data-verification-body], [data-stand-in-view]"
  );
  return drawn === null ? "nothing" : "the view";
}

export function focusedRow(): string | undefined {
  return document.activeElement?.closest<HTMLElement>("[data-node-row]")?.dataset.nodeId;
}

export async function rowTakesFocus(
  view: RenderResult,
  selector: string,
  what: string
): Promise<HTMLElement> {
  return await waitFor(() => {
    const row = view.container.querySelector<HTMLElement>(selector);
    expect(row, `${what} drew no such row; the stage drew ${drawnSlot(view)}`).not.toBeNull();
    expect(
      row,
      `${what} left the focus on ${focusedRow() ?? document.activeElement?.tagName}`
    ).toHaveFocus();
    return row as HTMLElement;
  });
}

export const REFUSED = new ApiError(503, { code: "UNAVAILABLE", error: "the read is refused" });

export async function retryTakesFocus(
  view: RenderResult,
  message: string,
  what: string
): Promise<void> {
  await waitFor(() => {
    const line = [...view.container.querySelectorAll("[data-issue-body] [data-failed-read]")].find(
      (each) => each.textContent?.includes(message)
    );
    expect(
      line,
      `${what} drew no line "${message}"; the stage drew ${drawnSlot(view)}`
    ).toBeDefined();
    expect(
      line?.querySelector(FAILED_READ_RETRY),
      `${what} left the focus on ${focusedRow() ?? document.activeElement?.tagName}`
    ).toHaveFocus();
  });
}

export async function goneLineTakesFocus(view: RenderResult, what: string): Promise<void> {
  await waitFor(() =>
    expect(
      view.queryByRole("heading", { name: "Comment not found" }),
      `${what} left the focus on ${focusedRow() ?? document.activeElement?.tagName}; the stage drew ${drawnSlot(view)}`
    ).toHaveFocus()
  );
}

export const GONE_COMMENT = "5f0c2a9e-7d41-4b8a-9c3e-2e6d1b7a4c90";

export function commentGone(): Mock<typeof api.getComment> {
  return spyOn(api, "getComment").mockRejectedValue(
    new ApiError(404, { code: "NOT_FOUND", error: "no such comment" })
  );
}

export function answerTodaysConversation(): void {
  answerRequests(
    http.get("/api/v1/issues/:key/asks", () => HttpResponse.json([])),
    http.get("/api/v1/issues/:key/comments", () => HttpResponse.json([])),
    http.get("/api/v1/issues/:key/events", () => HttpResponse.json([])),
    http.get("/api/v1/issues/:key/handoffs", () => HttpResponse.json([]))
  );
}

export function stubReads({ results = true } = {}): { mockRestore(): void }[] {
  return [
    spyOn(api, "getIssueCoverage").mockResolvedValue({
      gaps: [],
      has_plan: false,
      issue: KEY,
      requirements: [],
      spec_artifact_id: "",
    }),
    spyOn(api, "getIssueDecisions").mockResolvedValue(decisionsRead([])),
    ...(results
      ? [
          spyOn(api, "getIssueResults").mockResolvedValue({
            checks: [],
            issue: KEY,
            verification_artifact_id: "",
          }),
        ]
      : []),
    spyOn(api, "getIssueReferences").mockResolvedValue({ members: [], truncated: false }),
    spyOn(api, "listIssueAsks").mockResolvedValue([]),
    spyOn(api, "listComments").mockResolvedValue([]),
    spyOn(api, "listIssueMessages").mockResolvedValue([]),
    spyOn(api, "getArtifactBlocks").mockResolvedValue([]),
    spyOn(api, "whoAmI").mockResolvedValue({ event_head: "0", kind: "user", login: "alice" }),
    spyOn(api, "getReferenceTargets").mockResolvedValue({ targets: [] }),
    spyOn(api, "listSteps").mockResolvedValue({ issue: KEY, tasks: [] }),
    spyOn(api, "getMyState").mockResolvedValue({}),
    answerTreeRead(),
  ];
}
