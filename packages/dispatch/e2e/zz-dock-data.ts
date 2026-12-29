/** PROTOTYPE, not for merge: the invented ledger-move data of the pinned-conversation prototype
 *  (approval reading), written for one login through the browser suite's client (`api.ts`) alone,
 *  so it works against a served preview as well as the suite's own server. `zz-dock-seed.ts` adds
 *  the times and live sessions a test needs; `zz-dock-seed-run.ts` writes it into a preview. */
import {
  ApiError,
  createAsk,
  createComment,
  createIssue,
  createProject,
  editArtifact,
  getInbox,
  getIssue,
  patchIssue,
  requestApproval,
} from "./api";
import { asSession, type DemoSession } from "./zz-card-fixtures";

export const MIRROR: DemoSession = {
  id: "8b3f2c1e-4d5a-4f6b-9c7d-1e2f3a4b5c6d",
  title: "lease-mirror implementer",
};
export const ARCHITECT: DemoSession = {
  id: "c4d5e6f7-a8b9-4c0d-9e1f-2a3b4c5d6e7f",
  title: "ledger-move rollout architect",
};
export const ANALYST: DemoSession = {
  id: "2a9e7d6c-5b4a-4c3d-8e2f-1a0b9c8d7e6f",
  title: "refused-lease audit analyst",
};

/** A reply: by the reader (the login the items are for) or by the item's agent. */
type Line = { by: "reader" | "agent"; body: string; minutes: number };

const SHARD_GROUPS = Array.from({ length: 32 }, (_, index) => {
  const first = index * 8;
  const start = 14 * 60 + index * 3;
  const time = (minutes: number) =>
    `${String(Math.floor(minutes / 60)).padStart(2, "0")}:${String(minutes % 60).padStart(2, "0")}`;
  const leases = 38_000 + ((index * 7919) % 21_000);
  return `| ${index + 1} | ${first}–${first + 7} | ${time(start)} | ${leases.toLocaleString("en-US")} | ${index % 5 === 3 ? "split queue checked by hand" : "none"} |`;
}).join("\n");

const RUNBOOK = [
  "Post the start of the window in the move channel and on the status page, with the expected end time.",
  "Check that the mirror's replay lag on `ldg-a` has stayed under 5 seconds for the last 30 minutes.",
  "Check that the split queue is empty and that no shard is mid-split; stop if one is.",
  "Freeze lease-length changes in the config repository for the length of the window.",
  "Take a snapshot of the mirror on `ldg-a` and record its sequence number in the move log.",
  "Start the mirror on `ldg-b` in replay-only mode, pointed at the snapshot from step 5.",
  "Wait until the replay on `ldg-b` has caught up to within 5 seconds of `ldg-a`.",
  "Compare the lease counts of both mirrors for 10 random shards; they must match exactly.",
  "Switch the mirror's read traffic to `ldg-b` with the traffic flag, one shard group at a time.",
  "Watch the refusal rate and the replay lag for 5 minutes after each shard group.",
  "When every group reads from `ldg-b`, switch write traffic with the second flag.",
  "Keep the mirror on `ldg-a` running read-only for 24 hours, as the way back.",
  "Record the end of the window, the lag at the end and any refusals in the move log.",
  "Hand over to the ledger on-call engineer for Tuesday's move, with the log link.",
];

const METRICS = [
  ["Replay lag", "seconds the mirror is behind the ledger", "under 5 s", "over 30 s for 2 minutes"],
  [
    "Refusal rate",
    "refused lease requests as a share of all",
    "under 2 %",
    "over 5 % for 5 minutes",
  ],
  ["Hand-backs", "leases handed back at once per minute", "under 400", "over 2,000"],
  ["Grant latency p99", "time to grant a lease", "under 120 ms", "over 400 ms for 5 minutes"],
  ["Connection count", "open ledger connections from the mirror", "under 1,800", "over 2,400"],
  ["Snapshot age", "minutes since the last mirror snapshot", "under 360", "over 420"],
  ["Stale leases", "leases held past their renewal", "0", "any for 2 minutes"],
  ["Split queue", "shard splits waiting", "0", "any during the window"],
  ["Error budget", "share of the month's budget left", "over 60 %", "under 40 %"],
  ["Mirror restarts", "restarts of the mirror process", "0", "any during the window"],
  ["Shard group duration", "minutes to move one shard group", "under 8", "over 15"],
  ["Way-back drill age", "days since the last staging drill", "under 7", "over 7"],
]
  .map((row) => `| ${row.join(" | ")} |`)
  .join("\n");

