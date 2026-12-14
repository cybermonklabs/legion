/** Row entry lists for `e2e/threads-order.stub.e2e.ts`.
 *
 *  Both rows open the Inbox, whose reading pane draws the decision block's thread first, and then
 *  the ask's own thread on `CORE-2`. Neither claims anything of a read mark, so the thread read
 *  mark a dwell on a newest reply may send is left unanswered: the fixture aborts it and fails
 *  nothing (`unanswered`). The second row's claim is that a reply stays unread while no read mark
 *  is taken, so it leaves the agent read mark unanswered too, in place of the hand-written 503
 *  that `inbox-read-marks.ts#holdReadMarks` answers both with. The second row is of the unread
 *  state and takes from it the two reads its read mark changes; every other entry is the read
 *  state's, at the same fixed ids, or names no id of a state (the smoke and layout families'
 *  shell reads and project). */
import type { RowSpec } from "../types";

const FILE = "threads-order.stub.e2e.ts";

/** The reads both rows make whatever the ask thread's read mark. */
const SHARED = [
  "smoke-whoami",
  "smoke-credential-requests",
  "smoke-pinned-issues",
  "smoke-inbox",
  "smoke-me-agents-state",
  "smoke-asks-waiting-count",
  "smoke-priorities-summary",
  "layout-projects",
  "threads-order-agents",
  "threads-order-agent-states",
  "threads-order-replies-count",
  "threads-order-block-replies",
  "threads-order-block-spec",
  "threads-order-block-spec-blocks",
  "threads-order-block-spec-text-with-blocks",
  "threads-order-block-spec-text",
  "threads-order-block-issue",
  "threads-order-block-issue-asks",
  "threads-order-block-ask",
  "threads-order-ask",
];

export const threadsOrderRows: readonly RowSpec[] = [
  {
    file: FILE,
    title: "an ask's thread folds and places its box by the chosen order @pr",
    state: "threads-order",
    entries: [...SHARED, "threads-order-replies-inbox", "threads-order-ask-replies"],
    unanswered: ["PUT /api/v1/me/threads/{id}/read"],
  },
  {
    file: FILE,
    title: "an ask's thread leaves every unread reply on screen and folds only the read ones @pr",
    state: "threads-order-unread",
    entries: [...SHARED, "threads-order-unread-replies-inbox", "threads-order-unread-ask-replies"],
    unanswered: ["PUT /api/v1/me/threads/{id}/read", "PUT /api/v1/me/agents/{session_id}/state"],
  },
];
