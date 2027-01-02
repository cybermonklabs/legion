import { afterEach, beforeAll, beforeEach, expect, spyOn, test } from "bun:test";
import type { CheckBlock, CheckResult } from "@legion/contracts";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, render, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { api } from "../../../api/client";
import type { CheckState } from "../../../lib/check-state";
import { shortCommit } from "../../../lib/commits";
import { warmMarkdownRenderer } from "../../refs/markdown-engine";
import { assembleTree } from "../assemble";
import type { ConversationNode } from "../conversation-wire";
import { rowIdOf } from "../row-id";
import { KEY, treeNode } from "../tree-fixtures";
import { TreeView, type TreeViewName } from "./TreeView";
import { type VerificationHands, VerificationProvider } from "./verification-hands";
import { refuseReads, wordsOf } from "./view-fixtures";
import { VIEW_WORDS } from "./view-words";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

let restore = (): void => {};
beforeEach(() => {
  restore = refuseReads();
});
afterEach(() => restore());

const COMMIT = "a1b2c3d4e5f60718293a4b5c6d7e8f9012345678";
const OTHER = "ffeeddccbbaa99887766554433221100ffeeddcc";

const uuid = (n: number): string => `00000000-0000-4000-8000-${String(n).padStart(12, "0")}`;

const address = (kind: string, id: string): string => `dispatch://${kind}/${id}`;

function statement(n: number, words: string): ConversationNode {
  return treeNode({
    id: uuid(n),
    kind: "requirement",
    made_at: `2026-12-20T1${n % 10}:00:00Z`,
    state: "settled",
    text: words,
  });
}

function checkNode(n: number, serves: readonly string[], words: string): ConversationNode {
  return treeNode({
    attributes: { negative_control: "the rows stand in the wrong order.", when: "before_merge" },
    id: uuid(n),
    kind: "check",
    made_at: `2026-12-21T1${n % 10}:00:00Z`,
    serves: [...serves],
    state: "settled",
    text: words,
  });
}

function result(
  id: string,
  verdict: "pass" | "fail",
  commit: string,
  at: string,
  more: Partial<CheckResult> = {}
): CheckResult {
  return {
    actor: { id: "tester-1", kind: "agent" },
    commit_sha: commit,
    commit_stands: { answer: commit === COMMIT ? "at_basis" : "other_commit" },
    created_at: at,
    id,
    observed: `Observed for ${id}.`,
    verdict,
    ...more,
  } as CheckResult;
}

function block(
  n: number,
  results: readonly CheckResult[],
  passStands: CheckBlock["pass_stands"],
  more: Partial<CheckBlock> = {}
): CheckBlock {
  const ref = address("check", uuid(n));
  return {
    artifact_id: "",
    block_id: ref,
    pass_stands: passStands,
    ref,
    result_count: results.length,
    results: [...results],
    when: "before_merge",
    ...more,
  } as CheckBlock;
}

const STATE_BLOCKS: readonly [CheckState, (n: number) => CheckBlock | undefined][] = [
  [
    "passed",
    (n) => block(n, [result(`r${n}`, "pass", COMMIT, "2026-12-22T10:00:00Z")], { answer: "yes" }),
  ],
  [
    "failed",
    (n) => block(n, [result(`r${n}`, "fail", COMMIT, "2026-12-22T09:00:00Z")], { answer: "no" }),
  ],
  ["no-result", () => undefined],
  [
    "older",
    (n) => block(n, [result(`r${n}`, "fail", OTHER, "2026-12-21T09:00:00Z")], { answer: "no" }),
  ],
  [
    "retracted",
    (n) =>
      block(
        n,
        [
          result(`r${n}`, "pass", COMMIT, "2026-12-21T08:00:00Z", {
            retracted: {
              actor: { id: "tester-1", kind: "agent" },
              created_at: "2026-12-21T08:30:00Z",
              reason: "wrong run",
            },
          } as Partial<CheckResult>),
        ],
        { answer: "no" }
      ),
  ],
  [
    "unmarked",
    (n) =>
      block(n, [result(`r${n}`, "pass", OTHER, "2026-12-21T07:00:00Z")], {
        answer: "unknown",
        reason: "pass_and_fail",
      } as CheckBlock["pass_stands"]),
  ],
  [
    "unreadable",
    (n) =>
      block(
        n,
        [result(`r${n}`, "pass", OTHER, "2026-12-21T06:00:00Z")],
        {
          answer: "unknown",
          reason: "read_failed",
        } as CheckBlock["pass_stands"],
        { ci_unread: true }
      ),
  ],
];

