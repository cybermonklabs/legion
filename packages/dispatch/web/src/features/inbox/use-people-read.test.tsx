import { afterEach, expect, spyOn, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { cleanup, render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { type ReactNode, useState } from "react";

import { ApiError, api } from "../../api/client";
import { FieldChoices } from "../../components/FieldChoices";
import { PeopleReads } from "../../components/people-read";
import { usePeopleRead } from "./use-people-read";

afterEach(cleanup);

const FAILED = "Could not load the people list.";
const outage = new ApiError(503, { error: "Dispatch is restarting." });
const refusal = new ApiError(403, { code: "FORBIDDEN", error: "You may not read the people." });

function People(): ReactNode {
  const [client] = useState(
    () => new QueryClient({ defaultOptions: { queries: { retry: false } } })
  );
  return (
    <QueryClientProvider client={client}>
      <PeopleReads.Provider value={usePeopleRead}>
        <FieldChoices
          close={() => undefined}
          field={{
            emptyMessage: "No matching person.",
            id: "assignee",
            kind: "many",
            label: "Assignee",
            onChange: () => undefined,
            options: [],
            people: (logins) => logins,
            searchLabel: "Search people",
            selected: [],
          }}
          listId="assignee"
        />
      </PeopleReads.Provider>
    </QueryClientProvider>
  );
}

const retry = () => screen.queryByRole("button", { name: "Retry" });

test.each([
  ["an outage", outage, true],
  ["a refusal", refusal, false],
] as const)("the people list offers Retry after %s: %p", async (_name, error, offered) => {
  const listUsers = spyOn(api, "listUsers").mockRejectedValue(error);
  try {
    render(<People />);
    await screen.findByText(FAILED);
    expect(retry() !== null).toBe(offered);
  } finally {
    listUsers.mockRestore();
  }
});

test.each(["refused", "answered"] as const)(
  "Retry of the people list, pressed by keyboard, leaves the focus in the search field once the read is %s",
  async (ending) => {
    const user = userEvent.setup();
    const listUsers = spyOn(api, "listUsers").mockRejectedValue(outage);
    try {
      render(<People />);
      await screen.findByText(FAILED);
      if (ending === "refused") listUsers.mockRejectedValue(refusal);
      else listUsers.mockResolvedValue([{ login: "ana@example.com" }]);
      while (document.activeElement !== retry()) {
        const before = document.activeElement;
        await user.tab();
        if (document.activeElement === before) throw new Error("Tab reached no Retry");
      }
      await user.keyboard("{Enter}");
      await waitFor(() => expect(retry()).toBeNull());
      expect(screen.queryByText(FAILED) !== null).toBe(ending === "refused");
      expect(screen.getByRole("combobox", { name: "Search people" })).toHaveFocus();
    } finally {
      listUsers.mockRestore();
    }
  }
);