const RISKS = [
  ["The replay falls more than 1 hour behind", "Low", "Hold the ledger's move one more day"],
  ["A shard group fails its move", "Medium", "Move that group back alone; the others stay"],
  [
    "The mirror holds a stale lease after the way back",
    "Low",
    "The mirror drops every lease it holds when it reconnects",
  ],
  [
    "The new cluster's disks are slower than measured",
    "Low",
    "Stop after the first shard group and compare grant latency",
  ],
  [
    "A config change lands during the window",
    "Medium",
    "Freeze lease-length changes for the window (runbook step 4)",
  ],
  [
    "The traffic flag flips every group at once",
    "Low",
    "The flag takes one group per change; review the change before the window",
  ],
  [
    "Hand-backs overload the next cycle",
    "Low",
    "Cap hand-backs at 2,000 a minute; above it the mirror retries as today",
  ],
  [
    "The status page is not updated",
    "Medium",
    "Step 1 of the runbook; the on-call engineer checks it",
  ],
  ["Monitoring misses a lag spike", "Low", "Two alerts on replay lag, from two sources"],
  [
    "The old cluster is turned off too early",
    "Low",
    "Wednesday's step is read-only, and nothing is deleted for 14 days",
  ],
]
  .map((row) => `| ${row.join(" | ")} |`)
  .join("\n");

const TESTS = [
  "Replay of a full day of production leases on staging, compared lease by lease with the ledger.",
  "A move of one shard group on staging while a load generator sends production's request rate.",
  "The way back on staging, timed from the decision to the first lease granted on `ldg-a`.",
  "A cold start of the mirror on `ldg-b` from the last snapshot, timed.",
  "A refused lease during a moving shard, to check that the mirror hands it back at once.",
  "A refused lease on a shard that is not moving, to check that the mirror still retries.",
  "Hand-backs above the cap of 2,000 a minute, to check that the mirror falls back to retries.",
  "A mirror restart in the middle of a shard group's move.",
  "A ledger restart in the middle of a shard group's move.",
  "A network partition between the mirror and the ledger for 30 seconds.",
  "Two shard groups moved by mistake in one flag change, and moved back.",
  "Monitoring alerts fired by hand, to check that each reaches the on-call engineer.",
]
  .map((line, index) => `${index + 1}. ${line}`)
  .join("\n");

