import { ISSUE_UPDATE_PATCH_FIELDS, isIssueCloseRefusal } from "@legion/contracts";
import { mayHaveReachedServer } from "@legion/contracts/http-status";
import { commandLine } from "../dispatch-command";
import {
  DispatchGatewayError,
  DispatchNoRouteError,
  DispatchServiceError,
  type DispatchWriteUnsettledError,
} from "../dispatch-http";
import type { Owner } from "../dispatch-owner";
import { messageFor } from "../errors";
import { optionalString } from "./context";
import { withWriteRecipients } from "./results";

/**
 * A Dispatch refusal carrying its own code in the message the host shows: the code
 * (ISSUE_CLAIMED, CLAIM_CONTENDED, EXTERNAL_LINK_TAKEN, ...) is the part an agent acts on, and
 * the prose alone hides it. Only the message changes: every other field of the refusal
 * (`candidates`, `current`, `mismatches`, `issues`, `changed`, `unguardedBlocks`, `textRefusal`,
 * `hint`) rides along, since a caller reads them off the error it catches. An error that is not a
 * refusal is returned as it is, so a caller's `throw refusalWithCode(error)` rethrows it
 * untouched. This returns rather than throws, so the throw stays at the call site, where a reader
 * of the handler sees that the path ends there.
 *
 * A gateway's answer stays a `DispatchGatewayError`, and the caller's account of what its call did
 * joins it in one sentence. Where the request may have reached Dispatch (`mayHaveReachedDispatch`),
 * the client's advice could judge only from the method (a write is told to check whether it took
 * effect), so that account, which knows what its call did, takes its place and must say what to do;
 * otherwise the request never reached Dispatch, and the account follows the client's advice.
 */
export function refusalWithCode(error: unknown, ...clauses: string[]): unknown {
  const suffix = clauses.filter((clause) => clause !== "").join("; ");
  const joined = suffix === "" ? "" : `; ${suffix}`;
  if (error instanceof DispatchGatewayError) {
    let told = error.message;
    if (joined !== "") {
      told = error.mayHaveReachedDispatch
        ? `${error.answer}${joined}`
        : `${error.answer}, so ${error.advice}${joined}`;
    }
    return new DispatchGatewayError(
      error.status,
      error.answer,
      error.advice,
      `${error.code}: ${told}`
    );
  }
  if (!(error instanceof DispatchServiceError)) return error;
  // A message that ends a sentence (a parent-status conflict's does) takes the clauses as a
  // sentence of their own, as withAccount joins its account.
  const told =
    joined !== "" && /[.!?]$/.test(error.message)
      ? `${error.message} ${suffix.charAt(0).toUpperCase()}${suffix.slice(1)}`
      : `${error.message}${joined}`;
  // `error` as the details keeps its members; `retryAfterMs` is passed apart, as it is no member.
  return new DispatchServiceError(
    error.code,
    error.status,
    `${error.code}: ${told}`,
    error,
    error.retryAfterMs
  );
}

/** The CLI's account of a search Dispatch could not run now, by Dispatch's code. */
const SEARCH_NOT_RUN = {
  SEARCH_BUSY:
    "Dispatch search is overloaded: the meaning half of this search never ran, so its result is unknown, not empty.",
  SEARCH_TIMEOUT: "Dispatch search ran past its time limit, so its result is unknown, not empty.",
} as const;

/** Whether `code` is one `SEARCH_NOT_RUN` words. `Object.hasOwn`: the map inherits
 *  `Object.prototype`, so a code `constructor` or `toString` would read one of its functions. */
function isSearchNotRunCode(code: string): code is keyof typeof SEARCH_NOT_RUN {
  return Object.hasOwn(SEARCH_NOT_RUN, code);
}

/**
 * Dispatch's `503` refusal of a search it could not run now (`SEARCH_NOT_RUN`), with advice that
 * replaces Dispatch's own "try again": each search an agent runs again, or words again, adds to
 * the load that refused it. Any other error is returned as it came, so a caller's
 * `throw searchNotRun(error)` rethrows it untouched.
 */
export function searchNotRun(error: unknown): unknown {
  if (!dispatchAnswered(error, 503) || !isSearchNotRunCode(error.code)) return error;
  return new DispatchServiceError(
    error.code,
    error.status,
    `${SEARCH_NOT_RUN[error.code]} Do not run this search again or reword it now. Continue ` +
      "without its results: dispatch issue and dispatch ask check for related items on their own.",
    error,
    error.retryAfterMs
  );
}

