import { createHash } from "node:crypto";
import { z } from "zod";
import { issueKeySchema } from "../../../../shared/contract";
import type { ReadModel } from "../../../model";
import { iso } from "../../../selection";
import type { StoreReader } from "../../../sources/store";
import { type DiscoveryCandidate, type DiscoveryScan, discoveryCandidateSchema } from "./contract";
import { costInputQuery, discoveryQueries } from "./queries";
import { openCandidateWriter, saveScan } from "./storage";

const dayMs = 86_400_000;
const secondsPerCheck = 15;
const resultLimit = 60;
const costInputLimit = 240;
const fifteenMinutes = 900_000;
const uint = z
  .union([z.number(), z.string().regex(/^\d+$/)])
  .transform(Number)
  .pipe(z.number().int().nonnegative());
const id = z.string().regex(/^[1-9]\d*$/);
const repo = z.string().regex(/^[\w.-]+\/[\w.-]+$/);
const pair = { host: z.string().min(1), sessionId: z.string().min(1) };
const keys = z.array(issueKeySchema);
const evidenceSources = {
  "unlinked-session": [
    "transcripts.sessions_latest",
    "transcripts.loads",
    "events.issue_sessions",
    "read model memberships",
  ],
  "answered-wait": ["events.dispatch_events_public", "events.person_waits_public (current view)"],
  "review-receipts": ["events.github_deliveries_public", "events.issue_pull_requests_public"],
  "estimated-cost": ["transcripts.usage", "transcripts.loads", "events.issue_sessions"],
  "check-gap": ["events.ci_runs_public", "events.issue_pull_requests_public"],
  "message-flood": [
    "transcripts.messages (Envoy messages recorded as user turns)",
    "transcripts.loads",
  ],
} satisfies Record<DiscoveryCandidate["check"], string[]>;

type SourceCandidate = Omit<DiscoveryCandidate, "id" | "check" | "occurredAt" | "subject"> & {
  key: (string | number)[];
  subject: (string | number)[];
  at: number;
};
type Check = { check: DiscoveryCandidate["check"]; decode: (raw: unknown) => SourceCandidate };

