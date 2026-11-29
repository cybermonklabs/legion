import { afterEach, beforeEach, expect, spyOn, test } from "bun:test";
import { QueryClient } from "@tanstack/react-query";
import { act, cleanup, type RenderResult, render, waitFor, within } from "@testing-library/react";
import { Profiler } from "react";
import { MemoryRouter } from "react-router-dom";

import { api } from "../../api/client";
import type { Ask, IssueDecisions } from "../../api/types";
import { issueDecisionsQuery } from "../doc/spec-marks";
import { DESKTOP_WIDTH, PHONE_WIDTH, stubViewport } from "../margin/margin-fixture";
import {
  decision,
  decisionsRead,
  issueDetails,
  KEY,
  SPEC_DOCUMENT,
  shaped,
  specRef,
} from "./decisions-filter/decisions-fixtures";
import { IssueOutlinePage } from "./IssueOutlinePage";
import { presetPath } from "./issue-address";
import { TWO_THREADS } from "./outline-fixtures";
import { CONTROL_LABELS, PRESET_NAMES } from "./page-words";
import { type TasksByHand, tasksByHand } from "./slices-fixtures";
import { AppProviders, commentNodes, inDocument, stubReads, treeOf } from "./slots/stage-fixtures";
import { coverageRead } from "./spec-filter/spec-fixtures";
import { treeNode } from "./tree-read/tree-fixtures";
import type { TreeAnswer } from "./tree-read/tree-read";

/**
 * The header's count of what waits on the reader while a press on the view row waits on its
 * view's reads (`view-press.tsx`'s `useHeldWhilePressed`, load cut 2 of INFRA-5939,
 * dispatch://INFRA-5939/comment/58823816-4624-44ab-90b0-cf7cd63bff7f). A read the count is worked
 * out from that answers while the press waits draws the view pressed first: every commit until
 * the one that draws the view's rows shows the count as it was when the press was made, and the
 * count that answer makes comes after, in the task that lets the hold go. While the count is held
 * behind a read that answered, it is never shown as final: it takes the "+" of a count with more
 * to read (decision 583, amended). With no press nothing is held, and the count changes in the
 * commit of the answer, as it did. At every width, a read that would change the count's box - its
 * digits past two, the agents' turn in its place, no count at all - draws the count as today in
 * its own commit, since the hold's later change would move what the view pressed has drawn: at
 * 760 px and below it can wrap the header's properties line anew and move the view under it, and
 * at 1440 px it moves the approval control after the count along the line. Each commit of the page
 * is read as React makes it (`Profiler`'s `onRender`), so a case sees each commit apart, though
 * `act` runs them before it returns. The cases are the rows of the plan's table "The count held
 * while a press waits" (plan v69), each named above its case.
 */

/** A statement of the Spec view, a row of the outline, and the header's properties line. */
const SPEC_ROW = "[data-spec-statement]";
const OUTLINE_ROW = "[data-issue-body] [data-node-row]";
const PROPERTIES_LINE = '[data-testid="issue-state-actions"]';

/** The Spec view's read, and Conversation's. */
const SPEC_VIEW: TreeAnswer = treeOf(
  ["r1", "r2"].map((id, position) => ({
    ...treeNode(id, "requirement", KEY, {
      ...inDocument(SPEC_DOCUMENT, position),
      text: `**${id.toUpperCase()}.** The page draws ${id}.`,
    }),
    role: "query" as const,
  }))
);
const OUTLINE: TreeAnswer = treeOf(commentNodes(TWO_THREADS));

/** An agent's decision that shaped the statement `statement`: it waits on the reader's review
 *  once the tree read says no Change stands on it. */
function waitingDecision(block: string, statement: string) {
  return decision(block, { links: [shaped(specRef(statement))] });
}

/** An open ask of the issue that waits on an agent: where nothing waits on the reader, the line
 *  draws the agents' turn in the count's place. */
const AGENTS_ASK: Ask = {
  anchor: null,
  answer: null,
  artifact_id: null,
  asked_of: null,
  asked_of_at: null,
  asked_of_by: null,
  author: { id: "alice", kind: "user" },
  block_id: null,
  created_at: "2026-11-05T00:00:00Z",
  edited_at: null,
  id: "ask-agents",
  issue_key: KEY,
  kind: "question",
  multiple: false,
  opened_event_id: 1,
  options: [],
  question: "Which build serves it?",
  state: "open",
  urgency: "med",
  waiting_on: "agent",
};

/** What one commit drew: the header's count, and how many rows of Spec. */
interface Commit {
  readonly count: string;
  readonly spec: number;
}

