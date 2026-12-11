import { afterEach, beforeAll, describe, expect, spyOn, test } from "bun:test";
import { readFileSync } from "node:fs";
import { join } from "node:path";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, render, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { MemoryRouter } from "react-router-dom";

import { api } from "../../../api/client";
import type { CheckBlock, CheckResult } from "../../../api/types";
import { stubViewport } from "../../margin/margin-fixture";
import { warmMarkdownRenderer } from "../../refs/markdown-engine";
import { ReferenceNamesProvider } from "../../refs/reference-names";
import type { TreeNode } from "../issue-tree";
import { NoTooltips } from "../NoTooltips";
import { NODE_STATE_WORDS } from "../page-words";
import { publishedNames } from "../projection-fixture";
import { NO_FAILED_READS } from "../tree-read-state";
import {
  VerificationFilterBody,
  type VerificationReads,
} from "../verification-filter/VerificationFilterBody";
import {
  check,
  checkNode,
  result,
  statementNode,
  verificationView,
} from "../verification-filter/verification-fixtures";
import {
  projectVerificationItems,
  verificationItemsReading,
  verificationResultRecord,
  verificationWindow,
} from "../verification-filter/verification-items";
import { projectConversation } from "./conversation-model";
import { neutralKindMark } from "./node-marks";
import {
  type CanonicalTreeRead,
  decodeOutlineResponse,
  type OutlineNode,
  type OutlineSource,
  type OutlineTuple,
  projectOutline,
} from "./outline-source";

/** The canonical cases start from a captured real-server Verification response. Extra criterion,
 * paging and evidence cases are controlled domain inputs, never invented HTTP fixtures. DOM
 * cases prove nesting and whole words at both widths, not browser geometry (VT-02 owns that). */
const CAPTURE = "fixtures/tree-read/answers/ru2-client/0028-verification-0.http";
const R1 = "WIRE-1/spec#r1";
const R2 = "WIRE-1/spec#r2";
const OWN = "WIRE-1/verification-md#c1";
const CHILD = "WIRE-2/verification-md#c1";

beforeAll(async () => {
  await warmMarkdownRenderer();
});
const stubs: { mockRestore(): void }[] = [];
afterEach(() => {
  for (const stub of stubs.splice(0)) stub.mockRestore();
});

function captured(): CanonicalTreeRead {
  const http = readFileSync(join(import.meta.dir, CAPTURE), "utf8");
  const separator = /\r?\n\r?\n/.exec(http);
  if (separator === null) throw new Error("Captured Verification response has no body.");
  const decoded = decodeOutlineResponse(
    JSON.parse(http.slice(separator.index + separator[0].length)),
    {
      issue: "WIRE-1",
      view: "verification",
      retry: () => {},
    }
  );
  if (decoded.kind !== "loaded") throw new Error(decoded.message);
  return decoded.read;
}

function required<T>(value: T | undefined): T {
  if (value === undefined) throw new Error("Required Verification test input is absent.");
  return value;
}

function draw(
  under: readonly TreeNode[],
  checks: readonly CheckBlock[],
  options: {
    source?: OutlineSource;
    reads?: VerificationReads;
    historical?: boolean;
    reveal?: string;
  } = {}
) {
  const view = verificationView(under);
  const statementNames =
    options.source === undefined
      ? under
      : verificationItemsReading(projectVerificationItems(options.source)).statements.map(
          (item) => item.node
        );
  const published = publishedNames(
    new Map(
      statementNames.flatMap((node) =>
        node.reference === undefined ? [] : [[node.reference, node.text] as const]
      )
    )
  );
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Infinity } },
  });
  return render(
    <QueryClientProvider client={client}>
      <ReferenceNamesProvider>
        <MemoryRouter>
          <NoTooltips>
            <VerificationFilterBody
              checks={checks}
              context={new Set(under.map((node) => node.id))}
              namesLine={NO_FAILED_READS}
              published={published}
              reads={{ state: "answered" }}
              view={view}
              whole={undefined}
              {...options}
            />
          </NoTooltips>
        </MemoryRouter>
      </ReferenceNamesProvider>
    </QueryClientProvider>
  );
}

function passed(blockId: string, count = 2): CheckBlock {
  return check({
    block_id: blockId,
    results: Array.from({ length: count }, (_, index) =>
      result({
        check_block_id: blockId,
        id: `${blockId}-result-${index}`,
        created_at: `2026-11-14T09:${String(Math.floor(index / 60)).padStart(2, "0")}:${String(index % 60).padStart(2, "0")}Z`,
        observed: `Whole observation ${index} for ${blockId}.`,
      })
    ),
  });
}

