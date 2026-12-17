// The Rewrite with instructions demo's fixtures (packages/dispatch/e2e/rewrite-instructions-demo/
// README.md): one invented project, PANE, with the open questions the demo turns on, and the
// rewrite each gives for each kind of instruction. Every word here is invented; no production
// read went into it, so the fixtures live in the repository and the single file inlines them.
import type { Agent, InboxRow, IssueSummary, Project } from "../api/types";

/** The moment the page's clock starts from (`clock.ts`), so every age reads the same. */
export const DEMO_CLOCK = "2026-12-17T15:00:00Z";
export const READER = "alice";
export const PROJECT = "PANE";

const minutesAgo = (minutes: number) =>
  new Date(Date.parse(DEMO_CLOCK) - minutes * 60_000).toISOString().replace(/\.000Z$/, "Z");

/** The sessions that asked. */
const MIRROR = {
  id: "8b3f2c1e-4d5a-4f6b-9c7d-1e2f3a4b5c6d",
  kind: "session",
  origin: { session_title: "lease-mirror implementer" },
} as const;
const TOOL = {
  id: "2a9e7d6c-5b4a-4c3d-8e2f-1a0b9c8d7e6f",
  kind: "session",
  origin: { session_title: "lease-tool implementer" },
} as const;
const ORDER = {
  id: "c4d5e6f7-a8b9-4c0d-9e1f-2a3b4c5d6e7f",
  kind: "session",
  origin: { session_title: "rollout architect" },
} as const;

export const AGENTS: Agent[] = [MIRROR, TOOL, ORDER].map(
  (actor, index) =>
    ({
      capabilities: ["btw"],
      dir: "/work/pane",
      host: "devbox",
      last_activity: minutesAgo(2 + index),
      last_seen: Math.floor(Date.parse(DEMO_CLOCK) / 1000) - 30,
      machine_id: "machine-1",
      open_asks: 1,
      roles: [],
      session_id: actor.id,
      state: "running",
      title: actor.origin.session_title,
    }) as unknown as Agent
);

export const USERS = ["alice", "bruno", "chen", "dana"];

export const PROJECTS: Project[] = [
  {
    created_at: minutesAgo(60 * 24 * 30),
    default_assignee: READER,
    description: "",
    key: PROJECT,
    name: "Pane rollout",
    next_issue_number: 6,
  } as unknown as Project,
];

interface DemoIssue {
  key: string;
  title: string;
  priority: number | null;
  status: string;
}

export const ISSUES: DemoIssue[] = [
  { key: "PANE-1", title: "Ledger rollout", priority: 1, status: "needs_review" },
  { key: "PANE-2", title: "Lease tool: dry-run flag", priority: 3, status: "in_progress" },
  { key: "PANE-3", title: "Rollout order", priority: 0, status: "todo" },
  { key: "PANE-5", title: "Lease mirror: refused-lease retries", priority: 3, status: "in_progress" },
];

export function issueSummary(issue: DemoIssue, openAsks: number): IssueSummary {
  return {
    assignee: READER,
    blocked_by: [],
    claim: null,
    closed_at: null,
    components: [],
    created_at: minutesAgo(60 * 24 * 3),
    created_by: { id: READER, kind: "user" },
    key: issue.key,
    labels: [],
    last_seq: 10,
    open_asks: openAsks,
    parent: null,
    primary_artifact_id: `${issue.key}-spec`,
    priority: issue.priority,
    progress: null,
    rank: issue.key.slice(-1),
    repo: null,
    resolved_repo: null,
    route: null,
    route_holder: null,
    route_status: null,
    route_status_reason: null,
    status: issue.status,
    title: issue.title,
    updated_at: minutesAgo(5),
  } as unknown as IssueSummary;
}

/** An ask's wording: its question and its options, as a rewrite gives it. */
export interface Wording {
  question: string;
  options: { label: string; description?: string }[];
}

