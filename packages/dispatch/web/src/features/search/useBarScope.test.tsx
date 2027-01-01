import { expect, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { type ReactNode, useState } from "react";
import { MemoryRouter, useNavigate } from "react-router-dom";

import { issueQuery, whoAmIQuery } from "../../api/queries";
import { usePageAddress } from "../../lib/page-address";
import { conversationTreeKey } from "../conversation-tree/conversation-tree-key";
import { conversationPage, IDS, treeNode } from "../conversation-tree/tree-fixtures";
import { scopeWords, setSelectedIssues } from "./bar-scope";
import { readOpening } from "./opening";
import { useBarScope } from "./useBarScope";

function Scope(): ReactNode {
  const address = usePageAddress();
  const [openedAt] = useState(() => readOpening(address));
  const scope = useBarScope(openedAt);
  return (
    <>
      <div data-testid="label">{scope.chip && scopeWords(scope.chip.scope)}</div>
      <output data-testid="context">{JSON.stringify(scope.context)}</output>
      <output data-testid="targets">{JSON.stringify(scope.targets)}</output>
      <textarea
        aria-label="Box"
        onKeyDown={(event) => {
          if (scope.handleKey(event)) event.preventDefault();
        }}
      />
    </>
  );
}

function Settle({ to }: { to: string }): ReactNode {
  const navigate = useNavigate();
  return (
    <button onClick={() => navigate(to, { replace: true })} type="button">
      Settle
    </button>
  );
}

function drawScope(path: string, client: QueryClient, settleTo?: string) {
  return render(
    <MemoryRouter initialEntries={[path]}>
      <QueryClientProvider client={client}>
        <Scope />
        {settleTo === undefined ? null : <Settle to={settleTo} />}
      </QueryClientProvider>
    </MemoryRouter>
  );
}

test("on a child's Threads tab the tree draws, the bar opened before the tree answered acts on the issue in its label and in its targets once the tree answers", () => {
  const client = new QueryClient();
  client.setQueryData(whoAmIQuery().queryKey, { event_head: "0", kind: "user", login: "alice" });
  client.setQueryData(issueQuery("CORE-1").queryKey, {
    closed_at: null,
    key: "CORE-1",
    parent: "CORE-0",
  } as never);
  const view = drawScope("/issues/CORE-1/threads?conversation=tree", client);
  try {
    expect(screen.getByTestId("label").textContent).toBe("");
    expect(JSON.parse(screen.getByTestId("context").textContent ?? "")).toEqual({
      block: "",
      blocks: [],
      issue: "",
      issues: [],
      path: "/issues/CORE-1/threads",
      project: "",
      selection: "",
      session: "",
    });

    act(() => {
      client.setQueryData(conversationTreeKey("CORE-1"), {
        pageParams: [null],
        pages: [
          conversationPage([
            treeNode({ id: IDS.post, kind: "comment", text: "An invented post." }),
          ]),
        ],
      });
    });

    expect(screen.getByTestId("label").textContent).toBe("CORE-1");
    expect(JSON.parse(screen.getByTestId("targets").textContent ?? "")).toEqual({
      issue: "CORE-1",
      project: "CORE",
    });
    expect(JSON.parse(screen.getByTestId("context").textContent ?? "")).toEqual({
      block: "",
      blocks: [],
      issue: "CORE-1",
      issues: [],
      path: "/issues/CORE-1/threads",
      project: "CORE",
      selection: "",
      session: "",
    });
  } finally {
    view.unmount();
  }
});

test("an address that settles with a replace under the open bar leaves its label and its targets on the page it opened on", async () => {
  const user = userEvent.setup();
  const client = new QueryClient();
  client.setQueryData(whoAmIQuery().queryKey, { event_head: "0", kind: "user", login: "alice" });
  const view = drawScope("/issues/CORE-1/spec", client, "/issues/OPS-4/spec");
  try {
    await user.click(screen.getByRole("button", { name: "Settle" }));

    expect(JSON.parse(screen.getByTestId("context").textContent ?? "")).toEqual({
      block: "",
      blocks: [],
      issue: "CORE-1",
      issues: [],
      path: "/issues/OPS-4/spec",
      project: "CORE",
      selection: "",
      session: "",
    });
    expect(screen.getByTestId("label").textContent).toBe("CORE-1");
  } finally {
    view.unmount();
  }
});

test("ticked issues are the chip and go with the run, until Backspace widens to the whole project", async () => {
  const user = userEvent.setup();
  const client = new QueryClient();
  client.setQueryData(whoAmIQuery().queryKey, { event_head: "0", kind: "user", login: "alice" });
  setSelectedIssues(["CORE-1", "CORE-2"]);
  const view = drawScope("/projects/CORE/issues", client);
  const issues = () => JSON.parse(screen.getByTestId("context").textContent ?? "").issues;
  try {
    expect(screen.getByTestId("label").textContent).toBe("CORE-1 and CORE-2");
    expect(issues()).toEqual(["CORE-1", "CORE-2"]);
    await user.click(screen.getByRole("textbox", { name: "Box" }));
    await user.keyboard("{Backspace}");
    expect(screen.getByTestId("label").textContent).toBe("the project CORE");
    expect(issues()).toEqual([]);
  } finally {
    setSelectedIssues([]);
    view.unmount();
    client.clear();
  }
});
