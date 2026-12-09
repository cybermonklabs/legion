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

import { type HeldNotifications, holdNotifications } from "../../../__tests__/commits";
import { displayTree } from "../../../__tests__/display-trees";
import { nextFrame } from "../../../__tests__/frames";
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
import { artifact, issueTree, node, openAsk, READER } from "../decisions-filter/decisions-fixtures";
import { conversationPath } from "../decisions-filter/decisions-parts";
import { DocumentStage, DocumentStages } from "../document-stage";
import { FocusedNodeProvider, useFocusedNode } from "../focused-node";
import { useOfferedHeadings } from "../heading-groups";
import type { BriefCounts } from "../IssueThreeThings";
import type { OutlineRequest } from "../IssueTree";
import { presetPath } from "../issue-address";
import { buildIssueTree, type TreeNode } from "../issue-tree";
import { shortDay } from "../node-time";
import { TWO_THREADS } from "../outline-fixtures";
import { NO_FAILED_READS } from "../outline-reads";
import { OutlineRequestProvider } from "../outline-request";
import { AUTHOR_TEXT_ATTRIBUTE, KEY_REPORTS } from "../page-structure";
import {
  CONTENTS_MARK_WORDS,
  CONTROL_LABELS,
  EMPTY_STATE_LINES,
  GAP_WORDS,
  NODE_STATE_WORDS,
  NODE_TYPE_NAMES,
  SPEC_WORDS,
  STATE_LINES,
  VERIFICATION_WORDS,
} from "../page-words";
import { presetView } from "../presets";
import { publishedNames } from "../projection-fixture";
import * as rowTexts from "../RowText";
import { CHUNK_ROWS, firstRowCount, ROWS_PENDING } from "../row-chunks";
import { ViewStage } from "../slots/stage";
import { drawStage, focusedRow } from "../slots/stage-fixtures";
import { nodeRowSelectorOf } from "../tree-focus";
import { decisionBehind } from "../tree-keys";
import { issueCommentsQuery, issueMessagesQuery, treeDocumentIds } from "../useIssueTree";
import type { OnEditing } from "../useNodeEditing";
import { check, checkNode, result } from "../verification-filter/verification-fixtures";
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

/**
 * What the Spec filter's body draws, read as a reader reads it (R5, R17, R22, R35,
 * dispatch://INFRA-6968's design part 5.2).
 *
 * Which decision shaped which statement is read in `spec-decided-by.test.ts`, and what a
 * statement's checks' link counts in `spec-checks.test.ts`; these rows are about what the page
 * says and what a reader can reach: the header's counts, each statement's state and checks' link,
 * the words of each decision's line under a statement and what its focus draws, the link to the
 * whole of a decision, what the heading line is handed, and where the keys take the focus. Where
 * a statement's parts float and its words wrap is the browser's own layout, which no DOM of a
 * unit test lays out, so the widths are read by the browser suite.
 */

/** The page's own `issue` scope, which every one of the outline's keys is registered in. */
function IssueScope(): ReactNode {
  useKeymapScope("issue");
  return null;
}

/** What the page publishes of its one batched read (`useIssueTree.ts`, `publishedNames`), which a
 *  reference in a node's drawn words is named from (`RowText`), published to the store as the
 *  page publishes it. */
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

/** The node the page's Details would draw the facts of, written where a case reads it. */
function FocusedProbe(): ReactNode {
  const focused = useFocusedNode();
  return <output data-focused-node={focused?.id ?? ""} data-focused-type={focused?.type ?? ""} />;
}

/** Where the page's router stands, written where a case reads it: a key that goes to a node in
 *  the conversation moves it there. */
function LocationProbe(): ReactNode {
  const { hash, pathname, search } = useLocation();
  return <output data-location={`${pathname}${search}${hash}`} />;
}

/** What the view hands the heading line under the view row (`useOfferHeadings`), written where a
 *  case reads it: each statement's words, by its id. */
function HeadingsProbe(): ReactNode {
  const offered = useOfferedHeadings();
  return <output data-headings={JSON.stringify([...(offered?.words ?? new Map())])} />;
}

/** What the heading line says of each group the view hands it, as `HeadingsProbe` writes it. */
function headingsOf(
  view: RenderResult
): Record<string, { counts: { words: string }[]; lead?: string; words: string }> {
  return Object.fromEntries(
    JSON.parse(
      view.container.querySelector("[data-headings]")?.getAttribute("data-headings") ?? "[]"
    )
  );
}

/** Where the page's router stands, as `LocationProbe` writes it. */
function locationOf(view: RenderResult): string {
  return view.container.querySelector("[data-location]")?.getAttribute("data-location") ?? "";
}

/** The reads the page's tree fills (`useIssueTree.ts`), each by an observer that fetches as the
 *  tree's own do, under the same keys and with the same requests: the body only watches them,
 *  so this stands in for the tree above it, which no view takes off the page. */
function TreeReads({ issue }: { issue: IssueDetails }): ReactNode {
  useQuery(issueCoverageQuery(issue.key));
  useQuery(issueDecisionsQuery(issue.key, true));
  useQuery(issueResultsQuery(issue.key));
  useQuery(issueAsksQuery(issue.key));
  useQueries({ queries: treeDocumentIds(issue).map((id) => artifactBlocksQuery(id)) });
  return null;
}

/** How one of the page's reads stands when the body is drawn. */
type ReadState = "answered" | "failed" | "out";

/** A read's answer as `state` says: `value`, a refusal, or none ever. */
function answerAs<T>(state: ReadState, value: T): Promise<T> {
  if (state === "answered") return Promise.resolve(value);
  if (state === "failed") return Promise.reject(new Error("offline"));
  return new Promise<never>(() => {});
}

/** The spies on the page's reads that the body reads, so a case can answer one again. */
interface Reads {
  readonly asks: Mock<typeof api.listIssueAsks>;
  readonly blocks: Mock<typeof api.getArtifactBlocks>;
  readonly coverage: Mock<typeof api.getIssueCoverage>;
  readonly decisions: Mock<typeof api.getIssueDecisions>;
  readonly results: Mock<typeof api.getIssueResults>;
  /** Puts every read back as it was. */
  readonly mockRestore: () => void;
}

/** The results read over `checks`, as the page's read answers it. */
function resultsOf(checks: readonly CheckBlock[]): IssueCheckResults {
  return { checks: [...checks], issue: KEY, verification_artifact_id: "" };
}

beforeAll(async () => {
  await warmMarkdownRenderer();
});

/** The body over `tree`, as the Spec view's slot draws it, under the reads the page's tree fills
 *  (`TreeReads`), with `made` as the issue's decisions read and `checks` as its results read.
 *  `asks`, `decisions`, `results`, `coverage` and `blocks` (every document's blocks but those a
 *  case names below) each say how that read stands - answered, failed, or still out - and each
 *  is answered unless a case says so; `verification` and `plan`, where a case names them, give
 *  the issue that document, whose blocks read stands so; `names` is what the page's batched
 *  reference read named; `query` is the reader's filter by words, which leaves the view as the
 *  slot's does (`presetView`); `address` is where the page's router stands, whose `?state=` is the
 *  mark the view row's Filter menu has on; `staleTime` is how long an answer stays fresh, which
 *  the shell sets to 30 s; `stage` draws the body inside the stage the page draws every view in
 *  (`ViewStage`), which
 *  places the focus on a view's load and moves it on as a failed read's line that held it leaves.
 *  The page's provider of the Contents list's requests stands above the body, so `request` is
 *  taken as the page takes it; `redraw(false)` takes the body off the page and `redraw(true)`
 *  draws a new one under the same provider and reads, as the view turned off and on again does;
 *  `redraw(true, issue)` draws the body and the reads over `issue` from then on, as the page
 *  does once the issue read answers anew; and `reread(tree)` draws the body over `tree` from
 *  then on, as the page does once a read the tree is built from answers anew. */