/** A returned block and a serves tuple are domain objects added to the captured projection. */
function criterion(page: CanonicalTreeRead): OutlineNode {
  return {
    ...required(page.nodes.find((node) => node.id === R1)),
    id: "WIRE-1/spec#criterion",
    block_id: "criterion",
    supertag: "criterion",
    text: "A criterion distinct from a requirement.",
  };
}

function serves(from: string, to: string): OutlineTuple {
  return { kind: "serves", from: { kind: "block", id: from }, to: { kind: "block", id: to } };
}

describe("Verification's canonical items", () => {
  test("requirements and criteria stay in read order, whole and distinct, with neutral marks", () => {
    const page = captured();
    const extra = criterion(page);
    const source = projectOutline(
      [{ ...page, nodes: [...page.nodes, extra], tuples: [...page.tuples, serves(OWN, extra.id)] }],
      "verification"
    );
    const model = projectVerificationItems(source);
    expect(model.statements.map((item) => [item.nodeId, item.kind])).toEqual([
      [R1, "requirement"],
      [R2, "requirement"],
      ["WIRE-1/spec#unserved", "requirement"],
      [extra.id, "criterion"],
    ]);
    for (const item of model.statements) {
      expect(item.node).toBe(required(source.nodes.get(item.nodeId)));
      expect(item.kindMark).toEqual(neutralKindMark(item.kind));
    }
    expect(verificationItemsReading(model).statements.map((item) => item.canonicalKind)).toEqual(
      model.statements.map((item) => item.kind)
    );
    expect(model.statements.at(-1)?.checks[0]?.nodeId).toBe(OWN);
  });

  test("CR-06..08: a child check stands once under each served statement, linked and counted, never under the child", () => {
    const page = captured();
    // Repeated serves and the returned child-row parent must not duplicate any placement.
    const source = projectOutline(
      [{ ...page, tuples: [...page.tuples, serves(CHILD, R1)] }],
      "verification"
    );
    const model = projectVerificationItems(source);
    const placements = model.statements.flatMap((item) =>
      item.checks.filter((check) => check.nodeId === CHILD)
    );
    expect(placements).toHaveLength(2);
    expect(placements.map((item) => item.parentId)).toEqual([R1, R2]);
    expect(new Set(placements.map((item) => item.nodeId)).size).toBe(1);
    expect(new Set(placements.map((item) => item.placementKey)).size).toBe(2);
    for (const item of placements) {
      expect(item.node).toBe(required(source.nodes.get(CHILD)));
      expect(item.node.parent?.id).toBe("WIRE-2");
      expect(item.childIssue).toEqual({ issueKey: "WIRE-2", href: "/issues/WIRE-2" });
      expect(item.otherParents.map((parent) => parent.name)).toContain("Child with its own spec");
      expect(item.otherParents.map((parent) => parent.name)).toContain(
        item.parentId === R1 ? "Second requirement." : "First requirement."
      );
      expect(item.results).toHaveLength(1);
      expect(item.state).toBe("older");
    }
    expect(model.statements.slice(0, 2).map((item) => item.checkCount)).toEqual([2, 2]);
    expect(model.checkCount).toBe(2);
    expect(model.covered).toBe(2);
    expect(model.loose).toEqual([]);
    expect(
      source.childrenByParent.get("WIRE-2")?.some((row) => row.nodeId === CHILD) ?? false
    ).toBe(false);
  });

  test("Conversation has no child results; Verification and Graph keep standing and the same recorded results", () => {
    const page = captured();
    const canonical = projectVerificationItems(projectOutline([page], "verification"));
    const childResult = required(
      canonical.statements[0]?.checks.find((check) => check.nodeId === CHILD)?.results[0]
    );
    const conversation = projectConversation(projectOutline([page], "conversation"));
    expect(conversation.placements.has(childResult.nodeId)).toBe(false);
    const graph = projectOutline([{ ...page, view: "graph" }], "graph");
    expect(graph.resultsByTarget.get(CHILD)?.map((result) => result.id)).toContain(
      childResult.nodeId
    );
    expect(
      graph.childrenByParent.get("WIRE-2")?.some((item) => item.nodeId === CHILD) ?? false
    ).toBe(false);
    const graphEvidence = projectVerificationItems(graph).statements[0]?.checks.find(
      (item) => item.nodeId === CHILD
    );
    expect(graphEvidence?.state).toBe("older");
    expect(graphEvidence?.results[0]?.nodeId).toBe(childResult.nodeId);
    const checksOnly = projectOutline(
      [
        {
          ...page,
          view: "conversation",
          nodes: page.nodes.filter((node) => node.kind !== "result"),
        },
      ],
      "conversation"
    );
    const unread = projectVerificationItems(checksOnly).statements[0]?.checks;
    expect(unread?.map((check) => check.state)).toEqual([undefined, undefined]);
    expect(projectVerificationItems(checksOnly).checkCount).toBe(2);
  });

  test.each([
    ["production", "after_merge", "unknown", "unmarked", "Cannot tell"],
    ["graph", "default_branch", "unknown", "unmarked", "Cannot tell"],
    ["production", "after_merge", "yes", "passed", "Passed"],
    ["graph", "default_branch", "yes", "passed", "Passed"],
    ["code", "after_merge", "unknown", "passed", "Passed"],
    ["production", undefined, "yes", undefined, undefined],
    ["production", null, "yes", undefined, undefined],
    ["production", 42, "yes", undefined, undefined],
    ["production", false, "yes", undefined, undefined],
    ["production", {}, "yes", undefined, undefined],
  ] as const)(
    "%s check when=%p with pass_stands=%s preserves its served state",
    (subject, when, answer, state, word) => {
      const page = captured();
      const own = required(page.nodes.find((node) => node.id === OWN));
      const observation = required(
        page.nodes.find((node) => node.kind === "result" && node.parent?.id === OWN)
      );
      const record = required(verificationResultRecord(observation));
      const atBasis: CheckResult = { ...record, commit_stands: { answer: "at_basis" } };
      expect(atBasis.verdict).toBe("pass");
      const attributes: Record<string, unknown> = { ...own.attributes, subject };
      delete attributes.when;
      if (when !== undefined) attributes.when = when;
      const check = own.check;
      if (check === null || typeof check !== "object")
        throw new Error("The captured own check has no check record.");
      const passStands: CheckBlock["pass_stands"] = {
        answer,
        ...(answer === "unknown" ? { reason: "no_deploy" } : { results: [record.id] }),
      };
      const source = projectOutline(
        [
          {
            ...page,
            nodes: page.nodes.map((node) =>
              node.id === OWN
                ? { ...node, attributes, check: { ...check, pass_stands: passStands } }
                : node.id === observation.id
                  ? { ...node, result: atBasis }
                  : node
            ),
          },
        ],
        "verification"
      );
      const model = projectVerificationItems(source);
      const checks = model.statements.flatMap((statement) =>
        statement.checks.filter((item) => item.nodeId === OWN)
      );
      expect(checks).toHaveLength(2);
      expect(model.checkCount).toBe(2);
      expect(model.commit).toBe(state === undefined ? undefined : atBasis.commit_sha);
      for (const item of checks) {
        expect(item.node).toBe(required(source.nodes.get(OWN)));
        expect(item.results).toHaveLength(1);
        expect(item.results[0]?.record).toBe(atBasis);
        expect(item.state).toBe(state);
        if (item.state !== undefined)
          expect(NODE_STATE_WORDS.check[item.state]).toBe(required(word));
        expect(item.atCommit).toBe(state);
        expect(item.standsOn).toBe(state === "passed" ? record.id : undefined);
      }
      const reading = verificationItemsReading(model);
      for (const item of reading.statements.flatMap((statement) =>
        statement.checks.filter((item) => item.node.id === OWN)
      )) {
        expect(item.state).toBe(state);
        expect(item.results.map((result) => result.id)).toEqual([record.id]);
        expect(item.standsOn).toBe(state === "passed" ? record.id : undefined);
      }
    }
  );

  test("an incomplete result page never creates a Passed standing or a named commit", () => {
    const page = captured();
    const model = projectVerificationItems(
      projectOutline([{ ...page, cursor: "next" }], "verification")
    );
    expect(model.commit).toBeUndefined();
    expect(model.statements[0]?.checks.every((check) => check.state === undefined)).toBe(true);
    expect(model.statements[0]?.state).toBe("unknown");
    expect(model.checkCount).toBe(2);
  });

  test("a local unserved check stays in the explicit loose group and is counted once", () => {
    const page = captured();
    const source = projectOutline(
      [{ ...page, tuples: page.tuples.filter((tuple) => tuple.from.id !== OWN) }],
      "verification"
    );
    const model = projectVerificationItems(source);
    expect(model.loose.map((item) => item.nodeId)).toEqual([OWN]);
    expect(model.checkCount).toBe(2);
    expect(model.statements[0]?.checkCount).toBe(1);
  });
});