let stubs: { mockRestore(): void }[] = [];
let restoreViewport: () => void = () => {};
let tasks: TasksByHand;
/** Every commit of the page since the case began. */
let commits: Commit[] = [];
/** The answers of the Spec view's reads sent and not answered yet, in order. */
let specReads: ((answer: TreeAnswer) => void)[] = [];
/** The answers of Conversation's tree reads held and not answered yet, in order, where the case
 *  holds them (`holdOutline`). */
let outlineReads: ((answer: TreeAnswer) => void)[] = [];
let holdOutline = false;
/** The width the page is drawn at (`drawPage`), which says how a press on Spec is made. */
let width = DESKTOP_WIDTH;

/** What the header's properties line draws for the count now: its words, the place it holds
 *  while the count's reads are out, or none. */
function countDrawn(): string {
  const line = document.querySelector(PROPERTIES_LINE);
  if (line === null) return "no line";
  if (line.querySelector("[data-whose-turn-slot]") !== null) return "held place";
  return line.querySelector('[data-testid="issue-whose-turn"]')?.textContent ?? "none";
}

beforeEach(() => {
  commits = [];
  specReads = [];
  outlineReads = [];
  holdOutline = false;
  tasks = tasksByHand();
  stubs = [
    ...stubReads(),
    spyOn(api, "getIssue").mockResolvedValue(issueDetails()),
    spyOn(api, "listComments").mockResolvedValue([...TWO_THREADS]),
    spyOn(api, "getIssueCoverage").mockResolvedValue(coverageRead(["r1", "r2"])),
    spyOn(api, "getMyState").mockResolvedValue({}),
    spyOn(api, "listProjectArchitectureSources").mockResolvedValue([]),
    // The Spec view's read is held until the case answers it, and Conversation's where the case
    // holds it; every other tree read answers.
    spyOn(api, "getIssueTree").mockImplementation((_key, query = {}) => {
      if (query.view === undefined && holdOutline) {
        const read = Promise.withResolvers<TreeAnswer>();
        outlineReads.push(read.resolve);
        return read.promise;
      }
      if (query.view !== "spec") return Promise.resolve(OUTLINE);
      const read = Promise.withResolvers<TreeAnswer>();
      specReads.push(read.resolve);
      return read.promise;
    }),
  ];
});
afterEach(() => {
  cleanup();
  tasks.restore();
  restoreViewport();
  for (const stub of stubs.reverse()) stub.mockRestore();
});

/** The page's root at Conversation's address at `at` px, 1440 unless given, each of its commits
 *  noted, and its client. */
function drawPage(at = DESKTOP_WIDTH): {
  readonly client: QueryClient;
  readonly view: RenderResult;
} {
  width = at;
  restoreViewport = stubViewport(at);
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
  });
  const view = render(
    <MemoryRouter initialEntries={[presetPath(KEY, "conversation")]}>
      <AppProviders client={client}>
        <Profiler
          id="page"
          onRender={() => {
            commits.push({
              count: countDrawn(),
              spec: document.querySelectorAll(SPEC_ROW).length,
            });
          }}
        >
          <IssueOutlinePage />
        </Profiler>
      </AppProviders>
    </MemoryRouter>
  );
  return { client, view };
}

/** Waits until the count reads `count`, running the page's tasks as it asks for them. */
function countReads(count: string): Promise<void> {
  return waitFor(async () => {
    await tasks.runAll();
    expect(countDrawn(), "the header's count").toBe(count);
  });
}

/** The press on Spec: from 1280 px up its control of the view row, and below that its item in
 *  the one control's menu, opened first. */
async function pressSpec(view: RenderResult): Promise<void> {
  if (width === DESKTOP_WIDTH) {
    const toolbar = await view.findByRole("toolbar", { name: CONTROL_LABELS.presets });
    const button = within(toolbar).getByRole("button", { name: PRESET_NAMES.spec });
    act(() => button.click());
    return;
  }
  const presets = await view.findByTestId("issue-presets");
  const chooser = presets.querySelector<HTMLElement>('button[aria-haspopup="menu"]');
  if (chooser === null) throw new Error("the row drew no one control");
  act(() => chooser.click());
  const item = [...presets.querySelectorAll<HTMLElement>('[role="menuitemradio"]')].find(
    (each) => each.querySelector("span[id]")?.textContent === PRESET_NAMES.spec
  );
  if (item === undefined) throw new Error("the menu holds no Spec");
  act(() => item.click());
}

/** Answers the Spec view's read the press sent, and waits until Spec's rows are drawn, running
 *  the page's tasks as it asks for them. */
