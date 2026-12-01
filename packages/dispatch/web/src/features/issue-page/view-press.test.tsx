import { afterEach, beforeEach, expect, spyOn, test } from "bun:test";
import { QueryClient } from "@tanstack/react-query";
import { act, cleanup, type RenderResult, render, waitFor, within } from "@testing-library/react";
import { Profiler } from "react";
import { MemoryRouter } from "react-router-dom";

import { ApiError, api } from "../../api/client";
import type { TreeFilter } from "../../api/queries";
import type { Comment, IssueDetails } from "../../api/types";
import { issueDecisionsQuery } from "../doc/spec-marks";
import { answeredAsk } from "../inbox/ask-card-fixture";
import { DESKTOP_WIDTH, PHONE_WIDTH, stubViewport } from "../margin/margin-fixture";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import {
  artifact,
  issueDetails,
  KEY,
  SPEC_DOCUMENT,
  specRef,
} from "./decisions-filter/decisions-fixtures";
import { IssueOutlinePage } from "./IssueOutlinePage";
import * as issuePresetsModule from "./IssuePresets";
import { presetPath } from "./issue-address";
import * as issueTreeModule from "./issue-tree";
import { framesByHand, readComment, TWO_THREADS, waitInAct } from "./outline-fixtures";
import { CONTROL_LABELS, PRESET_NAMES, type Preset } from "./page-words";
import { type TasksByHand, tasksByHand } from "./slices-fixtures";
import { FAILED_READ_RETRY } from "./slots/failed-read-line";
import { AppProviders, commentNodes, inDocument, stubReads, treeOf } from "./slots/stage-fixtures";
import { coverageRead } from "./spec-filter/spec-fixtures";
import { treeNode, treeTuple } from "./tree-read/tree-fixtures";
import { type TreeAnswer, type TreeAnswerNode, viewQuery } from "./tree-read/tree-read";
import type { IssueTreeView } from "./useIssueTree";
import * as useIssueTreeModule from "./useIssueTree";
import { check, VERIFICATION_SLUG } from "./verification-filter/verification-fixtures";

/**
 * A press on a view whose rows need a read (R2's three limits; the plan's state table "A press on
 * a view whose rows need a read", one case for each of its eight rows). The page's whole root is
 * drawn at an issue's address (`IssueOutlinePage`), under what the app provides above it, with the
 * api client's tree reads held by the case: each is a promise the case answers or refuses when it
 * chooses, so a case reads the page in the press's commit, before any read the press sent has
 * answered, and in the commit after the answer.
 *
 * The press's commit is what the document holds once `act` has run the press's click and every
 * render it asked for, with no read answered in between: React commits a press's update in the
 * task of its event, before the browser paints that frame. A read sent from the press's handler is
 * sent before that commit, so the request log notes, for each tree read, which view control read
 * as current as the read was asked for (`asked`): the control of the view the press left, where
 * the handler sent it.
 *
 * The view's place shows that it loads while its read is out: the view's tree reads busy
 * (`aria-busy="true"`), as the load rows read it (`e2e/issue-page-load.ts`' `VIEW_LOADS_SELECTOR`),
 * and as Plan's empty tree reads while a read of it is out.
 */

/** The mark of a view's place while its read is out, as the load rows read it. */
const VIEW_LOADS = '[data-issue-page] [aria-busy="true"]';

/** A statement of the Spec view, drawn from its view read. */
const SPEC_ROW = "[data-spec-statement]";

/** A row of the outline: Conversation's, and Graph's. */
const OUTLINE_ROW = "[data-issue-body] [data-node-row]";

/** Which read a call of the tree route is: a view's by its name, else the outline's. */
type TreeReadName = "conversation" | "graph" | "plan" | "spec" | "verification";

/** One call of the tree route: which read, and the view control that read as current as it was
 *  asked for (`asked`), and the call's own abort signal. */
interface AskedRead {
  readonly asked: string | undefined;
  readonly read: TreeReadName;
  readonly signal: AbortSignal | undefined;
}

/** Each tree read's answer a case holds: one promise per call, answered or refused by the case,
 *  in the order the calls were made. */
interface HeldRead {
  readonly answer: (with_: TreeAnswer) => Promise<void>;
  readonly refuse: () => Promise<void>;
}

/** The two statements of the spec, as the Spec view's read answers them: the view's own nodes
 *  (`role: "query"`), each a block of the spec. */
const SPEC_VIEW: TreeAnswer = treeOf(
  ["r1", "r2"].map((id, position) => ({
    ...treeNode(id, "requirement", KEY, {
      ...inDocument(SPEC_DOCUMENT, position),
      text: `**${id.toUpperCase()}.** The page draws ${id}.`,
    }),
    role: "query" as const,
  }))
);

/** Conversation's read and Graph's: the issue's two threads. */
const OUTLINE: TreeAnswer = treeOf(commentNodes(TWO_THREADS));

/** The issue the cases draw: the fixtures' one, which holds its spec, with a plan as well, so the
 *  Plan view waits on its own view read, which a load of Conversation sends with it. */