export const LONG_SPEC = `# Ledger cluster move: mirror first, ledger one day later

## 1. Summary

The ledger and the lease mirror move from the old cluster (\`ldg-a\`) to the new one (\`ldg-b\`) one day apart. The mirror moves first and replays against the old ledger until the ledger follows. While the ledger moves, the mirror hands a refused lease back at once instead of retrying it.

This plan covers the three days of the move, the checks before each step, the way back if a step fails, and what we watch while it runs. It does not cover the audit log store, which moves in January.

## 2. Background

The old cluster runs on hardware that leaves support at the end of the quarter. The new cluster has been in service for three weeks with a copy of production traffic and has met every latency target in that time.

The mirror keeps a copy of every lease the ledger grants, so that services can read a lease without asking the ledger. It replays the ledger's grant log and serves reads from memory. A mirror that falls behind serves stale leases; a mirror that is ahead cannot exist.

The ledger grants and renews leases. A lease lasts 60 seconds and is renewed by its holder every 20 seconds. While a shard moves, the ledger refuses new grants on it, because the shard's new holder keeps the lease until the move is over.

## 3. Goals

- Move both services with less than 20 minutes of reduced service each.
- Keep every lease the mirror serves within 5 seconds of the ledger during the move.
- Be able to go back to the old cluster at any step, in under 30 minutes.
- Leave the old cluster read-only for 14 days, so that nothing is lost if we find a problem late.

## 4. Non-goals

- Changing the lease length of 60 seconds or the renewal interval of 20 seconds.
- Changing how services ask for leases.
- Moving the audit log store.
- Changing the alerting thresholds after the move.

## 5. Schedule

| Day | Service | Window (UTC) | Expected downtime | Owner |
| --- | --- | --- | --- | --- |
| Monday | Lease mirror | 14:00–15:00 | about 20 minutes | rollout architect |
| Tuesday | Ledger | 14:00–16:00 | about 20 minutes per shard group | ledger on-call |
| Wednesday | Old cluster | 10:00–11:00 | none, read-only | rollout architect |

Each window starts only if the checks in section 10 pass at its start. If a window cannot start, the move waits one day and the rest of the schedule moves with it.

## 6. Requirements

1. **Mirror first.** The mirror moves on Monday and replays from the old ledger until the ledger has moved.
2. **One day apart.** The ledger moves on Tuesday, at least 24 hours after the mirror, so a replay that falls behind has a day to catch up.
3. **Hand-back.** While the ledger moves, the mirror hands a refused lease back at once and asks for it again on its next cycle, 20 seconds later.
4. **Way back.** If the ledger's move fails, the mirror moves back to the old cluster before the ledger's move is tried again.
5. **One group at a time.** The ledger moves one shard group at a time, and the next group starts only when the last one is stable for 5 minutes.
6. **Nothing deleted.** No data on the old cluster is deleted for 14 days after the move.

## 7. The mirror's move

The mirror starts on \`ldg-b\` from a snapshot taken on \`ldg-a\` at the start of the window. It replays the ledger's grant log from the snapshot's sequence number until it is within 5 seconds of the ledger, then takes over reads one shard group at a time.

${RUNBOOK.map((step, index) => `${index + 1}. ${step}`).join("\n")}

The mirror on \`ldg-a\` keeps running read-only for 24 hours. If the mirror on \`ldg-b\` fails in that time, the traffic flag sends reads back to \`ldg-a\` in one change, and the move is tried again the next day.

## 8. The ledger's move

The ledger moves on Tuesday in 32 shard groups of 8 shards each, in the order below. Each group takes about 3 minutes to move and 5 minutes to settle.

| Group | Shards | Start (UTC) | Leases | Notes |
| --- | --- | --- | --- | --- |
${SHARD_GROUPS}

While a group moves, the ledger refuses new grants on its shards. The mirror hands those refusals back at once (requirement 3), so that no ledger connection is held open for a lease that cannot be granted until the group has moved.

## 9. Restarts during the move

A restart of the mirror or the ledger during a shard group's move is the case most likely to go wrong, because each side keeps state about the other that a restart drops.

**A mirror restart.** The mirror loses the leases it holds in memory. On start, it loads the last snapshot and replays from there. If the snapshot is older than the start of the window, the mirror replays from the window's snapshot instead, which is at most 60 minutes old. While it replays, it serves no reads; services fall back to asking the ledger, which adds about 40 ms to each read.

**A ledger restart.** The ledger loses the list of groups that are moving. On start, it reads the list from the move log, which the move tool writes before each group starts. A group that was moving when the ledger stopped is moved again from the start.

**Both at once.** If both restart within one minute, the move stops. The on-call engineer checks the move log and the lease counts by hand before the next group starts. We have not seen this on staging, and we do not expect it, but the check is cheap.

**Hand-backs after a restart.** A mirror that has just restarted does not know which shards are moving. Until it has read the move log, it retries refused leases as it does today. This costs at most one cycle of retries, about 20 seconds.

## 10. Checks before each step

- The mirror's replay lag is under 5 seconds for 30 minutes.
- The ledger's refusal rate is under 2% of lease requests for the last hour.
- No shard is mid-split, and the split queue is empty.
- The way-back runbook ran on staging in the last 7 days.
- The on-call engineer for the day has read this plan and the move log.
- The status page has the window on it.

## 11. Way back

If the ledger's move fails, the on-call engineer:

1. Stops new lease grants on \`ldg-b\`.
2. Points the mirror back at \`ldg-a\` and waits for its replay to catch up, about 25 minutes from the last snapshot.
3. Reopens lease grants on \`ldg-a\` and records the failure in the move's log.
4. Moves any shard group that moved to \`ldg-b\` back to \`ldg-a\`, one group at a time.
5. Posts the outcome in the move channel and on the status page.

The way back was timed on staging last Thursday at 23 minutes from the last snapshot, with production's lease count.

## 12. Monitoring

| Metric | What it measures | Normal | Alert |
| --- | --- | --- | --- |
${METRICS}

Every alert during a window pages the on-call engineer and posts in the move channel. Two alerts on replay lag come from two sources, the mirror itself and the ledger's view of the mirror, so that one broken exporter cannot hide a lag spike.

## 13. Risks

| Risk | Likelihood | What we do |
| --- | --- | --- |
${RISKS}

## 14. Tests before the move

${TESTS}

Each test ran on staging in the two weeks before this plan. The results are in the move log, one entry per test, with the time it took and the numbers it checked.

## 15. After the move

On Wednesday the old cluster becomes read-only. For 14 days it keeps every lease and every log entry, and the mirror on \`ldg-a\` can be started again from its last snapshot in about 25 minutes. On day 15 the old cluster's data is archived to cold storage, and the hardware is returned.

We will review the move in the week after it, with the move log, the alerts that fired and the time each step took against this plan.

## 16. Out of scope

- Moving the audit log store, which moves with the analytics cluster in January.
- Changing the lease length of 60 seconds.
- Changing the alerting thresholds after the move.
`;

