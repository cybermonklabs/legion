// The census of the browser-test driver's reads at an instant (`how: "instant"` in
// `DRIVER_WHOLE_LIST_CENSUS`, `e2e/__tests__/driver-whole-lists.test.ts`), as the web client's is
// (`INSTANT_READS`, `web/src/api/whole-list-census.ts`): for each function of `e2e/api.ts` that
// reads a list route whole at one instant, the route it reads and the members of its rows that a
// read at a past time can leave out and that its callers - the rows of the browser suite and the
// programs outside this package that import the driver - read.
//
// The driver reads through the shared algorithm (`readWhole`) and types its rows as the web client
// does (`DrawnRow`), so a row of the suite that starts to read another such member fails the type
// check until this table names it, and a later page at the instant that leaves out only members
// no caller reads is kept. A member is named by its path from a row (`body`, `payload/body`), as
// `INSTANT_READS` names it.

import type { InstantRead } from "../web/src/api/whole-list";

/** What a cut can leave out of a comment that a row of the suite reads: its body, its anchor and
 *  the session and state of its deliveries. */
const COMMENT = [
  "anchor/block_id",
  "anchor/orphaned",
  "body",
  "deliveries/*/session_id",
  "deliveries/*/state",
] as const;

export const DRIVER_INSTANT_READS = {
  // Neither route leaves out a member at a cut.
  getCommentHistory: { drawn: [], route: "/api/v2/comments/{id}/corrections" },
  // The rows are typed as `DispatchEvent`s, which no `DrawnRow` types; a row of the suite reads
  // the body of a comment's or a message's event (`event.payload.body`).
  getIssueEvents: { drawn: ["payload/body"], route: "/api/v2/issues/{key}/events" },
  getMessageHistory: { drawn: [], route: "/api/v2/messages/{id}/corrections" },
  listArtifactComments: { drawn: COMMENT, route: "/api/v2/artifacts/{id}/comments" },
  listComments: { drawn: COMMENT, route: "/api/v2/issues/{key}/comments" },
  listIssueArtifacts: { drawn: [], route: "/api/v2/issues/{key}/artifacts" },
  // The question of an ask, which a row of the suite reads, and its options (each with its id) and
  // whether it takes more than one answer, which
  // `packages/pi-legion/scripts/skill-scenarios/seed.ts` reads of the asks it lists.
  listIssueAsks: {
    drawn: ["multiple", "options", "options/*/id", "question"],
    route: "/api/v2/issues/{key}/asks",
  },
  // A message thread's root and each of its replies, whose bodies a row of the suite reads.
  listIssueMessages: { drawn: ["body", "replies/*/body"], route: "/api/v2/issues/{key}/messages" },
  // The project's own documents, of which a row of the suite reads the id, name and kind.
  listProjectArtifacts: { drawn: [], route: "/api/v2/projects/{key}/artifacts" },
  // A row of the suite reads what a session was sent (`kind`, `id`, `text`), not the question of
  // the ask an answer is of, which is all a cut leaves out of a row.
  listSessionAnswers: { drawn: [], route: "/api/v2/agents/{session_id}/answers" },
} as const satisfies Record<string, InstantRead>;
