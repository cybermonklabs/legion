// The census of the web client's reads at an instant (`how: "instant"` in `WHOLE_LIST_CENSUS`,
// `web/src/__tests__/client.test.ts`): for each client method that reads a list route whole at one
// instant, the route it reads and the members of its rows that a read at a past time can leave out
// and that the views of the read draw.
//
// One table says it for three readers. The client reads its entry to take the rows' type
// (`DrawnRow`: of the members a cut can leave out, a row holds only those the entry names), so a
// view that starts to draw another such member fails the type check until this table names it. The
// read (`readWhole`) keeps a later page at the instant that leaves out only members the entry does
// not name, and begins again at the present when one names a member it does. The census test reads
// the same entries to script those pages, and holds each member an entry names to a member of the
// route's rows.
//
// A member is named by its path from a row: `question`, `components/ids`, each array on the way
// being a `*` segment (`thread/replies/*/body`), which is how `Dispatch-As-Of-Absent` names it
// below `/items/*`. A view draws a member where it reads it, and where it takes the row as a type
// that holds it: the views of the asks take each ask as the document's whole `AskV2`, thread
// included, so a read of asks names every member an `AskV2` holds that a cut can leave out, and a
// view that wants fewer takes a narrower type (the document lists take `ListedArtifact`, which
// holds no block). The members of the paths a route lists but no entry names - the hashes of a
// document's approval, the blocks of its rows - are the ones no view of the read draws.

import type { InstantRead } from "./whole-list";

/** What a cut can leave out of an ask that a view of asks draws: its wording (the question and
 *  its tree, the options and their ids, `multiple` and `urgency`), what answers and approves it,
 *  its anchor, who it waits on, its revision and how many items cite it. */
const ASK = [
  "anchor/block_id",
  "anchor/orphaned",
  "answer/id",
  "approval/documents",
  "multiple",
  "options",
  "options/*/id",
  "question",
  "question_tree",
  "referenced_by_count",
  "revision",
  "urgency",
  "waiting_on_person",
] as const;

/** What a cut can leave out of the thread an ask carries (`include=thread`): its route's reach,
 *  and each reply's body, anchor, quoted block and delivery. */
const ASK_THREAD = [
  "thread/replies/*/anchor/block_id",
  "thread/replies/*/anchor/orphaned",
  "thread/replies/*/body",
  "thread/replies/*/deliveries/*/created_at",
  "thread/replies/*/deliveries/*/delivery",
  "thread/replies/*/deliveries/*/envelope_id",
  "thread/replies/*/deliveries/*/reply_id",
  "thread/replies/*/deliveries/*/resolve_error",
  "thread/replies/*/deliveries/*/session_id",
  "thread/replies/*/deliveries/*/state",
  "thread/replies/*/reply_block/removed",
  "thread/replies/*/reply_block/text",
  "thread/replies/*/reply_block/text_tree",
  "thread/route_holder",
  "thread/route_status",
  "thread/route_status_reason",
] as const;

/** What a cut can leave out of a comment: its body, its anchor, the block it replies to and its
 *  deliveries. */
const COMMENT = [
  "anchor/block_id",
  "anchor/orphaned",
  "body",
  "deliveries/*/created_at",
  "deliveries/*/delivery",
  "deliveries/*/envelope_id",
  "deliveries/*/reply_id",
  "deliveries/*/resolve_error",
  "deliveries/*/session_id",
  "deliveries/*/state",
  "reply_block/removed",
  "reply_block/text",
  "reply_block/text_tree",
] as const;

/** What a cut can leave out of a message: its body, the block it replies to and its deliveries. */
const MESSAGE = [
  "body",
  "deliveries/*/created_at",
  "deliveries/*/delivery",
  "deliveries/*/envelope_id",
  "deliveries/*/reply_id",
  "deliveries/*/requested_by",
  "deliveries/*/session_id",
  "deliveries/*/state",
  "reply_block/removed",
  "reply_block/text",
  "reply_block/text_tree",
] as const;

/** What a cut can leave out of a message's reply: as `MESSAGE`, under `replies/*`. */
const MESSAGE_REPLY = [
  "replies/*/body",
  "replies/*/deliveries/*/created_at",
  "replies/*/deliveries/*/delivery",
  "replies/*/deliveries/*/envelope_id",
  "replies/*/deliveries/*/reply_id",
  "replies/*/deliveries/*/requested_by",
  "replies/*/deliveries/*/session_id",
  "replies/*/deliveries/*/state",
  "replies/*/reply_block/removed",
  "replies/*/reply_block/text",
  "replies/*/reply_block/text_tree",
] as const;

export const INSTANT_READS = {
  listArtifactAsks: { drawn: [...ASK, ...ASK_THREAD], route: "/api/v2/artifacts/{id}/asks" },
  listArtifactComments: { drawn: COMMENT, route: "/api/v2/artifacts/{id}/comments" },
  // The lists of documents draw the documents an approval waits for (the approval chip), and
  // nothing else a cut leaves out: the hashes of the approval and the blocks are no part of a row.
  listArtifacts: { drawn: ["approval/documents"], route: "/api/v2/issues/{key}/artifacts" },
  listComments: { drawn: COMMENT, route: "/api/v2/issues/{key}/comments" },
  listIssueAskThreads: { drawn: [...ASK, ...ASK_THREAD], route: "/api/v2/issues/{key}/asks" },
  listIssueAsks: { drawn: [...ASK, ...ASK_THREAD], route: "/api/v2/issues/{key}/asks" },
  listIssueMessages: {
    drawn: [...MESSAGE, ...MESSAGE_REPLY],
    route: "/api/v2/issues/{key}/messages",
  },
  listProjectArtifacts: {
    drawn: ["approval/documents"],
    route: "/api/v2/projects/{key}/artifacts",
  },
} as const satisfies Record<string, InstantRead>;
