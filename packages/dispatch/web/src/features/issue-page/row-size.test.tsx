import { afterEach, beforeAll, expect, test } from "bun:test";
import { QueryClient, QueryClientProvider, useQuery } from "@tanstack/react-query";
import { cleanup, type RenderResult, render, waitFor } from "@testing-library/react";
import type { ReactNode } from "react";
import { MemoryRouter } from "react-router-dom";

import { displayTree } from "../../__tests__/display-trees";
import { issueAskThreadsQuery, issueCoverageQuery, issueResultsQuery } from "../../api/queries";
import type { DisplayTree, IssueChild } from "../../api/types";
import { issueDecisionsQuery } from "../doc/spec-marks";
import { MarginProvider } from "../margin/margin-context";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { ReferenceNamesProvider } from "../refs/reference-names";
import { KeymapProvider } from "../shell/KeymapProvider";
import { ChildrenSection } from "./children-section";
import { DecisionsFilterBody } from "./decisions-filter/DecisionsFilterBody";
import {
  AGENT,
  shaped as decisionShaped,
  decisionNode as decisionsNode,
  statement as decisionsStatement,
  issueDetails,
  issueTree,
  KEY,
  decision as madeDecision,
  decisionsRead as madeDecisionsRead,
  node,
  openAsk,
  READER,
  READER_ACTOR,
  SPEC_DOCUMENT,
  specRef,
} from "./decisions-filter/decisions-fixtures";
import { DocumentStages } from "./document-stage";
import { FocusedNodeProvider } from "./focused-node";
import { artifactsBySlug } from "./issue-artifacts";
import type { NodeChip, TreeNode } from "./issue-tree";
import { NoTooltips } from "./NoTooltips";
import { NO_FAILED_READS } from "./outline-reads";
import { OutlineRequestProvider } from "./outline-request";
import { EMPTY_STATE_LINES } from "./page-words";
import { PlanFilterBody } from "./plan-filter/PlanFilterBody";
import { presetView } from "./presets";
import { Publisher, publishedChips, publishedTree } from "./projection-fixture";
import { drawOutline, IssueScope } from "./slices-fixtures";
import { ViewStage } from "./slots/stage";
import { AppProviders } from "./slots/stage-fixtures";
import { SpecFilterBody } from "./spec-filter/SpecFilterBody";
import {
  coverageRead,
  shaped,
  decision as specDecision,
  decisionNode as specDecisionNode,
  decisionsRead as specDecisionsRead,
  issueDetails as specIssueDetails,
  statement as specStatement,
  statementRef,
} from "./spec-filter/spec-fixtures";
import { blockNodeId } from "./tree-drafts";
import { treeAnswer } from "./tree-read/tree-fixtures";
import { outlineQuery } from "./tree-read/tree-read";
import { VerificationFilterBody } from "./verification-filter/VerificationFilterBody";
import {
  check,
  checkNode,
  ISSUE_KEY,
  result,
  statementNode,
  node as verificationNode,
} from "./verification-filter/verification-fixtures";

/**
 * The smaller row: one row's fibers and elements, in each view, counted as the row design's census
 * counts them (`row-design.md`, section 1, "How it was counted"), against the base's counts.
 *
 * Each view is drawn from its own fixtures with one row of each kind it draws: the outline's
 * (Conversation's and Graph's, `TreeRows`) from the outline's (`slices-fixtures.tsx`'s
 * `drawOutline`), each filter's from its own, and the children's section's entry from the
 * section itself. For each row, the census walks React's current fiber tree from the root's
 * `FiberRoot.current`, down `child` and `sibling` only, keeping each fiber's own parent, since a
 * fiber's `return` can point at a stale alternate; finds the row's host fiber by its element; and
 * takes as the row's root the highest fiber above that host, below the next host element up,
 * whose parent holds no other child that draws anything. The row's fibers are that root's
 * subtree; its elements are every element under the row's own element, the painter's included.
 * A row inside a row (a check inside its statement's card in Verification) is cut out of the
 * outer row and counted as its own.
 *
 * `PINNED` pins each row's counts at the base, and what each part of the design takes from it
 * (`row-design.md`, section 2): the row now holds at most the base's fibers less what the parts
 * take, and exactly the base's elements less the indent guides' spans (P14).
 */

