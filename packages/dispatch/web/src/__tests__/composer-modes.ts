/**
 * The composers' slash table: what each composer that writes a post stores and sends for a typed
 * body, `/btw x`, `/aside x` or `x`, with and without a mention. A leading `/btw` or `/aside` picks
 * the delivery mode of a post that mentions someone, and the token leaves the stored body; a plain
 * body steers. A post with no mention makes no attempt, so its body is stored as typed, the token
 * with it. A direct post, a broadcast copy and the compose dialog's posts always mention their
 * recipients, so only the conversation composer has rows without a mention.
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
}

const FIRST = "session:ses_first";
const SECOND = "session:ses_second";

/** The three bodies typed in composer to a post that mentions mentions. */
function slashRows(composer: Composer, mentions: readonly string[]): ComposerModeRow[] {
  if (mentions.length === 0) {
    return [
      { composer, body: "/btw x", mentions, storedBody: "/btw x", mode: "none" },
      { composer, body: "/aside x", mentions, storedBody: "/aside x", mode: "none" },
      { composer, body: "x", mentions, storedBody: "x", mode: "none" },
    ];
  }
  return [
    { composer, body: "/btw x", mentions, storedBody: "x", mode: "btw" },
    { composer, body: "/aside x", mentions, storedBody: "x", mode: "aside" },
    { composer, body: "x", mentions, storedBody: "x", mode: "steer" },
  ];
}

export const COMPOSER_MODES: readonly ComposerModeRow[] = [
  ...slashRows("conversation on an issue", [FIRST]),
  ...slashRows("conversation on an issue", []),
  ...slashRows("conversation on a document", [FIRST]),
  ...slashRows("conversation on a document", []),
  ...slashRows("Agents page", [FIRST]),
  ...slashRows("Agents page reply", [FIRST]),
  ...slashRows("Inbox agent thread reply", [FIRST]),
  ...slashRows("Threads view reply in an agent thread", [FIRST]),
  ...slashRows("broadcast", [FIRST, SECOND]),
  ...slashRows("Inbox compose, one recipient", [FIRST]),
  ...slashRows("Inbox compose, two recipients and no issue", [FIRST, SECOND]),
  ...slashRows("Inbox compose, two recipients and an issue", [FIRST, SECOND]),
];