function drawBody(
  tree: TreeNode,
  made: readonly Decision[] = [],
  {
    address = "/",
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
    address?: string;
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
  /** Leaves one read as `state` says: answered by `answer`, failed, or never answering. */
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
  // Each document's blocks read stands as the case says: the Verification document's as
  // `verification`, the plan's as `plan`, and every other document's - the spec's - as `blocks`.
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
  // What the page publishes of its names read, which the store holds and the body hands its rows
  // (`PublishedReferenceNames`): one value, as the page's tree makes one.
  const published = publishedNames(names ?? new Map());
  // The tree the body is drawn over, which `reread` gives anew.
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
      // The case holds each read as it says, so an address lands as soon as its row is drawn.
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
          <MemoryRouter initialEntries={[address]}>
            <KeymapProvider>
              <MarginProvider>
                <OutlineRequestProvider>
                  <FocusedNodeProvider>
                    <IssueScope />
                    <FocusedProbe />
                    <LocationProbe />
                    <HeadingsProbe />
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

/** The text of every element matching `selector`, in the order they are drawn. */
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

/** The node Details would draw the facts of, by its id and its kind. */
function focusedNodeIn(view: RenderResult): { id: string; type: string } {
  const probe = view.container.querySelector("[data-focused-node]");
  return {
    id: probe?.getAttribute("data-focused-node") ?? "",
    type: probe?.getAttribute("data-focused-type") ?? "",
  };
}

/** The failed-read line whose alert says `line`: the alert names the failure, and the line beside
 *  it holds its Retry. */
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

/** The decision's line of `decision` under the statement of block `block`. */
function lineOf(view: RenderResult, block: string, decision: string): HTMLElement {
  const line = rowOf(view, `spec#b-${block}`).querySelector<HTMLElement>(
    `[data-decision-line="${decision}"]`
  );
  if (line === null) throw new Error(`spec#b-${block} draws no line for ${decision}`);
  return line;
}

/** The words of each decision's line under the statement of block `block`, in the order they
 *  are drawn, without what the focus draws under a line. */
function linesOf(view: RenderResult, block: string): string[] {
  return [
    ...rowOf(view, `spec#b-${block}`).querySelectorAll("[data-decision-line] [data-spec-line]"),
  ].map((line) => line.textContent ?? "");
}

/** The view's header. */
function headerOf(view: RenderResult): HTMLElement {
  const header = view.container.querySelector<HTMLElement>("[data-view-header]");
  if (header === null) throw new Error("the body draws no header");
  return header;
}

// R17, design part 5.2: the header counts the statements the view draws, and how many stand in
// each of the four states, each by its shape and its word, in the words the Verification filter
// says how a statement stands, so one statement reads the same in both views and the header says
// what the legend said; none of them reads proven or covered for a statement whose checks
// passed. R22: the page draws statement where it drew requirement, and no column heads.
test("the header counts the statements and each state by its shape and its word, in the Verification filter's own words", () => {
  const passed = check({ block_id: "c1", results: [result({ id: "p1" })] });
  const failed = check({
    block_id: "c2",
    pass_stands: { answer: "no" },
    results: [result({ id: "f1", verdict: "fail" })],
  });
  const { read, view } = drawBody(
    issueTree([
      statement("r1", { children: [checkNode(passed)] }),
      statement("r2", { children: [checkNode(passed)] }),
      statement("r3", { children: [checkNode(failed)] }),
      statement("r4", { counts: { checks: 0, planTasks: 0 }, gaps: ["no_check"] }),
    ]),
    [],
    { checks: [passed, failed] }
  );
  try {
    const header = headerOf(view);
    expect(header.querySelector("[data-spec-count]")?.textContent).toBe(
      `4 ${CONTENTS_MARK_WORDS.statements}`
    );
    const states = [...header.querySelectorAll("[data-spec-state-count]")];
    expect(
      states.map((state) => [state.getAttribute("data-spec-state-count"), state.textContent])
    ).toEqual([
      ["met", `2 ${VERIFICATION_WORDS.states.met}`],
      ["not_met", `1 ${VERIFICATION_WORDS.states.not_met}`],
      ["unknown", `0 ${VERIFICATION_WORDS.states.unknown}`],
      ["no_check", "1 No check"],
    ]);
    // Each state by a shape of its own, so no state is told by its colour alone.
    const paths = states.map((state) => state.querySelector("svg path")?.getAttribute("d"));
    expect(new Set(paths).size).toBe(4);
    expect(header.textContent).not.toContain("proven");
    expect(header.textContent).not.toContain("covered");
    expect(view.container.textContent).not.toContain("Requirement");
    expect(view.container.textContent).not.toContain(SPEC_WORDS.decided_by);
  } finally {
    view.unmount();
    read.mockRestore();
  }
});

// The header's counts wait on the reads each statement's state comes from, as each statement's
// state does: before them it names the statements and each state's word and shape, with no
// count that may be false.
test("the header names the states with no count until the reads the states come from are held", () => {
  const { read, view } = drawBody(issueTree([statement("r1"), statement("r2")]), [], {
    results: "out",
  });
  try {
    const header = headerOf(view);
    expect(header.querySelector("[data-spec-count]")?.textContent).toBe(
      `2 ${CONTENTS_MARK_WORDS.statements}`
    );
    expect(textsOf(view, "[data-view-header] [data-spec-state-count]")).toEqual([
      VERIFICATION_WORDS.states.met,
      VERIFICATION_WORDS.states.not_met,
      VERIFICATION_WORDS.states.unknown,
      "No check",
    ]);
  } finally {
    view.unmount();
    read.mockRestore();
  }
});

// Design part 5: the filter by state is the view row's Filter control; the body applies the state
// it has on (`?state=`), drawing the statements in it alone, and its header says what it shows.
test("a state on in the Filter menu leaves the statements in it, and the header says what is shown", () => {
  const passed = check({ block_id: "c1", results: [result({ id: "p1" })] });
  const failed = check({
    block_id: "c2",
    pass_stands: { answer: "no" },
    results: [result({ id: "f1", verdict: "fail" })],
  });
  const { read, view } = drawBody(
    issueTree([
      statement("r1", { children: [checkNode(passed)] }),
      statement("r2", { children: [checkNode(failed)] }),
      statement("r3", { children: [checkNode(passed)] }),
    ]),
    [],
    { address: "/?state=not_met", checks: [passed, failed] }
  );
  try {
    expect(
      [...view.container.querySelectorAll<HTMLElement>("[data-spec-statement]")].map(
        (row) => row.dataset.nodeId
      )
    ).toEqual(["spec#b-r2"]);
    expect(headerOf(view).querySelector("[data-filter-shown]")?.textContent).toBe(
      `1 ${VERIFICATION_WORDS.of} 3 ${CONTENTS_MARK_WORDS.statements}: ${VERIFICATION_WORDS.states.not_met}`
    );
  } finally {
    view.unmount();
    read.mockRestore();
  }
});

// R5, design part 5.2: a person's decision draws one line under each statement it shaped, in
// their own words: who decided, the question they answered by its first sentence, their answer's
// first sentence in quotes, what they chose, who they are, when, and the link to the whole
// answer, a middle dot between two parts; no column and no cell beside the statements.
test("a person's decision draws one line under each statement it shaped, in their own words", () => {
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
    const said = `${SPEC_WORDS.said_you} · Does the built page work for you? · “The node types are all, like, completely so you have to click.” · ${SPEC_WORDS.chose} Changes needed · ${READER} · 14 Nov · ${SPEC_WORDS.whole_answer} ›`;
    expect(linesOf(view, "r1")).toEqual([said]);
    expect(linesOf(view, "r2")).toEqual([said]);
    expect(lineOf(view, "r1", "ask-1").getAttribute("data-said")).toBe("you");
    // The link opens Decisions at the decision's entry, by the form the page reads for an ask
    // beside a view (the architect's ruling 5).
    const whole = lineOf(view, "r1", "ask-1").querySelector("[data-spec-whole]");
    expect(whole?.getAttribute("href")).toBe(`${presetPath(KEY, "decisions")}?ask=ask-1`);
    // Out of the tab order, as every control inside a row is (R9).
    expect(whole?.getAttribute("tabindex")).toBe("-1");
  } finally {
    view.unmount();
    read.mockRestore();
  }
});

// R5, design part 5.2: a person who wrote no answer and chose an option is drawn by "chose" and
// the option, which the quote would say again, so the line says it once.
test("a person's decision with no written answer says chose and the options once", () => {
  const { read, view } = drawBody(
    issueTree([
      answeredAsk("ask-1", { selected: ["One line"], text: "" }),
      statement("r1"),
      decisionNode("d1"),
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
    expect(linesOf(view, "r1")).toEqual([
      `${SPEC_WORDS.said_you} · Does the built page work for you? · ${SPEC_WORDS.chose} One line · ${READER} · 14 Nov · ${SPEC_WORDS.whole_answer} ›`,
    ]);
  } finally {
    view.unmount();
    read.mockRestore();
  }
});

// R35 and root R10: where no statement of the view has a decision, the header says so once, and
// no statement says it of itself, since a gap true of every statement is said once.
test("where no statement has a decision the header says so once", () => {
  const { read, view } = drawBody(issueTree([statement("r1"), statement("r2")]));
  try {
    expect(textsOf(view, "[data-view-header] [data-spec-no-decision]")).toEqual([
      EMPTY_STATE_LINES.spec_no_decision,
    ]);
    expect(view.container.querySelectorAll("[data-spec-no-decision]")).toHaveLength(1);
    expect(view.container.querySelector("[data-decision-line]")).toBeNull();
  } finally {
    view.unmount();
    read.mockRestore();
  }
});

// R35, design part 5.2: where some statements have a decision, each statement with none says "No
// decision" at the end of its words, after its chips, and the header says nothing of it.
test("where other statements have a decision a statement with none says No decision at its words' end", () => {
  const { read, view } = drawBody(
    issueTree([
      statement("r1"),
      statement("r2", { gaps: ["shaped_disagreement"] }),
      statement("r3"),
      decisionNode("d1"),
    ]),
    [decision({ block_id: "d1", kind: "agent", links: [shaped(statementRef("r1"))] })]
  );
  try {
    for (const block of ["r2", "r3"]) {
      const trail = rowOf(view, `spec#b-${block}`).querySelector(
        "[data-node-words] > [data-node-trail]"
      );
      expect(trail?.lastElementChild?.textContent, `${block} does not end with No decision`).toBe(
        SPEC_WORDS.no_decision
      );
    }
    expect(rowOf(view, "spec#b-r1").querySelector("[data-spec-no-decision]")).toBeNull();
    expect(headerOf(view).querySelector("[data-spec-no-decision]")).toBeNull();
  } finally {
    view.unmount();
    read.mockRestore();
  }
});

// R35's words are true only once the decisions read has answered: while it is out the view
// says nothing of a statement, and a read that failed says so in the page's own line.
test("the view says no decision shaped a statement only once the decisions are read", async () => {
  const out = drawBody(issueTree([statement("r1")]), [], { decisions: "out" });
  try {
    expect(textsOf(out.view, "[data-spec-no-decision]")).toEqual([]);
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
    expect(textsOf(failed.view, "[data-spec-no-decision]")).toEqual([]);
  } finally {
    failed.view.unmount();
    failed.read.mockRestore();
  }
});

// R35's words wait on the asks read as well: a person's answer, which their decision is drawn
// by, and the answered question a statement hangs under, which heads its decisions, both come
// with it. While that read is out or refused the view says nothing of a statement no decision it
// holds shaped.
test("the view says no decision shaped a statement only once the asks are read", async () => {
  for (const asks of ["out", "failed"] as const) {
    const { read, view } = drawBody(issueTree([statement("r1")]), [], { asks });
    try {
      if (asks === "failed") await waitFor(() => alertSaying(view, STATE_LINES.asks_unreadable));
      expect(
        textsOf(view, "[data-spec-no-decision]"),
        `the view says no decision shaped r1 while the asks read is ${asks}`
      ).toEqual([]);
      expect(view.container.querySelectorAll("[data-spec-statement]")).toHaveLength(1);
    } finally {
      view.unmount();
      read.mockRestore();
    }
  }
});

// R5, design part 5.2: an agent's decision's line quotes the first line of its words, says
// "Unsure" where the model marks it so and how it stands - waiting for review (R2) - then who
// made it, when, and the link to the whole decision. Its whole words are drawn under the line,
// as a row draws a node's words (`RowText`), only while the line itself has the focus.
test("an agent's decision's line quotes its first line, how sure it was and how it stands, and its focus draws its whole words", () => {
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
    const line = lineOf(view, "r1", "spec#b-d1");
    expect(line.getAttribute("data-said")).toBe("agent");
    expect(linesOf(view, "r1")).toEqual([
      `${SPEC_WORDS.said_agent} · “One batched read names every address.” · ${CONTROL_LABELS.unsure} · ${NODE_STATE_WORDS.decision.waiting_review} · session-planner · 13 Nov · ${SPEC_WORDS.whole_decision} ›`,
    ]);
    expect(view.container.textContent).not.toContain("The page asks the server once.");
    act(() => line.focus());
    expect(line.querySelector("[data-spec-whole-words]")?.textContent).toBe(text);
    act(() => rowOf(view, "spec#b-r1").focus());
    expect(view.container.querySelector("[data-spec-whole-words]")).toBeNull();
  } finally {
    view.unmount();
    read.mockRestore();
  }
});

// Design part 5.2, row A21: a decision is a `decision` block whose own content opens with its
// heading, which names it, and its words stand under it; the line quotes it by its heading, then
// says its text's first sentence, the first sentence of the words under the heading. Its link
// opens Decisions at its entry, by its block's fragment (the architect's ruling 5).
test("an agent's decision under a heading is quoted by its heading and says its text's first sentence", () => {
  const text =
    ":::decision{#d1}\n### Draw the tree from one read\n\nChosen so the page makes no request for each node. It reads the tree once.\n:::\n";
  const made = decisionNode("d1", { text: "Draw the tree from one read" });
  const { read, view } = drawBody(issueTree([statement("r1"), made]), [
    decision({ block_id: "d1", kind: "agent", links: [shaped(statementRef("r1"))], text }),
  ]);
  try {
    expect(linesOf(view, "r1")).toEqual([
      `${SPEC_WORDS.said_agent} · “Draw the tree from one read” · Chosen so the page makes no request for each node. · session-planner · 13 Nov · ${SPEC_WORDS.whole_decision} ›`,
    ]);
    expect(view.container.textContent).not.toContain("It reads the tree once.");
    const whole = lineOf(view, "r1", "spec#b-d1").querySelector("[data-spec-whole]");
    expect(whole?.getAttribute("href")).toBe(`${presetPath(KEY, "decisions")}#b-d1`);
  } finally {
    view.unmount();
    read.mockRestore();
  }
});

// R5, design part 5.2: a decision that stands kept says "Kept by" and who kept it, by the page's
// one name for them, and one the reader asked to change says so, in the words the outline's row
// says each in.
test("a kept decision's line says who kept it, and a changed one says a change was asked for", () => {
  const keeper: Actor = { id: "bob", kind: "user" };
  const { read, view } = drawBody(
    issueTree([
      statement("r1"),
      statement("r2"),
      decisionNode("d1", { keptBy: keeper, state: "kept" }),
      decisionNode("d2", { state: "change_requested" }),
    ]),
    [
      decision({ block_id: "d1", kind: "agent", links: [shaped(statementRef("r1"))] }),
      decision({ block_id: "d2", kind: "agent", links: [shaped(statementRef("r2"))] }),
    ]
  );
  try {
    expect(lineOf(view, "r1", "spec#b-d1").querySelector("[data-node-state]")?.textContent).toBe(
      `${NODE_STATE_WORDS.decision.kept} bob`
    );
    expect(linesOf(view, "r2")).toEqual([
      `${SPEC_WORDS.said_agent} · “The decision d2.” · ${NODE_STATE_WORDS.decision.change_requested} · session-planner · 13 Nov · ${SPEC_WORDS.whole_decision} ›`,
    ]);
  } finally {
    view.unmount();
    read.mockRestore();
  }
});

// R5, design part 5.2: the decisions read holds no author for a decision, so its line says
// "Author unknown", with the shape of an author nobody recorded, in the place of who made it,
// with or without the focus; a group's heading draws no author - no name, no shape, and no dot
// where it would stand. An agent is named by its role's word, as a row names one.
test("a decision with no author says Author unknown on its line, and a group's heading draws none", () => {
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
      // Decisions as the tree builds them from the decisions read, which names no author
      // (`tree-drafts.ts`): the first with the time of its last change, the second with none.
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
    // The read names no decider for d1 and d2 (`decided_by: null`): the fixture's entry otherwise
    // names its agent's session, as the server does for a block an agent wrote.
    [
      decision({
        block_id: "d1",
        decided_by: null,
        kind: "agent",
        links: [shaped(statementRef("r1"))],
      }),
      decision({
        block_id: "d2",
        changed_at: null,
        decided_by: null,
        kind: "agent",
        links: [shaped(statementRef("r2"))],
      }),
      decision({ block_id: "d3", kind: "agent", links: [shaped(statementRef("r3"))] }),
    ]
  );
  const whole = `${SPEC_WORDS.whole_decision} ›`;
  try {
    const heading = view.container.querySelector("[data-spec-group-heading]");
    expect(heading?.textContent).not.toContain(CONTROL_LABELS.unknown_author);
    expect(heading?.querySelector('svg[data-glyph^="author-"]')).toBeNull();
    expect(heading?.querySelector("p")?.textContent).toBe(`${NODE_TYPE_NAMES.comment} · ${day}`);
    expect([...linesOf(view, "r1"), ...linesOf(view, "r2"), ...linesOf(view, "r3")]).toEqual([
      `${SPEC_WORDS.said_agent} · “The decision d1.” · ${CONTROL_LABELS.unknown_author} · ${day} · ${whole}`,
      `${SPEC_WORDS.said_agent} · “The decision d2.” · ${CONTROL_LABELS.unknown_author} · ${whole}`,
      `${SPEC_WORDS.said_agent} · “The decision d3.” · planner · ${day} · ${whole}`,
    ]);
    for (const block of ["d1", "d2"]) {
      expect(
        view.container.querySelector(
          `[data-decision-line="spec#b-${block}"] svg[data-glyph="author-unknown"]`
        ),
        `the line of ${block} draws no shape of an unknown author`
      ).not.toBeNull();
    }
    expect(lineOf(view, "r3", "spec#b-d3").querySelector("[data-spec-author]")?.textContent).toBe(
      "planner"
    );
  } finally {
    view.unmount();
    read.mockRestore();
  }
});

// R5 and the tester's F20: an agent's words that cite a statement and quote a typed block draw
// the statement by its name, never its address, and none of the block's source lines: as one line
// of plain words on its line under the statement, and whole through `RowText` under the focused
// line, its link out of the tab order as every control inside a row is (R9).
test("an agent's decision draws its words with each reference named, on its line and under it with the focus", async () => {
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
      // The tree names the statement a decision shaped by a chip on the decision, from the
      // batched read (`tree-drafts.ts`), whose name the page publishes, which a plain line names
      // it by (`referenceStandIns`).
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
    const line = lineOf(view, "r4", "spec#b-d1");
    expect(line.querySelector("[data-spec-quote]")?.textContent).toBe(
      `“Keep ${name} as its author wrote it.”`
    );
    act(() => line.focus());
    const whole = () => line.querySelector("[data-spec-whole-words]");
    await waitFor(() =>
      expect(whole()?.querySelector("a[data-row-reference]")?.textContent).toBe(name)
    );
    expect(
      whole()?.querySelector("a[data-row-reference]")?.getAttribute("tabindex"),
      "the whole words' link is in the tab order"
    ).toBe("-1");
    const drawn = line.textContent ?? "";
    expect(drawn).toContain(name);
    expect(drawn).not.toContain("dispatch://");
    expect(drawn).not.toContain(":::");
  } finally {
    view.unmount();
    read.mockRestore();
  }
});

