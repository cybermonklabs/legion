import { expect, spyOn, test } from "bun:test";
import { readFileSync } from "node:fs";
import { fileURLToPath } from "node:url";

import type { CredentialPendingRow, InboxRow, SessionAskCount } from "../../api/types";
import { sessionIssueKeys } from "../agents/agent-search";
import { tallyBySession } from "../agents/ask-tally";
import { needsYou, waitingOnYou } from "./BlockedOnYou";
import { askProject } from "./list-row";
import { inboxNumber } from "./useInboxCount";

/** One case of the table the server's count reads and these rules are both held to: `asks`, the
 *  rows `GET /api/v1/inbox` lists to `viewer` with only the fields the rules read, the credential
 *  requests and the unread threads, read at `now` and narrowed to `project` where it names one;
 *  and the answers, the waiting count, the Inbox number (`sidebar`) and each session's entry. */
interface InboxCountCase {
  readonly name: string;
  readonly viewer: string;
  readonly now: string;
  readonly project?: string;
  readonly asks: readonly InboxRow[];
  readonly credential_requests: readonly CredentialPendingRow[];
  readonly unread: number;
  readonly waiting_count: number;
  readonly sidebar: number;
  readonly sessions: readonly SessionAskCount[];
}

/** The one table of those cases, read from where the server's tests read it
 *  (`TestTheInboxCountRulesMatchTheSharedTable` in `api/inbox_counts_test.go`), so the server's
 *  rules and the browser's cannot drift apart: a case either copy answers otherwise fails here or
 *  there. */
const INBOX_COUNT_CASES: readonly InboxCountCase[] = JSON.parse(
  readFileSync(
    fileURLToPath(
      new URL(
        "../../../../../envoy/internal/dispatch/api/testdata/inbox-counts.json",
        import.meta.url
      )
    ),
    "utf8"
  )
);

/** A session's entry with its issue keys sorted, since the comparison takes them as a set. */
function sessionEntry(entry: SessionAskCount): SessionAskCount {
  return { ...entry, issue_keys: [...(entry.issue_keys ?? [])].sort() };
}

function bySessionId(left: SessionAskCount, right: SessionAskCount): number {
  return left.session_id < right.session_id ? -1 : left.session_id > right.session_id ? 1 : 0;
}

test("the table of the count reads' cases is read", () => {
  expect(INBOX_COUNT_CASES.length).toBeGreaterThan(0);
});

for (const row of INBOX_COUNT_CASES) {
  test(`the browser-side statement of each rule gives the table's answers: ${row.name}`, () => {
    const now = spyOn(Date, "now").mockReturnValue(Date.parse(row.now));
    try {
      const asks =
        row.project === undefined
          ? row.asks
          : row.asks.filter((ask) => askProject(ask) === row.project);

      // The asks waiting on the reader: the waiting count's rule.
      expect(waitingOnYou(asks, row.viewer).length).toBe(row.waiting_count);
      // The Inbox page's own number over the Inbox's rows (`needsYou`), and the shell's from the
      // count read (`inboxNumber`).
      expect(needsYou(asks, row.credential_requests, row.viewer).count + row.unread).toBe(
        row.sidebar
      );
      expect(inboxNumber(row.waiting_count, row.credential_requests, row.unread)).toBe(row.sidebar);

      // Each session's entry - the two card numbers and the issue keys - by the browser-side
      // statement of the by-session rule, over every session either side names, so a session one
      // side lists and the other does not fails.
      const waitingOnYouBySession = tallyBySession(waitingOnYou(asks, row.viewer));
      const waitingOnAgentBySession = tallyBySession(asks, (ask) => ask.waiting_on === "agent");
      const issueKeysBySession = sessionIssueKeys(asks);
      const ids = new Set([
        ...row.sessions.map((entry) => entry.session_id),
        ...waitingOnYouBySession.keys(),
        ...waitingOnAgentBySession.keys(),
        ...issueKeysBySession.keys(),
      ]);
      const browser = [...ids].map((id) =>
        sessionEntry({
          issue_keys: [...(issueKeysBySession.get(id) ?? [])],
          session_id: id,
          waiting_on_agent: waitingOnAgentBySession.get(id) ?? 0,
          waiting_on_you: waitingOnYouBySession.get(id) ?? 0,
        })
      );
      expect(browser.sort(bySessionId)).toEqual(row.sessions.map(sessionEntry).sort(bySessionId));
    } finally {
      now.mockRestore();
    }
  });
}
