/*
 * The rows `inbox-open-press.multiprocess.e2e.ts` presses: one Inbox for alice that holds a row of
 * each kind the Inbox opens, on owners as large as the largest that production holds.
 *
 * Each list a press reads grows, through the API, until it is at least as large as production's
 * largest in each unit `SIZING` gives a figure for (`ListSize`): its bytes on the wire as the
 * browser reads it, the same body decoded, the body read with neither display trees nor gzip, and
 * the comments or messages and threads it holds. The issue's comment list and the project
 * document's, the issue's message list, alice's read of her conversations with the session, and
 * the thread of one answered ask grow so; the second row of each kind whose history is one thread
 * is as long as production's longest such thread, where `SIZING` knows it. Every figure carries
 * its provenance into `seed.json`, and a figure still to be measured stands there as unknown.
 * Every comment and message carries made-up words (`prose`), so that a list compresses on the
 * wire about as people's text does, and its size on the wire follows its size decoded. The
 * issue's spec, the project document and two decision documents, one later retired, are long
 * documents of generated sections, since an anchored thread and a decision block open inside their
 * document; the first anchored thread of the spec and of the project document stands near the
 * document's start and the second near its end.
 *
 * The kinds, each with two rows so that a context can press a second row of the same owner:
 * - `issue-comment`: a comment thread on the issue's Conversation;
 * - `spec-comment`: a comment thread anchored to text of the issue's spec;
 * - `document-comment`: a comment thread anchored to text of a project document;
 * - `unanchored-document-comment`: a comment thread on a project document with no anchor, which
 *   the pane draws once it has resolved the document (`ThreadBody.tsx`);
 * - `answered-ask`: the thread of an ask alice answered, with the session's replies;
 * - `issue-message`: an issue message conversation alice started;
 * - `agent`: a one-off message alice sent the session, with its replies;
 * - `open-ask`: an open question asked of alice, in no document;
 * - `approval`: an approval request of the issue's spec;
 * - `decision`: a decision block of a document on the issue;
 * - `retired-decision`: an ordinary decision question in an issue document retired by the
 *   server's pre-mortem conversion;
 * - `decision-reply`: the Reply row of a decision block alice answered, with the session's reply,
 *   which the pane draws through the block's document as the question row does.
 *
 * A small decoy thread is written last, on another issue: a context opens the Inbox at it, so
 * that the pressed row is never the one the page opened with.
 *
 * `small` writes every row on small owners, for loop runs that decide no percentile.
 *
 * Everything here is made up: this repository is public, so nothing names a real person, host or
 * project.
 */

import { request } from "node:http";
import { gunzipSync } from "node:zlib";
import { inboxThreadRow } from "@legion/contracts";
import type { BrowserContext } from "@playwright/test";

import { type Body, routeUrl } from "../web/src/api/paths";
import { setLiveSessions } from "./agents";
import {
  answerAsk,
  createArtifactComment,
  createAsk,
  createComment,
  createIssue,
  createIssueArtifact,
  createMessage,
  createProject,
  createProjectDocument,
  dismissInbox,
  getInbox,
  listAgentMessages,
  listMyReplies,
  putAgentState,
  replyToMessageDelivery,
  requestApproval,
  withOpenedAsk,
} from "./api";
import {
  AGENT_READ_WINDOW,
  ANCHOR_REACH,
  type ListSize,
  type ListTarget,
  type PressKind,
  type PressRow,
  type PressSeed,
  pressResultSelector,
  type SeedSize,
  type SizingFigure,
  type SizingLabel,
  type SizingSource,
  type SizingUnit,
  THREAD_FIGURE_KINDS,
  type ThreadFigureKind,
} from "./inbox-open-press-record";
import { decisionBlock } from "./inbox-reading-pane";
import {
  agentRowId,
  asSession,
  replyRowId,
  seedAcceptedSend,
  seedAgentThread,
  seedAskThread,
  sessionActor,
  THREAD_SESSION,
} from "./inbox-threads";
import { pause } from "./issue-layout-seed-support";
import { sql } from "./psql";
import { tenAtATime } from "./scale-seed";
import { sqlLiteral } from "./seed";
import { signIn } from "./users";

const PROJECT = "PRESS";

/** What one read gave its figures with: how it ended and what it read, the Dispatch comment that
 *  records it, when the figures stood, the body's encoding and display trees, the read's scope
 *  and the figures' limits. Each names no production identifier: this repository is public. */
type Read = Required<Pick<SizingFigure, "time" | "encoding" | "scope" | "limits">> &
  Pick<SizingFigure, "record"> & {
    readonly source: Omit<SizingSource, "unit">;
  };

/** The recorder's sizing table, which records each figure whose read names no record of its own. */
const SIZING_TABLE = "dispatch://LINUX-3826/comment/4b751560-872d-4ed1-bd5c-33191808fe3a";
/** The sizing of the kinds the table gave no figure, and of the largest documents' sections. */
const KIND_SIZING = "dispatch://LINUX-3826/comment/9c498caa-41c6-4526-bbf5-b79a9ee6c597";
/** The search of the request log's whole window for the lists, ask thread and issue thread that
 *  earlier reads sized from part of it. */
const WINDOW_SIZING = "dispatch://LINUX-3826/comment/2850948e-8ef0-4c96-8670-3224c2d6e141";

/** The figure `value` in `unit`, labelled `label`, as `read` gave it. */
function from(read: Read, unit: SizingUnit, label: SizingLabel, value: number): SizingFigure {
  return { record: SIZING_TABLE, ...read, label, source: { ...read.source, unit }, value };
}

/** No figure in `unit`, for `reason`: `read`, made, gave none. */
function unknownFrom(read: Read, unit: SizingUnit, reason: string): SizingFigure {
  return {
    record: SIZING_TABLE,
    ...read,
    label: "unknown",
    reason,
    source: { ...read.source, unit },
  };
}

