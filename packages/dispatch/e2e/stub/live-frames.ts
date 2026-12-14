/** What the stubbed layer answers on `/ws/live`: the frames Dispatch sent the row's own page in
 *  its recording run, kept beside the row's HAR as `<row>.live.json` (`e2e/stub/stub-test.ts`
 *  routes the socket in both modes, on every stubbed row).
 *
 *  A HAR records no websocket and `page.routeWebSocket` has no replay mode, so this is the live
 *  socket's recording and replay:
 *
 *  - A recording run (`liveRecorder`) connects the socket through to the harness's Dispatch, and
 *    every frame crosses it unchanged both ways, so the page reads what the server holds for the
 *    row's seeded scene: the reader's own credential requests, the reader's Inbox to its bound,
 *    each `agents` view of the scope it names (a chunk's sessions and roles, every session, with
 *    or without `seen`), and each delivery, event and agent view. Each subscription the page
 *    makes is kept with its view, its resume and every frame Dispatch sends under its `sub`,
 *    refusals and ends among them. Where the page resumes a view the run holds no fresh
 *    subscription of - a chunk of the agents set moved to its next set takes the last one's place
 *    with a resume - the recorder also subscribes that view without one, under a `sub` of its own
 *    whose frames never reach the page, so the recording holds the answer Dispatch gives any
 *    subscription of that view, which the replay needs below.
 *  - A replay (`liveReplay`) reaches no server, and answers a fixed recording rather than a
 *    stream: when the page subscribes, every frame kept for its answer is sent at once, in the
 *    order Dispatch sent them, under the page's own `sub` - not at the times Dispatch sent them,
 *    and nothing comes later on its own. The answer is the recorded one of the same view and
 *    resume. A subscription whose resume the recording does not hold - the page's chunks and
 *    cursors follow the order its reads answer in, which a replay does not keep - takes its
 *    view's fresh answer, as Dispatch answers a resume it cannot read with a snapshot of the
 *    view. A recorded subscription Dispatch had not answered when its page let it go, or when the
 *    row ended, is a known answer of no frame, and is answered with nothing, as it was then.
 *  - A subscription of a view the recording holds no answer of is answered with nothing as well,
 *    never with another view's rows, a fixture's or an empty list, and is held against the row:
 *    one the page lets go, or whose socket closes, passes - a chunk of the agents set the page
 *    moved past while its reads answered is one - and one the page still holds when the row ends
 *    fails the row (`refuseUnrecordedHeld`), since what the page drew of it is no answer a
 *    recording run saw.
 *
 *  Three kinds of frame never reach a replayed page. A frame without a `sub` - the server's
 *  heartbeat and its freshness - crosses a recording run and is neither kept nor replayed, so a
 *  replayed socket the page finds silent for its window (`LIVE_SOCKET_SILENT_MS`) is replaced, and
 *  each subscription it held is answered again as above. An end (`ended`) is kept but not
 *  replayed, because the fixed answer a replay sends has no place for one: the page sends a
 *  subscription Dispatch ended again at once, with its resume (`onEnded`,
 *  `web/src/api/live-socket.ts`), the replay answers that from the same recording, and an end in
 *  that answer would start it over for as long as the row runs. A replayed page holds what it
 *  held when Dispatch ended the subscription; a row whose claim is the end, or what Dispatch sent
 *  after it, is a row of the real stack, where a frame the server sends is read
 *  (`e2e/stub/README.md`, "The stubbed layer").
 *
 *  And an event of the row's own write is kept but not replayed. Dispatch's answer to a write
 *  lists the ids of the events that write published (`write_recipients.event_ids`). The replay
 *  reads those lists from every answer in the row's HAR other than a GET's, and sends no `event`
 *  frame whose `id` one of them holds; neither the event's type nor its actor decides it. Sent
 *  with the rest of its answer, such an event can reach the page before the page has made the
 *  write. Sent after the write, it would make the page read again what the event changed, and the
 *  HAR holds one answer of each read, the first the recording run got (`normalise`,
 *  e2e/stub/recording.ts): a read the page also made at load is answered as it was before the
 *  write, which puts back the state the write's own answer replaced. Every other event, such as
 *  one Dispatch committed before the page subscribed and so answers the subscription with at
 *  once, is replayed as above. A write whose answer lists no ids - an array or an empty answer,
 *  which the page does not ask Dispatch to name - holds none back. A row whose claim is what its
 *  own write's event changes is a row of the real stack.
 *
 *  Each kept frame is one Dispatch sent, so its shape is the server's own when the row was
 *  recorded, as a HAR's bodies are, and a change of a frame's shape is re-recorded as a change of
 *  a route's answer is. A replay reads the file through `liveRecordingOf`, which refuses one that
 *  holds no list of answers, naming the file and the entry.
 */
