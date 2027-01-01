/**
 * Constants and plain functions of Dispatch's HTTP and WebSocket contract that a reader may need
 * without the schemas: header names, idempotency codes, limits, the event types, the search
 * operators and the small rules over them. Most constants of the contract that the dashboard
 * reads are here; others, including access log markers, live in `dispatch-api-limits.ts`, which
 * builds no schema either and has its own subpath for the dashboard. Not every
 * constant of the contract is here: others that the dashboard does not read stay in the area
 * modules, most of those in `dispatch-api-limits.ts` (among them the codes and header names of a
 * read at a past time and the bounds of a spec check's observed text) and
 * `BROKER_REQUEST_REASON_MAX` in `dispatch-api-core.ts`.
 *
 * Why they are a module of their own rather than beside the schemas of their area. The area
 * modules `dispatch-api.ts` re-exports build about two hundred zod schemas at their top level,
 * and a bundler may drop none of them: a value is used, so its module is kept, and the schemas
 * are kept with it. A reader who only needs a header's name would therefore be given zod as well,
 * on a page that validates nothing. A constant a reader needs must not drag a schema builder into
 * a browser, so each one the dashboard reads lives here or in `dispatch-api-limits.ts`. An area
 * module that reads one of this module's imports it from here, and `dispatch-api.ts` re-exports
 * every one of them, so that module and the package index answer each of them beside the names
 * of the area modules.
 *
 * The dashboard takes a value of this module through its own subpath,
 * `@legion/contracts/dispatch-api-constants`, never through `@legion/contracts/dispatch-api` or
 * the package index: either would bring the area modules' schemas with the value.
 */

// `outage` and the event type registry build no schemas. Type imports are erased
// by the compiler, so they build no edge a bundler would follow to the schemas.
import type { CredentialPendingRow, MyReplyRow } from "./dispatch-api.generated";
import type { DispatchScope } from "./dispatch-api-core";
import { EVENT_TYPE_MEMBERS } from "./dispatch-api-event-members";
import type { EventType } from "./dispatch-api-events";
import type { MyReplyAgentRow, MyReplyThreadRow } from "./dispatch-api-inbox";
import { outage } from "./http-status";

/** The OAuth scopes a Dispatch credential can hold, mirroring Go's `model.ScopePerson`,
 *  `model.ScopeApprove`, `model.ScopeP0`, `model.ScopeSettings` and `model.ScopeIssueCreate` and
 *  the agent token check.
 *  `person` acts as the credential's own person on each route that accepts it, but a person's pod's
 *  token makes no person's decision on an ask. `approve`
 *  settles what a person settles, such as a change of a project's
 *  access, a document review, a decision's Keep, the
 *  answer of an approval ask, a machine-login decision, a credential-grant, machine-login or
 *  sign-in revoke, and minting, changing or revoking a personal token. `p0` lets a credential make
 *  work P0 (`POST /api/v2/issues` and `PATCH /api/v2/issues/{key}`). It sets an issue's own
 *  priority 0. It moves an issue under a parent, or clears an issue's own priority, where that
 *  makes the issue, or an issue under it that takes its priority from it, P0 by the priority it
 *  takes from an issue above it (`resolved_priority`). It also files a new issue with no priority
 *  under a parent that reads P0. The parent's own architect can file that child without `p0`.
 *  The project's registered Legion controller can make all four writes in its own project
 *  without `p0` when its broker credential proves the registered session; Dispatch binds a
 *  controller for P0 only when its project's daemon, running under `dispatch_token_broker` with
 *  `controller_p0` on, publishes it. The binding stays until the daemon publishes again or a person
 *  clears it.
 *  A move that sets no parent, and a status change's `unlink_children`, need no `p0`.
 *  `settings` permits writing Dispatch settings. The controller that binding names writes its own
 *  project's four project settings without it (`default-assignee`, `proven-sessions`, and its
 *  architecture and spec sources), and no deployment setting. Readers accept it on a Dispatch
 *  sign-in's token before the sign-in can grant it.
 *  `issue-create` permits issue creation when `DISPATCH_ISSUE_CREATE_SCOPE` is on; `person` also
 *  permits it, and every existing access, P0 and parent rule still applies. On a
 *  broker token that names one project, `issue-create` permits it in that project alone while that
 *  setting is on; while it is off, the default, creating an issue needs no scope.
 *  A browser sign-in holds them all. A personal token holds `p0`, `settings` or `issue-create`
 *  only where its maker explicitly gives it (`DISPATCH_EXPLICIT_ONLY_SCOPES`), and may hold any
 *  of them alone: no mint gives them by default. A credential holding `approve` holds `person`
 *  too. Of the broker-issued tokens, only a Dispatch sign-in's holds `p0`, where its person
 *  approved it (`DISPATCH_SIGN_IN_SCOPES`). A Dispatch sign-in's holds `issue-create` where its
 *  person approved it too, and so does the token of the pod the broker's
 *  `BROKER_EXCHANGE_ISSUE_CREATE_PODS` names for its account, such as a project's controller pod,
 *  when that pod proves its registered key and does not ask for `read`. None holds `settings`.
 *  The consent page starts `p0` unticked. A confirmed box sign-in's token holds `approve` but
 *  creates and approves no credential. The approve-only token calls the approve list's routes and
 *  caller-introspection routes. The broker's proxy spends it and never gives it to the box.
 *  No shared or service-account token holds `p0`. */
export const DISPATCH_SCOPES = ["person", "approve", "p0", "settings", "issue-create"] as const;

/** Scopes a personal token receives only when its maker explicitly selects them: a mint that
 *  names no scopes gives none of them. */
export const DISPATCH_EXPLICIT_ONLY_SCOPES = [
  "p0",
  "settings",
  "issue-create",
] as const satisfies readonly DispatchScope[];

/** Whether a scope must be selected explicitly when it is granted to a personal token. */
export function isExplicitOnlyScope(
  scope: string
): scope is (typeof DISPATCH_EXPLICIT_ONLY_SCOPES)[number] {
  return (DISPATCH_EXPLICIT_ONLY_SCOPES as readonly string[]).includes(scope);
}

/** The scopes of `DISPATCH_SCOPES` a person may approve for a Dispatch sign-in (a device login
 *  its person approves for Dispatch alone), in the order a page lists them: `person`, which lets
 *  the sign-in act as its person on the routes a person's own credential reaches; `p0`, which
 *  lets it make work P0 as `DISPATCH_SCOPES` says; and `issue-create`, which lets it create issues
 *  within its existing project access when `DISPATCH_ISSUE_CREATE_SCOPE` is on. Either narrow
 *  scope may be requested without `person`. The consent page starts `p0` unticked, but a personal
 *  token that holds `approve` can grant it through the API without that page. `approve` is never
 *  among them, since it settles what only the person settles. The broker
 *  (`oauthwire.ConsentableScopes`), the clients and the machine-login page each read this list;
 *  `scripts/gen-go.ts` emits it as `contracts.DispatchSignInScopes`. Token readers also retain
 *  `settings`, so they can deploy
 *  before a flow that grants it. */
export const DISPATCH_SIGN_IN_SCOPES = [
  "person",
  "p0",
  "issue-create",
] as const satisfies readonly DispatchScope[];
export type DispatchSignInScope = (typeof DISPATCH_SIGN_IN_SCOPES)[number];

/** The scope words a personal token's mint accepts: `person`, `approve`, `p0`, `settings`,
 *  `issue-create` and `read`. A token that holds `read` is read-only (`DISPATCH_READ_ONLY_TOKEN`):
 *  a personal token holds it alone or beside `person`, never beside `approve`, `p0`, `settings` or
 *  `issue-create`. Default mints omit `p0`, `settings` and `issue-create`, leaving `person` and
 *  `approve` for a browser. `read` is a mark on the token and not a scope a credential acts under,
 *  so no act records it.
 *  `GET /api/v1/whoami` also names `legion-status` for a Legion daemon's own
 *  broker token, which holds it alone (`WhoamiResponse`): it proves that token for the daemon's
 *  step records, its plans and its role-holder publications, so no act records it either, and
 *  no personal token can hold it. */
export const DISPATCH_TOKEN_SCOPES = [
  "person",
  "approve",
  "p0",
  "settings",
  "issue-create",
  "read",
] as const;

/**
 * How long an issue claim is held for a holder the Envoy registry calls `unresponsive`: a
 * session past the listener's live window but inside its gone horizon has missed heartbeats and may
 * still run, and under box load that is ordinary. Dispatch refuses another agent's claim, and its
 * release without the `person` scope, while the holder was last seen no longer ago than this, so a
 * stalled session keeps the issue it is working; a person still forces the claim (`force`), which
 * is the escape this grace leaves open.
 *
 * Twenty minutes is four times the listener's live window (`ENVOY_SESSION_LIVE_WINDOW`, 5m) and
 * well inside its gone horizon (`ENVOY_SESSION_GONE_HORIZON`, 1h), so a session that is merely
 * slow keeps its work while a box that really lost one frees it long before the horizon.
 * `scripts/gen-go.ts` emits it as `contracts.IssueClaimUnresponsiveGrace`, so the refusal the
 * server writes and the wait a client predicts are one number.
 */
export const ISSUE_CLAIM_UNRESPONSIVE_GRACE_MS = 20 * 60 * 1000;

/**
 * The longest issue title, in UTF-16 units, counted after the trim `POST /api/v2/issues` and
 * `PATCH /api/v2/issues/{key}` apply; a longer one is `400 CAP_EXCEEDED`. Production's longest
 * title was 326 characters when this was set. It bounds the `POSSIBLE_DUPLICATE` message, which
 * quotes a candidate's whole title. Generated into Go as
 * `contracts.IssueTitleMax`, which the server enforces, and the dashboard's title fields take it as
 * their `maxLength`, so the two agree.
 */
