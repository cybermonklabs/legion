import {
  newSession,
  type Session,
  type SessionAct,
  type SessionEvent,
  step,
} from "../../src/native/session";
import {
  copy,
  page,
  session as SESSION,
  STORED,
  textOf,
  under,
} from "./session-bench";
import { sessionOf } from "./session-orders/step-known";

type Id = "X" | "Y";
type Request = Extract<SessionAct, { kind: "call" }>["request"];
const IDS: readonly Id[] = ["X", "Y"];

interface Numbered {
  readonly seq: number;
  readonly id: Id;
}

/** @internal `at` is the moment at which the call went out, among those of the words. */
interface Out {
  readonly call: number;
  readonly request: Request;
  readonly refuses?: Id;
  readonly at: number;
}

interface Scene {
  readonly state: Session;
  readonly now: number;
  readonly moment: number;
  /** @internal The mailbox of the service: the message under 1, the one under 2 and so on. */
  readonly box: readonly Id[];
  readonly stored: readonly Id[];
  readonly live: readonly Numbered[];
  readonly isBack: boolean;
  readonly breaks: number;
  readonly waits: number;
  readonly out: readonly Out[];
  readonly open: readonly { readonly id: Id; readonly call: number }[];
  /** @internal Each number with the messages that are known there, and when each was last heard there. */
  readonly words: ReadonlyMap<number, ReadonlyMap<Id, number>>;
  readonly given: readonly Id[];
  readonly over: readonly Id[];
  readonly refused: readonly Id[];
  readonly putOff: readonly Id[];
  readonly number: number;
  /** @internal When the reading last began anew. A page counts only if its read went out after that. */
  readonly anewAt: number;
  readonly stands: boolean;
}

export interface SetBackFault {
  readonly fault: string;
  readonly order: readonly string[];
}

const withWord = (scene: Scene, { seq, id }: Numbered, at: number): Scene => ({
  ...scene,
  words: new Map(scene.words).set(seq, new Map(scene.words.get(seq)).set(id, at)),
});

/** @internal A page that brings a message for the first time says which number it has, whatever was heard before. */
const withoutWords = (words: Scene["words"], id: Id): Scene["words"] =>
  new Map([...words].map(([seq, known]) => [seq, new Map([...known].filter(([one]) => one !== id))]));

const placeIn = (request: Request): number =>
  request.verb === "receipt" ? Number(request.request.places.get(SESSION)?.seq ?? 0n) : 0;

/** @internal A number belongs to each message that is known there until a page of a later read goes over it. */
function callFault({ words, over, refused }: Scene, { request, refuses }: Out): string | undefined {
  if (request.verb === "refuse") {
    const { seq } = request.request;
    const here = [...(words.get(Number(seq)) ?? new Map<Id, number>()).keys()];
    return here.length === 1 && here[0] === refuses
      ? undefined
      : `the refusal of ${refuses} goes under ${seq}, the number of ${here.join(" and ")}`;
  }
  const place = placeIn(request);
  for (const [seq, known] of words) {
    if (seq > place) continue;
    const open = [...known.keys()].find((id) => !over.includes(id) || refused.includes(id));
    if (open !== undefined) return `receipt ${place} passes ${open} under ${seq}`;
    if (known.size > 1) return `receipt ${place} passes ${seq}, which two messages have`;
  }
  return undefined;
}

function plays(before: Scene, event: SessionEvent): { readonly scene: Scene; readonly fault?: string } {
  let scene = before;
  let fault: string | undefined;
  const events = [event];
  for (let n = 0; ; n++) {
    if (n > 200) throw new Error("the session spins");
    const next = events.shift();
    const { state, acts, at } = step(scene.state, next ?? { kind: "time" }, scene.now, () => 0);
    scene = { ...scene, state };
    for (const act of acts) {
      if (act.kind === "save") events.push({ kind: "saved", id: act.id });
      if (act.kind === "call") {
        const attempt = state.attempts.find(({ call }) => call === act.call);
        const refuses = attempt?.kind === "refuse" ? { refuses: attempt.messageId as Id } : {};
        const one = { call: act.call, request: act.request, at: scene.moment, ...refuses };
        fault ??= callFault(scene, one);
        scene = { ...scene, out: [...scene.out, one] };
      }
      if (act.kind === "give" && act.item.kind === "message") {
        const id = act.item.mail.message_id as Id;
        scene = {
          ...scene,
          open: [...scene.open, { id, call: act.call }],
          given: [...scene.given.filter((one) => one !== id), id],
          putOff: scene.putOff.filter((one) => one !== id),
        };
      }
    }
    if (events.length === 0 && (at === undefined || at > scene.now)) break;
  }
  return { scene: { ...scene, moment: scene.moment + 1 }, ...(fault && { fault }) };
}