// R5: a decision's line gives the question an answer answers by its first sentence whole, ending
// at its first sentence end as the answer's quote does and with no limit of characters, also
// where the group's heading is that question. The heading draws the question's first line, which
// R1 cuts at 100 characters inside a longer sentence; the line draws the whole sentence and
// nothing of the next.
test("a decision's line under its question's heading draws the question's first sentence whole", () => {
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
    const line = lineOf(view, "r1", "ask-1");
    expect(
      textsOf(view, "[data-decision-line] [data-spec-question]"),
      "the line under its question's heading does not draw that question's first sentence whole"
    ).toEqual([first]);
    const drawn = line.textContent ?? "";
    expect(
      drawn.startsWith(`${SPEC_WORDS.said_you} · ${first} · “Keep the memo in the pane.”`)
    ).toBe(true);
    expect(drawn, "a whole first sentence is drawn with an ellipsis").not.toContain("…");
    expect(drawn, "the question's second sentence is drawn").not.toContain("Then a second");
  } finally {
    view.unmount();
    read.mockRestore();
  }
});

/** `ref`'s tie as `shaped` makes it, with the decisions read's word for whether the statement's
 *  text changed since the tie (`changed_since_tie`). */
function tieChanged(ref: string, changed: boolean): DecisionLink {
  return { ...shaped(ref), changed_since_tie: changed };
}

// R5: where a statement's words changed after the tie that names its decision, the decision's
// line says "Changed since": the tie's own word for it in the decisions read
// (`changed_since_tie`). A statement whose tie says no change says nothing of it.
test("a statement changed after its tie says Changed since on its decision's line", () => {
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
  try {
    expect(linesOf(view, "r1")).toEqual([
      `${SPEC_WORDS.said_agent} · “The decision d1.” · session-planner · 13 Nov · ${SPEC_WORDS.changed_since} · ${SPEC_WORDS.whole_decision} ›`,
    ]);
    for (const block of ["r2", "r3"]) {
      expect(linesOf(view, block)).toEqual([
        `${SPEC_WORDS.said_agent} · “The decision d1.” · session-planner · 13 Nov · ${SPEC_WORDS.whole_decision} ›`,
      ]);
    }
    expect(textsOf(view, "[data-spec-changed-since]")).toEqual([SPEC_WORDS.changed_since]);
  } finally {
    view.unmount();
    read.mockRestore();
  }
});

// R5, design part 5.2: an agent's decision's whole words are drawn under its focused line, with no
// limit of lines, and not without the focus, where its line quotes their first line. The focused
// line draws every word of them and no "more" control.
test("an agent's decision's whole words are drawn under its focused line at any length, and only there", () => {
  const words = Array.from({ length: 60 }, (_unused, at) => `word${at + 1}`).join(" ");
  const text = `Draw every statement whole. ${words}`;
  const { read, view } = drawBody(
    issueTree([statement("r1"), statement("r2"), decisionNode("d1", { text })]),
    [decision({ block_id: "d1", kind: "agent", links: [shaped(statementRef("r1"))], text })]
  );
  const line = lineOf(view, "r1", "spec#b-d1");
  const whole = () => line.querySelector<HTMLElement>("[data-spec-whole-words]");
  try {
    expect(whole(), "the agent's whole words are drawn with no focus").toBeNull();
    expect(view.container.textContent).not.toContain("word60");
    act(() => line.focus());
    expect(whole()?.textContent, "the focused line draws no whole words").toBe(text);
    expect(whole()?.style.maxHeight, "the whole words are cut").toBe("");
    act(() => rowOf(view, "spec#b-r2").focus());
    expect(whole(), "the whole words stay once the focus left the line").toBeNull();
  } finally {
    view.unmount();
    read.mockRestore();
  }
});