/**
 * What a `409 PARENT_STATUS_CONFLICT` prints for the command `tool` it answered, called with
 * `args` as its caller typed them (`runDispatchCli`): the refusal's own message, then each issue
 * that holds the rule as `KEY [status] title`, then what to do next. Dispatch's rule is that a
 * closed issue has no open issue below it, and it judges only the pairs a write changes, so that
 * last part follows what the call changed, and names no step that the rule refuses:
 *
 * - A create (`dispatch issue`) is refused only under a closed parent, which the refusal names,
 *   and takes no flag that reopens it: it prints how to reopen that parent first, with a plain
 *   status change, which also moves the closed issues above it where Dispatch keeps the rule, or
 *   to file the issue elsewhere.
 * - A reparent (`dispatch issue-update --parent P`) is refused for P, closed, which the issue is
 *   not under yet, and no flag of the command reopens P. So it prints how to reopen P first, then
 *   the reparent to run again, naming `--issue` and `--status` only where the call did, or to
 *   name an open parent or none. Reopening P moves no sequence of this issue, so the reparent
 *   keeps the call's flags, its sequence among them. A child that holds the rule against the
 *   close the reparent also wrote prints the flags that answer the issues under the issue, which
 *   go with `--status` alone, and a closed issue takes no `--parent`: the reparent goes first,
 *   without the close, and the close after it, in a call of its own.
 * - A close prints the flags of `dispatch issue-update --status` that answer the open issues
 *   under the issue. Those flags go with the status alone (and the reason of a close), so beside
 *   any other field it also says to send the other changes in a call of their own.
 *
 * `issue` is absent from `args` when the owner came from `LEGION_ISSUE`, which a command run again
 * without `--issue` resolves the same way, so a line names `--issue` only where the call did.
 * Dispatch writes each issue's status into the message too, so a reader that takes no `issues`
 * still sees them. Undefined for any other error, and for a conflict that names no issue, which
 * prints as its message alone.
 */
export function parentStatusConflictLines(
  error: unknown,
  tool: string,
  args: Readonly<Record<string, unknown>>
): string[] | undefined {
  if (!dispatchAnswered(error, 409) || error.code !== "PARENT_STATUS_CONFLICT") return undefined;
  const issues = error.issues ?? [];
  if (issues.length === 0) return undefined;
  const parents = issues.filter((issue) => issue.relation === "parent").map(({ key }) => key);
  const below = issues.filter(
    (issue) => issue.relation === "child" || issue.relation === "descendant"
  );
  return [
    messageFor(error),
    ...issues.map((issue) => `${issue.key} [${issue.status}] ${issue.title}`),
    ...nextSteps(tool, args, parents, {
      holds: below.length > 0,
      belowClosedChild: below.some((issue) => issue.relation === "descendant"),
    }),
  ];
}

const CHILD_FLAGS =
  "dispatch issue-update --status takes --unlink-children, which removes its open children from it, or --include-children, which moves the open issues under the issue with it.";

/** The flags line where the refusal names an issue below a closed child (relation `descendant`):
 *  unlink_children removes only the issue's open children, so only include_children answers it. */
const DESCENDANT_FLAGS =
  "dispatch issue-update --status takes --include-children, which moves the open issues under the issue with it, at every depth. --unlink-children removes only its open children, so it leaves each issue named below a closed child.";

/** The call that reopens `key`, with the clause on what else it moves, as each line of
 *  `nextSteps` that names a parent writes it. */
function reopenCall(key: string): string {
  return `${commandLine("dispatch_issue_update", { issue: key, status: "in_progress" })}, which also moves each closed issue above ${key} to in_progress where Dispatch keeps this rule`;
}

/** What the caller of `tool` with `args` does next about the issues a refusal names: `parents`,
 *  each key of relation `parent`, and the open issues under the issue, of relation `child` or
 *  `descendant`: whether any holds the rule, and whether one of them is below a closed child
 *  (`parentStatusConflictLines`). */
