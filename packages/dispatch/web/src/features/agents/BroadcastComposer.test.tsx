import { expect, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { type ReactNode, useState } from "react";
import { MemoryRouter } from "react-router-dom";

import {
  answerStoppedRolePicker,
  KEPT_ROLE_ROW,
  stoppedReviewerRow,
} from "../../__tests__/stopped-role-picker";
import { BroadcastComposer } from "./BroadcastComposer";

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
