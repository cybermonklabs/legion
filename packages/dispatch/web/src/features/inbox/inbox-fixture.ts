import { afterEach, beforeEach, type Mock, spyOn } from "bun:test";

import { commentDeliveryFields } from "../../__tests__/comment-fixture";
import { graphNode } from "../../__tests__/graph-fixture";
import { ApiError, api } from "../../api/client";
import type {
  Comment,
  CommentRead,
  CredentialPendingRow,
  InboxRow,
  MyRepliesResponse,
  MyReplyRow,
} from "../../api/types";

/** The mocks every Inbox render needs: the signed-in login, and the credential requests waiting
 *  on it; an open ask card also reads its owner's subscribers and its backlinks. */
export interface InboxApiMocks {
  whoAmI: Mock<typeof api.whoAmI>;
  getIssueSubscribers: Mock<typeof api.getIssueSubscribers>;
  getArtifactSubscribers: Mock<typeof api.getArtifactSubscribers>;
  getReferences: Mock<typeof api.getReferences>;
  getCredentialPending: Mock<typeof api.getCredentialPending>;
  blockReadiness: Mock<typeof api.blockReadiness>;
  artifactRetired: Mock<typeof api.artifactRetired>;
}

/** Installs the shared fixtures `Inbox.test.tsx`, `Inbox.reading-view.test.tsx` and
 *  `InboxDrawer.test.tsx` all build on: call once at module scope. The returned object is stable
 *  across the file's `beforeEach` cycles even though what it holds is replaced each time, so a
 *  test may still override one mock's resolution in place
 *  (`mocks.getCredentialPending.mockResolvedValue(...)`). */
export function installInboxApiMocks(): InboxApiMocks {
  const mocks = {} as InboxApiMocks;
  beforeEach(() => {
    window.localStorage.clear();
    mocks.whoAmI = spyOn(api, "whoAmI").mockResolvedValue({
      event_head: "0",
      kind: "user",
      login: "alice",
    });
    mocks.getCredentialPending = spyOn(api, "getCredentialPending").mockResolvedValue({
      pending: [],
    });
    mocks.getIssueSubscribers = spyOn(api, "getIssueSubscribers").mockResolvedValue([]);
    mocks.getArtifactSubscribers = spyOn(api, "getArtifactSubscribers").mockResolvedValue([]);
    mocks.getReferences = spyOn(api, "getReferences").mockResolvedValue({
      edges: [],
      node: graphNode({ id: "", kind: "ask" }),
    });
    // A decision's readiness read refused, in a document the artifact read does not say is
    // retired, which ends its early form: a suite that does not test that form keeps the column's
    // path with no early stage. Its own rows answer both reads.
    mocks.blockReadiness = spyOn(api, "blockReadiness").mockRejectedValue(
      new ApiError(404, { code: "NOT_FOUND", error: "no readiness seeded" })
    );
    mocks.artifactRetired = spyOn(api, "artifactRetired").mockResolvedValue(false);
  });
  afterEach(() => {
    mocks.whoAmI.mockRestore();
    mocks.getCredentialPending.mockRestore();
    mocks.getIssueSubscribers.mockRestore();
    mocks.getArtifactSubscribers.mockRestore();
    mocks.getReferences.mockRestore();
    mocks.blockReadiness.mockRestore();
    mocks.artifactRetired.mockRestore();
  });
  return mocks;
}

/** The comment Dispatch answers a posted question back or reply with: `body` under `askId`, on
 *  `issueKey`, by alice. */
export function postedComment(issueKey: string, askId: string, body: string): Comment {
  return {
    anchor: null,
    ask_id: askId,
    author: { id: "alice", kind: "user" },
    body,
    created_at: "2026-09-11T02:00:00Z",
    edited_at: null,
    id: `${askId}-comment`,
    issue_key: issueKey,
    reply_to: null,
    resolved: false,
    resolved_at: null,
    resolved_by: null,
    suggestion: null,
    turn: "agent",
    ...commentDeliveryFields(),
  };
}

export function threadsAnswer(rows: readonly MyReplyRow[]): MyRepliesResponse {
  return {
    as_of: "2026-10-12T02:00:00Z",
    limit: 0,
    offset: 0,
    rows: [...rows],
    total: rows.length,
  };
}

export function secretRequest(overrides: Partial<CredentialPendingRow> = {}): CredentialPendingRow {
  return {
    approve_url: "https://secrets.example.com/approve/record-1",
    dispatch_scopes: null,
    identifiers: ["DEMO_API_KEY"],
    kind: "agent_secret",
    reason: "",
    record_id: "record-1",
    requested_at: new Date(Date.now() - 3 * 60 * 60 * 1000).toISOString(),
    session: { enrollment: null, request: null },
    ...overrides,
  };
}

/** The default assignee of the project every fixture row belongs to: the third and last step the
 *  server resolves a question's person through. Nobody's own login, so a row that falls to it is
 *  nobody else's. */
