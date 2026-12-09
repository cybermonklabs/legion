/**
 * Going is the answer Dispatch's own server writes: a question is answered from what Dispatch
 * holds, and the answer is streamed to the browser as server-sent events. Every name, code and
 * bound of that stream is declared here once, and generated into Go (`contracts.Going*`), so the
 * server that writes a frame and the page that reads it cannot drift apart.
 *
 * The frames' shapes (`GoingDecisionEvent`, `GoingBlockEvent`, `GoingRosterEvent` and their
 * parts) are written by hand here and in Go (`going_decision.go`, `going/blocks.go`,
 * `going_reads.go`), since a frame union is no OpenAPI response.
 * `fixtures/going/` holds the two together: the server's own Go test writes each frame's data
 * there from the server's types and fails where a fixture differs from them
 * (`go test ./internal/dispatch/api -run TestTheGoingFrameFixturesAreWhatTheServerWrites -update`
 * in `packages/envoy` rewrites them), and `going.test.ts` holds every fixture to the types below
 * key for key, so a field one side gains or loses fails a test.
 */

/** The frame carrying the next piece of the answer's text, in the order the model wrote it.
 *  The text is plain text: every ASCII punctuation byte of the model's words in it is
 *  backslash-escaped, which closes markdown's own constructs, so nothing a renderer is given can
 *  become a link, an image, a tag or a code span - not by itself, and not by the end of one
 *  frame meeting the start of the next. An escape closes none of GFM's literal autolinks, which
 *  a renderer finds after it has decoded the escapes, so a word a renderer would link on its own
 *  - a `www.` host, a scheme's `://`, a `mailto:` or `xmpp:`, an address - is dropped from the
 *  answer instead, whole and however many pieces of the model's text it was written in. The one
 *  link a `text` frame carries is a time, `[5 days ago](dispatch-time:2026-11-18T11:35:00Z)`,
 *  whose target is `dispatch-time:` and an RFC 3339 time: it names no place to go, and the page
 *  draws it as its words with the full date on hover. The server passes it on whole, its words
 *  escaped, and no frame carries its `[` without its closing markup; the `item` frame is where
 *  the links of an answer to items live. A `replace` frame voids every `text` frame before it.
 *  Generated into Go as `contracts.GoingEventText`. */
export const GOING_EVENT_TEXT = "text";

/** The frame naming one thing the answer cites, so the page can link it. Its `href` is the
 *  cited item's own href, and it is the one link to an item the stream carries: the server
 *  emits the link's visible text as escaped plain text and this frame beside it. After the
 *  answer's text, the same frame names the source of each read of the run that backs the answer
 *  - a read that returned a count the answer writes, or whose rows name an issue key it writes -
 *  such as a project's progress, and the `end` frame counts it with the rest.
 *  Generated into Go as `contracts.GoingEventItem`. */
export const GOING_EVENT_ITEM = "item";

/** The frame saying the answer was cut at `GOING_ANSWER_WORD_MAX` words.
 *  Generated into Go as `contracts.GoingEventCut`. */
export const GOING_EVENT_CUT = "cut";

/** The frame saying the server did not pass the answer on as the model wrote it. `dropped` is
 *  how many pieces of it that came to: a link or image reduced to the text a reader sees of it,
 *  a dropped tag or autolink, and a word GFM would have linked on its own. A link to an item
 *  the model was given is no such change: the `item` frame carries it.
 *  Generated into Go as `contracts.GoingEventChanged`. */
export const GOING_EVENT_CHANGED = "changed";

/** The frame saying the model produced no answer text at all. An answer that kept no link is
 *  not this, and neither is one the server reduced or dropped every word of: each is shown
 *  with what it came to. Such an answer whose `end` frame counts 0 `items` rests on no source,
 *  unless it draws a block, which rests on the read that filled it.
 *  Generated into Go as `contracts.GoingEventNone`. */
export const GOING_EVENT_NONE = "none";

/** The frame saying the answer the frames before it carried is void, after some of its words had
 *  streamed: every `text`, `item`, `cut`, `changed` and `none` frame of the run before it is void,
 *  and the answer that follows, from its first word, is the one the server's check accepted or
 *  asked the model again for. The server sends it where its check refused an answer, and where
 *  the model began its answer again after words a finished model call had written, such as words
 *  written beside a read it called; a run whose voided answer had not begun to stream sends
 *  none, and a reader voids what it holds at each one.
 *  Generated into Go as `contracts.GoingEventReplace`. */