export const ISSUE_TITLE_MAX = 1000;

/** Maximum entries in an issue's blocked_by input, before duplicate keys are removed. */
export const MAX_ISSUE_BLOCKERS = 20;

/**
 * Maximum entries in an issue's `advances` input, before duplicate ids are removed: the most
 * priorities one issue states it advances. It counts the issue's own relations alone, never what
 * a child inherits from the issues above it, which is read-side: an issue five deep would
 * otherwise pass the cap without writing anything. Generated into Go as
 * `contracts.MaxIssueAdvances`, which `POST /api/v2/issues` and `PATCH /api/v2/issues/{key}`
 * enforce as `400 ADVANCES_INPUT` naming the limit.
 */
export const MAX_ISSUE_ADVANCES = 20;

/**
 * The most labels one issue holds beside the `repo:` label of a GitHub issue it links, and so
 * the most one `labels_add` input names, before duplicates, which differ in case alone,
 * are removed. `labels_add` is held to it twice: the input alone, and the issue's labels with the
 * input added. Generated into Go as
 * `contracts.MaxIssueLabels`, which `POST /api/v2/issues`, `PATCH /api/v2/issues/{key}` and the
 * `label` filter of `GET /api/v1/issues` enforce as `400 LABELS_INPUT` naming the limit. A create's
 * `labels` and `labels_add` take it as their bound. An update's `labels` has no bound of its own,
 * since only the issue tells which `repo:` label is exempt: `dispatch issue-update` reads the issue
 * and compares, and Going's plan check holds every label to it.
 */
export const MAX_ISSUE_LABELS = 20;

/**
 * The longest label, in UTF-16 units, other than an issue's own imported `repo:` label in `labels`
 * (the `label` filter takes any `repo:` label up to a longer bound),
 * counted after the trim the issue routes apply; a blank or longer one is `400 LABELS_INPUT`.
 * Generated into Go as `contracts.IssueLabelMax`, which those routes enforce, and which the label
 * the dashboard gives an issue it files from a person's typed words (`DISPATCH_NEW_ISSUE_LABEL`) is
 * held to at boot and in the settings; the issue tools' labels take it as each item's bound, except
 * an update's `labels`, as `MAX_ISSUE_LABELS` says.
 */
export const ISSUE_LABEL_MAX = 40;

/**
 * The most component ids one `components` input of mode `explicit` names, before duplicates are
 * removed. Generated into Go as `contracts.MaxIssueComponents`, which `POST /api/v2/issues` and
 * `PATCH /api/v2/issues/{key}` enforce as `400 COMPONENTS_INPUT` naming the limit, and the issue
 * tools' `components.ids` take it as its bound.
 */
export const MAX_ISSUE_COMPONENTS = 50;

/**
 * The most bytes of markdown, counted in UTF-8 as the server counts a body: what one upload of a
 * markdown document may send, and what a write may grow a stored document's rendering to. An upload
 * past it is 413 (`CAP_EXCEEDED` on `/api/v1`) with MARKDOWN_DOCUMENT_TOO_LARGE, up to the server's
 * 25 MiB file cap. Generated into Go as `contracts.MarkdownDocumentMaxBytes`, which is the server's
 * `pmdoc.MaxDocumentBytes`. `dispatch artifact` and its dry run refuse a text past it, given
 * inline, in `--content-file`, on stdin or in a Markdown `--path` file, before they ask the round
 * trip or upload, and the call before it reads whether the owner holds the name.
 */
export const MARKDOWN_DOCUMENT_MAX_BYTES = 1 << 20;

/**
 * What the `413 CAP_EXCEEDED` of an upload whose markdown is past MARKDOWN_DOCUMENT_MAX_BYTES says.
 * Generated into Go as `contracts.MarkdownDocumentTooLarge`, which the upload route answers, and
 * `dispatch artifact` prints it after `CAP_EXCEEDED: ` for a text past that bound, however it is
 * given, so its own refusal and the server's are one text for an upload within the server's 25 MiB
 * file cap.
 */
export const MARKDOWN_DOCUMENT_TOO_LARGE = `a markdown document is at most ${MARKDOWN_DOCUMENT_MAX_BYTES / (1 << 20)} MiB; a larger file is stored as a binary artifact under another content type`;

/**
 * The response header that the markdown round trips (`POST /api/v1/markdown/round-trip`, `POST
 * /api/v1/markdown/file-round-trip`) put on their refusal of a text for the text alone, whatever
 * the refusal's status: a mark, with one value, that says the answer is Dispatch's refusal of the
 * text, so a client reads only that the header is there. The routes make the checks an upload
 * makes of the text alone, in the order, status, code and words of that upload, and make a new
 * document's only for a request that asks for them (`new_document`). Generated into Go as
 * `contracts.TextRefusalHeader`. `dispatch artifact` reads an answer carrying the header, at any
 * status but `404` and `405`, as the call's own refusal, and any other failure of the round trip as
 * no answer at all.
 */
export const TEXT_REFUSAL_HEADER = "Dispatch-Text-Refusal";

/**
 * The most issues one page of `GET /api/v1/issues` holds: `limit` is 1 to this. Generated into Go
 * as `contracts.MaxIssuePageLimit`, which the server enforces, and the `dispatch_issues` tool's
 * `limit` takes the same bound, so the two ends agree.
 */
export const MAX_ISSUE_PAGE_LIMIT = 250;

/**
 * The page size of `GET /api/v1/issues` when a caller pages with `offset` alone, and of
 * `dispatch_issues` when it names no `limit`. Generated into Go as `contracts.DefaultIssuePageLimit`.
 */
export const DEFAULT_ISSUE_PAGE_LIMIT = 50;

/**
 * The most threads one page of an issue's threads holds: `limit` is 1 to this on
 * `GET /api/v1/issues/{key}/comments`, `GET /api/v1/issues/{key}/messages` and
 * `GET /api/v1/issues/{key}/asks` under `order=activity`. Generated into Go as
 * `contracts.MaxThreadPageLimit`, which the server enforces.
 */
export const MAX_THREAD_PAGE_LIMIT = 100;

/**
 * The page size of `GET /api/v1/issues/{key}/comments`, `GET /api/v1/issues/{key}/messages` and
 * `GET /api/v1/issues/{key}/asks` under `order=activity` when a caller names no `limit`.
 * Generated into Go as `contracts.DefaultThreadPageLimit`.
 */
export const DEFAULT_THREAD_PAGE_LIMIT = 20;

/**
 * How many of an issue's events `dispatch_read` lists, the newest ones, when it names neither
 * `events` nor `all_events`: what `DispatchClient.read` returns by default.
 */
export const DEFAULT_ISSUE_READ_EVENTS = 10;

/**
 * The most rows one answer of a post's history holds, newest first: `GET
 * /api/v1/comments/{id}/history` and `GET /api/v1/messages/{id}/history`, whose `?before=` the
 * oldest row's `edited_at` answers the page after. Generated into Go as
 * `contracts.PostHistoryPageLimit`, the page the server reads, and `dispatch read --history`
 * takes a page of exactly this many rows as one that may have older rows, so the two ends agree.
 */
export const POST_HISTORY_PAGE_LIMIT = 200;

/**
 * The longest priority id, in characters: an id is ASCII, so in bytes too. Two readers take it,
 * so they hold one number. `POST /api/v2/priorities` refuses an `id` the caller names that is
 * longer, as `400 PRIORITY_INPUT` naming this bound. The same route cuts the id it derives from
 * the title, when the body names none, to fit it. The cut keeps a slug of at most this many
 * characters whole; it cuts a longer one to its longest start that fits and ends at the end of a
 * word, or to its first this many characters when its first word is longer.
 * `fixtures/priority-ids.json` holds the cases of that rule, and its `description` names the
 * tests that read them. Generated into Go as `contracts.PriorityIDMax`.
 */
export const PRIORITY_ID_MAX = 200;

/**
 * The longest project name, in UTF-16 units, counted after the trim `POST /api/v1/projects`
 * applies; a longer one is `400 CAP_EXCEEDED`. A name shows beside its key in the sidebar's
 * 20rem rail and in every project picker's `KEY · Name` option, any bearer may write one, and no
 * route renames a project, so it is held to about two lines of that rail; production's longest name
 * was 25 characters when this was set. Generated into Go as `contracts.ProjectNameMax`, which the
 * server enforces, and the Settings name field and `dispatch project` take it as their maximum.
 */
export const PROJECT_NAME_MAX = 80;

/**
 * The most bytes of a request's JSON body Dispatch reads, on every route but
 * those whose body has a limit of its own, such as an artifact upload. The server reads a
 * body through a `MaxBytesReader` of this many bytes before it decodes it, and answers one past it
 * `413 REQUEST_TOO_LARGE`, whatever it holds; `GET /api/v1/limits` answers it as `request_bytes`.
 * Generated into Go as `contracts.JSONRequestMaxBytes`, which is the server's
 * `maxJSONRequestBytes`. The dashboard holds a write of a priority's text within it: the write
 * names only as many of the texts it may go over as its body has room for.
 */
export const JSON_REQUEST_MAX_BYTES = 1 << 20;

/**
 * The longest `TmuxPlace.layout` either side handles: the cap the session's own client applies
 * before it sends a place (`packages/envoy-client/src/tmux-place.ts`, which drops a longer
 * layout and reports the place without it) and the cap a reader applies before it parses one
 * (`packages/dispatch/web/src/features/machines/tmux-layout.ts`). A layout grows with every
 * split, so a pathological window would make every heartbeat carry kilobytes a drawing can do
 * without; and because the listener stores whatever a session registers and Dispatch answers it
 * unchanged, a reader that trusted the sender's cap would parse a string no tmux wrote. One
 * number here, read by both, so neither side can drift from the other.
 */