const APPROVAL_TALK: readonly Line[] = [
  {
    body: "Step 2 of the way back says about 25 minutes. Is that measured, or a guess from the staging plan?",
    by: "reader",
    minutes: 130,
  },
  {
    body: "Measured on staging last Thursday: 23 minutes from the last snapshot, with production's lease count. I will run it again on Sunday, before the mirror moves, and post the number here.",
    by: "agent",
    minutes: 95,
  },
];

const HANDBACK_SPEC = `# Lease hand-back during the cluster move

## Summary

While the ledger moves a shard group, the mirror hands a refused lease back at once and asks for it again on its next cycle, 20 seconds later, instead of retrying it for up to 60 seconds.

## Why

Last week the mirror retried 412 refused leases. Only 9 went through on a retry, all within 30 seconds, and each retry held a ledger connection for up to 5 seconds.

## The change

1. The mirror reads the list of moving shards from the move log every 10 seconds.
2. A refusal on a moving shard is handed back at once.
3. A refusal on any other shard is retried as today.
4. Hand-backs are capped at 2,000 a minute; above the cap, the mirror retries as today.

## Tests

- A refused lease on a moving shard is handed back within one cycle.
- A refused lease on a shard that is not moving is retried.
- Above the cap, the mirror retries.
`;

const COLD_START_SPEC = `# Cold start of the lease mirror on the new cluster

## Summary

When the mirror starts on \`ldg-b\` with no leases of its own, it rebuilds them from the ledger before it takes any new ones. This document decides how it rebuilds them.

## Measurements

| Method | Time on today's ledger | Leases replayed |
| --- | --- | --- |
| Full replay | about 40 minutes | 3.1 million |
| Snapshot plus tail | about 4 minutes | at most 6 hours of leases |

## What each method needs

A full replay needs only the ledger's grant log, which the ledger keeps for 30 days. It replays every lease ever granted that is still live, in order, and ends with the same leases the ledger holds.

A snapshot plus tail needs the mirror's last snapshot, which the mirror writes every 6 hours to the shared store, and the grant log from the snapshot's sequence number on. It ends with the same leases as a full replay, if the snapshot is sound.

## How we know a snapshot is sound

Each snapshot carries a checksum of its leases and the sequence number it was taken at. The mirror checks the checksum before it loads the snapshot, and refuses a snapshot whose checksum does not match. A refused snapshot falls back to a full replay.
`;
const BLOCK_ID = "cold-start";
const BLOCK_MARKDOWN = `:::ask{#${BLOCK_ID} urgency="med" multiple="false" state="open"}
Should a cold start of the mirror on the new cluster replay the whole ledger, or load the last snapshot and replay only what came after it? The mirror writes a snapshot every 6 hours, so a snapshot leaves at most 6 hours of leases to replay. **Recommended: from the snapshot.** It holds every lease a full replay would rebuild, and the mirror is back 36 minutes sooner.

- Full replay: The mirror replays every lease from the ledger's start, about 40 minutes.
- From the snapshot: The mirror loads the last snapshot and replays what came after it, about 4 minutes.
:::
`;
const DECISION_TALK: readonly Line[] = [
  {
    body: "What happens if the last snapshot is damaged? Does the mirror notice, or does it start with wrong leases?",
    by: "reader",
    minutes: 240,
  },
  {
    body: "It notices. Each snapshot carries a checksum, and the mirror refuses a snapshot whose checksum does not match. A refused snapshot falls back to a full replay, so the worst case is the 40 minutes of today.",
    by: "agent",
    minutes: 210,
  },
  {
    body: "Good. And how old can the snapshot be when the mirror starts?",
    by: "reader",
    minutes: 180,
  },
];