export const GOING_EVENT_REPLACE = "replace";

/** The frame saying the answer waits for the model service: the model service answered the run's
 *  model call with a 429, and the server waits out the time it named, or a second where it named
 *  none, before it makes the call again. Its data is `{"until": "<RFC 3339 UTC time>"}`, the
 *  moment that wait ends, as the wait begins, and `{}`, with no `until`, once the wait ended and
 *  the call is made again. It changes the meaning of no other frame: a reader says the answer
 *  waits for the model service until that time, and drops those words at a `wait` frame with no
 *  `until` and at any later `text`, `replace`, `none`, `block`, `end` or `error` frame.
 *  Generated into Go as `contracts.GoingEventWait`. */
export const GOING_EVENT_WAIT = "wait";

export const GOING_EVENT_END = "end";

/** The error frame ending a failed short-answer stream. Its data names an error-frame code.
 *  Background runs instead carry their state and reason in an `end` frame.
 *  Generated into Go as `contracts.GoingEventError`. */
export const GOING_EVENT_ERROR = "error";

/** The frame carrying what the decision model chose before the answer is written: the action of
 *  the catalogue, the line on top that action gives, and what the words are about. It is the
 *  stream's first frame when a decision model is configured and answered, and the stream carries
 *  none otherwise, nor for words the fast tier answers with their hit. Generated into Go as
 *  `contracts.GoingEventDecision`. */
export const GOING_EVENT_DECISION = "decision";

/** The frame carrying one typed block drawn beside the answer, filled from a read the server
 *  serves, after the answer's text frames. Generated into Go as `contracts.GoingEventBlock`. */
export const GOING_EVENT_BLOCK = "block";

/** The frame saying how fresh the roster an answer read was, written when the run read it.
 *  Generated into Go as `contracts.GoingEventRoster`. */
export const GOING_EVENT_ROSTER = "roster";

/** The error code of a run whose window (`GOING_RUN_MS`) ended while a model call waited on its
 *  reply: the model did not reply. Generated into Go as `contracts.GoingErrorAnswerDidNotArrive`. */
export const GOING_ERROR_ANSWER_DID_NOT_ARRIVE = "ANSWER_DID_NOT_ARRIVE";

/** The error-frame code of a short answer with no text model configured.
 *  A background run created or resumed without an answering model also fails with this end reason.
 *  The page explains this failure instead of offering a retry.
 *  Generated into Go as `contracts.GoingErrorNoModelConfigured`. */
export const GOING_ERROR_NO_MODEL_CONFIGURED = "NO_MODEL_CONFIGURED";

/** The end-reason prefix of a background run that cannot start or resume because its agent's
 *  configured chat quota is unavailable. The full reason is the capability's agent_unavailable.
 *  This is not a short-answer error-frame code. Generated into Go as `contracts.GoingErrorAgentUnavailable`. */
export const GOING_ERROR_AGENT_UNAVAILABLE = "AGENT_UNAVAILABLE";

/** The error code of a run the model service refused or failed; it names no detail, because a
 *  model service's own text is not shown to a reader. Generated into Go as
 *  `contracts.GoingErrorAnswerFailed`. */
export const GOING_ERROR_ANSWER_FAILED = "ANSWER_FAILED";

/** The error code of a run that was given a comment or an issue message its author has since
 *  deleted. The answer may quote that post, so after the delete every read of the run's stream
 *  gives this frame alone, at the place of the run's ending, and no `text` or `item` frame of
 *  the run. Generated into Go as `contracts.GoingErrorAnswerWithdrawn`. */
export const GOING_ERROR_ANSWER_WITHDRAWN = "ANSWER_WITHDRAWN";

/** The error code of a run withdrawn only by its own deletes: every comment or issue message it
 *  was given that no longer stands was deleted by a `dispatch_delete_comment` or
 *  `dispatch_delete_message` call of this same run. Its answer may quote that post, so every read
 *  of the run's stream gives its plan frames and this end alone, and its plan reads as an ended
 *  run's, with no summary and each deleted post's value marked deleted with no part of its body.
 *  A run another writer's delete withdrew ends with `GOING_ERROR_ANSWER_WITHDRAWN`. Generated
 *  into Go as `contracts.GoingErrorAnswerWithdrawnByRun`. */
