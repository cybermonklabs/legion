import {
  decodeHeartbeatAnswer,
  decodeSessionListAnswer,
  encodeHeartbeatRequest,
  encodeSessionListRequest,
} from "@legion/contracts/envoy-native";
import type { RunVerb } from "../client";
import { hasCome, nowOf, requestId, wake } from "./lanes";
import { owesReceipt, owesRefusal } from "./receipt";
import type { Client, Closing } from "./state";

const OWN_BOUND_MS = 10_000;
const SHARE_MS = 2_500;
const LEAST_PAUSE_MS = 250;
const PAUSE_MS = 330;

export function close(client: Client, kind: "stop" | "end", within: number | undefined): void {
  if (client.closing !== undefined) return;
  const since = nowOf(client);
  const late = client.flaw === "waits past the bound" ? OWN_BOUND_MS : 0;
  const bound = since + (within ?? OWN_BOUND_MS) + late;
  client.closing = { kind, since, bound, hasGoneOut: false, pause: PAUSE_MS, ends: [] };
  if (client.flaw !== "starts the next copy") client.mail.queue = [];
}

function isWaiting(client: Client, closing: Closing): boolean {
  const { mail, lanes, list } = client;
  const isHasty = client.flaw === "ends while its sign-in is out";
  if (closing.kind === "end" && list.starts.size > 0 && !isHasty) return true;
  return (
    mail.open.size > 0 ||
    lanes.receipt.open !== undefined ||
    owesReceipt(client) ||
    owesRefusal(client)
  );
}

/** Lets what is under way end, and then ends the presence, and beside it the list if the session is over for good. */
export function closeOn(client: Client, pump: () => void): void {
  const { closing } = client;
  if (closing === undefined || client.connection === undefined) return;
  const left = closing.bound - nowOf(client);
  const share = Math.min(SHARE_MS, (closing.bound - closing.since) / 2);
  if (!closing.hasGoneOut) {
    if (isWaiting(client, closing) && !hasCome(client, closing.bound - share)) return;
    closing.hasGoneOut = true;
    closing.pause = Math.max(LEAST_PAUSE_MS, Math.min(PAUSE_MS, left / 4));
    if (client.flaw === "stops without a word to the service") return;
    closing.ends.push({ what: "presence", nextAt: 0, isAnswered: false });
    const isAlone = client.flaw === "ends its presence alone";
    if (closing.kind === "end" && client.list.listId !== undefined && !isAlone) {
      closing.ends.push({ what: "list", nextAt: 0, isAnswered: false });
    }
  }
  for (const end of closing.ends) {
    if (end.isAnswered || nowOf(client) >= closing.bound || !hasCome(client, end.nextAt)) continue;
    end.nextAt = nowOf(client) + closing.pause;
    wake(client, end.nextAt);
    sendEnd(client, end, pump);
  }
}

function sendEnd(client: Client, end: Closing["ends"][number], pump: () => void): void {
  const { connection, outside, rights, start, list } = client;
  if (connection === undefined) return;
  const id = requestId(client);
  const verb: RunVerb = end.what === "presence" ? "heartbeat" : "list";
  const body =
    end.what === "presence"
      ? encodeHeartbeatRequest({ request_id: id, end: start.presence.client_instance_id })
      : encodeSessionListRequest({ request_id: id, end: true, list_id: list.listId ?? "" });
  outside.call({ verb, connection, context: rights.context, body }, (text) => {
    if (client.isGone) return;
    try {
      const answer = verb === "list" ? decodeSessionListAnswer(text) : decodeHeartbeatAnswer(text);
      if ("result" in answer) end.isAnswered = true;
    } catch {
      return;
    }
    pump();
  });
}
