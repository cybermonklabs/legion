import { beforeAll, describe, expect, test } from "bun:test";
import { QueryClient } from "@tanstack/react-query";
import { createElement, type ReactNode } from "react";
import { MemoryRouter } from "react-router-dom";
import { renderWithQueries } from "../../../__tests__/query-provider";
import { whoAmIQuery } from "../../../api/queries";
import type { Ask } from "../../../api/types";
import { openAsk, refuse } from "../../ask-body/ask-body-fixture";
import type { CardDecision } from "../../decision-card/DecisionCard";
import { renderCard } from "../../inbox/ask-card-fixture";
import { useAskAnswerForm } from "../../inbox/useAskAnswerForm";
import { DESKTOP_WIDTH, stubViewport } from "../../margin/margin-fixture";
import { warmMarkdownRenderer } from "../../refs/markdown-engine";
import { IssuePresets } from "../IssuePresets";
import { NodeGlyph } from "../NodeGlyph";
import { NodeMarks } from "../NodeRow";
import { GLYPH_NAMES } from "../page-words";
import {
  commentTargets,
  graphMenuAdmission,
  lensEligibility,
  lifeVisibilityMarks,
  nodeRenderers,
  noRowRules,
  type OutlineKind,
  resolveNodeDisposition,
} from "./node-kind-tables";
import {
  NODE_MARK_PLACES,
  NODE_ROW_SEPARATION_PX,
  neutralKindMark,
  RESERVED_LINE_ORDER,
  resolveNodeMarks,
  usesReservedLines,
} from "./node-marks";
import {
  type CanonicalTreeRead,
  type FilterView,
  type OutlineNode,
  projectOutline,
} from "./outline-source";
import { createReaderFolds, foldNode } from "./reader-fold";
import { type SharedNodeContent, SharedNodeItem, type SharedNodeItemProps } from "./SharedNodeItem";
import { viewCounts, visibleCountedViews } from "./view-counts";

beforeAll(warmMarkdownRenderer);
const SUPPORTED: readonly FilterView[] = ["spec", "verification", "decisions"];
const ALL_SUPPORTED: readonly FilterView[] = [...SUPPORTED, "plan"];
const DISPOSITION = { ownerMode: "node", anchorReady: true } as const;

/** Controlled domain objects, not captured server responses. */
function node(kind = "requirement", fields: Partial<OutlineNode> = {}): OutlineNode {
  return {
    id: "node-1",
    kind: "block",
    supertag: kind,
    role: "selected",
    parent: null,
    rank: null,
    author: [],
    state: "settled",
    visibility: "project",
    made_at: null,
    attributes: {},
    text: "Every recorded word stays visible. The last sentence stays too.",
    ...fields,
  };
}

function page(fields: Partial<CanonicalTreeRead> = {}): CanonicalTreeRead {
  return {
    issue: "CORE-1",
    converted: true,
    documents: {},
    nodes: [],
    document_nodes: [],
    tuples: [],
    cursor: null,
    remaining: null,
    comments_before: null,
    ...fields,
  };
}

const plain = (text: string) => createElement("p", null, text);
const TEXT: SharedNodeContent = { kind: "text", renderText: plain };
function itemProps(item: OutlineNode, content: SharedNodeContent = TEXT): SharedNodeItemProps {
  return {
    node: item,
    content,
    allocatedFrameWidthPx: 390,
    disposition: DISPOSITION,
    folds: createReaderFolds(),
    heldChildren: 0,
    onFoldsChange: () => {},
    attribution: createElement("span", null, "Recorded author · Recorded time"),
    contextLines: createElement("span", null, "Other parent"),
    actions: createElement("button", { type: "button" }, "Lens"),
  };
}
function draw(props: SharedNodeItemProps) {
  return renderWithQueries(createElement(MemoryRouter, null, createElement(SharedNodeItem, props)));
}