export const GOING_ERROR_ANSWER_WITHDRAWN_BY_RUN = "ANSWER_WITHDRAWN_BY_RUN";

/** The error code of a run that the server ended because it shut down while the run answered:
 *  the server stores this frame as the run's ending, then stops its answer, so a reader on any
 *  pod reads it in place of an ending the run never reached. A run whose server died with no
 *  ending stored ends with it too, stored by the reader on another pod or by the server's sweep
 *  that finds the run past its window. The text frames the run stored before it stand. Asking
 *  again answers it on a server that runs. Generated into Go as
 *  `contracts.GoingErrorServerRestarted`. */
export const GOING_ERROR_SERVER_RESTARTED = "SERVER_RESTARTED";

/** The error code of a run its author stopped (`POST /api/v1/going/requests/{id}/cancel`): the
 *  server stores this frame as the run's ending with the cancel, then stops its answer, so a
 *  reader on any pod reads the frames the run stored and then this ending, and its stream ends at
 *  once. A run that had already ended keeps its own ending. Generated into Go as
 *  `contracts.GoingErrorAnswerStopped`. */
export const GOING_ERROR_ANSWER_STOPPED = "ANSWER_STOPPED";

/** The error code of a run that a newer question of the same person replaced: the server stores
 *  this frame as the run's ending as the newer question takes its place, then stops its answer,
 *  so a reader on any pod reads the frames the run stored and then this ending, and its stream
 *  ends at once. Generated into Go as `contracts.GoingErrorAnswerSuperseded`. */
export const GOING_ERROR_ANSWER_SUPERSEDED = "ANSWER_SUPERSEDED";

/** The error code of a run that ended with no model call waiting on its reply, so Dispatch was
 *  too busy to finish its answer: its window ended while the run waited for one of the server's
 *  model-call slots or on the quota's pacer, a read the model asked for ran out of time, or the
 *  window was spent before the run's next model call; or the model's capacity could not fit a
 *  call into the time left - the quota's pacer could not, or the model service answered a 429
 *  that agentloop did not or could not wait out. The person asks again once Dispatch has
 *  capacity. Generated into Go as `contracts.GoingErrorServerBusy`. */
export const GOING_ERROR_SERVER_BUSY = "SERVER_BUSY";

/** The name of the one tool the model is given: another search of Dispatch.
 *  Generated into Go as `contracts.GoingSearchTool`. */
export const GOING_SEARCH_TOOL = "search_dispatch";

/** The most words an answer carries; past it the stream cuts the answer and says so with a
 *  `cut` frame. Generated into Go as `contracts.GoingAnswerWordMax`. */
export const GOING_ANSWER_WORD_MAX = 120;

/** The most of one hit's own text the model is shown, in runes, so a single long document cannot
 *  fill the run's budget. Generated into Go as `contracts.GoingHitRuneMax`. */
export const GOING_HIT_RUNE_MAX = 2000;

/** The most hit text one run shows the model in total, in runes; a hit past it is still named to
 *  the model, with its kind, id and title and no body, and stays something the answer may cite.
 *  Generated into Go as `contracts.GoingRequestRuneMax`. */
export const GOING_REQUEST_RUNE_MAX = 30000;

/** The most searches one run makes, the server's own seeding search counting as the first, so the
 *  model may search twice more. Generated into Go as `contracts.GoingSearchMax`. */
export const GOING_SEARCH_MAX = 3;

/** The most calls one run makes to the model, which bounds a model that keeps asking for another
 *  search instead of answering. Generated into Go as `contracts.GoingModelCallMax`. */
export const GOING_MODEL_CALL_MAX = 4;

/** The longest question the route accepts, in UTF-16 units.
 *  Generated into Go as `contracts.GoingWordsMax`. */
export const GOING_WORDS_MAX = 2000;

/** How long one run may take, measured from the POST that started it: 20 minutes, the time four
 *  model calls of a background run may take (`GOING_MODEL_CALL_MAX` calls of the five minutes
 *  `packages/envoy/going/agent` gives one model call), so no call the background agent's own
 *  bound of one call would let finish is cut. No card a person waits on meets it: its end ends
 *  the stream with `GOING_ERROR_ANSWER_DID_NOT_ARRIVE` where a model call waits on its reply, and
 *  with `GOING_ERROR_SERVER_BUSY` where none does. It is the run record's `ends_at`, by which a
 *  reader or the server's sweep ends a run whose pod died, with `GOING_ERROR_SERVER_RESTARTED`. A
 *  server's `DISPATCH_GOING_RUN_WINDOW` sets another. Generated into Go as
 *  `contracts.GoingRunWindow`. */