async function answerSpec(view: RenderResult): Promise<void> {
  const answer = specReads.shift();
  if (answer === undefined) throw new Error("no Spec read is out");
  await act(async () => answer(SPEC_VIEW));
  await waitFor(async () => {
    await tasks.runAll();
    expect(view.container.querySelector(SPEC_ROW), "Spec drew no row").not.toBeNull();
  });
}

/** The counts the commits from `from` drew before the first of them that drew Spec's rows, and
 *  that commit's own. */
function beforeSpecDrew(from: number): { readonly before: string[]; readonly drew: Commit } {
  const since = commits.slice(from);
  const drew = since.findIndex((commit) => commit.spec > 0);
  expect(drew, "no commit drew Spec's rows").toBeGreaterThanOrEqual(0);
  return {
    before: since.slice(0, drew).map((commit) => commit.count),
    drew: since[drew] as Commit,
  };
}

/** Holds every animation frame asked for until `run`, which runs them as one frame and then the
 *  task each of them asked for with `setTimeout`: the frame clock, so a case says when the page
 *  has painted. */
function holdFrames(): { readonly restore: () => void; readonly run: () => Promise<void> } {
  const held = new Map<number, FrameRequestCallback>();
  let next = 0;
  const frames = spyOn(window, "requestAnimationFrame").mockImplementation((callback) => {
    next += 1;
    held.set(next, callback);
    return next;
  });
  const cancels = spyOn(window, "cancelAnimationFrame").mockImplementation((id) => {
    held.delete(id);
  });
  return {
    restore: () => {
      frames.mockRestore();
      cancels.mockRestore();
    },
    run: async () => {
      const callbacks = [...held.values()];
      held.clear();
      await act(async () => {
        for (const callback of callbacks) callback(performance.now());
        const timers = Promise.withResolvers<void>();
        setTimeout(timers.resolve, 0);
        await timers.promise;
      });
    },
  };
}

/** One task of the page's that ran (`tasksByHand`): the priority it was asked for at, and the
 *  header's count before and after it. */
interface RanTask {
  readonly after: string;
  readonly before: string;
  readonly priority: string;
}

/** Each task of the page's asked for from now on, as it runs (`RanTask`), in the order they ran:
 *  the task clock `tasksByHand` holds, read by priority and by what each task drew. */
function watchTasks(): RanTask[] {
  const ran: RanTask[] = [];
  const scheduler: unknown = Reflect.get(globalThis, "scheduler");
  if (typeof scheduler !== "object" || scheduler === null || !("postTask" in scheduler)) {
    throw new Error("no task clock stands");
  }
  const postTask = scheduler.postTask as (
    callback: () => unknown,
    options?: { priority?: string; signal?: AbortSignal }
  ) => Promise<unknown>;
  Object.defineProperty(globalThis, "scheduler", {
    configurable: true,
    value: {
      postTask: (callback: () => unknown, options?: { priority?: string; signal?: AbortSignal }) =>
        postTask((): unknown => {
          const before = countDrawn();
          const answer = callback();
          ran.push({ after: countDrawn(), before, priority: options?.priority ?? "user-visible" });
          return answer;
        }, options),
    },
  });
  return ran;
}

// Row 1: a read of the count's inputs that answers while a press waits leaves the count it drew.
test("a read of the count that answers while a press waits on its view draws the view first, and the count after", async () => {
  const decisions = Promise.withResolvers<IssueDecisions>();
  stubs.push(spyOn(api, "getIssueDecisions").mockImplementation(() => decisions.promise));
  const { view } = drawPage();
  await countReads("held place");

  const from = commits.length;
  await pressSpec(view);
  const asPressed = countDrawn();
  expect(asPressed, "the press's commit changed the count").toBe("held place");
  await act(async () => decisions.resolve(decisionsRead([waitingDecision("asked", "r1")])));
  await tasks.runAll();
  expect(countDrawn(), "the decisions' answer drew the count before Spec drew").toBe(asPressed);
  await answerSpec(view);

  const { before, drew } = beforeSpecDrew(from);
  expect(
    before.filter((count) => count !== asPressed),
    "a commit before the one that drew Spec's rows drew another count"
  ).toEqual([]);
  expect(drew.count, "the commit that drew Spec's rows drew another count").toBe(asPressed);
  // The hold is let go once Spec has drawn and painted, in a task of its own.
  await countReads("Waiting on you (1)");
});

