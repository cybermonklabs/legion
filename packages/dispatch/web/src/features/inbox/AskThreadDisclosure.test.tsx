import { expect, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render } from "@testing-library/react";
import { MemoryRouter } from "react-router-dom";

import type { Ask, AskRead } from "../../api/types";
import { linkHoverText, linkText } from "../../theme/shell-classes";
import type { AskThreadQuery } from "./AskThread";
import { AskThreadDisclosure } from "./AskThreadDisclosure";

/** An answered question with no reply, which takes one: the disclosure draws Write a reply. */
const answered: Ask = {
  anchor: null,
  answer: { at: "2026-09-09T01:00:00Z", selected: [], text: "Done.", user: "alice" },
  artifact_id: null,
  asked_of: null,
  asked_of_at: null,
  asked_of_by: null,
  author: { id: "session-1", kind: "session" },
  block_id: null,
  created_at: "2026-09-09T00:00:00Z",
  edited_at: null,
  id: "ask-1",
  issue_key: "CORE-1",
  kind: "question",
  multiple: false,
  opened_event_id: 1,
  options: [],
  question: "Should this ship?",
  state: "answered",
  urgency: "med",
};

const read: AskRead = {
  answers: [],
  ask: answered,
  claimant: null,
  edits: [],
  followers: [],
  replies: [],
  route: null,
  route_holder: null,
  route_status: null,
  route_status_reason: null,
};

/** The class every link of the disclosure drew on `main`, before its palette. */
const MAIN_LINK = `mt-3 min-h-11 text-sm font-medium ${linkText} ${linkHoverText}`;

function drawn(thread: AskThreadQuery) {
  return render(
    <MemoryRouter>
      <QueryClientProvider client={new QueryClient()}>
        <AskThreadDisclosure ask={answered} order="oldest" thread={thread} />
      </QueryClientProvider>
    </MemoryRouter>
  );
}

// The thread's two links (`CONTROL_TONES`): with no palette, Write a reply and the retry of a
// read that failed each hold the classes `main`'s lines set.
test("the thread's links drawn with no palette hold the classes main's links hold", () => {
  const settled = drawn({ data: read } as unknown as AskThreadQuery);
  try {
    expect(settled.getByRole("button", { name: "Write a reply" }).className).toBe(MAIN_LINK);
  } finally {
    settled.unmount();
  }
  const failed = drawn({
    error: new Error("down"),
    isError: true,
    refetch: () => undefined,
  } as unknown as AskThreadQuery);
  try {
    expect(failed.getByRole("button", { name: "Replies unavailable — retry" }).className).toBe(
      MAIN_LINK
    );
  } finally {
    failed.unmount();
  }
});
