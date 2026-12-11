import { beforeAll, describe, expect, spyOn, test } from "bun:test";
import { readFileSync } from "node:fs";
import { join } from "node:path";
import { QueryClient, QueryClientProvider, useQueries, useQuery } from "@tanstack/react-query";
import { type RenderResult, render, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import type { ReactNode } from "react";
import { MemoryRouter } from "react-router-dom";

import { api } from "../../../api/client";
import {
  artifactBlocksQuery,
  issueAsksQuery,
  issueCoverageQuery,
  issueResultsQuery,
} from "../../../api/queries";
import type { Actor, Decision, IssueDetails } from "../../../api/types";
import { KEY, type MadeDecision } from "../../decision-card/decision-fixture";
import { issueDecisionsQuery } from "../../doc/spec-marks";
import { MarginProvider } from "../../margin/margin-context";
import { warmMarkdownRenderer } from "../../refs/markdown-engine";
import { ReferenceNamesProvider, usePublishReferenceNames } from "../../refs/reference-names";
import { KeymapProvider } from "../../shell/KeymapProvider";
import { useKeymapScope } from "../../shell/keymap";
import { issueTree, READER } from "../decisions-filter/decisions-fixtures";
import { DocumentStages } from "../document-stage";
import { FocusedNodeProvider } from "../focused-node";
import type { TreeNode } from "../issue-tree";
import { shortDay } from "../node-time";
import { OutlineRequestProvider } from "../outline-request";
import { EMPTY_STATE_LINES, NODE_STATE_WORDS, SPEC_WORDS, STATE_LINES } from "../page-words";
import { presetView } from "../presets";
import { lineNamesOf, publishedNames } from "../projection-fixture";
import { SpecFilterBody } from "../spec-filter/SpecFilterBody";
import { specDecidedBy } from "../spec-filter/spec-decided-by";
import {
  coverageRead,
  decision,
  decisionNode,
  decisionsRead,
  issueDetails,
  shaped,
  statement,
  statementRef,
} from "../spec-filter/spec-fixtures";
import { projectSpecItems, specFailedRead } from "../spec-filter/spec-items";
import { treeContext } from "../target-naming";
import { nodeRowSelectorOf } from "../tree-focus";
import { nodesInOrder } from "../tree-keys";
import { NO_FAILED_READS } from "../tree-read-state";
import { treeDocumentIds } from "../useIssueTree";
import { check, checkNode } from "../verification-filter/verification-fixtures";
import { neutralKindMark } from "./node-marks";
import {
  type CanonicalTreeRead,
  decodeOutlineResponse,
  failedOutlineRead,
  type OutlineNode,
  type OutlineTuple,
  type OutlineView,
  projectOutline,
} from "./outline-source";

/**
 * Spec: each statement one item with the decision that shaped it (R4.1-4.4), criteria
 * drawn and counted with the statements and kept distinct from requirements (R15.3-4), a
 * person's decision before an agent's and "Replaced" alone (R19.11), and one failed-read line
 * (R19.25).
 *
 * The first part reads the canonical model (`spec-items.ts`) over a real captured answer of the
 * tree read (`fixtures/tree-read`, C-28's store-seeded `shaped` tuple), with controlled nodes and
 * tuples added where a case needs a shape the catalog holds no capture of; each controlled node is
 * a domain object, not a server response. The second part draws the page's Spec body
 * (`SpecFilterBody.tsx`) over the tree the page builds, as its reader reads it.
 */

const FIXTURES = join(import.meta.dir, "fixtures/tree-read");
/** C-28: Spec's answer, with a decision whose `shaped` tuple names a requirement. */
const SPEC = "answers/ru2-tree/0065-head.http";
/** Decisions' captured answer with a restating decision and the question it restates. */
const RESTATING = "answers/legacy-supplement/0018-restating-0.http";

/** A captured answer, decoded as the page decodes it, with the view its request asked for. */
function read(path: string): CanonicalTreeRead {
  const http = readFileSync(join(FIXTURES, path), "utf8");
  const separator = /\r?\n\r?\n/.exec(http);
  if (separator === null) throw new Error(`no body in ${path}`);
  const request = readFileSync(join(FIXTURES, path.replace(/\.http$/, ".request.http")), "utf8");
  const url = new URL(/^GET (\S+)/.exec(request)?.[1] ?? "/", "https://dispatch.example");
  const view = url.searchParams.get("view");
  const status = Number(/^HTTP\/1\.1 (\d+)/.exec(http)?.[1]);
  const decoded = decodeOutlineResponse(
    JSON.parse(http.slice(separator.index + separator[0].length)),
    { retry: () => {}, ...(view === null ? {} : { view: view as OutlineView }) },
    status
  );
  if (decoded.kind !== "loaded") throw new Error(`${path}: ${decoded.message}`);
  return decoded.read;
}

/** A controlled block under the issue: a domain object, not a server response. */
function block(
  id: string,
  supertag: string,
  text: string,
  fields: Partial<OutlineNode> = {}
): OutlineNode {
  return {
    attributes: {},
    author: [{ id: "alice", kind: "user" }],
    id,
    kind: "block",
    made_at: null,
    parent: { id: "NVIEWS-1", kind: "issue" },
    rank: null,
    role: "query",
    state: "live",
    supertag,
    text,
    visibility: "project",
    ...fields,
  };
}

/** A controlled tuple of `kind` from `from` to `to`. */
function tuple(kind: string, from: string, to: string, toKind = "block"): OutlineTuple {
  return { from: { id: from, kind: "block" }, kind, to: { id: to, kind: toKind } };
}

/** The captured Spec answer with `nodes` and `tuples` added after its own. */
function specWith(
  nodes: readonly OutlineNode[] = [],
  tuples: readonly OutlineTuple[] = []
): CanonicalTreeRead {
  const page = read(SPEC);
  return { ...page, nodes: [...page.nodes, ...nodes], tuples: [...page.tuples, ...tuples] };
}

const R1 = "NVIEWS-1/spec#r1";
const R2 = "NVIEWS-1/spec#r2";
const UNSERVED = "NVIEWS-1/spec#unserved";
const D1 = "NVIEWS-1/spec#d1";
const CRITERION = "NVIEWS-1/spec#c1";

describe("Spec's items over the canonical answer", () => {
  test("CR-03: each requirement and each criterion is one item, counted together, each with its own neutral kind mark", () => {
    const criterion = block(CRITERION, "criterion", "A criterion the spec holds.");
    const source = projectOutline([specWith([criterion])], "spec");
    const model = projectSpecItems(source);
    // Requirements and the criterion in the read's order; the memo, the callout, the constraint
    // and the decision are no items.
    expect(model.items.map((item) => [item.nodeId, item.kind])).toEqual([
      [R1, "requirement"],
      [R2, "requirement"],
      [UNSERVED, "requirement"],
      [CRITERION, "criterion"],
    ]);
    expect(model.counts).toEqual({ criteria: 1, requirements: 3, total: 4 });
    const marks = Object.fromEntries(model.items.map((item) => [item.kind, item.kindMark]));
    expect(marks.requirement).toEqual(neutralKindMark("requirement"));
    expect(marks.criterion).toEqual(neutralKindMark("criterion"));
    // Distinct by word and shape, alike in their neutral ink (D9): never a colour of their own.
    expect(marks.criterion?.word).toBe("Criterion");
    expect(marks.criterion?.word).not.toMatch(/requirement/i);
    expect(marks.criterion?.glyph).not.toBe(marks.requirement?.glyph);
    expect(marks.criterion?.tone).toBe("neutral");
    expect(marks.criterion?.className).toBe(marks.requirement?.className ?? "");
  });

  test("R4.2: an item is the stored node of the one read, not a copy", () => {
    const source = projectOutline([read(SPEC)], "spec");
    for (const item of projectSpecItems(source).items) {
      expect(item.node).toBe(source.nodes.get(item.nodeId) as OutlineNode);
    }
  });

  test("SP-01, SP-03: a statement carries the decision whose tie names it, with its own words and its decider, apart from the statement's", () => {
    const item = projectSpecItems(projectOutline([read(SPEC)], "spec")).items.find(
      (one) => one.nodeId === R1
    );
    expect(item?.decisions).toHaveLength(1);
    const [made] = item?.decisions ?? [];
    expect(made).toMatchObject({
      by: { id: "alice", kind: "user" },
      kind: "decision",
      line: "Keep the original sources.",
      maker: "person",
      nodeId: D1,
      replaced: false,
    });
    expect(item?.node.text).not.toContain(made?.line ?? "");
  });

  test("SP-04: a statement no tie names has no decision, and a tie to a node the read holds none of is no decision and no absence", () => {
    const source = projectOutline(
      [specWith([], [tuple("shaped", "NVIEWS-1/spec#d-elsewhere", UNSERVED)])],
      "spec"
    );
    const items = new Map(projectSpecItems(source).items.map((item) => [item.nodeId, item]));
    expect(items.get(R2)?.decisions).toEqual([]);
    expect(items.get(R2)?.unresolved).toEqual([]);
    expect(items.get(UNSERVED)?.decisions).toEqual([]);
    expect(items.get(UNSERVED)?.unresolved).toEqual(["NVIEWS-1/spec#d-elsewhere"]);
  });

  test("DN-08: a person's decision stands before an agent's, an agent's replaced decision draws none, and a person's replaced one stays, replaced", () => {
    const planner = [{ id: "tree-titled", kind: "session", origin: { session_title: "Planner" } }];
    // The decider's own node, as Decisions' captured answer carries one (`ru2-tree/0069-head`).
    const session = block("tree-titled", "session", "", {
      author: planner,
      kind: "session",
      parent: null,
      role: "context",
    });
    const agent = block("NVIEWS-1/spec#d-agent", "decision", "Maple agent decision words.", {
      author: planner,
      role: "context",
    });
    const gone = block("NVIEWS-1/spec#d-gone", "decision", "An agent's replaced decision.", {
      attributes: { replaced: "true" },
      author: planner,
      role: "context",
    });
    const person = block("NVIEWS-1/spec#d-person", "decision", "Tamarack person's decision.", {
      attributes: { replaced: "true" },
      role: "context",
    });
    const source = projectOutline(
      [
        specWith(
          [session, agent, gone, person],
          [
            // The agent's tie comes first in the read; the person's decision still leads.
            tuple("shaped", agent.id, R2),
            tuple("shaped", gone.id, R2),
            tuple("shaped", person.id, R2),
            tuple("decided_by", agent.id, session.id, "session"),
            tuple("decided_by", gone.id, session.id, "session"),
            tuple("decided_by", person.id, "alice", "person"),
          ]
        ),
      ],
      "spec"
    );
    const item = projectSpecItems(source).items.find((one) => one.nodeId === R2);
    expect(item?.decisions.map((one) => [one.nodeId, one.maker, one.replaced])).toEqual([
      [person.id, "person", true],
      [agent.id, "agent", false],
    ]);
    expect(item?.decisions[0]?.by).toEqual({ id: "alice", kind: "user" });
    expect(item?.decisions[1]?.by).toEqual({
      id: "tree-titled",
      kind: "session",
      origin: { session_title: "Planner" },
    });
  });

  test("R19.4: a decision that restates a person's answer has no Spec line; the answered question it restates does", () => {
    const page = read(RESTATING);
    const ask = "9fb73315-7266-464d-a09f-1940fc4dbd2b";
    const restating = "WIRE-1/restating-md#restated";
    const statementNode = block("WIRE-1/spec#r-kept", "requirement", "Keep the source.", {
      parent: { id: "WIRE-1", kind: "issue" },
    });
    const asked = { id: ask, kind: "ask" };
    const source = projectOutline(
      [
        {
          ...page,
          nodes: [...page.nodes, statementNode],
          tuples: [
            ...page.tuples,
            { from: asked, kind: "shaped", to: { id: statementNode.id, kind: "block" } },
            tuple("shaped", restating, statementNode.id),
          ],
        },
      ],
      "decisions"
    );
    expect(source.restated.get(restating)).toBe(ask);
    const item = projectSpecItems(source).items.find((one) => one.nodeId === statementNode.id);
    expect(item?.decisions.map((one) => [one.nodeId, one.kind, one.maker, one.line])).toEqual([
      [ask, "ask", "person", "Keep it whole."],
    ]);
  });

  test("NS-17: an item's and a decision's marks come from the read's state and visibility, as words, never tokens", () => {
    const proposed = block(CRITERION, "criterion", "A proposed criterion.", {
      state: "proposed",
      visibility: "author",
    });
    const overtaken = block("NVIEWS-1/spec#d-old", "decision", "An overtaken decision.", {
      role: "context",
      state: "overtaken",
    });
    const source = projectOutline(
      [specWith([proposed, overtaken], [tuple("shaped", overtaken.id, CRITERION)])],
      "spec"
    );
    const item = projectSpecItems(source).items.find((one) => one.nodeId === CRITERION);
    expect(item?.marks.map((mark) => mark.word)).toEqual(["Proposed", "Only you"]);
    expect(item?.decisions[0]?.marks.map((mark) => mark.word)).toEqual(["Overtaken"]);
    const plain = projectSpecItems(projectOutline([read(SPEC)], "spec")).items;
    expect(plain.every((one) => one.marks.length === 0)).toBe(true);
  });

  test("DN-15: a failed Spec read is one line, 'Could not load the statements.', with that read's own Retry", () => {
    let asked = 0;
    const retry = () => {
      asked += 1;
    };
    const failure = failedOutlineRead(
      { issue: "NVIEWS-1", retry, view: "spec" },
      {
        code: "OUTLINE_READ_FAILED",
        error: "Could not load this issue's decisions.",
      }
    );
    const line = specFailedRead(failure);
    expect(line?.message).toBe(STATE_LINES.statements_unreadable);
    expect(line?.key).toBe(failure.key);
    line?.retry();
    expect(asked).toBe(1);
    expect(specFailedRead(undefined)).toBeUndefined();
  });
});

/** The page's own `issue` scope, which every one of the outline's keys is registered in. */
function IssueScope(): ReactNode {
  useKeymapScope("issue");
  return null;
}

/** What the page publishes of its one batched read, published to the store as the page does. */
function Named({ children }: { children: ReactNode }): ReactNode {
  usePublishReferenceNames(PUBLISHED);
  return children;
}

const PUBLISHED = publishedNames(new Map());

/** The reads the page's tree fills (`useIssueTree.ts`), each by an observer that fetches as the
 *  tree's own do: the body only watches them. */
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

/** The page's Spec body over `tree`, with `made` as the decisions read, each read standing as
 *  `states` says (answered unless named), as the Spec view's slot draws it. */
function drawSpec(
  tree: TreeNode,
  made: readonly Decision[] = [],
  states: {
    readonly asks?: ReadState;
    readonly blocks?: ReadState;
    readonly coverage?: ReadState;
    readonly decisions?: ReadState;
  } = {}
) {
  const issue = issueDetails();
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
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
  settle(states.decisions ?? "answered", spies.decisions, () => {
    client.setQueryData(issueDecisionsQuery(KEY, true).queryKey, decisionsRead(made));
    spies.decisions.mockResolvedValue(decisionsRead(made));
  });
  const results = { checks: [], issue: KEY, verification_artifact_id: "" };
  client.setQueryData(issueResultsQuery(KEY).queryKey, results);
  spies.results.mockResolvedValue(results);
  settle(states.coverage ?? "answered", spies.coverage, () => {
    client.setQueryData(issueCoverageQuery(KEY).queryKey, coverageRead([]));
    spies.coverage.mockResolvedValue(coverageRead([]));
  });
  settle(states.asks ?? "answered", spies.asks, () => {
    client.setQueryData(issueAsksQuery(KEY).queryKey, []);
    spies.asks.mockResolvedValue([]);
  });
  const blocks = states.blocks ?? "answered";
  for (const id of treeDocumentIds(issue)) {
    if (blocks === "answered") client.setQueryData(artifactBlocksQuery(id).queryKey, []);
  }
  settle(blocks, spies.blocks, () => spies.blocks.mockResolvedValue([]));
  const view = render(
    <QueryClientProvider client={client}>
      <ReferenceNamesProvider>
        <Named>
          <MemoryRouter>
            <KeymapProvider>
              <MarginProvider>
                <OutlineRequestProvider>
                  <FocusedNodeProvider>
                    <IssueScope />
                    <TreeReads issue={issue} />
                    <DocumentStages>
                      <SpecFilterBody
                        context={new Set()}
                        counts={undefined}
                        emptyLine={EMPTY_STATE_LINES.spec}
                        holdsEscape={false}
                        issue={issue}
                        namesLine={NO_FAILED_READS}
                        onEditing={() => {}}
                        published={PUBLISHED}
                        reader={READER}
                        readsSettled
                        root={tree}
                        view={presetView(tree, "spec", "").root}
                      />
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
  return {
    read: spies,
    done: () => {
      view.unmount();
      for (const spy of Object.values(spies)) spy.mockRestore();
    },
    view,
  };
}

function rowOf(view: RenderResult, id: string): HTMLElement {
  const row = view.container.querySelector<HTMLElement>(nodeRowSelectorOf(id));
  if (row === null) throw new Error(`the body draws no row for ${id}`);
  return row;
}

/** The words of every failed-read line the body draws, in its order. */
function failedLines(view: RenderResult): string[] {
  return [...view.container.querySelectorAll("[data-failed-read]")].map(
    (element) => element.textContent ?? ""
  );
}

/** An agent the tree names as a decision's author, as the decisions read's decider gives it. */
const PLANNER: Actor = {
  id: "session-planner",
  kind: "session",
  origin: { session_title: "Legion planner · ACME-1" },
};

/** Another person, who decided in a `decision` block of their own. */
const BOB: Actor = { id: "bob", kind: "user" };

/** A person's own `decision` block: its node, authored by its decider, and its entry, a block
 *  (`kind: "agent"`, the node's shape) whose `decided_by` names the person. */
function personBlock(
  block: string,
  words: string,
  links: Decision["links"],
  fields: Partial<MadeDecision> = {}
): { entry: MadeDecision; node: TreeNode } {
  return {
    entry: {
      ...decision({ block_id: block, kind: "agent", links, text: words }),
      decided_by: { id: BOB.id, kind: "person" },
      ...fields,
    },
    node: decisionNode(block, { author: BOB, text: words }),
  };
}

beforeAll(async () => {
  await warmMarkdownRenderer();
});

describe("the Spec body", () => {
  test("SP-01, SP-03: a statement is one item: its words, its kind's neutral mark, then the decision that shaped it and its author, apart from its words", () => {
    const tree = issueTree([statement("r1"), decisionNode("d1", { author: PLANNER })]);
    const { done, view } = drawSpec(tree, [
      decision({ block_id: "d1", kind: "agent", links: [shaped(statementRef("r1"))] }),
    ]);
    try {
      const row = rowOf(view, "spec#b-r1");
      const words = row.querySelector("[data-node-words]");
      expect(words?.textContent).toContain("The page draws r1.");
      expect(words?.textContent).not.toContain("The decision d1.");
      expect(words?.querySelector("[data-spec-author]")).toBeNull();
      const kind = row.querySelector("[data-node-kind]");
      expect(kind?.textContent).toBe(neutralKindMark("requirement").word);
      expect(kind?.querySelector('svg[data-glyph="requirement"]')).not.toBeNull();
      expect(kind?.className).toContain(neutralKindMark("requirement").className);
      expect(row.getAttribute("data-spec-kind")).toBe("requirement");
      const because = row.querySelector("[data-spec-because]");
      expect(because?.textContent).toBe(
        `${SPEC_WORDS.because} “The decision d1.” — planner · ${shortDay("2026-11-13T07:00:00Z")}`
      );
      expect(because?.querySelector("[data-spec-author]")?.textContent).toBe("planner");
      const link = because?.querySelector("a[data-spec-because-link]");
      expect(link?.getAttribute("href") ?? "").not.toBe("");
      // The words, the kind and then the decision's line, in that order inside the one item.
      const order = [words, kind, because].map((part) =>
        [...row.querySelectorAll("*")].indexOf(part as Element)
      );
      expect(order).toEqual([...order].sort((a, b) => a - b));
    } finally {
      done();
    }
  });

  test("R4.2: the statement Spec draws is the node Verification's view holds, from the one tree", () => {
    const served = check({ block_id: "c1" });
    const tree = issueTree([statement("r1", { children: [checkNode(served)] })]);
    const { done, view } = drawSpec(tree);
    try {
      const drawn = rowOf(view, "spec#b-r1").getAttribute("data-node-id");
      const verification = nodesInOrder(presetView(tree, "verification", "").root);
      const held = verification.find((one) => one.id === drawn);
      expect(held?.id).toBe("spec#b-r1");
      expect(held?.text).toBe(nodesInOrder(tree).find((one) => one.id === drawn)?.text);
    } finally {
      done();
    }
  });

  test("SP-04: a statement no decision shaped says so in its own item, and makes up no decision", () => {
    const { done, view } = drawSpec(issueTree([statement("r1")]));
    try {
      const row = rowOf(view, "spec#b-r1");
      expect(row.querySelector("[data-spec-unshaped]")?.textContent).toBe(
        EMPTY_STATE_LINES.spec_no_decision_one
      );
      expect(row.textContent).toMatch(/No (?:recorded |shaping )?decision/i);
      const made = row.querySelectorAll(
        "[data-decision-card], [data-spec-because], [data-spec-unshaped] a"
      );
      expect(made).toHaveLength(0);
    } finally {
      done();
    }
  });

  test("SP-04: the item says no decision shaped it only once what shaped it is read", async () => {
    for (const states of [
      { decisions: "out" },
      { asks: "out" },
      { decisions: "failed" },
    ] as const) {
      const { done, view } = drawSpec(issueTree([statement("r1")]), [], states);
      try {
        if (Object.values(states).includes("failed")) {
          await waitFor(() => expect(failedLines(view)).toHaveLength(1));
        }
        expect(
          rowOf(view, "spec#b-r1").querySelector("[data-spec-unshaped]"),
          `the item says no decision shaped it while ${JSON.stringify(states)}`
        ).toBeNull();
      } finally {
        done();
      }
    }
  });

  test("DN-08: a person's decision stands before an agent's in the column and on the item's line", () => {
    const person = personBlock("d2", "Tamarack person's whole decision.", [
      shaped(statementRef("r1")),
    ]);
    const agent = decisionNode("d1", { author: PLANNER, text: "Maple agent decision words." });
    const tree = issueTree([statement("r1"), agent, person.node]);
    // The agent's entry comes first in the decisions read.
    const { done, view } = drawSpec(tree, [
      decision({
        block_id: "d1",
        kind: "agent",
        links: [shaped(statementRef("r1"))],
        text: "Maple agent decision words.",
      }),
      person.entry,
    ]);
    try {
      const cells = [...view.container.querySelectorAll<HTMLElement>("[data-spec-cell]")];
      expect(cells).toHaveLength(1);
      expect(cells[0]?.getAttribute("data-node-id")).toBe("spec#b-d2");
      expect(cells[0]?.getAttribute("data-said")).toBe("person");
      expect(cells[0]?.querySelector("[data-spec-said]")?.textContent).toBe(SPEC_WORDS.said_person);
      const line = rowOf(view, "spec#b-r1").querySelector("[data-spec-because]")?.textContent ?? "";
      const personAt = line.indexOf("Tamarack person's whole decision.");
      const agentAt = line.indexOf("Maple agent decision words.");
      expect(personAt).toBeGreaterThanOrEqual(0);
      expect(agentAt).toBeGreaterThan(personAt);
      expect(line).toContain(SPEC_WORDS.informed_by);
    } finally {
      done();
    }
  });

  test("DN-08: the model orders a person's decision before an agent's, whatever the read's order", () => {
    const tree = issueTree([statement("r1"), decisionNode("d1"), decisionNode("d2")]);
    const { nodeIdOf } = treeContext({ issue: issueDetails() });
    const person = personBlock("d2", "The person's decision.", [shaped(statementRef("r1"))]);
    const { groups } = specDecidedBy({
      asksHeld: true,
      checks: [],
      decisions: decisionsRead([
        decision({ block_id: "d1", kind: "agent", links: [shaped(statementRef("r1"))] }),
        person.entry,
      ]),
      lineNames: lineNamesOf(KEY),
      nodeIdOf,
      reader: READER,
      root: tree,
      view: presetView(tree, "spec", "").root,
    });
    const run = groups[0]?.runs[0];
    expect([run?.decision?.id, run?.decision?.maker]).toEqual(["spec#b-d2", "person"]);
    expect(run?.statements[0]?.alsoShapedBy.map((one) => [one.id, one.maker])).toEqual([
      ["spec#b-d1", "agent"],
    ]);
    expect(run?.statements[0]?.kind).toBe("requirement");
  });

  test("R19.11: a person's replaced decision carries 'Replaced' alone, and an agent's replaced decision draws no line", () => {
    const person = personBlock(
      "d2",
      "Tamarack person's whole decision.",
      [shaped(statementRef("r1"))],
      { replaced: true, waiting_review: true }
    );
    const tree = issueTree([
      statement("r1"),
      statement("r2"),
      decisionNode("d1", { author: PLANNER, state: "replaced" }),
      { ...person.node, state: "waiting_review" as const, waiting: true },
    ]);
    const { done, view } = drawSpec(tree, [
      person.entry,
      decision({
        block_id: "d1",
        kind: "agent",
        links: [shaped(statementRef("r2"))],
        replaced: true,
      }),
    ]);
    try {
      const line = rowOf(view, "spec#b-r1").querySelector("[data-spec-because]");
      expect(line?.querySelector('[data-node-state="replaced"]')?.textContent).toBe(
        NODE_STATE_WORDS.decision.replaced
      );
      const cell = view.container.querySelector('[data-spec-cell][data-node-id="spec#b-d2"]');
      for (const drawn of [line, cell]) {
        expect(drawn?.textContent).toContain(NODE_STATE_WORDS.decision.replaced);
        expect(drawn?.textContent).not.toMatch(
          /Waiting for review|Kept by|Changed by|Change requested|Replaced by/
        );
        expect(drawn?.querySelectorAll("[data-node-state]")).toHaveLength(1);
      }
      // The agent's replaced decision stands on no statement: r2 says no decision shaped it.
      const other = rowOf(view, "spec#b-r2");
      expect(other.querySelector("[data-spec-because]")).toBeNull();
      expect(other.querySelector("[data-spec-unshaped]")).not.toBeNull();
    } finally {
      done();
    }
  });

  test("DN-15: failed reads of the statements and of what shaped them draw one line, 'Could not load the statements.', with one Retry for them all", async () => {
    const user = userEvent.setup();
    const { done, read, view } = drawSpec(issueTree([statement("r1")]), [], {
      asks: "failed",
      blocks: "failed",
      decisions: "failed",
    });
    try {
      await waitFor(() => expect(failedLines(view)).toHaveLength(1));
      const line = view.container.querySelector<HTMLElement>("[data-failed-read]");
      if (line === null) throw new Error("the body draws no failed-read line");
      expect(within(line).getByRole("alert").textContent).toBe(STATE_LINES.statements_unreadable);
      expect(view.container.textContent?.split(STATE_LINES.statements_unreadable)).toHaveLength(2);
      expect(view.container.textContent).not.toMatch(/could not load.*decisions/i);
      expect(view.container.textContent).not.toContain(STATE_LINES.asks_unreadable);
      read.asks.mockResolvedValue([]);
      read.decisions.mockResolvedValue(decisionsRead([]));
      read.blocks.mockResolvedValue([]);
      const asked = read.decisions.mock.calls.length;
      await user.click(within(line).getByRole("button", { name: "Retry" }));
      await waitFor(() => expect(failedLines(view)).toEqual([]));
      expect(read.decisions.mock.calls.length).toBeGreaterThan(asked);
    } finally {
      done();
    }
  });

  test("DN-15: a failed decisions read alone draws the statements' one line, and no line of its own", async () => {
    const { done, view } = drawSpec(issueTree([statement("r1")]), [], { decisions: "failed" });
    try {
      await waitFor(() => expect(failedLines(view)).toHaveLength(1));
      expect(view.container.querySelector('[data-failed-read] [role="alert"]')?.textContent).toBe(
        STATE_LINES.statements_unreadable
      );
      expect(view.container.textContent).not.toContain(STATE_LINES.issue_decisions_unreadable);
    } finally {
      done();
    }
  });
});