export const TMUX_LAYOUT_MAX = 2_000;

/** Who holds the turn on an open ask after a reply: `human` when the human needs to act,
 *  `agent` when the asking agent still owes the next move (a progress note). */
export const ASK_TURNS = ["human", "agent"] as const;

/** `row` as the shape its own `kind` names. The route answers both kinds under one schema - the
 *  fields of each are optional on `MyReplyRow`, and `kind` is the open string the Go field
 *  carries - so a surface that reads a field only one kind has can narrow here rather than widen
 *  itself. A `kind` this build does not know
 *  reads as a Reply row. */
export function inboxThreadRow(row: MyReplyRow): MyReplyThreadRow | MyReplyAgentRow {
  return row.kind === "agent" ? (row as MyReplyAgentRow) : (row as MyReplyThreadRow);
}

/** Whether a row of `GET /api/v1/credential-requests?approver=me` still waits on somebody's
 *  decision: a pending row, which a broker older than the expired rows sends with no `state` at
 *  all. An expired row - its deadline passed before anybody decided it, so the broker refuses
 *  every decision of it - stays listed until somebody dismisses it, but nothing waits on the
 *  viewer there: no `Needs you` count holds it, on the page or in `dispatch inbox`, and it does
 *  not keep the Inbox from saying that nothing needs them. */
export function awaitsDecision(row: Pick<CredentialPendingRow, "state">): boolean {
  return row.state !== "expired";
}

/** The Dispatch scopes `row` names where it is a Dispatch sign-in: its `dispatch_scopes`, a list
 *  even where it holds none. Null for a machine login and a secret request, whose
 *  `dispatch_scopes` is null, and for a row from a broker older than sign-ins, which sends none.
 *  Every surface that tells a sign-in from a machine login reads this rule, as both read
 *  {@link awaitsDecision}: the Inbox page and the credential pages
 *  (`CredentialRequestsSection.tsx`, `MachineLoginsSection.tsx`, `MachineLoginPage.tsx`,
 *  `CredentialRecordFacts.tsx`) and `dispatch inbox` (`dispatch-commands/session.ts`). */
export function signInScopes(row: {
  readonly dispatch_scopes?: readonly string[] | null | undefined;
}): readonly string[] | null {
  return Array.isArray(row.dispatch_scopes) ? row.dispatch_scopes : null;
}

/** How many rows one `state=dismissed` page answers, and how many `?cursor=` reads again. */
export const INBOX_DISMISSED_PAGE = 200;

/** The two kinds of thread row the Inbox holds, as `GET /api/v1/me/replies`'s `?kind=` and the
 *  Mark all read body both name them: a Reply row, a thread the reader wrote in where
 *  somebody else has written since, or a thread that mentions them, and an Agent row, a
 *  direct message they sent a session
 *  that it answered. A `/` or `!` command taken as a turn is not an Agent row. */
export const INBOX_THREAD_KINDS = ["reply", "agent"] as const;

/** The types the Inbox draws a thread row as, which `POST /api/v1/me/inbox/read-by-type` and
 *  `POST /api/v1/me/inbox/dismiss-by-type` narrow by in `type`: the thread of an ask is its ask's
 *  type (`MyReplyRow.ask_type`: a question, a decision block's ask or an approval request), a
 *  comment thread with a check-in that is not removed (`MyReplyRow.check_in`) is `check-in`, any
 *  other comment thread and an issue message thread are their kinds, and an Agent row is `agent`.
 *  Every type but `agent` is a Reply row's. */
export const INBOX_THREAD_TYPES = [
  "question",
  "decision",
  "approval",
  "comment",
  "check-in",
  "message",
  "agent",
] as const;

/** A row id `POST /api/v1/me/inbox/dismiss` names a thread by, as the Inbox draws its rows: a Reply
 *  row is `reply:<thread id>` and an Agent row `agent:<root message id>`, each id a uuid. An Ask
 *  row, the third kind the Inbox draws, has no Dismiss at all, and naming `ask:<id>` is
 *  400 INVALID_QUERY; the Reply row of an open ask's thread is an ordinary `reply:` id. A
 *  dismissal's `seen_replies` keys its entries by these same ids. */
export const INBOX_DISMISS_ROW_PREFIXES = { reply: "reply:", agent: "agent:" } as const;

/**
 * The closed list of targeted-delivery modes a session can advertise as
 * capabilities on the Envoy listener (`/v1/interests/subscribe`) and that
 * Dispatch can request for a message. `MessageDeliveryMode`, the delivery event payload schema and
 * the targeted-frame schema derive from this constant. Go, SQL and some TypeScript spell the set by
 * hand: search for `steer` before you add a mode.
 */
export const DELIVERY_CAPABILITIES = ["aside", "btw", "steer"] as const;

/** A session that runs `!` input as shell commands in Send and Aside. Not a delivery mode. */
export const SHELL_INPUT_CAPABILITY = "shell-input";

/**
 * The four states one delivery attempt, of a message or of a mention, is in.
 *
 * `pending` is an attempt Dispatch committed and has not settled: it is before the listener call,
 * or its outcome was never learned. `sent` and `queued` are both the listener having taken the
 * message, and every reader that asks whether it took it counts the two alike - the outbox
 * publishes no second copy, the delivery sweep settles neither as failed, and the session may take
 * either as its own turn. They differ in one thing: a sent message is with a session that is
 * running now, and a queued one waits in the consumer of a session the listener knows and that is
 * not running, for the `DELIVERY_DUPLICATE_WINDOW_MS` the stream keeps it, or, sent to a role
 * nobody holds, stays with the listener for the role's next holder, for a shorter time. `failed` is
 * everything else. A queued attempt is already stored, so a message's repeat in another mode can
 * store a second copy.
 */
export const DELIVERY_ATTEMPT_STATES = ["pending", "sent", "queued", "failed"] as const;

export type DeliveryAttemptState = (typeof DELIVERY_ATTEMPT_STATES)[number];

/**
 * How long after a delivery attempt opens Dispatch takes a session's accept of it as fresh. A
 * later accept is refused (409 `ACCEPT_STALE`) for a connected-only message or a session switch,
 * and otherwise unless the session proves it was handed the message within the last minute, so a
 * session can still take a message as its own turn after this window. `scripts/gen-go.ts` emits
 * this as `contracts.DeliveryAcceptWindowInterval`, which the server's accept reads. In the page
 * that sent a person's steer or aside Send, once a stored read holds it, the agent live view keeps
 * it below the session's streamed rows while no row carries it, until this window has passed since
 * its latest delivery attempt opened, and then draws it at its stored place, where a reload or
 * another page draws it at once; a row that carries it, late or not, takes it to that row.
 */
export const DELIVERY_ACCEPT_WINDOW_MS = 60_000;

/** What a delivery receipt in the event log carries: an attempt that settled, never `pending`,
 *  because the sender that appends the receipt holds the attempt's claim and settles the row in
 *  the statement that appends it. */
export const SETTLED_DELIVERY_STATES = [
  "sent",
  "queued",
  "failed",
] as const satisfies readonly DeliveryAttemptState[];

export type SettledDeliveryState = (typeof SETTLED_DELIVERY_STATES)[number];

/**
 * The most sessions one broadcast sends to (`POST /api/v2/broadcasts`'s `session_ids`, after the
 * duplicates are dropped). A runaway guard, not a product limit: selection is a human ticking
 * boxes, but select-all makes a large send one click. Generated into Go as
 * `contracts.MaxBroadcastRecipients`, which the server enforces, so the dashboard's refusal and
 * the server's are one number.
 */
export const MAX_BROADCAST_RECIPIENTS = 100;

/**
 * The most session ids one `GET /api/v1/agents/known` names (`id`, repeated). A page asks
 * once for every agent reference it holds that the live registry does not list, so the bound is a
 * page's worth with room to spare, and a page holding more asks in batches of this size. Generated
 * into Go as `contracts.KnownSessionsMax`, which the server enforces with `400 INVALID_QUERY`, so
 * the dashboard's batches and the server's refusal are one number.
 */
export const KNOWN_SESSIONS_MAX = 100;

/**
 * The most references one `GET /api/v1/reference-targets` may name, one `ref` each; past it the
 * server answers `400 CAP_EXCEEDED`. It is set above the heaviest set a page was seen to name:
 * 247 distinct references, measured on 2026-11-05 on the issue the new issue page was designed
 * on and its four largest documents. The issue page read its chips with one
 * `GET /api/v1/references` each, 14 on its heaviest tab, measured on 2026-11-05. So the count
 * does not split such a load into a second request, while the client's own budget for the
 * request line can. Generated into Go as `contracts.ReferenceTargetsMax`, which the server
 * enforces, so the server's refusal and the client's batches are one number.
 */
export const REFERENCE_TARGETS_MAX = 256;

