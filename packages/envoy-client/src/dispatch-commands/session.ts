import type { InboxRow, MyReplyRow, WhoamiResponse } from "@legion/contracts";
import {
  awaitsDecision,
  inboxThreadRow,
  serviceSubjectLabel,
  signInScopes,
} from "@legion/contracts";
import type { CredentialPendingRow, MeInbox } from "@legion/contracts/dispatch-api-v2";
import { DISPATCH_NAMES } from "@legion/contracts/dispatch-names";
import { actorText, deletedMark, editedMark } from "../actor-text";
import { textHead } from "../ask-answer";
import { answeredByOlderBuild, type DispatchClient, DispatchServiceError } from "../dispatch-http";
import { dispatchChildRef, dispatchDocumentRef, dispatchIssueRef } from "../dispatch-owner";
import { messageFor } from "../errors";
import { renderSessionAnswersList, sessionAnswersWereLeftOut } from "../session-answers";
import { LEFT_OUT, leftOutAt, leftOutWords, type ReadTime, readTime } from "./as-of";
import type { DispatchToolResult, ReadingContext, SessionContext } from "./context";
import { dispatchAnswered, refusalWithCode } from "./failures";
import { priorityText } from "./render-issue";

export async function answersCommand(
  context: ReadingContext<SessionContext>
): Promise<DispatchToolResult> {
  const { configUrl, hostSession: sessionId, newClient: dispatchClient, reading } = context;
  if (!sessionId) throw new Error("host session id is required for dispatch answers");
  const cut = reading.cut;
  const response = await dispatchClient()
    .sessionAnswers(sessionId, { commandOutcomes: true }, cut)
    .catch((error: unknown) => {
      if (answeredByOlderBuild(error)) {
        throw new Error(
          `This Dispatch (${configUrl}) has no answers route yet: its build is older than the answers route.`
        );
      }
      throw error;
    });
  if (cut !== undefined && sessionAnswersWereLeftOut(response, cut)) {
    return {
      text: `People's answers for you were ${leftOutWords(cut.asOf)}.`,
      details: { session: sessionId, since: response.since },
    };
  }
  return {
    text: renderSessionAnswersList(response.items ?? [], readTime(cut)),
    details: { session: sessionId, since: response.since, total: response.total },
  };
}

function whoamiPerson(identity: WhoamiResponse): string | null {
  return identity.kind === "agent" ? identity.owner : identity.login.toLowerCase();
}

