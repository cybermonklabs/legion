import { expect, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { useEffect } from "react";
import { MemoryRouter, useLocation } from "react-router-dom";

import { issueAsksQuery, whoAmIQuery } from "../../api/queries";
import { KeymapProvider } from "../../components/KeymapProvider";
import type { ConversationNode } from "../conversation-tree/conversation-wire";
import { conversationPage, IDS, sampleNodes } from "../conversation-tree/tree-fixtures";
import { conversationTreeQuery } from "../conversation-tree/useConversationTree";
import { issue } from "../margin/margin-fixture";
import { treeRowOf } from "../refs/page-routes";
import { OutlineControl } from "./OutlineControl";

const QUESTION = `ask/${IDS.q1}`;

function drawControl(nodes: ConversationNode[] = sampleNodes()) {
  const client = new QueryClient({
    defaultOptions: { queries: { staleTime: Number.POSITIVE_INFINITY } },
  });
  client.setQueryData(whoAmIQuery().queryKey, { event_head: "0", kind: "user", login: "alice" });
  client.setQueryData(issueAsksQuery(issue.key).queryKey, []);
  client.setQueryData(conversationTreeQuery(issue.key).queryKey, {
    pageParams: [null],
    pages: [conversationPage(nodes)],
  });
  const visited: string[] = [];
  function Visited() {
    const { pathname, search } = useLocation();
    useEffect(() => {
      visited.push(`${pathname} ${treeRowOf(search)}`);
    }, [pathname, search]);
    return null;
  }
  render(
    <MemoryRouter initialEntries={[`/issues/${issue.key}/spec?conversation=tree`]}>
      <QueryClientProvider client={client}>
        <KeymapProvider>
          <OutlineControl issue={issue} />
        </KeymapProvider>
        <Visited />
      </QueryClientProvider>
    </MemoryRouter>
  );
  return visited;
}

async function openSheet(): Promise<HTMLElement> {
  await userEvent.click(screen.getByRole("button", { name: "Outline" }));
  return screen.findByRole("dialog", { name: "Contents" });
}

const pick = (sheet: HTMLElement, row: string) => {
  const entry = sheet.querySelector<HTMLElement>(`[data-tree-map="${row}"]`);
  if (entry === null) throw new Error(`the sheet lists no row ${row}`);
  return userEvent.click(entry);
};

test("a pick in the sheet shuts it and opens the conversation at the row, and a second pick of that row opens it again", async () => {
  const spec = `/issues/${issue.key}/spec null`;
  const atTheRow = `/issues/${issue.key}/conversation ${QUESTION}`;
  const visited = drawControl();

  await pick(await openSheet(), QUESTION);
  await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
  expect(visited).toEqual([spec, atTheRow]);

  const again = await openSheet();
  expect(again.querySelector('[aria-current="true"]')).toHaveAttribute("data-tree-map", QUESTION);
  await pick(again, QUESTION);
  await waitFor(() =>
    expect(visited).toEqual([spec, atTheRow, `/issues/${issue.key}/conversation null`, atTheRow])
  );
});

test("Close and Escape shut the sheet, give the focus back to Outline and go nowhere", async () => {
  const visited = drawControl();
  const outline = screen.getByRole("button", { name: "Outline" });
  await userEvent.click(within(await openSheet()).getByRole("button", { name: "Close" }));
  await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
  expect(document.activeElement).toBe(outline);
  await openSheet();
  await userEvent.keyboard("{Escape}");
  await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
  expect(document.activeElement).toBe(outline);
  expect(visited).toHaveLength(1);
});

test("the sheet of a conversation with no rows says so", async () => {
  drawControl([]);
  const sheet = await openSheet();
  expect(within(sheet).getByText("Nothing has a place in the conversation yet.")).toBeVisible();
});
