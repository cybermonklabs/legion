import { beforeAll, expect, type Mock, mock, spyOn, test } from "bun:test";
import { EditorState, EditorView, Schema } from "@legion/proof-editor/testing";
import {
  onlineManager,
  QueryClient,
  QueryClientProvider,
  useQueries,
  useQuery,
} from "@tanstack/react-query";
import { act, type RenderResult, render, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import type { ReactNode } from "react";
import { MemoryRouter, type NavigateFunction, useLocation } from "react-router-dom";

import { codeHighlightsSettled } from "../../../__tests__/code-highlights";
import { type HeldNotifications, holdNotifications } from "../../../__tests__/commits";
import { displayTree } from "../../../__tests__/display-trees";
import { nextFrame } from "../../../__tests__/frames";
import { installIntersectionObserver } from "../../../__tests__/intersection-observer";
import { installResizeObserver } from "../../../__tests__/scroll-box";
import { api } from "../../../api/client";
import {
  artifactBlocksQuery,
  issueAsksQuery,
  issueCoverageQuery,
  issueResultsQuery,
  whoAmIQuery,
} from "../../../api/queries";
import type {
  Actor,
  CheckBlock,
  Decision,
  DecisionLink,
  IssueCheckResults,
  IssueCoverage,
  IssueDecisions,
  IssueDetails,
} from "../../../api/types";
import { SCROLLER_LABELS } from "../../../components/scroller-labels";
import { pageFocusedRow } from "../../../theme/classes";
import { KEY } from "../../decision-card/decision-fixture";
import { issueDecisionsQuery } from "../../doc/spec-marks";
import { MarginProvider } from "../../margin/margin-context";
import { warmMarkdownRenderer } from "../../refs/markdown-engine";
import {
  type PublishedReferences,
  ReferenceNamesProvider,
  usePublishReferenceNames,
} from "../../refs/reference-names";
import { KeymapProvider } from "../../shell/KeymapProvider";
import { useKeymapScope } from "../../shell/keymap";
import { measureNearWords } from "../clamp-fixtures";
import { artifact, issueTree, node, openAsk, READER } from "../decisions-filter/decisions-fixtures";
import { conversationPath } from "../decisions-filter/decisions-parts";
import { DocumentStage, DocumentStages } from "../document-stage";
import { FocusedNodeProvider, useFocusedNode } from "../focused-node";
import type { BriefCounts } from "../IssueThreeThings";
import type { OutlineRequest } from "../IssueTree";
import { presetPath } from "../issue-address";
import { buildIssueTree, type TreeNode } from "../issue-tree";
import { shortDay } from "../node-time";
import { TWO_THREADS } from "../outline-fixtures";
import { OutlineRequestProvider } from "../outline-request";
import { AUTHOR_TEXT_ATTRIBUTE, KEY_REPORTS } from "../page-structure";
import {
  CONTROL_LABELS,
  EMPTY_STATE_LINES,
  GAP_WORDS,
  NODE_TYPE_NAMES,
  SPEC_WORDS,
  STATE_LINES,
  VERIFICATION_WORDS,
} from "../page-words";
import { presetView } from "../presets";
import { publishedNames } from "../projection-fixture";
import { ViewStage } from "../slots/stage";
import { drawStage } from "../slots/stage-fixtures";
import { nodeRowSelectorOf } from "../tree-focus";
import { decisionBehind } from "../tree-keys";
import { NO_FAILED_READS } from "../tree-read-state";
import { issueCommentsQuery, issueMessagesQuery, treeDocumentIds } from "../useIssueTree";
import type { OnEditing } from "../useNodeEditing";
import { check, checkNode, result } from "../verification-filter/verification-fixtures";
import { overflowing, wordsScrollSheet } from "../words-scroll-fixtures";
import { SpecFilterBody } from "./SpecFilterBody";
import {
  answeredAsk,
  askRead,
  coverageRead,
  decision,
  decisionNode,
  decisionsRead,
  issueDetails,
  shaped,
  statement,
  statementRef,
} from "./spec-fixtures";

function IssueScope(): ReactNode {
  useKeymapScope("issue");
  return null;
}

function Named({
  children,
  published,
}: {
  children: ReactNode;
  published: PublishedReferences;
}): ReactNode {
  usePublishReferenceNames(published);
  return children;
}

function FocusedProbe(): ReactNode {
  const focused = useFocusedNode();
  return <output data-focused-node={focused?.id ?? ""} data-focused-type={focused?.type ?? ""} />;
}

function LocationProbe(): ReactNode {
  const { hash, pathname, search } = useLocation();
  return <output data-location={`${pathname}${search}${hash}`} />;
}

function locationOf(view: RenderResult): string {
  return view.container.querySelector("[data-location]")?.getAttribute("data-location") ?? "";
}

function TreeReads({ issue }: { issue: IssueDetails }): ReactNode {
  useQuery(issueCoverageQuery(issue.key));
  useQuery(issueDecisionsQuery(issue.key, true));
  useQuery(issueResultsQuery(issue.key));
  useQuery(issueAsksQuery(issue.key));
  useQueries({ queries: treeDocumentIds(issue).map((id) => artifactBlocksQuery(id)) });
  return null;
}

type ReadState = "answered" | "failed" | "out";

function answerAs<T>(state: ReadState, value: T): Promise<T> {
  if (state === "answered") return Promise.resolve(value);
  if (state === "failed") return Promise.reject(new Error("offline"));
  return new Promise<never>(() => {});
}

interface Reads {
  readonly asks: Mock<typeof api.listIssueAsks>;
  readonly blocks: Mock<typeof api.getArtifactBlocks>;
  readonly coverage: Mock<typeof api.getIssueCoverage>;
  readonly decisions: Mock<typeof api.getIssueDecisions>;
  readonly results: Mock<typeof api.getIssueResults>;
  readonly mockRestore: () => void;
}

function resultsOf(checks: readonly CheckBlock[]): IssueCheckResults {
  return { checks: [...checks], issue: KEY, verification_artifact_id: "" };
}

beforeAll(async () => {
  await warmMarkdownRenderer();
});

function drawBody(
  tree: TreeNode,
  made: readonly Decision[] = [],
  {
    asks = "answered",
    blocks = "answered",
    checks = [],
    context = new Set<string>(),
    counts,
    coverage = "answered",
    decisions = "answered",
    editor,
    named = [],
    names,
    onEditing = () => {},
    plan,
    query = "",
    reader = READER,
    request,
    results = "answered",
    reveal,
    stage = false,
    staleTime = Number.POSITIVE_INFINITY,
    verification,
  }: {
    asks?: ReadState;
    blocks?: ReadState;
    checks?: readonly CheckBlock[];
    context?: Set<string>;
    counts?: BriefCounts;
    coverage?: ReadState;
    decisions?: ReadState;
    editor?: ReactNode;
    named?: readonly string[];
    names?: ReadonlyMap<string, string>;
    onEditing?: OnEditing;
    plan?: ReadState;
    query?: string;
    reader?: string;
    request?: OutlineRequest;
    results?: ReadState;
    reveal?: string;
    stage?: boolean;
    staleTime?: number;
    verification?: ReadState;
  } = {}
): {
  client: QueryClient;
  read: Reads;
  redraw: (drawn: boolean, issue?: IssueDetails) => void;
  reread: (tree: TreeNode) => void;
  view: RenderResult;
} {
  const base = issueDetails();
  const issue = {
    ...base,
    ...(verification === undefined ? {} : { verification_artifact_id: "artifact-ver" }),
    ...(plan === undefined ? {} : { plan_artifact_id: "artifact-plan" }),
    artifacts: [
      ...base.artifacts,
      ...(verification === undefined ? [] : [artifact("artifact-ver", "verification-md")]),
      ...(plan === undefined ? [] : [artifact("artifact-plan", "plan-md")]),
    ],
  };
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime } },
  });
  const spies = {
    asks: spyOn(api, "listIssueAsks"),
    blocks: spyOn(api, "getArtifactBlocks"),
    coverage: spyOn(api, "getIssueCoverage"),
    decisions: spyOn(api, "getIssueDecisions"),
    results: spyOn(api, "getIssueResults"),
  };
  const settle = (
    state: ReadState,
    spy: {
      mockRejectedValue(error: Error): unknown;
      mockReturnValue(value: Promise<never>): unknown;
    },
    answer: () => void
  ): void => {
    if (state === "answered") answer();
    else if (state === "failed") spy.mockRejectedValue(new Error("offline"));
    else spy.mockReturnValue(new Promise<never>(() => {}));
  };
  settle(decisions, spies.decisions, () => {
    const answer = decisionsRead(made);
    client.setQueryData(["decisions", KEY], answer);
    spies.decisions.mockResolvedValue(answer);
  });
  settle(results, spies.results, () => {
    client.setQueryData(issueResultsQuery(KEY).queryKey, resultsOf(checks));
    spies.results.mockResolvedValue(resultsOf(checks));
  });
  settle(coverage, spies.coverage, () => {
    client.setQueryData(issueCoverageQuery(KEY).queryKey, coverageRead([]));
    spies.coverage.mockResolvedValue(coverageRead([]));
  });
  settle(asks, spies.asks, () => {
    client.setQueryData(["asks", KEY], []);
    spies.asks.mockResolvedValue([]);
  });
  const blocksOf = (id: string): ReadState =>
    (id === "artifact-ver" ? verification : id === "artifact-plan" ? plan : undefined) ?? blocks;
  for (const id of treeDocumentIds(issue)) {
    if (blocksOf(id) === "answered") client.setQueryData(artifactBlocksQuery(id).queryKey, []);
  }
  spies.blocks.mockImplementation((id) => answerAs(blocksOf(id), []));
  const read: Reads = {
    ...spies,
    mockRestore: () => {
      for (const spy of Object.values(spies)) spy.mockRestore();
    },
  };
  const published = publishedNames(names ?? new Map());
  let drawnTree = tree;
  const bodyOf = (over: IssueDetails): ReactNode => (
    <SpecFilterBody
      context={context}
      counts={counts}
      emptyLine={EMPTY_STATE_LINES.spec}
      holdsEscape={false}
      issue={over}
      namesLine={NO_FAILED_READS}
      onEditing={onEditing}
      published={published}
      reader={reader}
      readsSettled
      {...(request === undefined ? {} : { request })}
      {...(reveal === undefined ? {} : { reveal })}
      root={drawnTree}
      view={presetView(drawnTree, "spec", query, new Set(named)).root}
    />
  );
  let shown: IssueDetails = issue;
  let body = bodyOf(shown);
  const page = (drawn: boolean): ReactNode => (
    <QueryClientProvider client={client}>
      <ReferenceNamesProvider>
        <Named published={published}>
          <MemoryRouter>
            <KeymapProvider>
              <MarginProvider>
                <OutlineRequestProvider>
                  <FocusedNodeProvider>
                    <IssueScope />
                    <FocusedProbe />
                    <LocationProbe />
                    <TreeReads issue={shown} />
                    <DocumentStages>
                      {drawn ? stage ? <ViewStage>{body}</ViewStage> : body : null}
                      {editor}
                    </DocumentStages>
                  </FocusedNodeProvider>
                </OutlineRequestProvider>
              </MarginProvider>
            </KeymapProvider>
          </MemoryRouter>
        </Named>
      </ReferenceNamesProvider>
    </QueryClientProvider>
  );
  const view = render(page(true));
  return {
    client,
    read,
    redraw: (drawn, other) => {
      if (other !== undefined) {
        shown = other;
        body = bodyOf(other);
      }
      view.rerender(page(drawn));
    },
    reread: (next) => {
      drawnTree = next;
      body = bodyOf(shown);
      view.rerender(page(true));
    },
    view,
  };
}

function textsOf(view: RenderResult, selector: string): string[] {
  return [...view.container.querySelectorAll(selector)].map((element) =>
    (element.textContent ?? "").trim()
  );
}

function rowOf(view: RenderResult, id: string): HTMLElement {
  const row = view.container.querySelector<HTMLElement>(nodeRowSelectorOf(id));
  if (row === null) throw new Error(`the body draws no row for ${id}`);
  return row;
}

function focusedNodeIn(view: RenderResult): { id: string; type: string } {
  const probe = view.container.querySelector("[data-focused-node]");
  return {
    id: probe?.getAttribute("data-focused-node") ?? "",
    type: probe?.getAttribute("data-focused-type") ?? "",
  };
}

function alertSaying(view: RenderResult, line: string): HTMLElement {
  const alert = [...view.container.querySelectorAll<HTMLElement>('[role="alert"]')].find(
    (one) => one.textContent?.includes(line) === true
  );
  const drawn = alert?.closest<HTMLElement>("[data-failed-read]");
  if (drawn === undefined || drawn === null) {
    throw new Error(`the body draws no error line saying "${line}"`);
  }
  return drawn;
}

test("the legend names how a statement stands, in the Verification filter's own words", () => {
  const { read, view } = drawBody(issueTree([statement("r1")]));
  try {
    expect(
      [...view.container.querySelectorAll("[data-spec-legend-mark]")].map((mark) => [
        mark.getAttribute("data-spec-legend-mark"),
        mark.textContent,
      ])
    ).toEqual([
      ["met", VERIFICATION_WORDS.states.met],
      ["not_met", VERIFICATION_WORDS.states.not_met],
      ["unknown", VERIFICATION_WORDS.states.unknown],
      ["no_check", SPEC_WORDS.no_check],
    ]);
    const legend = view.container.querySelector("[data-spec-legend]")?.textContent ?? "";
    expect(legend).not.toContain("proven");
    expect(legend).not.toContain("covered");
  } finally {
    view.unmount();
    read.mockRestore();
  }
});

test("the two columns are headed Decided by and Statement, never Requirement", () => {
  const { read, view } = drawBody(issueTree([statement("r1")]));
  try {
    expect(textsOf(view, "[data-spec-head] span")).toEqual(["Decided by", "Statement"]);
    expect(view.container.textContent).not.toContain("Requirement");
  } finally {
    view.unmount();
    read.mockRestore();
  }
});

test("a person's decision stands once beside its statements, in their own words", () => {
  const ask = answeredAsk("ask-1", {
    selected: ["Changes needed"],
    text: "The node types are all, like, completely so you have to click. And I can't write.",
  });
  const { read, view } = drawBody(
    issueTree([ask, statement("r1"), statement("r2"), decisionNode("d1")]),
    [
      decision({
        asks: ["ask-1"],
        block_id: "d1",
        kind: "person",
        links: [shaped(statementRef("r1")), shaped(statementRef("r2"))],
      }),
    ]
  );
  try {
    const cells = [...view.container.querySelectorAll("[data-spec-cell]")];
    expect(cells).toHaveLength(1);
    expect(cells[0]?.getAttribute("data-said")).toBe("you");
    expect(cells[0]?.getAttribute("data-spec-statements")).toBe("spec#b-r1 spec#b-r2");
    expect(textsOf(view, "[data-spec-said]")).toEqual([SPEC_WORDS.said_you]);
    expect(textsOf(view, "[data-spec-quote]")).toEqual([
      "“The node types are all, like, completely so you have to click.”",
    ]);
    const source = view.container.querySelector("[data-spec-source]")?.textContent ?? "";
    expect(source).toContain("Does the built page work for you?");
    expect(source).toContain(READER);
    expect(source).toContain("14 Nov");
    expect(source).toContain(`${SPEC_WORDS.chose} Changes needed`);
    const whole = view.container.querySelector("[data-spec-whole]");
    expect(whole?.textContent?.trim()).toBe(`${SPEC_WORDS.whole_answer} ›`);
    expect(whole?.getAttribute("href")).toBe(`/issues/${KEY}/asks/ask-1`);
  } finally {
    view.unmount();
    read.mockRestore();
  }
});

test("each statement carries one line naming the decision that shaped it, with a link to it", () => {
  const ask = answeredAsk("ask-1", { text: "Put the decisions beside the statements. Please." });
  const { read, view } = drawBody(
    issueTree([ask, statement("r1"), statement("r2"), decisionNode("d1")]),
    [
      decision({
        asks: ["ask-1"],
        block_id: "d1",
        kind: "person",
        links: [shaped(statementRef("r1")), shaped(statementRef("r2"))],
      }),
    ]
  );
  try {
    const lines = textsOf(view, "[data-spec-because]");
    expect(lines).toHaveLength(2);
    for (const line of lines) {
      expect(line).toContain(
        `${SPEC_WORDS.because} Does the built page work for you? “Put the decisions beside the statements.”`
      );
      expect(line).toContain(READER);
      expect(line).toContain("14 Nov");
    }
    const links = [...view.container.querySelectorAll("[data-spec-because-link]")];
    expect(links.map((link) => link.getAttribute("href"))).toEqual([
      `/issues/${KEY}/asks/ask-1`,
      `/issues/${KEY}/asks/ask-1`,
    ]);
    expect(links.map((link) => link.getAttribute("tabindex"))).toEqual(["-1", "-1"]);
  } finally {
    view.unmount();
    read.mockRestore();
  }
});