const PLAN_DOCUMENT = artifact("artifact-plan", "plan-md");
function plannedIssue(): IssueDetails {
  const issue = issueDetails();
  return {
    ...issue,
    artifacts: [...(issue.artifacts ?? []), PLAN_DOCUMENT],
    plan_artifact_id: PLAN_DOCUMENT.id,
    queries: [
      {
        artifact_id: PLAN_DOCUMENT.id,
        query: "plan",
        subtree: `issue:${KEY}`,
        takes: ["plan_task", "plan_role"],
      },
    ],
  };
}

let stubs: { mockRestore(): void }[] = [];
let restoreViewport: () => void = () => {};
let tasks: TasksByHand;
/** Every call of the tree route since the case began, in order. */
let log: AskedRead[] = [];
/** The calls still held, by read, each the first not answered yet first. */
let held: Map<TreeReadName, HeldRead[]> = new Map();

/** The control of the view row that reads as current now, by its name. */
function currentControl(): string | undefined {
  const pressed = document.querySelector(
    '[data-testid="issue-presets"] button[aria-pressed="true"] [data-preset-name]'
  );
  const named =
    pressed ?? document.querySelector('[data-testid="issue-presets"] [data-preset-name]');
  return named?.textContent ?? undefined;
}

/** The read a call of the tree route makes, by its query. */
function readOf(query: {
  readonly kind?: readonly string[];
  readonly view?: string;
}): TreeReadName {
  if (query.view !== undefined) return query.view as TreeReadName;
  return query.kind === undefined ? "graph" : "conversation";
}

/** The calls of the tree route for `read`, in order. */
function sent(read: TreeReadName): AskedRead[] {
  return log.filter((call) => call.read === read);
}

/** Answers or refuses the first held call of `read`, inside `act`, so the commit it brings is
 *  made before the case reads the page. */
function heldCall(read: TreeReadName): HeldRead {
  const calls = held.get(read) ?? [];
  const call = calls.shift();
  if (call === undefined) throw new Error(`no call of the ${read} read is held`);
  return call;
}

beforeEach(() => {
  log = [];
  held = new Map();
  tasks = tasksByHand();
  stubs = [
    ...stubReads(),
    spyOn(api, "getIssue").mockResolvedValue(plannedIssue()),
    spyOn(api, "listComments").mockResolvedValue([...TWO_THREADS]),
    spyOn(api, "getIssueCoverage").mockResolvedValue(coverageRead(["r1", "r2"])),
    spyOn(api, "getMyState").mockResolvedValue({}),
    spyOn(api, "listProjectArchitectureSources").mockResolvedValue([]),
    // Each tree read is held until the case answers it; the request log notes which view control
    // read as current as it was asked for.
    spyOn(api, "getIssueTree").mockImplementation((_key, query = {}, options = {}) => {
      const read = readOf(query);
      log.push({ asked: currentControl(), read, signal: options.signal });
      const answer = Promise.withResolvers<TreeAnswer>();
      const calls = held.get(read) ?? [];
      calls.push({
        answer: async (with_) => {
          await act(async () => answer.resolve(with_));
          await tasks.runAll();
        },
        refuse: () =>
          act(async () =>
            answer.reject(new ApiError(503, { code: "UNAVAILABLE", error: "refused" }))
          ),
      });
      held.set(read, calls);
      return answer.promise;
    }),
  ];
});
afterEach(() => {
  cleanup();
  tasks.restore();
  restoreViewport();
  for (const stub of stubs.reverse()) stub.mockRestore();
});

/** The page's root at `preset`'s address of the fixtures' issue, at `width`, under what the app
 *  provides above it, with a client as the page's tests take one: no read tried again, and none
 *  read again by its age. */
function drawPage(
  preset: Preset,
  width = DESKTOP_WIDTH
): { client: QueryClient; view: RenderResult } {
  restoreViewport = stubViewport(width);
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
  });
  const view = render(
    <MemoryRouter initialEntries={[presetPath(KEY, preset)]}>
      <AppProviders client={client}>
        <IssueOutlinePage />
      </AppProviders>
    </MemoryRouter>
  );
  return { client, view };
}

/** The view row's control of `preset`, from 1280 px up, once the row is drawn. */
async function control(view: RenderResult, preset: Preset): Promise<HTMLElement> {
  const toolbar = await view.findByRole("toolbar", { name: CONTROL_LABELS.presets });
  return within(toolbar).getByRole("button", { name: PRESET_NAMES[preset] });
}

/** Presses `button` and runs every render the press asks for, with no read answered between. */
function press(button: HTMLElement): void {
  act(() => button.click());
}

/** Conversation's load with its outline read answered and its rows drawn; Plan's read, sent with
 *  the load, is still held. */
async function conversationLoaded(view: RenderResult): Promise<void> {
  await waitFor(() =>
    expect(sent("conversation"), "the load sent no Conversation read").toHaveLength(1)
  );
  await heldCall("conversation").answer(OUTLINE);
  await waitFor(() =>
    expect(
      view.container.querySelector(OUTLINE_ROW),
      "Conversation drew no row once its read answered"
    ).not.toBeNull()
  );
}