const COUNTED = "not recorded; a count does not change with the body's encoding";
const OPEN_ASKS: Read = {
  encoding: COUNTED,
  limits: "The asks open at that moment; an ask answered earlier was open before.",
  record: KIND_SIZING,
  scope: "every open ask of the 25 projects the credential lists, 206 asks, each read whole",
  source: {
    credential: "own",
    ended: "complete",
    read: "Dispatch read",
    request: "GET /api/v1/asks/{id} of each ask GET /api/v1/asks/open?project={key} names",
  },
  time: "2026-12-17T14:12:29Z to 14:13:41Z",
};
const ANSWERED_ASKS: Read = {
  encoding: COUNTED,
  limits:
    "An ask answered only under 10 KB on the wire is not read; the request log holds nothing before 2026-11-17. The largest approval answer on the wire was 235,026 B, with 16 replies; the approval with the most replies answered 195,171 B, and the decision with the most, 447,305 B.",
  record: KIND_SIZING,
  scope:
    "the 2,067 distinct asks whose answers the request log holds at 10 KB or more on the wire, 2026-11-17 to 2026-12-17 (1,609 questions, 356 of them on a document's block, and 458 approvals), each read whole for its kind and replies",
  source: {
    credential: "own",
    ended: "complete",
    read: "Dispatch read",
    request: "GET /api/v1/asks/{id} of each ask the request log's answers name",
  },
  time: "2026-12-17, about 14:10Z",
};
const RETIRED_DECISIONS: Read = {
  ...ANSWERED_ASKS,
  limits:
    "A document retired before 2026-11-17 is outside the request log, so production's largest retired decision is not proved; a deleted document is absent from its issue's list too.",
  scope:
    "the 356 decisions above, each one's document checked against its issue's document list (a retired document is in none), and every pre-mortem conversion, the one path that retires a document, in the request log's window",
  source: {
    credential: "own",
    ended: "complete",
    read: "Dispatch read",
    request: "GET /api/v1/issues/{key}/artifacts of each decision's issue",
  },
};
const ANSWERED_ASKS_ON_THE_WIRE: Read = {
  ...ANSWERED_ASKS,
  encoding:
    "as served: gzip where the caller took it, which the request log's bytes count just outside compression, never decoded",
  source: {
    credential: "own",
    ended: "complete",
    read: "request log",
    request: "bytes of GET /api/v1/asks/{id}",
  },
};
const MESSAGE_THREADS: Read = {
  encoding: COUNTED,
  limits: "An issue outside those 150 is not read.",
  record: KIND_SIZING,
  scope:
    "every message thread of the 150 issues with the largest message-list answers in the request log, every page",
  source: {
    credential: "own",
    ended: "complete",
    read: "Dispatch read",
    request: "GET /api/v1/issues/{key}/messages?order=activity&limit=100",
  },
  time: "2026-12-17, about 14:10Z",
};
const SPECS: Read = {
  encoding: "the document's Markdown text",
  limits:
    "A spec read only under 100 KB on the wire, or only by id outside the 400 largest documents, is not read. The section is the seed's (a `## ` heading outside code); the largest spec's text, 1,010,766 B, is larger than the seed's.",
  record: KIND_SIZING,
  scope:
    "every spec read through its issue at 100 KB or more on the wire in the request log's window (399), and the 400 largest documents of any kind read by id",
  source: {
    credential: "own",
    ended: "complete",
    read: "Dispatch read",
    request: "GET /api/v1/issues/{key}/artifacts/spec/text",
  },
  time: "2026-12-17, about 14:10Z",
};
const DECISION_DOCUMENTS: Read = {
  ...SPECS,
  limits:
    "A decision document none of whose decisions answered at 10 KB or more is not read. The section is the seed's; the largest decision document's text, 726,820 B, is larger than the seed's.",
  scope: "the 276 documents that hold the 356 decisions above",
  source: { ...SPECS.source, request: "GET /api/v1/issues/{key}/artifacts/{slug}/text" },
};
const BROWSER_FORM = "gzip with display trees (Dispatch-Trees: 1), as a browser reads it";
const BROWSER_FORM_DECODED =
  "display trees (Dispatch-Trees: 1), read uncompressed: the bytes a browser's gzip read decodes to";
const WINDOW = "2026-11-18T05:48Z, the oldest line the request log holds, to 2026-12-18T05:58Z";
const ISSUE_LIST: Read = {
  encoding: BROWSER_FORM,
  limits:
    "The log counts wire bytes alone. The largest read of the route by any caller, 21,934,524 B, is an identity form, not this unit.",
  record: WINDOW_SIZING,
  scope: `the request log's browser reads of the route at 1,000,000 B or more, ${WINDOW}`,
  source: {
    credential: "own",
    ended: "complete",
    read: "request log",
    request: "bytes of browser reads of GET /api/v1/issues/{key}/comments",
  },
  time: "2026-12-10T21:52:21.343Z",
};
const ISSUE_LISTS: Read = {
  encoding: BROWSER_FORM_DECODED,
  limits:
    "Only the 19 issues the request log ranks highest by reads of 1,000,000 B or more were read: a larger count on an issue ranked lower was not read.",
  record: WINDOW_SIZING,
  scope: `the whole comment lists of the 19 issues the request log's reads of the route at 1,000,000 B or more rank highest, by any caller's and by browser bytes, ${WINDOW}: the largest of each unit, and the longest thread of any`,
  source: {
    credential: "own",
    ended: "complete",
    read: "Dispatch read",
    request: "GET /api/v1/issues/{key}/comments",
  },
  time: "2026-12-18T06:00:06Z to 06:00:12Z",
};
const DOCUMENT_LIST: Read = {
  record: "dispatch://LINUX-3826/comment/e4e61d6f-2b93-47cd-a007-6077862bfa47",
  encoding: BROWSER_FORM,
  limits: `No browser read of a document's comments in the request log's whole window passed 18,616 B (${WINDOW}), and a whole-list read with gzip cannot be made now: the session's proxy answers uncompressed. So the larger lists the whole window found have no wire figure.`,
  scope:
    "one project document's whole comment list, unpaged, read once: the document whose comment list was the largest read in the request-log sample of 2026-12-12 22:16:50Z to 24:00Z",
  source: {
    credential: "own",
    ended: "complete",
    read: "Dispatch read",
    request: "GET /api/v1/artifacts/{id}/comments",
  },
  time: "2026-12-13T07:51:27Z",
};
const DOCUMENT_LISTS: Read = {
  encoding: BROWSER_FORM_DECODED,
  limits:
    "Only the 17 documents the request log ranks highest by reads of 10,000 B or more were read: a larger count on a document ranked lower was not read.",
  record: WINDOW_SIZING,
  scope: `the whole comment lists of the 17 project documents the request log's reads of the route at 10,000 B or more rank highest, by any caller's and by browser bytes, ${WINDOW}: the largest of each unit`,
  source: {
    credential: "own",
    ended: "complete",
    read: "Dispatch read",
    request: "GET /api/v1/artifacts/{id}/comments",
  },
  time: "2026-12-18T05:53:54Z to 05:53:57Z",
};
const MESSAGE_LIST: Read = {
  encoding: BROWSER_FORM,
  limits: `The largest browser read of a message list in the request log's whole window was 331,537 B (${WINDOW}); this list was read whole in browser form.`,
  scope: "one issue's whole message list, unpaged, read once",
  source: {
    credential: "own",
    ended: "complete",
    read: "Dispatch read",
    request: "GET /api/v1/issues/{key}/messages",
  },
  time: "2026-12-13, before 07:37Z",
};
const MESSAGE_LISTS: Read = {
  encoding: BROWSER_FORM_DECODED,
  limits:
    "Only the 17 issues the request log ranks highest by reads of 100,000 B or more were read: a larger count on an issue ranked lower was not read. Every message of the longest list is a root.",
  record: WINDOW_SIZING,
  scope: `the whole message lists of the 17 issues the request log's reads of the route at 100,000 B or more rank highest, by any caller's and by browser bytes, ${WINDOW}: the largest of each unit`,
  source: {
    credential: "own",
    ended: "complete",
    read: "Dispatch read",
    request: "GET /api/v1/issues/{key}/messages",
  },
  time: "2026-12-18T05:54:00Z to 05:54:03Z",
};
const MESSAGE_PLAIN: Read = {
  encoding: "identity, no display trees: the form callers other than the web app read",
  limits: "A logged size of the list as it stood when read; it may have grown since.",
  scope: "the request log's reads of that issue's message list by callers other than the web app",
  source: {
    credential: "own",
    ended: "complete",
    read: "request log",
    request: "bytes of GET /api/v1/issues/{key}/messages",
  },
  time: "logged before 2026-12-13, when the request log was read",
};
const AGENT_WIRE: Read = {
  encoding: BROWSER_FORM,
  limits: "The log counts wire bytes alone: no decoded size or count is taken from it.",
  scope:
    "the request log's 630 browser reads of the route from 2026-12-06T00:00Z, its whole window",
  source: {
    credential: "own",
    ended: "complete",
    read: "request log",
    request: "bytes of browser reads of GET /api/v1/agents/{session_id}/messages",
  },
  time: "2026-12-08T20:20:25.844Z",
};
const AGENT_PLAIN: Read = {
  encoding: "identity, no display trees: a browser read from before the web app took both",
  limits: "A read of 2026-11-14: the conversations may have grown since.",
  scope: "one browser read of the route in the request log",
  source: {
    credential: "own",
    ended: "complete",
    read: "request log",
    request: "bytes of browser reads of GET /api/v1/agents/{session_id}/messages",
  },
  time: "2026-11-14T18:58:48.742Z",
};
const AGENT_THREADS: Read = {
  encoding: "not recorded; a count does not change with the body's encoding",
  limits:
    "The reads found 375 messages in 37 conversations; 10 messages the session sent were found by none, and at most 47 conversations were possible.",
  scope: "each of the session's conversation threads the reads found, read whole",
  source: {
    credential: "own",
    ended: "partial",
    read: "Dispatch read",
    request: "GET of each conversation thread of the session the reads found",
  },
  time: "2026-12-13, before 07:37Z",
};
const LONGEST_CONVERSATION: Read = {
  ...AGENT_THREADS,
  limits:
    "The reads found 375 of the session's at least 385 messages, so a longer conversation among the rest is not ruled out.",
  scope:
    "the longest conversation thread the reads of the session's conversations found, read whole",
  source: { ...AGENT_THREADS.source, ended: "complete" },
};
const AGENT_LIST: Read = {
  encoding: BROWSER_FORM,
  limits: "No decoded size is taken from the wire or the plain figure.",
  scope:
    "the conversations read of the session whose browser read of it was the largest the request log showed",
  source: {
    credential: "own",
    ended: "refused",
    read: "Dispatch read",
    request: "GET /api/v1/agents/{session_id}/messages",
  },
  time: "2026-12-13, before 07:02Z",
};
const ASK_THREAD: Read = {
  encoding: BROWSER_FORM_DECODED,
  limits:
    "Only the 37 asks whose answers the request log holds at 100,000 B or more were read: a longer thread on an ask answered under that was not read. The thread is still growing: a read eight minutes earlier held 390 replies.",
  record: WINDOW_SIZING,
  scope: `one ask's whole thread, read once: the ask with the most replies among the 37 asks whose answers the request log holds at 100,000 B or more, ${WINDOW}`,
  source: {
    credential: "own",
    ended: "complete",
    read: "Dispatch read",
    request: "GET /api/v1/asks/{id}",
  },
  time: "2026-12-18T06:02:11Z",
};
const ASK_WIRE: Read = {
  encoding: BROWSER_FORM,
  limits:
    "The log counts wire bytes alone. The largest read of the route by any caller, 632,051 B, is an identity form, not this unit.",
  record: WINDOW_SIZING,
  scope: `the request log's browser reads of the route at 100,000 B or more, ${WINDOW}`,
  source: {
    credential: "own",
    ended: "complete",
    read: "request log",
    request: "bytes of browser reads of GET /api/v1/asks/{id}",
  },
  time: "2026-12-18T05:05:14.869Z",
};

