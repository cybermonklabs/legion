import { beforeAll, expect, type Mock, spyOn, test } from "bun:test";
import type { Actor, CheckBlock, IssueCheckResults, IssueCoverage } from "@legion/contracts";
import { hashKey, onlineManager, QueryClient, QueryClientProvider } from "@tanstack/react-query";
import {
  act,
  type RenderHookResult,
  type RenderResult,
  render,
  renderHook,
  waitFor,
  within,
} from "@testing-library/react";
import userEvent, { type UserEvent } from "@testing-library/user-event";
import type { ReactElement, ReactNode } from "react";
import { MemoryRouter } from "react-router-dom";
import { displayTree } from "../../../__tests__/display-trees";
import { issueSummary, pictureDocument } from "../../../__tests__/document-rows";
import { jump, onFakeClock } from "../../../__tests__/fake-clock";
import { installIntersectionObserver } from "../../../__tests__/intersection-observer";
import { ApiError, api } from "../../../api/client";
import { issueCoverageQuery } from "../../../api/queries";
import { KeymapProvider } from "../../../components/KeymapProvider";
import { appKeymap } from "../../../hooks/keymap";
import { shortCommit } from "../../../lib/commits";
import { actorLabelText } from "../../refs/AgentName";
import { warmMarkdownRenderer } from "../../refs/markdown-engine";
import { type PublishedReferences, ReferenceNamesProvider } from "../../refs/reference-names";
import { issueSummaryQuery } from "../../refs/reference-queries";
import { measureNearWords } from "../clamp-fixtures";
import { issueDetails } from "../decisions-filter/decisions-fixtures";
import type { IssueTreeReads, TreeNode } from "../issue-tree";
import { NoTooltips } from "../NoTooltips";
import {
  CHECK_WHEN_WORDS,
  type CheckState,
  CONTROL_LABELS,
  EMPTY_STATE_LINES,
  GAP_LINES,
  GLYPH_TOKENS,
  NODE_STATE_WORDS,
  NODE_TYPE_NAMES,
  RESULT_VERDICT_WORDS,
  STATE_LINES,
  VERIFICATION_WORDS,
} from "../page-words";
import { presetView } from "../presets";
import { blockReads, Publisher, publishedNames } from "../projection-fixture";
import { ViewStage } from "../slots/stage";
import { useVerificationReads } from "../slots/view-verification";
import { targetNaming, treeContext } from "../target-naming";
import { NO_FAILED_READS } from "../tree-read-state";
import {
  type FailedRead,
  queryTyped,
  VerificationFilterBody,
  type VerificationRead,
  type VerificationReads,
} from "./VerificationFilterBody";
import {
  COMMIT,
  check,
  checkNode,
  ISSUE_KEY,
  node,
  OTHER_COMMIT,
  result,
  statementNode,
  verificationView,
} from "./verification-fixtures";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

interface DrawOptions {
  readonly named?: readonly string[];
  readonly published?: PublishedReferences;
  readonly query?: string;
  readonly reads?: VerificationReads;
  readonly staged?: boolean;
  readonly whole?: TreeNode;
}

function statementsOf(root: TreeNode): TreeNode[] {
  return [
    ...(root.statement === true && root.reference !== undefined ? [root] : []),
    ...root.children.flatMap(statementsOf),
  ];
}

function publishedStatements(
  statements: readonly TreeNode[],
  reads: IssueTreeReads = blockReads(issueDetails(), statements)
): PublishedReferences {
  return {
    ...targetNaming(reads),
    asked: new Set(
      statements.flatMap(({ reference }) => (reference === undefined ? [] : [reference]))
    ),
  };
}

function testClient(): QueryClient {
  return new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
  });
}

function bodyOf(
  statements: readonly TreeNode[],
  checks: readonly CheckBlock[],
  {
    named = [],
    published: givenPublished,
    query = "",
    reads = { state: "answered" },
    staged = false,
    whole: given,
  }: DrawOptions = {},
  client: QueryClient = testClient()
): ReactElement {
  const issue = node({ children: statements, id: ISSUE_KEY, text: "An issue", type: "issue" });
  const view = presetView(issue, "verification", query, new Set(named));
  const whole =
    given ??
    (queryTyped(query) ? presetView(issue, "verification", "", new Set(named)).root : undefined);
  const published = givenPublished ?? publishedStatements(statementsOf(issue));
  const slot = (
    <NoTooltips>
      <Publisher published={published} />
      <VerificationFilterBody
        checks={checks}
        context={view.context}
        namesLine={NO_FAILED_READS}
        published={published}
        reads={reads}
        view={view.root}
        whole={whole}
      />
    </NoTooltips>
  );
  return (
    <QueryClientProvider client={client}>
      <ReferenceNamesProvider>
        <MemoryRouter>{staged ? <ViewStage>{slot}</ViewStage> : slot}</MemoryRouter>
      </ReferenceNamesProvider>
    </QueryClientProvider>
  );
}

function drawBody(
  statements: readonly TreeNode[],
  checks: readonly CheckBlock[],
  options: DrawOptions = {}
): RenderResult {
  return render(bodyOf(statements, checks, options));
}

async function redrawStaged(view: RenderResult, body: ReactElement): Promise<void> {
  view.rerender(body);
  await act(async () => undefined);
}

function textsOf(view: RenderResult, selector: string): string[] {
  return [...view.container.querySelectorAll(selector)].map((element) =>
    (element.textContent ?? "").replace(/\s+/gu, " ").trim()
  );
}

function passing(blockId: string): CheckBlock {
  return check({
    block_id: blockId,
    pass_stands: { answer: "yes" },
    results: [result({ check_block_id: blockId, id: `result-${blockId}` })],
  });
}

function failing(blockId: string): CheckBlock {
  return check({
    block_id: blockId,
    pass_stands: { answer: "no" },
    results: [
      result({ check_block_id: blockId, failed: 1, id: `result-${blockId}`, verdict: "fail" }),
    ],
  });
}

function holdKeys(): { held: string[]; stop: () => void } {
  const held: string[] = [];
  const hold = (event: KeyboardEvent) => {
    if (event.defaultPrevented) held.push(event.key);
  };
  document.addEventListener("keydown", hold);
  return { held, stop: () => document.removeEventListener("keydown", hold) };
}

function refusedReads(
  retried: VerificationRead[],
  ...reads: VerificationRead[]
): VerificationReads {
  const failed: Partial<Record<VerificationRead, FailedRead>> = {};
  for (const read of reads) {
    failed[read] = { failure: 1, hashes: [], retry: () => retried.push(read), retrying: false };
  }
  return { failed, state: "failed" };
}

const NO_COVERAGE: IssueCoverage = {
  gaps: [],
  has_plan: false,
  issue: ISSUE_KEY,
  requirements: [],
  spec_artifact_id: "",
};

const NO_RESULTS: IssueCheckResults = {
  checks: [],
  issue: ISSUE_KEY,
  verification_artifact_id: "",
};

const LINKED_WORDS = "Read [the runbook](https://example.com/runbook) and dispatch://CORE-2 first.";

function linkedCheckNode(block: CheckBlock): TreeNode {
  return { ...checkNode(block), tree: displayTree(LINKED_WORDS) };
}

const CORE_2 = {
  documents: [],
  key: "CORE-2",
  project: "CORE",
  status: "in_progress",
  title: "Drain the queue",
} as const;

function readsCore2() {
  return spyOn(api, "getIssueSummary").mockResolvedValue({ ...CORE_2, documents: [] });
}

test("the summary counts the statements that carry a check as covered and names one commit", () => {
  const met = passing("c-one");
  const unrun = check({ block_id: "c-two", pass_stands: { answer: "no" }, results: [] });
  const view = drawBody(
    [
      statementNode("r1", "The page draws the checks.", [checkNode(met)]),
      statementNode("r2", "The page draws their results.", [checkNode(unrun)]),
      statementNode("r3", "Nothing serves this one.", []),
    ],
    [met, unrun]
  );
  try {
    expect(textsOf(view, "[data-verification-covered]")).toEqual([
      `2 ${VERIFICATION_WORDS.of} 3 ${VERIFICATION_WORDS.covered}`,
    ]);
    expect(VERIFICATION_WORDS.covered).toBe("covered");
    const summary = view.container.querySelector("[data-verification-summary]");
    expect(summary?.textContent).not.toContain("proven");
    expect(textsOf(view, "[data-verification-commit]")).toEqual([
      `${VERIFICATION_WORDS.commit} ${shortCommit(COMMIT)}`,
    ]);
    expect(
      [...view.container.querySelectorAll("[data-verification-result]")].filter((drawn) =>
        (drawn.textContent ?? "").includes(shortCommit(COMMIT))
      )
    ).toEqual([]);
  } finally {
    view.unmount();
  }
});

test("with a check's facts open, no result draws its commit anywhere but the summary", async () => {
  const user = userEvent.setup();
  const busy = check({
    block_id: "c-one",
    results: [
      result({ commit_sha: OTHER_COMMIT, created_at: "2026-11-13T09:00:00Z", id: "older" }),
      result({ created_at: "2026-11-14T09:00:00Z", id: "newest" }),
    ],
  });
  const view = drawBody([statementNode("r1", "The page draws it.", [checkNode(busy)])], [busy]);
  try {
    await user.click(view.container.querySelector("[data-verification-earlier]") as Element);
    act(() =>
      view.container.querySelector<HTMLElement>("[data-verification-check-words]")?.focus()
    );
    expect(
      view.container.querySelector("[data-verification-check]")?.getAttribute("aria-expanded")
    ).toBe("true");
    expect(
      [...view.container.querySelectorAll("[data-verification-result]")].map((drawn) => [
        drawn.getAttribute("data-node-id"),
        (drawn.querySelector("[data-node-body]")?.textContent ?? "").includes(
          RESULT_VERDICT_WORDS.pass
        ),
      ])
    ).toEqual([
      ["newest", true],
      ["older", true],
    ]);
    expect(textsOf(view, "[data-verification-commit]")).toEqual([
      `${VERIFICATION_WORDS.commit} ${shortCommit(COMMIT)}`,
    ]);
    const body = view.container.querySelector("[data-verification-body]")?.cloneNode(true);
    expect(body).toBeInstanceOf(Element);
    for (const line of (body as Element).querySelectorAll("[data-verification-commit]")) {
      line.remove();
    }
    const rest = body?.textContent ?? "";
    for (const sha of [COMMIT, OTHER_COMMIT]) {
      expect(rest, `a result draws the commit ${sha}`).not.toContain(shortCommit(sha));
      expect(rest, `a result draws the commit ${sha}`).not.toContain(sha);
    }
  } finally {
    view.unmount();
  }
});

test("checks in different states are drawn with distinct words and shapes", () => {
  const withdrawn = {
    actor: { id: "tester", kind: "session" as const },
    created_at: "2026-11-15T10:00:00Z",
    reason: "The run was wrong.",
  };
  const blocks: readonly CheckBlock[] = [
    passing("c-passed"),
    failing("c-failed"),
    check({ block_id: "c-no-result", pass_stands: { answer: "no" }, results: [] }),
    check({
      block_id: "c-older",
      pass_stands: { answer: "no" },
      results: [result({ check_block_id: "c-older", check_words_moved: true, id: "result-older" })],
    }),
    check({
      block_id: "c-retracted",
      pass_stands: { answer: "no" },
      results: [
        result({ check_block_id: "c-retracted", id: "result-retracted", retracted: withdrawn }),
      ],
    }),
    check({
      block_id: "c-unmarked",
      pass_stands: { answer: "unknown" },
      results: [
        result({
          check_block_id: "c-unmarked",
          commit_stands: { answer: "unknown" },
          id: "result-unmarked",
        }),
      ],
    }),
    check({
      block_id: "c-unreadable",
      pass_stands: undefined as unknown as never,
      results: [result({ check_block_id: "c-unreadable", id: "result-unreadable" })],
    }),
  ];
  const view = drawBody(
    [statementNode("r1", "The page draws the checks.", blocks.map(checkNode))],
    blocks
  );
  try {
    const drawn = [...view.container.querySelectorAll("[data-verification-check]")].map((card) => ({
      shape: card.querySelector("svg[data-glyph]")?.getAttribute("data-glyph"),
      state: card.getAttribute("data-node-state"),
      word: card.querySelector("[data-node-state]")?.textContent,
    }));
    expect(drawn.map((held) => held.state)).toEqual([
      "passed",
      "failed",
      "no-result",
      "older",
      "retracted",
      "unmarked",
      "unreadable",
    ]);
    expect(drawn.map((held) => held.word)).toEqual([
      NODE_STATE_WORDS.check.passed,
      NODE_STATE_WORDS.check.failed,
      NODE_STATE_WORDS.check["no-result"],
      NODE_STATE_WORDS.check.older,
      NODE_STATE_WORDS.check.retracted,
      NODE_STATE_WORDS.check.unmarked,
      NODE_STATE_WORDS.check.unreadable,
    ]);
    expect(drawn.map((held) => held.shape)).toEqual(
      drawn.map((held) => GLYPH_TOKENS.states.check[held.state as CheckState])
    );
    expect(new Set(drawn.map((held) => held.shape)).size).toBe(7);
    expect(new Set(drawn.map((held) => held.word)).size).toBe(7);
  } finally {
    view.unmount();
  }
});