const DECISION: CardDecision = {
  asks: [],
  changed_at: null,
  decided_by: { id: "agent-1", kind: "session", origin: { session_title: "Planning agent" } },
  heading: "Use the recorded decision",
  kind: "agent",
  links: [],
  replaced: false,
  text: "Use the recorded decision.\n\nKeep this last paragraph whole.",
  uncertainty: "medium",
  uncertainty_reason: "The long path is not measured.",
  unsure: true,
  waiting_review: true,
};
function decisionContent(decision: CardDecision): SharedNodeContent {
  return {
    kind: "decision",
    card: {
      decision,
      heading: { node: decision.heading, words: decision.heading },
      paths: { ask: (id) => `/asks/${id}`, statement: (link) => `#${link.block_id}` },
      renderText: (text) => plain(text.markdown),
      palette: "page",
    },
  };
}

function QuestionItem({ ask }: { ask: Ask }): ReactNode {
  const form = useAskAnswerForm({ ask, getAskThread: refuse, readThread: false });
  return createElement(
    SharedNodeItem,
    itemProps(
      node("ask", {
        id: ask.id,
        kind: "ask",
        text: ask.question,
      }),
      {
        kind: "ask",
        body: {
          ask,
          form,
          agentNames: "live",
          documentLink: true,
          frame: "card",
          kindWords: true,
          renderText: (text) => plain(text.markdown),
          rewrite: refuse,
        },
      }
    )
  );
}

describe("UT-03 neutral kind words and shapes", () => {
  test("every renderer has a real family, accessible shape and the same neutral ink", () => {
    const classes = new Set<string>();
    for (const kind of Object.keys(nodeRenderers) as OutlineKind[]) {
      const mark = neutralKindMark(kind);
      expect(mark.word).not.toBe("");
      expect(GLYPH_NAMES[mark.glyph]).toBeDefined();
      expect(mark.tone).toBe("neutral");
      expect(mark.className).not.toMatch(
        /question|decision|statement|check|child|step|risk|lens|criterion/
      );
      classes.add(mark.className);
      expect(typeof lensEligibility[kind]).toBe("boolean");
      expect(typeof commentTargets[kind]).toBe("boolean");
      expect(Array.isArray(lifeVisibilityMarks[kind])).toBe(true);
      expect(graphMenuAdmission[kind]).not.toBe("");
      expect(noRowRules[kind]).not.toBe("");
    }
    expect(classes.size).toBe(1);
  });

  test("each new concept has a distinct currentColor SVG path, also without kind colour", () => {
    const paths = new Set<string>();
    for (const token of [
      "criterion",
      "lens",
      "risk",
      "constraint",
      "proposed",
      "overtaken",
      "only-you",
    ]) {
      const view = renderWithQueries(createElement(NodeGlyph, { token }));
      try {
        const glyph = view.container.querySelector("svg");
        expect(glyph?.getAttribute("stroke")).toBe("currentColor");
        expect(glyph?.getAttribute("aria-label")).toBe(GLYPH_NAMES[token]);
        const path = glyph?.querySelector("path")?.getAttribute("d");
        expect(path).toBeTruthy();
        expect(path).not.toBe("M2 8 h12");
        if (path !== null && path !== undefined) paths.add(path);
        expect(view.container.innerHTML).not.toContain("forced-color-adjust");
      } finally {
        view.unmount();
      }
    }
    expect(paths.size).toBe(7);
  });

  test("the six dispositions govern controls, surfaces and document-mode structural limits", () => {
    for (const kind of ["person", "session", "lens_kind", "supertag", "attribute", "plan_role"]) {
      const resolved = resolveNodeDisposition(node(kind, { kind, supertag: "" }), DISPOSITION);
      expect(resolved.lens).toBe(false);
      expect(resolved.comment).toBe(false);
      expect(resolved.surface).not.toBe("row");
      expect(resolved.menu).toBe("none");
    }
    for (const kind of ["requirement", "criterion", "check", "plan_task", "block"]) {
      const item = node(kind, kind === "block" ? { supertag: "" } : {});
      expect(resolveNodeDisposition(item, DISPOSITION).menu).toBe("structural");
      expect(resolveNodeDisposition(item, { ...DISPOSITION, ownerMode: "document" }).menu).toBe(
        "lens-only"
      );
      expect(resolveNodeDisposition(item, { ...DISPOSITION, otherIssue: true }).menu).toBe(
        "read-only"
      );
    }
    const result = resolveNodeDisposition(node("result", { kind: "result" }), DISPOSITION);
    expect(result.lens).toBe(true);
    expect(result.comment).toBe(true);
    expect(result.menu).toBe("read-only");
    expect(resolveNodeDisposition(node("issue", { kind: "issue" }), DISPOSITION).comment).toBe(
      false
    );
    expect(
      resolveNodeDisposition(node("risk", { kind: "risk", visibility: "author" }), DISPOSITION)
        .comment
    ).toBe(false);
    expect(resolveNodeDisposition(node(), { ...DISPOSITION, anchorReady: false }).comment).toBe(
      false
    );
    expect(resolveNodeDisposition(node("callout", { memo: true }), DISPOSITION).surface).toBe(
      "memo-surface"
    );
    expect(
      resolveNodeDisposition(node("comment", { kind: "comment" }), {
        ...DISPOSITION,
        marginThread: true,
      }).surface
    ).toBe("margin-thread");
    expect(
      resolveNodeDisposition(node("decision"), { ...DISPOSITION, restatesAnswer: true }).surface
    ).toBe("restated-answer");
  });
});

