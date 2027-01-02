/**
 * The composers' slash table: what each composer that writes a post stores and sends for a typed
 * body, `/btw x`, `/aside x`, `/steer x` or `x`, with and without a mention. A leading `/btw` or
 * `/aside` picks the delivery mode of a post that mentions someone, and the token leaves the stored
 * body; any other body, one that starts with another word after a slash too, is stored as typed and
 * is a Send, or an Aside where the session takes no Send, and the box then says so. A plain reply
 * goes in the mode of the newest delivery in its thread. A post with no mention makes no attempt, so
 * its body is stored as typed, the token with it. A direct post and the compose dialog's posts
 * always mention their recipient, so only the conversation composer has rows without a mention. The
 * box for several recipients has no rows: its Delivery mode control picks the mode, and a command in
 * front of its text is text.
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
  | "Inbox compose, one recipient";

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
const ASIDE_ONLY = "session:ses_aside";

/** The delivery modes that each session of the table takes, by its target. */
export const COMPOSER_SESSION_MODES: Readonly<Record<string, readonly string[]>> = {
  [ASIDE_ONLY]: ["aside"],
  [FIRST]: ["aside", "btw", "steer"],
};

/** The four bodies typed in composer to a post that mentions mentions. */
function slashRows(composer: Composer, mentions: readonly string[]): ComposerModeRow[] {
  const row = { composer, mentions, noticed: false };
  if (mentions.length === 0) {
    return [
      { ...row, body: "/btw x", storedBody: "/btw x", mode: "none" },
      { ...row, body: "/aside x", storedBody: "/aside x", mode: "none" },
      { ...row, body: "/steer x", storedBody: "/steer x", mode: "none" },
      { ...row, body: "x", storedBody: "x", mode: "none" },
    ];
  }
  return [
    { ...row, body: "/btw x", storedBody: "x", mode: "btw" },
    { ...row, body: "/aside x", storedBody: "x", mode: "aside" },
    { ...row, body: "/steer x", storedBody: "/steer x", mode: "steer" },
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

/** The rows of a reply box, sent in this order in one thread that begins with a Send. */
function replyRows(composer: Composer): ComposerModeRow[] {
  const row = { composer, mentions: [FIRST], noticed: false, storedBody: "x" };
  return [
    { ...row, body: "x", mode: "steer" },
    { ...row, body: "/btw x", mode: "btw" },
    { ...row, body: "/aside x", mode: "aside" },
    { ...row, body: "x", mode: "aside" },
  ];
}

export const COMPOSER_MODES: readonly ComposerModeRow[] = [
  ...oneSessionRows("conversation on an issue"),
  ...slashRows("conversation on an issue", []),
  ...oneSessionRows("conversation on a document"),
  ...slashRows("conversation on a document", []),
  ...oneSessionRows("Agents page"),
  ...replyRows("Agents page reply"),
  ...replyRows("Inbox agent thread reply"),
  ...replyRows("Threads view reply in an agent thread"),
  ...oneSessionRows("Inbox compose, one recipient"),
];
