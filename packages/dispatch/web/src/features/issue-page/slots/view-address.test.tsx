import { afterEach, beforeEach, expect, spyOn, test } from "bun:test";
import { QueryClient } from "@tanstack/react-query";
import { act, cleanup, render, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { type ReactNode, useState } from "react";
import { BrowserRouter, type NavigateFunction } from "react-router-dom";

import { afterFrameAndTasks, nextFrame } from "../../../__tests__/frames";
import { api } from "../../../api/client";
import type { ArtifactBlock, Ask, Comment, IssueDecisions, IssueDetails } from "../../../api/types";
import { KEY } from "../../decision-card/decision-fixture";
import {
  artifact,
  decisionsRead,
  issueDetails,
  SPEC_SLUG,
  specRef,
} from "../decisions-filter/decisions-fixtures";
import { presetPath } from "../issue-address";
import { framesByHand, TWO_THREADS, waitInAct } from "../outline-fixtures";
import { CONTROL_LABELS, PRESET_NAMES, STATE_LINES } from "../page-words";
import { blockNodeId } from "../statement-rules";
import { FAILED_READ_RETRY, nodeRowSelectorOf } from "../tree-focus";
import { check, VERIFICATION_SLUG } from "../verification-filter/verification-fixtures";
import {
  AddressedStage,
  AppProviders,
  commentGone,
  drawAtBrowserEntry,
  drawnSlot,
  drawStage,
  focusedRow,
  GONE_COMMENT,
  goneLineTakesFocus,
  REFUSED,
  renderAtBrowserEntry,
  retryTakesFocus,
  rowTakesFocus,
  stubReads,
  stubViewRowReads,
  ViewRowAndStage,
} from "./stage-fixtures";

let stubs: { mockRestore(): void }[] = [];
beforeEach(() => {
  stubs = stubReads();
});
afterEach(() => {
  cleanup();
  for (const stub of stubs) stub.mockRestore();
});

const PLAN_DOCUMENT = artifact("artifact-plan", "plan-md");
const VERIFICATION_DOCUMENT = artifact("artifact-verification", VERIFICATION_SLUG);

function verifiedIssue(): IssueDetails {
  const issue = issueDetails();
  return {
    ...issue,
    artifacts: [...(issue.artifacts ?? []), PLAN_DOCUMENT, VERIFICATION_DOCUMENT],
    plan_artifact_id: PLAN_DOCUMENT.id,
    verification_artifact_id: VERIFICATION_DOCUMENT.id,
  };
}

const STATEMENT = "r1";
const PLAN_TASK = "t1";
const CHECK = "c1";

function typedBlock(id: string, type: string, serves?: string): ArtifactBlock {
  return {
    attributes: serves === undefined ? [] : [{ kind: "block[]", name: "serves", value: serves }],
    from: 0,
    id,
    references: { asks: 0, comments: 0 },
    to: 1,
    token: id,
    type,
  };
}

const BLOCKS: Readonly<Record<string, readonly ArtifactBlock[]>> = {
  "artifact-spec": [typedBlock(STATEMENT, "requirement")],
  [PLAN_DOCUMENT.id]: [typedBlock(PLAN_TASK, "plan_task", specRef(STATEMENT))],
  [VERIFICATION_DOCUMENT.id]: [typedBlock(CHECK, "check", specRef(STATEMENT))],
};

function answerVerificationReads({ looseCheck = false }: { looseCheck?: boolean } = {}): void {
  spyOn(api, "getIssueCoverage").mockResolvedValue({
    gaps: [],
    has_plan: true,
    issue: KEY,
    requirements: [
      {
        block_id: STATEMENT,
        checks: looseCheck ? 0 : 1,
        gaps: [],
        plan_tasks: 1,
        ref: specRef(STATEMENT),
        text: "The page draws the plan.",
      },
    ],
    spec_artifact_id: "artifact-spec",
  });
  spyOn(api, "getArtifactBlocks").mockImplementation(async (id: string) =>
    looseCheck && id === VERIFICATION_DOCUMENT.id
      ? [typedBlock(CHECK, "check")]
      : [...(BLOCKS[id] ?? [])]
  );
  spyOn(api, "getIssueResults").mockResolvedValue({
    checks: [check({ block_id: CHECK })],
    issue: KEY,
    verification_artifact_id: VERIFICATION_DOCUMENT.id,
  });
  spyOn(api, "listComments").mockResolvedValue([...TWO_THREADS]);
}

const TASK_STEP = `[data-plan-body] [data-node-row][data-node-id="${blockNodeId(PLAN_DOCUMENT.slug, PLAN_TASK)}"]`;
const TASK_ROW = `[data-issue-body] [data-node-row][data-node-id="${blockNodeId(PLAN_DOCUMENT.slug, PLAN_TASK)}"]`;
const STATEMENT_ROW = `[data-issue-body] [data-node-row][data-node-id="${blockNodeId(SPEC_SLUG, STATEMENT)}"]`;
const COMMENT_ROW = '[data-issue-body] [data-node-row][data-node-id="head-b"]';

const PLAN_AND_SPEC = [
  ["Plan", "plan", "[data-plan-body]"],
  ["Spec", "spec", "[data-spec-body]"],
] as const;

test("a plan task under a statement, named on the Verification view's address, draws the outline in the view's place, with the focus on the task's row", async () => {
  answerVerificationReads();
  const task = blockNodeId(PLAN_DOCUMENT.slug, PLAN_TASK);
  const view = drawStage(`#b-${PLAN_TASK}`, { issue: verifiedIssue(), preset: "verification" });
  await waitFor(() =>
    expect(
      focusedRow(),
      `the plan task's address left the focus on ${focusedRow() ?? document.activeElement?.tagName}; the stage drew ${drawnSlot(view)}`
    ).toBe(task)
  );
  expect(drawnSlot(view), "the stage drew the view, which has no row for the plan task").toBe(
    "the body"
  );
  expect(
    view.container.querySelector("[data-verification-body]"),
    "the Verification view was drawn beside the outline"
  ).toBeNull();
  expect(focusedRow(), "the focus left the plan task's row").toBe(task);
});

test("a comment of the issue or a check, named on the Verification view's address, keeps the view, which draws it as a row", async () => {
  answerVerificationReads();
  for (const [after, row] of [
    ["?comment=head-b", "head-b"],
    [`#b-${CHECK}`, blockNodeId(VERIFICATION_SLUG, CHECK)],
  ] as const) {
    const messagesOut = Promise.withResolvers<[]>();
    spyOn(api, "listIssueMessages").mockReturnValue(messagesOut.promise);
    const view = drawStage(after, { issue: verifiedIssue(), preset: "verification" });
    await waitFor(() =>
      expect(
        view.container.querySelector(`[data-verification-body] [data-node-id="${row}"]`),
        `the Verification view drew no row for ${after}; the stage drew ${drawnSlot(view)}`
      ).not.toBeNull()
    );
    await act(async () => messagesOut.resolve([]));
    expect(drawnSlot(view), `the stage drew the outline in place of the view for ${after}`).toBe(
      "the view"
    );
    cleanup();
  }
});

for (const [name, preset, body] of PLAN_AND_SPEC) {
  test(`a comment the issue holds none of, named on the ${name} view's address, draws the outline's line that says so in the view's place, with the focus on it`, async () => {
    answerVerificationReads();
    const read = commentGone();
    try {
      const view = drawStage(`?comment=${GONE_COMMENT}`, { issue: verifiedIssue(), preset });
      await goneLineTakesFocus(
        view,
        `the address of a comment the issue holds none of, under ${name}`
      );
      expect(
        view.container.querySelector(body),
        `the ${name} view was drawn beside the line`
      ).toBeNull();
    } finally {
      read.mockRestore();
    }
  });
}

test("a comment of the issue, named on the Plan view's address, draws the outline in the view's place, with the focus on the comment's row", async () => {
  answerVerificationReads();
  const view = drawStage("?comment=head-b", { issue: verifiedIssue(), preset: "plan" });
  await rowTakesFocus(view, COMMENT_ROW, "the comment's address");
  expect(
    view.container.querySelector("[data-plan-body]"),
    "the Plan view was drawn beside the outline"
  ).toBeNull();
});

test("`j` on the Plan view's step ends the landing before the outline replaces the view for a comment", async () => {
  answerVerificationReads();
  const commentsOut = Promise.withResolvers<Comment[]>();
  spyOn(api, "listComments").mockReturnValue(commentsOut.promise);
  const view = drawStage("?comment=head-b", { issue: verifiedIssue(), preset: "plan" });
  await rowTakesFocus(view, TASK_STEP, "the Plan view with the comments out");
  act(() => {
    document.activeElement?.dispatchEvent(
      new KeyboardEvent("keydown", { bubbles: true, key: "j" })
    );
  });
  await act(async () => commentsOut.resolve([...TWO_THREADS]));
  await waitFor(() => expect(view.container.querySelector(COMMENT_ROW)).not.toBeNull());
  expect(document.activeElement).toBe(document.body);
});

test("fragments the browser changes under one key each land under the Plan view: the task's step, the statement's row of the outline, then the step again", async () => {
  answerVerificationReads();
  const commentsOut = Promise.withResolvers<Comment[]>();
  spyOn(api, "listComments").mockReturnValue(commentsOut.promise);
  const plan = presetPath(KEY, "plan");
  const view = drawAtBrowserEntry(`${plan}#b-${PLAN_TASK}`, verifiedIssue());
  await rowTakesFocus(view, TASK_STEP, "the task's fragment");
  await act(async () => commentsOut.resolve([...TWO_THREADS]));
  expect(drawnSlot(view), "the task's fragment drew the outline in place of the view").toBe(
    "the view"
  );
  expect(view.container.querySelector(TASK_STEP), "the focus left the task's step").toHaveFocus();
  view.follow(`${plan}#b-${STATEMENT}`);
  await rowTakesFocus(view, STATEMENT_ROW, "the statement's fragment under the same key");
  expect(
    view.container.querySelector("[data-plan-body]"),
    "the statement's fragment drew the Plan view beside the outline"
  ).toBeNull();
  view.follow(`${plan}#b-${PLAN_TASK}`);
  await rowTakesFocus(view, TASK_STEP, "the task's fragment again under the same key");
  expect(
    view.container.querySelector("[data-issue-body]"),
    "the task's fragment again drew the outline beside the Plan view"
  ).toBeNull();
});

test("a fragment the browser changes under one key, from a block the tree holds to one no node carries, draws the outline's line that says so, with the focus on it", async () => {
  answerVerificationReads();
  const conversation = presetPath(KEY, "conversation");
  const view = drawAtBrowserEntry(`${conversation}#b-${STATEMENT}`, verifiedIssue());
  await rowTakesFocus(view, STATEMENT_ROW, "the statement's fragment");
  view.follow(`${conversation}#b-no-such-block`);
  const heading = await waitFor(
    () => view.getByRole("heading", { name: "No row for this block" }),
    {
      onTimeout: () =>
        new Error(
          `the fragment of a block no node carries, under the same key, drew no line saying so; the focus is on ${focusedRow() ?? document.activeElement?.tagName}`
        ),
    }
  );
  await waitFor(() => expect(heading).toHaveFocus());
});

test("after the reader pressed a key, a fragment the browser changes under one key lands on its row of the outline", async () => {
  answerVerificationReads();
  const conversation = presetPath(KEY, "conversation");
  const view = drawAtBrowserEntry(`${conversation}#b-${STATEMENT}`, verifiedIssue());
  await rowTakesFocus(view, STATEMENT_ROW, "the statement's fragment");
  act(() => {
    document.activeElement?.dispatchEvent(
      new KeyboardEvent("keydown", { bubbles: true, key: "Shift" })
    );
  });
  view.follow(`${conversation}#b-${PLAN_TASK}`);
  await rowTakesFocus(view, TASK_ROW, "the task's fragment under the same key, after a key");
});

test("under the Verification view, a fragment the browser changes under one key from a check to a plan task draws the outline, with the focus on the task's row", async () => {
  answerVerificationReads();
  const commentsOut = Promise.withResolvers<Comment[]>();
  spyOn(api, "listComments").mockReturnValue(commentsOut.promise);
  const verification = presetPath(KEY, "verification");
  const view = drawAtBrowserEntry(`${verification}#b-${CHECK}`, verifiedIssue());
  const checkRow = `[data-verification-body] [data-node-row][data-node-id="${blockNodeId(VERIFICATION_SLUG, CHECK)}"]`;
  await waitFor(() =>
    expect(
      view.container.querySelector(checkRow),
      `the check's fragment drew no row of it; the stage drew ${drawnSlot(view)}`
    ).not.toBeNull()
  );
  await act(async () => commentsOut.resolve([...TWO_THREADS]));
  expect(drawnSlot(view), "the check's fragment drew the outline in place of the view").toBe(
    "the view"
  );
  view.follow(`${verification}#b-${PLAN_TASK}`);
  await rowTakesFocus(view, TASK_ROW, "the task's fragment under the same key");
  expect(
    view.container.querySelector("[data-verification-body]"),
    "the task's fragment drew the Verification view beside the outline"
  ).toBeNull();
});

test("the plan's blocks refused, a plan task named on the Verification view's address draws the outline in its place, with the plan's line and the focus on its Retry", async () => {
  answerVerificationReads();
  spyOn(api, "getArtifactBlocks").mockImplementation(async (id: string) => {
    if (id === PLAN_DOCUMENT.id) throw REFUSED;
    return [...(BLOCKS[id] ?? [])];
  });
  const view = drawStage(`#b-${PLAN_TASK}`, { issue: verifiedIssue(), preset: "verification" });
  await retryTakesFocus(view, STATE_LINES.plan_unreadable, "the plan task's address");
  expect(
    view.container.querySelector("[data-verification-body]"),
    "the Verification view was drawn beside the outline"
  ).toBeNull();
});

test("the results read holding no check and the Verification document's blocks refused, a check named on the Verification view's address draws the outline in its place, with the blocks' line and the focus on its Retry", async () => {
  answerVerificationReads();
  spyOn(api, "getIssueResults").mockResolvedValue({
    checks: [],
    issue: KEY,
    verification_artifact_id: VERIFICATION_DOCUMENT.id,
  });
  spyOn(api, "getArtifactBlocks").mockImplementation(async (id: string) => {
    if (id === VERIFICATION_DOCUMENT.id) throw REFUSED;
    return [...(BLOCKS[id] ?? [])];
  });
  const view = drawStage(`#b-${CHECK}`, { issue: verifiedIssue(), preset: "verification" });
  await retryTakesFocus(view, STATE_LINES.verification_unreadable, "the check's address");
  expect(
    view.container.querySelector("[data-verification-body]"),
    "the Verification view was drawn beside the outline"
  ).toBeNull();
});

for (const [name, preset, body] of PLAN_AND_SPEC) {
  test(`the comments read refused, a comment named on the ${name} view's address draws the outline in its place, with the comments' line and the focus on its Retry`, async () => {
    answerVerificationReads();
    spyOn(api, "listComments").mockRejectedValue(REFUSED);
    const view = drawStage("?comment=head-b", { issue: verifiedIssue(), preset });
    await retryTakesFocus(
      view,
      STATE_LINES.comments_unreadable,
      `the comment's address under ${name}`
    );
    expect(
      view.container.querySelector(body),
      `the ${name} view was drawn beside the outline`
    ).toBeNull();
  });
}

const LOOSE_CHECK = "c2";

test("with a chip pressed, a check the chip leaves out, named on a new address under the Verification view, draws the outline in its place, with the focus on the check's row", async () => {
  answerVerificationReads();
  spyOn(api, "getArtifactBlocks").mockImplementation(async (id: string) => [
    ...(BLOCKS[id] ?? []),
    ...(id === VERIFICATION_DOCUMENT.id ? [typedBlock(LOOSE_CHECK, "check")] : []),
  ]);
  spyOn(api, "getIssueResults").mockResolvedValue({
    checks: [check({ block_id: CHECK }), check({ block_id: LOOSE_CHECK })],
    issue: KEY,
    verification_artifact_id: VERIFICATION_DOCUMENT.id,
  });
  const verification = presetPath(KEY, "verification");
  for (const id of [LOOSE_CHECK, CHECK]) {
    const held: { navigate?: NavigateFunction } = {};
    const view = drawStage("", { held, issue: verifiedIssue(), preset: "verification" });
    const row = `[data-node-row][data-node-id="${blockNodeId(VERIFICATION_SLUG, id)}"]`;
    await waitFor(() =>
      expect(
        view.container.querySelector(`[data-verification-body] ${row}`),
        `the Verification view drew no row of ${id}; the stage drew ${drawnSlot(view)}`
      ).not.toBeNull()
    );
    const met = view.container.querySelector<HTMLElement>('[data-verification-chip="met"]');
    act(() => met?.click());
    expect(met, "the Met chip was not pressed").toHaveAttribute("aria-pressed", "true");
    await act(async () => held.navigate?.(`${verification}#b-${id}`));
    await rowTakesFocus(view, `[data-issue-body] ${row}`, `the address of ${id} with Met pressed`);
    expect(
      view.container.querySelector("[data-verification-body]"),
      `the address of ${id} with Met pressed drew the Verification view beside the outline`
    ).toBeNull();
    cleanup();
  }
});

const SPEC_STATEMENT_ROW = `[data-spec-body] ${nodeRowSelectorOf(blockNodeId(SPEC_SLUG, STATEMENT))}`;
const SPEC_COMMENT_ROW = `[data-spec-body] ${nodeRowSelectorOf("head-b")}`;

test("a comment of the issue, named on the Spec view's address, keeps the view, which draws it as a row, with the focus on that row", async () => {
  answerVerificationReads();
  const view = drawStage("?comment=head-b", { issue: verifiedIssue(), preset: "spec" });
  await rowTakesFocus(view, SPEC_COMMENT_ROW, "the comment's address under Spec");
  expect(drawnSlot(view), "the stage drew the outline in place of the Spec view").toBe("the view");
});

test("the spec's blocks refused, a comment of the issue named on the Spec view's address keeps the view, with the view's own line that the statements could not be loaded", async () => {
  answerVerificationReads();
  spyOn(api, "getArtifactBlocks").mockImplementation(async (id: string) => {
    if (id === "artifact-spec") throw REFUSED;
    return [...(BLOCKS[id] ?? [])];
  });
  const messagesOut = Promise.withResolvers<[]>();
  spyOn(api, "listIssueMessages").mockReturnValue(messagesOut.promise);
  const view = drawStage("?comment=head-b", { issue: verifiedIssue(), preset: "spec" });
  const line = await waitFor(() => {
    const drawn = [...view.container.querySelectorAll("[data-spec-body] [data-failed-read]")].find(
      (each) => each.textContent?.includes(STATE_LINES.statements_unreadable)
    );
    expect(
      drawn,
      `the Spec view drew no line "${STATE_LINES.statements_unreadable}"; the stage drew ${drawnSlot(view)}`
    ).toBeDefined();
    return drawn;
  });
  await act(async () => messagesOut.resolve([]));
  await rowTakesFocus(
    view,
    SPEC_COMMENT_ROW,
    "the comment's address with the spec's blocks refused"
  );
  expect(line, "the statements' line left the Spec view").toBeInTheDocument();
  expect(drawnSlot(view), "the stage drew the outline in place of the Spec view").toBe("the view");
});

test("the spec's blocks out, a comment of the issue named on the Spec view's address is drawn without the focus, which it takes under the statement once they answer", async () => {
  answerVerificationReads();
  const blocksOut = Promise.withResolvers<ArtifactBlock[]>();
  spyOn(api, "getArtifactBlocks").mockImplementation(async (id: string) =>
    id === "artifact-spec" ? blocksOut.promise : [...(BLOCKS[id] ?? [])]
  );
  const commentsOut = Promise.withResolvers<Comment[]>();
  spyOn(api, "listComments").mockReturnValue(commentsOut.promise);
  const view = drawStage("?comment=head-b", { issue: verifiedIssue(), preset: "spec" });
  await rowTakesFocus(view, SPEC_STATEMENT_ROW, "the Spec view with its blocks and comments out");
  await act(async () => commentsOut.resolve([...TWO_THREADS]));
  const comment = await waitFor(() => {
    const row = view.container.querySelector<HTMLElement>(SPEC_COMMENT_ROW);
    expect(
      row,
      `the Spec view drew no row for the comment; the stage drew ${drawnSlot(view)}`
    ).not.toBeNull();
    return row as HTMLElement;
  });
  expect(comment, "the comment's row took the focus with the spec's blocks out").not.toHaveFocus();
  await act(async () => blocksOut.resolve([typedBlock(STATEMENT, "requirement")]));
  await rowTakesFocus(view, SPEC_COMMENT_ROW, "the spec's blocks answering");
  expect(
    [...view.container.querySelectorAll<HTMLElement>("[data-spec-body] [data-node-row]")].map(
      (row) => row.dataset.nodeId
    ),
    "the statement's row does not stand above the comment's"
  ).toEqual([blockNodeId(SPEC_SLUG, STATEMENT), "head-b"]);
});

test("a press outside the stage before the Spec view's reads settle keeps the focus on the control pressed, off the comment's row the address names", async () => {
  answerVerificationReads();
  const messagesOut = Promise.withResolvers<[]>();
  spyOn(api, "listIssueMessages").mockReturnValue(messagesOut.promise);
  const control = document.body.appendChild(document.createElement("button"));
  try {
    const view = drawStage("?comment=head-b", { issue: verifiedIssue(), preset: "spec" });
    await rowTakesFocus(view, SPEC_STATEMENT_ROW, "the Spec view with the messages out");
    act(() => {
      control.dispatchEvent(new PointerEvent("pointerdown", { bubbles: true }));
      control.focus();
    });
    await act(async () => messagesOut.resolve([]));
    await act(() => nextFrame());
    expect(
      view.container.querySelector(SPEC_COMMENT_ROW),
      `the Spec view drew no row for the comment; the stage drew ${drawnSlot(view)}`
    ).toBeInTheDocument();
    expect(
      control,
      `the reads settling after the press moved the focus to ${focusedRow() ?? document.activeElement?.tagName}`
    ).toHaveFocus();
  } finally {
    control.remove();
  }
});

test("the comment's address followed again under the Spec view, after a press moved the focus to the statement's row, lands on the comment's row again", async () => {
  answerVerificationReads();
  const held: { navigate?: NavigateFunction } = {};
  const view = drawStage("?comment=head-b", { held, issue: verifiedIssue(), preset: "spec" });
  await rowTakesFocus(view, SPEC_COMMENT_ROW, "the comment's address under Spec");
  const statement = view.container.querySelector<HTMLElement>(SPEC_STATEMENT_ROW);
  act(() => {
    statement?.dispatchEvent(new PointerEvent("pointerdown", { bubbles: true }));
    statement?.focus();
  });
  await rowTakesFocus(view, SPEC_STATEMENT_ROW, "a press on the statement's row");
  await act(async () => held.navigate?.(`${presetPath(KEY, "spec")}?comment=head-b`));
  await rowTakesFocus(view, SPEC_COMMENT_ROW, "the comment's address followed again");
});

const SECOND_STATEMENT = "r2";

const APPROVAL: Ask & { readonly last_reply: null } = {
  anchor: null,
  answer: null,
  artifact_id: "artifact-spec",
  asked_of: null,
  asked_of_at: null,
  asked_of_by: null,
  author: { id: "session-1", kind: "session" },
  block_id: null,
  created_at: "2026-11-20T09:00:00Z",
  edited_at: null,
  id: "6a3e1f0c-2b7d-4c5e-9f18-3d4b5a6c7e80",
  issue_key: KEY,
  kind: "approval",
  last_reply: null,
  multiple: false,
  opened_event_id: 1,
  options: [],
  question: "Approve spec.md (version 1)?",
  state: "open",
  urgency: "med",
  waiting_on: "human",
  waiting_on_person: "alice",
};

test("an approval request marked on the Spec view's address draws the view, with its statements and the focus on the first", async () => {
  answerVerificationReads();
  spyOn(api, "getIssueCoverage").mockResolvedValue({
    gaps: [],
    has_plan: true,
    issue: KEY,
    requirements: [STATEMENT, SECOND_STATEMENT].map((block) => ({
      block_id: block,
      checks: block === STATEMENT ? 1 : 0,
      gaps: [],
      plan_tasks: block === STATEMENT ? 1 : 0,
      ref: specRef(block),
      text: `The page draws ${block}.`,
    })),
    spec_artifact_id: "artifact-spec",
  });
  spyOn(api, "getArtifactBlocks").mockImplementation(async (id: string) =>
    id === "artifact-spec"
      ? [typedBlock(STATEMENT, "requirement"), typedBlock(SECOND_STATEMENT, "requirement")]
      : [...(BLOCKS[id] ?? [])]
  );
  spyOn(api, "listIssueAsks").mockResolvedValue([APPROVAL]);
  const view = drawStage(`?mark=${APPROVAL.id}`, { issue: verifiedIssue(), preset: "spec" });
  const first = await rowTakesFocus(
    view,
    SPEC_STATEMENT_ROW,
    "the approval request's address under Spec"
  );
  expect(drawnSlot(view), "the stage drew the outline in place of the Spec view").toBe("the view");
  expect(
    [...view.container.querySelectorAll<HTMLElement>("[data-spec-body] [data-spec-statement]")].map(
      (row) => row.dataset.nodeId
    ),
    "the Spec view does not draw the spec's two statements"
  ).toEqual([blockNodeId(SPEC_SLUG, STATEMENT), blockNodeId(SPEC_SLUG, SECOND_STATEMENT)]);
  expect(first, "the first statement is not the Spec view's tab stop").toHaveAttribute(
    "tabindex",
    "0"
  );
});

const COMMENT_AFTER_FIRST = [
  ["Spec", "spec", SPEC_COMMENT_ROW, SPEC_STATEMENT_ROW],
  [
    "Verification",
    "verification",
    `[data-verification-body] ${nodeRowSelectorOf("head-b")}`,
    "[data-verification-body] [data-verification-issue]",
  ],
] as const;

for (const [name, preset, addressedRow, firstRow] of COMMENT_AFTER_FIRST) {
  test(`a blank-space press while the cached ${name} view opens keeps its addressed row from taking the tab stop`, async () => {
    answerVerificationReads();
    const held: { navigate?: NavigateFunction } = {};
    const address = `${presetPath(KEY, preset)}?comment=head-b`;
    const view = drawStage("?comment=head-b", { held, issue: verifiedIssue(), preset });
    await waitFor(() =>
      expect(
        view.container.querySelector(addressedRow),
        `the first visit's address gave its row of ${name} no tab stop; the stage drew ${drawnSlot(view)}`
      ).toHaveAttribute("tabindex", "0")
    );
    act(() => held.navigate?.(presetPath(KEY, "plan")));
    await afterFrameAndTasks();
    await waitFor(() =>
      expect(view.container.querySelector("[data-plan-body]"), "Plan did not mount").not.toBeNull()
    );
    act(() => held.navigate?.(address));
    expect(
      view.getByRole("status", { name: PRESET_NAMES[preset] }),
      `the ${name} view mounted with no acknowledgment before it`
    ).toHaveAttribute("aria-busy", "true");
    act(() => {
      document.body.dispatchEvent(new PointerEvent("pointerdown", { bubbles: true }));
      (document.activeElement as HTMLElement | null)?.blur();
    });
    await afterFrameAndTasks();
    const addressed = await waitFor(() => {
      const row = view.container.querySelector<HTMLElement>(addressedRow);
      expect(
        row,
        `the reopened ${name} view drew no addressed row; the stage drew ${drawnSlot(view)}`
      ).not.toBeNull();
      return row as HTMLElement;
    });
    expect(
      addressed,
      `the act during the switch let ${name}'s addressed row take the stop`
    ).toHaveAttribute("tabindex", "-1");
    expect(
      view.container.querySelector(firstRow),
      `the act during the switch left ${name}'s first row without the stop`
    ).toHaveAttribute("tabindex", "0");
    expect(document.activeElement, "the reopened view moved the reader's focus").toBe(
      document.body
    );
  });
}

test("a Spec address whose absent line arrives after the reader's act and a live loss keeps focus on the body", async () => {
  answerVerificationReads();
  const comments = Promise.withResolvers<Comment[]>();
  spyOn(api, "listComments").mockReturnValue(comments.promise);
  const view = drawStage("#b-no-such-block", {
    issue: { ...issueDetails(), artifacts: [], primary_artifact_id: "" },
    preset: "spec",
  });
  const control = document.createElement("button");
  document.body.append(control);
  try {
    await waitFor(() => expect(view.container.querySelector("[data-spec-body]")).not.toBeNull());
    act(() => {
      control.dispatchEvent(new PointerEvent("pointerdown", { bubbles: true }));
      control.focus();
    });
    expect(control).toHaveFocus();
    act(() => control.remove());
    expect(document.activeElement).toBe(document.body);
    await act(async () => comments.resolve([]));
    await waitFor(() =>
      expect(view.getByRole("heading", { name: "No row for this block" })).toBeDefined()
    );
    expect(view.container.querySelector("[data-spec-body]")).toBeNull();
    await act(nextFrame);
    expect(document.activeElement).toBe(document.body);
  } finally {
    control.remove();
    view.unmount();
  }
});

// While a read of the view is still out when the addressed row draws, the row takes the focus only
// in the frame after the last read answers (the held frame), and the reader's act or an unrelated
// loss of focus before that frame ends the take. So each row holds the decisions read until every
// other read has answered and the row is drawn, and only then answers it.
test.each([
  ["conversation", "reader stays"],
  ["conversation", "unrelated focus loss"],
  ["spec", "reader stays"],
  ["spec", "unrelated focus loss"],
  ["verification", "reader stays"],
  ["verification", "unrelated focus loss"],
] as const)("a %s address's held row frame respects a %s", async (preset, after) => {
  answerVerificationReads();
  const decisions = Promise.withResolvers<IssueDecisions>();
  spyOn(api, "getIssueDecisions").mockReturnValue(decisions.promise);
  act(() => (document.activeElement as HTMLElement | null)?.blur());
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const frames = framesByHand();
  const elsewhere = document.createElement("button");
  elsewhere.textContent = "Elsewhere";
  const view = drawStage("?comment=head-b", { client, issue: verifiedIssue(), preset });
  try {
    const selector =
      preset === "spec"
        ? SPEC_COMMENT_ROW
        : preset === "verification"
          ? `[data-verification-body] ${nodeRowSelectorOf("head-b")}`
          : COMMENT_ROW;
    const row = await waitFor(() => {
      const found = view.container.querySelector<HTMLElement>(selector);
      if (found === null) throw new Error("the held address drew no comment row");
      return found;
    });
    // Every other read has answered, and the decisions read alone is out.
    await waitFor(() => expect(client.isFetching()).toBe(1));
    expect(
      client.getQueryState(["decisions", KEY])?.fetchStatus,
      "the read still out is not the decisions read"
    ).toBe("fetching");
    expect(row, "the address took its row before the decisions read answered").not.toHaveFocus();
    await act(async () => decisions.resolve(decisionsRead([])));
    await waitFor(() => expect(client.isFetching()).toBe(0));
    expect(row, "the address took its row before the held frame").not.toHaveFocus();
    expect(frames.asked(), "the address queued no held frame").not.toHaveLength(0);
    if (after === "unrelated focus loss") {
      document.body.append(elsewhere);
      act(() => elsewhere.focus());
      expect(elsewhere).toHaveFocus();
      act(() => elsewhere.remove());
      expect(document.body).toHaveFocus();
    }
    for (let frame = 0; frame < 25; frame += 1) await frames.run();
    expect(
      document.activeElement,
      "the addressed row frame ignored the original following's focus permission"
    ).toBe(after === "reader stays" ? row : document.body);
  } finally {
    view.unmount();
    client.clear();
    elsewhere.remove();
    frames.restore();
  }
});

test.each([
  ["spec", "reader stays", STATEMENT, SPEC_STATEMENT_ROW],
  ["spec", "unrelated focus loss", STATEMENT, SPEC_STATEMENT_ROW],
  [
    "verification",
    "reader stays",
    CHECK,
    `[data-verification-body] ${nodeRowSelectorOf(blockNodeId(VERIFICATION_SLUG, CHECK))}`,
  ],
  [
    "verification",
    "unrelated focus loss",
    CHECK,
    `[data-verification-body] ${nodeRowSelectorOf(blockNodeId(VERIFICATION_SLUG, CHECK))}`,
  ],
] as const)("a %s addressed row frame respects a %s", async (preset, after, block, selector) => {
  answerVerificationReads({ looseCheck: preset === "verification" });
  act(() => (document.activeElement as HTMLElement | null)?.blur());
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const frames = framesByHand();
  const held: { navigate?: NavigateFunction } = {};
  const source = document.createElement("button");
  source.textContent = "Follow the address";
  const elsewhere = document.createElement("button");
  elsewhere.textContent = "Elsewhere";
  const view = drawStage("", { client, held, issue: verifiedIssue(), preset });
  try {
    await waitFor(() => expect(view.container.querySelector<HTMLElement>(selector)).not.toBeNull());
    await waitFor(() => expect(client.isFetching()).toBe(0));
    for (let frame = 0; frame < 3; frame += 1) await frames.run();
    document.body.append(source);
    act(() => source.focus());
    expect(source).toHaveFocus();
    const navigate = held.navigate;
    if (navigate === undefined) throw new Error("the view supplied no address navigation");
    act(() => navigate(`${presetPath(KEY, preset)}#b-${block}`));
    await waitFor(() => expect(client.isFetching()).toBe(0));
    const row = view.container.querySelector<HTMLElement>(selector);
    if (row === null) throw new Error("the address drew no statement or check row");
    if (preset === "verification") {
      expect(row, "the addressed check is not a loose row").toHaveAttribute(
        "data-verification-loose"
      );
      expect(row).toHaveAttribute("data-verification-row", blockNodeId(VERIFICATION_SLUG, block));
      expect(row, "the address did not select the check's actual row").toHaveAttribute(
        "tabindex",
        "0"
      );
    }
    expect(row, "the addressed row took focus before its held frame").not.toHaveFocus();
    expect(frames.asked(), "the addressed row queued no held frame").not.toHaveLength(0);
    if (after === "unrelated focus loss") {
      document.body.append(elsewhere);
      act(() => elsewhere.focus());
      expect(elsewhere).toHaveFocus();
      act(() => elsewhere.remove());
      expect(document.body).toHaveFocus();
    }
    for (let frame = 0; frame < 25; frame += 1) await frames.run();
    expect(
      document.activeElement,
      "the view's addressed row frame ignored its following's focus permission"
    ).toBe(after === "reader stays" ? row : document.body);
  } finally {
    view.unmount();
    client.clear();
    source.remove();
    elsewhere.remove();
    frames.restore();
  }
});

test.each(["reader act", "unrelated focus loss"] as const)(
  "a Spec view mounted after the original following's %s leaves focus on the body",
  async (after) => {
    answerVerificationReads();
    act(() => (document.activeElement as HTMLElement | null)?.blur());
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    const frames = framesByHand();
    const held: { mount?: () => void } = {};
    function HeldStage(): ReactNode {
      const [mounted, setMounted] = useState(false);
      held.mount = () => setMounted(true);
      return mounted ? <AddressedStage held={{}} issue={verifiedIssue()} /> : null;
    }
    const view = renderAtBrowserEntry(
      presetPath(KEY, "spec"),
      <AppProviders client={client}>
        <HeldStage />
      </AppProviders>
    );
    const elsewhere = document.createElement("button");
    elsewhere.textContent = "Elsewhere";
    try {
      expect(view.container.querySelector("[data-spec-body]")).toBeNull();
      if (after === "reader act") {
        await userEvent.keyboard("{Shift}");
      } else {
        document.body.append(elsewhere);
        act(() => elsewhere.focus());
        expect(elsewhere).toHaveFocus();
        act(() => elsewhere.remove());
      }
      expect(document.body).toHaveFocus();
      const mount = held.mount;
      if (mount === undefined) throw new Error("the held issue supplied no mount callback");
      act(mount);
      await waitFor(() => expect(view.container.querySelector(SPEC_STATEMENT_ROW)).not.toBeNull());
      await waitFor(() => expect(client.isFetching()).toBe(0));
      for (let frame = 0; frame < 4; frame += 1) await frames.run();
      expect(document.activeElement, "the delayed view revived its expired following").toBe(
        document.body
      );
    } finally {
      view.unmount();
      client.clear();
      elsewhere.remove();
      frames.restore();
    }
  }
);

test("Back to a retried Plan fallback after pressing plain Spec focuses its heading with the fresh following", async () => {
  answerVerificationReads();
  const answered = Promise.withResolvers<ArtifactBlock[]>();
  let retrying = false;
  spyOn(api, "getArtifactBlocks").mockImplementation(async (id) => {
    if (id !== PLAN_DOCUMENT.id) return [...(BLOCKS[id] ?? [])];
    if (!retrying) throw REFUSED;
    return answered.promise;
  });
  const originalURL = location.href;
  const originalState: unknown = history.state;
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  let restoreReads: (() => void) | undefined;
  let restoreFrames: (() => void) | undefined;
  try {
    restoreReads = stubViewRowReads([]);
    const frames = framesByHand();
    restoreFrames = frames.restore;
    const address = `${presetPath(KEY, "plan")}#b-no-such-block`;
    const entryKey = "retried-plan";
    history.replaceState({ key: entryKey }, "", address);
    const view = render(
      <BrowserRouter>
        <AppProviders client={client}>
          <ViewRowAndStage issue={verifiedIssue()} />
        </AppProviders>
      </BrowserRouter>
    );
    const retry = await rowTakesFocus(
      view,
      `[data-plan-body] ${FAILED_READ_RETRY}`,
      "the refused Plan read"
    );
    retrying = true;
    await act(async () => retry.click());
    await act(async () => answered.resolve([...(BLOCKS[PLAN_DOCUMENT.id] ?? [])]));
    await waitFor(() =>
      expect(view.getByRole("heading", { name: "No row for this block" })).toHaveFocus()
    );
    expect(drawnSlot(view)).toBe("the body");
    expect(view.container.querySelector("[data-plan-body]")).toBeNull();
    expect(location.pathname + location.hash).toBe(address);
    expect(history.state.key).toBe(entryKey);

    act(() => view.getByRole("button", { name: PRESET_NAMES.spec, pressed: false }).click());
    expect(view.getByRole("status", { name: PRESET_NAMES.spec })).toHaveAttribute(
      "aria-busy",
      "true"
    );
    await waitInAct(0, frames.runNow);
    await rowTakesFocus(view, SPEC_STATEMENT_ROW, "plain Spec's real statement row");
    expect(location.pathname).toBe(presetPath(KEY, "spec"));
    expect(location.hash).toBe("");
    expect(history.state.key).not.toBe(entryKey);
    expect(view.queryByRole("button", { name: CONTROL_LABELS.retry })).toBeNull();

    await act(async () => history.back());
    await waitFor(() => expect(location.pathname + location.hash).toBe(address));
    expect(history.state.key, "Back did not restore Plan's original location key").toBe(entryKey);
    expect(view.getByRole("status", { name: PRESET_NAMES.plan })).toHaveAttribute(
      "aria-busy",
      "true"
    );
    await waitInAct(0, frames.runNow);
    await waitFor(() =>
      expect(view.getByRole("heading", { name: "No row for this block" })).toHaveFocus()
    );
    expect(drawnSlot(view)).toBe("the body");
    expect(view.container.querySelector("[data-plan-body]")).toBeNull();
  } finally {
    try {
      cleanup();
    } finally {
      try {
        client.clear();
      } finally {
        try {
          restoreFrames?.();
        } finally {
          try {
            restoreReads?.();
          } finally {
            history.replaceState(originalState, "", originalURL);
          }
        }
      }
    }
  }
});
