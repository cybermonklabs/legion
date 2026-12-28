import { expect, spyOn, test } from "bun:test";
import { screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";

import { api } from "../../api/client";
import * as tables from "../../components/DataTable";
import { installInboxApiMocks, issueAsk, mockAskReads } from "./inbox-fixture";
import { renderInbox, rowIds } from "./inbox-page-fixture";

installInboxApiMocks();

test("the Inbox uses the shared table's grouping, sort and search for the displayed rows", async () => {
  const rows = [
    { ...issueAsk({ id: "planned", question: "Ship the report?", priority: 0 }),
      priority_rank: { id: "later", name: "Plan", rank: "a" } },
    issueAsk({ id: "triage", question: "Ship the fix?", priority: 3 }),
  ];
  const read = spyOn(api, "getInbox").mockResolvedValue(rows);
  const ask = mockAskReads(rows);
  const useTable = spyOn(tables, "useDataTable");
  const user = userEvent.setup();
  const view = renderInbox("/?sort=priority-rank&group=priority-rank", { asksReadBefore: rows });
  try {
    await waitFor(() => expect(rowIds()).toEqual(["triage", "planned"]));
    const band = screen.getByRole("button", { name: "Plan (1)" });
    await user.click(band);
    expect(rowIds()).toEqual(["triage"]);
    await user.click(band);
    await user.type(screen.getByRole("searchbox", { name: "Search asks" }), "report");
    await waitFor(() => expect(rowIds()).toEqual(["planned"]));
    const state = useTable.mock.calls.find(([model]) => model.state.globalFilter === "report")?.[0].state;
    expect(state?.sorting).toEqual([{ id: "priority-rank", desc: false }]);
    expect(state?.grouping).toEqual(["group:priority-rank"]);
  } finally {
    view.unmount();
    useTable.mockRestore();
    ask.mockRestore();
    read.mockRestore();
  }
});
