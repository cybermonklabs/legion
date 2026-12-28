import { IDEMPOTENCY_KEY_COMMITTED, NO_ROUTE_RETRY_DELAYS_MS } from "@legion/contracts";
import { decode } from "@toon-format/toon";
import { renderInbound } from "../src/delivery";
import { keyedLayer } from "./keyed-layer";

export const DIRECT_POST = "5b1f0c7e-2d3a-4c4b-9e5f-6a7b8c9d0e1f";

const POST = `/api/v1/comments/${DIRECT_POST}`;
const REPLIES = `${POST}/direct-replies`;
const TAKE = `/api/v2/comments/${DIRECT_POST}/deliveries/1/state`;

export const ROUTE_TRIES = NO_ROUTE_RETRY_DELAYS_MS.length + 1;

export type ReplyAnswer = "older build" | "unavailable" | "landed" | "stored";

export interface DirectReplyStandIn {
  readonly tries: { readonly body?: string; readonly error?: string }[];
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
  storedBody = ""
): DirectReplyStandIn {
  const tries: DirectReplyStandIn["tries"] = [];
  const standIn: DirectReplyStandIn = {
    tries,
    answers,
    fetchImpl: keyedLayer(
      async (input: string | URL | Request, init?: RequestInit) => {
        const { pathname } = new URL(input instanceof Request ? input.url : input);
        if (pathname === REPLIES) {
          const sent = JSON.parse(String(init?.body)) as DirectReplyStandIn["tries"][number];
          tries.push(sent);
          return replyAnswer(standIn.answers(tries.length), sent.body);
        }
        if (pathname === TAKE) {
          return Response.json({ comment_id: DIRECT_POST, body: storedBody, delivery: "steer" });
        }
        if (pathname === POST) {
          return Response.json({
            comment: { id: DIRECT_POST, issue_key: null, artifact_id: null, deliveries: [] },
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