describe("UT-03 life and visibility marks", () => {
  test("wire state and visibility resolve to reader words, shapes and semantic state tones", () => {
    expect(resolveNodeMarks("settled", "project")).toEqual([]);
    expect(
      resolveNodeMarks("proposed", "author").map((mark) => [mark.word, mark.glyph, mark.tone])
    ).toEqual([
      ["Proposed", "proposed", "progress"],
      ["Only you", "only-you", "private"],
    ]);
    expect(resolveNodeMarks("overtaken", "project").map((mark) => mark.word)).toEqual([
      "Overtaken",
    ]);
    expect(resolveNodeMarks("gone", "project").map((mark) => mark.word)).toEqual(["Gone"]);
  });

  test("every allowed place retains words and shapes, never visible raw wire tokens", () => {
    for (const place of NODE_MARK_PLACES) {
      const view = renderWithQueries(
        createElement(NodeMarks, {
          marks: [
            ...resolveNodeMarks("proposed", "author"),
            ...resolveNodeMarks("overtaken", "project"),
          ],
          place,
        })
      );
      try {
        expect(view.container.textContent).toBe("ProposedOnly youOvertaken");
        expect(view.container.textContent).not.toMatch(
          /\b(proposed|overtaken|author|visibility)\b/
        );
        expect(
          view.container.querySelectorAll(
            `[data-node-mark-place="${place}"] svg[stroke="currentColor"]`
          )
        ).toHaveLength(3);
      } finally {
        view.unmount();
      }
    }
  });

  test("marks stand after the words on the state line, never between bullet and words", () => {
    const view = draw(itemProps(node("requirement", { state: "proposed", visibility: "author" })));
    try {
      const bullet = view.container.querySelector("[data-node-bullet]");
      expect(bullet?.querySelector("[data-node-mark-place]")).toBeNull();
      const words = view.container.querySelector("[data-node-words]");
      expect(words?.querySelector("[data-node-mark-place]")).toBeNull();
      const status = view.container.querySelector("[data-node-status]");
      expect(status?.textContent).toBe("ProposedOnly you");
      expect(status?.querySelectorAll("svg")).toHaveLength(2);
    } finally {
      view.unmount();
    }
  });
});

describe("UT-03 allocated-frame reserved lines", () => {
  test("the 900px boundary is the allocated frame, not a window breakpoint", () => {
    expect(usesReservedLines(390)).toBe(true);
    expect(usesReservedLines(899.99)).toBe(true);
    expect(usesReservedLines(900)).toBe(false);
    expect(usesReservedLines(1440)).toBe(false);
    expect(NODE_ROW_SEPARATION_PX).toBe(16);
  });

  for (const state of ["settled", "proposed", "overtaken", "gone"]) {
    test(`words, attribution, context and reserved status keep their order in ${state}`, () => {
      const item = node("requirement", { state });
      const view = draw(itemProps(item));
      try {
        const row = view.container.querySelector("[data-node-row]");
        expect(row?.getAttribute("data-node-layout")).toBe("reserved-lines");
        expect(row?.classList.contains("pb-4")).toBe(true);
        const content = view.container.querySelector("[data-node-content]");
        expect(
          Array.from(content?.children ?? []).map((child) =>
            child.hasAttribute("data-node-words")
              ? "words"
              : child.hasAttribute("data-node-attribution")
                ? "attribution"
                : child.hasAttribute("data-node-context-lines")
                  ? "context"
                  : "status"
          )
        ).toEqual([...RESERVED_LINE_ORDER]);
        expect(
          view.container.querySelector("[data-node-attribution]")?.classList.contains("m-0")
        ).toBe(true);
        expect(
          view.container.querySelector("[data-node-status]")?.classList.contains("min-h-10")
        ).toBe(true);
        expect(view.container.querySelector("[data-node-words]")?.textContent).toBe(item.text);
        expect(view.container.innerHTML).not.toMatch(/line-clamp|overflow-clip|max-height/);
      } finally {
        view.unmount();
      }
    });
  }
});