/**
 * Production's figures, the one table the production seed grows to: each list in each unit, the
 * longest thread of each kind whose history is one thread, in replies, and the largest spec and
 * decision document, in sections and in text bytes, each with its provenance; one a read could not
 * give is unknown with that read and its reason, and is never a target. The seed writes each
 * kind's second row to its known figures, and its documents to the larger of 120 sections and
 * either document figure, each to its text figure in bytes.
 */
const SIZING = {
  documents: {
    decisions: from(DECISION_DOCUMENTS, "sections", "measured", 22),
    decisionsText: from(DECISION_DOCUMENTS, "text", "measured", 726_820),
    spec: from(SPECS, "sections", "measured", 84),
    specText: from(SPECS, "text", "measured", 1_010_766),
  },
  lists: {
    agents: {
      decoded: unknownFrom(
        AGENT_LIST,
        "decoded",
        "the route answered 403 OAUTH_SCOPE_REQUIRED to the session's own Dispatch credential: it needs a person's scope, and no other identity or person's grant may be used"
      ),
      items: from(AGENT_THREADS, "items", "lower bound", 385),
      plain: from(AGENT_PLAIN, "plain", "measured", 329_033),
      roots: from(AGENT_THREADS, "roots", "reconstructed", 47),
      wire: from(AGENT_WIRE, "wire", "measured", 291_381),
    },
    ask: {
      decoded: from(ASK_THREAD, "decoded", "measured", 1_737_570),
      items: from(ASK_THREAD, "items", "measured", 391),
      wire: from(ASK_WIRE, "wire", "measured", 297_814),
    },
    documentComments: {
      decoded: from(DOCUMENT_LISTS, "decoded", "measured", 1_257_619),
      items: from(DOCUMENT_LISTS, "items", "measured", 282),
      roots: from(DOCUMENT_LISTS, "roots", "measured", 110),
      wire: from(DOCUMENT_LIST, "wire", "measured", 183_297),
    },
    issueComments: {
      decoded: from(ISSUE_LISTS, "decoded", "measured", 46_712_158),
      items: from(ISSUE_LISTS, "items", "measured", 3_936),
      roots: from(ISSUE_LISTS, "roots", "measured", 1_445),
      wire: from(ISSUE_LIST, "wire", "measured", 13_579_200),
    },
    messages: {
      decoded: from(MESSAGE_LIST, "decoded", "measured", 3_189_897),
      items: from(MESSAGE_LISTS, "items", "measured", 1_023),
      plain: from(MESSAGE_PLAIN, "plain", "measured", 1_473_161),
      roots: from(MESSAGE_LISTS, "roots", "measured", 1_023),
      wire: from(MESSAGE_LIST, "wire", "measured", 633_116),
    },
  },
  threads: {
    agent: from(LONGEST_CONVERSATION, "replies", "measured", 91),
    "answered-ask": from(ASK_THREAD, "replies", "measured", 391),
    approval: from(ANSWERED_ASKS, "replies", "measured", 47),
    decision: from(ANSWERED_ASKS, "replies", "measured", 299),
    "decision-reply": from(ANSWERED_ASKS, "replies", "measured", 299),
    "issue-comment": from(ISSUE_LISTS, "replies", "measured", 957),
    "issue-message": from(MESSAGE_THREADS, "replies", "measured", 857),
    "open-ask": from(OPEN_ASKS, "replies", "measured", 11),
    "retired-decision": unknownFrom(
      RETIRED_DECISIONS,
      "replies",
      "no decision among the 356 found is on a retired document, the window holds one retirement, of a document with no decision block, and a retirement before 2026-11-17 is outside the request log, so the read that would answer it is unavailable"
    ),
  },
  /** The wire bytes of a kind's longest thread read, where production gives a figure for it. */
  threadWire: {
    approval: from(ANSWERED_ASKS_ON_THE_WIRE, "wire", "measured", 235_026),
    decision: from(ANSWERED_ASKS_ON_THE_WIRE, "wire", "measured", 447_305),
    "decision-reply": from(ANSWERED_ASKS_ON_THE_WIRE, "wire", "measured", 447_305),
  },
} as const satisfies {
  readonly documents: Record<"spec" | "decisions" | "specText" | "decisionsText", SizingFigure>;
  readonly lists: Record<keyof PressSeed["lists"], ListTarget>;
  readonly threads: Record<ThreadFigureKind, SizingFigure>;
  readonly threadWire: Partial<Record<ThreadFigureKind, SizingFigure>>;
};

/** The larger of `otherwise`, what the seed writes with no figure, and `figure`'s value. */
function atLeast(figure: SizingFigure | undefined, otherwise: number): number {
  return Math.max(otherwise, figure?.value ?? 0);
}