test("a statement reads Met, Not met or Unknown by how its checks stand at that commit", () => {
  const met = passing("c-one");
  const failed = failing("c-two");
  const elsewhere = check({
    block_id: "c-three",
    pass_stands: { answer: "no" },
    results: [
      result({
        check_block_id: "c-three",
        commit_sha: OTHER_COMMIT,
        commit_stands: { answer: "other_commit" },
        id: "result-three",
      }),
    ],
  });
  const view = drawBody(
    [
      statementNode("r1", "Every check of this one passed.", [checkNode(met)]),
      statementNode("r2", "One check of this one failed.", [checkNode(failed)]),
      statementNode("r3", "This one was proved somewhere else.", [checkNode(elsewhere)]),
    ],
    [met, failed, elsewhere]
  );
  try {
    expect(
      [...view.container.querySelectorAll("[data-verification-card]")].map((card) => [
        card.getAttribute("data-statement-state"),
        card.querySelector("[data-statement-state]")?.textContent,
      ])
    ).toEqual([
      ["met", VERIFICATION_WORDS.states.met],
      ["not_met", VERIFICATION_WORDS.states.not_met],
      ["unknown", VERIFICATION_WORDS.states.unknown],
    ]);
    expect([VERIFICATION_WORDS.states.met, VERIFICATION_WORDS.states.not_met]).toEqual([
      "Met",
      "Not met",
    ]);
    expect(textsOf(view, "[data-verification-check] [data-node-state]").at(-1)).toBe(
      NODE_STATE_WORDS.check.older
    );
  } finally {
    view.unmount();
  }
});

test("a statement no check serves carries its gap in full", () => {
  const served = passing("c-one");
  const view = drawBody(
    [
      statementNode("r1", "The page draws it.", [checkNode(served)]),
      {
        ...statementNode("r2", "Nothing serves this one.", []),
        gaps: ["no_check"],
      },
    ],
    [served]
  );
  try {
    expect(
      [...view.container.querySelectorAll("[data-gap]")].map((gap) => [
        gap.getAttribute("data-gap-kind"),
        gap.textContent,
      ])
    ).toEqual([["no_check", GAP_LINES.no_check]]);
    expect(GAP_LINES.no_check).toBe("No check serves this statement.");
  } finally {
    view.unmount();
  }
});

test("a statement that a child's check covers draws one line of the checks drawn elsewhere", async () => {
  const user = userEvent.setup();
  const own = passing("c-one");
  const partly = {
    ...statementNode("r1", "One check of this issue serves it.", [checkNode(own)]),
    counts: { checks: 2, planTasks: 0 },
  };
  const childOnly = {
    ...statementNode("r2", "Only the checks of an issue under this one serve it.", []),
    counts: { checks: 3, planTasks: 0 },
  };
  const linesOf = (drawn: RenderResult) =>
    [...drawn.container.querySelectorAll("[data-verification-elsewhere]")].map((line) => [
      line.closest("[data-verification-card]")?.getAttribute("data-node-id"),
      (line.textContent ?? "").replace(/\s+/gu, " ").trim(),
      line.querySelector("[data-author-text]")?.textContent,
      line.hasAttribute("data-page-chrome"),
    ]);

  const unfiltered = drawBody([partly, childOnly], [own]);
  try {
    expect(linesOf(unfiltered)).toEqual([
      [partly.id, `1 ${VERIFICATION_WORDS.elsewhere_one}`, "1", true],
      [childOnly.id, `3 ${VERIFICATION_WORDS.elsewhere_many}`, "3", true],
    ]);
    expect([VERIFICATION_WORDS.elsewhere_one, VERIFICATION_WORDS.elsewhere_many]).toEqual([
      "more check elsewhere",
      "more checks elsewhere",
    ]);
    const line = unfiltered.container.querySelector("[data-verification-elsewhere]");
    expect(line?.previousElementSibling?.getAttribute("role")).toBe("group");
    expect(unfiltered.container.querySelectorAll("[data-gap]")).toHaveLength(0);
    expect(textsOf(unfiltered, "[data-verification-covered]")).toEqual([
      `2 ${VERIFICATION_WORDS.of} 2 ${VERIFICATION_WORDS.covered}`,
    ]);

    const filtered = drawBody([partly, childOnly], [own], { query: "this issue serves" });
    try {
      expect(filtered.container.querySelectorAll("[data-verification-check]")).toHaveLength(0);
      expect(
        [...filtered.container.querySelectorAll("[data-verification-card]")].map((card) =>
          card.getAttribute("data-node-id")
        )
      ).toEqual([partly.id]);
      expect(linesOf(filtered)).toEqual([
        [partly.id, `1 ${VERIFICATION_WORDS.elsewhere_one}`, "1", true],
      ]);
      const standing = (drawn: RenderResult) => {
        const card = drawn.container.querySelector("[data-verification-card]");
        return [
          card?.getAttribute("data-statement-state"),
          card?.querySelector("[data-statement-state]")?.textContent,
          card?.querySelector("svg[data-glyph]")?.getAttribute("data-glyph"),
          card?.classList.contains("border-l-page-failed"),
        ];
      };
      expect(standing(unfiltered)).toEqual([
        "met",
        VERIFICATION_WORDS.states.met,
        GLYPH_TOKENS.statements.met,
        false,
      ]);
      expect(standing(filtered)).toEqual(standing(unfiltered));
      for (const selector of [
        "[data-verification-covered]",
        "[data-verification-legend]",
        "[data-verification-check-legend]",
        "[data-verification-chip]",
      ]) {
        expect(textsOf(filtered, selector)).toEqual(textsOf(unfiltered, selector));
      }
      const [filteredBar, unfilteredBar] = [filtered, unfiltered].map((drawn) =>
        [...drawn.container.querySelectorAll("[data-verification-bar] > i")].map((fill) =>
          fill.getAttribute("style")
        )
      );
      expect(filteredBar).toEqual(unfilteredBar);
      expect(textsOf(filtered, "[data-verification-covered]")).toEqual([
        `2 ${VERIFICATION_WORDS.of} 2 ${VERIFICATION_WORDS.covered}`,
      ]);
      expect(textsOf(filtered, "[data-verification-chip]")).toEqual([
        `${VERIFICATION_WORDS.all} 2`,
        `${VERIFICATION_WORDS.states.met} 1`,
        `${VERIFICATION_WORDS.states.not_met} 0`,
        `${VERIFICATION_WORDS.states.unknown} 1`,
      ]);
      await user.click(
        filtered.container.querySelector('[data-verification-chip="met"]') as Element
      );
      expect(
        [...filtered.container.querySelectorAll("[data-verification-card]")].map((card) =>
          card.getAttribute("data-node-id")
        )
      ).toEqual([partly.id]);
    } finally {
      filtered.unmount();
    }
  } finally {
    unfiltered.unmount();
  }

  const two = passing("c-two");
  const even = {
    ...statementNode("r3", "Its one check is all the coverage read counts.", [checkNode(own)]),
    counts: { checks: 1, planTasks: 0 },
  };
  const fewer = {
    ...statementNode("r4", "The coverage read counts fewer checks than are drawn.", [
      checkNode(own),
      checkNode(two),
    ]),
    counts: { checks: 1, planTasks: 0 },
  };
  const uncounted = statementNode("r5", "The coverage read counts nothing for it.", [
    checkNode(two),
  ]);
  const none = drawBody([even, fewer, uncounted], [own, two]);
  try {
    expect(none.container.querySelectorAll("[data-verification-card]")).toHaveLength(3);
    expect(linesOf(none)).toEqual([]);
  } finally {
    none.unmount();
  }
  const waiting = drawBody([partly, childOnly], [own], { reads: { state: "waiting" } });
  try {
    expect(linesOf(waiting)).toEqual([]);
  } finally {
    waiting.unmount();
  }
});

test("a check's facts open where the reader's focus is: when as words, the run as a command", async () => {
  const user = userEvent.setup();
  const shot = "dispatch://CORE-1/artifact/screenshot-png@v1";
  const seeded = check({
    block_id: "c-one",
    pass_stands: { answer: "yes" },
    results: [result({ id: "result-one", screenshots: [shot] })],
  });
  const client = testClient();
  client.setQueryData(
    issueSummaryQuery("CORE-1").queryKey,
    issueSummary([pictureDocument("screenshot-png")])
  );
  const view = render(
    bodyOf([statementNode("r1", "The page draws it.", [checkNode(seeded)])], [seeded], {}, client)
  );
  try {
    expect(view.container.querySelectorAll("[data-node-body]")).toHaveLength(0);
    const card = view.container.querySelector("[data-verification-check]");
    const words = view.container.querySelector<HTMLElement>("[data-verification-check-words]");
    expect(words).not.toBeNull();
    expect([
      words?.tabIndex,
      words?.hasAttribute("role"),
      words?.hasAttribute("aria-expanded"),
    ]).toEqual([0, false, false]);
    expect(card?.getAttribute("aria-expanded")).toBe("false");
    act(() => words?.focus());
    expect(card?.getAttribute("aria-expanded")).toBe("true");

    expect((card?.textContent ?? "").includes(CHECK_WHEN_WORDS.before_merge)).toBe(true);
    expect(card?.textContent).not.toContain("before_merge");
    const commands = [...view.container.querySelectorAll("[data-node-command]")];
    expect(commands.length).toBeGreaterThan(0);
    expect(commands.map((command) => command.tagName)).toEqual(commands.map(() => "CODE"));
    expect(
      view.container.querySelectorAll(`[aria-label="${CONTROL_LABELS.copy_command}"]`).length
    ).toBe(commands.length);
    expect(view.container.querySelectorAll("[data-node-body] img").length).toBeGreaterThan(0);

    act(() => words?.blur());
    expect(view.container.querySelectorAll("[data-node-body]")).toHaveLength(0);
    expect(card?.getAttribute("aria-expanded")).toBe("false");
    await user.click(words as Element);
    act(() => words?.blur());
    expect(view.container.querySelectorAll("[data-node-body]").length).toBeGreaterThan(0);
    await user.click(words as Element);
    expect(view.container.querySelectorAll("[data-node-body]")).toHaveLength(0);
    expect(card?.getAttribute("aria-expanded")).toBe("false");

    expect(document.activeElement).toBe(words);
    const { held, stop } = holdKeys();
    try {
      await user.keyboard("{Enter}");
      expect(card?.getAttribute("aria-expanded")).toBe("true");
      expect(view.container.querySelectorAll("[data-node-body]").length).toBeGreaterThan(0);
      await user.keyboard(" ");
      expect(card?.getAttribute("aria-expanded")).toBe("false");
      expect(view.container.querySelectorAll("[data-node-body]")).toHaveLength(0);
    } finally {
      stop();
    }
    expect(held).toEqual(["Enter", " "]);

    act(() => words?.blur());
    expect(card?.getAttribute("aria-expanded")).toBe("false");
    await user.click(view.container.querySelector("[data-verification-result]") as Element);
    act(() => (document.activeElement as HTMLElement | null)?.blur());
    expect(card?.getAttribute("aria-expanded")).toBe("true");
    expect(view.container.querySelectorAll("[data-node-body]").length).toBeGreaterThan(0);
  } finally {
    view.unmount();
  }
});

function screenshotsDrawn(...screenshots: string[]): {
  readonly view: RenderResult;
  readonly links: () => HTMLElement[];
  readonly picture: () => HTMLImageElement | null;
} {
  const shown = check({
    block_id: "c-one",
    pass_stands: { answer: "yes" },
    results: [result({ id: "result-one", screenshots })],
  });
  const view = drawBody([statementNode("r1", "The page draws it.", [checkNode(shown)])], [shown]);
  return {
    links: () =>
      within(view.container)
        .queryAllByRole("link")
        .filter((link) => link.closest("[data-node-body]") !== null),
    picture: () => view.container.querySelector("[data-node-body] img"),
    view,
  };
}

async function openCheck(user: UserEvent, view: RenderResult): Promise<void> {
  await user.click(view.container.querySelector("[data-verification-check-words]") as HTMLElement);
}

for (const [when, summary] of [
  ["is still open", () => new Promise<never>(() => undefined)],
  ["answers 500", () => Promise.reject(new ApiError(500, { error: "The summary failed." }))],
] as const) {
  test(`a result's screenshots are links with words while the issue's summary ${when}`, async () => {
    const user = userEvent.setup();
    const getIssueSummary = spyOn(api, "getIssueSummary").mockImplementation(summary);
    const { links, picture, view } = screenshotsDrawn(
      "dispatch://CORE-1/artifact/screenshot-png@v1",
      "dispatch://CORE-1/artifact/newest-png"
    );
    try {
      await openCheck(user, view);
      await waitFor(() => expect(getIssueSummary).toHaveBeenCalled());
      await act(async () => undefined);
      expect(picture()).toBeNull();
      expect(links().map((link) => [link.textContent, link.getAttribute("href")])).toEqual([
        ["CORE-1 screenshot-png", "/issues/CORE-1/artifacts/screenshot-png?v=1"],
        ["CORE-1 newest-png", "/issues/CORE-1/artifacts/newest-png"],
      ]);
      const reached = new Set<Element | null>();
      for (let pressed = 0; pressed < 20; pressed += 1) {
        await user.tab();
        reached.add(document.activeElement);
      }
      expect(links().filter((link) => !reached.has(link))).toEqual([]);
    } finally {
      view.unmount();
      getIssueSummary.mockRestore();
    }
  });
}

