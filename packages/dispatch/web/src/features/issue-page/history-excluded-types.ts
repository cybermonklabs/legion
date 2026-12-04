/** The event types that write a post of a comment or message thread: its creation, an edit, a
 *  delete, an answer, and a message taken as an agent's turn. None is a line of the history,
 *  whichever thread it is of: a thread the history holds is drawn from its comments and
 *  messages, each turn whole with its marks, and the outline draws every other thread. */
export const POST_WRITE_TYPES = [
  "comment.answered",
  "comment.created",
  "comment.deleted",
  "comment.edited",
  "message.accepted",
  "message.answered",
  "message.created",
  "message.deleted",
  "message.edited",
] as const;

/** The event types the history's read of the log leaves out (`exclude_types`): the post writes,
 *  so a page of the log holds 200 events the history can draw, and a log of thousands of
 *  comments is read in one request.
 *
 *  It is a module of its own, apart from `history-model.ts`, because that module reaches
 *  `doc/schema.ts`, which imports the manifest JSON with no import attribute: Vite and Bun take
 *  that, and Node, which loads the browser suite's spec files, refuses it. A spec that sends the
 *  history's read imports this one. */
export const HISTORY_EXCLUDED_TYPES = POST_WRITE_TYPES.join(",");
