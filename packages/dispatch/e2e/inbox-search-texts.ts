/** The Inbox the search rows are read against, as data: eight questions across two projects,
 *  three agent authors, three assignees and one project document, plus one pending credential
 *  request, with every title, question and author they are made with, and the ids a row reads.
 *  No Playwright, so the stubbed rows' state (`stub/answers/states/inbox-search.ts`) makes the
 *  Inbox from these words and `inbox-search.stub.e2e.ts` reads the authors by the same ones.
 *
 *  Each word of a title and of a session id belongs to one author alone, so a narrowing that keeps
 *  a row proves which field carried it. Every name here is made up: this repository is public, so
 *  nothing names a real person, host or project.
 */

/** The agent that wrote four of the questions; its title is two words nothing else holds. */
export const PLANNER = {
  actor: {
    id: "e2e-nightly-planner",
    kind: "session" as const,
    origin: { session_title: "Nightly planner" },
  },
  as: "agent" as const,
};

/** The agent that wrote the two questions on the retry budget. */
export const AUDITOR = {
  actor: {
    id: "e2e-morning-auditor",
    kind: "session" as const,
    origin: { session_title: "Morning auditor" },
  },
  as: "agent" as const,
};

/** The agent whose write carries an owner: a personal token mints that owner, so the ask records
 *  `author.owner`, which no body may set (`bearerSessionActor`). */
export const RUNNER = {
  actor: {
    id: "e2e-sweep-runner",
    kind: "session" as const,
    origin: { session_title: "Sweep runner" },
  },
  as: "agent" as const,
};

/** The person whose own token writes the runner's question, and the name it is minted under. */
export const RUNNER_OWNER = "bob";
export const RUNNER_TOKEN_NAME = "search-seed";

/** A session id no ask names, for the agent filter's own empty state. */
export const SILENT_SESSION = "e2e-silent-session";

export const SEARCH_LEDGER = { key: "LEDGER", name: "Ledger service" } as const;

/** MIRROR names dave, a person no row of the search file reads a list for: the issue the shared
 *  token makes and the project document's question both fall to him. */
export const SEARCH_MIRROR = { key: "MIRROR", name: "Mirror service" } as const;
export const SEARCH_MIRROR_OWNER = "dave";

/** `LEDGER-1`, Alice's at P0: the only issue whose title holds `clock` and `drift`. */
export const SEARCH_CLOCK = {
  priority: 0,
  question: "Which source of truth does the ledger read at startup?",
  title: "Clock drift",
} as const;

/** `LEDGER-2`, Alice's at P1, with three questions: two of the auditor's, then the planner's. */
export const SEARCH_RETRY = {
  budget: "Does the budget reset after a successful write?",
  priority: 1,
  retry: "How many attempts before the lease is dropped?",
  title: "Retry budget",
  wake: "Should a refused attempt page the operator when the drift widens?",
} as const;

/** `MIRROR-1`, Bob's own at P2, with two of the planner's questions. Alice's reply to the first
 *  hands the turn to its agent (`askReplyTurn`), which is the one row `?section=needs-you`
 *  drops. */
export const SEARCH_REPLAY = {
  owner: "bob",
  priority: 2,
  replay: "Does a cold start need a second pass?",
  reply: "Cold start from which snapshot?",
  title: "Replay window",
  window: "Which window does the mirror replay first?",
} as const;

/** `MIRROR-2` at P3, which the shared token makes: it holds nobody and names nobody, so the issue
 *  falls to MIRROR's own default assignee, dave. Its question is the runner's. */
export const SEARCH_LEASE = {
  priority: 3,
  question: "Who holds the lease during a cold handover?",
  title: "Lease handover",
} as const;

/** The project document with no issue, whose question is found by the document's name. */
export const SEARCH_RUNBOOK = {
  content: "# Mirror runbook\n\nThe evening sweep replays what the ledger wrote.\n",
  name: "Mirror runbook",
  question: "Who signs off the evening checklist?",
} as const;

/** The pending credential request the fake broker lists for Alice throughout, as of
 *  `requestedAt`, so the empty state the typed text replaces is the silent one a pending request
 *  leaves behind. */
export function searchCredentialRequest(requestedAt: string) {
  return {
    approve_url: "https://secrets.internal.example/approve/search",
    approver: "alice",
    dispatch_scopes: null,
    identifiers: ["LEDGER_API_KEY"],
    kind: "agent_secret" as const,
    reason: "",
    record_id: "record-search-alice",
    requested_at: requestedAt,
    session: { enrollment: null, request: null },
  };
}

/** The ids the search rows read. */
export interface Seed {
  /** `LEDGER-2`, third question: "Does the budget reset after a successful write?" */
  budgetAskId: string;
  /** `LEDGER-1`, the only row whose title holds `clock` and `drift`. */
  clockAskId: string;
  /** `MIRROR-2`, the question on the issue dave holds, by the agent whose owner is bob. */
  leaseAskId: string;
  /** How many rows the Inbox lists at the cleared assignee filter. */
  listed: number;
  /** `MIRROR-1`, the one row waiting on its agent. */
  replayAskId: string;
  /** `LEDGER-2`, first question: the only row holding both `ledger` and `lease`. */
  retryAskId: string;
  /** The question on the project document `Mirror runbook`, which has no issue. */
  runbookAskId: string;
  /** `LEDGER-2`, second question. */
  wakeAskId: string;
  /** `MIRROR-1`, second question. */
  windowAskId: string;
}