// Row 1. A view whose read answered earlier in the load draws its first screen from that answer in
// the press's commit, and the press sends nothing.
test("a press on a view whose read is held draws its first screen in the press's commit and sends nothing", async () => {
  const { view } = drawPage("conversation");
  await conversationLoaded(view);
  press(await control(view, "spec"));
  await heldCall("spec").answer(SPEC_VIEW);
  await waitFor(() =>
    expect(view.container.querySelector(SPEC_ROW), "Spec drew no statement").not.toBeNull()
  );
  press(await control(view, "conversation"));
  await waitFor(() => expect(view.container.querySelector(OUTLINE_ROW)).not.toBeNull());
  const before = log.length;

  press(await control(view, "spec"));
  expect(currentControl(), "the press left Spec's control off in its commit").toBe("Spec");
  expect(
    view.container.querySelectorAll(SPEC_ROW).length,
    "the press drew no statement of the held answer in its commit"
  ).toBe(2);
  expect(
    view.container.querySelector(VIEW_LOADS),
    "the view's place reads as loading with its read held"
  ).toBeNull();
  expect(log.slice(before), "the press on a view whose read is held sent a read").toEqual([]);
});

// Row 2. A view whose read no one has sent: the press's handler sends it, before the commit, and
// in the press's commit the control reads as current and the view's place shows that it loads.
test("a press on a view whose read is not sent sends it from the handler, and its commit shows the view loading", async () => {
  const { view } = drawPage("conversation");
  await conversationLoaded(view);
  expect(sent("spec"), "a load of Conversation sent Spec's read").toEqual([]);

  press(await control(view, "spec"));
  expect(
    sent("spec").map((call) => call.asked),
    "Spec's read was not sent from the press's handler, before the commit that turned Spec on"
  ).toEqual(["Conversation"]);
  expect(currentControl(), "the press left Spec's control off in its commit").toBe("Spec");
  expect(
    view.container.querySelector(VIEW_LOADS),
    "the view's place does not show that it loads in the press's commit"
  ).not.toBeNull();
});

// Row 3. Plan's read goes out with every load of Conversation: a press on Plan while it is out
// sends no second request, and its commit shows the view loading.
test("a press on a view whose read is in flight sends no second request, and its commit shows the view loading", async () => {
  const { view } = drawPage("conversation");
  await conversationLoaded(view);
  await waitFor(() => expect(sent("plan"), "the load sent no Plan read").toHaveLength(1));

  press(await control(view, "plan"));
  expect(currentControl(), "the press left Plan's control off in its commit").toBe("Plan");
  expect(
    view.container.querySelector(VIEW_LOADS),
    "the view's place does not show that it loads in the press's commit"
  ).not.toBeNull();
  await act(async () => {});
  expect(sent("plan"), "the press sent Plan's read a second time").toHaveLength(1);
  // The view left goes off the page in a task after the press's loading frame is painted
  // (`view-press.tsx`'s `leave`); wait for it here, so its update lands inside the case and not
  // after it, whenever the runner paints that frame.
  await waitFor(() =>
    expect(
      view.container.querySelector(OUTLINE_ROW),
      "the press left Conversation's rows up"
    ).toBeNull()
  );
});

// Row 4. A view whose read was refused: the press's commit draws the failed read's line with its
// Retry, as at the base, and no read is sent until Retry.
test("a press on a view whose read was refused draws its failed read's line and sends nothing until Retry", async () => {
  const { view } = drawPage("conversation");
  await conversationLoaded(view);
  press(await control(view, "spec"));
  await heldCall("spec").refuse();
  await waitFor(() =>
    expect(
      view.container.querySelector(FAILED_READ_RETRY),
      "Spec drew no failed read's line once its read was refused"
    ).not.toBeNull()
  );
  press(await control(view, "conversation"));
  await waitFor(() => expect(view.container.querySelector(OUTLINE_ROW)).not.toBeNull());

  press(await control(view, "spec"));
  expect(currentControl(), "the press left Spec's control off in its commit").toBe("Spec");
  expect(
    view.container.querySelector(FAILED_READ_RETRY),
    "the press's commit drew no failed read's line with its Retry"
  ).not.toBeNull();
  await act(async () => {});
  expect(sent("spec"), "the press read a refused view again before Retry").toHaveLength(1);

  const retry = view.container.querySelector<HTMLElement>(FAILED_READ_RETRY);
  if (retry === null) throw new Error("the line holds no Retry");
  act(() => retry.click());
  await waitFor(() => expect(sent("spec"), "Retry sent no read of the view").toHaveLength(2));
});

// Row 5. The read a press sent answers: the commit after the answer draws the view's first screen,
// and the place's loading mark goes in that commit; no frame shows the rows and the mark together.
test("the read a press sent answers: one commit draws the view's first screen and takes the loading mark off", async () => {
  const { view } = drawPage("conversation");
  await conversationLoaded(view);
  press(await control(view, "spec"));
  expect(view.container.querySelector(VIEW_LOADS), "the press drew no loading mark").not.toBeNull();
  // Each change of the document is read as it lands: a frame is painted only between tasks, so a
  // look at each change sees any state a frame could show.
  const both: number[] = [];
  const watch = new MutationObserver(() => {
    const rows = view.container.querySelectorAll(SPEC_ROW).length;
    if (rows > 0 && view.container.querySelector(VIEW_LOADS) !== null) both.push(rows);
  });
  watch.observe(view.container, { attributes: true, childList: true, subtree: true });
  try {
    await heldCall("spec").answer(SPEC_VIEW);
    expect(
      view.container.querySelectorAll(SPEC_ROW).length,
      "the commit after the answer drew no statement"
    ).toBe(2);
    expect(
      view.container.querySelector(VIEW_LOADS),
      "the loading mark stayed once the view drew its first screen"
    ).toBeNull();
    expect(both, "a state held the view's rows and its loading mark together").toEqual([]);
  } finally {
    watch.disconnect();
  }
});