/** The kinds of instruction the stub tells apart in what a person typed, or a ready choice sent
 *  (`instructionKind`), and the rewrite each gives. The stub cannot follow other words: any other
 *  instruction gets the rewrite with no instructions (`plain`). */
export type InstructionKind = "plain" | "shorter" | "plainer" | "detail" | "keep" | "french";

/** One open question of the demo, as the Inbox row carries it, with the rewrite it gives for each
 *  kind of instruction. */
export interface DemoAsk {
  row: InboxRow;
  rewrites?: Partial<Record<InstructionKind, Wording>> & { plain: Wording };
}

function threadOf(author: InboxRow["author"], at: string): InboxRow["thread"] {
  return {
    answers: [],
    claimant: null,
    edits: [],
    followers: [{ session_id: author.id, since: at }],
    replies: [],
    route: null,
    route_holder: null,
    route_status: null,
    route_status_reason: null,
  } as unknown as InboxRow["thread"];
}

function ask(
  id: string,
  issueKey: string,
  author: InboxRow["author"],
  minutes: number,
  fields: Partial<InboxRow>
): InboxRow {
  const issue = ISSUES.find((one) => one.key === issueKey);
  return {
    anchor: null,
    answer: null,
    artifact_id: null,
    asked_of: null,
    asked_of_at: null,
    asked_of_by: null,
    author,
    block_id: null,
    created_at: minutesAgo(minutes),
    edited_at: null,
    id,
    issue: { assignee: READER, key: issueKey, title: issue?.title ?? "" },
    issue_key: issueKey,
    kind: "question",
    last_reply: null,
    multiple: false,
    opened_event_id: 1,
    options: [],
    priority: issue?.priority ?? null,
    priority_from: null,
    question: "",
    resolved_priority: issue?.priority ?? null,
    revision: 1,
    snoozed_until: null,
    state: "open",
    thread: threadOf(author, minutesAgo(minutes)),
    urgency: "med",
    waiting_on: "human",
    waiting_on_person: READER,
    ...fields,
  } as unknown as InboxRow;
}

export const RETRIES_ASK_ID = "a5000000-0000-4000-8000-000000000005";
export const DRY_RUN_ASK_ID = "a2000000-0000-4000-8000-000000000002";
export const ORDER_ASK_ID = "a3000000-0000-4000-8000-000000000003";
export const APPROVAL_ASK_ID = "a1000000-0000-4000-8000-000000000001";

const RETRIES_LABELS = { b: "Go with B", a: "Stay on A" } as const;

const DRY_RUN_FIRST_LINE = "Ship `--dry-run` as is?";
const DRY_RUN_LINK = "https://github.com/pane/lease-tool/pull/412";
const DRY_RUN_REF = "Ref: PANE-2/dry-run-lock";