test("a statement no decision shaped says so where its decision would stand", () => {
  const { read, view } = drawBody(issueTree([statement("r1")]));
  try {
    expect(textsOf(view, "[data-spec-nothing]")).toEqual([EMPTY_STATE_LINES.spec_no_decision_one]);
    expect(textsOf(view, "[data-spec-because]")).toEqual([]);
  } finally {
    view.unmount();
    read.mockRestore();
  }
});

test("several statements no decision shaped say so in words that agree with their count", () => {
  const { read, view } = drawBody(issueTree([statement("r1"), statement("r2")]));
  try {
    expect(textsOf(view, "[data-spec-nothing]")).toEqual([EMPTY_STATE_LINES.spec_no_decision_many]);
  } finally {
    view.unmount();
    read.mockRestore();
  }
});

test("the column says no decision shaped a statement only once the decisions are read", async () => {
  const out = drawBody(issueTree([statement("r1")]), [], { decisions: "out" });
  try {
    expect(textsOf(out.view, "[data-spec-nothing]")).toEqual([]);
    expect(out.view.container.querySelectorAll("[data-spec-statement]")).toHaveLength(1);
  } finally {
    out.view.unmount();
    out.read.mockRestore();
  }
  const failed = drawBody(issueTree([statement("r1")]), [], { decisions: "failed" });
  try {
    await waitFor(() =>
      expect(failed.view.container.textContent).toContain(STATE_LINES.issue_decisions_unreadable)
    );
    expect(textsOf(failed.view, "[data-spec-nothing]")).toEqual([]);
  } finally {
    failed.view.unmount();
    failed.read.mockRestore();
  }
});

test("the column says no decision shaped a statement only once the asks are read", async () => {
  for (const asks of ["out", "failed"] as const) {
    const { read, view } = drawBody(issueTree([statement("r1")]), [], { asks });
    try {
      if (asks === "failed") await waitFor(() => alertSaying(view, STATE_LINES.asks_unreadable));
      expect(
        textsOf(view, "[data-spec-nothing]"),
        `the column says no decision shaped r1 while the asks read is ${asks}`
      ).toEqual([]);
      expect(view.container.querySelectorAll("[data-spec-statement]")).toHaveLength(1);
    } finally {
      view.unmount();
      read.mockRestore();
    }
  }
});

test("an agent's decision draws its own words, how sure it was and how it stands", () => {
  const text = "One batched read names every address. The page asks the server once.";
  const made = decisionNode("d1", { state: "waiting_review", text, unsure: true, waiting: true });
  const { read, view } = drawBody(issueTree([statement("r1"), made]), [
    decision({
      block_id: "d1",
      kind: "agent",
      links: [shaped(statementRef("r1"))],
      text,
      unsure: true,
      waiting_review: true,
    }),
  ]);
  try {
    const cell = view.container.querySelector("[data-spec-cell]");
    expect(cell?.getAttribute("data-said")).toBe("agent");
    expect(cell?.className).toContain("border-dashed");
    expect(textsOf(view, "[data-spec-said]")).toEqual([SPEC_WORDS.said_agent]);
    const quote = cell?.querySelector("[data-spec-quote]");
    expect(quote?.tagName).toBe("DIV");
    expect(quote?.querySelector("[data-node-words]")?.textContent).toBe(text);
    expect(textsOf(view, "[data-spec-because-link]")).toEqual([
      "“One batched read names every address.”",
    ]);
    const source = view.container.querySelector("[data-spec-source]")?.textContent ?? "";
    expect(source).toContain("Waiting for review");
    expect(source).toContain("Unsure");
    expect(view.container.querySelector("[data-spec-whole]")?.textContent?.trim()).toBe(
      `${SPEC_WORDS.whole_decision} ›`
    );
  } finally {
    view.unmount();
    read.mockRestore();
  }
});

test("a decision with no author draws none, and says Author unknown with the focus", () => {
  const planner: Actor = {
    id: "session-planner",
    kind: "session",
    origin: { session_title: "Legion planner · ACME-1" },
  };
  const day = shortDay("2026-11-13T07:00:00Z");
  const { read, view } = drawBody(
    issueTree([
      node({
        at: "2026-11-13T07:00:00Z",
        children: [statement("r1")],
        id: "comment-1",
        text: "Where the statements go.",
        type: "comment",
      }),
      statement("r2"),
      statement("r3"),
      node({
        at: "2026-11-13T07:00:00Z",
        id: "spec#b-d1",
        reference: `dispatch://${KEY}/spec#b-d1`,
        text: "The decision d1.",
        type: "decision",
      }),
      node({
        id: "spec#b-d2",
        reference: `dispatch://${KEY}/spec#b-d2`,
        text: "The decision d2.",
        type: "decision",
      }),
      decisionNode("d3", { author: planner }),
    ]),
    [
      decision({ block_id: "d1", kind: "agent", links: [shaped(statementRef("r1"))] }),
      decision({
        block_id: "d2",
        changed_at: null,
        kind: "agent",
        links: [shaped(statementRef("r2"))],
      }),
      decision({ block_id: "d3", kind: "agent", links: [shaped(statementRef("r3"))] }),
    ]
  );
  const cellOf = (block: string) =>
    view.container.querySelector<HTMLElement>(`[data-spec-cell][data-node-id="spec#b-${block}"]`);
  try {
    const heading = view.container.querySelector("[data-spec-group-heading]");
    for (const drawn of [
      heading,
      cellOf("d1"),
      cellOf("d2"),
      rowOf(view, "spec#b-r1").querySelector("[data-spec-because]"),
      rowOf(view, "spec#b-r2").querySelector("[data-spec-because]"),
    ]) {
      expect(drawn).not.toBeNull();
      expect(drawn?.textContent).not.toContain(CONTROL_LABELS.unknown_author);
      expect(drawn?.querySelector('svg[data-glyph^="author-"]')).toBeNull();
    }
    expect(heading?.querySelector("p")?.textContent).toBe(`${NODE_TYPE_NAMES.comment} · ${day}`);
    expect(cellOf("d1")?.querySelector("[data-spec-source]")?.textContent).toBe(day);
    expect(textsOf(view, "[data-spec-because]")).toEqual([
      `${SPEC_WORDS.because} “The decision d1.” — ${day}`,
      `${SPEC_WORDS.because} “The decision d2.”`,
      `${SPEC_WORDS.because} “The decision d3.” — planner · ${day}`,
    ]);
    expect(cellOf("d3")?.querySelector("[data-spec-author]")?.textContent).toBe("planner");
    act(() => cellOf("d1")?.focus());
    expect(cellOf("d1")?.querySelector("[data-spec-source]")?.textContent).toBe(
      `${CONTROL_LABELS.unknown_author} · ${day}`
    );
    expect(cellOf("d1")?.querySelector('svg[data-glyph="author-unknown"]')).not.toBeNull();
    expect(view.container.textContent?.split(CONTROL_LABELS.unknown_author)).toHaveLength(2);
  } finally {
    view.unmount();
    read.mockRestore();
  }
});

test("an agent's decision draws its words with each reference named, in its cell and on its because line", async () => {
  const cited = statementRef("r4");
  const name = "Every statement is drawn whole";
  const words = [
    `Keep ${cited} as its author wrote it.`,
    "",
    ":::requirement{#r4}",
    "Each row is one line.",
    ":::",
  ].join("\n");
  const tree = displayTree(words);
  if (tree === undefined) throw new Error("the engine read no tree of the decision's words");
  const { read, view } = drawBody(
    issueTree([
      statement("r4", { text: `**R4.** ${name}.` }),
      decisionNode("d1", {
        chips: [{ answered: true, gone: false, reading: { words: name }, ref: cited }],
        text: words,
        tree,
      }),
    ]),
    [
      decision({
        block_id: "d1",
        kind: "agent",
        links: [shaped(cited)],
        text: words,
        text_tree: tree,
      }),
    ],
    { names: new Map([[cited, name]]) }
  );
  try {
    await waitFor(() =>
      expect(
        view.container.querySelector("[data-spec-cell] a[data-row-reference]")?.textContent
      ).toBe(name)
    );
    await waitFor(() =>
      expect(
        view.container
          .querySelector("[data-spec-cell] a[data-row-reference]")
          ?.getAttribute("tabindex"),
        "the cell's link is in the tab order"
      ).toBe("-1")
    );
    for (const selector of ["[data-spec-cell]", "[data-spec-because]"]) {
      const drawn = view.container.querySelector(selector)?.textContent ?? "";
      expect(drawn).toContain(name);
      expect(drawn).not.toContain("dispatch://");
      expect(drawn).not.toContain(":::");
    }
    expect(view.container.querySelector("[data-spec-because-link]")?.textContent).toBe(
      `“Keep ${name} as its author wrote it.”`
    );
  } finally {
    view.unmount();
    read.mockRestore();
  }
});

test("a cell whose group is headed by its question draws the question's first sentence whole", () => {
  const first =
    "Should the Spec view draw every statement of the spec whole, with each of its words, rather than cut it at six lines?";
  expect(first.length).toBeGreaterThan(100);
  const ask = {
    ...answeredAsk("ask-1", { text: "Keep the memo in the pane. It reads better there." }, [
      statement("r1"),
    ]),
    text: `${first} Then a second sentence follows it.`,
  };
  const { read, view } = drawBody(issueTree([ask]));
  try {
    const heading =
      view.container.querySelector("[data-spec-group-heading] > p:last-child")?.textContent ?? "";
    expect(heading.endsWith("…"), "the heading is not the question's first line, cut by R1").toBe(
      true
    );
    expect(first.startsWith(heading.slice(0, -1))).toBe(true);
    const cell = view.container.querySelector("[data-spec-cell]");
    expect(cell?.getAttribute("data-decision-id")).toBe("ask-1");
    expect(
      textsOf(view, "[data-spec-cell] [data-spec-question]"),
      "the cell under its question's heading does not draw that question's first sentence whole"
    ).toEqual([first]);
    expect(
      textsOf(view, "[data-spec-because] [data-spec-question]"),
      "the because line does not draw the question's first sentence whole"
    ).toEqual([first]);
    const because = textsOf(view, "[data-spec-because]")[0] ?? "";
    expect(because.startsWith(`${SPEC_WORDS.because} ${first} “Keep the memo in the pane.”`)).toBe(
      true
    );
    for (const drawn of [cell?.querySelector("[data-spec-source]")?.textContent ?? "", because]) {
      expect(drawn, "a whole first sentence is drawn with an ellipsis").not.toContain("…");
      expect(drawn, "the question's second sentence is drawn").not.toContain("Then a second");
    }
    expect(textsOf(view, "[data-spec-quote]")).toEqual(["“Keep the memo in the pane.”"]);
  } finally {
    view.unmount();
    read.mockRestore();
  }
});

function tieChanged(ref: string, changed: boolean): DecisionLink {
  return { ...shaped(ref), changed_since_tie: changed };
}

test("a statement changed after its tie says Changed since", () => {
  const { read, view } = drawBody(
    issueTree([statement("r1"), statement("r2"), statement("r3"), decisionNode("d1")]),
    [
      decision({
        block_id: "d1",
        kind: "agent",
        links: [
          tieChanged(statementRef("r1"), true),
          tieChanged(statementRef("r2"), false),
          tieChanged(statementRef("r3"), false),
        ],
      }),
    ]
  );
  const lineOf = (block: string): string =>
    rowOf(view, `spec#b-${block}`).querySelector("[data-spec-because]")?.textContent ?? "";
  try {
    expect(lineOf("r1")).toContain(`${SPEC_WORDS.because} “The decision d1.”`);
    expect(
      lineOf("r1").endsWith(` · ${SPEC_WORDS.changed_since}`),
      "the statement changed after its tie does not say Changed since after who and when"
    ).toBe(true);
    for (const block of ["r2", "r3"]) {
      expect(lineOf(block)).toContain(`${SPEC_WORDS.because} “The decision d1.”`);
      expect(lineOf(block), `${block}, unchanged since its tie, says Changed since`).not.toContain(
        SPEC_WORDS.changed_since
      );
    }
    expect(textsOf(view, "[data-spec-changed-since]")).toEqual([SPEC_WORDS.changed_since]);
  } finally {
    view.unmount();
    read.mockRestore();
  }
});

test("an agent's decision draws its words whole in its cell at any length, with the focus or without it", async () => {
  const words = Array.from({ length: 60 }, (_unused, at) => `word${at + 1}`).join(" ");
  const text = `Draw every statement whole. ${words}`;
  const restore = layOut(9600);
  const near = installIntersectionObserver();
  const { read, view } = drawBody(
    issueTree([statement("r1"), statement("r2"), decisionNode("d1", { text })]),
    [decision({ block_id: "d1", kind: "agent", links: [shaped(statementRef("r1"))], text })]
  );
  const cell = view.container.querySelector<HTMLElement>("[data-spec-cell][data-decision-id]");
  const expectWhole = async (when: string): Promise<void> => {
    await measureNearWords(near);
    const drawn = cell?.querySelector<HTMLElement>("[data-spec-quote] [data-node-words]");
    expect(drawn?.textContent, `the cell's words are not drawn ${when}`).toBe(text);
    expect(drawn?.style.maxHeight, `the cell's words are cut ${when}`).toBe("");
    expect(cell?.querySelector("[data-node-more]"), `the cell draws "more" ${when}`).toBeNull();
  };
  try {
    if (cell === null) throw new Error("the body draws no cell for the agent's decision");
    await expectWhole("with no focus");
    act(() => cell.focus());
    await expectWhole("with the focus on the cell");
    act(() => rowOf(view, "spec#b-r2").focus());
    await expectWhole("once the focus left the cell");
  } finally {
    view.unmount();
    read.mockRestore();
    near.restore();
    restore();
  }
});

test("the focus on a decision draws the person's whole answer, character for character", async () => {
  const stored = "Keep the memo in the pane.\n\n  It reads better there -  really.";
  const user = userEvent.setup();
  const { read, view } = drawBody(
    issueTree([
      answeredAsk("ask-1", { text: stored }),
      statement("r1"),
      decisionNode("d1", {
        chips: [{ answered: true, gone: false, reading: { words: "r1" }, ref: statementRef("r1") }],
      }),
    ]),
    [
      decision({
        asks: ["ask-1"],
        block_id: "d1",
        kind: "person",
        links: [shaped(statementRef("r1"))],
      }),
    ]
  );
  try {
    expect(view.container.querySelector("[data-spec-whole-answer]")).toBeNull();
    act(() => rowOf(view, "spec#b-r1").focus());
    await user.keyboard("w");
    const cell = view.container.querySelector<HTMLElement>("[data-spec-cell]");
    expect(document.activeElement).toBe(cell);
    expect(view.container.querySelector("[data-spec-whole-answer]")?.textContent).toBe(stored);
    act(() => rowOf(view, "spec#b-r1").focus());
    expect(view.container.querySelector("[data-spec-whole-answer]")).toBeNull();
  } finally {
    view.unmount();
    read.mockRestore();
  }
});

test("the arrows move between the statements, and a key with nowhere to go reports at its row", async () => {
  const user = userEvent.setup();
  const { read, view } = drawBody(issueTree([statement("r1"), statement("r2")]));
  try {
    const first = rowOf(view, "spec#b-r1");
    const second = rowOf(view, "spec#b-r2");
    expect([first.tabIndex, second.tabIndex]).toEqual([0, -1]);
    act(() => first.focus());
    await user.keyboard("{ArrowDown}");
    expect(document.activeElement).toBe(second);
    expect([first.tabIndex, second.tabIndex]).toEqual([-1, 0]);
    await user.keyboard("w");
    expect(second.querySelector("[data-row-report]")?.textContent).toBe(KEY_REPORTS.no_decision);
    expect(first.querySelector("[data-row-report]")).toBeNull();
    await user.keyboard("{ArrowUp}");
    expect(view.container.querySelector("[data-row-report]")).toBeNull();
  } finally {
    view.unmount();
    read.mockRestore();
  }
});

