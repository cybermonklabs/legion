/**
 * The composers' slash table: what each composer that writes a post stores and sends for a typed
 * body, `/btw x`, `/aside x` or `x`, with and without a mention. A leading `/btw` or `/aside` picks
 * the delivery mode of a post that mentions someone, and the token leaves the stored body; a plain
 * body is a Send, or an Aside where the session takes no Send, and the box then says so. A post with
 * no mention makes no attempt, so its body is stored as typed, the token with it. A direct post, a
 * broadcast copy and the compose dialog's posts always mention their recipients, so only the
 * conversation composer has rows without a mention.
 *
 * It is the composers' browser rows' and unit rows' one table, kept here rather than in `e2e/`
 * since `web/tsconfig.test.json` refuses a unit test's import of a browser-test source (TS6307).
 * A composer added to the app is a row group here.
 */

/** A composer that writes a post. */
export type Composer =
  | "conversation on an issue"
  | "conversation on a document"
  | "Agents page"
  | "Agents page reply"
  | "Inbox agent thread reply"
  | "Threads view reply in an agent thread"
  | "broadcast"
  | "Inbox compose, one recipient"
  | "Inbox compose, two recipients and no issue"
  | "Inbox compose, two recipients and an issue";

/** The delivery mode of each attempt a post makes, or `none` for a post that makes none. */
export type ComposerMode = "btw" | "aside" | "steer" | "none";

/** One composer's post of one typed body. */
export interface ComposerModeRow {
  readonly composer: Composer;
  /** What the person types. */
  readonly body: string;
  /** The targets the post mentions, each a `session:<id>`. */
  readonly mentions: readonly string[];
  /** The body the post stores. */
  readonly storedBody: string;
  readonly mode: ComposerMode;
  /** Whether the box says, before the press, that it sends in `mode` since a session takes no Send. */
  readonly noticed: boolean;
}

const FIRST = "session:ses_first";
const SECOND = "session:ses_second";
const ASIDE_ONLY = "session:ses_aside";

/** The delivery modes that each session of the table takes, by its target. */
export const COMPOSER_SESSION_MODES: Readonly<Record<string, readonly string[]>> = {
  [ASIDE_ONLY]: ["aside"],
  [FIRST]: ["aside", "btw", "steer"],
  [SECOND]: ["aside", "btw", "steer"],
};

/** The three bodies typed in composer to a post that mentions mentions. */
function slashRows(composer: Composer, mentions: readonly string[]): ComposerModeRow[] {
  const row = { composer, mentions, noticed: false };
  if (mentions.length === 0) {
    return [
      { ...row, body: "/btw x", storedBody: "/btw x", mode: "none" },
      { ...row, body: "/aside x", storedBody: "/aside x", mode: "none" },
      { ...row, body: "x", storedBody: "x", mode: "none" },
    ];
  }
  return [
    { ...row, body: "/btw x", storedBody: "x", mode: "btw" },
    { ...row, body: "/aside x", storedBody: "x", mode: "aside" },
    { ...row, body: "x", storedBody: "x", mode: "steer" },
  ];
}

/** The rows of a composer that writes to one session: one that takes every mode, then one that
 *  takes Aside alone. */
function oneSessionRows(composer: Composer): ComposerModeRow[] {
  return [
    ...slashRows(composer, [FIRST]),
    {
      body: "x",
      composer,
      mentions: [ASIDE_ONLY],
      mode: "aside",
      noticed: true,
      storedBody: "x",
    },
  ];
}

export const COMPOSER_MODES: readonly ComposerModeRow[] = [
  ...oneSessionRows("conversation on an issue"),
  ...slashRows("conversation on an issue", []),
  ...oneSessionRows("conversation on a document"),
  ...slashRows("conversation on a document", []),
  ...oneSessionRows("Agents page"),
  ...slashRows("Agents page reply", [FIRST]),
  ...slashRows("Inbox agent thread reply", [FIRST]),
  ...slashRows("Threads view reply in an agent thread", [FIRST]),
  ...slashRows("broadcast", [FIRST, SECOND]),
  ...oneSessionRows("Inbox compose, one recipient"),
  ...slashRows("Inbox compose, two recipients and no issue", [FIRST, SECOND]),
  ...slashRows("Inbox compose, two recipients and an issue", [FIRST, SECOND]),
];
