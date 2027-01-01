import { expect, mock, test } from "bun:test";
import { render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { MemoryRouter } from "react-router-dom";

import { currentRead, noAnswer, refusal } from "../../__tests__/kept-page";
import { IssueLoadError } from "./IssueLoadError";

function refusedIssue(last: Error) {
  return {
    ...currentRead,
    ended: { error: last },
    error: refusal(),
    hash: "issue",
    kind: "refused" as const,
    refetch: mock(() => Promise.resolve()),
    replaced: true,
    stateNow: () => ({ kind: "refused" as const, replaced: true }),
  };
}

function staleState() {
  return {
    ...currentRead,
    ended: { error: noAnswer() },
    error: noAnswer(),
    hash: "user state",
    kind: "old" as const,
    refetch: mock(() => Promise.resolve()),
    stateNow: () => ({ kind: "old" as const, replaced: false }),
  };
}

test("an issue that Dispatch refused offers no Retry for a read of the reader's state that got no answer", () => {
  const view = render(
    <MemoryRouter>
      <IssueLoadError
        error={refusal()}
        issueKey="CORE-1"
        reads={[refusedIssue(refusal()), staleState()]}
      />
    </MemoryRouter>
  );
  try {
    expect(screen.getByRole("alert")).toHaveTextContent("Couldn't load this issue.");
    expect(screen.queryByRole("button")).toBeNull();
    expect(screen.getByRole("link", { name: "Back to inbox" })).toBeVisible();
  } finally {
    view.unmount();
  }
});

test("Retry of an issue whose last read got no answer reads the issue alone", async () => {
  const issue = refusedIssue(noAnswer());
  const state = staleState();
  const view = render(
    <MemoryRouter>
      <IssueLoadError error={refusal()} issueKey="CORE-1" reads={[issue, state]} />
    </MemoryRouter>
  );
  try {
    await userEvent.setup().click(screen.getByRole("button", { name: "Retry" }));
    expect(issue.refetch).toHaveBeenCalledTimes(1);
    expect(state.refetch).not.toHaveBeenCalled();
  } finally {
    view.unmount();
  }
});