test("a key holds the focused item only when the page answered it", async () => {
  const user = userEvent.setup();
  const sizes = installResizeObserver();
  const { read, view } = drawBody(issueTree([statement("r1"), statement("r2")]));
  try {
    const first = rowOf(view, "spec#b-r1");
    const second = rowOf(view, "spec#b-r2");
    act(() => first.focus());
    for (const key of ["{PageDown}", " ", "{PageUp}"]) {
      await user.keyboard(key);
      expect(document.activeElement).toBe(first);
      expect(sizes.observed(), `${key} started a hold`).not.toContain(document.body);
    }

    await user.keyboard("{ArrowDown}");
    expect(document.activeElement).toBe(second);
    expect(sizes.observed(), "ArrowDown did not start a hold").toContain(document.body);
    await user.keyboard(" ");
    expect(sizes.observed(), "Space kept the hold from ArrowDown").not.toContain(document.body);

    await user.keyboard("{End}");
    expect(document.activeElement).toBe(second);
    expect(sizes.observed(), "End on the last row did not start a hold").toContain(document.body);
    await user.keyboard("{PageDown}");
    expect(sizes.observed(), "PageDown kept the hold from End").not.toContain(document.body);
  } finally {
    view.unmount();
    read.mockRestore();
    sizes.restore();
  }
});

test("an address naming a statement puts the focus on it", async () => {
  const { read, view } = drawBody(issueTree([statement("r1"), statement("r2")]), [], {
    reveal: "spec#b-r2",
  });
  try {
    await waitFor(() => expect(document.activeElement).toBe(rowOf(view, "spec#b-r2")));
  } finally {
    view.unmount();
    read.mockRestore();
  }
});

function holdTreeReads(client: QueryClient): void {
  client.setQueryData(issueCoverageQuery(KEY).queryKey, coverageRead([]));
  client.setQueryData(issueResultsQuery(KEY).queryKey, resultsOf([]));
  client.setQueryData(issueDecisionsQuery(KEY, true).queryKey, {
    decisions: [],
    document: null,
    open_questions: [],
  });
  client.setQueryData(issueAsksQuery(KEY).queryKey, []);
  client.setQueryData(issueCommentsQuery(KEY).queryKey, [...TWO_THREADS]);
  client.setQueryData(issueMessagesQuery(KEY).queryKey, []);
}

test("a failed names read says so in its own line, after the view's own, and its Retry asks the names again", async () => {
  const user = userEvent.setup();
  const issue: IssueDetails = { ...issueDetails(), artifacts: [] };
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
  });
  client.setQueryData(["whoami"], { kind: "user", login: READER });
  holdTreeReads(client);
  client.removeQueries({ queryKey: issueDecisionsQuery(KEY, true).queryKey });
  const decisions = spyOn(api, "getIssueDecisions").mockRejectedValue(new Error("offline"));
  const names = spyOn(api, "getReferenceTargets").mockRejectedValue(new Error("offline"));
  const view = drawStage("", { client, issue, preset: "spec" });
  try {
    const line = await waitFor(() => alertSaying(view, STATE_LINES.names_unreadable));
    const lines = '[data-spec-body] [data-failed-read] [role="alert"]';
    expect(textsOf(view, lines), "the names' line is not drawn after the view's own").toEqual([
      STATE_LINES.issue_decisions_unreadable,
      STATE_LINES.names_unreadable,
    ]);
    names.mockResolvedValue({ targets: [] } as never);
    const asked = names.mock.calls.length;
    await user.click(within(line).getByRole("button", { name: "Retry" }));
    await waitFor(() =>
      expect(textsOf(view, lines), "the names' line stayed once the names answered").toEqual([
        STATE_LINES.issue_decisions_unreadable,
      ])
    );
    expect(names.mock.calls.length, "the names' Retry did not ask the names again").toBeGreaterThan(
      asked
    );
  } finally {
    view.unmount();
    decisions.mockRestore();
    names.mockRestore();
  }
});

test("the Spec view opened more than 30 s after whoami answered asks for it nothing", async () => {
  const issue: IssueDetails = { ...issueDetails(), artifacts: [] };
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: 30_000 } },
  });
  holdTreeReads(client);
  client.setQueryData(
    whoAmIQuery().queryKey,
    { event_head: "0", kind: "user", login: READER },
    { updatedAt: Date.now() - 31_000 }
  );
  const whoAmI = spyOn(api, "whoAmI").mockResolvedValue({
    event_head: "0",
    kind: "user",
    login: READER,
  });
  const names = spyOn(api, "getReferenceTargets").mockResolvedValue({ targets: [] } as never);
  const view = drawStage("", { client, issue, preset: "spec" });
  try {
    await waitFor(() =>
      expect(
        view.container.querySelector("[data-spec-body]"),
        "the stage drew no Spec view"
      ).not.toBeNull()
    );
    expect(whoAmI, "the Spec view asked for whoami again").not.toHaveBeenCalled();
  } finally {
    view.unmount();
    whoAmI.mockRestore();
    names.mockRestore();
  }
});

test("a Spec address whose statements arrive after a wheel keeps focus on the body and the stop off the addressed statement", async () => {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
  });
  client.setQueryData(whoAmIQuery().queryKey, { event_head: "0", kind: "user", login: READER });
  holdTreeReads(client);
  client.removeQueries({ queryKey: issueCoverageQuery(KEY).queryKey });
  const answered = Promise.withResolvers<void>();
  const coverage = spyOn(api, "getIssueCoverage").mockImplementation(async () => {
    await answered.promise;
    return coverageRead(["r1", "r2"]);
  });
  const blocks = spyOn(api, "getArtifactBlocks").mockImplementation(async () => {
    await answered.promise;
    return [];
  });
  const names = spyOn(api, "getReferenceTargets").mockResolvedValue({ targets: [] } as never);
  const view = drawStage("#b-r2", { client, issue: issueDetails(), preset: "spec" });
  try {
    await waitFor(() =>
      expect(
        view.container.querySelector("[data-spec-tree]"),
        "the stage drew no Spec view"
      ).toBeInTheDocument()
    );
    expect(
      view.container.querySelector("[data-spec-body] [data-node-row]"),
      "the view drew a statement before the reads answered"
    ).toBeNull();
    await act(async () => window.dispatchEvent(new Event("wheel")));
    await act(async () => answered.resolve());
    const first = await waitFor(() => {
      const row = rowOf(view, "spec#b-r1");
      expect(row).toHaveAttribute("tabindex", "0");
      return row;
    });
    await act(() => nextFrame());
    const addressed = rowOf(view, "spec#b-r2");
    expect(document.activeElement).toBe(document.body);
    expect(
      [first.tabIndex, addressed.tabIndex],
      "the address's statement took the tab stop after the reader acted"
    ).toEqual([0, -1]);
  } finally {
    view.unmount();
    coverage.mockRestore();
    blocks.mockRestore();
    names.mockRestore();
  }
});

test("the Spec view opened at a statement after a press on the outline gives that statement the stop and the focus", async () => {
  const issue = issueDetails();
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
  });
  client.setQueryData(whoAmIQuery().queryKey, { event_head: "0", kind: "user", login: READER });
  holdTreeReads(client);
  client.setQueryData(issueCoverageQuery(KEY).queryKey, coverageRead(["r1", "r2"]));
  for (const id of treeDocumentIds(issue)) {
    client.setQueryData(artifactBlocksQuery(id).queryKey, []);
  }
  const names = spyOn(api, "getReferenceTargets").mockResolvedValue({ targets: [] } as never);
  const held: { navigate?: NavigateFunction } = {};
  const view = drawStage("", { client, held, issue, preset: "conversation" });
  try {
    await waitFor(() =>
      expect(
        view.container.querySelector("[data-issue-body] [data-node-row]"),
        "the stage drew no outline"
      ).toBeInTheDocument()
    );
    await act(async () => window.dispatchEvent(new Event("pointerdown")));
    await act(async () => held.navigate?.(`${presetPath(KEY, "spec")}#b-r2`));
    const addressed = await waitFor(() => {
      const row = rowOf(view, "spec#b-r2");
      expect(
        row,
        `the Spec view opened at the statement's address left the focus on ${document.activeElement?.closest<HTMLElement>("[data-node-row]")?.dataset.nodeId ?? document.activeElement?.tagName}`
      ).toHaveFocus();
      return row;
    });
    await act(() => nextFrame());
    expect(
      addressed,
      `the landing moved the focus to ${document.activeElement?.tagName}`
    ).toHaveFocus();
    expect(
      [rowOf(view, "spec#b-r1").tabIndex, addressed.tabIndex],
      "the address's statement took no tab stop"
    ).toEqual([-1, 0]);
  } finally {
    view.unmount();
    names.mockRestore();
  }
});

test("a names line that stands again in the Spec view for a refusal it counted is drawn without speaking", async () => {
  const issue: IssueDetails = { ...issueDetails(), artifacts: [] };
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
  });
  holdTreeReads(client);
  client.setQueryData(whoAmIQuery().queryKey, { event_head: "0", kind: "user", login: READER });
  const names = spyOn(api, "getReferenceTargets").mockResolvedValue({ targets: [] } as never);
  names.mockRejectedValueOnce(new Error("offline"));
  const view = drawStage("", { client, issue, preset: "spec" });
  try {
    await waitFor(() => alertSaying(view, STATE_LINES.names_unreadable));
    await act(async () => {
      client.setQueryData(
        issueCommentsQuery(KEY).queryKey,
        TWO_THREADS.filter((comment) => comment.id !== "reply-b")
      );
    });
    await waitFor(() =>
      expect(
        view.queryByText(STATE_LINES.names_unreadable),
        "the names' line stayed once the names of the smaller set answered"
      ).toBeNull()
    );
    names.mockReturnValueOnce(new Promise<never>(() => {}) as never);
    await act(async () => {
      client.setQueryData(issueCommentsQuery(KEY).queryKey, [...TWO_THREADS]);
    });
    const words = await waitFor(() => view.getByText(STATE_LINES.names_unreadable));
    expect(words, "the names' line said again a refusal it had counted").not.toHaveAttribute(
      "role"
    );
    expect(view.queryByRole("alert"), "a line standing again spoke").toBeNull();
  } finally {
    view.unmount();
    names.mockRestore();
  }
});

test("a body drawn again does not act on a request the page already took", async () => {
  const { read, redraw, view } = drawBody(
    issueTree([statement("r1"), statement("r2"), statement("r3")]),
    [],
    { request: { focusBranch: false, id: "spec#b-r2", seq: 1 } }
  );
  try {
    await waitFor(() => expect(document.activeElement).toBe(rowOf(view, "spec#b-r2")));
    act(() => rowOf(view, "spec#b-r3").focus());
    redraw(false);
    redraw(true);
    await act(async () => {});
    expect(view.container.querySelector("[data-spec-tree]")).not.toBeNull();
    expect(document.activeElement).not.toBe(rowOf(view, "spec#b-r2"));
  } finally {
    view.unmount();
    read.mockRestore();
  }
});

test("a focus on the tree goes on to its tab-stop row", () => {
  const { read, view } = drawBody(issueTree([statement("r1"), statement("r2")]));
  try {
    act(() => view.container.querySelector<HTMLElement>("[data-spec-tree]")?.focus());
    expect(document.activeElement).toBe(rowOf(view, "spec#b-r1"));
  } finally {
    view.unmount();
    read.mockRestore();
  }
});

test("a view with no statement holds the focus on its tree", () => {
  const { read, view } = drawBody(issueTree([]));
  try {
    const tree = view.container.querySelector<HTMLElement>("[data-spec-tree]");
    expect(tree?.tabIndex).toBe(-1);
    expect(() => act(() => tree?.focus())).not.toThrow();
    expect(document.activeElement).toBe(tree);
  } finally {
    view.unmount();
    read.mockRestore();
  }
});

test("each statement carries how it stands, by a shape with its own name", () => {
  const passed = check({ block_id: "c1", results: [result({ id: "p1" })] });
  const failed = check({
    block_id: "c2",
    pass_stands: { answer: "no" },
    results: [result({ id: "f1", verdict: "fail" })],
  });
  const unrun = check({ block_id: "c3", pass_stands: { answer: "no" }, results: [] });
  const { read, view } = drawBody(
    issueTree([
      statement("r1", { children: [checkNode(passed)] }),
      statement("r2", { children: [checkNode(failed)] }),
      statement("r3", { children: [checkNode(unrun)] }),
      statement("r4", { counts: { checks: 0, planTasks: 0 }, gaps: ["no_check"] }),
    ]),
    [],
    { checks: [passed, failed, unrun] }
  );
  try {
    expect(
      [...view.container.querySelectorAll("[data-spec-statement]")].map((row) => [
        row.getAttribute("data-spec-mark"),
        row.querySelector(":scope > svg[data-glyph]")?.getAttribute("aria-label"),
      ])
    ).toEqual([
      ["met", VERIFICATION_WORDS.states.met],
      ["not_met", VERIFICATION_WORDS.states.not_met],
      ["unknown", VERIFICATION_WORDS.states.unknown],
      ["no_check", GAP_WORDS.no_check],
    ]);
    const paths = [
      ...view.container.querySelectorAll("[data-spec-statement] > svg[data-glyph] path"),
    ].map((path) => path.getAttribute("d"));
    expect(new Set(paths).size).toBe(4);
  } finally {
    view.unmount();
    read.mockRestore();
  }
});

test("a statement's words are drawn as its author wrote them", () => {
  const rest =
    " Every node's words are on the page without opening it; an agent's long words " +
    "show their first six lines and the rest one key away, and his words are never cut.";
  const { read, view } = drawBody(issueTree([statement("r1", { text: `**R1.**${rest}` })]));
  try {
    expect(
      view.container.querySelector("[data-spec-statement] [data-node-words]")?.textContent
    ).toBe(`R1.${rest}`);
  } finally {
    view.unmount();
    read.mockRestore();
  }
});

test("a statement's words are drawn whole at any length, with no more control, with the focus or without it", async () => {
  const words = Array.from({ length: 60 }, (_unused, at) => `word${at + 1}`).join(" ");
  const restore = layOut(9600);
  const near = installIntersectionObserver();
  const { read, view } = drawBody(
    issueTree([
      statement("r1"),
      statement("r2", { gaps: ["shaped_disagreement"], text: `**R2.** ${words}` }),
    ])
  );
  const expectWhole = async (when: string): Promise<void> => {
    await measureNearWords(near);
    const row = rowOf(view, "spec#b-r2");
    const box = row.querySelector<HTMLElement>("[data-node-words]");
    expect(box?.textContent, `the statement's words are not drawn ${when}`).toContain("word60");
    expect(box?.style.maxHeight, `the statement's words are cut ${when}`).toBe("");
    expect(box?.className, `the statement's words are clipped ${when}`).not.toContain("clip");
    expect(box?.querySelector(':scope > span[aria-hidden="true"]'), `a fade ${when}`).toBeNull();
    expect(row.querySelector("[data-node-more]"), `the statement draws "more" ${when}`).toBeNull();
    expect(
      box?.lastElementChild?.hasAttribute("data-node-trail"),
      `the statement's chips do not follow its last word ${when}`
    ).toBe(true);
  };
  try {
    await expectWhole("with no focus");
    act(() => rowOf(view, "spec#b-r2").focus());
    await expectWhole("with the focus on it");
    act(() => rowOf(view, "spec#b-r1").focus());
    await expectWhole("once the focus left it");
  } finally {
    view.unmount();
    read.mockRestore();
    near.restore();
    restore();
  }
});

test("a statement's count of checks links to the Verification view at its row, and is drawn only where a check serves it", async () => {
  const user = userEvent.setup();
  const { read, view } = drawBody(
    issueTree([
      statement("r1", { counts: { checks: 3, planTasks: 0 } }),
      statement("r2", { counts: { checks: 1, planTasks: 0 } }),
      statement("r3", { counts: { checks: 0, planTasks: 0 }, gaps: ["no_check"] }),
    ])
  );
  const countOf = (block: string): HTMLElement | null =>
    rowOf(view, `spec#b-${block}`).querySelector<HTMLElement>("[data-spec-checks]");
  try {
    const three = countOf("r1");
    if (three === null) throw new Error("a statement three checks serve draws no count");
    expect(three.textContent).toBe(`3 ${VERIFICATION_WORDS.check_many}`);
    expect(countOf("r2")?.textContent).toBe(`1 ${VERIFICATION_WORDS.check_one}`);
    expect(countOf("r3"), "a statement no check serves draws a count").toBeNull();
    expect(three.getAttribute("href")).toBe(`/issues/${KEY}/verification#b-r1`);
    expect(countOf("r2")?.getAttribute("href")).toBe(`/issues/${KEY}/verification#b-r2`);
    expect(three.getAttribute("tabindex"), "the count is in the tab order").toBe("-1");
    const row = rowOf(view, "spec#b-r1");
    expect(row.querySelector("[data-node-words] [data-spec-checks]")).toBeNull();
    const mark = row.querySelector(":scope > svg[data-glyph]");
    if (mark === null) throw new Error("the statement draws no mark");
    expect(
      three.compareDocumentPosition(mark) & Node.DOCUMENT_POSITION_FOLLOWING,
      "the count does not stand before the mark"
    ).not.toBe(0);
    act(() => row.focus());
    await user.keyboard("f");
    expect(document.activeElement, "f does not reach the count").toBe(three);
    await user.click(three);
    expect(locationOf(view)).toBe(`/issues/${KEY}/verification#b-r1`);
  } finally {
    view.unmount();
    read.mockRestore();
  }
});

