import { expect, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { type ReactNode, useState } from "react";
import { MemoryRouter } from "react-router-dom";

import { COMPOSER_MODES } from "../../__tests__/composer-modes";
import {
  answerStoppedRolePicker,
  KEPT_ROLE_ROW,
  stoppedReviewerRow,
} from "../../__tests__/stopped-role-picker";
import { BroadcastComposer } from "./BroadcastComposer";
import { type BroadcastComposition, compositionPlan } from "./broadcast-composition";

/**
 * The broadcast box (`BroadcastComposer`) as the Inbox's compose dialog draws it once the reader
 * picked an issue: one comment of that issue, mentioning each selected agent.
 */

/** The box in comment mode on CORE-1, holding its own draft, with no agent selected. */
function CommentBox(): ReactNode {
  const [body, setBody] = useState("");
  return (
    <BroadcastComposer
      agents={[]}
      body={body}
      mode={{ issueKey: "CORE-1", kind: "comment", limitRefusal: null, onSend: () => {} }}
      onBody={setBody}
      onDeselect={() => {}}
      selected={new Set<string>()}
    />
  );
}

// The box's write in comment mode is a comment of the issue, so its mention of the issue's own
// role nobody holds is kept for the role's next session (`keptForIssueRole` in the Go API): the
// picker's row says so, as every box that writes a comment of the issue does.
test("the broadcast box in comment mode says a mention of the issue's stopped role waits for its next session", async () => {
  const restore = answerStoppedRolePicker();
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const view = render(
    <MemoryRouter>
      <QueryClientProvider client={client}>
        <CommentBox />
      </QueryClientProvider>
    </MemoryRouter>
  );
  try {
    const field = view.getByLabelText("Broadcast message") as HTMLTextAreaElement;
    const row = await stoppedReviewerRow(userEvent.setup(), field);
    expect(row).toContain(KEPT_ROLE_ROW);
    expect(row).not.toContain("not told");
  } finally {
    view.unmount();
    restore();
  }
});

test("the broadcast box has no Delivery mode control", () => {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const view = render(
    <MemoryRouter>
      <QueryClientProvider client={client}>
        <CommentBox />
      </QueryClientProvider>
    </MemoryRouter>
  );
  try {
    expect(screen.queryByRole("button", { name: /^Delivery mode/ })).toBeNull();
    expect(screen.queryByRole("combobox", { name: /^Delivery mode/ })).toBeNull();
  } finally {
    view.unmount();
  }
});

/** A composition holding `draft` and nothing restored. */
function composing(draft: string): BroadcastComposition {
  return { draft, restored: null } as BroadcastComposition;
}

// The composers' slash table (`__tests__/composer-modes.ts`): a broadcast's leading `/btw` or
// `/aside` picks every copy's mode and leaves the words, and a plain draft steers.
for (const row of COMPOSER_MODES.filter((one) => one.composer === "broadcast")) {
  test(`a broadcast of "${row.body}" sends "${row.storedBody}" as ${row.mode}`, () => {
    const plan: { readonly body: string; readonly delivery: string } = compositionPlan(
      composing(row.body)
    );
    expect(plan).toEqual({ body: row.storedBody, delivery: row.mode });
  });
}
