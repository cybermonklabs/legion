import {
  decodeSessionListAnswer,
  decodeSessionMailAnswer,
  decodeSessionReceiptAnswer,
  decodeSessionRefuseAnswer,
  type EnvoyPresence,
  encodeSessionListRequest,
  encodeSessionMailRequest,
  encodeSessionReceiptRequest,
  encodeSessionRefuseRequest,
  sessionServiceSubject,
} from "@legion/contracts/envoy-native";
import type { MsgHdrs, NatsConnection } from "@nats-io/nats-core";
import { natsFailureReason } from "../errors";
import { type ReplyInbox, randomToken } from "./reply-inbox";
import type { SessionAnswer, SessionRequest } from "./session";

/** The request-id transport shared by presence and session mail. */
export class MailCalls {
  constructor(
    readonly connection: NatsConnection,
    readonly inbox: ReplyInbox,
    readonly session: string,
    readonly context: string,
    readonly warn: (text: string) => void
  ) {}

  request<Answer extends { readonly request_id: string }>(options: {
    readonly verb: string;
    readonly encode: (id: string) => string;
    readonly decode: (body: Uint8Array) => Answer;
    readonly answer: (value: Answer) => void;
    readonly malformed?: () => void;
    readonly authority?: MsgHdrs;
    readonly written?: () => void;
  }): () => void {
    const id = randomToken();
    return this.inbox.request(
      id,
      (body) => {
        let value: Answer;
        try {
          value = options.decode(body);
        } catch (error) {
          this.warn(`the answer to a ${options.verb} cannot be read: ${natsFailureReason(error)}`);
          options.malformed?.();
          return options.malformed !== undefined;
        }
        if (value.request_id !== id) return false;
        options.answer(value);
        return true;
      },
      () => {
        this.connection.publish(
          sessionServiceSubject(options.verb, this.session, this.context),
          options.encode(id),
          options.authority === undefined ? undefined : { headers: options.authority }
        );
        options.written?.();
      }
    );
  }
}

/** Encodes each session call with this try's id and, at a start, this connection's presence. */
export function sessionCallBody(
  call: SessionRequest,
  request_id: string,
  presence?: EnvoyPresence,
  pathChange?: bigint
): string {
  switch (call.verb) {
    case "list":
      return encodeSessionListRequest({
        ...call.request,
        request_id,
        ...("start" in call.request && call.request.start
          ? { presence, ...(pathChange === undefined ? {} : { path_change: pathChange }) }
          : {}),
      });
    case "mail":
      return encodeSessionMailRequest({ ...call.request, request_id });
    case "receipt":
      return encodeSessionReceiptRequest({ ...call.request, request_id });
    case "refuse":
      return encodeSessionRefuseRequest({ ...call.request, request_id });
  }
}

/** Reads the answer with the codec of the call it answers. */
export function sessionCallAnswer(verb: SessionRequest["verb"], body: Uint8Array): SessionAnswer {
  switch (verb) {
    case "list":
      return decodeSessionListAnswer(body);
    case "mail":
      return decodeSessionMailAnswer(body);
    case "receipt":
      return decodeSessionReceiptAnswer(body);
    case "refuse":
      return decodeSessionRefuseAnswer(body);
  }
}
