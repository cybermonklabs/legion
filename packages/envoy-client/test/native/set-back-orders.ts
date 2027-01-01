import {
  newSession,
  type Session,
  type SessionAct,
  type SessionEvent,
  step,
} from "../../src/native/session";
import { copy, page, session as SESSION, STORED, textOf, under } from "./session-bench";
import { sessionOf } from "./session-orders/step-known";

type Id = "X" | "Y";
type Request = Extract<SessionAct, { kind: "call" }>["request"];

interface Numbered {
  readonly seq: number;
  readonly id: Id;
}

/** @internal `at` is the moment at which the call went out, among those of the words. A read is `isDoubted` where a live copy has come
 * over the number of another message while it was out. */
interface Out {
  readonly call: number;
  readonly request: Request;
  readonly refuses?: Id;
  readonly at: number;
  readonly isDoubted?: true;
}

type Words = ReadonlyMap<number, ReadonlyMap<Id, number>>;

interface Scene {
  readonly state: Session;
  readonly now: number;
  readonly moment: number;
  /** @internal The mailbox of the service: the message under 1, and the one under 2. */
  readonly box: readonly Id[];
  readonly stored: readonly Id[];
  readonly live: readonly Numbered[];
  readonly isBack: boolean;
  readonly breaks: number;
  readonly waits: number;
  readonly out: readonly Out[];
  readonly open: readonly { readonly id: Id; readonly call: number; readonly isOld?: true }[];
  /** @internal Each number with the messages that are known there, and the moment at which each was last heard there. */
  readonly words: Words;
  readonly given: readonly Id[];
  readonly finished: readonly Id[];
  readonly refused: readonly Id[];
  readonly putOff: readonly Id[];
  readonly number: number;
  /** @internal When the reading last began anew. A page counts only if its read went out after that. */
  readonly anewAt: number;
  readonly stands: boolean;
}

interface Played {
  readonly scene: Scene;
  readonly fault?: string;
}

type Step = readonly [name: string, play: () => Played];

const isId = (id: string): id is Id => id === "X" || id === "Y";

const placeOf = (seq: number) => ({
  seq: BigInt(seq),
  log_seq: BigInt(seq * 10),
  log_id: "l1",
});

const receiptAt = (seq: number) => ({
  mailbox_id: "m1",
  log_id: "l1",
  places: new Map([[SESSION, placeOf(seq)]]),
});

const placeIn = (request: Request): number =>
  request.verb === "receipt" ? Number(request.request.places.get(SESSION)?.seq ?? 0n) : 0;

const withWord = (words: Words, { seq, id }: Numbered, at: number): Words =>
  new Map(words).set(seq, new Map(words.get(seq)).set(id, at));

/** @internal A message that is over may be forgotten once the service has confirmed a place at each of its numbers, unless the host has
 * it open again. */
function withoutSettled(scene: Scene, place: number): Scene {
  const { finished, open, refused, words } = scene;
  const isOver = (id: Id): boolean =>
    finished.includes(id) &&
    !refused.includes(id) &&
    !open.some((one) => one.id === id) &&
    [...words].every(([seq, known]) => seq <= place || !known.has(id));
  const settled = finished.filter(isOver);
  return { ...scene, words: settled.reduce(withoutWords, words) };
}

/** @internal A page that brings a message for the first time says which number it has, whatever was heard before. */
const withoutWords = (words: Words, id: Id): Words =>
  new Map(
    [...words].map(([seq, known]) => [seq, new Map([...known].filter(([one]) => one !== id))])
  );

/** @internal A number belongs to each message that is known there until a page of a later read goes over it. A "not now" to a copy from
 * before the connection, or before its first page, begins the reading anew. */