// Row 6. A press on another view while the read the first press sent is out: the second control
// reads as current in its own press's commit, the first read goes on and its answer is kept for
// its view, and the first view draws no row.
test("a press on another view while the first press's read is out turns the second on, and the first read's answer is kept", async () => {
  const { client, view } = drawPage("conversation");
  await conversationLoaded(view);
  press(await control(view, "spec"));
  await waitFor(() => expect(sent("spec")).toHaveLength(1));

  press(await control(view, "verification"));
  expect(currentControl(), "the second press left Verification's control off in its commit").toBe(
    "Verification"
  );
  expect(sent("spec")[0]?.signal?.aborted ?? false, "the second press called off Spec's read").toBe(
    false
  );
  await heldCall("spec").answer(SPEC_VIEW);
  expect(
    client.getQueryData(["issue-tree", KEY, "spec"]),
    "Spec's answer was not kept for its view"
  ).toBeDefined();
  expect(view.container.querySelector(SPEC_ROW), "Spec drew a row under Verification").toBeNull();
  expect(currentControl(), "Spec's answer turned Verification off").toBe("Verification");
});

// Row 7. A press back to Conversation draws Conversation's first screen in the press's commit from
// the tree the owner built (`issue-tree-owner.tsx`): no tree is built again and no read is sent.
// From Spec, whose owner holds Conversation's tree, and from Graph, whose owner held Graph's.
test("a press back to Conversation draws its first screen in the press's commit, builds no tree and sends nothing", async () => {
  const { view } = drawPage("conversation");
  await conversationLoaded(view);
  press(await control(view, "graph"));
  await heldCall("graph").answer(OUTLINE);
  await waitFor(() =>
    expect(view.container.querySelector(OUTLINE_ROW), "Graph drew no row").not.toBeNull()
  );
  // Graph's read is sent once, from the press's handler: the body of the Conversation the press
  // left watched that read, and leaving gave up no read in flight for Graph's readers to send again.
  expect(
    sent("graph").map((call) => call.asked),
    "the press on Graph did not send Graph's read once, from its handler"
  ).toEqual(["Conversation"]);
  press(await control(view, "spec"));
  await heldCall("spec").answer(SPEC_VIEW);
  await waitFor(() => expect(view.container.querySelector(SPEC_ROW)).not.toBeNull());

  for (const from of ["spec", "graph"] as const) {
    if (from === "graph") {
      press(await control(view, "graph"));
      await waitFor(() => expect(view.container.querySelector(OUTLINE_ROW)).not.toBeNull());
    }
    const before = log.length;
    const builds = spyOn(issueTreeModule, "buildIssueTree");
    try {
      press(await control(view, "conversation"));
      expect(currentControl(), `the press from ${from} left Conversation's control off`).toBe(
        "Conversation"
      );
      expect(
        view.container.querySelector(OUTLINE_ROW),
        `the press from ${from} drew no row of Conversation in its commit`
      ).not.toBeNull();
      expect(builds, `the press from ${from} built the tree again`).not.toHaveBeenCalled();
      await act(async () => {});
      expect(log.slice(before), `the press from ${from} sent a read`).toEqual([]);
    } finally {
      builds.mockRestore();
    }
  }
});

// Row 8. A press while the load's reads are still out: the control reads as current in the press's
// commit, and the view draws once the reads it needs answer, by rows 1 to 5.
test("a press during the load turns the view on in its commit, and the view draws once its reads answer", async () => {
  const { view } = drawPage("conversation");
  await waitFor(() => expect(sent("conversation")).toHaveLength(1));
  const toolbar = await view.findByRole("toolbar", { name: CONTROL_LABELS.presets });
  expect(
    view.container.querySelector(OUTLINE_ROW),
    "Conversation drew a row before its read answered"
  ).toBeNull();

  press(within(toolbar).getByRole("button", { name: PRESET_NAMES.spec }));
  expect(currentControl(), "the press during the load left Spec's control off").toBe("Spec");
  expect(
    view.container.querySelector(VIEW_LOADS),
    "the view's place does not show that it loads in the press's commit"
  ).not.toBeNull();
  expect(
    sent("spec").map((call) => call.asked),
    "Spec's read was not sent from the press's handler"
  ).toEqual(["Conversation"]);
  await heldCall("spec").answer(SPEC_VIEW);
  await heldCall("conversation").answer(OUTLINE);
  await waitFor(() =>
    expect(
      view.container.querySelectorAll(SPEC_ROW).length,
      "Spec drew no statement once its reads answered"
    ).toBe(2)
  );
  expect(view.container.querySelector(VIEW_LOADS), "the loading mark stayed").toBeNull();
});