function checks(dispatch: URL, from: number): Check[] {
  const sessionLink = ({ host, sessionId }: { host: string; sessionId: string }) => ({
    label: `Session ${sessionId} on ${host}`,
    href: new URL(`/agents/${encodeURIComponent(sessionId)}/live`, dispatch).href,
  });
  return [
    {
      check: "unlinked-session",
      decode(raw: unknown) {
        const row = z.object({ ...pair, at: uint, elapsedMs: uint }).parse(raw);
        const elapsedSeconds = row.elapsedMs / 1000;
        return {
          key: [row.host, row.sessionId],
          subject: [row.host, row.sessionId],
          at: row.at,
          host: row.host,
          sessionId: row.sessionId,
          issueKeys: [],
          elapsedSeconds,
          evidenceClass: "transcript-span",
          text: `The transcript spans ${elapsedSeconds} seconds. The checked records show no issue link.`,
          evidence: [sessionLink(row)],
          nextCheck:
            "Read the session start and parent chain. Check for an issue link before treating the span as unassigned.",
        };
      },
    },
    {
      check: "answered-wait",
      decode(raw: unknown) {
        const row = z
          .object({ issue: issueKeySchema, ask: z.uuid(), at: uint, elapsedMs: uint })
          .parse(raw);
        return {
          key: [row.issue, row.ask, row.at],
          subject: [row.issue, row.ask],
          at: row.at,
          host: null,
          sessionId: null,
          issueKeys: [row.issue],
          elapsedSeconds: row.elapsedMs / 1000,
          evidenceClass: "dispatch-wait-view",
          text: `${row.issue}: Dispatch recorded an answer. The current wait view still lists the ask as open.`,
          evidence: [
            {
              label: "Dispatch ask and answer",
              href: new URL(`/issues/${row.issue}/asks/${row.ask}`, dispatch).href,
            },
          ],
          nextCheck:
            "Read the answer and the latest work record. Check whether the answer released the wait.",
        };
      },
    },
    {
      check: "review-receipts",
      decode(raw: unknown) {
        const row = z
          .object({
            repo,
            number: uint,
            reviews: uint,
            first: id,
            last: id,
            at: uint,
            issueKeys: keys,
          })
          .parse(raw);
        const pr = `https://github.com/${row.repo}/pull/${row.number}`;
        return {
          key: [row.repo, row.number, row.last],
          subject: [row.repo, row.number],
          at: row.at,
          host: null,
          sessionId: null,
          issueKeys: row.issueKeys,
          elapsedSeconds: null,
          evidenceClass: "review-submissions",
          text: `GitHub recorded ${row.reviews} review submissions on ${row.repo} #${row.number} in this scan.`,
          evidence: [
            { label: "First review submission", href: `${pr}#pullrequestreview-${row.first}` },
            { label: "Last review submission", href: `${pr}#pullrequestreview-${row.last}` },
          ],
          nextCheck:
            "Read the submissions and revision history. Identify requests for changes separately from comments.",
        };
      },
    },
    {
      check: "estimated-cost",
      decode(raw: unknown) {
        const row = z
          .object({
            ...pair,
            previous: z.number(),
            estimate: z.number(),
            at: uint,
            hour: uint,
            unpriced: uint,
            issueKeys: keys,
          })
          .parse(raw);
        return {
          key: [row.host, row.sessionId, row.hour],
          subject: [row.host, row.sessionId],
          at: row.at,
          host: row.host,
          sessionId: row.sessionId,
          issueKeys: row.issueKeys,
          elapsedSeconds: null,
          evidenceClass: "cost-estimate",
          text: `Priced responses rose from $${row.previous.toFixed(2)} to $${row.estimate.toFixed(2)} across two UTC hours. Unpriced responses: ${row.unpriced}.`,
          evidence: [sessionLink(row)],
          nextCheck:
            "Compare the two hours of session activity. Check the response count and which responses have prices.",
        };
      },
    },
    {
      check: "check-gap",
      decode(raw: unknown) {
        const row = z
          .object({ repo, runId: id, attempt: uint, at: uint, previousEnd: uint, issueKeys: keys })
          .parse(raw);
        const elapsedSeconds = (row.at - row.previousEnd) / 1000;
        const run = `https://github.com/${row.repo}/actions/runs/${row.runId}/attempts`;
        return {
          key: [row.repo, row.runId, row.attempt],
          subject: [row.repo, row.runId],
          at: row.at,
          host: null,
          sessionId: null,
          issueKeys: row.issueKeys,
          elapsedSeconds,
          evidenceClass: "workflow-attempts",
          text: `${row.repo}: GitHub recorded ${elapsedSeconds} seconds between attempts ${row.attempt - 1} and ${row.attempt} on the same revision.`,
          evidence: [
            { label: "Earlier workflow attempt", href: `${run}/${row.attempt - 1}` },
            { label: "Later workflow attempt", href: `${run}/${row.attempt}` },
          ],
          nextCheck:
            "Read both attempts. Check what triggered the second attempt and whether the gap delayed work.",
        };
      },
    },
    {
      check: "message-flood",
      decode(raw: unknown) {
        const row = z
          .object({
            ...pair,
            sender: z.uuid(),
            at: uint,
            messages: uint,
            recipients: uint,
            hosts: uint,
            first: uint,
            last: uint,
            issueKeys: keys,
          })
          .parse(raw);
        return {
          key: [row.sender, row.at],
          subject: [row.sender],
          at: row.at < from && row.at > from - fifteenMinutes ? from : row.at,
          host: null,
          sessionId: null,
          issueKeys: row.issueKeys,
          elapsedSeconds: (row.last - row.first) / 1000,
          evidenceClass: "agent-messages",
          text: `Session ${row.sender} sent ${row.messages} Envoy messages to ${row.recipients} agent sessions on ${row.hosts} hosts in 15 minutes.`,
          evidence: [
            {
              label: `Sending session ${row.sender}`,
              href: new URL(`/agents/${encodeURIComponent(row.sender)}/live`, dispatch).href,
            },
            { ...sessionLink(row), label: `First receiving session, on ${row.host}` },
          ],
          nextCheck:
            "Read the sending session at that time. Find what sent the messages, and check whether the agents stopped work to read them.",
        };
      },
    },
  ];
}

/**
 * Runs every Discovery check against the store for the last day of the current read model
 * generation, and saves the scan with the leads of each check that finished.
 * A check that fails saves none of its rows, and its receipt records the error.
 * The store query already drops spans with a live issue link. The read model can hold a tie the
 * store lacks, so the scan then drops each unlinked span that the memberships of the generation
 * current at that time tie to an issue, and records that generation in the check's receipt.
 */