interface Shape {
  /** The sections of each generated document: a heading, a paragraph and a three-item list. */
  readonly sections: number;
  /** The issue's comment list. */
  readonly issueComments: ListTarget;
  /** The project document's comment list, to production's largest document list. */
  readonly documentComments: ListTarget;
  readonly messages: ListTarget;
  /** Alice's read of her conversations with the session. */
  readonly agents: ListTarget;
  /** The session's earlier conversations with alice, each taken as a live turn and dismissed by
   *  alice, so none is a row: more than the `AGENT_READ_WINDOW` that alice's read of them keeps
   *  whatever their read state (`listAgentMessages`), so that one of her two threads is older than
   *  all of them and the read holds it only while it is unread. */
  readonly earlierConversations: number;
  /** The second answered ask's thread, as `GET /api/v1/asks/{id}` answers it. */
  readonly ask: ListTarget;
  /** Each kind's figure of its longest thread, which its second row is written to. */
  readonly threads: Partial<Record<ThreadFigureKind, SizingFigure>>;
  /** Each kind's figure of its longest thread read on the wire, where production gives one. */
  readonly threadWire: Partial<Record<ThreadFigureKind, SizingFigure>>;
  /** The largest spec's and decision document's figures, in sections and in text bytes. */
  readonly documents: Partial<
    Record<"spec" | "decisions" | "specText" | "decisionsText", SizingFigure>
  >;
}

const SHAPES: Readonly<Record<SeedSize, Shape>> = {
  production: {
    ...SIZING.lists,
    documents: SIZING.documents,
    earlierConversations: 55,
    sections: atLeast(SIZING.documents.decisions, atLeast(SIZING.documents.spec, 120)),
    threadWire: SIZING.threadWire,
    threads: SIZING.threads,
  },
  small: {
    agents: {},
    ask: {},
    documentComments: {},
    documents: {},
    earlierConversations: 2,
    issueComments: {},
    messages: {},
    sections: 12,
    threadWire: {},
    threads: {},
  },
};

/** No list takes more rounds of filler than this to reach its target. */
const ROUNDS = 60;

const SENTENCES = [
  "The first reading took the whole list at once, and the second keeps only what the page draws.",
  "Nothing about the stored rows changes, so a reader on the build before sees the same thread.",
  "Each step ran twice, once with the cache warm and once from a cold start of the server.",
  "A retry after a refused write lands on the same row, since the key is the write's own.",
  "What the reader sees does not move while the rest of the list is drawn below it.",
  "The change keeps every route the deployed clients read, so no rollout needs both sides at once.",
  "The log of the run is kept beside the branch, so the reading can be checked again later.",
  "A person who opened the page before the change keeps the page they had until they reload it.",
] as const;

function nth<T>(list: readonly T[], index: number): T {
  const entry = list[index % list.length];
  if (entry === undefined) throw new Error("an empty list has no entry");
  return entry;
}

/** 4,096 made-up words of two or three syllables. */
const WORDS = Array.from({ length: 4_096 }, (_, index) => {
  const syllables = ["ba", "de", "ki", "lo", "mu", "na", "pe", "ri", "so", "tu", "va", "ze"];
  const word = [index % 12, Math.floor(index / 12) % 12, Math.floor(index / 144) % 12]
    .slice(0, index % 3 === 0 ? 2 : 3)
    .map((at) => nth(syllables, at))
    .join("");
  return `${word}${Math.floor(index / 1_728) || ""}`;
});

/** `count` made-up words drawn from `WORDS` by a generator seeded with `seed`, so every run writes
 *  the same text: text that compresses about as people's text does, where a few repeated sentences
 *  compress many times further. */
function prose(seed: number, count: number): string {
  let state = (seed * 2_654_435_761) >>> 0 || 1;
  const words: string[] = [];
  for (let index = 0; index < count; index += 1) {
    state = (Math.imul(state, 1_103_515_245) + 12_345) >>> 0;
    words.push(nth(WORDS, state >>> 20));
  }
  return words.join(" ");
}

/** The sentence a comment anchors to in section `section` of the document tagged `tag`. */
function anchorText(tag: string, section: number): string {
  return `Anchor ${section} of the ${tag} holds this line`;
}

/** A long document: `sections` sections of a heading, a paragraph that holds the section's anchor
 *  text, made-up words (`prose`) where the document must reach `bytes` of text, and a list with
 *  inline code, with `middle` (if given) after the middle section. */
function longDocument(
  title: string,
  tag: string,
  sections: number,
  middle: readonly string[] = [],
  bytes = 0
): string {
  const written = (words: number) => {
    const blocks = [`# ${title}`];
    for (let section = 0; section < sections; section += 1) {
      blocks.push(
        `## Part ${section + 1}`,
        `${anchorText(tag, section)}. ${nth(SENTENCES, section)} ${nth(SENTENCES, section + 3)}`,
        ...(words === 0 ? [] : [prose(section, words)]),
        [
          `- \`bun run build:web\` passes with ${(section % 7) + 2} warnings that were there before.`,
          `- The read answers in ${100 + (section % 9) * 25} ms, against ${300 + (section % 5) * 50} ms before.`,
          `- The [run log](https://example.com/runs/${section}) names no new failure.`,
        ].join("\n")
      );
      if (section === Math.floor(sections / 2) && middle.length > 0) blocks.push(middle.join("\n"));
    }
    return `${blocks.join("\n\n")}\n`;
  };
  let words = 0;
  let text = written(words);
  // Each round adds about what is left, at a few bytes a made-up word, so it ends in a few rounds.
  while (Buffer.byteLength(text) < bytes) {
    words += Math.ceil((bytes - Buffer.byteLength(text)) / sections / 12) + 1;
    text = written(words);
  }
  return text;
}

/** A comment or message body: an opening sentence, `paragraphs` paragraphs of about 1,100
 *  characters of made-up words, a list and a closing sentence. */
function commentBody(number: number, paragraphs = 2): string {
  const opening = `Note ${number}: ${nth(SENTENCES, number)}`;
  const list = [
    `- \`go test ./internal/dispatch/api\` passes, with ${(number % 7) + 2} warnings.`,
    `- The page answers in ${100 + (number % 9) * 25} ms on the pod.`,
    `- The [run log](https://example.com/runs/${number}) names no new failure.`,
  ].join("\n");
  const text = Array.from({ length: paragraphs }, (_, at) => prose(number * 8 + at, 160));
  return `${opening}\n\n${text.join("\n\n")}\n\n${list}\n\n${nth(SENTENCES, number + 4)}\n`;
}

/** One GET of `path` as the cookie's person, with `headers`: its status, its body's bytes as they
 *  came, and their encoding. */
function get(
  url: URL,
  headers: Record<string, string>
): Promise<{ status: number; bytes: Buffer; encoding: string | undefined }> {
  const { promise, resolve, reject } = Promise.withResolvers<{
    status: number;
    bytes: Buffer;
    encoding: string | undefined;
  }>();
  request(url, { headers }, (response) => {
    const chunks: Buffer[] = [];
    response.on("data", (chunk: Buffer) => chunks.push(chunk));
    response.on("error", reject);
    response.on("end", () =>
      resolve({
        bytes: Buffer.concat(chunks),
        encoding: response.headers["content-encoding"],
        status: response.statusCode ?? 0,
      })
    );
  })
    .on("error", reject)
    .end();
  return promise;
}

/** How a list counts what it holds. */
type Counted = (body: unknown) => { items: number; roots: number };