test("a result's screenshot is its picture, a link once that fails to load, and words alone where the file is gone", async () => {
  const user = userEvent.setup();
  const getReferenceTargets = spyOn(api, "getReferenceTargets").mockResolvedValue({ targets: [] });
  const getIssueSummary = spyOn(api, "getIssueSummary").mockResolvedValue(
    issueSummary([pictureDocument("screenshot-png")])
  );
  const { links, picture, view } = screenshotsDrawn(
    "dispatch://CORE-1/artifact/screenshot-png@v1",
    "dispatch://CORE-1/artifact/gone-png@v1"
  );
  try {
    await openCheck(user, view);
    await waitFor(() => expect(picture()).not.toBeNull());
    expect(picture()?.getAttribute("src")).toBe(
      "/api/v2/artifacts/artifact-screenshot-png/versions/1"
    );
    expect(picture()?.getAttribute("alt")).toBe("");
    expect(links()).toEqual([]);
    expect(within(view.container).getByText("CORE-1 gone-png")).toBeVisible();

    act(() => {
      picture()?.dispatchEvent(new Event("error"));
    });
    expect(links().map((link) => [link.textContent?.trim(), link.getAttribute("href")])).toEqual([
      ["screenshot-png", "/issues/CORE-1/artifacts/screenshot-png?v=1"],
    ]);
  } finally {
    view.unmount();
    getIssueSummary.mockRestore();
    getReferenceTargets.mockRestore();
  }
});

test("a statement is marked as context, with its words and the node they came from", () => {
  const served = passing("c-one");
  const statement = statementNode(
    "r1",
    "The reader reads every word of this statement, which runs past a hundred characters so that nothing about it is cut.",
    [checkNode(served)]
  );
  const askedBy = node({
    children: [statement],
    id: "comment-1",
    text: "Where do I see what proves this?",
    type: "comment",
  });
  const view = drawBody([askedBy], [served]);
  try {
    const card = view.container.querySelector("[data-verification-card]");
    expect(card?.hasAttribute("data-node-context")).toBe(true);
    expect(card?.getAttribute("data-node-id")).toBe(statement.id);
    expect(card?.querySelector("[data-node-words]")?.textContent).toBe(statement.text);
    expect([
      card?.querySelector("[data-node-parent-line]")?.getAttribute("data-parent-type"),
      card?.querySelector("[data-node-parent-line]")?.textContent,
    ]).toEqual(["comment", `${NODE_TYPE_NAMES.comment}${askedBy.text}`]);
  } finally {
    view.unmount();
  }
});

test("a statement's parent line links the node it came from where that node has an address", () => {
  const served = passing("c-one");
  const other = passing("c-two");
  const linked = statementNode("r1", "The reader reaches the comment this came from.", [
    checkNode(served),
  ]);
  const unlinked = statementNode("r2", "The reader reads where this came from.", [
    checkNode(other),
  ]);
  const addressed = node({
    children: [linked],
    id: "comment-1",
    reference: `dispatch://${ISSUE_KEY}/comment/comment-1`,
    text: "Where do I see what proves this?",
    type: "comment",
  });
  const unaddressed = node({
    children: [unlinked],
    id: "comment-2",
    text: "And where do I see this one?",
    type: "comment",
  });
  const view = drawBody([addressed, unaddressed], [served, other]);
  try {
    const withAddress = view.container.querySelector(
      `[data-verification-card][data-node-id="${linked.id}"] [data-node-parent-line]`
    );
    expect([
      withAddress?.getAttribute("data-parent-id"),
      withAddress?.getAttribute("data-parent-type"),
      withAddress?.textContent,
    ]).toEqual([addressed.id, "comment", `${NODE_TYPE_NAMES.comment}${addressed.text}`]);
    expect(
      [...(withAddress?.querySelectorAll<HTMLAnchorElement>("a") ?? [])].map((link) => [
        link.getAttribute("href"),
        link.tabIndex,
        link.textContent,
        link.hasAttribute("data-author-text"),
      ])
    ).toEqual([[`/issues/${ISSUE_KEY}/comments/comment-1`, 0, addressed.text, true]]);

    const withoutAddress = view.container.querySelector(
      `[data-verification-card][data-node-id="${unlinked.id}"] [data-node-parent-line]`
    );
    expect([
      withoutAddress?.getAttribute("data-parent-id"),
      withoutAddress?.getAttribute("data-parent-type"),
      withoutAddress?.textContent,
    ]).toEqual([unaddressed.id, "comment", `${NODE_TYPE_NAMES.comment}${unaddressed.text}`]);
    expect(withoutAddress?.querySelectorAll("a")).toHaveLength(0);
  } finally {
    view.unmount();
  }
});

const UNTITLED: Actor = { id: "0f8e2c4a-1111-4222-8333-444455556666", kind: "session" };

const DELETED_AT = "2026-11-05T12:00:00Z";
const EDITED_AT = "2026-11-05T13:00:00Z";

function deletedComment(id: string, children: readonly TreeNode[] = []): TreeNode {
  return node({
    children,
    deletedAt: DELETED_AT,
    deletedBy: UNTITLED,
    id,
    reference: `dispatch://${ISSUE_KEY}/comment/${id}`,
    text: `${CONTROL_LABELS.post_deleted_by} ${actorLabelText(UNTITLED)} · ${DELETED_AT}`,
    type: "comment",
  });
}

test("a statement's parent line draws a deleted comment as its deleted line, and an edited one with its mark", () => {
  const served = passing("c-one");
  const other = passing("c-two");
  const fromDeleted = statementNode("r1", "The reader reaches the comment this came from.", [
    checkNode(served),
  ]);
  const fromEdited = statementNode("r2", "The reader reads what the comment says now.", [
    checkNode(other),
  ]);
  const edited = node({
    children: [fromEdited],
    editedAt: EDITED_AT,
    id: "comment-2",
    reference: `dispatch://${ISSUE_KEY}/comment/comment-2`,
    text: "Where do I see what proves this?",
    type: "comment",
  });
  const view = drawBody([deletedComment("comment-1", [fromDeleted]), edited], [served, other]);
  try {
    const lineOf = (statement: TreeNode) =>
      view.container.querySelector(
        `[data-verification-card][data-node-id="${statement.id}"] [data-node-parent-line]`
      );
    const linksOf = (line: Element | null) =>
      [...(line?.querySelectorAll<HTMLAnchorElement>("a") ?? [])].map((link) => [
        link.getAttribute("href"),
        link.tabIndex,
      ]);

    const gone = lineOf(fromDeleted);
    const opening = `${CONTROL_LABELS.post_deleted_by} ${CONTROL_LABELS.unnamed_author} · `;
    const deletedLine = gone?.querySelector("a [data-post-deleted]");
    expect(deletedLine?.textContent?.slice(0, opening.length)).toBe(opening);
    expect(gone?.textContent).not.toContain(actorLabelText(UNTITLED));
    expect(gone?.textContent).not.toContain(DELETED_AT);
    expect(linksOf(gone)).toEqual([[`/issues/${ISSUE_KEY}/comments/comment-1`, 0]]);

    const marked = lineOf(fromEdited);
    expect(marked?.querySelector("a")?.textContent).toBe(
      `${edited.text} · ${CONTROL_LABELS.post_edited}`
    );
    expect(linksOf(marked)).toEqual([[`/issues/${ISSUE_KEY}/comments/comment-2`, 0]]);
  } finally {
    view.unmount();
  }
});

function resultsDrawn(view: { readonly container: HTMLElement }) {
  return [...view.container.querySelectorAll("[data-verification-result]")].map((one) => [
    one.getAttribute("data-node-id"),
    one.hasAttribute("data-result-stands"),
  ]);
}

test("a check draws its newest result, folds the rest behind their count, and marks the one that stands", async () => {
  const user = userEvent.setup();
  const busy = check({
    block_id: "c-one",
    pass_stands: { answer: "yes" },
    results: [
      result({ created_at: "2026-11-12T09:00:00Z", id: "oldest", observed: "38 passed" }),
      result({ created_at: "2026-11-14T09:00:00Z", id: "newest", observed: "41 passed" }),
      result({ created_at: "2026-11-13T09:00:00Z", id: "middle", observed: "40 passed" }),
    ],
  });
  const view = drawBody([statementNode("r1", "The page draws it.", [checkNode(busy)])], [busy]);
  try {
    expect(resultsDrawn(view)).toEqual([["newest", true]]);
    expect(
      view.container
        .querySelector("[data-result-stands]")
        ?.textContent?.startsWith(VERIFICATION_WORDS.stands)
    ).toBe(true);
    const earlier = view.container.querySelector("[data-verification-earlier]");
    expect(earlier?.textContent?.replace(/\s+/gu, " ")).toBe(
      `2 ${VERIFICATION_WORDS.earlier_many}`
    );
    expect(earlier?.getAttribute("aria-expanded")).toBe("false");
    await user.click(earlier as Element);
    expect(earlier?.getAttribute("aria-expanded")).toBe("true");
    expect(resultsDrawn(view)).toEqual([
      ["newest", true],
      ["middle", false],
      ["oldest", false],
    ]);
  } finally {
    view.unmount();
  }
});

test.each([
  { folds: "the rest", line: `2 ${VERIFICATION_WORDS.earlier_many}`, older: ["oldest"] },
  { folds: "nothing where no other is left", line: undefined, older: [] },
])(
  "a check that an earlier fail decides draws that fail beside its newest result and folds $folds",
  ({ line, older }) => {
    const failed = check({
      block_id: "c-one",
      pass_stands: { answer: "no" },
      results: [
        ...older.map((id) => result({ created_at: "2026-11-12T09:00:00Z", id })),
        result({ created_at: "2026-11-13T09:00:00Z", failed: 1, id: "fail", verdict: "fail" }),
        result({ commit_sha: OTHER_COMMIT, created_at: "2026-11-14T09:00:00Z", id: "newest" }),
      ],
    });
    const view = drawBody(
      [statementNode("r1", "The page draws it.", [checkNode(failed)])],
      [failed]
    );
    try {
      expect(resultsDrawn(view)).toEqual([
        ["newest", false],
        ["fail", true],
      ]);
      expect(
        view.container
          .querySelector("[data-verification-earlier]")
          ?.textContent?.replace(/\s+/gu, " ")
      ).toBe(line);
    } finally {
      view.unmount();
    }
  }
);

test("a check under a statement keeps the reader's focus and its open earlier results when its newest result changes", async () => {
  const user = userEvent.setup();
  const earlier = result({ created_at: "2026-11-13T09:00:00Z", id: "earlier" });
  const newest = result({ created_at: "2026-11-14T09:00:00Z", id: "newest" });
  const landed = result({
    created_at: "2026-11-15T09:00:00Z",
    id: "landed",
    observed: "42 passed",
  });
  const before = check({ block_id: "c-one", results: [earlier, newest] });
  const after = check({ block_id: "c-one", results: [earlier, newest, landed] });
  const client = testClient();
  const drawn = (block: CheckBlock) =>
    bodyOf([statementNode("r1", "The page draws it.", [checkNode(block)])], [block], {}, client);
  const view = render(drawn(before));
  try {
    const standing = () => {
      const row = view.container.querySelector("[data-verification-check]");
      return {
        earlier: row?.querySelector("[data-verification-earlier]")?.getAttribute("aria-expanded"),
        opened: row?.getAttribute("aria-expanded"),
        results: [...(row?.querySelectorAll("[data-verification-result]") ?? [])].map((one) =>
          one.getAttribute("data-node-id")
        ),
      };
    };
    await user.click(view.container.querySelector("[data-verification-earlier]") as Element);
    const words = view.container.querySelector<HTMLElement>("[data-verification-check-words]");
    act(() => words?.focus());
    expect(document.activeElement).toBe(words);
    expect(standing()).toEqual({
      earlier: "true",
      opened: "true",
      results: ["newest", "earlier"],
    });

    view.rerender(drawn(after));
    expect(view.container.querySelector("[data-verification-check-words]")).toBe(words);
    expect(words?.isConnected).toBe(true);
    expect(document.activeElement).toBe(words);
    expect(standing()).toEqual({
      earlier: "true",
      opened: "true",
      results: ["landed", "newest", "earlier"],
    });
  } finally {
    view.unmount();
  }
});

test("the summary names each check state with how many checks stand in it", () => {
  const met = passing("c-one");
  const failed = failing("c-two");
  const view = drawBody(
    [
      statementNode("r1", "Every check of this one passed.", [checkNode(met)]),
      statementNode("r2", "One check of this one failed.", [checkNode(failed), checkNode(met)]),
    ],
    [met, failed]
  );
  try {
    expect(
      [...view.container.querySelectorAll("[data-check-legend-state]")].map((one) => [
        one.getAttribute("data-check-legend-state"),
        one.querySelector("svg[data-glyph]")?.getAttribute("data-glyph"),
        (one.textContent ?? "").replace(/\s+/gu, " ").trim(),
      ])
    ).toEqual(
      (Object.keys(NODE_STATE_WORDS.check) as CheckState[]).map((state) => [
        state,
        GLYPH_TOKENS.states.check[state],
        `${state === "passed" || state === "failed" ? 1 : 0}${NODE_STATE_WORDS.check[state]}`,
      ])
    );
  } finally {
    view.unmount();
  }
});