function draw(view: TreeViewName, nodes: readonly ConversationNode[], hands: VerificationHands) {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const opened: string[] = [];
  const page = render(
    <QueryClientProvider client={client}>
      <VerificationProvider value={hands}>
        <TreeView
          issueKey={KEY}
          maySettle
          onOpen={(id) => opened.push(id)}
          tree={assembleTree([...nodes])}
          view={view}
        />
      </VerificationProvider>
    </QueryClientProvider>
  );
  const part = (selector: string): HTMLElement => {
    const found = page.container.querySelector<HTMLElement>(selector);
    if (found === null) throw new Error(`the ${view} view draws no ${selector}`);
    return found;
  };
  return { opened, page, part };
}

const rowOf = (kind: string, n: number): string => rowIdOf(kind, uuid(n));

const inRow = (kind: string, n: number): string =>
  `[data-view-${kind === "requirement" ? "requirement" : "check"}="${rowOf(kind, n)}"]`;

function sevenChecks(): { nodes: ConversationNode[]; checks: CheckBlock[] } {
  const served = statement(1, "Every check of the page reads one of seven states.");
  const nodes: ConversationNode[] = [served];
  const checks: CheckBlock[] = [];
  for (const [at, [state, make]] of STATE_BLOCKS.entries()) {
    const n = 10 + at;
    nodes.push(checkNode(n, [address("requirement", uuid(1))], `The check that reads ${state}.`));
    const made = make(n);
    if (made !== undefined) checks.push(made);
  }
  return { checks, nodes };
}

test("each of the seven states of a check is drawn as its word and its shape", () => {
  const { checks, nodes } = sevenChecks();
  const view = draw("verification", nodes, { checks });
  try {
    for (const [at, [state]] of STATE_BLOCKS.entries()) {
      const mark = view
        .part(inRow("check", 10 + at))
        .querySelector<HTMLElement>("[data-view-check-state]");
      expect([mark?.getAttribute("data-view-check-state"), mark?.textContent]).toEqual([
        state,
        VIEW_WORDS.checkStates[state],
      ]);
      expect(mark?.querySelector("svg")?.getAttribute("data-glyph")).toBe(`check-${state}`);
    }
  } finally {
    view.page.unmount();
  }
});

test("a statement reads Met when every check passed at the named commit, Not met when one failed there, and Unknown otherwise or with no check", () => {
  const nodes = [
    statement(1, "Met here."),
    statement(2, "Not met here."),
    statement(3, "Unknown here."),
    statement(4, "No check here."),
    checkNode(11, [address("requirement", uuid(1))], "Passes."),
    checkNode(12, [address("requirement", uuid(2))], "Fails."),
    checkNode(
      13,
      [address("requirement", uuid(2)), address("requirement", uuid(3))],
      "Passed at an older commit."
    ),
  ];
  const checks = [
    block(11, [result("a", "pass", COMMIT, "2026-12-22T10:00:00Z")], { answer: "yes" }),
    block(12, [result("b", "fail", COMMIT, "2026-12-22T09:00:00Z")], { answer: "no" }),
    block(13, [result("c", "pass", OTHER, "2026-12-21T09:00:00Z")], { answer: "no" }),
  ];
  const view = draw("verification", nodes, { checks });
  try {
    const read = (n: number) => {
      const mark = view.part(inRow("requirement", n)).querySelector("[data-view-state]");
      return [mark?.textContent, mark?.querySelector("svg")?.getAttribute("data-glyph")];
    };
    expect(read(1)).toEqual([VIEW_WORDS.statementStates.met, "statement-met"]);
    expect(read(2)).toEqual([VIEW_WORDS.statementStates.not_met, "statement-not-met"]);
    expect(read(3)).toEqual([VIEW_WORDS.statementStates.unknown, "statement-unknown"]);
    expect(read(4)).toEqual([VIEW_WORDS.statementStates.unknown, "statement-no-check"]);
    expect(
      view.part(inRow("requirement", 4)).querySelector("[data-view-no-check]")?.textContent
    ).toBe(VIEW_WORDS.noCheck);
    expect(view.part("[data-view-covered]").textContent).toBe(VIEW_WORDS.covered(3, 4));
    expect(view.part("[data-view-commit]").textContent).toBe(
      VIEW_WORDS.resultsAt(shortCommit(COMMIT))
    );
    expect(view.page.container.querySelectorAll("[data-view-commit]").length).toBe(1);
  } finally {
    view.page.unmount();
  }
});