/**
 * The request header that names one write's intent: the same on every retry of that write, and
 * different for every new press. Dispatch accepts it on the routes that take a key (`KeyedMethod`
 * in `packages/envoy/internal/dispatch/api/usecases/request_keys.go`): most `POST` and `PATCH` routes,
 * and most `PUT` and `DELETE` routes of `/api/v2`. `PUT /api/v2/issues/{key}/runs/{run}/reports`
 * requires one. `PUT /api/v2/issues/{key}/plans/{id}` keeps none where its body names
 * `previous_version`, so a repeat of that write runs again. Without a key, each `DELETE` of
 * a subscriber stores an unsubscribe request of its own, so a caller that repeats one
 * uses `/api/v2` and a key. On most of them, a repeat with the same key and the same request, once
 * the first has finished, is answered from the first's stored answer, with
 * `IDEMPOTENCY_REPLAYED_HEADER`; the same key with a different request is
 * `422 IDEMPOTENCY_KEY_REUSED`; the same key while the first still holds it is
 * `409 IDEMPOTENCY_KEY_IN_FLIGHT` with `Retry-After: 1`, which a client asks again after. Some
 * answers, such as most 5xx, are not stored (`storedAnswer`), so the next attempt runs the request
 * again - unless the first attempt's write committed, for which most routes answer
 * `409 IDEMPOTENCY_KEY_COMMITTED`. A repeat of a `POST /api/v2/definitions` that committed its
 * definition is answered that definition instead, without another model call.
 * On the comment, message, ask and result writes that hide unreadable rows, a repeat first passes
 * the caller's read check as it stands now: where the caller cannot read the row, Dispatch answers
 * as for a row that does not exist. A first answer that was given before its own request reached
 * that check is replayed without it.
 * `503 CHECK_STATES_UNSETTLED` is also stored: a `test` handoff's verdict that its wait ran out,
 * from a release whose `test` handoff waits for its issue's check states. A repeat under that key
 * receives the refusal again and never writes the handoff after a later settle. So is
 * `503 MERGE_BOT_STOP_UNCONFIRMED`: a repeat under that key receives it again and does not wait for
 * the merge bot's sends again. Keys belong to the
 * caller that sent them (`requestKeyLogin`) and are kept at least `IDEMPOTENCY_KEY_TTL_MS`. A repeat of a
 * failed sync of a project's architecture sources imports what the first attempt did not, and is
 * never `409 IDEMPOTENCY_KEY_COMMITTED`. Some routes answer a repeat from the record they made
 * rather than the stored body: `POST /api/v1/agents/{session_id}/messages`,
 * `POST /api/v2/broadcasts`, `POST /api/v1/issues/{key}/messages`,
 * `POST /api/v1/issues/{key}/comments` and `POST /api/v1/artifacts/{id}/comments` answer `201` with
 * `IDEMPOTENCY_REPLAYED_HEADER` and the resource read afresh in the first answer's shape (a
 * broadcast with the first answer's `excluded`), so a recipient whose attempt a live sender holds
 * can still read `pending`, and a repeat after a lost answer is that replay, never
 * `409 IDEMPOTENCY_KEY_COMMITTED`. An upload's route (`POST` to `/artifacts` of a session, an issue
 * or a project) does the same from the file it stored, where the first answer was lost, was too
 * large to keep or was ended by a delete. `PATCH /api/v2/issues/{key}` as a status change keeps a
 * recovery point too: a repeat of a finished call answers its `200` from what its steps stored,
 * each issue as its step's write answered it, and a repeat that takes the key of a call that
 * stopped runs only the steps the point does not hold. A stored 4xx that stops it part way is never
 * resumed: read `changed`, then send the change under a new key. A repeat of a
 * `PUT /api/v2/going-runs/{id}/reversal` that answered a 5xx reverses the rows that still stand,
 * and is never `409 IDEMPOTENCY_KEY_COMMITTED`. Where a first answer was a comment or an issue
 * message, these writes answer its repeat with that post read afresh, under the first answer's
 * status: a comment's edit, resolve, reopen, accept and reject, an issue message's edit, a
 * session's reply to a comment or a message, and on `/api/v2` the delete of a comment or a message.
 * Any other stored success is not replayed once it holds
 * a comment or an issue message that is deleted (an object whose own id is the post, such as a
 * related-item hit with its snippet) or a document version a delete renamed: such a repeat is the
 * first answer's status with `IDEMPOTENCY_ANSWER_NOT_KEPT`, and where one of these routes answers a
 * repeat of an answer a delete so ended from what it made, that replay keeps none of the first
 * answer's other members, such as its `advice`. A post named only in a text, a citation, holds no
 * part of it and ends nothing, and a stored refusal is replayed with its first status and code.
 * Dispatch stores an `/api/v2` refusal as its plain `{code, error}` form, which a build that
 * answers no problems can repeat, and repeats it as the problem (RFC 9457) that it first was. A
 * replay leaves out each issue that the caller may not read now, and the stored
 * `Dispatch-Token-Expires`: the answer names the expiry of the personal token that sent the repeat,
 * or none for another credential. Without the header there
 * is no replay (the IETF `Idempotency-Key` draft; Google AIP-155).
 * `/api/v2` accepts a bare key or an RFC 9651 String containing the same key alphabet.
 * Replies echo this request's spelling; storage and fingerprints use the decoded text.
 * `/api/v1` retains its existing quote and whitespace normalization.
 */
export const IDEMPOTENCY_KEY_HEADER = "Idempotency-Key";

export const UNKEYED_V2_ROUTES: readonly string[] = [
  "/api/v2/issues/{key}/runs/{run}/launches/{number}",
  "/api/v2/issues/{key}/runs/{run}/launches/{number}/execution",
  "/api/v2/issues/{key}/runs/{run}/report-applications/{receipt}",
  "/api/v2/issues/{key}/runs/{run}/report-returns/{receipt}",
  "/api/v2/projects/{key}/legion/daemon",
  "/api/v2/projects/{key}/privacy-state/acks/{store}",
  "/api/v2/settings/delivery",
];

export function putOrDeleteReadsKey(path: string): boolean {
  if (!path.startsWith("/api/v2/")) return false;
  const [route = ""] = path.split("?");
  const sent = route.split("/");
  return !UNKEYED_V2_ROUTES.some((pattern) => {
    const segments = pattern.split("/");
    return (
      segments.length === sent.length &&
      segments.every((segment, at) => segment.startsWith("{") || segment === sent[at])
    );
  });
}

/** The invocation a write belongs to: opaque, case-sensitive text of 1 to 128 key characters. */
export const DISPATCH_INVOCATION_ID_HEADER = "Dispatch-Invocation-Id";

/** The caller's SHA-256 of the invocation's inputs, exactly 64 ASCII hex characters,
 * preserved and compared byte-for-byte, including letter case. */
export const DISPATCH_INVOCATION_DIGEST_HEADER = "Dispatch-Invocation-Digest";

/** The response header (`?1`, a structured-field boolean) on an answer Dispatch replayed from
 *  the first request under the key rather than ran again. */
export const IDEMPOTENCY_REPLAYED_HEADER = "Idempotency-Replayed";

/** The code of the `409` (with `Retry-After: 1`) for a key that another attempt holds: the outcome
 *  of the request is not known yet, and the client asks again under the same key. */
export const IDEMPOTENCY_KEY_IN_FLIGHT = "KEY_IN_FLIGHT";

/** The code of the `409` for a key whose write landed before its answer was lost: Dispatch will
 *  not run it again and has no answer to replay. The write is done; a client treats it as landed
 *  and reads again what it wrote, except a minted token's secret, which is shown once. */
export const IDEMPOTENCY_KEY_COMMITTED = "KEY_COMMITTED";

/** The code a replay's body carries when Dispatch gives no copy of the first answer: one larger
 *  than it keeps (1 MiB), or a success that holds a deleted post or a version a delete renamed
 *  (`IDEMPOTENCY_KEY_HEADER`). The replay has the first answer's status and this body instead of
 *  the first's, and its message says what the request did, as the key recorded it: a request that
 *  wrote ran, and its caller reads what it wrote; a request that wrote nothing, such as the
 *  markdown round trip or the related-item check, may be sent again under a new key. */
export const IDEMPOTENCY_ANSWER_NOT_KEPT = "ANSWER_NOT_KEPT";

/**
 * The request header a page puts on every `/api` write it makes but the RUM forward (`POST`,
 * `PATCH`, `PUT`, `DELETE`): the login of the person who pressed it. Dispatch answers
 * `409 DISPATCH_LOGIN_CHANGED` before anything runs, its key untouched, when the request's caller
 * is another person or no person at all, so such a write that one person pressed does not run under
 * another's session - another tab signs in in place, and this tab's retry goes out on the new
 * cookie before it learns of it. A refusal of the credential itself, such as the `401` for a lapsed
 * cookie, comes before this check and before the key is read. A write without the header (the
 * `dispatch` command, an agent) is not checked.
 */
export const DISPATCH_LOGIN_HEADER = "Dispatch-Login";

/** The code of the `409` for a write whose `DISPATCH_LOGIN_HEADER` names a login that is not its
 *  caller's: nothing ran. The page drops every write that login pressed. */
export const DISPATCH_LOGIN_CHANGED = "LOGIN_CHANGED";

/**
 * The code of the `503` a `test` handoff (`POST /api/v1/issues/{key}/handoffs/test`, and `POST
 * /api/v2/issues/{key}/handoffs` with phase `test`) answers, in a release whose `test` handoff
 * waits for its issue's check states, when the check states its issue's results changed are not
 * all published within its wait (30 s): nothing is recorded. It is a verdict, not an outage:
 * Dispatch stores it under the request's `IDEMPOTENCY_KEY_HEADER`, so a repeat under that key is
 * answered it again (with `IDEMPOTENCY_REPLAYED_HEADER`) and never writes the handoff once the
 * states settle later. The caller writes the handoff again under a new key. Generated into Go as
 * `contracts.CheckStatesUnsettled`, which the server's keyed layer stores.
 */
export const CHECK_STATES_UNSETTLED = "CHECK_STATES_UNSETTLED";