import type { WebSocketRoute } from "@playwright/test";

import type { Har } from "./recording";

/** One answer of a recording: the view and the resume the page subscribed with, and every frame
 *  Dispatch sent under that subscription's `sub`, in the order they came, each without its `sub`.
 *  No frame is an answer that never came. */
export interface LiveAnswer {
  readonly view: unknown;
  readonly resume?: unknown;
  readonly frames: readonly Record<string, unknown>[];
}

/** A row's `<row>.live.json`: one answer for each view and resume its page subscribed with. */
export interface LiveRecording {
  readonly subscriptions: readonly LiveAnswer[];
}

/** The live socket of a recording run (`liveRecorder`). */
export interface LiveRecorder {
  /** Connects one live socket the page opens through to the harness's Dispatch and keeps what
   *  crosses it: the handler for `page.routeWebSocket`. */
  readonly route: (socket: WebSocketRoute) => void;
  /** The row's `<row>.live.json`, read once the page has closed. */
  recording(): LiveRecording;
}

/** The live socket of a replay (`liveReplay`). */
export interface LiveReplay {
  /** Answers one live socket the page opens from the row's recordings alone: the handler for
   *  `page.routeWebSocket`. */
  readonly route: (socket: WebSocketRoute) => void;
  /** Throws, naming `path` - the recording's file - and each view as the page spelled it, where
   *  the page still holds a subscription of a view the recording holds no answer of. */
  refuseUnrecordedHeld(path: string): void;
}

/** The start of the `sub` of each subscription the recorder makes of its own. The page names its
 *  own `s1`, `s2`, ... (`web/src/api/live-socket.ts`), so none is taken for the page's. */
const recorderSub = "stub-recording-";

function inOrder(a: string, b: string): number {
  return a < b ? -1 : a > b ? 1 : 0;
}

/** `value`'s members when it is a JSON object, else undefined. */
function membersOf(value: unknown): Record<string, unknown> | undefined {
  return value !== null && typeof value === "object" && !Array.isArray(value)
    ? (value as Record<string, unknown>)
    : undefined;
}

/** The key one view and resume is kept and answered under: each as JSON with every object's
 *  members in order of name, so one view spelled with its members in another order is one view.
 *  An `agents` view's query names a set - the page lists its sessions and roles in the order it
 *  first drew them, which is the order its reads happened to answer in, and Dispatch reads them
 *  as a set and orders the rows by session id - so its pairs are put in order too. */
function keyOf(view: unknown, resume: unknown): string {
  return JSON.stringify([view ?? null, resume ?? null], (_name, value: unknown) => {
    const members = membersOf(value);
    if (members === undefined) return value;
    const ordered = { ...members };
    const query = ordered.query;
    if (ordered.kind === "agents" && typeof query === "string") {
      const pairs = [...new URLSearchParams(query)];
      pairs.sort(([a, x], [b, y]) => inOrder(a, b) || inOrder(x, y));
      ordered.query = new URLSearchParams(pairs).toString();
    }
    return Object.fromEntries(Object.entries(ordered).sort(([a], [b]) => inOrder(a, b)));
  });
}

/** A frame as a JSON object, or undefined for one that is not: every frame of the live socket is
 *  one (`web/src/api/live-socket.ts`), so another is passed by. */
function frameOf(message: string | Buffer): Record<string, unknown> | undefined {
  if (typeof message !== "string") return undefined;
  try {
    return membersOf(JSON.parse(message));
  } catch {
    return undefined;
  }
}

/** The ids of the events the row's own writes published: each id an answer in `har` other than a
 *  GET's lists in `write_recipients.event_ids`. */
function ownWriteEvents(har: Har): Set<string> {
  const ids = new Set<string>();
  for (const { request, response } of har.log.entries) {
    const text = response.content.text;
    if (request.method === "GET" || text === undefined) continue;
    let answer: unknown;
    try {
      answer = JSON.parse(text);
    } catch {
      // An empty answer (a 204), or one that is no JSON, lists no event.
      continue;
    }
    const listed = membersOf(membersOf(answer)?.write_recipients)?.event_ids;
    if (!Array.isArray(listed)) continue;
    for (const id of listed) ids.add(String(id));
  }
  return ids;
}