function callFault(scene: Scene, { request, refuses }: Out): string | undefined {
  const { finished, refused, words } = scene;
  if (request.verb === "refuse") {
    const here = [...(words.get(Number(request.request.seq))?.keys() ?? [])];
    return here.length === 1 && here[0] === refuses
      ? undefined
      : `the refusal of ${refuses} goes under a number of ${here.sort().join(" and ")}`;
  }
  const place = placeIn(request);
  for (const [seq, known] of words) {
    if (seq > place) continue;
    if (known.size > 1) return "a receipt passes a number that two messages have";
    const open = [...known.keys()].find((id) => !finished.includes(id) || refused.includes(id));
    if (open !== undefined) return `a receipt passes ${open}, which is not finished`;
  }
  return undefined;
}

function acted(scene: Scene, state: Session, act: SessionAct): Played {
  if (act.kind === "give" && act.item.kind === "message") {
    const id = act.item.mail.message_id;
    if (!isId(id)) return { scene };
    return {
      scene: {
        ...scene,
        open: [...scene.open, { id, call: act.call }],
        given: [...scene.given.filter((one) => one !== id), id],
        putOff: scene.putOff.filter((one) => one !== id),
      },
    };
  }
  if (act.kind !== "call") return { scene };
  const { call, request } = act;
  const attempt = state.attempts.find((open) => open.call === call);
  const refuses =
    attempt?.kind === "refuse" && isId(attempt.messageId) ? attempt.messageId : undefined;
  const one: Out = { call, request, at: scene.moment, ...(refuses && { refuses }) };
  const fault = callFault(scene, one);
  return { scene: { ...scene, out: [...scene.out, one] }, ...(fault && { fault }) };
}

/** @internal Each save of the library succeeds at once. */
function plays(before: Scene, ...given: readonly SessionEvent[]): Played {
  let scene = before;
  let fault: string | undefined;
  const events = [...given];
  for (let isDue = true; isDue; ) {
    const {
      state,
      acts,
      at = Infinity,
    } = step(scene.state, events.shift() ?? { kind: "time" }, scene.now, () => 0);
    scene = { ...scene, state };
    for (const act of acts) {
      if (act.kind === "save") events.push({ kind: "saved", id: act.id });
      const played = acted(scene, state, act);
      scene = played.scene;
      fault ??= played.fault;
    }
    isDue = events.length > 0 || at <= scene.now;
  }
  return { scene: { ...scene, moment: scene.moment + 1 }, ...(fault && { fault }) };
}

const answered = (scene: Scene, { call }: Out, result: object): Played =>
  plays({ ...scene, out: scene.out.filter((one) => one.call !== call) }, {
    kind: "answer",
    call,
    answer: { request_id: `${call}`, result },
  } as SessionEvent);

function pageComes(scene: Scene, out: Out): Played {
  const { box, finished, given, moment } = scene;
  if (out.request.verb !== "mail") throw new Error("no read");
  const { after, reach = 0n } = out.request.request;
  const from = Number(after.get(SESSION) ?? 0n);
  const through = Math.max(box.length, from);
  const copies = box
    .map((id, place): Numbered => ({ seq: place + 1, id }))
    .filter(({ seq }) => seq > from);
  const isPast = !after.has(SESSION) || through > from || reach <= BigInt(through);
  const counts = out.at > scene.anewAt && isPast;
  let { words } = scene;
  for (const { id } of copies)
    if (counts && !given.includes(id) && !finished.includes(id)) words = withoutWords(words, id);
  for (let seq = from + 1; counts && seq <= through; seq++)
    words = new Map(words).set(
      seq,
      new Map([...(words.get(seq) ?? [])].filter(([, at]) => at >= out.at))
    );
  for (const one of copies)
    words = withWord(words, one, counts && !words.get(one.seq)?.size ? out.at : moment);
  const number = after.has(SESSION) ? Math.max(through, scene.number) : through;
  const played = answered(
    {
      ...scene,
      words,
      moment: moment + 1,
      ...(counts && { number, stands: true, anewAt: moment }),
    },
    out,
    page(
      copies.map(({ seq, id }) => copy(seq, { message_id: id })),
      BigInt(through)
    )
  );
  const isForHost = (counts || out.isDoubted === true) && scene.putOff.length === 0;
  const lost = copies.find(
    ({ id }) =>
      isForHost && !finished.includes(id) && !given.includes(id) && !played.scene.given.includes(id)
  );
  return lost
    ? { fault: `a page brings ${lost.id}, and the host does not get it`, ...played }
    : played;
}

