import { afterEach, beforeAll, expect, spyOn, test } from "bun:test";
import { QueryClientProvider } from "@tanstack/react-query";
import { act, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { http } from "msw";
import type { ReactNode } from "react";
import { MemoryRouter, useLocation } from "react-router-dom";

import { displayTree } from "../../__tests__/display-trees";
import { answerRequests } from "../../__tests__/network";
import { ApiError, api } from "../../api/client";
import { artifactBlocksQuery, issueQuery } from "../../api/queries";
import { DispatchQueryClient } from "../../api/query-client";
import type {
  ArtifactBlock,
  CheckBlock,
  DisplayTree,
  IssueDetails,
  ReferenceTarget,
} from "../../api/types";
import { artifact, issueDetails } from "../issue-page/decisions-filter/decisions-fixtures";
import { VERIFICATION_WORDS } from "../issue-page/page-words";
import { check } from "../issue-page/verification-filter/verification-fixtures";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { ReferenceNamesProvider } from "../refs/reference-names";
import { buildDispatchReference } from "../refs/routes";
import { KeymapProvider } from "../shell/KeymapProvider";
import ConversationTreeTab from "./ConversationTreeTab";
import type { ConversationNode, ConversationPage } from "./conversation-wire";
import { FIRST_PAINT_WAIT_MS } from "./tree-first-paint";
import {
  conversationPage,
  IDS,
  KEY,
  onShortWait,
  READ_MARK_ANSWERS,
  treeNode,
  withShortWait,
} from "./tree-fixtures";
import { treeChecks } from "./tree-in-short";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

afterEach(() => {
  window.localStorage.clear();
});

const SENTENCES = ["What this is.", "Why it matters.", "What is different when done."];
const NEVER_MS = 60_000;
const SHORT_MS = 300;
const SEEN = { timeout: 3_000 } as const;

const SPEC = artifact("artifact-spec", "spec", true);

const SUMMARY_REF = buildDispatchReference({
  block: { id: "summary" },
  key: KEY,
  kind: "artifact",
  slug: SPEC.slug,
});

function block(id: string, type: string): ArtifactBlock {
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

const requirement = treeNode({ id: IDS.r1, kind: "requirement", text: "The page draws a row." });
const served = `dispatch://requirement/${IDS.r1}`;

function checkNode(id: string, partial: Partial<ConversationNode> = {}): ConversationNode {
  return treeNode({ id, kind: "check", serves: [served], text: `Check ${id}.`, ...partial });
}

interface Reads {
  readonly blocks?: readonly ArtifactBlock[];
  readonly checks?: readonly CheckBlock[];
  readonly pages?: readonly ConversationPage[];
  readonly pageHeld?: Promise<void>;
  readonly summaryHeld?: Promise<void>;
  readonly againHeld?: Promise<void>;
  readonly refusedOnce?: boolean;
}

interface Tab {
  readonly client: DispatchQueryClient;
  readonly container: HTMLElement;
  readonly treeReads: () => number;
  readonly targetReads: () => number;
  readonly show: (visible: boolean) => void;
}

function Where(): ReactNode {
  const { pathname, search } = useLocation();
  return <output data-testid="where">{`${pathname}${search}`}</output>;
}

async function withTab(reads: Reads, body: (tab: Tab) => Promise<void>): Promise<void> {
  const pages = reads.pages ?? [conversationPage([requirement, checkNode(IDS.c1)])];
  const issue: IssueDetails = issueDetails();
  const client = new DispatchQueryClient({
    defaultOptions: {
      mutations: { retry: false },
      queries: reads.refusedOnce
        ? { retry: (count: number) => count < 1, retryDelay: SHORT_MS }
        : { retry: false },
    },
  });
  client.setQueryData(["whoami"], { event_head: "0", kind: "user", login: "alice" });
  client.setQueryData(issueQuery(KEY).queryKey, issue);
  answerRequests(
    http.get("/api/v1/issues/:key/asks", () => Response.json([])),
    ...READ_MARK_ANSWERS
  );
  let treeReads = 0;
  let targetReads = 0;
  const get = spyOn(api, "get").mockImplementation((async (
    path: string,
    _params: unknown,
    query?: { cursor?: string }
  ) => {
    if (path !== "/api/v2/issues/{key}/tree") throw new ApiError(404, { code: "NOT_FOUND" });
    treeReads += 1;
    const at = query?.cursor === undefined ? 0 : Number(query.cursor);
    if (at > 0) await reads.pageHeld;
    return pages[at];
  }) as never);
  const blocks = spyOn(api, "getArtifactBlocks").mockImplementation(
    (async () => reads.blocks ?? [block("summary", "callout"), block("r1", "requirement")]) as never
  );
  const results = spyOn(api, "getIssueResults").mockImplementation((async () => ({
    checks: [...(reads.checks ?? [])],
    issue: KEY,
    verification_artifact_id: "artifact-verification",
  })) as never);
  const targets = spyOn(api, "getReferenceTargets").mockImplementation((async (
    refs: readonly string[]
  ) => {
    targetReads += 1;
    if (reads.refusedOnce && targetReads === 1) throw new ApiError(503, { code: "UNAVAILABLE" });
    await (targetReads > 1 ? reads.againHeld : reads.summaryHeld);
    const summary = (ref: string): ReferenceTarget => ({
      gone: false,
      kind: "block",
      name: SENTENCES.join(" "),
      ref,
      text_tree: displayTree(SENTENCES.join(" ")) as DisplayTree,
    });
    return { targets: refs.filter((ref) => ref === SUMMARY_REF).map(summary) };
  }) as never);
  const drawing = (visible: boolean) => (
    <MemoryRouter initialEntries={[`/issues/${KEY}/conversation?conversation=tree`]}>
      <QueryClientProvider client={client}>
        <ReferenceNamesProvider>
          <KeymapProvider>
            <ConversationTreeTab isClosed={false} issueKey={KEY} visible={visible} />
            <Where />
          </KeymapProvider>
        </ReferenceNamesProvider>
      </QueryClientProvider>
    </MemoryRouter>
  );
  const view = render(drawing(true));
  try {
    await body({
      client,
      container: view.container,
      show: (visible) => view.rerender(drawing(visible)),
      targetReads: () => targetReads,
      treeReads: () => treeReads,
    });
  } finally {
    view.unmount();
    await act(() => Bun.sleep(0));
    for (const spy of [get, blocks, results, targets]) spy.mockRestore();
  }
}

const rows = ({ container }: Tab) => container.querySelectorAll("[data-tree-row]");
const sections = ({ container }: Tab) => [
  ...container.querySelectorAll<HTMLElement>("[data-testid=issue-three-things]"),
];
const aboveRows = (tab: Tab) => sections(tab).find((section) => section.closest("aside") === null);
const inPane = (tab: Tab) =>
  sections(tab).find((section) => section.closest("[data-tree-map-pane]") !== null);
const map = ({ container }: Tab) => container.querySelector("[data-tree-map-pane] [data-tree-map]");
const sentences = (section: HTMLElement | undefined) =>
  [...(section?.querySelectorAll("li [data-author-text]") ?? [])].map((li) => li.textContent);
const number = (section: HTMLElement | undefined) =>
  section?.querySelector('[data-brief-row="verification"] [data-brief-total]')?.textContent ?? "";

test("the rows wait for In short, which stands in their first paint above them and in the pane with the summary's sentences", async () => {
  const summary = Promise.withResolvers<void>();
  await withShortWait(FIRST_PAINT_WAIT_MS, NEVER_MS, () =>
    withTab({ summaryHeld: summary.promise }, async (tab) => {
      await waitFor(() => expect(tab.targetReads()).toBe(1), SEEN);
      await act(() => Bun.sleep(SHORT_MS));
      expect(rows(tab), "a row is drawn before In short settles").toHaveLength(0);
      await act(async () => summary.resolve());
      await waitFor(() => expect(rows(tab).length).toBeGreaterThan(0), SEEN);
      const above = aboveRows(tab);
      expect(sentences(above)).toEqual(SENTENCES);
      expect(sentences(inPane(tab))).toEqual(SENTENCES);
      const outline = tab.container.querySelector("[role=tree]");
      const before =
        above !== undefined && outline !== null
          ? above.compareDocumentPosition(outline) & Node.DOCUMENT_POSITION_FOLLOWING
          : 0;
      expect(before, "In short stands above the outline").not.toBe(0);
    })
  );
});

test("the rows draw without In short when it has not settled at the end of the first paint's wait; it comes in at the tab's next opening", async () => {
  const summary = Promise.withResolvers<void>();
  await onShortWait(FIRST_PAINT_WAIT_MS, SHORT_MS, () =>
    withTab({ summaryHeld: summary.promise }, async (tab) => {
      await waitFor(() => expect(tab.targetReads()).toBe(1), SEEN);
      await act(() => Bun.sleep(SHORT_MS / 3));
      expect(rows(tab), "a row is drawn before the wait is over").toHaveLength(0);
      await waitFor(() => expect(rows(tab).length).toBeGreaterThan(0), SEEN);
      expect(map(tab), "the pane draws no Contents").not.toBeNull();
      expect(sections(tab), "In short is drawn without its reads").toHaveLength(0);
      await act(async () => summary.resolve());
      await act(() => Bun.sleep(SHORT_MS));
      expect(sections(tab), "In short comes in over rows already drawn").toHaveLength(0);
      await act(async () => tab.show(false));
      await act(async () => tab.show(true));
      await waitFor(() => expect(sentences(aboveRows(tab))).toEqual(SENTENCES), SEEN);
      expect(sentences(inPane(tab))).toEqual(SENTENCES);
    })
  );
});

test("a summary read that fails once holds the rows while it is read again, and In short stands in their first paint", async () => {
  await withShortWait(FIRST_PAINT_WAIT_MS, NEVER_MS, () =>
    withTab({ refusedOnce: true }, async (tab) => {
      await waitFor(() => expect(tab.targetReads()).toBe(1), SEEN);
      await act(() => Bun.sleep(SHORT_MS / 3));
      expect(rows(tab), "a row is drawn while the summary is read again").toHaveLength(0);
      await waitFor(() => expect(rows(tab).length).toBeGreaterThan(0), SEEN);
      expect(tab.targetReads()).toBe(2);
      expect(sentences(aboveRows(tab))).toEqual(SENTENCES);
    })
  );
});

test("rows drawn with In short stay when its reads start again", async () => {
  await withShortWait(FIRST_PAINT_WAIT_MS, NEVER_MS, () =>
    withTab({ againHeld: new Promise(() => {}) }, async (tab) => {
      await waitFor(() => expect(sentences(aboveRows(tab))).toEqual(SENTENCES), SEEN);
      const drawn = rows(tab).length;
      const blocks = [block("summary-2", "callout"), block("r1", "requirement")];
      await act(async () => tab.client.setQueryData(artifactBlocksQuery(SPEC.id).queryKey, blocks));
      await waitFor(() => expect(tab.targetReads()).toBe(2), SEEN);
      await act(() => Bun.sleep(SHORT_MS));
      expect(rows(tab), "the rows go while In short reads again").toHaveLength(drawn);
    })
  );
});

test("a spec with no summary draws In short's heading and two rows, with no sentence", async () => {
  await withTab({ blocks: [block("r1", "requirement")] }, async (tab) => {
    await waitFor(() => expect(rows(tab).length).toBeGreaterThan(0));
    const above = aboveRows(tab);
    expect(above?.querySelector("ul")).toBeNull();
    expect(above?.querySelectorAll("[data-brief-row]")).toHaveLength(2);
    expect(tab.targetReads()).toBe(0);
  });
});

test("In short's rows open the page's own Plan and Verification tabs, keeping the tree switch", async () => {
  const user = userEvent.setup();
  await withTab({}, async (tab) => {
    await waitFor(() => expect(aboveRows(tab)).toBeDefined());
    const where = () => screen.getByTestId("where").textContent;
    const row = (filter: string) => {
      const found = within(aboveRows(tab) ?? document.body)
        .getAllByRole("button")
        .find((one) => one.getAttribute("data-brief-row") === filter);
      if (found === undefined) throw new Error(`In short draws no ${filter} row`);
      return found;
    };
    await user.click(row("plan"));
    expect(where()).toBe(`/issues/${KEY}/plan?conversation=tree`);
    await user.click(row("verification"));
    expect(where()).toBe(`/issues/${KEY}/verification?conversation=tree`);
  });
});

test("the number counts the checks of every page of the tree and the document's, once each", async () => {
  const second = Promise.withResolvers<void>();
  const pages = [
    conversationPage([requirement, checkNode(IDS.c1, { block_id: "c9" })], { cursor: "1" }),
    conversationPage([checkNode(IDS.c2)]),
  ];
  const checks = [check({ block_id: "c9" }), check({ block_id: "c8" })];
  await withTab({ checks, pageHeld: second.promise, pages }, async (tab) => {
    await waitFor(() => expect(tab.treeReads()).toBe(2));
    await act(() => Bun.sleep(SHORT_MS));
    expect(rows(tab), "no row stands while a page is out").toHaveLength(0);
    expect(sections(tab), "no number stands while a page is out").toHaveLength(0);
    await act(async () => second.resolve());
    await waitFor(() => expect(number(aboveRows(tab))).toBe(`3 ${VERIFICATION_WORDS.check_many}`));
  });
});

test("the tree's checks are the ones the Verification tab draws, and none while a page is out", () => {
  const other = treeNode({ id: IDS.r2, kind: "requirement", text: "Another row." });
  const both = checkNode(IDS.c1, {
    block_id: "c1",
    serves: [served, `dispatch://requirement/${IDS.r2}`],
  });
  const rejected = checkNode(IDS.c2, { state: "rejected" });
  const alone = treeNode({ id: IDS.constraint, kind: "check", text: "Serves nothing." });
  const read = (cursor: string | null) => ({
    pageParams: [null],
    pages: [conversationPage([requirement, other, both, rejected, alone], { cursor })],
  });
  expect(treeChecks(read(null))).toEqual([{ block: "c1" }]);
  expect(treeChecks(read("1"))).toBeUndefined();
});