test("the filter shows only the statements in the chosen state, says when none is, and All brings back every statement and the checks that serve none", async () => {
  const nodes = [
    statement(1, "Met here."),
    statement(2, "Unknown here."),
    checkNode(11, [address("requirement", uuid(1))], "Passes."),
    checkNode(12, [], "Serves no statement."),
    checkNode(
      13,
      ["dispatch://requirement/00000000-0000-4000-8000-999999999999"],
      "Serves a statement above."
    ),
  ];
  const checks = [
    block(11, [result("a", "pass", COMMIT, "2026-12-22T10:00:00Z")], { answer: "yes" }),
  ];
  const view = draw("verification", nodes, { checks });
  const user = userEvent.setup();
  const shown = () =>
    [...view.page.container.querySelectorAll("[data-view-requirement]")].map((each) =>
      each.getAttribute("data-view-requirement")
    );
  try {
    const loose = view.part("[data-view-loose]");
    expect(wordsOf(loose)).toContain(VIEW_WORDS.loose);
    expect(
      [...loose.querySelectorAll("[data-view-check]")].map((each) =>
        each.getAttribute("data-view-check")
      )
    ).toEqual([rowOf("check", 12)]);
    expect(
      view.page.container.querySelector(`${inRow("check", 12)} [data-view-serves-above]`)
    ).toBeNull();
    expect(
      [...view.page.container.querySelectorAll(".text-page-waiting-text")].map((each) =>
        each.hasAttribute("data-view-no-check")
      ),
      "the gap's colour is the no-check gap's alone"
    ).toEqual([true]);
    expect(view.part('[data-view-filter="met"]').textContent).toBe(
      `${VIEW_WORDS.statementStates.met} 1`
    );
    await user.click(view.part('[data-view-filter="met"]'));
    expect(shown()).toEqual([rowOf("requirement", 1)]);
    expect(view.page.container.querySelector("[data-view-loose]")).toBeNull();
    expect(view.part('[data-view-filter="met"]').getAttribute("aria-pressed")).toBe("true");
    await user.click(view.part('[data-view-filter="not_met"]'));
    expect(shown()).toEqual([]);
    expect(wordsOf(view.page.container)).toContain(
      VIEW_WORDS.noneReads(VIEW_WORDS.statementStates.not_met)
    );
    await user.click(view.part('[data-view-filter="all"]'));
    expect(shown()).toEqual([rowOf("requirement", 1), rowOf("requirement", 2)]);
    expect(view.page.container.querySelector("[data-view-loose]")).not.toBeNull();
  } finally {
    view.page.unmount();
  }
});