// At 390 px the view row is one control, whose press opens its menu in the press's commit; a press
// on a view in it is a press on that view, as above.
test("at 390 px a press on the one control opens its menu in its commit, and a view pressed in it sends its read from the handler", async () => {
  const { view } = drawPage("conversation", PHONE_WIDTH);
  await conversationLoaded(view);
  const presets = await view.findByTestId("issue-presets");
  const chooser = presets.querySelector<HTMLElement>('button[aria-haspopup="menu"]');
  if (chooser === null) throw new Error("the row drew no one control");

  press(chooser);
  expect(
    presets.querySelector('[role="menu"]'),
    "the press on the one control opened no menu in its commit"
  ).not.toBeNull();
  // Each item is named by its name and the signal it draws, so it is found by its name's own words.
  const spec = [...presets.querySelectorAll<HTMLElement>('[role="menuitemradio"]')].find(
    (item) => item.querySelector("span[id]")?.textContent === PRESET_NAMES.spec
  );
  if (spec === undefined) throw new Error("the menu holds no Spec");
  press(spec);
  expect(
    sent("spec").map((call) => call.asked),
    "Spec's read was not sent from the press's handler"
  ).toEqual(["Conversation"]);
  expect(
    presets.querySelector('button[aria-haspopup="menu"] [data-preset-name]')?.textContent,
    "the one control does not name Spec in the press's commit"
  ).toBe("Spec");
  expect(
    view.container.querySelector(VIEW_LOADS),
    "the view's place does not show that it loads in the press's commit"
  ).not.toBeNull();
});

// ---------------------------------------------------------------------------------------------
// The plan's table "A press on a view whose read has answered, while the tree is built" (the
// press profile's cut 3). During the load the outline's tree is built in slices after its first
// screen's prefix (`useIssueTree.ts`), and a filter draws from the whole tree, so it draws
// nothing until then. A press on a filter whose read has answered, made then, is made as one
// whose read is out (`view-press.tsx`): its commit has the control read as current and the view's
// place read busy over the view left, which the press's task leaves drawn; once the press's frame
// is painted the view left goes off in a task of its own, and the next task draws the view
// pressed, which draws its rows once its tree is built (row 1). The condition is the tree's, and
// not the view's or the width's: Plan, Decisions and Verification at 390 px, whose reads answer
// while the one control's menu is open, as the table names them, and Spec, whose read a load of
// a child issue sends with it, and every one of the four at 1440 px too. Conversation and Graph,
// which draw from a prefix of their own read, still move at once (`outline-first-screen.test.tsx`,
// rows 4 and 10). Once the tree is built, the same press moves in its own task, as before, with
// no frame added (row 2).
//
// Each case loads Conversation's address with a window two rows tall, so the first screen's
// prefix holds two rows and the rest is built after it, as on the largest issue's load; the
// tasks the page asks for are held (`tasksByHand`), and from the press on so are its frames
// (`framesByHand`). Each commit of the page is read as React makes it (`Profiler`'s `onRender`).
// Control: the press moves at once wherever its reads have answered, as at `9c596f29` (the
// tree's `building` taken out of `ViewPress.press`'s condition); row 1 fails, at the press's
// commit, for each view at each width.
// ---------------------------------------------------------------------------------------------

/** The least height a row of the outline is drawn at (`outline-first-screen.ts`' `MIN_ROW_PX`),
 *  and a window as tall as two of them. */
const BUILT_SCREEN_PX = 2 * 28;

/** The four filters, each drawn from the whole tree. */
const FILTERS = ["plan", "decisions", "verification", "spec"] as const satisfies readonly Preset[];
type Filter = (typeof FILTERS)[number];

/** Each filter's body in the stage, and its rows (`e2e/issue-page-load.ts`' `VIEW_ROW_SELECTOR`). */
const VIEW_BODY: Readonly<Record<Filter, string>> = {
  decisions: "[data-decisions-body]",
  plan: "[data-plan-body]",
  spec: "[data-spec-body]",
  verification: "[data-verification-body]",
};
const VIEW_ROWS: Readonly<Record<Filter, string>> = {
  decisions: "[data-decisions-body] [data-node-row]",
  plan: "[data-plan-body] :is([data-plan-bar-row], [data-plan-cycle-row], [data-node-row])",
  spec: "[data-spec-body] :is([data-spec-statement], [data-spec-other])",
  verification:
    "[data-verification-body] :is([data-verification-card], [data-verification-check], [data-verification-issue])",
};

/** The issue's Verification document, beside its spec and its plan, each in its role. */
const VERIFICATION_DOCUMENT = artifact("artifact-verification", VERIFICATION_SLUG);
function issueOfTheBuild(): IssueDetails {
  const issue = plannedIssue();
  return {
    ...issue,
    artifacts: [...(issue.artifacts ?? []), VERIFICATION_DOCUMENT],
    verification_artifact_id: VERIFICATION_DOCUMENT.id,
  };
}

/** Twelve threads of the issue, each a head and two replies, so the first screen's prefix holds
 *  the first and the rest is built after it. */