/**
 * The code of the `503` that `PATCH /api/v2/settings` answers where a change leaves an operator's
 * stop of the merge bot standing and Dispatch has no proof that no merge call or `merge-bot`
 * success post that the bot began before the stop can still begin. The change is saved all the
 * same. It is a verdict, not an outage: Dispatch stores it under the request's
 * `IDEMPOTENCY_KEY_HEADER`, so a repeat under that key is answered it again (with
 * `IDEMPOTENCY_REPLAYED_HEADER`) and does not wait again. The caller reads the settings and sends
 * a new stop under a new key.
 */
export const MERGE_BOT_STOP_UNCONFIRMED = "MERGE_BOT_STOP_UNCONFIRMED";

export const ISSUE_CHECKS_CHANGED = "ISSUE_CHECKS_CHANGED";
export const ISSUE_CHECKS_NOT_PASSING = "ISSUE_CHECKS_NOT_PASSING";
export const ISSUE_CHECKS_UNREADABLE = "ISSUE_CHECKS_UNREADABLE";
export const ISSUE_CLOSE_BASIS_CHANGED = "ISSUE_CLOSE_BASIS_CHANGED";

/** Whether Dispatch's status and code identify an attempt that refused to close the issue. */
export function isIssueCloseRefusal(status: number, code: string | undefined): boolean {
  return (
    (status === 409 && (code === ISSUE_CHECKS_NOT_PASSING || code === ISSUE_CLOSE_BASIS_CHANGED)) ||
    (status === 503 && (code === ISSUE_CHECKS_CHANGED || code === ISSUE_CHECKS_UNREADABLE))
  );
}

export const CARRY_SOURCE_HAS_NO_PASS = "CARRY_SOURCE_HAS_NO_PASS";
export const CARRY_SOURCE_NOT_IN_PULL_REQUEST = "CARRY_SOURCE_NOT_IN_PULL_REQUEST";
export const CHECK_CANNOT_BE_CARRIED = "CHECK_CANNOT_BE_CARRIED";
export const CARRY_BY_IMPLEMENTER = "CARRY_BY_IMPLEMENTER";

/** Maximum Unicode characters in the one-line reason for carrying a pass. */
export const RESULT_CARRY_REASON_MAX = 300;

/**
 * Whether an attempt Dispatch answered with `status` (and `code`, its error body's) ended without
 * Dispatch's verdict on the key, so a client asks again under the same key: an outage (`outage`: a
 * 5xx, a 408 or a 429, which Dispatch does not store, `IDEMPOTENCY_KEY_HEADER`), or
 * `409 IDEMPOTENCY_KEY_IN_FLIGHT` (the first request under the key is still running), which is
 * Dispatch's keyed-write layer rather than an outage. A `storedUnavailable` answer is a stored
 * verdict, so this rule does not retry it. Any other answer outside those outage statuses is
 * Dispatch's verdict, which this rule does not retry, also where the key keeps no answer, as for a
 * 401 and for `403 ISSUE_CREATE_SCOPE_REQUIRED`, which wrote nothing and whose missing grant can be
 * turned on. The page and the `dispatch` command both retry by this rule, and each first takes
 * some answers as Dispatch's refusal, before consulting it. The page takes a Define's 5xx that
 * names a code of Dispatch's own (`INTERNAL`, `DEFINE_NO_MODEL`), a Rewrite's
 * `503 REWRITE_NO_MODEL` (the deployment configures no model for it; a model busy or down for a
 * moment never answers it), and a close's `503 ISSUE_CHECKS_UNREADABLE` (the reads of the issue's
 * checks failed). The command takes an answer that carries `TEXT_REFUSAL_HEADER`.
 */
export function retriesUnderKey(status: number, code: string | undefined): boolean {
  if (storedUnavailable(status, code)) return false;
  return outage(status) || (status === 409 && code === IDEMPOTENCY_KEY_IN_FLIGHT);
}

/**
 * Whether an answer of `status` and `code` is a `503` that Dispatch stores under the request's
 * `IDEMPOTENCY_KEY_HEADER` as its verdict: `CHECK_STATES_UNSETTLED` or
 * `MERGE_BOT_STOP_UNCONFIRMED`. Dispatch stores no other 5xx.
 */
export function storedUnavailable(status: number, code: string | undefined): boolean {
  return status === 503 && (code === CHECK_STATES_UNSETTLED || code === MERGE_BOT_STOP_UNCONFIRMED);
}

/**
 * Whether an answer of `status`, `replayed` (it carried `IDEMPOTENCY_REPLAYED_HEADER`) and parsed
 * `body` is a replay whose first answer Dispatch did not keep: a replayed 2xx whose body is
 * `{ code: IDEMPOTENCY_ANSWER_NOT_KEPT }`. Its caller takes no resource from this body: a write
 * that ran reads what it wrote again, and a call that writes nothing asks again under a new key.
 * An answer that is not a replay is the resource itself, whatever it holds.
 */
export function answerNotKept(status: number, replayed: boolean, body: unknown): boolean {
  return (
    replayed &&
    status >= 200 &&
    status < 300 &&
    typeof body === "object" &&
    body !== null &&
    Reflect.get(body, "code") === IDEMPOTENCY_ANSWER_NOT_KEPT
  );
}

/** The shortest time that Dispatch keeps a key that holds an answer, counted from the key's first request: 24 hours. */
export const IDEMPOTENCY_KEY_TTL_MS = 24 * 60 * 60 * 1000;

/**
 * How long a repeated delivery is recognised, in milliseconds: the window behind the dashboard's
 * promise that a same-mode Retry of a message "won't deliver it twice". This comment is where that
 * promise is stated; every other place that relies on it points here.
 *
 * Dispatch keys a targeted message's send by message and mode (`<message>:<mode>`) and a comment
 * mention's by comment, target, the mode the comment recorded on that mention and, from the
 * second attempt on, the attempt's number (`<comment>:<target>:<the mention's mode>[:<attempt>]`,
 * whatever mode the attempt went in), and the listener makes that key, scoped to the recipient
 * (`agent.<session>.<key>`), the envelope's `dedupe_key`. A Retry of a message in the mode of a
 * send that already landed, and a resend of any one attempt, therefore repeat that frame's dedupe
 * key, and only that: the listener mints a new `event_id` for every send. A Retry of a mention
 * has a key of its own and reaches the session again. Two things recognise the repeat inside this window. The notification
 * stream recognises a repeat of every send or publish that names its `idempotency_key` on the
 * listener's routes, whatever the key's form, and of every key that names its event
 * (`dedupeKeyNamesItsEvent` in `envelope.ts`, which every Dispatch key does). Each host recognises
 * only a key that names its event. A recipient is protected by whichever of them sits between it
 * and the bus:
 *
 * - The notification stream stores such a frame under a MsgId of its dedupe key and topic, so it
 *   keeps one copy and answers the repeat as a duplicate, which the attempt records as
 *   `duplicate`. Every live session is reached from that stored copy — by the relay of its own
 *   consumer — so the stream's check sits between the bus and each of them.
 * - Each host hands its agent at most one frame per such key inside this window, which catches a
 *   repeat the stream's own window no longer holds: a session with host records by those (`repeats`
 *   in `@legion/envoy-client/host/identity`), and a Claude Code session that has none, since its
 *   Envoy id is not its transcript's, by `createDeliveryDedupe` in `@legion/envoy-client/delivery`.
 *   A frame the host answered with an error instead (under Oh My Pi, a BTW whose side turn failed)
 *   was never handed over, so it makes no later frame a repeat, though the stream still suppresses a
 *   re-send under that key inside its window.
 *
 * It fails in three places. A host's `createDeliveryDedupe` holds its keys in memory, so a host
 * that keeps nothing else and restarts after the first frame landed has forgotten it, and a Retry
 * reaches that agent a second time; that is ordinary, not rare: `claude --resume` starts a new
 * channel process on the same conversation, and a Sandbox pod resumes its session in a new process.
 * Two plugins remember past a restart. From the releases that carry
 * `@legion/envoy-client/host/records`, pi-envoy records each frame in the session's journal, and
 * claude-envoy in a file of the session, for as long as the conversation lasts. Both drop a Retry
 * for 72 hours after the agent saw the message, unless the words were corrected since. For a Claude
 * Code session without host records, claude-envoy, from the releases that carry
 * `@legion/envoy-client/delivery-ledger`, keeps a ledger of the frames its session was handed, in a
 * file per session id, for 72 hours and up to 20,000 frames. Only a crash between the hand-over and
 * that save still lets that Retry through. Older plugins still forget, and the dashboard cannot
 * tell which one a session runs. The stream stores a re-send of an attempt the session answered
 * with an error no more than any other repeat, so the session never receives it, and its attempt
 * reads as a duplicate. The dashboard therefore offers no same-mode Retry for such an attempt. For
 * a targeted message it points at a mode change, which is a new key for a person's or an agent's
 * message, and for a mention at a new comment. A Retry of a comment's mention is an attempt with a
 * key of its own in every mode, so it reaches the session again. And `createDeliveryDedupe` keeps at
 * most `DELIVERY_DEDUPE_KEY_LIMIT` keys, forgetting the oldest past it, so a re-send of a key that a
 * host using it was handed before that many later ones reaches the agent again. The limit is two and
 * a half times what the whole stream stored in one window when it was set, so a host reaches it only
 * once traffic grows past that or a producer floods a topic it follows.
 *
 * Past the window neither takes the key for a repeat, and a same-mode retry is a second delivery. A
 * repeat under a key of the caller's own form is recognised by the stream alone, so after this
 * window it is stored and delivered again. The dashboard makes the promise only inside the window,
 * counted from the latest attempt where there is one, and names the restart
 * (`packages/dispatch/web/src/features/conversation/delivery.ts`).
 * `scripts/gen-go.ts` emits this as `contracts.DeliveryDuplicateWindow`, which `bus/stream.go`
 * uses for both the stream's duplicate window and its retention.
 *
 * It also bounds webhook redelivery dedupe: a GitHub or Slack envelope is stored under a MsgId
 * of its delivery id, and GitHub redelivers deliveries up to three days old, so a window shorter
 * than that lets a GitHub redelivery be stored, and handed to a host, twice.
 *
 * This window bounds a *delivery* retry, not a repeated *write*: a write's `Idempotency-Key`
 * (`IDEMPOTENCY_KEY_HEADER`) is recognised for `IDEMPOTENCY_KEY_TTL_MS`, however late within
 * that the repeat arrives.
 */