/** A flat comment list: each comment, and each that answers no comment and no ask. */
const commentCount: Counted = (body) => {
  const comments = body as { reply_to?: string | null; ask_id?: string | null }[];
  return {
    items: comments.length,
    roots: comments.filter((comment) => !comment.reply_to && !comment.ask_id).length,
  };
};
/** A message list, or alice's conversations: each root with its replies. */
const threadCount: Counted = (body) => {
  const threads = body as { replies?: unknown[] }[];
  return {
    items: threads.reduce((total, thread) => total + 1 + (thread.replies?.length ?? 0), 0),
    roots: threads.length,
  };
};
/** An ask's thread: its replies. */
const askCount: Counted = (body) => ({
  items: (body as { replies?: unknown[] }).replies?.length ?? 0,
  roots: 1,
});

/** Reads `path` as the web app does and as a plain client does, and measures it (`ListSize`). */
async function measure(
  path: string,
  cookie: string,
  baseURL: string,
  counted: Counted
): Promise<{ size: ListSize; body: unknown }> {
  const url = new URL(path, baseURL);
  const [browser, plain] = await Promise.all([
    get(url, { "Accept-Encoding": "gzip", Cookie: cookie, "Dispatch-Trees": "1" }),
    get(url, { "Accept-Encoding": "identity", Cookie: cookie }),
  ]);
  if (browser.status !== 200 || plain.status !== 200) {
    throw new Error(`GET ${path} answered ${browser.status} and ${plain.status}`);
  }
  const decoded = browser.encoding === "gzip" ? gunzipSync(browser.bytes) : browser.bytes;
  const body: unknown = JSON.parse(decoded.toString("utf8"));
  return {
    body,
    size: {
      decoded: decoded.byteLength,
      plain: plain.bytes.byteLength,
      wire: browser.bytes.byteLength,
      ...counted(body),
    },
  };
}

/** The units in which `size` is under `target`'s known figure. */
function short(size: ListSize, target: ListTarget): string[] {
  return (Object.keys(target) as (keyof ListSize)[]).filter(
    (unit) => size[unit] < (target[unit]?.value ?? 0)
  );
}

/** Writes `round` after round of filler until the list at `path` is at least `target`'s known
 *  figure in each unit, measuring it after each round (`prepare` runs before each measurement). */
async function grow(
  path: string,
  cookie: string,
  baseURL: string,
  counted: Counted,
  target: ListTarget,
  round: (number: number) => Promise<unknown>,
  prepare: (body: unknown) => Promise<unknown> = async () => undefined
): Promise<{ size: ListSize; body: unknown }> {
  const measured = async () => {
    await prepare((await measure(path, cookie, baseURL, counted)).body);
    return measure(path, cookie, baseURL, counted);
  };
  let list = await measured();
  for (let number = 0; short(list.size, target).length > 0; number += 1) {
    if (number >= ROUNDS) {
      const figures = Object.entries(target).map(([unit, figure]) => `${unit} ${figure?.value}`);
      throw new Error(
        `${number} rounds leave ${path} at ${JSON.stringify(list.size)}, under ${figures.join(", ")} in ${short(list.size, target).join(", ")}`
      );
    }
    await round(number);
    list = await measured();
  }
  return list;
}

/** Waits for alice's Inbox to list every row in `ids`: her questions from `GET /api/v1/inbox`, her
 *  thread rows from `GET /api/v1/me/replies`. */
async function awaitRows(ids: readonly string[]): Promise<void> {
  const deadline = Date.now() + 60_000;
  for (;;) {
    const threads = (await listMyReplies({ kind: ["reply", "agent"], state: "inbox" })).rows ?? [];
    const listed = new Set([
      ...(await getInbox()).map((row) => row.id),
      ...threads.map((row) =>
        row.kind === "agent" ? agentRowId(row.thread_id) : replyRowId(row.thread_id)
      ),
    ]);
    const missing = ids.filter((id) => !listed.has(id));
    if (missing.length === 0) return;
    if (Date.now() > deadline) throw new Error(`the Inbox does not list ${missing.join(", ")}`);
    await pause(500);
  }
}

/** Dismisses, as alice, each Agent row her Inbox lists whose root is in `roots`, carrying what
 *  each row answered, and returns how many it dismissed. */
async function dismissAgentRows(roots: ReadonlySet<string>): Promise<number> {
  const rows = ((await listMyReplies({ kind: ["agent"], limit: 200, state: "inbox" })).rows ?? [])
    .map(inboxThreadRow)
    .flatMap((row) => (row.kind === "agent" && roots.has(row.thread_id) ? [row] : []));
  if (rows.length === 0) return 0;
  const { dismissed } = await dismissInbox({
    seen_replies: Object.fromEntries(
      rows.map((row) => [
        agentRowId(row.thread_id),
        { newest_reply: row.reply.id, unread_replies: row.unread_reply_ids },
      ])
    ),
    threads: rows.map((row) => agentRowId(row.thread_id)),
  });
  if (dismissed !== rows.length) {
    throw new Error(`dismissing ${rows.length} earlier conversations' rows changed ${dismissed}`);
  }
  return dismissed;
}

/** Waits for alice's Inbox page, opened as the press opens it, to draw each row in `ids`, and fails
 *  naming each it has not drawn after 60 s: the list draws a group's rows a page at a time, so a
 *  listed row (`awaitRows`) past its group's first page is one the press cannot click. */
async function awaitDrawn(
  context: BrowserContext,
  baseURL: string,
  ids: readonly string[]
): Promise<void> {
  const page = await context.newPage();
  try {
    // At a phone's width the page draws no reading pane, so it opens no row and marks none read.
    await page.setViewportSize({ height: 844, width: 390 });
    await page.goto(new URL("/?assignee=everyone", baseURL).href);
    const deadline = Date.now() + 60_000;
    for (;;) {
      const drawn = new Set(
        await page.$$eval("[data-inbox-row]", (found) =>
          found.map((row) => row.getAttribute("data-inbox-row") ?? "")
        )
      );
      const missing = ids.filter((id) => !drawn.has(id));
      if (missing.length === 0) return;
      if (Date.now() > deadline) {
        throw new Error(`alice's Inbox page does not draw the pressed rows ${missing.join(", ")}`);
      }
      await pause(500);
    }
  } finally {
    await page.close();
  }
}

async function awaitDecisionAsks(blocks: readonly string[]): Promise<string[]> {
  const deadline = Date.now() + 60_000;
  for (;;) {
    const rows = await getInbox();
    const asks = blocks.flatMap((block) => {
      const found = rows.find((row) => row.block_id === block);
      return found === undefined ? [] : [found.id];
    });
    if (asks.length === blocks.length) return asks;
    if (Date.now() > deadline) {
      throw new Error(`the decision blocks ${blocks.join(", ")} opened no asks`);
    }
    await pause(500);
  }
}

type CommentInput = {
  body: string;
  reply_to?: string;
  anchor?: { artifact: string; quote: string };
};

/** A comment thread alice wrote (her root, optionally anchored) with the session's `replies`, one
 *  after another: every comment ID of it, root first. */
async function aliceThread(
  write: (input: CommentInput, asAgent: boolean) => Promise<{ id: string }>,
  body: string,
  replies: readonly string[],
  anchor?: { artifact: string; quote: string }
): Promise<string[]> {
  const root = await write({ body, ...(anchor === undefined ? {} : { anchor }) }, false);
  const ids = [root.id];
  for (const reply of replies) ids.push((await write({ body: reply, reply_to: root.id }, true)).id);
  return ids;
}

/** The ID of every message of alice's conversation with the session that `root` starts, root
 *  first, as `GET /api/v1/agents/{session}/messages` answers it. */
async function agentThreadMembers(root: string): Promise<string[]> {
  const conversations = (await listAgentMessages(THREAD_SESSION.session_id)) as unknown as {
    message: { id: string };
    replies?: { id: string }[];
  }[];
  const found = conversations.find((entry) => entry.message.id === root);
  if (found === undefined) throw new Error(`the session's conversations hold no root ${root}`);
  return [root, ...(found.replies ?? []).map((reply) => reply.id)];
}

