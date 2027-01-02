import { expect, spyOn, test } from "bun:test";
import { screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { MemoryRouter } from "react-router-dom";

import { renderWithQueries } from "../../__tests__/query-provider";
import { api } from "../../api/client";
import { AnswerCardPreference } from "./AnswerCardPreference";

const NAME = "Answer card in the search bar";

const KEY = "dispatch.search.answer-card:alice";

test("the Answer card in the search bar checkbox shows the design package's ring with the focus, and Space and a press of its words change what this browser keeps", async () => {
  const user = userEvent.setup();
  window.localStorage.removeItem(KEY);
  const whoAmI = spyOn(api, "whoAmI").mockResolvedValue({
    event_head: "0",
    kind: "user",
    login: "alice",
  });
  const view = renderWithQueries(
    <MemoryRouter>
      <AnswerCardPreference />
    </MemoryRouter>
  );
  try {
    await waitFor(() =>
      expect(view.client.getQueryCache().getAll()[0]?.state.status).toBe("success")
    );
    const checkbox = screen.getByRole("checkbox", { name: NAME });
    expect(checkbox).toHaveAttribute("aria-checked", "false");
    await user.tab();
    expect(checkbox).toHaveFocus();
    expect(checkbox).toHaveAttribute("data-design-focus");
    await user.keyboard(" ");
    expect(checkbox).toHaveAttribute("aria-checked", "true");
    expect(localStorage.getItem(KEY)).toBe("on");
    await user.click(screen.getByText(NAME));
    expect(checkbox).toHaveAttribute("aria-checked", "false");
    expect(localStorage.getItem(KEY)).toBe("off");
  } finally {
    view.unmount();
    whoAmI.mockRestore();
    window.localStorage.removeItem(KEY);
  }
});