// R5: "The focus on the line draws the whole answer word for word". The line draws the first
// sentence until it has the focus, and then under it the answer character for character as the
// store holds it; `w` on a statement is the key that puts the focus there.
test("the focus on a decision's line draws the person's whole answer, character for character", async () => {
  const stored = "Keep the memo in the pane.\n\n  It reads better there -  really.";
  const user = userEvent.setup();
  const { read, view } = drawBody(
    issueTree([
      answeredAsk("ask-1", { text: stored }),
      statement("r1"),
      // The tree names every block a decision links as a chip on it, as the page's model does
      // (`tree-drafts.ts`).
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
    const line = lineOf(view, "r1", "ask-1");
    expect(document.activeElement).toBe(line);
    expect(line.querySelector("[data-spec-whole-answer]")?.textContent).toBe(stored);
    act(() => rowOf(view, "spec#b-r1").focus());
    expect(view.container.querySelector("[data-spec-whole-answer]")).toBeNull();
  } finally {
    view.unmount();
    read.mockRestore();
  }
});

// R11, the tester's F16: the statements are the tree's rows, the arrows move between them with
// one tab stop, and a key with nowhere to go says so at the statement it was pressed on.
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
    // Moving on lets the report go.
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
    // The hold watches the page for rows drawn above the item. The row's own placing
    // watches only the row, so it cannot produce this observation.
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

    // End on the last row moves no focus, yet the keymap answers it and prevents its default,
    // so it still holds the row on screen while earlier rows load above it.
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

// R19: an address that names a statement (`/spec#b-<block>`) puts the focus on it.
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

/** `client` holding every read the page's tree is built from, answered: the issue holds two
 *  threads of comments and nothing else, as the outline's own cases seed them
 *  (`IssueTree.test.tsx`'s `seedBodyReads`). Who is reading is each case's own. */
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

// The names reads are the page's tree's, read last, once no read the tree is built from is still
// out, and the Spec view draws from them too: the issue's three sentences, and the name of every
// reference a plain line cites. A refused names read says so in its own line, after the lines of
// the view's own reads, as the outline draws it last, and its Retry asks the names again. The
// stage is the page's own with the Spec view's slot as filled, which reads the tree and passes
// the names' line on to the body; with that line dropped, "In short" stood as a bare heading and
// nothing said why.
test("a failed names read says so in its own line, after the view's own, and its Retry asks the names again", async () => {
  const user = userEvent.setup();
  const issue: IssueDetails = { ...issueDetails(), artifacts: [] };
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
  });
  // Every read the page's tree is built from answered but the decisions read, which is refused,
  // so the view draws a line of its own before the names'.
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

// The Spec view's slot reads who is reading as the tree reads it, kept fresh by events and never
// read again by its age (`EVENT_FRESH`). Under the app's 30 s `staleTime` (`main.tsx`) the view
// opened more than 30 s after whoami answered asked for it again, a request of the view's own.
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

// The address's statement takes the tab stop only where the reader has not acted since they
// followed the address, in whatever render the view first draws it. The coverage and every
// document's blocks, which the statements come from and the settling waits on as well, are held,
// so the view draws nothing and the stage finds no row to give the focus, which stays on the
// page's body. The reader turns the wheel there. The reads then answer together, and the
// statements are first drawn in the render the reads settle in: the landing yields to the wheel,
// and the stage gives the focus it finds on nothing to the tab-stop row, the first statement, and
// not the address's, which a spec taller than the screen draws below it.
test("a Spec address whose statements are drawn only once the reads settle keeps the stop off the address's statement where the reader acted first", async () => {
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
    // The view draws nothing while a read of the tree is out: its body waits for the page's first
    // frame (`slots/first-frame.ts`) with the view row.
    await act(() => nextFrame());
    expect(
      view.container.querySelector("[data-spec-body]"),
      "the view drew its body before the reads answered"
    ).toBeNull();
    expect(
      view.container.querySelector("[data-spec-body] [data-node-row]"),
      "the view drew a statement before the reads answered"
    ).toBeNull();
    await act(async () => window.dispatchEvent(new Event("wheel")));
    await act(async () => answered.resolve());
    const first = await waitFor(() => {
      const row = rowOf(view, "spec#b-r1");
      expect(
        row,
        `the statements drawn after a turn of the wheel left the focus on ${document.activeElement?.closest<HTMLElement>("[data-node-row]")?.dataset.nodeId ?? document.activeElement?.tagName}`
      ).toHaveFocus();
      return row;
    });
    // The frame a landing would have asked for as the reads settled.
    await act(() => nextFrame());
    const addressed = rowOf(view, "spec#b-r2");
    expect(
      first,
      `the reads settling moved the focus to ${document.activeElement?.tagName}`
    ).toHaveFocus();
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

// The stage's controller of the reader's acts is a following's own only from that following's
// first commit, so the render that draws a view at a new address still reads the last
// following's, which the press that followed the new address ended. The outline is drawn with
// every read answered, and the reader presses, as on a link to a statement, which opens the Spec
// view at the statement's address: the view draws its statements in its first render, from the
// reads the page holds, and the address's statement takes the tab stop and the focus, since the
// reader has not acted since they followed that address.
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
    // The frame the landing asked for as the view was drawn.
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

/** The page's stage with the Spec view at its own address with `after` after it, a fragment,
 *  under every read the page's tree is built from, answered, the spec holding the statements r1
 *  to r4; `held.navigate` moves the router, as a press of a line of the view's index and the
 *  browser's Back do. `restore` takes the page off and gives the names read back. */
function drawSpecStage(after: string): {
  readonly held: { navigate?: NavigateFunction };
  readonly restore: () => void;
  readonly view: RenderResult;
} {
  const issue = issueDetails();
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
  });
  client.setQueryData(whoAmIQuery().queryKey, { event_head: "0", kind: "user", login: READER });
  holdTreeReads(client);
  client.setQueryData(issueCoverageQuery(KEY).queryKey, coverageRead(["r1", "r2", "r3", "r4"]));
  for (const id of treeDocumentIds(issue)) {
    client.setQueryData(artifactBlocksQuery(id).queryKey, []);
  }
  const names = spyOn(api, "getReferenceTargets").mockResolvedValue({ targets: [] } as never);
  const held: { navigate?: NavigateFunction } = {};
  const view = drawStage(after, { client, held, issue, preset: "spec" });
  return {
    held,
    restore: () => {
      view.unmount();
      names.mockRestore();
    },
    view,
  };
}

// Check `c-contents-back`, row B6: a press of a line of the view's index records the row the
// reader had on the entry of their history it leaves, and writes an entry of its own that records
// the line's statement (`slots/contents.tsx`'s `writeEntry`). The browser's Back to the entry the
// press left puts the focus on the row it records (`useAddressLanding`'s `readerRow`), before the
// node the entry's address names, as Back from a Contents entry does in the outline
// (`slots/body.tsx`). Here the address the reader was at names r1, the row they had is r3, and
// the line they pressed is r4's: read from the address alone, Back put the focus on r1 again.
test("Back to an entry of the Spec view that records the row the reader had puts the focus on that row and not on the node its address names", async () => {
  const { held, restore, view } = drawSpecStage("#b-r1");
  const spec = presetPath(KEY, "spec");
  try {
    await waitFor(() => expect(rowOf(view, "spec#b-r1")).toHaveFocus());
    // The press, as `writeEntry` writes it: the row the reader had on the entry they leave, then
    // the line's own entry, in one act.
    await act(async () => {
      held.navigate?.(`${spec}#b-r1`, {
        replace: true,
        state: { readerRow: "spec#b-r3", readerTop: false },
      });
      held.navigate?.(`${spec}#b-r4`, { state: { readerRow: "spec#b-r4" } });
    });
    await waitFor(() => expect(rowOf(view, "spec#b-r4")).toHaveFocus());
    await act(async () => held.navigate?.(-1));
    await waitFor(() =>
      expect(rowOf(view, "spec#b-r3"), `Back put the focus on ${focusedRow()}`).toHaveFocus()
    );
    // The frame every landing asked for has come, and the focus stays on the row they had.
    await act(() => nextFrame());
    expect(rowOf(view, "spec#b-r3"), `the focus went on to ${focusedRow()}`).toHaveFocus();
  } finally {
    restore();
  }
});

// Back to an entry of the Spec view that records no row the reader had - a link to a statement
// records none - lands as it did: on the node the entry's address names.
test("Back to an entry of the Spec view that records no row puts the focus on the node its address names", async () => {
  const { held, restore, view } = drawSpecStage("#b-r1");
  try {
    await waitFor(() => expect(rowOf(view, "spec#b-r1")).toHaveFocus());
    await act(async () => held.navigate?.(`${presetPath(KEY, "spec")}#b-r4`));
    await waitFor(() => expect(rowOf(view, "spec#b-r4")).toHaveFocus());
    await act(async () => held.navigate?.(-1));
    await waitFor(() =>
      expect(rowOf(view, "spec#b-r1"), `Back put the focus on ${focusedRow()}`).toHaveFocus()
    );
  } finally {
    restore();
  }
});

// The Spec view draws the names reads' line as the tree says it, speaking or not
// (`NamesFailure.speaks`): a line that stands again for a refusal it already said is drawn
// without speaking. The names read of the tree's set is refused; a comment goes, the names read
// of the smaller set answers, and the line leaves. The comment comes back: the names read is back
// on the first set, which holds no answer and the refusal the line counted, and runs again, so
// the line stands again, with no live role.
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

// The page acts on each of the Contents list's asks
// once, whichever outline or body took it (`outline-request.tsx`), so a body drawn again - the
// view turned off and on again - does not move the reader back to an ask it already went to.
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

// A focus on the tree itself goes on to its tab-stop row, so the reader is on a row and the
// tree's keys work from there.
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

// Where the view draws no row, the page keymap's `reachPart` puts the focus on the tree itself,
// and it stays there: the focus is in the view, never on the document's body.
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

// R17, R6, design part 5.2: each statement's first line starts with its number, and carries how
// it stands at its right end, by its word beside a shape of its own, so the state is never colour
// alone; a statement no check serves says that. Both stand outside the statement's words, which
// wrap under them.
test("each statement carries its number first, and how it stands by its word and a shape of its own", () => {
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
    const rows = [...view.container.querySelectorAll("[data-spec-statement]")];
    expect(
      rows.map((row) => [
        row.querySelector("[data-spec-number]")?.textContent,
        row.getAttribute("data-spec-mark"),
        row.querySelector("[data-spec-state]")?.textContent,
      ])
    ).toEqual([
      ["1", "met", VERIFICATION_WORDS.states.met],
      ["2", "not_met", VERIFICATION_WORDS.states.not_met],
      ["3", "unknown", VERIFICATION_WORDS.states.unknown],
      ["4", "no_check", "No check"],
    ]);
    for (const row of rows) {
      const words = row.querySelector("[data-node-words]");
      for (const part of ["[data-spec-number]", "[data-spec-state]"]) {
        const drawn = row.querySelector(part);
        expect(words?.contains(drawn ?? null), `${part} stands inside the words`).toBe(false);
        expect(
          (drawn?.compareDocumentPosition(words ?? row) ?? 0) & Node.DOCUMENT_POSITION_FOLLOWING,
          `the words do not follow ${part}`
        ).not.toBe(0);
      }
    }
    // No two of the four shapes are one shape.
    const paths = [...view.container.querySelectorAll("[data-spec-state] svg path")].map((path) =>
      path.getAttribute("d")
    );
    expect(new Set(paths).size).toBe(4);
  } finally {
    view.unmount();
    read.mockRestore();
  }
});

// A statement's own words carry its number where the spec wrote one, and are drawn as its author
// wrote them, whole: the shared renderer draws the stored markdown, so the marks the author typed
// around the number are drawn as the bold they say and are no characters of the words.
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

// R6: a statement's words are whole, with no limit of lines, with the focus or without it, and
// the chips it carries stay after its last word, as a row of the outline draws its trail. The row
// draws every word, no "more" control and no fade, and its trail stays the last child of its
// words' box.
test("a statement's words are drawn whole at any length, with no more control, with the focus or without it", () => {
  const words = Array.from({ length: 60 }, (_unused, at) => `word${at + 1}`).join(" ");
  const { read, view } = drawBody(
    issueTree([
      statement("r1"),
      statement("r2", { gaps: ["shaped_disagreement"], text: `**R2.** ${words}` }),
    ])
  );
  const expectWhole = (when: string): void => {
    const row = rowOf(view, "spec#b-r2");
    const box = row.querySelector<HTMLElement>("[data-node-words]");
    expect(box?.textContent, `the statement's words are not drawn ${when}`).toContain("word60");
    expect(box?.style.maxHeight, `the statement's words are cut ${when}`).toBe("");
    expect(box?.className, `the statement's words are clipped ${when}`).not.toContain("clip");
    expect(box?.querySelector(':scope > span[aria-hidden="true"]'), `a fade ${when}`).toBeNull();
    expect(
      box?.lastElementChild?.hasAttribute("data-node-trail"),
      `the statement's chips do not follow its last word ${when}`
    ).toBe(true);
  };
  try {
    expectWhole("with no focus");
    act(() => rowOf(view, "spec#b-r2").focus());
    expectWhole("with the focus on it");
    act(() => rowOf(view, "spec#b-r1").focus());
    expectWhole("once the focus left it");
  } finally {
    view.unmount();
    read.mockRestore();
  }
});

// R6, design part 5.2: at the right end of a statement's first line, after its state, stands one
// link to its checks that names both sets the coverage read's count holds - every check, and how
// many of them its child issues hold, which is the count less the issue's own that serve it -
// and how many of the issue's own failed, outside the statement's words. It is a link to the
// Verification view with the focus on that statement's row, out of the tab order, and `f`
// reaches it as it reaches every link of a row. A statement no check serves draws no link, and
// until the results are read the link counts every check alone.
test("a statement's checks' link names every check, those of its child issues and the failed ones, and goes to the Verification view at its row", async () => {
  const user = userEvent.setup();
  const passed = check({ block_id: "c1", results: [result({ id: "p1" })] });
  const failed = check({
    block_id: "c2",
    pass_stands: { answer: "no" },
    results: [result({ id: "f1", verdict: "fail" })],
  });
  const tree = issueTree([
    statement("r1", {
      children: [checkNode(passed), checkNode(failed)],
      counts: { checks: 5, planTasks: 0 },
    }),
    statement("r2", { children: [checkNode(passed)], counts: { checks: 1, planTasks: 0 } }),
    statement("r3", { counts: { checks: 0, planTasks: 0 }, gaps: ["no_check"] }),
  ]);
  const { read, view } = drawBody(tree, [], { checks: [passed, failed] });
  const linkOf = (block: string): HTMLElement | null =>
    rowOf(view, `spec#b-${block}`).querySelector<HTMLElement>("[data-spec-checks]");
  try {
    const five = linkOf("r1");
    if (five === null) throw new Error("a statement five checks serve draws no link");
    expect(five.textContent).toBe(
      `5 ${VERIFICATION_WORDS.check_many} (3 ${SPEC_WORDS.in_child_issues}) · 1 ${SPEC_WORDS.failed}`
    );
    expect(linkOf("r2")?.textContent).toBe(`1 ${VERIFICATION_WORDS.check_one}`);
    expect(linkOf("r3"), "a statement no check serves draws a link").toBeNull();
    expect(five.getAttribute("href")).toBe(`/issues/${KEY}/verification#b-r1`);
    expect(linkOf("r2")?.getAttribute("href")).toBe(`/issues/${KEY}/verification#b-r2`);
    expect(five.getAttribute("tabindex"), "the link is in the tab order").toBe("-1");
    const row = rowOf(view, "spec#b-r1");
    expect(row.querySelector("[data-node-words] [data-spec-checks]")).toBeNull();
    const state = row.querySelector("[data-spec-state]");
    if (state === null) throw new Error("the statement draws no state");
    expect(
      state.compareDocumentPosition(five) & Node.DOCUMENT_POSITION_FOLLOWING,
      "the link does not stand after the state"
    ).not.toBe(0);
    act(() => row.focus());
    await user.keyboard("f");
    expect(document.activeElement, "f does not reach the link").toBe(five);
    await user.click(five);
    expect(locationOf(view)).toBe(`/issues/${KEY}/verification#b-r1`);
  } finally {
    view.unmount();
    read.mockRestore();
  }
  const unread = drawBody(tree, [], { checks: [passed, failed], results: "out" });
  try {
    expect(
      rowOf(unread.view, "spec#b-r1").querySelector("[data-spec-checks]")?.textContent,
      "the link counts the child issues' checks or the failed ones before the results are read"
    ).toBe(`5 ${VERIFICATION_WORDS.check_many}`);
  } finally {
    unread.view.unmount();
    unread.read.mockRestore();
  }
});

// Design part 5.2: once a statement's first line has scrolled above the view row, the heading
// line under it names that statement: the body hands it, for each statement it draws, its number,
// its first line, its state's word and its checks' link's words.
test("the heading line is handed each statement's number, first line, state and checks", () => {
  const failed = check({
    block_id: "c2",
    pass_stands: { answer: "no" },
    results: [result({ id: "f1", verdict: "fail" })],
  });
  const { read, view } = drawBody(
    issueTree([
      statement("r1", { children: [checkNode(failed)], counts: { checks: 4, planTasks: 0 } }),
      statement("r2", { counts: { checks: 0, planTasks: 0 }, gaps: ["no_check"] }),
    ]),
    [],
    { checks: [failed] }
  );
  try {
    const headings = headingsOf(view);
    expect(headings["spec#b-r1"]?.lead).toBe("1");
    expect(headings["spec#b-r1"]?.words).toContain("The page draws r1.");
    expect(headings["spec#b-r1"]?.counts.map((part) => part.words)).toEqual([
      VERIFICATION_WORDS.states.not_met,
      `4 ${VERIFICATION_WORDS.check_many} (3 ${SPEC_WORDS.in_child_issues}) · 1 ${SPEC_WORDS.failed}`,
    ]);
    expect(headings["spec#b-r2"]?.counts.map((part) => part.words)).toEqual(["No check"]);
  } finally {
    view.unmount();
    read.mockRestore();
  }
});

// R2: a row the filter draws only to place another is drawn faint and marked as context.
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

// A statement of this body is a row of the page: the readers that walk the outline's rows find
// it by the attributes every row carries (`e2e/issue-page.ts`'s `drawnRows` and `nodeRow`),
// which is what c-presets compares a filter's drawn ids with.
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

// R20: a node an address names outranks the filter. It is no statement: it is drawn by its
// kind and its words, with no state, no checks' link and no decision's line.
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
    expect(
      other?.querySelector("[data-spec-state], [data-spec-checks], [data-decision-line]")
    ).toBeNull();
  } finally {
    view.unmount();
    read.mockRestore();
  }
});

test("a row the address keeps is drawn whole with the focus elsewhere", () => {
  const text = `${"These words take a line of their own. ".repeat(60)}[Guide](/settings)`;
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
    expect(statementRow).toHaveFocus();
    expect(row.querySelector<HTMLElement>("[data-node-words]")?.style.maxHeight).toBe("");
    expect(within(row).getByRole("link", { name: "Guide" })).toHaveAttribute("tabindex", "-1");
  } finally {
    view.unmount();
    read.mockRestore();
  }
});

// An issue whose spec holds no statement says so, in the words the outline says it in.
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