test("a statement drawn as context is marked as such", () => {
  const { read, view } = drawBody(issueTree([statement("r1")]), [], {
    context: new Set(["spec#b-r1"]),
  });
  try {
    expect(
      view.container.querySelector("[data-spec-statement]")?.hasAttribute("data-node-context")
    ).toBe(true);
  } finally {
    view.unmount();
    read.mockRestore();
  }
});

test("a statement is drawn as a row of the page, with the id and kind every row carries", () => {
  const { read, view } = drawBody(issueTree([statement("r1")]));
  try {
    const row = view.container.querySelector("[data-node-row]");
    expect(row?.getAttribute("data-node-id")).toBe("spec#b-r1");
    expect(row?.getAttribute("data-node-type")).toBe("requirement");
    expect(row?.getAttribute("aria-level")).toBe("1");
  } finally {
    view.unmount();
    read.mockRestore();
  }
});

test("a row the address named that is no statement is drawn by its kind, with no mark", () => {
  const tree = issueTree([
    statement("r1"),
    node({ id: "comment-1", text: "A remark the address names.", type: "comment" }),
  ]);
  const { read, view } = drawBody(tree, [], { named: ["comment-1"] });
  try {
    const other = view.container.querySelector("[data-spec-other]");
    expect(other?.getAttribute("data-node-id")).toBe("comment-1");
    expect(other?.textContent).toContain("comment");
    expect(other?.textContent).toContain("A remark the address names.");
    expect(other?.querySelector("svg[data-glyph]")).toBeNull();
    expect(view.container.querySelectorAll("[data-spec-statement]")).toHaveLength(1);
    expect(view.container.querySelectorAll("[data-spec-cell]")).toHaveLength(1);
  } finally {
    view.unmount();
    read.mockRestore();
  }
});

test("a row the address keeps is drawn whole with the focus elsewhere", async () => {
  const text = `${"These words take a line of their own. ".repeat(60)}[Guide](/settings)`;
  const restore = layOut(9600);
  const near = installIntersectionObserver();
  const { read, view } = drawBody(
    issueTree([
      statement("r1"),
      node({ id: "comment-1", text, tree: displayTree(text), type: "comment" }),
    ]),
    [],
    { named: ["comment-1"] }
  );
  try {
    const row = rowOf(view, "comment-1");
    const statementRow = rowOf(view, "spec#b-r1");
    act(() => row.focus());
    act(() => statementRow.focus());
    await measureNearWords(near);
    expect(statementRow).toHaveFocus();
    expect(row.querySelector("[data-node-more]")).toBeNull();
    expect(row.querySelector<HTMLElement>("[data-node-words]")?.style.maxHeight).toBe("");
    expect(within(row).getByRole("link", { name: "Guide" })).toHaveAttribute("tabindex", "-1");
  } finally {
    view.unmount();
    read.mockRestore();
    near.restore();
    restore();
  }
});

test("an issue with no statements says so in the page's own line", () => {
  const { read, view } = drawBody(issueTree([]));
  try {
    expect(view.container.querySelector("[data-spec-empty]")?.textContent).toBe(
      EMPTY_STATE_LINES.spec
    );
    expect(view.container.querySelectorAll("[data-spec-statement]")).toHaveLength(0);
  } finally {
    view.unmount();
    read.mockRestore();
  }
});

test("the body draws one tree, named as the outline is, of the statements and their decisions", () => {
  const { read, view } = drawBody(issueTree([statement("r1"), decisionNode("d1")]), [
    decision({ block_id: "d1", kind: "agent", links: [shaped(statementRef("r1"))] }),
  ]);
  try {
    const tree = view.container.querySelector('[role="tree"]');
    expect(tree?.getAttribute("aria-label")).toBe(CONTROL_LABELS.tree);
    expect(
      [...view.container.querySelectorAll('[role="treeitem"]')].map((item) =>
        item.hasAttribute("data-spec-cell") ? "cell" : item.getAttribute("data-node-id")
      )
    ).toEqual(["cell", "spec#b-r1"]);
  } finally {
    view.unmount();
    read.mockRestore();
  }
});

test("a gap the mark does not say is drawn after the statement's words, and no check is not said twice", () => {
  const { read, view } = drawBody(
    issueTree([
      statement("r1", { gaps: ["shaped_disagreement"] }),
      statement("r2", { counts: { checks: 0, planTasks: 0 }, gaps: ["no_check"] }),
    ])
  );
  try {
    const rows = [...view.container.querySelectorAll("[data-spec-statement]")];
    expect(
      rows[0]?.querySelector("[data-node-words]")?.lastElementChild?.hasAttribute("data-node-trail")
    ).toBe(true);
    expect(
      [
        ...(rows[0]?.querySelectorAll("[data-node-words] > [data-node-trail] [data-gap-kind]") ??
          []),
      ].map((gap) => [gap.getAttribute("data-gap-kind"), gap.textContent])
    ).toEqual([["shaped_disagreement", GAP_WORDS.shaped_disagreement]]);
    expect(rows[0]?.querySelectorAll("[data-node-trail]")).toHaveLength(1);
    expect(rows[0]?.querySelectorAll("[data-gap-kind]")).toHaveLength(1);
    expect(rows[0]?.querySelector("[data-node-more]")).toBeNull();
    expect(rows[1]?.querySelectorAll("[data-gap-kind]")).toHaveLength(0);
    expect(rows[1]?.querySelector("[data-node-trail]")).toBeNull();
    expect(rows[1]?.getAttribute("data-spec-mark")).toBe("no_check");
  } finally {
    view.unmount();
    read.mockRestore();
  }
});

test("w on a statement goes to the cell beside it, whichever decision the tree's order names first", async () => {
  const made = [
    decision({
      asks: ["ask-1"],
      block_id: "d2",
      kind: "person",
      links: [shaped(statementRef("r3")), shaped(statementRef("r4"))],
    }),
    decision({ block_id: "d5", kind: "agent", links: [shaped(statementRef("r4"))] }),
  ];
  const tree = buildIssueTree({
    asks: [askRead("ask-1", "Keep both statements.")],
    coverage: coverageRead(["r3", "r4"]),
    decisions: decisionsRead(made),
    issue: issueDetails(),
  });
  expect(decisionBehind(tree, "spec#b-r4")?.id).toBe("spec#b-d5");
  const user = userEvent.setup();
  const { read, view } = drawBody(tree, made);
  try {
    const cells = [...view.container.querySelectorAll<HTMLElement>("[data-spec-cell]")];
    expect(cells.map((cell) => cell.getAttribute("data-spec-statements"))).toEqual([
      "spec#b-r3 spec#b-r4",
    ]);
    for (const id of ["spec#b-r3", "spec#b-r4"]) {
      act(() => rowOf(view, id).focus());
      await user.keyboard("w");
      expect(document.activeElement).toBe(cells[0] ?? null);
      expect(view.container.querySelector("[data-row-report]")).toBeNull();
    }
  } finally {
    view.unmount();
    read.mockRestore();
  }
});

test("from a decision's cell, j and ArrowDown move to the statement after its run, k and ArrowUp to the one before", async () => {
  const made = [
    decision({
      block_id: "d1",
      kind: "agent",
      links: [shaped(statementRef("r1")), shaped(statementRef("r2"))],
    }),
    decision({
      block_id: "d2",
      kind: "agent",
      links: [shaped(statementRef("r3")), shaped(statementRef("r4"))],
    }),
    decision({ block_id: "d3", kind: "agent", links: [shaped(statementRef("r5"))] }),
  ];
  const user = userEvent.setup();
  const { read, view } = drawBody(
    issueTree([
      ...["r1", "r2", "r3", "r4", "r5"].map((block) => statement(block)),
      ...["d1", "d2", "d3"].map((block) => decisionNode(block)),
    ]),
    made
  );
  try {
    for (const [from, key, to] of [
      ["r3", "j", "r5"],
      ["r5", "k", "r4"],
      ["r3", "{ArrowUp}", "r2"],
      ["r2", "{ArrowDown}", "r3"],
    ] as const) {
      act(() => rowOf(view, `spec#b-${from}`).focus());
      await user.keyboard("w");
      expect(document.activeElement?.hasAttribute("data-spec-cell")).toBe(true);
      await user.keyboard(key);
      expect(document.activeElement).toBe(rowOf(view, `spec#b-${to}`));
    }
  } finally {
    view.unmount();
    read.mockRestore();
  }
});

test("a cell or a link inside a statement takes the focus, its look and Details from the statement that had it", async () => {
  const user = userEvent.setup();
  const linked = "**R2.** Read [the guide](https://example.com/guide) first.";
  const { read, view } = drawBody(
    issueTree([
      statement("r1"),
      statement("r2", { text: linked, tree: displayTree(linked) }),
      decisionNode("d1"),
    ]),
    [
      decision({
        block_id: "d1",
        kind: "agent",
        links: [shaped(statementRef("r1")), shaped(statementRef("r2"))],
      }),
    ]
  );
  const looksFocused = (id: string) => rowOf(view, id).className.includes(pageFocusedRow);
  try {
    act(() => rowOf(view, "spec#b-r1").focus());
    expect(looksFocused("spec#b-r1")).toBe(true);
    expect(focusedNodeIn(view)).toEqual({ id: "spec#b-r1", type: "requirement" });
    await user.keyboard("w");
    expect(document.activeElement?.hasAttribute("data-spec-cell")).toBe(true);
    expect(looksFocused("spec#b-r1")).toBe(false);
    expect(focusedNodeIn(view)).toEqual({ id: "spec#b-d1", type: "decision" });
    act(() => rowOf(view, "spec#b-r1").focus());
    const link = await waitFor(() => {
      const found = rowOf(view, "spec#b-r2").querySelector<HTMLElement>("[data-node-words] a");
      if (found === null) throw new Error("the second statement draws no link in its words");
      return found;
    });
    act(() => link.focus());
    expect(looksFocused("spec#b-r2")).toBe(true);
    expect(looksFocused("spec#b-r1")).toBe(false);
    expect(focusedNodeIn(view)).toEqual({ id: "spec#b-r2", type: "requirement" });
  } finally {
    view.unmount();
    read.mockRestore();
  }
});

test("a press on a group's heading leaves the focus where it was", async () => {
  const user = userEvent.setup();
  const { read, view } = drawBody(
    issueTree([
      node({
        children: [statement("r1")],
        id: "comment-1",
        text: "Where the statements go.",
        type: "comment",
      }),
      statement("r2"),
    ])
  );
  try {
    const heading = view.container.querySelector<HTMLElement>("[data-spec-group-heading]");
    if (heading === null) throw new Error("the body draws no group heading");
    await user.pointer({ keys: "[MouseLeft]", target: heading });
    expect(view.container.contains(document.activeElement)).toBe(false);
    await user.pointer({ keys: "[MouseLeft]", target: rowOf(view, "spec#b-r2") });
    expect(document.activeElement).toBe(rowOf(view, "spec#b-r2"));
  } finally {
    view.unmount();
    read.mockRestore();
  }
});

test("a group's heading draws its parent's words as its author's, even where they are its kind's word", () => {
  const { read, view } = drawBody(
    issueTree([
      node({
        children: [statement("r1")],
        id: "comment-1",
        text: NODE_TYPE_NAMES.comment,
        type: "comment",
      }),
      node({ children: [statement("r2")], id: "comment-2", text: "", type: "comment" }),
    ])
  );
  try {
    const lines = [...view.container.querySelectorAll("[data-spec-group-heading] > p:last-child")];
    expect(lines.map((line) => line.textContent)).toEqual([
      NODE_TYPE_NAMES.comment,
      NODE_TYPE_NAMES.comment,
    ]);
    expect(
      lines.map((line) => line.hasAttribute(AUTHOR_TEXT_ATTRIBUTE)),
      "the heading draws its author's own words as the page's"
    ).toEqual([true, false]);
  } finally {
    view.unmount();
    read.mockRestore();
  }
});

test("an issue says it has no statements only once they are read, and a failed read says so with Retry", async () => {
  for (const out of [{ coverage: "out" }, { blocks: "out" }] as const) {
    const drawn = drawBody(issueTree([]), [], out);
    try {
      expect(drawn.view.container.querySelector("[data-spec-empty]")).toBeNull();
    } finally {
      drawn.view.unmount();
      drawn.read.mockRestore();
    }
  }
  const user = userEvent.setup();
  const { read, view } = drawBody(issueTree([]), [], { coverage: "failed" });
  try {
    const alert = await waitFor(() => alertSaying(view, STATE_LINES.statements_unreadable));
    expect(view.container.querySelector("[data-spec-empty]")).toBeNull();
    read.coverage.mockResolvedValue(coverageRead([]));
    await user.click(within(alert).getByRole("button", { name: "Retry" }));
    await waitFor(() =>
      expect(view.container.querySelector("[data-spec-empty]")?.textContent).toBe(
        EMPTY_STATE_LINES.spec
      )
    );
    expect(view.container.textContent).not.toContain(STATE_LINES.statements_unreadable);
  } finally {
    view.unmount();
    read.mockRestore();
  }
});

test("a statement carries no mark until its results and coverage are read, and failed results say so with Retry", async () => {
  const passed = check({ block_id: "c1", results: [result({ id: "p1" })] });
  const tree = issueTree([statement("r1", { children: [checkNode(passed)] })]);
  for (const out of [{ results: "out" }, { coverage: "out" }] as const) {
    const drawn = drawBody(tree, [], { checks: [passed], ...out });
    try {
      const row = rowOf(drawn.view, "spec#b-r1");
      expect(row.hasAttribute("data-spec-mark")).toBe(false);
      expect(row.querySelector(":scope > svg[data-glyph]")).toBeNull();
    } finally {
      drawn.view.unmount();
      drawn.read.mockRestore();
    }
  }
  const user = userEvent.setup();
  const { read, view } = drawBody(tree, [], { checks: [passed], results: "failed" });
  try {
    const alert = await waitFor(() => alertSaying(view, STATE_LINES.spec_results_unreadable));
    expect(rowOf(view, "spec#b-r1").hasAttribute("data-spec-mark")).toBe(false);
    read.results.mockResolvedValue(resultsOf([passed]));
    await user.click(within(alert).getByRole("button", { name: "Retry" }));
    await waitFor(() =>
      expect(rowOf(view, "spec#b-r1").getAttribute("data-spec-mark")).toBe("met")
    );
  } finally {
    view.unmount();
    read.mockRestore();
  }
});

test("a statement carries no mark while the Verification document's blocks are out, and a failed read says so with Retry", async () => {
  const passed = check({ block_id: "c1", results: [result({ id: "p1" })] });
  const tree = issueTree([statement("r1")]);
  const waiting = drawBody(tree, [], { checks: [passed], verification: "out" });
  try {
    const row = rowOf(waiting.view, "spec#b-r1");
    expect(
      row.hasAttribute("data-spec-mark"),
      "a statement is marked before its checks are read"
    ).toBe(false);
  } finally {
    waiting.view.unmount();
    waiting.read.mockRestore();
  }
  const { read, view } = drawBody(tree, [], { checks: [passed], verification: "failed" });
  try {
    const alert = await waitFor(() => {
      const shown = view.container.querySelector<HTMLElement>('[role="alert"]');
      if (shown === null)
        throw new Error("a failed read of the Verification document says nothing");
      return shown;
    });
    const line = alert.closest<HTMLElement>("[data-failed-read]") ?? alert;
    expect(within(line).getByRole("button", { name: "Retry" })).toBeDefined();
    expect(rowOf(view, "spec#b-r1").hasAttribute("data-spec-mark")).toBe(false);
  } finally {
    view.unmount();
    read.mockRestore();
  }
});

