import { afterEach, describe, expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { join } from "node:path";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, type RenderResult, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { MemoryRouter } from "react-router-dom";

import { whoAmIQuery } from "../../../api/queries";
import type { IssueChild } from "../../../api/types";
import { abortOnReaderAct } from "../../../components/reader-acts";
import { userPreferenceStorageKey } from "../../shell/userPreference";
import type { TreeNode } from "../issue-tree";
import { CONTROL_LABELS, DASHBOARD_WORDS, GAP_WORDS } from "../page-words";
import { presetView } from "../presets";
import { reachPart } from "../useIssueKeymap";
import { CHILDREN_SECTION_PAGE, ChildrenSection } from "./ChildrenSection";
import {
  namedNodeLine,
  projectConversation,
  resolveConversationTarget,
} from "./conversation-model";
import { MemoSurface } from "./MemoSurface";
import {
  type CanonicalTreeRead,
  decodeOutlineResponse,
  type OutlineNode,
  type OutlineView,
  projectOutline,
} from "./outline-source";

/**
 * Conversation over the canonical answer (`conversation-model.ts`), the memo's surface and the
 * children's section. The model's cases read real captured answers of the tree read
 * (`fixtures/tree-read`), with controlled nodes added where a case needs a shape the catalog
 * holds no capture of; each controlled node is a domain object, not a server response.
 */

const FIXTURES = join(import.meta.dir, "fixtures/tree-read");
const KINDS = "answers/ru2-client/0048-conversation-kinds-0.http";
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

function nodeIn(page: CanonicalTreeRead, id: string): OutlineNode {
  const found = page.nodes.find((node) => node.id === id);
  if (found === undefined) throw new Error(`${id} is not in the answer`);
  return found;
}

/** A controlled block under `parent`: a domain object, not a server response. */
function block(id: string, supertag: string, parent: OutlineNode, text: string): OutlineNode {
  return {
    attributes: {},
    author: [{ id: "alice", kind: "user" }],
    id,
    kind: "block",
    made_at: null,
    parent: { id: parent.id, kind: parent.kind },
    rank: null,
    role: "tree",
    state: "live",
    supertag,
    text,
    visibility: "project",
  };
}

const ASK = "03b8a656-94b3-4886-8efc-a84929df456c";
const APPROVAL = "0f1fad63-9d72-4968-91a9-1ddb931b0516";
const POST = "9c854cd6-fa4c-4239-964d-bf3c55d065f2";
const REPLY = "11a1e358-bd17-44ad-ba1a-eceb027d9060";
const MESSAGE = "8cec88a3-4208-40cd-a720-17c9afaa0e18";

describe("Conversation's rows over the canonical answer", () => {
  test("D3: an unconverted issue's producer-less statements and criteria are no rows, and Graph-only nodes are no roots", () => {
    const page = read(KINDS);
    expect(page.converted).toBe(false);
    const issue = nodeIn(page, "WIRE-1");
    const ask = nodeIn(page, ASK);
    // Controlled: a criterion with no producer, one written under the question, and a statement
    // under the issue whose words name the question - words never move a node.
    const loose = block("WIRE-1/spec#c-loose", "criterion", issue, "A criterion nobody asked for.");
    const produced = block(
      "WIRE-1/spec#c-asked",
      "criterion",
      ask,
      "A criterion the question wrote."
    );
    const naming = block("WIRE-1/spec#r-naming", "requirement", issue, `Answers ${ASK}.`);
    const withControls = { ...page, nodes: [...page.nodes, loose, produced, naming] };
    for (const view of [undefined, "conversation"] as const) {
      const source = projectOutline([withControls], view);
      const model = projectConversation(source);
      expect(model.rows.map((row) => row.nodeId)).toEqual([
        ASK,
        APPROVAL,
        POST,
        REPLY,
        ...(view === undefined ? ["WIRE-1/spec#d1"] : []),
        "WIRE-2",
      ]);
      for (const statement of [
        "WIRE-1/spec#r1",
        "WIRE-1/spec#r2",
        "WIRE-1/spec#unserved",
        loose.id,
        naming.id,
      ]) {
        expect(source.nodes.has(statement), `${statement} left the read`).toBe(true);
        expect(model.placements.has(statement), `${statement} drew a row`).toBe(false);
      }
      for (const graphOnly of [
        "WIRE-1/spec#memo",
        "WIRE-1/spec#outer",
        "WIRE-1/verification-md#c1",
        "d12a7d65-bf6e-4b2b-9938-195c67f3acc0",
        "5c79ee0f-9989-402d-b973-b5ca919e8d83",
        "22515650-e2e0-439d-9fdf-aec8e5833edd",
      ]) {
        expect(model.placements.has(graphOnly), `${graphOnly} drew a row`).toBe(false);
      }
      const question = model.placements.get(ASK)?.[0];
      expect(question?.children.map((row) => [row.nodeId, row.parentId, row.level])).toEqual([
        [produced.id, ASK, 2],
      ]);
    }
  });

  test("a thread message that produced nothing is no row; one that produced a node stands over it", () => {
    const page = read(KINDS);
    const message = nodeIn(page, MESSAGE);
    expect(projectConversation(projectOutline([page])).placements.has(MESSAGE)).toBe(false);
    const product = block("WIRE-1/spec#r-from-message", "requirement", message, "A statement.");
    const model = projectConversation(
      projectOutline([{ ...page, nodes: [...page.nodes, product] }])
    );
    const row = model.placements.get(MESSAGE)?.[0];
    expect(row?.level).toBe(1);
    expect(row?.children.map((child) => child.nodeId)).toEqual([product.id]);
  });

  test("a child issue's row has no author line and no rows under it", () => {
    const model = projectConversation(projectOutline([read(KINDS)]));
    const child = model.placements.get("WIRE-2")?.[0];
    expect(child?.kind).toBe("issue");
    expect(child?.authorLine).toBe(false);
    expect(child?.children).toEqual([]);
    expect(model.placements.get(POST)?.[0]?.authorLine).toBe(true);
  });

  test("a restating decision has no row; its address lands on the question, whose row names it", () => {
    const page = read(RESTATING);
    const restated = nodeIn(page, "WIRE-1/restating-md#restated");
    const ask = "9fb73315-7266-464d-a09f-1940fc4dbd2b";
    const source = projectOutline([page]);
    expect(source.restated.get(restated.id)).toBe(ask);
    const model = projectConversation(source);
    expect(model.placements.has(restated.id)).toBe(false);
    expect(resolveConversationTarget(model, restated.id)).toBe(ask);
    expect(resolveConversationTarget(model, ask)).toBe(ask);
    expect(resolveConversationTarget(model, "WIRE-1/spec#no-such-block")).toBeUndefined();
    const question = model.placements.get(ask)?.[0];
    expect(question?.restatedBy).toEqual([restated]);
    expect(`${CONTROL_LABELS.restated_as} ${namedNodeLine(restated)}`).toBe(
      "Restated as a decision: Keep it whole."
    );
    // A decision that names no question stands as its own row.
    expect(model.placements.get("WIRE-1/spec#d1")?.[0]?.restatedBy).toEqual([]);
  });

  test("the memo is no row: the model hands its block to the memo's surface", () => {
    const page = read(KINDS);
    const memo = { ...nodeIn(page, "WIRE-1/spec#memo"), memo: true };
    const nodes = page.nodes.map((node) => (node.id === memo.id ? memo : node));
    const model = projectConversation(projectOutline([{ ...page, nodes }], "conversation"));
    expect(model.memo).toBe(memo);
    expect(model.placements.has(memo.id)).toBe(false);
  });

  test('"Sources disagree" is drawn nowhere in Conversation', () => {
    const statement = treeNode("spec#b-r1", "requirement", { gaps: ["shaped_disagreement"] });
    const root = treeNode("CORE-1", "issue", { children: [statement] });
    const view = presetView(root, "conversation", "");
    const gaps = view.root.children.flatMap((node) => node.gaps);
    expect(gaps).not.toContain("shaped_disagreement");
    // The canonical rows carry no gap at all, so nothing can draw the words.
    const rows = projectConversation(projectOutline([read(KINDS)])).rows;
    expect(JSON.stringify(rows.map((row) => row.node))).not.toContain(
      GAP_WORDS.shaped_disagreement
    );
  });
});

/** A legacy tree node with the fields the Conversation view reads. */
function treeNode(id: string, type: string, fields: Partial<TreeNode> = {}): TreeNode {
  return {
    alsoUnder: [],
    children: [],
    chips: [],
    facts: [],
    gaps: [],
    held: 0,
    id,
    text: id,
    type,
    ...fields,
  } as unknown as TreeNode;
}

describe("the memo's surface", () => {
  test("keeps the memo block's identity, draws no act unfocused and its acts while focused", async () => {
    const view = render(
      <MemoSurface focusedActs={<button type="button">Lens</button>} nodeId="WIRE-1/spec#memo">
        <ul>
          <li>Amber memo sentence.</li>
          <li>Birch memo sentence.</li>
          <li>Cedar memo sentence.</li>
        </ul>
      </MemoSurface>
    );
    try {
      const surface = view.container.querySelector<HTMLElement>("[data-memo-surface]");
      if (surface === null) throw new Error("no memo surface");
      expect(surface.getAttribute("data-node-id")).toBe("WIRE-1/spec#memo");
      expect(surface.getAttribute("data-memo-node-id")).toBe("WIRE-1/spec#memo");
      expect(surface.tabIndex).toBe(0);
      expect(surface.hasAttribute("data-node-row")).toBe(false);
      expect(surface.querySelector("[data-node-words]")?.textContent).toBe(
        "Amber memo sentence.Birch memo sentence.Cedar memo sentence."
      );
      expect(screen.queryByRole("button", { name: "Lens" })).toBeNull();
      act(() => surface.focus());
      expect(screen.getByRole("button", { name: "Lens" })).toBeTruthy();
      act(() => surface.blur());
      await waitFor(() => expect(screen.queryByRole("button", { name: "Lens" })).toBeNull());
    } finally {
      view.unmount();
    }
  });
});

const KEPT = userPreferenceStorageKey("alice", "issue.children-section");

/** 82 direct children, 55 done, and seven descendants of the first, done: the counts differ. */
function children(count = 82): IssueChild[] {
  return Array.from({ length: count }, (_, index) => ({
    active_at: "2026-11-05T00:00:00Z",
    external_links: [],
    key: `CORE-${index + 2}`,
    status: index < 55 ? "done" : "todo",
    subtree_done: (index < 55 ? 1 : 0) + (index === 0 ? 7 : 0),
    subtree_total: index === 0 ? 8 : 1,
    title: `Cedar child ${index + 1}`,
  }));
}

/** The section of `childIssues` under a signed-in reader, as the body draws it. */
function drawSection(
  childIssues = children(),
  takesFocus?: (control: HTMLElement) => boolean
): RenderResult {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  client.setQueryData(whoAmIQuery().queryKey, { kind: "user", login: "alice" } as never);
  return render(
    <MemoryRouter initialEntries={["/issues/CORE-1/conversation"]}>
      <QueryClientProvider client={client}>
        <ChildrenSection
          childIssues={childIssues}
          focusKey="following-1"
          {...(takesFocus === undefined ? {} : { takesFocus })}
        />
      </QueryClientProvider>
    </MemoryRouter>
  );
}

const originalMatchMedia = window.matchMedia;

/** Answers every media query as a window `width` px wide would. */
function setViewport(width: number): void {
  window.matchMedia = ((query: string) => {
    const max = /max-width:\s*([\d.]+)px/.exec(query)?.[1];
    const min = /min-width:\s*([\d.]+)rem/.exec(query)?.[1];
    const matched =
      max !== undefined ? width <= Number(max) : min !== undefined && width >= Number(min) * 16;
    return {
      addEventListener: () => {},
      addListener: () => {},
      dispatchEvent: () => true,
      matches: query.startsWith("not all and ") ? !matched : matched,
      media: query,
      onchange: null,
      removeEventListener: () => {},
      removeListener: () => {},
    } as MediaQueryList;
  }) as typeof window.matchMedia;
}

afterEach(() => {
  window.matchMedia = originalMatchMedia;
  window.localStorage.removeItem(KEPT);
});

function toggleOf(view: RenderResult): HTMLElement {
  const section = view.getByRole("region", { name: CONTROL_LABELS.children });
  return within(section).getByRole("button", { name: CONTROL_LABELS.children });
}

describe("the children's section", () => {
  test("D8: on a fresh preference it opens folded at every width, keeping the bar and both labelled counts", () => {
    for (const width of [1440, 390]) {
      setViewport(width);
      window.localStorage.removeItem(KEPT);
      const view = drawSection();
      try {
        const section = view.getByRole("region", { name: CONTROL_LABELS.children });
        expect(section.getAttribute("data-testid")).toBe("issue-children-section");
        expect(toggleOf(view).getAttribute("aria-expanded"), `${width} px`).toBe("false");
        expect(section.querySelectorAll("[data-child-row]")).toHaveLength(0);
        // The header's own child-progress component, with both labelled counts.
        within(section).getByRole("img", { name: "55 of 82 children done" });
        within(section).getByRole("img", { name: "62 of 89 of all issues under it done" });
        expect(within(section).getByTestId("issue-progress-children").textContent).toBe(
          "Children 55 of 82"
        );
        expect(within(section).getByTestId("issue-progress-subtree").textContent).toBe(
          "All issues under it 62 of 89"
        );
      } finally {
        view.unmount();
      }
    }
  });

  test("the reader's kept fold is a browser preference carried to another issue's section", async () => {
    const user = userEvent.setup();
    const first = drawSection();
    try {
      await user.click(toggleOf(first));
      expect(toggleOf(first).getAttribute("aria-expanded")).toBe("true");
      expect(window.localStorage.getItem(KEPT)).toBe("open");
    } finally {
      first.unmount();
    }
    const other = drawSection(children(3));
    try {
      expect(toggleOf(other).getAttribute("aria-expanded")).toBe("true");
      expect(other.container.querySelectorAll("[data-child-row]")).toHaveLength(3);
      await user.click(toggleOf(other));
      expect(window.localStorage.getItem(KEPT)).toBe("folded");
    } finally {
      other.unmount();
    }
    const again = drawSection();
    try {
      expect(toggleOf(again).getAttribute("aria-expanded")).toBe("false");
    } finally {
      again.unmount();
    }
  });

  test("open, it draws 20 children at a time with status, blockers and holder and no author line", async () => {
    window.localStorage.setItem(KEPT, "open");
    const user = userEvent.setup();
    const all = children();
    const view = drawSection(all);
    try {
      const rows = () => [...view.container.querySelectorAll<HTMLElement>("[data-child-row]")];
      for (let shown = CHILDREN_SECTION_PAGE; ; shown = Math.min(shown + 20, all.length)) {
        expect(rows().map((row) => row.dataset.childRow)).toEqual(
          all.slice(0, shown).map((child) => child.key)
        );
        for (const row of rows()) {
          expect(row.querySelector("[data-child-status]")?.textContent).not.toBe("");
          expect(row.querySelector("[data-child-blockers]")?.textContent).toContain(
            CONTROL_LABELS.none
          );
          expect(row.querySelector("[data-child-holder]")?.textContent).toBe(CONTROL_LABELS.none);
          expect(row.querySelector("[data-node-author]")).toBeNull();
          expect(row.textContent).not.toContain("Author unknown");
        }
        if (shown === all.length) break;
        const more = view.getByRole("button", { name: new RegExp(DASHBOARD_WORDS.next_twenty) });
        expect(more.textContent).toBe(
          `${DASHBOARD_WORDS.next_twenty} · ${all.length - shown} ${DASHBOARD_WORDS.left}`
        );
        await user.click(more);
        await waitFor(() =>
          expect(
            document.activeElement?.closest("[data-child-row]")?.getAttribute("data-child-row")
          ).toBe(all[shown]?.key)
        );
      }
      expect(
        view.queryByRole("button", { name: new RegExp(DASHBOARD_WORDS.next_twenty) })
      ).toBeNull();
    } finally {
      view.unmount();
    }
  });

  test("the children's address and t h move the focus to the section", async () => {
    const addressed = drawSection(children(), () => true);
    try {
      await waitFor(() => expect(document.activeElement).toBe(toggleOf(addressed)));
    } finally {
      addressed.unmount();
    }
    const view = drawSection();
    try {
      expect(document.activeElement).not.toBe(toggleOf(view));
      // `t h`'s part: the chord reaches the section and leaves the focus on its control.
      const expired = abortOnReaderAct();
      expired.abort();
      reachPart("children", expired);
      expect(document.activeElement).not.toBe(toggleOf(view));
      reachPart("children", abortOnReaderAct());
      await waitFor(() => expect(document.activeElement).toBe(toggleOf(view)));
    } finally {
      view.unmount();
    }
  });
});