const LONG_THREADS: readonly Comment[] = Array.from({ length: 12 }, (_unused, at) => {
  const minute = at * 3 + 1;
  return [
    readComment(`head-${at}`, minute),
    readComment(`reply-${at}a`, minute + 1, `head-${at}`),
    readComment(`reply-${at}b`, minute + 2, `head-${at}`),
  ];
}).flat();

/** The question still open that the issue asks the reader: a row of the Decisions view. */
const OPEN_ASK = {
  ...answeredAsk({ answer: null, id: "ask-open", state: "open" }),
  last_reply: null,
};

/** The blocks of the issue's documents - the spec's statement, the Verification document's check
 *  that serves it, the plan's task - and the question still open. */
const BLOCKS: readonly TreeAnswerNode[] = [
  treeNode("r1", "requirement", KEY, {
    ...inDocument(SPEC_DOCUMENT),
    text: "**R1.** The page draws r1.",
  }),
  treeNode("c1", "check", "r1", inDocument(VERIFICATION_DOCUMENT)),
  treeNode("t1", "plan_task", KEY, {
    ...inDocument(PLAN_DOCUMENT),
    plan: { cycle: false, docs: [], needs: [], position: 0, size: null, skills: [] },
  }),
  treeNode(OPEN_ASK.id, "ask", KEY, { made_at: OPEN_ASK.created_at, text: OPEN_ASK.question }),
];
const SERVES = [treeTuple("serves", "c1", "r1")];

/** Conversation's read: the blocks and the threads. */
const LONG_OUTLINE: TreeAnswer = treeOf([...BLOCKS, ...commentNodes(LONG_THREADS)], SERVES);

/** Each filter's view read: its own blocks (`role: "query"`), and for Verification the statement
 *  its check serves (`role: "context"`). */
const OWN_KIND: Readonly<Record<TreeFilter, string>> = {
  plan: "plan_task",
  spec: "requirement",
  verification: "check",
};
function ownView(filter: TreeFilter): TreeAnswer {
  return treeOf(
    BLOCKS.flatMap((block): TreeAnswerNode[] => {
      if (block.supertag === OWN_KIND[filter]) return [{ ...block, role: "query" }];
      if (filter === "verification" && block.supertag === "requirement") {
        return [{ ...block, role: "context" }];
      }
      return [];
    }),
    SERVES
  );
}

/** What the page held at one commit: the view the view row reads as current, whether the view's
 *  place reads busy, how many rows of the outline it drew, and whether it drew the view pressed
 *  (`pressedBody`). */
interface BuildCommit {
  readonly busy: boolean;
  readonly current: string | undefined;
  readonly outline: number;
  readonly view: boolean;
}

/** Every commit of the page since the case drew it; the body of the view the case presses;
 *  Conversation's read, held until the case answers it; and the tree the page's owner last
 *  answered. */
let buildCommits: BuildCommit[] = [];
let pressedBody = VIEW_BODY.plan;
let answerLongOutline: (answer: TreeAnswer) => void = () => {};
let owner: IssueTreeView | undefined;

// The hook as its module defines it, read before a case's spy stands in for the module's export,
// which the owner reads from then on.
const useIssueTreeItself = useIssueTreeModule.useIssueTree;

/** Stands in, for one case, the reads of the build's fixture for the ones `beforeEach` set (each
 *  spy is the one it set, which `spyOn` hands back, so `afterEach` restores it), with
 *  Conversation's read held until the case answers it and each view read answering at once, and
 *  a window two rows tall; and draws the page's root at Conversation's address at `width`, each
 *  of its commits noted. */
function drawTheBuild(width: number): QueryClient {
  buildCommits = [];
  owner = undefined;
  const height = Object.getOwnPropertyDescriptor(window, "innerHeight");
  Object.defineProperty(window, "innerHeight", { configurable: true, value: BUILT_SCREEN_PX });
  stubs.push(
    {
      mockRestore: () => {
        if (height === undefined) Reflect.deleteProperty(window, "innerHeight");
        else Object.defineProperty(window, "innerHeight", height);
      },
    },
    spyOn(api, "getIssue").mockResolvedValue(issueOfTheBuild()),
    spyOn(api, "listComments").mockResolvedValue([...LONG_THREADS]),
    // The coverage of the spec's statement, which the plan's task and the check serve, and the
    // check's results: what the Plan and Verification views read beside the tree.
    spyOn(api, "getIssueCoverage").mockResolvedValue({
      gaps: [],
      has_plan: true,
      issue: KEY,
      requirements: [
        {
          block_id: "r1",
          checks: 1,
          gaps: [],
          plan_tasks: 1,
          ref: specRef("r1"),
          text: "The page draws r1.",
        },
      ],
      spec_artifact_id: SPEC_DOCUMENT.id,
    }),
    spyOn(api, "getIssueResults").mockResolvedValue({
      checks: [check({ block_id: "c1" })],
      issue: KEY,
      verification_artifact_id: VERIFICATION_DOCUMENT.id,
    }),
    spyOn(api, "listIssueAskThreads").mockResolvedValue([OPEN_ASK] as never),
    spyOn(api, "getIssueTree").mockImplementation((_key, query = {}) => {
      if (query.view !== undefined) return Promise.resolve(ownView(query.view as TreeFilter));
      const read = Promise.withResolvers<TreeAnswer>();
      answerLongOutline = read.resolve;
      return read.promise;
    }),
    spyOn(useIssueTreeModule, "useIssueTree").mockImplementation(
      function useOwnersTree(issue, warmMount) {
        const tree = useIssueTreeItself(issue, warmMount);
        if (warmMount !== true) owner = tree;
        return tree;
      }
    )
  );
  restoreViewport = stubViewport(width);
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
  });
  render(
    <MemoryRouter initialEntries={[presetPath(KEY, "conversation")]}>
      <AppProviders client={client}>
        <Profiler
          id="page"
          onRender={() => {
            buildCommits.push({
              busy: document.querySelector(VIEW_LOADS) !== null,
              current: currentControl(),
              outline: document.querySelectorAll(OUTLINE_ROW).length,
              view: document.querySelector(pressedBody) !== null,
            });
          }}
        >
          <IssueOutlinePage />
        </Profiler>
      </AppProviders>
    </MemoryRouter>
  );
  return client;
}