function nextSteps(
  tool: string,
  args: Readonly<Record<string, unknown>>,
  parents: readonly string[],
  below: { readonly holds: boolean; readonly belowClosedChild: boolean }
): string[] {
  if (tool === "dispatch_issue") {
    return parents.map(
      (key) =>
        `dispatch issue takes no flag that reopens a closed parent. Reopen ${key} first, with ${reopenCall(key)}, then run dispatch issue again; or run it with --parent naming an open issue, or with no --parent.`
    );
  }
  // Only dispatch issue-update's arguments are read here.
  const issueUpdate = tool === "dispatch_issue_update";
  const written: Readonly<Record<string, unknown>> = issueUpdate ? args : {};
  // The fields the call wrote, the issue it names aside.
  const fields = Object.keys(written).filter(
    (field) => field !== "issue" && written[field] !== undefined
  );
  const issue = optionalString(written, "issue");
  const flags = below.belowClosedChild ? DESCENDANT_FLAGS : CHILD_FLAGS;
  const status = optionalString(written, "status");
  const parent = optionalString(written, "parent");
  // A close takes its reason along: the schema refuses reason beside any other status.
  const statusFlags = status === "done" ? "--status and --reason" : "--status";
  if (parent !== undefined && parent !== "") {
    // An issue under the issue holds the rule only against the close the reparent also wrote.
    // The flags that answer it go with the status alone, and a closed issue takes no parent, so
    // the reparent runs first, without the status, and the close after it, in a call of its own.
    const issueFlag = issue === undefined ? "" : ` --issue ${issue}`;
    const statusFlag = status === undefined || below.holds ? "" : ` --status ${status}`;
    const kept = fields.filter(
      (field) => field !== "parent" && field !== "status" && !(below.holds && field === "reason")
    );
    const reparent = `dispatch issue-update${issueFlag} --parent ${parent}${statusFlag}${kept.length > 0 ? ", with the call's other flags" : ""}`;
    return [
      ...parents.map(
        (key) =>
          `dispatch issue-update takes no flag that reopens the parent a reparent names. Reopen ${key} first, with ${reopenCall(key)}, then run the reparent again: ${reparent}; or run it with --parent naming an open issue, or with --clear-parent.`
      ),
      ...(below.holds
        ? [
            `${flags} Each goes with ${statusFlags} alone, and a closed issue takes no --parent, so run the reparent without ${statusFlags} (${reparent}), then the status change in a call of its own.`,
          ]
        : []),
    ];
  }
  const others = ISSUE_UPDATE_PATCH_FIELDS.some((field) => written[field] !== undefined);
  return [
    ...(below.holds
      ? [
          `${flags}${others ? ` Each goes with ${statusFlags} alone, so send the call's other changes in a call of their own.` : ""}`,
        ]
      : []),
    // Any other command (dispatch api) that a closed parent refused.
    ...parents.map(
      (key) =>
        `Reopen ${key} first, with ${reopenCall(key)}, then run the call again; or put the issue under an open parent or none.`
    ),
  ];
}

/**
 * Whether Dispatch itself answered `status`; a gateway's answer of that status says nothing it
 * decided.
 */
export function dispatchAnswered(error: unknown, status: number): error is DispatchServiceError {
  return error instanceof DispatchServiceError && error.fromDispatch && error.status === status;
}

/** The message an older build's comment edit refuses the `actor` this client sends with: its
 *  `decodeJSON` (`api/server.go`) writes "invalid JSON body: " and the decoder's error, which Go's
 *  `encoding/json` words `json: unknown field "actor"`. */
const OLDER_COMMENT_EDIT_ACTOR = 'invalid JSON body: json: unknown field "actor"';

/**
 * The answer of `call`, with an older Dispatch's refusal of a post correction replaced by the one
 * sentence that names the real cause. The plugins release from main as this merges while
 * Dispatch's own server is deployed by hand (dispatch://INFRA-1464), so for a while these
 * commands run against a server with no route by which an agent edits or deletes a post or reads
 * the bodies one replaced: its router answers `404 NOT_FOUND` "no route for …" to both deletes,
 * the message edit and the history reads. Every client call retries such an answer, so what
 * arrives here is `DispatchNoRouteError`, which a server with the route never answers: a roll
 * puts the route in place within a minute, while a Dispatch that predates post corrections
 * answers that way until it is deployed, and only this sentence tells an agent which to expect.
 * Its comment edit, the one route that was there before, answers this release's call by the
 * credential and the build. It first reads the person it acts for (`actingPerson`), which
 * answers a credential without the person scope `403 OAUTH_SCOPE_REQUIRED`; the route at this
 * head names no scope, so only an older build answers that code there. A credential with that
 * scope, a person's own token included, passes. A build older than #2461 then decodes the body
 * into an input holding only `body`, `base_revision` and `blocks`, refusing an undeclared
 * member; the body this client sends always carries `actor`, so it answers `400 INVALID_JSON`
 * naming the unknown field `actor` before it compares the author. A build from #2461 on ignores
 * that member and compares the comment's author with the person: it takes the edit of the
 * person's own comment and keeps no earlier body, and it refuses the edit of a comment a session
 * the token names wrote `403 NOT_AUTHOR`, which is passed through as it is, since a true
 * `NOT_AUTHOR` reads the same. Only the comment edit reads either of the first two codes as the
 * server's age, and only in those exact forms: an `INVALID_JSON` naming any other field is
 * passed through. Without this, an agent is told its
 * credential lacks a scope, or that its own request was malformed, and goes asking a person for
 * one or rewriting the call.
 *
 * Where `post` names the post the call was for, Dispatch's own `404 NOT_FOUND` of that post is
 * rewritten to name it, since `not found` alone says neither which post nor whether the route
 * was there. A router's no-route 404 is not that answer and keeps the sentence above.
 */
