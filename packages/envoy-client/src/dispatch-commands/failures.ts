import { type ISSUE_STATUS_OPTIONS, ISSUE_UPDATE_PATCH_FIELDS } from "@legion/contracts";
import { commandLine } from "../dispatch-command";
import {
  AirlockRefusedError,
  AirlockTunnelRefusedError,
  DispatchGatewayError,
  DispatchNoRouteError,
  DispatchServiceError,
  DispatchUnreachableError,
  DispatchWriteUnsettledError,
  isNoRoute,
} from "../dispatch-http";
import type { Owner } from "../dispatch-owner";
import { dispatchReadBack } from "../dispatch-read-back";
import { messageFor } from "../errors";
import { optionalString } from "./context";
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
      `${error.code}: ${told}`,
      error.mayHaveReachedDispatch,
      error.code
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
  const unsettled = unsettledWrite(error);
  const answer = unsettled?.last ?? error;
  if (!dispatchAnswered(answer, 409) || answer.code !== "PARENT_STATUS_CONFLICT") return undefined;
  const issues = answer.issues ?? [];
  if (unsettled !== undefined) {
    const changed = answer.changed ?? [];
    const reads = [...new Set([...issues.map(({ key }) => key), ...changed.map(({ key }) => key)])];
    return [
      messageFor(error),
      ...issues.map((issue) => `${issue.key} [${issue.status}] ${issue.title}`),
      ...(changed.length === 0
        ? []
        : [
            `The response reports changes to ${changed.map(({ key, status }) => `${key} [${status}]`).join(", ")}.`,
          ]),
      ...reads.map(
        (key) =>
          `Read ${key} before another write with ${dispatchReadBack(`/api/v1/issues/${encodeURIComponent(key)}`)}`
      ),
    ];
  }
  if (issues.length === 0) return undefined;
  const parents = issues.filter((issue) => issue.relation === "parent").map(({ key }) => key);
  const below = issues.filter(
    (issue) => issue.relation === "child" || issue.relation === "descendant"
  );
  return [
    messageFor(answer),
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

export function dispatchAnswered(error: unknown, status: number): error is DispatchServiceError {
  return error instanceof DispatchServiceError && error.fromDispatch && error.status === status;
}

const OLDER_COMMENT_EDIT_ACTOR = 'invalid JSON body: json: unknown field "actor"';

export function answeredNoPostRoute(
  answer: unknown,
  url: string,
  method: "PATCH" | "POST",
  route: string
): boolean {
  if (!dispatchAnswered(answer, 404) || answer.code !== "NOT_FOUND") return false;
  try {
    const path = decodeURIComponent(new URL(`${url.replace(/\/+$/, "")}${route}`).pathname);
    return answer.message === `no route for ${method} ${path}`;
  } catch {
    return false;
  }
}

export function checkPostBeforeWrite(post: {
  readonly kind: "comment" | "message";
  readonly id: string;
}): string {
  return `Read the ${post.kind} with ${commandLine("dispatch_read", { [post.kind]: post.id })} before another write.`;
}

export async function throughPostCorrections<T>(
  tool: string,
  url: string,
  call: Promise<T>,
  post?: { readonly kind: "comment" | "message"; readonly id: string }
): Promise<T> {
  try {
    return await call;
  } catch (error) {
    if (post !== undefined) {
      const unsettled = unsettledWrite(error);
      const answer = unsettled?.last;
      if (unsettled?.key !== undefined) {
        if (answeredNoPostRoute(answer, url, "PATCH", `/api/v1/${post.kind}s/${post.id}`)) {
          throw withAccount(
            error,
            `This route may be missing because the server predates post corrections. ${checkPostBeforeWrite(post)}`
          );
        }
        if (tool === "dispatch_edit_comment") {
          if (dispatchAnswered(answer, 403) && answer.code === "OAUTH_SCOPE_REQUIRED") {
            throw withAccount(
              error,
              `Older servers may require person scope for comment edits. Check the credential and server version. ${checkPostBeforeWrite(post)}`
            );
          }
          if (
            dispatchAnswered(answer, 400) &&
            answer.code === "INVALID_JSON" &&
            answer.message === OLDER_COMMENT_EDIT_ACTOR
          ) {
            throw withAccount(
              error,
              `The server may run a version that does not accept the actor field on a comment edit. ${checkPostBeforeWrite(post)}`
            );
          }
        }
      }
      throw refuseMissingPost(error, post);
    }
    if (!(error instanceof DispatchNoRouteError)) throw error;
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
  const unsettled = unsettledWrite(error);
  if (unsettled !== undefined) {
    const { last } = unsettled;
    return dispatchNotFound(last) && !isNoRoute(last)
      ? withAccount(
          error,
          `The response reports no ${post.kind} ${post.id}. ${checkPostBeforeWrite(post)}`
        )
      : error;
  }
  return dispatchNotFound(error)
    ? refusalWithCode(error, `this Dispatch holds no ${post.kind} ${post.id}`)
    : error;
}

export function writeMayHaveLanded(error: unknown): boolean {
  if (error instanceof DispatchGatewayError) return error.mayHaveReachedDispatch;
  if (error instanceof AirlockRefusedError || error instanceof AirlockTunnelRefusedError)
    return false;
  return !(error instanceof DispatchUnreachableError && error.reachedNothing);
}

export function unsettledWrite(error: unknown): DispatchWriteUnsettledError | undefined {
  for (let cause = error; cause instanceof Error; cause = cause.cause) {
    if (cause instanceof DispatchWriteUnsettledError) return cause;
    if (cause.cause === cause) break;
  }
  return undefined;
}

export interface ClosingNote {
  readonly id: string;
  readonly ref: string;
  readonly answer?: unknown;
}

type ChildStatusOption = (typeof ISSUE_STATUS_OPTIONS)[number];

interface CloseRecovery {
  readonly reason: Pick<ClosingNote, "id" | "ref">;
  readonly outcome: "unknown" | "refused";
  readonly path: string;
  readonly afterRead:
    | {
        readonly kind: "ordinary";
        readonly done: "stop";
        readonly unavailable: "keep-unresolved";
        readonly open: { readonly status: "done"; readonly expectedSequence: "last_seq" };
      }
    | { readonly kind: "children"; readonly option: ChildStatusOption };
}

const CLOSE_STOP = {
  stop: "stop",
  "keep-unresolved": "leave the close unresolved",
} as const;

export const closeRecoveryAdvice = {
  render({ reason, outcome, path, afterRead }: CloseRecovery): string {
    const posted = `the reason already landed as message ${reason.id} (${reason.ref}).`;
    const close =
      outcome === "unknown"
        ? "The close may have taken effect."
        : "This attempt did not close the issue.";
    const read = `Read the issue's current status with \`${commandLine("dispatch_api", { path })}\` before making another write.`;
    if (afterRead.kind === "children") {
      const scope =
        afterRead.option === "include_children"
          ? "the current status of the descendants"
          : "the current parent links of the direct children";
      return `${posted} ${close} ${read} Use the same issue GET for affected children. Check ${scope} before deciding what remains of the status change. Leave the reason in its existing message.`;
    }
    const { status, expectedSequence } = afterRead.open;
    const patch = commandLine("dispatch_api", {
      path,
      method: "PATCH",
      body: `{"status":"${status}","expected_sequence":<${expectedSequence}>}`,
    });
    return [
      posted,
      close,
      ...(outcome === "refused" ? ["Resolve the refusal before attempting another close."] : []),
      read,
      `If the issue is done or the read confirms closure, ${CLOSE_STOP[afterRead.done]}.`,
      `If the read confirms the issue is open and gives a positive integer \`${expectedSequence}\`, replace \`<${expectedSequence}>\` with that number in \`${patch}\` and run it.`,
      "Leave the reason in its existing message.",
      `If the read fails or neither branch applies, ${CLOSE_STOP[afterRead.unavailable]}.`,
      "If the PATCH answers ISSUE_CHANGED or its outcome is uncertain, read the issue again before deciding whether to close it.",
    ].join(" ");
  },
};

export function closeAccount(
  error: unknown,
  issueKey: string,
  closingNote: ClosingNote,
  childOption?: ChildStatusOption
): string {
  const uncertain = writeMayHaveLanded(error);
  const account = closeRecoveryAdvice.render({
    reason: { id: closingNote.id, ref: closingNote.ref },
    outcome: uncertain ? "unknown" : "refused",
    path: `/api/v1/issues/${encodeURIComponent(issueKey)}`,
    afterRead:
      childOption === undefined
        ? {
            kind: "ordinary",
            done: "stop",
            unavailable: "keep-unresolved",
            open: { status: "done", expectedSequence: "last_seq" },
          }
        : { kind: "children", option: childOption },
  });
  return withWriteRecipients({ text: account, details: {} }, closingNote.answer, {
    additional: uncertain ? [undefined] : [],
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

function dispatchNotFound(error: unknown): error is DispatchServiceError {
  return (
    !(error instanceof DispatchNoRouteError) &&
    dispatchAnswered(error, 404) &&
    error.code === "NOT_FOUND"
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