const QUESTION =
  "When the ledger refuses a lease while it moves to the new cluster, should the mirror keep retrying that lease for up to 60 seconds, hand it back at once and ask again on its next cycle, or hand it back only until the move is over?";
const QUESTION_OPTIONS = [
  {
    description: "The mirror retries a refused lease for up to 60 seconds, as it does today.",
    label: "Keep retrying",
  },
  {
    description:
      "The mirror hands a refused lease back and asks for it again on its next cycle, 20 seconds later.",
    label: "Hand back at once",
  },
  {
    description: "The mirror hands leases back while the ledger moves, then goes back to retrying.",
    label: "Hand back during the move",
  },
];
const QUESTION_TALK: readonly Line[] = [
  {
    by: "agent",
    minutes: 300,
    body: "I counted last week's refusals: 412 refused leases, and 9 went through on a retry, all within 30 seconds.",
  },
  { by: "reader", minutes: 290, body: "How long did each retry hold a ledger connection?" },
  {
    by: "agent",
    minutes: 280,
    body: "Up to 5 seconds each. Over the week that is about 3.5 hours of connection time for 9 leases.",
  },
  {
    by: "reader",
    minutes: 260,
    body: "And the 9 that went through: would they also go through on the next cycle?",
  },
  {
    by: "agent",
    minutes: 250,
    body: "Yes. The next cycle is 20 seconds later, and all 9 were granted within 30 seconds of the first refusal.",
  },
  { by: "reader", minutes: 200, body: "Is last week typical, or was it a quiet week?" },
  {
    by: "agent",
    minutes: 190,
    body: "Typical. The four weeks before it had between 380 and 450 refusals each, with 6 to 12 going through on a retry.",
  },
  {
    by: "reader",
    minutes: 150,
    body: "What does a hand-back cost the service that asked for the lease?",
  },
  {
    by: "agent",
    minutes: 140,
    body: "One cycle of waiting, 20 seconds, for the 9 leases that a retry would have won. For the other 403 it costs nothing, because a retry would have failed anyway.",
  },
  {
    by: "agent",
    minutes: 35,
    body: "I ran the same count over the weekend's refusals: 288 refused, 6 went through on a retry, all within 25 seconds. The pattern holds outside the move window too.",
  },
  { by: "reader", minutes: 28, body: "Were any of the 9 on shards that were moving at the time?" },
  { by: "agent", minutes: 22, body: "Let me check the move log for those times." },
  {
    by: "reader",
    minutes: 20,
    body: "If a moving shard's lease comes back sooner on a retry, I would keep retrying for those shards only.",
  },
  {
    by: "agent",
    minutes: 8,
    body: "None of them. All 31 refusals on moving shards failed every retry, because the new holder kept the lease until its shard finished moving, about 90 seconds each. On a moving shard a retry only holds a connection open for nothing.",
  },
];

const THREAD_HEAD =
  "The audit's table counts 412 refusals for last week, but the ledger's own dashboard says 431. Which one is right?";