export const GOING_RUN_MS = 1_200_000;

/** The request header a write made for a run names the run in: the run's id, the uuid its POST
 *  answered. The server holds the run to the caller's whole credential and to its window, and
 *  answers anything else `404 GOING_REQUEST_NOT_FOUND` with nothing stored; the nodes a write it
 *  accepts creates or changes each carry a `changed_by_run` tuple to the run's interaction. A
 *  write sent again under the `Idempotency-Key` of a write already committed is answered that
 *  committed answer, even after the run has ended, and nothing runs again. The key's comparison
 *  of the two requests includes this header, so the key reused with another run, or with none,
 *  is `422 KEY_REUSED`. Generated into Go as `contracts.GoingRunHeader`. */
export const GOING_RUN_HEADER = "Dispatch-Going-Run";

/** How long a run is readable, from its POST: a reader that reconnects still finds its answer for
 *  an hour. Then the sweep states the run's node gone and removes its rows, and the node, its
 *  words and its frames stay in the store. Generated into Go as `contracts.GoingRequestTTL`. */
export const GOING_REQUEST_TTL_MS = 3_600_000;

/** The next piece of the answer's text, as plain text whose every ASCII punctuation byte of the
 *  model's words is backslash-escaped, so a renderer makes no link, image, tag or code span of
 *  any of it but a time link (`GOING_EVENT_TEXT`), and with every word a renderer would link on
 *  its own dropped rather than sent. */
export interface GoingTextEvent {
  readonly event: typeof GOING_EVENT_TEXT;
  readonly data: { readonly text: string };
}

/** One thing the answer cites: its kind and id name it, `href` links it and `title` names it to a
 *  reader. This is the one frame of the stream that carries a link to an item. `title`, `kind`
 *  and `id` are plain text, which a reader is shown as text and never read as markdown. */
export interface GoingItemEvent {
  readonly event: typeof GOING_EVENT_ITEM;
  readonly data: {
    readonly kind: string;
    readonly id: string;
    readonly href: string;
    readonly title: string;
  };
}

export interface GoingCutEvent {
  readonly event: typeof GOING_EVENT_CUT;
  readonly data: { readonly words: number };
}

/** The server did not pass the answer on as the model wrote it; `dropped` is how many pieces of
 *  it that came to, links and images reduced to their text among them. */
export interface GoingChangedEvent {
  readonly event: typeof GOING_EVENT_CHANGED;
  readonly data: { readonly dropped: number };
}

export interface GoingNoneEvent {
  readonly event: typeof GOING_EVENT_NONE;
  readonly data: Record<string, never>;
}

/** The answer the frames before this one carried is void; the answer that follows replaces it
 *  (`GOING_EVENT_REPLACE`). */
export interface GoingReplaceEvent {
  readonly event: typeof GOING_EVENT_REPLACE;
  readonly data: Record<string, never>;
}

/** The answer waits for the model service, after a 429, until `until`, an RFC 3339 UTC time; a
 *  `wait` frame with no `until` says the wait ended (`GOING_EVENT_WAIT`). */
export interface GoingWaitEvent {
  readonly event: typeof GOING_EVENT_WAIT;
  readonly data: { readonly until?: string };
}

/** The stream ended with an answer, of `words` words citing `items` things. */
export interface GoingEndEvent {
  readonly event: typeof GOING_EVENT_END;
  readonly data: { readonly words: number; readonly items: number };
}

/** A short-answer stream's final error frame, with the code of its failure. */
export interface GoingErrorEvent {
  readonly event: typeof GOING_EVENT_ERROR;
  readonly data: { readonly code: string };
}

/** What the words are about, as the decision model chose: the item the bar's context chip names
 *  (`page`), items the words name themselves (`named`), or nothing in particular (`none`). */
export type GoingDecidedContext = "page" | "named" | "none";

/** The line on top of the bar's list, as the decision model's action gives it: `ask` for no
 *  action, `file` (File as a new issue) for the create of an issue, `do` for any other action. */
export type GoingLine = "ask" | "do" | "file";