test("a read that fails again over the answer the page holds keeps every mark and says nothing failed", async () => {
  const passed = check({ block_id: "c1", results: [result({ id: "p1" })] });
  const tree = issueTree([statement("r1", { children: [checkNode(passed)] })]);
  const { client, read, view } = drawBody(tree, [], { checks: [passed] });
  try {
    await waitFor(() =>
      expect(rowOf(view, "spec#b-r1").getAttribute("data-spec-mark")).toBe("met")
    );
    read.results.mockRejectedValue(new Error("offline"));
    read.coverage.mockRejectedValue(new Error("offline"));
    read.blocks.mockRejectedValue(new Error("offline"));
    await act(async () => {
      await client.invalidateQueries();
    });
    await waitFor(() =>
      expect(client.getQueryState(issueResultsQuery(KEY).queryKey)?.status).toBe("error")
    );
    expect(
      rowOf(view, "spec#b-r1").getAttribute("data-spec-mark"),
      "a failed read again over the held results drops the statement's mark"
    ).toBe("met");
    expect(view.container.textContent).not.toContain(STATE_LINES.spec_results_unreadable);
    expect(view.container.textContent).not.toContain(STATE_LINES.statements_unreadable);
  } finally {
    view.unmount();
    read.mockRestore();
  }
});

test("a read that fails again over the statements and decisions the page holds keeps the empty line and the cells, and says nothing failed", async () => {
  const empty = drawBody(issueTree([]));
  try {
    expect(empty.view.container.querySelector("[data-spec-empty]")?.textContent).toBe(
      EMPTY_STATE_LINES.spec
    );
    empty.read.coverage.mockRejectedValue(new Error("offline"));
    empty.read.blocks.mockRejectedValue(new Error("offline"));
    await act(async () => {
      await empty.client.invalidateQueries();
    });
    await waitFor(() =>
      expect(empty.client.getQueryState(issueCoverageQuery(KEY).queryKey)?.status).toBe("error")
    );
    expect(
      empty.view.container.querySelector("[data-spec-empty]")?.textContent,
      "a failed read again over the held coverage takes the empty line away"
    ).toBe(EMPTY_STATE_LINES.spec);
    expect(empty.view.container.textContent).not.toContain(STATE_LINES.statements_unreadable);
  } finally {
    empty.view.unmount();
    empty.read.mockRestore();
  }
  const { client, read, view } = drawBody(issueTree([statement("r1")]));
  try {
    expect(view.container.querySelector("[data-spec-nothing]")).not.toBeNull();
    read.decisions.mockRejectedValue(new Error("offline"));
    await act(async () => {
      await client.invalidateQueries({ queryKey: ["decisions", KEY] });
    });
    await waitFor(() => expect(client.getQueryState(["decisions", KEY])?.status).toBe("error"));
    expect(
      view.container.querySelector("[data-spec-nothing]"),
      "a failed read again over the held decisions takes the cell's words away"
    ).not.toBeNull();
    expect(view.container.textContent).not.toContain(STATE_LINES.issue_decisions_unreadable);
  } finally {
    view.unmount();
    read.mockRestore();
  }
});

test("Retry over a failed read of the Verification document's blocks reads them again and marks the statement", async () => {
  const user = userEvent.setup();
  const passed = check({ block_id: "c1", results: [result({ id: "p1" })] });
  const tree = issueTree([statement("r1", { children: [checkNode(passed)] })]);
  const { read, view } = drawBody(tree, [], { checks: [passed], verification: "failed" });
  try {
    const alert = await waitFor(() => alertSaying(view, STATE_LINES.spec_results_unreadable));
    expect(rowOf(view, "spec#b-r1").hasAttribute("data-spec-mark")).toBe(false);
    read.blocks.mockResolvedValue([]);
    await user.click(within(alert).getByRole("button", { name: "Retry" }));
    await waitFor(() =>
      expect(rowOf(view, "spec#b-r1").getAttribute("data-spec-mark")).toBe("met")
    );
    expect(view.container.textContent).not.toContain(STATE_LINES.spec_results_unreadable);
  } finally {
    view.unmount();
    read.mockRestore();
  }
});

function layOut(height: number): () => void {
  const own = Object.getOwnPropertyDescriptor(HTMLElement.prototype, "scrollHeight");
  Object.defineProperty(HTMLElement.prototype, "scrollHeight", {
    configurable: true,
    get: () => height,
  });
  const box = spyOn(HTMLElement.prototype, "getBoundingClientRect").mockReturnValue(
    new DOMRect(0, 0, 600, height)
  );
  return () => {
    if (own === undefined) Reflect.deleteProperty(HTMLElement.prototype, "scrollHeight");
    else Object.defineProperty(HTMLElement.prototype, "scrollHeight", own);
    box.mockRestore();
  };
}

test("a press on a link inside a statement leaves every statement as drawn until it ends, and then the statement takes the focus", async () => {
  const user = userEvent.setup();
  const linked = "**R2.** Read [the guide](https://example.com/guide) first.";
  const { read, view } = drawBody(
    issueTree([statement("r1"), statement("r2", { text: linked, tree: displayTree(linked) })])
  );
  const looksFocused = (id: string) => rowOf(view, id).className.includes(pageFocusedRow);
  try {
    act(() => rowOf(view, "spec#b-r1").focus());
    expect(looksFocused("spec#b-r1")).toBe(true);
    const pressed = rowOf(view, "spec#b-r2");
    const link = await waitFor(() => {
      const found = pressed.querySelector<HTMLElement>("[data-node-words] a");
      if (found === null) throw new Error("the statement draws no link in its words");
      return found;
    });
    link.addEventListener("click", (event) => event.preventDefault());

    await user.pointer({ keys: "[MouseLeft>]", target: link });
    expect(document.activeElement, "the press did not focus the link it went down on").toBe(link);
    expect(looksFocused("spec#b-r2"), "the held press drew the pressed statement focused").toBe(
      false
    );
    expect(
      looksFocused("spec#b-r1"),
      "the held press took the focused look from the statement that had it"
    ).toBe(true);
    expect(focusedNodeIn(view).id, "the held press moved Details").toBe("spec#b-r1");

    await user.pointer({ keys: "[/MouseLeft]" });
    await waitFor(() => expect(looksFocused("spec#b-r2")).toBe(true));
    expect(looksFocused("spec#b-r1")).toBe(false);
    expect(focusedNodeIn(view)).toEqual({ id: "spec#b-r2", type: "requirement" });
  } finally {
    view.unmount();
    read.mockRestore();
  }
});

function specEditor(): ReactNode {
  return (
    <DocumentStage artifactId="artifact-spec">
      <div data-test-spec-editor="" tabIndex={-1} />
    </DocumentStage>
  );
}

test("Enter on a statement puts the caret in its words through the outline's editing", async () => {
  const user = userEvent.setup();
  const onEditing = mock<OnEditing>(() => {});
  const { read, view } = drawBody(
    issueTree([statement("r1", { gaps: ["shaped_disagreement"] }), statement("r2")]),
    [],
    { editor: specEditor(), onEditing }
  );
  try {
    const row = rowOf(view, "spec#b-r1");
    const words = row.querySelector("[data-node-words]");
    const original = "The page draws r1.";
    expect(words?.textContent).toContain(original);
    expect(words?.querySelector("[data-node-trail]")).not.toBeNull();
    expect(row).toHaveAttribute("data-editable");
    act(() => row.focus());
    await user.keyboard("{Enter}");

    expect(locationOf(view)).toBe("/");
    expect(onEditing).toHaveBeenCalledWith(
      "artifact-spec",
      expect.objectContaining({ constructed: expect.any(Function), handle: expect.any(Function) })
    );
    const editor = words?.querySelector<HTMLElement>("[data-test-spec-editor]");
    expect(editor).toBeInTheDocument();
    expect(words?.textContent).not.toContain(original);
    expect(words?.querySelector("[data-node-trail]")).toBeNull();
    expect(row.querySelector("[data-node-trail]")).toBeInTheDocument();
    expect(rowOf(view, "spec#b-r2").textContent).toContain("The page draws r2.");

    act(() => editor?.focus());
    await user.keyboard("{Escape}");
    expect(document.activeElement).toBe(row);
    expect(editor).not.toBeInTheDocument();
    expect(words?.textContent).toContain(original);
    expect(onEditing.mock.calls.at(-1)?.[0]).toBeUndefined();
  } finally {
    view.unmount();
    read.mockRestore();
  }
});

test("a press on a statement's words puts the caret in them, and a press on a link in them follows the link", async () => {
  const user = userEvent.setup();
  const onEditing = mock<OnEditing>(() => {});
  const destination = "/settings";
  const linked = `Read [the settings page](${destination}) first.`;
  const { read, view } = drawBody(
    issueTree([statement("r1", { text: linked, tree: displayTree(linked) }), statement("r2")]),
    [],
    { editor: specEditor(), onEditing }
  );
  try {
    const row = rowOf(view, "spec#b-r1");
    const link = await within(row).findByRole("link", { name: "the settings page" });
    const words = link.closest<HTMLElement>("[data-node-words]");
    if (words === null) throw new Error("the link is not in the statement's words");
    act(() => row.focus());
    onEditing.mockClear();
    await user.click(link);
    expect(locationOf(view)).toBe(destination);
    expect(onEditing).not.toHaveBeenCalled();
    expect(link).toBeInTheDocument();

    act(() => row.focus());
    await user.pointer({ keys: "[MouseLeft>]", target: words });
    expect(onEditing).not.toHaveBeenCalled();
    expect(link).toBeInTheDocument();
    await user.pointer({ keys: "[/MouseLeft]" });
    await waitFor(() =>
      expect(onEditing).toHaveBeenCalledWith(
        "artifact-spec",
        expect.objectContaining({ constructed: expect.any(Function), handle: expect.any(Function) })
      )
    );
    expect(words.querySelector("[data-test-spec-editor]")).toBeInTheDocument();
    expect(link).not.toBeInTheDocument();
    expect(locationOf(view)).toBe(destination);
  } finally {
    view.unmount();
    read.mockRestore();
  }
});

test("an edit in a statement's editor that takes the words filter's match out of it hands the focus to the statement now in its place once a read drops its row", async () => {
  const user = userEvent.setup();
  const schema = new Schema({
    nodes: {
      doc: { content: "paragraph+" },
      paragraph: { attrs: { blockId: { default: null } }, content: "text*", toDOM: () => ["p", 0] },
      text: {},
    },
  });
  const editorView = new EditorView(null, {
    state: EditorState.create({
      doc: schema.node("doc", null, [
        schema.node("paragraph", { blockId: "r2" }, schema.text("R2. The page draws r2.")),
      ]),
    }),
  });
  const onEditing = mock<OnEditing>((artifactId, handlers) => {
    if (artifactId !== undefined) handlers?.handle({ view: editorView });
  });
  const editor = (
    <DocumentStage artifactId="artifact-spec">
      <div contentEditable suppressContentEditableWarning>
        <section data-block-id="r2">
          <p>R2. The page draws r2.</p>
        </section>
      </div>
    </DocumentStage>
  );
  const { read, reread, view } = drawBody(
    issueTree([statement("r1"), statement("r2"), statement("r3")]),
    [],
    { editor, onEditing, query: "draws" }
  );
  try {
    const row = rowOf(view, "spec#b-r2");
    act(() => row.focus());
    await user.keyboard("{Enter}");
    await waitFor(() => {
      const text = row.querySelector('[data-block-id="r2"] p')?.firstChild;
      expect(text, "the stage drew no words of the statement's block").toBeInstanceOf(Text);
      expect(window.getSelection()?.anchorNode, "Enter put no caret in the statement").toBe(text);
    });

    act(() => {
      const { state } = editorView;
      const from = 1 + state.doc.textContent.indexOf("draws");
      editorView.dispatch(state.tr.insertText("shows", from, from + "draws".length));
    });
    expect(editorView.state.doc.textContent, "the reader's edit did not go in").toBe(
      "R2. The page shows r2."
    );

    await act(async () =>
      reread(
        issueTree([
          statement("r1"),
          statement("r2", { text: "**R2.** The page shows r2." }),
          statement("r3"),
        ])
      )
    );
    expect(
      view.container.querySelector(nodeRowSelectorOf("spec#b-r2")),
      "the read did not drop the statement the edit took out of the filter"
    ).toBeNull();
    expect(
      onEditing.mock.calls.at(-1)?.[0],
      "the editing of the statement the read dropped went on"
    ).toBeUndefined();
    await nextFrame();
    expect(
      document.activeElement,
      "the read that dropped the statement the reader's edit took out of their filter left the focus on the page's body, or not on the statement now in its place"
    ).toBe(rowOf(view, "spec#b-r3"));
  } finally {
    view.unmount();
    editorView.destroy();
    read.mockRestore();
  }
});

test("a drag that selects a statement's words keeps the selection and opens no editor", async () => {
  const user = userEvent.setup();
  const onEditing = mock<OnEditing>(() => {});
  const { read, view } = drawBody(
    issueTree([statement("r1", { text: "The page draws r1." }), statement("r2")]),
    [],
    { editor: specEditor(), onEditing }
  );
  try {
    const row = rowOf(view, "spec#b-r1");
    const words = within(row).getByText("The page draws r1.");
    await user.pointer([
      { keys: "[MouseLeft>]", offset: 0, target: words },
      { offset: 8, target: words },
      { keys: "[/MouseLeft]", target: words },
    ]);
    expect(window.getSelection()?.toString(), "the drag selected no words").toBe("The page");
    await act(async () => {
      const { promise, resolve } = Promise.withResolvers<void>();
      setTimeout(resolve, 0);
      await promise;
    });
    expect(onEditing, "the drag opened the editor").not.toHaveBeenCalledWith(
      "artifact-spec",
      expect.any(Function)
    );
    expect(row.querySelector("[data-test-spec-editor]")).toBeNull();
    expect(window.getSelection()?.toString(), "the drag's selection was lost").toBe("The page");
    expect(row).toHaveFocus();
  } finally {
    view.unmount();
    read.mockRestore();
  }
});

test("a press on a decision's cell or away from it changes what the body draws only once it ends", async () => {
  const stored = "Keep the memo in the pane.\n\n  It reads better there -  really.";
  const user = userEvent.setup();
  const { read, view } = drawBody(
    issueTree([
      answeredAsk("ask-1", { text: stored }),
      statement("r1"),
      decisionNode("d1", {
        chips: [{ answered: true, gone: false, reading: { words: "r1" }, ref: statementRef("r1") }],
      }),
    ]),
    [
      decision({
        asks: ["ask-1"],
        block_id: "d1",
        kind: "person",
        links: [shaped(statementRef("r1"))],
      }),
    ]
  );
  const whole = () => view.container.querySelector("[data-spec-whole-answer]")?.textContent;
  const looksFocused = () => rowOf(view, "spec#b-r1").className.includes(pageFocusedRow);
  try {
    act(() => rowOf(view, "spec#b-r1").focus());
    const cell = view.container.querySelector<HTMLElement>("[data-spec-cell]");
    if (cell === null) throw new Error("the body draws no cell");

    await user.pointer({ keys: "[MouseLeft>]", target: cell });
    expect(document.activeElement, "the press did not focus the cell it went down on").toBe(cell);
    expect(whole(), "the held press drew the whole answer").toBeUndefined();
    expect(looksFocused(), "the held press took the statement's focused look").toBe(true);
    await user.pointer({ keys: "[/MouseLeft]" });
    await waitFor(() => expect(whole()).toBe(stored));
    expect(looksFocused()).toBe(false);

    await user.pointer({ keys: "[MouseLeft>]", target: rowOf(view, "spec#b-r1") });
    expect(document.activeElement).toBe(rowOf(view, "spec#b-r1"));
    expect(whole(), "the held press on a statement closed the cell's whole answer").toBe(stored);
    expect(looksFocused(), "the held press drew the statement focused").toBe(false);
    await user.pointer({ keys: "[/MouseLeft]" });
    await waitFor(() => expect(looksFocused()).toBe(true));
    expect(whole()).toBeUndefined();
  } finally {
    view.unmount();
    read.mockRestore();
  }
});

