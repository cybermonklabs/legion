import { afterEach, beforeAll, beforeEach, expect, spyOn, test } from "bun:test";
import { QueryClient } from "@tanstack/react-query";
import { act, cleanup, waitFor } from "@testing-library/react";
import { api } from "../../../api/client";
import type { ArtifactBlock, Comment, IssueDetails } from "../../../api/types";
import { KEY } from "../../decision-card/decision-fixture";
import { warmMarkdownRenderer } from "../../refs/markdown-engine";
import { artifact, issueDetails, SPEC_SLUG, specRef } from "../decisions-filter/decisions-fixtures";
import { presetPath } from "../issue-address";
import { framesByHand, TWO_THREADS } from "../outline-fixtures";
import { STATE_LINES } from "../page-words";
import { blockNodeId } from "../statement-rules";
import { check, VERIFICATION_SLUG } from "../verification-filter/verification-fixtures";
import {
  commentGone,
  drawAtBrowserEntry,
  drawnSlot,
  drawStage,
  focusedRow,
  GONE_COMMENT,
  goneLineTakesFocus,
  REFUSED,
  retryTakesFocus,
  rowTakesFocus,
  stubReads,
} from "./stage-fixtures";

let stubs: { mockRestore(): void }[] = [];
beforeEach(() => {
  stubs = stubReads();
});
afterEach(() => {
  cleanup();
  for (const stub of stubs) stub.mockRestore();
});

beforeAll(async () => {
  await warmMarkdownRenderer();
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

const PLAN_VIEW = [["Plan", "plan", "[data-plan-body]"]] as const;

for (const [name, preset, body] of PLAN_VIEW) {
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

for (const [name, preset, body] of PLAN_VIEW) {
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

test.each([
  ["conversation", "reader stays"],
  ["conversation", "unrelated focus loss"],
] as const)("a %s address's held row frame respects a %s", async (preset, after) => {
  answerVerificationReads();
  act(() => (document.activeElement as HTMLElement | null)?.blur());
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const frames = framesByHand();
  const elsewhere = document.createElement("button");
  elsewhere.textContent = "Elsewhere";
  const view = drawStage("?comment=head-b", { client, issue: verifiedIssue(), preset });
  try {
    const row = await waitFor(() => {
      const found = view.container.querySelector<HTMLElement>(COMMENT_ROW);
      if (found === null) throw new Error("the held address drew no comment row");
      return found;
    });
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
