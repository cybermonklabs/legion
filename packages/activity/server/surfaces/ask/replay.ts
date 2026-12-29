import type { Database } from "bun:sqlite";
import { createHash, type Hash } from "node:crypto";
import {
  type IssueTimelineReplayProof,
  issueTimelineMarkerTable,
  issueTimelineReplayVisibility,
} from "../../model/issue-timeline";
import type { IssueEventsProof } from "./read";

type IssueEvent = {
  issue_key: string;
  id: string;
  at: string;
  kind: string;
  label: string;
  href: string | null;
  host: string | null;
  session_id: string | null;
};

function hashEvent(hash: Hash, event: IssueEvent) {
  const { issue_key, id, at, kind, label, href, host, session_id } = event;
  hash.update(JSON.stringify([issue_key, id, at, kind, label, href, host, session_id]));
}

/** Record only the identities and digest of the complete copied relation. */
export function captureIssueEvents(
  memory: Database
): Pick<IssueTimelineReplayProof, "issueKeys" | "events"> {
  const hash = createHash("sha256");
  const keys: [issueKey: string, id: string][] = [];
  const issueKeys = new Set<string>();
  for (const event of memory.query<IssueEvent, []>("SELECT * FROM issue_events").iterate()) {
    keys.push([event.issue_key, event.id]);
    issueKeys.add(event.issue_key);
    hashEvent(hash, event);
  }
  return { issueKeys: [...issueKeys], events: { keys, digest: hash.digest("hex") } };
}

function heldOrigin(db: Database, keys: NonNullable<IssueTimelineReplayProof["events"]>["keys"]) {
  const hasHold = db.query<{ held: number }, [string, string]>(
    `SELECT 1 AS held FROM issue_timeline_marker_projects p
     JOIN issue_timeline_project_holds h USING (project)
     WHERE p.issue_key = ? AND p.id = ? AND h.active = 1 LIMIT 1`
  );
  return keys.some(([issueKey, id]) => hasHold.get(issueKey, id) !== null);
}

function confirmsIssueEvents(
  db: Database,
  events: NonNullable<IssueTimelineReplayProof["events"]>
) {
  const select = db.query<IssueEvent, [string, string]>(
    `SELECT issue_key, id, strftime('%Y-%m-%dT%H:%M:%fZ', at / 1000.0, 'unixepoch') AS at,
       kind, label, href, host, session_id
     FROM ${issueTimelineMarkerTable(db)} WHERE issue_key = ? AND id = ?`
  );
  const hash = createHash("sha256");
  // Follow the saved identity list so extra visible events never enter the digest.
  for (const [issueKey, id] of events.keys) {
    const event = select.get(issueKey, id);
    if (!event) return false;
    hashEvent(hash, event);
  }
  return hash.digest("hex") === events.digest;
}

type ReplayState = "held" | "confirmed" | "unverified";

/** Confirm the current holds, witnesses and original event payloads in one read-only snapshot. */
export function checkReplayEvidence(db: Database, saved: IssueEventsProof) {
  return db.transaction(() => {
    const visibility = issueTimelineReplayVisibility(db, saved.projects, saved);
    const { generation, revision } = visibility;
    let state: ReplayState = "unverified";
    if (
      visibility.held ||
      (visibility.possibleOriginHold && saved.events && heldOrigin(db, saved.events.keys))
    )
      state = "held";
    else if (
      !visibility.needsRevalidation ||
      (visibility.witnessesMatch && saved.events && confirmsIssueEvents(db, saved.events))
    )
      state = "confirmed";
    return { generation, revision, state };
  })();
}