const answered = (scene: Scene, { call }: Out, result: unknown) =>
  plays({ ...scene, out: scene.out.filter((one) => one.call !== call) }, {
    kind: "answer",
    call,
    answer: { request_id: `${call}`, result },
  } as SessionEvent);

function pageComes(scene: Scene, out: Out): ReturnType<typeof plays> {
  const { box, moment } = scene;
  if (out.request.verb !== "mail") throw new Error("no read");
  const from = Number(out.request.request.after.get(SESSION)?.seq ?? out.request.request.after.get(SESSION) ?? 0);
  const copies = box.map((id, at): Numbered => ({ seq: at + 1, id })).filter(({ seq }) => seq > from);
  const through = Math.max(box.length, from);
  const isFirst = !out.request.request.after.has(SESSION);
  const isPast = isFirst || through > from || (out.request.request.reach ?? 0n) <= BigInt(through);
  const counts = out.at > scene.anewAt && isPast;
  const number = isFirst ? through : Math.max(through, scene.number);
  let next: Scene = counts ? { ...scene, number, stands: true, anewAt: moment } : scene;
  const isNew = ({ id }: Numbered) => !scene.given.includes(id) && !scene.over.includes(id);
  for (const { id } of counts ? copies.filter(isNew) : [])
    next = { ...next, words: withoutWords(next.words, id) };
  for (let seq = from + 1; seq <= through; seq++) {
    const later = [...(next.words.get(seq) ?? [])].filter(([, at]) => !counts || at >= out.at);
    next = { ...next, words: new Map(next.words).set(seq, new Map(later)) };
    const shown = copies.find((one) => one.seq === seq);
    if (shown !== undefined) next = withWord(next, shown, later.length === 0 ? out.at : moment);
  }
  return answered(
    { ...next, moment: moment + 1 },
    out,
    page(
      copies.map(({ seq, id }) => ({ ...copy(seq), message_id: id })),
      BigInt(through)
    )
  );
}

function copyComes(scene: Scene, one: Numbered): ReturnType<typeof plays> {
  const { seq, id } = one;
  const { moment, number, over, putOff, given, open, stands } = scene;
  const isInLine = stands && seq - 1 === number;
  const isOther = [...(scene.words.get(seq) ?? [])].some(([other]) => other !== id);
  const isHeard = isInLine || !over.includes(id);
  const heard = isHeard ? withWord(scene, one, moment) : scene;
  const next: Scene = {
    ...heard,
    live: scene.live.filter((other) => other !== one),
    moment: moment + 1,
    ...(isInLine && { number: seq }),
    ...(isInLine && isOther && { anewAt: moment }),
  };
  const played = plays(next, {
    kind: "live",
    own: true,
    live: { mailbox_id: "m1", copy: { ...copy(seq), message_id: id } },
  });
  const isNew = !given.includes(id) && !over.includes(id);
  const isLost = !played.scene.given.includes(id) && played.fault === undefined;
  return isInLine && isNew && putOff.length === 0 && isLost
    ? { ...played, fault: `the host does not get ${id}, whose live copy is good` }
    : played;
}

/** @internal Each step that can come next, with what it leads to. */
export function stepsOf(scene: Scene): readonly (readonly [string, () => ReturnType<typeof plays>])[] {
  const { box, breaks, isBack, live, moment, now, open, out, stored, waits } = scene;
  const nothing = (next: Partial<Scene>) => () => ({ scene: { ...scene, ...next } });
  const steps: [string, () => ReturnType<typeof plays>][] = [];
  for (const id of IDS)
    if (
      !box.includes(id) &&
      (stored.length > 0 || id === "X") &&
      stored.filter((one) => one === id).length < (isBack ? 2 : 1)
    ) {
      const seq = box.length + 1;
      steps.push([
        `${id} is stored as ${seq}`,
        nothing({ box: [...box, id], stored: [...stored, id], live: [...live, { seq, id }] }),
      ]);
    }
  for (const one of live) steps.push([`${one.id} comes live as ${one.seq}`, () => copyComes(scene, one)]);
  if (!isBack && box.length > 0)
    steps.push(["the mailbox goes back", nothing({ box: [], isBack: true })]);
  if (breaks < 2)
    steps.push([
      "the connection breaks",
      () => {
        const down = plays({ ...scene, out: [], breaks: breaks + 1, stands: false, anewAt: moment }, { kind: "down" } as SessionEvent);
        return plays({ ...down.scene, moment: moment + 1, out: [] }, { kind: "up", under });
      },
    ]);
  for (const one of out) {
    const { request } = one;
    if (request.verb === "mail") steps.push([`the page of read ${one.at} comes`, () => pageComes(scene, one)]);
    if (request.verb === "receipt")
      steps.push([
        "the receipt is answered",
        () => {
          const seq = BigInt(Math.min(placeIn(request), box.length));
          const place = { seq, log_seq: seq * 10n, log_id: "l1" };
          return answered(scene, one, { mailbox_id: "m1", log_id: "l1", places: new Map([[SESSION, place]]) });
        },
      ]);
    if (request.verb === "refuse")
      steps.push([
        "the refusal is answered",
        () => {
          const refused = scene.refused.filter((id) => id !== one.refuses);
          return answered({ ...scene, refused }, one, { status: "refused" });
        },
      ]);
  }
  for (const { id, call } of open)
    for (const word of ["handled", "never", "not-now"] as const)
      steps.push([
        `the host says ${word} to ${id}`,
        () =>
          plays(
            {
              ...scene,
              open: open.filter((one) => one.id !== id),
              ...(word === "not-now" ? { putOff: [...scene.putOff, id] } : { over: [...scene.over, id] }),
              ...(word === "never" && { refused: [...scene.refused, id] }),
            },
            { kind: "word", call, word }
          ),
      ]);
  if (waits < 2)
    steps.push(["5 seconds pass", () => plays({ ...scene, now: now + 5_000, waits: waits + 1 }, { kind: "time" })]);
  return steps;
}