/** Runs the held tasks one at a time until `done` holds, or none is held; answers `done`. */
async function runTasksUntil(done: () => boolean, most = 400): Promise<boolean> {
  for (let ran = 0; ran < most && !done(); ran += 1) {
    if (!(await tasks.runNext())) break;
  }
  return done();
}

/** Lets the held frames come (`runFrames`), each followed by the timers set in it and one held
 *  task, until `done` holds. */
async function untilDone(runFrames: () => Promise<void>, done: () => boolean): Promise<boolean> {
  for (let turn = 0; turn < 400 && !done(); turn += 1) {
    await runFrames();
    await waitInAct(1);
    await runTasksUntil(done, 1);
  }
  return done();
}

/** Loads Conversation's address at `width` and answers its read; the view read of `preset` has
 *  answered by then, so a press on it sends nothing and waits on no read: Plan's, which the load
 *  sent, Verification's, which a load of an issue with children sends with it, and Spec's, which
 *  a load of a child issue does, both sent here by the case, and the decisions read, which every
 *  load sends. */
async function loadedWithItsRead(width: number, preset: Filter): Promise<void> {
  await warmMarkdownRenderer();
  pressedBody = VIEW_BODY[preset];
  const client = drawTheBuild(width);
  await waitFor(() => expect(api.getIssueTree, "the load sent no outline read").toHaveBeenCalled());
  await act(async () => answerLongOutline(LONG_OUTLINE));
  if (preset === "verification" || preset === "spec") {
    await act(async () => client.prefetchQuery(viewQuery(KEY, preset)));
  }
  const read =
    preset === "decisions"
      ? issueDecisionsQuery(KEY, true).queryKey
      : viewQuery(KEY, preset).queryKey;
  await waitFor(() =>
    expect(client.getQueryData(read), `${preset}'s read has not answered`).toBeDefined()
  );
}

/** Presses `preset` on the view row at `width`: from 1280 px up its own control, and below that
 *  the item in the one control's menu, opened first. Every render each click asks for is run,
 *  and no task and no frame. */
async function pressAt(width: number, preset: Preset): Promise<void> {
  const page = within(document.body);
  if (width >= 1280) {
    const toolbar = await page.findByRole("toolbar", { name: CONTROL_LABELS.presets });
    press(within(toolbar).getByRole("button", { name: PRESET_NAMES[preset] }));
    return;
  }
  const presets = await page.findByTestId("issue-presets");
  const chooser = presets.querySelector<HTMLElement>('button[aria-haspopup="menu"]');
  if (chooser === null) throw new Error("the row drew no one control");
  press(chooser);
  const item = [...presets.querySelectorAll<HTMLElement>('[role="menuitemradio"]')].find(
    (each) => each.querySelector("span[id]")?.textContent === PRESET_NAMES[preset]
  );
  if (item === undefined) throw new Error(`the menu holds no ${preset}`);
  press(item);
}

/** The page's commit in which the view row first read `name` as current since commit `from`. */
function commitNaming(from: number, name: string): BuildCommit {
  const commit = buildCommits.slice(from).find((each) => each.current === name);
  if (commit === undefined) throw new Error(`no commit of the press read ${name} as current`);
  return commit;
}