export async function throughPostCorrections<T>(
  tool: string,
  url: string,
  call: Promise<T>,
  post?: { readonly kind: "comment" | "message"; readonly id: string }
): Promise<T> {
  try {
    return await call;
  } catch (error) {
    const commentEditIsAge =
      tool === "dispatch_edit_comment" &&
      ((dispatchAnswered(error, 403) && error.code === "OAUTH_SCOPE_REQUIRED") ||
        (dispatchAnswered(error, 400) &&
          error.code === "INVALID_JSON" &&
          error.message === OLDER_COMMENT_EDIT_ACTOR));
    if (!(error instanceof DispatchNoRouteError) && !commentEditIsAge) {
      throw post === undefined ? error : refuseMissingPost(error, post);
    }
    throw new Error(
      `This Dispatch (${url}) predates post corrections: it has no route by which an agent edits ` +
        "or deletes a post or reads the bodies one replaced. Until it is deployed with this " +
        "release's server, leave the post as it is."
    );
  }
}

/**
 * The refusal of a call on one post by its id: Dispatch's own `404 NOT_FOUND` names neither the
 * post nor the id, so a reader cannot tell a post that is not there from an issue or a route that
 * is not, and the id the call used says which (dispatch://INFRA-1523). Any other answer, a
 * router's no-route 404 among them, is returned as it is.
 */
export function refuseMissingPost(
  error: unknown,
  post: { readonly kind: "comment" | "message"; readonly id: string }
): unknown {
  return dispatchNotFound(error)
    ? refusalWithCode(error, `this Dispatch holds no ${post.kind} ${post.id}`)
    : error;
}

/**
 * Whether a write that failed with `error` may have taken effect anyway. Only an answer sent
 * before the write could apply proves it did not: Dispatch's own refusal (a 4xx but a 408), or a
 * gateway's answer that never reached Dispatch (`mayHaveReachedDispatch`), which the client throws
 * as such only when no earlier attempt of the write may have reached Dispatch either. Dispatch's
 * own answer after which the request may have reached it (`mayHaveReachedServer`: a 5xx, which it
 * can send after it committed, or a 408) the client throws as a `DispatchWriteUnsettledError`, as
 * it does a transport failure and a deadline after an attempt may have reached Dispatch; that
 * error, and a timeout or a transport error thrown as it came, says nothing either way. The 5xx
 * refusals the client throws as they came while nothing of the write may have landed,
 * this reads by their status as possibly landed too, though nothing ran.
 */
export function writeMayHaveLanded(error: unknown): boolean {
  if (error instanceof DispatchGatewayError) return error.mayHaveReachedDispatch;
  return !(error instanceof DispatchServiceError) || mayHaveReachedServer(error.status);
}

/** The reason a call posted before its close: the message's id and its `dispatch://` reference. */
export interface ClosingNote {
  readonly id: string;
  readonly ref: string;
  readonly answer?: unknown;
}

/** What a call whose closing reason landed says when its close then failed with `error`: where the
 *  reason is, and whether the close may have landed anyway, since a blind retry would post the
 *  reason a second time. A gateway's timeout or rate limit refused nothing there is to fix. */
export function closeAccount(error: unknown, closingNote: ClosingNote): string {
  const refusedClose =
    error instanceof DispatchServiceError &&
    error.fromDispatch &&
    isIssueCloseRefusal(error.status, error.code);
  const posted = `the reason already landed as message ${closingNote.id} (${closingNote.ref})`;
  const fix =
    error instanceof DispatchGatewayError && error.transient
      ? ""
      : "fix what refused the close, then ";
  const uncertain = !refusedClose && writeMayHaveLanded(error);
  let account: string;
  if (refusedClose) {
    const remedy = error.status === 409 ? "fix what refused the close, then " : "";
    account = `the reason was posted; the issue stayed open. Retrying this call posts its reason again, so ${remedy}retry with a reason that points at message ${closingNote.id} (${closingNote.ref})`;
  } else if (uncertain) {
    account = `${posted}, and the close may or may not have taken effect. Read the issue's status before retrying: done means it closed; otherwise retry with a reason that points at message ${closingNote.id}, since retrying this call posts its reason again`;
  } else {
    account = `${posted} but the issue did not close. Retrying this call posts its reason again, so ${fix}retry with a reason that points at message ${closingNote.id}`;
  }
  return withWriteRecipients({ text: account, details: {} }, closingNote.answer, {
    additional: uncertain ? [undefined] : [],
  }).text;
}