test("a check says its newest verdict once, in its state word; the newest result has what was observed, and its commit only where the head names another, and one press opens the earlier results with verdict, commit, author and time", async () => {
  const nodes = [
    statement(1, "Tested twice."),
    checkNode(11, [address("requirement", uuid(1))], "Runs twice."),
    checkNode(12, [address("requirement", uuid(1))], "Ran at an older commit."),
  ];
  const checks = [
    block(
      11,
      [
        result("old", "fail", OTHER, "2026-12-21T10:00:00Z"),
        result("new", "pass", COMMIT, "2026-12-22T10:00:00Z"),
      ],
      { answer: "yes" }
    ),
    block(12, [result("older", "fail", OTHER, "2026-12-21T09:00:00Z")], { answer: "no" }),
  ];
  const view = draw("verification", nodes, { checks });
  try {
    expect(view.part("[data-view-commit]").getAttribute("data-view-commit")).toBe(COMMIT);
    const results = view.part(`${inRow("check", 11)} [data-view-results]`);
    const lines = () => [...results.querySelectorAll("[data-view-result]")];
    expect(lines().map((line) => line.getAttribute("data-view-result"))).toEqual(["new"]);
    const newest = lines()[0] as HTMLElement;
    expect(wordsOf(newest), "the head already names this commit").not.toContain(
      shortCommit(COMMIT)
    );
    expect(newest.querySelector("code")).toBeNull();
    expect(wordsOf(newest)).toContain("Observed for new.");
    expect(wordsOf(newest)).not.toContain(VIEW_WORDS.verdicts.pass ?? "");
    expect(
      wordsOf(view.part(`${inRow("check", 12)} [data-view-result="older"]`)),
      "a newest result at another commit than the head's names its commit"
    ).toContain(shortCommit(OTHER));
    const check = view.part(inRow("check", 11));
    expect(
      wordsOf(check).match(/\bPass/gu)?.length,
      "the verdict is said once: Passed, and no Pass under it"
    ).toBe(1);
    expect(results.querySelector("[data-view-result-told]")).toBeNull();
    const press = view.part("[data-view-earlier]");
    expect(press.textContent).toBe(VIEW_WORDS.earlier(1));
    expect(press.getAttribute("aria-expanded")).toBe("false");
    await userEvent.setup().click(press);
    expect(lines().map((line) => line.getAttribute("data-view-result"))).toEqual(["new", "old"]);
    expect(lines()[1]?.querySelector("[data-view-result-told]")).not.toBeNull();
    expect(wordsOf(lines()[1] as HTMLElement)).toContain(VIEW_WORDS.verdicts.fail ?? "");
    expect(wordsOf(lines()[1] as HTMLElement)).toContain(shortCommit(OTHER));
    expect(lines()[0]?.querySelector("[data-view-result-told]")).toBeNull();
  } finally {
    view.page.unmount();
  }
});

test("a check that names a statement of another issue stands beside that statement, not among the checks that serve no statement, and counts in none of this issue's statements", async () => {
  const outside = address("requirement", uuid(99));
  const nodes = [
    statement(1, "A statement of this issue."),
    checkNode(11, [outside], "Checks the other issue's statement."),
    checkNode(12, [], "Serves no statement."),
    checkNode(13, [address("requirement", uuid(1)), outside], "Checks both."),
  ];
  const view = draw("verification", nodes, { checks: [] });
  const checksIn = (part: HTMLElement) =>
    [...part.querySelectorAll("[data-view-check]")].map((each) =>
      each.getAttribute("data-view-check")
    );
  try {
    const beside = view.part(`[data-view-elsewhere="${outside}"]`);
    expect(checksIn(beside)).toEqual([rowOf("check", 11), rowOf("check", 13)]);
    expect(
      beside.querySelector("[data-view-elsewhere-statement]")?.textContent,
      "the pair does not name the statement it stands beside"
    ).toContain(uuid(99));
    expect(
      beside.querySelector("[data-view-serves-above]"),
      "a check beside the statement names it a second time"
    ).toBeNull();
    expect(checksIn(view.part("[data-view-loose]"))).toEqual([rowOf("check", 12)]);
    expect(checksIn(view.part(inRow("requirement", 1)))).toEqual([rowOf("check", 13)]);
    expect(
      view.part(`${inRow("requirement", 1)} [data-view-serves-above]`).textContent,
      "a check under this issue's statement does not say the other statement it serves"
    ).toContain(uuid(99));
    expect(
      [...view.page.container.querySelectorAll("a[href^='dispatch:']")].length,
      "a link that no page opens"
    ).toBe(0);
    expect(view.part("[data-view-covered]").textContent).toBe(VIEW_WORDS.covered(1, 1));
    expect(view.part('[data-view-filter="all"]').textContent).toBe(`${VIEW_WORDS.all} 1`);
    await userEvent.setup().click(view.part('[data-view-filter="unknown"]'));
    expect(view.page.container.querySelector("[data-view-elsewhere]")).toBeNull();
  } finally {
    view.page.unmount();
  }
});