beforeAll(async () => {
  await warmMarkdownRenderer();
});

afterEach(() => {
  cleanup();
});

/** The fields of a fiber the census reads. */
interface Fiber {
  readonly child: Fiber | null;
  readonly sibling: Fiber | null;
  readonly stateNode: unknown;
  readonly tag: number;
  readonly type: unknown;
}

/** React's tags of a host element: an element, a hoistable, a singleton. */
const HOST = new Set([5, 26, 27]);

/** The tags a row's root is never climbed past: the root, a portal, and a host element. */
const STOP = new Set([3, 4, 5, 26, 27]);

/** The marks of a row, as the census reads them. */
const ROW = "[data-node-row], [data-child-entry]";

/** One row's counts, and its fibers by what each is, for a case that fails to say what it found. */
interface Counted {
  readonly elements: number;
  readonly fibers: number;
  readonly drawn: readonly string[];
}

/** What a fiber is, by its tag and its type: a component's name, an element's tag. */
function fiberName(fiber: Fiber): string {
  const type = fiber.type as {
    readonly _context?: { readonly displayName?: string };
    readonly displayName?: string;
    readonly name?: string;
    readonly render?: { readonly name?: string };
    readonly type?: { readonly name?: string };
  } | null;
  switch (fiber.tag) {
    case 0:
    case 15:
      return type?.displayName ?? type?.name ?? "anonymous";
    case 11:
      return `forwardRef(${type?.displayName ?? type?.render?.name ?? ""})`;
    case 14:
      return `memo(${type?.type?.name ?? ""})`;
    case 4:
      return "#portal";
    case 6:
      return "#text";
    case 7:
      return "#fragment";
    case 9:
    case 10:
      return `context(${type?._context?.displayName ?? type?.displayName ?? ""})`;
    default:
      return HOST.has(fiber.tag) && fiber.stateNode instanceof Element
        ? fiber.stateNode.localName
        : `tag ${fiber.tag}`;
  }
}