export const DELIVERY_DUPLICATE_WINDOW_MS = 72 * 60 * 60 * 1000;

/** `DELIVERY_DUPLICATE_WINDOW_MS` in whole hours, for text that names the window. */
export const DELIVERY_DUPLICATE_WINDOW_HOURS = DELIVERY_DUPLICATE_WINDOW_MS / 3_600_000;

/**
 * The cause a delivery attempt records when the listener never answered its send. The listener
 * publishes before it answers, so a send whose answer missed the window may already have reached
 * the recipient — which is what makes re-sending a person's or an agent's targeted message in
 * another mode a genuine second delivery, and what the dashboard keys that wording on
 * (`POSSIBLY_DELIVERED_CAUSES`). Generated into Go as `contracts.ReceiptTimeoutCause`, so the
 * string the server writes and the string the dashboard recognises are one literal.
 *
 * It is the CAUSE only: the advice that follows from it expires with
 * `DELIVERY_DUPLICATE_WINDOW_MS`, so it is composed at render time and never stored.
 */
export const RECEIPT_TIMEOUT_CAUSE =
  "The listener didn't answer within the send window; the message may already have been delivered.";

/**
 * The error a delete settles each send of its post still pending with: the post's delete ended
 * the attempt, and nothing more - not whether its frame had already reached the session. Each
 * such attempt also gets a failed receipt carrying it. Generated into Go as
 * `contracts.DeletedPostDeliveryError`, so the string the server writes and the string the
 * dashboard reads a delete's receipts and attempts by are one literal.
 */
export const DELETED_POST_DELIVERY_ERROR = "ended by the post's delete";

interface FailedSendTimes {
  readonly first_tried_at?: string | null | undefined;
  readonly stopped_at?: string | null | undefined;
}

/** Whether Dispatch gave a send up without having tried it once. */
export function sendNeverTried({ first_tried_at, stopped_at }: FailedSendTimes): boolean {
  return stopped_at != null && first_tried_at == null;
}

/** Rounded to a minute first, since a send that ends a day after its write is first tried a moment
 *  into that day. */
function timeTried(ms: number): string {
  const minutes = Math.round(ms / 60_000);
  const [count, unit] = minutes < 60 ? [minutes, "minute"] : [Math.floor(minutes / 60), "hour"];
  return `${count} ${unit}${count === 1 ? "" : "s"}`;
}

/**
 * Why a send failed, and, where Dispatch kept the times of the attempt, when it first tried it
 * and when it gave up. The dashboard and the `dispatch` command both read a failed attempt by
 * these words, and each gives the way it writes a time: the page in its reader's zone, the command
 * in UTC. An attempt that the post's delete ended gives its reason alone: the delete says when it
 * ended.
 */
export function failedSendText(
  reason: string,
  { first_tried_at: tried, stopped_at: stopped }: FailedSendTimes,
  moment: (at: string) => string
): string {
  if (stopped == null || reason === DELETED_POST_DELIVERY_ERROR) return reason;
  const because = `${reason}${/[.!?]$/.test(reason) ? "" : "."}`;
  if (tried == null) {
    return `${because} Dispatch never tried to send it, and gave up at ${moment(stopped)}.`;
  }
  const ms = Date.parse(stopped) - Date.parse(tried);
  return ms < 60_000
    ? `${because} Dispatch tried at ${moment(tried)} and gave up within a minute.`
    : `${because} First tried at ${moment(tried)}. Dispatch gave up after ${timeTried(ms)}, at ${moment(stopped)}.`;
}

/**
 * The cause a delivery attempt records when the listener answered its send 503 with the code that
 * says the message may be stored (`maybe_stored`): the listener published it and the message bus
 * never acknowledged the publish, so it may already have reached the recipient, as a receipt
 * timeout may. It is a cause of its own so the attempt's record names what happened - the listener
 * answered, and could not confirm the store - and the dashboard words it as such while giving it
 * the receipt timeout's possible-second-delivery warning (`POSSIBLY_DELIVERED_CAUSES`). Generated
 * into Go as `contracts.StoreUnconfirmedCause`.
 *
 * It is the CAUSE only, as `RECEIPT_TIMEOUT_CAUSE` is.
 */
export const STORE_UNCONFIRMED_CAUSE =
  "The listener sent the message but could not confirm it was stored; the message may already have been delivered.";

/**
 * The cause a delivery attempt of a post to a role records when the copy the Envoy listener kept
 * for the role ended after a forward of it to the role's holder began and was never confirmed
 * (the expiry notice's `forward_unconfirmed`): the stream may hold that forward, so the holder may
 * already have the message, as a receipt timeout's recipient may. Dispatch settles such an
 * attempt `failed` with it (`model.KeptDeliveryExpiredError` in
 * packages/envoy/internal/dispatch/model), and the dashboard gives it the receipt timeout's
 * possible-second-delivery warning (`POSSIBLY_DELIVERED_CAUSES`). Generated into Go as
 * `contracts.KeptForwardUnconfirmedCause`.
 *
 * It is the CAUSE only, as `RECEIPT_TIMEOUT_CAUSE` is.
 */
export const KEPT_FORWARD_UNCONFIRMED_CAUSE =
  "The Envoy listener kept this message for the role, and a forward to its holder was not confirmed before the listener dropped it; the message may already have been delivered.";

/**
 * The cause a send to a role records when Envoy's role service did not say what became of it
 * (`maybe_stored`): its answer was lost, or the service itself could not tell, so the message may
 * already have reached the role's holder, as a receipt timeout's recipient may. The dashboard gives
 * it the receipt timeout's possible-second-delivery warning (`POSSIBLY_DELIVERED_CAUSES`).
 * Generated into Go as `rolesend.UnconfirmedCause`.
 *
 * It is the CAUSE only, as `RECEIPT_TIMEOUT_CAUSE` is.
 */
export const ROLE_SEND_UNCONFIRMED_CAUSE =
  "Envoy did not confirm that it took the message for the role; the message may already have been delivered.";

/**
 * The cause a send to a role records when Envoy's role service ended it because no session confirmed
 * the message in time (`ended` with the reason `expired`): an agent can have read the message, and
 * acted on it, without a receipt. The dashboard gives it the receipt timeout's
 * possible-second-delivery warning (`POSSIBLY_DELIVERED_CAUSES`). Generated into Go as
 * `rolesend.UnreadCause`.
 *
 * It is the CAUSE only, as `RECEIPT_TIMEOUT_CAUSE` is.
 */
export const ROLE_SEND_UNREAD_CAUSE =
  "Envoy stored the message for the role, and no session confirmed in time that it read it; the message may already have been delivered.";

/** The cause of a failed delivery for a reader who may not see the agent: it stands in the place of
 * every stored cause, so a send with it may have reached the agent. Generated into Go as
 * `contracts.HiddenDeliveryCause`. */
export const HIDDEN_DELIVERY_CAUSE = "the delivery failed";

/** The causes whose send may already have reached the recipient, so that re-sending it in another
 * mode delivers it a second time. The dashboard gives that warning for these and for
 * `HIDDEN_DELIVERY_CAUSE`. Generated into Go as `rolesend.PossiblyDeliveredCauses`. */
export const POSSIBLY_DELIVERED_CAUSES: readonly string[] = [
  RECEIPT_TIMEOUT_CAUSE,
  STORE_UNCONFIRMED_CAUSE,
  KEPT_FORWARD_UNCONFIRMED_CAUSE,
  ROLE_SEND_UNCONFIRMED_CAUSE,
  ROLE_SEND_UNREAD_CAUSE,
];

/** The kinds a search result and a write suggestion are one of. The route table carries `kind`
 *  as a plain string, and this is the closed list it means. */
export const SEARCH_RESULT_KINDS = ["issue", "document", "comment", "ask", "message"] as const;

/** `SearchResponse.degraded` when the meaning half did not run for this request, because no
 *  query embedding came back or because every meaning-search slot stayed held through the
 *  search's short wait for one, and the search answered by keywords alone. A busy search shares
 *  this value rather than having one of its own because every released client already reads it
 *  as keyword-only and drops a value it does not know, which then warns of nothing (envoy-client's
 *  search-answer.test.ts, "a busy search's answer prints the keyword-only warning that released
 *  clients print"). Where a busy search's keywords found nothing, Dispatch answers
 *  `503 SEARCH_BUSY` instead, since an empty page would not show that nothing matches. */
export const SEARCH_DEGRADED_EMBEDDER_UNAVAILABLE = "embedder_unavailable";

/** `SearchResponse.degraded` when the meaning statement timed out and keyword search found hits. */
export const SEARCH_DEGRADED_MEANING_TIMEOUT = "meaning_timeout";

/** `SearchResponse.degraded` when a search of the present ran while one or more of the search
 *  indexes it reads was missing or still being built, as after a deploy that adds or changes
 *  one: the search answered from the indexes that were built, so its keyword half may lack the
 *  items of a kind whose own index was missing, the title list, the exact count or the ranking
 *  across kinds. An answer already marked for its meaning half keeps that mark. */
