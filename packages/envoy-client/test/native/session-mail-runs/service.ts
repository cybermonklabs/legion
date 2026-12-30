import {
  decodeHeartbeatRequest,
  decodeSessionListRequest,
  decodeSessionMailRequest,
  decodeSessionReceiptRequest,
  decodeSessionRefuseRequest,
  encodeHeartbeatAnswer,
  encodeSessionListAnswer,
  encodeSessionMailAnswer,
  encodeSessionReceiptAnswer,
  encodeSessionRefuseAnswer,
  type HeartbeatMail,
  type SessionCallRefusal,
  type SessionReceiptRequest,
} from "@legion/contracts/envoy-native";
import type { RunVerb } from "./client";
import { DAY_MS, ms } from "./clock";
import type { RunWorld } from "./data";
import type { Hindrances } from "./fanout";
import { SESSION } from "./messages";
import { answerList, type ContextsOfRun, endList, listText } from "./service-list";
import { type PageRules, pageOf, placeText } from "./service-page";
import { listInForce, noteLosses, type Stores } from "./stores";

/** All that the service answers from. `presence` is the program that is seen to run. */
export interface Service {
  readonly world: RunWorld;
  readonly rules: PageRules;
  readonly contexts: ContextsOfRun;
  stores: Stores;
  readonly hindrances: Hindrances;
  presence: string | undefined;
}

export interface Request {
  readonly verb: RunVerb;
  readonly context: string;
  readonly body: string;
}

const NAMED_WAIT_MS = 20_000;
const UNKNOWN_WAIT_MS = 20_000;
const SIGN_IN_FIRST_MS = 1_000;

export function canSee({ contexts }: Service, context: string, project: string): boolean {
  return project === "" || contexts.projectsOf(context).includes(project);
}

function unavailable(waitMs: number): SessionCallRefusal {
  return { code: "unavailable", retry_after_ms: waitMs };
}

/** The refusal `refusal` in the form of the answers of `verb`. */
export function refusalText(verb: RunVerb, id: string, refusal: SessionCallRefusal): string {
  const answer = { request_id: id, refusal };
  switch (verb) {
    case "heartbeat":
      return encodeHeartbeatAnswer(answer);
    case "list":
      return encodeSessionListAnswer(answer);
    case "mail":
      return encodeSessionMailAnswer(answer);
    case "receipt":
      return encodeSessionReceiptAnswer(answer);
    case "refuse":
      return encodeSessionRefuseAnswer(answer);
  }
}

export function requestIdOf({ verb, body }: Request): string {
  switch (verb) {
    case "heartbeat":
      return decodeHeartbeatRequest(body, SESSION).request_id;
    case "list":
      return decodeSessionListRequest(body).request_id;
    case "mail":
      return decodeSessionMailRequest(body).request_id;
    case "receipt":
      return decodeSessionReceiptRequest(body).request_id;
    case "refuse":
      return decodeSessionRefuseRequest(body).request_id;
  }
}

export function refusedText(request: Request, waitMs: number | undefined): string {
  const refusal = waitMs === undefined ? { code: "bad_request" } : unavailable(waitMs);
  return refusalText(request.verb, requestIdOf(request), refusal);
}

/** Takes one request in, changes the stores by it, and gives the text of the answer. */
export function serve(service: Service, request: Request, now: number): string {
  noteLosses(service.stores, now);
  const until = service.hindrances.waitsUntil[request.verb] ?? 0;
  if (now < until) return refusedText(request, NAMED_WAIT_MS);
  switch (request.verb) {
    case "heartbeat":
      return serveHeartbeat(service, request, now);
    case "list":
      return serveList(service, request, now);
    case "mail":
      return serveMail(service, request, now);
    case "receipt":
      return serveReceipt(service, request);
    case "refuse":
      return serveRefuse(service, request);
  }
}

function serveHeartbeat(service: Service, { body }: Request, now: number): string {
  const request = decodeHeartbeatRequest(body, SESSION);
  const { request_id } = request;
  if ("end" in request) {
    if (service.presence === request.end) service.presence = undefined;
    return encodeHeartbeatAnswer({ request_id, result: { presence: "ended" } });
  }
  service.presence = request.presence.client_instance_id;
  const result = {
    presence: "stands" as const,
    ...(request.mail === undefined ? {} : { mail: mailPart(service, now) }),
  };
  return encodeHeartbeatAnswer({ request_id, result });
}

function mailPart({ stores, hindrances, world }: Service, now: number): HeartbeatMail {
  if (now < hindrances.unknownUntil) return { state: "unknown", retry_after_ms: UNKNOWN_WAIT_MS };
  const { mailboxes, log, records } = stores;
  const list = listInForce(stores);
  return {
    state: "known",
    mailbox_id: mailboxes.id,
    log_id: log.id,
    list_seq: list === undefined ? null : BigInt(list.seq),
    list_read: list !== undefined && now - list.writtenAt >= ms(world.list_read_after),
    newest: new Map([[SESSION, BigInt(mailboxes.last)]]),
    taken_off: list === undefined ? new Map() : listText(world, list).taken_off,
    gaps: records.gaps.length > 0,
    given_again: false,
    replaces_wanted: records.wantsSignIn,
  };
}

