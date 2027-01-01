import { expect, mock, test } from "bun:test";
import { render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { MemoryRouter } from "react-router-dom";

import { noAnswer, refusal } from "../../__tests__/kept-page";
import type { PageRead, ReadState } from "../../lib/page-read";
import { IssueLoadError } from "./IssueLoadError";

function readThat(hash: string, state: ReadState, last: Error) {
  const refetch = mock((): ReturnType<PageRead["refetch"]> => new Promise(() => {}));
  const read: PageRead = {
    ...state,
    ended: { error: last },
    fetchStatus: "idle",
    hash,
    refetch,
    stateNow: () => state,
  };
  return { read, refetch };
}

const refusedIssue = (last: Error) =>
  readThat("issue", { error: refusal(), kind: "refused", replaced: true }, last);

const staleState = () =>
  readThat("user state", { error: noAnswer(), kind: "old", replaced: false }, noAnswer());

test("an issue that Dispatch refused offers no Retry for a read of the reader's state that got no answer", () => {
  const view = render(
    <MemoryRouter>
      <IssueLoadError
        error={refusal()}
        issueKey="CORE-1"
        reads={[refusedIssue(refusal()).read, staleState().read]}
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
      <IssueLoadError error={refusal()} issueKey="CORE-1" reads={[issue.read, state.read]} />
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