/** Whether Dispatch answered a subscription in `frames`: with a frame other than an end, which a
 *  replay does not send. */
function answered(frames: readonly Record<string, unknown>[]): boolean {
  return frames.some((frame) => frame.type !== "ended");
}

/** Of the answers of each view and resume, the first Dispatch answered, else the first, by their
 *  key. The page sends one view again on each load and each width it is read at, and a
 *  subscription it let go before Dispatch answered, or Dispatch ended at once, holds no answer:
 *  kept in front, it would leave every replayed one of that view and resume unanswered. A HAR
 *  keeps its entries by the same rule (`normalise`, e2e/stub/recording.ts). */
function firstAnswered(answers: Iterable<LiveAnswer>): Map<string, LiveAnswer> {
  const kept = new Map<string, LiveAnswer>();
  for (const answer of answers) {
    const key = keyOf(answer.view, answer.resume);
    const held = kept.get(key);
    if (held === undefined || (!answered(held.frames) && answered(answer.frames))) {
      kept.set(key, answer);
    }
  }
  return kept;
}

/** The recording `text` holds, read from the file `path`. A file of another shape - one this
 *  layer did not write, or wrote in an earlier form - is refused, naming the file and the first
 *  entry that is no answer, rather than replayed as a socket that answers its page nothing. */
export function liveRecordingOf(text: string, path: string): LiveRecording {
  const again = "Record the row again with `bun run e2e:stub:record` in packages/dispatch.";
  let read: unknown;
  try {
    read = JSON.parse(text);
  } catch (error) {
    throw new Error(`${path} is no JSON (${(error as Error).message}). ${again}`);
  }
  const subscriptions = membersOf(read)?.subscriptions;
  if (!Array.isArray(subscriptions)) {
    throw new Error(
      `${path} holds no list of subscriptions, so it records no live socket. ${again}`
    );
  }
  return {
    subscriptions: subscriptions.map((entry: unknown, index): LiveAnswer => {
      const answer = membersOf(entry);
      const frames = answer?.frames;
      if (
        answer === undefined ||
        membersOf(answer.view) === undefined ||
        (answer.resume !== undefined && membersOf(answer.resume) === undefined) ||
        !Array.isArray(frames) ||
        !frames.every((frame: unknown) => typeof membersOf(frame)?.type === "string")
      ) {
        throw new Error(
          `${path}: subscription ${index} is no answer, which is a view, a resume where it has ` +
            `one, and its frames, each an object that names its type. ${again}`
        );
      }
      return { frames, resume: answer.resume, view: answer.view };
    }),
  };
}

interface Answering {
  readonly view: unknown;
  readonly resume?: unknown;
  readonly frames: Record<string, unknown>[];
}