test("a statement or a cell a key moves the focus to is scrolled down from under the column heads", async () => {
  const user = userEvent.setup();
  const boxes = spyOn(HTMLElement.prototype, "getBoundingClientRect").mockImplementation(function (
    this: HTMLElement
  ) {
    if (this.hasAttribute("data-spec-head")) return new DOMRect(0, 0, 1000, 31);
    if (this.dataset.nodeId === "spec#b-r2") return new DOMRect(0, 27, 600, 48);
    if (this.parentElement?.hasAttribute("data-spec-cell") === true && this.tagName === "DIV") {
      return new DOMRect(0, 10, 280, 120);
    }
    return new DOMRect(0, 200, 600, 48);
  });
  const scrolls = spyOn(window, "scrollBy").mockImplementation(() => {});
  const { read, view } = drawBody(
    issueTree([statement("r1"), statement("r2"), decisionNode("d1")]),
    [decision({ block_id: "d1", kind: "agent", links: [shaped(statementRef("r2"))] })]
  );
  const scrolledBy = (): unknown[] => scrolls.mock.calls.map((call): unknown => call[1]);
  try {
    act(() => rowOf(view, "spec#b-r1").focus());
    expect(scrolledBy(), "a statement clear of the heads was scrolled").toEqual([]);
    await user.keyboard("{ArrowDown}");
    expect(document.activeElement).toBe(rowOf(view, "spec#b-r2"));
    expect(scrolledBy(), "the statement stays under the heads").toContainEqual(27 - 31 - 8);
    scrolls.mockClear();
    await user.keyboard("w");
    expect(document.activeElement?.getAttribute("data-decision-id")).toBe("spec#b-d1");
    expect(scrolledBy(), "the cell's words stay under the heads").toContainEqual(10 - 31 - 8);
  } finally {
    view.unmount();
    read.mockRestore();
    scrolls.mockRestore();
    boxes.mockRestore();
  }
});

function layOutPage(
  boxOf: (element: HTMLElement) => DOMRect | undefined,
  scroll?: (delta: number) => void
) {
  const sizes = installResizeObserver();
  const boxes = spyOn(HTMLElement.prototype, "getBoundingClientRect").mockImplementation(function (
    this: HTMLElement
  ) {
    if (this.hasAttribute("data-spec-head")) return new DOMRect(0, 0, 1000, 31);
    return boxOf(this) ?? new DOMRect(0, 200, 600, 48);
  });
  const scrolls = spyOn(window, "scrollBy").mockImplementation(
    (_x?: number | ScrollToOptions, y?: number) => {
      if (typeof y === "number") scroll?.(y);
    }
  );
  return {
    resize: sizes.resize,
    restore: () => {
      scrolls.mockRestore();
      boxes.mockRestore();
      sizes.restore();
    },
    scrolledBy: (): unknown[] => scrolls.mock.calls.map((call): unknown => call[1]),
  };
}

test("a drag over an unfocused statement's words gives it the focus and moves no page", async () => {
  const user = userEvent.setup();
  const page = layOutPage((element) =>
    element.dataset.nodeId === "spec#b-r2" && element.hasAttribute("data-spec-statement")
      ? new DOMRect(0, -200, 600, 3 * window.innerHeight)
      : undefined
  );
  const { read, view } = drawBody(
    issueTree([statement("r1"), statement("r2", { text: "The page draws r2." })])
  );
  try {
    const first = rowOf(view, "spec#b-r1");
    const tall = rowOf(view, "spec#b-r2");
    const words = within(tall).getByText("The page draws r2.");
    act(() => first.focus());
    expect(tall).not.toHaveFocus();

    await user.pointer([
      { keys: "[MouseLeft>]", offset: 0, target: words },
      { offset: 8, target: words },
      { keys: "[/MouseLeft]", target: words },
    ]);
    await waitFor(() => expect(tall.className).toContain(pageFocusedRow));
    expect(tall).toHaveFocus();
    expect(window.getSelection()?.toString()).toBe("The page");
    page.resize(tall);
    page.resize(document.body);
    expect(page.scrolledBy(), "the press placed the tall statement").toEqual([]);

    await user.keyboard("{ArrowUp}");
    expect(first).toHaveFocus();
    await user.keyboard("{ArrowDown}");
    expect(tall).toHaveFocus();
    expect(page.scrolledBy(), "the later key did not place the tall statement").toContainEqual(
      -200 - 31 - 8
    );
  } finally {
    view.unmount();
    read.mockRestore();
    page.restore();
  }
});

test("a press on a decision cell's words deep in a run taller than the screen moves no page", async () => {
  const user = userEvent.setup();
  const page = layOutPage((element) => {
    if (element.hasAttribute("data-spec-cell")) {
      return new DOMRect(0, -2 * window.innerHeight, 280, 4 * window.innerHeight);
    }
    if (element.hasAttribute("data-spec-cell-words")) return new DOMRect(0, 75, 280, 120);
    return undefined;
  });
  const run = ["r1", "r2", "r3"];
  const { read, view } = drawBody(
    issueTree([...run.map((block) => statement(block)), decisionNode("d1")]),
    [
      decision({
        block_id: "d1",
        kind: "agent",
        links: run.map((block) => shaped(statementRef(block))),
      }),
    ]
  );
  try {
    act(() => rowOf(view, "spec#b-r2").focus());
    const cell = view.container.querySelector<HTMLElement>("[data-spec-cell]");
    const words = cell?.querySelector<HTMLElement>("[data-spec-quote]");
    if (cell == null || words == null) throw new Error("the body draws no decision's words");
    await user.click(words);
    await waitFor(() => expect(document.activeElement).toBe(cell));
    page.resize(document.body);
    page.resize(document.body);
    expect(page.scrolledBy(), "the press moved the page").toEqual([]);
  } finally {
    view.unmount();
    read.mockRestore();
    page.restore();
  }
});

test("a key that moves the focus to a statement taller than the screen moves no page", async () => {
  const user = userEvent.setup();
  let readOn = false;
  const page = layOutPage((element) =>
    readOn && element.dataset.nodeId === "spec#b-r2" && element.hasAttribute("data-spec-statement")
      ? new DOMRect(0, -window.innerHeight, 600, 3 * window.innerHeight)
      : undefined
  );
  const linked = "**R2.** Read [the guide](https://example.com/guide) first.";
  const { read, view } = drawBody(
    issueTree([statement("r1"), statement("r2", { text: linked, tree: displayTree(linked) })])
  );
  try {
    const tall = rowOf(view, "spec#b-r2");
    const link = await waitFor(() => {
      const found = tall.querySelector<HTMLElement>("[data-node-words] a");
      if (found === null) throw new Error("the statement draws no link in its words");
      return found;
    });
    act(() => tall.focus());
    readOn = true;
    await user.keyboard("f");
    expect(document.activeElement, "f did not reach the link in the statement's words").toBe(link);
    page.resize(document.body);
    page.resize(document.body);
    await user.keyboard("{Escape}");
    expect(document.activeElement, "Escape did not give the statement back").toBe(tall);
    page.resize(document.body);
    page.resize(document.body);
    expect(page.scrolledBy(), "a key moved the page").toEqual([]);
  } finally {
    view.unmount();
    read.mockRestore();
    page.restore();
  }
});

test("a page that grows above a held statement keeps the statement where it stands", async () => {
  const user = userEvent.setup();
  let top = 200;
  const page = layOutPage((element) =>
    element.dataset.nodeId === "spec#b-r2" && element.hasAttribute("data-spec-statement")
      ? new DOMRect(0, top, 600, 48)
      : undefined
  );
  const { read, view } = drawBody(issueTree([statement("r1"), statement("r2")]));
  try {
    act(() => rowOf(view, "spec#b-r1").focus());
    await user.keyboard("{ArrowDown}");
    expect(document.activeElement).toBe(rowOf(view, "spec#b-r2"));
    top += 120;
    page.resize(document.body);
    expect(
      page.scrolledBy(),
      "the hold left the statement where the page's growth pushed it"
    ).toEqual([120]);
  } finally {
    view.unmount();
    read.mockRestore();
    page.restore();
  }
});

test("a hold keeps the row where the reader left it when the page scrolls it of its own accord", async () => {
  const user = userEvent.setup();
  let contentTop = 200;
  let scroll = 0;
  let limit = 95;
  const page = layOutPage(
    (element) =>
      element.dataset.nodeId === "spec#b-r2"
        ? new DOMRect(0, contentTop - scroll, 600, 48)
        : undefined,
    (delta) => {
      scroll = Math.min(scroll + delta, limit);
    }
  );
  const { read, view } = drawBody(issueTree([statement("r1"), statement("r2")]));
  try {
    act(() => rowOf(view, "spec#b-r1").focus());
    await user.keyboard("{ArrowDown}");
    expect(rowOf(view, "spec#b-r2")).toHaveFocus();
    page.resize(document.body);

    scroll = 50;
    act(() => window.dispatchEvent(new Event("scroll")));
    contentTop += 120;
    page.resize(document.body);
    expect(page.scrolledBy(), "the page's scroll changed the target of the hold").toEqual([70]);
    expect(contentTop - scroll).toBe(225);

    limit = 200;
    page.resize(document.body);
    expect(contentTop - scroll).toBe(200);
    expect(page.scrolledBy()).toEqual([70, 25]);
  } finally {
    view.unmount();
    read.mockRestore();
    page.restore();
  }
});

test("a placing after the press counts as where the held statement stands", async () => {
  const user = userEvent.setup();
  let top = 15;
  const page = layOutPage(
    (element) =>
      element.dataset.nodeId === "spec#b-r2" && element.hasAttribute("data-spec-statement")
        ? new DOMRect(0, top, 600, 48)
        : undefined,
    (delta) => {
      top -= delta;
    }
  );
  const { read, view } = drawBody(issueTree([statement("r1"), statement("r2")]));
  try {
    const pressed = rowOf(view, "spec#b-r2");
    const bullet = pressed.querySelector<HTMLElement>(":scope > span");
    if (bullet === null) throw new Error("the statement draws no bullet");
    await user.click(bullet);
    await waitFor(() => expect(pressed.className).toContain(pageFocusedRow));
    expect(top).toBe(39);
    page.resize(document.body);
    expect(page.scrolledBy(), "the hold scrolled the page back over the placing").toEqual([-24]);
    top += 40;
    page.resize(document.body);
    expect(
      page.scrolledBy(),
      "the hold left the placed statement where the page's growth pushed it"
    ).toEqual([-24, 40]);
  } finally {
    view.unmount();
    read.mockRestore();
    page.restore();
  }
});

function askedOf(read: Reads): Record<string, number> {
  return {
    asks: read.asks.mock.calls.length,
    blocks: read.blocks.mock.calls.length,
    coverage: read.coverage.mock.calls.length,
    decisions: read.decisions.mock.calls.length,
    results: read.results.mock.calls.length,
  };
}

test("a refused read of a document the view draws nothing from leaves every statement drawn and marked", async () => {
  const passed = check({ block_id: "c1", results: [result({ id: "p1" })] });
  const tree = issueTree([statement("r1", { children: [checkNode(passed)] })]);
  for (const [refused, document] of [[{ plan: "failed" }, "artifact-plan"]] as const) {
    const { client, read, view } = drawBody(tree, [], { checks: [passed], ...refused });
    try {
      await waitFor(() =>
        expect(client.getQueryState(artifactBlocksQuery(document).queryKey)?.status).toBe("error")
      );
      expect(rowOf(view, "spec#b-r1").getAttribute("data-spec-mark"), document).toBe("met");
      expect(view.container.querySelector('[role="alert"]'), document).toBeNull();
    } finally {
      view.unmount();
      read.mockRestore();
    }
  }
});

test("a refused decisions read says so in its own line, and its Retry asks that read alone again", async () => {
  const user = userEvent.setup();
  const made = [decision({ block_id: "d1", kind: "agent", links: [shaped(statementRef("r1"))] })];
  const { read, view } = drawBody(issueTree([statement("r1"), decisionNode("d1")]), made, {
    decisions: "failed",
  });
  try {
    const alert = await waitFor(() => alertSaying(view, STATE_LINES.issue_decisions_unreadable));
    expect(view.container.querySelectorAll('[role="alert"]')).toHaveLength(1);
    expect(view.container.querySelector("[data-spec-cell][data-decision-id]")).toBeNull();
    read.decisions.mockResolvedValue(decisionsRead(made));
    const before = askedOf(read);
    await user.click(within(alert).getByRole("button", { name: "Retry" }));
    await waitFor(() =>
      expect(
        view.container.querySelector("[data-spec-cell]")?.getAttribute("data-decision-id")
      ).toBe("spec#b-d1")
    );
    expect(askedOf(read)).toEqual({ ...before, decisions: before.decisions + 1 });
    expect(view.container.querySelector('[role="alert"]')).toBeNull();
  } finally {
    view.unmount();
    read.mockRestore();
  }
});

test("a refused read's line stays, its Retry busy, while the read runs again, and leaves once it answers", async () => {
  const user = userEvent.setup();
  const made = [decision({ block_id: "d1", kind: "agent", links: [shaped(statementRef("r1"))] })];
  const { read, view } = drawBody(issueTree([statement("r1"), decisionNode("d1")]), made, {
    decisions: "failed",
  });
  try {
    const line = await waitFor(() => alertSaying(view, STATE_LINES.issue_decisions_unreadable));
    const answer = Promise.withResolvers<IssueDecisions>();
    read.decisions.mockReturnValue(answer.promise);
    await user.click(within(line).getByRole("button", { name: "Retry" }));
    expect(alertSaying(view, STATE_LINES.issue_decisions_unreadable)).toBe(line);
    expect(within(line).getByRole("button", { name: "Retry" }).getAttribute("aria-busy")).toBe(
      "true"
    );
    await act(async () => answer.resolve(decisionsRead(made)));
    await waitFor(() => expect(view.container.querySelector('[role="alert"]')).toBeNull());
    await waitFor(() =>
      expect(
        view.container.querySelector("[data-spec-cell]")?.getAttribute("data-decision-id")
      ).toBe("spec#b-d1")
    );
  } finally {
    view.unmount();
    read.mockRestore();
  }
});

test("a refused read's alert is said again for a new refusal, and not when its run pauses offline with no new refusal", async () => {
  const made = [decision({ block_id: "d1", kind: "agent", links: [shaped(statementRef("r1"))] })];
  const { client, read, redraw, view } = drawBody(
    issueTree([statement("r1"), decisionNode("d1")]),
    made,
    { decisions: "failed" }
  );
  try {
    await waitFor(() => alertSaying(view, STATE_LINES.issue_decisions_unreadable));
    client.setQueryDefaults(["decisions", KEY], { retry: 1, retryDelay: 30 });
    redraw(false);
    redraw(true);
    const line = alertSaying(view, STATE_LINES.issue_decisions_unreadable);
    const first = within(line).getByRole("alert");
    const retry = within(line).getByRole("button", { name: "Retry" });
    act(() => retry.click());
    act(() => onlineManager.setOnline(false));
    await waitFor(() =>
      expect(client.getQueryState(["decisions", KEY])?.fetchStatus).toBe("paused")
    );
    expect(alertSaying(view, STATE_LINES.issue_decisions_unreadable)).toBe(line);
    expect(
      within(line).getByRole("alert"),
      "a run that paused with no new refusal said the failure again"
    ).toBe(first);
    act(() => onlineManager.setOnline(true));
    await waitFor(() => expect(within(line).getByRole("alert")).not.toBe(first));
  } finally {
    onlineManager.setOnline(true);
    view.unmount();
    read.mockRestore();
  }
});

test("a line's alert is said again for a new refusal of one read where another of its reads answers in the same render", async () => {
  const user = userEvent.setup();
  const { client, read, view } = drawBody(issueTree([statement("r1")]), [], {
    blocks: "failed",
    coverage: "failed",
  });
  const coverage = issueCoverageQuery(KEY).queryKey;
  const blocks = artifactBlocksQuery("artifact-spec").queryKey;
  let notifications: HeldNotifications | undefined;
  try {
    await waitFor(() => {
      expect(client.getQueryState(coverage)?.errorUpdateCount).toBe(1);
      expect(client.getQueryState(blocks)?.errorUpdateCount).toBe(1);
    });
    const line = alertSaying(view, STATE_LINES.statements_unreadable);
    const first = within(line).getByRole("alert");
    const answer = Promise.withResolvers<IssueCoverage>();
    const refusal = Promise.withResolvers<never>();
    read.coverage.mockReturnValue(answer.promise);
    read.blocks.mockReturnValue(refusal.promise);
    await user.click(within(line).getByRole("button", { name: "Retry" }));
    expect(within(line).getByRole("alert"), "a Retry with no new refusal said it again").toBe(
      first
    );
    notifications = holdNotifications();
    await act(async () => {
      answer.resolve(coverageRead([]));
      refusal.reject(new Error("offline"));
    });
    expect(client.getQueryState(coverage)?.data, "the coverage did not answer").toBeDefined();
    expect(client.getQueryState(blocks)?.errorUpdateCount, "the blocks were not refused").toBe(2);
    expect(within(line).getByRole("alert"), "the body drew a read it was not told of").toBe(first);
    notifications.tell();
    expect(alertSaying(view, STATE_LINES.statements_unreadable)).toBe(line);
    expect(
      within(line).getByRole("alert"),
      "a new refusal of the spec's blocks, as the coverage answered, was not said again"
    ).not.toBe(first);
  } finally {
    notifications?.tell();
    view.unmount();
    read.mockRestore();
  }
});