/** Counts each of `rows`, by the census's rule (`row-design.md`, section 1). */
function census(rows: readonly HTMLElement[]): Counted[] {
  const first = rows[0];
  if (first === undefined) return [];
  let container: Element | null = first;
  let containerKey: string | undefined;
  for (; container !== null; container = container.parentElement) {
    containerKey = Object.keys(container).find((key) => key.startsWith("__reactContainer$"));
    if (containerKey !== undefined) break;
  }
  if (container === null || containerKey === undefined) throw new Error("no React root");
  const hostRoot = Reflect.get(container, containerKey) as Fiber;
  // The root fiber's own node is React's `FiberRoot`, whose `current` is the tree on the page.
  const fiberRoot = hostRoot.stateNode as { readonly current: Fiber };
  const current = fiberRoot.current;
  // Every fiber of the current tree, in order, with its own parent.
  const fibers: Fiber[] = [];
  const parent: number[] = [];
  const byElement = new Map<Element, number>();
  const stack: [Fiber, number][] = [[current, -1]];
  for (let next = stack.pop(); next !== undefined; next = stack.pop()) {
    const [fiber, up] = next;
    const at = fibers.length;
    fibers.push(fiber);
    parent.push(up);
    if (HOST.has(fiber.tag) && fiber.stateNode instanceof Element)
      byElement.set(fiber.stateNode, at);
    const kids: Fiber[] = [];
    for (let kid = fiber.child; kid !== null; kid = kid.sibling) kids.push(kid);
    for (let k = kids.length - 1; k >= 0; k -= 1) stack.push([kids[k] as Fiber, at]);
  }
  const count = fibers.length;
  const size = new Array<number>(count).fill(1);
  const draws = new Array<boolean>(count).fill(false);
  const children: number[][] = Array.from({ length: count }, () => []);
  for (let at = 1; at < count; at += 1) children[parent[at] as number]?.push(at);
  for (let at = count - 1; at >= 0; at -= 1) {
    const tag = fibers[at]?.tag ?? -1;
    if (HOST.has(tag) || tag === 6) draws[at] = true;
    const up = parent[at] as number;
    if (up >= 0) {
      size[up] = (size[up] as number) + (size[at] as number);
      if (draws[at]) draws[up] = true;
    }
  }
  // Every row of the page, so a row inside another is cut out of it.
  const marked = [...first.ownerDocument.querySelectorAll<HTMLElement>(ROW)];
  const rootOf = (element: Element): number => {
    const host = byElement.get(element);
    if (host === undefined) throw new Error("a row's element holds no fiber");
    let at = host;
    for (;;) {
      const up = parent[at] as number;
      if (up < 0 || STOP.has(fibers[up]?.tag ?? -1)) break;
      if ((children[up] ?? []).some((kid) => kid !== at && draws[kid])) break;
      at = up;
    }
    return at;
  };
  const roots = new Set(marked.map(rootOf));
  return rows.map((row) => {
    const root = rootOf(row);
    const drawn: string[] = [];
    const end = root + (size[root] as number);
    for (let at = root; at < end; ) {
      if (at !== root && roots.has(at)) {
        at += size[at] as number;
        continue;
      }
      drawn.push(fiberName(fibers[at] as Fiber));
      at += 1;
    }
    let elements = 0;
    const walker = row.ownerDocument.createTreeWalker(row, NodeFilter.SHOW_ELEMENT, {
      acceptNode: (element) =>
        element !== row && element instanceof Element && element.matches(ROW)
          ? NodeFilter.FILTER_REJECT
          : NodeFilter.FILTER_ACCEPT,
    });
    for (let at: Node | null = walker.currentNode; at !== null; at = walker.nextNode()) {
      elements += 1;
    }
    return { drawn, elements, fibers: drawn.length };
  });
}

/** The reading the server sends of `markdown`, as a read answers it. */
function readingOf(markdown: string): DisplayTree {
  const tree = displayTree(markdown);
  if (tree === undefined) throw new Error("the engine read no tree");
  return tree;
}

/** A node with its words and the server's reading of them, as every read sends a row. */
function withWords<T extends TreeNode>(drawn: T): T {
  return { ...drawn, tree: readingOf(drawn.text) };
}

/** A comment's address of the issue, and a chip to it the batched read named. */
function commentChip(id: string, words: string): NodeChip {
  return {
    answered: true,
    gone: false,
    reading: { tree: readingOf(words) },
    ref: `dispatch://${KEY}/comment/${id}`,
  };
}

/** The rows drawn in `view`, each by the selector that finds it. */
async function rowsOf(
  view: RenderResult,
  kinds: Readonly<Record<string, string>>
): Promise<Record<string, HTMLElement>> {
  const found: Record<string, HTMLElement> = {};
  await waitFor(() => {
    for (const [kind, selector] of Object.entries(kinds)) {
      const row = view.container.querySelector<HTMLElement>(selector);
      if (row === null) throw new Error(`no ${kind} row was drawn (${selector})`);
      found[kind] = row;
    }
  });
  return found;
}

/** Each kind's counts, in the order `rows` holds them. */
function countsOf(rows: Readonly<Record<string, HTMLElement>>): Record<string, Counted> {
  const kinds = Object.keys(rows);
  const counted = census(kinds.map((kind) => rows[kind] as HTMLElement));
  return Object.fromEntries(kinds.map((kind, at) => [kind, counted[at] as Counted]));
}