test("a chip draws the statements in one state alone, and pressing it again draws them all", async () => {
  const user = userEvent.setup();
  const met = passing("c-one");
  const failed = failing("c-two");
  const view = drawBody(
    [
      statementNode("r1", "Every check of this one passed.", [checkNode(met)]),
      statementNode("r2", "One check of this one failed.", [checkNode(failed)]),
    ],
    [met, failed]
  );
  try {
    expect(textsOf(view, "[data-verification-chip]")).toEqual([
      `${VERIFICATION_WORDS.all} 2`,
      `${VERIFICATION_WORDS.states.met} 1`,
      `${VERIFICATION_WORDS.states.not_met} 1`,
      `${VERIFICATION_WORDS.states.unknown} 0`,
    ]);
    for (const chip of view.container.querySelectorAll("[data-verification-chip]")) {
      expect(chip).toHaveAttribute("data-design-focus");
      expect(chip).toHaveAttribute("data-palette", "page");
      expect(chip).toHaveAttribute("data-page-chrome");
      expect(chip.querySelector("[data-author-text]")?.textContent).toMatch(/^\d$/);
    }
    const metChip = view.container.querySelector('[data-verification-chip="met"]');
    await user.click(metChip as Element);
    expect(
      [...view.container.querySelectorAll("[data-verification-card]")].map((card) =>
        card.getAttribute("data-statement-state")
      )
    ).toEqual(["met"]);
    expect(metChip?.getAttribute("aria-pressed")).toBe("true");

    await user.click(metChip as Element);
    expect(view.container.querySelectorAll("[data-verification-card]")).toHaveLength(2);
    expect(metChip?.getAttribute("aria-pressed")).toBe("false");
  } finally {
    view.unmount();
  }
});

test("a chip whose state holds no statement draws the page's line for it", async () => {
  const user = userEvent.setup();
  const met = passing("c-one");
  const view = drawBody(
    [statementNode("r1", "Every check of this one passed.", [checkNode(met)])],
    [met]
  );
  try {
    const unknown = view.container.querySelector<HTMLButtonElement>(
      '[data-verification-chip="unknown"]'
    );
    expect(textsOf(view, '[data-verification-chip="unknown"]')).toEqual([
      `${VERIFICATION_WORDS.states.unknown} 0`,
    ]);
    expect(view.container.querySelectorAll("[data-verification-chip][disabled]")).toHaveLength(0);
    expect(view.container.querySelectorAll("[data-verification-none]")).toHaveLength(0);

    act(() => view.container.querySelector<HTMLElement>('[data-verification-chip="all"]')?.focus());
    await user.tab();
    await user.tab();
    await user.tab();
    expect(document.activeElement).toBe(unknown);
    await user.keyboard("{Enter}");
    expect(unknown?.getAttribute("aria-pressed")).toBe("true");
    expect(textsOf(view, "[data-verification-none]")).toEqual([
      EMPTY_STATE_LINES.verification_none,
    ]);
    expect(view.container.querySelectorAll("[data-verification-card]")).toHaveLength(0);

    await user.click(unknown as Element);
    expect(unknown?.getAttribute("aria-pressed")).toBe("false");
    expect(view.container.querySelectorAll("[data-verification-card]")).toHaveLength(1);
    expect(view.container.querySelectorAll("[data-verification-none]")).toHaveLength(0);
  } finally {
    view.unmount();
  }
});

test("an issue with no checks and no statements draws the page's own empty line", () => {
  const view = drawBody([], []);
  try {
    expect(textsOf(view, "[data-verification-body]")).toEqual([EMPTY_STATE_LINES.verification]);
  } finally {
    view.unmount();
  }
});

test("a query that matches nothing keeps the summary of the whole issue and says so under it", () => {
  const met = passing("c-one");
  const failed = failing("c-two");
  const loose = passing("c-loose");
  const under = [
    statementNode("r1", "Every check of this one passed.", [checkNode(met)]),
    statementNode("r2", "One check of this one failed.", [checkNode(failed)]),
    statementNode("r3", "Nothing serves this one.", []),
    checkNode(loose),
  ];
  const checks = [met, failed, loose];
  const unfiltered = drawBody(under, checks);
  const filtered = drawBody(under, checks, { query: "zebra quartz" });
  try {
    expect(
      filtered.container.querySelectorAll(
        "[data-verification-card], [data-verification-check], [data-verification-other]"
      )
    ).toHaveLength(0);
    const issueRow = filtered.container.querySelector('[role="tree"] > [data-verification-issue]');
    expect(issueRow?.getAttribute("tabindex")).toBe("0");
    expect(issueRow?.querySelector("[data-verification-summary]")).not.toBeNull();
    for (const selector of [
      "[data-verification-covered]",
      "[data-verification-legend]",
      "[data-verification-check-legend]",
      "[data-verification-commit]",
      "[data-verification-chip]",
    ]) {
      expect(textsOf(filtered, selector), selector).toEqual(textsOf(unfiltered, selector));
    }
    const fills = (drawn: RenderResult) =>
      [...drawn.container.querySelectorAll("[data-verification-bar] > i")].map((fill) =>
        fill.getAttribute("style")
      );
    expect(fills(filtered)).toEqual(fills(unfiltered));
    expect(textsOf(filtered, "[data-verification-covered]")).toEqual([
      `2 ${VERIFICATION_WORDS.of} 3 ${VERIFICATION_WORDS.covered}`,
    ]);
    expect(
      [...filtered.container.querySelectorAll("[data-check-legend-state]")].map((entry) =>
        entry.getAttribute("data-check-legend-state")
      )
    ).toEqual(Object.keys(NODE_STATE_WORDS.check));
    expect(textsOf(filtered, "[data-verification-chip]")).toEqual([
      `${VERIFICATION_WORDS.all} 3`,
      `${VERIFICATION_WORDS.states.met} 1`,
      `${VERIFICATION_WORDS.states.not_met} 1`,
      `${VERIFICATION_WORDS.states.unknown} 1`,
    ]);
    const line = EMPTY_STATE_LINES.no_match;
    const lines = [...filtered.container.querySelectorAll("[data-verification-body] *")].filter(
      (element) =>
        element.textContent === line &&
        ![...element.children].some((child) => child.textContent === line)
    );
    expect(lines).toHaveLength(1);
    expect(lines[0]?.closest("[data-verification-table]")).not.toBeNull();
    expect(lines[0]?.previousElementSibling?.hasAttribute("data-verification-head")).toBe(true);
    expect(unfiltered.container.textContent).not.toContain(line);
  } finally {
    filtered.unmount();
    unfiltered.unmount();
  }

  const empty = drawBody([], [], { query: "zebra quartz" });
  try {
    expect(empty.container.querySelectorAll("[data-node-row]")).toHaveLength(0);
    expect(empty.container.querySelectorAll("[data-verification-table]")).toHaveLength(0);
    expect(textsOf(empty, '[data-verification-body] > [role="tree"]')).toEqual([
      EMPTY_STATE_LINES.verification,
    ]);
  } finally {
    empty.unmount();
  }
});

test("a query that keeps only a result draws it with its check under its statement", async () => {
  const user = userEvent.setup();
  const failure = "Timed out waiting for the zebra column.";
  const cardsOf = (drawn: RenderResult) =>
    [...drawn.container.querySelectorAll("[data-verification-card]")].map((card) => [
      card.getAttribute("data-node-id"),
      [...card.querySelectorAll("[data-verification-check]")].map((row) => [
        row.getAttribute("data-node-id"),
        row.getAttribute("data-verification-row"),
        [...row.querySelectorAll("[data-verification-result] [data-node-words]")].map(
          (words) => words.textContent
        ),
      ]),
    ]);
  const rowsOf = (drawn: RenderResult) =>
    [...drawn.container.querySelectorAll("[data-node-row]")].map((row) =>
      row.getAttribute("data-verification-row")
    );

  const latest = check({
    block_id: "c-one",
    results: [result({ check_block_id: "c-one", id: "result-latest", observed: failure })],
  });
  const statement = statementNode("r1", "The page draws it.", [checkNode(latest)]);
  const latestRow = `${statement.id} ${checkNode(latest).id}`;
  const kept = drawBody([statement], [latest], { query: "zebra" });
  try {
    expect(cardsOf(kept)).toEqual([[statement.id, [[checkNode(latest).id, latestRow, [failure]]]]]);
    expect(rowsOf(kept)).toEqual([ISSUE_KEY, statement.id, latestRow]);
    expect(kept.container.querySelectorAll("[data-verification-loose]")).toHaveLength(0);
    expect(kept.container.querySelectorAll("[data-verification-none]")).toHaveLength(0);
  } finally {
    kept.unmount();
  }

  const thrice = check({
    block_id: "c-two",
    results: [
      result({
        check_block_id: "c-two",
        created_at: "2026-11-12T09:00:00Z",
        id: "result-oldest",
        observed: "40 passed",
      }),
      result({
        check_block_id: "c-two",
        created_at: "2026-11-13T09:00:00Z",
        id: "result-earlier",
        observed: failure,
      }),
      result({ check_block_id: "c-two", created_at: "2026-11-14T09:00:00Z", id: "result-newest" }),
    ],
  });
  const served = statementNode("r2", "The page draws it again.", [checkNode(thrice)]);
  const thriceRow = `${served.id} ${checkNode(thrice).id}`;
  const servedCard = (results: string[]) => [
    [served.id, [[checkNode(thrice).id, thriceRow, results]]],
  ];
  const drawnEarlier = servedCard(["41 passed", failure]);
  const earlier = drawBody([served], [thrice], { query: "zebra" });
  try {
    const line = earlier.container.querySelector("[data-verification-earlier]");
    expect(cardsOf(earlier)).toEqual(drawnEarlier);
    expect(line?.getAttribute("aria-expanded")).toBe("false");
    await user.click(line as Element);
    expect(line?.getAttribute("aria-expanded")).toBe("true");
    expect(cardsOf(earlier)).toEqual(servedCard(["41 passed", failure, "40 passed"]));
    await user.click(line as Element);
    expect(line?.getAttribute("aria-expanded")).toBe("false");
    expect(cardsOf(earlier)).toEqual(drawnEarlier);
  } finally {
    earlier.unmount();
  }

  const client = testClient();
  const typing = render(bodyOf([served], [thrice], {}, client));
  try {
    const row = typing.container.querySelector("[data-verification-check]");
    const earlierOf = () =>
      row?.querySelector("[data-verification-earlier]")?.getAttribute("aria-expanded");
    expect(earlierOf()).toBe("false");
    expect(cardsOf(typing)).toEqual(servedCard(["41 passed"]));
    typing.rerender(bodyOf([served], [thrice], { query: "zebra" }, client));
    expect(typing.container.querySelector("[data-verification-check]")).toBe(row);
    expect(earlierOf()).toBe("false");
    expect(cardsOf(typing)).toEqual(drawnEarlier);
  } finally {
    typing.unmount();
  }
});

test("a check that serves no statement, and a node an address named, are drawn", () => {
  const loose = passing("c-loose");
  const named = node({ id: "comment-1", text: "A comment an address named.", type: "comment" });
  const view = drawBody(
    [statementNode("r1", "The page draws it.", []), checkNode(loose), named],
    [loose],
    {
      named: [named.id],
    }
  );
  try {
    expect(textsOf(view, "[data-verification-loose] [data-node-words]")).toEqual([
      "The page draws c-loose.",
      "41 passed",
    ]);
    expect(textsOf(view, "[data-verification-loose] span[data-node-state]")).toEqual([
      NODE_STATE_WORDS.check.passed,
    ]);
    expect(
      [...view.container.querySelectorAll("[data-verification-other]")].map((drawn) => [
        drawn.getAttribute("data-node-type"),
        drawn.querySelector("[data-node-words]")?.textContent,
      ])
    ).toEqual([["comment", named.text]]);
  } finally {
    view.unmount();
  }
});

