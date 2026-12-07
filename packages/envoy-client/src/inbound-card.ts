import { decode, encode } from "@toon-format/toon";
import { HUMAN_EDIT_DIFF_CUT_NOTE } from "./human-edit";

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
  /** The card's `body_note`: that the event carried its body in part, or not at all. */
  readonly bodyNote: string | undefined;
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
}

/** The line every card `renderInbound` writes as TOON opens with. */
const CARD_HEAD = "envoy:";

/** Each level of TOON nesting is two spaces, so the depth of a key is its indent over two. */
const TOON_INDENT = "  ";

/** The start of each line of a card's TOON block past its first. */
const TOON_LINE = `\n${TOON_INDENT}`;

/**
 * Where the card's TOON block in `text` ends: past its first line, `envoy:`, and every line after
 * it that opens with TOON's indent, at the line break after the block or at the text's end.
 * Undefined for text whose first line is not `envoy:`.
 */
function toonBlockEnd(text: string): number | undefined {
  if (text !== CARD_HEAD && !text.startsWith(`${CARD_HEAD}\n`)) return undefined;
  let end = CARD_HEAD.length;
  while (text.startsWith(TOON_LINE, end)) {
    const next = text.indexOf("\n", end + 1);
    end = next === -1 ? text.length : next;
  }
  return end;
}

/** `HUMAN_EDIT_DIFF_CUT_NOTE` as a pattern. */
const CUT_NOTE = HUMAN_EDIT_DIFF_CUT_NOTE.replace(/[.*+?^${}()|[\]\\]/g, "\\$&");

/** The one trailer `renderInbound` writes after a card's TOON block, from its line break on: a
 *  blank line, then the diff of a person's edit as `humanEditDiffBlock` (`./human-edit`) returns
 *  it, a fenced `diff` block and the cut note where the diff was cut, or the cut note alone. Its
 *  first group is the fence, its second the diff between the fences. */
const DIFF_TRAILER = new RegExp(
  `^\\n\\n(?:${CUT_NOTE}|(\`{3,})diff\\n([\\s\\S]*?)\\n\\1(?:\\n${CUT_NOTE})?)$`
);

/**
 * Whether `text` is one whole card as `renderInbound` writes it: a card's TOON block alone, or
 * that block and the diff of a person's edit it writes after it (`DIFF_TRAILER`). A fenced diff
 * counts only when it holds no run of backticks as long as its fence: `humanEditDiffBlock` makes
 * the fence longer than any run of backticks in the diff. Text that goes
 * on past them is no whole card, whatever it starts with: a card a person pasted above their own
 * words is their message. Nor is a card a host added a line to, such as the line a card stored
 * while the session was away ends with (`storedText`), or a picture's placeholder.
 * This reads the block's shape alone; `readInboundCard` reads what it says.
 */
export function isWholeInboundCard(text: string): boolean {
  const end = toonBlockEnd(text);
  if (end === undefined) return false;
  if (end === text.length) return true;
  const trailer = DIFF_TRAILER.exec(text.slice(end));
  if (trailer === null) return false;
  const [, fence, diff] = trailer;
  return fence === undefined || (diff !== undefined && !diff.includes(fence));
}

/**
 * Whether `start`, the start a text cut short kept, lies inside a card's TOON block: `envoy:` and
 * only indented lines after it, where the cut can fall anywhere in a line, right after a line
 * break, or after the first space of the next line's indent. A card cut short keeps such a start:
 * the Codex host's `fitArgument` (claude-envoy/src/codex/codex-cli.ts) cuts only a text past
 * `codex queue`'s bound of 96 KiB and keeps its first 8,000 characters, and the trailer after a
 * card's block holds at most `HUMAN_EDIT_DIFF_MAX` bytes (4,096) of diff, so the block runs on
 * past the cut. A person's text cut short that starts with a card they pasted, whose block runs
 * on past the cut, reads as a cut card too: all it kept is card lines.
 */
export function isInboundCardStart(start: string): boolean {
  const end = toonBlockEnd(start);
  if (end === undefined) return false;
  const rest = start.slice(end);
  return rest === "" || rest === "\n" || rest === "\n ";
}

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
  const end = toonBlockEnd(text);
  if (end === undefined) return undefined;
  const block = text.slice(0, end);
  const lines = block.split("\n");
  let decoded: unknown;
  try {
    decoded = decode(block);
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
    return line < 1 ? undefined : { text: String(value), line };
  };
  const message = dispatch === undefined ? fieldOf(envoy, "message") : undefined;
  const summary = fieldOf(envoy, "summary");
  let words: InboundCard["words"];
  if (dispatch !== undefined) {
    const type = fieldOf(dispatch, "type");
    words =
      typeof type === "string" && type.startsWith("message.")
        ? wordsAt(3, "body", fieldOf(fieldOf(dispatch, "payload"), "body"))
        : undefined;
  } else {
    words = message === undefined ? wordsAt(1, "summary", summary) : wordsAt(1, "message", message);
  }
  const note = fieldOf(envoy, "note");
  const bodyNote = fieldOf(envoy, "body_note");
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
  };
}
