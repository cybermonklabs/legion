import { expect, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { type RenderResult, render } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { type ComponentProps, type ReactNode, useState } from "react";
import { MemoryRouter } from "react-router-dom";

import { pressArms } from "../../__tests__/armed-press";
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

type ComposerProps = ComponentProps<typeof BroadcastComposer>;

function renderSend(
  props: Pick<ComposerProps, "body" | "mode"> & Partial<Pick<ComposerProps, "held">>
): RenderResult {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  return render(
    <MemoryRouter>
      <QueryClientProvider client={client}>
        <BroadcastComposer
          agents={[]}
          delivery="aside"
          onBody={() => {}}
          onDelivery={() => {}}
          onDeselect={() => {}}
          selected={new Set(["planner-session"])}
          {...props}
        />
      </QueryClientProvider>
    </MemoryRouter>
  );
}

function describedBy(control: HTMLElement): (string | null | undefined)[] {
  return (control.getAttribute("aria-describedby") ?? "")
    .split(" ")
    .map((id) => document.getElementById(id)?.textContent);
}

test("Send refused by the notice is described by the notice, and does not repeat it", async () => {
  const limit = "A comment mentions at most 50 agents.";
  let sent = 0;
  const view = renderSend({
    body: "Status please",
    mode: { issueKey: "CORE-1", kind: "comment", limitRefusal: limit, onSend: () => (sent += 1) },
  });
  try {
    const send = view.getByRole("button", { name: "Send to 1" });
    expect(send).toHaveAttribute("aria-disabled", "true");
    expect(send).toHaveAttribute("title", limit);
    expect(describedBy(send)).toEqual([limit]);
    expect(view.getAllByText(limit)).toHaveLength(1);
    await userEvent.setup().click(send);
    expect(sent).toBe(0);
  } finally {
    view.unmount();
  }
});

test("Send refused beside a notice is described by the notice and by its own reason", () => {
  const view = renderSend({
    body: "",
    mode: {
      composed: {
        input: { body: "", delivery: "aside", session_ids: ["planner-session"] },
        key: "key-1",
        plan: {
          excluded: [],
          recipients: ["planner-session"],
          unchecked: [{ reason: "not read yet", sessionID: "planner-session" }],
        },
      },
      defaulted: false,
      kind: "broadcast",
      onSend: () => {},
    },
  });
  try {
    const send = view.getByRole("button", { name: "Send to 1" });
    expect(send).toHaveAttribute("title", "Type a message first.");
    expect(describedBy(send)).toEqual([
      expect.stringMatching(/^Not confirmed: .* the server checks it\.$/),
      "Type a message first.",
    ]);
  } finally {
    view.unmount();
  }
});

test("Send sends once by a press that arms the hand-off, and held it says so and sends nothing", async () => {
  let sent = 0;
  const mode: ComposerProps["mode"] = {
    issueKey: "CORE-1",
    kind: "comment",
    limitRefusal: null,
    onSend: () => (sent += 1),
  };
  const user = userEvent.setup();
  const view = renderSend({ body: "Status please", mode });
  try {
    const send = view.getByRole("button", { name: "Send to 1" });
    expect(send).not.toHaveAttribute("aria-disabled");
    expect(send).not.toHaveAttribute("aria-describedby");
    expect(await pressArms(() => user.click(send))).toBe(true);
    expect(sent).toBe(1);
  } finally {
    view.unmount();
  }
  const heldView = renderSend({ body: "Status please", held: true, mode });
  try {
    const send = heldView.getByRole("button", { name: "Sending…" });
    expect(send).toHaveAttribute("aria-busy", "true");
    expect(send).toHaveAttribute("aria-disabled", "true");
    await user.click(send);
    expect(sent).toBe(1);
  } finally {
    heldView.unmount();
  }
});