export const SEARCH_DEGRADED_INDEXES_BUILDING = "indexes_building";

/** `SearchResponse.degraded` when a search ran its meaning half without one of its
 *  slices: a document or comment slice whose project's graph was missing or not yet read into
 *  memory, a slice whose walk outran its share of the search's time, a reach read that failed, or
 *  a graph that a rebuild swapped in while the search ran. The search record's `degraded_cause`
 *  names which. Every other part of the search ran. Takes precedence over `indexes_building`. */
export const SEARCH_DEGRADED_MEANING_PARTIAL = "meaning_partial";

/** The operator forms `GET /api/v1/search` reads in the words a person wrote: a `"phrase"` in
 *  quotes, the `OR` between two words, and a `-word` the search leaves out. Each is generated
 *  into Go as `contracts.SearchOperatorPhrase`, `SearchOperatorOr` and `SearchOperatorExclude`,
 *  so the string Dispatch answers and the string a client reads it by cannot drift apart. */
export const SEARCH_OPERATOR_PHRASE = "phrase";

export const SEARCH_OPERATOR_OR = "or";

export const SEARCH_OPERATOR_EXCLUDE = "exclude";

export const SEARCH_OPERATORS = [
  SEARCH_OPERATOR_PHRASE,
  SEARCH_OPERATOR_OR,
  SEARCH_OPERATOR_EXCLUDE,
] as const;

/** The line a client shows beside the hits of a broadened answer (`query.broadened`): it names the
 *  conditions the search dropped, not what each hit holds. The dashboard, `dispatch search` and
 *  the `dispatch_search` tool's description word it once, here. */
export const SEARCH_BROADENED_NOTICE =
  "No item met the phrase, -word or OR as written, so those conditions were dropped.";

/** The line a client shows beside the hits of an answer whose keyword half left words out
 *  (`query.words_left_out`). The dashboard and `dispatch search` word it once, here. */
export function searchWordsLeftOutNotice(count: number): string {
  const left = count === 1 ? "1 word was" : `${count} words were`;
  return `This search has too many different words, so ${left} left out of the keyword search. Items that match only what was left out can be missing from the results and the count.`;
}

/** The members `GET /api/v1/search` carried before `GET /api/v1/search/results` was added.
 *  `session` is among them because every build's search accepts it, so a request carrying it is one
 *  an older build
 *  serves correctly and must not be sent to a path that build refuses. */
export const SEARCH_MEMBERS_EVERY_BUILD_READS = [
  "q",
  "project",
  "limit",
  "offset",
  "session",
] as const;

/** Whether every member a search request carries is one of `SEARCH_MEMBERS_EVERY_BUILD_READS`,
 *  which is the one rule that picks a search's path: a request carrying anything beyond them
 *  goes to `GET /api/v1/search/results`. A Dispatch released before that route answers the
 *  new path `404 no route`, which is a refusal, where it answers `GET /api/v1/search` `200` with
 *  the member dropped, which is unnarrowed rows under the filters a person chose. A key whose
 *  value is `undefined` is not carried, which is how a client builds a request out of
 *  optional filters, and the keys are read from the request itself, so a member added later
 *  routes itself. */
export function everyBuildReadsSearch(request: object): boolean {
  const read: readonly string[] = SEARCH_MEMBERS_EVERY_BUILD_READS;
  return Object.entries(request).every(
    ([member, value]) => value === undefined || read.includes(member)
  );
}

/** The code of the `401` Dispatch itself answers a request whose sign-in it reads and cannot
 *  resolve to a person - no session cookie, one it cannot read, one whose generation it has
 *  revoked, or a membership the sign-in issuer no longer confirms (`identity.WriteError`). A `401`
 *  without it may have come from something in front of Dispatch, an authenticating proxy among
 *  them, and says nothing about the session: a sign-out answered that way did not go through. */
export const AUTH_NO_IDENTITY = "NO_IDENTITY";

/**
 * The code of the `403` for a request by a read-only token to a route that does not take one, such
 * as a write. Every token that holds `read` is read-only: one
 * the secrets broker minted from a read entry or narrowed when its trade asked for `read`,
 * and a personal token minted with `read`.
 * Dispatch refuses the token before the handler runs and before the idempotency key is read. The
 * refused request claims no key and writes only the record of the token's use: a broker token's
 * spent DPoP proof and, where the Dispatch process holds no memory of the tie, its session's tie
 * to the token's person (on the first request of its session in the process, when the token
 * names another person than the one the process last tied the session to, or when the process's
 * memory of 4096 sessions dropped it), or a personal token's last use. No sign-in or other scope
 * makes the refused request possible for that token. The document socket admits a read-only
 * personal token that also holds `person`, as a read, so there this code refuses only a read-only
 * token the secrets broker issued.
 */
export const DISPATCH_READ_ONLY_TOKEN = "READ_ONLY_TOKEN";

/**
 * The code of the `403` for a request by an approve-only token - the token the secrets broker
 * mints for a person's approve grant and spends through Cipher's proxy, of the OAuth scope
 * `approve` alone - to a route outside both the approve list (the routes whose declaration
 * states `ApproveOnly` and their `/api/v2` successors) and the caller-introspection routes,
 * and for a body that the listed route does not take from it, such as an answer of an ask that is
 * not an approval request. The route ran nothing, and the request wrote only the record of the
 * token's use: its spent DPoP proof and, where the Dispatch process holds no memory of the tie, its
 * session's tie to the token's person (on the first request of its session in the process, when the
 * token names another person than the one the process last tied the session to, or when the
 * process's memory of 4096 sessions dropped it). No sign-in or other scope makes the request
 * possible for that token.
 */
export const DISPATCH_APPROVE_ONLY_TOKEN = "APPROVE_ONLY_TOKEN";

/**
 * The code of a `403` when a delegated session token requests an operation, body or project
 * outside its delegation policy. Dispatch permits session reads, text-only answer-loop writes
 * in the token's project and authorized projectless delivery replies. The listener permits
 * only a direct send from the subject session. Refused requests run no handler effect and
 * claim or replay no idempotency key.
 */
export const DISPATCH_DELEGATION_ONLY_TOKEN = "DELEGATION_ONLY_TOKEN";

/**
 * The code of the `403` for a request by a read-only token that carries a cut (the broker's
 * `as_of`: the past time the token reads at) to `GET /ws/live`, to `GET /ws/doc/{room}` or to a
 * read that holds no past answer, except `GET /api/v1/whoami`, `GET /api/v2/me`, the
 * `reference-reads` routes and the caller-introspection routes. A route that answers `as_of`
 * answers such a token as of its cut, whatever `as_of` the request sends. `GET /api/v1/whoami` and
 * `GET /api/v2/me` name the cut; the caller-introspection routes, `GET /api/v2/openapi` and
 * `GET /api/v2/me/invocations/{id}`, answer with no cut.
 * Dispatch refuses the request and names the cut rather than answering with the present.
 */
export const DISPATCH_AS_OF_TOKEN_NOT_SERVED = "AS_OF_TOKEN_NOT_SERVED";

/**
 * The close code the document websocket (`/ws/doc/{room}`) refuses a room with when the tree it
 * holds is outside the Proof schema: it completes the upgrade and closes with this code, and
 * `DOCUMENT_SCHEMA_CLOSE_REASON`, before any sync, so a browser editor never receives a tree it
 * would normalize and write back. It is in the private 4000-4999 range beside Hocuspocus's own 4401
 * and 4403, and the dashboard reads it as the document's repair state, never as a dropped
 * connection to retry: it drops its copy of the document and reads the document again before it
 * connects again. A process that switches block schema closes every document socket it holds with
 * this code and `DOCUMENT_SCHEMA_CLOSE_REASON` too. The websocket also closes with this code, with
 * the reason "the document was rebuilt after this page loaded it", a read-write browser whose
 * update hands back the history a rebuild of the document replaced, which needs that same fresh
 * copy; a change to how the dashboard reads this code keeps that. Generated into Go as
 * `contracts.DocumentSchemaCloseCode`.
 */
export const DOCUMENT_SCHEMA_CLOSE_CODE = 4409;

/**
 * The close code the document websocket (`/ws/doc/{room}`) refuses a room with when the tree it
 * holds has an element that this Dispatch process's build cannot read: a newer build wrote it while
 * two builds serve one database during a release. It completes the upgrade and closes with this
 * code, and `DOCUMENT_NEWER_CONTENT_CLOSE_REASON`, before any sync, so a browser editor never
 * receives a tree it would write back without that element. The pinned `@hocuspocus/provider`
 * (2.15.3) stops reconnecting only on 4401, on 1009 and, unless its `quiet` is set, on 4403
 * (`HocuspocusProviderWebsocket.ts` `onClose`), so it reconnects on this code with its backoff, and
 * a later attempt can reach a build that reads the document. 425 is HTTP's "Too Early". Generated
 * into Go as
 * `contracts.DocumentNewerContentCloseCode`.
 */
export const DOCUMENT_NEWER_CONTENT_CLOSE_CODE = 4425;

/** The reason the document websocket closes with `DOCUMENT_NEWER_CONTENT_CLOSE_CODE`: the code reads
 *  of that document answer (`409 DOC_NEWER_CONTENT`). Generated into Go as
 *  `contracts.DocumentNewerContentCloseReason`. */
export const DOCUMENT_NEWER_CONTENT_CLOSE_REASON = "DOC_NEWER_CONTENT";