describe("Verification's one nested flow", () => {
  for (const width of [1440, 390]) {
    test(`VT-01..04: ${width}px keeps whole proof context, checks and every result in nested tree groups, with no columns or Spec provenance`, () => {
      const restore = stubViewport(width);
      const block = passed("c-one");
      const words = "The complete requirement stays readable as proof context. ".repeat(35).trim();
      const statement = statementNode("r1", words, [checkNode(block)]);
      const view = draw([statement], [block]);
      try {
        const context = required(
          view.container.querySelector<HTMLElement>("[data-verification-card]") ?? undefined
        );
        expect(context.querySelector("[data-node-words]")).toHaveTextContent(words);
        expect(context).toHaveAttribute("aria-level", "1");
        expect(within(context).getByRole("link", { name: /^Open in Spec$/ })).toHaveAttribute(
          "href",
          "/issues/CORE-1/spec#b-r1"
        );
        expect(
          within(context).queryByRole("button", { name: /^(Edit statement|Keep|Change)$/ })
        ).toBeNull();
        const checkRow = required(
          context.querySelector<HTMLElement>("[data-verification-check]") ?? undefined
        );
        expect(checkRow.parentElement).toHaveAttribute("role", "group");
        expect(checkRow.parentElement?.parentElement).toBe(context);
        expect(checkRow).toHaveAttribute("aria-level", "2");
        expect(checkRow.querySelectorAll("[data-verification-result]")).toHaveLength(2);
        for (const row of checkRow.querySelectorAll("[data-verification-result]")) {
          expect(row).toHaveAttribute("role", "treeitem");
          expect(row).toHaveAttribute("data-node-row", "");
          expect(row).toHaveAttribute("aria-level", "3");
          expect(row.parentElement).toHaveAttribute("role", "group");
          expect(row.parentElement?.parentElement).toBe(checkRow);
        }
        expect(
          view.container.querySelectorAll(
            "[data-verification-head], [data-verification-table], [data-spec-cell], [data-spec-head], [data-spec-body]"
          )
        ).toHaveLength(0);
        expect(view.queryByText("Decided by", { exact: true })).toBeNull();
        expect(context.className).not.toMatch(/grid|border-l-page-statement/);
        expect(checkRow.parentElement?.className).toContain("pl-3");
        expect(view.container.innerHTML).not.toMatch(/grid-cols-\[minmax\(0,(?:38|58)%\)/);
        expect(context.querySelector("[data-node-words] [data-cut-words]")).toBeNull();
        for (const mark of view.container.querySelectorAll("[data-node-kind]")) {
          expect(mark.className).toContain(neutralKindMark("check").className);
          expect(mark.className).not.toMatch(/page-(?:statement|check|result)/);
        }
      } finally {
        view.unmount();
        restore();
      }
    });
  }

  test("VT-05: a shared check and each result retain one node id under two statement placements", () => {
    const block = passed("c-shared", 3);
    const first = statementNode("r1", "The first promise.", [checkNode(block)]);
    const second = statementNode("r2", "The second promise.", [checkNode(block)]);
    const view = draw([first, second], [block]);
    try {
      const placements = [...view.container.querySelectorAll("[data-verification-check]")];
      expect(placements.map((row) => row.getAttribute("data-node-id"))).toEqual([
        checkNode(block).id,
        checkNode(block).id,
      ]);
      expect(new Set(placements.map((row) => row.getAttribute("data-verification-row"))).size).toBe(
        2
      );
      for (const record of block.results ?? []) {
        const rows = view.container.querySelectorAll(
          `[data-node-row][data-node-id="${record.id}"]`
        );
        expect(rows).toHaveLength(2);
        for (const row of rows)
          expect(row.parentElement?.closest("[data-node-row]")).toHaveAttribute(
            "data-node-id",
            checkNode(block).id
          );
      }
      expect(view.container.querySelector('[data-check-legend-state="passed"]')).toHaveTextContent(
        "1 Passed"
      );
    } finally {
      view.unmount();
    }
  });

  test("VT-06: no result, unread results, a failed results read and a historical cut never read Passed", () => {
    const block = passed("c-one");
    const tree = statementNode("r1", "A requirement with honest evidence.", [checkNode(block)]);
    for (const input of [
      { blocks: [check({ block_id: "c-one", results: [] })], options: {} },
      { blocks: [], options: {} },
      { blocks: [block], options: { historical: true } },
    ]) {
      const view = draw([tree], input.blocks, input.options);
      try {
        expect(view.container.querySelectorAll('[data-node-state="passed"]')).toHaveLength(0);
        expect(view.container.querySelector("[data-verification-card]")).toHaveAttribute(
          "data-statement-state",
          "unknown"
        );
      } finally {
        view.unmount();
      }
    }
    let retried = 0;
    const failed = draw([tree], [block], {
      reads: {
        state: "failed",
        failed: {
          results: {
            failure: 1,
            retrying: false,
            retry: () => {
              retried += 1;
            },
          },
        },
      },
    });
    try {
      expect(failed.container.querySelectorAll('[data-node-state="passed"]')).toHaveLength(0);
      const retry = failed.getByRole("button", { name: /^Retry$/ });
      act(() => retry.click());
      expect(retried).toBe(1);
    } finally {
      failed.unmount();
    }
  });

  for (const count of [50, 51, 55, 63, 113]) {
    test(`VT-07: ${count} results start with 50 whole rows per shared placement and exact remaining counts`, async () => {
      const block = passed("c-many", count);
      const view = draw(
        [
          statementNode("r1", "First served statement.", [checkNode(block)]),
          statementNode("r2", "Second served statement.", [checkNode(block)]),
        ],
        [block]
      );
      const user = userEvent.setup();
      try {
        let shown = Math.min(50, count);
        expect(view.container.querySelectorAll("[data-verification-result]")).toHaveLength(
          shown * 2
        );
        while (shown < count) {
          const remaining = count - shown;
          const more = view.getAllByRole("button", {
            name: new RegExp(`^Show the next 50 · ${remaining} left$`),
          });
          expect(more).toHaveLength(2);
          await user.click(required(more[0]));
          shown = Math.min(shown + 50, count);
          expect(view.container.querySelectorAll("[data-verification-result]")).toHaveLength(
            shown * 2
          );
        }
        expect(view.queryByRole("button", { name: /Show the next 50/ })).toBeNull();
        for (const record of block.results ?? []) {
          expect(
            view.container.querySelectorAll(`[data-node-row][data-node-id="${record.id}"]`)
          ).toHaveLength(2);
        }
      } finally {
        view.unmount();
      }
    });
  }

  test("check paging also starts at 50, states and coverage keep the whole count, and the control names the exact rest", async () => {
    const blocks = Array.from({ length: 53 }, (_, index) => passed(`c-${index}`, 0));
    const view = draw(
      [statementNode("r1", "A statement with many checks.", blocks.map(checkNode))],
      blocks
    );
    try {
      expect(view.container.querySelectorAll("[data-verification-check]")).toHaveLength(50);
      expect(view.container.querySelector("[data-verification-coverage]")).toHaveTextContent(
        "53 checks"
      );
      await userEvent
        .setup()
        .click(view.getByRole("button", { name: /^Show the next 50 · 3 left$/ }));
      expect(view.container.querySelectorAll("[data-verification-check]")).toHaveLength(53);
      expect(view.queryByRole("button", { name: /Show the next 50/ })).toBeNull();
      expect(verificationWindow(113)).toEqual({ shown: 50, remaining: 63 });
      expect(verificationWindow(113, 50)).toEqual({ shown: 100, remaining: 13 });
    } finally {
      view.unmount();
    }
  });

  test("VT-08: D4 displays A, not the newest retracted/non-counting B, and keeps every immutable observation", () => {
    for (const ineligible of ["retracted", "not-counted"]) {
      const eligible = result({
        id: "eligible",
        commit_sha: "a".repeat(40),
        created_at: "2026-11-13T00:00:00Z",
      });
      const newer = result({
        id: "newer",
        commit_sha: "b".repeat(40),
        created_at: "2026-11-14T00:00:00Z",
        ...(ineligible === "retracted"
          ? {
              retracted: {
                actor: { id: "tester", kind: "session" },
                created_at: "2026-11-15T00:00:00Z",
                reason: "Synthetic withdrawn observation.",
              },
            }
          : { not_counted: "It predates the current deployment." }),
      });
      const block = check({ block_id: "c-selector", results: [newer, eligible] });
      const view = draw(
        [statementNode("r1", "The named context excludes unusable evidence.", [checkNode(block)])],
        [block]
      );
      try {
        const named = view.container.querySelector("[data-verification-commit]");
        expect(named).toHaveTextContent("aaaaaaaa");
        expect(named).not.toHaveTextContent("bbbbbbbb");
        const observations = view.container.querySelectorAll("[data-verification-result]");
        expect([...observations].map((row) => row.getAttribute("data-node-id"))).toEqual([
          newer.id,
          eligible.id,
        ]);
        expect(observations[0]).toHaveTextContent(newer.commit_sha);
        expect(observations[1]).toHaveTextContent(eligible.commit_sha);
      } finally {
        view.unmount();
      }
    }
  });

  test("CR-06..08: the actual nested renderer draws a child check, its link, named other parents, standing and results under each statement", async () => {
    const referenceReads = spyOn(api, "getReferences").mockRejectedValue(
      new Error("This body already holds the node names.")
    );
    stubs.push(referenceReads);
    const page = captured();
    const extra = criterion(page);
    const source = projectOutline([{ ...page, nodes: [...page.nodes, extra] }], "verification");
    const model = projectVerificationItems(source);
    const view = draw([], [], { source });
    try {
      await act(async () => undefined);
      const criterionRow = view.container.querySelector(`[data-node-id="${extra.id}"]`);
      expect(criterionRow).toHaveAttribute("data-node-type", "criterion");
      expect(criterionRow?.querySelector("[data-node-kind]")).toHaveTextContent("Criterion");
      expect(
        referenceReads.mock.calls,
        "canonical words read a reference the page already names"
      ).toEqual([]);
      const checks = view.container.querySelectorAll(`[data-node-row][data-node-id="${CHILD}"]`);
      expect(checks).toHaveLength(2);
      for (const check of checks) {
        expect(
          within(check as HTMLElement).getByRole("link", { name: /^WIRE-2$/ })
        ).toHaveAttribute("href", "/issues/WIRE-2");
        expect(check.querySelector("[data-node-parent-line]")).toHaveTextContent(
          "Child with its own spec"
        );
        expect(check.querySelector("[data-node-parent-line]")?.textContent).toMatch(
          /First requirement\.|Second requirement\./
        );
        expect(check.querySelector("[data-node-state]")).toHaveTextContent(
          NODE_STATE_WORDS.check.older
        );
        expect(check.querySelectorAll("[data-verification-result]")).toHaveLength(1);
        expect(
          check.parentElement?.closest("[data-node-row]")?.getAttribute("data-node-id")
        ).toMatch(/^WIRE-1\/spec#r[12]$/);
      }
      expect(
        view.container.querySelectorAll(
          '[data-node-row][data-node-id="WIRE-2"], [data-child-row="WIRE-2"] [data-node-row]'
        )
      ).toHaveLength(0);
      expect(view.container.querySelectorAll("[data-verification-elsewhere]")).toHaveLength(0);
      for (const context of [...view.container.querySelectorAll("[data-verification-card]")].slice(
        0,
        2
      )) {
        expect(context.querySelector("[data-verification-coverage]")).toHaveTextContent("2 checks");
      }
      expect(verificationItemsReading(model).covered).toBe(2);
      expect(view.container.querySelector('[data-check-legend-state="older"]')).toHaveTextContent(
        "2 Out of date"
      );
    } finally {
      view.unmount();
    }
  });

  test("a result row participates in the tree's keyboard movement and takes the single tab stop", async () => {
    const block = passed("c-keys");
    const view = draw(
      [statementNode("r1", "Keyboard proof context.", [checkNode(block)])],
      [block]
    );
    try {
      const context = required(
        view.container.querySelector<HTMLElement>("[data-verification-card]") ?? undefined
      );
      act(() => context.focus());
      await userEvent.setup().keyboard("{ArrowRight}{ArrowRight}");
      const row = required(
        view.container.querySelector<HTMLElement>("[data-verification-result]") ?? undefined
      );
      expect(row).toHaveFocus();
      expect(row).toHaveAttribute("tabindex", "0");
      expect(view.container.querySelectorAll('[data-node-row][tabindex="0"]')).toHaveLength(1);
      await userEvent.setup().keyboard("{ArrowLeft}");
      expect(view.container.querySelector("[data-verification-check]")).toHaveFocus();
    } finally {
      view.unmount();
    }
  });
});