describe("UT-03 held canonical view counts", () => {
  test("totals are the canonical counts before pages load and stay held during older-comment paging", () => {
    const first = page({
      nodes: [node("requirement", { state: "proposed" })],
      cursor: "later",
      comments_before: "older",
      counts: { spec: 507, verification: 251, decisions: 83, plan: null },
    });
    const held = projectOutline([first]);
    const before = viewCounts(held, SUPPORTED);
    expect(before.spec.count).toBe(507);
    expect(before.verification.count).toBe(251);
    expect(before.decisions.count).toBe(83);
    expect(before.plan.available).toBe(false);
    const older = page({ nodes: [node("comment", { id: "older", kind: "comment" })] });
    const paged = projectOutline([first, older]);
    expect(viewCounts(paged, SUPPORTED)).toEqual(before);
    expect(paged.counts).toBe(first.counts);
    expect(held.placements).toHaveLength(1);
    expect(
      viewCounts(projectOutline([page({ counts: { spec: 509 } })]), SUPPORTED).spec.count
    ).toBe(509);
  });

  test("Plan has no control without both its supported view and held count; zero is available", () => {
    expect(visibleCountedViews(viewCounts(undefined, ALL_SUPPORTED))).not.toContain("plan");
    expect(visibleCountedViews(viewCounts({ counts: { plan: 7 } }, SUPPORTED))).not.toContain(
      "plan"
    );
    expect(
      visibleCountedViews(viewCounts({ counts: { plan: null } }, ALL_SUPPORTED))
    ).not.toContain("plan");
    expect(visibleCountedViews(viewCounts({ counts: { plan: 0 } }, ALL_SUPPORTED))).toContain(
      "plan"
    );
    expect(viewCounts(undefined, SUPPORTED).spec.count).toBeUndefined();
  });

  test("the actual view controls use held totals rather than legacy loaded-row signals", () => {
    const restore = stubViewport(DESKTOP_WIDTH);
    const source = projectOutline([
      page({ counts: { spec: 507, verification: 251, decisions: 83, plan: null } }),
    ]);
    const view = renderWithQueries(
      createElement(
        MemoryRouter,
        null,
        createElement(IssuePresets, {
          active: "conversation",
          issueKey: "CORE-1",
          source,
          signals: {
            spec: { count: 1 },
            verification: { count: 2 },
            decisions: { count: 3 },
            plan: { count: 4 },
          },
        })
      )
    );
    try {
      expect(view.container.querySelector('[data-preset-count="spec"]')?.textContent).toBe("507");
      expect(view.container.querySelector('[data-preset-count="verification"]')?.textContent).toBe(
        "251"
      );
      expect(view.container.querySelector('[data-preset-count="decisions"]')?.textContent).toBe(
        "83"
      );
      expect(view.container.querySelector('[data-preset-count="plan"]')).toBeNull();
      expect(
        Array.from(view.container.querySelectorAll("[data-preset-name]")).map(
          (name) => name.textContent
        )
      ).not.toContain("Plan");
    } finally {
      view.unmount();
      restore();
    }
  });
});

