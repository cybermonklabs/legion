import { ISSUE_UPDATE_PATCH_FIELDS, isIssueCloseRefusal } from "@legion/contracts";
import { mayHaveReachedServer } from "@legion/contracts/http-status";
import { commandLine } from "../dispatch-command";
import {
  DispatchGatewayError,
  DispatchNoRouteError,
  DispatchServiceError,
  DispatchWriteLandedError,
  DispatchWriteUnsettledError,
  writeOutcomeUnknown,
} from "../dispatch-http";
import type { Owner } from "../dispatch-owner";
import { messageFor } from "../errors";
import { type DryRunContext, optionalString } from "./context";
import { withWriteRecipients } from "./results";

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
  const told =
    joined !== "" && /[.!?]$/.test(error.message)
      ? `${error.message} ${suffix.charAt(0).toUpperCase()}${suffix.slice(1)}`
      : `${error.message}${joined}`;
  return new DispatchServiceError(
    error.code,
    error.status,
    `${error.code}: ${told}`,
    error,
    error.retryAfterMs
  );
}

const SEARCH_NOT_RUN = {
  SEARCH_BUSY:
    "Dispatch search is overloaded: the meaning half of this search never ran, so its result is unknown, not empty.",
  SEARCH_TIMEOUT: "Dispatch search ran past its time limit, so its result is unknown, not empty.",
} as const;

function isSearchNotRunCode(code: string): code is keyof typeof SEARCH_NOT_RUN {
  return Object.hasOwn(SEARCH_NOT_RUN, code);
}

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

const DESCENDANT_FLAGS =
  "dispatch issue-update --status takes --include-children, which moves the open issues under the issue with it, at every depth. --unlink-children removes only its open children, so it leaves each issue named below a closed child.";

function reopenCall(key: string): string {
  return `${commandLine("dispatch_issue_update", { issue: key, status: "in_progress" })}, which also moves each closed issue above ${key} to in_progress where Dispatch keeps this rule`;
}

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
  const issueUpdate = tool === "dispatch_issue_update";
  const written: Readonly<Record<string, unknown>> = issueUpdate ? args : {};
  const fields = Object.keys(written).filter(
    (field) => field !== "issue" && written[field] !== undefined
  );
  const issue = optionalString(written, "issue");
  const flags = below.belowClosedChild ? DESCENDANT_FLAGS : CHILD_FLAGS;
  const status = optionalString(written, "status");
  const parent = optionalString(written, "parent");
  const statusFlags = status === "done" ? "--status and --reason" : "--status";
  if (parent !== undefined && parent !== "") {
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
    ...parents.map(
      (key) =>
        `Reopen ${key} first, with ${reopenCall(key)}, then run the call again; or put the issue under an open parent or none.`
    ),
  ];
}

export function endedSentence(text: string): string {
  return /[.!?]$/.test(text) ? text : `${text}.`;
}

export function unansweredDryRun(
  { deadline, deadlineMs }: Pick<DryRunContext, "deadline" | "deadlineMs">,
  tried: string,
  failure: string,
  then: string
): string {
  const why = deadline.aborted ? `Dispatch gave no answer within ${deadlineMs / 1000} s` : failure;
  return `the dry run could not ${tried}: ${endedSentence(why)} ${then}`;
}

export function dispatchAnswered(error: unknown, status: number): error is DispatchServiceError {
  return error instanceof DispatchServiceError && error.fromDispatch && error.status === status;
}

const OLDER_COMMENT_EDIT_ACTOR = 'invalid JSON body: json: unknown field "actor"';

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

export function refuseMissingPost(
  error: unknown,
  post: { readonly kind: "comment" | "message"; readonly id: string }
): unknown {
  return dispatchNotFound(error, post.kind)
    ? refusalWithCode(error, `this Dispatch holds no ${post.kind} ${post.id}`)
    : error;
}

export function writeMayHaveLanded(error: unknown): boolean {
  if (error instanceof DispatchGatewayError) return error.mayHaveReachedDispatch;
  return !(error instanceof DispatchServiceError) || mayHaveReachedServer(error.status);
}

