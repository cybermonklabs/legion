import { expect, spyOn, test } from "bun:test";
import { screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import type { ReactNode } from "react";
import { MemoryRouter } from "react-router-dom";

import { renderWithQueries } from "../../__tests__/query-provider";
import { api } from "../../api/client";
import { AnswerCardPreference } from "../settings/AnswerCardPreference";
import { IssuePagePreference } from "./IssuePagePreference";

const PREFERENCES: readonly (readonly [
  name: string,
  preference: ReactNode,
  key: string,
  on: string,
  off: string,
])[] = [
  [
    "New issue page",
    <IssuePagePreference key="page" />,
    "dispatch.issue.page:alice",
    "outline",
    "tabs",
  ],
  [
    "Answer card in the search bar",
    <AnswerCardPreference key="card" />,
    "dispatch.search.answer-card:alice",
    "on",
    "off",
  ],
];

test.each(PREFERENCES)(
  "the %s checkbox shows the design package's ring with the focus, and Space and a press of its words change what this browser keeps",
  async (name, preference, key, on, off) => {
    const user = userEvent.setup();
    const whoAmI = spyOn(api, "whoAmI").mockResolvedValue({
      event_head: "0",
      kind: "user",
      login: "alice",
    });
    const view = renderWithQueries(<MemoryRouter>{preference}</MemoryRouter>);
    try {
      await waitFor(() =>
        expect(view.client.getQueryCache().getAll()[0]?.state.status).toBe("success")
      );
      const checkbox = screen.getByRole("checkbox", { name });
      expect(checkbox).not.toBeChecked();
      await user.tab();
      expect(checkbox).toHaveFocus();
      expect(checkbox).toHaveAttribute("data-design-focus");
      await user.keyboard(" ");
      expect(checkbox).toBeChecked();
      expect(localStorage.getItem(key)).toBe(on);
      await user.click(screen.getByText(name));
      expect(checkbox).not.toBeChecked();
      expect(localStorage.getItem(key)).toBe(off);
    } finally {
      view.unmount();
      whoAmI.mockRestore();
    }
  }
);

test("the New issue page checkbox is described by the note under it", () => {
  const whoAmI = spyOn(api, "whoAmI").mockReturnValue(new Promise(() => {}));
  const view = renderWithQueries(
    <MemoryRouter>
      <IssuePagePreference />
    </MemoryRouter>
  );
  expect(screen.getByRole("checkbox", { name: "New issue page" })).toHaveAccessibleDescription(
    "Shows an issue as the new page, which is not finished. Kept in this browser."
  );
  view.unmount();
  whoAmI.mockRestore();
});