export async function whoamiCommand(context: SessionContext): Promise<DispatchToolResult> {
  const { hostSession: sessionId, newClient: dispatchClient } = context;
  if (!sessionId) throw new Error("host session id is required for dispatch whoami");
  const client = dispatchClient();
  const identity = await client.whoami();
  const owner = whoamiPerson(identity);
  const service = identity.kind === "agent" ? (identity.service ?? null) : null;
  const proved = identity.kind === "agent" ? (identity.session ?? null) : null;
  const project = identity.kind === "agent" ? (identity.project ?? null) : null;
  const projectScope = identity.kind === "agent" ? (identity.project_scope ?? null) : null;
  const projectLost = identity.kind === "agent" && identity.project_lost === true;
  const readOnly = identity.scopes?.includes("read") === true;
  const cut = identity.kind === "agent" ? (identity.cut ?? null) : null;
  const scopes = identity.scopes ?? null;
  const session = proved ?? sessionId;
  const unowned =
    "no owner, so an issue you create without an assignee takes its parent's assignee when the parent is in the same project, else the project's default assignee, which every project names, so the issue always has one.";
  const brokerService = owner === null && service !== null && proved !== null;
  const answered = identity.kind === "agent" ? identity.sign_in_required : undefined;
  const signInNeeded = answered ?? brokerService;
  const writesAsService = brokerService && !signInNeeded;
  const who =
    owner !== null
      ? `acts for ${owner}`
      : service !== null
        ? `runs as service ${serviceSubjectLabel(service)}`
        : "runs";
  const named =
    proved !== null && proved !== sessionId
      ? ` Your credential names session ${proved}, which is not this host session (${sessionId})`
      : "";
  let acting: string;
  let elsewhere =
    named === "" ? "" : `${named}: Dispatch records every write you make as ${proved}.`;
  if (readOnly) {
    acting = `Session ${session} ${who} with a read-only credential: it may read, and Dispatch refuses every write it makes.${cut === null ? "" : ` Its cut is ${cut}, the past time it reads Dispatch at.`}`;
    elsewhere = named === "" ? "" : `${named}.`;
  } else if (owner !== null) {
    acting = `Session ${session} ${who}: issues you create without an assignee are assigned to ${owner}.`;
  } else if (signInNeeded) {
    acting = `Session ${session} ${who} and no person, so it may read but Dispatch refuses every write it makes: run \`agent-secrets login\` on this machine to write as yourself.`;
  } else if (writesAsService) {
    acting = `Session ${session} ${who} and no person, and writes as that service with ${unowned}`;
  } else if (service !== null) {
    acting = `Session ${session} ${who}: ${unowned}`;
  } else {
    acting = `Session ${session} runs under the shared token: ${unowned}`;
  }
  const projectSentence = projectLost
    ? ` Its token lost the project that it named${readOnly ? "" : ", so Dispatch refuses it every write that belongs to the whole deployment and every write in a private project"}.`
    : readOnly
      ? ""
      : project !== null
        ? ` Its token names project ${project}.`
        : writesAsService
          ? " It names no one project, so it may write wherever a token that names no project may."
          : "";
  const holds =
    scopes === null
      ? ""
      : scopes.length === 0
        ? " Its credential holds no scope."
        : ` Its credential holds the ${scopes.length === 1 ? "scope" : "scopes"} ${scopes.join(", ")}.`;
  return {
    text: acting + elsewhere + projectSentence + holds,
    details: {
      session,
      owner,
      service,
      project,
      project_scope: projectScope,
      ...(projectLost ? { project_lost: true } : {}),
      scopes,
    },
  };
}

export async function limitsCommand(context: SessionContext): Promise<DispatchToolResult> {
  const limits = await context.newClient().limits();
  const count = (value: number) => value.toLocaleString("en-US");
  return {
    text: [
      `One block of a body - a paragraph, list, quote, table or code block: ${count(limits.block_units)} characters (UTF-16 units).`,
      `Blocks in one body: ${count(limits.item_blocks)}.`,
      `An ask's question and its options together: ${count(limits.ask_units)} characters (UTF-16 units).`,
      ...(limits.ask_question_units === undefined
        ? []
        : [
            `An ask question when opened through the API: ${count(limits.ask_question_units)} characters (UTF-16 units).`,
          ]),
      ...(limits.approval_summary_units === undefined
        ? []
        : [
            `An approval request's summary: ${count(limits.approval_summary_units)} characters (UTF-16 units).`,
          ]),
      `Options on one ask: ${count(limits.ask_options)}.`,
      `The body an event carries whole: ${count(limits.event_body_units)} characters (UTF-16 units); a longer body reaches a reader cut, and the item itself holds the rest.`,
      `One request: ${count(limits.request_bytes)} bytes.`,
      `One markdown document: ${count(limits.document_bytes)} bytes.`,
      `One handoff body: ${count(limits.handoff_bytes)} bytes.`,
      "Dispatch holds every write to these bounds and refuses a longer text, naming the block or the field that passed one.",
    ].join("\n"),
    details: { ...limits },
  };
}

const INBOX_QUESTION_HEAD = 80;

function inboxSnoozed(row: InboxRow, now: number): boolean {
  if (row.snoozed_until === null) return false;
  const at = Date.parse(row.snoozed_until);
  return !Number.isNaN(at) && at > now;
}