// The body is the outline the page draws under the Spec filter, so it is one tree, named as
// every other filter's outline is: every browser row reads the page by that name
// (`e2e/issue-layout.e2e.ts`'s `expectIssuePageDrawn`). Its items are each statement and, a level
// under it in a group of its own, each decision's line, which is what the focus moves between
// (R5's `w`).
test("the body draws one tree, named as the outline is, of the statements and their decisions' lines", () => {
  const { read, view } = drawBody(issueTree([statement("r1"), decisionNode("d1")]), [
    decision({ block_id: "d1", kind: "agent", links: [shaped(statementRef("r1"))] }),
  ]);
  try {
    const tree = view.container.querySelector('[role="tree"]');
    expect(tree?.getAttribute("aria-label")).toBe(CONTROL_LABELS.tree);
    expect(
      [...view.container.querySelectorAll('[role="treeitem"]')].map((item) => [
        item.getAttribute("data-node-id") ?? item.getAttribute("data-decision-line"),
        item.getAttribute("aria-level"),
      ])
    ).toEqual([
      ["spec#b-r1", "1"],
      ["spec#b-d1", "2"],
    ]);
    expect(
      lineOf(view, "r1", "spec#b-d1").closest('[role="group"]')?.closest('[role="treeitem"]')
    ).toBe(rowOf(view, "spec#b-r1"));
  } finally {
    view.unmount();
    read.mockRestore();
  }
});

// R10, R17: a gap the mark does not already say is drawn with the statement's words, in the
// few words the page knows it by: it stands in the trail after their last word, a direct child
// of the words' box, and nowhere else in the row. The one for a statement no check serves is the
// mark at the right of the row, and is not said twice: that statement draws no trail at all.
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
    expect(rows[1]?.querySelectorAll("[data-gap-kind]")).toHaveLength(0);
    expect(rows[1]?.querySelector("[data-node-trail]")).toBeNull();
    expect(rows[1]?.getAttribute("data-spec-mark")).toBe("no_check");
  } finally {
    view.unmount();
    read.mockRestore();
  }
});

// R5, review finding 4590606091: `w` on a statement goes to its first decision's line, which
// draws the decision the model heads it with. The page's model hangs a person's decision under the
// question it answers, at the tree's end, and an agent's under the issue, before the statements,
// so the first decision of the tree's order that names r4 is the agent's, which only informed it
// and stands second under it.
test("w on a statement goes to its first decision's line, whichever decision the tree's order names first", async () => {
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
    expect(
      [...rowOf(view, "spec#b-r4").querySelectorAll("[data-decision-line]")].map((line) =>
        line.getAttribute("data-decision-line")
      )
    ).toEqual(["ask-1", "spec#b-d5"]);
    for (const block of ["r3", "r4"]) {
      act(() => rowOf(view, `spec#b-${block}`).focus());
      await user.keyboard("w");
      expect(document.activeElement).toBe(lineOf(view, block, "ask-1"));
      expect(view.container.querySelector("[data-row-report]")).toBeNull();
    }
  } finally {
    view.unmount();
    read.mockRestore();
  }
});

// R6: a decision's line stands inside its statement's row, so the keymap's keys move on from it
// as from any control of a row: `j` and ArrowDown to the statement after, `k` and ArrowUp to the
// one before, and Escape back to its own statement.
test("from a decision's line, j and ArrowDown move to the next statement, k and ArrowUp to the one before, Escape back to its own", async () => {
  const made = [
    decision({
      block_id: "d1",
      kind: "agent",
      links: [shaped(statementRef("r1")), shaped(statementRef("r2"))],
    }),
    decision({ block_id: "d2", kind: "agent", links: [shaped(statementRef("r3"))] }),
  ];
  const user = userEvent.setup();
  const { read, view } = drawBody(
    issueTree([
      ...["r1", "r2", "r3"].map((block) => statement(block)),
      ...["d1", "d2"].map((block) => decisionNode(block)),
    ]),
    made
  );
  try {
    for (const [from, key, to] of [
      ["r2", "j", "r3"],
      ["r2", "k", "r1"],
      ["r3", "{ArrowUp}", "r2"],
      ["r1", "{ArrowDown}", "r2"],
      ["r2", "{Escape}", "r2"],
    ] as const) {
      act(() => rowOf(view, `spec#b-${from}`).focus());
      await user.keyboard("w");
      expect(document.activeElement?.hasAttribute("data-decision-line")).toBe(true);
      await user.keyboard(key);
      expect(document.activeElement, `${key} from the line under ${from}`).toBe(
        rowOf(view, `spec#b-${to}`)
      );
    }
  } finally {
    view.unmount();
    read.mockRestore();
  }
});