export interface ClosingNote {
  readonly id: string;
  readonly ref: string;
  readonly answer?: unknown;
}

/**
 * The account of a close whose reason landed and whose write failed. `stepsFirst`: the write
 * commits steps on other issues before Dispatch decides the named issue's close (a status change
 * with include_children or unlink_children), so it can fail after issues it reached changed, and
 * Dispatch's `changed` leaves out the issues the caller cannot see: whom it reached is not known.
 */
export function closeAccount(
  error: unknown,
  closingNote: ClosingNote,
  { stepsFirst = false }: { readonly stepsFirst?: boolean } = {}
): string {
  const refusedClose =
    error instanceof DispatchServiceError &&
    error.fromDispatch &&
    isIssueCloseRefusal(error.status, error.code);
  const posted = `the reason already landed as comment ${closingNote.id} (${closingNote.ref})`;
  const fix =
    error instanceof DispatchGatewayError && error.transient
      ? ""
      : "fix what refused the close, then ";
  const uncertain = !refusedClose && writeMayHaveLanded(error);
  let account: string;
  if (refusedClose) {
    const remedy = error.status === 409 ? "fix what refused the close, then " : "";
    account = `the reason was posted; the issue stayed open. Retrying this call posts its reason again, so ${remedy}retry with a reason that points at comment ${closingNote.id} (${closingNote.ref})`;
  } else if (uncertain) {
    account = `${posted}, and the close may or may not have taken effect. Read the issue's status before retrying: done means it closed; otherwise retry with a reason that points at comment ${closingNote.id}, since retrying this call posts its reason again`;
  } else {
    account = `${posted} but the issue did not close. Retrying this call posts its reason again, so ${fix}retry with a reason that points at comment ${closingNote.id}`;
  }
  return withWriteRecipients({ text: account, details: {} }, closingNote.answer, {
    additional: uncertain || stepsFirst ? [undefined] : [],
  }).text;
}

export function unsettledWithAccount(
  error: DispatchWriteUnsettledError,
  ...clauses: string[]
): Error {
  const account = clauses.filter((clause) => clause !== "").join("; ");
  return new Error(`${error.answer}; ${account}`, { cause: error });
}

export function withAccount(error: unknown, account: string): Error {
  const message = messageFor(error);
  const told = /[.!?]$/.test(message)
    ? `${message} ${account.charAt(0).toUpperCase()}${account.slice(1)}`
    : `${message}; ${account}`;
  return new Error(told, { cause: error });
}

export function failedWrite(error: unknown, perhaps: string, refused: string): unknown {
  if (error instanceof DispatchWriteLandedError) return error;
  if (error instanceof DispatchWriteUnsettledError) return unsettledWithAccount(error, perhaps);
  return writeOutcomeUnknown(error) ? withAccount(error, perhaps) : refusalWithCode(error, refused);
}

const MISSING_CODES = {
  ask: "ASK_NOT_FOUND",
  comment: "COMMENT_NOT_FOUND",
  message: "MESSAGE_NOT_FOUND",
  issue: "ISSUE_NOT_FOUND",
} as const;

export function dispatchNotFound(
  error: unknown,
  kind: keyof typeof MISSING_CODES
): error is DispatchServiceError {
  return (
    !(error instanceof DispatchNoRouteError) &&
    dispatchAnswered(error, 404) &&
    (error.code === "NOT_FOUND" || error.code === MISSING_CODES[kind])
  );
}

export class DocumentNotFoundError extends Error {}

export async function refuseMissingOfRef(
  error: unknown,
  kind: "ask" | "comment" | "message",
  id: string,
  owner: Owner,
  ownerName: string,
  readOwner: () => Promise<unknown>
): Promise<unknown> {
  if (
    !dispatchNotFound(error, kind) &&
    !(owner.kind === "issue" && dispatchNotFound(error, "issue"))
  ) {
    return error;
  }
  const missingOwner = await readOwner().then(
    () => undefined,
    (caught: unknown) => {
      if (owner.kind === "issue" && dispatchNotFound(caught, "issue")) {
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
