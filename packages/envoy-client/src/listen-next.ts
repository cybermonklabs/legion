import { inboundTimestamp } from "./delivery";
import { NO_LISTENER, OK, REFUSED, USAGE } from "./dispatch-commands/exit-codes";
import { messageFor } from "./errors";
import { ListenInbox } from "./listen-inbox";
import { isPlaceTaken, takePlace } from "./listen-place";
import { lastListener } from "./listen-record";

const LOOK_EVERY_MS = 250;
/** How long a listener that was started just now may take to be there. */
const LISTENER_START_MS = 10_000;
/** More than one message is given out at once up to this length, since an agent's tools cut a long output. */
const MOST_CHARACTERS = 20_000;

export interface ListenNextOptions {
  /** The session's state directory. */
  readonly directory: string;
  /** Ends once the text has left this process, and fails where it cannot. */
  readonly write: (text: string) => Promise<void>;
  /** Takes what the command says of itself. */
  readonly say: (text: string) => void;
  readonly now: () => number;
  readonly sleep: (ms: number) => Promise<void>;
}

function noListenerWords(directory: string): string {
  const { command, reason } = lastListener(directory);
  return [
    "No dispatch listen runs for this session, so no new message reaches it.",
    ...(reason === undefined ? [] : [`The last one stopped for this reason: ${reason}`]),
    `${reason === undefined ? "Start one" : "Once that is solved, start one"} in the background: ${command}`,
  ].join("\n");
}

async function giveOut(
  inbox: ListenInbox,
  unread: readonly string[],
  { now, write }: ListenNextOptions
): Promise<void> {
  await write(`It is ${inboundTimestamp(now())} now.\n\n`);
  let given = 0;
  let length = 0;
  for (const name of unread) {
    const text = inbox.read(name);
    length += text.length;
    if (given > 0 && length > MOST_CHARACTERS) break;
    await write(`${text}\n\n`);
    inbox.remove(name);
    given += 1;
  }
  const left = unread.length - given;
  if (left > 0) await write(`More messages wait: ${left}. Run dispatch listen --next again.\n`);
}

/** Gives out what the session's listener has taken, and waits for it where nothing is there. A text counts
 *  as read, and is deleted, once it is written out. */
export async function listenNext(options: ListenNextOptions): Promise<number> {
  const { directory, now, say, sleep } = options;
  const place = await takePlace(directory, "listen-next");
  if ("pid" in place) {
    say(`This session waits for its next message already, in process ${place.pid}.`);
    return USAGE;
  }
  try {
    const inbox = new ListenInbox(directory);
    let aloneSince: number | undefined;
    for (;;) {
      const isAlone = !isPlaceTaken(directory, "listen");
      const unread = inbox.unread();
      if (unread.length > 0) {
        await giveOut(inbox, unread, options);
        return OK;
      }
      aloneSince = isAlone ? (aloneSince ?? now()) : undefined;
      if (aloneSince !== undefined && now() - aloneSince >= LISTENER_START_MS) {
        say(noListenerWords(directory));
        return NO_LISTENER;
      }
      await sleep(LOOK_EVERY_MS);
    }
  } catch (error) {
    say(`The next message could not be given out, and it stays unread: ${messageFor(error)}`);
    return REFUSED;
  } finally {
    place.leave();
  }
}