test("a line's alert is said again where the issue names a spec of another id whose blocks read was refused too", async () => {
  const { client, read, redraw, view } = drawBody(issueTree([statement("r1")]), [], {
    blocks: "failed",
  });
  const other = artifact("artifact-spec-2", "spec-2", true);
  const blocks = artifactBlocksQuery(other.id);
  try {
    const line = await waitFor(() => alertSaying(view, STATE_LINES.statements_unreadable));
    const first = within(line).getByRole("alert");
    await act(() => client.prefetchQuery(blocks));
    expect(client.getQueryState(blocks.queryKey)?.errorUpdateCount).toBe(1);
    read.blocks.mockReturnValue(new Promise<never>(() => {}));
    const base = issueDetails();
    redraw(true, {
      ...base,
      artifacts: [other, ...base.artifacts.filter(({ primary }) => !primary)],
      primary_artifact_id: other.id,
    });
    expect(alertSaying(view, STATE_LINES.statements_unreadable)).toBe(line);
    expect(
      within(line).getByRole("alert"),
      "the refusal of the new spec's blocks was not said again"
    ).not.toBe(first);
  } finally {
    view.unmount();
    read.mockRestore();
  }
});

test("a line's alert is not said again where the issue names again a spec whose refused blocks read the line counted", async () => {
  const { client, read, redraw, view } = drawBody(issueTree([statement("r1")]), [], {
    blocks: "failed",
  });
  const other = artifact("artifact-spec-2", "spec-2", true);
  try {
    const line = await waitFor(() => alertSaying(view, STATE_LINES.statements_unreadable));
    const first = within(line).getByRole("alert");
    await act(() => client.prefetchQuery(artifactBlocksQuery(other.id)));
    read.blocks.mockReturnValue(new Promise<never>(() => {}));
    const base = issueDetails();
    redraw(true, {
      ...base,
      artifacts: [other, ...base.artifacts.filter(({ primary }) => !primary)],
      primary_artifact_id: other.id,
    });
    const second = within(line).getByRole("alert");
    expect(second, "the refusal of the new spec's blocks was not said again").not.toBe(first);
    redraw(true, base);
    expect(alertSaying(view, STATE_LINES.statements_unreadable)).toBe(line);
    expect(
      within(line).getByRole("alert"),
      "the first spec's blocks, whose refusal the line counted, said it again"
    ).toBe(second);
  } finally {
    view.unmount();
    read.mockRestore();
  }
});

test("a line that stands again where the issue names again a spec whose refused blocks read it counted is drawn without speaking", async () => {
  const { read, redraw, view } = drawBody(issueTree([statement("r1")]), [], { blocks: "failed" });
  const other = artifact("artifact-spec-2", "spec-2", true);
  try {
    await waitFor(() => alertSaying(view, STATE_LINES.statements_unreadable));
    read.blocks.mockReturnValue(new Promise<never>(() => {}));
    const base = issueDetails();
    redraw(true, {
      ...base,
      artifacts: [other, ...base.artifacts.filter(({ primary }) => !primary)],
      primary_artifact_id: other.id,
    });
    expect(
      view.queryByText(STATE_LINES.statements_unreadable),
      "the line stayed on a read out with no refusal"
    ).toBeNull();
    redraw(true, base);
    const words = view.getByText(STATE_LINES.statements_unreadable);
    expect(words, "the line said again a refusal it had counted").not.toHaveAttribute("role");
    expect(view.queryByRole("alert"), "a line standing again quietly spoke").toBeNull();
    const line = words.closest<HTMLElement>("[data-failed-read]");
    if (line === null) throw new Error("the line's words stand outside a failed-read line");
    expect(within(line).getByRole("button", { name: "Retry" })).toBeInTheDocument();
  } finally {
    view.unmount();
    read.mockRestore();
  }
});

test("a refused refresh of a read the statements line holds an answer for leaves the line's alert as it was", async () => {
  const { client, read, view } = drawBody(issueTree([statement("r1")]), [], { blocks: "failed" });
  try {
    const line = await waitFor(() => alertSaying(view, STATE_LINES.statements_unreadable));
    const alert = within(line).getByRole("alert");
    read.coverage.mockRejectedValue(new Error("offline"));
    const coverage = issueCoverageQuery(KEY).queryKey;
    await act(async () => {
      await client.refetchQueries({ queryKey: coverage });
    });
    await waitFor(() => {
      const state = client.getQueryState(coverage);
      expect(state?.errorUpdateCount, "the coverage's refresh was not refused").toBe(1);
      expect(state?.data, "the coverage's refresh took its answer away").toBeDefined();
    });
    expect(alertSaying(view, STATE_LINES.statements_unreadable)).toBe(line);
    expect(
      within(line).getByRole("alert"),
      "a refused refresh of a held read said the statements' failure again"
    ).toBe(alert);
  } finally {
    view.unmount();
    read.mockRestore();
  }
});

test("a person's decision is drawn as nothing while the asks read is out, and a refused asks read says so", async () => {
  const made = [
    decision({
      asks: ["ask-1"],
      block_id: "d1",
      kind: "person",
      links: [shaped(statementRef("r1"))],
    }),
  ];
  const tree = issueTree([statement("r1"), decisionNode("d1")]);
  const out = drawBody(tree, made, { asks: "out" });
  try {
    expect(out.view.container.textContent).not.toContain(SPEC_WORDS.said_agent);
    expect(textsOf(out.view, "[data-spec-said]")).toEqual([]);
    expect(textsOf(out.view, "[data-spec-nothing]")).toEqual([]);
    expect(out.view.container.querySelector("[data-spec-because]")).toBeNull();
    expect(out.view.container.querySelector('[role="alert"]')).toBeNull();
  } finally {
    out.view.unmount();
    out.read.mockRestore();
  }
  const refused = drawBody(tree, made, { asks: "failed" });
  try {
    await waitFor(() => alertSaying(refused.view, STATE_LINES.asks_unreadable));
    expect(refused.view.container.textContent).not.toContain(SPEC_WORDS.said_agent);
  } finally {
    refused.view.unmount();
    refused.read.mockRestore();
  }
});

test("w on a statement whose person's decision waits on the asks read reports no missing decision", async () => {
  const user = userEvent.setup();
  const made = [
    decision({
      asks: ["ask-1"],
      block_id: "d1",
      kind: "person",
      links: [shaped(statementRef("r1")), shaped(statementRef("r2"))],
    }),
    decision({ block_id: "d2", kind: "agent", links: [shaped(statementRef("r2"))] }),
  ];
  const tree = issueTree([
    statement("r1"),
    statement("r2"),
    decisionNode("d1"),
    decisionNode("d2"),
  ]);
  for (const asks of ["out", "failed"] as const) {
    const { read, view } = drawBody(tree, made, { asks });
    try {
      if (asks === "failed") await waitFor(() => alertSaying(view, STATE_LINES.asks_unreadable));
      for (const id of ["r1", "r2"]) {
        const row = rowOf(view, `spec#b-${id}`);
        act(() => row.focus());
        await user.keyboard("w");
        expect(
          row.querySelector("[data-row-report]")?.textContent ?? "",
          `w on statement ${id} says no decision is recorded while the asks read is ${asks}`
        ).not.toBe(KEY_REPORTS.no_decision);
      }
    } finally {
      view.unmount();
      read.mockRestore();
    }
  }
});

test("w on a statement says nothing of a missing decision while the decisions read is out", async () => {
  const user = userEvent.setup();
  for (const decisions of ["out", "failed"] as const) {
    const { read, view } = drawBody(issueTree([statement("r1")]), [], { decisions });
    try {
      if (decisions === "failed")
        await waitFor(() => alertSaying(view, STATE_LINES.issue_decisions_unreadable));
      const row = rowOf(view, "spec#b-r1");
      act(() => row.focus());
      await user.keyboard("w");
      expect(
        row.querySelector("[data-row-report]")?.textContent ?? "",
        `w on r1 says no decision is recorded while the decisions read is ${decisions}`
      ).not.toBe(KEY_REPORTS.no_decision);
    } finally {
      view.unmount();
      read.mockRestore();
    }
  }
});

test("w on an address-named row says nothing of a missing decision while the decisions read is out", async () => {
  const user = userEvent.setup();
  const tree = issueTree([
    statement("r1"),
    node({ id: "comment-1", text: "A remark the address names.", type: "comment" }),
  ]);
  const { read, view } = drawBody(tree, [], { decisions: "out", named: ["comment-1"] });
  try {
    const row = rowOf(view, "comment-1");
    act(() => row.focus());
    await user.keyboard("w");
    expect(
      row.querySelector("[data-row-report]")?.textContent ?? "",
      "w on comment-1 says no decision is recorded while the decisions read is out"
    ).toBe("");
  } finally {
    view.unmount();
    read.mockRestore();
  }
});

test("q says there is no next question once the asks read is in, and nothing while it is out", async () => {
  const user = userEvent.setup();
  for (const [out, said] of [
    [{ asks: "out" }, ""],
    [{ decisions: "out" }, KEY_REPORTS.no_next_question],
  ] as const) {
    const { read, view } = drawBody(issueTree([statement("r1"), statement("r2")]), [], out);
    try {
      const row = rowOf(view, "spec#b-r1");
      act(() => row.focus());
      await user.keyboard("q");
      expect(
        row.querySelector("[data-row-report]")?.textContent ?? "",
        `q on r1 while the ${Object.keys(out)[0]} read is out`
      ).toBe(said);
    } finally {
      view.unmount();
      read.mockRestore();
    }
  }
});

test("q and w still say where they could not go while the results read is out or refused", async () => {
  const user = userEvent.setup();
  const tree = issueTree([
    statement("r1"),
    node({ id: "comment-1", text: "A remark the address names.", type: "comment" }),
  ]);
  for (const results of ["out", "failed"] as const) {
    const { read, view } = drawBody(tree, [], { named: ["comment-1"], results });
    try {
      if (results === "failed")
        await waitFor(() => alertSaying(view, STATE_LINES.spec_results_unreadable));
      const statementRow = rowOf(view, "spec#b-r1");
      const other = rowOf(view, "comment-1");
      for (const [row, key, said] of [
        [statementRow, "q", KEY_REPORTS.no_next_question],
        [statementRow, "w", KEY_REPORTS.no_decision],
        [other, "w", KEY_REPORTS.no_decision],
      ] as const) {
        act(() => row.focus());
        await user.keyboard(key);
        expect(
          row.querySelector("[data-row-report]")?.textContent ?? "",
          `${key} on ${row.dataset.nodeId} while the results read is ${results}`
        ).toBe(said);
      }
    } finally {
      view.unmount();
      read.mockRestore();
    }
  }
});

test("q goes to the next open question in the conversation, where the view draws no row for it", async () => {
  const user = userEvent.setup();
  const question = openAsk("ask-2");
  const { read, view } = drawBody(issueTree([statement("r1"), question]));
  try {
    expect(conversationPath(question)).toBeDefined();
    const row = rowOf(view, "spec#b-r1");
    act(() => row.focus());
    await user.keyboard("q");
    expect(locationOf(view)).toBe(conversationPath(question) ?? "");
    expect(row.querySelector("[data-row-report]")).toBeNull();
  } finally {
    view.unmount();
    read.mockRestore();
  }
});

test("w on an address-named row goes to its decision in the conversation where that decision heads no run", async () => {
  const user = userEvent.setup();
  const behind = decisionNode("d1", {
    chips: [{ answered: true, gone: false, reading: { words: "A remark" }, ref: "comment-1" }],
  });
  const tree = issueTree([
    statement("r1"),
    node({ id: "comment-1", text: "A remark the address names.", type: "comment" }),
    behind,
  ]);
  const made = [decision({ block_id: "d1", kind: "agent" })];
  const { read, view } = drawBody(tree, made, { named: ["comment-1"] });
  try {
    expect(decisionBehind(tree, "comment-1")?.id).toBe(behind.id);
    expect(conversationPath(behind)).toBeDefined();
    const row = rowOf(view, "comment-1");
    act(() => row.focus());
    await user.keyboard("w");
    expect(locationOf(view)).toBe(conversationPath(behind) ?? "");
    expect(row.querySelector("[data-row-report]")).toBeNull();
  } finally {
    view.unmount();
    read.mockRestore();
  }
});

test("w on an address-named row says nothing of its decision while the asks read is out", async () => {
  const user = userEvent.setup();
  const tree = issueTree([
    statement("r1"),
    node({ id: "comment-1", text: "A remark the address names.", type: "comment" }),
    decisionNode("d1", {
      chips: [{ answered: true, gone: false, reading: { words: "A remark" }, ref: "comment-1" }],
    }),
  ]);
  const made = [
    decision({
      asks: ["ask-1"],
      block_id: "d1",
      kind: "person",
      links: [shaped(statementRef("r1"))],
    }),
  ];
  for (const out of [{ asks: "out" }, { asks: "out", decisions: "out" }] as const) {
    const { read, view } = drawBody(tree, made, { named: ["comment-1"], ...out });
    try {
      const reads = Object.keys(out).join(" and ");
      const row = rowOf(view, "comment-1");
      act(() => row.focus());
      await user.keyboard("w");
      expect(
        row.querySelector("[data-row-report]")?.textContent ?? "",
        `w on comment-1 reports while the ${reads} read is out`
      ).toBe("");
      expect(locationOf(view), `w on comment-1 left the view while the ${reads} read is out`).toBe(
        "/"
      );
    } finally {
      view.unmount();
      read.mockRestore();
    }
  }
});

test("a statement carries its mark while the asks read is out", () => {
  const passed = check({ block_id: "c1", results: [result({ id: "p1" })] });
  const tree = issueTree([statement("r1", { children: [checkNode(passed)] })]);
  const { read, view } = drawBody(tree, [], { asks: "out", checks: [passed] });
  try {
    expect(rowOf(view, "spec#b-r1").getAttribute("data-spec-mark")).toBe("met");
  } finally {
    view.unmount();
    read.mockRestore();
  }
});

test("a refused read of the spec's blocks says the statements could not be read", async () => {
  const { read, view } = drawBody(issueTree([]), [], { blocks: "failed" });
  try {
    await waitFor(() => alertSaying(view, STATE_LINES.statements_unreadable));
    expect(view.container.querySelector("[data-spec-empty]")).toBeNull();
  } finally {
    view.unmount();
    read.mockRestore();
  }
});

test("the first group draws the two rows from the counts it is given, and a press turns a filter on", async () => {
  const user = userEvent.setup();
  const counts: BriefCounts = {
    checks: {
      count: 3,
      states: [
        { count: 1, state: "failed" },
        { count: 2, state: "passed" },
      ],
    },
    plan: { count: 5, unit: "steps" },
  };
  const { read, view } = drawBody(issueTree([statement("r1")]), [], { counts });
  const rowOfFilter = (filter: "plan" | "verification"): HTMLElement => {
    const row = view.container.querySelector<HTMLElement>(`[data-brief-row="${filter}"]`);
    if (row === null) throw new Error(`the first group draws no row for ${filter}`);
    return row;
  };
  try {
    const plan = rowOfFilter("plan");
    const verification = rowOfFilter("verification");
    expect(plan.textContent).toContain("5 steps");
    expect(verification.textContent).toContain("3 checks");
    const first = rowOf(view, "spec#b-r1");
    for (const row of [plan, verification]) {
      expect(
        row.compareDocumentPosition(first) & Node.DOCUMENT_POSITION_FOLLOWING,
        `the ${row.getAttribute("data-brief-row")} row does not stand above the first statement`
      ).not.toBe(0);
    }
    await user.click(plan);
    expect(locationOf(view)).toBe(presetPath(KEY, "plan"));
    await user.click(verification);
    expect(locationOf(view)).toBe(presetPath(KEY, "verification"));
  } finally {
    view.unmount();
    read.mockRestore();
  }
});

