import { beforeAll, expect, spyOn, test } from "bun:test";
import { act, screen, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { http } from "msw";
import { commentThreadPage } from "./__tests__/comment-fixture";
import { commentA, commentB } from "./__tests__/draft-matrix-fixture";
import { answerRequests } from "./__tests__/network";
import { wholeText } from "./__tests__/whole-text";
import { api } from "./api/client";
import { renderApp } from "./app-sign-out-fixture";
import { issue } from "./features/margin/margin-fixture";
import { warmMarkdownRenderer } from "./features/refs/markdown-engine";
import { buildIssuePath } from "./features/refs/page-routes";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

const named = (login: string) => ({ event_head: "0", kind: "user" as const, login });

function answerIssueReads(): () => void {
  const state = { dismissed: [], last_read_seq: 0, pinned: false, seq: 0 };
  const reads = [
    spyOn(api, "getIssue").mockResolvedValue(issue),
    spyOn(api, "getMyState").mockResolvedValue({ "CORE-1": state }),
    spyOn(api, "getIssueEvents").mockResolvedValue([]),
    spyOn(api, "listIssueAsks").mockResolvedValue([]),
    spyOn(api, "listIssueAskThreads").mockResolvedValue([]),
    spyOn(api, "listComments").mockResolvedValue([commentA, commentB]),
    spyOn(api, "listCommentThreads").mockResolvedValue(commentThreadPage([commentA, commentB])),
    spyOn(api, "listIssueMessages").mockResolvedValue([]),
    spyOn(api, "listHandoffs").mockResolvedValue([]),
    spyOn(api, "listAgents").mockResolvedValue([]),
    spyOn(api, "getIssueSubscribers").mockResolvedValue([]),
  ];
  answerRequests(
    http.get("/api/v1/projects/:project/architecture-sources", () => Response.json([]))
  );
  return () => {
    for (const read of reads) read.mockRestore();
  };
}

/**
 * A reader change is not a sign-out. Alice never said to discard anything: another person signed
 * in on the same browser, so her words must wait for her, out of the new reader's sight, and open
 * again when she comes back. The sign-out matrix in `draft-matrix.sign-in.test.tsx` holds the
 * other half: words a person signs out on are discarded, for them and for anyone after them.
 */
test("another person's sign-in hides the first reader's unsent words from them, and gives them back when that reader returns", async () => {
  const typed = "Alice's comment, typed before Bob signed in";
  const at = buildIssuePath({ key: issue.key, kind: "conversation" });
  const user = userEvent.setup();
  const restoreReads = answerIssueReads();
  let login = "alice";
  const app = renderApp({ at, whoAmI: async () => named(login) });
  const signer = new BroadcastChannel("dispatch-sign-in");
  try {
    const composer = await screen.findByRole("form", { name: "Comment composer" });
    const field = within(composer).getByRole<HTMLTextAreaElement>("textbox", { name: "Comment" });
    await user.click(field);
    await user.paste(typed);

    // Bob signs in from another tab. Alice did not sign out.
    login = "bob";
    act(() => {
      signer.postMessage("bob");
    });
    await screen.findByText(wholeText("Signed in as bob"));
    const asBob = await screen.findByRole("form", { name: "Comment composer" });
    expect(within(asBob).getByRole<HTMLTextAreaElement>("textbox", { name: "Comment" }).value).toBe(
      ""
    );
    expect(screen.queryAllByDisplayValue(typed)).toEqual([]);

    // Alice comes back to the same browser. Her words are still hers.
    login = "alice";
    act(() => {
      signer.postMessage("alice");
    });
    await screen.findByText(wholeText("Signed in as alice"));
    const back = await screen.findByRole("form", { name: "Comment composer" });
    expect(within(back).getByRole<HTMLTextAreaElement>("textbox", { name: "Comment" }).value).toBe(
      typed
    );
  } finally {
    signer.close();
    app.teardown();
    restoreReads();
  }
});