for (const width of [PHONE_WIDTH, DESKTOP_WIDTH]) {
  for (const preset of FILTERS) {
    const name = PRESET_NAMES[preset];

    // Row 1.
    test(`while the tree is built, at ${width} px a press on ${name} whose read answered shows it loading in its commit, takes the view left down after its task, and draws ${name} once the tree is built`, async () => {
      await loadedWithItsRead(width, preset);
      await runTasksUntil(() => owner?.firstScreen !== undefined, 40);
      await waitFor(() => expect(document.querySelector(OUTLINE_ROW)).not.toBeNull());
      expect(owner?.building, "the outline's tree was built before the press").toBe(true);
      const frames = framesByHand();
      stubs.push({ mockRestore: frames.restore });
      const from = buildCommits.length;
      await pressAt(width, preset);
      const pressed = commitNaming(from, name);
      expect(pressed.busy, "the press's commit has the view's place not busy").toBe(true);
      expect(pressed.outline, "the press's commit took Conversation's rows off").toBeGreaterThan(0);
      expect(pressed.view, `the press's commit drew ${name}`).toBe(false);
      expect(
        document.querySelectorAll(OUTLINE_ROW).length,
        "the press's task took Conversation's rows off"
      ).toBeGreaterThan(0);
      expect(document.querySelector(pressedBody), `the press's task drew ${name}`).toBeNull();
      expect(owner?.building, "the outline's tree was built in the press's task").toBe(true);

      // The press's frame: the view left goes off in a task of its own, the place still busy.
      await frames.run();
      await waitInAct(1);
      expect(
        document.querySelectorAll(OUTLINE_ROW).length,
        "the view left stayed drawn once the press's frame was painted"
      ).toBe(0);
      expect(document.querySelector(VIEW_LOADS), "the place stopped reading busy").not.toBeNull();
      expect(
        document.querySelector(pressedBody),
        `${name} was drawn with the view left`
      ).toBeNull();

      // A task after it draws the view pressed, in its loading state while its tree is built
      // (Plan's tree reads busy itself then), and its rows once the tree is built.
      expect(
        await runTasksUntil(() => document.querySelector(pressedBody) !== null),
        `${name} was never drawn after the view left went off`
      ).toBe(true);
      expect(
        await untilDone(
          () => frames.run(),
          () => owner?.building === false && document.querySelector(VIEW_ROWS[preset]) !== null
        ),
        `the whole tree was never built, or ${name} drew no row from it`
      ).toBe(true);
      expect(document.querySelector(VIEW_LOADS), "the view's place still reads busy").toBeNull();
    });

    // Row 2.
    test(`once the tree is built, at ${width} px a press on ${name} whose read answered moves to it in its own task, with no frame added`, async () => {
      await loadedWithItsRead(width, preset);
      await waitFor(async () => {
        await tasks.runAll();
        expect(owner?.building, "the outline's tree is still being built").toBe(false);
        expect(document.querySelector(OUTLINE_ROW)).not.toBeNull();
      });
      const frames = framesByHand();
      stubs.push({ mockRestore: frames.restore });
      const from = buildCommits.length;
      await pressAt(width, preset);
      const moved = commitNaming(from, name);
      expect(moved.view, `the press's commit did not draw ${name}`).toBe(true);
      expect(moved.outline, "the press's commit left Conversation's rows drawn").toBe(0);
      expect(
        buildCommits.slice(from).filter((commit) => commit.busy),
        "a commit of the press read busy"
      ).toEqual([]);
      expect(
        document.querySelector(pressedBody),
        `${name} was not drawn in the press's task, before any frame`
      ).not.toBeNull();
    });
  }
}

// ---------------------------------------------------------------------------------------------
// The view row's tab stop (the press profile's cut 3, its second part): a press that moves the
// address draws the view row in the press's commit alone. The control the toolbar's one tab stop
// rests on moves to the view turned on in the render that turns it on (`IssuePresets.tsx`),
// where an effect after that commit moved it at `9c596f29`, and drew the row again in a commit
// of its own. Each commit in which the row drew is read as React makes it (`Profiler`'s
// `onRender`, around the row's `IssuePresets`). Control: that effect put back in place of the
// render's move, as at `9c596f29`; the press draws the row in two commits, and the case fails.
// ---------------------------------------------------------------------------------------------

// The row as its module defines it, read before the case's spy stands in for the module's
// export, which the view row's slot reads from then on.
const IssuePresetsItself = issuePresetsModule.IssuePresets;

test("a press on a view whose read is held draws the view row in the press's commit alone, its tab stop on the view pressed", async () => {
  let rowCommits = 0;
  stubs.push(
    spyOn(issuePresetsModule, "IssuePresets").mockImplementation(function CountedRow(props) {
      return (
        <Profiler
          id="view-row"
          onRender={() => {
            rowCommits += 1;
          }}
        >
          <IssuePresetsItself {...props} />
        </Profiler>
      );
    })
  );
  const { view } = drawPage("conversation");
  await conversationLoaded(view);
  press(await control(view, "spec"));
  await heldCall("spec").answer(SPEC_VIEW);
  await waitFor(() => expect(view.container.querySelector(SPEC_ROW)).not.toBeNull());
  press(await control(view, "conversation"));
  await waitFor(() => expect(view.container.querySelector(OUTLINE_ROW)).not.toBeNull());
  await tasks.runAll();

  const before = rowCommits;
  const spec = await control(view, "spec");
  press(spec);
  expect(
    view.container.querySelectorAll(SPEC_ROW).length,
    "the press drew no statement of the held answer in its commit"
  ).toBe(2);
  expect(rowCommits - before, "the press drew the view row in other commits than its own").toBe(1);
  expect(spec.tabIndex, "the toolbar's tab stop is not on the view pressed").toBe(0);
  expect(
    (await control(view, "conversation")).tabIndex,
    "the toolbar's tab stop stayed on the view left"
  ).toBe(-1);
});