/** @internal The same for two scenes from which the same can follow: moments and the numbers of calls only as what came before what. */
function textOfScene(scene: Scene): string {
  const { state, words, out, open, now, moment: _moment, anewAt, live, ...rest } = scene;
  const since = (at: number) => out.flatMap((one, place) => (one.at > at ? [place] : []));
  const reads = state.attempts.flatMap((one) => (one.kind === "mail" ? [one.read.moment] : []));
  const after = (moment: number) => reads.filter((read) => read > moment).length;
  const { mailbox } = state;
  const plain = {
    ...mailbox,
    pagedFrom: after(mailbox.pagedFrom),
    endedFrom: after(mailbox.endedFrom),
    dropped: mailbox.dropped.map((one) => ({ ...one, since: after(one.since), pagedAt: undefined })),
  };
  return textOf([
    sessionOf({ state: { ...state, mailbox: plain }, now }),
    rest,
    now,
    open.map(({ id }) => id).sort(),
    live.map(({ seq, id }) => `${id}${seq}`).sort(),
    [...words]
      .map(([seq, known]) => [seq, [...known].map(([id, at]) => [id, since(at)]).sort()])
      .sort(),
    since(anewAt),
    out.map(({ request }) => request.verb),
  ] as never);
}

export function firstScene(): Scene {
  const options = { changes: [], isNew: false, listConfirmedAt: 0 };
  let scene: Scene = {
    state: newSession({ session: SESSION, options }),
    now: 0,
    moment: 1,
    box: [],
    stored: [],
    live: [],
    isBack: false,
    breaks: 0,
    waits: 0,
    out: [],
    open: [],
    words: new Map(),
    given: [],
    over: [],
    refused: [],
    putOff: [],
    number: 0,
    anewAt: 0,
    stands: false,
  };
  scene = plays(scene, { kind: "up", under }).scene;
  for (let n = 0; scene.out.length > 0 && n < 10; n++) {
    const [one] = scene.out;
    if (one?.request.verb === "list") scene = answered(scene, one, STORED).scene;
    else if (one?.request.verb === "mail") scene = pageComes(scene, one).scene;
    else if (one !== undefined) {
      const place = { seq: 0n, log_seq: 0n, log_id: "l1" };
      scene = answered(scene, one, { mailbox_id: "m1", log_id: "l1", places: new Map([[SESSION, place]]) }).scene;
    }
  }
  return scene;
}

export function searchSetBack(most: number): {
  readonly scenes: readonly number[];
  readonly faults: readonly SetBackFault[];
} {
  const seen = new Set<bigint | number>();
  const faults: SetBackFault[] = [];
  const scenes: number[] = [];
  let edge: { readonly scene: Scene; readonly order: readonly string[] }[] = [{ scene: firstScene(), order: [] }];
  for (let depth = 0; depth < most && edge.length > 0; depth++) {
    const next: typeof edge = [];
    for (const { scene, order } of edge)
      for (const [name, goes] of stepsOf(scene)) {
        const { scene: to, fault } = goes();
        if (fault !== undefined) {
          faults.push({ fault, order: [...order, name] });
          continue;
        }
        const text = Bun.hash(textOfScene(to));
        if (seen.has(text)) continue;
        seen.add(text);
        if (depth + 1 < most) next.push({ scene: to, order: [...order, name] });
      }
    scenes.push(seen.size);
    edge = next;
  }
  return { scenes, faults };
}