/** The outline, as Conversation and Graph draw it (`TreeRows`), with one row of each kind. */
async function outlineCounts(): Promise<Record<string, Counted>> {
  const at = "2026-11-10T08:00:00Z";
  const root = issueTree([
    withWords(
      node({
        at,
        author: READER_ACTOR,
        // A reply under it, whose row hangs one level in, under one indent guide.
        children: [
          withWords(
            node({
              at,
              author: AGENT,
              id: "c-reply",
              reference: `dispatch://${KEY}/comment/c-reply`,
              text: "A reply, one level in.",
              type: "comment",
            })
          ),
        ],
        id: "c-person",
        reference: `dispatch://${KEY}/comment/c-person`,
        text: "A person's comment with **bold** words.",
        type: "comment",
      })
    ),
    withWords(
      node({
        at,
        author: AGENT,
        id: "c-agent",
        reference: `dispatch://${KEY}/comment/c-agent`,
        text: "An agent's comment, edited.",
        type: "comment",
      })
    ),
    withWords(
      openAsk("q-open", true, {
        options: [
          { label: "Yes", labelTree: readingOf("Yes") },
          { label: "No", labelTree: readingOf("No") },
        ],
        text: "Does the page draw it?",
      })
    ),
    withWords(
      node({
        at,
        author: AGENT,
        chips: [commentChip("c-person", "A person's comment with bold words.")],
        facts: [
          { draw: "word", name: "surface", value: "browser" },
          { draw: "command", name: "run", value: "bun test web/src" },
          { draw: "word", name: "when", value: "before merge" },
          { draw: "text", name: "negative_control", value: "Break the row and the run fails." },
        ],
        id: "verification-md#b-c-one",
        reference: `dispatch://${KEY}/artifact/verification-md#b-c-one`,
        state: "passed",
        text: "The page draws the row.",
        type: "check",
      })
    ),
    withWords(
      node({
        at,
        author: AGENT,
        counts: { checks: 1, planTasks: 0 },
        id: "spec#b-r1",
        reference: `dispatch://${KEY}/spec#b-r1`,
        statement: true,
        text: "The page draws r1.",
        type: "requirement",
      })
    ),
    withWords(
      node({
        at,
        author: AGENT,
        chips: [commentChip("c-agent", "An agent's comment, edited.")],
        id: "plan-md#b-t1",
        reference: `dispatch://${KEY}/artifact/plan-md#b-t1`,
        text: "Draw the rows.",
        type: "plan_task",
      })
    ),
    withWords(
      node({
        at,
        author: AGENT,
        id: "m-agent",
        reference: `dispatch://${KEY}/message/m-agent`,
        text: "A message of the issue.",
        type: "message",
      })
    ),
  ]);
  const { view } = drawOutline({ root });
  const row = (id: string) => `[role="tree"] [data-node-row][data-node-id="${id}"]`;
  return countsOf(
    await rowsOf(view, {
      ask: row("q-open"),
      check: row("verification-md#b-c-one"),
      comment: row("c-person"),
      "comment (agent)": row("c-agent"),
      "comment (reply)": row("c-reply"),
      message: row("m-agent"),
      statement: row("spec#b-r1"),
      task: row("plan-md#b-t1"),
    })
  );
}

/** The children's section, with one child that waits on another. */
async function childrenCounts(): Promise<Record<string, Counted>> {
  const child: IssueChild = {
    active_at: "2026-11-05T12:00:00Z",
    external_links: null,
    key: "CORE-2",
    needs: ["CORE-3"],
    status: "todo",
    subtree_done: 0,
    subtree_total: 1,
    title: "The child CORE-2",
  };
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  client.setQueryData(["whoami"], { kind: "user", login: READER });
  const view = render(
    <MemoryRouter>
      <AppProviders client={client}>
        <ChildrenSection
          issue={{ ...issueDetails(), children: [child] }}
          route={{ key: KEY, kind: "conversation" }}
        />
      </AppProviders>
    </MemoryRouter>
  );
  return countsOf(await rowsOf(view, { entry: '[data-child-entry="CORE-2"]' }));
}

