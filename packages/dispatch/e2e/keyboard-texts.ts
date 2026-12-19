/** What the global keyboard rows are seeded with, as data: the issue whose two questions the
 *  Inbox rows walk, the session that asks them, and the six cards of the board. No Playwright, so
 *  the stubbed rows' states (`stub/answers/states/keyboard.ts`) make the same rows from the same
 *  words as `keyboard.ts#seedBoard`, and the two never hold two copies of them. */

export const KEYBOARD_PROJECT = { key: "CORE", name: "Core" } as const;

/** The session that asks both questions. */
export const KEYBOARD_SESSION = {
  actor: { kind: "session" as const, id: "e2e-keyboard" },
  as: "agent" as const,
};

/** The issue both questions are asked on. */
export const KEYBOARD_DECISION = "Keyboard decision";

/** The options each question offers, in the order the digit keys pick them. */
export const KEYBOARD_OPTIONS = [{ label: "Ship" }, { label: "Hold" }, { label: "Wait" }] as const;

/** The two questions, in the order they are asked: the Inbox lists the newest first. */
export const KEYBOARD_OLDER_QUESTION = "Older ask";
export const KEYBOARD_NEWEST_QUESTION = "Newest ask";

/** One card of the board: its title and the status it is moved to. */
export interface BoardCard {
  readonly title: string;
  readonly status: "todo" | "in_progress" | "retro";
}

/** Todo: Alpha, Bravo, Charlie; In progress: Delta; Retro: Echo, Foxtrot - made in this order, so
 *  each takes the key of its place. */
export const BOARD_CARDS = {
  alpha: { title: "Alpha", status: "todo" },
  bravo: { title: "Bravo", status: "todo" },
  charlie: { title: "Charlie", status: "todo" },
  delta: { title: "Delta", status: "in_progress" },
  echo: { title: "Echo", status: "retro" },
  foxtrot: { title: "Foxtrot", status: "retro" },
} as const satisfies Record<string, BoardCard>;