export const ASKS: DemoAsk[] = [
  {
    row: ask(RETRIES_ASK_ID, "PANE-5", MIRROR, 42, {
      question:
        "Go with B per the train for the R3 flip audit? B moves the refused-lease path onto the mirror's backoff now, A keeps the old retry loop until the audit lands. Train picked B on Tue but the audit owner hasn't signed off on the retry cap.",
      options: [
        { label: RETRIES_LABELS.b, description: "Backoff ships with the R3 flip." },
        { label: RETRIES_LABELS.a, description: "Retry loop stays till audit sign-off." },
      ],
      urgency: "high",
    }),
    rewrites: {
      plain: {
        question:
          "Should the mirror switch refused leases to backoff retries now, or wait for the audit?\n\nToday, when the ledger refuses a lease, the mirror retries it in a fixed loop. B replaces that loop with backoff, where each retry waits longer than the last, as part of the R3 release. A keeps the loop until the R3 audit is done. The release meeting chose B on Tuesday, but the audit owner has not yet approved the retry limit that B uses.",
        options: [
          { label: RETRIES_LABELS.b, description: "Backoff retries ship with the R3 release." },
          {
            label: RETRIES_LABELS.a,
            description: "The fixed retry loop stays until the audit owner approves the retry limit.",
          },
        ],
      },
      shorter: {
        question:
          "Switch refused leases to backoff retries now (B), or keep the retry loop until the audit (A)? The release meeting chose B, but the audit owner has not approved its retry limit.",
        options: [
          { label: RETRIES_LABELS.b, description: "Backoff ships with R3." },
          { label: RETRIES_LABELS.a, description: "The loop stays until the audit owner approves." },
        ],
      },
      plainer: {
        question:
          "When the ledger refuses a lease, should the mirror start trying again with longer and longer waits now, or keep trying again at a fixed pace until the audit is done?\n\nThe release meeting chose longer waits (B) on Tuesday. The person who owns the audit has not yet agreed to the limit on how many times the mirror tries again.",
        options: [
          { label: RETRIES_LABELS.b, description: "Start the longer waits with the R3 release." },
          {
            label: RETRIES_LABELS.a,
            description: "Keep the fixed pace until the audit owner agrees to the limit.",
          },
        ],
      },
      detail: {
        question:
          "Should the mirror switch refused leases to backoff retries now, or wait for the audit?\n\nToday, when the ledger refuses a lease, the mirror retries it in a fixed loop. B replaces that loop with backoff, where each retry waits longer than the last, as part of the R3 release. A keeps the loop until the R3 audit is done. The release meeting chose B on Tuesday, but the audit owner has not yet approved the retry limit that B uses.\n\nWhat each choice changes: with B, a refused lease reaches the hand-back queue after about 4 minutes instead of 30 seconds. With A, the mirror keeps sending up to 120 retries a minute to the ledger during an outage, which tripped the ledger's rate limit on 12-03. The audit owner is dana, and her review is due on Friday.",
        options: [
          { label: RETRIES_LABELS.b, description: "Backoff retries ship with the R3 release." },
          {
            label: RETRIES_LABELS.a,
            description: "The fixed retry loop stays until the audit owner approves the retry limit.",
          },
        ],
      },
      keep: {
        question:
          "Should the mirror switch refused leases to backoff retries now, or wait for the R3 flip audit?\n\nToday, when the ledger refuses a lease, the mirror retries it in a fixed loop. B replaces that loop with backoff, where each retry waits longer than the last. A keeps the loop until the flip audit is done. The train chose B on Tuesday, but the audit owner has not yet approved the retry limit that B uses.",
        options: [
          { label: RETRIES_LABELS.b, description: "Backoff retries ship with the R3 flip." },
          {
            label: RETRIES_LABELS.a,
            description: "The fixed retry loop stays until the flip audit is signed off.",
          },
        ],
      },
      french: {
        question:
          "Le miroir doit-il passer dès maintenant aux nouvelles tentatives à délai croissant pour les baux refusés, ou attendre l'audit ?\n\nAujourd'hui, quand le registre refuse un bail, le miroir réessaie en boucle à rythme fixe. B remplace cette boucle par un délai qui augmente à chaque essai, avec la version R3. A garde la boucle jusqu'à la fin de l'audit R3. La réunion de livraison a choisi B mardi, mais la responsable de l'audit n'a pas encore validé la limite de tentatives de B.",
        options: [
          { label: RETRIES_LABELS.b, description: "Le délai croissant arrive avec la version R3." },
          {
            label: RETRIES_LABELS.a,
            description: "La boucle reste jusqu'à la validation de la responsable de l'audit.",
          },
        ],
      },
    },
  },
  {
    row: ask(DRY_RUN_ASK_ID, "PANE-2", TOOL, 95, {
      question: `${DRY_RUN_FIRST_LINE}\n\nThe flag prints the hand-back plan w/o writing it, but it still grabs the lease lock for the whole run, so a dry run on a busy shard holds real hand-backs for up to 90s. Fix = split plan() from apply(), ~1d. Lock trace: ${DRY_RUN_LINK}\n\n${DRY_RUN_REF}`,
      options: [
        { label: "Ship as is", description: "Release now, lock stays till the split." },
        { label: "Split first", description: "Hold ~1d for plan/apply split." },
      ],
    }),
    rewrites: {
      plain: {
        question: `${DRY_RUN_FIRST_LINE}\n\nThe \`--dry-run\` flag shows the hand-back plan without carrying it out. It still takes the lease lock for the whole run, though, so a dry run on a busy shard can hold up real hand-backs for as long as 90 seconds. To stop that, the tool must plan and apply in two separate steps, which takes about a day. The lock trace is at ${DRY_RUN_LINK}.\n\n${DRY_RUN_REF}`,
        options: [
          {
            label: "Ship as is",
            description: "Release the flag now. A dry run keeps taking the lock until the split lands.",
          },
          {
            label: "Split first",
            description: "Hold the release for about a day, until planning and applying are separate.",
          },
        ],
      },
      shorter: {
        question: `${DRY_RUN_FIRST_LINE}\n\nA dry run still takes the lease lock and can hold real hand-backs for up to 90 seconds. Fixing it takes about a day (${DRY_RUN_LINK}).\n\n${DRY_RUN_REF}`,
        options: [
          { label: "Ship as is", description: "Release now with the lock." },
          { label: "Split first", description: "Wait a day for the fix." },
        ],
      },
      french: {
        question: `${DRY_RUN_FIRST_LINE}\n\nL'option \`--dry-run\` affiche le plan de restitution sans l'appliquer. Elle prend pourtant le verrou des baux pendant toute l'exécution : sur une partition chargée, un essai à blanc peut bloquer de vraies restitutions jusqu'à 90 secondes. Pour corriger cela, l'outil doit planifier et appliquer en deux étapes, soit environ une journée de travail. La trace du verrou est ici : ${DRY_RUN_LINK}.\n\n${DRY_RUN_REF}`,
        options: [
          {
            label: "Ship as is",
            description: "Publier l'option maintenant ; le verrou reste jusqu'à la séparation.",
          },
          {
            label: "Split first",
            description: "Attendre environ une journée que planification et application soient séparées.",
          },
        ],
      },
    },
  },
  {
    row: ask(ORDER_ASK_ID, "PANE-3", ORDER, 60 * 23, {
      question: "Which service moves first?",
      options: [{ label: "Ledger first" }, { label: "Mirror first" }],
    }),
    rewrites: {
      plain: {
        question:
          "Which service moves to the new cluster first: the ledger or the mirror?\n\nThe move starts on Monday, and the two cannot move on the same day, because the mirror reads the ledger's leases while it replays. Whichever moves second is down for about 20 minutes while it reconnects.\n\n**Recommended: ledger first.** The mirror can replay from a moved ledger; the ledger cannot wait on a moved mirror.",
        options: [
          { label: "Ledger first", description: "The ledger moves on Monday and the mirror on Tuesday." },
          {
            label: "Mirror first",
            description: "The mirror moves on Monday and replays against the old ledger until Tuesday.",
          },
        ],
      },
      shorter: {
        question:
          "Which service moves to the new cluster first, the ledger or the mirror? They move on different days, starting Monday. **Recommended: ledger first**, since the mirror can replay from a moved ledger.",
        options: [
          { label: "Ledger first", description: "Ledger Monday, mirror Tuesday." },
          { label: "Mirror first", description: "Mirror Monday, ledger Tuesday." },
        ],
      },
    },
  },
  {
    row: ask(APPROVAL_ASK_ID, "PANE-1", ORDER, 60 * 2, {
      kind: "approval",
      question: "Approve spec.md (version 3)? It moves the ledger before the mirror.",
      options: [{ label: "Approve" }, { label: "Request changes" }],
    }),
  },
];

/** What the stub's refusal says where an instruction asks a rewrite to change an option's label,
 *  as Dispatch's check of what a rewrite keeps refuses it, and the label the refused draft gave
 *  the first option. */
export const LABEL_REFUSAL = {
  label: "Switch to backoff now",
  rule: "A rewrite keeps each option's label.",
};