/** The reads the page's tree fills, which the Spec body only watches. */
function SpecTreeReads(): ReactNode {
  useQuery(issueCoverageQuery(KEY));
  useQuery(issueDecisionsQuery(KEY, true));
  useQuery(issueResultsQuery(KEY));
  useQuery(issueAskThreadsQuery(KEY));
  useQuery(outlineQuery(KEY, "conversation"));
  return null;
}

/** The Spec view, with one statement a decision shaped. */
async function specCounts(): Promise<Record<string, Counted>> {
  const issue = specIssueDetails();
  const made = specDecision({
    changed_at: "2026-11-14T12:00:00Z",
    block_id: "d1",
    heading: "Draw the rows whole.",
    kind: "agent",
    links: [shaped(statementRef("r1"))],
    text: "Draw the rows whole.",
  });
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
  });
  client.setQueryData(["decisions", KEY], specDecisionsRead([made]));
  client.setQueryData(issueResultsQuery(KEY).queryKey, {
    checks: [],
    issue: KEY,
    verification_artifact_id: "",
  });
  client.setQueryData(issueCoverageQuery(KEY).queryKey, coverageRead(["r1"]));
  client.setQueryData(issueAskThreadsQuery(KEY).queryKey, []);
  client.setQueryData(outlineQuery(KEY, "conversation").queryKey, treeAnswer([]));
  const tree = issueTree([
    withWords(specStatement("r1", { chips: [commentChip("c-person", "A person's comment.")] })),
    withWords(specDecisionNode("d1", { text: "Draw the rows whole." })),
  ]);
  const shown = presetView(tree, "spec", "", new Set()).root;
  const published = publishedTree(tree);
  const view = render(
    <QueryClientProvider client={client}>
      <ReferenceNamesProvider>
        <Publisher published={published} />
        <MemoryRouter>
          <KeymapProvider>
            <MarginProvider>
              <OutlineRequestProvider>
                <FocusedNodeProvider>
                  <IssueScope />
                  <SpecTreeReads />
                  <DocumentStages>
                    <SpecFilterBody
                      context={new Set()}
                      counts={undefined}
                      emptyLine={EMPTY_STATE_LINES.spec}
                      holdsEscape={false}
                      issue={issue}
                      namesLine={NO_FAILED_READS}
                      onEditing={() => {}}
                      published={published}
                      reader={READER}
                      readsSettled
                      root={tree}
                      view={shown}
                    />
                  </DocumentStages>
                </FocusedNodeProvider>
              </OutlineRequestProvider>
            </MarginProvider>
          </KeymapProvider>
        </MemoryRouter>
      </ReferenceNamesProvider>
    </QueryClientProvider>
  );
  return countsOf(
    await rowsOf(view, { statement: '[data-spec-statement][data-node-id="spec#b-r1"]' })
  );
}

/** The Verification view, with one statement and the check that serves it. */
async function verificationCounts(): Promise<Record<string, Counted>> {
  const passing = check({
    block_id: "c-one",
    pass_stands: { answer: "yes" },
    results: [result({ check_block_id: "c-one", id: "result-c-one" })],
  });
  // Its result with the reading of what it observed, as the results read sends one.
  const checked = checkNode(passing);
  const served = withWords({ ...checked, children: checked.children.map(withWords) });
  const statement = withWords(statementNode("r1", "The page draws r1.", [served]));
  const issue = verificationNode({
    children: [statement],
    id: ISSUE_KEY,
    text: "An issue",
    type: "issue",
  });
  const shown = presetView(issue, "verification", "", new Set());
  const published = publishedTree(issue);
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
  });
  const view = render(
    <QueryClientProvider client={client}>
      <ReferenceNamesProvider>
        <MemoryRouter>
          <NoTooltips>
            <Publisher published={published} />
            <VerificationFilterBody
              checks={[passing]}
              context={shown.context}
              coverage={{
                gaps: [],
                has_plan: false,
                issue: ISSUE_KEY,
                requirements: [
                  {
                    block_id: "r1",
                    checks: 1,
                    gaps: [],
                    plan_tasks: 0,
                    ref: statement.reference ?? "",
                    text: statement.text,
                  },
                ],
                spec_artifact_id: "",
              }}
              namesLine={NO_FAILED_READS}
              published={published}
              reads={{ state: "answered" }}
              view={shown.root}
              whole={undefined}
            />
          </NoTooltips>
        </MemoryRouter>
      </ReferenceNamesProvider>
    </QueryClientProvider>
  );
  return countsOf(
    await rowsOf(view, {
      check: `[data-verification-check][data-node-id="${served.id}"]`,
      statement: `[data-verification-card][data-node-id="${statement.id}"]`,
    })
  );
}

