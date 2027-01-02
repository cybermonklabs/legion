import { afterEach, beforeAll, expect, spyOn, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { ApiError, api } from "../../../api/client";
import { NO_NEAR_CARDS } from "../../../lib/near-cards";
import { NoTooltips } from "../../issue-page/NoTooltips";
import { warmMarkdownRenderer } from "../../refs/markdown-engine";
import { assembleTree } from "../assemble";
import type { ConversationNode } from "../conversation-wire";
import { DecidedProvider } from "../TreeDecided";
import { type RowHands, TreeRowItem } from "../TreeRow";
import { answered, IDS, KEY, treeNode } from "../tree-fixtures";
import { TREE_WORDS } from "../tree-words";
import { lensAddress, lensRead, PRE_MORTEM, readingOf, riskRead } from "./analysis-fixtures";
import { analysisRowId, withAnalyses } from "./analysis-nodes";

const WORDS = TREE_WORDS.analyses;
const POST_ADDRESS = `dispatch://${KEY}/comment/${IDS.post}`;
const CHECK_ADDRESS = `dispatch://check/${IDS.c1}`;
const OUTSIDE = "dispatch://lens/00000000-0000-4000-8000-000000009999";

const HANDS: RowHands = {
  act: () => undefined,
  closeMenu: () => undefined,
  draft: () => undefined,
  holdDatePicker: () => undefined,
  leave: () => undefined,
  menuAct: () => undefined,
  quote: () => undefined,
  show: () => undefined,
  stopAnswer: () => undefined,
};

beforeAll(async () => {
  await warmMarkdownRenderer();
});

let spied: { mockRestore(): void } | undefined;

afterEach(() => {
  spied?.mockRestore();
  spied = undefined;
});

function drawn(nodes: readonly ConversationNode[], id: string): HTMLElement {
  const tree = assembleTree(withAnalyses(nodes));
  const row = tree.rows.get(id);
  if (row === undefined) throw new Error(`the tree holds no row ${id}`);
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const view = render(
    <QueryClientProvider client={client}>
      <NoTooltips>
        <DecidedProvider value={{ hrefOf: (each) => `#row-${each}`, tree }}>
          <TreeRowItem
            answering={false}
            asked={false}
            depth={row.depth}
            draft=""
            editing={false}
            folded={false}
            hands={HANDS}
            here={undefined}
            issueKey={KEY}
            maySettle={false}
            mayWrite
            menuItems={[]}
            menuOpen={false}
            near={NO_NEAR_CARDS}
            note={undefined}
            parentNode={row.parent}
            pending={false}
            position={1}
            row={row}
            selected={false}
            serves={[]}
            siblings={1}
            tabStop
          />
        </DecidedProvider>
      </NoTooltips>
    </QueryClientProvider>
  );
  return view.container.querySelector<HTMLElement>("[role=treeitem]") ?? view.container;
}

function postWith(partial: Partial<ConversationNode>): ConversationNode[] {
  const requirement = treeNode({ id: IDS.r1, kind: "requirement", text: "Roll out by region." });
  const check = treeNode(
    { id: IDS.c1, kind: "check", text: "The canary's alert fires in a drill." },
    requirement
  );
  return [
    requirement,
    check,
    treeNode({ id: IDS.post, kind: "comment", text: "Ship the canary first.", ...partial }),
  ];
}

const words = (row: HTMLElement) => row.querySelector("[data-tree-words]")?.textContent ?? "";
const field = (row: HTMLElement, name: string) =>
  row.querySelector<HTMLElement>(`[data-tree-field="${name}"]`);

test("a lens row shows its kind's words whole, then its verdict, under the label lens", async () => {
  const row = drawn(
    postWith({ lenses: [lensRead(1, POST_ADDRESS)] }),
    analysisRowId("lens", lensAddress(1))
  );
  await waitFor(() => expect(words(row)).toBe(`${PRE_MORTEM.words}Verdict 1.`));
  expect(row.querySelector("[data-tree-lens-kind]")?.textContent).toBe(PRE_MORTEM.words);
  expect(row.querySelector("[data-tree-label]")?.textContent).toContain(TREE_WORDS.kinds.lens);
  expect(row.getAttribute("data-tree-kind")).toBe("lens");
});

test("a lens with no verdict says No verdict yet", async () => {
  const row = drawn(
    postWith({ lenses: [lensRead(1, POST_ADDRESS, { verdict: null })] }),
    analysisRowId("lens", lensAddress(1))
  );
  expect(row.querySelector("[data-tree-no-verdict]")?.textContent).toBe(WORDS.noVerdict);
  await waitFor(() => expect(words(row)).toBe(`${PRE_MORTEM.words}${WORDS.noVerdict}`));
});

test("a lens names the lenses that triggered it and those it triggered, linked to their rows where drawn", () => {
  const nodes = postWith({
    lenses: [
      lensRead(1, POST_ADDRESS, { triggered: [lensAddress(2), OUTSIDE] }),
      lensRead(2, POST_ADDRESS, {
        kind: { id: "inversion", words: "Inversion" },
        triggered_by: [lensAddress(1)],
      }),
    ],
  });
  const first = drawn(nodes, analysisRowId("lens", lensAddress(1)));
  const triggered = field(first, WORDS.triggered);
  const link = triggered?.querySelector("a");
  expect(link?.textContent).toBe("Inversion");
  expect(link?.getAttribute("data-tree-select")).toBe(analysisRowId("lens", lensAddress(2)));
  expect(link?.getAttribute("href")).toBe(`#row-${analysisRowId("lens", lensAddress(2))}`);
  expect(triggered?.textContent).toBe(`${WORDS.triggered}Inversion${TREE_WORDS.kinds.lens}`);
  expect(field(first, WORDS.triggeredBy)).toBeNull();
  const second = drawn(nodes, analysisRowId("lens", lensAddress(2)));
  expect(field(second, WORDS.triggeredBy)?.querySelector("a")?.textContent).toBe(PRE_MORTEM.words);
});

test("a lens with no trigger draws no trigger line and no chain control", () => {
  const row = drawn(
    postWith({ lenses: [lensRead(1, POST_ADDRESS)] }),
    analysisRowId("lens", lensAddress(1))
  );
  expect(row.querySelector("[data-tree-lens-chain]")).toBeNull();
  expect(row.querySelector("[data-tree-field]")).toBeNull();
});

test("the whole chain is read once when the reader opens it, with a loading line, and drawn as links", async () => {
  const chain = Promise.withResolvers<unknown>();
  const get = spyOn(api, "get").mockImplementation((() => chain.promise) as never);
  spied = get;
  const nodes = postWith({
    lenses: [
      lensRead(1, POST_ADDRESS, { triggered: [lensAddress(2)] }),
      lensRead(2, POST_ADDRESS, { triggered_by: [lensAddress(1)] }),
    ],
  });
  const row = drawn(nodes, analysisRowId("lens", lensAddress(1)));
  const user = userEvent.setup();
  const control = within(row).getByRole("button", { name: WORDS.chain });
  expect(get).not.toHaveBeenCalled();
  await user.click(control);
  expect(control.getAttribute("aria-expanded")).toBe("true");
  expect(row.querySelector("[data-tree-lens-chain] [role=status]")?.textContent).toBe(
    WORDS.chainLoading
  );
  chain.resolve({
    chains: [{ lenses: [lensRead(1, POST_ADDRESS), lensRead(2, POST_ADDRESS)], stopped_at: null }],
    lens: null,
    lenses: null,
    on: null,
  });
  await waitFor(() => expect(row.querySelectorAll("[data-tree-chain-lenses] a").length).toBe(2));
  await user.click(control);
  await user.click(control);
  expect(row.querySelectorAll("[data-tree-chain-lenses] a").length).toBe(2);
  expect(get).toHaveBeenCalledTimes(1);
  expect(get.mock.calls[0]?.slice(0, 3)).toEqual(["/api/v2/lenses", {}, { chain: lensAddress(1) }]);
});

test("a chain that cannot be read says so", async () => {
  spied = spyOn(api, "get").mockImplementation((() =>
    Promise.reject(new ApiError(500, { code: "INTERNAL" }))) as never);
  const row = drawn(
    postWith({ lenses: [lensRead(1, POST_ADDRESS, { triggered_by: [OUTSIDE] })] }),
    analysisRowId("lens", lensAddress(1))
  );
  await userEvent.setup().click(within(row).getByRole("button", { name: WORDS.chain }));
  await waitFor(() => expect(row.textContent).toContain(WORDS.chainFailed));
});

test("a risk shows its heading, its early warning, its prevention and the checks that prevent it", async () => {
  const held = riskRead(1, "The canary hides a slow leak.", { prevented_by: [CHECK_ADDRESS] });
  const row = drawn(
    postWith({ lenses: [lensRead(1, POST_ADDRESS, { risks: [held] })] }),
    analysisRowId("risk", held.address)
  );
  await waitFor(() => expect(words(row)).toBe("The canary hides a slow leak."));
  expect(field(row, WORDS.earlyWarning)?.textContent).toContain(held.early_warning);
  expect(field(row, WORDS.prevention)?.textContent).toContain(held.prevention);
  const link = field(row, WORDS.preventedBy)?.querySelector("a");
  expect(link?.textContent).toBe("The canary's alert fires in a drill.");
  expect(link?.getAttribute("data-tree-select")).toBe(`check/${IDS.c1}`);
  expect(row.querySelector("[data-tree-prevented-by-nothing]")).toBeNull();
});

test("a risk no check prevents says Prevented by nothing", () => {
  const held = riskRead(1, "Nobody watches the canary.");
  const row = drawn(
    postWith({ lenses: [lensRead(1, POST_ADDRESS, { risks: [held] })] }),
    analysisRowId("risk", held.address)
  );
  expect(row.querySelector("[data-tree-prevented-by-nothing]")?.textContent).toBe(
    WORDS.preventedByNothing
  );
  expect(field(row, WORDS.preventedBy)).toBeNull();
});

test("a reading stands whole in the agent's words, under the label reading", async () => {
  const ask = answered(
    treeNode({
      id: IDS.q1,
      kind: "ask",
      readings: [readingOf(1, "Reads the answer as a yes, and as urgent.")],
      text: "Ship on Monday?",
    }),
    { text: "Yes." }
  );
  const row = drawn([ask], analysisRowId("reading", readingOf(1, "").address));
  await waitFor(() => expect(words(row)).toBe("Reads the answer as a yes, and as urgent."));
  expect(row.querySelector("[data-tree-analysis]")?.className).toContain("text-page-words");
  expect(row.querySelector("[data-tree-label]")?.textContent).toContain(TREE_WORDS.kinds.reading);
  expect(screen.queryByRole("button", { name: WORDS.chain })).toBeNull();
});