test("a deleted comment an address named draws its deleted line, and an edited one its words and its mark", () => {
  const gone = deletedComment("comment-1");
  const edited = node({
    editedAt: EDITED_AT,
    id: "comment-2",
    reference: `dispatch://${ISSUE_KEY}/comment/comment-2`,
    text: "A comment its author edited.",
    type: "comment",
  });
  const unedited = node({ id: "comment-3", text: "A comment nobody edited.", type: "comment" });
  const view = drawBody(
    [statementNode("r1", "The page draws it.", []), gone, edited, unedited],
    [],
    { named: [gone.id, edited.id, unedited.id] }
  );
  try {
    const rowOf = (other: TreeNode) =>
      view.container.querySelector(`[data-verification-other][data-node-id="${other.id}"]`);

    const deletedRow = rowOf(gone);
    const opening = `${CONTROL_LABELS.post_deleted_by} ${CONTROL_LABELS.unnamed_author} · `;
    const deletedLine = deletedRow?.querySelector("[data-node-words] [data-post-deleted]");
    expect(deletedLine?.textContent?.slice(0, opening.length)).toBe(opening);
    expect(deletedRow?.textContent).not.toContain(actorLabelText(UNTITLED));
    expect(deletedRow?.textContent).not.toContain(DELETED_AT);

    const editedRow = rowOf(edited);
    expect(editedRow?.querySelector("[data-node-words]")?.textContent).toBe(edited.text);
    const mark = editedRow?.querySelector("[data-node-edited]");
    expect([mark?.textContent, mark?.hasAttribute("data-page-chrome")]).toEqual([
      ` · ${CONTROL_LABELS.post_edited}`,
      true,
    ]);
    expect(mark?.closest("[data-node-words]")).toBeNull();
    expect(rowOf(unedited)?.querySelector("[data-node-edited]")).toBeNull();
  } finally {
    view.unmount();
  }
});

test("the view's tree holds the issue's row first, and only it is a tab stop", () => {
  const met = passing("c-one");
  const loose = passing("c-loose");
  const named = node({ id: "comment-1", text: "A comment an address named.", type: "comment" });
  const view = drawBody(
    [
      statementNode("r1", "The page draws it.", [checkNode(met)]),
      statementNode("r2", "Nothing serves this one.", []),
      checkNode(loose),
      named,
    ],
    [met, loose],
    { named: [named.id] }
  );
  try {
    const body = view.container.querySelector("[data-verification-body]");
    const trees = view.container.querySelectorAll('[role="tree"]');
    expect(trees).toHaveLength(1);
    const tree = trees[0];
    expect(body?.childElementCount).toBe(1);
    expect(body?.firstElementChild).toBe(tree);
    expect(tree?.getAttribute("aria-label")).toBe(CONTROL_LABELS.tree);
    expect(tree?.getAttribute("tabindex")).toBe("-1");

    const rows = [...view.container.querySelectorAll('[role="treeitem"]')];
    const issueRow = rows[0];
    expect(tree?.firstElementChild).toBe(issueRow);
    expect(issueRow?.hasAttribute("data-verification-issue")).toBe(true);
    expect(issueRow?.hasAttribute("data-node-row")).toBe(true);
    expect(issueRow?.getAttribute("data-node-id")).toBe(ISSUE_KEY);
    expect(issueRow?.getAttribute("aria-level")).toBe("1");
    expect(issueRow?.getAttribute("tabindex")).toBe("0");
    expect(issueRow?.querySelector("[data-verification-summary]")).not.toBeNull();
    expect(issueRow?.querySelector("[data-verification-chips]")).not.toBeNull();
    expect(
      rows
        .slice(1)
        .map((row) => [
          row.getAttribute("data-node-type"),
          row.getAttribute("aria-level"),
          row.getAttribute("tabindex"),
          row.hasAttribute("data-node-row"),
        ])
    ).toEqual([
      ["requirement", "1", "-1", true],
      ["check", "2", "-1", true],
      ["requirement", "1", "-1", true],
      ["check", "1", "-1", true],
      ["comment", "1", "-1", true],
    ]);
    const served = rows[1];
    expect(served?.querySelectorAll('[role="group"]')).toHaveLength(1);
    expect(served?.querySelector('[role="group"] > [role="treeitem"]')).toBe(rows[2] ?? null);
    expect(served?.getAttribute("aria-expanded")).toBe("true");
    expect(rows[3]?.querySelectorAll('[role="group"]')).toHaveLength(0);
    expect(rows[3]?.hasAttribute("aria-expanded")).toBe(false);
    expect(view.container.querySelectorAll("[data-row-key]")).toHaveLength(0);
  } finally {
    view.unmount();
  }

  const empty = drawBody([], []);
  try {
    expect(empty.container.querySelectorAll("[data-node-row]")).toHaveLength(0);
    expect(textsOf(empty, '[data-verification-body] > [role="tree"]')).toEqual([
      EMPTY_STATE_LINES.verification,
    ]);
  } finally {
    empty.unmount();
  }

  const waiting = drawBody([statementNode("r1", "The page draws it.", [checkNode(met)])], [met], {
    reads: { state: "waiting" },
  });
  try {
    const tree = waiting.container.querySelector('[data-verification-body] > [role="tree"]');
    expect(tree).not.toBeNull();
    expect(tree?.childElementCount).toBe(0);
    expect(textsOf(waiting, "[data-verification-body]")).toEqual([""]);
    expect(waiting.container.querySelectorAll("[data-node-row]")).toHaveLength(0);
    expect(waiting.container.querySelector("[data-verification-body]")?.childElementCount).toBe(1);
    expect(waiting.container.querySelectorAll("[data-verification-unreadable]")).toHaveLength(0);
  } finally {
    waiting.unmount();
  }
});

test("a read that fails before it first answers says so with a Retry, for each of the view's three reads", async () => {
  const user = userEvent.setup();
  const met = passing("c-one");
  const statements = [statementNode("r1", "The page draws it.", [checkNode(met)])];
  const words: Readonly<Record<VerificationRead, string>> = {
    blocks: STATE_LINES.verification_unreadable,
    coverage: STATE_LINES.coverage_unreadable,
    results: STATE_LINES.results_unreadable,
  };
  expect([words.coverage, words.results, words.blocks]).toEqual([
    "Could not load which checks serve each statement.",
    "Could not load the checks' results.",
    "Could not load the verification document.",
  ]);
  const linesOf = (drawn: RenderResult) =>
    [...drawn.container.querySelectorAll<HTMLElement>("[data-verification-unreadable]")].map(
      (line) => [
        line.getAttribute("data-verification-unreadable"),
        within(line).getByRole("alert").textContent,
        within(line)
          .getAllByRole("button")
          .map((button) => button.textContent),
      ]
    );
  const treeOf = (drawn: RenderResult) => {
    const last = drawn.container.querySelector("[data-verification-body]")?.lastElementChild;
    return {
      cards: drawn.container.querySelectorAll("[data-verification-card]").length,
      children: last?.childElementCount,
      lineInside: last?.querySelector('[role="alert"]') !== null,
      role: last?.getAttribute("role"),
      rows: drawn.container.querySelectorAll("[data-node-row]").length,
      trees: drawn.container.querySelectorAll('[role="tree"]').length,
    };
  };
  const emptyTree = { cards: 0, children: 0, lineInside: false, role: "tree", rows: 0, trees: 1 };

  for (const read of ["coverage", "results", "blocks"] as const) {
    const retried: VerificationRead[] = [];
    const view = drawBody(statements, [met], { reads: refusedReads(retried, read) });
    try {
      expect(linesOf(view)).toEqual([[read, words[read], ["Retry"]]]);
      expect(treeOf(view)).toEqual(emptyTree);
      await user.click(within(view.container).getByRole("button", { name: "Retry" }));
      expect(retried).toEqual([read]);
    } finally {
      view.unmount();
    }
  }

  const retried: VerificationRead[] = [];
  const all = drawBody(statements, [met], {
    reads: refusedReads(retried, "coverage", "results", "blocks"),
  });
  try {
    expect(linesOf(all)).toEqual([
      ["coverage", words.coverage, ["Retry"]],
      ["results", words.results, ["Retry"]],
      ["blocks", words.blocks, ["Retry"]],
    ]);
    expect(treeOf(all)).toEqual(emptyTree);
    const [coverage, results, blocks] = [
      ...all.container.querySelectorAll<HTMLElement>("[data-verification-unreadable]"),
    ].map((line) => within(line).getByRole("button", { name: "Retry" }));
    await user.click(blocks);
    await user.click(coverage);
    await user.click(results);
    expect(retried).toEqual(["blocks", "coverage", "results"]);
  } finally {
    all.unmount();
  }
});

test("a failed read's alert is drawn again for each refusal, and not when its run pauses with no new refusal", () => {
  const met = passing("c-one");
  const statements = [statementNode("r1", "The page draws it.", [checkNode(met)])];
  const retry = () => undefined;
  const refused = (failure: number, retrying: boolean): VerificationReads => ({
    failed: { coverage: { failure, hashes: [], retry, retrying } },
    state: "failed",
  });
  const client = testClient();
  const view = render(bodyOf(statements, [met], { reads: refused(1, true) }, client));
  const alert = () =>
    view.container.querySelector('[data-verification-unreadable="coverage"] [role="alert"]');
  try {
    const first = alert();
    expect(first, "the refused coverage read's line drew no alert").not.toBeNull();
    view.rerender(bodyOf(statements, [met], { reads: refused(1, false) }, client));
    expect(alert(), "a run that paused with no new refusal drew the line's alert again").toBe(
      first
    );
    view.rerender(bodyOf(statements, [met], { reads: refused(2, false) }, client));
    expect(alert(), "a new refusal left the line's old alert in place").not.toBe(first);
  } finally {
    view.unmount();
  }
});

test("Enter on a Retry keeps the focus in the view: on the next refused read's Retry, on the empty tree while the read is out, on its Retry when refused again, and on the issue's row once it answers", async () => {
  const user = userEvent.setup();
  const met = passing("c-one");
  const statements = [statementNode("r1", "The page draws it.", [checkNode(met)])];
  const retried: VerificationRead[] = [];
  const failed = (...reads: VerificationRead[]) => refusedReads(retried, ...reads);
  const client = testClient();
  const view = render(
    bodyOf(statements, [met], { reads: failed("coverage", "blocks"), staged: true }, client)
  );
  const redraw = (reads: VerificationReads) =>
    redrawStaged(view, bodyOf(statements, [met], { reads, staged: true }, client));
  const retryOf = (read: VerificationRead) =>
    within(
      view.container.querySelector<HTMLElement>(
        `[data-verification-unreadable="${read}"]`
      ) as HTMLElement
    ).getByRole("button", { name: "Retry" });
  const tree = () => view.container.querySelector('[role="tree"]');
  try {
    act(() => retryOf("coverage").focus());
    await user.keyboard("{Enter}");
    expect(retried).toEqual(["coverage"]);
    await redraw(failed("blocks"));
    expect(document.activeElement, "the focus left the view with coverage's line").toBe(
      retryOf("blocks")
    );
    await user.keyboard("{Enter}");
    expect(retried).toEqual(["coverage", "blocks"]);
    await redraw({ state: "waiting" });
    expect(document.activeElement).not.toBe(document.body);
    expect(document.activeElement, "the focus left the view while the read is out").toBe(tree());
    await redraw(failed("blocks"));
    expect(document.activeElement, "the read refused again left the focus on the tree").toBe(
      retryOf("blocks")
    );
    await user.keyboard("{Enter}");
    expect(retried).toEqual(["coverage", "blocks", "blocks"]);
    await redraw({ state: "waiting" });
    expect(document.activeElement).toBe(tree());
    await redraw({ state: "answered" });
    expect(document.activeElement, "the rows that came left the focus on the tree").toBe(
      view.container.querySelector("[data-verification-issue]")
    );
  } finally {
    view.unmount();
  }
});

test("the failed reads' lines stand in the body's own order whatever order they are given in, and the focus moves from the first to the next", async () => {
  const user = userEvent.setup();
  const met = passing("c-one");
  const statements = [statementNode("r1", "The page draws it.", [checkNode(met)])];
  const retried: VerificationRead[] = [];
  const client = testClient();
  const view = render(
    bodyOf(
      statements,
      [met],
      { reads: refusedReads(retried, "blocks", "results", "coverage"), staged: true },
      client
    )
  );
  const lines = () =>
    [...view.container.querySelectorAll("[data-verification-unreadable]")].map((line) =>
      line.getAttribute("data-verification-unreadable")
    );
  const retryOf = (read: VerificationRead) =>
    within(
      view.container.querySelector<HTMLElement>(
        `[data-verification-unreadable="${read}"]`
      ) as HTMLElement
    ).getByRole("button", { name: "Retry" });
  try {
    expect(lines(), "the lines stand in the order the reads were given in").toEqual([
      "coverage",
      "results",
      "blocks",
    ]);
    const [first] = within(view.container).getAllByRole("button", { name: "Retry" });
    expect(first, "the first Retry is another read's than coverage's").toBe(retryOf("coverage"));
    act(() => first?.focus());
    await user.keyboard("{Enter}");
    expect(retried).toEqual(["coverage"]);
    await redrawStaged(
      view,
      bodyOf(
        statements,
        [met],
        { reads: refusedReads(retried, "blocks", "results"), staged: true },
        client
      )
    );
    expect(lines(), "the lines left stand in the order the reads were given in").toEqual([
      "results",
      "blocks",
    ]);
    expect(document.activeElement, "the focus moved elsewhere than the next line's Retry").toBe(
      retryOf("results")
    );
  } finally {
    view.unmount();
  }
});