export async function runDiscovery({
  model,
  dbPath,
  store,
  dispatchOrigin,
}: {
  model: ReadModel;
  dbPath: string;
  store: StoreReader;
  dispatchOrigin: string;
}): Promise<DiscoveryScan> {
  const generation = model.current();
  if (!generation) throw new Error("No Activity generation is available to scan.");
  const { to, observedAt } = generation;
  const from = Math.max(generation.from, to - dayMs);
  const dispatch = new URL(dispatchOrigin);
  if (!/^https?:$/.test(dispatch.protocol)) throw new Error("Use an HTTP or HTTPS Dispatch URL.");
  const candidates: DiscoveryCandidate[] = [];
  const receipts: DiscoveryScan["checks"] = [];
  for (const { check, decode } of checks(dispatch, from)) {
    const found: DiscoveryCandidate[] = [];
    let error: string | null = null;
    let capped = false;
    try {
      const signal = AbortSignal.timeout((secondsPerCheck + 3) * 1000);
      const cut = { from, to, observedAt };
      let input: { hosts: string[]; sessions: string[] } | undefined;
      if (check === "estimated-cost") {
        input = { hosts: [], sessions: [] };
        const pairSchema = z.object(pair);
        for await (const row of store(
          costInputQuery,
          { ...cut, limit: costInputLimit + 1 },
          (raw) => pairSchema.parse(raw),
          signal,
          secondsPerCheck
        )) {
          if (input.hosts.length === costInputLimit) {
            capped = true;
            break;
          }
          input.hosts.push(row.host);
          input.sessions.push(row.sessionId);
        }
      }
      const rows =
        input?.hosts.length === 0
          ? []
          : store(
              discoveryQueries[check],
              { ...cut, limit: resultLimit + 1, ...input },
              decode,
              signal,
              secondsPerCheck
            );
      for await (const { at, key, subject, ...row } of rows) {
        if (found.length === resultLimit) {
          capped = true;
          break;
        }
        if (at < from || at >= to)
          throw new Error("A Discovery record fell outside its scan window.");
        const hash = createHash("sha256")
          .update(JSON.stringify([check, ...key]))
          .digest("hex");
        found.push(
          discoveryCandidateSchema.parse({
            ...row,
            id: `lead-${hash}`,
            check,
            occurredAt: iso(at),
            subject: JSON.stringify(subject),
          })
        );
      }
    } catch (cause) {
      error =
        cause instanceof z.ZodError
          ? `The source returned an invalid ${check} record.`
          : cause instanceof Error && cause.message
            ? cause.message.slice(0, 300)
            : "The source read failed.";
    }
    if (error === null) candidates.push(...found);
    receipts.push({
      check,
      sources: evidenceSources[check],
      finishedAt: new Date().toISOString(),
      hits: error === null ? found.length : null,
      limit: resultLimit,
      inputLimit: check === "estimated-cost" ? costInputLimit : null,
      capped,
      error,
      ...(check === "unlinked-session" ? { membershipGeneration: null } : {}),
    });
  }
  let surviving = candidates;
  const unlinked = receipts.find(({ check }) => check === "unlinked-session");
  const spans = candidates.filter(({ check }) => check === "unlinked-session");
  if (unlinked && spans.length) {
    try {
      const screen = model.db.transaction(() => {
        const current = model.current();
        if (!current)
          throw new Error("No Activity generation is available to screen the unlinked spans.");
        const tied = model.db
          .query<{ id: string }, [string]>(`WITH pairs AS (
          SELECT json_extract(value, '$.id') AS id, json_extract(value, '$.host') AS host,
            json_extract(value, '$.sessionId') AS session
          FROM json_each(?)
        ), linked AS (
          SELECT DISTINCT host, session_id FROM memberships WHERE (host, session_id) IN (SELECT host, session FROM pairs)
        )
        SELECT p.id FROM pairs p JOIN linked l ON l.host = p.host AND l.session_id = p.session`)
          .all(JSON.stringify(spans))
          .map(({ id }) => id);
        return { generation: current.id, tied: new Set(tied) };
      })();
      surviving = candidates.filter(({ id }) => !screen.tied.has(id));
      unlinked.hits = spans.length - screen.tied.size;
      unlinked.membershipGeneration = screen.generation;
    } catch (cause) {
      surviving = candidates.filter(({ check }) => check !== "unlinked-session");
      unlinked.hits = null;
      unlinked.error =
        cause instanceof Error && cause.message
          ? cause.message.slice(0, 300)
          : "Discovery could not verify its saved memberships.";
    }
    unlinked.finishedAt = new Date().toISOString();
  }
  const scan = {
    generation: generation.id,
    from: iso(from),
    to: iso(to),
    observedAt: iso(observedAt),
    finishedAt: new Date().toISOString(),
    checks: receipts,
  };
  using db = openCandidateWriter(dbPath);
  saveScan(db, scan, surviving);
  return scan;
}
