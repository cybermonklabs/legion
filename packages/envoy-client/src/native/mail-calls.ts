import {
  decodeSessionListAnswer,
  decodeSessionMailAnswer,
  decodeSessionReadOneAnswer,
  decodeSessionReceiptAnswer,
  decodeSessionRefuseAnswer,
  type EnvoyPresence,
  encodeSessionListRequest,
  encodeSessionMailRequest,
  encodeSessionReadOneRequest,
  encodeSessionReceiptRequest,
  encodeSessionRefuseRequest,
  sessionServiceSubject,
  UnreadableSessionAnswer,
} from "@legion/contracts/envoy-native";
import type { MsgHdrs, NatsConnection } from "@nats-io/nats-core";
import { natsFailureReason } from "../errors";
import { type ReplyInbox, randomToken } from "./reply-inbox";
import type { SessionAnswer, SessionRequest } from "./session";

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
          this.warn(unreadAnswer(options.verb, error));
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

const unreadAnswer = (verb: string, error: unknown): string =>
  `the answer to a ${verb} cannot be read: ${natsFailureReason(error)}`;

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
          ? {
              ...(presence === undefined ? {} : { presence }),
              ...(pathChange === undefined ? {} : { path_change: pathChange }),
            }
          : {}),
      });
    case "mail":
      return encodeSessionMailRequest({ ...call.request, request_id });
    case "receipt":
      return encodeSessionReceiptRequest({ ...call.request, request_id });
    case "refuse":
      return encodeSessionRefuseRequest({ ...call.request, request_id });
    case "read":
      return encodeSessionReadOneRequest({ ...call.request, request_id });
  }
}

/** @internal An answer to `read` that names its request and cannot be read further counts as `ended`, so that the event reaches the host
 * without its text and the lookup does not go again. */
export function sessionCallAnswer(
  verb: SessionRequest["verb"],
  body: Uint8Array,
  warn: (text: string) => void
): SessionAnswer {
  switch (verb) {
    case "list":
      return decodeSessionListAnswer(body);
    case "mail":
      return decodeSessionMailAnswer(body);
    case "receipt":
      return decodeSessionReceiptAnswer(body);
    case "refuse":
      return decodeSessionRefuseAnswer(body);
    case "read":
      try {
        return decodeSessionReadOneAnswer(body);
      } catch (error) {
        if (!(error instanceof UnreadableSessionAnswer)) throw error;
        warn(unreadAnswer(verb, error));
        return { request_id: error.request_id, result: { status: "ended" } };
      }
  }
}