test("a refused read's line that leaves with no press keeps the focus in the view: on the empty tree while the read is out, on its Retry when refused again, and on the issue's row once it answers", async () => {
  const met = passing("c-one");
  const statements = [statementNode("r1", "The page draws it.", [checkNode(met)])];
  const refused = refusedReads([], "results");
  const client = testClient();
  const view = render(bodyOf(statements, [met], { reads: refused, staged: true }, client));
  const redraw = (reads: VerificationReads) =>
    redrawStaged(view, bodyOf(statements, [met], { reads, staged: true }, client));
  const retry = () =>
    within(
      view.container.querySelector<HTMLElement>(
        '[data-verification-unreadable="results"]'
      ) as HTMLElement
    ).getByRole("button", { name: "Retry" });
  try {
    act(() => retry().focus());
    expect(document.activeElement).toBe(retry());
    await redraw({ state: "waiting" });
    expect(document.activeElement, "the focus left the view while the read is out").toBe(
      view.container.querySelector('[role="tree"]')
    );
    await redraw(refused);
    expect(document.activeElement, "the read refused again left the focus on the tree").toBe(
      retry()
    );
    await redraw({ state: "answered" });
    expect(document.activeElement, "the read that answered left the focus off the view").toBe(
      view.container.querySelector("[data-verification-issue]")
    );
  } finally {
    view.unmount();
  }
});

test("with a read refused, the view's tree gives its focus to that read's Retry", () => {
  const met = passing("c-one");
  const statements = [statementNode("r1", "The page draws it.", [checkNode(met)])];
  const refused = drawBody(statements, [met], { reads: refusedReads([], "results"), staged: true });
  try {
    const tree = refused.container.querySelector<HTMLElement>('[role="tree"]');
    act(() => tree?.focus());
    expect(document.activeElement, "the focused tree kept the focus with a read refused").toBe(
      within(
        refused.container.querySelector<HTMLElement>(
          '[data-verification-unreadable="results"]'
        ) as HTMLElement
      ).getByRole("button", { name: "Retry" })
    );
  } finally {
    refused.unmount();
  }

  const client = testClient();
  const drawn = render(bodyOf(statements, [met], { staged: true }, client));
  try {
    const tree = drawn.container.querySelector<HTMLElement>('[role="tree"]');
    act(() => tree?.focus());
    expect(
      document.activeElement,
      "a tree with rows gave the focus a click on its headings gave it to a row"
    ).toBe(tree);
  } finally {
    drawn.unmount();
  }
});

async function retried(
  refused: "coverage" | "results"
): Promise<{ asked: Record<VerificationRead, number>; reads: VerificationReads }> {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const blocksRead = spyOn(api, "getArtifactBlocks").mockRejectedValue(
    new Error("The blocks read was asked.")
  );
  const coverageRead = spyOn(api, "getIssueCoverage").mockResolvedValue(NO_COVERAGE);
  const resultsRead = spyOn(api, "getIssueResults").mockResolvedValue(NO_RESULTS);
  if (refused === "coverage") coverageRead.mockRejectedValueOnce(new Error("Refused."));
  else resultsRead.mockRejectedValueOnce(new Error("Refused."));
  const wrapper = ({ children }: { children: ReactNode }) => (
    <QueryClientProvider client={client}>{children}</QueryClientProvider>
  );
  const hook = renderHook(() => useVerificationReads(ISSUE_KEY), { wrapper });
  try {
    await waitFor(() => expect(hook.result.current.reads.state).toBe("failed"));
    const before = hook.result.current.reads;
    const failed = before.state === "failed" ? before.failed : undefined;
    expect(Object.keys(failed ?? {})).toEqual([refused]);
    act(() => failed?.[refused]?.retry());
    await act(() => Bun.sleep(20));
    return {
      asked: {
        blocks: blocksRead.mock.calls.length,
        coverage: coverageRead.mock.calls.length,
        results: resultsRead.mock.calls.length,
      },
      reads: hook.result.current.reads,
    };
  } finally {
    hook.unmount();
    blocksRead.mockRestore();
    coverageRead.mockRestore();
    resultsRead.mockRestore();
    client.clear();
  }
}

test("the Retry of a refused coverage read asks the coverage read again and no other", async () => {
  const { asked, reads } = await retried("coverage");
  expect(asked, "the Retry asked another read than the coverage").toEqual({
    blocks: 0,
    coverage: 2,
    results: 1,
  });
  expect(reads).toEqual({ state: "answered" });
});

test("the Retry of a refused results read asks the results read again and no other", async () => {
  const { asked, reads } = await retried("results");
  expect(asked, "the Retry asked another read than the results").toEqual({
    blocks: 0,
    coverage: 1,
    results: 2,
  });
  expect(reads).toEqual({ state: "answered" });
});

interface RefusedCoverage {
  readonly coverageRead: Mock<typeof api.getIssueCoverage>;
  readonly hook: RenderHookResult<{ readonly reads: VerificationReads }, unknown>;
  readonly restore: () => void;
}

async function refusedCoverage(): Promise<RefusedCoverage> {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const coverageRead = spyOn(api, "getIssueCoverage").mockResolvedValue(NO_COVERAGE);
  coverageRead.mockRejectedValueOnce(new Error("Refused."));
  const resultsRead = spyOn(api, "getIssueResults").mockResolvedValue(NO_RESULTS);
  const wrapper = ({ children }: { children: ReactNode }) => (
    <QueryClientProvider client={client}>{children}</QueryClientProvider>
  );
  const hook = renderHook(() => useVerificationReads(ISSUE_KEY), { wrapper });
  const restore = () => {
    hook.unmount();
    coverageRead.mockRestore();
    resultsRead.mockRestore();
    client.clear();
  };
  try {
    await waitFor(() => expect(hook.result.current.reads.state).toBe("failed"));
  } catch (error) {
    restore();
    throw error;
  }
  return { coverageRead, hook, restore };
}

test("a refused read asked again reads as failed, with its Retry running, while the new request is out, and as answered once it answers", async () => {
  const { coverageRead, hook, restore } = await refusedCoverage();
  try {
    const refused = hook.result.current.reads;
    expect(refused, "the refused coverage read does not read as failed, its Retry at rest").toEqual(
      {
        failed: {
          coverage: {
            error: expect.any(Error),
            failure: 1,
            hashes: [hashKey(issueCoverageQuery(ISSUE_KEY).queryKey)],
            retry: expect.any(Function),
            retrying: false,
          },
        },
        state: "failed",
      }
    );
    const again = Promise.withResolvers<IssueCoverage>();
    coverageRead.mockReturnValueOnce(again.promise);
    act(() => (refused.state === "failed" ? refused.failed.coverage?.retry() : undefined));
    await waitFor(() => expect(coverageRead).toHaveBeenCalledTimes(2));
    await waitFor(() =>
      expect(
        hook.result.current.reads,
        "the coverage read asked again does not read as failed, its Retry running, while its request is out"
      ).toEqual({
        failed: {
          coverage: {
            error: null,
            failure: 1,
            hashes: [hashKey(issueCoverageQuery(ISSUE_KEY).queryKey)],
            retry: expect.any(Function),
            retrying: true,
          },
        },
        state: "failed",
      })
    );
    await act(async () => {
      again.resolve(NO_COVERAGE);
      await again.promise;
    });
    await waitFor(() =>
      expect(
        hook.result.current.reads,
        "the coverage read that answered does not read as answered"
      ).toEqual({ state: "answered" })
    );
  } finally {
    restore();
  }
});

test("a refused read asked again while the browser is offline still reads as failed, and as answered once the browser is back and the read answers", async () => {
  const { coverageRead, hook, restore } = await refusedCoverage();
  try {
    const refused = hook.result.current.reads;
    act(() => onlineManager.setOnline(false));
    await onFakeClock(async () => {
      act(() => (refused.state === "failed" ? refused.failed.coverage?.retry() : undefined));
      await jump(20);
    });
    expect(
      hook.result.current.reads,
      "the coverage read asked again while the browser is offline does not still read as failed"
    ).toEqual({
      failed: {
        coverage: {
          error: null,
          failure: 1,
          hashes: [hashKey(issueCoverageQuery(ISSUE_KEY).queryKey)],
          retry: expect.any(Function),
          retrying: true,
        },
      },
      state: "failed",
    });
    expect(
      coverageRead,
      "the coverage read was asked again while the browser is offline"
    ).toHaveBeenCalledTimes(1);
    act(() => onlineManager.setOnline(true));
    await waitFor(() =>
      expect(
        hook.result.current.reads,
        "the coverage read that answered once the browser was back does not read as answered"
      ).toEqual({ state: "answered" })
    );
  } finally {
    onlineManager.setOnline(true);
    restore();
  }
});

test("an agent that recorded a result is named by its role's word", async () => {
  const user = userEvent.setup();
  const byAgent = check({
    block_id: "c-agent",
    results: [
      result({
        actor: {
          id: "session-9",
          kind: "session",
          origin: { session_title: "Legion tester · ACME-1" },
        },
        check_block_id: "c-agent",
        id: "by-agent",
      }),
    ],
  });
  const byPerson = check({
    block_id: "c-person",
    results: [
      result({ actor: { id: "alice", kind: "user" }, check_block_id: "c-person", id: "by-person" }),
    ],
  });
  const byNobody = check({
    block_id: "c-nobody",
    results: [result({ actor: undefined, check_block_id: "c-nobody", id: "by-nobody" })],
  });
  const view = drawBody(
    [
      statementNode("r1", "Three checks serve it.", [
        checkNode(byAgent),
        checkNode(byPerson),
        checkNode(byNobody),
      ]),
    ],
    [byAgent, byPerson, byNobody]
  );
  try {
    expect(
      Object.fromEntries(
        [...view.container.querySelectorAll("[data-verification-result]")].map((drawn) => [
          drawn.getAttribute("data-node-id"),
          drawn.querySelector("[data-node-author]")?.textContent,
        ])
      )
    ).toEqual({
      "by-agent": "tester",
      "by-nobody": CONTROL_LABELS.unknown_author,
      "by-person": "alice",
    });
    for (const words of view.container.querySelectorAll("[data-verification-check-words]")) {
      await user.click(words);
    }
    expect(
      [...view.container.querySelectorAll("[data-verification-check]")].map((row) =>
        row.getAttribute("aria-expanded")
      )
    ).toEqual(["true", "true", "true"]);
    expect(view.container.querySelectorAll("[data-node-body]")).toHaveLength(6);
    const drawn = view.container.querySelector("[data-verification-body]")?.textContent ?? "";
    expect(drawn).not.toContain("ACME-1");
    expect(drawn).not.toContain("Legion");
    expect(textsOf(view, "[data-node-author]").filter((name) => name.includes("·"))).toEqual([]);
  } finally {
    view.unmount();
  }
});

test("a check's words draw their links from the results read's tree", async () => {
  const user = userEvent.setup();
  const summary = readsCore2();
  const linked = check({ block_id: "c-one", text: LINKED_WORDS });
  const view = drawBody(
    [statementNode("r1", "The page draws it.", [linkedCheckNode(linked)])],
    [linked]
  );
  try {
    const card = view.container.querySelector("[data-verification-check]");
    const words = view.container.querySelector("[data-verification-check-words]");
    const runbook = await waitFor(() => {
      const found = words?.querySelector<HTMLElement>('a[href="https://example.com/runbook"]');
      expect(found ?? null).not.toBeNull();
      const core2 = words?.querySelector('a[data-row-reference="dispatch://CORE-2"]');
      expect(core2?.textContent).toBe(" CORE-2");
      expect(core2?.getAttribute("aria-label")).toBe("CORE-2, In progress, Drain the queue");
      expect(
        core2?.querySelector("svg[data-status-glyph]")?.getAttribute("data-status-glyph")
      ).toBe("in_progress");
      return found as HTMLElement;
    });
    expect(view.container.textContent).not.toContain("dispatch://");
    expect(view.container.querySelectorAll("button a")).toHaveLength(0);

    view.container.addEventListener("click", (event) => event.preventDefault());
    await user.click(runbook);
    act(() => runbook.blur());
    expect(card?.getAttribute("aria-expanded")).toBe("false");
    expect(view.container.querySelectorAll("[data-node-body]")).toHaveLength(0);
  } finally {
    summary.mockRestore();
    view.unmount();
  }
});

test("a statement's parent line reads a reference as its target's name, and as its author's words until it resolves", async () => {
  const address = "dispatch://CORE-2/spec#b-r1";
  const words = `See ${address} first.`;
  const name = "the queue's drain";
  const getReferences = spyOn(api, "getReferences").mockImplementation(() => new Promise(() => {}));
  const served = passing("c-one");
  const statement = statementNode("r1", "The page draws it.", [checkNode(served)]);
  const parent = node({ children: [statement], id: "comment-1", text: words, type: "comment" });
  const client = testClient();
  const drawn = (published: PublishedReferences) =>
    bodyOf([parent], [served], { published }, client);
  const view = render(drawn(publishedNames(new Map(), { asked: [address] })));
  const line = () => view.container.querySelector("[data-node-parent-line]")?.textContent;
  try {
    expect(line(), "the parent line drew the reference before its name came").toBe(
      `${NODE_TYPE_NAMES.comment}${words}`
    );
    expect(
      getReferences,
      "the parent line read the reference the page asks for"
    ).not.toHaveBeenCalled();
    view.rerender(drawn(publishedNames(new Map([[address, name]]))));
    await waitFor(() =>
      expect(line(), "the parent line did not name the target").toBe(
        `${NODE_TYPE_NAMES.comment}See ${name} first.`
      )
    );
    expect(
      getReferences,
      "the parent line read the reference the page named"
    ).not.toHaveBeenCalled();
  } finally {
    getReferences.mockRestore();
    view.unmount();
  }
});

