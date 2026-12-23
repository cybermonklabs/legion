import { afterEach, expect, mock, test } from "bun:test";
import { cleanup, render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";

import type { CallChild } from "../conversation";
import { SubagentOpener } from "./activity-rows";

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
