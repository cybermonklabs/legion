import { expect, test } from "bun:test";
import { render } from "@testing-library/react";
import { MemoryRouter } from "react-router-dom";

import { details } from "../../__tests__/issue-picks";
import { NoTooltips } from "../issue-page/NoTooltips";
import { IssueKeyLine } from "./BlockedByControl";

test("an issue link names its key, status once and title in order", () => {
  const view = render(
    <MemoryRouter>
      <NoTooltips>
        <IssueKeyLine issue={{ ...details, status: "triage" }} issueKey={details.key} />
      </NoTooltips>
    </MemoryRouter>
  );
  try {
    const link = view.getByRole("link");
    expect(link).toHaveAccessibleName(`${details.key} Triage ${details.title}`);
  } finally {
    view.unmount();
  }
});
