import { expect, spyOn, test } from "bun:test";
import { readFileSync } from "node:fs";
import { fileURLToPath } from "node:url";

import type { InboxRow, SessionAskCount } from "@legion/contracts";
import type { CredentialPendingRow } from "@legion/contracts/dispatch-api-v2";
import { sessionIssueKeys } from "../agents/agent-search";
import { tallyBySession } from "../agents/ask-tally";
import { oldestWaitingOf, waitingCountOf } from "../credentials/pending-fixture";
import { needsYou, waitingOnYou } from "./BlockedOnYou";
import { askProject } from "./list-row";
import { inboxNumber } from "./useInboxCount";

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

function sessionEntry(entry: SessionAskCount): SessionAskCount {
  return { ...entry, issue_keys: [...(entry.issue_keys ?? [])].sort() };
}

function bySessionId(left: SessionAskCount, right: SessionAskCount): number {
  return left.session_id < right.session_id ? -1 : left.session_id > right.session_id ? 1 : 0;
}

for (const row of INBOX_COUNT_CASES) {
  test(`the browser-side statement of each rule gives the table's answers: ${row.name}`, () => {
    const now = spyOn(Date, "now").mockReturnValue(Date.parse(row.now));
    try {
      const asks =
        row.project === undefined
          ? row.asks
          : row.asks.filter((ask) => askProject(ask) === row.project);

      const waiting = waitingCountOf(row.credential_requests);
      const oldest = oldestWaitingOf(row.credential_requests) ?? undefined;
      const requests = { count: waiting, oldest };
      expect(waitingOnYou(asks, row.viewer).length).toBe(row.waiting_count);
      expect(needsYou(asks, requests, row.viewer).count + row.unread).toBe(row.sidebar);
      expect(inboxNumber(row.waiting_count + row.unread, waiting)).toBe(row.sidebar);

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
