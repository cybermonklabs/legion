import { afterEach, expect, spyOn, test } from "bun:test";
import { act, cleanup, screen, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { createRef } from "react";

import { panelOf, pickNamed } from "../../__tests__/list-picks";
import { renderWithQueries as render } from "../../__tests__/query-provider";
import { READING_MATH_LINE } from "../../__tests__/reading-math";
import { api } from "../../api/client";
import type { IssueSummary } from "../../api/types";
import { AgentIssuePicker } from "./AgentMessageComposer";

afterEach(cleanup);

/** CORE-1, open, as the listing route answers it, titled with the math fixture's one line. */
const mathIssue: IssueSummary = {
  advances: [],
  advances_revision: 0,
  assignee: null,
  blocked_by: [],
  claim: null,
  closed_at: null,
  components: { mode: "inherit", ids: [], unknown: [], reason: null, inherited_from: null },
  created_at: "2026-11-01T00:00:00Z",
  created_by: { id: "alice", kind: "user" },
  due_date: null,
  key: "CORE-1",
  labels: [],
  last_seq: 1,
  needs: [],
  open_asks: 0,
  parent: null,
  primary_artifact_id: "spec",
  priority: null,
  priority_from: null,
  progress: { tasks: null, children: null },
  rank: "a",
  repo: null,
  resolved_priority: null,
  resolved_repo: null,
  route: null,
  route_holder: null,
  route_status: null,
  route_status_reason: null,
  status: "todo",
  title: READING_MATH_LINE,
  updated_at: "2026-11-01T00:00:00Z",
};

/** The issue pick of an agent row's composer with `issueKey` picked, whose open issues are
 *  `issues`'s answer. */
function drawPicker(issueKey: string, issues: Promise<IssueSummary[]>) {
  const listIssues = spyOn(api, "listIssues").mockReturnValue(issues);
  const box = createRef<HTMLDivElement>();
  const view = render(
    <div ref={box}>
      <AgentIssuePicker
        box={box}
        issueKey={issueKey}
        onPick={() => {}}
        sending={false}
        sendingNow={() => false}
      />
    </div>
  );
  return {
    trigger: screen.getByRole("button", { name: pickNamed("Choose issue") }),
    unmount: () => {
      view.unmount();
      listIssues.mockRestore();
    },
  };
}

// The pick's label of an open issue is its key and its title as one string (`optionLabel`, which
// the shared list draws as the characters it is): a title is one line its writer typed, not a
// record's markdown, so an inline formula in it keeps its dollars on any Dispatch. While the open
// issues are still being read, the list says so and offers no row.
test("agent-message-issue-option: an open issue's option shows its key and title as the characters written, after the list's loading state", async () => {
  const issues = Promise.withResolvers<IssueSummary[]>();
  const user = userEvent.setup();
  const picker = drawPicker("", issues.promise);
  try {
    await user.click(picker.trigger);
    const panel = panelOf(picker.trigger);
    expect(await within(panel).findByText("Loading issues…")).toBeDefined();
    expect(within(panel).queryAllByRole("option")).toHaveLength(0);
    await act(async () => issues.resolve([mathIssue]));
    const option = await within(panel).findByRole("option", {
      name: "CORE-1 · Compare $x^2$ first.",
    });
    expect(option.textContent).toBe("CORE-1 · Compare $x^2$ first.");
    expect(within(panel).queryByText("Loading issues…")).toBeNull();
  } finally {
    picker.unmount();
  }
});

// With no issue picked, the trigger says so, and the list offers No issue first, before the
// issues, each of them named by its key and title as written.
test("agent-message-issue-option: with no issue picked the trigger reads No issue, and No issue leads the options", async () => {
  const user = userEvent.setup();
  const picker = drawPicker("", Promise.resolve([mathIssue]));
  try {
    expect(picker.trigger.textContent).toBe("Issue: No issue");
    await user.click(picker.trigger);
    const panel = panelOf(picker.trigger);
    await within(panel).findByRole("option", { name: "CORE-1 · Compare $x^2$ first." });
    expect(
      within(panel)
        .getAllByRole("option")
        .map((option) => option.querySelector("span + span")?.textContent)
    ).toEqual(["No issue", "CORE-1 · Compare $x^2$ first."]);
    expect(picker.trigger.textContent).toBe("Issue: No issue");
  } finally {
    picker.unmount();
  }
});

// The trigger names the issue picked by its key alone (its own words, which a single pick's
// trigger shows in place of the option's label), so it holds no title to read; the option in the
// list still carries the title as written, and it is the one picked.
test("agent-message-issue-option: a picked issue's trigger shows its key alone, and its option the title as written", async () => {
  const user = userEvent.setup();
  const picker = drawPicker("CORE-1", Promise.resolve([mathIssue]));
  try {
    expect(picker.trigger.textContent).toBe("Issue: CORE-1");
    await user.click(picker.trigger);
    const option = await within(panelOf(picker.trigger)).findByRole("option", {
      name: "CORE-1 · Compare $x^2$ first.",
    });
    expect(option).toHaveAttribute("aria-selected", "true");
    expect(picker.trigger.textContent).toBe("Issue: CORE-1");
  } finally {
    picker.unmount();
  }
});

// An issue picked that the open list no longer holds is closed: the trigger and its option both
// name it by its key marked closed, with no title, since the open list gave none; the open issue
// beside it keeps its title as written.
test("agent-message-issue-option: a picked issue the open list no longer holds reads as its key marked closed", async () => {
  const user = userEvent.setup();
  const picker = drawPicker("CORE-3", Promise.resolve([mathIssue]));
  try {
    await user.click(picker.trigger);
    const panel = panelOf(picker.trigger);
    expect(await within(panel).findByRole("option", { name: "CORE-3 (closed)" })).toBeDefined();
    expect(picker.trigger.textContent).toBe("Issue: CORE-3 (closed)");
    expect(
      within(panel).getByRole("option", { name: "CORE-1 · Compare $x^2$ first." })
    ).toBeDefined();
  } finally {
    picker.unmount();
  }
});