const THREAD_TALK: readonly Line[] = [
  {
    by: "agent",
    minutes: 400,
    body: "Both, for different windows. The audit counts Monday 00:00 to Sunday 24:00 UTC; the dashboard's week ends at the moment you load it.",
  },
  { by: "reader", minutes: 390, body: "So over the audit's window the dashboard also reads 412?" },
  {
    by: "agent",
    minutes: 385,
    body: "Yes, 412. I checked it with the dashboard's custom range set to the audit's window.",
  },
  {
    by: "reader",
    minutes: 370,
    body: "Good. Please put the window in the table's heading, so the next reader does not trip on it.",
  },
  {
    by: "agent",
    minutes: 360,
    body: "Will do. Should the dashboard link open the same window too?",
  },
  { by: "reader", minutes: 350, body: "Yes, if the dashboard can take a range in its link." },
  {
    by: "agent",
    minutes: 340,
    body: "It can: from and to as Unix times. I will build the link from the audit's window.",
  },
  {
    by: "reader",
    minutes: 300,
    body: "One more thing: the table splits refusals by reason. What is the reason 'other'?",
  },
  {
    by: "agent",
    minutes: 290,
    body: "Refusals the ledger logged without a reason code: 14 of the 412. They come from an old client library that does not send one.",
  },
  { by: "reader", minutes: 280, body: "Which services still use that library?" },
  {
    by: "agent",
    minutes: 270,
    body: "Two: the billing exporter and the nightly report job. Both are owned by the reporting team.",
  },
  {
    by: "reader",
    minutes: 260,
    body: "Please add a note under the table that names them, and open an issue for the reporting team.",
  },
  {
    by: "agent",
    minutes: 250,
    body: "Done: the note is under the table, and the issue is open in the reporting project.",
  },
  {
    by: "reader",
    minutes: 200,
    body: "The retry column: is that the number of retries, or the number of leases that were retried?",
  },
  {
    by: "agent",
    minutes: 190,
    body: "Leases that were retried. Each lease was retried up to 12 times; the total number of retries was 4,180.",
  },
  {
    by: "reader",
    minutes: 180,
    body: "Please say that in the column's heading, and add the total under it.",
  },
  { by: "agent", minutes: 170, body: "Done in version 2 of the audit." },
  {
    by: "reader",
    minutes: 64,
    body: "Last one: can the table be sorted by shard instead of by time?",
  },
  {
    by: "agent",
    minutes: 40,
    body: "It can. I added a second table sorted by shard, under the first, so the order by time stays for the timeline.",
  },
  {
    by: "agent",
    minutes: 25,
    body: 'Done in version 3 of the audit: the heading now reads "Refusals, Monday 7 December 00:00 to Sunday 13 December 24:00 UTC", and the dashboard link beside it opens the same window.',
  },
];

const SHORT_QUESTIONS = [
  {
    question: "Can the mirror's move start at 14:00 UTC on Monday, as the schedule says?",
    options: [
      { label: "Yes", description: "Start at 14:00 UTC." },
      { label: "One hour later", description: "Start at 15:00 UTC, after the billing export." },
    ],
  },
  {
    question:
      "Should the move channel be public to the whole company, or only to the teams that own the services?",
    options: [
      { label: "Public", description: "Anyone can read it." },
      { label: "Owners only", description: "Only the ledger, mirror and on-call teams." },
    ],
  },
  {
    question: "May I archive the old cluster's data to cold storage on day 15, as the plan says?",
    options: [
      { label: "Yes, day 15", description: "Archive on day 15." },
      { label: "Wait 30 days", description: "Keep it read-only for 30 days instead." },
    ],
  },
];