const threadDrawn = (id: string) => pressResultSelector(id, "thread");
const askDrawn = (id: string) => pressResultSelector(id, "ask");

export async function seedInboxOpenPress(
  context: BrowserContext,
  baseURL: string,
  size: SeedSize
): Promise<PressSeed> {
  const shape = SHAPES[size];
  await signIn(context, "alice");
  const cookie = (await context.cookies())
    .map((entry) => `${entry.name}=${entry.value}`)
    .join("; ");
  await setLiveSessions([THREAD_SESSION]);
  await createProject({ key: PROJECT, name: "Inbox open press" });
  const specText = longDocument(
    "Press spec",
    "spec",
    shape.sections,
    [],
    atLeast(shape.documents.specText, 0)
  );
  const issue = await createIssue({
    assignee: "alice",
    force: true,
    project: PROJECT,
    spec: specText,
    title: "An issue as large as the largest pressed in production",
  });
  /** Each kind's growth under its ask `id`: the session's replies, more at a time and longer than
   *  a thread reply, until the ask's read holds `kind`'s figures in replies and on the wire. */
  const growAsk = (id: string, kind: ThreadFigureKind, base: number) =>
    grow(
      `/api/v1/asks/${id}`,
      cookie,
      baseURL,
      askCount,
      { items: shape.threads[kind], wire: shape.threadWire[kind] },
      (round) =>
        tenAtATime(20, (index) =>
          createComment(
            issue.key,
            { ask_id: id, body: commentBody(base + round * 20 + index, 3) },
            asSession()
          )
        )
    );
  const key = issue.key;
  const onIssue = (input: CommentInput, asAgent: boolean) =>
    createComment(key, input, asAgent ? asSession() : {});
  // The anchored threads of a document: one near its start, one near its end.
  const anchoredSections = [ANCHOR_REACH - 1, shape.sections - ANCHOR_REACH];

  // Alice's own threads first, so the filler after them is newer, as a busy issue's is.
  const issueThreads = [
    await aliceThread(onIssue, commentBody(9_000), ["Reply 1 from the session."]),
    await aliceThread(
      onIssue,
      commentBody(9_001),
      Array.from({ length: atLeast(shape.threads["issue-comment"], 1) }, (_, index) =>
        commentBody(60_000 + index)
      )
    ),
  ];
  const specThreads = await Promise.all(
    anchoredSections.map((section) =>
      aliceThread(onIssue, commentBody(9_100 + section), [`Reply on part ${section + 1}.`], {
        artifact: "spec",
        quote: anchorText("spec", section),
      })
    )
  );
  const answeredAsks = await Promise.all(
    [0, 1].map((index) =>
      seedAskThread(key, `Which way does part ${index + 1} go?`, `Noted, part ${index + 1}.`)
    )
  );
  const [, longAsk] = answeredAsks;
  if (longAsk === undefined) throw new Error("the seed answered no second ask");
  const ask = await grow(`/api/v1/asks/${longAsk}`, cookie, baseURL, askCount, shape.ask, (round) =>
    tenAtATime(50, (index) =>
      createComment(
        key,
        { ask_id: longAsk, body: commentBody(70_000 + round * 50 + index) },
        asSession()
      )
    )
  );
  const messageThreads: string[][] = [];
  for (const index of [0, 1]) {
    const root = await createMessage(key, { body: commentBody(9_200 + index) });
    const thread = [root.id];
    const replies = index === 0 ? 1 : atLeast(shape.threads["issue-message"], 1);
    for (let reply = 0; reply < replies; reply += 1) {
      const body = reply === 0 ? `Message reply ${index + 1}.` : commentBody(80_000 + reply);
      thread.push((await createMessage(key, { body, in_reply_to: root.id }, asSession())).id);
    }
    messageThreads.push(thread);
  }
  const messages = await grow(
    `/api/v1/issues/${encodeURIComponent(key)}/messages`,
    cookie,
    baseURL,
    threadCount,
    shape.messages,
    (round) =>
      tenAtATime(100, async (index) => {
        const number = round * 100 + index;
        const root = await createMessage(key, { body: commentBody(5_000 + number) }, asSession());
        await createMessage(
          key,
          { body: commentBody(50_000 + number), in_reply_to: root.id },
          asSession()
        );
      })
  );
  const openAsks = await Promise.all(
    [0, 1].map(async (index) => {
      const opened = await createAsk(
        key,
        {
          options: [{ label: "Ship" }, { label: "Hold" }],
          question: `Does part ${index + 3} ship this week? ${nth(SENTENCES, index)}`,
        },
        asSession()
      );
      const comments = index === 0 ? 1 : atLeast(shape.threads["open-ask"], 1);
      await tenAtATime(comments, (comment) =>
        createComment(
          key,
          {
            ask_id: opened.id,
            body: commentBody(comment === 0 ? 9_300 + index : 90_000 + comment),
          },
          asSession()
        )
      );
      return opened.id;
    })
  );

  // Two of every five filler roots take a reply. An issue's filler comment is longer than a
  // thread's, so that its list reaches production's largest in bytes near its count; a
  // document's is a thread's length, since a document's margin holds at most 1 MiB of comment
  // text, and its rounds are smaller, so that its list stops near its own targets.
  const commentRound =
    (
      write: (input: CommentInput) => Promise<{ id: string }>,
      base: number,
      roots: number,
      paragraphs: number
    ) =>
    (round: number) =>
      tenAtATime(roots, async (index) => {
        const number = base + round * roots + index;
        const root = await write({ body: commentBody(number, paragraphs) });
        if (number % 5 < 2) {
          await write({ body: commentBody(number + 500_000, paragraphs), reply_to: root.id });
        }
      });
  const issueComments = await grow(
    `/api/v1/issues/${encodeURIComponent(key)}/comments`,
    cookie,
    baseURL,
    commentCount,
    shape.issueComments,
    commentRound((input) => createComment(key, input, asSession()), 100_000, 200, 6)
  );

  // A project document with anchored threads and threads on no anchor.
  const document = await createProjectDocument(PROJECT, {
    content: longDocument("Press runbook", "runbook", shape.sections),
    name: "press-runbook.md",
  });
  const documentId = document.artifact.id;
  const slug = document.artifact.slug;
  const onDocument = (input: CommentInput, asAgent: boolean) =>
    createArtifactComment(documentId, input, asAgent ? asSession() : {});
  const documentThreads = await Promise.all(
    anchoredSections.map((section) =>
      aliceThread(onDocument, commentBody(9_400 + section), [`Runbook reply ${section + 1}.`], {
        artifact: slug,
        quote: anchorText("runbook", section),
      })
    )
  );
  const unanchoredThreads = await Promise.all(
    [0, 1].map((index) =>
      aliceThread(onDocument, commentBody(9_500 + index), [`Runbook note reply ${index + 1}.`])
    )
  );
  // The document's filler, its roots anchored across its sections.
  let anchored = 0;
  const documentComments = await grow(
    `/api/v1/artifacts/${documentId}/comments`,
    cookie,
    baseURL,
    commentCount,
    shape.documentComments,
    commentRound(
      (input) => {
        anchored += 1;
        return createArtifactComment(
          documentId,
          input.reply_to === undefined
            ? {
                ...input,
                anchor: { artifact: slug, quote: anchorText("runbook", anchored % shape.sections) },
              }
            : input,
          asSession()
        );
      },
      300_000,
      25,
      2
    )
  );

  // Alice's older conversation with the session, then the session's earlier conversations, each
  // moved after it and read by alice, until her read of them is as large as production's largest,
  // then her newer conversation. Both of hers stay unread.
  const conversation = (index: number, replies: number) =>
    seedAgentThread({
      body: `Agent question ${index + 1}: ${nth(SENTENCES, index)}`,
      replies: Array.from({ length: replies }, (_, reply) =>
        commentBody(32_000 + index * 1_000 + reply)
      ),
    });
  const olderConversation = await conversation(1, atLeast(shape.threads.agent, 2));
  const earlier = await tenAtATime(shape.earlierConversations, (index) =>
    seedAcceptedSend({ body: commentBody(30_000 + index), reply: commentBody(31_000 + index) })
  );
  const earlierRoots = new Set(earlier);
  const agents = await grow(
    `/api/v1/agents/${encodeURIComponent(THREAD_SESSION.session_id)}/messages`,
    cookie,
    baseURL,
    threadCount,
    shape.agents,
    (round) =>
      tenAtATime(earlier.length, (index) =>
        replyToMessageDelivery(
          nth(earlier, index),
          { attempt: 1, body: commentBody(40_000 + round * 1_000 + index) },
          sessionActor(),
          { followUp: true }
        )
      ),
    async (body) => {
      const unread = (body as { message: { id: string }; replies?: { id: string }[] }[])
        .filter((entry) => earlierRoots.has(entry.message.id))
        .flatMap((entry) => (entry.replies ?? []).map((reply) => reply.id));
      if (unread.length > 0) {
        await putAgentState(THREAD_SESSION.session_id, { read_replies: unread });
      }
    }
  );
  // A reply to a send the session took as a turn is an Agent row of the sender's Inbox. These
  // conversations stand for ones alice has handled and hold no pressed row, so she dismisses their
  // rows: every pressed row stays in the first page of its group (`awaitDrawn` holds that), and her
  // read of the conversations is as it was. It follows the last round, since a session reply
  // brings a dismissed row back.
  await dismissAgentRows(earlierRoots);
  // Her older conversation's place in that read, which orders its roots by their last activity:
  // past the newest `AGENT_READ_WINDOW`, the read holds it only while it is unread.
  const olderAt = (agents.body as { message: { id: string } }[]).findIndex(
    (entry) => entry.message.id === olderConversation
  );
  const agentWindow = {
    newerRoots: olderAt === -1 ? null : olderAt,
    olderOutsideNewest: olderAt >= AGENT_READ_WINDOW,
  };
  const conversations = [await conversation(0, 2), olderConversation];

  /** The session's `count` replies under the ask `id`, for a kind whose rows name no members:
   *  `seed.json` holds such a row's replies as the API reads them (`askThreads`). */
  const repliesUnder = (id: string, count: number, base: number) =>
    tenAtATime(count, (index) =>
      createComment(key, { ask_id: id, body: commentBody(base + index) }, asSession())
    );
  /** The wire bytes of each grown kind's second row's ask read, as the seed measured it. */
  const threadWire: Partial<Record<ThreadFigureKind, number>> = {};

  // The approval request of the spec, and a decision block in a long document of the issue.
  const approval = withOpenedAsk(
    await requestApproval(issue.primary_artifact_id, { summary: "The press spec." }, asSession())
  ).ask.id;
  threadWire.approval = (await growAsk(approval, "approval", 92_000)).size.wire;
  // Four decision blocks: the first two stay open as question rows; alice answers the last two,
  // and the session's reply under each makes a Reply row on a decision-block ask.
  const decisions = ["press-first", "press-second", "press-reply-first", "press-reply-second"];
  const decisionsText = longDocument(
    "Press decisions",
    "decisions",
    shape.sections,
    [
      ...decisionBlock(nth(decisions, 0), "Which reading ships first?", ["The list", "The thread"]),
      ...decisionBlock(nth(decisions, 1), "Which reading ships second?", [
        "The list",
        "The thread",
      ]),
      ...decisionBlock(nth(decisions, 2), "Which list ships first?", ["The short", "The long"]),
      ...decisionBlock(nth(decisions, 3), "Which list ships second?", ["The short", "The long"]),
    ],
    atLeast(shape.documents.decisionsText, 0)
  );
  await createIssueArtifact(key, { content: decisionsText, name: "press-decisions.md" });
  const decisionAsks = await awaitDecisionAsks(decisions);
  threadWire.decision = (await growAsk(nth(decisionAsks, 1), "decision", 93_000)).size.wire;
  const answeredDecisions = decisionAsks.slice(2);
  const decisionReplies = new Map<string, string[]>();
  for (const [index, id] of answeredDecisions.entries()) {
    await answerAsk(id, { expected_edited_at: null, selected: ["The short"] });
    const reply = await createComment(
      key,
      { ask_id: id, body: `Noted, list ${index + 1} ships short.` },
      asSession()
    );
    if (index === 0) {
      decisionReplies.set(id, [reply.id]);
      continue;
    }
    // The thread as its read answers it, oldest first, which replies written many at a time need
    // for their order.
    const grown = await growAsk(id, "decision-reply", 94_000);
    threadWire["decision-reply"] = grown.size.wire;
    const read = grown.body as { replies?: { id: string }[] };
    decisionReplies.set(
      id,
      (read.replies ?? []).map((each) => each.id)
    );
  }
  // The approval request of the spec makes a second approval-request row impossible on one
  // document; the second row of the kind is the same row, pressed again after another.
  const approvalRows: readonly [PressRow, PressRow] = [
    { drawn: askDrawn(approval), row: approval },
    { drawn: askDrawn(approval), row: approval },
  ];

  // The asks open before the retirement, since the block index writes nothing for a retired
  // document.
  const retiredDecisions = ["press-retired-first", "press-retired-second"];
  const retiredText = longDocument(
    "Press retired decisions",
    "retired-decisions",
    shape.sections,
    [
      "## Verdict",
      "",
      "Retained questions must open without a live document room.",
      "",
      "## Risk 0, a question left waiting on a refused room",
      "",
      "- **Early warning:** the selected question never completes.",
      "- **Prevention:** resolve the question from authoritative document facts.",
      "",
      "## What a world-class implementation looks like",
      "",
      "The current question and its eligible actions remain available.",
      "",
      "## The smallest first slice that proves the model",
      "",
      "Open both questions after the server retires their document.",
      "",
      "## Questions retained after retirement",
      "",
      ...decisionBlock(nth(retiredDecisions, 0), "Which retained reading ships first?", [
        "The list",
        "The thread",
      ]),
      ...decisionBlock(nth(retiredDecisions, 1), "Which retained reading ships second?", [
        "The list",
        "The thread",
      ]),
    ],
    atLeast(shape.documents.decisionsText, 0)
  );
  const retiredDocument = await createIssueArtifact(key, {
    content: retiredText,
    name: "press-retired-questions.md",
  });
  const retiredDecisionAsks = await awaitDecisionAsks(retiredDecisions);
  await repliesUnder(
    nth(retiredDecisionAsks, 1),
    atLeast(shape.threads["retired-decision"], 0),
    96_000
  );
  // Each decision's result by its own block, so the base's question is part of it from the
  // block's insertion, before the card portals in.
  const blockOf = new Map([
    ...decisionAsks.map((ask, index) => [ask, nth(decisions, index)] as const),
    ...retiredDecisionAsks.map((ask, index) => [ask, nth(retiredDecisions, index)] as const),
  ]);
  const decisionDrawn = (id: string) => pressResultSelector(id, "ask", blockOf.get(id));
  const conversionRoute = "/api/v1/issues/{key}/artifacts/{slug}/premortem-convert";
  const conversion: Body<typeof conversionRoute, "post"> = {
    prevented_by: [
      { checks: [], reason: "This seed opens the retained questions, not a check.", risk: 0 },
    ],
  };
  const conversionPath = routeUrl(conversionRoute, { key, slug: retiredDocument.artifact.slug });
  // The pre-mortem conversion is the one route that retires a document, and `e2e/api.ts` holds
  // no wrapper of it.
  const converted = await fetch(new URL(conversionPath, baseURL), {
    body: JSON.stringify(conversion),
    headers: {
      "Content-Type": "application/json",
      Cookie: cookie,
      Origin: new URL(baseURL).origin,
    },
    method: "POST",
  });
  if (!converted.ok) {
    throw new Error(`POST ${conversionPath} failed: ${converted.status} ${await converted.text()}`);
  }

  // The decoy, written last.
  const decoyIssue = await createIssue({ project: PROJECT, title: "A small decoy" });
  const decoy = await aliceThread(
    (input, asAgent) => createComment(decoyIssue.key, input, asAgent ? asSession() : {}),
    "A small thread the Inbox opens at.",
    ["The decoy's reply."]
  );
  const [decoyRoot] = decoy;
  if (decoyRoot === undefined) throw new Error("the decoy has no root");

  const members: Record<string, readonly string[]> = {};
  /** The two rows of a kind, each drawn as `drawn` of its first ID; a thread's IDs are its
   *  members, root first. */
  const pair = (
    entries: readonly (readonly string[])[],
    toRow: (id: string) => string,
    drawn: (id: string) => string,
    thread: boolean
  ): readonly [PressRow, PressRow] => {
    const [first, second] = entries.map((ids) => {
      const [head] = ids;
      if (head === undefined) throw new Error("a row with no ID");
      if (thread) members[toRow(head)] = ids;
      return { drawn: drawn(head), row: toRow(head) };
    });
    if (first === undefined || second === undefined) throw new Error("a kind needs two rows");
    return [first, second];
  };
  const own = (id: string) => id;
  const conversationMembers = await Promise.all(conversations.map(agentThreadMembers));
  const rows: Record<PressKind, readonly [PressRow, PressRow]> = {
    agent: pair(conversationMembers, agentRowId, threadDrawn, true),
    // `seedAskThread` answers the ask's ID alone, so an ask's thread names no members.
    "answered-ask": pair(
      answeredAsks.map((id) => [id]),
      replyRowId,
      threadDrawn,
      false
    ),
    approval: approvalRows,
    decision: pair(
      decisionAsks.slice(0, 2).map((id) => [id]),
      own,
      decisionDrawn,
      false
    ),
    "decision-reply": pair(
      answeredDecisions.map((id) => [id]),
      replyRowId,
      decisionDrawn,
      false
    ),
    "document-comment": pair(documentThreads, replyRowId, threadDrawn, true),
    "issue-comment": pair(issueThreads, replyRowId, threadDrawn, true),
    "issue-message": pair(messageThreads, replyRowId, threadDrawn, true),
    "open-ask": pair(
      openAsks.map((id) => [id]),
      own,
      askDrawn,
      false
    ),
    "retired-decision": pair(
      retiredDecisionAsks.map((id) => [id]),
      own,
      decisionDrawn,
      false
    ),
    "spec-comment": pair(specThreads, replyRowId, threadDrawn, true),
    "unanchored-document-comment": pair(unanchoredThreads, replyRowId, threadDrawn, true),
  };
  // A decision-reply's thread is its ask's replies, which have no root.
  for (const [ask, replies] of decisionReplies) members[replyRowId(ask)] = replies;
  members[replyRowId(decoyRoot)] = decoy;
  const pressed = Object.values(rows).flatMap((entries) => entries.map((entry) => entry.row));
  await awaitRows([replyRowId(decoyRoot), ...pressed]);
  await awaitDrawn(context, baseURL, pressed);
  const anchors = (kind: "spec-comment" | "document-comment") =>
    Object.fromEntries(rows[kind].map(({ row }, index) => [row, nth(anchoredSections, index)]));
  return {
    agentWindow,
    anchors: { projectDocument: anchors("document-comment"), spec: anchors("spec-comment") },
    decoy: { drawn: threadDrawn(decoyRoot), row: replyRowId(decoyRoot) },
    documentId,
    documents: {
      figures: shape.documents,
      sections: shape.sections,
      text: {
        decisions: Buffer.byteLength(decisionsText),
        retiredDecisions: Buffer.byteLength(retiredText),
        spec: Buffer.byteLength(specText),
      },
    },
    issue: key,
    lists: {
      agents: { size: agents.size, target: shape.agents },
      ask: { size: ask.size, target: shape.ask },
      documentComments: { size: documentComments.size, target: shape.documentComments },
      issueComments: { size: issueComments.size, target: shape.issueComments },
      messages: { size: messages.size, target: shape.messages },
    },
    members,
    rows,
    size,
    threads: Object.fromEntries(
      THREAD_FIGURE_KINDS.map((kind) => [
        kind,
        {
          figure: shape.threads[kind],
          row: rows[kind][1].row,
          ...(shape.threadWire[kind] === undefined || threadWire[kind] === undefined
            ? {}
            : { wire: { figure: shape.threadWire[kind], size: threadWire[kind] } }),
        },
      ])
    ) as PressSeed["threads"],
  };
}