test("a check whose newer failure was retracted shows the valid pass its Passed rests on, and keeps the retracted failure among the earlier results", async () => {
  const nodes = [
    statement(1, "Keep the job enabled."),
    checkNode(11, [address("requirement", uuid(1))], "Check the job."),
  ];
  const checks = [
    block(
      11,
      [
        result("valid-pass", "pass", COMMIT, "2026-12-21T10:00:00Z", {
          observed: "The job ran.",
        }),
        result("retracted-failure", "fail", COMMIT, "2026-12-22T10:00:00Z", {
          observed: "The job did not run.",
          retracted: {
            actor: { id: "tester-1", kind: "agent" },
            created_at: "2026-12-22T11:00:00Z",
            reason: "Wrong job",
          },
        } as Partial<CheckResult>),
      ],
      { answer: "yes" }
    ),
  ];
  const view = draw("verification", nodes, { checks });
  try {
    const check = view.part(inRow("check", 11));
    const lines = () =>
      [...check.querySelectorAll("[data-view-result]")].map((line) =>
        line.getAttribute("data-view-result")
      );
    expect(check.querySelector("[data-view-check-state]")?.textContent).toBe(
      VIEW_WORDS.checkStates.passed
    );
    expect(lines(), "the result shown is not the one the verdict rests on").toEqual(["valid-pass"]);
    expect(wordsOf(check)).toContain("The job ran.");
    expect(wordsOf(check)).not.toContain("The job did not run.");
    const press = view.part(`${inRow("check", 11)} [data-view-earlier]`);
    expect(press.textContent).toBe(VIEW_WORDS.earlier(1));
    await userEvent.setup().click(press);
    expect(lines()).toEqual(["valid-pass", "retracted-failure"]);
    expect(wordsOf(view.part('[data-view-result="retracted-failure"]'))).toContain(
      VIEW_WORDS.retracted
    );
  } finally {
    view.page.unmount();
  }
});

test("a target statement is focused and put at the top once, with the filter back to All", async () => {
  const nodes = [
    statement(1, "Met here."),
    statement(2, "Unknown here."),
    checkNode(11, [address("requirement", uuid(1))], "Passes."),
  ];
  const checks = [
    block(11, [result("a", "pass", COMMIT, "2026-12-22T10:00:00Z")], { answer: "yes" }),
  ];
  const scrolled: Element[] = [];
  const scroll = Element.prototype.scrollIntoView;
  Element.prototype.scrollIntoView = function (this: Element) {
    scrolled.push(this);
  };
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const tree = assembleTree(nodes);
  const drawn = (hands: VerificationHands) => (
    <QueryClientProvider client={client}>
      <VerificationProvider value={hands}>
        <TreeView issueKey={KEY} maySettle onOpen={() => {}} tree={tree} view="verification" />
      </VerificationProvider>
    </QueryClientProvider>
  );
  const page = render(drawn({ checks }));
  try {
    await userEvent
      .setup()
      .click(page.container.querySelector<HTMLElement>('[data-view-filter="met"]') as HTMLElement);
    await act(async () => {
      page.rerender(drawn({ checks, target: { key: "k1", statement: uuid(2) } }));
    });
    const target = page.container.querySelector(inRow("requirement", 2));
    expect(target, "the filter hid the target statement").not.toBeNull();
    expect(scrolled.map((each) => each === target)).toEqual([true]);
    expect(document.activeElement === target?.querySelector("[data-view-open]")).toBe(true);
    await act(async () => {
      page.rerender(drawn({ checks: [...checks], target: { key: "k1", statement: uuid(2) } }));
    });
    expect(scrolled.length, "the same landing scrolled twice").toBe(1);
  } finally {
    page.unmount();
    Element.prototype.scrollIntoView = scroll;
  }
});

