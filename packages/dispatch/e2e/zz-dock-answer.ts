/** PROTOTYPE, not for merge: the seed command's answer mode. A served preview has no agent, so the
 *  reader never sees a reply arrive while he reads. This looks every 2 seconds at the
 *  conversations of the seeded items, and about 8 seconds after a new reply from the login it
 *  posts one made-up answer as the item's own agent, over HTTP alone.
 *
 *  Never two answers to one reply, over a restart too: an item is answered only while its newest
 *  message is the reader's, and each answer is written under the idempotency key of the reply it
 *  answers, so a retry after a lost response is not written again. A dropped connection (a port
 *  forward that restarts) is a line in the output, and the loop goes on. */
import { setTimeout as sleep } from "node:timers/promises";

import { ApiError, createComment, listComments } from "./api";
import { asSession } from "./zz-card-fixtures";
import {
  DOCK_ITEMS,
  DOCK_PROJECT,
  DOCK_SEEDED_READER_LINES,
  DOCK_THREAD_HEAD,
} from "./zz-dock-data";

const LOOK_EVERY_MS = 2000;
const ANSWER_AFTER_MS = 8000;
/** A stalled connection (a port forward that hangs rather than closes) gives up after this. */
const STALL_MS = 20_000;

export const MADE_UP =
  "This is a made-up answer, so that you can see one arrive. A real agent would answer:";

/** What the item's agent could plausibly say, by the place of its issue (LDG-1 is index 0). */
const WOULD_SAY: readonly (readonly string[])[] = [
  [
    "I will add that case to section 9 and a step for it to the runbook in section 7, then ask you to approve version 2.",
    "The way back was timed on staging at 23 minutes. I will run it again on Sunday, before the mirror moves, and post the number here.",
    "I will name the person who decides at each step in section 5, so that nobody waits for a decision during the window.",
  ],
  [
    "The hand-back applies only while a shard group moves. Outside the move window the mirror retries a refused lease as it does today.",
    "I will add the number of hand-backs to the move log, so that the on-call engineer sees it at the end of each group.",
  ],
  [
    "A snapshot is at most 6 hours old, so the replay after it takes about 4 minutes. I will add that number to the second option.",
    "If the snapshot's checksum fails, the mirror falls back to a full replay, about 40 minutes. I will say so in the option.",
  ],
  [
    "I will check the move log for the shards you name and post the counts here within the hour.",
    "On the moving shards a retry never won, because the new holder keeps the lease until its move ends. I will add that to the spec.",
  ],
  [
    "I will add that to version 4 of the audit and post the link here.",
    "The dashboard takes the range in its link, so I will make the link open the audit's window.",
  ],
  [
    "The billing export ends at 13:40 UTC on Monday, so 14:00 leaves twenty minutes of margin. I will keep 14:00 unless you choose the later start.",
  ],
  [
    "A public channel lets the support team read the status without asking. I will make it public unless you choose owners only.",
  ],
  [
    "Nothing reads the old cluster after day 7 of the plan, so day 15 leaves a week of margin. I will wait 30 days if you prefer.",
  ],
];

interface Row {
  id: string;
  body?: string | null;
  created_at?: string | null;
  ask_id?: string | null;
  reply_to?: string | null;
  author?: { kind?: string; id?: string } | null;
}

const stamp = () => `${new Date().toISOString().slice(0, 19)}Z`;
const firstLine = (error: unknown) =>
  (error instanceof Error ? error.message : String(error)).split("\n")[0]?.slice(0, 200);

/** The reader's comment: written by a person signed in as `login`. */
function byReader(row: Row, login: string): boolean {
  return row.author?.kind === "user" && row.author.id === login;
}

/** Runs until the process is stopped. */
export async function answerForever(login: string): Promise<never> {
  const firstSeen = new Map<string, number>();
  const refused = new Set<string>();
  let down: string | undefined;
  console.log(
    `${stamp()} answering new replies from ${login} on ${DOCK_PROJECT}-1 to ${DOCK_PROJECT}-${DOCK_ITEMS.length}, about ${ANSWER_AFTER_MS / 1000} s after each; stop with Ctrl-C`
  );
  for (;;) {
    try {
      for (const item of DOCK_ITEMS) {
        const stall = Promise.withResolvers<never>();
        const timer = setTimeout(
          () => stall.reject(new Error(`no answer within ${STALL_MS / 1000} s`)),
          STALL_MS
        );
        try {
          await Promise.race([answerItem(item, login, firstSeen, refused), stall.promise]);
        } finally {
          clearTimeout(timer);
        }
      }
      if (down !== undefined) console.log(`${stamp()} reached Dispatch again`);
      down = undefined;
    } catch (error) {
      const words = firstLine(error);
      if (down === undefined) {
        console.log(`${stamp()} cannot reach Dispatch (${words}); trying again every 2 s`);
      }
      down = words;
    }
    await sleep(LOOK_EVERY_MS);
  }
}

async function answerItem(
  item: (typeof DOCK_ITEMS)[number],
  login: string,
  firstSeen: Map<string, number>,
  refused: Set<string>
): Promise<void> {
  const key = `${DOCK_PROJECT}-${item.index + 1}`;
  const agent = asSession(item.agent);
  const rows = (await listComments(key, undefined, agent)) as Row[];
  const head = item.thread
    ? rows.find((row) => !row.reply_to && row.body === DOCK_THREAD_HEAD)
    : undefined;
  if (item.thread && head === undefined) return;
  const conversation = rows
    .filter((row) => (head === undefined ? Boolean(row.ask_id) : row.reply_to === head.id))
    .sort((a, b) => Date.parse(a.created_at ?? "") - Date.parse(b.created_at ?? ""));
  const newest = conversation.at(-1);
  if (newest === undefined || !byReader(newest, login) || refused.has(newest.id)) return;
  if (DOCK_SEEDED_READER_LINES.has((newest.body ?? "").trim())) return;
  const seen = firstSeen.get(newest.id) ?? Date.now();
  firstSeen.set(newest.id, seen);
  if (Date.now() - seen < ANSWER_AFTER_MS) return;
  const said = conversation.filter((row) => (row.body ?? "").startsWith(MADE_UP)).length;
  const options = WOULD_SAY[item.index] ?? ["I will look into it and answer here."];
  const body = `${MADE_UP} "${options[said % options.length]}"`;
  try {
    const made = (await createComment(
      key,
      head === undefined
        ? { ask_id: newest.ask_id ?? undefined, body }
        : { body, reply_to: head.id },
      { ...agent, idempotencyKey: `ldg-dock-answer-${newest.id}` }
    )) as Row;
    console.log(
      `${stamp()} answered ${key} as ${item.agent.title}: reply ${newest.id}, answer ${made.id}`
    );
  } catch (error) {
    if (!(error instanceof ApiError)) throw error;
    // Written already under this key: the answer that was lost on the way back is there.
    if (error.code === "IDEMPOTENCY_KEY_COMMITTED" || error.code === "IDEMPOTENCY_KEY_IN_FLIGHT") {
      return;
    }
    if (error.status >= 500 || error.status === 408 || error.status === 429) throw error;
    refused.add(newest.id);
    console.log(
      `${stamp()} ${key}: Dispatch refused the answer to ${newest.id}: ${firstLine(error)}`
    );
  }
}
