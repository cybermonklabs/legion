import { expect, test } from "bun:test";
import { QueryClientProvider } from "@tanstack/react-query";
import { render } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { type ReactNode, useState } from "react";
import { MemoryRouter } from "react-router-dom";

import {
  answerStoppedRolePicker,
  KEPT_ROLE_ROW,
  stoppedReviewerRow,
} from "../../__tests__/stopped-role-picker";
import { DispatchQueryClient } from "../../api/query-client";
import { BroadcastComposer } from "./BroadcastComposer";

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
      delivery="btw"
      mode={{ issueKey: "CORE-1", kind: "comment", limitRefusal: null, onSend: () => {} }}
      onBody={setBody}
      onDelivery={() => {}}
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
  const client = new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } });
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