// Row 2: once the view pressed has drawn and the frame that holds it is painted, the held inputs
// are let go in one task asked for at background priority, and the count draws what it draws
// today. Until that frame is painted no task lets them go, however many run.
test("once the view pressed has drawn and painted, its held count is let go in one background task", async () => {
  const decisions = Promise.withResolvers<IssueDecisions>();
  stubs.push(spyOn(api, "getIssueDecisions").mockImplementation(() => decisions.promise));
  const { view } = drawPage();
  await countReads("held place");
  await pressSpec(view);
  await act(async () => decisions.resolve(decisionsRead([waitingDecision("asked", "r1")])));
  await tasks.runAll();
  expect(countDrawn(), "the decisions' answer drew the count before Spec drew").toBe("held place");

  const frames = holdFrames();
  try {
    const ran = watchTasks();
    await answerSpec(view);
    await tasks.runAll();
    expect(countDrawn(), "the count was let go before the frame that holds Spec was painted").toBe(
      "held place"
    );
    expect(
      ran.filter((task) => task.before !== task.after),
      "a task before the paint changed the count"
    ).toEqual([]);

    await frames.run();
    await tasks.runAll();
    expect(
      ran.filter((task) => task.before !== task.after),
      "the count was not let go in one task at background priority once Spec was painted"
    ).toEqual([{ after: "Waiting on you (1)", before: "held place", priority: "background" }]);
  } finally {
    frames.restore();
  }
  expect(countDrawn(), "the count let go is not today's").toBe("Waiting on you (1)");
});

// Row 4 (with the case after it, for the tree read):
// Decision 583, amended: no count that may be low is shown as final. A count drawn final as the
// press is made, held while a read it is worked out from answers with another decision that
// waits, takes the "+" of a count with more to read until the hold is let go.
test("a count held behind a read that answered while the press waits takes its +, and is never shown as final", async () => {
  const first = decisionsRead([waitingDecision("asked", "r1")]);
  const again = Promise.withResolvers<IssueDecisions>();
  let reads = 0;
  stubs.push(
    spyOn(api, "getIssueDecisions").mockImplementation(() => {
      reads += 1;
      return reads === 1 ? Promise.resolve(first) : again.promise;
    })
  );
  const { client, view } = drawPage();
  await countReads("Waiting on you (1)");

  const from = commits.length;
  await pressSpec(view);
  expect(countDrawn(), "the press's commit changed the count").toBe("Waiting on you (1)");
  await act(async () => {
    void client.invalidateQueries({ queryKey: issueDecisionsQuery(KEY, true).queryKey });
  });
  expect(reads, "the decisions were not read again").toBe(2);
  const answered = commits.length;
  await act(async () =>
    again.resolve(
      decisionsRead([waitingDecision("asked", "r1"), waitingDecision("also-asked", "r2")])
    )
  );
  await tasks.runAll();
  expect(countDrawn(), "the count held behind the decisions' answer was shown as final").toBe(
    "Waiting on you (1+)"
  );
  await answerSpec(view);

  const { before, drew } = beforeSpecDrew(from);
  const afterAnswer = before.slice(answered - from);
  expect(
    afterAnswer.filter((count) => count !== "Waiting on you (1+)"),
    "a commit after the decisions' answer and before Spec drew drew a count shown as final"
  ).toEqual([]);
  expect(drew.count, "the commit that drew Spec's rows showed the count as final").toBe(
    "Waiting on you (1+)"
  );
  await countReads("Waiting on you (2)");
});

// Row 4, for the tree read:
// Decision 583, amended, as the tree read brings it: while the tree read is out every agent's
// decision is marked, and the count takes "+". Held while that read answers, the count keeps its
// "+" until the hold is let go, and is never drawn final from the reads it was held at.
test("a count with its + held while the tree read answers keeps its + until the view pressed has drawn", async () => {
  holdOutline = true;
  stubs.push(
    spyOn(api, "getIssueDecisions").mockResolvedValue(
      decisionsRead([waitingDecision("asked", "r1")])
    )
  );
  const { view } = drawPage();
  await countReads("Waiting on you (0+)");

  const from = commits.length;
  await pressSpec(view);
  const outline = outlineReads.shift();
  if (outline === undefined) throw new Error("Conversation's read is not out");
  await act(async () => outline(OUTLINE));
  await tasks.runAll();
  expect(countDrawn(), "the tree read's answer drew the count before Spec drew").toBe(
    "Waiting on you (0+)"
  );
  await answerSpec(view);

  const { before, drew } = beforeSpecDrew(from);
  expect(
    before.filter((count) => count !== "Waiting on you (0+)"),
    "a commit before the one that drew Spec's rows drew the count without its +"
  ).toEqual([]);
  expect(drew.count, "the commit that drew Spec's rows drew the count without its +").toBe(
    "Waiting on you (0+)"
  );
  await countReads("Waiting on you (1)");
});