/** Alice's read marks of her threads and of her conversations with the session, as they stand:
 *  each table's rows as one JSON array. */
export interface ReaderMarks {
  readonly threads: string;
  readonly agents: string;
  readonly agentReplies: string;
}

export async function readerMarks(): Promise<ReaderMarks> {
  const [threads, agents, agentReplies] = await Promise.all([
    sql(
      "select coalesce(jsonb_agg(jsonb_build_object('thread_id', thread_id, 'read_through', read_through)), '[]') from user_threads where login = 'alice'"
    ),
    sql(
      "select coalesce(jsonb_agg(jsonb_build_object('session_id', session_id, 'read_through', read_through)), '[]') from user_agent_read where login = 'alice'"
    ),
    sql(
      "select coalesce(jsonb_agg(jsonb_build_object('session_id', session_id, 'reply_id', reply_id)), '[]') from user_agent_reply_read where login = 'alice'"
    ),
  ]);
  return { agentReplies, agents, threads };
}

/** Puts alice's read marks back to `marks`, so each first open finds its thread as unread as the
 *  seed left it. Each table is written directly, since the routes only move a mark forward
 *  (`PUT /api/v1/me/threads/{id}/read`, `PUT /api/v1/me/agents/{session_id}/state`). */
export async function restoreReaderMarks(marks: ReaderMarks): Promise<void> {
  await sql(
    `update user_threads set read_through = saved.read_through from jsonb_to_recordset(${sqlLiteral(marks.threads)}::jsonb) as saved(thread_id uuid, read_through timestamptz) where user_threads.login = 'alice' and user_threads.thread_id = saved.thread_id`,
    "delete from user_agent_read where login = 'alice'",
    `insert into user_agent_read (login, session_id, read_through) select 'alice', saved.session_id, saved.read_through from jsonb_to_recordset(${sqlLiteral(marks.agents)}::jsonb) as saved(session_id text, read_through timestamptz)`,
    "delete from user_agent_reply_read where login = 'alice'",
    `insert into user_agent_reply_read (login, session_id, reply_id) select 'alice', saved.session_id, saved.reply_id from jsonb_to_recordset(${sqlLiteral(marks.agentReplies)}::jsonb) as saved(session_id text, reply_id uuid)`
  );
}