function serveList(service: Service, { body, context }: Request, now: number): string {
  const { world, stores, contexts, hindrances } = service;
  const request = decodeSessionListRequest(body);
  const { request_id } = request;
  if ("end" in request) {
    return encodeSessionListAnswer({ request_id, result: endList(stores, request, now) });
  }
  if (request.presence !== undefined) service.presence = request.presence.client_instance_id;
  const isLater = now < hindrances.laterUntil;
  const result = answerList(world, stores, contexts, context, request, isLater, now);
  return result === "list_too_large"
    ? refusalText("list", request_id, { code: result })
    : encodeSessionListAnswer({ request_id, result });
}

function serveMail(service: Service, { body, context }: Request, now: number): string {
  const { stores, hindrances, rules } = service;
  const request = decodeSessionMailRequest(body);
  const refuse = (refusal: SessionCallRefusal) => refusalText("mail", request.request_id, refusal);
  const { mailbox_id } = request;
  if (hindrances.longWait) {
    hindrances.longWait = false;
    return refuse(unavailable(30 * DAY_MS));
  }
  if (mailbox_id !== undefined && mailbox_id !== stores.mailboxes.id) {
    return refuse({ code: "other_mailbox", mailbox_id: stores.mailboxes.id });
  }
  if (now < hindrances.noListUntil || listInForce(stores) === undefined) {
    return refuse({ code: "no_list" });
  }
  if (stores.records.wantsSignIn) return refuse(unavailable(SIGN_IN_FIRST_MS));
  const isSeen = (of: string, project: string) => canSee(service, of, project);
  const result = pageOf(stores, hindrances, rules, request, isSeen, context, now);
  return encodeSessionMailAnswer({ request_id: request.request_id, result });
}

function serveReceipt({ stores }: Service, { body, context }: Request): string {
  const request = decodeSessionReceiptRequest(body);
  const { mailboxes, log, records } = stores;
  const { request_id } = request;
  if (request.mailbox_id !== mailboxes.id) {
    const refusal = { code: "other_mailbox", mailbox_id: mailboxes.id };
    return refusalText("receipt", request_id, refusal);
  }
  const place = request.places.get(SESSION);
  if (place !== undefined && Number(place.seq) > mailboxes.last) {
    return refusalText("receipt", request_id, unavailable(SIGN_IN_FIRST_MS));
  }
  const isPresent = listInForce(stores)?.context === context;
  if (place !== undefined && isPresent && Number(place.seq) > records.place.seq) {
    records.place = {
      seq: Number(place.seq),
      logId: place.log_id,
      logSeq: Number(place.log_seq),
    };
  }
  takeHandled(stores, request.handled);
  records.gaps = records.gaps.filter(
    (gap) =>
      !request.gaps.some(
        (named) =>
          named.kind === gap.kind &&
          named.mailbox_id === gap.mailboxId &&
          (named.last_lost === undefined ? undefined : Number(named.last_lost)) === gap.lastLost &&
          named.since === gap.since
      )
  );
  const places = new Map([[SESSION, placeText(records.place)]]);
  const result = { mailbox_id: mailboxes.id, log_id: log.id, places };
  return encodeSessionReceiptAnswer({ request_id, result });
}

function takeHandled({ records, log }: Stores, handled: SessionReceiptRequest["handled"]): void {
  if (handled === null) return;
  const before = records.handled;
  const next = {
    logId: handled.log_id,
    logSeq: Number(handled.log_seq),
    messageId: handled.message_id,
  };
  const isNewer =
    before === undefined ||
    (before.logId === next.logId ? next.logSeq > before.logSeq : next.logId === log.id);
  if (isNewer) records.handled = next;
}

function serveRefuse(service: Service, { body, context }: Request): string {
  const { stores } = service;
  const request = decodeSessionRefuseRequest(body);
  const { request_id } = request;
  if (request.mailbox_id !== stores.mailboxes.id) {
    const refusal = { code: "other_mailbox", mailbox_id: stores.mailboxes.id };
    return refusalText("refuse", request_id, refusal);
  }
  const copy = stores.mailboxes.copies.find(({ seq }) => seq === Number(request.seq));
  const message = copy?.message;
  const isHere = message !== undefined && canSee(service, context, message.project);
  if (isHere) stores.records.refused.add(message.messageId);
  const status = isHere ? "refused" : "not_here";
  return encodeSessionRefuseAnswer({ request_id, result: { status } });
}