// Row 3:
// The control: with no press nothing is held, and the count changes in the commit of the
// decisions' answer, before any task of the page runs.
test("with no press, the count changes in the commit of the decisions' answer", async () => {
  const decisions = Promise.withResolvers<IssueDecisions>();
  stubs.push(spyOn(api, "getIssueDecisions").mockImplementation(() => decisions.promise));
  const { view } = drawPage();
  await waitFor(async () => {
    await tasks.runAll();
    expect(view.container.querySelector(PROPERTIES_LINE), "no header line").not.toBeNull();
    expect(countDrawn(), "the header's count").toBe("held place");
  });

  const from = commits.length;
  await act(async () => decisions.resolve(decisionsRead([waitingDecision("asked", "r1")])));
  expect(
    commits.slice(from).map((commit) => commit.count),
    "the decisions' answer did not draw the count in its own commit"
  ).toContain("Waiting on you (1)");
  expect(countDrawn(), "the count after the decisions' answer").toBe("Waiting on you (1)");
  await waitFor(async () => {
    await tasks.runAll();
    expect(view.container.querySelector(OUTLINE_ROW), "Conversation drew no row").not.toBeNull();
  });
  expect(countDrawn(), "the count after the page's tasks").toBe("Waiting on you (1)");
});

/**
 * What the count draws in the commit of each of two answers of the decisions read while a press
 * on Spec waits, at `at` px: the first with one more decision waiting on the reader than the
 * count drew as the press was made, which keeps the count's box, and the second with none, so
 * that the agents' turn takes the count's place (`AGENTS_ASK`). Each is read in its answer's own
 * commit, before any task of the page runs. The view pressed is then drawn and the hold let go.
 */
async function countsWhileBoxChanges(
  at: number
): Promise<{ readonly sameBox: string; readonly otherBox: string; readonly otherDrawn: string[] }> {
  const answers = [
    Promise.withResolvers<IssueDecisions>(),
    Promise.withResolvers<IssueDecisions>(),
  ] as const;
  let reads = 0;
  stubs.push(
    spyOn(api, "getIssue").mockResolvedValue({
      ...issueDetails(),
      open_asks: [{ ...AGENTS_ASK, last_reply: null }],
    }),
    spyOn(api, "getIssueDecisions").mockImplementation(() => {
      reads += 1;
      const held = answers[reads - 2];
      return held === undefined
        ? Promise.resolve(decisionsRead([waitingDecision("asked", "r1")]))
        : held.promise;
    })
  );
  const { client, view } = drawPage(at);
  await countReads("Waiting on you (1)");
  await pressSpec(view);
  const readAgain = () =>
    act(async () => {
      void client.invalidateQueries({ queryKey: issueDecisionsQuery(KEY, true).queryKey });
    });

  await readAgain();
  await act(async () =>
    answers[0].resolve(
      decisionsRead([waitingDecision("asked", "r1"), waitingDecision("also-asked", "r2")])
    )
  );
  const sameBox = countDrawn();
  await readAgain();
  const from = commits.length;
  await act(async () => answers[1].resolve(decisionsRead([])));
  const otherBox = countDrawn();
  const otherDrawn = commits.slice(from).map((commit) => commit.count);
  await answerSpec(view);
  await countReads("Waiting on agents (1)");
  return { otherBox, otherDrawn, sameBox };
}

// Row 5: at every width, a count the hold would change later in a way that changes its box -
// here the agents' turn taking its place - is drawn as today, in the commit of the read that
// changes it, so its change cannot move the view pressed once that view is drawn: at 390 px,
// where the header's properties line wraps, a box of another width can wrap the line anew and
// move the stage under it, and at 1440 px it moves the approval control after the count along
// the line. A change that keeps the count's box stays held, with its "+", at both widths.
test("at every width, a read that changes the count's box while a press waits draws the count as today, in its own commit", async () => {
  for (const at of [PHONE_WIDTH, DESKTOP_WIDTH]) {
    const counts = await countsWhileBoxChanges(at);
    expect(counts.sameBox, `a read that keeps the count's box was not held at ${at} px`).toBe(
      "Waiting on you (1+)"
    );
    expect(
      counts.otherDrawn,
      `the read that puts the agents' turn in the count's place did not draw it in its own commit at ${at} px`
    ).toContain("Waiting on agents (1)");
    expect(counts.otherBox, `the count after that read, before any task, at ${at} px`).toBe(
      "Waiting on agents (1)"
    );
    // The next width draws a page of its own, from no commit and no read of Spec out.
    cleanup();
    restoreViewport();
    commits = [];
    specReads = [];
  }
});