/** The Plan view, with one step of another issue that serves a statement. */
async function planCounts(): Promise<Record<string, Counted>> {
  const PLAN = "plan-md";
  const serves = "The page draws r1.";
  const step = withWords(
    node({
      id: blockNodeId(PLAN, "t1"),
      issue: "CORE-9",
      parentLine: {
        id: "spec#b-r1",
        reference: `dispatch://${KEY}/spec#b-r1`,
        text: serves,
        tree: readingOf(serves),
        type: "requirement",
      },
      position: 0,
      reference: `dispatch://${KEY}/artifact/${PLAN}#b-t1`,
      text: "Draw the rows.",
      type: "plan_task",
    })
  );
  const root = node({ children: [step], held: 1, id: KEY, type: "issue" });
  // The statement the step serves, by the reading the page's batched read names it from.
  const published = publishedChips([
    { answered: true, gone: false, reading: { tree: readingOf(serves) }, ref: statementRef("r1") },
  ]);
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
  });
  const view = render(
    <ReferenceNamesProvider>
      <MemoryRouter>
        <QueryClientProvider client={client}>
          <KeymapProvider>
            <MarginProvider>
              <FocusedNodeProvider>
                <IssueScope />
                <Publisher published={published} />
                <ViewStage>
                  <PlanFilterBody
                    artifacts={new Map()}
                    context={new Set()}
                    emptyLine={EMPTY_STATE_LINES.plan}
                    focusReveal
                    holdsEscape={false}
                    isClosed={false}
                    namesLine={NO_FAILED_READS}
                    onEditing={() => {}}
                    plan={[step]}
                    published={published}
                    reads={{ state: "answered" }}
                    reveal={undefined}
                    root={root}
                    rootRow={false}
                  />
                </ViewStage>
              </FocusedNodeProvider>
            </MarginProvider>
          </KeymapProvider>
        </QueryClientProvider>
      </MemoryRouter>
    </ReferenceNamesProvider>
  );
  return countsOf(await rowsOf(view, { task: `[data-plan-bar-row][data-node-id="${step.id}"]` }));
}