test("a target statement lands in Verification, not on the same statement in the hidden Spec panel before it", async () => {
  const nodes = [
    statement(1, "Met here."),
    statement(2, "Unknown here."),
    checkNode(11, [address("requirement", uuid(1))], "Passes."),
  ];
  const checks = [
    block(11, [result("a", "pass", COMMIT, "2026-12-22T10:00:00Z")], { answer: "yes" }),
  ];
  const scrolled: Element[] = [];
  const scroll = Element.prototype.scrollIntoView;
  Element.prototype.scrollIntoView = function (this: Element) {
    scrolled.push(this);
  };
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const tree = assembleTree(nodes);
  const page = render(
    <QueryClientProvider client={client}>
      <div data-panel="spec" hidden>
        <VerificationProvider value={{ checks }}>
          <TreeView issueKey={KEY} maySettle onOpen={() => {}} tree={tree} view="spec" />
        </VerificationProvider>
      </div>
      <div data-panel="verification">
        <VerificationProvider value={{ checks, target: { key: "k1", statement: uuid(2) } }}>
          <TreeView issueKey={KEY} maySettle onOpen={() => {}} tree={tree} view="verification" />
        </VerificationProvider>
      </div>
    </QueryClientProvider>
  );
  try {
    const hidden = page.container.querySelector(`[data-panel="spec"] ${inRow("requirement", 2)}`);
    expect(hidden, "the hidden Spec panel draws the same statement").not.toBeNull();
    const target = page.container.querySelector(
      `[data-panel="verification"] ${inRow("requirement", 2)}`
    );
    expect(target).not.toBeNull();
    expect(
      scrolled.map((each) => each.closest("[data-panel]")?.getAttribute("data-panel")),
      "the panel of the statement the landing scrolled to"
    ).toEqual(["verification"]);
    expect(target?.contains(document.activeElement), "the focus is on the statement").toBe(true);
  } finally {
    page.unmount();
    Element.prototype.scrollIntoView = scroll;
  }
});

test("in Spec a statement carries the count of its checks with its state, and the count opens Verification at it", async () => {
  const nodes = [
    statement(1, "Met here."),
    statement(2, "No check here."),
    checkNode(11, [address("requirement", uuid(1))], "Passes."),
    checkNode(12, [address("requirement", uuid(1))], "Passes too."),
  ];
  const checks = [
    block(11, [result("a", "pass", COMMIT, "2026-12-22T10:00:00Z")], { answer: "yes" }),
    block(12, [result("b", "pass", COMMIT, "2026-12-22T09:00:00Z")], { answer: "yes" }),
  ];
  const verified: string[] = [];
  const view = draw("spec", nodes, {
    checks,
    onVerify: (id) => verified.push(id),
    verifyHrefOf: (id) => `/issues/${KEY}/verification?statement=${id}`,
  });
  try {
    const count = view.part(
      `[data-view-requirement="${rowOf("requirement", 1)}"] [data-view-check-count]`
    );
    expect(wordsOf(count).replace(/\s+/gu, " ").trim()).toBe(
      `${VIEW_WORDS.checkCount(2)} · ${VIEW_WORDS.statementStates.met}`
    );
    const link = count.querySelector<HTMLAnchorElement>("[data-view-verify]");
    expect(link?.getAttribute("href")).toBe(`/issues/${KEY}/verification?statement=${uuid(1)}`);
    await userEvent.setup().click(link as HTMLElement);
    expect(verified).toEqual([uuid(1)]);
    const none = view.part(
      `[data-view-requirement="${rowOf("requirement", 2)}"] [data-view-check-count]`
    );
    expect(wordsOf(none).replace(/\s+/gu, " ").trim()).toBe(
      `${VIEW_WORDS.checkCount(0)} · ${VIEW_WORDS.statementStates.unknown}`
    );
  } finally {
    view.page.unmount();
  }
});

const CHILD = "CORE-2";

function childCheck(n: number, serves: readonly string[], words: string): ConversationNode {
  return { ...checkNode(n, serves, words), issue: CHILD };
}

function childCheckNodes(): ConversationNode[] {
  return [
    statement(1, "Met by a check of this issue and one of the child issue."),
    checkNode(11, [address("requirement", uuid(1))], "This issue's check."),
    childCheck(12, [address("requirement", uuid(1))], "The child issue's check."),
  ];
}