/** The live socket of a recording run, which reaches the harness's Dispatch. */
export function liveRecorder(): LiveRecorder {
  const answers: Answering[] = [];
  let ownSubs = 0;
  const route = (socket: WebSocketRoute): void => {
    const server = socket.connectToServer();
    // This socket's subscriptions by the `sub` each was made under, the recorder's own among them,
    // and the recorder's own beside each page subscription it subscribed again without a resume.
    const held = new Map<string, Answering>();
    const besides = new Map<string, string>();
    const freshHeld = (view: unknown): boolean => {
      const key = keyOf(view, undefined);
      const open = new Set(held.values());
      for (const answer of answers) {
        if (answer.resume !== undefined || keyOf(answer.view, undefined) !== key) continue;
        if (answered(answer.frames) || open.has(answer)) return true;
      }
      return false;
    };
    // A subscription the page lets go, or subscribes again under its `sub`, keeps no frame of it
    // still in flight, which the page drops; the recorder's own beside it is let go with it.
    const letGo = (sub: string): void => {
      held.delete(sub);
      const own = besides.get(sub);
      if (own === undefined) return;
      besides.delete(sub);
      held.delete(own);
      server.send(JSON.stringify({ type: "unsubscribe", sub: own }));
    };
    socket.onMessage((message) => {
      server.send(message);
      const sent = frameOf(message);
      const sub = sent?.sub;
      if (sent === undefined || typeof sub !== "string") return;
      if (sent.type === "unsubscribe") {
        letGo(sub);
        return;
      }
      if (sent.type !== "subscribe") return;
      letGo(sub);
      const answer: Answering = { frames: [], resume: sent.resume, view: sent.view };
      answers.push(answer);
      held.set(sub, answer);
      if (sent.resume === undefined || freshHeld(sent.view)) return;
      ownSubs += 1;
      const own = `${recorderSub}${ownSubs}`;
      const fresh: Answering = { frames: [], view: sent.view };
      answers.push(fresh);
      held.set(own, fresh);
      besides.set(sub, own);
      server.send(JSON.stringify({ type: "subscribe", sub: own, view: sent.view }));
    });
    server.onMessage((message) => {
      const frame = frameOf(message);
      const sub = frame?.sub;
      if (frame !== undefined && typeof sub === "string") {
        // Kept without its `sub`, which names the subscription of one run; a replay gives each
        // frame the `sub` of the page's own subscription.
        const kept = Object.fromEntries(Object.entries(frame).filter(([name]) => name !== "sub"));
        held.get(sub)?.frames.push(kept);
        if (sub.startsWith(recorderSub)) return;
      }
      socket.send(message);
    });
  };
  return {
    recording: () => ({
      subscriptions: [...firstAnswered(answers)]
        .sort(([a], [b]) => inOrder(a, b))
        .map(([, answer]) => answer),
    }),
    route,
  };
}

/** The live socket of a replay, answered from `recording` alone, less the events of the row's own
 *  writes, which `har`, the row's HAR, names (the header says why). */
export function liveReplay(recording: LiveRecording, har: Har): LiveReplay {
  // Each answer by its key, without an end (the header says why).
  const answers = new Map<string, readonly Record<string, unknown>[]>();
  for (const [key, answer] of firstAnswered(recording.subscriptions)) {
    answers.set(
      key,
      answer.frames.filter((frame) => frame.type !== "ended")
    );
  }
  const ownEvents = ownWriteEvents(har);
  // The page's subscriptions of a view the recording holds no answer of, by the `sub` each was
  // made under: one map for each socket the page has not closed.
  const unrecorded = new Set<Map<string, string>>();
  // Undefined where the recording holds no answer of the view: neither of this view and resume,
  // nor, for a resume, the view's fresh one. A known answer of no frame is an empty list.
  const answerOf = (view: unknown, resume: unknown) => {
    const same = answers.get(keyOf(view, resume));
    if (resume === undefined || (same !== undefined && same.length > 0)) return same;
    // A resume the run never sent, or one Dispatch never answered: its view's fresh answer, as
    // Dispatch answers a resume it cannot read.
    return answers.get(keyOf(view, undefined)) ?? same;
  };
  const route = (socket: WebSocketRoute): void => {
    const held = new Map<string, string>();
    unrecorded.add(held);
    socket.onMessage((message) => {
      const sent = frameOf(message);
      const sub = sent?.sub;
      if (sent === undefined || typeof sub !== "string") return;
      // An unsubscribe lets its subscription go, and a subscribe under a held `sub` replaces it.
      held.delete(sub);
      if (sent.type !== "subscribe") return;
      const frames = answerOf(sent.view, sent.resume);
      if (frames === undefined) held.set(sub, JSON.stringify(sent.view ?? null));
      for (const frame of frames ?? []) {
        if (frame.type === "event" && typeof frame.id === "string" && ownEvents.has(frame.id)) {
          continue;
        }
        socket.send(JSON.stringify({ ...frame, sub }));
      }
    });
    // A handler of the page's close takes over Playwright's own, which closes the page's side of a
    // socket no server is connected to; so this closes it, with the page's code and reason.
    socket.onClose((code, reason) => {
      unrecorded.delete(held);
      void socket.close({ code, reason });
    });
  };
  return {
    refuseUnrecordedHeld: (path) => {
      const views = new Set([...unrecorded].flatMap((held) => [...held.values()]));
      if (views.size === 0) return;
      throw new Error(
        `${path} holds no answer for ${[...views].sort(inOrder).join(", ")}, which this row's ` +
          "page still subscribed to when the row ended, so what it drew of that view is no " +
          "answer a recording run saw. Record the row again with `bun run e2e:stub:record` in " +
          "packages/dispatch."
      );
    },
    route,
  };
}