const ISSUES = [
  {
    priority: 0,
    spec: LONG_SPEC,
    status: "needs_review",
    title:
      "Ledger cluster move: the mirror moves on Monday, the ledger on Tuesday, with a tested way back",
  },
  {
    priority: 1,
    spec: HANDBACK_SPEC,
    status: "needs_review",
    title: "Lease mirror: hand a refused lease back at once during the cluster move",
  },
  {
    priority: 1,
    spec: COLD_START_SPEC,
    status: "todo",
    title:
      "Cold start of the lease mirror on the new cluster: full replay or the last snapshot plus its tail",
  },
  {
    priority: 1,
    spec: "# Refused-lease retries\n\n## Summary\n\nWhat the mirror does with a lease the ledger refuses.\n",
    status: "in_progress",
    title: "Lease mirror: retry or hand back a refused lease during the move",
  },
  {
    priority: 2,
    spec: "# Refused-lease audit\n\n## Summary\n\nOne week of ledger refusals, by shard, by reason and by retry outcome.\n",
    status: "in_progress",
    title:
      "Refused-lease audit: one week of ledger refusals by shard, by reason and by retry outcome",
  },
  {
    priority: 3,
    spec: "# Move schedule\n\n## Summary\n\nThe three days of the move.\n",
    status: "todo",
    title: "Move schedule: Monday, Tuesday, Wednesday",
  },
  {
    priority: 3,
    spec: "# Move channel\n\n## Summary\n\nWhere the move is announced.\n",
    status: "todo",
    title: "Move channel and status page",
  },
  {
    priority: 3,
    spec: "# Old cluster\n\n## Summary\n\nWhat happens to the old cluster after the move.\n",
    status: "todo",
    title: "Old cluster: read-only, then archived",
  },
] as const;

export interface Seeded {
  approval: string;
  approvalIssue: string;
  approval2: string;
  decision: string;
  question: string;
  thread: string;
  threadIssue: string;
  threadHead: string;
  shorts: string[];
  seededAt: number;
}

/** A write whose time a test sets afterwards, in minutes before the seed. */
export interface DockStamp {
  readonly id: string;
  readonly minutes: number;
  readonly table: "asks" | "comments";
}

export interface DockWrite {
  readonly keys: readonly string[];
  readonly seeded: Seeded;
  readonly stamps: readonly DockStamp[];
}

export const DOCK_PROJECT = "LDG";

/** The data is there already: the project's first issue carries the first title. Only a 404 means
 *  it is not; any other failure (a dropped connection) is thrown, so nothing is written twice. */
export async function dockWritten(): Promise<boolean> {
  try {
    const first = await getIssue(`${DOCK_PROJECT}-1`);
    return first.title === ISSUES[0].title;
  } catch (error) {
    if (error instanceof ApiError && error.status === 404) return false;
    throw error;
  }
}

/** Each item's agent, by the place of its issue in the project (LDG-1 is index 0), for the mode
 *  that answers the reader. The thread's conversation is the replies to its head; the others'
 *  is the conversation of their ask. */
export const DOCK_ITEMS: readonly { agent: DemoSession; index: number; thread: boolean }[] = [
  { agent: ARCHITECT, index: 0, thread: false },
  { agent: MIRROR, index: 1, thread: false },
  { agent: MIRROR, index: 2, thread: false },
  { agent: MIRROR, index: 3, thread: false },
  { agent: ANALYST, index: 4, thread: true },
  { agent: ARCHITECT, index: 5, thread: false },
  { agent: ARCHITECT, index: 6, thread: false },
  { agent: ARCHITECT, index: 7, thread: false },
];

/** The thread's head, which the reader wrote when the data was written. */
export const DOCK_THREAD_HEAD = THREAD_HEAD;

/** The reader's lines the data wrote: not new replies, so the answer mode leaves them alone. */
export const DOCK_SEEDED_READER_LINES: ReadonlySet<string> = new Set([
  THREAD_HEAD,
  ...[APPROVAL_TALK, DECISION_TALK, QUESTION_TALK, THREAD_TALK]
    .flat()
    .filter((line) => line.by === "reader")
    .map((line) => line.body),
]);

async function decisionOf(issueKey: string, block: string): Promise<string> {
  for (let attempt = 0; attempt < 60; attempt += 1) {
    const found = ((await getIssue(issueKey)).open_asks ?? []).find(
      (candidate: { block_id?: string | null; id: string }) => candidate.block_id === block
    );
    if (found !== undefined) return found.id;
    await new Promise((resolve) => setTimeout(resolve, 250));
  }
  throw new Error(`the ${block} decision was not indexed`);
}

/** Writes the items for `login`. The Inbox orders a priority group by the time of writing, so the
 *  short questions come first and the approval with the long document last, on top. */