/** @internal A live copy is good where it follows on the present reading and the host has put nothing off. */
function copyComes(scene: Scene, one: Numbered): Played {
  const { seq, id } = one;
  const { finished, given, moment, number, putOff, stands, words } = scene;
  const follows = stands && seq - 1 === number;
  const isOver = [...(words.get(seq)?.keys() ?? [])].some((other) => other !== id);
  const isInDoubt = follows && isOver;
  const played = plays(
    {
      ...scene,
      live: scene.live.filter((other) => other !== one),
      out: scene.out.map((call) =>
        isInDoubt && call.at > scene.anewAt ? { ...call, isDoubted: true as const } : call
      ),
      moment: moment + 1,
      words: withWord(words, one, moment),
      ...(follows && { number: seq }),
      ...(isInDoubt && { anewAt: moment }),
    },
    {
      kind: "live",
      own: true,
      live: { mailbox_id: "m1", copy: copy(seq, { message_id: id }) },
    }
  );
  const isNew = !given.includes(id) && !finished.includes(id);
  const isLost = follows && isNew && putOff.length === 0 && !played.scene.given.includes(id);
  return isLost ? { fault: `a good live copy of ${id} is thrown away`, ...played } : played;
}

function answers(scene: Scene, one: Out): Step {
  const { request } = one;
  if (request.verb === "mail") return [`page ${one.at}`, () => pageComes(scene, one)];
  if (request.verb === "receipt")
    return [
      `receipt ${one.at} is answered`,
      () => {
        const place = Math.min(placeIn(request), scene.box.length);
        return answered(withoutSettled(scene, place), one, receiptAt(place));
      },
    ];
  const refused = scene.refused.filter((id) => id !== one.refuses);
  return [
    `refusal ${one.at} is answered`,
    () => answered({ ...scene, refused }, one, { status: "refused" }),
  ];
}

function hostSteps(scene: Scene): readonly Step[] {
  const { finished, moment, open, putOff, refused, stands } = scene;
  return open.flatMap(({ id, call, isOld }) => {
    const rest = { ...scene, open: open.filter((one) => one.id !== id) };
    const done = { ...rest, finished: [...finished, id] };
    const after = {
      handled: done,
      never: { ...done, refused: [...refused, id] },
      "not-now": {
        ...rest,
        putOff: [...putOff, id],
        ...((isOld || !stands) && {
          stands: false,
          anewAt: moment,
          moment: moment + 1,
          out: rest.out.map(({ isDoubted: _isDoubted, ...call }) => call),
        }),
      },
    };
    return (["handled", "never", "not-now"] as const).map(
      (word): Step => [`${word} ${id}`, () => plays(after[word], { kind: "word", call, word })]
    );
  });
}

