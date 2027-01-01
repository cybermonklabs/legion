import {
  IDEMPOTENCY_KEY_COMMITTED,
  IDEMPOTENCY_KEY_HEADER,
  NO_ROUTE_RETRY_DELAYS_MS,
} from "@legion/contracts";
import { decode } from "@toon-format/toon";
import { renderInbound } from "../src/delivery";
import { keyedLayer } from "./keyed-layer";

export const DIRECT_POST = "5b1f0c7e-2d3a-4c4b-9e5f-6a7b8c9d0e1f";

const POST = `/api/v1/comments/${DIRECT_POST}`;
const REPLIES = `${POST}/direct-replies`;
const TAKE = `/api/v2/comments/${DIRECT_POST}/deliveries/1/state`;
const MESSAGE = `/api/v1/messages/${DIRECT_POST}`;

export const ROUTE_TRIES = NO_ROUTE_RETRY_DELAYS_MS.length + 1;

export type ReplyAnswer =
  | "older build"
  | "unknown post"
  | "unavailable"
  | "refused"
  | "not signed in"
  | "proxy refused"
  | "landed"
  | "stored";

export interface DirectReplyStandIn {
  readonly tries: { readonly body?: string; readonly error?: string }[];
  readonly triedAt: number[];
  readonly keys: string[];
  readonly fetchImpl: typeof fetch;
  answers: (attempt: number) => ReplyAnswer;
}

function replyAnswer(kind: ReplyAnswer, body: string | undefined): Response {
  switch (kind) {
    case "older build":
      return Response.json(
        { code: "NOT_FOUND", error: `no route for POST ${REPLIES}` },
        { status: 404 }
      );
    case "unknown post":
      return Response.json(
        { code: "MESSAGE_NOT_FOUND", error: `no message ${DIRECT_POST}` },
        { status: 404 }
      );
    case "refused":
      return Response.json(
        { code: "REPLY_FORBIDDEN", error: "the thread is closed" },
        { status: 403 }
      );
    case "not signed in":
      return Response.json(
        { code: "UNAUTHENTICATED", error: "the token is not accepted" },
        { status: 401 }
      );
    case "proxy refused":
      return Response.json(
        { error: "this session has no grant" },
        {
          status: 403,
          headers: { "Cipher-Proxy-Forwarded": "false", "Cipher-Proxy-Code": "GRANT_REFUSED" },
        }
      );
    case "unavailable":
      return Response.json({ code: "UNAVAILABLE", error: "starting" }, { status: 503 });
    case "landed":
      return Response.json(
        { code: IDEMPOTENCY_KEY_COMMITTED, error: "this request already ran" },
        { status: 409 }
      );
    case "stored":
      return Response.json({ id: "reply-1", body: body ?? "", reply_to: null }, { status: 201 });
  }
}

export function directReplyStandIn(
  answers: DirectReplyStandIn["answers"],
  storedBody = "",
  { now = Date.now }: { readonly now?: () => number } = {}
): DirectReplyStandIn {
  const tries: DirectReplyStandIn["tries"] = [];
  const triedAt: number[] = [];
  const keys: string[] = [];
  let taken: Readonly<Record<string, string | number>> | undefined;
  const standIn: DirectReplyStandIn = {
    tries,
    triedAt,
    keys,
    answers,
    fetchImpl: keyedLayer(
      async (input: string | URL | Request, init?: RequestInit) => {
        const { pathname } = new URL(input instanceof Request ? input.url : input);
        if (pathname === REPLIES || pathname === `${MESSAGE}/reply`) {
          const sent = JSON.parse(String(init?.body)) as DirectReplyStandIn["tries"][number];
          tries.push(sent);
          triedAt.push(now());
          const key = new Headers(init?.headers).get(IDEMPOTENCY_KEY_HEADER);
          if (key === null) throw new Error(`no key on ${pathname}`);
          keys.push(key);
          return replyAnswer(standIn.answers(tries.length), sent.body);
        }
        if (pathname === TAKE) {
          const { actor } = JSON.parse(String(init?.body)) as {
            readonly actor: { readonly id: string };
          };
          taken ??= {
            attempt: 1,
            session_id: actor.id,
            state: "sent",
            accepted_at: new Date().toISOString(),
          };
          return Response.json({ comment_id: DIRECT_POST, body: storedBody, delivery: "steer" });
        }
        if (pathname === POST) {
          return Response.json({
            comment: {
              id: DIRECT_POST,
              issue_key: null,
              artifact_id: null,
              body: storedBody,
              deliveries: taken === undefined ? [] : [taken],
            },
            replies: [],
          });
        }
        return Response.json({ code: "NOT_FOUND", error: pathname }, { status: 404 });
      },
      { judged: ({ ok, status }) => ok || status === 409 }
    ) as typeof fetch,
  };
  return standIn;
}

/** `frame`, a direct post's `comment.created` frame, as the `message.created` frame of that post. */
export function asMessageFrame(frame: string): string {
  const envelope = JSON.parse(frame);
  const { delivery, event } = JSON.parse(envelope.payload);
  const { author, body, broadcast_id, created_at, id } = event.payload;
  return JSON.stringify({
    ...envelope,
    payload: JSON.stringify({
      delivery: { attempt: delivery.attempt, mode: delivery.mode },
      event: {
        type: "message.created",
        issue_key: null,
        actor: event.actor,
        payload: {
          id,
          issue_key: null,
          author,
          body,
          target: delivery.target,
          in_reply_to: null,
          broadcast_id,
          created_at,
          deliveries: [],
        },
      },
    }),
  });
}

export function longestWait({ triedAt }: DirectReplyStandIn): number {
  return Math.max(...triedAt.slice(1).map((at, index) => at - (triedAt[index] ?? at)));
}

export function cardCommand(frame: string, session: string): string {
  const card = decode(renderInbound(frame, session).content) as {
    readonly envoy: { readonly reply_with: { readonly command: string } };
  };
  return card.envoy.reply_with.command;
}

export function commandOf(notice: string, answer: string): string[] {
  const command = /^To send it again: dispatch (.+)$/m.exec(notice)?.[1];
  if (command === undefined) throw new Error(`the notice names no command: ${notice}`);
  return command.split(" ").map((word) => (word === "..." ? answer : word));
}