// R6, R12, review finding 4590606112: the focused look and Details follow the focus wherever it
// goes in the tree - onto a decision's line, or onto a link inside another statement - and the
// statement that had it lets both go.
test("a decision's line or a link inside a statement takes the focus, its look and Details from the statement that had it", async () => {
  const user = userEvent.setup();
  const linked = "**R2.** Read [the guide](https://example.com/guide) first.";
  const { read, view } = drawBody(
    issueTree([
      statement("r1"),
      // A statement's words with the server's reading of them, which draws the link as one.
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
    const line = lineOf(view, "r1", "spec#b-d1");
    expect(document.activeElement).toBe(line);
    expect(looksFocused("spec#b-r1")).toBe(false);
    expect(line.className).toContain(pageFocusedRow);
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

// Review finding 4590606120: a press on what is no item of the tree - a group's heading - leaves
// the focus where it was, where the tree would take it as the nearest focusable box and hand it
// on to the tab-stop statement.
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
    // Nothing has the focus, and the tab stop is the first statement, where the tree would hand
    // a focus it took on.
    await user.pointer({ keys: "[MouseLeft]", target: heading });
    expect(view.container.contains(document.activeElement)).toBe(false);
    // A press on a statement does focus it, so the press above was one that could have.
    await user.pointer({ keys: "[MouseLeft]", target: rowOf(view, "spec#b-r2") });
    expect(document.activeElement).toBe(rowOf(view, "spec#b-r2"));
  } finally {
    view.unmount();
    read.mockRestore();
  }
});

// R9: a group's heading draws its parent's own words as its author's, whatever they say, so a
// parent whose author wrote exactly its kind's word is drawn in their words; only a parent with
// no words at all is named by the page's word for its kind.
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

// R35, review finding 4590606126: the empty line says the issue holds no statement, which is
// true only once the coverage and the spec's blocks are read. While either is out the body says
// nothing; a read that failed says so, with a way to read again.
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

// R17, review finding 4590606132: a mark drawn before the results or the coverage answered would
// say Unknown or no check of a statement that is Met, so a statement carries none until both
// have; results that could not be read say so, with a way to read again.
test("a statement carries no mark until its results and coverage are read, and failed results say so with Retry", async () => {
  const passed = check({ block_id: "c1", results: [result({ id: "p1" })] });
  const tree = issueTree([statement("r1", { children: [checkNode(passed)] })]);
  for (const out of [{ results: "out" }, { coverage: "out" }] as const) {
    const drawn = drawBody(tree, [], { checks: [passed], ...out });
    try {
      const row = rowOf(drawn.view, "spec#b-r1");
      expect(row.hasAttribute("data-spec-mark")).toBe(false);
      expect(row.querySelector("[data-spec-state]")).toBeNull();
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

// R6 and R17: a statement's mark is how it stands at the commit the page names, and the checks
// that say so come from the Verification document's blocks, which the page reads beside the
// results and the coverage. While that read is out a statement that is Met would read Unknown,
// and where it failed it would stay Unknown with nothing said; on a running build at 8caa4357,
// with that read refused, LAY-2's Met and Not met statements all read Unknown with no error
// line for over ten seconds (review 5928280634 on pull request 4234, the reviewer's finding a).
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
    // The shared failed-read line draws its Retry beside its alert, in the line that holds both.
    const line = alert.closest<HTMLElement>("[data-failed-read]") ?? alert;
    expect(within(line).getByRole("button", { name: "Retry" })).toBeDefined();
    expect(rowOf(view, "spec#b-r1").hasAttribute("data-spec-mark")).toBe(false);
  } finally {
    view.unmount();
    read.mockRestore();
  }
});

// R6 and R17: a read the page holds an answer for and asks again keeps that answer while it is
// out, and a second ask that fails changes nothing the page drew from the first. On a running
// build at 8caa4357 an upload to LAY-2 made the page read its results and coverage again; with
// both refused, the view drew "Could not load the statements." over the 13 statements it still
// drew, and every mark went (review 5928280634 on pull request 4234, the reviewer's finding b).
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

// The architect's decision on R35 and R5: an issue that holds no statement says so while its
// coverage and blocks are asked again and when that ask fails, and a header that says no decision
// shaped a statement still says so when the decisions read fails again: only a read that failed
// with nothing held says it failed (review 5928280634 on pull request 4234, the reviewer's
// finding b, which named the empty line too).
test("a read that fails again over the statements and decisions the page holds keeps the empty line and the header's words, and says nothing failed", async () => {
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
    expect(view.container.querySelector("[data-spec-no-decision]")).not.toBeNull();
    read.decisions.mockRejectedValue(new Error("offline"));
    await act(async () => {
      await client.invalidateQueries({ queryKey: ["decisions", KEY] });
    });
    await waitFor(() => expect(client.getQueryState(["decisions", KEY])?.status).toBe("error"));
    expect(
      view.container.querySelector("[data-spec-no-decision]"),
      "a failed read again over the held decisions takes the header's words away"
    ).not.toBeNull();
    expect(view.container.textContent).not.toContain(STATE_LINES.issue_decisions_unreadable);
  } finally {
    view.unmount();
    read.mockRestore();
  }
});

// R6 and R17: the error line a failed read of the Verification document's blocks draws reads
// those blocks again, and the statement takes its mark once they hold an answer.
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

// Review 5928280634 on pull request 4234 (thread 4592007127): a press focuses what it lands on as
// it goes down, so a statement that took the focus for a link inside it at once would draw itself
// focused under the pointer while the statement that had the focus lost its look, and the press
// could end on something else and follow nothing. The focus a press gives a statement is taken
// once the press is over, as the outline takes a row's (`IssueTree.tsx`'s `focusRow`). happy-dom
// lays nothing out, so this reads the order: nothing the body draws changes while the press is
// held, and then the pressed statement takes the focus.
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
    // What is read is who holds the focus, not where the link leads.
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

/** A marker for the editor on the real document stage, without opening a document room. */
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

// Design part 5.2: a statement's number and its state and checks' link float, so its words wrap
// under them and the row's whole width is the words'. The editor that replaces the words is a flex
// box, a formatting context of its own, which the browser lays out beside a float and not under
// it: after Enter the editor stood between the number and the state, 10 px wide at 390 px, one
// letter to a line, and 252 to 558 px in a row of 604 to 925 px from 1024 px up. So it stands
// under them, at the row's whole width, as Conversation's editor stands in its row's content. No
// DOM of a unit test lays out, so the case reads what places it - the stage clears the floats of
// the row's first line - and the browser suite's A8 reads the width it comes to.
test("Enter on a statement draws its editor under the statement's number and state, clear of both", async () => {
  const user = userEvent.setup();
  const passed = check({ block_id: "c1", results: [result({ id: "p1" })] });
  const { read, view } = drawBody(
    issueTree([statement("r1", { children: [checkNode(passed)] })]),
    [],
    { checks: [passed], editor: specEditor() }
  );
  try {
    const row = rowOf(view, "spec#b-r1");
    // The floats of the first line: its number, and its state with its checks' link.
    for (const part of ["[data-spec-number]", "[data-spec-standing]"]) {
      expect(row.querySelector(part), `the statement draws no ${part}`).not.toBeNull();
    }
    act(() => row.focus());
    await user.keyboard("{Enter}");
    const editor = row.querySelector("[data-test-spec-editor]");
    expect(editor, "Enter drew no editor in the statement's row").toBeInTheDocument();
    // The box of the words' own element that holds the document's stage, whose place is the row's
    // to say.
    const host = [...(row.querySelector("[data-node-words]")?.children ?? [])].find((child) =>
      child.contains(editor)
    );
    expect(host, "the editor stands outside the statement's words").toBeDefined();
    expect(
      host?.classList.contains("clear-both"),
      "the editor's box stands beside the statement's number and state"
    ).toBe(true);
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

    // A press on a row that already holds focus must work without a new focus event.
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

// The reader's own edit in a statement's editor never passes through the page's store of writes:
// it comes back as the spec's blocks read again. Under a filter by words, an edit that takes the
// filter's words out of the statement drops its row once that read draws the view, and the row
// leaves the tree with the focus. The drop is the reader's own doing, as the outline counts it
// (`IssueTree.tsx`'s `heldRow`), so the statement now in its place takes the focus, and the page's
// body does not.
test("an edit in a statement's editor that takes the words filter's match out of it hands the focus to the statement now in its place once a read drops its row", async () => {
  const user = userEvent.setup();
  // The hold goes on a ProseMirror view of the statement's block, found by its block id, and the
  // reader's edit is made in that view; a plain editable on the stage stands in for its drawing.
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
    // The caret goes in once the editor's hold is on the statement's block.
    await waitFor(() => {
      const text = row.querySelector('[data-block-id="r2"] p')?.firstChild;
      expect(text, "the stage drew no words of the statement's block").toBeInstanceOf(Text);
      expect(window.getSelection()?.anchorNode, "Enter put no caret in the statement").toBe(text);
    });

    // The reader types over the filter's word.
    act(() => {
      const { state } = editorView;
      const from = 1 + state.doc.textContent.indexOf("draws");
      editorView.dispatch(state.tr.insertText("shows", from, from + "draws".length));
    });
    expect(editorView.state.doc.textContent, "the reader's edit did not go in").toBe(
      "R2. The page shows r2."
    );

    // The spec's blocks read again draw the statement with the words the edit left.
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
    // The frame the editing's end asks for comes.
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

// A press that drags across a statement's words selects them, as on any words of the page, and
// the click that ends it on the same words opens no editor in their place: the selection stays,
// for the reader to copy.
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
    // The task an editor the press opened would open in.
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

// The same order on a decision's line: a press on the line draws the person's whole answer only
// once it ends, and the statement that had the focus keeps its look until then; a press on that
// statement keeps the whole answer drawn until it ends, and then the statement takes the focus.
test("a press on a decision's line or away from it changes what the body draws only once it ends", async () => {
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
    const line = lineOf(view, "r1", "ask-1");

    await user.pointer({ keys: "[MouseLeft>]", target: line });
    expect(document.activeElement, "the press did not focus the line it went down on").toBe(line);
    expect(whole(), "the held press drew the whole answer").toBeUndefined();
    expect(looksFocused(), "the held press took the statement's focused look").toBe(true);
    await user.pointer({ keys: "[/MouseLeft]" });
    await waitFor(() => expect(whole()).toBe(stored));
    expect(looksFocused()).toBe(false);

    await user.pointer({ keys: "[MouseLeft>]", target: rowOf(view, "spec#b-r1") });
    expect(document.activeElement).toBe(rowOf(view, "spec#b-r1"));
    expect(whole(), "the held press on a statement closed the line's whole answer").toBe(stored);
    expect(looksFocused(), "the held press drew the statement focused").toBe(false);
    await user.pointer({ keys: "[/MouseLeft]" });
    await waitFor(() => expect(looksFocused()).toBe(true));
    expect(whole()).toBeUndefined();
  } finally {
    view.unmount();
    read.mockRestore();
  }
});

// R11: a statement, and a decision's line, that a key moves the focus to is brought on screen by
// the page's one rule (`bringOnScreen`), 8 px clear of what stays at the top; the view draws no
// sticky heads of its own to hold it lower. happy-dom lays nothing out, so the boxes are given: a
// statement whose top stands 40 px above the window and a decision's line 10 px above it.
test("a statement or a decision's line a key moves the focus to is brought on screen by the page's rule", async () => {
  const user = userEvent.setup();
  const boxes = spyOn(HTMLElement.prototype, "getBoundingClientRect").mockImplementation(function (
    this: HTMLElement
  ) {
    if (this.dataset.nodeId === "spec#b-r2") return new DOMRect(0, -40, 600, 48);
    if (this.hasAttribute("data-decision-line")) return new DOMRect(0, -10, 600, 24);
    return new DOMRect(0, 200, 600, 48);
  });
  const scrolls = spyOn(window, "scrollBy").mockImplementation(() => {});
  const { read, view } = drawBody(
    issueTree([statement("r1"), statement("r2"), decisionNode("d1")]),
    [decision({ block_id: "d1", kind: "agent", links: [shaped(statementRef("r2"))] })]
  );
  // The move goes through readers-place.ts's moveTheScroll, which scrolls the page by (0, dy):
  // each call's dy.
  const scrolledBy = (): unknown[] => scrolls.mock.calls.map((call): unknown => call[1]);
  try {
    act(() => rowOf(view, "spec#b-r1").focus());
    expect(scrolledBy(), "a statement on screen was scrolled").toEqual([]);
    await user.keyboard("{ArrowDown}");
    expect(document.activeElement).toBe(rowOf(view, "spec#b-r2"));
    expect(scrolledBy(), "the statement above the window stays there").toContainEqual(-40 - 8);
    scrolls.mockClear();
    await user.keyboard("w");
    expect(document.activeElement).toBe(lineOf(view, "r2", "spec#b-d1"));
    expect(scrolledBy(), "the line above the window stays there").toContainEqual(-10 - 8);
  } finally {
    view.unmount();
    read.mockRestore();
    scrolls.mockRestore();
    boxes.mockRestore();
  }
});

/** The page a hold case reads, which happy-dom does not lay out: its size observers, which the
 *  case calls by hand (`resize`); its boxes - each element the case's own `boxOf` gives a box,
 *  and every other at 200 px; and `window.scrollBy`, which calls the case's optional `scroll` and
 *  records each call (`scrolledBy`). `restore` gives each back. */
function layOutPage(
  boxOf: (element: HTMLElement) => DOMRect | undefined,
  scroll?: (delta: number) => void
) {
  const sizes = installResizeObserver();
  const boxes = spyOn(HTMLElement.prototype, "getBoundingClientRect").mockImplementation(function (
    this: HTMLElement
  ) {
    return boxOf(this) ?? new DOMRect(0, 200, 600, 48);
  });
  // The move goes through readers-place.ts's moveTheScroll, which scrolls the page by (0, dy).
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
    // Each call's dy, as above.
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
      -200 - 8
    );
  } finally {
    view.unmount();
    read.mockRestore();
    page.restore();
  }
});

// A key or a press holds the item it leaves the focus in where it stands while the page grows
// (`holdWhereItStands`), and does not bring it on screen again by the page's rule, which puts an
// item taller than the screen at its top. A press on a decision's line under a statement taller
// than the screen holds the line, not the statement: a hold that brought the statement on screen
// would take the page to the statement's top, and the line the reader pressed would leave the
// screen. happy-dom lays nothing out, so the boxes are given - once the statement has the focus,
// it stands from two screens above the window to two below it, its line at 75 px - and the page's
// size observers are called by hand, as the browser calls them as they start and as the page
// grows.
test("a press on a decision's line under a statement taller than the screen moves no page", async () => {
  const user = userEvent.setup();
  let readOn = false;
  const page = layOutPage((element) => {
    if (!readOn) return undefined;
    if (element.dataset.nodeId === "spec#b-r2" && element.hasAttribute("data-spec-statement")) {
      return new DOMRect(0, -2 * window.innerHeight, 600, 4 * window.innerHeight);
    }
    if (element.hasAttribute("data-decision-line")) return new DOMRect(0, 75, 600, 24);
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
    readOn = true;
    const line = lineOf(view, "r2", "spec#b-d1");
    const words = line.querySelector<HTMLElement>("[data-spec-quote]");
    if (words === null) throw new Error("the line draws no decision's words");
    await user.click(words);
    await waitFor(() => expect(document.activeElement).toBe(line));
    // The observers' first call, in the frame after they start, and the page growing.
    page.resize(document.body);
    page.resize(document.body);
    expect(page.scrolledBy(), "the press moved the page").toEqual([]);
  } finally {
    view.unmount();
    read.mockRestore();
    page.restore();
  }
});

// The same hold, of a statement taller than the screen that the reader has read on into: `f`
// moves the focus to a link of its words on screen, and Escape back to the statement, and the page
// stays where the reader had it. A hold that brought the statement on screen would take the page
// to its top at each key. The statement is given a box on screen as the focus comes to it, which
// the page's rule leaves where it is, and then one from a screen above the window to two below it.
test("a key that moves the focus to a statement taller than the screen moves no page", async () => {
  const user = userEvent.setup();
  let readOn = false;
  const page = layOutPage((element) =>
    readOn && element.dataset.nodeId === "spec#b-r2" && element.hasAttribute("data-spec-statement")
      ? new DOMRect(0, -window.innerHeight, 600, 3 * window.innerHeight)
      : undefined
  );
  const linked = "**R2.** Read [the guide](https://example.com/guide) first.";
  // No check serves it, so the first stop of `f` is the link of its words, not its checks' link,
  // which stands before its words.
  const { read, view } = drawBody(
    issueTree([
      statement("r1"),
      statement("r2", {
        counts: { checks: 0, planTasks: 0 },
        text: linked,
        tree: displayTree(linked),
      }),
    ])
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

// Rows drawn above the statement a key moved the focus to push it down the page, and the hold
// scrolls the page by as far, so the statement stands where it stood (`holdWhereItStands`).
// happy-dom lays nothing out, so the boxes are given: the heads from 0 to 31 px, each statement on
// screen, and the statement held 120 px further down once the page has grown.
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

    // The page scrolls without a reader act, then draws more content above the row.
    scroll = 50;
    act(() => window.dispatchEvent(new Event("scroll")));
    contentTop += 120;
    page.resize(document.body);
    expect(page.scrolledBy(), "the page's scroll changed the target of the hold").toEqual([70]);
    expect(contentTop - scroll).toBe(225);

    // The first correction hit the end of the page. More content below the row gives it room.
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

// The focus task after a press places a statement that stood partly above the window on screen,
// by the page's rule. The hold uses the top after that placing, and a later resize corrects only
// the movement from there.
test("a placing after the press counts as where the held statement stands", async () => {
  const user = userEvent.setup();
  let top = -15;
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
    // The statement's number, outside its words, so the press holds the statement rather than
    // opening its editor.
    const number = pressed.querySelector<HTMLElement>("[data-spec-number]");
    if (number === null) throw new Error("the statement draws no number");
    await user.click(number);
    await waitFor(() => expect(pressed.className).toContain(pageFocusedRow));
    expect(top).toBe(8);
    page.resize(document.body);
    expect(page.scrolledBy(), "the hold scrolled the page back over the placing").toEqual([-23]);
    top += 40;
    page.resize(document.body);
    expect(
      page.scrolledBy(),
      "the hold left the placed statement where the page's growth pushed it"
    ).toEqual([-23, 40]);
  } finally {
    view.unmount();
    read.mockRestore();
    page.restore();
  }
});

// Open case 2b of dispatch://INFRA-6968's design part 3.3: another session's write puts a
// statement before the first of the group of statements with no parent, and then a run of another
// decision before the run of the statement the reader has the focus on. That statement is not
// drawn again: it is the same element, and it keeps the focus. Keyed by its first statement, the
// group was drawn whole again, and a run's statements, drawn as a list of their own, were drawn
// again where a run came before theirs; either way the focus fell to the page's body.
test("a statement or a run written before the focused statement's leaves the statement's element and its focus", async () => {
  const decisions = [decisionNode("d1"), decisionNode("d2")];
  const { read, reread, view } = drawBody(
    issueTree([statement("r1"), statement("r2"), statement("r3"), ...decisions]),
    [
      decision({
        block_id: "d1",
        kind: "agent",
        links: [shaped(statementRef("r2")), shaped(statementRef("r3"))],
      }),
      decision({ block_id: "d2", kind: "agent", links: [shaped(statementRef("rx"))] }),
    ]
  );
  try {
    const held = rowOf(view, "spec#b-r2");
    act(() => held.focus());
    expect(document.activeElement).toBe(held);
    // Each write as the case names it, and the statements the tree holds once it has landed.
    const writes: readonly (readonly [string, readonly string[]])[] = [
      ["a statement before the group's first", ["r0", "r1", "r2", "r3"]],
      ["a run of another decision before the statement's run", ["r0", "r1", "rx", "r2", "r3"]],
    ];
    for (const [written, blocks] of writes) {
      await act(async () =>
        reread(issueTree([...blocks.map((block) => statement(block)), ...decisions]))
      );
      expect(drawnStatementIds(view), `${written} is not drawn where it was written`).toEqual(
        blocks.map((block) => `spec#b-${block}`)
      );
      expect(
        view.container.querySelectorAll("[data-spec-group]:not([data-parent-id])").length,
        `${written} is not drawn in the one group of statements with no parent`
      ).toBe(1);
      expect(rowOf(view, "spec#b-r2"), `${written} drew the focused statement again`).toBe(held);
      expect(document.activeElement, `${written} took the focus off the statement`).toBe(held);
    }
    // The decisions whose lines each statement draws: the second write's statement heads a run of
    // its own decision, between the statements no decision shaped and the focused statement's run.
    const linesUnder = (block: string) => {
      const row = rowOf(view, `spec#b-${block}`);
      const lines = row.querySelectorAll<HTMLElement>("[data-decision-line]");
      return [...lines].map((line) => line.dataset.decisionLine);
    };
    expect(
      ["r0", "r1", "rx", "r2"].map(linesUnder),
      "the statements are not drawn in three runs, the second write's between the other two"
    ).toEqual([[], [], ["spec#b-d2"], ["spec#b-d1"]]);
  } finally {
    view.unmount();
    read.mockRestore();
  }
});

/** How many times each of the reads the body draws from has been asked for. */
function askedOf(read: Reads): Record<string, number> {
  return {
    asks: read.asks.mock.calls.length,
    blocks: read.blocks.mock.calls.length,
    coverage: read.coverage.mock.calls.length,
    decisions: read.decisions.mock.calls.length,
    results: read.results.mock.calls.length,
  };
}

// R5, R17 and R35: the view waits on the reads of what it draws and on no other. A refused read
// of a document it draws nothing from - the plan - changes nothing in it: every statement is drawn
// and marked, and no line says a read failed. Waiting on every document's blocks, the view left
// every statement unmarked, with no empty line, no sentences and nothing saying why, as two review
// findings and the tester saw.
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

// R5 and R35: a refused decisions read says so in its own line over the tree, and its Retry asks
// that read alone again, after which each run's cell draws the decision that shaped it.
test("a refused decisions read says so in its own line, and its Retry asks that read alone again", async () => {
  const user = userEvent.setup();
  const made = [decision({ block_id: "d1", kind: "agent", links: [shaped(statementRef("r1"))] })];
  const { read, view } = drawBody(issueTree([statement("r1"), decisionNode("d1")]), made, {
    decisions: "failed",
  });
  try {
    const alert = await waitFor(() => alertSaying(view, STATE_LINES.issue_decisions_unreadable));
    expect(view.container.querySelectorAll('[role="alert"]')).toHaveLength(1);
    expect(view.container.querySelector("[data-decision-line]")).toBeNull();
    read.decisions.mockResolvedValue(decisionsRead(made));
    const before = askedOf(read);
    await user.click(within(alert).getByRole("button", { name: "Retry" }));
    await waitFor(() =>
      expect(
        view.container.querySelector("[data-decision-line]")?.getAttribute("data-decision-line")
      ).toBe("spec#b-d1")
    );
    expect(askedOf(read)).toEqual({ ...before, decisions: before.decisions + 1 });
    expect(view.container.querySelector('[role="alert"]')).toBeNull();
  } finally {
    view.unmount();
    read.mockRestore();
  }
});

// A refused read's line stays over the tree while its Retry runs the read again, its Retry busy,
// so the focus that Retry holds stays where it was, and the line leaves once the read answers.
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
        view.container.querySelector("[data-decision-line]")?.getAttribute("data-decision-line")
      ).toBe("spec#b-d1")
    );
  } finally {
    view.unmount();
    read.mockRestore();
  }
});

// A refused read's alert is drawn afresh, so a screen reader says it again, for each new refusal
// of the read, and only then: a run of it that pauses while the browser is offline, refused
// nothing more, leaves the alert as it was.
test("a refused read's alert is said again for a new refusal, and not when its run pauses offline with no new refusal", async () => {
  const made = [decision({ block_id: "d1", kind: "agent", links: [shaped(statementRef("r1"))] })];
  const { client, read, redraw, view } = drawBody(
    issueTree([statement("r1"), decisionNode("d1")]),
    made,
    { decisions: "failed" }
  );
  try {
    await waitFor(() => alertSaying(view, STATE_LINES.issue_decisions_unreadable));
    // The read is tried once more after a refusal, so a run of it has a second try, which waits
    // while the browser is offline. The body `redraw(true)` alone draws is the same element,
    // which React does not draw again, so its read would keep the options it had: the body is
    // taken off the page and drawn afresh, and its read takes the new ones.
    client.setQueryDefaults(["decisions", KEY], { retry: 1, retryDelay: 30 });
    redraw(false);
    redraw(true);
    const line = alertSaying(view, STATE_LINES.issue_decisions_unreadable);
    const first = within(line).getByRole("alert");
    const retry = within(line).getByRole("button", { name: "Retry" });
    // The run's first try starts while the browser is online; the browser goes offline before
    // that try is refused, so the second try pauses until it is online again. The first try's
    // refusal comes back when the stubbed read answers, which a loaded machine delays, so the
    // case waits for the pause rather than for a fixed time.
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
    // Online again, the second try runs and is refused: a new refusal, said again.
    act(() => onlineManager.setOnline(true));
    await waitFor(() => expect(within(line).getByRole("alert")).not.toBe(first));
  } finally {
    onlineManager.setOnline(true);
    view.unmount();
    read.mockRestore();
  }
});

// A line's alert is drawn afresh, so a screen reader says it again, for each new refusal of a
// read the line stands failed on, even where another of its reads answers in the same render.
// The statements line stands on the coverage and the spec's blocks, each refused once, and its
// Retry asks both again: the coverage answers and the blocks are refused a second time, both
// before the query client tells their observers, which a browser does on a timer after each
// (`holdNotifications`), so the body draws both in one render. The refusals of the reads that
// stand failed come to two before that render (one of each read) and two after it (the blocks'
// two), so a count that summed them would not change, where the line's count rises with the new
// refusal.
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
    // Both reads are refused once before the alert is taken, so it is the alert drawn for both
    // refusals.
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

// A line's alert is said again for a refusal new to the line where one of its reads changes key.
// The statements line stands on the spec's refused blocks; the issue then names a spec document of
// another id, whose blocks read was refused too before - another view read it under the same key
// - so the line stands on that read at once. Each blocks read was refused once, so a count that
// took the read under the new key for the read before it would add nothing; the line adds the new
// query's refusal. The page's read of the new spec's blocks then stays out, so only the change of
// key can say the alert again.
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

// A line's alert is said again only for a refusal new to the line, which counts each refusal once
// under the key it was refused under. The statements line stands on the spec's refused blocks;
// the issue names a spec of another id, whose blocks read was refused too, and the alert is said
// again. The issue then names the first spec again: the line stands on its blocks read, which
// holds no answer and the refusal the line has counted, so the alert is not drawn afresh.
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

// A line that stands again for a refusal it counted has said it, and is drawn without speaking.
// The statements line stands on the spec's refused blocks; the issue names a spec of another id,
// whose blocks read is out with no refusal, so no read of the line stands failed and it leaves.
// The issue then names the first spec again: the line stands again on its blocks read, which
// holds no answer and the refusal the line counted, and is drawn with no live role.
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

// A line's alert is drawn afresh, so a screen reader says it again, only for a new refusal of a
// read the line stands failed on. A read of the line that holds an answer keeps it when a
// refresh of it - an event's - is refused, and the line says nothing new of it, so with the
// spec's blocks refused and the coverage held, a refused refresh of the coverage leaves the
// statements line's alert as it was.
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

// R5 and R9: a person's decision is drawn by the answer they gave, whose question the asks read
// brings. While that read is out the decision is drawn as nothing - never as an agent's record
// of it - and a refused one says so in its own line.
test("a person's decision is drawn as nothing while the asks read is out, and a refused asks read says so", async () => {
  const made = [
    decision({
      asks: ["ask-1"],
      block_id: "d1",
      kind: "person",
      links: [shaped(statementRef("r1"))],
    }),
  ];
  // The tree holds no question the asks read has not brought.
  const tree = issueTree([statement("r1"), decisionNode("d1")]);
  const out = drawBody(tree, made, { asks: "out" });
  try {
    expect(out.view.container.textContent).not.toContain(SPEC_WORDS.said_agent);
    expect(out.view.container.querySelector("[data-decision-line]")).toBeNull();
    expect(textsOf(out.view, "[data-spec-no-decision]")).toEqual([]);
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

// R5 and R35: while the asks read is out or refused, the run a person's decision shaped stands
// with an empty cell, and `w` on its statements says nothing rather than that no decision is
// recorded behind them, which the view cannot know until that read answers.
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

// R5 and R35: `w` on a statement whose cell draws no decision says that none is recorded only
// once the decisions read is in. While that read is out or refused every cell is empty, and `w`
// says nothing, since a decision may yet stand there.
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

// R5 and R35: `w` on a row that is no statement walks the decisions for the one behind it, so
// while the decisions read is out and it finds none it says nothing, rather than that no
// decision is recorded behind the row, which the view cannot know yet.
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

// R11: `q` walks the open questions, which the asks read brings, so it says there is no next
// question once that read is in, and nothing while it is out, since a question may yet arrive.
// No question comes from the decisions read, so `q` does not wait on it.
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

// R11 and R35: each key waits on the reads it walks, and on no other. The results read is one
// only the marks are drawn from, so while it is out or refused `q` with no open question, `w` on
// a statement no decision shaped, and `w` on an address-named row with no decision behind it
// each still say where they could not go.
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

// R11: the Spec view draws no row for an open question unless an address names one, so `q`
// with an open question to go to goes to it in the conversation, where the outline puts the
// focus on it. It says there is no next question only where the issue holds none.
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

// R5: `w` on a row that is no statement - a node an address named - goes to the decision behind
// it. A decision that heads no run of the view has no cell here, so `w` goes to it in the
// conversation, as `q` goes to a question the view draws no row for, and never says that no
// decision is recorded behind the row.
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

// R5 and R35: which decision heads which run is known only once the decisions read and the asks
// read are in. While the asks read is out a person's decision heads its run with an empty cell,
// so `w` on an address-named row whose decision that is goes nowhere and says nothing, rather
// than that no decision is recorded behind the row. Whether the node `w` found is a decision is
// read off the tree it was found in, so with the body's decisions read out as well `w` still
// does not take it for a question.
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

// R17: a statement's mark comes from its results, its coverage and the Verification document's
// blocks, and from no other read, so it is drawn while the asks read is still out.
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

// R5 and R35: a refused read of the spec's blocks says the statements could not be read, in the
// line the view already says it in, rather than that the spec holds none.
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

// R1: the first group draws the two rows under the three sentences from the counts the body is
// given, above the first statement, and each row's press turns its filter on. The body counts
// nothing itself: what stands under each label is what the slot handed it. It draws them where
// no Contents pane stands to hold them (root R8, design part 5.2): here at 900 px.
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
  // The window as happy-dom draws it, whose width it answers every media query from.
  const testWindow = window as unknown as {
    happyDOM: { setViewport(size: { width: number }): void };
    innerWidth: number;
  };
  const widthBefore = testWindow.innerWidth;
  testWindow.happyDOM.setViewport({ width: 900 });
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
    testWindow.happyDOM.setViewport({ width: widthBefore });
  }
});

// Root R8 draws the three sentences once: where the Contents pane stands, at 1440 px, it holds
// them, and Spec's first group draws none (design part 5.2).
test("where the Contents pane stands the view draws no In short of its own", () => {
  const testWindow = window as unknown as {
    happyDOM: { setViewport(size: { width: number }): void };
    innerWidth: number;
  };
  const widthBefore = testWindow.innerWidth;
  testWindow.happyDOM.setViewport({ width: 1440 });
  const { read, view } = drawBody(issueTree([statement("r1")]));
  try {
    expect(rowOf(view, "spec#b-r1")).not.toBeNull();
    expect(view.container.querySelector('[data-testid="issue-three-things"]')).toBeNull();
  } finally {
    view.unmount();
    read.mockRestore();
    testWindow.happyDOM.setViewport({ width: widthBefore });
  }
});

// R7 and R9: a refused read leaves the view nothing to act on but its Retry, which Tab from the
// tree never reaches, and a reader whose focus is anywhere else keeps it. The stage the page draws
// the view in owns the focus on a load: where the view draws rows it gives a focus left on nothing
// to the tab-stop row, and a Retry only where no row is drawn (`ViewStage`). So here, with rows
// drawn, the row holds the focus at the load and the reader puts it on the Retry; once the Retry
// they pressed brings the read in, its line leaves and the view's first row takes the focus.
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

// R20: the view sends no request of its own. Each read it draws from is the page's tree's, which
// stays on the page, so the view drawn again - turned off and on - after the shell's 30 s have
// aged every answer asks for none of them again.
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
    // A task's turn, in which a read asked for on the new body's mount would be sent.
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

// R5 and R22: a person who answered by options alone is drawn by the options they chose, and an
// option's label is a plain line like any other the view draws: a statement it cites is drawn by
// its name on the decision's line under the statement, and never as an address.
test("an option label that cites a statement is drawn by the statement's name, never its address", () => {
  const label = `Keep ${statementRef("r2")} as written`;
  const named = "Keep R2. Every address as written";
  // The page names the statement by the name it published for it (`useIssueNames`).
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
    // The page publishes the chip's name, which the names store hands the view.
    { names: new Map([[statementRef("r2"), "R2. Every address"]]) }
  );
  try {
    expect(linesOf(view, "r1")).toEqual([
      `${SPEC_WORDS.said_you} · Does the built page work for you? · ${SPEC_WORDS.chose} ${named} · ${READER} · 14 Nov · ${SPEC_WORDS.whole_answer} ›`,
    ]);
    expect(view.container.textContent).not.toContain("dispatch://");
  } finally {
    view.unmount();
    read.mockRestore();
  }
});