/** What the decision model chose before the answer was written. `action` is the catalogue
 *  action's name, or `none` for words that ask for nothing to change; `line` is the line on top
 *  it gives. */
export interface GoingDecisionEvent {
  readonly event: typeof GOING_EVENT_DECISION;
  readonly data: {
    readonly action: string;
    readonly line: GoingLine;
    readonly context: GoingDecidedContext;
  };
}

/** The seven kinds of block an answer may draw. */
export type GoingBlockKind =
  | "chart"
  | "progress"
  | "table"
  | "issue_list"
  | "agent_status"
  | "metric"
  | "timeline";

/** The part of every block's spec that names the read filling it: `source` is the read tool
 *  (`read_progress`, `read_architecture`, `read_project_activity`, `read_delivery` or
 *  `read_roster`), `params` the arguments the server ran it with, and `table` the table of its
 *  answer the block's rows come from. A spec names fields and never carries a number. */
export interface GoingBlockSource {
  readonly source: string;
  readonly params: Readonly<Record<string, unknown>>;
  readonly table: string;
}

/** A chart: one series of at least two points, `x` the field along the axis (a week, a status, a
 *  component, a day) and `y` the numeric field plotted, drawn as bars or a line. */
export interface GoingChartSpec extends GoingBlockSource {
  readonly x: string;
  readonly y: string;
  readonly mark: "bar" | "line";
}

/** A table: the rows' `columns`, in order. */
export interface GoingTableSpec extends GoingBlockSource {
  readonly columns: readonly string[];
}

/** A metric: one number, the one row's `field`, named by `label`, and at most one comparison,
 *  the row's `compare` field named by `compare_label`; both absent for none. No axes, no series. */
export interface GoingMetricSpec extends GoingBlockSource {
  readonly field: string;
  readonly label: string;
  readonly compare?: string;
  readonly compare_label?: string;
}

/** Progress: one bar per row, named by its `label` field, `done` of `total`. */
export interface GoingProgressSpec extends GoingBlockSource {
  readonly label: string;
  readonly done: string;
  readonly total: string;
}

/** Fields shared by every block frame: its title, and its rows, the records the server's own
 *  read of the spec's source answered, cut to the fields the block draws. Every number a block
 *  shows is a value of these rows. */
interface GoingBlockFrame<K extends GoingBlockKind, S> {
  readonly kind: K;
  readonly title: string;
  readonly spec: S;
  readonly rows: readonly Readonly<Record<string, unknown>>[];
}

/** One block drawn beside the answer, after the answer's text frames and outside its word cut.
 *  `issue_list` rows carry `key`, `title` and `status`; `agent_status` rows `session_id`,
 *  `title`, `state`, `open_asks` and `last_activity`; `timeline` rows `at` (RFC3339), `lane`
 *  and `label`; every other kind's rows carry the fields its spec names. */
export type GoingBlockData =
  | GoingBlockFrame<"chart", GoingChartSpec>
  | GoingBlockFrame<"table", GoingTableSpec>
  | GoingBlockFrame<"metric", GoingMetricSpec>
  | GoingBlockFrame<"progress", GoingProgressSpec>
  | GoingBlockFrame<"issue_list", GoingBlockSource>
  | GoingBlockFrame<"agent_status", GoingBlockSource>
  | GoingBlockFrame<"timeline", GoingBlockSource>;

/** The frame carrying one typed block, filled from a read the server serves. */
export interface GoingBlockEvent {
  readonly event: typeof GOING_EVENT_BLOCK;
  readonly data: GoingBlockData;
}

/** How fresh the roster the answer read was: `age_ms` since Dispatch's copy of the listener's
 *  session list was read, from the live roster (`live`) or from the stored rows alone because the
 *  live roster was unavailable (`stored`). */
export interface GoingRosterEvent {
  readonly event: typeof GOING_EVENT_ROSTER;
  readonly data: { readonly age_ms: number; readonly source: "live" | "stored" };
}

/** Every frame a reader of the stream sees; `end` and `error` are the two that end it. */
export type GoingEvent =
  | GoingTextEvent
  | GoingItemEvent
  | GoingCutEvent
  | GoingChangedEvent
  | GoingNoneEvent
  | GoingReplaceEvent
  | GoingWaitEvent
  | GoingDecisionEvent
  | GoingBlockEvent
  | GoingRosterEvent
  | GoingEndEvent
  | GoingErrorEvent;