function stepsOf(scene: Scene): readonly Step[] {
  const { box, breaks, isBack, live, moment, now, stored, waits } = scene;
  const times = (id: Id) => stored.filter((one) => one === id).length;
  const ids = stored.length === 0 ? (["X"] as const) : (["X", "Y"] as const);
  const storing = ids
    .filter((id) => !box.includes(id) && times(id) < (isBack ? 2 : 1))
    .map((id): Step => {
      const next = { box: [...box, id], stored: [...stored, id] };
      const all = [...live, { seq: box.length + 1, id }];
      return [`store ${id}`, () => ({ scene: { ...scene, ...next, live: all } })];
    });
  const goesBack: Step = ["back", () => ({ scene: { ...scene, box: [], isBack: true } })];
  const open = scene.open.map((one) => ({ ...one, isOld: true as const }));
  const cut = { out: [], open, breaks: breaks + 1, stands: false, anewAt: moment };
  const reconnects: Step = [
    "break",
    () => plays({ ...scene, ...cut, moment: moment + 1 }, { kind: "down" }, { kind: "up", under }),
  ];
  const passes: Step = [
    "5 seconds",
    () => plays({ ...scene, now: now + 5_000, waits: waits + 1 }, { kind: "time" }),
  ];
  return [
    ...storing,
    ...live.map((one): Step => [`live ${one.id} as ${one.seq}`, () => copyComes(scene, one)]),
    ...(isBack || box.length === 0 ? [] : [goesBack]),
    ...(breaks < 2 ? [reconnects] : []),
    ...scene.out.map((one) => answers(scene, one)),
    ...hostSteps(scene),
    ...(waits < 2 ? [passes] : []),
  ];
}

/** @internal The same for two scenes from which the same can follow: a moment counts only by the calls that went out after it. */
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
    dropped: mailbox.dropped.map(({ pagedAt, ...one }) => ({ ...one, since: after(one.since) })),
  };
  return textOf([
    sessionOf({ state: { ...state, mailbox: plain }, now }),
    { ...rest, now, anewAt: since(anewAt) },
    open.map(({ id, isOld }) => `${id} ${isOld ?? false}`).sort(),
    live.map(({ seq, id }) => `${id}${seq}`).sort(),
    [...words]
      .map(([seq, known]) => [seq, [...known].map(([id, at]) => `${id} ${since(at)}`).sort()])
      .sort(),
    out.map(({ isDoubted = false, request }) => [request.verb, isDoubted]),
  ]);
}

function idle(): Scene {
  let { scene } = plays(
    {
      state: newSession({
        session: SESSION,
        options: { changes: [], isNew: false, listConfirmedAt: 0 },
      }),
      ...{ now: 0, moment: 1, box: [], stored: [], live: [], isBack: false, breaks: 0, waits: 0 },
      ...{ out: [], open: [], words: new Map(), given: [], finished: [], refused: [], putOff: [] },
      ...{ number: 0, anewAt: 0, stands: false },
    },
    { kind: "up", under }
  );
  for (const verb of ["list", "mail", "receipt"] as const) {
    const one = scene.out.find(({ request }) => request.verb === verb);
    if (one === undefined) throw new Error(`no ${verb}`);
    if (verb === "mail") scene = pageComes(scene, one).scene;
    else scene = answered(scene, one, verb === "list" ? STORED : receiptAt(0)).scene;
  }
  return scene;
}

/** @internal Every order of up to `most` steps after these first ones: two messages, a mailbox that goes back once under its old id,
 * and two new connections. */
export function setBackFaults(
  first: readonly string[],
  most: number
): { readonly scenes: number; readonly faults: readonly string[] } {
  let scene = idle();
  for (const name of first) {
    const [, play] = stepsOf(scene).find(([one]) => one.startsWith(name)) ?? [];
    if (play === undefined) throw new Error(`no step ${name}`);
    scene = play().scene;
  }
  const seen = new Set<number | bigint>();
  const faults = new Map<string, string>();
  let edge = [{ scene, order: first }];
  for (let left = most; left > 0; left--) {
    const next: typeof edge = [];
    for (const from of edge)
      for (const [name, play] of stepsOf(from.scene)) {
        const played = play();
        const order = [...from.order, name];
        if (played.fault !== undefined) {
          if (!faults.has(played.fault)) faults.set(played.fault, order.join(", "));
          continue;
        }
        const text = Bun.hash(textOfScene(played.scene));
        if (seen.has(text)) continue;
        seen.add(text);
        if (left > 1) next.push({ scene: played.scene, order });
      }
    edge = next;
  }
  return { scenes: seen.size, faults: [...faults].map(([fault, order]) => `${fault}: ${order}`) };
}
