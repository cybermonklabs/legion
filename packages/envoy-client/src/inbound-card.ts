import { decode, encode } from "@toon-format/toon";

/**
 * A card `renderInbound` (`./delivery`) wrote, read back from its text: who sent it, whether it
 * brings a Dispatch event, the words a person or an agent wrote in it, with the line of the card
 * that holds them, and the notes the card adds about them. A host that shows a card somewhere else
 * (the live view's stream) or folds it (Oh My Pi's collapsed card) reads it here, beside the
 * module that writes it, and never parses the card's TOON itself.
 */
export interface InboundCard {
  /** Who sent it: the card's `from` (`senderLabel`); undefined on a card that names nobody. */
  readonly from: string | undefined;
  /** Whether it brings a Dispatch event: its `dispatch` block names the event, its actor and
   *  where it happened. */
  readonly dispatch: boolean;
  /**
   * The words its sender wrote, and the index of the card's line that holds them: an Envoy
   * message's `message` when that is text, else its `summary` when the card carries no `message`
   * (`renderInbound` drops a payload that says no more than its summary), or a Dispatch message's
   * `body`. Undefined on any other card: a structured message, one whose words are empty, or a
   * Dispatch event that is no message.
   */
  readonly words: { readonly text: string; readonly line: number } | undefined;
  /** The card's `note`: that its body names a session other than its sender
   *  (`body names session <id>; the sender is <id>`). */
  readonly note: string | undefined;
  /** The card's `body_note`: that the event carried its body in part, or not at all; or, on a card
   *  rendered with the body read whole (`renderWithWholeBody`), the mark of an edit or a delete
   *  since the event (`WholeBody`'s `mark`). */
  readonly bodyNote: string | undefined;
  /** Who wrote the Dispatch event the card brings, as its `dispatch` block records them: the
   *  actor's id and kind, and for a session the title it stamped, which is all of the actor's
   *  origin the card keeps. Undefined on a card that brings no Dispatch event, and on one whose
   *  actor has no such id and kind. */
  readonly dispatchActor?:
    | {
        readonly id: string;
        readonly kind: string;
        readonly origin?: { readonly session_title: string };
      }
    | undefined;
  /** The issue or document the Dispatch event is on, as its `dispatch` block names it; undefined
   *  for an event on neither, such as a direct message to the session. */
  readonly dispatchOwner?: string | undefined;
  /** An Envoy message's `message` where its sender sent an object, as the card lays it out: the
   *  payload of a structured message, such as a Legion notice. Undefined on a card whose message
   *  is text or absent, and on a Dispatch event. Any session can send an object, so a host reads
   *  it as the daemon's notice only after it checks `from`. */
  readonly structured?: Readonly<Record<string, unknown>> | undefined;
  /** The card's `summary`, which `renderInbound` writes on every card that is not a Dispatch
   *  event: the sender's `payload_summary` (a Legion notice's `<kind> on <issue>`), or `unknown`
   *  where the sender gave none. A text message's card carries it too, except where it is the
   *  head of the message's own words. Undefined on a Dispatch event and on such a text card. */
  readonly summary?: string | undefined;
  /** The Dispatch message a `message.*` event's card names, its payload's `id`, which a stand-in
   *  the bus refused whole (`payload_omitted`) carries with no words. Undefined on any other card. */
  readonly messageId?: string | undefined;
}

/** The line every card `renderInbound` writes as TOON opens with. */
const CARD_HEAD = "envoy:";

/** Each level of TOON nesting is two spaces, so the depth of a key is its indent over two. */
const TOON_INDENT = "  ";

function fieldOf(value: unknown, key: string): unknown {
  return typeof value === "object" && value !== null && !Array.isArray(value)
    ? Reflect.get(value, key)
    : undefined;
}

/**
 * Reads `text`, a card's text as the host holds it, back into what it says. The card's TOON block
 * is its first line, `envoy:`, and every indented line after it: what follows is no TOON, such as
 * a person's edit's diff after a blank line, the line a card published while the session was away
 * ends with (`storedText`), or a picture's placeholder. Undefined for text that opens with no such
 * block, which is no card `renderInbound` wrote as TOON: one of the plugin's own notices, or a
 * plain sentence such as a subscription's removal.
 */
export function readInboundCard(text: string): InboundCard | undefined {
  const lines = text.split("\n");
  if (lines[0] !== CARD_HEAD) return undefined;
  let end = 1;
  while (end < lines.length && lines[end]?.startsWith(TOON_INDENT) === true) end += 1;
  let decoded: unknown;
  try {
    decoded = decode(lines.slice(0, end).join("\n"));
  } catch {
    return undefined;
  }
  const envoy = fieldOf(decoded, "envoy");
  const from = fieldOf(envoy, "from");
  const dispatch = fieldOf(envoy, "dispatch");
  // The line a value of `key` at `depth` is written on, found as the encoder writes it: TOON quotes
  // an object field's value by what the value holds and the document's delimiter alone, so the
  // same key and value encode to the same line at any depth.
  const wordsAt = (depth: number, key: string, value: unknown): InboundCard["words"] => {
    if (typeof value !== "string" && typeof value !== "number" && typeof value !== "boolean") {
      return undefined;
    }
    if (value === "") return undefined;
    const line = lines.indexOf(`${TOON_INDENT.repeat(depth)}${encode({ [key]: value })}`, 1);
    return line < 1 || line >= end ? undefined : { text: String(value), line };
  };
  const message = dispatch === undefined ? fieldOf(envoy, "message") : undefined;
  const summary = fieldOf(envoy, "summary");
  let words: InboundCard["words"];
  let messageId: unknown;
  if (dispatch !== undefined) {
    const type = fieldOf(dispatch, "type");
    if (typeof type === "string" && type.startsWith("message.")) {
      const payload = fieldOf(dispatch, "payload");
      words = wordsAt(3, "body", fieldOf(payload, "body"));
      messageId = fieldOf(payload, "id");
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
  const owner = fieldOf(dispatch, "owner");
  return {
    bodyNote: typeof bodyNote === "string" ? bodyNote : undefined,
    dispatch: dispatch !== undefined,
    from: typeof from === "string" ? from : undefined,
    note: typeof note === "string" ? note : undefined,
    words,
    structured:
      typeof message === "object" && message !== null && !Array.isArray(message)
        ? (message as Readonly<Record<string, unknown>>)
        : undefined,
    summary: typeof summary === "string" ? summary : undefined,
    messageId: typeof messageId === "string" && messageId !== "" ? messageId : undefined,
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