/**
 * A write that may or may not have taken effect (`DispatchWriteUnsettledError`) told with
 * `clauses`, the caller's account of what its call did and what to do, in place of the client's
 * own words on it: an account that knows what the call wrote says that once, as `refusalWithCode`
 * lets one replace a gateway's advice. What the write got leads: a transport failure's, quoted
 * whole, carries its own advice for a server that may have moved.
 */
export function unsettledWithAccount(
  error: DispatchWriteUnsettledError,
  ...clauses: string[]
): Error {
  const account = clauses.filter((clause) => clause !== "").join("; ");
  return new Error(`${error.answer}; ${account}`, { cause: error });
}

/**
 * An error that is no refusal (a timeout, a transport error) with `account`, the caller's clause
 * on what its call did, after its message: joined to it with "; ", or as a sentence of its own
 * after a message that ends one ("The operation timed out.", "… able to access the url?").
 */
export function withAccount(error: unknown, account: string): Error {
  const message = messageFor(error);
  const told = /[.!?]$/.test(message)
    ? `${message} ${account.charAt(0).toUpperCase()}${account.slice(1)}`
    : `${message}; ${account}`;
  return new Error(told, { cause: error });
}

/**
 * Whether Dispatch itself answered `404 NOT_FOUND` for the thing asked for. A router's no-route
 * 404, which every build gives a path that names no route, is a `DispatchNoRouteError` and is no
 * answer about the thing: it is what tells a correction that the server predates post
 * corrections, so it is never read as a missing post.
 */
function dispatchNotFound(error: unknown): error is DispatchServiceError {
  return (
    !(error instanceof DispatchNoRouteError) &&
    dispatchAnswered(error, 404) &&
    error.code === "NOT_FOUND"
  );
}

/**
 * A document reference that names no document of its owner: the answer of a read that answered,
 * so an answer about the document. Its message is `documentReferenceProblem`'s
 * (`document-targets.ts`).
 */
export class DocumentNotFoundError extends Error {}

/**
 * The refusal a reference's own read of a post or an ask earns when Dispatch answers
 * `404 NOT_FOUND`: its `not found` names neither the item nor its owner, so a reader cannot tell
 * an item that is not there from an issue or a document that is not (dispatch://INFRA-1523).
 * `readOwner` reads the reference's own owner, and its answer decides the refusal: an issue
 * Dispatch itself does not hold is refused in those words, a document reference that names no
 * document of its owner meets that read's own refusal, and an owner that stands names the item it
 * holds no row of.
 *
 * A refusal names only what it read. `<owner> holds no <kind> <id>` is an answer about the owner,
 * so it is written only where the read of the owner answered. Where that read failed instead - a
 * gateway, a 5xx, a router's no-route answer, a transport error, or a refusal such as Dispatch's
 * `400 ARTIFACT_REFERENCE_AMBIGUOUS` for a filename two documents share - the refusal names the
 * failed read and its failure, the refusal's own words among them, and says nothing of whether
 * the owner holds the item.
 */
export async function refuseMissingOfRef(
  error: unknown,
  kind: "ask" | "comment" | "message",
  id: string,
  owner: Owner,
  ownerName: string,
  readOwner: () => Promise<unknown>
): Promise<unknown> {
  if (!dispatchNotFound(error)) return error;
  const missingOwner = await readOwner().then(
    () => undefined,
    (caught: unknown) => {
      if (owner.kind === "issue" && dispatchNotFound(caught)) {
        return refusalWithCode(error, `this Dispatch holds no issue ${owner.issue}`);
      }
      if (caught instanceof DocumentNotFoundError) return caught;
      return refusalWithCode(
        error,
        `the read of ${ownerName} failed, so this does not say whether ${ownerName} exists or` +
          ` holds ${kind} ${id}: ${messageFor(caught)}`
      );
    }
  );
  return missingOwner ?? refusalWithCode(error, `${ownerName} holds no ${kind} ${id}`);
}