function inboxSection(row: InboxRow, time: ReadTime): "agent" | "human" | "later" | undefined {
  if ("now" in time && inboxSnoozed(row, time.now)) return "later";
  const waiting = row.waiting_on;
  return waiting === "agent" || waiting === "human" ? waiting : undefined;
}

function inboxAskOwner(row: InboxRow): { readonly label: string; readonly ref: string } {
  const key = row.issue?.key ?? row.issue_key;
  if (key !== null) {
    return { label: key, ref: dispatchChildRef(dispatchIssueRef(key), "ask", row.id) };
  }
  const document = row.document;
  if (document !== undefined) {
    return {
      label: document.slug,
      ref: dispatchChildRef(dispatchDocumentRef(document.project, document.slug), "ask", row.id),
    };
  }
  return { label: row.id, ref: row.id };
}

function inboxAskLine(row: InboxRow, asOf: string | undefined): string {
  const { label, ref } = inboxAskOwner(row);
  const priority = priorityText(row) ?? "P-";
  const question: string | undefined = row.question;
  const text =
    question === undefined ? leftOutWords(asOf) : textHead(question, INBOX_QUESTION_HEAD);
  return `- ${label} · ${priority} · ${row.kind} · ${text} · ${ref}`;
}

function inboxThreadLabel(row: MyReplyRow): string {
  const thread = inboxThreadRow(row);
  if (thread.kind === "agent") return thread.session.name;
  return thread.issue?.key ?? thread.document?.slug ?? thread.thread_id;
}

function inboxReplyAge(at: string, now: number): string {
  const minutes = Math.floor(Math.max(0, now - Date.parse(at)) / 60_000);
  if (minutes < 1) return "<1m";
  if (minutes < 60) return `${minutes}m`;
  const hours = Math.floor(minutes / 60);
  if (hours < 24) return `${hours}h`;
  return `${Math.floor(hours / 24)}d`;
}

function inboxThreadLine(row: MyReplyRow, now: number): string {
  return [
    `- ${inboxThreadLabel(row)}`,
    row.kind,
    ...(row.deleted_at == null
      ? [
          textHead(row.subject, INBOX_QUESTION_HEAD),
          ...(row.edited_at == null ? [] : [editedMark(row.edited_at)]),
        ]
      : [deletedMark(row.deleted_at, row.deleted_by)]),
    actorText(row.reply.author),
    inboxReplyAge(row.reply.created_at, now),
    row.ref,
  ].join(" · ");
}

function credentialRequestLine(request: CredentialPendingRow): string {
  const session = request.session ?? null;
  const pending = awaitsDecision(request);
  const asked = signInScopes(request);
  const reason = request.reason ?? "";
  return [
    asked === null ? `- ${request.kind}` : "- Dispatch sign-in",
    (request.identifiers ?? []).join(", "),
    ...(asked === null ? [] : [`asks for ${asked.join(", ") || "no scope"}`]),
    request.requested_at,
    ...(pending
      ? []
      : [request.expires_at === undefined ? "expired" : `expired ${request.expires_at}`]),
    ...(asked !== null
      ? [
          reason === ""
            ? "gives no reason"
            : `requester's words (unchecked): ${JSON.stringify(reason)}`,
        ]
      : session === null
        ? []
        : [`session request=${session.request ?? "-"}, enrollment=${session.enrollment ?? "-"}`]),
    ...(!pending || request.approve_url === undefined ? [] : [request.approve_url]),
  ].join(" · ");
}

function inboxReadRefusal(error: unknown): string {
  return error instanceof DispatchServiceError
    ? `${error.code} ${error.message}`
    : messageFor(error);
}

type SettledSideRead<T> = { answer: T } | { error: unknown };

function settleSideRead<T>(read: Promise<T>): Promise<SettledSideRead<T>> {
  return read.then(
    (answer) => ({ answer }),
    (error: unknown) => ({ error })
  );
}

