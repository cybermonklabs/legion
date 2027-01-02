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
  checkedWithNothingStored: boolean,
  firstPress: string,
  secondPress: string,
])[] = [
  [
    "New issue page",
    <IssuePagePreference key="page" />,
    "dispatch.issue.page:alice",
    true,
    "tabs",
    "outline",
  ],
  [
    "Answer card in the search bar",
    <AnswerCardPreference key="card" />,
    "dispatch.search.answer-card:alice",
    false,
    "on",
    "off",
  ],
];

test.each(PREFERENCES)(
  "the %s checkbox shows the design package's ring with the focus, and Space and a press of its words change what this browser keeps",
  async (name, preference, key, checkedWithNothingStored, firstPress, secondPress) => {
    const user = userEvent.setup();
    window.localStorage.removeItem(key);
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
      expect(checkbox).toHaveAttribute("aria-checked", String(checkedWithNothingStored));
      await user.tab();
      expect(checkbox).toHaveFocus();
      expect(checkbox).toHaveAttribute("data-design-focus");
      await user.keyboard(" ");
      expect(checkbox).toHaveAttribute("aria-checked", String(!checkedWithNothingStored));
      expect(localStorage.getItem(key)).toBe(firstPress);
      await user.click(screen.getByText(name));
      expect(checkbox).toHaveAttribute("aria-checked", String(checkedWithNothingStored));
      expect(localStorage.getItem(key)).toBe(secondPress);
    } finally {
      view.unmount();
      whoAmI.mockRestore();
      window.localStorage.removeItem(key);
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
    "Shows an issue as the new page. Turn it off to go back to the old page."
  );
  view.unmount();
  whoAmI.mockRestore();
});