describe("UT-03 shared cards and whole person decisions", () => {
  test("questions dispatch to the whole shared AskBody, with row actions outside it", async () => {
    const question = `Which release path?\n\n${"Keep every recorded word. ".repeat(40)}\n\nQuestion tail sentinel`;
    const client = new QueryClient({
      defaultOptions: {
        queries: { retry: false, staleTime: Number.POSITIVE_INFINITY },
        mutations: { retry: false },
      },
    });
    client.setQueryData(whoAmIQuery().queryKey, { event_head: "0", kind: "user", login: "alice" });
    const { view } = renderCard(
      createElement(QuestionItem, { ask: openAsk({ question }) }),
      client
    );
    try {
      const tail = await view.findByText("Question tail sentinel", { exact: false });
      const body = view.container.querySelector("[data-ask-body]");
      expect(body).not.toBeNull();
      expect(body?.contains(tail)).toBe(true);
      expect(
        view.container.querySelector("[data-node-renderer]")?.getAttribute("data-node-renderer")
      ).toBe("ask-card");
      expect(body?.querySelector("[data-node-actions]")).toBeNull();
      expect(view.container.querySelector("[data-node-actions]")?.textContent).toBe("Lens");
      const questionWords = body?.querySelector("[data-ask-question]");
      expect(questionWords?.textContent).toBe(question);
      expect(questionWords?.className).not.toMatch(/line-clamp|overflow-clip|max-height/);
    } finally {
      view.unmount();
      client.clear();
    }
  });

  for (const level of ["low", "medium", "high"]) {
    test(`agent decisions use DecisionCard with the recorded author, ${level} level and reason`, () => {
      const decision = { ...DECISION, uncertainty: level };
      const view = draw(
        itemProps(node("decision", { text: decision.text }), decisionContent(decision))
      );
      try {
        const card = view.container.querySelector("[data-decision-card]");
        expect(card).not.toBeNull();
        expect(card?.textContent).toContain("Planning agent");
        expect(card?.querySelector("[data-decision-level]")?.textContent).toContain(level);
        expect(card?.textContent).toContain(decision.uncertainty_reason);
        expect(card?.querySelector("[data-decision-text]")?.textContent).toBe(decision.text);
        expect(card?.querySelector('[data-glyph="decision"]')).not.toBeNull();
        expect(card?.querySelector("[data-node-actions]")).toBeNull();
        expect(card?.className).not.toContain("page-decision");
        expect(card?.querySelector(".bg-page-decision, .text-page-decision")).toBeNull();
        expect(view.container.querySelector("[data-node-actions]")?.textContent).toBe("Lens");
      } finally {
        view.unmount();
      }
    });
  }

  test("a person's decision is a whole node row, never an agent card or its Keep and Change", () => {
    const decision: CardDecision = {
      ...DECISION,
      kind: "person",
      decided_by: { id: "alice", kind: "user" },
    };
    const item = node("decision", {
      text: `${"Whole person decision. ".repeat(100)}Person tail sentinel`,
    });
    const view = draw(itemProps(item, decisionContent(decision)));
    try {
      expect(view.container.querySelector("[data-decision-card]")).toBeNull();
      expect(
        view.container.querySelector("[data-node-renderer]")?.getAttribute("data-node-renderer")
      ).toBe("node-row");
      expect(view.container.querySelector("[data-node-words]")?.textContent).toBe(item.text);
      expect(view.container.querySelector("[data-node-actions]")?.textContent).toBe("Lens");
    } finally {
      view.unmount();
    }
  });

  test("only the reader folds a row, using its stored identity and exact held count", () => {
    const item = node();
    const props = {
      ...itemProps(item),
      heldChildren: 251,
      folds: foldNode(createReaderFolds(), item.id),
    };
    const view = draw(props);
    try {
      expect(view.container.querySelector("[data-node-words]")?.textContent).toBe(
        "Every recorded word stays visible."
      );
      expect(view.container.querySelector("[data-node-count]")?.textContent).toBe(
        "251 rows hidden inside"
      );
      expect(view.container.querySelector("[data-node-row]")?.getAttribute("data-node-id")).toBe(
        item.id
      );
    } finally {
      view.unmount();
    }
  });

  test("no-row kinds and margin or restating instances draw no stray row", () => {
    for (const props of [
      itemProps(node("plan_role")),
      {
        ...itemProps(node("comment", { kind: "comment" })),
        disposition: { ...DISPOSITION, marginThread: true },
      },
      {
        ...itemProps(node("decision"), decisionContent(DECISION)),
        disposition: { ...DISPOSITION, restatesAnswer: true },
      },
    ]) {
      const view = draw(props);
      try {
        expect(view.container.querySelector("[data-node-row]")).toBeNull();
      } finally {
        view.unmount();
      }
    }
  });
});