// R2 and R5: a requirement of a document other than the spec - a plan's - is a block and nothing
// more. Named by the address, the view draws it as a row of its own kind, and never as a
// statement, with a state and decisions under it (`isStatement`).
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
    expect(
      rowOf(view, plan.id).querySelector("[data-spec-state], [data-decision-line]")
    ).toBeNull();
  } finally {
    view.unmount();
    read.mockRestore();
  }
});

// R5, design part 5.2: a statement two decisions shaped draws one line for each, in the model's
// order, each by its own words' first line whole, as the first is drawn: no second decision is
// cut to a chip's length after the first's.
test("a statement two decisions shaped draws a line for each, in the model's order", () => {
  const long = "Name each tie by the words of the decision that made it, never by its address.";
  const { read, view } = drawBody(
    issueTree([statement("r1"), decisionNode("d1"), decisionNode("d2", { text: long })]),
    [
      decision({ block_id: "d1", kind: "agent", links: [shaped(statementRef("r1"))] }),
      decision({ block_id: "d2", kind: "agent", links: [shaped(statementRef("r1"))] }),
    ]
  );
  try {
    expect(
      [...rowOf(view, "spec#b-r1").querySelectorAll("[data-decision-line]")].map((line) => [
        line.getAttribute("data-decision-line"),
        line.querySelector("[data-spec-quote]")?.textContent,
      ])
    ).toEqual([
      ["spec#b-d1", "“The decision d1.”"],
      ["spec#b-d2", `“${long}”`],
    ]);
  } finally {
    view.unmount();
    read.mockRestore();
  }
});

