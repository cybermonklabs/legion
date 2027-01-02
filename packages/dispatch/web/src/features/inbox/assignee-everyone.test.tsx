import { afterEach, expect, spyOn, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { cleanup, render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { type ReactNode, useState } from "react";

import { api } from "../../api/client";
import { FieldChoices } from "../../components/FieldChoices";
import { PeopleReads } from "../../components/people-read";
import { usePeopleRead } from "../refs/use-people-read";
import { inboxFilterFields } from "./inbox-filter-fields";

afterEach(cleanup);

const VIEWER = "reader@example.com";

function Assignee({ start }: { readonly start: readonly string[] | undefined }): ReactNode {
  const [client] = useState(() => new QueryClient());
  const [assignees, setAssignees] = useState(start);
  const field = inboxFilterFields({
    agent: undefined,
    answeredByChosen: [],
    answersCounted: true,
    candidates: [],
    chooseAnsweredBy: () => undefined,
    chooseAssignees: setAssignees,
    chooseField: () => undefined,
    counted: true,
    done: false,
    filters: {},
    labels: true,
    rowsRead: { failed: false, more: false, reading: false },
    selection: assignees ?? [VIEWER],
    viewer: VIEWER,
    waitingOn: "me",
  }).find((each) => each.id === "assignee");
  if (field?.kind !== "many") throw new Error("the Inbox drew no Assignee list");
  return (
    <QueryClientProvider client={client}>
      <PeopleReads.Provider value={usePeopleRead}>
        <output aria-label="Assignees">
          {assignees === undefined ? "own list" : assignees.length === 0 ? "everyone" : assignees}
        </output>
        <FieldChoices close={() => undefined} field={field} listId="assignee" />
      </PeopleReads.Provider>
    </QueryClientProvider>
  );
}

const state = () => screen.getByRole("status", { name: "Assignees" }).textContent;
const rows = () => screen.getAllByRole("option").map((option) => option.getAttribute("aria-label"));
const everyoneChecked = () =>
  screen.getByRole("option", { name: "Everyone" }).getAttribute("aria-selected");

test("Everyone is the first row of the Assignee list: choosing it over people or the reader's own list gives everyone, as Clear assignee does, and the search finds it by its words", async () => {
  const listUsers = spyOn(api, "listUsers").mockResolvedValue([
    { login: VIEWER },
    { login: "ana@example.com" },
  ]);
  const user = userEvent.setup();
  try {
    for (const [start, drawn] of [
      [undefined, "own list"],
      [[VIEWER, "ana@example.com"], `${VIEWER}ana@example.com`],
    ] as const) {
      const view = render(<Assignee start={start} />);
      await screen.findByRole("option", { name: "Everyone" });
      expect(rows()[0], `the first row over ${drawn}`).toBe("Everyone");
      expect(everyoneChecked(), `Everyone over ${drawn}`).toBe("false");
      await user.click(screen.getByRole("option", { name: "Everyone" }));
      expect(state(), `Everyone chosen over ${drawn}`).toBe("everyone");
      expect(everyoneChecked()).toBe("true");
      view.unmount();
      render(<Assignee start={start} />);
      await user.click(await screen.findByRole("button", { name: "Clear assignee" }));
      expect(state(), `Clear assignee over ${drawn}`).toBe("everyone");
      cleanup();
    }

    render(<Assignee start={[]} />);
    await screen.findByRole("option", { name: "Everyone" });
    expect(everyoneChecked(), "Everyone while nobody is chosen").toBe("true");
    await user.click(screen.getByRole("option", { name: /^ana@example\.com/ }));
    expect(state(), "a person chosen while Everyone is checked").toBe("ana@example.com");
    cleanup();
    render(<Assignee start={[]} />);
    await user.click(await screen.findByRole("option", { name: "Everyone" }));
    expect(state(), "Everyone unchecked").toBe("own list");
    expect(
      rows().filter((row) => row === "Everyone"),
      "Everyone, once"
    ).toHaveLength(1);

    const search = screen.getByRole("combobox", { name: "Search people" });
    await user.type(search, "ev");
    expect(rows(), "the search for ev").toEqual(["Everyone"]);
    await user.clear(search);
    await user.type(search, "ana");
    expect(rows(), "the search for ana").toEqual(["ana@example.com"]);
  } finally {
    listUsers.mockRestore();
  }
});