/** The Decisions view, with a question that waits on the reader and a decision for review. */
async function decisionsCounts(): Promise<Record<string, Counted>> {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
  });
  client.setQueryData(
    ["decisions", KEY],
    madeDecisionsRead([madeDecision("d1", { links: [decisionShaped(specRef("s1"))] })])
  );
  client.setQueryData(["asks", KEY, "thread"], []);
  client.setQueryData(["comments", KEY], []);
  client.setQueryData(["artifact", SPEC_DOCUMENT.id, "blocks"], []);
  client.setQueryData(issueCoverageQuery(KEY).queryKey, coverageRead([]));
  const issue = issueDetails();
  const root = issueTree([
    withWords(decisionsStatement("s1")),
    withWords(
      openAsk("q-open", true, {
        options: [
          { label: "Yes", labelTree: readingOf("Yes") },
          { label: "No", labelTree: readingOf("No") },
        ],
        text: "Does the page draw it?",
      })
    ),
    withWords(decisionsNode("d1", { at: "2026-11-10T08:00:00Z", author: AGENT })),
  ]);
  const published = publishedTree(root);
  const shown = presetView(root, "decisions", "", new Set()).root;
  const view = render(
    <MemoryRouter>
      <AppProviders client={client}>
        <Publisher published={published} />
        <IssueScope />
        <NoTooltips>
          <DecisionsFilterBody
            artifacts={artifactsBySlug(issue)}
            emptyLine={EMPTY_STATE_LINES.decisions}
            holdsEscape={false}
            isClosed={false}
            issue={issue}
            namesLine={NO_FAILED_READS}
            published={published}
            reader={READER}
            root={root}
            view={shown}
          />
        </NoTooltips>
      </AppProviders>
    </MemoryRouter>
  );
  return countsOf(
    await rowsOf(view, {
      ask: '[data-decisions-body] [data-node-row][data-node-id="q-open"]',
      decision: '[data-decisions-body] [data-node-row][data-node-id="spec#b-d1"]',
    })
  );
}

const VIEWS: Readonly<Record<string, () => Promise<Record<string, Counted>>>> = {
  children: childrenCounts,
  decisions: decisionsCounts,
  outline: outlineCounts,
  plan: planCounts,
  spec: specCounts,
  verification: verificationCounts,
};

/** The parts of the design this part builds (`row-design.md`, section 2). */
type Part = "P1" | "P2" | "P3" | "P4" | "P5" | "P6" | "P7" | "P8" | "P9" | "P10" | "P11" | "P14";

/** One row's counts at the base, and what the parts take from it. */
interface Pinned {
  /** The row's fibers and elements at the base, `40ad854b`, by this case's own census. */
  readonly base: { readonly elements: number; readonly fibers: number };
  /** The fibers each part takes from the row: P1 the text's `DrawnText`; P2 its `FollowReader`;
   *  P3 each reads host, `ReferenceHostIs` and its two providers; P4 the text's
   *  `TextAskCard.Provider`; P5 each painted body's `PaintedRowBody`; P6 each painted body's
   *  `RecordIssue.Provider`; P7 `EditedMark`; P8 an empty `NodeFacts`; P9 each fragment; P10
   *  each component with no hook; P11 each router `Link`; P14 `IndentGuides` and its spans. */
  readonly takes: Readonly<Partial<Record<Part, number>>>;
  /** The indent guides' spans (P14): the only elements a part takes. */
  readonly spans: number;
}

/** A comment's row and a message's in the outline, which draw the same parts at depth 0. */
const OUTLINE_TEXT: Pinned["takes"] = {
  P1: 1,
  P2: 1,
  P3: 3,
  P4: 1,
  P5: 1,
  P6: 1,
  P7: 1,
  P9: 2,
  P10: 3,
  P14: 1,
};