export async function writeDock(login: string): Promise<DockWrite> {
  const reader = { login };
  const byOf = (by: Line["by"], session: DemoSession) =>
    by === "reader" ? reader : asSession(session);
  // A project's default assignee must have signed in: in a fresh preview nobody has, so the
  // reader signs in first, through the same dev sign-in the browser uses.
  await getInbox({ login });
  await createProject({ default_assignee: login, key: DOCK_PROJECT, name: "Ledger cluster move" });
  const keys: string[] = [];
  const specs: string[] = [];
  for (const issue of ISSUES) {
    const created = await createIssue({
      assignee: login,
      force: true,
      priority: issue.priority,
      project: DOCK_PROJECT,
      spec: issue.spec,
      title: issue.title,
    });
    await patchIssue(created.key, { status: issue.status });
    keys.push(created.key);
    specs.push(created.primary_artifact_id);
  }
  const [aKey, , dKey, qKey, tKey, s1Key, s2Key, s3Key] = keys as [
    string,
    string,
    string,
    string,
    string,
    string,
    string,
    string,
  ];
  const [aSpec, a2Spec, dSpec] = specs as [string, string, string];
  const stamps: DockStamp[] = [];
  const talk = async (
    key: string,
    lines: readonly Line[],
    session: DemoSession,
    askId?: string,
    replyTo?: string
  ) => {
    for (const line of lines) {
      const made = await createComment(
        key,
        {
          body: line.body,
          ...(askId === undefined ? {} : { ask_id: askId }),
          ...(replyTo === undefined ? {} : { reply_to: replyTo }),
        },
        byOf(line.by, session)
      );
      stamps.push({ id: made.id, minutes: line.minutes, table: "comments" });
    }
  };

  const shorts: string[] = [];
  for (const [index, key] of [s1Key, s2Key, s3Key].entries()) {
    const short = SHORT_QUESTIONS[index];
    if (short === undefined) continue;
    const made = await createAsk(key, { ...short, urgency: "med" }, asSession(ARCHITECT));
    stamps.push({ id: made.id, minutes: 15 + index * 5, table: "asks" });
    shorts.push(made.id);
  }

  const head = await createComment(tKey, { body: THREAD_HEAD }, reader);
  stamps.push({ id: head.id, minutes: 420, table: "comments" });
  await talk(tKey, THREAD_TALK, ANALYST, undefined, head.id);

  const question = await createAsk(
    qKey,
    { options: QUESTION_OPTIONS, question: QUESTION, urgency: "high" },
    asSession(MIRROR)
  );
  stamps.push({ id: question.id, minutes: 320, table: "asks" });
  await talk(qKey, QUESTION_TALK, MIRROR, question.id);

  await editArtifact(
    dSpec,
    { ops: [{ after: "end", markdown: BLOCK_MARKDOWN, op: "insert" }] },
    asSession(MIRROR)
  );
  const decision = await decisionOf(dKey, BLOCK_ID);
  stamps.push({ id: decision, minutes: 300, table: "asks" });
  await talk(dKey, DECISION_TALK, MIRROR, decision);

  const approval2 = await requestApproval(
    a2Spec,
    { summary: "The hand-back of refused leases while a shard group moves." },
    asSession(MIRROR)
  );
  const approval2Id = approval2.ask?.id ?? "";
  stamps.push({ id: approval2Id, minutes: 70, table: "asks" });

  const approval = await requestApproval(
    aSpec,
    { summary: "The mirror-first move plan, with the hand-back during the move and the way back." },
    asSession(ARCHITECT)
  );
  const approvalId = approval.ask?.id ?? "";
  stamps.push({ id: approvalId, minutes: 180, table: "asks" });
  await talk(aKey, APPROVAL_TALK, ARCHITECT, approvalId);

  return {
    keys,
    seeded: {
      approval: approvalId,
      approval2: approval2Id,
      approvalIssue: aKey,
      decision,
      question: question.id,
      seededAt: Date.now(),
      shorts,
      thread: `reply:${head.id}`,
      threadHead: head.id,
      threadIssue: tKey,
    },
    stamps,
  };
}