/**
 * The close code of a document socket whose page the live processes no longer admit, or that they
 * alone held read-only and now admit. The close waits at most a second for the frame in flight, so
 * a slow peer can read an abnormal close (1006) instead. Hocuspocus reconnects on this code to have
 * the page's admission judged again. Use it, after document deletion, on the open socket of a page
 * without the `document-delete` capability, because that page destroys its editor on
 * DOCUMENT_DELETED_CLOSE_CODE and may still hold unsaved typing. Generated into Go as
 * `contracts.DocumentAdmissionRevokedCloseCode`.
 */
export const DOCUMENT_ADMISSION_REVOKED_CLOSE_CODE = 4412;

/** The reason the document websocket closes with `DOCUMENT_ADMISSION_REVOKED_CLOSE_CODE`.
 *  Generated into Go as `contracts.DocumentAdmissionRevokedCloseReason`. */
export const DOCUMENT_ADMISSION_REVOKED_CLOSE_REASON = "DOC_ADMISSION_REVOKED";

/**
 * The attributes of an image that `schema_creatable` leaves out, although a build creates them: the
 * link around a picture and its title. An editor built before them drops them from its copy of a
 * document and takes no text with them, so it is judged by the document: it is read-only where one
 * held a linked picture when its page connected, and writes everywhere else. This is an exception
 * for these two. The number guards every other element, and an attribute whose loss costs text does
 * not belong here. Generated into Go as `contracts.UncountedImageAttributes`.
 */
export const UNCOUNTED_IMAGE_ATTRIBUTES = ["link", "linkTitle"] as const;

/**
 * The code of the `409` Dispatch answers an id written as a prefix two items or more carry, such as
 * in a page address, a `dispatch://` reference or the path of a route. `candidates` then lists the
 * items it names, at most ten, in id order, for the caller to write more of the id or to choose
 * one. Generated into Go as `contracts.IDAmbiguous`.
 */
export const ID_AMBIGUOUS = "ID_AMBIGUOUS";

/** The close code Dispatch ends a live socket with once the socket reaches its age, a random point
 *  in [LIVE_SOCKET_MIN_AGE_MS, LIVE_SOCKET_MAX_AGE_MS), once the Identity-Aware Proxy assertion
 *  its upgrade carried expires (`DISPATCH_IDENTITY=iap`), or once the check of its credential
 *  cannot reach the broker, runs past its bound or has only a stale answer. It is in the private
 *  4000-4999 range, apart from the 4000 a page closes a silent socket with: the page reopens at
 *  once and resumes every subscription, showing no pill and refreshing nothing. */
export const LIVE_SOCKET_MAX_AGE_CLOSE = 4001;

/** How a verified service token's subject reads wherever an actor is shown.
 *
 *  A Kubernetes subject — exactly `system:serviceaccount:<namespace>:<name>` —
 *  renders `<namespace>/<name>`, because the namespace is the half that
 *  disambiguates: every namespace has a `default` service account, so the name
 *  alone names no one once a second namespace authenticates. Every other
 *  subject renders whole. Truncating a subject whose shape is unknown is the
 *  mistake this rule exists to undo, so the fallback shows all of it.
 *
 *  The persisted actor always carries the full subject; this is presentation. */
export function serviceSubjectLabel(subject: string): string {
  const parts = subject.split(":");
  if (
    parts.length === 4 &&
    parts[0] === "system" &&
    parts[1] === "serviceaccount" &&
    parts[2] !== "" &&
    parts[3] !== ""
  ) {
    return `${parts[2]}/${parts[3]}`;
  }
  return subject;
}

/** How the message of a Dispatch process's `404` starts when the process has no route for the
 *  request ("no route for GET /api/v2/…"). While a release rolls out, two builds of Dispatch
 *  answer, and the older one answers this way for a route only the newer one serves. No handler
 *  ran, so a client may send the request again whatever its method. */
export const NO_ROUTE_MESSAGE_PREFIX = "no route for ";

/** The waits before each new attempt of a request a Dispatch process answered with no route. Each
 *  wait is jittered by ±25 % (`jitteredDelay`), so the attempts of many clients spread out, and
 *  each attempt may reach another process. */
export const NO_ROUTE_RETRY_DELAYS_MS: readonly number[] = [1_000, 2_000, 4_000];

/** What a client says when every attempt of a request met a Dispatch process with no route for it. */
export const NO_ROUTE_ROLLING_RELEASE_MESSAGE =
  "The Dispatch process that answered does not offer this action yet, because a new release of " +
  "Dispatch is in progress. Try again in one minute.";

/** Waits `ms` milliseconds, or until `signal` aborts. A client takes one so that a test does not
 *  wait. */
export type Sleep = (ms: number, signal?: AbortSignal | null) => Promise<void>;

/** The `Sleep` a client waits with when its caller gives none: a timer. When `signal` aborts,
 *  before or during the wait, the wait rejects at once with the signal's reason, so an aborted
 *  request sends nothing more. */
export const sleep: Sleep = (ms, signal) => {
  const { promise, resolve, reject } = Promise.withResolvers<void>();
  if (signal?.aborted) {
    reject(signal.reason);
    return promise;
  }
  const abort = () => {
    clearTimeout(timer);
    reject(signal?.reason);
  };
  const timer = setTimeout(() => {
    signal?.removeEventListener("abort", abort);
    resolve();
  }, ms);
  signal?.addEventListener("abort", abort, { once: true });
  return promise;
};

const JITTER = 0.25;

/** `ms` jittered by ±25 %: a wait of `NO_ROUTE_RETRY_DELAYS_MS`, as a client waits it
 *  (`retryNoRoute`, and the Dispatch write client's own loop). */
export function jitteredDelay(ms: number): number {
  return ms * (1 - JITTER + Math.random() * 2 * JITTER);
}

export const NO_ROUTE_RETRY_LONGEST_MS =
  NO_ROUTE_RETRY_DELAYS_MS.reduce((total, delay) => total + delay, 0) * (1 + JITTER);

const ACCEPT_TIMEOUT_MS = 10_000;

/** How long a session's take of a post waits on Dispatch before the post arrives as a card. A
 *  comment's take alone can reach a process of a build without its route, so it alone has time for
 *  the waits between sends. */
export const USER_TURN_ACCEPT_TIMEOUT_MS: Readonly<Record<"message" | "comment", number>> = {
  message: ACCEPT_TIMEOUT_MS,
  comment: ACCEPT_TIMEOUT_MS + NO_ROUTE_RETRY_LONGEST_MS,
};

/**
 * Runs `attempt` until a Dispatch process that serves the route answers. An attempt `isNoRoute`
 * recognises is made again after each of `NO_ROUTE_RETRY_DELAYS_MS`, jittered (`jitteredDelay`)
 * and waited with `options.sleep` (a timer, `sleep`, when the caller names none): while a release
 * rolls out, two builds of Dispatch answer, and the next attempt may reach the build that serves
 * the route. No handler ran, so this is safe for every method, and every attempt is the same
 * request. After the last attempt it throws what `options.exhausted` builds, which is the
 * caller's own error for `NO_ROUTE_ROLLING_RELEASE_MESSAGE`. Anything else `attempt` throws is
 * thrown on at once, and an abort of `options.signal` during a wait rejects with the abort's
 * reason, so nothing more is sent.
 */
export async function retryNoRoute<T>(
  attempt: () => Promise<T>,
  isNoRoute: (error: unknown) => boolean,
  options: {
    readonly exhausted: () => Error;
    readonly sleep?: Sleep;
    readonly signal?: AbortSignal | null;
  }
): Promise<T> {
  const wait = options.sleep ?? sleep;
  for (const delay of [...NO_ROUTE_RETRY_DELAYS_MS, undefined]) {
    try {
      return await attempt();
    } catch (error) {
      if (!isNoRoute(error)) throw error;
      if (delay === undefined) break;
    }
    await wait(jitteredDelay(delay), options.signal);
  }
  throw options.exhausted();
}

/**
 * Every event type Dispatch writes to its log, sorted: the members of the `DispatchEvent` union,
 * held to it by `EVENT_TYPE_MEMBERS`. `scripts/gen-go.ts` writes it into envoy's
 * `internal/contracts` as `DispatchEventTypes`, so a Go reader of every type learns of a new one
 * from the same list.
 */
export const DISPATCH_EVENT_TYPES: readonly EventType[] = (
  Object.keys(EVENT_TYPE_MEMBERS) as EventType[]
).sort();

/**
 * Whether `value` names an event type of the `DispatchEvent` union, so a reader of a frame can
 * narrow its `type` before it reads the frame as that event. `Object.hasOwn`, not `in`:
 * `EVENT_TYPE_MEMBERS` inherits `Object.prototype`, so `in` would read `constructor` or
 * `toString` as an event type.
 */
export function isEventType(value: string): value is EventType {
  return Object.hasOwn(EVENT_TYPE_MEMBERS, value);
}

export const WITHHELD_EVENT_TYPE = "event.withheld";

/** The known causes of an HTTP Stop refusal with code `AGENT_NO_ANSWER`. */
export const AGENT_INTERRUPT_NO_ANSWER_CAUSES = ["no_responder", "timeout", "unreadable"] as const;

/** Reads a known Stop no-answer cause without loading the response schema. */
export function readAgentInterruptNoAnswerCause(
  payload: unknown
): (typeof AGENT_INTERRUPT_NO_ANSWER_CAUSES)[number] | undefined {
  if (typeof payload !== "object" || payload === null || Array.isArray(payload)) return undefined;
  const response = payload as { code?: unknown; error?: unknown; cause?: unknown };
  if (response.code !== "AGENT_NO_ANSWER" || typeof response.error !== "string") return undefined;
  const responseCause = response.cause;
  for (const cause of AGENT_INTERRUPT_NO_ANSWER_CAUSES) {
    if (responseCause === cause) return cause;
  }
  return undefined;
}
