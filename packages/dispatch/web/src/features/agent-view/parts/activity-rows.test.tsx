import { afterEach, expect, mock, test } from "bun:test";
import { cleanup, render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";

import type { AgentToolArtifact, CallChild } from "../conversation";
import { PlanRow, SubagentOpener } from "./activity-rows";

afterEach(cleanup);

const CHILD: CallChild = {
  id: "child/1",
  state: "running",
  title: "Count the files",
  transcript: "child:latest",
};

test("a subagent row's title link opens the subagent's page, and a link in its words keeps its own target", async () => {
  const user = userEvent.setup();
  const open = mock((_child: CallChild) => {});
  const followed: boolean[] = [];
  const read = (event: MouseEvent) => followed.push(!event.defaultPrevented);
  document.addEventListener("click", read);
  try {
    render(
      <SubagentOpener child={CHILD} onOpen={open}>
        <a href="#elsewhere">elsewhere</a>
      </SubagentOpener>
    );
    await user.click(screen.getByRole("link", { name: "elsewhere" }));
    expect(followed).toEqual([true]);
    expect(open).not.toHaveBeenCalled();
    const title = screen.getByRole("link", { name: "Count the files" });
    expect(title).toHaveAttribute("href", "#subagent-child%2F1");
    await user.click(title);
    expect(followed).toEqual([true, false]);
    expect(open).toHaveBeenCalledWith(CHILD);
    await user.keyboard("{Control>}");
    await user.click(title);
    await user.keyboard("{/Control}");
    expect(followed).toEqual([true, false, true]);
    expect(open).toHaveBeenCalledTimes(1);
  } finally {
    document.removeEventListener("click", read);
  }
});

const READ_LIST = {
  entries: [
    { content: "Read the notes", id: "1", status: "completed" },
    { content: "Alpha check", id: "2", status: "pending" },
    { content: "Beta check", id: "3", status: "pending" },
  ],
} as const;

test.each([
  ["the list it read", READ_LIST, "To-do · 1/3 done"],
  ["no list", { entries: [] }, "To-do · No tasks"],
] as const)(
  "a to-do call whose result holds %s and no change draws the list's state, never its status where change words go",
  (_label, plan, words) => {
    const artifact: AgentToolArtifact = {
      isError: false,
      kind: "plan",
      resultView: { kind: "plan", plan },
      status: "completed",
      view: { kind: "plan" },
    };
    render(<PlanRow argsText="{}" artifact={artifact} toolCallId="toolu_list" />);
    expect(screen.getByTestId("agent-plan-row")).toHaveTextContent(words);
    expect(screen.getByTestId("agent-plan-row")).not.toHaveTextContent("completed");
  }
);