/** Each row's counts at the base and what each part takes from it, by view and kind. */
const PINNED: Readonly<Record<string, Readonly<Record<string, Pinned>>>> = {
  children: {
    entry: { base: { elements: 9, fibers: 18 }, spans: 0, takes: { P9: 2, P10: 2 } },
  },
  decisions: {
    ask: {
      base: { elements: 43, fibers: 72 },
      spans: 0,
      takes: { P1: 1, P2: 1, P3: 3, P4: 1, P5: 3, P6: 3, P7: 1, P9: 1, P10: 4, P11: 1 },
    },
    decision: {
      base: { elements: 39, fibers: 68 },
      spans: 0,
      takes: { P1: 1, P2: 1, P3: 6, P4: 1, P5: 1, P6: 1, P7: 1, P9: 2, P10: 4, P11: 1 },
    },
  },
  outline: {
    ask: {
      base: { elements: 42, fibers: 72 },
      spans: 0,
      takes: { P1: 1, P2: 1, P3: 3, P4: 1, P5: 3, P6: 3, P7: 1, P9: 2, P10: 6, P14: 1 },
    },
    check: {
      base: { elements: 51, fibers: 97 },
      spans: 0,
      takes: {
        P1: 1,
        P2: 1,
        P3: 6,
        P4: 1,
        P5: 1,
        P6: 1,
        P7: 1,
        P9: 7,
        P10: 15,
        P11: 2,
        P14: 1,
      },
    },
    comment: { base: { elements: 23, fibers: 41 }, spans: 0, takes: OUTLINE_TEXT },
    "comment (agent)": { base: { elements: 22, fibers: 41 }, spans: 0, takes: OUTLINE_TEXT },
    "comment (reply)": {
      base: { elements: 24, fibers: 44 },
      spans: 1,
      takes: { ...OUTLINE_TEXT, P14: 2 },
    },
    message: { base: { elements: 22, fibers: 41 }, spans: 0, takes: OUTLINE_TEXT },
    statement: {
      base: { elements: 33, fibers: 63 },
      spans: 0,
      takes: {
        P1: 1,
        P2: 1,
        P3: 3,
        P4: 1,
        P5: 1,
        P6: 1,
        P7: 1,
        P8: 1,
        P9: 4,
        P10: 5,
        P11: 1,
        P14: 1,
      },
    },
    task: {
      base: { elements: 29, fibers: 60 },
      spans: 0,
      takes: {
        P1: 1,
        P2: 1,
        P3: 6,
        P4: 1,
        P5: 1,
        P6: 1,
        P7: 1,
        P9: 5,
        P10: 6,
        P11: 1,
        P14: 1,
      },
    },
  },
  plan: {
    task: { base: { elements: 15, fibers: 27 }, spans: 0, takes: { P3: 3, P9: 3, P10: 1, P11: 2 } },
  },
  spec: {
    statement: {
      base: { elements: 30, fibers: 69 },
      spans: 0,
      takes: { P1: 1, P2: 1, P3: 6, P4: 1, P5: 1, P6: 1, P9: 8, P10: 9, P11: 3 },
    },
  },
  verification: {
    check: {
      base: { elements: 28, fibers: 55 },
      spans: 0,
      takes: { P1: 2, P2: 2, P3: 6, P4: 2, P5: 2, P6: 2, P9: 2, P10: 5 },
    },
    statement: {
      base: { elements: 12, fibers: 26 },
      spans: 0,
      takes: { P1: 1, P2: 1, P3: 3, P4: 1, P5: 1, P6: 1, P9: 1, P10: 2 },
    },
  },
};

for (const [name, counts] of Object.entries(VIEWS)) {
  test(`one row of each kind in ${name} holds at most the base's fibers less the parts`, async () => {
    const counted = await counts();
    const pinned = PINNED[name] ?? {};
    if (process.env.ROW_SIZE_PRINT !== undefined) {
      for (const [kind, one] of Object.entries(counted)) {
        console.log(
          `ROW-SIZE ${name} ${kind} fibers=${one.fibers} elements=${one.elements} :: ${one.drawn.join(" ")}`
        );
      }
    }
    expect(Object.keys(counted).sort()).toEqual(Object.keys(pinned).sort());
    // Each row past its bound, with what it found and its fibers, so a failure says what grew.
    const over: string[] = [];
    for (const [kind, one] of Object.entries(counted)) {
      const row = pinned[kind];
      if (row === undefined) continue;
      const taken = Object.values(row.takes).reduce((sum, fibers) => sum + fibers, 0);
      const fibers = row.base.fibers - taken;
      const elements = row.base.elements - row.spans;
      if (one.fibers > fibers || one.elements !== elements) {
        over.push(
          `${kind}: ${one.fibers} fibers (at most ${fibers}), ${one.elements} elements (${elements}) :: ${one.drawn.join(" ")}`
        );
      }
    }
    expect(over).toEqual([]);
  });
}