// R5 and R22: a decision with no words - an answer with no words and no option, an agent's
// section with no text - is named by its kind's word where its line quotes it, so no quote is
// drawn empty.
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
    expect(textsOf(view, "[data-decision-line] [data-spec-quote]")).toEqual([
      NODE_TYPE_NAMES.ask,
      NODE_TYPE_NAMES.decision,
    ]);
  } finally {
    view.unmount();
    read.mockRestore();
  }
});

// R7 and R9: a pressed Retry that brings the reads in hands the focus to the view's first row,
// and where the view draws no row - an issue with no statement - to its tree, as a focus on the
// tree rests there; it never leaves the focus on nothing.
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

// R7 and R9: where two reads were refused, the line whose Retry brings its read in leaves while
// it holds the focus, and the focus goes to the line still drawn, at its Retry: it never stays on
// nothing.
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

// R7 and R9: the focus a Retry held goes on once that line's own reads are in, whatever other
// read is still out: a Retry that brings in the statements while the results read is out hands
// the focus to the view's first row. With rows drawn, the stage gives the focus to the tab-stop
// row at the load (`ViewStage`), so the reader puts it on the Retry before pressing it.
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

// R20: the view sends no request of its own, and a read refused before it answered is asked
// again by its Retry and by nothing else: the view turned off and on again over a refused read
// asks for it no more times.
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
    // A task's turn, in which a read asked for on the new body's mount would be sent.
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

/** An issue whose spec holds `count` statements, `r1` to `r<count>`. */
function manyStatements(count: number): TreeNode {
  return issueTree(Array.from({ length: count }, (_unused, at) => statement(`r${at + 1}`)));
}

/** The ids of the statements the body draws, in the order the document holds them. */
function drawnStatementIds(view: RenderResult): string[] {
  return [...view.container.querySelectorAll<HTMLElement>("[data-spec-statement]")].map(
    (row) => row.dataset.nodeId ?? ""
  );
}

/** Whether the body's tree still has chunks of statements to come (`ROWS_PENDING`). */
function rowsPending(view: RenderResult): boolean {
  return view.container.querySelector(ROWS_PENDING) !== null;
}

/** The id of the node whose row holds the focus, or an empty string where none does. */
function focusedNodeId(): string {
  return document.activeElement instanceof HTMLElement
    ? (document.activeElement.dataset.nodeId ?? "")
    : "";
}

/** Whether `ids` are the first statements of `manyStatements`, in order. */
function areTheFirstStatements(ids: readonly string[]): boolean {
  return ids.every((id, at) => id === `spec#b-r${at + 1}`);
}

// A view of hundreds of statements held the main thread for seconds in the commit that opened the
// page (dispatch://INFRA-6968's root R43): the body draws the statements that fill two screens
// in that commit, and the rest after it in chunks, each in a task of its own, below the
// statements already drawn (`useRowChunks`). The header counts every statement from the first
// drawing, and the heading line is handed every statement's words, drawn yet or not.
test("the first drawing holds the statements that fill two screens and marks the tree, and the rest arrive in later tasks below them until every statement is drawn", async () => {
  const total = 200;
  const { read, view } = drawBody(manyStatements(total));
  const chunks: number[] = [];
  const watch = new MutationObserver((records) => {
    let added = 0;
    for (const record of records) {
      for (const inserted of record.addedNodes) {
        if (inserted instanceof Element) {
          added += inserted.querySelectorAll("[data-spec-statement]").length;
          if (inserted.matches("[data-spec-statement]")) added += 1;
        }
      }
    }
    if (added > 0) chunks.push(added);
  });
  try {
    const first = [...view.container.querySelectorAll<HTMLElement>("[data-spec-statement]")];
    expect(
      first.length,
      "the first drawing drew a number of statements other than the two screens' worth"
    ).toBe(firstRowCount(window.innerHeight));
    expect(first.length, "the first drawing drew every statement").toBeLessThan(total);
    expect(
      areTheFirstStatements(first.map((row) => row.dataset.nodeId ?? "")),
      "the first drawing drew other statements than the first"
    ).toBe(true);
    expect(rowsPending(view), "the tree did not say statements were still to come").toBe(true);
    expect(
      headerOf(view).querySelector("[data-spec-count]")?.textContent,
      "the header did not count every statement in the first drawing"
    ).toBe(`${total} ${CONTENTS_MARK_WORDS.statements}`);
    expect(
      Object.keys(headingsOf(view)).length,
      "the heading line was not handed every statement"
    ).toBe(total);
    watch.observe(view.container, { childList: true, subtree: true });
    await waitFor(() => expect(drawnStatementIds(view).length).toBe(total));
    await waitFor(() => expect(rowsPending(view)).toBe(false));
    const all = [...view.container.querySelectorAll<HTMLElement>("[data-spec-statement]")];
    expect(
      areTheFirstStatements(all.map((row) => row.dataset.nodeId ?? "")),
      "the statements are not every one, in order"
    ).toBe(true);
    expect(
      first.every((row, at) => row === all[at]),
      "a chunk drew an element of an earlier statement anew"
    ).toBe(true);
    expect(
      chunks.length,
      "the rest of the statements arrived in the one task"
    ).toBeGreaterThanOrEqual(2);
    expect(
      Math.max(...chunks),
      "a chunk drew more statements than a short task"
    ).toBeLessThanOrEqual(CHUNK_ROWS);
    expect(
      chunks.reduce((sum, size) => sum + size, 0),
      "the chunks did not draw the rest of the statements"
    ).toBe(total - first.length);
  } finally {
    watch.disconnect();
    view.unmount();
    read.mockRestore();
  }
});

// A statement is a tall card - one of the views seed's is 12,000 words, several screens on its
// own - so eight of them already fill two screens, and the first drawing draws the few that reach
// the second screen's foot and not a whole chunk of them (`CHUNK_ROWS`) that the reader would
// scroll past. happy-dom lays nothing out, so the tree's box is given a height from the statements
// it holds.
test("the first drawing of tall statements draws the few that reach the second screen's foot, fewer than a chunk, and the rest arrive in chunks", async () => {
  const total = 200;
  // A statement at this height is one of eight that fill two screens.
  const height = Math.ceil((2 * window.innerHeight) / 8);
  const boxes = spyOn(HTMLElement.prototype, "getBoundingClientRect").mockImplementation(function (
    this: HTMLElement
  ) {
    return this.getAttribute("role") === "tree"
      ? new DOMRect(0, 0, 800, this.querySelectorAll("[data-spec-statement]").length * height)
      : new DOMRect();
  });
  const { read, view } = drawBody(manyStatements(total));
  try {
    const first = drawnStatementIds(view).length;
    expect(first, "the first drawing drew a chunk of statements or more").toBeLessThan(CHUNK_ROWS);
    expect(
      first * height,
      "the first drawing ended short of the second screen's foot"
    ).toBeGreaterThanOrEqual(2 * window.innerHeight);
    expect(rowsPending(view), "the tree did not say statements were still to come").toBe(true);
    await waitFor(() => expect(drawnStatementIds(view).length).toBe(total));
    await waitFor(() => expect(rowsPending(view)).toBe(false));
  } finally {
    view.unmount();
    read.mockRestore();
    boxes.mockRestore();
  }
});

// A chunk draws its own statements and no other: each statement's words are drawn once while the
// chunks arrive, not again at each chunk after it.
test("a chunk draws the words of the statements it adds and of no statement drawn before it", async () => {
  const total = 200;
  const drawn = spyOn(rowTexts, "RowText");
  const { read, view } = drawBody(manyStatements(total));
  try {
    await waitFor(() => expect(rowsPending(view)).toBe(false));
    expect(drawnStatementIds(view).length).toBe(total);
    expect(
      drawn.mock.calls.length,
      "the statements' words were drawn a number of times other than once each"
    ).toBe(total);
  } finally {
    view.unmount();
    read.mockRestore();
    drawn.mockRestore();
  }
});

// The statement an address names is drawn with every statement before it in the first drawing, so
// the landing finds its row, as it did when every statement was drawn at once, and focuses it;
// the statements after it still come in chunks.
test("an address naming a statement far down draws every statement up to it in the first drawing, and focuses it", async () => {
  const { read, view } = drawBody(manyStatements(300), [], { reveal: "spec#b-r250" });
  try {
    expect(
      drawnStatementIds(view).length,
      "the first drawing drew other statements than the ones up to the address's"
    ).toBe(250);
    expect(rowsPending(view), "the statements after the address's came at once").toBe(true);
    await waitFor(() => expect(focusedNodeId()).toBe("spec#b-r250"));
  } finally {
    view.unmount();
    read.mockRestore();
  }
});

// The Contents list asks the body for a statement (`request`): a statement not drawn yet is
// drawn, with every statement before it, in the render that brings the ask, and takes the focus.
test("a Contents request for a statement far down draws every statement up to it and focuses it", async () => {
  const { read, view } = drawBody(manyStatements(300), [], {
    request: { focusBranch: false, id: "spec#b-r250", seq: 1 },
  });
  try {
    expect(
      drawnStatementIds(view).length,
      "the first drawing drew other statements than the ones up to the request's"
    ).toBe(250);
    await waitFor(() => expect(focusedNodeId()).toBe("spec#b-r250"));
  } finally {
    view.unmount();
    read.mockRestore();
  }
});

// A key that goes to the last statement draws every statement at once, in the key, and focuses
// that statement: the last statement drawn so far is not the last of the view.
test("End draws every statement at once and focuses the last one", async () => {
  const user = userEvent.setup();
  const total = 300;
  const { read, view } = drawBody(manyStatements(total));
  try {
    act(() => rowOf(view, "spec#b-r1").focus());
    expect(
      drawnStatementIds(view).length,
      "every statement was drawn before the key: nothing came in chunks"
    ).toBeLessThan(total);
    await user.keyboard("{End}");
    expect(drawnStatementIds(view).length, "End did not draw every statement before it moved").toBe(
      total
    );
    expect(focusedNodeId(), "End did not focus the last statement").toBe(`spec#b-r${total}`);
    expect(rowsPending(view), "statements were still to come after End drew them all").toBe(false);
  } finally {
    view.unmount();
    read.mockRestore();
  }
});

// A key that steps to the statement after the last one drawn draws it first.
test("j on the last statement drawn so far moves to the statement after it", async () => {
  const user = userEvent.setup();
  const total = 300;
  const { read, view } = drawBody(manyStatements(total));
  try {
    const drawn = drawnStatementIds(view).length;
    expect(drawn, "every statement was drawn before the key").toBeLessThan(total);
    act(() => rowOf(view, `spec#b-r${drawn}`).focus());
    await user.keyboard("j");
    expect(focusedNodeId(), "j from the last statement drawn did not go to the one after it").toBe(
      `spec#b-r${drawn + 1}`
    );
  } finally {
    view.unmount();
    read.mockRestore();
  }
});

// A view drawn before its statements arrive - the page's reads answered with none, or a read that
// failed and then answered - has nothing to count when it opens; the statements that come
// afterwards are drawn in chunks as well, and not whole in the one task the read answered in.
test("statements that arrive after the body was drawn with none are drawn in chunks too", async () => {
  const total = 300;
  const { read, reread, view } = drawBody(issueTree([]));
  try {
    expect(drawnStatementIds(view).length).toBe(0);
    reread(manyStatements(total));
    expect(
      drawnStatementIds(view).length,
      "the statements that arrived were drawn in other than the two screens' worth"
    ).toBe(firstRowCount(window.innerHeight));
    expect(rowsPending(view), "the tree did not say statements were still to come").toBe(true);
    await waitFor(() => expect(drawnStatementIds(view).length).toBe(total));
    await waitFor(() => expect(rowsPending(view)).toBe(false));
  } finally {
    view.unmount();
    read.mockRestore();
  }
});