function sideRead<T>(settled: SettledSideRead<T>, what: string, warnings: string[]): T | undefined {
  if (!("error" in settled)) return settled.answer;
  const error = settled.error;
  if (dispatchAnswered(error, 403) && error.code === "OAUTH_SCOPE_REQUIRED") {
    throw refusalWithCode(error);
  }
  warnings.push(`dispatch: warning: ${what} could not be read: ${inboxReadRefusal(error)}`);
  return undefined;
}

function formatInboxSummary(
  rows: readonly InboxRow[],
  threads: readonly MyReplyRow[] | undefined,
  requests: readonly CredentialPendingRow[] | undefined,
  time: ReadTime
): string {
  const sections = { agent: [] as InboxRow[], human: [] as InboxRow[], later: [] as InboxRow[] };
  for (const row of rows) {
    const section = inboxSection(row, time);
    if (section !== undefined) sections[section].push(row);
  }
  const asOf = "asOf" in time ? time.asOf : undefined;
  return [
    `${DISPATCH_NAMES.asks_waiting_on_you} ${sections.human.length + (requests ?? []).filter(awaitsDecision).length}`,
    ...sections.human.map((row) => inboxAskLine(row, asOf)),
    "",
    `Waiting on agents ${sections.agent.length}`,
    ...sections.agent.map((row) => inboxAskLine(row, asOf)),
    "",
    ...("asOf" in time
      ? [`Snoozed ${leftOutAt(time.asOf)}`]
      : [
          `Snoozed ${sections.later.length}`,
          ...sections.later.map((row) => inboxAskLine(row, asOf)),
        ]),
    ...(threads === undefined || !("now" in time)
      ? []
      : [
          "",
          `Unread threads ${threads.length}`,
          ...threads.map((row) => inboxThreadLine(row, time.now)),
        ]),
    ...(requests === undefined
      ? []
      : ["", `Credential requests ${requests.length}`, ...requests.map(credentialRequestLine)]),
  ].join("\n");
}

async function credentialRequests(client: DispatchClient): Promise<CredentialPendingRow[]> {
  try {
    return await client.credentialPending();
  } catch (error) {
    if (dispatchAnswered(error, 404) && error.code === "FEATURE_OFF") return [];
    throw error;
  }
}

export async function inboxCommand(
  context: ReadingContext<SessionContext>
): Promise<DispatchToolResult> {
  const {
    reading: { identity, cut },
  } = context;
  const client = context.newClient();
  const pending = cut === undefined ? settleSideRead(credentialRequests(client)) : undefined;
  if (cut !== undefined) {
    cut.leave(LEFT_OUT.unreadThreads);
    cut.leave(LEFT_OUT.credentialRequests);
    cut.leave(LEFT_OUT.snoozes);
  }
  let inbox: MeInbox;
  try {
    inbox = await client.myInbox(cut);
  } catch (error) {
    throw refusalWithCode(error);
  }
  const rows: InboxRow[] = (inbox.items ?? []).flatMap((item) =>
    item.kind === "ask" && item.ask !== undefined ? [item.ask] : []
  );
  const viewer = whoamiPerson(identity);
  const warnings: string[] = [];
  const requests: readonly CredentialPendingRow[] | undefined =
    pending === undefined
      ? undefined
      : (sideRead(await pending, "credential requests", warnings) ?? []);
  const threads: readonly MyReplyRow[] | undefined =
    cut !== undefined
      ? undefined
      : (inbox.items ?? []).flatMap((item) =>
          item.kind === "thread" && item.thread !== undefined ? [item.thread] : []
        );
  return {
    text: formatInboxSummary(rows, threads, requests, readTime(cut)),
    details: {
      viewer,
      asks: rows.length,
      ...(threads === undefined ? {} : { unread_threads: threads.length }),
      ...(requests === undefined ? {} : { credential_requests: requests.length }),
    },
    ...(warnings.length === 0 ? {} : { warnings }),
  };
}