const OWN_PASSED = [
  block(11, [result("own", "pass", COMMIT, "2026-12-22T10:00:00Z")], { answer: "yes" }),
];

test("a check of a child issue reads its state and results from that issue's read, at that issue's commit, and counts for its statement in Verification and in Spec", async () => {
  const nodes = childCheckNodes();
  const childChecks = new Map([
    [
      CHILD,
      [
        block(
          12,
          [
            result("child", "pass", OTHER, "2026-12-23T10:00:00Z", {
              commit_stands: { answer: "at_basis" },
            } as Partial<CheckResult>),
          ],
          { answer: "yes" },
          { issue_key: CHILD, result_count: 2 }
        ),
      ],
    ],
  ]);
  const childPass = result("child", "pass", OTHER, "2026-12-23T10:00:00Z", {
    commit_stands: { answer: "at_basis" },
  } as Partial<CheckResult>);
  const history = spyOn(api, "getIssueResults").mockResolvedValue({
    checks: [
      block(
        12,
        [childPass, result("child-earlier", "fail", OTHER, "2026-12-22T10:00:00Z")],
        { answer: "yes" },
        { issue_key: CHILD }
      ),
    ],
    issue: CHILD,
    verification_artifact_id: "",
  });
  const view = draw("verification", nodes, { checks: OWN_PASSED, childChecks });
  const state = (n: number) =>
    view.part(`${inRow("check", n)} [data-view-check-state]`).getAttribute("data-view-check-state");
  try {
    expect([state(11), state(12)]).toEqual(["passed", "passed"]);
    expect(
      view.part(`${inRow("requirement", 1)} [data-view-state]`).getAttribute("data-view-state")
    ).toBe("met");
    expect(view.part("[data-view-commit]").getAttribute("data-view-commit")).toBe(COMMIT);
    expect(
      wordsOf(view.part(`${inRow("check", 12)} [data-view-result="child"]`)),
      "the child issue's result does not name its commit, which the head does not name"
    ).toContain(shortCommit(OTHER));
    await userEvent.setup().click(view.part(`${inRow("check", 12)} [data-view-earlier]`));
    await waitFor(() => expect(history).toHaveBeenCalledTimes(1));
    expect(history.mock.calls[0]?.[0], "the issue read for the earlier results").toBe(CHILD);
    await waitFor(() =>
      expect(
        view.page.container.querySelector(
          `${inRow("check", 12)} [data-view-result="child-earlier"]`
        )
      ).not.toBeNull()
    );
  } finally {
    view.page.unmount();
    history.mockRestore();
  }
  const spec = draw("spec", nodes, { checks: OWN_PASSED, childChecks });
  try {
    expect(
      spec.part(`${inRow("requirement", 1)} [data-view-state]`).getAttribute("data-view-state")
    ).toBe("met");
  } finally {
    spec.page.unmount();
  }
});

test("a check of a child issue whose read failed reads Could not read, never Passed, and does not meet its statement", () => {
  const nodes = childCheckNodes();
  const childChecks = new Map([[CHILD, "unread" as const]]);
  const view = draw("verification", nodes, { checks: OWN_PASSED, childChecks });
  try {
    const mark = (n: number) =>
      view
        .part(`${inRow("check", n)} [data-view-check-state]`)
        .getAttribute("data-view-check-state");
    expect([mark(11), mark(12)]).toEqual(["passed", "unreadable"]);
    expect(
      view.page.container.querySelector(`${inRow("check", 12)} [data-view-results]`)
    ).toBeNull();
    expect(
      view.part(`${inRow("requirement", 1)} [data-view-state]`).getAttribute("data-view-state")
    ).toBe("unknown");
  } finally {
    view.page.unmount();
  }
  const spec = draw("spec", nodes, { checks: OWN_PASSED, childChecks });
  try {
    expect(
      spec.part(`${inRow("requirement", 1)} [data-view-state]`).getAttribute("data-view-state")
    ).toBe("unknown");
  } finally {
    spec.page.unmount();
  }
});