test("with rows drawn over a refused read the first row holds the focus, and takes it back once a pressed Retry brings the read in", async () => {
  const user = userEvent.setup();
  const tree = issueTree([statement("r1"), statement("r2")]);
  const elsewhere = document.createElement("button");
  document.body.append(elsewhere);
  elsewhere.focus();
  const kept = drawBody(tree, [], { coverage: "failed", stage: true });
  try {
    await waitFor(() => alertSaying(kept.view, STATE_LINES.statements_unreadable));
    expect(document.activeElement, "a Retry took the focus from elsewhere").toBe(elsewhere);
  } finally {
    kept.view.unmount();
    kept.read.mockRestore();
    elsewhere.remove();
  }
  const { read, view } = drawBody(tree, [], { coverage: "failed", stage: true });
  try {
    const alert = await waitFor(() => alertSaying(view, STATE_LINES.statements_unreadable));
    const retry = within(alert).getByRole("button", { name: "Retry" });
    await waitFor(() => expect(document.activeElement).toBe(rowOf(view, "spec#b-r1")));
    act(() => retry.focus());
    read.coverage.mockResolvedValue(coverageRead([]));
    await user.keyboard("{Enter}");
    await waitFor(() => expect(document.activeElement).toBe(rowOf(view, "spec#b-r1")));
  } finally {
    view.unmount();
    read.mockRestore();
  }
});

test("the body drawn again after its reads' answers have aged past 30 s sends no request", async () => {
  const passed = check({ block_id: "c1", results: [result({ id: "p1" })] });
  const tree = issueTree([statement("r1", { children: [checkNode(passed)] })]);
  const { read, redraw, view } = drawBody(tree, [], { checks: [passed], staleTime: 30_000 });
  const start = Date.now();
  const clock = spyOn(Date, "now");
  try {
    const before = askedOf(read);
    redraw(false);
    clock.mockReturnValue(start + 31_000);
    redraw(true);
    await act(async () => {
      const { promise, resolve } = Promise.withResolvers<void>();
      setTimeout(resolve, 0);
      await promise;
    });
    expect(askedOf(read)).toEqual(before);
    expect(rowOf(view, "spec#b-r1").getAttribute("data-spec-mark")).toBe("met");
  } finally {
    clock.mockRestore();
    view.unmount();
    read.mockRestore();
  }
});

test("an option label that cites a statement is drawn by the statement's name, never its address", () => {
  const label = `Keep ${statementRef("r2")} as written`;
  const named = "Keep R2. Every address as written";
  const made = decisionNode("d1", {
    chips: [
      {
        answered: true,
        gone: false,
        reading: { words: "R2. Every address" },
        ref: statementRef("r2"),
      },
    ],
  });
  const { read, view } = drawBody(
    issueTree([
      answeredAsk("ask-1", { selected: [label], text: "" }),
      statement("r1"),
      statement("r2"),
      made,
    ]),
    [
      decision({
        asks: ["ask-1"],
        block_id: "d1",
        kind: "person",
        links: [shaped(statementRef("r1"))],
      }),
    ],
    { names: new Map([[statementRef("r2"), "R2. Every address"]]) }
  );
  try {
    expect(textsOf(view, "[data-spec-quote]")).toEqual([`“${named}”`]);
    expect(view.container.querySelector("[data-spec-source]")?.textContent).toContain(
      `${SPEC_WORDS.chose} ${named}`
    );
    expect(textsOf(view, "[data-spec-because]")[0]).toContain(named);
    expect(view.container.textContent).not.toContain("dispatch://");
  } finally {
    view.unmount();
    read.mockRestore();
  }
});

test("a requirement of another document the address names is drawn as no statement", () => {
  const plan = node({
    id: "plan-md#b-r9",
    text: "A requirement of the plan.",
    type: "requirement",
  });
  const { read, view } = drawBody(issueTree([statement("r1"), plan]), [], { named: [plan.id] });
  try {
    expect(
      [...view.container.querySelectorAll<HTMLElement>("[data-spec-statement]")].map(
        (row) => row.dataset.nodeId
      )
    ).toEqual(["spec#b-r1"]);
    expect(rowOf(view, plan.id).hasAttribute("data-spec-other")).toBe(true);
    expect(view.container.querySelectorAll("[data-spec-cell]")).toHaveLength(1);
  } finally {
    view.unmount();
    read.mockRestore();
  }
});

test("a second decision is named on a statement's line by its words cut to a chip's length", () => {
  const long = "Name each tie by the words of the decision that made it, never by its address.";
  const { read, view } = drawBody(
    issueTree([statement("r1"), decisionNode("d1"), decisionNode("d2", { text: long })]),
    [
      decision({ block_id: "d1", kind: "agent", links: [shaped(statementRef("r1"))] }),
      decision({ block_id: "d2", kind: "agent", links: [shaped(statementRef("r1"))] }),
    ]
  );
  try {
    expect(textsOf(view, "[data-spec-informed]")).toEqual(["Name each tie by the words of…"]);
  } finally {
    view.unmount();
    read.mockRestore();
  }
});

test("a decision with no words is named by its kind's word, never by an empty quote", () => {
  const { read, view } = drawBody(
    issueTree([
      answeredAsk("ask-1", { text: "" }),
      statement("r1"),
      statement("r2"),
      decisionNode("d1"),
      decisionNode("d2", { text: "" }),
    ]),
    [
      decision({
        asks: ["ask-1"],
        block_id: "d1",
        kind: "person",
        links: [shaped(statementRef("r1"))],
      }),
      decision({ block_id: "d2", kind: "agent", links: [shaped(statementRef("r2"))], text: "" }),
    ]
  );
  try {
    expect(view.container.textContent).not.toContain("“”");
    expect(textsOf(view, "[data-spec-quote]")[0]).toBe(NODE_TYPE_NAMES.ask);
    expect(textsOf(view, "[data-spec-because-link]")).toEqual([
      NODE_TYPE_NAMES.ask,
      NODE_TYPE_NAMES.decision,
    ]);
  } finally {
    view.unmount();
    read.mockRestore();
  }
});

test("a Retry that brings in a view with no row leaves the focus on the tree", async () => {
  const user = userEvent.setup();
  const { read, view } = drawBody(issueTree([]), [], { coverage: "failed", stage: true });
  try {
    const alert = await waitFor(() => alertSaying(view, STATE_LINES.statements_unreadable));
    const retry = within(alert).getByRole("button", { name: "Retry" });
    await waitFor(() => expect(document.activeElement).toBe(retry));
    read.coverage.mockResolvedValue(coverageRead([]));
    await user.keyboard("{Enter}");
    await waitFor(() =>
      expect(view.container.querySelector("[data-spec-empty]")?.textContent).toBe(
        EMPTY_STATE_LINES.spec
      )
    );
    await waitFor(() =>
      expect(document.activeElement).toBe(view.container.querySelector("[data-spec-tree]"))
    );
  } finally {
    view.unmount();
    read.mockRestore();
  }
});

test("a Retry whose line leaves while another line stays hands the focus to that line's Retry", async () => {
  const user = userEvent.setup();
  const { read, view } = drawBody(issueTree([statement("r1")]), [], {
    decisions: "failed",
    results: "failed",
    stage: true,
  });
  try {
    const results = await waitFor(() => alertSaying(view, STATE_LINES.spec_results_unreadable));
    const decisions = await waitFor(() =>
      alertSaying(view, STATE_LINES.issue_decisions_unreadable)
    );
    act(() => within(decisions).getByRole("button", { name: "Retry" }).focus());
    read.decisions.mockResolvedValue(decisionsRead([]));
    await user.keyboard("{Enter}");
    await waitFor(() =>
      expect(view.container.textContent).not.toContain(STATE_LINES.issue_decisions_unreadable)
    );
    await waitFor(() =>
      expect(document.activeElement).toBe(within(results).getByRole("button", { name: "Retry" }))
    );
  } finally {
    view.unmount();
    read.mockRestore();
  }
});

test("a Retry hands the focus on once its own line's reads are in, while another read is still out", async () => {
  const user = userEvent.setup();
  const { read, view } = drawBody(issueTree([statement("r1"), statement("r2")]), [], {
    coverage: "failed",
    results: "out",
    stage: true,
  });
  try {
    const alert = await waitFor(() => alertSaying(view, STATE_LINES.statements_unreadable));
    const retry = within(alert).getByRole("button", { name: "Retry" });
    await waitFor(() => expect(document.activeElement).toBe(rowOf(view, "spec#b-r1")));
    act(() => retry.focus());
    read.coverage.mockResolvedValue(coverageRead([]));
    await user.keyboard("{Enter}");
    await waitFor(() => expect(document.activeElement).toBe(rowOf(view, "spec#b-r1")));
  } finally {
    view.unmount();
    read.mockRestore();
  }
});

test("the body drawn again over a refused read asks for it no more times", async () => {
  const { client, read, redraw, view } = drawBody(issueTree([statement("r1")]), [], {
    coverage: "failed",
  });
  try {
    await waitFor(() =>
      expect(client.getQueryState(issueCoverageQuery(KEY).queryKey)?.status).toBe("error")
    );
    const before = read.coverage.mock.calls.length;
    redraw(false);
    redraw(true);
    await act(async () => {
      const { promise, resolve } = Promise.withResolvers<void>();
      setTimeout(resolve, 0);
      await promise;
    });
    expect(read.coverage.mock.calls.length).toBe(before);
  } finally {
    view.unmount();
    read.mockRestore();
  }
});

const WIDE_CODE = "```sh\nbun run e2e --project=chromium --workers=1 --retries=0\n```";

function codeBlockOf(scope: Element): {
  kept: boolean;
  label: string | null;
  role: string | null;
  tabIndex: string | null;
} {
  const pre = scope.querySelector("[data-node-words] pre");
  if (pre === null) throw new Error("the words draw no code block");
  return {
    kept: pre.hasAttribute("data-kept-scroller"),
    label: pre.getAttribute("aria-label"),
    role: pre.getAttribute("role"),
    tabIndex: pre.getAttribute("tabindex"),
  };
}

const OUT_OF_THE_TAB_ORDER = { kept: false, label: null, role: null, tabIndex: "-1" } as const;

const NAMED_TAB_STOP = {
  kept: true,
  label: SCROLLER_LABELS.code,
  role: "region",
  tabIndex: "0",
} as const;

test("the focused statement's wide code block is a Tab stop named Code, scrolls sideways, and another statement's is out of the tab order", async () => {
  const sheet = wordsScrollSheet();
  document.head.append(sheet);
  const restoreOverflow = overflowing("[data-node-words] pre");
  const text = `Run the command.\n\n${WIDE_CODE}`;
  const { read, view } = drawBody(
    issueTree([
      statement("r1", { text, tree: displayTree(text) }),
      statement("r2", { text, tree: displayTree(text) }),
    ])
  );
  try {
    const first = rowOf(view, "spec#b-r1");
    const second = rowOf(view, "spec#b-r2");
    await waitFor(() => {
      expect(codeBlockOf(first)).toEqual(OUT_OF_THE_TAB_ORDER);
      expect(codeBlockOf(second)).toEqual(OUT_OF_THE_TAB_ORDER);
    });
    act(() => first.focus());
    expect(codeBlockOf(first)).toEqual(NAMED_TAB_STOP);
    expect(codeBlockOf(second)).toEqual(OUT_OF_THE_TAB_ORDER);
    act(() => first.querySelector<HTMLElement>("[data-node-words] pre")?.focus());
    expect(codeBlockOf(first)).toEqual(NAMED_TAB_STOP);
    act(() => second.focus());
    expect(codeBlockOf(first)).toEqual(OUT_OF_THE_TAB_ORDER);
    expect(codeBlockOf(second)).toEqual(NAMED_TAB_STOP);
  } finally {
    view.unmount();
    read.mockRestore();
    restoreOverflow();
    sheet.remove();
  }
});

test("the focused row an address named keeps its wide code block as a named Tab stop, and loses it with the focus", async () => {
  const sheet = wordsScrollSheet();
  document.head.append(sheet);
  const restoreOverflow = overflowing("[data-node-words] pre");
  const text = `A remark.\n\n${WIDE_CODE}`;
  const remark = node({ id: "comment-1", text, tree: displayTree(text), type: "comment" });
  const { read, view } = drawBody(issueTree([statement("r1"), remark]), [], {
    named: [remark.id],
  });
  try {
    const other = rowOf(view, "comment-1");
    await waitFor(() => expect(codeBlockOf(other)).toEqual(OUT_OF_THE_TAB_ORDER));
    act(() => other.focus());
    expect(codeBlockOf(other)).toEqual(NAMED_TAB_STOP);
    act(() => rowOf(view, "spec#b-r1").focus());
    expect(codeBlockOf(other)).toEqual(OUT_OF_THE_TAB_ORDER);
  } finally {
    view.unmount();
    read.mockRestore();
    restoreOverflow();
    sheet.remove();
  }
});

test("on a statement's kept code block the keys the browser scrolls by are left to it", async () => {
  const sheet = wordsScrollSheet();
  document.head.append(sheet);
  const restoreOverflow = overflowing("[data-node-words] pre");
  const text = `Run the command.\n\n${WIDE_CODE}`;
  const { read, view } = drawBody(
    issueTree([statement("r1", { text, tree: displayTree(text) }), statement("r2")])
  );
  const press = (key: string): KeyboardEvent => {
    const event = new KeyboardEvent("keydown", { bubbles: true, cancelable: true, key });
    act(() => {
      document.activeElement?.dispatchEvent(event);
    });
    return event;
  };
  try {
    const first = rowOf(view, "spec#b-r1");
    act(() => first.focus());
    const keptBlock = (): HTMLElement => {
      const found = first.querySelector<HTMLElement>("[data-kept-scroller]");
      if (found === null) throw new Error("the focused statement keeps no block");
      return found;
    };
    await waitFor(keptBlock);
    await codeHighlightsSettled(first);
    const block = await waitFor(keptBlock);
    act(() => block.focus());
    for (const key of ["ArrowRight", "ArrowLeft", "ArrowDown", "ArrowUp", "Home", "End"]) {
      expect(press(key).defaultPrevented, `the page took ${key} from the block`).toBe(false);
      expect(document.activeElement, `${key} moved the focus off the block`).toBe(block);
    }
    press("Escape");
    expect(document.activeElement, "Escape did not give the statement back").toBe(first);
    act(() => block.focus());
    expect(press("j").defaultPrevented, "j on the block was left to the browser").toBe(true);
    expect(document.activeElement).toBe(rowOf(view, "spec#b-r2"));
  } finally {
    view.unmount();
    read.mockRestore();
    restoreOverflow();
    sheet.remove();
  }
});

test("an agent's decision keeps its wide code block as a named Tab stop while the focus is in its cell", async () => {
  const sheet = wordsScrollSheet();
  document.head.append(sheet);
  const restoreOverflow = overflowing("[data-node-words] pre");
  const text = `Draw every statement whole.\n\n${WIDE_CODE}`;
  const tree = displayTree(text);
  const { read, view } = drawBody(
    issueTree([statement("r1"), statement("r2"), decisionNode("d1", { text, tree })]),
    [
      decision({
        block_id: "d1",
        kind: "agent",
        links: [shaped(statementRef("r1"))],
        text,
        ...(tree === undefined ? {} : { text_tree: tree }),
      }),
    ]
  );
  const press = (key: string): KeyboardEvent => {
    const event = new KeyboardEvent("keydown", { bubbles: true, cancelable: true, key });
    act(() => {
      document.activeElement?.dispatchEvent(event);
    });
    return event;
  };
  try {
    const cell = view.container.querySelector<HTMLElement>("[data-spec-cell][data-decision-id]");
    if (cell === null) throw new Error("the body draws no cell for the agent's decision");
    await waitFor(() => expect(codeBlockOf(cell)).toEqual(OUT_OF_THE_TAB_ORDER));
    await codeHighlightsSettled(cell);
    act(() => cell.focus());
    expect(codeBlockOf(cell)).toEqual(NAMED_TAB_STOP);
    const block = cell.querySelector<HTMLElement>("[data-node-words] pre");
    act(() => block?.focus());
    expect(document.activeElement).toBe(block);
    expect(codeBlockOf(cell)).toEqual(NAMED_TAB_STOP);
    for (const key of ["ArrowRight", "ArrowLeft", "ArrowDown", "ArrowUp", "Home", "End"]) {
      expect(press(key).defaultPrevented, `the page took ${key} from the block`).toBe(false);
      expect(document.activeElement, `${key} moved the focus off the block`).toBe(block);
    }
    expect(press("j").defaultPrevented, "j on the block was left to the browser").toBe(true);
    expect(document.activeElement).toBe(rowOf(view, "spec#b-r2"));
    expect(codeBlockOf(cell)).toEqual(OUT_OF_THE_TAB_ORDER);
  } finally {
    view.unmount();
    read.mockRestore();
    restoreOverflow();
    sheet.remove();
  }
});