export const FIXTURE_PROJECT_DEFAULT = "carol";

/** Resolves a fixture row's `waiting_on_person` the way the server resolves it
 *  (`coalesce(a.asked_of, i.assignee, p.default_assignee)`): the explicit recipient, else
 *  the assignee of its issue, else `projectDefault`, the default assignee of the project the ask
 *  belongs to - its issue's, or for a question on a project document that document's. A row that
 *  names the field itself is left alone, so a test can say who waits on it outright. Every Inbox
 *  row a test builds goes through this, so no fixture waits on somebody the server would not
 *  name.
 *
 *  Every project names a default, so this release's server resolves a person for every question.
 *  `projectDefault` is `null` only for a row a test wants resolved to nobody, which is what a
 *  server written before that rule answers and what the `unassigned` filter and "Assign to me"
 *  are written against: the field is then absent, as the server sends it.
 */
export function withWaitingOnPerson(
  row: InboxRow,
  projectDefault: string | null = FIXTURE_PROJECT_DEFAULT
): InboxRow {
  if (row.waiting_on_person !== undefined) return row;
  const person = row.asked_of ?? row.issue?.assignee ?? projectDefault;
  return person === null ? row : { ...row, waiting_on_person: person };
}

/** A single open ask on an issue, overridable per test. The person the row waits on is resolved
 *  as the server resolves it (`coalesce(a.asked_of, i.assignee, p.default_assignee)`), so an
 *  override that names an explicit recipient moves that person. An assignee override moves it
 *  only without an explicit recipient; an issue nobody holds falls to `projectDefault` then.
 *  An override naming `waiting_on_person` itself wins. */
export function issueAsk(
  overrides: Partial<InboxRow> = {},
  projectDefault: string | null = FIXTURE_PROJECT_DEFAULT
): InboxRow {
  const row: InboxRow = {
    anchor: null,
    answer: null,
    artifact_id: null,
    asked_of: null,
    asked_of_at: null,
    asked_of_by: null,
    author: { id: "session-1", kind: "session" },
    block_id: null,
    created_at: "2026-09-11T00:00:00Z",
    edited_at: null,
    id: "ask-a",
    issue: { assignee: "alice", key: "CORE-1", title: "Fix the thing" },
    issue_key: "CORE-1",
    kind: "question",
    last_reply: null,
    multiple: false,
    opened_event_id: 1,
    options: [],
    thread: {
      answers: [],
      claimant: null,
      edits: [],
      followers: [],
      replies: [],
      route: null,
      route_status: null,
      route_holder: null,
      route_status_reason: null,
    },
    question: "Which approach?",
    state: "open",
    waiting_on: "human",
    priority: null,
    priority_from: null,
    resolved_priority: null,
    snoozed_until: null,
    urgency: "med",
    ...overrides,
  };
  return withWaitingOnPerson(row, projectDefault);
}

/** Resolves `getAsk` for each row's full thread from the same fixtures `getInbox` already seeded. */
export function mockAskReads(rows: readonly InboxRow[]) {
  return spyOn(api, "getAsk").mockImplementation(async (id: string) => {
    const ask = rows.find((row) => row.id === id);
    if (ask === undefined) throw new Error(`no fixture for ${id}`);
    return {
      ask,
      answers: [],
      claimant: null,
      edits: [],
      followers: [],
      replies: [],
      route: null,
      route_status: null,
      route_holder: null,
      route_status_reason: null,
    };
  });
}

/** Answers the comment-thread reads by root id, not by issue or document. */
export function mockCommentThreadReads(threads: readonly CommentRead[]) {
  return spyOn(api, "getComment").mockImplementation(async (id) => {
    const thread = threads.find(({ comment }) => comment.id === id);
    if (thread === undefined) {
      throw new ApiError(404, { code: "NOT_FOUND", error: `no comment ${id}` });
    }
    return thread;
  });
}

/** Selects every word of the first element `selector` names under `root`, as a drag of the mouse
 *  across them would, leaving the focus where it is (`selectWordsOf`). */
export function selectWords(root: HTMLElement, selector: string): void {
  const element = root.querySelector(selector);
  if (element === null) throw new Error(`nothing matches ${selector}`);
  selectWordsOf(element);
}

/** Selects every word under `element`, as a drag of the mouse across them would, leaving the
 *  focus where it is. */
export function selectWordsOf(element: Element): void {
  const range = document.createRange();
  range.selectNodeContents(element);
  const selection = window.getSelection();
  selection?.removeAllRanges();
  selection?.addRange(range);
}

/** happy-dom computes no style from a stylesheet, so an ask card's padding and border would read
 *  as no number and Define's popover would place itself at none (`selectedWordsIn`): the card
 *  states its own, as a browser computes them. */
export function stateCardBox(card: HTMLElement): void {
  card.style.padding = "0px";
  card.style.borderWidth = "0px";
}
