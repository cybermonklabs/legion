import { afterEach, beforeEach, type Mock, spyOn } from "bun:test";
import type {
  Comment,
  CommentRead,
  InboxRow,
  MyRepliesResponse,
  MyReplyRow,
} from "@legion/contracts";
import type { CredentialPendingRow } from "@legion/contracts/dispatch-api-v2";
import { http } from "msw";
import { commentDeliveryFields } from "../../__tests__/comment-fixture";
import { graphNode } from "../../__tests__/graph-fixture";
import { answerRequests } from "../../__tests__/network";
import { ApiError, api } from "../../api/client";
import { credentialPage, oldestWaitingOf, waitingCountOf } from "../credentials/pending-fixture";

export interface InboxApiMocks {
  whoAmI: Mock<typeof api.whoAmI>;
  getIssueSubscribers: Mock<typeof api.getIssueSubscribers>;
  getArtifactSubscribers: Mock<typeof api.getArtifactSubscribers>;
  getReferences: Mock<typeof api.getReferences>;
  getCredentialPending: Mock<typeof api.getCredentialPending>;
  getCredentialWaitingCount: Mock<typeof api.getCredentialWaitingCount>;
  getCredentialOldestWaiting: Mock<typeof api.getCredentialOldestWaiting>;
  answerCredentialRequests: (rows: CredentialPendingRow[]) => void;
}

export function installInboxApiMocks(): InboxApiMocks {
  const mocks = {} as InboxApiMocks;
  beforeEach(() => {
    window.localStorage.clear();
    mocks.whoAmI = spyOn(api, "whoAmI").mockResolvedValue({
      event_head: "0",
      kind: "user",
      login: "alice",
    });
    mocks.getCredentialPending = spyOn(api, "getCredentialPending");
    mocks.getCredentialWaitingCount = spyOn(api, "getCredentialWaitingCount");
    mocks.getCredentialOldestWaiting = spyOn(api, "getCredentialOldestWaiting");
    mocks.answerCredentialRequests = (rows) => {
      mocks.getCredentialPending.mockResolvedValue(credentialPage(rows));
      mocks.getCredentialWaitingCount.mockResolvedValue(waitingCountOf(rows));
      mocks.getCredentialOldestWaiting.mockResolvedValue(oldestWaitingOf(rows));
    };
    mocks.answerCredentialRequests([]);
    mocks.getIssueSubscribers = spyOn(api, "getIssueSubscribers").mockResolvedValue({ rows: [] });
    mocks.getArtifactSubscribers = spyOn(api, "getArtifactSubscribers").mockResolvedValue({
      rows: [],
    });
    mocks.getReferences = spyOn(api, "getReferences").mockResolvedValue({
      edges: [],
      node: graphNode({ id: "", kind: "ask" }),
    });
  });
  afterEach(() => {
    mocks.whoAmI.mockRestore();
    mocks.getCredentialPending.mockRestore();
    mocks.getCredentialWaitingCount.mockRestore();
    mocks.getCredentialOldestWaiting.mockRestore();
    mocks.getIssueSubscribers.mockRestore();
    mocks.getArtifactSubscribers.mockRestore();
    mocks.getReferences.mockRestore();
  });
  return mocks;
}

export function installInboxIssueAskReads(issueKey: string): void {
  beforeEach(() => {
    answerRequests(http.get(`/api/v1/issues/${issueKey}/asks`, () => Response.json([])));
  });
}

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

export const FIXTURE_PROJECT_DEFAULT = "carol";

export function withWaitingOnPerson(
  row: InboxRow,
  projectDefault: string | null = FIXTURE_PROJECT_DEFAULT
): InboxRow {
  if (row.waiting_on_person !== undefined) return row;
  const person = row.asked_of ?? row.issue?.assignee ?? projectDefault;
  return person === null ? row : { ...row, waiting_on_person: person };
}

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

export function mockCommentThreadReads(threads: readonly CommentRead[]) {
  return spyOn(api, "getComment").mockImplementation(async (id) => {
    const thread = threads.find(({ comment }) => comment.id === id);
    if (thread === undefined) {
      throw new ApiError(404, { code: "NOT_FOUND", error: `no comment ${id}` });
    }
    return thread;
  });
}

export function selectWords(root: HTMLElement, selector: string): void {
  const element = root.querySelector(selector);
  if (element === null) throw new Error(`nothing matches ${selector}`);
  selectWordsOf(element);
}

export function selectWordsOf(element: Element): void {
  const range = document.createRange();
  range.selectNodeContents(element);
  const selection = window.getSelection();
  selection?.removeAllRanges();
  selection?.addRange(range);
}

export function stateCardBox(card: HTMLElement): void {
  card.style.padding = "0px";
  card.style.borderWidth = "0px";
}
