import { afterEach, beforeEach, expect, spyOn, test } from "bun:test";
import { act, cleanup, render, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import type { ReactNode } from "react";
import type { NavigateFunction } from "react-router-dom";

import { nextFrame } from "../../../__tests__/frames";
import { api } from "../../../api/client";
import type { ArtifactBlock, IssueDetails } from "../../../api/types";
import { KEY } from "../../decision-card/decision-fixture";
import { useKeymapScope } from "../../shell/keymap";
import { artifact, issueDetails, SPEC_SLUG, specRef } from "../decisions-filter/decisions-fixtures";
import { presetPath } from "../issue-address";
import { blockNodeId } from "../statement-rules";
import { nodeRowSelectorOf } from "../tree-focus";
import { check, VERIFICATION_SLUG } from "../verification-filter/verification-fixtures";
import { drawnSlot, drawStage, focusedRow, rowTakesFocus, stubReads } from "./stage-fixtures";

let stubs: { mockRestore(): void }[] = [];
beforeEach(() => {
  stubs = stubReads();
});
afterEach(() => {
  cleanup();
  for (const stub of stubs) stub.mockRestore();
});

const VERIFICATION_DOCUMENT = artifact("artifact-verification", VERIFICATION_SLUG);

function verifiedIssue(): IssueDetails {
  const issue = issueDetails();
  return {
    ...issue,
    artifacts: [...(issue.artifacts ?? []), VERIFICATION_DOCUMENT],
    verification_artifact_id: VERIFICATION_DOCUMENT.id,
  };
}

const STATEMENT = "r1";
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

function blocksOf(
  statements: readonly string[]
): Readonly<Record<string, readonly ArtifactBlock[]>> {
  return {
    "artifact-spec": statements.map((id) => typedBlock(id, "requirement")),
    [VERIFICATION_DOCUMENT.id]: [typedBlock(CHECK, "check", specRef(STATEMENT))],
  };
}

function answerVerificationReads(
  statements: readonly string[] = [STATEMENT],
  until?: Promise<void>
): void {
  const answer = async <T,>(value: T): Promise<T> => {
    await until;
    return value;
  };
  spyOn(api, "getIssueCoverage").mockImplementation(() =>
    answer({
      gaps: [],
      has_plan: false,
      issue: KEY,
      requirements: statements.map((id) => ({
        block_id: id,
        checks: id === STATEMENT ? 1 : 0,
        gaps: [],
        plan_tasks: 0,
        ref: specRef(id),
        text: `The view lands on the statement an address names (${id}).`,
      })),
      spec_artifact_id: "artifact-spec",
    })
  );
  const blocks = blocksOf(statements);
  spyOn(api, "getArtifactBlocks").mockImplementation((id: string) =>
    answer([...(blocks[id] ?? [])])
  );
  spyOn(api, "getIssueResults").mockImplementation(() =>
    answer({
      checks: [check({ block_id: CHECK })],
      issue: KEY,
      verification_artifact_id: VERIFICATION_DOCUMENT.id,
    })
  );
}

const ISSUE_ROW = "[data-verification-body] [data-verification-issue]";
const STATEMENT_ROW = `[data-verification-body] ${nodeRowSelectorOf(blockNodeId(SPEC_SLUG, STATEMENT))}`;

function IssueScope(): ReactNode {
  useKeymapScope("issue");
  return null;
}

test("an address naming a statement on the Verification view lands the focus on that statement's row once the reads have settled", async () => {
  answerVerificationReads();
  const address = `#b-${STATEMENT}`;
  const messagesOut = Promise.withResolvers<[]>();
  spyOn(api, "listIssueMessages").mockReturnValue(messagesOut.promise);
  const view = drawStage(address, { issue: verifiedIssue(), preset: "verification" });
  await rowTakesFocus(view, ISSUE_ROW, "the Verification view with the messages out");
  await act(() => nextFrame());
  expect(
    view.container.querySelector(STATEMENT_ROW),
    "the statement's row took the focus before the reads settled"
  ).not.toHaveFocus();
  await act(async () => messagesOut.resolve([]));
  await rowTakesFocus(view, STATEMENT_ROW, "the statement's address once the reads settled");
  expect(drawnSlot(view), "the stage drew the outline in place of the view").toBe("the view");
  cleanup();

  const actedOut = Promise.withResolvers<[]>();
  spyOn(api, "listIssueMessages").mockReturnValue(actedOut.promise);
  const control = document.body.appendChild(document.createElement("button"));
  try {
    const acted = drawStage(address, { issue: verifiedIssue(), preset: "verification" });
    await rowTakesFocus(
      acted,
      ISSUE_ROW,
      "the Verification view drawn again with the messages out"
    );
    act(() => {
      control.dispatchEvent(new PointerEvent("pointerdown", { bubbles: true }));
      control.focus();
    });
    await act(async () => actedOut.resolve([]));
    await act(() => nextFrame());
    expect(
      acted.container.querySelector(STATEMENT_ROW),
      `the Verification view drew no row for the statement; the stage drew ${drawnSlot(acted)}`
    ).toBeInTheDocument();
    expect(
      control,
      `the reads settling after the press moved the focus to ${focusedRow() ?? document.activeElement?.tagName}`
    ).toHaveFocus();
  } finally {
    control.remove();
  }
});

test("a row the reader moved to by key before the reads settled keeps the tab stop", async () => {
  const user = userEvent.setup();
  const second = "r2";
  answerVerificationReads([STATEMENT, second]);
  const messagesOut = Promise.withResolvers<[]>();
  spyOn(api, "listIssueMessages").mockReturnValue(messagesOut.promise);
  render(<IssueScope />);
  const view = drawStage(`#b-${second}`, { issue: verifiedIssue(), preset: "verification" });
  await rowTakesFocus(view, ISSUE_ROW, "the Verification view with the messages out");
  await user.keyboard("{ArrowDown}");
  const first = view.container.querySelector<HTMLElement>(STATEMENT_ROW);
  const addressed = view.container.querySelector<HTMLElement>(
    `[data-verification-body] ${nodeRowSelectorOf(blockNodeId(SPEC_SLUG, second))}`
  );
  expect(first, "ArrowDown from the issue's row did not reach the first statement").toHaveFocus();
  expect(addressed, "the view drew no row for the address's statement").toBeInTheDocument();
  await act(async () => messagesOut.resolve([]));
  await act(() => nextFrame());
  expect(drawnSlot(view), "the stage drew the outline in place of the view").toBe("the view");
  expect(first, `the reads settling moved the focus to ${focusedRow()}`).toHaveFocus();
  expect(
    [first?.tabIndex, addressed?.tabIndex],
    "the address's row took the tab stop from the row the reader moved to"
  ).toEqual([0, -1]);
});

test("an address whose rows are drawn only once the reads settle gives the stop to the issue's row where the reader acted first", async () => {
  const answered = Promise.withResolvers<void>();
  answerVerificationReads([STATEMENT], answered.promise);
  const view = drawStage(`#b-${STATEMENT}`, { issue: verifiedIssue(), preset: "verification" });
  await waitFor(() =>
    expect(
      view.container.querySelector('[data-verification-body] [role="tree"]'),
      `the stage drew ${drawnSlot(view)} and no Verification view`
    ).toBeInTheDocument()
  );
  expect(
    view.container.querySelector(ISSUE_ROW),
    "the view drew its rows before the reads answered"
  ).toBeNull();
  await act(async () => window.dispatchEvent(new Event("wheel")));
  await act(async () => answered.resolve());
  const issueRow = await waitFor(() => {
    const row = view.container.querySelector<HTMLElement>(ISSUE_ROW);
    expect(row).toHaveAttribute("tabindex", "0");
    return row;
  });
  await act(() => nextFrame());
  const addressed = view.container.querySelector<HTMLElement>(STATEMENT_ROW);
  expect(drawnSlot(view), "the stage drew the outline in place of the view").toBe("the view");
  expect(addressed, "the view drew no row for the address's statement").toBeInTheDocument();
  expect(document.body, `the reads settling moved the focus to ${focusedRow()}`).toHaveFocus();
  expect(
    [issueRow?.tabIndex, addressed?.tabIndex],
    "the address's row took the tab stop after the reader acted"
  ).toEqual([0, -1]);
});

test("the Verification view opened at a statement after a press on the Spec view gives that statement's row the stop and the focus", async () => {
  answerVerificationReads();
  const held: { navigate?: NavigateFunction } = {};
  const view = drawStage("", { held, issue: verifiedIssue(), preset: "spec" });
  await rowTakesFocus(
    view,
    `[data-spec-body] ${nodeRowSelectorOf(blockNodeId(SPEC_SLUG, STATEMENT))}`,
    "the Spec view"
  );
  await act(async () => window.dispatchEvent(new Event("pointerdown")));
  await act(async () => held.navigate?.(`${presetPath(KEY, "verification")}#b-${STATEMENT}`));
  const addressed = await rowTakesFocus(
    view,
    STATEMENT_ROW,
    "the Verification view opened at the statement's address"
  );
  await act(() => nextFrame());
  expect(addressed, `the landing moved the focus to ${focusedRow()}`).toHaveFocus();
  expect(
    [view.container.querySelector<HTMLElement>(ISSUE_ROW)?.tabIndex, addressed.tabIndex],
    "the statement's row took no tab stop"
  ).toEqual([-1, 0]);
});
