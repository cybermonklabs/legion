/** The words and the shape of the pages the shared controls are read on: the six issues of CORE
 *  with their asks, labels and thread, the three artifacts of the first, the priority and the
 *  BOOKS work beside it, and the phone Inbox's asks. `table-controls.ts`'s seeds write them on the
 *  real stack, and the stubbed rows' states (`stub/answers/states/table-controls.ts`) write them
 *  for the value test; this module holds no Playwright, so both may import it. */

/** What the openers need of the seed: the project both project pages read, the issue whose
 *  Artifacts tab is read, the priority whose own page is read, and the query `/delivery` is
 *  opened on, where the caller has one. A scene recorded before the priority was seeded names
 *  none, and `openPriorityPage` throws `the seed named no priority to open` for that scene. */
export interface SurfaceScene {
  readonly project: string;
  readonly issue: string;
  readonly priority?: string;
  readonly deliveryQuery?: string;
}

/** The session that asks the seed's questions, so each ask waits on the issue's own side and
 *  the reader's Inbox lists it. */
export const SURFACE_SESSION = {
  actor: { id: "e2e-table-controls", kind: "session" as const },
  as: "agent" as const,
};

/** The word the search bar is driven with: it is in the title of two seeded issues and in the
 *  body of one seeded artifact, so the bar always has hits to list. */
export const SURFACE_SEARCH_TERM = "rollout";

/** The project every surface but the priority's work is read on, and the project of that work. */
export const SURFACE_PROJECT = { key: "CORE", name: "Core" } as const;
export const BOOKS_PROJECT = { key: "BOOKS", name: "Books" } as const;

/** The six issues of CORE, in the order they are made. */
export const SURFACE_TITLES = [
  "Rollout order",
  "Rollout budget",
  "Ledger mirror",
  "Clock drift",
  "Replay window",
  "Lease handover",
] as const;

/** The label the issue made `index`th carries: the first and every second after it are
 *  frontend, the others backend. */
export function surfaceLabels(index: number): string[] {
  return index % 2 === 0 ? ["frontend"] : ["backend"];
}

/** The ask on the issue titled `title`. */
export function surfaceQuestion(title: string): string {
  return `${title}: what is the rule?`;
}

/** The one unread thread on the first issue: the reader's root and the session's reply. */
export const SURFACE_THREAD = {
  root: "Is the mirror still nightly?",
  reply: "It moved to the weekend.",
} as const;

/** The three artifacts of the first issue, in the order they are made. */
export const SURFACE_ARTIFACTS = ["plan.md", "notes.md", "budget.md"] as const;

/** What the artifact named `name` holds. */
export function surfaceArtifactContent(name: string): string {
  return `# ${name}\n\nThe rollout note this file holds.\n`;
}

/** The priority the seed writes, and its owner. */
export const SURFACE_PRIORITY = { owner: "alice", title: "Keep the books whole" } as const;

/** The one issue that advances it, in a project of its own, and a word of its title the priority's
 *  own page is narrowed by. */
export const SURFACE_PRIORITY_WORK = { title: "Audit the books", word: "audit" } as const;

/** The issue in flight under no priority, and a word of its title its fault tab is narrowed by. */
export const SURFACE_LOOSE_WORK = { title: "Ledger cleanup", word: "Ledger" } as const;

/** The priority's work parked in backlog, and a word of its title its fault tab is narrowed by. */
export const SURFACE_PARKED_WORK = { title: "File the audit notes", word: "audit" } as const;

/** What the phone Inbox's rows read of their scene. */
export interface PhoneBarScene {
  readonly count: number;
  readonly id: string;
  readonly issue: string;
  readonly question: string;
}

/** The phone Inbox's one issue, its unread thread, and its asks: the open one first, then one
 *  more for each row past it (`phoneBarQuestion`), each at `high`. */
export const PHONE_BAR = {
  title: "Phone rollout",
  priority: 0,
  thread: { root: "Which mirror runs first?", reply: "The ledger mirror." },
  question: "Which rollout starts first?",
  urgency: "high",
} as const;

/** The `index`th ask past the phone Inbox's open one. */
export function phoneBarQuestion(index: number): string {
  return `Check rollout ${index}?`;
}
