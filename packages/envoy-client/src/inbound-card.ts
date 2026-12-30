import { ENVELOPE_SOURCES } from "@legion/contracts";
import { decode, encode } from "@toon-format/toon";

export interface InboundCard {
  readonly id?: string | undefined;
  readonly sessionId?: string | undefined;
  readonly from: string | undefined;
  readonly dispatch: boolean;
  readonly words: { readonly text: string; readonly line: number } | undefined;
  readonly note: string | undefined;
  readonly bodyNote: string | undefined;
  readonly dispatchActor?:
    | {
        readonly id: string;
        readonly kind: string;
        readonly origin?: { readonly session_title: string };
      }
    | undefined;
  readonly dispatchOwner?: string | undefined;
  readonly structured?: Readonly<Record<string, unknown>> | undefined;
  readonly summary?: string | undefined;
  readonly said?: string | undefined;
}

const CARD_HEAD = "envoy:";

const TOON_INDENT = "  ";

export const CARD_HEAD_CAP = 2 * 1024 * 1024;

function fieldOf(value: unknown, key: string): unknown {
  return typeof value === "object" && value !== null && !Array.isArray(value)
    ? Reflect.get(value, key)
    : undefined;
}

/** Whether no issue or document owns a comment: it is a post of a session's direct conversation,
 *  or a post to a role that no session owns yet. */
export function isDirectPost(comment: {
  readonly direct_session_id?: unknown;
  readonly issue_key?: unknown;
  readonly artifact_id?: unknown;
}): boolean {
  return (
    typeof comment.direct_session_id === "string" ||
    (comment.issue_key === null && comment.artifact_id === null)
  );
}

function senderSession(envoy: unknown, from: string): string | undefined {
  const reply = fieldOf(envoy, "reply_with");
  const replySession =
    fieldOf(reply, "tool") === "envoy_send"
      ? fieldOf(fieldOf(reply, "args"), "session_id")
      : undefined;
  if (typeof replySession === "string") return replySession;
  if (`, ${fieldOf(envoy, "unrecognised")}, `.includes(`, source=${from}, `)) return undefined;
  const isSource = ENVELOPE_SOURCES.some((source) => source === from);
  const wantsNoReply = fieldOf(envoy, "expects_reply") === false;
  return isSource && !wantsNoReply ? undefined : from.replace(/ \([\s\S]*\)$/, "");
}

export function readInboundCard(text: string): InboundCard | undefined {
  return readInboundCardHead(text, Infinity);
}

export function readInboundCardHead(text: string, limit: number): InboundCard | undefined {
  if (text !== CARD_HEAD && !text.startsWith(`${CARD_HEAD}\n`)) return undefined;
  const bounded = text.length > limit ? text.slice(0, limit + 1) : text;
  let end = CARD_HEAD.length;
  const lines = [CARD_HEAD];
  while (text.startsWith(TOON_INDENT, end + 1)) {
    const next = bounded.indexOf("\n", end + 1);
    const to = next === -1 ? text.length : next;
    if (to > limit) return undefined;
    lines.push(text.slice(end + 1, to));
    end = to;
  }
  const head = text.slice(0, end);
  if (limit !== Infinity && new TextEncoder().encode(head).byteLength > limit) return undefined;
  let decoded: unknown;
  try {
    decoded = decode(head);
  } catch {
    return undefined;
  }
  const envoy = fieldOf(decoded, "envoy");
  const printedId = fieldOf(envoy, "id") ?? fieldOf(envoy, "event_id");
  const from = fieldOf(envoy, "from");
  const sessionId = typeof from === "string" ? senderSession(envoy, from) : undefined;
  const dispatch = fieldOf(envoy, "dispatch");
  const wordsAt = (depth: number, key: string, value: unknown): InboundCard["words"] => {
    if (typeof value !== "string" && typeof value !== "number" && typeof value !== "boolean") {
      return undefined;
    }
    if (value === "") return undefined;
    const line = lines.indexOf(`${TOON_INDENT.repeat(depth)}${encode({ [key]: value })}`, 1);
    return line < 1 ? undefined : { text: String(value), line };
  };
  const message = dispatch === undefined ? fieldOf(envoy, "message") : undefined;
  const summary = fieldOf(envoy, "summary");
  const owner = fieldOf(dispatch, "owner");
  let words: InboundCard["words"];
  if (dispatch !== undefined) {
    const type = fieldOf(dispatch, "type");
    const payload = fieldOf(dispatch, "payload");
    if (type === "controller.feed") {
      words = wordsAt(3, "text", fieldOf(payload, "text"));
    } else if (
      typeof type === "string" &&
      (type.startsWith("message.") ||
        (type.startsWith("comment.") &&
          isDirectPost({
            direct_session_id: fieldOf(payload, "direct_session_id"),
            issue_key: fieldOf(payload, "issue_key") ?? owner ?? null,
            artifact_id: fieldOf(payload, "artifact_id") ?? null,
          })))
    ) {
      words = wordsAt(3, "body", fieldOf(payload, "body"));
    }
  } else {
    words = message === undefined ? wordsAt(1, "summary", summary) : wordsAt(1, "message", message);
  }
  const note = fieldOf(envoy, "note");
  const bodyNote = fieldOf(envoy, "body_note");
  const actor = fieldOf(dispatch, "actor");
  const actorId = fieldOf(actor, "id");
  const actorKind = fieldOf(actor, "kind");
  const sessionTitle = fieldOf(fieldOf(actor, "origin"), "session_title");
  return {
    bodyNote: typeof bodyNote === "string" ? bodyNote : undefined,
    ...(typeof printedId === "string" && printedId !== "" && printedId !== "unknown"
      ? { id: printedId }
      : {}),
    dispatch: dispatch !== undefined,
    from: typeof from === "string" ? from : undefined,
    ...(sessionId === undefined ? {} : { sessionId }),
    note: typeof note === "string" ? note : undefined,
    words,
    structured:
      typeof message === "object" && message !== null && !Array.isArray(message)
        ? (message as Readonly<Record<string, unknown>>)
        : undefined,
    summary: typeof summary === "string" ? summary : undefined,
    ...(summary === undefined && message === undefined
      ? {}
      : { said: JSON.stringify(message === undefined ? [summary] : [summary, message]) }),
    ...(typeof actorId === "string" &&
      typeof actorKind === "string" && {
        dispatchActor: {
          id: actorId,
          kind: actorKind,
          ...(typeof sessionTitle === "string" && { origin: { session_title: sessionTitle } }),
        },
      }),
    ...(typeof owner === "string" && { dispatchOwner: owner }),
  };
}