test("a row of the view waits on the page's read for a reference the page asks for", async () => {
  const address = "dispatch://CORE-2/spec#b-r1";
  const words = `See ${address} first.`;
  const name = "the queue's drain";
  const getReferences = spyOn(api, "getReferences").mockImplementation(() => new Promise(() => {}));
  const served = passing("c-one");
  const statement = statementNode("r1", words, [checkNode(served)]);
  const client = testClient();
  const drawn = (published: PublishedReferences) =>
    bodyOf([statement], [served], { published }, client);
  const view = render(drawn(publishedNames(new Map(), { asked: [address] })));
  const statementWords = () =>
    view.container.querySelector("[data-verification-card] [data-node-words]")?.textContent ?? "";
  try {
    await waitFor(() =>
      expect(statementWords()).toContain(`See ${NODE_TYPE_NAMES.document} first.`)
    );
    expect(getReferences, "a row read the reference the page asks for").not.toHaveBeenCalled();
    view.rerender(drawn(publishedNames(new Map([[address, name]]))));
    await waitFor(() => expect(statementWords()).toContain(`See ${name} first.`));
    expect(getReferences, "a row read the reference the page named").not.toHaveBeenCalled();
  } finally {
    getReferences.mockRestore();
    view.unmount();
  }
});

test("a check under two statements names the other by its words with no mark of markdown", async () => {
  const summary = readsCore2();
  const twice = passing("c-one");
  const thrice = passing("c-two");
  const pictured = passing("c-three");
  const counted = passing("c-four");
  const read = (statement: TreeNode): TreeNode => ({
    ...statement,
    tree: displayTree(statement.text),
  });
  const plain = read(statementNode("r1", "The page draws it."));
  const marked = read(
    statementNode("r2", "**Do** `x` dispatch://CORE-2 now, then the rest of it, in order.")
  );
  const picture = read(statementNode("r3", "![](https://example.com/shot.png)"));
  const numbered = read(statementNode("r4", "1\\. Stand the page up first."));
  const stranger = read(statementNode("r9", "A statement this view does not draw."));
  const all = [plain, marked, picture, numbered, stranger];
  const reads = blockReads(issueDetails(), all);
  const { chipOf } = treeContext(reads);
  const under = (block: CheckBlock, others: readonly TreeNode[]): TreeNode => ({
    ...checkNode(block),
    alsoUnder: others.map((other) => chipOf(other.reference ?? "")),
  });
  const view = drawBody(
    [
      {
        ...plain,
        children: [
          under(twice, [marked]),
          under(thrice, [picture, marked, stranger]),
          under(pictured, [picture]),
          under(counted, [numbered]),
        ],
      },
      { ...marked, children: [under(twice, [plain]), under(thrice, [plain, picture])] },
      { ...picture, children: [under(thrice, [plain, marked]), under(pictured, [plain])] },
      { ...numbered, children: [under(counted, [plain])] },
    ],
    [twice, thrice, pictured, counted],
    { published: publishedStatements(all, reads) }
  );
  try {
    const trailOf = (statement: TreeNode, block: CheckBlock) => {
      const trails = view.container.querySelectorAll(
        `[data-verification-card][data-node-id="${statement.id}"] [data-verification-check][data-node-id="${checkNode(block).id}"] [data-node-trail]`
      );
      return [...trails].map((trail) => ({
        names: [...trail.querySelectorAll("[data-node-chip]")].map((chip) =>
          (chip.textContent ?? "").replace(/^, /u, "")
        ),
        text: trail.textContent,
      }));
    };
    const [first] = trailOf(plain, twice);
    const named = first?.names[0] ?? "";
    expect(first?.names).toHaveLength(1);
    expect(named, `"Also under" names r2 by no words: "${named}"`).not.toBe("");
    expect(named, `"Also under" draws a backtick: "${named}"`).not.toContain("`");
    expect(named, `"Also under" draws an asterisk: "${named}"`).not.toContain("*");
    expect(named, `"Also under" draws an address: "${named}"`).not.toContain("dispatch://");
    expect(
      named.length,
      `"Also under" names r2 by more than 32 characters: "${named}"`
    ).toBeLessThanOrEqual(32);
    expect(named).toBe("Do x CORE-2 now, then the rest…");
    expect(trailOf(plain, twice)).toEqual([
      { names: [named], text: `${CONTROL_LABELS.also_under} ${named}` },
    ]);
    expect(trailOf(marked, twice)).toEqual([
      { names: [plain.text], text: `${CONTROL_LABELS.also_under} ${plain.text}` },
    ]);
    expect(trailOf(plain, thrice)).toEqual([
      { names: [named], text: `${CONTROL_LABELS.also_under} ${named}` },
    ]);
    expect(trailOf(marked, thrice)).toEqual([
      { names: [plain.text], text: `${CONTROL_LABELS.also_under} ${plain.text}` },
    ]);
    expect(trailOf(picture, thrice)).toEqual([
      {
        names: [plain.text, named],
        text: `${CONTROL_LABELS.also_under} ${plain.text}, ${named}`,
      },
    ]);
    expect(trailOf(plain, pictured)).toEqual([]);
    expect(trailOf(picture, pictured)).toEqual([
      { names: [plain.text], text: `${CONTROL_LABELS.also_under} ${plain.text}` },
    ]);
    expect(trailOf(plain, counted)).toEqual([
      {
        names: ["1. Stand the page up first."],
        text: `${CONTROL_LABELS.also_under} 1. Stand the page up first.`,
      },
    ]);
    expect(trailOf(numbered, counted)).toEqual([
      { names: [plain.text], text: `${CONTROL_LABELS.also_under} ${plain.text}` },
    ]);
    await waitFor(() =>
      expect(
        view.container.querySelector("[data-verification-body]")?.textContent ?? ""
      ).not.toContain("dispatch://")
    );
  } finally {
    summary.mockRestore();
    view.unmount();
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

test("each control of the view is a tab stop", async () => {
  const user = userEvent.setup();
  const summary = readsCore2();
  const linked = check({
    block_id: "c-one",
    results: [
      result({ created_at: "2026-11-13T09:00:00Z", id: "earlier" }),
      result({ created_at: "2026-11-14T09:00:00Z", id: "newest" }),
    ],
    text: LINKED_WORDS,
  });
  const plain = passing("c-two");
  const noted = "See [the notes](https://example.com/notes) first.";
  const named = node({ id: "comment-1", text: noted, tree: displayTree(noted), type: "comment" });
  const long = Array.from({ length: 60 }, (_unused, at) => `word${at + 1}`).join(" ");
  const restore = layOut(9600);
  const near = installIntersectionObserver();
  try {
    const view = drawBody(
      [statementNode("r1", long, [linkedCheckNode(linked), checkNode(plain)]), named],
      [linked, plain],
      { named: [named.id] }
    );
    try {
      await measureNearWords(near);
      expect(
        [...view.container.querySelectorAll("[data-verification-issue], [data-verification-chip]")]
          .slice(0, 2)
          .map((drawn) =>
            drawn.hasAttribute("data-verification-issue")
              ? "issue"
              : drawn.getAttribute("data-verification-chip")
          )
      ).toEqual(["issue", "all"]);

      const chips = [...view.container.querySelectorAll<HTMLElement>("[data-verification-chip]")];
      expect(chips).toHaveLength(4);
      const more = view.container.querySelector<HTMLElement>(
        "[data-verification-card] [data-node-more]"
      );
      expect(more?.textContent?.startsWith(CONTROL_LABELS.read_more)).toBe(true);
      const words = [
        ...view.container.querySelectorAll<HTMLElement>("[data-verification-check-words]"),
      ];
      expect(words).toHaveLength(2);

      await user.click(words[0] as Element);
      act(() => words[0]?.blur());
      expect(
        [...view.container.querySelectorAll("[data-verification-check]")].map((row) =>
          row.getAttribute("aria-expanded")
        )
      ).toEqual(["true", "false"]);
      const links = await waitFor(() => {
        expect(
          words[0]?.querySelector('a[href="https://example.com/runbook"]') ?? null
        ).not.toBeNull();
        expect(words[0]?.querySelector('a[data-row-reference="dispatch://CORE-2"]')).not.toBeNull();
        return [
          ...view.container.querySelectorAll<HTMLElement>("[data-verification-check-words] a"),
        ];
      });
      expect(links).toHaveLength(2);
      const otherLinks = [
        ...view.container.querySelectorAll<HTMLElement>("[data-verification-other] a"),
      ];
      expect(otherLinks.map((link) => link.getAttribute("href"))).toEqual([
        "https://example.com/notes",
      ]);
      const copies = [
        ...view.container.querySelectorAll<HTMLElement>(
          `[aria-label="${CONTROL_LABELS.copy_command}"]`
        ),
      ];
      expect(copies.length).toBeGreaterThan(0);
      const earlier = [
        ...view.container.querySelectorAll<HTMLElement>("[data-verification-earlier]"),
      ];
      expect(earlier).toHaveLength(1);

      const controls: [string, HTMLElement | null][] = [
        ...chips.map((chip): [string, HTMLElement] => [
          `chip ${chip.getAttribute("data-verification-chip")}`,
          chip,
        ]),
        ["more", more],
        ...words.map((one, at): [string, HTMLElement] => [`words of check ${at + 1}`, one]),
        ...links.map((link): [string, HTMLElement] => [`link ${link.getAttribute("href")}`, link]),
        ...otherLinks.map((link): [string, HTMLElement] => [
          `link of the named row ${link.getAttribute("href")}`,
          link,
        ]),
        ...copies.map((copy, at): [string, HTMLElement] => [`copy control ${at + 1}`, copy]),
        ...earlier.map((line): [string, HTMLElement] => ["earlier results", line]),
      ];
      expect(controls.map(([name, control]) => [name, control?.tabIndex])).toEqual(
        controls.map(([name]) => [name, 0])
      );
    } finally {
      view.unmount();
    }
  } finally {
    near.restore();
    restore();
    summary.mockRestore();
  }
});

test("the view's tree answers the outline's keys, and a check's facts open from its words, its result and its statement", async () => {
  const user = userEvent.setup();
  const one = passing("c-one");
  const two = passing("c-two");
  const loose = passing("c-loose");
  const served = statementNode("r1", "The page draws it.", [checkNode(one), checkNode(two)]);
  const unserved = statementNode("r2", "Nothing serves this one.", []);
  const view = drawBody([served, unserved, checkNode(loose)], [one, two, loose]);
  const { held, stop } = holdKeys();
  try {
    const rows = [...view.container.querySelectorAll<HTMLElement>('[role="treeitem"]')];
    expect(rows.map((row) => row.getAttribute("data-node-id"))).toEqual([
      ISSUE_KEY,
      served.id,
      checkNode(one).id,
      checkNode(two).id,
      unserved.id,
      checkNode(loose).id,
    ]);
    const names = ["issue", "r1", "c-one", "c-two", "r2", "c-loose"];
    const standing = () => ({
      focus: names[rows.indexOf(document.activeElement as HTMLElement)],
      stop: rows.flatMap((row, place) =>
        row.getAttribute("tabindex") === "0" ? names[place] : []
      ),
    });
    const opened = () =>
      [rows[2], rows[3], rows[5]].map((row) => row?.getAttribute("aria-expanded"));

    act(() => rows[0]?.focus());
    expect(standing()).toEqual({ focus: "issue", stop: ["issue"] });
    await user.keyboard("j");
    expect(standing()).toEqual({ focus: "r1", stop: ["r1"] });
    await user.keyboard("{ArrowDown}");
    expect(standing()).toEqual({ focus: "c-one", stop: ["c-one"] });
    await user.keyboard("k");
    expect(standing()).toEqual({ focus: "r1", stop: ["r1"] });
    await user.keyboard("{ArrowUp}");
    expect(standing()).toEqual({ focus: "issue", stop: ["issue"] });
    await user.keyboard("{End}");
    expect(standing()).toEqual({ focus: "c-loose", stop: ["c-loose"] });
    await user.keyboard("{Home}");
    expect(standing()).toEqual({ focus: "issue", stop: ["issue"] });
    await user.keyboard("{ArrowRight}");
    expect(standing()).toEqual({ focus: "issue", stop: ["issue"] });
    await user.keyboard("j{ArrowRight}");
    expect(standing()).toEqual({ focus: "c-one", stop: ["c-one"] });
    await user.keyboard("{ArrowLeft}");
    expect(standing()).toEqual({ focus: "r1", stop: ["r1"] });
    await user.keyboard("{End}{ArrowLeft}");
    expect(standing()).toEqual({ focus: "c-loose", stop: ["c-loose"] });
    await user.keyboard("k{ArrowRight}");
    expect(standing()).toEqual({ focus: "r2", stop: ["r2"] });
    await user.keyboard("{Control>}j{/Control}{Alt>}k{/Alt}{Meta>}{Home}{/Meta}");
    expect(standing()).toEqual({ focus: "r2", stop: ["r2"] });
    act(() => view.container.querySelector<HTMLElement>('[data-verification-chip="all"]')?.focus());
    await user.keyboard("j");
    expect(standing()).toEqual({ focus: "r1", stop: ["r1"] });
    act(() => rows[2]?.querySelector<HTMLElement>("[data-verification-check-words]")?.focus());
    await user.keyboard("j");
    expect(standing()).toEqual({ focus: "c-two", stop: ["c-two"] });
    expect(held).toEqual([
      "j",
      "ArrowDown",
      "k",
      "ArrowUp",
      "End",
      "Home",
      "j",
      "ArrowRight",
      "ArrowLeft",
      "End",
      "k",
      "j",
      "j",
    ]);
    held.length = 0;

    await user.keyboard("k");
    expect(standing().focus).toBe("c-one");
    expect(opened()).toEqual(["true", "false", "false"]);
    await user.keyboard("{Enter}");
    expect(opened()).toEqual(["false", "false", "false"]);
    await user.keyboard("{Enter}");
    expect(opened()).toEqual(["true", "false", "false"]);
    await user.keyboard("j");
    expect(standing().focus).toBe("c-two");
    expect(opened()).toEqual(["true", "true", "false"]);
    await user.keyboard("oj");
    expect(standing().focus).toBe("r2");
    expect(opened()).toEqual(["true", "true", "false"]);
    await user.keyboard("ko");
    expect(opened()).toEqual(["true", "true", "false"]);
    await user.keyboard("j");
    expect(opened()).toEqual(["true", "false", "false"]);
    await user.keyboard("{Home}j");
    expect(standing().focus).toBe("r1");
    await user.keyboard("{Enter}");
    expect(opened()).toEqual(["true", "true", "false"]);
    await user.keyboard("{Enter}");
    expect(opened()).toEqual(["false", "false", "false"]);
    expect(view.container.querySelectorAll("[data-node-body]")).toHaveLength(0);
    await user.keyboard("{Home}{Enter}o");
    expect(opened()).toEqual(["false", "false", "false"]);
    expect(held).toEqual([
      "k",
      "Enter",
      "Enter",
      "j",
      "o",
      "j",
      "k",
      "o",
      "j",
      "Home",
      "j",
      "Enter",
      "Enter",
      "Home",
    ]);

    const words = rows[1]?.querySelector("[data-node-words]");
    expect(words?.textContent).toBe(served.text);
    await user.click(words as Element);
    expect(opened()).toEqual(["true", "true", "false"]);
    await user.click(words as Element);
    expect(opened()).toEqual(["false", "false", "false"]);
    await user.click(rows[2]?.querySelector("[data-verification-result]") as Element);
    await user.click(rows[3]?.querySelector("[data-verification-check-words]") as Element);
    await user.keyboard("{Home}");
    expect(standing().focus).toBe("issue");
    expect(opened()).toEqual(["true", "true", "false"]);

    let turnedOff = 0;
    const unregister = appKeymap.register("global", [
      {
        effect: "moves nothing",
        id: "verification-off",
        keys: "t k",
        label: "Turn the view off",
        run: () => {
          turnedOff += 1;
        },
      },
    ]);
    const keymap = render(<KeymapProvider>{null}</KeymapProvider>);
    try {
      held.length = 0;
      await user.keyboard("t");
      expect(appKeymap.pending()).toBe("t");
      await user.keyboard("j");
      expect(standing()).toEqual({ focus: "issue", stop: ["issue"] });
      await user.keyboard("tk");
      expect(turnedOff).toBe(1);
      expect(appKeymap.pending()).toBe("");
      expect(standing()).toEqual({ focus: "issue", stop: ["issue"] });
      expect(held).toEqual([]);
    } finally {
      keymap.unmount();
      unregister();
      appKeymap.handleKeyDown(new KeyboardEvent("keydown", { key: "Escape" }));
    }
  } finally {
    stop();
    view.unmount();
  }
});

test("each row of the view's tree carries its own id, and a key gives the tab stop to the row it moves onto", async () => {
  const user = userEvent.setup();
  const one = passing("c-one");
  const loose = passing("c-loose");
  const served = statementNode("r1", "The page draws it.", [checkNode(one)]);
  const unserved = statementNode("r2", "Nothing serves this one.", []);
  const named = node({ id: "comment-1", text: "A comment an address named.", type: "comment" });
  const view = drawBody([served, unserved, checkNode(loose), named], [one, loose], {
    named: [named.id],
  });
  try {
    const rows = [...view.container.querySelectorAll<HTMLElement>("[data-node-row]")];
    expect(rows.map((row) => row.getAttribute("data-verification-row"))).toEqual([
      ISSUE_KEY,
      served.id,
      `${served.id} ${checkNode(one).id}`,
      unserved.id,
      checkNode(loose).id,
      named.id,
    ]);
    expect(view.container.querySelectorAll('[role="treeitem"]')).toHaveLength(rows.length);
    expect(rows[4]?.hasAttribute("data-verification-loose")).toBe(true);
    expect(rows[5]?.hasAttribute("data-verification-other")).toBe(true);
    const names = ["issue", "r1", "c-one", "r2", "c-loose", "comment"];
    const standing = () => ({
      focus: names[rows.indexOf(document.activeElement as HTMLElement)],
      stops: rows.flatMap((row, at) => (row.getAttribute("tabindex") === "0" ? [names[at]] : [])),
    });

    act(() => rows[0]?.focus());
    await user.keyboard("jjj");
    expect(standing()).toEqual({ focus: "r2", stops: ["r2"] });
    await user.keyboard("j");
    expect(standing()).toEqual({ focus: "c-loose", stops: ["c-loose"] });
    await user.keyboard("j");
    expect(standing()).toEqual({ focus: "comment", stops: ["comment"] });
    await user.keyboard("k");
    expect(standing()).toEqual({ focus: "c-loose", stops: ["c-loose"] });
    const opened = () =>
      [...view.container.querySelectorAll("[data-verification-check]")].map((row) =>
        row.getAttribute("aria-expanded")
      );
    expect(opened()).toEqual(["false", "true"]);
    await user.keyboard("{Enter}");
    expect(opened()).toEqual(["false", "false"]);
  } finally {
    view.unmount();
  }
});

test("a query that keeps one earlier result draws that result and leaves the others folded", () => {
  const kept = "The page drew the okapi column twice.";
  const many = check({
    block_id: "c-many",
    results: [
      result({
        check_block_id: "c-many",
        created_at: "2026-11-11T09:00:00Z",
        id: "result-kept",
        observed: kept,
      }),
      result({
        check_block_id: "c-many",
        created_at: "2026-11-12T09:00:00Z",
        id: "result-second",
        observed: "40 passed",
      }),
      result({
        check_block_id: "c-many",
        created_at: "2026-11-13T09:00:00Z",
        id: "result-third",
        observed: "41 passed",
      }),
      result({
        check_block_id: "c-many",
        created_at: "2026-11-14T09:00:00Z",
        id: "result-newest",
        observed: "42 passed",
      }),
    ],
  });
  const statement = statementNode("r1", "The page draws it.", [checkNode(many)]);
  const view = drawBody([statement], [many], {
    query: "okapi",
    whole: verificationView([statement]),
  });
  try {
    const drawn = textsOf(view, "[data-verification-result] [data-node-words]");
    expect(drawn, "the result the query kept is not drawn").toContain(kept);
    expect(
      drawn.filter((words) => words === "40 passed" || words === "41 passed"),
      "an earlier result the query did not keep is drawn"
    ).toEqual([]);
  } finally {
    view.unmount();
  }
});

const OKAPI_RESULT = "The page drew the okapi column twice.";

const MANY_RESULTS = check({
  block_id: "c-many",
  results: [
    result({
      check_block_id: "c-many",
      created_at: "2026-11-11T09:00:00Z",
      id: "result-kept",
      observed: OKAPI_RESULT,
    }),
    result({
      check_block_id: "c-many",
      created_at: "2026-11-12T09:00:00Z",
      id: "result-second",
      observed: "40 passed",
    }),
    result({
      check_block_id: "c-many",
      created_at: "2026-11-13T09:00:00Z",
      id: "result-third",
      observed: "41 passed",
    }),
    result({
      check_block_id: "c-many",
      created_at: "2026-11-14T09:00:00Z",
      id: "result-newest",
      observed: "42 passed",
    }),
  ],
  text: "The zebra page draws the okapi column.",
});

function manyResultsRow(query: string, many = MANY_RESULTS) {
  const statement = statementNode("r1", "The page draws it.", [checkNode(many)]);
  const drawn = drawBody([statement], [many], { query });
  try {
    return {
      line: textsOf(drawn, "[data-verification-earlier]"),
      open: drawn.container
        .querySelector("[data-verification-earlier]")
        ?.getAttribute("aria-expanded"),
      results: textsOf(drawn, "[data-verification-result] [data-node-words]"),
      state: textsOf(drawn, "[data-verification-check] span[data-node-state]"),
    };
  } finally {
    drawn.unmount();
  }
}

const MANY_RESULTS_ROW = {
  line: [`3 ${VERIFICATION_WORDS.earlier_many}`],
  open: "false",
  results: ["42 passed"],
  state: [NODE_STATE_WORDS.check.passed],
};

test("a query on a check's words and one earlier result's draws the check's newest result, the whole count of its earlier results, and that result", () => {
  const kept = { ...MANY_RESULTS_ROW, results: ["42 passed", OKAPI_RESULT] };
  expect(manyResultsRow("")).toEqual(MANY_RESULTS_ROW);
  expect(manyResultsRow("twice")).toEqual(kept);
  expect(manyResultsRow("okapi"), "a query on the check's and a result's words drew less").toEqual(
    kept
  );
});

test("a query that finds a check's only earlier result draws it with no line of earlier results", () => {
  const one = { ...MANY_RESULTS, results: (MANY_RESULTS.results ?? []).slice(0, 2) };
  expect(manyResultsRow("", one)).toEqual({
    ...MANY_RESULTS_ROW,
    line: [`1 ${VERIFICATION_WORDS.earlier_one}`],
    results: ["40 passed"],
  });
  expect(manyResultsRow("twice", one)).toEqual({
    ...MANY_RESULTS_ROW,
    line: [],
    open: undefined,
    results: ["40 passed", OKAPI_RESULT],
  });
});

test("a query on a check's words alone draws the check's newest result and the whole count of its earlier results", () => {
  expect(manyResultsRow("zebra"), "a query on the check's words drew less").toEqual(
    MANY_RESULTS_ROW
  );
});

test("a query of spaces alone draws the check's newest result alone and its line of earlier results shut, as no query does", () => {
  expect(manyResultsRow("   "), "a query of spaces alone drew more than no query").toEqual(
    MANY_RESULTS_ROW
  );
});

test("a query that keeps only a result of a check that serves no statement draws that check with the result", async () => {
  const user = userEvent.setup();
  const kept = "The page drew the okapi column twice.";
  const first = check({
    block_id: "c-first",
    results: [
      result({
        check_block_id: "c-first",
        created_at: "2026-11-12T09:00:00Z",
        id: "result-first-kept",
        observed: kept,
      }),
      result({
        check_block_id: "c-first",
        created_at: "2026-11-13T09:00:00Z",
        id: "result-first-middle",
        observed: "41 passed",
      }),
      result({
        check_block_id: "c-first",
        created_at: "2026-11-14T09:00:00Z",
        id: "result-first-newest",
        observed: "42 passed",
      }),
    ],
  });
  const second = check({
    block_id: "c-second",
    results: [result({ check_block_id: "c-second", id: "result-second" })],
    text: "The okapi page draws c-second.",
  });
  const view = drawBody([checkNode(first), checkNode(second)], [first, second], {
    query: "okapi",
  });
  try {
    const looseOf = () =>
      [...view.container.querySelectorAll("[data-verification-loose]")].map((row) => {
        const line = row.querySelector("[data-verification-earlier]");
        return [
          row.getAttribute("data-verification-row"),
          [...row.querySelectorAll("[data-verification-result] [data-node-words]")].map(
            (words) => words.textContent
          ),
          (line?.textContent ?? "").replace(/\s+/gu, " ").trim(),
          line?.getAttribute("aria-expanded"),
        ];
      });
    expect(looseOf()).toEqual([
      [checkNode(first).id, ["42 passed", kept], `2 ${VERIFICATION_WORDS.earlier_many}`, "false"],
      [checkNode(second).id, ["41 passed"], "", undefined],
    ]);
    expect(view.container.querySelectorAll("[data-verification-other]")).toHaveLength(0);
    const rows = [...view.container.querySelectorAll<HTMLElement>("[data-node-row]")];
    expect(rows.map((row) => row.getAttribute("data-verification-row"))).toEqual([
      ISSUE_KEY,
      checkNode(first).id,
      checkNode(second).id,
    ]);
    act(() => rows[0]?.focus());
    await user.keyboard("j");
    expect(document.activeElement).toBe(rows[1]);
    expect(rows.map((row) => row.getAttribute("tabindex"))).toEqual(["-1", "0", "-1"]);
  } finally {
    view.unmount();
  }
});
